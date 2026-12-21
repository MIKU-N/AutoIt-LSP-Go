package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/lexer"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/parser"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/protocol"
)

// DefaultMaxFiles is the default upper bound on `.au3` files indexed by ScanWorkspace.
const DefaultMaxFiles = 2000

const (
	defaultIncludeDepth = 8
	maxIncludeDepth     = 16
)

var errMaxFilesReached = errors.New("workspace max files limit reached")

// Config controls workspace scanning, include resolution, and sibling entry-point discovery.
type Config struct {
	Roots                 []string
	StdIncludeDir         string
	IncludePaths          []string
	EntryPoints           []string
	MaxFiles              int
	ExcludeGlobs          []string
	EnableBackgroundIndex bool
}

// SymbolEntry represents an indexed function or variable declaration for O(1) lookups
// and workspace/symbol search.
type SymbolEntry struct {
	URI            protocol.DocumentURI
	Name           string
	LowerName      string
	Kind           protocol.SymbolKind
	Range          lexer.Range
	SelectionRange lexer.Range
	ContainerName  string
	FuncName       string
	Scope          parser.VarScope
	Func           *parser.FuncDecl
	Var            *parser.VarDecl
}

// RefEntry represents an indexed non-declaration symbol reference for Find References and Rename.
type RefEntry struct {
	URI       protocol.DocumentURI
	Name      string
	LowerName string
	Kind      parser.RefKind
	FuncName  string
	Range     lexer.Range
}

type openDocument struct {
	uri     protocol.DocumentURI
	version int
	text    string
	doc     *parser.Document
}

type resolvedTarget struct {
	key  string
	path string
}

type indexedDoc struct {
	key               string
	doc               *parser.Document
	funcKeys          []string
	varKeys           []string
	refKeys           []string
	resolvedAtVersion uint64
	resolvedTargets   []resolvedTarget
	hasUnresolvedInc  bool
}

// Workspace is the thread-safe central repository of parsed AutoIt3 documents,
// open-document editor overlays, O(1) inverted symbol/reference indices,
// and the bidirectional `#include` dependency graph.
type Workspace struct {
	// Lock hierarchy: docOpMu -> mu (never nested with graph.mu).
	// Disk I/O, os.Stat, and parser.Parse are never executed while holding mu.
	docOpMu sync.Mutex
	mu      sync.RWMutex

	cfg                Config
	includeDirsVersion uint64

	docs      map[string]*indexedDoc
	openDocs  map[string]*openDocument
	funcIndex map[string]map[string][]SymbolEntry
	varIndex  map[string]map[string][]SymbolEntry
	refIndex  map[string]map[string][]RefEntry

	graph *IncludeGraph

	stdlibOpMu sync.Mutex
	stdlibMu   sync.RWMutex
	stdlib     *stdlibSnapshot
}

// NewWorkspace creates a new Workspace configured with cfg.
// A MaxFiles value of 0 disables the file cap; negative values default to DefaultMaxFiles (2000).
func NewWorkspace(cfg Config) *Workspace {
	normCfg := normalizeConfig(cfg)
	return &Workspace{
		cfg:                normCfg,
		includeDirsVersion: 1,
		docs:               make(map[string]*indexedDoc),
		openDocs:           make(map[string]*openDocument),
		funcIndex:          make(map[string]map[string][]SymbolEntry),
		varIndex:           make(map[string]map[string][]SymbolEntry),
		refIndex:           make(map[string]map[string][]RefEntry),
		graph:              NewIncludeGraph(),
	}
}

// UpdateConfig replaces the workspace configuration in a thread-safe manner.
// If IncludePaths changed, cached include resolutions are invalidated so subsequent
// EnsureIncludedIndexed and ScopedDocuments calls re-resolve against the new paths.
func (w *Workspace) UpdateConfig(cfg Config) {
	norm := normalizeConfig(cfg)

	w.mu.Lock()
	defer w.mu.Unlock()

	if !stringSlicesEqual(w.cfg.IncludePaths, norm.IncludePaths) ||
		CanonicalPath(w.cfg.StdIncludeDir) != CanonicalPath(norm.StdIncludeDir) {
		w.includeDirsVersion++
	}
	w.cfg = norm
}

// Config returns a defensive copy of the current workspace configuration.
func (w *Workspace) Config() Config {
	w.mu.RLock()
	defer w.mu.RUnlock()

	return cloneConfig(w.cfg)
}

// Graph returns the workspace's bidirectional IncludeGraph.
func (w *Workspace) Graph() *IncludeGraph {
	return w.graph
}

// OpenDocument registers or updates an open editor buffer in the workspace overlay,
// parses it immediately, updates the inverted indices and include graph, and returns the AST.
func (w *Workspace) OpenDocument(uri protocol.DocumentURI, version int, text string) *parser.Document {
	w.docOpMu.Lock()
	defer w.docOpMu.Unlock()

	return w.commitOpenDocument(uri, version, text)
}

// ChangeDocument replaces the full text of an open editor buffer and re-indexes it.
func (w *Workspace) ChangeDocument(uri protocol.DocumentURI, version int, text string) *parser.Document {
	w.docOpMu.Lock()
	defer w.docOpMu.Unlock()

	return w.commitOpenDocument(uri, version, text)
}

// ApplyContentChanges applies LSP full-text and/or incremental UTF-16 range edits
// sequentially to an open document, re-parses it, updates indices and the include graph,
// and returns the new AST.
func (w *Workspace) ApplyContentChanges(uri protocol.DocumentURI, version int, changes []protocol.TextDocumentContentChangeEvent) (*parser.Document, error) {
	w.docOpMu.Lock()
	defer w.docOpMu.Unlock()

	key := CanonicalURI(uri)
	if key == "" {
		return nil, fmt.Errorf("empty document URI")
	}

	w.mu.RLock()
	od, isOpen := w.openDocs[key]
	var text string
	var displayURI protocol.DocumentURI
	var lines *lexer.LineIndex
	var existingDoc *parser.Document
	if isOpen {
		text = od.text
		displayURI = od.uri
		existingDoc = od.doc
		if od.doc != nil && od.doc.Lines != nil && od.doc.Lines.Source() == text {
			lines = od.doc.Lines
		}
	}
	w.mu.RUnlock()

	if !isOpen {
		if len(changes) == 0 || changes[0].Range != nil {
			return nil, fmt.Errorf("document not open: %s", uri)
		}
		displayURI = uri
		text = ""
	}

	if isOpen && len(changes) == 0 {
		w.mu.Lock()
		if cur, ok := w.openDocs[key]; ok {
			cur.version = version
		}
		w.mu.Unlock()
		return existingDoc, nil
	}

	for _, ch := range changes {
		if ch.Range == nil {
			text = ch.Text
			lines = nil
			continue
		}

		r := ch.Range
		if r.Start.Line < 0 || r.Start.Character < 0 || r.End.Line < 0 || r.End.Character < 0 {
			return nil, fmt.Errorf("invalid negative change range: %+v", *r)
		}
		if r.Start.Line > r.End.Line || (r.Start.Line == r.End.Line && r.Start.Character > r.End.Character) {
			return nil, fmt.Errorf("invalid inverted change range: %+v", *r)
		}

		if lines == nil {
			lines = lexer.NewLineIndex(text)
		}
		startOff := lines.OffsetAt(r.Start.Line, r.Start.Character)
		endOff := lines.OffsetAt(r.End.Line, r.End.Character)
		if startOff > endOff {
			return nil, fmt.Errorf("invalid change offsets: start %d > end %d", startOff, endOff)
		}

		text = text[:startOff] + ch.Text + text[endOff:]
		lines = nil
	}

	if displayURI == "" {
		displayURI = uri
	}
	return w.commitOpenDocument(displayURI, version, text), nil
}

// CloseDocument removes uri from the open-document overlay. If the underlying file still
// lives inside the configured workspace roots and exists on disk, its on-disk version is
// restored into the index; otherwise it is removed from the index and include graph.
func (w *Workspace) CloseDocument(uri protocol.DocumentURI) {
	w.docOpMu.Lock()
	defer w.docOpMu.Unlock()

	key := CanonicalURI(uri)
	if key == "" {
		return
	}

	w.mu.Lock()
	delete(w.openDocs, key)
	roots := cloneStrings(w.cfg.Roots)
	w.mu.Unlock()

	filePath := URIToPath(uri)
	if filePath != "" && isPathUnderAnyRoot(filePath, roots) {
		if _, err := w.indexFileFromDisk(filePath, false); err == nil {
			return
		}
	}

	w.mu.Lock()
	w.removeDocLocked(key)
	w.mu.Unlock()
	w.graph.Remove(key)
}

// IsOpen reports whether uri currently has an active open-document overlay.
func (w *Workspace) IsOpen(uri protocol.DocumentURI) bool {
	key := CanonicalURI(uri)
	if key == "" {
		return false
	}

	w.mu.RLock()
	_, ok := w.openDocs[key]
	w.mu.RUnlock()
	return ok
}

// OpenURIs returns the display URIs of all currently open documents in deterministic order.
func (w *Workspace) OpenURIs() []protocol.DocumentURI {
	w.mu.RLock()
	defer w.mu.RUnlock()

	if len(w.openDocs) == 0 {
		return nil
	}
	keys := make([]string, 0, len(w.openDocs))
	for k := range w.openDocs {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := make([]protocol.DocumentURI, 0, len(keys))
	for _, k := range keys {
		out = append(out, w.openDocs[k].uri)
	}
	return out
}

// GetDocument returns the indexed AST for uri (preferring the open-document overlay if open).
func (w *Workspace) GetDocument(uri protocol.DocumentURI) (*parser.Document, bool) {
	key := CanonicalURI(uri)
	if key == "" {
		return nil, false
	}

	w.mu.RLock()
	defer w.mu.RUnlock()

	if od, ok := w.openDocs[key]; ok && od.doc != nil {
		return od.doc, true
	}
	if rec, ok := w.docs[key]; ok && rec.doc != nil {
		return rec.doc, true
	}
	return nil, false
}

// GetDocumentByPath returns the indexed AST for a local filesystem path.
func (w *Workspace) GetDocumentByPath(path string) (*parser.Document, bool) {
	if strings.TrimSpace(path) == "" {
		return nil, false
	}
	return w.GetDocument(PathToURI(path))
}

// GetSource returns the current source text and version for an open document.
func (w *Workspace) GetSource(uri protocol.DocumentURI) (string, int, bool) {
	key := CanonicalURI(uri)
	if key == "" {
		return "", 0, false
	}

	w.mu.RLock()
	defer w.mu.RUnlock()

	od, ok := w.openDocs[key]
	if !ok {
		return "", 0, false
	}
	return od.text, od.version, true
}

// DocumentCount returns the total number of indexed documents currently held in the workspace.
func (w *Workspace) DocumentCount() int {
	w.mu.RLock()
	n := len(w.docs)
	w.mu.RUnlock()
	return n
}

// IndexFile reads a file directly from disk via os.ReadFile, parses it with parser.Parse,
// and updates the inverted symbol/reference indices and IncludeGraph.
// If the file is currently open in the editor overlay, the open buffer is preserved
// and returned without being overwritten.
func (w *Workspace) IndexFile(path string) (*parser.Document, error) {
	return w.indexFileFromDisk(path, true)
}

// RemoveFile removes a deleted disk file from the workspace index and include graph.
// If the document is currently open in the editor overlay, the open buffer is preserved
// until CloseDocument is called.
func (w *Workspace) RemoveFile(path string) {
	absPath := normalizeDiskPath(path)
	if absPath == "" {
		return
	}
	w.RemoveURI(PathToURI(absPath))
}

// RemoveURI removes a deleted resource URI from the workspace index and include graph
// unless it is currently held open in the editor overlay.
func (w *Workspace) RemoveURI(uri protocol.DocumentURI) {
	key := CanonicalURI(uri)
	if key == "" {
		return
	}

	removed := false
	w.mu.Lock()
	if _, open := w.openDocs[key]; !open {
		w.removeDocLocked(key)
		removed = true
	}
	w.mu.Unlock()

	if removed {
		w.graph.Remove(key)
	}
}

// EnsureIncludedIndexed lazily resolves and indexes external `#include` targets
// (such as stdlib `<Array.au3>`, `<WinAPI.au3>`, or UDFs outside workspace roots)
// up to maxDepth hops starting from uri. If maxDepth <= 0, a default depth of 8 is used.
func (w *Workspace) EnsureIncludedIndexed(uri protocol.DocumentURI, maxDepth int) {
	startKey := CanonicalURI(uri)
	if startKey == "" {
		return
	}
	if maxDepth <= 0 {
		maxDepth = defaultIncludeDepth
	}
	if maxDepth > maxIncludeDepth {
		maxDepth = maxIncludeDepth
	}

	includeDirs, incVer := w.effectiveIncludeDirsAndVersion()

	type queueItem struct {
		key   string
		depth int
	}

	visited := map[string]struct{}{
		startKey: {},
	}
	queue := []queueItem{{key: startKey, depth: 0}}

	for head := 0; head < len(queue); head++ {
		item := queue[head]
		if item.depth >= maxDepth {
			continue
		}

		w.mu.RLock()
		rec := w.docs[item.key]
		if rec == nil || rec.doc == nil {
			w.mu.RUnlock()
			continue
		}
		doc := rec.doc
		resolvedVer := rec.resolvedAtVersion
		hasUnresolved := rec.hasUnresolvedInc
		targets := make([]resolvedTarget, len(rec.resolvedTargets))
		copy(targets, rec.resolvedTargets)
		w.mu.RUnlock()

		// Re-resolve when IncludePaths changed or when a previously missing include may now exist.
		if len(doc.Includes) > 0 && (resolvedVer != incVer || hasUnresolved) {
			fromFile := URIToPath(doc.URI)
			newTargets, stillUnresolved := resolveDocIncludes(fromFile, doc, includeDirs)
			targetKeys := extractTargetKeys(newTargets)

			updated := false
			w.mu.Lock()
			if w.docs[item.key] == rec {
				rec.resolvedAtVersion = incVer
				rec.resolvedTargets = newTargets
				rec.hasUnresolvedInc = stillUnresolved
				updated = true
			}
			w.mu.Unlock()

			if updated {
				w.graph.Update(item.key, targetKeys)
				targets = newTargets
			}
		}

		for _, t := range targets {
			if t.key == "" {
				continue
			}
			if _, seen := visited[t.key]; seen {
				continue
			}
			visited[t.key] = struct{}{}

			if !w.hasDocument(t.key) {
				targetPath := t.path
				if targetPath == "" {
					targetPath = URIToPath(t.key)
				}
				if targetPath != "" {
					_, _ = w.IndexFile(targetPath)
				}
			}

			queue = append(queue, queueItem{
				key:   t.key,
				depth: item.depth + 1,
			})
		}
	}
}

// ScanWorkspace walks all configured workspace Roots using a bounded worker pool
// (`min(runtime.NumCPU(), 4)`), indexing `.au3` files up to `Config.MaxFiles` (0 disables
// the limit) while skipping default excluded directories/files (`.git`, `node_modules`,
// `BackUp`, `_old*.au3`, `.a3x`, `dist`, `build`), root `.gitignore` patterns, and
// `Config.ExcludeGlobs`.
//
// Walking stops immediately once MaxFiles is reached or ctx is cancelled. Open editor
// buffers are never overwritten by disk scans.
func (w *Workspace) ScanWorkspace(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	cfg := w.Config()
	if len(cfg.Roots) == 0 {
		return nil
	}
	maxFiles := cfg.MaxFiles
	if maxFiles < 0 {
		maxFiles = DefaultMaxFiles
	}

	workers := min(runtime.NumCPU(), 4)
	if workers < 1 {
		workers = 1
	}

	scanCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	pathsCh := make(chan string, workers*4)

	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			for p := range pathsCh {
				if scanCtx.Err() != nil {
					return
				}
				_, _ = w.IndexFile(p)
			}
		}()
	}

	seen := make(map[string]struct{})
	queued := 0
	var walkErr error

	for _, rawRoot := range cfg.Roots {
		if scanCtx.Err() != nil {
			walkErr = scanCtx.Err()
			break
		}
		root := normalizeDiskPath(rawRoot)
		if root == "" {
			continue
		}
		info, err := os.Stat(root)
		if err != nil || !info.IsDir() {
			continue
		}

		ignoreRules := loadGitIgnore(root)

		err = filepath.WalkDir(root, func(p string, d fs.DirEntry, entryErr error) error {
			if scanCtx.Err() != nil {
				return scanCtx.Err()
			}
			if entryErr != nil {
				return nil
			}

			rel, relErr := filepath.Rel(root, p)
			if relErr != nil {
				return nil
			}
			if rel == "." {
				return nil
			}
			relSlash := filepath.ToSlash(rel)
			name := d.Name()

			if d.IsDir() {
				if isDefaultExcludedDir(name) ||
					matchesAnyGlob(cfg.ExcludeGlobs, relSlash, name, true) ||
					ignoreRules.matches(relSlash, true) {
					return filepath.SkipDir
				}
				return nil
			}

			// Only index `.au3` files (automatically skips `.a3x` and non-AutoIt files).
			if !strings.EqualFold(filepath.Ext(name), ".au3") {
				return nil
			}
			if isDefaultExcludedFile(name) ||
				matchesAnyGlob(cfg.ExcludeGlobs, relSlash, name, false) ||
				ignoreRules.matches(relSlash, false) {
				return nil
			}

			canonPath := CanonicalPath(p)
			if _, dup := seen[canonPath]; dup {
				return nil
			}
			seen[canonPath] = struct{}{}

			if maxFiles > 0 && queued >= maxFiles {
				return errMaxFilesReached
			}
			queued++

			// Skip dispatching disk reads for already-open buffers while respecting MaxFiles.
			if !w.IsOpen(PathToURI(p)) {
				select {
				case pathsCh <- p:
				case <-scanCtx.Done():
					return scanCtx.Err()
				}
			}

			if maxFiles > 0 && queued >= maxFiles {
				return errMaxFilesReached
			}
			return nil
		})

		if errors.Is(err, errMaxFilesReached) {
			break
		}
		if err != nil && scanCtx.Err() != nil {
			walkErr = scanCtx.Err()
			break
		}
	}

	close(pathsCh)
	wg.Wait()

	if walkErr != nil {
		return walkErr
	}
	return ctx.Err()
}

// FindFunctions returns all indexed Func declarations matching lowerName (case-insensitive)
// in O(1) index lookup time.
func (w *Workspace) FindFunctions(lowerName string) []SymbolEntry {
	key := strings.ToLower(strings.TrimSpace(lowerName))
	if key == "" {
		return nil
	}

	w.mu.RLock()
	defer w.mu.RUnlock()

	return collectSymbolEntries(w.funcIndex[key])
}

// FindVariables returns all indexed variable declarations matching lowerName (case-insensitive)
// in O(1) index lookup time.
func (w *Workspace) FindVariables(lowerName string) []SymbolEntry {
	key := strings.ToLower(strings.TrimSpace(lowerName))
	if key == "" {
		return nil
	}

	w.mu.RLock()
	defer w.mu.RUnlock()

	return collectSymbolEntries(w.varIndex[key])
}

// FindReferences returns all indexed non-declaration symbol references matching lowerName
// (case-insensitive) and kind in O(1) index lookup time. If kind < 0, references of all
// kinds matching lowerName are returned.
func (w *Workspace) FindReferences(lowerName string, kind parser.RefKind) []RefEntry {
	key := strings.ToLower(strings.TrimSpace(lowerName))
	if key == "" {
		return nil
	}

	w.mu.RLock()
	defer w.mu.RUnlock()

	byURI := w.refIndex[key]
	if len(byURI) == 0 {
		return nil
	}

	uriKeys := make([]string, 0, len(byURI))
	for uk := range byURI {
		uriKeys = append(uriKeys, uk)
	}
	sort.Strings(uriKeys)

	var out []RefEntry
	for _, uk := range uriKeys {
		for _, entry := range byURI[uk] {
			if kind < 0 || entry.Kind == kind {
				out = append(out, entry)
			}
		}
	}
	return out
}

// SearchWorkspaceSymbols searches indexed functions and script-level/global variables
// matching query (case-insensitive exact, prefix, substring, or subsequence match),
// returning up to limit ranked results (unlimited when limit <= 0).
func (w *Workspace) SearchWorkspaceSymbols(query string, limit int) []SymbolEntry {
	q := strings.ToLower(strings.TrimSpace(query))

	type scoredSymbol struct {
		score int
		isVar int
		entry SymbolEntry
	}

	w.mu.RLock()
	var matches []scoredSymbol

	for _, byURI := range w.funcIndex {
		for _, entries := range byURI {
			for _, e := range entries {
				score, ok := matchSymbolQuery(q, e.LowerName, false)
				if !ok {
					continue
				}
				matches = append(matches, scoredSymbol{score: score, isVar: 0, entry: e})
			}
		}
	}

	for _, byURI := range w.varIndex {
		for _, entries := range byURI {
			for _, e := range entries {
				// Include global and script-level variables; omit function-local scratch variables.
				if e.FuncName != "" && e.Scope != parser.ScopeGlobal && e.Scope != parser.ScopeImplicitGlobal {
					continue
				}
				score, ok := matchSymbolQuery(q, e.LowerName, true)
				if !ok {
					continue
				}
				matches = append(matches, scoredSymbol{score: score, isVar: 1, entry: e})
			}
		}
	}
	w.mu.RUnlock()

	sort.Slice(matches, func(i, j int) bool {
		a, b := matches[i], matches[j]
		if a.score != b.score {
			return a.score < b.score
		}
		if a.isVar != b.isVar {
			return a.isVar < b.isVar
		}
		if a.entry.LowerName != b.entry.LowerName {
			return a.entry.LowerName < b.entry.LowerName
		}
		if a.entry.URI != b.entry.URI {
			return a.entry.URI < b.entry.URI
		}
		return a.entry.Range.Start.Line < b.entry.Range.Start.Line
	})

	if limit > 0 && len(matches) > limit {
		matches = matches[:limit]
	}

	out := make([]SymbolEntry, len(matches))
	for i := range matches {
		out[i] = matches[i].entry
	}
	return out
}

// ScopedDocuments ensures external includes reachable from uri are indexed, then returns
// the parsed Documents in uri's downward include closure (with uri's own document first)
// and sibling documents included via shared entry scripts.
func (w *Workspace) ScopedDocuments(uri protocol.DocumentURI) (downward []*parser.Document, siblings []*parser.Document) {
	key := CanonicalURI(uri)
	if key == "" {
		return nil, nil
	}

	w.EnsureIncludedIndexed(uri, defaultIncludeDepth)

	w.mu.RLock()
	entryPoints := cloneStrings(w.cfg.EntryPoints)
	w.mu.RUnlock()

	downSet, sibSet := w.graph.RelatedFiles(key, entryPoints)

	// Lazily index any sibling external includes (e.g. an external `#include <...>` pulled in
	// by a sibling module) that are in the graph but not yet loaded into memory.
	indexedSibling := false
	for k := range sibSet {
		if !w.hasDocument(k) {
			if p := w.resolvePathForKey(k); p != "" {
				if _, err := w.IndexFile(p); err == nil {
					w.EnsureIncludedIndexed(k, defaultIncludeDepth)
					indexedSibling = true
				}
			}
		}
	}
	if indexedSibling {
		downSet, sibSet = w.graph.RelatedFiles(key, entryPoints)
	}

	w.mu.RLock()
	defer w.mu.RUnlock()

	// Always place the queried document first in downward when available.
	if selfDoc := w.getDocLocked(key); selfDoc != nil {
		downward = append(downward, selfDoc)
	}

	downKeys := make([]string, 0, len(downSet))
	for k := range downSet {
		if k == key {
			continue
		}
		downKeys = append(downKeys, k)
	}
	sort.Strings(downKeys)
	for _, k := range downKeys {
		if doc := w.getDocLocked(k); doc != nil {
			downward = append(downward, doc)
		}
	}

	sibKeys := make([]string, 0, len(sibSet))
	for k := range sibSet {
		sibKeys = append(sibKeys, k)
	}
	sort.Strings(sibKeys)
	for _, k := range sibKeys {
		if doc := w.getDocLocked(k); doc != nil {
			siblings = append(siblings, doc)
		}
	}

	return downward, siblings
}

// MapKeysFor collects distinct AutoIt3 Map keys observed for lowerMapName across the
// current document and its downward/sibling include scope, respecting local variable shadowing.
func (w *Workspace) MapKeysFor(uri protocol.DocumentURI, lowerMapName, funcName string) []string {
	targetMap := strings.ToLower(strings.TrimSpace(lowerMapName))
	if targetMap == "" {
		return nil
	}
	if targetMap[0] != '$' {
		targetMap = "$" + targetMap
	}
	targetFunc := strings.ToLower(strings.TrimSpace(funcName))

	downward, siblings := w.ScopedDocuments(uri)
	if len(downward) == 0 && len(siblings) == 0 {
		return nil
	}

	keySet := make(map[string]struct{})

	// Check if targetMap is strictly local/parameter to targetFunc in the current document.
	currentKey := CanonicalURI(uri)
	if targetFunc != "" && len(downward) > 0 && CanonicalURI(downward[0].URI) == currentKey {
		curDoc := downward[0]
		if hasLocalVarDecl(curDoc, targetMap, targetFunc) {
			for _, ma := range curDoc.MapAccesses {
				if ma.LowerMapName == targetMap && ma.FuncName == targetFunc && ma.Key != "" {
					keySet[ma.Key] = struct{}{}
				}
			}
			return sortedKeys(keySet)
		}
	}

	collectDocKeys := func(doc *parser.Document) {
		if doc == nil || len(doc.MapAccesses) == 0 {
			return
		}
		// Track which functions in this doc declare a shadowing local/param variable with targetMap.
		shadowedFuncs := make(map[string]bool)
		for _, v := range doc.Variables {
			if v.LowerName == targetMap && v.FuncName != "" &&
				(v.Scope == parser.ScopeLocal || v.Scope == parser.ScopeParam || v.Scope == parser.ScopeImplicitLocal) {
				shadowedFuncs[v.FuncName] = true
			}
		}

		for _, ma := range doc.MapAccesses {
			if ma.LowerMapName != targetMap || ma.Key == "" {
				continue
			}
			if ma.FuncName != "" && shadowedFuncs[ma.FuncName] {
				continue
			}
			keySet[ma.Key] = struct{}{}
		}
	}

	for _, doc := range downward {
		collectDocKeys(doc)
	}
	for _, doc := range siblings {
		collectDocKeys(doc)
	}

	return sortedKeys(keySet)
}

// ResolveIncludeURI resolves an IncludeStmt relative to fromURI using EffectiveIncludeDirs
// and returns the resolved target as a DocumentURI.
func (w *Workspace) ResolveIncludeURI(fromURI protocol.DocumentURI, inc parser.IncludeStmt) (protocol.DocumentURI, bool) {
	fromFile := URIToPath(fromURI)
	includeDirs := w.EffectiveIncludeDirs()
	targetPath, ok := ResolveInclude(fromFile, inc, includeDirs, nil)
	if !ok {
		return "", false
	}
	return PathToURI(targetPath), true
}

// EffectiveIncludeDirs returns the deduplicated list of library include search directories
// in AutoIt3's official search order: Windows registry StdIncludeDir, Windows registry
// UserIncludeDirs (HKCU), and configured Config.IncludePaths.
func (w *Workspace) EffectiveIncludeDirs() []string {
	dirs, _ := w.effectiveIncludeDirsAndVersion()
	return dirs
}

func (w *Workspace) effectiveIncludeDirsAndVersion() ([]string, uint64) {
	install := DetectAutoItInstall()

	w.mu.RLock()
	cfgStdDir := strings.TrimSpace(w.cfg.StdIncludeDir)
	cfgPaths := cloneStrings(w.cfg.IncludePaths)
	ver := w.includeDirsVersion
	w.mu.RUnlock()

	totalCap := len(cfgPaths) + len(install.UserIncludeDirs) + 2
	dirs := make([]string, 0, totalCap)
	seen := make(map[string]struct{}, totalCap)

	add := func(d string) {
		d = strings.TrimSpace(d)
		if d == "" {
			return
		}
		k := CanonicalPath(d)
		if _, dup := seen[k]; dup {
			return
		}
		seen[k] = struct{}{}
		dirs = append(dirs, d)
	}

	add(cfgStdDir)
	add(install.StdIncludeDir)
	for _, d := range install.UserIncludeDirs {
		add(d)
	}
	for _, d := range cfgPaths {
		add(d)
	}

	return dirs, ver
}

func (w *Workspace) commitOpenDocument(uri protocol.DocumentURI, version int, text string) *parser.Document {
	key := CanonicalURI(uri)
	doc := parser.Parse(uri, text)
	if key == "" {
		return doc
	}

	includeDirs, incVer := w.effectiveIncludeDirsAndVersion()
	fromFile := URIToPath(uri)
	targets, hasUnresolved := resolveDocIncludes(fromFile, doc, includeDirs)
	targetKeys := extractTargetKeys(targets)

	rec := buildIndexedDoc(key, doc, incVer, targets, hasUnresolved)

	w.mu.Lock()
	w.openDocs[key] = &openDocument{
		uri:     uri,
		version: version,
		text:    text,
		doc:     doc,
	}
	w.putDocLocked(rec)
	w.mu.Unlock()

	w.graph.Update(key, targetKeys)
	return doc
}

func (w *Workspace) indexFileFromDisk(filePath string, preserveOpen bool) (*parser.Document, error) {
	absPath := normalizeDiskPath(filePath)
	if absPath == "" {
		return nil, fmt.Errorf("empty file path")
	}

	uri := PathToURI(absPath)
	key := CanonicalURI(uri)

	if preserveOpen {
		w.mu.RLock()
		if od, open := w.openDocs[key]; open && od.doc != nil {
			doc := od.doc
			w.mu.RUnlock()
			return doc, nil
		}
		w.mu.RUnlock()
	}

	data, err := os.ReadFile(absPath)
	if err != nil {
		return nil, err
	}

	doc := parser.Parse(uri, string(data))
	includeDirs, incVer := w.effectiveIncludeDirsAndVersion()
	targets, hasUnresolved := resolveDocIncludes(absPath, doc, includeDirs)
	targetKeys := extractTargetKeys(targets)

	rec := buildIndexedDoc(key, doc, incVer, targets, hasUnresolved)

	w.mu.Lock()
	if preserveOpen {
		if od, open := w.openDocs[key]; open && od.doc != nil {
			openDoc := od.doc
			w.mu.Unlock()
			return openDoc, nil
		}
	}
	w.putDocLocked(rec)
	w.mu.Unlock()

	w.graph.Update(key, targetKeys)
	return doc, nil
}

func (w *Workspace) hasDocument(key string) bool {
	w.mu.RLock()
	_, ok := w.docs[key]
	w.mu.RUnlock()
	return ok
}

func (w *Workspace) resolvePathForKey(key string) string {
	importers := w.graph.ImportedBy(key)
	if len(importers) > 0 {
		w.mu.RLock()
		for _, imp := range importers {
			if rec := w.docs[imp]; rec != nil {
				for _, t := range rec.resolvedTargets {
					if t.key == key && t.path != "" {
						p := t.path
						w.mu.RUnlock()
						return p
					}
				}
			}
		}
		w.mu.RUnlock()
	}
	return URIToPath(key)
}

func (w *Workspace) getDocLocked(key string) *parser.Document {
	if od, ok := w.openDocs[key]; ok && od.doc != nil {
		return od.doc
	}
	if rec, ok := w.docs[key]; ok && rec.doc != nil {
		return rec.doc
	}
	return nil
}

func (w *Workspace) putDocLocked(rec *indexedDoc) {
	if old := w.docs[rec.key]; old != nil {
		w.removeIndexEntriesLocked(old)
	}
	w.docs[rec.key] = rec
	w.addIndexEntriesLocked(rec)
}

func (w *Workspace) removeDocLocked(key string) {
	if old := w.docs[key]; old != nil {
		w.removeIndexEntriesLocked(old)
		delete(w.docs, key)
	}
}

func (w *Workspace) addIndexEntriesLocked(rec *indexedDoc) {
	doc := rec.doc
	if doc == nil {
		return
	}

	funcDisplay := make(map[string]string, len(doc.Functions))
	for i := range doc.Functions {
		fn := &doc.Functions[i]
		if fn.LowerName == "" {
			continue
		}
		funcDisplay[fn.LowerName] = fn.Name

		entry := SymbolEntry{
			URI:            doc.URI,
			Name:           fn.Name,
			LowerName:      fn.LowerName,
			Kind:           protocol.SymbolKindFunction,
			Range:          fn.Range,
			SelectionRange: fn.SelectionRange,
			Func:           fn,
		}
		byURI := w.funcIndex[fn.LowerName]
		if byURI == nil {
			byURI = make(map[string][]SymbolEntry)
			w.funcIndex[fn.LowerName] = byURI
		}
		byURI[rec.key] = append(byURI[rec.key], entry)
	}

	for i := range doc.Variables {
		v := &doc.Variables[i]
		if v.LowerName == "" {
			continue
		}
		kind := protocol.SymbolKindVariable
		if v.IsConst {
			kind = protocol.SymbolKindConstant
		}
		container := ""
		if v.FuncName != "" {
			container = funcDisplay[v.FuncName]
			if container == "" {
				container = v.FuncName
			}
		}

		entry := SymbolEntry{
			URI:            doc.URI,
			Name:           v.Name,
			LowerName:      v.LowerName,
			Kind:           kind,
			Range:          v.Range,
			SelectionRange: v.SelectionRange,
			ContainerName:  container,
			FuncName:       v.FuncName,
			Scope:          v.Scope,
			Var:            v,
		}
		byURI := w.varIndex[v.LowerName]
		if byURI == nil {
			byURI = make(map[string][]SymbolEntry)
			w.varIndex[v.LowerName] = byURI
		}
		byURI[rec.key] = append(byURI[rec.key], entry)
	}

	for i := range doc.References {
		ref := doc.References[i]
		if ref.LowerName == "" {
			continue
		}
		entry := RefEntry{
			URI:       doc.URI,
			Name:      ref.Name,
			LowerName: ref.LowerName,
			Kind:      ref.Kind,
			FuncName:  ref.FuncName,
			Range:     ref.Range,
		}
		byURI := w.refIndex[ref.LowerName]
		if byURI == nil {
			byURI = make(map[string][]RefEntry)
			w.refIndex[ref.LowerName] = byURI
		}
		byURI[rec.key] = append(byURI[rec.key], entry)
	}
}

func (w *Workspace) removeIndexEntriesLocked(old *indexedDoc) {
	for _, fnKey := range old.funcKeys {
		if byURI := w.funcIndex[fnKey]; byURI != nil {
			delete(byURI, old.key)
			if len(byURI) == 0 {
				delete(w.funcIndex, fnKey)
			}
		}
	}
	for _, varKey := range old.varKeys {
		if byURI := w.varIndex[varKey]; byURI != nil {
			delete(byURI, old.key)
			if len(byURI) == 0 {
				delete(w.varIndex, varKey)
			}
		}
	}
	for _, refKey := range old.refKeys {
		if byURI := w.refIndex[refKey]; byURI != nil {
			delete(byURI, old.key)
			if len(byURI) == 0 {
				delete(w.refIndex, refKey)
			}
		}
	}
}

func buildIndexedDoc(key string, doc *parser.Document, incVer uint64, targets []resolvedTarget, hasUnresolved bool) *indexedDoc {
	funcSeen := make(map[string]struct{}, len(doc.Functions))
	funcKeys := make([]string, 0, len(doc.Functions))
	for i := range doc.Functions {
		k := doc.Functions[i].LowerName
		if k == "" {
			continue
		}
		if _, dup := funcSeen[k]; !dup {
			funcSeen[k] = struct{}{}
			funcKeys = append(funcKeys, k)
		}
	}

	varSeen := make(map[string]struct{}, len(doc.Variables))
	varKeys := make([]string, 0, len(doc.Variables))
	for i := range doc.Variables {
		k := doc.Variables[i].LowerName
		if k == "" {
			continue
		}
		if _, dup := varSeen[k]; !dup {
			varSeen[k] = struct{}{}
			varKeys = append(varKeys, k)
		}
	}

	refSeen := make(map[string]struct{}, len(doc.References))
	refKeys := make([]string, 0, len(doc.References))
	for i := range doc.References {
		k := doc.References[i].LowerName
		if k == "" {
			continue
		}
		if _, dup := refSeen[k]; !dup {
			refSeen[k] = struct{}{}
			refKeys = append(refKeys, k)
		}
	}

	return &indexedDoc{
		key:               key,
		doc:               doc,
		funcKeys:          funcKeys,
		varKeys:           varKeys,
		refKeys:           refKeys,
		resolvedAtVersion: incVer,
		resolvedTargets:   targets,
		hasUnresolvedInc:  hasUnresolved,
	}
}

func resolveDocIncludes(fromFile string, doc *parser.Document, includeDirs []string) ([]resolvedTarget, bool) {
	if doc == nil || len(doc.Includes) == 0 {
		return nil, false
	}

	targets := make([]resolvedTarget, 0, len(doc.Includes))
	seen := make(map[string]struct{}, len(doc.Includes))
	hasUnresolved := false

	for _, inc := range doc.Includes {
		targetPath, ok := ResolveInclude(fromFile, inc, includeDirs, nil)
		if !ok {
			hasUnresolved = true
			continue
		}
		targetKey := CanonicalURI(PathToURI(targetPath))
		if targetKey == "" {
			continue
		}
		if _, dup := seen[targetKey]; dup {
			continue
		}
		seen[targetKey] = struct{}{}
		targets = append(targets, resolvedTarget{
			key:  targetKey,
			path: targetPath,
		})
	}

	return targets, hasUnresolved
}

func extractTargetKeys(targets []resolvedTarget) []string {
	if len(targets) == 0 {
		return nil
	}
	keys := make([]string, len(targets))
	for i, t := range targets {
		keys[i] = t.key
	}
	return keys
}

func collectSymbolEntries(byURI map[string][]SymbolEntry) []SymbolEntry {
	if len(byURI) == 0 {
		return nil
	}
	uriKeys := make([]string, 0, len(byURI))
	for uk := range byURI {
		uriKeys = append(uriKeys, uk)
	}
	sort.Strings(uriKeys)

	var out []SymbolEntry
	for _, uk := range uriKeys {
		out = append(out, byURI[uk]...)
	}
	return out
}

func hasLocalVarDecl(doc *parser.Document, lowerVarName, lowerFuncName string) bool {
	if doc == nil || lowerFuncName == "" {
		return false
	}
	for _, v := range doc.Variables {
		if v.LowerName == lowerVarName && v.FuncName == lowerFuncName {
			if v.Scope == parser.ScopeLocal || v.Scope == parser.ScopeParam || v.Scope == parser.ScopeImplicitLocal {
				return true
			}
		}
	}
	return false
}

func sortedKeys(set map[string]struct{}) []string {
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func matchSymbolQuery(lowerQuery, lowerName string, isVar bool) (int, bool) {
	if lowerQuery == "" {
		return 0, true
	}

	trimmed := lowerName
	if isVar {
		trimmed = strings.TrimPrefix(lowerName, "$")
	}

	if lowerName == lowerQuery || (isVar && trimmed == lowerQuery) {
		return 0, true
	}
	if strings.HasPrefix(lowerName, lowerQuery) || (isVar && strings.HasPrefix(trimmed, lowerQuery)) {
		return 1, true
	}
	if strings.Contains(lowerName, lowerQuery) {
		return 2, true
	}
	if isSubsequence(lowerQuery, lowerName) {
		return 3, true
	}
	return 0, false
}

func isSubsequence(needle, haystack string) bool {
	if needle == "" {
		return true
	}
	ni := 0
	for hi := 0; hi < len(haystack) && ni < len(needle); hi++ {
		if haystack[hi] == needle[ni] {
			ni++
		}
	}
	return ni == len(needle)
}

func normalizeConfig(cfg Config) Config {
	out := cloneConfig(cfg)
	if out.MaxFiles < 0 {
		out.MaxFiles = DefaultMaxFiles
	}
	return out
}

func cloneConfig(cfg Config) Config {
	return Config{
		Roots:                 cloneStrings(cfg.Roots),
		StdIncludeDir:         strings.TrimSpace(cfg.StdIncludeDir),
		IncludePaths:          cloneStrings(cfg.IncludePaths),
		EntryPoints:           cloneStrings(cfg.EntryPoints),
		MaxFiles:              cfg.MaxFiles,
		ExcludeGlobs:          cloneStrings(cfg.ExcludeGlobs),
		EnableBackgroundIndex: cfg.EnableBackgroundIndex,
	}
}

func cloneStrings(src []string) []string {
	if len(src) == 0 {
		return nil
	}
	dst := make([]string, len(src))
	copy(dst, src)
	return dst
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func normalizeDiskPath(p string) string {
	s := strings.TrimSpace(p)
	if s == "" {
		return ""
	}
	if isWindowsDrivePath(s) || isUNCPath(s) {
		return cleanPreservingStyle(s)
	}
	if abs, err := filepath.Abs(s); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(s)
}

func isPathUnderAnyRoot(filePath string, roots []string) bool {
	fp := CanonicalPath(filePath)
	if fp == "" {
		return false
	}
	for _, r := range roots {
		cr := CanonicalPath(normalizeDiskPath(r))
		if cr == "" {
			continue
		}
		if fp == cr {
			return true
		}
		if strings.HasSuffix(cr, "/") {
			if strings.HasPrefix(fp, cr) {
				return true
			}
		} else if strings.HasPrefix(fp, cr+"/") {
			return true
		}
	}
	return false
}

// --- Workspace exclusion & .gitignore matching ---

func isDefaultExcludedDir(name string) bool {
	switch strings.ToLower(name) {
	case ".git", "node_modules", "backup", "dist", "build":
		return true
	default:
		return false
	}
}

func isDefaultExcludedFile(name string) bool {
	lower := strings.ToLower(name)
	if strings.HasSuffix(lower, ".a3x") {
		return true
	}
	if strings.HasPrefix(lower, "_old") && strings.HasSuffix(lower, ".au3") {
		return true
	}
	return false
}

func matchesAnyGlob(globs []string, relSlash, baseName string, isDir bool) bool {
	for _, raw := range globs {
		if matchExcludeGlob(raw, relSlash, baseName, isDir) {
			return true
		}
	}
	return false
}

func matchExcludeGlob(rawPattern, relSlash, baseName string, isDir bool) bool {
	pat := strings.TrimSpace(rawPattern)
	if pat == "" {
		return false
	}
	pat = strings.ReplaceAll(pat, `\`, "/")
	pat = strings.TrimPrefix(pat, "./")
	pat = strings.TrimPrefix(pat, "/")

	// Patterns ending in `/` only match directories.
	if strings.HasSuffix(pat, "/") {
		if !isDir {
			return false
		}
		pat = strings.TrimRight(pat, "/")
	}

	target := relSlash
	base := baseName
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		pat = strings.ToLower(pat)
		target = strings.ToLower(target)
		base = strings.ToLower(base)
	}

	if !strings.Contains(pat, "/") {
		return matchWildcardSegment(pat, base)
	}

	if matchPathSegments(pat, target) {
		return true
	}
	// For directory checks, allow `foo/**` or `**/foo/**` to prune directory `foo` before descending.
	if isDir && strings.HasSuffix(pat, "/**") {
		trimmed := strings.TrimSuffix(pat, "/**")
		if trimmed != "" && matchPathSegments(trimmed, target) {
			return true
		}
	}
	return false
}

type gitIgnoreRule struct {
	pattern  string
	negated  bool
	dirOnly  bool
	anchored bool
}

type gitIgnoreMatcher struct {
	rules []gitIgnoreRule
}

func loadGitIgnore(root string) *gitIgnoreMatcher {
	data, err := os.ReadFile(filepath.Join(root, ".gitignore"))
	if err != nil {
		return nil
	}
	return parseGitIgnore(string(data))
}

func parseGitIgnore(content string) *gitIgnoreMatcher {
	lines := strings.Split(content, "\n")
	rules := make([]gitIgnoreRule, 0, len(lines))

	for _, line := range lines {
		line = strings.TrimSuffix(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			continue
		}

		// Trim unescaped trailing spaces.
		line = strings.TrimRight(line, " \t")
		if line == "" {
			continue
		}

		negated := false
		if strings.HasPrefix(line, "!") {
			negated = true
			line = line[1:]
		} else if strings.HasPrefix(line, `\#`) || strings.HasPrefix(line, `\!`) {
			line = line[1:]
		}
		if line == "" {
			continue
		}

		line = strings.ReplaceAll(line, `\`, "/")

		dirOnly := false
		if strings.HasSuffix(line, "/") {
			dirOnly = true
			line = strings.TrimRight(line, "/")
		}
		if line == "" {
			continue
		}

		anchored := false
		if strings.HasPrefix(line, "/") {
			anchored = true
			line = strings.TrimPrefix(line, "/")
		} else if strings.Contains(line, "/") {
			anchored = true
		}

		if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
			line = strings.ToLower(line)
		}

		rules = append(rules, gitIgnoreRule{
			pattern:  line,
			negated:  negated,
			dirOnly:  dirOnly,
			anchored: anchored,
		})
	}

	if len(rules) == 0 {
		return nil
	}
	return &gitIgnoreMatcher{rules: rules}
}

func (m *gitIgnoreMatcher) matches(relSlash string, isDir bool) bool {
	if m == nil || len(m.rules) == 0 {
		return false
	}

	target := relSlash
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		target = strings.ToLower(target)
	}
	base := target
	if idx := strings.LastIndexByte(target, '/'); idx >= 0 {
		base = target[idx+1:]
	}

	ignored := false
	for _, r := range m.rules {
		if r.dirOnly && !isDir {
			continue
		}
		var matched bool
		if !r.anchored {
			matched = matchWildcardSegment(r.pattern, base)
		} else {
			matched = matchPathSegments(r.pattern, target)
			if !matched && isDir && strings.HasSuffix(r.pattern, "/**") {
				trimmed := strings.TrimSuffix(r.pattern, "/**")
				if trimmed != "" {
					matched = matchPathSegments(trimmed, target)
				}
			}
		}
		if matched {
			ignored = !r.negated
		}
	}
	return ignored
}

// matchPathSegments matches a slash-separated glob pattern supporting `**`, `*`, and `?`
// against a slash-separated relative path in O(len(pSegs) * len(tSegs)) time.
func matchPathSegments(pattern, target string) bool {
	pSegs := strings.Split(pattern, "/")
	tSegs := strings.Split(target, "/")

	dp := make([]bool, len(tSegs)+1)
	dp[0] = true

	for _, p := range pSegs {
		next := make([]bool, len(tSegs)+1)
		if p == "**" {
			next[0] = dp[0]
			for j := 1; j <= len(tSegs); j++ {
				next[j] = dp[j] || next[j-1]
			}
		} else {
			for j := 1; j <= len(tSegs); j++ {
				if dp[j-1] && matchWildcardSegment(p, tSegs[j-1]) {
					next[j] = true
				}
			}
		}
		dp = next
	}

	return dp[len(tSegs)]
}

// matchWildcardSegment matches a single path segment pattern containing `*` and `?`
// against s (UTF-8 rune aware).
func matchWildcardSegment(pattern, s string) bool {
	pat := []rune(pattern)
	str := []rune(s)

	pi, si := 0, 0
	starIdx, matchIdx := -1, 0

	for si < len(str) {
		if pi < len(pat) && (pat[pi] == '?' || pat[pi] == str[si]) {
			pi++
			si++
		} else if pi < len(pat) && pat[pi] == '*' {
			starIdx = pi
			matchIdx = si
			pi++
		} else if starIdx != -1 {
			pi = starIdx + 1
			matchIdx++
			si = matchIdx
		} else {
			return false
		}
	}

	for pi < len(pat) && pat[pi] == '*' {
		pi++
	}
	return pi == len(pat)
}
