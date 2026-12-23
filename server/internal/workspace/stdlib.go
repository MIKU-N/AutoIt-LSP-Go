package workspace

import (
	"cmp"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/lexer"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/parser"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/protocol"
)

// StdlibSymbolKind classifies an indexed local AutoIt3 standard library symbol.
type StdlibSymbolKind int

const (
	StdlibKindFunction StdlibSymbolKind = iota
	StdlibKindConstant
)

// StdlibSymbol represents a public UDF/WinAPIEx function or official global constant
// extracted from the local AutoIt3 standard library (`Include/*.au3`).
type StdlibSymbol struct {
	Name           string
	LowerName      string
	Kind           StdlibSymbolKind
	Header         string               // canonical header filename, e.g. "GUIConstantsEx.au3", "Array.au3"
	URI            protocol.DocumentURI // real file:// URI of the header file
	Range          lexer.Range          // full declaration range
	SelectionRange lexer.Range          // exact identifier / $constant token range
	Signature      string               // e.g. "Func _ArrayAdd(...)" or "Global Const $GUI_EVENT_CLOSE = -3"
	Detail         string               // short summary (value expression for constants, signature for functions)
	DocComment     string               // preceding doc comment or inline comment
	Params         []parser.ParamDecl   // function parameters (for Hover / SignatureHelp)
	IsEnum         bool                 // true when declared via Global Enum / Enum
}

type stdlibSnapshot struct {
	canonDir  string
	rawDir    string
	funcs     map[string]StdlibSymbol
	consts    map[string]StdlibSymbol
	allFuncs  []StdlibSymbol
	allConsts []StdlibSymbol
}

// DeriveStdIncludeDir locates the local AutoIt3 `Include` directory from an
// explicit `autoit.aiPath` setting (which may point to `AutoIt3.exe`, an AutoIt3
// installation folder, or an `Include` folder directly), falling back to the
// Windows registry / standard installation detector when `aiPath` does not yield
// an existing `Include` directory.
func DeriveStdIncludeDir(aiPath string) string {
	raw := strings.TrimSpace(strings.Trim(strings.TrimSpace(aiPath), `"'`))
	if raw != "" {
		if info, err := os.Stat(raw); err == nil {
			if info.IsDir() {
				if inc := filepath.Join(raw, "Include"); isExistingStdDir(inc) {
					return filepath.Clean(inc)
				}
				if strings.EqualFold(filepath.Base(raw), "Include") {
					return filepath.Clean(raw)
				}
			} else {
				if inc := filepath.Join(filepath.Dir(raw), "Include"); isExistingStdDir(inc) {
					return filepath.Clean(inc)
				}
			}
		} else {
			// Even if aiPath itself does not exist (e.g. AutoIt3.exe not present in a
			// test fixture), check sibling `Include` directory if parent exists.
			if parent := dirOfPath(raw); parent != "" {
				if inc := joinIncludePath(parent, "Include"); inc != "" && isExistingStdDir(inc) {
					return filepath.Clean(inc)
				}
			}
		}
	}

	if detected := strings.TrimSpace(DetectAutoItInstall().StdIncludeDir); detected != "" && isExistingStdDir(detected) {
		return filepath.Clean(detected)
	}
	return ""
}

func isExistingStdDir(p string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

// StdlibIncludeDir returns the active local AutoIt3 standard library `Include` directory,
// preferring Config.StdIncludeDir when set and falling back to DetectAutoItInstall().
func (w *Workspace) StdlibIncludeDir() string {
	w.mu.RLock()
	cfgDir := strings.TrimSpace(w.cfg.StdIncludeDir)
	w.mu.RUnlock()

	if cfgDir != "" {
		return cfgDir
	}
	return strings.TrimSpace(DetectAutoItInstall().StdIncludeDir)
}

// ResolveStdlibHeader resolves a standard library header filename (e.g. "Array.au3",
// "GUIConstantsEx.au3") against the local standard include directory first, then
// against EffectiveIncludeDirs, returning the existing on-disk path if found.
func (w *Workspace) ResolveStdlibHeader(header string) (string, bool) {
	inc := strings.TrimSpace(header)
	if inc == "" {
		return "", false
	}

	if stdDir := w.StdlibIncludeDir(); stdDir != "" {
		if cand := joinIncludePath(stdDir, inc); cand != "" && defaultFileExists(cand) {
			return cand, true
		}
	}

	for _, dir := range w.EffectiveIncludeDirs() {
		if cand := joinIncludePath(dir, inc); cand != "" && defaultFileExists(cand) {
			return cand, true
		}
	}
	return "", false
}

// ScanStdlib scans all `.au3` files under StdlibIncludeDir() using a bounded worker pool
// (`min(runtime.NumCPU(), 4)`), extracts all public global constants and UDF/WinAPIEx
// functions, resolves duplicate symbol declarations deterministically in favor of
// canonical public headers, and atomically swaps the workspace's stdlib index snapshot.
//
// If StdlibIncludeDir() is empty or does not exist on disk, any previously cached
// stdlib index is cleared and nil is returned.
func (w *Workspace) ScanStdlib(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	w.stdlibOpMu.Lock()
	defer w.stdlibOpMu.Unlock()

	return w.scanStdlibLocked(ctx)
}

// EnsureStdlibIndexed synchronously ensures the local AutoIt3 standard library index
// is populated for the current StdlibIncludeDir(). It is safe for concurrent calls and
// performs no disk scan when the current standard include directory is already indexed
// or does not exist locally.
func (w *Workspace) EnsureStdlibIndexed() {
	dir := w.StdlibIncludeDir()
	if dir == "" || !isExistingStdDir(dir) {
		return
	}
	canonDir := CanonicalPath(dir)

	w.stdlibMu.RLock()
	cur := w.stdlib
	w.stdlibMu.RUnlock()
	if cur != nil && cur.canonDir == canonDir {
		return
	}

	w.stdlibOpMu.Lock()
	defer w.stdlibOpMu.Unlock()

	// Re-check under stdlibOpMu to avoid redundant scans across concurrent callers.
	dir = w.StdlibIncludeDir()
	if dir == "" || !isExistingStdDir(dir) {
		return
	}
	canonDir = CanonicalPath(dir)
	w.stdlibMu.RLock()
	cur = w.stdlib
	w.stdlibMu.RUnlock()
	if cur != nil && cur.canonDir == canonDir {
		return
	}

	_ = w.scanStdlibLocked(context.Background())
}

func (w *Workspace) scanStdlibLocked(ctx context.Context) error {
	rawDir := w.StdlibIncludeDir()
	if rawDir == "" || !isExistingStdDir(rawDir) {
		w.stdlibMu.Lock()
		w.stdlib = nil
		w.stdlibMu.Unlock()
		return nil
	}

	normDir := normalizeDiskPath(rawDir)
	canonDir := CanonicalPath(normDir)

	type headerJob struct {
		absPath string
		header  string
	}

	var jobs []headerJob
	err := filepath.WalkDir(normDir, func(p string, d fs.DirEntry, walkErr error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if walkErr != nil {
			return nil
		}
		rel, relErr := filepath.Rel(normDir, p)
		if relErr != nil || rel == "." {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if isDefaultExcludedDir(name) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.EqualFold(filepath.Ext(name), ".au3") {
			return nil
		}
		if isDefaultExcludedFile(name) {
			return nil
		}
		jobs = append(jobs, headerJob{
			absPath: p,
			header:  filepath.ToSlash(rel),
		})
		return nil
	})
	if err != nil {
		return err
	}

	type fileExtract struct {
		funcs  []StdlibSymbol
		consts []StdlibSymbol
	}

	workers := max(min(runtime.NumCPU(), 4), 1)
	if len(jobs) > 0 {
		workers = min(workers, len(jobs))
	}

	results := make([]fileExtract, len(jobs))

	type indexedJob struct {
		idx int
		job headerJob
	}
	idxJobCh := make(chan indexedJob, workers*2)

	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for item := range idxJobCh {
				if ctx.Err() != nil {
					return
				}
				data, readErr := os.ReadFile(item.job.absPath)
				if readErr != nil {
					continue
				}
				uri := PathToURI(item.job.absPath)
				doc := parser.Parse(uri, string(data))
				funcs, consts := extractStdlibFileSymbols(doc, item.job.header)
				results[item.idx] = fileExtract{
					funcs:  funcs,
					consts: consts,
				}
			}
		})
	}

	for i, job := range jobs {
		select {
		case idxJobCh <- indexedJob{idx: i, job: job}:
		case <-ctx.Done():
			close(idxJobCh)
			wg.Wait()
			return ctx.Err()
		}
	}
	close(idxJobCh)
	wg.Wait()

	if err := ctx.Err(); err != nil {
		return err
	}

	funcMap := make(map[string]StdlibSymbol, len(jobs)*8)
	constMap := make(map[string]StdlibSymbol, len(jobs)*32)

	for _, res := range results {
		for _, fn := range res.funcs {
			if existing, dup := funcMap[fn.LowerName]; dup {
				if isBetterStdlibCandidate(fn, existing) {
					funcMap[fn.LowerName] = fn
				}
			} else {
				funcMap[fn.LowerName] = fn
			}
		}
		for _, c := range res.consts {
			if existing, dup := constMap[c.LowerName]; dup {
				if isBetterStdlibCandidate(c, existing) {
					constMap[c.LowerName] = c
				}
			} else {
				constMap[c.LowerName] = c
			}
		}
	}

	allFuncs := make([]StdlibSymbol, 0, len(funcMap))
	for _, fn := range funcMap {
		allFuncs = append(allFuncs, fn)
	}
	slices.SortFunc(allFuncs, func(a, b StdlibSymbol) int {
		return cmp.Compare(a.LowerName, b.LowerName)
	})

	allConsts := make([]StdlibSymbol, 0, len(constMap))
	for _, c := range constMap {
		allConsts = append(allConsts, c)
	}
	slices.SortFunc(allConsts, func(a, b StdlibSymbol) int {
		return cmp.Compare(a.LowerName, b.LowerName)
	})

	snap := &stdlibSnapshot{
		canonDir:  canonDir,
		rawDir:    normDir,
		funcs:     funcMap,
		consts:    constMap,
		allFuncs:  allFuncs,
		allConsts: allConsts,
	}

	// Only publish if StdlibIncludeDir hasn't changed out from under us.
	if CanonicalPath(normalizeDiskPath(w.StdlibIncludeDir())) != canonDir {
		return nil
	}

	w.stdlibMu.Lock()
	w.stdlib = snap
	w.stdlibMu.Unlock()
	return nil
}

// StdlibFunction looks up a public standard library function by name (case-insensitive).
func (w *Workspace) StdlibFunction(lower string) (StdlibSymbol, bool) {
	key := strings.ToLower(strings.TrimSpace(lower))
	if key == "" {
		return StdlibSymbol{}, false
	}

	w.stdlibMu.RLock()
	snap := w.stdlib
	w.stdlibMu.RUnlock()
	if snap == nil {
		return StdlibSymbol{}, false
	}
	sym, ok := snap.funcs[key]
	return sym, ok
}

// StdlibConstant looks up a public standard library global constant by name (case-insensitive).
func (w *Workspace) StdlibConstant(lower string) (StdlibSymbol, bool) {
	key := strings.ToLower(strings.TrimSpace(lower))
	if key == "" {
		return StdlibSymbol{}, false
	}

	w.stdlibMu.RLock()
	snap := w.stdlib
	w.stdlibMu.RUnlock()
	if snap == nil {
		return StdlibSymbol{}, false
	}
	sym, ok := snap.consts[key]
	return sym, ok
}

// AllStdlibFunctions returns a read-only sorted snapshot of all indexed public stdlib functions.
func (w *Workspace) AllStdlibFunctions() []StdlibSymbol {
	w.stdlibMu.RLock()
	snap := w.stdlib
	w.stdlibMu.RUnlock()
	if snap == nil {
		return nil
	}
	return snap.allFuncs
}

// AllStdlibConstants returns a read-only sorted snapshot of all indexed public stdlib constants.
func (w *Workspace) AllStdlibConstants() []StdlibSymbol {
	w.stdlibMu.RLock()
	snap := w.stdlib
	w.stdlibMu.RUnlock()
	if snap == nil {
		return nil
	}
	return snap.allConsts
}

// StdlibCounts returns the counts of indexed standard library functions and constants.
func (w *Workspace) StdlibCounts() (funcs int, consts int) {
	w.stdlibMu.RLock()
	snap := w.stdlib
	w.stdlibMu.RUnlock()
	if snap == nil {
		return 0, 0
	}
	return len(snap.allFuncs), len(snap.allConsts)
}

func extractStdlibFileSymbols(doc *parser.Document, header string) (funcs []StdlibSymbol, consts []StdlibSymbol) {
	if doc == nil {
		return nil, nil
	}

	// Build line -> inline trailing comment lookup for constants.
	// Clone extracted comment strings so the raw stdlib file buffer can be GC'd.
	inlineCommentByLine := make(map[int]string, len(doc.Comments))
	for _, c := range doc.Comments {
		if rest, ok := strings.CutPrefix(c.Text, ";"); c.Range.Start.Line == c.Range.End.Line && ok {
			if _, exists := inlineCommentByLine[c.Range.Start.Line]; !exists {
				txt := strings.TrimSpace(rest)
				if txt != "" {
					inlineCommentByLine[c.Range.Start.Line] = strings.Clone(txt)
				}
			}
		}
	}

	seenFunc := make(map[string]struct{}, len(doc.Functions))
	for _, fn := range doc.Functions {
		if fn.LowerName == "" {
			continue
		}
		// Skip internal helper functions (`__*`, `#INTERNAL_USE_ONLY#`).
		if strings.HasPrefix(fn.LowerName, "__") {
			continue
		}
		if _, dup := seenFunc[fn.LowerName]; dup {
			continue
		}
		seenFunc[fn.LowerName] = struct{}{}

		sig := formatStdlibFuncSignature(fn)
		var paramsCopy []parser.ParamDecl
		if len(fn.Params) > 0 {
			paramsCopy = make([]parser.ParamDecl, len(fn.Params))
			for i, p := range fn.Params {
				p.Name = strings.Clone(p.Name)
				p.LowerName = strings.Clone(p.LowerName)
				p.DefaultText = strings.Clone(p.DefaultText)
				paramsCopy[i] = p
			}
		}

		funcs = append(funcs, StdlibSymbol{
			Name:           strings.Clone(fn.Name),
			LowerName:      strings.Clone(fn.LowerName),
			Kind:           StdlibKindFunction,
			Header:         header,
			URI:            doc.URI,
			Range:          fn.Range,
			SelectionRange: fn.SelectionRange,
			Signature:      sig,
			Detail:         sig,
			DocComment:     strings.Clone(fn.DocComment),
			Params:         paramsCopy,
		})
	}

	src := ""
	if doc.Lines != nil {
		src = doc.Lines.Source()
	}

	seenConst := make(map[string]struct{}, len(doc.Variables))
	for _, v := range doc.Variables {
		if v.LowerName == "" || len(v.Name) <= 1 {
			continue
		}
		// Only extract top-level/global Global Const and Global Enum declarations.
		if !(v.Scope == parser.ScopeGlobal || v.FuncName == "") {
			continue
		}
		if !v.IsConst && !v.IsEnum {
			continue
		}
		// Skip internal `$__*` module-private constants.
		if strings.HasPrefix(v.LowerName, "$__") {
			continue
		}
		if _, dup := seenConst[v.LowerName]; dup {
			continue
		}
		seenConst[v.LowerName] = struct{}{}

		valExpr := extractConstValueExpr(src, v)
		var sig, detail string
		if v.IsEnum && !v.IsConst {
			if valExpr != "" {
				sig = "Global Enum " + v.Name + " = " + valExpr
				detail = "= " + valExpr
			} else {
				sig = "Global Enum " + v.Name
				detail = "Global Enum"
			}
		} else {
			if valExpr != "" {
				sig = "Global Const " + v.Name + " = " + valExpr
				detail = "= " + valExpr
			} else {
				sig = "Global Const " + v.Name
				detail = "Global Const"
			}
		}

		docComment := inlineCommentByLine[v.SelectionRange.Start.Line]

		consts = append(consts, StdlibSymbol{
			Name:           strings.Clone(v.Name),
			LowerName:      strings.Clone(v.LowerName),
			Kind:           StdlibKindConstant,
			Header:         header,
			URI:            doc.URI,
			Range:          v.Range,
			SelectionRange: v.SelectionRange,
			Signature:      sig,
			Detail:         detail,
			DocComment:     docComment,
			IsEnum:         v.IsEnum,
		})
	}

	return funcs, consts
}

func formatStdlibFuncSignature(fn parser.FuncDecl) string {
	var b strings.Builder
	if fn.Volatile {
		b.WriteString("Volatile Func ")
	} else {
		b.WriteString("Func ")
	}
	b.WriteString(fn.Name)
	b.WriteByte('(')
	for i, p := range fn.Params {
		if i > 0 {
			b.WriteString(", ")
		}
		if p.Const {
			b.WriteString("Const ")
		}
		if p.ByRef {
			b.WriteString("ByRef ")
		}
		b.WriteString(p.Name)
		if p.HasDefault && p.DefaultText != "" {
			b.WriteString(" = ")
			b.WriteString(p.DefaultText)
		}
	}
	b.WriteByte(')')
	return b.String()
}

func extractConstValueExpr(src string, v parser.VarDecl) string {
	if src == "" {
		return ""
	}
	start := v.Range.Start.Offset
	end := v.Range.End.Offset
	if start < 0 || end <= start || end > len(src) {
		return ""
	}
	seg := src[start:end]
	_, after, ok := strings.Cut(seg, "=")
	if !ok {
		return ""
	}
	val := strings.TrimSpace(after)
	if val == "" {
		return ""
	}
	// Flatten multi-line continuations into a single clean display line.
	val = strings.ReplaceAll(val, "\r\n", " ")
	val = strings.ReplaceAll(val, "\n", " ")
	val = strings.Join(strings.Fields(val), " ")
	if len(val) > 120 {
		val = val[:117] + "..."
	}
	return strings.Clone(val)
}

// isBetterStdlibCandidate determines deterministically whether candidate should replace
// existing when the same symbol is defined in multiple standard library headers.
func isBetterStdlibCandidate(cand, existing StdlibSymbol) bool {
	rc := stdlibHeaderRank(cand.LowerName, cand.Header, cand.Kind)
	re := stdlibHeaderRank(existing.LowerName, existing.Header, existing.Kind)
	if rc != re {
		return rc < re
	}
	lc := strings.ToLower(cand.Header)
	le := strings.ToLower(existing.Header)
	if lc != le {
		return lc < le
	}
	return cand.SelectionRange.Start.Line < existing.SelectionRange.Start.Line
}

// stdlibHeaderRank returns a preference score (lower is better) for header when defining
// lowerSym of kind. It strongly prefers canonical public headers (e.g. `GUIConstantsEx.au3`
// over deprecated wrapper `GUIConstants.au3`, `*Constants.au3` over umbrella `Constants.au3`
// or implementation headers for constants, and stem-matching library headers for functions).
func stdlibHeaderRank(lowerSym, header string, kind StdlibSymbolKind) int {
	lowerHeader := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(header), `\`, "/"))
	base := lowerHeader
	depthPenalty := 0
	if idx := strings.LastIndexByte(lowerHeader, '/'); idx >= 0 {
		base = lowerHeader[idx+1:]
		depthPenalty = 15
	}
	stem := strings.TrimSuffix(base, ".au3")

	score := depthPenalty

	// Penalize deprecated / umbrella wrapper headers.
	switch base {
	case "guiconstants.au3":
		score += 200
	case "constants.au3":
		score += 80
	case "apiconstants.au3":
		score += 40
	}

	isConstHeader := strings.HasSuffix(stem, "constants") || strings.HasSuffix(stem, "constantsex")

	if kind == StdlibKindConstant {
		if isConstHeader {
			score -= 25
		}
		if base == "guiconstantsex.au3" && strings.HasPrefix(lowerSym, "$gui_") {
			score -= 40
		}

		// Match symbol prefix against header stem (e.g. $color_* -> colorconstants,
		// $mb_* -> msgboxconstants, $ws_* -> windowsconstants, $bs_* -> buttonconstants).
		symNoDollar := strings.TrimPrefix(lowerSym, "$")
		prefix, _, hasUnderscore := strings.Cut(symNoDollar, "_")
		if hasUnderscore && prefix != "" {
			if strings.HasPrefix(stem, prefix) {
				score -= 30
			} else if wantHeader, ok := canonicalConstantPrefixHeader[prefix]; ok && base == wantHeader {
				score -= 35
			}
		}
		return score
	}

	// Functions belong in library headers rather than *Constants.au3 headers.
	if isConstHeader {
		score += 30
	}

	fnStem := strings.TrimPrefix(lowerSym, "_")
	if stem != "" && strings.HasPrefix(fnStem, stem) {
		score -= 35
	} else if fnPrefix, _, ok := strings.Cut(fnStem, "_"); ok && fnPrefix != "" && strings.HasPrefix(stem, fnPrefix) {
		score -= 20
	}

	return score
}

var canonicalConstantPrefixHeader = map[string]string{
	"gui":    "guiconstantsex.au3",
	"bs":     "buttonconstants.au3",
	"ws":     "windowsconstants.au3",
	"wm":     "windowsconstants.au3",
	"mb":     "msgboxconstants.au3",
	"id":     "msgboxconstants.au3",
	"es":     "editconstants.au3",
	"em":     "editconstants.au3",
	"ss":     "staticconstants.au3",
	"cbs":    "comboconstants.au3",
	"cb":     "comboconstants.au3",
	"lbs":    "listboxconstants.au3",
	"lb":     "listboxconstants.au3",
	"lvs":    "listviewconstants.au3",
	"lvm":    "listviewconstants.au3",
	"tvs":    "treeviewconstants.au3",
	"tvm":    "treeviewconstants.au3",
	"tcs":    "tabconstants.au3",
	"tcm":    "tabconstants.au3",
	"pbs":    "progressconstants.au3",
	"tbs":    "sliderconstants.au3",
	"uds":    "updownconstants.au3",
	"dts":    "datetimeconstants.au3",
	"sb":     "statusbarconstants.au3",
	"str":    "stringconstants.au3",
	"se":     "stringconstants.au3",
	"fo":     "fileconstants.au3",
	"fc":     "fileconstants.au3",
	"flta":   "fileconstants.au3",
	"dir":    "dirconstants.au3",
	"inet":   "inetconstants.au3",
	"tray":   "trayconstants.au3",
	"color":  "colorconstants.au3",
	"opt":    "autoitconstants.au3",
	"ubound": "autoitconstants.au3",
	"stdin":  "autoitconstants.au3",
	"stdout": "autoitconstants.au3",
	"stderr": "autoitconstants.au3",
	"stdio":  "autoitconstants.au3",
	"run":    "autoitconstants.au3",
	"send":   "autoitconstants.au3",
	"sd":     "autoitconstants.au3",
	"mouse":  "autoitconstants.au3",
	"win":    "autoitconstants.au3",
	"tip":    "autoitconstants.au3",
	"dlg":    "autoitconstants.au3",
}
