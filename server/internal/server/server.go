// Package server wires the AutoIt3 lexer, parser, workspace index, builtins registry,
// and AU3Check diagnostics runner into an LSP 3.17 language server.
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/au3check"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/builtins"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/protocol"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/workspace"
)

const (
	defaultDebounceMs     = 400
	defaultIncludeDepth   = 4
	defaultWorkspaceLimit = 200
	recentSaveWindow      = 2 * time.Second
)

type logLevel int

const (
	logLevelError logLevel = iota
	logLevelWarn
	logLevelInfo
	logLevelDebug
)

func parseLogLevel(raw string) logLevel {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "error":
		return logLevelError
	case "warn", "warning":
		return logLevelWarn
	case "debug":
		return logLevelDebug
	default:
		return logLevelInfo
	}
}

// Options configures a new AutoIt3 LSP Server instance.
type Options struct {
	Version   string
	Logger    *log.Logger
	LogToFile bool
	ExecFunc  func(ctx context.Context, exe string, args []string, dir string) ([]byte, error)
}

// Settings mirrors the `autoit` configuration payload sent by the VS Code client
// via `initializationOptions.autoit` and `workspace/didChangeConfiguration`.
type Settings struct {
	AIPath            string              `json:"aiPath"`
	WrapperPath       string              `json:"wrapperPath"`
	CheckPath         string              `json:"checkPath"`
	HelpPath          string              `json:"helpPath"`
	InfoPath          string              `json:"infoPath"`
	KodaPath          string              `json:"kodaPath"`
	IncludePaths      []string            `json:"includePaths"`
	EntryPoints       []string            `json:"entryPoints"`
	EnableDiagnostics bool                `json:"enableDiagnostics"`
	Diagnostics       DiagnosticsSettings `json:"diagnostics"`
	Workspace         WorkspaceSettings   `json:"workspace"`
	Definition        DefinitionSettings  `json:"definition"`
	Completion        CompletionSettings  `json:"completion"`
	LSP               LSPSettings         `json:"lsp"`
	OutputCodePage    string              `json:"outputCodePage"`
}

// DiagnosticsSettings configures live and on-save diagnostics behavior.
type DiagnosticsSettings struct {
	OnType        bool `json:"onType"`
	DebounceMs    int  `json:"debounceMs"`
	MaxConcurrent int  `json:"maxConcurrent"`
}

// WorkspaceSettings configures background workspace scanning.
type WorkspaceSettings struct {
	EnableBackgroundIndex bool     `json:"enableBackgroundIndex"`
	MaxFiles              int      `json:"maxFiles"`
	Exclude               []string `json:"exclude"`
}

// DefinitionSettings configures Go to Definition fallback behavior.
type DefinitionSettings struct {
	FallbackToWorkspace bool `json:"fallbackToWorkspace"`
}

// CompletionSettings configures completion auto-import behavior.
type CompletionSettings struct {
	AutoInsertInclude bool `json:"autoInsertInclude"`
}

// LSPSettings configures server logging verbosity.
type LSPSettings struct {
	LogLevel string `json:"logLevel"`
}

func defaultSettings() Settings {
	return Settings{
		EnableDiagnostics: true,
		Diagnostics: DiagnosticsSettings{
			OnType:        true,
			DebounceMs:    defaultDebounceMs,
			MaxConcurrent: au3check.DefaultMaxConcurrent,
		},
		Workspace: WorkspaceSettings{
			EnableBackgroundIndex: true,
			MaxFiles:              workspace.DefaultMaxFiles,
			Exclude: []string{
				"**/node_modules/**",
				"**/.git/**",
				"**/BackUp/**",
				"**/_old*.au3",
				"**/dist/**",
				"**/build/**",
			},
		},
		Definition: DefinitionSettings{
			FallbackToWorkspace: true,
		},
		Completion: CompletionSettings{
			AutoInsertInclude: true,
		},
		LSP: LSPSettings{
			LogLevel: "info",
		},
		OutputCodePage: "auto",
	}
}

func cloneSettings(s Settings) Settings {
	out := s
	if s.IncludePaths != nil {
		out.IncludePaths = append([]string(nil), s.IncludePaths...)
	}
	if s.EntryPoints != nil {
		out.EntryPoints = append([]string(nil), s.EntryPoints...)
	}
	if s.Workspace.Exclude != nil {
		out.Workspace.Exclude = append([]string(nil), s.Workspace.Exclude...)
	}
	return out
}

func normalizeSettings(s Settings) Settings {
	s.AIPath = strings.TrimSpace(s.AIPath)
	s.WrapperPath = strings.TrimSpace(s.WrapperPath)
	s.CheckPath = strings.TrimSpace(s.CheckPath)
	s.HelpPath = strings.TrimSpace(s.HelpPath)
	s.InfoPath = strings.TrimSpace(s.InfoPath)
	s.KodaPath = strings.TrimSpace(s.KodaPath)
	s.OutputCodePage = strings.TrimSpace(s.OutputCodePage)
	if s.OutputCodePage == "" {
		s.OutputCodePage = "auto"
	}
	if s.Diagnostics.DebounceMs <= 0 {
		s.Diagnostics.DebounceMs = defaultDebounceMs
	}
	if s.Diagnostics.MaxConcurrent <= 0 {
		s.Diagnostics.MaxConcurrent = au3check.DefaultMaxConcurrent
	}
	if s.Diagnostics.MaxConcurrent > 8 {
		s.Diagnostics.MaxConcurrent = 8
	}
	if s.Workspace.MaxFiles < 0 {
		s.Workspace.MaxFiles = workspace.DefaultMaxFiles
	}
	if strings.TrimSpace(s.LSP.LogLevel) == "" {
		s.LSP.LogLevel = "info"
	}
	return s
}

// Server implements protocol.Handler for the AutoIt3 LSP 3.17 language server.
type Server struct {
	version   string
	logger    *log.Logger
	logToFile bool
	execFunc  func(ctx context.Context, exe string, args []string, dir string) ([]byte, error)

	builtins *builtins.Registry
	ws       *workspace.Workspace
	runner   *au3check.Runner
	owners   *au3check.OwnerTracker

	connMu sync.RWMutex
	conn   *protocol.Conn

	stateMu          sync.RWMutex
	shutdownReceived bool
	exitCode         int
	roots            []string
	settings         Settings
	logLvl           logLevel
	warnedCheckPath  string

	scanMu      sync.Mutex
	scanStopped bool
	scanCancel  context.CancelFunc
	scanWG      sync.WaitGroup

	stdlibMu      sync.Mutex
	stdlibStopped bool
	stdlibCancel  context.CancelFunc
	stdlibWG      sync.WaitGroup

	diagMu      sync.Mutex
	diagStopped bool
	timers      map[string]*time.Timer
	nextDiagGen uint64
	diagGen     map[string]uint64
	recentSaves map[string]time.Time
	diagCtx     context.Context
	diagCancel  context.CancelFunc
	diagWG      sync.WaitGroup
}

// New constructs a new AutoIt3 LSP Server.
func New(opts Options) *Server {
	ver := strings.TrimSpace(opts.Version)
	if ver == "" {
		ver = "0.2.3"
	}
	logger := opts.Logger
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}

	cfg := defaultSettings()
	ws := workspace.NewWorkspace(workspace.Config{
		MaxFiles:              cfg.Workspace.MaxFiles,
		ExcludeGlobs:          cfg.Workspace.Exclude,
		EnableBackgroundIndex: cfg.Workspace.EnableBackgroundIndex,
	})

	diagCtx, diagCancel := context.WithCancel(context.Background())

	s := &Server{
		version:     ver,
		logger:      logger,
		logToFile:   opts.LogToFile,
		execFunc:    opts.ExecFunc,
		builtins:    builtins.Default(),
		ws:          ws,
		owners:      au3check.NewOwnerTracker(),
		settings:    cfg,
		logLvl:      parseLogLevel(cfg.LSP.LogLevel),
		timers:      make(map[string]*time.Timer),
		diagGen:     make(map[string]uint64),
		recentSaves: make(map[string]time.Time),
		diagCtx:     diagCtx,
		diagCancel:  diagCancel,
	}

	s.runner = au3check.NewRunner(s.buildRunnerConfig(cfg))
	return s
}

// AttachConn binds the JSON-RPC transport connection used for server->client notifications.
func (s *Server) AttachConn(conn *protocol.Conn) {
	s.connMu.Lock()
	s.conn = conn
	s.connMu.Unlock()
}

func (s *Server) getConn() *protocol.Conn {
	s.connMu.RLock()
	c := s.conn
	s.connMu.RUnlock()
	return c
}

// ExitCode returns the LSP process exit code (0 on clean shutdown+exit, 1 if exit occurred
// without a preceding shutdown request).
func (s *Server) ExitCode() int {
	s.stateMu.RLock()
	code := s.exitCode
	s.stateMu.RUnlock()
	return code
}

// Close cancels all background indexing, debounce timers, and in-flight AU3Check executions
// and waits for background goroutines to finish cleanly. It is safe to call multiple times.
func (s *Server) Close() {
	s.stopBackgroundWork()
}

func (s *Server) stopBackgroundWork() {
	// Stop timers and cancel diagnostic workers.
	s.diagMu.Lock()
	s.diagStopped = true
	for k, t := range s.timers {
		t.Stop()
		delete(s.timers, k)
	}
	clear(s.diagGen)
	clear(s.recentSaves)
	diagCancel := s.diagCancel
	s.diagCancel = nil
	s.diagMu.Unlock()

	if diagCancel != nil {
		diagCancel()
	}
	s.diagWG.Wait()

	// Cancel background workspace scan.
	s.scanMu.Lock()
	s.scanStopped = true
	scanCancel := s.scanCancel
	s.scanCancel = nil
	s.scanMu.Unlock()

	if scanCancel != nil {
		scanCancel()
	}
	s.scanWG.Wait()

	// Cancel background stdlib scan.
	s.stdlibMu.Lock()
	s.stdlibStopped = true
	stdlibCancel := s.stdlibCancel
	s.stdlibCancel = nil
	s.stdlibMu.Unlock()

	if stdlibCancel != nil {
		stdlibCancel()
	}
	s.stdlibWG.Wait()
}

func (s *Server) getSettings() Settings {
	s.stateMu.RLock()
	cfg := cloneSettings(s.settings)
	s.stateMu.RUnlock()
	return cfg
}

func (s *Server) effectiveCheckPath(cfg Settings) string {
	if cfg.CheckPath != "" {
		return cfg.CheckPath
	}
	install := workspace.DetectAutoItInstall()
	return strings.TrimSpace(install.CheckExe)
}

func (s *Server) buildRunnerConfig(cfg Settings) au3check.Config {
	checkPath := s.effectiveCheckPath(cfg)
	if checkPath == "" && s.execFunc != nil {
		checkPath = "mock-au3check"
	}
	return au3check.Config{
		CheckPath:      checkPath,
		IncludePaths:   s.ws.EffectiveIncludeDirs(),
		OutputCodePage: cfg.OutputCodePage,
		MaxConcurrent:  cfg.Diagnostics.MaxConcurrent,
		Timeout:        au3check.DefaultTimeout,
		ExecFunc:       s.execFunc,
	}
}

func (s *Server) applyWorkspaceAndRunnerConfig() {
	s.stateMu.RLock()
	cfg := cloneSettings(s.settings)
	roots := append([]string(nil), s.roots...)
	s.stateMu.RUnlock()

	s.ws.UpdateConfig(workspace.Config{
		Roots:                 roots,
		StdIncludeDir:         workspace.DeriveStdIncludeDir(cfg.AIPath),
		IncludePaths:          cfg.IncludePaths,
		EntryPoints:           cfg.EntryPoints,
		MaxFiles:              cfg.Workspace.MaxFiles,
		ExcludeGlobs:          cfg.Workspace.Exclude,
		EnableBackgroundIndex: cfg.Workspace.EnableBackgroundIndex,
	})
	s.runner.UpdateConfig(s.buildRunnerConfig(cfg))
}

// Handle dispatches incoming LSP requests and notifications.
func (s *Server) Handle(ctx context.Context, req *protocol.RequestMessage) (any, error) {
	if req == nil {
		return nil, nil
	}

	// `exit` is always honored immediately regardless of shutdown state.
	if req.Method == "exit" {
		s.handleExit()
		return nil, nil
	}

	s.stateMu.RLock()
	shuttingDown := s.shutdownReceived
	s.stateMu.RUnlock()

	if shuttingDown {
		if req.IsNotification() {
			return nil, nil
		}
		return nil, protocol.NewError(protocol.CodeInvalidRequest, "server is shutting down")
	}

	switch req.Method {
	case "initialize":
		return s.handleInitialize(ctx, req.Params)
	case "initialized":
		s.handleInitialized()
		return nil, nil
	case "shutdown":
		return s.handleShutdown()

	// Workspace notifications
	case "workspace/didChangeConfiguration":
		s.handleDidChangeConfiguration(req.Params)
		return nil, nil
	case "workspace/didChangeWorkspaceFolders":
		s.handleDidChangeWorkspaceFolders(req.Params)
		return nil, nil
	case "workspace/didChangeWatchedFiles":
		s.handleDidChangeWatchedFiles(req.Params)
		return nil, nil

	// Text document synchronization
	case "textDocument/didOpen":
		s.handleDidOpen(req.Params)
		return nil, nil
	case "textDocument/didChange":
		s.handleDidChange(req.Params)
		return nil, nil
	case "textDocument/didSave":
		s.handleDidSave(req.Params)
		return nil, nil
	case "textDocument/didClose":
		s.handleDidClose(req.Params)
		return nil, nil

	// Language intelligence
	case "textDocument/completion":
		var params protocol.CompletionParams
		if err := unmarshalParams(req.Params, &params); err != nil {
			return nil, err
		}
		return s.handleCompletion(ctx, params)
	case "completionItem/resolve":
		var item protocol.CompletionItem
		if err := unmarshalParams(req.Params, &item); err != nil {
			return nil, err
		}
		return s.handleCompletionResolve(ctx, item)
	case "textDocument/hover":
		var params protocol.HoverParams
		if err := unmarshalParams(req.Params, &params); err != nil {
			return nil, err
		}
		return s.handleHover(ctx, params)
	case "textDocument/signatureHelp":
		var params protocol.SignatureHelpParams
		if err := unmarshalParams(req.Params, &params); err != nil {
			return nil, err
		}
		return s.handleSignatureHelp(ctx, params)

	// Navigation, symbols, links, folding, rename
	case "textDocument/definition":
		var params protocol.DefinitionParams
		if err := unmarshalParams(req.Params, &params); err != nil {
			return nil, err
		}
		return s.handleDefinition(ctx, params)
	case "textDocument/references":
		var params protocol.ReferenceParams
		if err := unmarshalParams(req.Params, &params); err != nil {
			return nil, err
		}
		return s.handleReferences(ctx, params)
	case "textDocument/documentSymbol":
		var params protocol.DocumentSymbolParams
		if err := unmarshalParams(req.Params, &params); err != nil {
			return nil, err
		}
		return s.handleDocumentSymbol(ctx, params)
	case "workspace/symbol":
		var params protocol.WorkspaceSymbolParams
		if err := unmarshalParams(req.Params, &params); err != nil {
			return nil, err
		}
		return s.handleWorkspaceSymbol(ctx, params)
	case "textDocument/documentLink":
		var params protocol.DocumentLinkParams
		if err := unmarshalParams(req.Params, &params); err != nil {
			return nil, err
		}
		return s.handleDocumentLink(ctx, params)
	case "textDocument/foldingRange":
		var params protocol.FoldingRangeParams
		if err := unmarshalParams(req.Params, &params); err != nil {
			return nil, err
		}
		return s.handleFoldingRange(ctx, params)
	case "textDocument/prepareRename":
		var params protocol.PrepareRenameParams
		if err := unmarshalParams(req.Params, &params); err != nil {
			return nil, err
		}
		return s.handlePrepareRename(ctx, params)
	case "textDocument/rename":
		var params protocol.RenameParams
		if err := unmarshalParams(req.Params, &params); err != nil {
			return nil, err
		}
		return s.handleRename(ctx, params)
	case "textDocument/codeAction":
		var params protocol.CodeActionParams
		if err := unmarshalParams(req.Params, &params); err != nil {
			return nil, err
		}
		return s.handleCodeAction(ctx, params)
	case "autoit/virtualDocument":
		var params protocol.VirtualDocumentParams
		if err := unmarshalParams(req.Params, &params); err != nil {
			return nil, err
		}
		return s.handleVirtualDocument(ctx, params)

	default:
		// Ignore unknown notifications (such as `$/setTrace` or client extensions).
		if req.IsNotification() {
			return nil, nil
		}
		return nil, protocol.NewError(protocol.CodeMethodNotFound, fmt.Sprintf("method not found: %s", req.Method))
	}
}

func unmarshalParams(raw json.RawMessage, dst any) error {
	if len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return protocol.NewError(protocol.CodeInvalidParams, fmt.Sprintf("invalid params: %v", err))
	}
	return nil
}

func (s *Server) handleInitialize(_ context.Context, raw json.RawMessage) (any, error) {
	var params protocol.InitializeParams
	if err := unmarshalParams(raw, &params); err != nil {
		return nil, err
	}

	roots := extractWorkspaceRoots(params)
	cfg, _ := decodeSettingsPayload(params.InitializationOptions, defaultSettings())

	s.stateMu.Lock()
	s.roots = roots
	s.settings = cfg
	s.logLvl = parseLogLevel(cfg.LSP.LogLevel)
	s.stateMu.Unlock()

	s.applyWorkspaceAndRunnerConfig()

	s.logInfo("initialized autoit-lsp v%s (roots=%d, backgroundIndex=%v, diagnostics=%v)",
		s.version, len(roots), cfg.Workspace.EnableBackgroundIndex, cfg.EnableDiagnostics)

	return protocol.InitializeResult{
		Capabilities: protocol.ServerCapabilities{
			PositionEncoding: "utf-16",
			TextDocumentSync: &protocol.TextDocumentSyncOptions{
				OpenClose: true,
				Change:    protocol.SyncIncremental,
				Save: &protocol.SaveOptions{
					IncludeText: true,
				},
			},
			CompletionProvider: &protocol.CompletionOptions{
				TriggerCharacters: []string{".", "$", "#", "@"},
				ResolveProvider:   true,
			},
			HoverProvider: true,
			SignatureHelpProvider: &protocol.SignatureHelpOptions{
				TriggerCharacters:   []string{"(", ","},
				RetriggerCharacters: []string{","},
			},
			DefinitionProvider:      true,
			ReferencesProvider:      true,
			DocumentSymbolProvider:  true,
			WorkspaceSymbolProvider: true,
			CodeActionProvider: &protocol.CodeActionOptions{
				CodeActionKinds: []protocol.CodeActionKind{protocol.CodeActionQuickFix},
			},
			DocumentLinkProvider: &protocol.DocumentLinkOptions{},
			FoldingRangeProvider: true,
			RenameProvider: &protocol.RenameOptions{
				PrepareProvider: true,
			},
		},
		ServerInfo: &protocol.ServerInfo{
			Name:    "autoit-lsp",
			Version: s.version,
		},
	}, nil
}

func (s *Server) handleInitialized() {
	s.stateMu.RLock()
	enableBg := s.settings.Workspace.EnableBackgroundIndex
	hasRoots := len(s.roots) > 0
	s.stateMu.RUnlock()

	if enableBg && hasRoots {
		s.startBackgroundScan()
	}
	if s.ws.StdlibIncludeDir() != "" {
		s.startStdlibIndex()
	}
}

func (s *Server) handleShutdown() (any, error) {
	s.stateMu.Lock()
	s.shutdownReceived = true
	s.stateMu.Unlock()

	s.logInfo("shutdown requested; cancelling background tasks")
	s.stopBackgroundWork()
	return nil, nil
}

func (s *Server) handleExit() {
	s.stateMu.Lock()
	if s.shutdownReceived {
		s.exitCode = 0
	} else {
		s.exitCode = 1
	}
	s.stateMu.Unlock()

	s.stopBackgroundWork()
	if conn := s.getConn(); conn != nil {
		conn.Stop()
	}
}

func (s *Server) startBackgroundScan() {
	s.scanMu.Lock()
	if s.scanStopped {
		s.scanMu.Unlock()
		return
	}
	if s.scanCancel != nil {
		s.scanCancel()
	}
	scanCtx, cancel := context.WithCancel(context.Background())
	s.scanCancel = cancel
	s.scanWG.Add(1)
	s.scanMu.Unlock()

	go func() {
		defer s.scanWG.Done()
		defer cancel()

		start := time.Now()
		if err := s.ws.ScanWorkspace(scanCtx); err != nil {
			if scanCtx.Err() == nil {
				s.logWarn("background workspace scan finished with error: %v", err)
			}
			return
		}
		s.logInfo("background workspace scan complete: %d documents indexed in %s",
			s.ws.DocumentCount(), time.Since(start).Round(time.Millisecond))
	}()
}

func (s *Server) startStdlibIndex() {
	s.stdlibMu.Lock()
	if s.stdlibStopped {
		s.stdlibMu.Unlock()
		return
	}
	if s.stdlibCancel != nil {
		s.stdlibCancel()
	}
	stdlibCtx, cancel := context.WithCancel(context.Background())
	s.stdlibCancel = cancel
	s.stdlibWG.Add(1)
	s.stdlibMu.Unlock()

	go func() {
		defer s.stdlibWG.Done()
		defer cancel()

		start := time.Now()
		if err := s.ws.ScanStdlib(stdlibCtx); err != nil {
			if stdlibCtx.Err() == nil {
				s.logWarn("background stdlib scan finished with error: %v", err)
			}
			return
		}
		fnCnt, constCnt := s.ws.StdlibCounts()
		if fnCnt > 0 || constCnt > 0 {
			s.logInfo("stdlib index complete: %d functions, %d constants indexed in %s",
				fnCnt, constCnt, time.Since(start).Round(time.Millisecond))
		}
	}()
}

func (s *Server) handleVirtualDocument(ctx context.Context, params protocol.VirtualDocumentParams) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !builtins.IsBuiltinStubDocumentURI(params.URI) {
		return nil, protocol.NewError(protocol.CodeInvalidParams, fmt.Sprintf("unknown virtual document URI: %s", params.URI))
	}
	stub := s.builtins.VirtualStub()
	content := ""
	if stub != nil {
		content = stub.Content
	}
	return protocol.VirtualDocumentResult{Content: content}, nil
}

func (s *Server) handleDidChangeConfiguration(raw json.RawMessage) {
	var params protocol.DidChangeConfigurationParams
	if err := unmarshalParams(raw, &params); err != nil {
		s.logWarn("didChangeConfiguration decode error: %v", err)
		return
	}

	s.stateMu.Lock()
	prev := cloneSettings(s.settings)
	next, updated := decodeSettingsPayload(params.Settings, prev)
	if !updated {
		s.stateMu.Unlock()
		return
	}
	s.settings = next
	s.logLvl = parseLogLevel(next.LSP.LogLevel)
	if next.CheckPath != prev.CheckPath {
		s.warnedCheckPath = ""
	}
	hasRoots := len(s.roots) > 0
	s.stateMu.Unlock()

	prevStdDir := s.ws.StdlibIncludeDir()
	s.applyWorkspaceAndRunnerConfig()
	nextStdDir := s.ws.StdlibIncludeDir()
	s.logDebug("configuration updated (diagnostics=%v, onType=%v, debounceMs=%d)",
		next.EnableDiagnostics, next.Diagnostics.OnType, next.Diagnostics.DebounceMs)

	if workspace.CanonicalPath(prevStdDir) != workspace.CanonicalPath(nextStdDir) {
		s.startStdlibIndex()
	}

	if !next.EnableDiagnostics {
		s.clearAllDiagnostics()
	} else if !prev.EnableDiagnostics ||
		prev.AIPath != next.AIPath ||
		prev.CheckPath != next.CheckPath ||
		prev.OutputCodePage != next.OutputCodePage ||
		!slices.Equal(prev.IncludePaths, next.IncludePaths) {
		for _, openURI := range s.ws.OpenURIs() {
			s.triggerDiagnostics(openURI, s.needsTempFile(openURI))
		}
	}

	if next.Workspace.EnableBackgroundIndex && hasRoots &&
		(!prev.Workspace.EnableBackgroundIndex ||
			prev.Workspace.MaxFiles != next.Workspace.MaxFiles ||
			!slices.Equal(prev.Workspace.Exclude, next.Workspace.Exclude)) {
		s.startBackgroundScan()
	}
}

func (s *Server) handleDidChangeWorkspaceFolders(raw json.RawMessage) {
	var params protocol.DidChangeWorkspaceFoldersParams
	if err := unmarshalParams(raw, &params); err != nil {
		s.logWarn("didChangeWorkspaceFolders decode error: %v", err)
		return
	}

	removedSet := make(map[string]struct{}, len(params.Event.Removed))
	for _, f := range params.Event.Removed {
		if p := workspace.URIToPath(f.URI); p != "" {
			removedSet[workspace.CanonicalPath(p)] = struct{}{}
		}
	}

	s.stateMu.Lock()
	kept := make([]string, 0, len(s.roots)+len(params.Event.Added))
	seen := make(map[string]struct{}, len(s.roots)+len(params.Event.Added))
	for _, r := range s.roots {
		ck := workspace.CanonicalPath(r)
		if _, removed := removedSet[ck]; removed {
			continue
		}
		if _, dup := seen[ck]; dup {
			continue
		}
		seen[ck] = struct{}{}
		kept = append(kept, r)
	}
	for _, f := range params.Event.Added {
		p := workspace.URIToPath(f.URI)
		if p == "" {
			continue
		}
		ck := workspace.CanonicalPath(p)
		if _, dup := seen[ck]; dup {
			continue
		}
		seen[ck] = struct{}{}
		kept = append(kept, p)
	}
	s.roots = kept
	enableBg := s.settings.Workspace.EnableBackgroundIndex
	hasRoots := len(kept) > 0
	s.stateMu.Unlock()

	s.applyWorkspaceAndRunnerConfig()

	if enableBg && hasRoots {
		s.startBackgroundScan()
	}
}

func (s *Server) handleDidOpen(raw json.RawMessage) {
	var params protocol.DidOpenTextDocumentParams
	if err := unmarshalParams(raw, &params); err != nil {
		s.logWarn("didOpen decode error: %v", err)
		return
	}

	uri := params.TextDocument.URI
	if uri == "" || builtins.IsVirtualStubURI(uri) {
		return
	}

	s.ws.OpenDocument(uri, params.TextDocument.Version, params.TextDocument.Text)
	s.ws.EnsureIncludedIndexed(uri, defaultIncludeDepth)

	filePath := workspace.URIToPath(uri)
	useTemp := filePath == "" || !fileExists(filePath)
	s.triggerDiagnostics(uri, useTemp)
}

func (s *Server) handleDidChange(raw json.RawMessage) {
	var params protocol.DidChangeTextDocumentParams
	if err := unmarshalParams(raw, &params); err != nil {
		s.logWarn("didChange decode error: %v", err)
		return
	}

	uri := params.TextDocument.URI
	if uri == "" || builtins.IsVirtualStubURI(uri) {
		return
	}

	if _, err := s.ws.ApplyContentChanges(uri, params.TextDocument.Version, params.ContentChanges); err != nil {
		s.logWarn("didChange apply error for %s: %v", uri, err)
		return
	}

	cfg := s.getSettings()
	if cfg.EnableDiagnostics && cfg.Diagnostics.OnType {
		s.scheduleDiagnostics(uri, true)
	}
}

func (s *Server) handleDidSave(raw json.RawMessage) {
	var params protocol.DidSaveTextDocumentParams
	if err := unmarshalParams(raw, &params); err != nil {
		s.logWarn("didSave decode error: %v", err)
		return
	}

	uri := params.TextDocument.URI
	if uri == "" || builtins.IsVirtualStubURI(uri) {
		return
	}

	if params.Text != nil {
		_, ver, _ := s.ws.GetSource(uri)
		s.ws.ChangeDocument(uri, ver, *params.Text)
	}
	s.ws.EnsureIncludedIndexed(uri, defaultIncludeDepth)

	filePath := workspace.URIToPath(uri)
	useTemp := filePath == "" || !fileExists(filePath)
	s.recordRecentSave(workspace.CanonicalURI(uri))
	s.triggerDiagnostics(uri, useTemp)

	// Re-check any currently open documents that transitively `#include` this saved file.
	s.recheckReverseOpenDependents(uri)
}

func (s *Server) handleDidClose(raw json.RawMessage) {
	var params protocol.DidCloseTextDocumentParams
	if err := unmarshalParams(raw, &params); err != nil {
		s.logWarn("didClose decode error: %v", err)
		return
	}

	uri := params.TextDocument.URI
	if uri == "" || builtins.IsVirtualStubURI(uri) {
		return
	}

	s.clearDiagnosticsOnClose(uri)
}

func (s *Server) handleDidChangeWatchedFiles(raw json.RawMessage) {
	var params protocol.DidChangeWatchedFilesParams
	if err := unmarshalParams(raw, &params); err != nil {
		s.logWarn("didChangeWatchedFiles decode error: %v", err)
		return
	}

	affectedReverse := make(map[string]struct{})
	deletedSet := make(map[string]struct{})

	for _, ev := range params.Changes {
		if ev.URI == "" {
			continue
		}
		ck := workspace.CanonicalURI(ev.URI)
		switch ev.Type {
		case protocol.FileCreated, protocol.FileChanged:
			if !s.ws.IsOpen(ev.URI) {
				if p := workspace.URIToPath(ev.URI); p != "" {
					if _, err := s.ws.IndexWatchedFile(p); err != nil {
						s.logDebug("failed to index watched file %s: %v", p, err)
					}
				}
			} else if s.wasRecentlySaved(ck) {
				// handleDidSave already triggered diagnostics for this open document
				// and its reverse open dependents; skip the redundant watcher echo.
				continue
			}
			for dep := range s.ws.Graph().ReverseClosure(ck) {
				affectedReverse[dep] = struct{}{}
			}
		case protocol.FileDeleted:
			// Capture reverse dependents before removing the node from the include graph.
			for dep := range s.ws.Graph().ReverseClosure(ck) {
				affectedReverse[dep] = struct{}{}
			}
			deletedSet[ck] = struct{}{}
			s.cleanDiagGenForDeleted(ck)
			// RemoveURI preserves open editor overlays automatically.
			s.ws.RemoveURI(ev.URI)
		}
	}

	if len(affectedReverse) == 0 {
		return
	}
	for _, openURI := range s.ws.OpenURIs() {
		openCK := workspace.CanonicalURI(openURI)
		if _, deleted := deletedSet[openCK]; deleted {
			continue
		}
		if _, impacted := affectedReverse[openCK]; impacted {
			s.triggerDiagnostics(openURI, s.needsTempFile(openURI))
		}
	}
}

func (s *Server) recheckReverseOpenDependents(uri protocol.DocumentURI) {
	ck := workspace.CanonicalURI(uri)
	if ck == "" {
		return
	}
	rev := s.ws.Graph().ReverseClosure(ck)
	if len(rev) == 0 {
		return
	}
	for _, openURI := range s.ws.OpenURIs() {
		openCK := workspace.CanonicalURI(openURI)
		if openCK == ck {
			continue
		}
		if _, ok := rev[openCK]; ok {
			s.triggerDiagnostics(openURI, s.needsTempFile(openURI))
		}
	}
}

func extractWorkspaceRoots(params protocol.InitializeParams) []string {
	var roots []string
	seen := make(map[string]struct{})
	addRoot := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		ck := workspace.CanonicalPath(p)
		if _, dup := seen[ck]; dup {
			return
		}
		seen[ck] = struct{}{}
		roots = append(roots, p)
	}

	if len(params.WorkspaceFolders) > 0 {
		for _, f := range params.WorkspaceFolders {
			addRoot(workspace.URIToPath(f.URI))
		}
	}
	if len(roots) == 0 && params.RootURI != "" {
		addRoot(workspace.URIToPath(params.RootURI))
	}
	if len(roots) == 0 && params.RootPath != "" {
		addRoot(params.RootPath)
	}
	return roots
}

// decodeSettingsPayload decodes either `{"autoit": {...}}` or a direct settings object
// onto a copy of base, preserving unspecified defaults while honoring explicit false/empty values.
func decodeSettingsPayload(raw json.RawMessage, base Settings) (Settings, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return normalizeSettings(cloneSettings(base)), false
	}

	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil || len(top) == 0 {
		return normalizeSettings(cloneSettings(base)), false
	}

	out := cloneSettings(base)
	if autoitRaw, ok := top["autoit"]; ok {
		inner := strings.TrimSpace(string(autoitRaw))
		if inner == "" || inner == "null" {
			return normalizeSettings(out), false
		}
		if err := json.Unmarshal(autoitRaw, &out); err != nil {
			return normalizeSettings(cloneSettings(base)), false
		}
		return normalizeSettings(out), true
	}

	// Fallback: accept flat AutoIt settings payload directly.
	if hasKnownSettingsKey(top) {
		if err := json.Unmarshal(raw, &out); err != nil {
			return normalizeSettings(cloneSettings(base)), false
		}
		return normalizeSettings(out), true
	}

	return normalizeSettings(out), false
}

func hasKnownSettingsKey(m map[string]json.RawMessage) bool {
	known := []string{
		"aiPath", "wrapperPath", "checkPath", "helpPath", "infoPath", "kodaPath",
		"includePaths", "entryPoints", "enableDiagnostics", "diagnostics",
		"workspace", "definition", "completion", "lsp", "outputCodePage",
	}
	for _, k := range known {
		if _, ok := m[k]; ok {
			return true
		}
	}
	return false
}

func fileExists(p string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func (s *Server) logError(format string, args ...any) {
	s.logAt(logLevelError, "ERROR", format, args...)
}

func (s *Server) logWarn(format string, args ...any) {
	s.logAt(logLevelWarn, "WARN", format, args...)
}

func (s *Server) logInfo(format string, args ...any) {
	s.logAt(logLevelInfo, "INFO", format, args...)
}

func (s *Server) logDebug(format string, args ...any) {
	s.logAt(logLevelDebug, "DEBUG", format, args...)
}

func logLevelToMessageType(lvl logLevel) protocol.MessageType {
	switch lvl {
	case logLevelError:
		return protocol.MessageTypeError
	case logLevelWarn:
		return protocol.MessageTypeWarning
	case logLevelInfo:
		return protocol.MessageTypeInfo
	case logLevelDebug:
		return protocol.MessageTypeDebug
	default:
		return protocol.MessageTypeLog
	}
}

func (s *Server) logAt(lvl logLevel, tag, format string, args ...any) {
	s.stateMu.RLock()
	cur := s.logLvl
	s.stateMu.RUnlock()
	if lvl > cur {
		return
	}

	msg := fmt.Sprintf(format, args...)
	conn := s.getConn()
	var notifyErr error
	if conn != nil {
		notifyErr = conn.LogMessage(logLevelToMessageType(lvl), msg)
	}

	// Only write to s.logger when writing to a dedicated log file, when no LSP
	// transport is attached (startup/shutdown/standalone), or when sending an
	// ERROR over the LSP transport failed. Never mirror INFO/WARN/DEBUG to stderr
	// while connected because vscode-languageclient@12 routes all stderr lines to
	// LogOutputChannel.error ([error]).
	if s.logger != nil && (s.logToFile || conn == nil || (lvl == logLevelError && notifyErr != nil)) {
		s.logger.Printf("%s %s", tag, msg)
	}
}
