package workspace

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/lexer"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/parser"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/protocol"
)

// DefaultMaxFiles is the default upper bound on `.au3` files indexed by ScanWorkspace.
const DefaultMaxFiles = 2000

const (
	defaultIncludeDepth       = 8
	maxIncludeDepth           = 16
	defaultMaxExternalDocs    = 128
	unresolvedIncludeCooldown = 5 * time.Second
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
	uri        protocol.DocumentURI
	version    int
	text       string
	backingLen int
	doc        *parser.Document
}

type resolvedTarget struct {
	key  string
	path string
}

type indexedDoc struct {
	key                 string
	doc                 *parser.Document
	funcKeys            []string
	varKeys             []string
	refKeys             []string
	resolvedAtVersion   uint64
	resolvedTargets     []resolvedTarget
	hasUnresolvedInc    bool
	unresolvedCheckedAt time.Time
	unresolvedCheckedFS uint64
	isExternal          bool
	skipLocalVars       bool
	lastUsed            atomic.Uint64
}

type inFlightIndex struct {
	done chan struct{}
}

// Workspace is the thread-safe central repository of parsed AutoIt3 documents,
// open-document editor overlays, O(1) inverted symbol/reference indices,
// and the bidirectional `#include` dependency graph.
type Workspace struct {
	// Lock hierarchy: docOpMu -> graphOpMu -> mu (never nested with graph.mu).
	// inFlightMu is leaf-only (never nested with any other lock).
	// Disk I/O, os.Stat, and parser.Parse are never executed while holding mu or graphOpMu.
	docOpMu   sync.Mutex
	graphOpMu sync.Mutex
	mu        sync.RWMutex

	cfg                Config
	includeDirsVersion uint64
	maxExternalDocs    int
	accessSeq          atomic.Uint64
	fsChangeVersion    atomic.Uint64

	docs      map[string]*indexedDoc
	openDocs  map[string]*openDocument
	funcIndex map[string]map[string][]SymbolEntry
	varIndex  map[string]map[string][]SymbolEntry
	refIndex  map[string]map[string][]RefEntry

	inFlightMu sync.Mutex
	inFlight   map[string]*inFlightIndex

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
		maxExternalDocs:    defaultMaxExternalDocs,
		docs:               make(map[string]*indexedDoc),
		openDocs:           make(map[string]*openDocument),
		funcIndex:          make(map[string]map[string][]SymbolEntry),
		varIndex:           make(map[string]map[string][]SymbolEntry),
		refIndex:           make(map[string]map[string][]RefEntry),
		inFlight:           make(map[string]*inFlightIndex),
		graph:              NewIncludeGraph(),
	}
}

// UpdateConfig replaces the workspace configuration in a thread-safe manner.
// If IncludePaths changed, cached include resolutions are invalidated so subsequent
// EnsureIncludedIndexed and ScopedDocuments calls re-resolve against the new paths.
// Non-open workspace documents that no longer belong to any configured root or now
// match exclusion rules are pruned immediately from the index and include graph.
func (w *Workspace) UpdateConfig(cfg Config) {
	norm := normalizeConfig(cfg)
	rootMatchers := loadRootMatchers(norm.Roots)

	var pruned []string

	w.graphOpMu.Lock()
	w.mu.Lock()

	if !slices.Equal(w.cfg.IncludePaths, norm.IncludePaths) ||
		CanonicalPath(w.cfg.StdIncludeDir) != CanonicalPath(norm.StdIncludeDir) {
		w.includeDirsVersion++
	}
	w.cfg = norm

	for k, rec := range w.docs {
		if rec == nil || rec.doc == nil {
			continue
		}
		fp := URIToPath(rec.doc.URI)
		if _, open := w.openDocs[k]; open {
			rec.isExternal = fp == "" || !isPathUnderAnyRoot(fp, norm.Roots)
			continue
		}
		if !rec.isExternal {
			if fp == "" || !isAllowedWorkspaceFileWithMatchers(fp, norm, rootMatchers) {
				pruned = append(pruned, k)
			}
		} else if fp != "" && isAllowedWorkspaceFileWithMatchers(fp, norm, rootMatchers) {
			rec.isExternal = false
		}
	}
	for _, k := range pruned {
		w.removeDocLocked(k)
	}

	w.mu.Unlock()

	for _, k := range pruned {
		w.graph.Remove(k)
	}
	w.graphOpMu.Unlock()

	w.fsChangeVersion.Add(1)
	if len(pruned) > 0 {
		w.evictExternalDocsIfNeeded("")
	}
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
	var backingLen int
	var displayURI protocol.DocumentURI
	var lines *lexer.LineIndex
	var existingDoc *parser.Document
	if isOpen {
		text = od.text
		backingLen = max(od.backingLen, len(od.text))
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
		backingLen = 0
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
			backingLen = len(text)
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

		// Go string concat with a single non-empty operand (pure prefix or suffix
		// deletion) returns a sub-slice of the old backing array without copying.
		isPureEdgeDelete := ch.Text == "" && (startOff == 0 || endOff == len(text))
		text = text[:startOff] + ch.Text + text[endOff:]
		if !isPureEdgeDelete {
			backingLen = len(text)
		} else if backingLen > 0 && (len(text) <= backingLen/2 || (backingLen >= 4096 && len(text) <= backingLen*3/4)) {
			text = strings.Clone(text)
			backingLen = len(text)
		}
		lines = nil
	}

	if displayURI == "" {
		displayURI = uri
	}
	return w.commitOpenDocumentWithBacking(displayURI, version, text, backingLen), nil
}

// CloseDocument removes uri from the open-document overlay. If the underlying file still
// lives inside the configured workspace roots, is not excluded, fits within MaxFiles,
// and exists on disk, its compacted on-disk version is restored into the index;
// otherwise it is removed from the index and include graph.
func (w *Workspace) CloseDocument(uri protocol.DocumentURI) {
	w.docOpMu.Lock()
	defer w.docOpMu.Unlock()

	key := CanonicalURI(uri)
	if key == "" {
		return
	}

	w.mu.Lock()
	delete(w.openDocs, key)
	cfg := cloneConfig(w.cfg)
	otherWorkspaceDocs := 0
	for k, rec := range w.docs {
		if k != key && rec != nil && !rec.isExternal {
			otherWorkspaceDocs++
		}
	}
	w.mu.Unlock()

	filePath := URIToPath(uri)
	withinCap := cfg.MaxFiles == 0 || otherWorkspaceDocs < cfg.MaxFiles
	if filePath != "" && withinCap && isAllowedWorkspaceFile(filePath, cfg) {
		if _, err := w.indexFileFromDisk(filePath, false); err == nil {
			w.evictExternalDocsIfNeeded("")
			return
		}
	}

	w.graphOpMu.Lock()
	w.mu.Lock()
	w.removeDocLocked(key)
	w.mu.Unlock()
	w.graph.Remove(key)
	w.graphOpMu.Unlock()

	w.fsChangeVersion.Add(1)
	w.evictExternalDocsIfNeeded("")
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
	keys := slices.Sorted(maps.Keys(w.openDocs))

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
		rec.lastUsed.Store(w.accessSeq.Add(1))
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
// compacts the AST for non-open storage, and updates the inverted symbol/reference indices
// and IncludeGraph. If the file is currently open in the editor overlay, the open buffer
// is preserved and returned without being overwritten.
func (w *Workspace) IndexFile(path string) (*parser.Document, error) {
	return w.indexFileFromDisk(path, true)
}

// IndexWatchedFile indexes a file reported by a workspace file watcher (`didChangeWatchedFiles`),
// enforcing configured workspace root membership, `.au3` extension, default exclusions
// (`BackUp`, `_old*.au3`, `dist`, `build`, `.git`, `node_modules`), `ExcludeGlobs`,
// root `.gitignore` rules, and `MaxFiles` (for newly added files).
// Files outside rules or exceeding `MaxFiles` are ignored and return (nil, nil).
func (w *Workspace) IndexWatchedFile(path string) (*parser.Document, error) {
	absPath := normalizeDiskPath(path)
	if absPath == "" {
		return nil, nil
	}

	uri := PathToURI(absPath)
	key := CanonicalURI(uri)
	if key == "" {
		return nil, nil
	}

	w.mu.RLock()
	if od, open := w.openDocs[key]; open && od.doc != nil {
		doc := od.doc
		w.mu.RUnlock()
		return doc, nil
	}
	cfg := cloneConfig(w.cfg)
	_, alreadyIndexed := w.docs[key]
	wsCount := w.workspaceDocCountLocked()
	w.mu.RUnlock()

	if !isAllowedWorkspaceFile(absPath, cfg) {
		return nil, nil
	}
	if cfg.MaxFiles > 0 && !alreadyIndexed && wsCount >= cfg.MaxFiles {
		return nil, nil
	}

	doc, err := w.indexFileFromDisk(absPath, true)
	if err == nil {
		w.fsChangeVersion.Add(1)
	}
	return doc, err
}

// RemoveFile removes a deleted disk file or directory from the workspace index and include graph.
// If a document is currently open in the editor overlay, its open buffer is preserved
// until CloseDocument is called.
func (w *Workspace) RemoveFile(path string) {
	absPath := normalizeDiskPath(path)
	if absPath == "" {
		return
	}
	w.RemoveURI(PathToURI(absPath))
}

// RemoveURI removes a deleted resource URI — and any non-open child URIs under `key + "/"`
// when a directory is deleted or renamed — from the workspace index and include graph,
// preserving any documents currently held open in the editor overlay.
func (w *Workspace) RemoveURI(uri protocol.DocumentURI) {
	key := CanonicalURI(uri)
	if key == "" {
		return
	}
	prefix := key
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}

	w.graphOpMu.Lock()
	var openProtected map[string]struct{}

	w.mu.Lock()
	var toRemove []string
	for k := range w.docs {
		if k != key && !strings.HasPrefix(k, prefix) {
			continue
		}
		if _, open := w.openDocs[k]; open {
			if openProtected == nil {
				openProtected = make(map[string]struct{})
			}
			openProtected[k] = struct{}{}
			continue
		}
		toRemove = append(toRemove, k)
	}
	for k := range w.openDocs {
		if k == key || strings.HasPrefix(k, prefix) {
			if openProtected == nil {
				openProtected = make(map[string]struct{})
			}
			openProtected[k] = struct{}{}
		}
	}
	for _, k := range toRemove {
		w.removeDocLocked(k)
	}
	w.mu.Unlock()

	w.graph.RemoveByPrefix(key, func(k string) bool {
		_, open := openProtected[k]
		return open
	})
	w.graphOpMu.Unlock()

	w.fsChangeVersion.Add(1)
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
	curFSVer := w.fsChangeVersion.Load()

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
		rec.lastUsed.Store(w.accessSeq.Add(1))
		doc := rec.doc
		resolvedVer := rec.resolvedAtVersion
		hasUnresolved := rec.hasUnresolvedInc
		checkedAt := rec.unresolvedCheckedAt
		checkedFS := rec.unresolvedCheckedFS
		targets := slices.Clone(rec.resolvedTargets)
		w.mu.RUnlock()

		// Re-resolve when IncludePaths changed, or on a bounded cooldown / FS change
		// when a previously missing include may now exist.
		needResolve := false
		if len(doc.Includes) > 0 {
			if resolvedVer != incVer {
				needResolve = true
			} else if hasUnresolved && (checkedFS != curFSVer || time.Since(checkedAt) >= unresolvedIncludeCooldown) {
				needResolve = true
			}
		}

		if needResolve {
			fromFile := URIToPath(doc.URI)
			newTargets, stillUnresolved := resolveDocIncludes(fromFile, doc, includeDirs)
			targetKeys := extractTargetKeys(newTargets)
			now := time.Now()

			w.graphOpMu.Lock()
			updated := false
			w.mu.Lock()
			if w.docs[item.key] == rec {
				rec.resolvedAtVersion = incVer
				rec.resolvedTargets = newTargets
				rec.hasUnresolvedInc = stillUnresolved
				rec.unresolvedCheckedAt = now
				rec.unresolvedCheckedFS = curFSVer
				updated = true
			}
			w.mu.Unlock()

			if updated {
				w.graph.Update(item.key, targetKeys)
				targets = newTargets
			}
			w.graphOpMu.Unlock()
		}

		for _, t := range targets {
			if t.key == "" {
				continue
			}
			if _, seen := visited[t.key]; seen {
				continue
			}
			visited[t.key] = struct{}{}

			if !w.touchDocument(t.key) {
				targetPath := t.path
				if targetPath == "" {
					targetPath = URIToPath(t.key)
				}
				if targetPath != "" {
					w.ensureTargetIndexed(t.key, targetPath)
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

	workers := max(min(runtime.NumCPU(), 4), 1)

	scanCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	pathsCh := make(chan string, workers*4)

	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for p := range pathsCh {
				if scanCtx.Err() != nil {
					return
				}
				_, _ = w.IndexFile(p)
			}
		})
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

// AllFunctions returns all indexed function declarations from the workspace index in
// deterministic order without scanning variables or computing fuzzy scores.
func (w *Workspace) AllFunctions() []SymbolEntry {
	w.mu.RLock()
	total := 0
	for _, byURI := range w.funcIndex {
		for _, entries := range byURI {
			total += len(entries)
		}
	}
	if total == 0 {
		w.mu.RUnlock()
		return nil
	}

	out := make([]SymbolEntry, 0, total)
	for _, byURI := range w.funcIndex {
		for _, entries := range byURI {
			out = append(out, entries...)
		}
	}
	w.mu.RUnlock()

	slices.SortFunc(out, func(a, b SymbolEntry) int {
		return cmp.Or(
			cmp.Compare(a.LowerName, b.LowerName),
			cmp.Compare(a.URI, b.URI),
			cmp.Compare(a.Range.Start.Line, b.Range.Start.Line),
		)
	})
	return out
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

	uriKeys := slices.Sorted(maps.Keys(byURI))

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

	slices.SortFunc(matches, func(a, b scoredSymbol) int {
		return cmp.Or(
			cmp.Compare(a.score, b.score),
			cmp.Compare(a.isVar, b.isVar),
			cmp.Compare(a.entry.LowerName, b.entry.LowerName),
			cmp.Compare(a.entry.URI, b.entry.URI),
			cmp.Compare(a.entry.Range.Start.Line, b.entry.Range.Start.Line),
		)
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
		if !w.touchDocument(k) {
			if p := w.resolvePathForKey(k); p != "" {
				w.ensureTargetIndexed(k, p)
				if w.hasDocument(k) {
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
	slices.Sort(downKeys)
	for _, k := range downKeys {
		if doc := w.getDocLocked(k); doc != nil {
			downward = append(downward, doc)
		}
	}

	sibKeys := slices.Sorted(maps.Keys(sibSet))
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
	return w.commitOpenDocumentWithBacking(uri, version, text, len(text))
}

func (w *Workspace) commitOpenDocumentWithBacking(uri protocol.DocumentURI, version int, text string, backingLen int) *parser.Document {
	key := CanonicalURI(uri)
	doc := parser.Parse(uri, text)
	if key == "" {
		return doc
	}

	includeDirs, incVer := w.effectiveIncludeDirsAndVersion()
	fromFile := URIToPath(uri)
	targets, hasUnresolved := resolveDocIncludes(fromFile, doc, includeDirs)
	targetKeys := extractTargetKeys(targets)
	now := time.Now()
	curFSVer := w.fsChangeVersion.Load()

	w.mu.RLock()
	roots := cloneStrings(w.cfg.Roots)
	w.mu.RUnlock()
	isExternal := fromFile == "" || !isPathUnderAnyRoot(fromFile, roots)

	rec := buildIndexedDoc(key, doc, incVer, targets, hasUnresolved, now, curFSVer, isExternal, false)
	rec.lastUsed.Store(w.accessSeq.Add(1))

	w.graphOpMu.Lock()
	w.mu.Lock()
	w.openDocs[key] = &openDocument{
		uri:        uri,
		version:    version,
		text:       text,
		backingLen: max(backingLen, len(text)),
		doc:        doc,
	}
	w.putDocLocked(rec)
	w.mu.Unlock()

	w.graph.Update(key, targetKeys)
	w.graphOpMu.Unlock()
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
	// Compact non-open documents BEFORE indexing so heavy Lines/Tokens/Comments/Calls
	// are dropped immediately, raw source buffers are unpinned, and SymbolEntry pointers
	// point into the final shrunk Functions/Variables slices.
	doc.Compact()

	includeDirs, incVer := w.effectiveIncludeDirsAndVersion()
	targets, hasUnresolved := resolveDocIncludes(absPath, doc, includeDirs)
	targetKeys := extractTargetKeys(targets)
	now := time.Now()
	curFSVer := w.fsChangeVersion.Load()

	w.mu.RLock()
	roots := cloneStrings(w.cfg.Roots)
	w.mu.RUnlock()
	isExternal := !isPathUnderAnyRoot(absPath, roots)

	rec := buildIndexedDoc(key, doc, incVer, targets, hasUnresolved, now, curFSVer, isExternal, isExternal)
	rec.lastUsed.Store(w.accessSeq.Add(1))

	w.graphOpMu.Lock()
	w.mu.Lock()
	if preserveOpen {
		if od, open := w.openDocs[key]; open && od.doc != nil {
			openDoc := od.doc
			w.mu.Unlock()
			w.graphOpMu.Unlock()
			return openDoc, nil
		}
	}
	w.putDocLocked(rec)
	// References have been copied into w.refIndex; drop duplicate slice on non-open docs
	// before releasing w.mu so no reader observes partial state.
	rec.doc.References = nil
	w.mu.Unlock()

	w.graph.Update(key, targetKeys)
	w.graphOpMu.Unlock()

	if isExternal {
		w.evictExternalDocsIfNeeded(key)
	}
	return doc, nil
}

func (w *Workspace) ensureTargetIndexed(key, targetPath string) {
	if w.touchDocument(key) {
		return
	}

	w.inFlightMu.Lock()
	if call, ok := w.inFlight[key]; ok {
		w.inFlightMu.Unlock()
		<-call.done
		return
	}
	call := &inFlightIndex{done: make(chan struct{})}
	w.inFlight[key] = call
	w.inFlightMu.Unlock()

	defer func() {
		w.inFlightMu.Lock()
		delete(w.inFlight, key)
		w.inFlightMu.Unlock()
		close(call.done)
	}()

	if !w.touchDocument(key) {
		_, _ = w.IndexFile(targetPath)
	}
}

func (w *Workspace) hasDocument(key string) bool {
	w.mu.RLock()
	_, ok := w.docs[key]
	w.mu.RUnlock()
	return ok
}

func (w *Workspace) touchDocument(key string) bool {
	w.mu.RLock()
	rec, ok := w.docs[key]
	if ok && rec != nil {
		rec.lastUsed.Store(w.accessSeq.Add(1))
	}
	w.mu.RUnlock()
	return ok
}

func (w *Workspace) workspaceDocCountLocked() int {
	count := 0
	for _, rec := range w.docs {
		if rec != nil && !rec.isExternal {
			count++
		}
	}
	return count
}

func (w *Workspace) evictExternalDocsIfNeeded(keepKey string) {
	w.mu.RLock()
	limit := w.maxExternalDocs
	if limit <= 0 {
		w.mu.RUnlock()
		return
	}
	extCount := 0
	for k, rec := range w.docs {
		if rec != nil && rec.isExternal {
			if _, open := w.openDocs[k]; !open {
				extCount++
			}
		}
	}
	if extCount <= limit {
		w.mu.RUnlock()
		return
	}
	openKeys := make([]string, 0, len(w.openDocs))
	for k := range w.openDocs {
		openKeys = append(openKeys, k)
	}
	w.mu.RUnlock()

	// Protect all docs reachable from currently open editor documents (outside w.mu / graphOpMu).
	protected := make(map[string]struct{}, len(openKeys)+1)
	if keepKey != "" {
		protected[keepKey] = struct{}{}
	}
	for _, okKey := range openKeys {
		for k := range w.graph.DownwardClosure(okKey) {
			protected[k] = struct{}{}
		}
	}

	type candidate struct {
		key      string
		lastUsed uint64
	}

	w.graphOpMu.Lock()
	w.mu.Lock()

	totalExt := 0
	var candidates []candidate
	for k, rec := range w.docs {
		if rec == nil || !rec.isExternal {
			continue
		}
		if _, open := w.openDocs[k]; open {
			continue
		}
		totalExt++
		if _, prot := protected[k]; prot {
			continue
		}
		candidates = append(candidates, candidate{
			key:      k,
			lastUsed: rec.lastUsed.Load(),
		})
	}

	excess := totalExt - limit
	var evicted []string
	if excess > 0 && len(candidates) > 0 {
		slices.SortFunc(candidates, func(a, b candidate) int {
			return cmp.Or(
				cmp.Compare(a.lastUsed, b.lastUsed),
				cmp.Compare(a.key, b.key),
			)
		})
		n := min(excess, len(candidates))
		evicted = make([]string, 0, n)
		for i := range n {
			k := candidates[i].key
			w.removeDocLocked(k)
			evicted = append(evicted, k)
		}
	}
	w.mu.Unlock()

	// Remove evicted external nodes from the graph only when no remaining document imports them,
	// so closed workspace files retain their include edges and seamlessly reload on demand.
	for _, k := range evicted {
		if len(w.graph.ImportedBy(k)) == 0 {
			w.graph.Remove(k)
		}
	}
	w.graphOpMu.Unlock()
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
		rec.lastUsed.Store(w.accessSeq.Add(1))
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

	var explicitLocals map[string]map[string]struct{}
	if rec.skipLocalVars {
		explicitLocals = buildExplicitLocalMap(doc)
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
			// Clone outer map key so superseded open/closed source buffers are never pinned.
			w.funcIndex[strings.Clone(fn.LowerName)] = byURI
		}
		byURI[rec.key] = append(byURI[rec.key], entry)
	}

	for i := range doc.Variables {
		v := &doc.Variables[i]
		if v.LowerName == "" {
			continue
		}
		if rec.skipLocalVars && isExplicitLocalDecl(*v) {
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
			w.varIndex[strings.Clone(v.LowerName)] = byURI
		}
		byURI[rec.key] = append(byURI[rec.key], entry)
	}

	for i := range doc.References {
		ref := doc.References[i]
		if ref.LowerName == "" {
			continue
		}
		if rec.skipLocalVars && isShadowedLocalRef(ref, explicitLocals) {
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
			w.refIndex[strings.Clone(ref.LowerName)] = byURI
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

func buildIndexedDoc(
	key string,
	doc *parser.Document,
	incVer uint64,
	targets []resolvedTarget,
	hasUnresolved bool,
	checkedAt time.Time,
	checkedFS uint64,
	isExternal bool,
	skipLocalVars bool,
) *indexedDoc {
	var explicitLocals map[string]map[string]struct{}
	if skipLocalVars {
		explicitLocals = buildExplicitLocalMap(doc)
	}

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
		v := doc.Variables[i]
		if v.LowerName == "" {
			continue
		}
		if skipLocalVars && isExplicitLocalDecl(v) {
			continue
		}
		if _, dup := varSeen[v.LowerName]; !dup {
			varSeen[v.LowerName] = struct{}{}
			varKeys = append(varKeys, v.LowerName)
		}
	}

	refSeen := make(map[string]struct{}, len(doc.References))
	refKeys := make([]string, 0, len(doc.References))
	for i := range doc.References {
		ref := doc.References[i]
		if ref.LowerName == "" {
			continue
		}
		if skipLocalVars && isShadowedLocalRef(ref, explicitLocals) {
			continue
		}
		if _, dup := refSeen[ref.LowerName]; !dup {
			refSeen[ref.LowerName] = struct{}{}
			refKeys = append(refKeys, ref.LowerName)
		}
	}

	return &indexedDoc{
		key:                 key,
		doc:                 doc,
		funcKeys:            shrinkStringSlice(funcKeys),
		varKeys:             shrinkStringSlice(varKeys),
		refKeys:             shrinkStringSlice(refKeys),
		resolvedAtVersion:   incVer,
		resolvedTargets:     targets,
		hasUnresolvedInc:    hasUnresolved,
		unresolvedCheckedAt: checkedAt,
		unresolvedCheckedFS: checkedFS,
		isExternal:          isExternal,
		skipLocalVars:       skipLocalVars,
	}
}

func isExplicitLocalDecl(v parser.VarDecl) bool {
	return v.FuncName != "" && (v.Scope == parser.ScopeLocal || v.Scope == parser.ScopeParam)
}

func buildExplicitLocalMap(doc *parser.Document) map[string]map[string]struct{} {
	if doc == nil {
		return nil
	}
	var locals map[string]map[string]struct{}
	for i := range doc.Variables {
		v := doc.Variables[i]
		if !isExplicitLocalDecl(v) || v.LowerName == "" {
			continue
		}
		if locals == nil {
			locals = make(map[string]map[string]struct{})
		}
		fnMap := locals[v.FuncName]
		if fnMap == nil {
			fnMap = make(map[string]struct{})
			locals[v.FuncName] = fnMap
		}
		fnMap[v.LowerName] = struct{}{}
	}
	return locals
}

func isShadowedLocalRef(ref parser.SymbolRef, explicitLocals map[string]map[string]struct{}) bool {
	if ref.Kind != parser.RefVariable || ref.FuncName == "" || explicitLocals == nil {
		return false
	}
	if fnMap := explicitLocals[ref.FuncName]; fnMap != nil {
		_, shadowed := fnMap[ref.LowerName]
		return shadowed
	}
	return false
}

func shrinkStringSlice(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	if cap(s) == len(s) {
		return s
	}
	out := make([]string, len(s))
	copy(out, s)
	return out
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
	uriKeys := slices.Sorted(maps.Keys(byURI))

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
	return slices.Sorted(maps.Keys(set))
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
	return slices.Clone(src)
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

type rootIgnoreEntry struct {
	canonRoot string
	matcher   *gitIgnoreMatcher
}

func loadRootMatchers(roots []string) []rootIgnoreEntry {
	if len(roots) == 0 {
		return nil
	}
	out := make([]rootIgnoreEntry, 0, len(roots))
	for _, rawRoot := range roots {
		normRoot := normalizeDiskPath(rawRoot)
		cr := CanonicalPath(normRoot)
		if cr == "" {
			continue
		}
		out = append(out, rootIgnoreEntry{
			canonRoot: cr,
			matcher:   loadGitIgnore(normRoot),
		})
	}
	return out
}

func isAllowedWorkspaceFile(filePath string, cfg Config) bool {
	if filePath == "" || len(cfg.Roots) == 0 {
		return false
	}
	return isAllowedWorkspaceFileWithMatchers(filePath, cfg, loadRootMatchers(cfg.Roots))
}

func isAllowedWorkspaceFileWithMatchers(filePath string, cfg Config, rootMatchers []rootIgnoreEntry) bool {
	fp := CanonicalPath(normalizeDiskPath(filePath))
	if fp == "" || len(rootMatchers) == 0 {
		return false
	}

	for _, rm := range rootMatchers {
		var relSlash string
		if strings.HasSuffix(rm.canonRoot, "/") {
			if !strings.HasPrefix(fp, rm.canonRoot) {
				continue
			}
			relSlash = fp[len(rm.canonRoot):]
		} else {
			if !strings.HasPrefix(fp, rm.canonRoot+"/") {
				continue
			}
			relSlash = fp[len(rm.canonRoot)+1:]
		}
		if relSlash == "" {
			continue
		}
		if !isExcludedRelativeFile(relSlash, cfg.ExcludeGlobs, rm.matcher) {
			return true
		}
	}
	return false
}

func isExcludedRelativeFile(relSlash string, excludeGlobs []string, ignoreRules *gitIgnoreMatcher) bool {
	segs := strings.Split(relSlash, "/")
	if len(segs) == 0 {
		return true
	}
	baseName := segs[len(segs)-1]
	if !strings.EqualFold(filepath.Ext(baseName), ".au3") {
		return true
	}

	// Check every ancestor directory against default exclusions, ExcludeGlobs, and .gitignore.
	for i := 0; i < len(segs)-1; i++ {
		dirName := segs[i]
		dirRel := strings.Join(segs[:i+1], "/")
		if isDefaultExcludedDir(dirName) ||
			matchesAnyGlob(excludeGlobs, dirRel, dirName, true) ||
			ignoreRules.matches(dirRel, true) {
			return true
		}
	}

	if isDefaultExcludedFile(baseName) ||
		matchesAnyGlob(excludeGlobs, relSlash, baseName, false) ||
		ignoreRules.matches(relSlash, false) {
		return true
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
	if trimmed, ok := strings.CutSuffix(pat, "/**"); isDir && ok && trimmed != "" {
		if matchPathSegments(trimmed, target) {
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
		if after, ok := strings.CutPrefix(line, "!"); ok {
			negated = true
			line = after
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
		if after, ok := strings.CutPrefix(line, "/"); ok {
			anchored = true
			line = after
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
			if trimmed, ok := strings.CutSuffix(r.pattern, "/**"); !matched && isDir && ok && trimmed != "" {
				matched = matchPathSegments(trimmed, target)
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
