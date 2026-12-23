// Package au3check runs AutoIt3's AU3Check.exe safely with per-document
// single-flight cancellation, global concurrency limiting, dirty-buffer temp
// file checking, AST token range expansion, and multi-owner diagnostic tracking.
package au3check

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/lexer"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/parser"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/protocol"
)

const (
	// DefaultMaxConcurrent is the default global limit on concurrent AU3Check processes.
	DefaultMaxConcurrent = 2
	// DefaultTimeout is the default timeout for a single AU3Check execution.
	DefaultTimeout = 15 * time.Second
	// DefaultMaxOutputBytes caps captured AU3Check stdout+stderr bytes (8 MiB)
	// so runaway verbose output cannot exhaust server memory.
	DefaultMaxOutputBytes = 8 * 1024 * 1024
	// DiagnosticSource is the LSP Diagnostic.Source label emitted for AU3Check diagnostics.
	DiagnosticSource = "AU3Check"

	defaultWaitDelay    = 3 * time.Second
	maxLazyLexFileBytes = 4 * 1024 * 1024
	cpUTF8              = uint32(65001)
)

var (
	utf8BOMBytes = []byte{0xEF, 0xBB, 0xBF}

	// Matches AU3Check diagnostic lines regardless of line/column digit count (>10,000 lines)
	// and regardless of CRLF vs LF line endings.
	au3CheckLineRe = regexp.MustCompile(`(?i)^"([^"\r\n]+)"\((\d+),(\d+)\)\s*:\s*(warning|error):\s*(.+?)\s*$`)

	// Matches AutoIt Tidy / backup file names such as `_old1.au3`, `script_old.au3`, `script_old23.au3`.
	oldBackupFileRe = regexp.MustCompile(`(?i)_old([^a-z][^/\\]*)?\.au3$`)
)

// ExitCodeError represents a process exit with a specific non-zero exit code.
// It satisfies the exitCoder interface checked by Runner (alongside *exec.ExitError),
// making it convenient for unit tests and custom ExecFunc implementations.
type ExitCodeError struct {
	Code    int
	Message string
}

// Error implements the error interface.
func (e *ExitCodeError) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Message != "" {
		return fmt.Sprintf("exit status %d: %s", e.Code, e.Message)
	}
	return fmt.Sprintf("exit status %d", e.Code)
}

// ExitCode returns the process exit status code.
func (e *ExitCodeError) ExitCode() int {
	if e == nil {
		return 0
	}
	return e.Code
}

type exitCoder interface {
	error
	ExitCode() int
}

// Config configures AU3Check execution, include paths, output decoding, and concurrency.
type Config struct {
	CheckPath      string
	IncludePaths   []string
	OutputCodePage string
	MaxConcurrent  int
	Timeout        time.Duration
	// ExecFunc optionally overrides process execution (primarily for unit testing).
	// When nil, Runner executes CheckPath directly via exec.CommandContext without a shell.
	ExecFunc func(ctx context.Context, exe string, args []string, dir string) ([]byte, error)
}

// CheckRequest describes a single document check invocation.
type CheckRequest struct {
	// FilePath is the real filesystem path of the document (may be empty for untitled buffers).
	FilePath string
	// URI is the LSP document URI.
	URI protocol.DocumentURI
	// Source is the current in-memory text. Written to a temp .au3 file when UseTempFile is true.
	Source string
	// UseTempFile causes Runner to write Source to an isolated temporary .au3 file,
	// pass -I <filepath.Dir(FilePath)>, and remap diagnostics back to FilePath.
	UseTempFile bool
	// Doc is the optional parsed AST of the primary document for range expansion
	// and reading AutoIt3Wrapper directives / AU3CheckParams.
	Doc *parser.Document
	// LookupDoc optionally resolves parsed ASTs for included files so their diagnostics
	// also receive accurate token-span range expansion.
	LookupDoc func(filePath string) *parser.Document
}

// FileDiagnostics pairs a file path with its AU3Check diagnostics.
type FileDiagnostics struct {
	FilePath    string
	Diagnostics []protocol.Diagnostic
}

// Result contains the parsed diagnostics and metadata from an AU3Check run.
type Result struct {
	// ByFile maps resolved file path -> diagnostics. When a primary FilePath (or URI)
	// is present, ByFile always includes an entry for it (possibly an empty slice)
	// so OwnerTracker clears stale diagnostics on clean checks.
	ByFile    map[string][]protocol.Diagnostic
	RawOutput string
	// Skipped is true when checking was intentionally skipped (e.g. ignored backup path,
	// empty CheckPath, or #AutoIt3Wrapper_Run_AU3Check=n).
	Skipped bool
}

// SortedFiles returns Result.ByFile as a deterministically sorted slice of FileDiagnostics.
func (r *Result) SortedFiles() []FileDiagnostics {
	if r == nil || len(r.ByFile) == 0 {
		return nil
	}
	keys := slices.Sorted(maps.Keys(r.ByFile))
	out := make([]FileDiagnostics, 0, len(keys))
	for _, k := range keys {
		out = append(out, FileDiagnostics{
			FilePath:    k,
			Diagnostics: r.ByFile[k],
		})
	}
	return out
}

type flightEntry struct {
	cancel context.CancelFunc
}

// Runner executes AU3Check.exe with global concurrency limiting and per-document
// single-flight cancellation. All methods are safe for concurrent use.
type Runner struct {
	mu  sync.RWMutex
	cfg Config
	sem chan struct{}

	flightMu sync.Mutex
	inFlight map[string]*flightEntry
}

// NewRunner creates a Runner with the given configuration (applying safe defaults).
func NewRunner(cfg Config) *Runner {
	norm := normalizeConfig(cfg)
	return &Runner{
		cfg:      norm,
		sem:      make(chan struct{}, norm.MaxConcurrent),
		inFlight: make(map[string]*flightEntry),
	}
}

// UpdateConfig replaces the Runner's configuration safely at runtime.
// In-flight checks finish with the semaphore slot they originally acquired.
func (r *Runner) UpdateConfig(cfg Config) {
	norm := normalizeConfig(cfg)
	r.mu.Lock()
	defer r.mu.Unlock()
	if norm.MaxConcurrent != r.cfg.MaxConcurrent || r.sem == nil {
		r.sem = make(chan struct{}, norm.MaxConcurrent)
	}
	r.cfg = norm
}

// Cancel cancels any in-flight AU3Check execution for the specified document.
func (r *Runner) Cancel(filePath string, uri protocol.DocumentURI) {
	docKey := documentFlightKey(filePath, uri)
	if docKey == "" {
		return
	}
	r.flightMu.Lock()
	if prev, ok := r.inFlight[docKey]; ok {
		prev.cancel()
		delete(r.inFlight, docKey)
	}
	r.flightMu.Unlock()
}

// Check runs AU3Check for the requested document.
//
// Calling Check for the same document immediately cancels any older in-flight check
// for that document so stale results never overwrite newer edits. Exit codes 0, 1
// (warnings), and 2 (syntax errors) are treated as normal diagnostic runs; exit code 3
// with parsed diagnostics (e.g. missing #include) is also returned normally.
func (r *Runner) Check(ctx context.Context, req CheckRequest) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	r.mu.RLock()
	cfg := r.cfg
	sem := r.sem
	r.mu.RUnlock()

	primaryKey := req.FilePath
	if primaryKey == "" {
		primaryKey = req.URI
	}
	docKey := documentFlightKey(req.FilePath, req.URI)

	// Skip conditions: cancel any older in-flight check for this document first
	// so a superseded process cannot publish stale diagnostics afterward.
	if cfg.CheckPath == "" ||
		ShouldIgnoreFile(req.FilePath) ||
		isAU3CheckDisabled(req.Doc, req.Source) ||
		(!req.UseTempFile && req.FilePath == "") {
		r.Cancel(req.FilePath, req.URI)
		return skippedResult(primaryKey), nil
	}

	// Single-flight per-document cancellation: supersede any older run for docKey.
	checkCtx, checkCancel := context.WithCancel(ctx)
	var entry *flightEntry
	if docKey != "" {
		entry = &flightEntry{cancel: checkCancel}
		r.flightMu.Lock()
		if prev, ok := r.inFlight[docKey]; ok {
			prev.cancel()
		}
		r.inFlight[docKey] = entry
		r.flightMu.Unlock()
	}
	defer func() {
		checkCancel()
		if docKey != "" && entry != nil {
			r.flightMu.Lock()
			if r.inFlight[docKey] == entry {
				delete(r.inFlight, docKey)
			}
			r.flightMu.Unlock()
		}
	}()

	// Acquire global concurrency semaphore while respecting cancellation.
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-checkCtx.Done():
		return nil, checkCtx.Err()
	}

	// Re-check cancellation right after semaphore acquisition.
	if err := checkCtx.Err(); err != nil {
		return nil, err
	}

	targetPath := req.FilePath
	tempPath := ""
	origDir := ""
	if req.FilePath != "" {
		origDir = pathDir(req.FilePath)
	}

	if req.UseTempFile {
		rawTmpDir, err := os.MkdirTemp("", "autoit-lsp-check-*")
		if err != nil {
			return nil, fmt.Errorf("create temp directory for AU3Check: %w", err)
		}
		defer os.RemoveAll(rawTmpDir)

		tmpDir := rawTmpDir
		if resolved, err := filepath.EvalSymlinks(rawTmpDir); err == nil && resolved != "" {
			tmpDir = resolved
		}

		tempPath = filepath.Join(tmpDir, safeTempFileName(req.FilePath))
		if err := os.WriteFile(tempPath, []byte(req.Source), 0o600); err != nil {
			return nil, fmt.Errorf("write temp file for AU3Check: %w", err)
		}
		targetPath = tempPath
	}

	extraParams := extractAU3CheckParams(req)
	args := buildAU3CheckArgs(cfg.IncludePaths, origDir, req.UseTempFile, extraParams, targetPath)

	execCtx, execCancel := context.WithTimeout(checkCtx, cfg.Timeout)
	defer execCancel()

	execFn := cfg.ExecFunc
	if execFn == nil {
		execFn = defaultExecFunc
	}

	rawOut, execErr := execFn(execCtx, cfg.CheckPath, args, origDir)

	// Always prioritize cancellation / timeout errors so superseded checks never return stale results.
	if err := checkCtx.Err(); err != nil {
		return nil, err
	}
	if err := execCtx.Err(); err != nil {
		return nil, err
	}

	decoded := DecodeOutput(rawOut, cfg.OutputCodePage)

	lookup := func(filePath string) *parser.Document {
		if primaryKey != "" && pathsEqual(filePath, primaryKey) {
			if hasLexedData(req.Doc) {
				return req.Doc
			}
			if req.Source != "" && len(req.Source) <= maxLazyLexFileBytes {
				lexRes := lexer.Lex(req.Source)
				return &parser.Document{
					Lines:  lexRes.Lines,
					Tokens: lexRes.Tokens,
				}
			}
			return req.Doc
		}
		if req.LookupDoc != nil {
			return req.LookupDoc(filePath)
		}
		return nil
	}

	byFile := ParseOutput(decoded, primaryKey, tempPath, lookup)

	if execErr != nil {
		if ec, ok := errors.AsType[exitCoder](execErr); ok {
			code := ec.ExitCode()
			switch code {
			case 0, 1, 2:
				// Normal AU3Check exit codes (0=clean, 1=warnings, 2=syntax errors).
			case 3:
				// AU3Check exits with 3 on fatal/include errors (often still emitting valid diagnostics)
				// as well as usage errors. If diagnostics were parsed, surface them; otherwise report error.
				if !hasAnyDiagnostics(byFile) {
					return nil, fmt.Errorf("AU3Check exited with fatal status %d: %w", code, execErr)
				}
			default:
				if !hasAnyDiagnostics(byFile) {
					return nil, fmt.Errorf("AU3Check exited with status %d: %w", code, execErr)
				}
			}
		} else {
			// Process launch failure (e.g. exec.ErrNotFound, permission denied) or other fatal error.
			return nil, execErr
		}
	}

	// Final guard against superseding cancellation right before returning.
	if err := checkCtx.Err(); err != nil {
		return nil, err
	}

	return &Result{
		ByFile:    byFile,
		RawOutput: decoded,
		Skipped:   false,
	}, nil
}

func defaultExecFunc(ctx context.Context, exe string, args []string, dir string) ([]byte, error) {
	return execCommandBounded(ctx, exe, args, dir, DefaultMaxOutputBytes, defaultWaitDelay)
}

func execCommandBounded(
	ctx context.Context,
	exe string,
	args []string,
	dir string,
	maxOutputBytes int,
	waitDelay time.Duration,
) ([]byte, error) {
	cmd := exec.CommandContext(ctx, exe, args...)
	configureCommand(cmd)
	if waitDelay > 0 {
		cmd.WaitDelay = waitDelay
	}
	if dir != "" && dirExists(dir) {
		cmd.Dir = dir
	}
	out := newLimitedBuffer(maxOutputBytes)
	cmd.Stdout = out
	cmd.Stderr = out
	err := cmd.Run()
	return out.Bytes(), err
}

// limitedBuffer captures at most limit bytes while silently draining any excess
// bytes so the child process never blocks on a full pipe.
type limitedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func newLimitedBuffer(limit int) *limitedBuffer {
	return &limitedBuffer{limit: limit}
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.limit <= 0 {
		if len(p) > 0 {
			b.truncated = true
		}
		return len(p), nil
	}
	rem := b.limit - b.buf.Len()
	if rem <= 0 {
		if len(p) > 0 {
			b.truncated = true
		}
		return len(p), nil
	}
	if len(p) > rem {
		_, _ = b.buf.Write(p[:rem])
		b.truncated = true
		return len(p), nil
	}
	_, _ = b.buf.Write(p)
	return len(p), nil
}

func (b *limitedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Bytes()
}

func (b *limitedBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.truncated
}

func dirExists(dir string) bool {
	info, err := os.Stat(dir)
	return err == nil && info.IsDir()
}

func normalizeConfig(cfg Config) Config {
	out := cfg
	out.CheckPath = strings.TrimSpace(cfg.CheckPath)
	out.OutputCodePage = strings.TrimSpace(cfg.OutputCodePage)
	if out.MaxConcurrent <= 0 {
		out.MaxConcurrent = DefaultMaxConcurrent
	}
	if out.Timeout <= 0 {
		out.Timeout = DefaultTimeout
	}
	if len(cfg.IncludePaths) > 0 {
		out.IncludePaths = make([]string, 0, len(cfg.IncludePaths))
		for _, p := range cfg.IncludePaths {
			if trimmed := strings.TrimSpace(p); trimmed != "" {
				out.IncludePaths = append(out.IncludePaths, trimmed)
			}
		}
	} else {
		out.IncludePaths = nil
	}
	return out
}

func skippedResult(primaryKey string) *Result {
	byFile := make(map[string][]protocol.Diagnostic)
	if primaryKey != "" {
		byFile[primaryKey] = []protocol.Diagnostic{}
	}
	return &Result{
		ByFile:  byFile,
		Skipped: true,
	}
}

func hasAnyDiagnostics(byFile map[string][]protocol.Diagnostic) bool {
	for _, diags := range byFile {
		if len(diags) > 0 {
			return true
		}
	}
	return false
}

// ShouldIgnoreFile reports whether filePath should be excluded from AU3Check diagnostics
// (AutoIt Tidy `BackUp/` directories and `_old*.au3` backup files).
func ShouldIgnoreFile(filePath string) bool {
	trimmed := strings.TrimSpace(filePath)
	if trimmed == "" {
		return false
	}

	// Split on both '/' and '\' so Windows paths are recognized consistently on Linux CI too.
	parts := strings.FieldsFunc(trimmed, func(r rune) bool {
		return r == '/' || r == '\\'
	})
	if len(parts) == 0 {
		return false
	}

	// Check every directory component for "BackUp" (case-insensitive).
	for i := 0; i < len(parts)-1; i++ {
		if strings.EqualFold(parts[i], "BackUp") {
			return true
		}
	}

	// Check filename for `_old*.au3` backup suffix.
	base := parts[len(parts)-1]
	return oldBackupFileRe.MatchString(base)
}

// ParseOutput parses AU3Check text output into LSP Diagnostics grouped by resolved file path.
//
// Features:
//   - Handles arbitrary line/column numbers (including >10,000-line scripts) and both CRLF/LF.
//   - Remaps any diagnostics referencing tempPath back to primaryPath.
//   - Expands zero-width (line, col) positions to exact AST token spans via lookupDoc -> doc.TokenAt,
//     falling back to a visible non-empty range clamped to line length.
//   - Always initializes an entry for primaryPath (when non-empty) so callers clear stale diagnostics.
func ParseOutput(
	output, primaryPath, tempPath string,
	lookupDoc func(string) *parser.Document,
) map[string][]protocol.Diagnostic {
	byFile := make(map[string][]protocol.Diagnostic)
	canonicalToKey := make(map[string]string)

	if primaryPath != "" {
		byFile[primaryPath] = []protocol.Diagnostic{}
		if ck := canonicalPathKey(primaryPath); ck != "" {
			canonicalToKey[ck] = primaryPath
		}
	}

	if output == "" {
		return byFile
	}

	docCache := make(map[string]*parser.Document)
	getDoc := func(resolvedPath string) *parser.Document {
		if lookupDoc == nil {
			return nil
		}
		if d, ok := docCache[resolvedPath]; ok {
			return d
		}
		d := lookupDoc(resolvedPath)
		if !hasLexedData(d) {
			if lazy := loadEphemeralLexedDoc(resolvedPath); lazy != nil {
				d = lazy
			}
		}
		docCache[resolvedPath] = d
		return d
	}

	lines := strings.SplitSeq(output, "\n")
	for rawLine := range lines {
		line := strings.TrimRight(rawLine, "\r")
		if len(line) == 0 || line[0] != '"' {
			continue
		}

		m := au3CheckLineRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}

		scriptPath := strings.Clone(strings.TrimSpace(m[1]))
		line1, errLine := strconv.Atoi(m[2])
		col1, errCol := strconv.Atoi(m[3])
		if errLine != nil || errCol != nil {
			continue
		}

		line0 := max(line1-1, 0)
		col0 := max(col1-1, 0)

		severity := protocol.SeverityError
		if strings.EqualFold(m[4], "warning") {
			severity = protocol.SeverityWarning
		}
		message := strings.Clone(strings.TrimSpace(m[5]))

		resolvedPath := resolveOutputPath(scriptPath, primaryPath, tempPath, canonicalToKey)
		if resolvedPath == "" {
			continue
		}

		doc := getDoc(resolvedPath)
		diagRange := expandDiagnosticRange(line0, col0, message, doc)

		byFile[resolvedPath] = append(byFile[resolvedPath], protocol.Diagnostic{
			Range:    diagRange,
			Severity: severity,
			Source:   DiagnosticSource,
			Message:  message,
		})
	}

	return byFile
}

func hasLexedData(doc *parser.Document) bool {
	return doc != nil && doc.Lines != nil && len(doc.Tokens) > 0
}

// loadEphemeralLexedDoc reads and lexes a single on-disk file on demand so
// compacted or unindexed included files still receive accurate token-span range
// expansion without retaining their tokens or source in the workspace index.
func loadEphemeralLexedDoc(filePath string) *parser.Document {
	if filePath == "" || hasURIScheme(filePath) {
		return nil
	}
	info, err := os.Stat(filePath)
	if err != nil || info.IsDir() || info.Size() > maxLazyLexFileBytes {
		return nil
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil
	}
	lexRes := lexer.Lex(string(data))
	return &parser.Document{
		Lines:  lexRes.Lines,
		Tokens: lexRes.Tokens,
	}
}

func resolveOutputPath(scriptPath, primaryPath, tempPath string, canonicalToKey map[string]string) string {
	if tempPath != "" && pathsEqual(scriptPath, tempPath) {
		if primaryPath != "" {
			return primaryPath
		}
		return scriptPath
	}

	if primaryPath != "" && pathsEqual(scriptPath, primaryPath) {
		return primaryPath
	}

	if ck := canonicalPathKey(scriptPath); ck != "" {
		if existing, ok := canonicalToKey[ck]; ok {
			return existing
		}
		canonicalToKey[ck] = scriptPath
	}
	return scriptPath
}

// expandDiagnosticRange converts a 0-based (line0, col0) AU3Check location into a visible LSP Range.
// When a parsed AST is available, it expands to the exact token span via doc.TokenAt(line0, col0);
// if AU3Check points at the opening '(' of a named function diagnostic (e.g. "Foo(): undefined function"),
// it expands to the preceding identifier token. Otherwise it falls back to [col0, lineEnd]
// (or [lineEnd-1, lineEnd] at EOL, clamped to line length) or [col0, col0+1] when lines are unavailable.
func expandDiagnosticRange(line0, col0 int, message string, doc *parser.Document) protocol.Range {
	if line0 < 0 {
		line0 = 0
	}
	if col0 < 0 {
		col0 = 0
	}

	if doc != nil {
		if doc.Lines != nil && doc.Lines.LineCount() > 0 && line0 >= doc.Lines.LineCount() {
			line0 = doc.Lines.LineCount() - 1
		}

		if tok, ok := doc.TokenAt(line0, col0); ok && tok.Range.End.After(tok.Range.Start) {
			if tok.Kind == lexer.TokenLParen && message != "" {
				if ident, okIdent := precedingCallIdent(doc, tok, message); okIdent {
					tok = ident
				}
			}
			return protocol.Range{
				Start: protocol.Position{
					Line:      tok.Range.Start.Line,
					Character: tok.Range.Start.Character,
				},
				End: protocol.Position{
					Line:      tok.Range.End.Line,
					Character: tok.Range.End.Character,
				},
			}
		}

		if doc.Lines != nil {
			lineLen := doc.Lines.LineUTF16Len(line0)
			if lineLen <= 0 {
				return protocol.Range{
					Start: protocol.Position{Line: line0, Character: 0},
					End:   protocol.Position{Line: line0, Character: 0},
				}
			}
			if col0 < lineLen {
				return protocol.Range{
					Start: protocol.Position{Line: line0, Character: col0},
					End:   protocol.Position{Line: line0, Character: lineLen},
				}
			}
			return protocol.Range{
				Start: protocol.Position{Line: line0, Character: lineLen - 1},
				End:   protocol.Position{Line: line0, Character: lineLen},
			}
		}
	}

	return protocol.Range{
		Start: protocol.Position{Line: line0, Character: col0},
		End:   protocol.Position{Line: line0, Character: col0 + 1},
	}
}

func precedingCallIdent(doc *parser.Document, lparen lexer.Token, message string) (lexer.Token, bool) {
	if lparen.Range.Start.Character <= 0 {
		return lexer.Token{}, false
	}
	prev, ok := doc.TokenAt(lparen.Range.Start.Line, lparen.Range.Start.Character-1)
	if !ok || prev.Kind != lexer.TokenIdent || prev.Lower == "" {
		return lexer.Token{}, false
	}
	if prev.Range.End.Compare(lparen.Range.Start) != 0 {
		return lexer.Token{}, false
	}
	if strings.Contains(strings.ToLower(message), prev.Lower+"(") {
		return prev, true
	}
	return lexer.Token{}, false
}

// OwnerTracker tracks which owner documents produced diagnostics on which target files
// (including shared #include files), preventing ghost diagnostics on re-checks and closes
// while preserving diagnostics owned by other open documents.
//
// All methods are safe for concurrent use.
type OwnerTracker struct {
	mu          sync.Mutex
	byOwner     map[string]map[string][]protocol.Diagnostic // ownerCanon -> fileCanon -> diags
	byFile      map[string]map[string][]protocol.Diagnostic // fileCanon -> ownerCanon -> diags
	displayPath map[string]string                           // fileCanon -> preferred file path
}

// NewOwnerTracker creates an empty OwnerTracker.
func NewOwnerTracker() *OwnerTracker {
	return &OwnerTracker{
		byOwner:     make(map[string]map[string][]protocol.Diagnostic),
		byFile:      make(map[string]map[string][]protocol.Diagnostic),
		displayPath: make(map[string]string),
	}
}

// Update replaces the set of diagnostics owned by ownerKey with currentFiles and returns
// the map of every affected file -> merged diagnostics to publish via publishDiagnostics.
//
// Any file that ownerKey previously owned (such as the main file or a previously-errored
// #include file) and that now has zero diagnostics from all owners is explicitly emitted
// with an empty non-nil []protocol.Diagnostic{} slice so VS Code clears stale squiggles.
// If another open owner still holds diagnostics on a shared include file, those diagnostics
// are preserved in the returned publish map.
func (t *OwnerTracker) Update(
	ownerKey string,
	currentFiles map[string][]protocol.Diagnostic,
) map[string][]protocol.Diagnostic {
	ownerCanon := strings.Clone(canonicalKey(ownerKey))

	t.mu.Lock()
	defer t.mu.Unlock()

	affected := make(map[string]struct{})
	oldDisplay := make(map[string]string)

	// Record previously owned files and remove ownerKey's old entries.
	if prevOwned, ok := t.byOwner[ownerCanon]; ok {
		for fileCanon := range prevOwned {
			affected[fileCanon] = struct{}{}
			if dp, exists := t.displayPath[fileCanon]; exists {
				oldDisplay[fileCanon] = dp
			}
			if ownersForFile, exists := t.byFile[fileCanon]; exists {
				delete(ownersForFile, ownerCanon)
				if len(ownersForFile) == 0 {
					delete(t.byFile, fileCanon)
				}
			}
		}
		delete(t.byOwner, ownerCanon)
	}

	// Insert ownerKey's new non-empty diagnostic entries.
	newOwned := make(map[string][]protocol.Diagnostic)
	for filePath, diags := range currentFiles {
		fileCanon := strings.Clone(canonicalKey(filePath))
		if fileCanon == "" {
			continue
		}
		filePathCopy := strings.Clone(filePath)
		affected[fileCanon] = struct{}{}
		oldDisplay[fileCanon] = filePathCopy
		if len(diags) == 0 {
			continue
		}
		cloned := cloneDiagnostics(diags)
		newOwned[fileCanon] = cloned
		t.displayPath[fileCanon] = filePathCopy
		if t.byFile[fileCanon] == nil {
			t.byFile[fileCanon] = make(map[string][]protocol.Diagnostic)
		}
		t.byFile[fileCanon][ownerCanon] = cloned
	}

	if len(newOwned) > 0 {
		t.byOwner[ownerCanon] = newOwned
	}

	toPublish := make(map[string][]protocol.Diagnostic, len(affected))
	for fileCanon := range affected {
		dp := t.displayPath[fileCanon]
		if dp == "" {
			dp = oldDisplay[fileCanon]
		}
		merged := t.mergedDiagnosticsLocked(fileCanon)
		if len(merged) == 0 {
			delete(t.displayPath, fileCanon)
		}
		toPublish[dp] = merged
	}
	return toPublish
}

// ClearOwner removes all diagnostics owned by ownerKey (e.g. when a document is closed
// or diagnostics are disabled) and returns the sorted list of file paths that now have
// zero remaining diagnostics across all owners and should be cleared.
//
// Shared #include files that still have diagnostics owned by another open document are
// NOT included in toClear. Use RemoveOwner if you also need updated merged diagnostics
// for those still-active shared files.
func (t *OwnerTracker) ClearOwner(ownerKey string) []string {
	updates := t.RemoveOwner(ownerKey)
	if len(updates) == 0 {
		return nil
	}
	var toClear []string
	for filePath, diags := range updates {
		if len(diags) == 0 {
			toClear = append(toClear, filePath)
		}
	}
	slices.Sort(toClear)
	return toClear
}

// RemoveOwner removes all diagnostics owned by ownerKey and returns the publish map for
// every affected file: empty []protocol.Diagnostic{} for files that now have no owners,
// and remaining merged diagnostics for shared files still owned by other open documents.
func (t *OwnerTracker) RemoveOwner(ownerKey string) map[string][]protocol.Diagnostic {
	ownerCanon := canonicalKey(ownerKey)

	t.mu.Lock()
	defer t.mu.Unlock()

	prevOwned, ok := t.byOwner[ownerCanon]
	if !ok || len(prevOwned) == 0 {
		return nil
	}

	toPublish := make(map[string][]protocol.Diagnostic, len(prevOwned))
	delete(t.byOwner, ownerCanon)

	for fileCanon := range prevOwned {
		dp := t.displayPath[fileCanon]
		if ownersForFile, exists := t.byFile[fileCanon]; exists {
			delete(ownersForFile, ownerCanon)
			if len(ownersForFile) == 0 {
				delete(t.byFile, fileCanon)
			}
		}
		merged := t.mergedDiagnosticsLocked(fileCanon)
		if len(merged) == 0 {
			delete(t.displayPath, fileCanon)
		}
		if dp != "" {
			toPublish[dp] = merged
		}
	}
	return toPublish
}

// ClearAll removes all tracked owners and returns the sorted list of every file path
// that had diagnostics so the server can publish empty arrays for all of them.
func (t *OwnerTracker) ClearAll() []string {
	t.mu.Lock()
	defer t.mu.Unlock()

	if len(t.byFile) == 0 {
		return nil
	}
	toClear := make([]string, 0, len(t.byFile))
	for fileCanon := range t.byFile {
		if dp := t.displayPath[fileCanon]; dp != "" {
			toClear = append(toClear, dp)
		}
	}
	t.byOwner = make(map[string]map[string][]protocol.Diagnostic)
	t.byFile = make(map[string]map[string][]protocol.Diagnostic)
	t.displayPath = make(map[string]string)

	slices.Sort(toClear)
	return toClear
}

// DiagnosticsFor returns a snapshot of the current merged diagnostics for filePath.
func (t *OwnerTracker) DiagnosticsFor(filePath string) []protocol.Diagnostic {
	fileCanon := canonicalKey(filePath)
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.mergedDiagnosticsLocked(fileCanon)
}

func (t *OwnerTracker) mergedDiagnosticsLocked(fileCanon string) []protocol.Diagnostic {
	ownersForFile := t.byFile[fileCanon]
	if len(ownersForFile) == 0 {
		return []protocol.Diagnostic{}
	}

	owners := slices.Sorted(maps.Keys(ownersForFile))

	type diagDedupKey struct {
		startLine int
		startChar int
		endLine   int
		endChar   int
		severity  protocol.DiagnosticSeverity
		source    string
		message   string
	}
	seen := make(map[diagDedupKey]struct{})
	merged := make([]protocol.Diagnostic, 0)

	for _, owner := range owners {
		for _, d := range ownersForFile[owner] {
			key := diagDedupKey{
				startLine: d.Range.Start.Line,
				startChar: d.Range.Start.Character,
				endLine:   d.Range.End.Line,
				endChar:   d.Range.End.Character,
				severity:  d.Severity,
				source:    d.Source,
				message:   d.Message,
			}
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			merged = append(merged, d)
		}
	}
	return merged
}

func cloneDiagnostics(in []protocol.Diagnostic) []protocol.Diagnostic {
	if len(in) == 0 {
		return []protocol.Diagnostic{}
	}
	out := make([]protocol.Diagnostic, len(in))
	for i, d := range in {
		d.Source = strings.Clone(d.Source)
		d.Message = strings.Clone(d.Message)
		out[i] = d
	}
	return out
}

// ParseAU3CheckFlags sanitizes and validates AU3Check command-line parameters using a
// strict allowlist (-q, -d, -w, -w-, -v, -U, -I). Unsafe or unrecognized arguments are
// discarded, and no shell is ever invoked.
func ParseAU3CheckFlags(rawParams []string) []string {
	if len(rawParams) == 0 {
		return nil
	}

	// Flatten any compound items (e.g. "-d -w 1") while preserving standalone values after -I / -U.
	tokens := make([]string, 0, len(rawParams))
	for i := 0; i < len(rawParams); i++ {
		item := strings.TrimSpace(rawParams[i])
		if item == "" {
			continue
		}
		if item == "-I" && i+1 < len(rawParams) {
			next := strings.TrimSpace(rawParams[i+1])
			if !strings.HasPrefix(next, "-") {
				tokens = append(tokens, item, trimMatchingQuotes(next))
				i++
				continue
			}
		}
		if (item == "-U" || item == "-u") && i+1 < len(rawParams) {
			next := strings.TrimSpace(rawParams[i+1])
			if !strings.HasPrefix(next, "-") {
				tokens = append(tokens, item, trimMatchingQuotes(next))
				i++
				continue
			}
		}
		if strings.ContainsAny(item, " \t") {
			tokens = append(tokens, splitAU3CheckArgs(item)...)
		} else {
			tokens = append(tokens, trimMatchingQuotes(item))
		}
	}

	return sanitizeAU3CheckFlags(tokens)
}

func extractAU3CheckParams(req CheckRequest) []string {
	// Prefer the raw directive line from Doc.Tokens when present so flags like -U, -I, -v
	// are preserved even if the parser's Doc.AU3CheckParams only captures a subset.
	if req.Doc != nil && req.Doc.Lines != nil && len(req.Doc.Tokens) > 0 {
		rawDirective, found := lastDirectiveValueFromDoc(req.Doc, "#autoit3wrapper_au3check_parameters")
		if found {
			return sanitizeAU3CheckFlags(splitAU3CheckArgs(rawDirective))
		}
	}

	if req.Doc != nil && len(req.Doc.AU3CheckParams) > 0 {
		return ParseAU3CheckFlags(req.Doc.AU3CheckParams)
	}

	if req.Source != "" {
		if rawDirective, found := lastDirectiveValueFromSource(req.Source, "#autoit3wrapper_au3check_parameters"); found {
			return sanitizeAU3CheckFlags(splitAU3CheckArgs(rawDirective))
		}
	}

	return nil
}

func isAU3CheckDisabled(doc *parser.Document, source string) bool {
	var rawVal string
	var found bool

	if doc != nil && doc.Lines != nil && len(doc.Tokens) > 0 {
		rawVal, found = lastDirectiveValueFromDoc(doc, "#autoit3wrapper_run_au3check")
	} else if source != "" {
		rawVal, found = lastDirectiveValueFromSource(source, "#autoit3wrapper_run_au3check")
	} else if doc != nil && doc.Lines != nil {
		rawVal, found = lastDirectiveValueFromSource(doc.Lines.Source(), "#autoit3wrapper_run_au3check")
	}

	if !found {
		return false
	}

	// Strip trailing inline AutoIt comment (`;...`).
	rawVal, _, _ = strings.Cut(rawVal, ";")
	val := strings.ToLower(strings.TrimSpace(rawVal))
	switch val {
	case "n", "no", "0", "false":
		return true
	default:
		return false
	}
}

func lastDirectiveValueFromDoc(doc *parser.Document, lowerDirective string) (string, bool) {
	var val string
	found := false
	for _, tok := range doc.Tokens {
		if tok.Kind != lexer.TokenDirective || tok.Lower != lowerDirective {
			continue
		}
		lineText := doc.Lines.LineText(tok.Range.Start.Line)
		if _, after, ok := strings.Cut(lineText, "="); ok {
			val = after
			found = true
		}
	}
	return val, found
}

// lastDirectiveValueFromSource scans source lines outside `;` comments and nested `#cs...#ce`
// block comments, returning the value after `=` for the last matching directive.
func lastDirectiveValueFromSource(source, lowerDirective string) (string, bool) {
	var val string
	found := false
	blockDepth := 0

	lines := strings.SplitSeq(source, "\n")
	for rawLine := range lines {
		line := strings.TrimSpace(strings.TrimRight(rawLine, "\r"))
		if line == "" || line[0] == ';' {
			continue
		}
		if line[0] != '#' {
			continue
		}

		// Extract directive token `[#][A-Za-z0-9_-]+`.
		end := 1
		for end < len(line) && isDirectiveIdentByte(line[end]) {
			end++
		}
		dir := strings.ToLower(line[:end])

		if dir == "#cs" || dir == "#comments-start" {
			if end == len(line) || line[end] == ' ' || line[end] == '\t' || line[end] == ';' {
				blockDepth++
				continue
			}
		}
		if dir == "#ce" || dir == "#comments-end" {
			if end == len(line) || line[end] == ' ' || line[end] == '\t' || line[end] == ';' {
				if blockDepth > 0 {
					blockDepth--
				}
				continue
			}
		}
		if blockDepth > 0 {
			continue
		}

		if dir == lowerDirective {
			rest := line[end:]
			if _, after, ok := strings.Cut(rest, "="); ok {
				val = after
				found = true
			}
		}
	}
	return val, found
}

func isDirectiveIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') ||
		(b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') ||
		b == '_' || b == '-'
}

// splitAU3CheckArgs splits a directive parameter string into tokens, respecting
// single/double quotes without treating backslashes as escapes (so Windows paths
// remain intact) and stopping at unquoted AutoIt `;` comments.
func splitAU3CheckArgs(raw string) []string {
	var args []string
	var cur strings.Builder
	var quote byte
	inToken := false

	for i := 0; i < len(raw); i++ {
		b := raw[i]
		if quote != 0 {
			if b == quote {
				quote = 0
				continue
			}
			cur.WriteByte(b)
			continue
		}

		if b == ';' {
			// Unquoted semicolon starts an AutoIt3 line comment.
			break
		}
		if b == '"' || b == '\'' {
			quote = b
			inToken = true
			continue
		}
		if b == ' ' || b == '\t' || b == '\r' || b == '\n' {
			if inToken {
				args = append(args, cur.String())
				cur.Reset()
				inToken = false
			}
			continue
		}
		cur.WriteByte(b)
		inToken = true
	}

	if inToken {
		args = append(args, cur.String())
	}
	return args
}

func sanitizeAU3CheckFlags(tokens []string) []string {
	var out []string
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		switch {
		case tok == "-q" || tok == "-d":
			out = append(out, tok)

		case tok == "-w" || tok == "-w-":
			if i+1 < len(tokens) && isAllDigits(tokens[i+1]) {
				out = append(out, tok, tokens[i+1])
				i++
			}
		case strings.HasPrefix(tok, "-w-") && len(tok) > 3 && isAllDigits(tok[3:]):
			out = append(out, "-w-", tok[3:])
		case strings.HasPrefix(tok, "-w") && !strings.HasPrefix(tok, "-w-") && len(tok) > 2 && isAllDigits(tok[2:]):
			out = append(out, "-w", tok[2:])

		case tok == "-v":
			if i+1 < len(tokens) && isAllDigits(tokens[i+1]) {
				out = append(out, "-v", tokens[i+1])
				i++
			}
		case strings.HasPrefix(tok, "-v") && len(tok) > 2 && isAllDigits(tok[2:]):
			out = append(out, "-v", tok[2:])

		case tok == "-U" || tok == "-u":
			if i+1 < len(tokens) && !strings.HasPrefix(tokens[i+1], "-") && isSafePathValue(tokens[i+1]) {
				out = append(out, tok, tokens[i+1])
				i++
			} else {
				out = append(out, "-U")
			}

		case tok == "-I":
			if i+1 < len(tokens) && !strings.HasPrefix(tokens[i+1], "-") && isSafePathValue(tokens[i+1]) {
				out = append(out, "-I", tokens[i+1])
				i++
			}
		case strings.HasPrefix(tok, "-I") && len(tok) > 2:
			dir := trimMatchingQuotes(tok[2:])
			if isSafePathValue(dir) {
				out = append(out, "-I", dir)
			}
		}
	}
	return out
}

func buildAU3CheckArgs(
	includePaths []string,
	origDir string,
	useTempFile bool,
	extraParams []string,
	targetPath string,
) []string {
	args := make([]string, 0, 2+len(includePaths)*2+len(extraParams)+2)
	// Always ensure -q is present so AU3Check suppresses its verbose banner.
	args = append(args, "-q")

	seenInclude := make(map[string]struct{})
	addInclude := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" || !isSafePathValue(dir) {
			return
		}
		ck := canonicalPathKey(dir)
		if ck != "" {
			if _, dup := seenInclude[ck]; dup {
				return
			}
			seenInclude[ck] = struct{}{}
		}
		args = append(args, "-I", dir)
	}

	// When checking a temp copy, include the original document's directory first
	// so relative #include "..." directives resolve identically to the real file.
	if useTempFile && origDir != "" {
		addInclude(origDir)
	}

	for _, inc := range includePaths {
		addInclude(inc)
	}

	for i := 0; i < len(extraParams); i++ {
		p := extraParams[i]
		if p == "-q" {
			// Already added above; avoid duplicates.
			continue
		}
		if p == "-I" && i+1 < len(extraParams) {
			addInclude(extraParams[i+1])
			i++
			continue
		}
		args = append(args, p)
	}

	args = append(args, targetPath)
	return args
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isSafePathValue(s string) bool {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return false
	}
	switch trimmed {
	case "&&", "||", "|", ";", ">", "<", ">>":
		return false
	}
	if strings.Contains(trimmed, "$(") || strings.ContainsAny(trimmed, "`|") {
		return false
	}
	for i := 0; i < len(trimmed); i++ {
		b := trimmed[i]
		if b < 0x20 || b == 0x7f {
			return false
		}
	}
	return true
}

func trimMatchingQuotes(s string) string {
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

func safeTempFileName(origPath string) string {
	base := pathBase(origPath)
	if base == "" || base == "." || base == ".." {
		return "check.au3"
	}
	if strings.ContainsAny(base, `\/:*?"<>|`) {
		return "check.au3"
	}
	for i := 0; i < len(base); i++ {
		if base[i] < 0x20 || base[i] == 0x7f {
			return "check.au3"
		}
	}
	if !strings.HasSuffix(strings.ToLower(base), ".au3") {
		base += ".au3"
	}
	return base
}

func documentFlightKey(filePath string, uri protocol.DocumentURI) string {
	if ck := canonicalPathKey(filePath); ck != "" {
		return ck
	}
	return canonicalKey(uri)
}

func canonicalKey(s string) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return ""
	}
	if hasURIScheme(trimmed) {
		return normalizeURIKey(trimmed)
	}
	return canonicalPathKey(trimmed)
}

func normalizeURIKey(uri string) string {
	if strings.HasPrefix(strings.ToLower(uri), "file://") {
		if runtime.GOOS == "windows" {
			return strings.ToLower(uri)
		}
	}
	return uri
}

func hasURIScheme(s string) bool {
	idx := strings.IndexByte(s, ':')
	if idx <= 1 {
		// idx <= 1 catches Windows drive letters like "C:\...".
		return false
	}
	for i := range idx {
		c := s[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isAlpha {
			return false
		}
		if !isAlpha && !isDigit && c != '+' && c != '-' && c != '.' {
			return false
		}
	}
	return true
}

func isWindowsStylePath(p string) bool {
	if len(p) >= 2 && isASCIIAlpha(p[0]) && p[1] == ':' {
		return true
	}
	if len(p) >= 3 && p[0] == '/' && isASCIIAlpha(p[1]) && p[2] == ':' {
		return true
	}
	if strings.HasPrefix(p, `\\`) || strings.ContainsRune(p, '\\') {
		return true
	}
	return false
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func canonicalPathKey(p string) string {
	s := strings.TrimSpace(p)
	if s == "" {
		return ""
	}
	if hasURIScheme(s) {
		return normalizeURIKey(s)
	}

	winStyle := runtime.GOOS == "windows" || isWindowsStylePath(s)
	if winStyle {
		if len(s) >= 3 && s[0] == '/' && isASCIIAlpha(s[1]) && s[2] == ':' {
			s = s[1:]
		}
		isUNC := strings.HasPrefix(s, `\\`) || strings.HasPrefix(s, `//`)
		s = strings.ReplaceAll(s, `\`, `/`)
		cleaned := path.Clean(s)
		if isUNC && !strings.HasPrefix(cleaned, "//") {
			if strings.HasPrefix(cleaned, "/") {
				cleaned = "/" + cleaned
			} else {
				cleaned = "//" + cleaned
			}
		}
		return strings.ToLower(cleaned)
	}

	return path.Clean(s)
}

func pathsEqual(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if canonicalPathKey(a) == canonicalPathKey(b) {
		return true
	}
	// Fallback for symlinks or Windows 8.3 short paths when both paths exist on disk.
	fiA, errA := os.Stat(a)
	if errA != nil {
		return false
	}
	fiB, errB := os.Stat(b)
	if errB != nil {
		return false
	}
	return os.SameFile(fiA, fiB)
}

func pathDir(p string) string {
	s := strings.TrimSpace(p)
	if s == "" {
		return ""
	}
	if isWindowsStylePath(s) {
		idx := strings.LastIndexAny(s, `\/`)
		if idx < 0 {
			return ""
		}
		if idx == 2 && isASCIIAlpha(s[0]) && s[1] == ':' {
			return s[:3]
		}
		return s[:idx]
	}
	dir := filepath.Dir(s)
	if dir == "." && !strings.ContainsRune(s, filepath.Separator) {
		return ""
	}
	return dir
}

func pathBase(p string) string {
	s := strings.TrimSpace(p)
	if s == "" {
		return ""
	}
	idx := strings.LastIndexAny(s, `\/`)
	if idx < 0 {
		return s
	}
	return s[idx+1:]
}

func stripUTF8BOM(raw []byte) []byte {
	return bytes.TrimPrefix(raw, utf8BOMBytes)
}

func stripUTF8BOMString(s string) string {
	return strings.TrimPrefix(s, "\uFEFF")
}

// parseCodePage translates common code page names/numbers into a Windows code page ID.
// Returns (0, true, true) for "" or "auto", (cp, false, true) for recognized explicit
// code pages, and (0, false, false) for unrecognized values.
func parseCodePage(codePage string) (cp uint32, isAuto bool, ok bool) {
	s := strings.ToLower(strings.TrimSpace(codePage))
	if s == "" || s == "auto" {
		return 0, true, true
	}

	switch s {
	case "utf8", "utf-8", "utf_8":
		return cpUTF8, false, true
	case "gbk", "gb2312", "gb_2312", "gb2312-80":
		return 936, false, true
	case "gb18030", "gb-18030":
		return 54936, false, true
	case "big5", "big-5":
		return 950, false, true
	case "shift_jis", "shift-jis", "sjis", "ms932":
		return 932, false, true
	case "euc-kr", "euckr", "ks_c_5601-1987":
		return 949, false, true
	case "latin1", "iso-8859-1", "iso8859-1", "iso88591":
		return 1252, false, true
	case "ascii", "us-ascii":
		return 20127, false, true
	}

	numStr := s
	for _, prefix := range []string{"windows-", "windows", "win-", "win", "cp", "ibm"} {
		if after, found := strings.CutPrefix(numStr, prefix); found {
			numStr = after
			break
		}
	}

	if !isAllDigits(numStr) {
		return 0, false, false
	}
	n, err := strconv.ParseUint(numStr, 10, 32)
	if err != nil || n == 0 || n > 65535 {
		return 0, false, false
	}
	return uint32(n), false, true
}
