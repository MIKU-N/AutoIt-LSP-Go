package server

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/au3check"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/builtins"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/parser"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/protocol"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/workspace"
)

const syntaxDiagnosticSource = "autoit-lsp"

// scheduleDiagnostics debounces diagnostic execution for uri (used for on-type edits).
func (s *Server) scheduleDiagnostics(uri protocol.DocumentURI, useTempFile bool) {
	if builtins.IsVirtualStubURI(uri) {
		return
	}
	cfg := s.getSettings()
	if !cfg.EnableDiagnostics {
		return
	}

	ck := workspace.CanonicalURI(uri)
	if ck == "" {
		return
	}

	delayMs := cfg.Diagnostics.DebounceMs
	if delayMs <= 0 {
		delayMs = defaultDebounceMs
	}
	delay := time.Duration(delayMs) * time.Millisecond

	s.diagMu.Lock()
	defer s.diagMu.Unlock()

	if s.diagStopped {
		return
	}
	if prev, ok := s.timers[ck]; ok {
		prev.Stop()
	}

	gen := s.bumpDiagGenLocked(ck)

	var timer *time.Timer
	timer = time.AfterFunc(delay, func() {
		s.diagMu.Lock()
		if s.diagStopped || s.diagGen[ck] != gen {
			s.diagMu.Unlock()
			return
		}
		if s.timers[ck] == timer {
			delete(s.timers, ck)
		}
		ctx := s.diagCtx
		s.diagWG.Add(1)
		s.diagMu.Unlock()

		defer s.diagWG.Done()
		s.runDiagnostics(ctx, uri, useTempFile, gen)
	})
	s.timers[ck] = timer
}

// triggerDiagnostics runs diagnostics immediately in a background goroutine (used on open, save,
// reverse-include updates, and configuration reloads).
func (s *Server) triggerDiagnostics(uri protocol.DocumentURI, useTempFile bool) {
	if builtins.IsVirtualStubURI(uri) {
		return
	}
	cfg := s.getSettings()
	if !cfg.EnableDiagnostics {
		return
	}

	ck := workspace.CanonicalURI(uri)
	if ck == "" {
		return
	}

	s.diagMu.Lock()
	if s.diagStopped {
		s.diagMu.Unlock()
		return
	}
	if prev, ok := s.timers[ck]; ok {
		prev.Stop()
		delete(s.timers, ck)
	}
	gen := s.bumpDiagGenLocked(ck)
	ctx := s.diagCtx
	s.diagWG.Add(1)
	s.diagMu.Unlock()

	go func() {
		defer s.diagWG.Done()
		s.runDiagnostics(ctx, uri, useTempFile, gen)
	}()
}

// runDiagnostics executes AU3Check (or falls back to parser syntax errors when AU3Check is
// unavailable), updates OwnerTracker atomically if this run is still current, and publishes
// all affected files' diagnostics.
func (s *Server) runDiagnostics(ctx context.Context, uri protocol.DocumentURI, useTempFile bool, gen uint64) {
	if ctx == nil || ctx.Err() != nil || builtins.IsVirtualStubURI(uri) {
		return
	}

	cfg := s.getSettings()
	if !cfg.EnableDiagnostics {
		return
	}

	ck := workspace.CanonicalURI(uri)
	if ck == "" || !s.isCurrentDiagGen(ck, gen) || !s.ws.IsOpen(uri) {
		return
	}

	source, _, hasSource := s.ws.GetSource(uri)
	if !hasSource {
		return
	}
	doc, _ := s.ws.GetDocument(uri)
	filePath := workspace.URIToPath(uri)

	var byFile map[string][]protocol.Diagnostic
	if s.shouldRunAU3Check(cfg) {
		req := au3check.CheckRequest{
			FilePath:    filePath,
			URI:         uri,
			Source:      source,
			UseTempFile: useTempFile || filePath == "",
			Doc:         doc,
			LookupDoc: func(p string) *parser.Document {
				d, _ := s.ws.GetDocumentByPath(p)
				return d
			},
		}

		res, err := s.runner.Check(ctx, req)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
				return
			}
			if s.execFunc == nil && (errors.Is(err, os.ErrNotExist) || errors.Is(err, exec.ErrNotFound)) {
				s.logMissingCheckPathOnce(s.effectiveCheckPath(cfg))
				byFile = buildSyntaxDiagnostics(filePath, uri, doc)
			} else {
				s.logWarn("AU3Check failed for %s: %v", uri, err)
				return
			}
		} else if res != nil {
			byFile = res.ByFile
		}
	} else {
		byFile = buildSyntaxDiagnostics(filePath, uri, doc)
	}

	// Atomically verify staleness + update OwnerTracker under diagMu so a concurrent
	// didClose or newer edit can never be overwritten by an older diagnostic result.
	s.diagMu.Lock()
	stale := s.diagStopped || gen == 0 || s.diagGen[ck] != gen || !s.ws.IsOpen(uri) || !s.getSettings().EnableDiagnostics
	var toPublish map[string][]protocol.Diagnostic
	if !stale {
		toPublish = s.owners.Update(ck, byFile)
	}
	s.diagMu.Unlock()

	if stale || len(toPublish) == 0 {
		return
	}

	s.publishDiagnosticsMap(toPublish)
}

func (s *Server) shouldRunAU3Check(cfg Settings) bool {
	if s.execFunc != nil {
		return true
	}
	checkPath := s.effectiveCheckPath(cfg)
	if checkPath == "" {
		return false
	}
	if isExecutableAvailable(checkPath) {
		return true
	}
	s.logMissingCheckPathOnce(checkPath)
	return false
}

func (s *Server) logMissingCheckPathOnce(checkPath string) {
	if checkPath == "" {
		return
	}
	s.stateMu.Lock()
	alreadyWarned := s.warnedCheckPath == checkPath
	if !alreadyWarned {
		s.warnedCheckPath = checkPath
	}
	s.stateMu.Unlock()

	if !alreadyWarned {
		s.logWarn("AU3Check executable not found at %q; falling back to built-in syntax diagnostics", checkPath)
	}
}

func buildSyntaxDiagnostics(filePath string, uri protocol.DocumentURI, doc *parser.Document) map[string][]protocol.Diagnostic {
	primaryKey := filePath
	if primaryKey == "" {
		primaryKey = uri
	}
	if primaryKey == "" {
		return nil
	}

	if au3check.ShouldIgnoreFile(filePath) || doc == nil || len(doc.SyntaxErrors) == 0 {
		return map[string][]protocol.Diagnostic{
			primaryKey: {},
		}
	}

	diags := make([]protocol.Diagnostic, 0, len(doc.SyntaxErrors))
	for _, se := range doc.SyntaxErrors {
		r := toProtoRange(se.Range)
		if r.Start == r.End {
			r.End.Character++
		}
		diags = append(diags, protocol.Diagnostic{
			Range:    r,
			Severity: protocol.SeverityError,
			Source:   syntaxDiagnosticSource,
			Message:  se.Message,
		})
	}

	return map[string][]protocol.Diagnostic{
		primaryKey: diags,
	}
}

// clearDiagnosticsOnClose cancels pending timers/AU3Check for uri, removes its owned
// diagnostics, closes the document in the workspace, and publishes cleared/updated diagnostics.
func (s *Server) clearDiagnosticsOnClose(uri protocol.DocumentURI) {
	ck := workspace.CanonicalURI(uri)
	filePath := workspace.URIToPath(uri)

	var updates map[string][]protocol.Diagnostic
	if ck != "" {
		s.diagMu.Lock()
		if t, ok := s.timers[ck]; ok {
			t.Stop()
			delete(s.timers, ck)
		}
		delete(s.diagGen, ck)
		delete(s.recentSaves, ck)
		updates = s.owners.RemoveOwner(ck)
		s.diagMu.Unlock()
	}

	s.runner.Cancel(filePath, uri)

	// Resolve URIs before CloseDocument so the closed buffer's exact client URI is preserved.
	var payloads []protocol.PublishDiagnosticsParams
	if len(updates) > 0 {
		payloads = s.buildPublishPayloads(updates)
	}

	s.ws.CloseDocument(uri)
	s.sendPublishPayloads(payloads)
}

// clearAllDiagnostics cancels all pending diagnostic runs and publishes empty diagnostics
// for every previously tracked file (e.g. when `autoit.enableDiagnostics` is turned off).
func (s *Server) clearAllDiagnostics() {
	openURIs := s.ws.OpenURIs()

	s.diagMu.Lock()
	for k, t := range s.timers {
		t.Stop()
		delete(s.timers, k)
	}
	clear(s.diagGen)
	clear(s.recentSaves)
	toClear := s.owners.ClearAll()
	s.diagMu.Unlock()

	for _, u := range openURIs {
		s.runner.Cancel(workspace.URIToPath(u), u)
	}

	if len(toClear) == 0 {
		return
	}

	clearMap := make(map[string][]protocol.Diagnostic, len(toClear))
	for _, f := range toClear {
		clearMap[f] = []protocol.Diagnostic{}
	}
	s.publishDiagnosticsMap(clearMap)
}

func (s *Server) bumpDiagGenLocked(ck string) uint64 {
	s.nextDiagGen++
	gen := s.nextDiagGen
	s.diagGen[ck] = gen
	return gen
}

func (s *Server) recordRecentSave(ck string) {
	if ck == "" {
		return
	}
	now := time.Now()
	s.diagMu.Lock()
	s.recentSaves[ck] = now
	s.diagMu.Unlock()
}

func (s *Server) wasRecentlySaved(ck string) bool {
	if ck == "" {
		return false
	}
	now := time.Now()
	s.diagMu.Lock()
	ts, ok := s.recentSaves[ck]
	if ok && now.Sub(ts) > recentSaveWindow {
		delete(s.recentSaves, ck)
		ok = false
	}
	s.diagMu.Unlock()
	return ok
}

func (s *Server) cleanDiagGenForDeleted(ck string) {
	if ck == "" {
		return
	}
	prefix := strings.TrimRight(ck, "/") + "/"
	s.diagMu.Lock()
	defer s.diagMu.Unlock()
	for k := range s.diagGen {
		if k == ck || strings.HasPrefix(k, prefix) {
			delete(s.diagGen, k)
			if t, ok := s.timers[k]; ok {
				t.Stop()
				delete(s.timers, k)
			}
		}
	}
	for k := range s.recentSaves {
		if k == ck || strings.HasPrefix(k, prefix) {
			delete(s.recentSaves, k)
		}
	}
}

func (s *Server) isCurrentDiagGen(canonicalURI string, gen uint64) bool {
	s.diagMu.Lock()
	ok := !s.diagStopped && gen != 0 && s.diagGen[canonicalURI] == gen
	s.diagMu.Unlock()
	return ok
}

func (s *Server) publishDiagnosticsMap(byFile map[string][]protocol.Diagnostic) {
	if len(byFile) == 0 {
		return
	}
	payloads := s.buildPublishPayloads(byFile)
	s.sendPublishPayloads(payloads)
}

func (s *Server) buildPublishPayloads(byFile map[string][]protocol.Diagnostic) []protocol.PublishDiagnosticsParams {
	keys := slices.Sorted(maps.Keys(byFile))

	payloads := make([]protocol.PublishDiagnosticsParams, 0, len(keys))
	for _, fileKey := range keys {
		targetURI := s.fileKeyToURI(fileKey)
		if targetURI == "" {
			continue
		}
		diags := byFile[fileKey]
		if diags == nil {
			diags = []protocol.Diagnostic{}
		}
		payloads = append(payloads, protocol.PublishDiagnosticsParams{
			URI:         targetURI,
			Diagnostics: diags,
		})
	}
	return payloads
}

func (s *Server) sendPublishPayloads(payloads []protocol.PublishDiagnosticsParams) {
	conn := s.getConn()
	if conn == nil || len(payloads) == 0 {
		return
	}
	for _, p := range payloads {
		if err := conn.PublishDiagnostics(p); err != nil {
			s.logDebug("publishDiagnostics failed for %s: %v", p.URI, err)
		}
	}
}

// fileKeyToURI converts an OwnerTracker file key (filesystem path or URI for untitled buffers)
// back to a DocumentURI, preferring the exact client-supplied URI of any matching indexed/open doc.
func (s *Server) fileKeyToURI(fileKey string) protocol.DocumentURI {
	trimmed := strings.TrimSpace(fileKey)
	if trimmed == "" {
		return ""
	}
	if hasURIScheme(trimmed) {
		if doc, ok := s.ws.GetDocument(trimmed); ok && doc != nil && doc.URI != "" {
			return doc.URI
		}
		return trimmed
	}
	if doc, ok := s.ws.GetDocumentByPath(trimmed); ok && doc != nil && doc.URI != "" {
		return doc.URI
	}
	return workspace.PathToURI(trimmed)
}

// needsTempFile reports whether uri must be checked via a temporary copy (untitled buffer,
// nonexistent file, or dirty in-memory buffer whose contents differ from disk).
func (s *Server) needsTempFile(uri protocol.DocumentURI) bool {
	p := workspace.URIToPath(uri)
	if p == "" {
		return true
	}
	diskBytes, err := os.ReadFile(p)
	if err != nil {
		return true
	}
	openText, _, ok := s.ws.GetSource(uri)
	if !ok {
		return false
	}
	return string(diskBytes) != openText
}

func isExecutableAvailable(exePath string) bool {
	trimmed := strings.TrimSpace(exePath)
	if trimmed == "" {
		return false
	}
	if fileExists(trimmed) {
		return true
	}
	if !strings.ContainsAny(trimmed, `/\`) {
		_, err := exec.LookPath(trimmed)
		return err == nil
	}
	return false
}

func hasURIScheme(s string) bool {
	idx := strings.IndexByte(s, ':')
	if idx <= 1 {
		// Reject empty scheme and single-letter Windows drives like "C:\...".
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
