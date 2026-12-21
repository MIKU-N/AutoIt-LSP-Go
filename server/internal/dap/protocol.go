package dap

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/protocol"
)

// ProtocolMessage is the common header of every DAP 1.x wire message.
type ProtocolMessage struct {
	Seq  int    `json:"seq"`
	Type string `json:"type"` // "request", "response", "event"
}

// Request represents a client-to-adapter DAP request message.
type Request struct {
	Seq       int             `json:"seq"`
	Type      string          `json:"type"`
	Command   string          `json:"command"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

// Response represents an adapter-to-client DAP response message.
type Response struct {
	Seq        int    `json:"seq"`
	Type       string `json:"type"`
	RequestSeq int    `json:"request_seq"`
	Success    bool   `json:"success"`
	Command    string `json:"command"`
	Message    string `json:"message,omitempty"`
	Body       any    `json:"body,omitempty"`
}

// Event represents an adapter-to-client DAP event message.
type Event struct {
	Seq   int    `json:"seq"`
	Type  string `json:"type"`
	Event string `json:"event"`
	Body  any    `json:"body,omitempty"`
}

// InitializeRequestArguments holds arguments for the `initialize` request.
type InitializeRequestArguments struct {
	ClientID                     string `json:"clientID,omitempty"`
	ClientName                   string `json:"clientName,omitempty"`
	AdapterID                    string `json:"adapterID,omitempty"`
	Locale                       string `json:"locale,omitempty"`
	LinesStartAt1                *bool  `json:"linesStartAt1,omitempty"`
	ColumnsStartAt1              *bool  `json:"columnsStartAt1,omitempty"`
	PathFormat                   string `json:"pathFormat,omitempty"`
	SupportsVariableType         bool   `json:"supportsVariableType,omitempty"`
	SupportsVariablePaging       bool   `json:"supportsVariablePaging,omitempty"`
	SupportsRunInTerminalRequest bool   `json:"supportsRunInTerminalRequest,omitempty"`
}

// Capabilities is returned as the body of the `initialize` response.
type Capabilities struct {
	SupportsConfigurationDoneRequest  bool `json:"supportsConfigurationDoneRequest,omitempty"`
	SupportsConditionalBreakpoints    bool `json:"supportsConditionalBreakpoints,omitempty"`
	SupportsHitConditionalBreakpoints bool `json:"supportsHitConditionalBreakpoints,omitempty"`
	SupportsLogPoints                 bool `json:"supportsLogPoints,omitempty"`
	SupportsEvaluateForHovers         bool `json:"supportsEvaluateForHovers,omitempty"`
	SupportsSetVariable               bool `json:"supportsSetVariable,omitempty"`
	SupportsTerminateRequest          bool `json:"supportsTerminateRequest,omitempty"`
}

// LaunchRequestArguments defines the `type: "autoit"` `launch` request payload.
type LaunchRequestArguments struct {
	Program            string   `json:"program"`
	Args               []string `json:"args,omitempty"`
	Cwd                string   `json:"cwd,omitempty"`
	AIPath             string   `json:"aiPath,omitempty"`
	UseX64             any      `json:"useX64,omitempty"` // "auto" | bool
	IncludePaths       []string `json:"includePaths,omitempty"`
	StopOnEntry        bool     `json:"stopOnEntry,omitempty"`
	JustMyCode         *bool    `json:"justMyCode,omitempty"`         // default true
	RunAsAdmin         bool     `json:"runAsAdmin,omitempty"`         // launch directly elevated via ShellExecuteW("runas")
	ExpectElevation    bool     `json:"expectElevation,omitempty"`    // wait for UAC elevated child if Process A exits before hello
	FollowElevation    *bool    `json:"followElevation,omitempty"`    // default true
	ElevationTimeoutMs int      `json:"elevationTimeoutMs,omitempty"` // default 60000
	OutputCodePage     string   `json:"outputCodePage,omitempty"`
	NoDebug            bool     `json:"noDebug,omitempty"`
	EntryFunction      string   `json:"entryFunction,omitempty"` // debug a single Func instead of top-level flow
	EntryArgs          string   `json:"entryArgs,omitempty"`     // optional AutoIt argument list passed to entryFunction
}

type useX64Mode int

const (
	useX64Auto useX64Mode = iota
	useX64ForceTrue
	useX64ForceFalse
)

func (a *LaunchRequestArguments) justMyCodeEnabled() bool {
	if a == nil || a.JustMyCode == nil {
		return true
	}
	return *a.JustMyCode
}

func (a *LaunchRequestArguments) followElevationEnabled() bool {
	if a == nil || a.FollowElevation == nil {
		return true
	}
	return *a.FollowElevation
}

func (a *LaunchRequestArguments) elevationTimeout() time.Duration {
	if a == nil || a.ElevationTimeoutMs <= 0 {
		return 60 * time.Second
	}
	return time.Duration(a.ElevationTimeoutMs) * time.Millisecond
}

func (a *LaunchRequestArguments) parseUseX64Mode() useX64Mode {
	if a == nil || a.UseX64 == nil {
		return useX64Auto
	}
	switch v := a.UseX64.(type) {
	case bool:
		if v {
			return useX64ForceTrue
		}
		return useX64ForceFalse
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "", "auto":
			return useX64Auto
		case "true", "1", "yes", "y":
			return useX64ForceTrue
		case "false", "0", "no", "n":
			return useX64ForceFalse
		default:
			return useX64Auto
		}
	default:
		return useX64Auto
	}
}

// Source describes a source file in DAP messages.
type Source struct {
	Name            string `json:"name,omitempty"`
	Path            string `json:"path,omitempty"`
	SourceReference int    `json:"sourceReference,omitempty"`
}

// SourceBreakpoint describes a requested breakpoint in a source file.
type SourceBreakpoint struct {
	Line         int    `json:"line"`
	Column       int    `json:"column,omitempty"`
	Condition    string `json:"condition,omitempty"`
	HitCondition string `json:"hitCondition,omitempty"`
	LogMessage   string `json:"logMessage,omitempty"`
}

// SetBreakpointsArguments holds arguments for `setBreakpoints`.
type SetBreakpointsArguments struct {
	Source         Source             `json:"source"`
	Breakpoints    []SourceBreakpoint `json:"breakpoints,omitempty"`
	Lines          []int              `json:"lines,omitempty"`
	SourceModified bool               `json:"sourceModified,omitempty"`
}

// Breakpoint represents a verified or unverified breakpoint returned by the adapter.
type Breakpoint struct {
	ID       int     `json:"id,omitempty"`
	Verified bool    `json:"verified"`
	Message  string  `json:"message,omitempty"`
	Source   *Source `json:"source,omitempty"`
	Line     int     `json:"line,omitempty"`
}

// SetBreakpointsResponseBody is returned by `setBreakpoints`.
type SetBreakpointsResponseBody struct {
	Breakpoints []Breakpoint `json:"breakpoints"`
}

// SetExceptionBreakpointsArguments holds arguments for `setExceptionBreakpoints`.
type SetExceptionBreakpointsArguments struct {
	Filters []string `json:"filters,omitempty"`
}

// Thread describes a debuggee thread.
type Thread struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// ThreadsResponseBody is returned by `threads`.
type ThreadsResponseBody struct {
	Threads []Thread `json:"threads"`
}

// StackTraceArguments holds arguments for `stackTrace`.
type StackTraceArguments struct {
	ThreadID   int `json:"threadId"`
	StartFrame int `json:"startFrame,omitempty"`
	Levels     int `json:"levels,omitempty"`
}

// StackFrame describes a single call stack frame.
type StackFrame struct {
	ID     int     `json:"id"`
	Name   string  `json:"name"`
	Source *Source `json:"source,omitempty"`
	Line   int     `json:"line"`
	Column int     `json:"column"`
}

// StackTraceResponseBody is returned by `stackTrace`.
type StackTraceResponseBody struct {
	StackFrames []StackFrame `json:"stackFrames"`
	TotalFrames int          `json:"totalFrames"`
}

// ScopesArguments holds arguments for `scopes`.
type ScopesArguments struct {
	FrameID int `json:"frameId"`
}

// Scope describes a variable scope (e.g. Locals, Globals).
type Scope struct {
	Name               string `json:"name"`
	PresentationHint   string `json:"presentationHint,omitempty"`
	VariablesReference int    `json:"variablesReference"`
	Expensive          bool   `json:"expensive"`
}

// ScopesResponseBody is returned by `scopes`.
type ScopesResponseBody struct {
	Scopes []Scope `json:"scopes"`
}

// VariablesArguments holds arguments for `variables`.
type VariablesArguments struct {
	VariablesReference int    `json:"variablesReference"`
	Filter             string `json:"filter,omitempty"`
	Start              int    `json:"start,omitempty"`
	Count              int    `json:"count,omitempty"`
}

// Variable describes a variable or child element in DAP.
type Variable struct {
	Name               string `json:"name"`
	Value              string `json:"value"`
	Type               string `json:"type,omitempty"`
	EvaluateName       string `json:"evaluateName,omitempty"`
	VariablesReference int    `json:"variablesReference"`
}

// VariablesResponseBody is returned by `variables`.
type VariablesResponseBody struct {
	Variables []Variable `json:"variables"`
}

// SetVariableArguments holds arguments for `setVariable`.
type SetVariableArguments struct {
	VariablesReference int    `json:"variablesReference"`
	Name               string `json:"name"`
	Value              string `json:"value"`
}

// SetVariableResponseBody is returned by `setVariable`.
type SetVariableResponseBody struct {
	Value              string `json:"value"`
	Type               string `json:"type,omitempty"`
	VariablesReference int    `json:"variablesReference,omitempty"`
}

// EvaluateArguments holds arguments for `evaluate`.
type EvaluateArguments struct {
	Expression string `json:"expression"`
	FrameID    int    `json:"frameId,omitempty"`
	Context    string `json:"context,omitempty"` // "watch", "repl", "hover", "clipboard", "variables"
}

// EvaluateResponseBody is returned by `evaluate`.
type EvaluateResponseBody struct {
	Result             string `json:"result"`
	Type               string `json:"type,omitempty"`
	VariablesReference int    `json:"variablesReference"`
}

// ContinueArguments holds arguments for `continue`.
type ContinueArguments struct {
	ThreadID     int  `json:"threadId"`
	SingleThread bool `json:"singleThread,omitempty"`
}

// ContinueResponseBody is returned by `continue`.
type ContinueResponseBody struct {
	AllThreadsContinued bool `json:"allThreadsContinued"`
}

// NextArguments holds arguments for `next`.
type NextArguments struct {
	ThreadID     int  `json:"threadId"`
	SingleThread bool `json:"singleThread,omitempty"`
}

// StepInArguments holds arguments for `stepIn`.
type StepInArguments struct {
	ThreadID     int  `json:"threadId"`
	SingleThread bool `json:"singleThread,omitempty"`
}

// StepOutArguments holds arguments for `stepOut`.
type StepOutArguments struct {
	ThreadID     int  `json:"threadId"`
	SingleThread bool `json:"singleThread,omitempty"`
}

// PauseArguments holds arguments for `pause`.
type PauseArguments struct {
	ThreadID int `json:"threadId"`
}

// TerminateArguments holds arguments for `terminate`.
type TerminateArguments struct {
	Restart bool `json:"restart,omitempty"`
}

// DisconnectArguments holds arguments for `disconnect`.
type DisconnectArguments struct {
	Restart           bool  `json:"restart,omitempty"`
	TerminateDebuggee *bool `json:"terminateDebuggee,omitempty"`
}

// StoppedEventBody is emitted with the `stopped` event.
type StoppedEventBody struct {
	Reason            string `json:"reason"`
	Description       string `json:"description,omitempty"`
	ThreadID          int    `json:"threadId,omitempty"`
	PreserveFocusHint bool   `json:"preserveFocusHint,omitempty"`
	Text              string `json:"text,omitempty"`
	AllThreadsStopped bool   `json:"allThreadsStopped,omitempty"`
}

// ContinuedEventBody is emitted with the `continued` event.
type ContinuedEventBody struct {
	ThreadID            int  `json:"threadId"`
	AllThreadsContinued bool `json:"allThreadsContinued,omitempty"`
}

// OutputEventBody is emitted with the `output` event.
type OutputEventBody struct {
	Category string  `json:"category,omitempty"` // "console", "stdout", "stderr", "important"
	Output   string  `json:"output"`
	Source   *Source `json:"source,omitempty"`
	Line     int     `json:"line,omitempty"`
}

// ExitedEventBody is emitted with the `exited` event.
type ExitedEventBody struct {
	ExitCode int `json:"exitCode"`
}

// TerminatedEventBody is emitted with the `terminated` event.
type TerminatedEventBody struct {
	Restart any `json:"restart,omitempty"`
}

// ThreadEventBody is emitted with the `thread` event.
type ThreadEventBody struct {
	Reason   string `json:"reason"` // "started" | "exited"
	ThreadID int    `json:"threadId"`
}

// BreakpointEventBody is emitted with the `breakpoint` event.
type BreakpointEventBody struct {
	Reason     string     `json:"reason"` // "changed" | "new" | "removed"
	Breakpoint Breakpoint `json:"breakpoint"`
}

// Handler processes incoming DAP requests on a Conn.
type Handler interface {
	HandleRequest(ctx context.Context, req *Request)
}

// HandlerFunc adapts a function to the Handler interface.
type HandlerFunc func(ctx context.Context, req *Request)

// HandleRequest invokes f(ctx, req).
func (f HandlerFunc) HandleRequest(ctx context.Context, req *Request) {
	f(ctx, req)
}

// Conn manages a Content-Length framed DAP 1.x stream over an io.Reader and io.Writer.
// SendResponse, SendErrorResponse, and SendEvent are safe for concurrent use and emit
// monotonically increasing sequence numbers in exact wire order.
type Conn struct {
	r       *bufio.Reader
	w       *bufio.Writer
	handler Handler

	writeMu sync.Mutex
	nextSeq int

	mu        sync.Mutex
	stopped   bool
	serveStop context.CancelFunc
}

// NewConn creates a new DAP transport connection backed by r and w.
func NewConn(r io.Reader, w io.Writer, handler Handler) *Conn {
	return &Conn{
		r:       bufio.NewReaderSize(r, 64*1024),
		w:       bufio.NewWriterSize(w, 64*1024),
		handler: handler,
	}
}

// SendResponse sends a successful DAP response for req.
func (c *Conn) SendResponse(req *Request, body any) error {
	resp := Response{
		Type:       "response",
		RequestSeq: req.Seq,
		Success:    true,
		Command:    req.Command,
		Body:       body,
	}
	return c.writeResponse(&resp)
}

// SendErrorResponse sends a failed DAP response for req.
func (c *Conn) SendErrorResponse(req *Request, msg string) error {
	resp := Response{
		Type:       "response",
		RequestSeq: req.Seq,
		Success:    false,
		Command:    req.Command,
		Message:    msg,
	}
	return c.writeResponse(&resp)
}

// SendEvent sends a DAP event with the next monotonically increasing sequence number.
func (c *Conn) SendEvent(event string, body any) error {
	ev := Event{
		Type:  "event",
		Event: event,
		Body:  body,
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	c.nextSeq++
	ev.Seq = c.nextSeq
	payload, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("marshal dap event %q: %w", event, err)
	}
	return protocol.WriteFrame(c.w, payload)
}

func (c *Conn) writeResponse(resp *Response) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	c.nextSeq++
	resp.Seq = c.nextSeq
	payload, err := json.Marshal(resp)
	if err != nil {
		return fmt.Errorf("marshal dap response %q: %w", resp.Command, err)
	}
	return protocol.WriteFrame(c.w, payload)
}

// Stop signals the Serve read loop to exit after the current request finishes.
func (c *Conn) Stop() {
	c.mu.Lock()
	c.stopped = true
	stop := c.serveStop
	c.mu.Unlock()
	if stop != nil {
		stop()
	}
}

func (c *Conn) isStopped() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stopped
}

// Serve runs the DAP Content-Length read/dispatch loop until EOF, ctx cancellation, or Stop().
func (c *Conn) Serve(ctx context.Context) error {
	serveCtx, serveCancel := context.WithCancel(ctx)
	defer serveCancel()

	c.mu.Lock()
	c.serveStop = serveCancel
	alreadyStopped := c.stopped
	c.mu.Unlock()
	if alreadyStopped {
		return nil
	}

	for {
		if serveCtx.Err() != nil || c.isStopped() {
			return nil
		}

		payload, err := protocol.ReadFrame(c.r)
		if err != nil {
			if errors.Is(err, io.EOF) || serveCtx.Err() != nil || c.isStopped() {
				return nil
			}
			return err
		}

		var req Request
		if err := json.Unmarshal(payload, &req); err != nil {
			_ = c.SendErrorResponse(&Request{Seq: 0, Command: "unknown"}, fmt.Sprintf("invalid DAP message: %v", err))
			continue
		}

		if req.Type != "" && req.Type != "request" {
			continue
		}
		if req.Command == "" {
			_ = c.SendErrorResponse(&req, "missing DAP command")
			continue
		}

		if c.handler == nil {
			_ = c.SendErrorResponse(&req, fmt.Sprintf("no handler registered for %s", req.Command))
			continue
		}

		c.handler.HandleRequest(serveCtx, &req)

		if c.isStopped() {
			return nil
		}
	}
}
