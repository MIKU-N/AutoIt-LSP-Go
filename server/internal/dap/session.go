package dap

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/workspace"
)

const (
	defaultMainThreadID  = 1
	defaultTerminateWait = 2 * time.Second
	defaultRPCTimeout    = 10 * time.Second
	defaultHelloTimeout  = 5 * time.Second
)

// processConfig describes how to spawn the AutoIt3 debuggee process.
type processConfig struct {
	ExePath        string
	ShadowEntry    string
	Args           []string
	Cwd            string
	RunAsAdmin     bool
	OutputCodePage string
	OnOutput       func(category, text string)
}

// runningProcess abstracts a launched OS process (or test mock).
type runningProcess interface {
	PID() int
	Wait() (exitCode int, err error)
	KillTree(pid int) error
}

// SessionOptions configures a DAP Session. Optional function hooks default to
// the real platform implementations and can be overridden in unit tests.
type SessionOptions struct {
	Version        string
	Logger         *log.Logger
	TerminateGrace time.Duration
	RPCTimeout     time.Duration
	HelloTimeout   time.Duration

	NewIPCServer    func(token string) (IPCServer, error)
	Instrument      func(opts InstrumentOptions) (*InstrumentPlan, error)
	LaunchProcess   func(ctx context.Context, cfg processConfig) (runningProcess, error)
	KillProcessTree func(pid int) error
	DetectInstall   func() workspace.AutoItInstall
}

type runtimeConn struct {
	id         uint64
	conn       IPCConn
	pid        int
	elevated   bool
	user       string
	configSent bool

	hasExitCode bool
	exitCode    int

	writeMu   sync.Mutex
	closeOnce sync.Once
	done      chan struct{}
}

func newRuntimeConn(id uint64, conn IPCConn, pid int, elevated bool, user string) *runtimeConn {
	return &runtimeConn{
		id:       id,
		conn:     conn,
		pid:      pid,
		elevated: elevated,
		user:     user,
		done:     make(chan struct{}),
	}
}

func (rc *runtimeConn) send(v any) error {
	rc.writeMu.Lock()
	defer rc.writeMu.Unlock()
	return writeIPCJSON(rc.conn, v)
}

func (rc *runtimeConn) close() {
	rc.closeOnce.Do(func() {
		_ = rc.conn.Close()
	})
}

func (rc *runtimeConn) markDone() {
	select {
	case <-rc.done:
	default:
		close(rc.done)
	}
}

type varRefKind int

const (
	varRefLocals varRefKind = iota + 1
	varRefGlobals
	varRefExpand
)

type varRefEntry struct {
	kind    varRefKind
	frameID int
	path    string
}

type rpcReply struct {
	msgType string
	raw     []byte
	err     error
}

type pendingRPCEntry struct {
	connID uint64
	ch     chan rpcReply
}

type storedBreakpointFile struct {
	sourcePath string
	raw        []SourceBreakpoint
	ids        []int // 1-to-1 with raw; preserved across pre-launch -> post-launch re-resolution
	fileID     int
	resolved   []ipcBreakpoint
}

// Session implements the AutoIt3 DAP 1.x debug adapter state machine, including
// source instrumentation, Win32 Named Pipe / cross-platform IPC transport, and
// seamless UAC / #RequireAdmin / ShellExecute("runas") elevation handoff.
type Session struct {
	opts   SessionOptions
	logger *log.Logger

	mu   sync.Mutex
	conn *Conn

	sessCtx    context.Context
	sessCancel context.CancelFunc
	wg         sync.WaitGroup

	// Lifecycle state.
	initialized      bool
	launched         bool
	configDone       bool
	hadRuntimeConfig bool
	terminating      bool
	terminated       bool
	exitedSent       bool
	cleanedUp        bool

	// Launch & instrumentation state.
	launchArgs   LaunchRequestArguments
	plan         *InstrumentPlan
	sessionToken string
	ipcServer    IPCServer
	shadowDir    string

	// Process & active runtime connection state.
	initialProc       runningProcess
	initialProcDone   chan struct{}
	initialProcExited bool
	initialExitCode   int

	nextConnID       uint64
	activeConn       *runtimeConn
	hasEverConnected bool
	activePID        int
	activeElevated   bool
	activeUser       string

	// Elevation / UAC handoff state.
	awaitingElevation bool
	elevationTimer    *time.Timer
	elevationGen      uint64

	// Breakpoint storage keyed by workspace.CanonicalPath(sourcePath).
	nextBpID    int
	breakpoints map[string]*storedBreakpointFile
	bpSendMu    sync.Mutex

	// One-shot internal breakpoint for single-function debugging (`entryFunction`).
	entryFuncBPActive bool
	entryFuncBPFileID int
	entryFuncBPLine   int

	// Stopped state & dynamic variablesReference handles (cleared on resume).
	stopped      bool
	stopReason   string
	stopError    int
	stopExtended int
	stackFrames  []ipcStackFrame

	nextVarRef int
	varRefs    map[int]varRefEntry

	// In-flight runtime IPC RPC requests keyed by reqId.
	nextReqID  int
	pendingRPC map[int]*pendingRPCEntry
}

// NewSession constructs a new DAP Session with the given options.
func NewSession(opts SessionOptions) *Session {
	if opts.Logger == nil {
		opts.Logger = log.New(io.Discard, "", 0)
	}
	if opts.TerminateGrace <= 0 {
		opts.TerminateGrace = defaultTerminateWait
	}
	if opts.RPCTimeout <= 0 {
		opts.RPCTimeout = defaultRPCTimeout
	}
	if opts.HelloTimeout <= 0 {
		opts.HelloTimeout = defaultHelloTimeout
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Session{
		opts:        opts,
		logger:      opts.Logger,
		sessCtx:     ctx,
		sessCancel:  cancel,
		breakpoints: make(map[string]*storedBreakpointFile),
		varRefs:     make(map[int]varRefEntry),
		pendingRPC:  make(map[int]*pendingRPCEntry),
		nextVarRef:  1,
	}
}

// AttachConn binds the DAP transport connection to this session.
func (s *Session) AttachConn(conn *Conn) {
	s.mu.Lock()
	s.conn = conn
	s.mu.Unlock()
}

// Close terminates any active debuggee, stops background goroutines, and removes temporary shadow files.
func (s *Session) Close() {
	s.terminateAndCleanup(true, false)
	s.sessCancel()
	s.wg.Wait()
	s.removeShadowDir()
}

func (s *Session) newIPCServerFn(token string) (IPCServer, error) {
	if s.opts.NewIPCServer != nil {
		return s.opts.NewIPCServer(token)
	}
	return NewIPCServer(token)
}

func (s *Session) instrumentFn(opts InstrumentOptions) (*InstrumentPlan, error) {
	if s.opts.Instrument != nil {
		return s.opts.Instrument(opts)
	}
	return Instrument(opts)
}

func (s *Session) launchProcessFn(ctx context.Context, cfg processConfig) (runningProcess, error) {
	if s.opts.LaunchProcess != nil {
		return s.opts.LaunchProcess(ctx, cfg)
	}
	return startPlatformProcess(ctx, cfg)
}

func (s *Session) killProcessTreeFn(proc runningProcess, pid int) error {
	if s.opts.KillProcessTree != nil {
		return s.opts.KillProcessTree(pid)
	}
	if proc != nil {
		return proc.KillTree(pid)
	}
	return killProcessTree(pid)
}

func (s *Session) detectInstallFn() workspace.AutoItInstall {
	if s.opts.DetectInstall != nil {
		return s.opts.DetectInstall()
	}
	return workspace.DetectAutoItInstall()
}

func (s *Session) getConn() *Conn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conn
}

func (s *Session) sendEvent(event string, body any) {
	if c := s.getConn(); c != nil {
		if err := c.SendEvent(event, body); err != nil {
			s.logger.Printf("DEBUG dap send event %q failed: %v", event, err)
		}
	}
}

func (s *Session) sendConsoleOutput(text string) {
	if text == "" {
		return
	}
	s.sendEvent("output", OutputEventBody{
		Category: "console",
		Output:   text,
	})
}

func (s *Session) sendResponse(req *Request, body any) {
	if c := s.getConn(); c != nil {
		if err := c.SendResponse(req, body); err != nil {
			s.logger.Printf("DEBUG dap send response %q failed: %v", req.Command, err)
		}
	}
}

func (s *Session) sendErrorResponse(req *Request, msg string) {
	if c := s.getConn(); c != nil {
		if err := c.SendErrorResponse(req, msg); err != nil {
			s.logger.Printf("DEBUG dap send error response %q failed: %v", req.Command, err)
		}
	}
}

// HandleRequest dispatches one incoming DAP request.
func (s *Session) HandleRequest(ctx context.Context, req *Request) {
	switch req.Command {
	case "initialize":
		s.handleInitialize(req)
	case "launch":
		s.handleLaunch(ctx, req)
	case "setBreakpoints":
		s.handleSetBreakpoints(req)
	case "setExceptionBreakpoints":
		s.sendResponse(req, nil)
	case "configurationDone":
		s.handleConfigurationDone(req)
	case "threads":
		s.handleThreads(req)
	case "stackTrace":
		s.handleStackTrace(req)
	case "scopes":
		s.handleScopes(req)
	case "variables":
		reqCopy := *req
		s.wg.Go(func() {
			s.handleVariables(&reqCopy)
		})
	case "setVariable":
		reqCopy := *req
		s.wg.Go(func() {
			s.handleSetVariable(&reqCopy)
		})
	case "evaluate":
		reqCopy := *req
		s.wg.Go(func() {
			s.handleEvaluate(&reqCopy)
		})
	case "continue":
		s.handleResume(req, "continue")
	case "next":
		s.handleResume(req, "next")
	case "stepIn":
		s.handleResume(req, "stepIn")
	case "stepOut":
		s.handleResume(req, "stepOut")
	case "pause":
		s.handlePause(req)
	case "terminate":
		s.handleTerminate(req)
	case "disconnect":
		s.handleDisconnect(req)
	default:
		s.sendErrorResponse(req, fmt.Sprintf("unsupported DAP command: %s", req.Command))
	}
}

func (s *Session) handleInitialize(req *Request) {
	var args InitializeRequestArguments
	if len(req.Arguments) > 0 {
		_ = json.Unmarshal(req.Arguments, &args)
	}

	s.mu.Lock()
	s.initialized = true
	s.mu.Unlock()

	s.logger.Printf("INFO initialized autoit-lsp DAP adapter %s (client=%q)", s.opts.Version, args.ClientID)

	s.sendResponse(req, Capabilities{
		SupportsConfigurationDoneRequest:  true,
		SupportsConditionalBreakpoints:    true,
		SupportsHitConditionalBreakpoints: true,
		SupportsLogPoints:                 true,
		SupportsEvaluateForHovers:         true,
		SupportsSetVariable:               true,
		SupportsTerminateRequest:          true,
	})
	s.sendEvent("initialized", nil)
}

func (s *Session) handleLaunch(_ context.Context, req *Request) {
	var args LaunchRequestArguments
	if len(req.Arguments) > 0 {
		if err := json.Unmarshal(req.Arguments, &args); err != nil {
			s.sendErrorResponse(req, fmt.Sprintf("invalid launch arguments: %v", err))
			return
		}
	}

	program := strings.TrimSpace(args.Program)
	if program == "" {
		s.sendErrorResponse(req, "launch argument 'program' is required")
		return
	}
	if !filepath.IsAbs(program) {
		if abs, err := filepath.Abs(program); err == nil {
			program = abs
		}
	}
	if info, err := os.Stat(program); err != nil || info.IsDir() {
		s.sendErrorResponse(req, fmt.Sprintf("program file not found: %s", program))
		return
	}

	cwd := strings.TrimSpace(args.Cwd)
	if cwd == "" {
		cwd = filepath.Dir(program)
	}

	s.mu.Lock()
	if s.launched {
		s.mu.Unlock()
		s.sendErrorResponse(req, "debug session already launched")
		return
	}
	s.mu.Unlock()

	token, err := generateSessionToken()
	if err != nil {
		s.sendErrorResponse(req, fmt.Sprintf("generate session token: %v", err))
		return
	}

	ipcSrv, err := s.newIPCServerFn(token)
	if err != nil {
		s.sendErrorResponse(req, fmt.Sprintf("create debug IPC server: %v", err))
		return
	}

	crossUser := args.followElevationEnabled() || args.RunAsAdmin || args.ExpectElevation
	shadowDir, err := createShadowDir(crossUser, s.logger)
	if err != nil {
		_ = ipcSrv.Close()
		s.sendErrorResponse(req, fmt.Sprintf("create shadow directory: %v", err))
		return
	}

	cleanupLaunchFailure := func() {
		_ = ipcSrv.Close()
		_ = os.RemoveAll(shadowDir)
	}

	install := s.detectInstallFn()
	stdIncludeDir := resolveStdIncludeDir(args.AIPath, install)
	includeDirs := collectIncludeDirs(args.IncludePaths, install.UserIncludeDirs, stdIncludeDir)

	plan, err := s.instrumentFn(InstrumentOptions{
		EntryFile:       program,
		ShadowDir:       shadowDir,
		PipeName:        ipcSrv.Address(),
		SessionToken:    token,
		IncludeDirs:     includeDirs,
		StdIncludeDir:   stdIncludeDir,
		JustMyCode:      args.justMyCodeEnabled(),
		FollowElevation: args.followElevationEnabled(),
		EntryFunction:   strings.TrimSpace(args.EntryFunction),
		EntryArgs:       strings.TrimSpace(args.EntryArgs),
	})
	if err != nil {
		cleanupLaunchFailure()
		s.sendErrorResponse(req, fmt.Sprintf("instrument script %q: %v", program, err))
		return
	}
	if !crossUser && plan.HasRequireAdmin {
		if aclErr := applyShadowDirCrossUserACL(shadowDir); aclErr != nil {
			s.logger.Printf("WARN failed to apply cross-user read ACL to shadow directory %q: %v", shadowDir, aclErr)
		}
	}

	exePath, err := resolveAutoItExe(args.AIPath, args.parseUseX64Mode(), plan.UseX64, install)
	if err != nil {
		if s.opts.LaunchProcess != nil {
			exePath = strings.TrimSpace(args.AIPath)
			if exePath == "" {
				exePath = "AutoIt3.exe"
			}
		} else {
			cleanupLaunchFailure()
			s.sendErrorResponse(req, err.Error())
			return
		}
	}

	procDone := make(chan struct{})
	s.mu.Lock()
	s.launched = true
	s.launchArgs = args
	s.plan = plan
	s.sessionToken = token
	s.ipcServer = ipcSrv
	s.shadowDir = shadowDir
	s.initialProcDone = procDone
	if strings.TrimSpace(args.EntryFunction) != "" && plan.EntryFunctionLine > 0 && !args.NoDebug {
		fileID := plan.EntryFunctionFileID
		if fileID <= 0 {
			fileID = 1
		}
		s.entryFuncBPActive = true
		s.entryFuncBPFileID = fileID
		s.entryFuncBPLine = plan.EntryFunctionLine
	}
	// Re-resolve any breakpoints sent prior to launch, preserving their assigned IDs.
	changedBps := s.reResolveAllBreakpointsLocked()
	s.mu.Unlock()

	// Start accepting runtime IPC connections BEFORE spawning AutoIt3.exe.
	s.wg.Go(func() {
		s.acceptLoop(ipcSrv)
	})

	procCfg := processConfig{
		ExePath:        exePath,
		ShadowEntry:    plan.ShadowEntryPath,
		Args:           args.Args,
		Cwd:            cwd,
		RunAsAdmin:     args.RunAsAdmin,
		OutputCodePage: args.OutputCodePage,
		OnOutput: func(category, text string) {
			s.emitRemappedOutput(category, text)
		},
	}

	proc, err := s.launchProcessFn(s.sessCtx, procCfg)
	if err != nil {
		s.mu.Lock()
		s.terminating = true
		s.terminated = true
		s.mu.Unlock()
		_ = ipcSrv.Close()
		s.sessCancel()
		close(procDone)
		s.removeShadowDir()
		s.sendErrorResponse(req, fmt.Sprintf("launch AutoIt3 process: %v", err))
		return
	}

	s.mu.Lock()
	s.initialProc = proc
	if pid := proc.PID(); pid > 0 && s.activePID == 0 {
		s.activePID = pid
	}
	s.mu.Unlock()

	s.wg.Go(func() {
		defer close(procDone)
		s.waitInitialProcess(proc)
	})

	if args.RunAsAdmin {
		s.sendConsoleOutput("Requesting administrator elevation (UAC)...\n")
	}
	if entryFn := strings.TrimSpace(args.EntryFunction); entryFn != "" {
		dispName := plan.EntryFunctionName
		if dispName == "" {
			dispName = entryFn
		}
		dispArgs := strings.TrimSpace(args.EntryArgs)
		s.sendConsoleOutput(fmt.Sprintf("[AutoIt DAP] Debugging function %s(%s)...\n", dispName, dispArgs))
	}

	// Respond to `launch` immediately once instrumentation and launch have started.
	s.sendResponse(req, nil)

	// Notify the client about any pre-launch breakpoints whose verified/snapped state
	// was resolved once instrumentation produced s.plan.
	for _, bp := range changedBps {
		s.sendEvent("breakpoint", BreakpointEventBody{
			Reason:     "changed",
			Breakpoint: bp,
		})
	}
}

func (s *Session) emitRemappedOutput(category, text string) {
	if text == "" {
		return
	}
	s.mu.Lock()
	var sm *SourceMap
	if s.plan != nil {
		sm = s.plan.SourceMap
	}
	s.mu.Unlock()

	if sm != nil {
		text = sm.RemapErrorLine(text)
	}
	if category == "" {
		category = "console"
	}
	s.sendEvent("output", OutputEventBody{
		Category: category,
		Output:   text,
	})
}

func (s *Session) handleSetBreakpoints(req *Request) {
	var args SetBreakpointsArguments
	if len(req.Arguments) > 0 {
		if err := json.Unmarshal(req.Arguments, &args); err != nil {
			s.sendErrorResponse(req, fmt.Sprintf("invalid setBreakpoints arguments: %v", err))
			return
		}
	}

	reqBps := args.Breakpoints
	if len(reqBps) == 0 && len(args.Lines) > 0 {
		reqBps = make([]SourceBreakpoint, len(args.Lines))
		for i, line := range args.Lines {
			reqBps[i] = SourceBreakpoint{Line: line}
		}
	}

	sourcePath := strings.TrimSpace(args.Source.Path)
	canonPath := workspace.CanonicalPath(sourcePath)

	s.mu.Lock()
	respBps, fileID, _ := s.storeAndResolveBreakpointsLocked(sourcePath, canonPath, reqBps, nil)
	var liveConn *runtimeConn
	if s.activeConn != nil && s.activeConn.configSent && fileID > 0 {
		liveConn = s.activeConn
	}
	s.mu.Unlock()

	if liveConn != nil {
		if err := s.sendEffectiveBreakpointsForFile(liveConn, fileID); err != nil {
			s.logger.Printf("DEBUG failed to forward live setBreakpoints for fileId=%d: %v", fileID, err)
		}
	}

	s.sendResponse(req, SetBreakpointsResponseBody{
		Breakpoints: respBps,
	})
}

func (s *Session) storeAndResolveBreakpointsLocked(sourcePath, canonPath string, reqBps []SourceBreakpoint, reuseIDs []int) ([]Breakpoint, int, []ipcBreakpoint) {
	ids := make([]int, len(reqBps))
	for i := range reqBps {
		if i < len(reuseIDs) && reuseIDs[i] > 0 {
			ids[i] = reuseIDs[i]
		} else {
			s.nextBpID++
			ids[i] = s.nextBpID
		}
	}

	entry := &storedBreakpointFile{
		sourcePath: sourcePath,
		raw:        append([]SourceBreakpoint(nil), reqBps...),
		ids:        ids,
	}
	if canonPath != "" {
		s.breakpoints[canonPath] = entry
	}

	respBps := make([]Breakpoint, 0, len(reqBps))
	ipcBps := make([]ipcBreakpoint, 0, len(reqBps))

	if s.plan == nil {
		for i, bp := range reqBps {
			respBps = append(respBps, Breakpoint{
				ID:       ids[i],
				Verified: false,
				Line:     bp.Line,
				Message:  "Pending script instrumentation",
			})
		}
		return respBps, 0, nil
	}

	fileID, found := s.plan.FileIDByPath[canonPath]
	if !found {
		for i, bp := range reqBps {
			respBps = append(respBps, Breakpoint{
				ID:       ids[i],
				Verified: false,
				Line:     bp.Line,
				Message:  "Source file is not instrumented in this debug session",
			})
		}
		return respBps, 0, nil
	}

	entry.fileID = fileID
	origPath := sourcePath
	if f := s.plan.Files[fileID]; f != nil && f.OriginalPath != "" {
		origPath = f.OriginalPath
	}

	seenLines := make(map[int]bool, len(reqBps))
	for i, bp := range reqBps {
		bpID := ids[i]

		snapped := bp.Line
		ok := true
		if s.plan.SourceMap != nil {
			snapped, ok = s.plan.SourceMap.NearestExecutableLine(fileID, bp.Line)
		}
		if !ok || snapped <= 0 {
			respBps = append(respBps, Breakpoint{
				ID:       bpID,
				Verified: false,
				Line:     bp.Line,
				Source:   &Source{Name: filepath.Base(origPath), Path: origPath},
				Message:  "No executable statement found at or after this line",
			})
			continue
		}

		respBps = append(respBps, Breakpoint{
			ID:       bpID,
			Verified: true,
			Line:     snapped,
			Source:   &Source{Name: filepath.Base(origPath), Path: origPath},
		})

		if !seenLines[snapped] {
			seenLines[snapped] = true
			ipcBps = append(ipcBps, ipcBreakpoint{
				Line: snapped,
				Cond: bp.Condition,
				Hit:  parseHitCondition(bp.HitCondition),
				Log:  bp.LogMessage,
			})
		}
	}

	entry.resolved = ipcBps
	return respBps, fileID, ipcBps
}

func (s *Session) reResolveAllBreakpointsLocked() []Breakpoint {
	if s.plan == nil || len(s.breakpoints) == 0 {
		return nil
	}
	keys := slices.Sorted(maps.Keys(s.breakpoints))

	var changed []Breakpoint
	for _, canonPath := range keys {
		entry := s.breakpoints[canonPath]
		respBps, _, _ := s.storeAndResolveBreakpointsLocked(entry.sourcePath, canonPath, entry.raw, entry.ids)
		changed = append(changed, respBps...)
	}
	return changed
}

func hasIPCBreakpointAtLine(bps []ipcBreakpoint, line int) bool {
	return slices.ContainsFunc(bps, func(bp ipcBreakpoint) bool {
		return bp.Line == line
	})
}

func (s *Session) userIPCBreakpointsForFileLocked(fileID int) []ipcBreakpoint {
	var out []ipcBreakpoint
	for _, entry := range s.breakpoints {
		if entry.fileID == fileID && len(entry.resolved) > 0 {
			out = append(out, entry.resolved...)
		}
	}
	if out == nil {
		return []ipcBreakpoint{}
	}
	return out
}

func (s *Session) effectiveIPCBreakpointsLocked(fileID int, userBps []ipcBreakpoint) []ipcBreakpoint {
	out := make([]ipcBreakpoint, 0, len(userBps)+1)
	out = append(out, userBps...)
	if s.entryFuncBPActive && fileID > 0 && s.entryFuncBPFileID == fileID && s.entryFuncBPLine > 0 {
		if !hasIPCBreakpointAtLine(out, s.entryFuncBPLine) {
			out = append(out, ipcBreakpoint{Line: s.entryFuncBPLine})
		}
	}
	return out
}

func (s *Session) sendEffectiveBreakpointsForFile(rc *runtimeConn, fileID int) error {
	s.bpSendMu.Lock()
	defer s.bpSendMu.Unlock()

	s.mu.Lock()
	if s.activeConn != rc || !rc.configSent || s.terminating || s.terminated {
		s.mu.Unlock()
		return nil
	}
	userBps := s.userIPCBreakpointsForFileLocked(fileID)
	sendBps := s.effectiveIPCBreakpointsLocked(fileID, userBps)
	s.mu.Unlock()

	return rc.send(ipcSetBreakpointsCmd{
		Cmd:         "setBreakpoints",
		FileID:      fileID,
		Breakpoints: sendBps,
	})
}

func (s *Session) buildConfigCmdLocked(stopOnEntry bool) ipcConfigCmd {
	bpMap := make(map[string][]ipcBreakpoint)
	for _, entry := range s.breakpoints {
		if entry.fileID > 0 && len(entry.resolved) > 0 {
			key := strconv.Itoa(entry.fileID)
			bpMap[key] = slices.Clone(entry.resolved)
		}
	}
	if s.entryFuncBPActive && s.entryFuncBPFileID > 0 && s.entryFuncBPLine > 0 {
		key := strconv.Itoa(s.entryFuncBPFileID)
		existing := bpMap[key]
		if !hasIPCBreakpointAtLine(existing, s.entryFuncBPLine) {
			bpMap[key] = append(existing, ipcBreakpoint{Line: s.entryFuncBPLine})
		}
	}
	return ipcConfigCmd{
		Cmd:         "config",
		Breakpoints: bpMap,
		StopOnEntry: stopOnEntry,
	}
}

func (s *Session) handleConfigurationDone(req *Request) {
	s.mu.Lock()
	s.configDone = true
	var rc *runtimeConn
	var cfg ipcConfigCmd
	if s.activeConn != nil && !s.activeConn.configSent {
		rc = s.activeConn
		stopOnEntry := !s.hadRuntimeConfig && s.launchArgs.StopOnEntry && !s.entryFuncBPActive
		cfg = s.buildConfigCmdLocked(stopOnEntry)
		rc.configSent = true
		s.hadRuntimeConfig = true
	}
	s.mu.Unlock()

	if rc != nil {
		if err := rc.send(cfg); err != nil {
			s.logger.Printf("ERROR failed to send initial config to runtime PID %d: %v", rc.pid, err)
		}
	}

	s.sendResponse(req, nil)
}

func (s *Session) handleThreads(req *Request) {
	s.sendResponse(req, ThreadsResponseBody{
		Threads: []Thread{
			{ID: defaultMainThreadID, Name: "AutoIt Main Thread"},
		},
	})
}

func (s *Session) handleStackTrace(req *Request) {
	var args StackTraceArguments
	if len(req.Arguments) > 0 {
		_ = json.Unmarshal(req.Arguments, &args)
	}

	s.mu.Lock()
	rawFrames := slices.Clone(s.stackFrames)
	plan := s.plan
	s.mu.Unlock()

	allFrames := make([]StackFrame, 0, len(rawFrames))
	for _, f := range rawFrames {
		var src *Source
		if plan != nil {
			if fileInfo := plan.Files[f.FileID]; fileInfo != nil && fileInfo.OriginalPath != "" {
				src = &Source{
					Name: filepath.Base(fileInfo.OriginalPath),
					Path: fileInfo.OriginalPath,
				}
			}
		}
		name := f.Name
		if name == "" {
			name = "<main>"
		}
		allFrames = append(allFrames, StackFrame{
			ID:     f.ID,
			Name:   name,
			Source: src,
			Line:   f.Line,
			Column: 1,
		})
	}

	total := len(allFrames)
	start := min(max(args.StartFrame, 0), total)
	end := total
	if args.Levels > 0 {
		end = min(start+args.Levels, total)
	}

	s.sendResponse(req, StackTraceResponseBody{
		StackFrames: allFrames[start:end],
		TotalFrames: total,
	})
}

func (s *Session) handleScopes(req *Request) {
	var args ScopesArguments
	if len(req.Arguments) > 0 {
		_ = json.Unmarshal(req.Arguments, &args)
	}

	s.mu.Lock()
	localsRef := s.allocVarRefLocked(varRefEntry{
		kind:    varRefLocals,
		frameID: args.FrameID,
	})
	globalsRef := s.allocVarRefLocked(varRefEntry{
		kind:    varRefGlobals,
		frameID: args.FrameID,
	})
	s.mu.Unlock()

	s.sendResponse(req, ScopesResponseBody{
		Scopes: []Scope{
			{
				Name:               "Locals",
				PresentationHint:   "locals",
				VariablesReference: localsRef,
				Expensive:          false,
			},
			{
				Name:               "Globals",
				PresentationHint:   "globals",
				VariablesReference: globalsRef,
				Expensive:          true,
			},
		},
	})
}

func (s *Session) allocVarRefLocked(entry varRefEntry) int {
	ref := s.nextVarRef
	if ref <= 0 {
		ref = 1
	}
	s.nextVarRef = ref + 1
	s.varRefs[ref] = entry
	return ref
}

func (s *Session) clearVarRefsLocked() {
	s.varRefs = make(map[int]varRefEntry)
	s.nextVarRef = 1
}

func (s *Session) handleVariables(req *Request) {
	var args VariablesArguments
	if len(req.Arguments) > 0 {
		if err := json.Unmarshal(req.Arguments, &args); err != nil {
			s.sendErrorResponse(req, fmt.Sprintf("invalid variables arguments: %v", err))
			return
		}
	}

	s.mu.Lock()
	entry, ok := s.varRefs[args.VariablesReference]
	s.mu.Unlock()
	if !ok {
		s.sendResponse(req, VariablesResponseBody{Variables: []Variable{}})
		return
	}

	var scopeStr string
	switch entry.kind {
	case varRefLocals:
		scopeStr = "locals"
	case varRefGlobals:
		scopeStr = "globals"
	case varRefExpand:
		scopeStr = "expand"
	default:
		s.sendResponse(req, VariablesResponseBody{Variables: []Variable{}})
		return
	}

	reply, err := s.callRuntimeRPC(func(reqID int) any {
		return ipcVarsCmd{
			Cmd:     "vars",
			ReqID:   reqID,
			Scope:   scopeStr,
			FrameID: entry.frameID,
			Path:    entry.path,
		}
	})
	if err != nil {
		s.sendErrorResponse(req, err.Error())
		return
	}

	var resp ipcVarsMsg
	if err := json.Unmarshal(reply.raw, &resp); err != nil {
		s.sendErrorResponse(req, fmt.Sprintf("decode runtime vars response: %v", err))
		return
	}

	items := resp.Items
	if args.Start > 0 {
		if args.Start >= len(items) {
			items = nil
		} else {
			items = items[args.Start:]
		}
	}
	if args.Count > 0 && args.Count < len(items) {
		items = items[:args.Count]
	}

	vars := make([]Variable, 0, len(items))
	s.mu.Lock()
	for _, it := range items {
		childRef := 0
		if it.Expandable && it.Path != "" {
			childRef = s.allocVarRefLocked(varRefEntry{
				kind:    varRefExpand,
				frameID: entry.frameID,
				path:    it.Path,
			})
		}
		vars = append(vars, Variable{
			Name:               it.Name,
			Value:              it.Value,
			Type:               it.Type,
			EvaluateName:       it.Path,
			VariablesReference: childRef,
		})
	}
	s.mu.Unlock()

	s.sendResponse(req, VariablesResponseBody{Variables: vars})
}

func (s *Session) handleSetVariable(req *Request) {
	var args SetVariableArguments
	if len(req.Arguments) > 0 {
		if err := json.Unmarshal(req.Arguments, &args); err != nil {
			s.sendErrorResponse(req, fmt.Sprintf("invalid setVariable arguments: %v", err))
			return
		}
	}

	s.mu.Lock()
	entry, ok := s.varRefs[args.VariablesReference]
	s.mu.Unlock()
	if !ok {
		s.sendErrorResponse(req, "unknown variablesReference")
		return
	}

	scopeStr := "locals"
	if entry.kind == varRefGlobals {
		scopeStr = "globals"
	}

	reply, err := s.callRuntimeRPC(func(reqID int) any {
		return ipcSetVarCmd{
			Cmd:     "setvar",
			ReqID:   reqID,
			Scope:   scopeStr,
			FrameID: entry.frameID,
			Name:    args.Name,
			Value:   args.Value,
		}
	})
	if err != nil {
		s.sendErrorResponse(req, err.Error())
		return
	}

	var resp ipcSetVarMsg
	if err := json.Unmarshal(reply.raw, &resp); err != nil {
		s.sendErrorResponse(req, fmt.Sprintf("decode runtime setvar response: %v", err))
		return
	}
	if !resp.OK {
		msg := strings.TrimSpace(resp.Error)
		if msg == "" {
			msg = fmt.Sprintf("failed to set variable %s", args.Name)
		}
		s.sendErrorResponse(req, msg)
		return
	}

	s.sendResponse(req, SetVariableResponseBody{
		Value: resp.Value,
		Type:  resp.ValueType,
	})
}

func (s *Session) handleEvaluate(req *Request) {
	var args EvaluateArguments
	if len(req.Arguments) > 0 {
		if err := json.Unmarshal(req.Arguments, &args); err != nil {
			s.sendErrorResponse(req, fmt.Sprintf("invalid evaluate arguments: %v", err))
			return
		}
	}

	expr := strings.TrimSpace(args.Expression)
	if expr == "" {
		s.sendErrorResponse(req, "empty evaluation expression")
		return
	}

	reply, err := s.callRuntimeRPC(func(reqID int) any {
		return ipcEvalCmd{
			Cmd:     "eval",
			ReqID:   reqID,
			FrameID: args.FrameID,
			Expr:    expr,
		}
	})
	if err != nil {
		s.sendErrorResponse(req, err.Error())
		return
	}

	var resp ipcEvalMsg
	if err := json.Unmarshal(reply.raw, &resp); err != nil {
		s.sendErrorResponse(req, fmt.Sprintf("decode runtime eval response: %v", err))
		return
	}
	if !resp.OK {
		msg := strings.TrimSpace(resp.Error)
		if msg == "" {
			msg = fmt.Sprintf("evaluation failed for %q", expr)
		}
		s.sendErrorResponse(req, msg)
		return
	}

	childRef := 0
	if resp.Expandable && resp.Path != "" {
		s.mu.Lock()
		childRef = s.allocVarRefLocked(varRefEntry{
			kind:    varRefExpand,
			frameID: args.FrameID,
			path:    resp.Path,
		})
		s.mu.Unlock()
	}

	s.sendResponse(req, EvaluateResponseBody{
		Result:             resp.Value,
		Type:               resp.ValueType,
		VariablesReference: childRef,
	})
}

func (s *Session) callRuntimeRPC(buildCmd func(reqID int) any) (rpcReply, error) {
	s.mu.Lock()
	rc := s.activeConn
	if rc == nil {
		s.mu.Unlock()
		return rpcReply{}, errors.New("no active debuggee connection")
	}
	s.nextReqID++
	reqID := s.nextReqID
	ch := make(chan rpcReply, 1)
	s.pendingRPC[reqID] = &pendingRPCEntry{
		connID: rc.id,
		ch:     ch,
	}
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		delete(s.pendingRPC, reqID)
		s.mu.Unlock()
	}()

	if err := rc.send(buildCmd(reqID)); err != nil {
		return rpcReply{}, fmt.Errorf("send runtime command: %w", err)
	}

	timer := time.NewTimer(s.opts.RPCTimeout)
	defer timer.Stop()

	select {
	case rep := <-ch:
		if rep.err != nil {
			return rpcReply{}, rep.err
		}
		return rep, nil
	case <-s.sessCtx.Done():
		return rpcReply{}, errors.New("debug session closed")
	case <-timer.C:
		return rpcReply{}, errors.New("timed out waiting for debuggee response")
	}
}

func (s *Session) failPendingRPCsLocked(connID uint64, reason error) {
	for reqID, entry := range s.pendingRPC {
		if connID == 0 || entry.connID == connID {
			select {
			case entry.ch <- rpcReply{err: reason}:
			default:
			}
			delete(s.pendingRPC, reqID)
		}
	}
}

func (s *Session) handleResume(req *Request, cmd string) {
	s.mu.Lock()
	rc := s.activeConn
	if rc == nil {
		s.mu.Unlock()
		s.sendErrorResponse(req, "no active debuggee connection")
		return
	}
	s.stopped = false
	s.clearVarRefsLocked()
	s.failPendingRPCsLocked(rc.id, errors.New("debuggee resumed"))
	s.mu.Unlock()

	if err := rc.send(ipcSimpleCmd{Cmd: cmd}); err != nil {
		s.sendErrorResponse(req, fmt.Sprintf("send %s command: %v", cmd, err))
		return
	}

	if cmd == "continue" {
		s.sendResponse(req, ContinueResponseBody{AllThreadsContinued: true})
	} else {
		s.sendResponse(req, nil)
	}
}

func (s *Session) handlePause(req *Request) {
	s.mu.Lock()
	rc := s.activeConn
	s.mu.Unlock()
	if rc == nil {
		s.sendErrorResponse(req, "no active debuggee connection")
		return
	}
	if err := rc.send(ipcSimpleCmd{Cmd: "pause"}); err != nil {
		s.sendErrorResponse(req, fmt.Sprintf("send pause command: %v", err))
		return
	}
	s.sendResponse(req, nil)
}

func (s *Session) handleTerminate(req *Request) {
	s.terminateAndCleanup(true, true)
	s.sendResponse(req, nil)
}

func (s *Session) handleDisconnect(req *Request) {
	var args DisconnectArguments
	if len(req.Arguments) > 0 {
		_ = json.Unmarshal(req.Arguments, &args)
	}
	killDebuggee := true
	if args.TerminateDebuggee != nil {
		killDebuggee = *args.TerminateDebuggee
	}

	s.terminateAndCleanup(killDebuggee, false)
	s.sendResponse(req, nil)
	if c := s.getConn(); c != nil {
		c.Stop()
	}
}

// --- IPC Accept & Runtime Connection Lifecycle ---

func (s *Session) acceptLoop(srv IPCServer) {
	for {
		conn, err := srv.Accept(s.sessCtx)
		if err != nil {
			if errors.Is(err, ErrServerClosed) || errors.Is(err, context.Canceled) || s.sessCtx.Err() != nil {
				return
			}
			s.logger.Printf("DEBUG dap ipc accept ended: %v", err)
			return
		}

		s.wg.Go(func() {
			s.handleIncomingIPCConn(conn)
		})
	}
}

func (s *Session) handleIncomingIPCConn(conn IPCConn) {
	br := bufio.NewReaderSize(conn, 64*1024)

	// Guard the initial hello read with a timeout so an idle rogue connection
	// cannot linger or block session shutdown.
	helloDone := make(chan struct{})
	helloTimer := time.AfterFunc(s.opts.HelloTimeout, func() {
		select {
		case <-helloDone:
		default:
			_ = conn.Close()
		}
	})

	firstLine, err := readIPCLine(br)
	close(helloDone)
	helloTimer.Stop()
	if err != nil {
		_ = conn.Close()
		return
	}

	var env ipcEnvelope
	if err := json.Unmarshal(firstLine, &env); err != nil || env.Type != "hello" {
		s.logger.Printf("WARN rejecting IPC connection: expected hello message, got %q", string(firstLine))
		_ = conn.Close()
		return
	}

	var hello ipcHelloMsg
	if err := json.Unmarshal(firstLine, &hello); err != nil {
		_ = conn.Close()
		return
	}

	s.mu.Lock()
	if s.terminating || s.terminated {
		s.mu.Unlock()
		_ = conn.Close()
		return
	}
	if subtle.ConstantTimeCompare([]byte(hello.Token), []byte(s.sessionToken)) != 1 {
		s.mu.Unlock()
		s.logger.Printf("WARN rejecting IPC connection from PID %d: invalid session token", hello.PID)
		_ = conn.Close()
		return
	}

	// If another connection is already active and we are neither expecting elevation
	// nor configured to follow elevation, reject the duplicate connection.
	if s.activeConn != nil && !s.awaitingElevation && !s.launchArgs.followElevationEnabled() {
		s.mu.Unlock()
		s.logger.Printf("WARN rejecting secondary IPC connection from PID %d (followElevation=false)", hello.PID)
		_ = conn.Close()
		return
	}

	s.nextConnID++
	newUser := strings.TrimSpace(hello.User)
	rc := newRuntimeConn(s.nextConnID, conn, hello.PID, hello.Elevated, newUser)

	oldConn := s.activeConn
	prevUser := s.activeUser
	isCrossUser := prevUser != "" && newUser != "" && !strings.EqualFold(prevUser, newUser)
	wasAwaitingElevation := s.awaitingElevation
	wasHandoff := s.hasEverConnected || wasAwaitingElevation
	s.cancelElevationTimerLocked()
	s.awaitingElevation = false
	s.hasEverConnected = true
	s.activeConn = rc
	if hello.PID > 0 {
		s.activePID = hello.PID
	}
	s.activeElevated = hello.Elevated
	if newUser != "" {
		s.activeUser = newUser
	}
	s.stopped = false
	s.clearVarRefsLocked()
	if oldConn != nil {
		s.failPendingRPCsLocked(oldConn.id, errors.New("debug session handed off to elevated process"))
	}

	var sendCfg bool
	var cfg ipcConfigCmd
	if s.configDone {
		stopOnEntry := !s.hadRuntimeConfig && s.launchArgs.StopOnEntry && !s.entryFuncBPActive
		cfg = s.buildConfigCmdLocked(stopOnEntry)
		rc.configSent = true
		s.hadRuntimeConfig = true
		sendCfg = true
	}
	s.mu.Unlock()

	if oldConn != nil {
		oldConn.close()
	}

	if wasHandoff && hello.Elevated {
		switch {
		case newUser != "" && isCrossUser:
			s.sendConsoleOutput(fmt.Sprintf("Connected to elevated AutoIt3 process (PID %d, user %s) after cross-user elevation handoff.\n", hello.PID, newUser))
		case newUser != "":
			s.sendConsoleOutput(fmt.Sprintf("Connected to elevated AutoIt3 process (PID %d, user %s).\n", hello.PID, newUser))
		default:
			s.sendConsoleOutput(fmt.Sprintf("Connected to elevated AutoIt3 process (PID %d).\n", hello.PID))
		}
	} else if wasAwaitingElevation || (wasHandoff && isCrossUser) {
		switch {
		case newUser != "" && isCrossUser:
			s.sendConsoleOutput(fmt.Sprintf("Connected to AutoIt3 process (PID %d, user %s) after cross-user elevation handoff.\n", hello.PID, newUser))
		case newUser != "":
			s.sendConsoleOutput(fmt.Sprintf("Connected to AutoIt3 process (PID %d, user %s) after elevation handoff.\n", hello.PID, newUser))
		default:
			s.sendConsoleOutput(fmt.Sprintf("Connected to AutoIt3 process (PID %d) after elevation handoff.\n", hello.PID))
		}
	}

	if sendCfg {
		if err := rc.send(cfg); err != nil {
			s.logger.Printf("ERROR failed to send config to runtime PID %d: %v", rc.pid, err)
			rc.close()
			rc.markDone()
			s.onRuntimeDisconnected(rc)
			return
		}
	}

	s.readRuntimeLoop(rc, br)
}

func (s *Session) readRuntimeLoop(rc *runtimeConn, br *bufio.Reader) {
	defer func() {
		rc.close()
		rc.markDone()
		s.onRuntimeDisconnected(rc)
	}()

	for {
		line, err := readIPCLine(br)
		if err != nil {
			if !errors.Is(err, io.EOF) {
				s.logger.Printf("DEBUG runtime PID %d IPC read ended: %v", rc.pid, err)
			}
			return
		}
		if len(line) == 0 {
			continue
		}

		var env ipcEnvelope
		if err := json.Unmarshal(line, &env); err != nil {
			s.logger.Printf("WARN ignoring malformed IPC JSON from PID %d: %v", rc.pid, err)
			continue
		}

		switch env.Type {
		case "stopped":
			var msg ipcStoppedMsg
			if err := json.Unmarshal(line, &msg); err == nil {
				s.handleRuntimeStopped(rc, msg)
			}
		case "output":
			var msg ipcOutputMsg
			if err := json.Unmarshal(line, &msg); err == nil {
				s.emitRemappedOutput(msg.Category, msg.Text)
			}
		case "elevating":
			var msg ipcElevatingMsg
			if err := json.Unmarshal(line, &msg); err == nil {
				s.handleRuntimeElevating(rc, msg)
			}
		case "elevate_failed":
			var msg ipcElevateFailedMsg
			if err := json.Unmarshal(line, &msg); err == nil {
				s.handleRuntimeElevateFailed(rc, msg)
			}
		case "vars":
			var msg ipcVarsMsg
			if err := json.Unmarshal(line, &msg); err == nil {
				s.deliverRPCReply(msg.ReqID, "vars", line)
			}
		case "eval":
			var msg ipcEvalMsg
			if err := json.Unmarshal(line, &msg); err == nil {
				s.deliverRPCReply(msg.ReqID, "eval", line)
			}
		case "setvar":
			var msg ipcSetVarMsg
			if err := json.Unmarshal(line, &msg); err == nil {
				s.deliverRPCReply(msg.ReqID, "setvar", line)
			}
		case "exited":
			var msg ipcExitedMsg
			if err := json.Unmarshal(line, &msg); err == nil {
				s.mu.Lock()
				rc.hasExitCode = true
				rc.exitCode = msg.ExitCode
				s.mu.Unlock()
			}
			return
		default:
			s.logger.Printf("DEBUG ignoring unknown IPC message type %q from PID %d", env.Type, rc.pid)
		}
	}
}

func (s *Session) handleRuntimeStopped(rc *runtimeConn, msg ipcStoppedMsg) {
	s.mu.Lock()
	if s.activeConn != rc || s.terminating || s.terminated {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	reason := msg.Reason
	clearEntryBP := false
	if s.entryFuncBPActive && msg.FileID == s.entryFuncBPFileID && msg.Line == s.entryFuncBPLine {
		s.entryFuncBPActive = false
		userBps := s.userIPCBreakpointsForFileLocked(msg.FileID)
		if !hasIPCBreakpointAtLine(userBps, msg.Line) {
			clearEntryBP = true
			if strings.EqualFold(strings.TrimSpace(reason), "breakpoint") {
				reason = "entry"
			}
		}
	}
	s.stopReason = reason
	s.stopError = msg.Error
	s.stopExtended = msg.Extended
	s.clearVarRefsLocked()

	if len(msg.Stack) > 0 {
		s.stackFrames = slices.Clone(msg.Stack)
	} else {
		s.stackFrames = []ipcStackFrame{{
			ID:     0,
			Name:   "<main>",
			FileID: msg.FileID,
			Line:   msg.Line,
		}}
	}
	s.mu.Unlock()

	if clearEntryBP {
		if err := s.sendEffectiveBreakpointsForFile(rc, msg.FileID); err != nil {
			s.logger.Printf("DEBUG failed to clear one-shot entryFunction breakpoint for fileId=%d: %v", msg.FileID, err)
		}
	}

	s.sendEvent("stopped", StoppedEventBody{
		Reason:            normalizeStopReason(reason),
		ThreadID:          defaultMainThreadID,
		AllThreadsStopped: true,
	})
}

func (s *Session) handleRuntimeElevating(rc *runtimeConn, msg ipcElevatingMsg) {
	s.mu.Lock()
	if s.activeConn != rc || s.terminating || s.terminated {
		s.mu.Unlock()
		return
	}
	if !s.launchArgs.followElevationEnabled() {
		s.mu.Unlock()
		s.sendConsoleOutput("Process requested UAC elevation (runas), but followElevation is disabled.\n")
		return
	}
	s.enterElevationWaitLocked()
	s.mu.Unlock()

	s.sendConsoleOutput(fmt.Sprintf("Process (PID %d) requested elevation (runas); waiting for elevated process...\n", msg.PID))
}

func (s *Session) handleRuntimeElevateFailed(rc *runtimeConn, msg ipcElevateFailedMsg) {
	s.mu.Lock()
	if s.activeConn != rc || s.terminating || s.terminated {
		s.mu.Unlock()
		return
	}
	if !s.awaitingElevation {
		s.mu.Unlock()
		return
	}
	s.cancelElevationTimerLocked()
	s.awaitingElevation = false
	s.mu.Unlock()

	if msg.Error != 0 {
		s.sendConsoleOutput(fmt.Sprintf("Elevation request from process (PID %d) failed or was cancelled (@error=%d).\n", msg.PID, msg.Error))
	} else {
		s.sendConsoleOutput(fmt.Sprintf("Elevation request from process (PID %d) failed or was cancelled.\n", msg.PID))
	}
}

func (s *Session) deliverRPCReply(reqID int, msgType string, raw []byte) {
	rawCopy := slices.Clone(raw)

	s.mu.Lock()
	entry := s.pendingRPC[reqID]
	s.mu.Unlock()

	if entry != nil {
		select {
		case entry.ch <- rpcReply{msgType: msgType, raw: rawCopy}:
		default:
		}
	}
}

func (s *Session) onRuntimeDisconnected(rc *runtimeConn) {
	s.mu.Lock()
	s.failPendingRPCsLocked(rc.id, errors.New("debuggee disconnected"))

	// If this connection was already superseded by an elevated handoff Process B, ignore its exit.
	if s.activeConn != rc {
		s.mu.Unlock()
		return
	}

	s.activeConn = nil
	s.stopped = false
	s.clearVarRefsLocked()

	if s.terminating || s.terminated {
		s.mu.Unlock()
		return
	}

	// Dynamic elevation handoff in progress: keep session alive waiting for Process B!
	if s.awaitingElevation {
		s.mu.Unlock()
		return
	}

	// Normal exit of the active debuggee connection.
	hasRuntimeExit := rc.hasExitCode
	exitCode := rc.exitCode
	initDone := s.initialProcDone
	isInitialNonElevated := rc.id == 1 && !rc.elevated && !s.launchArgs.RunAsAdmin
	s.mu.Unlock()

	// If this was the initial non-elevated process, wait briefly for its stdout/stderr
	// pipes to finish draining so any final /ErrorStdOut lines emit before `terminated`.
	if isInitialNonElevated && initDone != nil {
		select {
		case <-initDone:
		case <-time.After(500 * time.Millisecond):
		}
	}

	s.mu.Lock()
	if !hasRuntimeExit && rc.id == 1 && s.initialProcExited {
		exitCode = s.initialExitCode
	}
	s.mu.Unlock()

	s.finishSession(exitCode)
}

func (s *Session) waitInitialProcess(proc runningProcess) {
	exitCode, err := proc.Wait()

	s.mu.Lock()
	s.initialProcExited = true
	s.initialExitCode = exitCode

	if s.terminating || s.terminated {
		s.mu.Unlock()
		return
	}

	// If an active runtime (e.g. elevated Process B) is already connected, Process A exiting is normal.
	if s.hasEverConnected || s.activeConn != nil {
		s.mu.Unlock()
		return
	}

	// If UAC elevation was explicitly cancelled/denied in ShellExecuteW("runas"), fail fast.
	if errors.Is(err, ErrElevationCancelled) {
		s.mu.Unlock()
		s.sendConsoleOutput("UAC elevation was cancelled or denied.\n")
		s.finishSession(exitCode)
		return
	}

	if err != nil {
		s.mu.Unlock()
		s.sendConsoleOutput(fmt.Sprintf("AutoIt3 process exited with error: %v\n", err))
		s.finishSession(exitCode)
		return
	}

	expectElev := (s.plan != nil && s.plan.HasRequireAdmin) ||
		s.launchArgs.ExpectElevation ||
		s.launchArgs.RunAsAdmin

	if expectElev {
		if !s.awaitingElevation {
			s.enterElevationWaitLocked()
			s.mu.Unlock()
			s.sendConsoleOutput("Waiting for UAC elevation confirmation...\n")
			return
		}
		s.mu.Unlock()
		return
	}

	s.mu.Unlock()
	s.finishSession(exitCode)
}

func (s *Session) enterElevationWaitLocked() {
	s.cancelElevationTimerLocked()
	s.awaitingElevation = true
	s.elevationGen++
	gen := s.elevationGen
	timeout := s.launchArgs.elevationTimeout()
	s.elevationTimer = time.AfterFunc(timeout, func() {
		s.onElevationTimeout(gen)
	})
}

func (s *Session) cancelElevationTimerLocked() {
	if s.elevationTimer != nil {
		s.elevationTimer.Stop()
		s.elevationTimer = nil
	}
}

func (s *Session) onElevationTimeout(gen uint64) {
	s.mu.Lock()
	if !s.awaitingElevation || s.elevationGen != gen || s.terminating || s.terminated {
		s.mu.Unlock()
		return
	}
	s.awaitingElevation = false
	s.elevationTimer = nil

	// If the original Process A is still actively connected (e.g. user cancelled a dynamic
	// ShellExecute("runas") UAC dialog and Process A continued executing), keep debugging Process A!
	if s.activeConn != nil {
		s.mu.Unlock()
		s.sendConsoleOutput("Elevation handoff timed out; continuing with the current AutoIt3 process.\n")
		return
	}

	exitCode := s.initialExitCode
	s.mu.Unlock()

	s.sendConsoleOutput("Timed out waiting for elevated AutoIt3 process (UAC elevation may have been cancelled or declined).\n")
	s.finishSession(exitCode)
}

func (s *Session) finishSession(exitCode int) {
	s.mu.Lock()
	if s.terminated {
		s.mu.Unlock()
		return
	}
	s.terminated = true
	s.cancelElevationTimerLocked()
	s.awaitingElevation = false
	s.failPendingRPCsLocked(0, errors.New("debug session ended"))
	emitExited := !s.exitedSent
	s.exitedSent = true
	ipcSrv := s.ipcServer
	s.mu.Unlock()

	if ipcSrv != nil {
		_ = ipcSrv.Close()
	}
	s.removeShadowDir()
	if emitExited {
		s.sendEvent("exited", ExitedEventBody{ExitCode: exitCode})
	}
	s.sendEvent("terminated", TerminatedEventBody{})
}

func (s *Session) terminateAndCleanup(killDebuggee bool, emitTerminated bool) {
	s.mu.Lock()
	if s.terminated {
		ipcSrv := s.ipcServer
		s.mu.Unlock()
		if ipcSrv != nil {
			_ = ipcSrv.Close()
		}
		s.removeShadowDir()
		return
	}
	s.terminating = true
	s.cancelElevationTimerLocked()
	s.awaitingElevation = false
	s.failPendingRPCsLocked(0, errors.New("debug session terminated"))

	rc := s.activeConn
	pid := s.activePID
	elevated := s.activeElevated
	initProc := s.initialProc
	initDone := s.initialProcDone
	initExited := s.initialProcExited
	ipcSrv := s.ipcServer
	s.mu.Unlock()

	if killDebuggee {
		exitedGracefully := false
		if rc != nil {
			_ = rc.send(ipcSimpleCmd{Cmd: "terminate"})
			timer := time.NewTimer(s.opts.TerminateGrace)
			select {
			case <-rc.done:
				exitedGracefully = true
			case <-timer.C:
			}
			timer.Stop()
		}

		// Fallback to process tree kill if cooperative IPC terminate did not exit in time,
		// or if no IPC connection was active while an OS process is still alive.
		needForceKill := !exitedGracefully && pid > 0 && (rc != nil || !initExited)
		if needForceKill {
			if err := s.killProcessTreeFn(initProc, pid); err != nil {
				if errors.Is(err, ErrAccessDenied) {
					hint := fmt.Sprintf(
						"Warning: unable to force-terminate elevated AutoIt3 process (PID %d): access denied across the Windows UAC boundary. Please close the process manually from an elevated terminal or Task Manager.\n",
						pid,
					)
					if !elevated {
						hint = fmt.Sprintf(
							"Warning: unable to force-terminate AutoIt3 process (PID %d): access denied. Please close it manually.\n",
							pid,
						)
					}
					s.sendConsoleOutput(hint)
				} else {
					s.logger.Printf("DEBUG fallback killProcessTree(PID %d) returned: %v", pid, err)
				}
			}
		}

		if rc != nil {
			rc.close()
		}

		// Give the initial process monitor a moment to finish draining pipes before cleanup.
		if initDone != nil {
			select {
			case <-initDone:
			case <-time.After(500 * time.Millisecond):
			}
		}
	} else if rc != nil {
		rc.close()
	}

	if ipcSrv != nil {
		_ = ipcSrv.Close()
	}

	s.mu.Lock()
	alreadyTerminated := s.terminated
	s.terminated = true
	s.activeConn = nil
	s.mu.Unlock()

	s.removeShadowDir()
	if emitTerminated && !alreadyTerminated {
		s.sendEvent("terminated", TerminatedEventBody{})
	}
}

func (s *Session) removeShadowDir() {
	s.mu.Lock()
	dir := s.shadowDir
	if s.cleanedUp || dir == "" {
		s.mu.Unlock()
		return
	}
	s.cleanedUp = true
	s.mu.Unlock()

	_ = os.RemoveAll(dir)
}

// --- Resolution & Parsing Helpers ---

func generateSessionToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func normalizeStopReason(reason string) string {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "breakpoint":
		return "breakpoint"
	case "step":
		return "step"
	case "entry":
		return "entry"
	case "pause":
		return "pause"
	case "exception":
		return "exception"
	default:
		return "pause"
	}
}

func parseHitCondition(cond string) int {
	s := strings.TrimSpace(cond)
	if s == "" {
		return 0
	}
	for _, prefix := range []string{">=", "==", ">", "="} {
		if after, ok := strings.CutPrefix(s, prefix); ok {
			s = strings.TrimSpace(after)
			break
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

func resolveStdIncludeDir(aiPath string, install workspace.AutoItInstall) string {
	if trimmed := strings.TrimSpace(aiPath); trimmed != "" {
		var baseDir string
		if info, err := os.Stat(trimmed); err == nil {
			if info.IsDir() {
				baseDir = trimmed
			} else {
				baseDir = filepath.Dir(trimmed)
			}
		}
		if baseDir != "" {
			inc := filepath.Join(baseDir, "Include")
			if info, err := os.Stat(inc); err == nil && info.IsDir() {
				return inc
			}
		}
	}
	return install.StdIncludeDir
}

func collectIncludeDirs(launchPaths, userIncludeDirs []string, stdIncludeDir string) []string {
	var out []string
	seen := make(map[string]struct{})
	add := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		key := workspace.CanonicalPath(dir)
		if _, exists := seen[key]; exists {
			return
		}
		seen[key] = struct{}{}
		out = append(out, dir)
	}
	for _, d := range launchPaths {
		add(d)
	}
	for _, d := range userIncludeDirs {
		add(d)
	}
	add(stdIncludeDir)
	return out
}

func resolveAutoItExe(aiPath string, mode useX64Mode, planUseX64 bool, install workspace.AutoItInstall) (string, error) {
	wantX64 := false
	explicitArch := false
	switch mode {
	case useX64ForceTrue:
		wantX64 = true
		explicitArch = true
	case useX64ForceFalse:
		wantX64 = false
		explicitArch = true
	case useX64Auto:
		if planUseX64 {
			wantX64 = true
			explicitArch = true
		}
	}

	pickFromDir := func(dir string) string {
		if dir == "" {
			return ""
		}
		primary := "AutoIt3.exe"
		fallback := "AutoIt3_x64.exe"
		if wantX64 {
			primary = "AutoIt3_x64.exe"
			fallback = "AutoIt3.exe"
		}
		if p := filepath.Join(dir, primary); isExistingFile(p) {
			return p
		}
		if p := filepath.Join(dir, fallback); isExistingFile(p) {
			return p
		}
		return ""
	}

	trimmed := strings.TrimSpace(aiPath)
	if trimmed != "" {
		if info, err := os.Stat(trimmed); err == nil {
			if info.IsDir() {
				if exe := pickFromDir(trimmed); exe != "" {
					return exe, nil
				}
				return "", fmt.Errorf("AutoIt3 executable not found in directory %q", trimmed)
			}
			// aiPath points directly to a file.
			if explicitArch {
				base := strings.ToLower(filepath.Base(trimmed))
				dir := filepath.Dir(trimmed)
				if wantX64 && base == "autoit3.exe" {
					if sib := filepath.Join(dir, "AutoIt3_x64.exe"); isExistingFile(sib) {
						return sib, nil
					}
				} else if !wantX64 && base == "autoit3_x64.exe" {
					if sib := filepath.Join(dir, "AutoIt3.exe"); isExistingFile(sib) {
						return sib, nil
					}
				}
			}
			return trimmed, nil
		}

		// Bare executable name on PATH.
		if !strings.ContainsAny(trimmed, `/\`) {
			if found, err := exec.LookPath(trimmed); err == nil {
				return found, nil
			}
		}
		return "", fmt.Errorf("configured AutoIt3 executable not found: %q", trimmed)
	}

	if install.InstallDir != "" {
		if exe := pickFromDir(install.InstallDir); exe != "" {
			return exe, nil
		}
	}
	if install.AutoItExe != "" && isExistingFile(install.AutoItExe) {
		if explicitArch && wantX64 {
			if sib := filepath.Join(filepath.Dir(install.AutoItExe), "AutoIt3_x64.exe"); isExistingFile(sib) {
				return sib, nil
			}
		}
		return install.AutoItExe, nil
	}

	// Final fallback: PATH lookup.
	names := []string{"AutoIt3.exe", "AutoIt3_x64.exe"}
	if wantX64 {
		names = []string{"AutoIt3_x64.exe", "AutoIt3.exe"}
	}
	for _, name := range names {
		if found, err := exec.LookPath(name); err == nil {
			return found, nil
		}
	}

	return "", errors.New("AutoIt3 executable not found; install AutoIt3 or configure 'aiPath' in launch.json / 'autoit.aiPath' in settings")
}

func isExistingFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}
