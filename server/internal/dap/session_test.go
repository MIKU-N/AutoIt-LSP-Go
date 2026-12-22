package dap

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/protocol"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/workspace"
)

type rawDAPFrame struct {
	Seq        int             `json:"seq"`
	Type       string          `json:"type"`
	RequestSeq int             `json:"request_seq"`
	Success    bool            `json:"success"`
	Command    string          `json:"command"`
	Message    string          `json:"message"`
	Event      string          `json:"event"`
	Body       json.RawMessage `json:"body"`
}

type dapTestHarness struct {
	t       *testing.T
	session *Session
	conn    *Conn

	c2sW    *io.PipeWriter
	s2cR    *io.PipeReader
	serveCh chan error

	mu     sync.Mutex
	nextID int
	frames chan rawDAPFrame
	readCh chan error
	events []rawDAPFrame
	closed bool
}

func newDAPTestHarness(t *testing.T, opts SessionOptions) *dapTestHarness {
	t.Helper()
	if opts.TerminateGrace == 0 {
		opts.TerminateGrace = 300 * time.Millisecond
	}
	if opts.RPCTimeout == 0 {
		opts.RPCTimeout = 2 * time.Second
	}
	if opts.HelloTimeout == 0 {
		opts.HelloTimeout = 2 * time.Second
	}

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()

	sess := NewSession(opts)
	conn := NewConn(c2sR, s2cW, sess)
	sess.AttachConn(conn)

	h := &dapTestHarness{
		t:       t,
		session: sess,
		conn:    conn,
		c2sW:    c2sW,
		s2cR:    s2cR,
		serveCh: make(chan error, 1),
		frames:  make(chan rawDAPFrame, 128),
		readCh:  make(chan error, 1),
	}

	go func() {
		err := conn.Serve(context.Background())
		_ = s2cW.Close()
		h.serveCh <- err
	}()

	go func() {
		br := bufio.NewReader(s2cR)
		lastSeq := 0
		for {
			payload, err := protocol.ReadFrame(br)
			if err != nil {
				h.readCh <- err
				close(h.frames)
				return
			}
			var f rawDAPFrame
			if uerr := json.Unmarshal(payload, &f); uerr != nil {
				h.readCh <- uerr
				close(h.frames)
				return
			}
			if f.Seq <= lastSeq {
				h.readCh <- fmt.Errorf("non-monotonic DAP seq: got %d after %d", f.Seq, lastSeq)
				close(h.frames)
				return
			}
			lastSeq = f.Seq
			h.frames <- f
		}
	}()

	t.Cleanup(func() {
		h.close()
	})
	return h
}

func (h *dapTestHarness) close() {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed = true
	h.mu.Unlock()

	_ = h.c2sW.Close()
	h.session.Close()
	select {
	case <-h.serveCh:
	case <-time.After(3 * time.Second):
	}
	_ = h.s2cR.Close()
}

func (h *dapTestHarness) sendRequest(command string, args any) int {
	h.t.Helper()
	h.mu.Lock()
	h.nextID++
	seq := h.nextID
	h.mu.Unlock()

	msg := map[string]any{
		"seq":     seq,
		"type":    "request",
		"command": command,
	}
	if args != nil {
		msg["arguments"] = args
	}
	payload, err := json.Marshal(msg)
	if err != nil {
		h.t.Fatalf("marshal DAP request %s: %v", command, err)
	}
	if err := protocol.WriteFrame(h.c2sW, payload); err != nil {
		h.t.Fatalf("write DAP request %s: %v", command, err)
	}
	return seq
}

func (h *dapTestHarness) call(command string, args any) rawDAPFrame {
	h.t.Helper()
	seq := h.sendRequest(command, args)
	return h.waitResponse(seq, 5*time.Second)
}

func (h *dapTestHarness) waitResponse(reqSeq int, timeout time.Duration) rawDAPFrame {
	h.t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case f, ok := <-h.frames:
			if !ok {
				h.t.Fatalf("DAP stream closed while waiting for response to seq=%d", reqSeq)
			}
			if f.Type == "event" {
				h.mu.Lock()
				h.events = append(h.events, f)
				h.mu.Unlock()
				continue
			}
			if f.Type == "response" && f.RequestSeq == reqSeq {
				return f
			}
			h.t.Fatalf("unexpected DAP frame while waiting for response seq=%d: %+v", reqSeq, f)
		case <-deadline:
			h.t.Fatalf("timed out waiting for DAP response to seq=%d", reqSeq)
		}
	}
}

func (h *dapTestHarness) popBufferedEvent(name string) (rawDAPFrame, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, ev := range h.events {
		if ev.Event == name {
			h.events = append(h.events[:i], h.events[i+1:]...)
			return ev, true
		}
	}
	return rawDAPFrame{}, false
}

func (h *dapTestHarness) popBufferedOutput(substr string) (OutputEventBody, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, ev := range h.events {
		if ev.Event != "output" {
			continue
		}
		var body OutputEventBody
		if err := json.Unmarshal(ev.Body, &body); err == nil && strings.Contains(body.Output, substr) {
			h.events = append(h.events[:i], h.events[i+1:]...)
			return body, true
		}
	}
	return OutputEventBody{}, false
}

func (h *dapTestHarness) hasBufferedEvent(name string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, ev := range h.events {
		if ev.Event == name {
			return true
		}
	}
	return false
}

func (h *dapTestHarness) waitEvent(name string, timeout time.Duration) rawDAPFrame {
	h.t.Helper()
	if ev, ok := h.popBufferedEvent(name); ok {
		return ev
	}
	deadline := time.After(timeout)
	for {
		select {
		case f, ok := <-h.frames:
			if !ok {
				if ev, found := h.popBufferedEvent(name); found {
					return ev
				}
				h.t.Fatalf("DAP stream closed while waiting for event %q", name)
			}
			if f.Type == "event" && f.Event == name {
				return f
			}
			if f.Type == "event" {
				h.mu.Lock()
				h.events = append(h.events, f)
				h.mu.Unlock()
			}
		case <-deadline:
			h.t.Fatalf("timed out waiting for DAP event %q", name)
		}
	}
}

func (h *dapTestHarness) waitOutputContaining(substr string, timeout time.Duration) OutputEventBody {
	h.t.Helper()
	if body, ok := h.popBufferedOutput(substr); ok {
		return body
	}
	deadline := time.After(timeout)
	for {
		select {
		case f, ok := <-h.frames:
			if !ok {
				if body, found := h.popBufferedOutput(substr); found {
					return body
				}
				h.t.Fatalf("DAP stream closed while waiting for output containing %q", substr)
			}
			if f.Type == "event" {
				if f.Event == "output" {
					var body OutputEventBody
					if err := json.Unmarshal(f.Body, &body); err == nil && strings.Contains(body.Output, substr) {
						return body
					}
				}
				h.mu.Lock()
				h.events = append(h.events, f)
				h.mu.Unlock()
			}
		case <-deadline:
			h.t.Fatalf("timed out waiting for DAP output containing %q", substr)
		}
	}
}

func (h *dapTestHarness) assertNoEvent(name string, wait time.Duration) {
	h.t.Helper()
	if h.hasBufferedEvent(name) {
		h.t.Fatalf("unexpected buffered event %q", name)
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		select {
		case f, ok := <-h.frames:
			if !ok {
				return
			}
			if f.Type == "event" {
				if f.Event == name {
					h.t.Fatalf("unexpected DAP event %q received", name)
				}
				h.mu.Lock()
				h.events = append(h.events, f)
				h.mu.Unlock()
			}
		case <-timer.C:
			return
		}
	}
}

// --- Mock Process & Mock Runtime Client ---

type mockProcExit struct {
	code int
	err  error
}

type mockProcess struct {
	pid    int
	exitCh chan mockProcExit

	mu       sync.Mutex
	killed   []int
	killErr  error
	exited   bool
	exitOnce sync.Once
}

func newMockProcess(pid int) *mockProcess {
	return &mockProcess{
		pid:    pid,
		exitCh: make(chan mockProcExit, 1),
	}
}

func (p *mockProcess) PID() int { return p.pid }

func (p *mockProcess) finish(code int, err error) {
	p.exitOnce.Do(func() {
		p.exitCh <- mockProcExit{code: code, err: err}
	})
}

func (p *mockProcess) Wait() (int, error) {
	res := <-p.exitCh
	p.mu.Lock()
	p.exited = true
	p.mu.Unlock()
	return res.code, res.err
}

func (p *mockProcess) KillTree(pid int) error {
	p.mu.Lock()
	p.killed = append(p.killed, pid)
	err := p.killErr
	p.mu.Unlock()
	if err == nil {
		p.finish(1, nil)
	}
	return err
}

type mockRuntimeClient struct {
	t    *testing.T
	conn IPCConn
	br   *bufio.Reader
	cmds chan map[string]any
	eof  chan struct{}
}

func dialMockRuntime(t *testing.T, addr string) *mockRuntimeClient {
	t.Helper()
	var conn IPCConn
	var err error
	for range 40 {
		conn, err = DialIPC(addr)
		if err == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("DialIPC(%s) failed: %v", addr, err)
	}

	c := &mockRuntimeClient{
		t:    t,
		conn: conn,
		br:   bufio.NewReader(conn),
		cmds: make(chan map[string]any, 32),
		eof:  make(chan struct{}),
	}
	go func() {
		defer close(c.eof)
		for {
			line, rerr := readIPCLine(c.br)
			if rerr != nil {
				return
			}
			if len(line) == 0 {
				continue
			}
			var m map[string]any
			if uerr := json.Unmarshal(line, &m); uerr == nil {
				c.cmds <- m
			}
		}
	}()
	return c
}

func (c *mockRuntimeClient) send(v any) {
	c.t.Helper()
	if err := writeIPCJSON(c.conn, v); err != nil {
		c.t.Fatalf("mockRuntime send failed: %v", err)
	}
}

func (c *mockRuntimeClient) readCmd(timeout time.Duration) map[string]any {
	c.t.Helper()
	select {
	case m := <-c.cmds:
		return m
	case <-time.After(timeout):
		c.t.Fatalf("timed out waiting for IPC command from DAP server")
		return nil
	}
}

func (c *mockRuntimeClient) waitClosed(timeout time.Duration) bool {
	select {
	case <-c.eof:
		return true
	case <-time.After(timeout):
		return false
	}
}

func (c *mockRuntimeClient) close() {
	_ = c.conn.Close()
}

// --- Helper to write temp AutoIt script ---

func writeTempScript(t *testing.T, name, content string) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("write script %s: %v", p, err)
	}
	return p
}

// --- Tests ---

func TestSessionFullDAPLifecycle(t *testing.T) {
	scriptPath := writeTempScript(t, "main.au3", strings.Join([]string{
		"; Header comment",
		"Global $g_flag = True",
		"Foo(10)",
		"",
		"Func Foo($x)",
		"    Local $arr[2] = [100, 200]",
		"    Local $y = $x + 1",
		"    ConsoleWrite($y & @CRLF)",
		"    Return $y",
		"EndFunc",
	}, "\n"))

	var (
		mu         sync.Mutex
		pipeAddr   string
		token      string
		shadowDir  string
		proc       = newMockProcess(1111)
		launchedCh = make(chan struct{})
	)

	h := newDAPTestHarness(t, SessionOptions{
		Version: "test",
		Instrument: func(opts InstrumentOptions) (*InstrumentPlan, error) {
			plan, err := Instrument(opts)
			if err != nil {
				return nil, err
			}
			mu.Lock()
			pipeAddr = opts.PipeName
			token = opts.SessionToken
			shadowDir = opts.ShadowDir
			mu.Unlock()
			return plan, nil
		},
		LaunchProcess: func(ctx context.Context, cfg processConfig) (runningProcess, error) {
			close(launchedCh)
			return proc, nil
		},
	})

	// 1. initialize -> capabilities + initialized event
	initResp := h.call("initialize", InitializeRequestArguments{
		ClientID:      "vscode",
		AdapterID:     "autoit",
		LinesStartAt1: new(true),
	})
	if !initResp.Success {
		t.Fatalf("initialize failed: %s", initResp.Message)
	}
	var caps Capabilities
	if err := json.Unmarshal(initResp.Body, &caps); err != nil {
		t.Fatalf("unmarshal capabilities: %v", err)
	}
	if !caps.SupportsConditionalBreakpoints || !caps.SupportsSetVariable || !caps.SupportsTerminateRequest || !caps.SupportsLogPoints {
		t.Fatalf("missing required capabilities: %+v", caps)
	}
	h.waitEvent("initialized", 2*time.Second)

	// 2. launch -> returns immediately (does not block for script exit)
	launchResp := h.call("launch", LaunchRequestArguments{
		Program:     scriptPath,
		StopOnEntry: false,
	})
	if !launchResp.Success {
		t.Fatalf("launch failed: %s", launchResp.Message)
	}
	<-launchedCh

	mu.Lock()
	addr, tok, sDir := pipeAddr, token, shadowDir
	mu.Unlock()
	if addr == "" || tok == "" || sDir == "" {
		t.Fatalf("expected non-empty pipeAddr/token/shadowDir")
	}

	// 3. setBreakpoints: line 1 is a comment -> should snap forward to line 2; line 7 is executable.
	bpResp := h.call("setBreakpoints", SetBreakpointsArguments{
		Source: Source{Path: scriptPath},
		Breakpoints: []SourceBreakpoint{
			{Line: 1},
			{Line: 7, Condition: "$x > 5", HitCondition: ">=2", LogMessage: "hit y"},
		},
	})
	if !bpResp.Success {
		t.Fatalf("setBreakpoints failed: %s", bpResp.Message)
	}
	var bpBody SetBreakpointsResponseBody
	if err := json.Unmarshal(bpResp.Body, &bpBody); err != nil {
		t.Fatalf("unmarshal setBreakpoints: %v", err)
	}
	if len(bpBody.Breakpoints) != 2 {
		t.Fatalf("expected 2 breakpoints, got %d", len(bpBody.Breakpoints))
	}
	if !bpBody.Breakpoints[0].Verified || bpBody.Breakpoints[0].Line < 2 {
		t.Fatalf("expected comment line 1 to snap forward and verify, got %+v", bpBody.Breakpoints[0])
	}
	if !bpBody.Breakpoints[1].Verified || bpBody.Breakpoints[1].Line != 7 {
		t.Fatalf("expected line 7 verified, got %+v", bpBody.Breakpoints[1])
	}

	// 4. configurationDone + connect mock runtime
	cfgResp := h.call("configurationDone", nil)
	if !cfgResp.Success {
		t.Fatalf("configurationDone failed: %s", cfgResp.Message)
	}

	rt := dialMockRuntime(t, addr)
	defer rt.close()
	rt.send(map[string]any{"type": "hello", "token": tok, "pid": 1111, "elevated": false})

	cfgCmd := rt.readCmd(2 * time.Second)
	if cfgCmd["cmd"] != "config" {
		t.Fatalf("expected config cmd, got %+v", cfgCmd)
	}
	bpsByFile, ok := cfgCmd["breakpoints"].(map[string]any)
	if !ok || len(bpsByFile["1"].([]any)) != 2 {
		t.Fatalf("expected 2 breakpoints for fileId 1 in config, got %+v", cfgCmd)
	}
	secondBP := bpsByFile["1"].([]any)[1].(map[string]any)
	if secondBP["cond"] != "$x > 5" || int(secondBP["hit"].(float64)) != 2 || secondBP["log"] != "hit y" {
		t.Fatalf("unexpected breakpoint metadata in config: %+v", secondBP)
	}

	// 5. Runtime emits stdout output and hits breakpoint on line 7 inside Foo
	rt.send(map[string]any{"type": "output", "category": "stdout", "text": "hello from script\n"})
	outBody := h.waitOutputContaining("hello from script", 2*time.Second)
	if outBody.Category != "stdout" {
		t.Fatalf("expected stdout category, got %q", outBody.Category)
	}

	rt.send(map[string]any{
		"type":     "stopped",
		"reason":   "breakpoint",
		"fileId":   1,
		"line":     7,
		"error":    0,
		"extended": 0,
		"stack": []map[string]any{
			{"id": 0, "name": "Foo", "fileId": 1, "line": 7},
			{"id": 1, "name": "<main>", "fileId": 1, "line": 3},
		},
	})
	stopEv := h.waitEvent("stopped", 2*time.Second)
	var stopBody StoppedEventBody
	_ = json.Unmarshal(stopEv.Body, &stopBody)
	if stopBody.Reason != "breakpoint" || stopBody.ThreadID != 1 {
		t.Fatalf("unexpected stopped event: %+v", stopBody)
	}

	// 6. threads
	thrResp := h.call("threads", nil)
	var thrBody ThreadsResponseBody
	_ = json.Unmarshal(thrResp.Body, &thrBody)
	if len(thrBody.Threads) != 1 || thrBody.Threads[0].ID != 1 {
		t.Fatalf("unexpected threads: %+v", thrBody)
	}

	// 7. stackTrace
	stResp := h.call("stackTrace", StackTraceArguments{ThreadID: 1})
	var stBody StackTraceResponseBody
	_ = json.Unmarshal(stResp.Body, &stBody)
	if stBody.TotalFrames != 2 || len(stBody.StackFrames) != 2 {
		t.Fatalf("expected 2 stack frames, got %+v", stBody)
	}
	if stBody.StackFrames[0].Name != "Foo" || stBody.StackFrames[0].Line != 7 || stBody.StackFrames[0].Source.Path != scriptPath {
		t.Fatalf("unexpected top frame: %+v", stBody.StackFrames[0])
	}

	// 8. scopes
	scResp := h.call("scopes", ScopesArguments{FrameID: 0})
	var scBody ScopesResponseBody
	_ = json.Unmarshal(scResp.Body, &scBody)
	if len(scBody.Scopes) != 2 || scBody.Scopes[0].Name != "Locals" || scBody.Scopes[1].Name != "Globals" {
		t.Fatalf("unexpected scopes: %+v", scBody)
	}
	localsRef := scBody.Scopes[0].VariablesReference
	globalsRef := scBody.Scopes[1].VariablesReference

	// 9. variables (Locals -> includes expandable array)
	varReqSeq := h.sendRequest("variables", VariablesArguments{VariablesReference: localsRef})
	varsCmd := rt.readCmd(2 * time.Second)
	if varsCmd["cmd"] != "vars" || varsCmd["scope"] != "locals" {
		t.Fatalf("expected vars/locals cmd, got %+v", varsCmd)
	}
	rt.send(map[string]any{
		"type":  "vars",
		"reqId": int(varsCmd["reqId"].(float64)),
		"items": []map[string]any{
			{"name": "$x", "type": "Int32", "value": "10", "expandable": false, "path": "$x"},
			{"name": "$arr", "type": "Array[2]", "value": "Array[2]", "expandable": true, "path": "$arr"},
		},
	})
	varsResp := h.waitResponse(varReqSeq, 2*time.Second)
	var varsBody VariablesResponseBody
	_ = json.Unmarshal(varsResp.Body, &varsBody)
	if len(varsBody.Variables) != 2 || varsBody.Variables[0].Value != "10" || varsBody.Variables[1].VariablesReference == 0 {
		t.Fatalf("unexpected locals variables: %+v", varsBody)
	}
	arrRef := varsBody.Variables[1].VariablesReference

	// 10. variables (expand $arr)
	expSeq := h.sendRequest("variables", VariablesArguments{VariablesReference: arrRef})
	expCmd := rt.readCmd(2 * time.Second)
	if expCmd["cmd"] != "vars" || expCmd["scope"] != "expand" || expCmd["path"] != "$arr" {
		t.Fatalf("expected vars/expand/$arr cmd, got %+v", expCmd)
	}
	rt.send(map[string]any{
		"type":  "vars",
		"reqId": int(expCmd["reqId"].(float64)),
		"items": []map[string]any{
			{"name": "[0]", "type": "Int32", "value": "100", "expandable": false, "path": "$arr[0]"},
			{"name": "[1]", "type": "Int32", "value": "200", "expandable": false, "path": "$arr[1]"},
		},
	})
	expResp := h.waitResponse(expSeq, 2*time.Second)
	var expBody VariablesResponseBody
	_ = json.Unmarshal(expResp.Body, &expBody)
	if len(expBody.Variables) != 2 || expBody.Variables[0].Value != "100" || expBody.Variables[1].Value != "200" {
		t.Fatalf("unexpected expanded array: %+v", expBody)
	}

	// 11. variables (Globals)
	globSeq := h.sendRequest("variables", VariablesArguments{VariablesReference: globalsRef})
	globCmd := rt.readCmd(2 * time.Second)
	if globCmd["cmd"] != "vars" || globCmd["scope"] != "globals" {
		t.Fatalf("expected vars/globals cmd, got %+v", globCmd)
	}
	rt.send(map[string]any{
		"type":  "vars",
		"reqId": int(globCmd["reqId"].(float64)),
		"items": []map[string]any{
			{"name": "$g_flag", "type": "Bool", "value": "True", "expandable": false, "path": "$g_flag"},
		},
	})
	globResp := h.waitResponse(globSeq, 2*time.Second)
	var globBody VariablesResponseBody
	_ = json.Unmarshal(globResp.Body, &globBody)
	if len(globBody.Variables) != 1 || globBody.Variables[0].Name != "$g_flag" {
		t.Fatalf("unexpected globals: %+v", globBody)
	}

	// 12. evaluate
	evalSeq := h.sendRequest("evaluate", EvaluateArguments{Expression: "$x + 1", FrameID: 0, Context: "watch"})
	evalCmd := rt.readCmd(2 * time.Second)
	if evalCmd["cmd"] != "eval" || evalCmd["expr"] != "$x + 1" {
		t.Fatalf("expected eval cmd, got %+v", evalCmd)
	}
	rt.send(map[string]any{
		"type":       "eval",
		"reqId":      int(evalCmd["reqId"].(float64)),
		"ok":         true,
		"valueType":  "Int32",
		"value":      "11",
		"expandable": false,
		"path":       "",
		"error":      "",
	})
	evalResp := h.waitResponse(evalSeq, 2*time.Second)
	var evalBody EvaluateResponseBody
	_ = json.Unmarshal(evalResp.Body, &evalBody)
	if !evalResp.Success || evalBody.Result != "11" || evalBody.Type != "Int32" {
		t.Fatalf("unexpected evaluate response: %+v body=%+v", evalResp, evalBody)
	}

	// 13. setVariable
	svSeq := h.sendRequest("setVariable", SetVariableArguments{
		VariablesReference: localsRef,
		Name:               "$x",
		Value:              "42",
	})
	svCmd := rt.readCmd(2 * time.Second)
	if svCmd["cmd"] != "setvar" || svCmd["name"] != "$x" || svCmd["value"] != "42" || svCmd["scope"] != "locals" {
		t.Fatalf("expected setvar cmd, got %+v", svCmd)
	}
	rt.send(map[string]any{
		"type":      "setvar",
		"reqId":     int(svCmd["reqId"].(float64)),
		"ok":        true,
		"valueType": "Int32",
		"value":     "42",
		"error":     "",
	})
	svResp := h.waitResponse(svSeq, 2*time.Second)
	var svBody SetVariableResponseBody
	_ = json.Unmarshal(svResp.Body, &svBody)
	if !svResp.Success || svBody.Value != "42" || svBody.Type != "Int32" {
		t.Fatalf("unexpected setVariable response: %+v body=%+v", svResp, svBody)
	}

	// 14. live setBreakpoints update forwarded to active runtime
	liveBPResp := h.call("setBreakpoints", SetBreakpointsArguments{
		Source:      Source{Path: scriptPath},
		Breakpoints: []SourceBreakpoint{{Line: 8}},
	})
	if !liveBPResp.Success {
		t.Fatalf("live setBreakpoints failed: %s", liveBPResp.Message)
	}
	liveCmd := rt.readCmd(2 * time.Second)
	if liveCmd["cmd"] != "setBreakpoints" || int(liveCmd["fileId"].(float64)) != 1 {
		t.Fatalf("expected live setBreakpoints cmd, got %+v", liveCmd)
	}

	// 15. next / stepIn / stepOut / pause / continue
	for _, stepCmd := range []string{"next", "stepIn", "stepOut", "pause"} {
		r := h.call(stepCmd, map[string]any{"threadId": 1})
		if !r.Success {
			t.Fatalf("%s failed: %s", stepCmd, r.Message)
		}
		got := rt.readCmd(2 * time.Second)
		if got["cmd"] != stepCmd {
			t.Fatalf("expected %s IPC cmd, got %+v", stepCmd, got)
		}
	}

	contResp := h.call("continue", ContinueArguments{ThreadID: 1})
	var contBody ContinueResponseBody
	_ = json.Unmarshal(contResp.Body, &contBody)
	if !contResp.Success || !contBody.AllThreadsContinued {
		t.Fatalf("unexpected continue response: %+v", contResp)
	}
	if got := rt.readCmd(2 * time.Second); got["cmd"] != "continue" {
		t.Fatalf("expected continue IPC cmd, got %+v", got)
	}

	// 16. Runtime exits cleanly -> exited + terminated events + shadowDir removed
	rt.send(map[string]any{"type": "exited", "exitCode": 0})
	rt.close()
	proc.finish(0, nil)

	exitedEv := h.waitEvent("exited", 2*time.Second)
	var exitedBody ExitedEventBody
	_ = json.Unmarshal(exitedEv.Body, &exitedBody)
	if exitedBody.ExitCode != 0 {
		t.Fatalf("expected exitCode 0, got %d", exitedBody.ExitCode)
	}
	h.waitEvent("terminated", 2*time.Second)

	if _, err := os.Stat(sDir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected shadowDir %s to be cleaned up, stat err=%v", sDir, err)
	}

	discResp := h.call("disconnect", DisconnectArguments{})
	if !discResp.Success {
		t.Fatalf("disconnect failed: %s", discResp.Message)
	}
}

func TestSessionRequireAdminUACHandoff(t *testing.T) {
	scriptPath := writeTempScript(t, "admin.au3", strings.Join([]string{
		"#RequireAdmin",
		"Local $a = 1",
		"Local $b = $a + 2",
		"ConsoleWrite($b & @CRLF)",
	}, "\n"))

	var (
		mu        sync.Mutex
		pipeAddr  string
		token     string
		shadowDir string
		procA     = newMockProcess(2001)
	)

	h := newDAPTestHarness(t, SessionOptions{
		Version: "test",
		Instrument: func(opts InstrumentOptions) (*InstrumentPlan, error) {
			plan, err := Instrument(opts)
			if err != nil {
				return nil, err
			}
			if !plan.HasRequireAdmin {
				t.Errorf("expected InstrumentPlan.HasRequireAdmin == true for #RequireAdmin script")
			}
			mu.Lock()
			pipeAddr = opts.PipeName
			token = opts.SessionToken
			shadowDir = opts.ShadowDir
			mu.Unlock()
			return plan, nil
		},
		LaunchProcess: func(ctx context.Context, cfg processConfig) (runningProcess, error) {
			return procA, nil
		},
	})

	h.call("initialize", nil)
	h.waitEvent("initialized", 2*time.Second)

	launchResp := h.call("launch", LaunchRequestArguments{
		Program:            scriptPath,
		StopOnEntry:        true,
		ElevationTimeoutMs: 5000,
	})
	if !launchResp.Success {
		t.Fatalf("launch failed: %s", launchResp.Message)
	}

	bpResp := h.call("setBreakpoints", SetBreakpointsArguments{
		Source:      Source{Path: scriptPath},
		Breakpoints: []SourceBreakpoint{{Line: 3}},
	})
	if !bpResp.Success {
		t.Fatalf("setBreakpoints failed: %s", bpResp.Message)
	}
	h.call("configurationDone", nil)

	// Process A exits immediately BEFORE any `hello` (standard AutoIt3 #RequireAdmin UAC behavior).
	procA.finish(0, nil)

	// Session MUST stay alive and inform user it is waiting for UAC elevation.
	h.waitOutputContaining("Waiting for UAC elevation confirmation", 2*time.Second)
	h.assertNoEvent("terminated", 120*time.Millisecond)

	mu.Lock()
	addr, tok, sDir := pipeAddr, token, shadowDir
	mu.Unlock()

	// Elevated Process B connects later with the exact same session token.
	rtB := dialMockRuntime(t, addr)
	defer rtB.close()
	rtB.send(map[string]any{"type": "hello", "token": tok, "pid": 9001, "elevated": true})

	h.waitOutputContaining("Connected to elevated AutoIt3 process (PID 9001)", 2*time.Second)

	// Process B receives config with stored breakpoints and StopOnEntry preserved!
	cfgCmd := rtB.readCmd(2 * time.Second)
	if cfgCmd["cmd"] != "config" || cfgCmd["stopOnEntry"] != true {
		t.Fatalf("expected config with stopOnEntry=true for Process B, got %+v", cfgCmd)
	}
	bps := cfgCmd["breakpoints"].(map[string]any)["1"].([]any)
	if len(bps) != 1 || int(bps[0].(map[string]any)["line"].(float64)) != 3 {
		t.Fatalf("expected breakpoint on line 3 in Process B config, got %+v", cfgCmd)
	}

	// Process B hits breakpoint, steps, and responds cooperatively to `terminate`.
	rtB.send(map[string]any{
		"type":     "stopped",
		"reason":   "breakpoint",
		"fileId":   1,
		"line":     3,
		"error":    0,
		"extended": 0,
		"stack":    []map[string]any{{"id": 0, "name": "<main>", "fileId": 1, "line": 3}},
	})
	h.waitEvent("stopped", 2*time.Second)

	nextResp := h.call("next", NextArguments{ThreadID: 1})
	if !nextResp.Success {
		t.Fatalf("next failed: %s", nextResp.Message)
	}
	if got := rtB.readCmd(2 * time.Second); got["cmd"] != "next" {
		t.Fatalf("expected next cmd, got %+v", got)
	}

	// Cooperative terminate over IPC (works even across UAC boundary!).
	termSeq := h.sendRequest("terminate", TerminateArguments{})
	termCmd := rtB.readCmd(2 * time.Second)
	if termCmd["cmd"] != "terminate" {
		t.Fatalf("expected cooperative terminate IPC cmd, got %+v", termCmd)
	}
	rtB.send(map[string]any{"type": "exited", "exitCode": 0})
	rtB.close()

	termResp := h.waitResponse(termSeq, 2*time.Second)
	if !termResp.Success {
		t.Fatalf("terminate failed: %s", termResp.Message)
	}
	h.waitEvent("terminated", 2*time.Second)

	if _, err := os.Stat(sDir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected shadowDir cleaned up after terminate, err=%v", err)
	}
}

func TestSessionDynamicRunAsElevationHandoff(t *testing.T) {
	scriptPath := writeTempScript(t, "dyn_elev.au3", strings.Join([]string{
		"Local $step = 1",
		`If Not IsAdmin() Then ShellExecute(@AutoItExe, @ScriptFullPath, "", "runas")`,
		"Local $after = 2",
		"ConsoleWrite($after & @CRLF)",
	}, "\n"))

	var (
		mu       sync.Mutex
		pipeAddr string
		token    string
		procA    = newMockProcess(4001)
	)

	h := newDAPTestHarness(t, SessionOptions{
		Version: "test",
		Instrument: func(opts InstrumentOptions) (*InstrumentPlan, error) {
			plan, err := Instrument(opts)
			if err != nil {
				return nil, err
			}
			mu.Lock()
			pipeAddr = opts.PipeName
			token = opts.SessionToken
			mu.Unlock()
			return plan, nil
		},
		LaunchProcess: func(ctx context.Context, cfg processConfig) (runningProcess, error) {
			return procA, nil
		},
	})

	h.call("initialize", nil)
	h.waitEvent("initialized", 2*time.Second)

	launchResp := h.call("launch", LaunchRequestArguments{
		Program:            scriptPath,
		FollowElevation:    new(true),
		ElevationTimeoutMs: 5000,
	})
	if !launchResp.Success {
		t.Fatalf("launch failed: %s", launchResp.Message)
	}

	h.call("setBreakpoints", SetBreakpointsArguments{
		Source:      Source{Path: scriptPath},
		Breakpoints: []SourceBreakpoint{{Line: 3}},
	})
	h.call("configurationDone", nil)

	mu.Lock()
	addr, tok := pipeAddr, token
	mu.Unlock()

	// Process A connects, receives config, and runs.
	rtA := dialMockRuntime(t, addr)
	defer rtA.close()
	rtA.send(map[string]any{"type": "hello", "token": tok, "pid": 4001, "elevated": false})
	if cmd := rtA.readCmd(2 * time.Second); cmd["cmd"] != "config" {
		t.Fatalf("expected config for Process A, got %+v", cmd)
	}

	// Process A triggers ShellExecute("runas") -> sends `elevating`, then exits!
	rtA.send(map[string]any{"type": "elevating", "pid": 4001})
	h.waitOutputContaining("requested elevation", 2*time.Second)
	rtA.send(map[string]any{"type": "exited", "exitCode": 0})
	rtA.close()
	procA.finish(0, nil)

	// Session MUST stay alive waiting for elevated Process B.
	h.assertNoEvent("terminated", 120*time.Millisecond)

	// Elevated Process B connects with matching token and receives re-synced breakpoints!
	rtB := dialMockRuntime(t, addr)
	defer rtB.close()
	rtB.send(map[string]any{"type": "hello", "token": tok, "pid": 4002, "elevated": true})

	cfgB := rtB.readCmd(2 * time.Second)
	if cfgB["cmd"] != "config" {
		t.Fatalf("expected config re-sync for Process B, got %+v", cfgB)
	}
	bpsB := cfgB["breakpoints"].(map[string]any)["1"].([]any)
	if len(bpsB) != 1 || int(bpsB[0].(map[string]any)["line"].(float64)) != 3 {
		t.Fatalf("expected breakpoint line 3 re-synced to Process B, got %+v", cfgB)
	}

	// Process B hits breakpoint on line 3.
	rtB.send(map[string]any{
		"type":     "stopped",
		"reason":   "breakpoint",
		"fileId":   1,
		"line":     3,
		"error":    0,
		"extended": 0,
		"stack":    []map[string]any{{"id": 0, "name": "<main>", "fileId": 1, "line": 3}},
	})
	h.waitEvent("stopped", 2*time.Second)

	// Cooperative terminate succeeds cleanly.
	termSeq := h.sendRequest("terminate", TerminateArguments{})
	if cmd := rtB.readCmd(2 * time.Second); cmd["cmd"] != "terminate" {
		t.Fatalf("expected terminate cmd on Process B, got %+v", cmd)
	}
	rtB.send(map[string]any{"type": "exited", "exitCode": 0})
	rtB.close()

	termResp := h.waitResponse(termSeq, 2*time.Second)
	if !termResp.Success {
		t.Fatalf("terminate failed: %s", termResp.Message)
	}
	h.waitEvent("terminated", 2*time.Second)
}

func TestSessionOverlappingElevationHandoff(t *testing.T) {
	scriptPath := writeTempScript(t, "overlap.au3", "Local $x = 1\nLocal $y = 2\n")

	var (
		mu       sync.Mutex
		pipeAddr string
		token    string
		procA    = newMockProcess(5001)
	)

	h := newDAPTestHarness(t, SessionOptions{
		Version: "test",
		Instrument: func(opts InstrumentOptions) (*InstrumentPlan, error) {
			plan, err := Instrument(opts)
			if err != nil {
				return nil, err
			}
			mu.Lock()
			pipeAddr = opts.PipeName
			token = opts.SessionToken
			mu.Unlock()
			return plan, nil
		},
		LaunchProcess: func(ctx context.Context, cfg processConfig) (runningProcess, error) {
			return procA, nil
		},
	})

	h.call("initialize", nil)
	h.waitEvent("initialized", 2*time.Second)
	h.call("launch", LaunchRequestArguments{Program: scriptPath, FollowElevation: new(true)})
	h.call("setBreakpoints", SetBreakpointsArguments{
		Source:      Source{Path: scriptPath},
		Breakpoints: []SourceBreakpoint{{Line: 2}},
	})
	h.call("configurationDone", nil)

	mu.Lock()
	addr, tok := pipeAddr, token
	mu.Unlock()

	// Process A connects and stays open while elevated Process B connects (overlapping!).
	rtA := dialMockRuntime(t, addr)
	defer rtA.close()
	rtA.send(map[string]any{"type": "hello", "token": tok, "pid": 5001, "elevated": false})
	_ = rtA.readCmd(2 * time.Second)
	rtA.send(map[string]any{"type": "elevating", "pid": 5001})

	// Process B connects BEFORE Process A closes!
	rtB := dialMockRuntime(t, addr)
	defer rtB.close()
	rtB.send(map[string]any{"type": "hello", "token": tok, "pid": 5002, "elevated": true})

	cfgB := rtB.readCmd(2 * time.Second)
	if cfgB["cmd"] != "config" {
		t.Fatalf("expected config on overlapping Process B, got %+v", cfgB)
	}

	// Process A now shuts down; session MUST NOT terminate because Process B is active.
	rtA.close()
	procA.finish(0, nil)
	h.assertNoEvent("terminated", 120*time.Millisecond)

	// Process B hits breakpoint and finishes cleanly.
	rtB.send(map[string]any{
		"type":     "stopped",
		"reason":   "breakpoint",
		"fileId":   1,
		"line":     2,
		"error":    0,
		"extended": 0,
		"stack":    []map[string]any{{"id": 0, "name": "<main>", "fileId": 1, "line": 2}},
	})
	h.waitEvent("stopped", 2*time.Second)

	rtB.send(map[string]any{"type": "exited", "exitCode": 0})
	rtB.close()
	h.waitEvent("terminated", 2*time.Second)
}

func TestSessionWrongTokenRejected(t *testing.T) {
	scriptPath := writeTempScript(t, "auth.au3", "Local $x = 1\n")

	var (
		mu       sync.Mutex
		pipeAddr string
		token    string
		proc     = newMockProcess(6001)
	)

	h := newDAPTestHarness(t, SessionOptions{
		Version: "test",
		Instrument: func(opts InstrumentOptions) (*InstrumentPlan, error) {
			plan, err := Instrument(opts)
			if err != nil {
				return nil, err
			}
			mu.Lock()
			pipeAddr = opts.PipeName
			token = opts.SessionToken
			mu.Unlock()
			return plan, nil
		},
		LaunchProcess: func(ctx context.Context, cfg processConfig) (runningProcess, error) {
			return proc, nil
		},
	})

	h.call("initialize", nil)
	h.waitEvent("initialized", 2*time.Second)
	h.call("launch", LaunchRequestArguments{Program: scriptPath})
	h.call("configurationDone", nil)

	mu.Lock()
	addr, tok := pipeAddr, token
	mu.Unlock()

	// Rogue client sends wrong token -> must be immediately closed without receiving config.
	rogue := dialMockRuntime(t, addr)
	defer rogue.close()
	rogue.send(map[string]any{"type": "hello", "token": "bad-token-0000", "pid": 666, "elevated": false})
	if !rogue.waitClosed(2 * time.Second) {
		t.Fatalf("expected rogue connection with wrong token to be closed immediately")
	}

	// Real client connects with valid token -> succeeds normally.
	good := dialMockRuntime(t, addr)
	defer good.close()
	good.send(map[string]any{"type": "hello", "token": tok, "pid": 6001, "elevated": false})
	if cmd := good.readCmd(2 * time.Second); cmd["cmd"] != "config" {
		t.Fatalf("expected config for valid runtime after rogue rejection, got %+v", cmd)
	}

	good.send(map[string]any{"type": "exited", "exitCode": 0})
	good.close()
	proc.finish(0, nil)
	h.waitEvent("terminated", 2*time.Second)
}

func TestSessionUACTimeoutCleanTermination(t *testing.T) {
	scriptPath := writeTempScript(t, "uac_cancel.au3", "#RequireAdmin\nLocal $x = 1\n")

	var (
		mu        sync.Mutex
		shadowDir string
		procA     = newMockProcess(7001)
	)

	h := newDAPTestHarness(t, SessionOptions{
		Version: "test",
		Instrument: func(opts InstrumentOptions) (*InstrumentPlan, error) {
			plan, err := Instrument(opts)
			if err != nil {
				return nil, err
			}
			mu.Lock()
			shadowDir = opts.ShadowDir
			mu.Unlock()
			return plan, nil
		},
		LaunchProcess: func(ctx context.Context, cfg processConfig) (runningProcess, error) {
			return procA, nil
		},
	})

	h.call("initialize", nil)
	h.waitEvent("initialized", 2*time.Second)
	h.call("launch", LaunchRequestArguments{
		Program:            scriptPath,
		ElevationTimeoutMs: 150,
	})
	h.call("configurationDone", nil)

	// Process A exits before hello; Process B never connects (user cancelled UAC).
	procA.finish(0, nil)

	h.waitOutputContaining("Waiting for UAC elevation confirmation", 2*time.Second)
	h.waitOutputContaining("Timed out waiting for elevated AutoIt3 process", 2*time.Second)
	h.waitEvent("exited", 2*time.Second)
	h.waitEvent("terminated", 2*time.Second)

	mu.Lock()
	sDir := shadowDir
	mu.Unlock()
	if _, err := os.Stat(sDir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected shadowDir cleaned up after UAC timeout, err=%v", err)
	}
}

func TestSessionTerminateAccessDeniedFallbackHint(t *testing.T) {
	scriptPath := writeTempScript(t, "hung_elev.au3", "#RequireAdmin\nLocal $x = 1\n")

	var (
		mu        sync.Mutex
		pipeAddr  string
		token     string
		killedPID int
		procA     = newMockProcess(8001)
	)

	h := newDAPTestHarness(t, SessionOptions{
		Version:        "test",
		TerminateGrace: 100 * time.Millisecond,
		Instrument: func(opts InstrumentOptions) (*InstrumentPlan, error) {
			plan, err := Instrument(opts)
			if err != nil {
				return nil, err
			}
			mu.Lock()
			pipeAddr = opts.PipeName
			token = opts.SessionToken
			mu.Unlock()
			return plan, nil
		},
		LaunchProcess: func(ctx context.Context, cfg processConfig) (runningProcess, error) {
			return procA, nil
		},
		KillProcessTree: func(pid int) error {
			mu.Lock()
			killedPID = pid
			mu.Unlock()
			return fmt.Errorf("%w: cannot terminate PID %d", ErrAccessDenied, pid)
		},
	})

	h.call("initialize", nil)
	h.waitEvent("initialized", 2*time.Second)
	h.call("launch", LaunchRequestArguments{Program: scriptPath, ElevationTimeoutMs: 5000})
	h.call("configurationDone", nil)

	procA.finish(0, nil)
	h.waitOutputContaining("Waiting for UAC elevation confirmation", 2*time.Second)

	mu.Lock()
	addr, tok := pipeAddr, token
	mu.Unlock()

	// Elevated Process B connects and intentionally ignores `terminate` (simulating hung Win32 call).
	rtB := dialMockRuntime(t, addr)
	defer rtB.close()
	rtB.send(map[string]any{"type": "hello", "token": tok, "pid": 8888, "elevated": true})
	_ = rtB.readCmd(2 * time.Second)

	termResp := h.call("terminate", TerminateArguments{})
	if !termResp.Success {
		t.Fatalf("terminate failed: %s", termResp.Message)
	}

	h.waitOutputContaining("PID 8888", 2*time.Second)
	h.waitEvent("terminated", 2*time.Second)

	mu.Lock()
	gotPID := killedPID
	mu.Unlock()
	if gotPID != 8888 {
		t.Fatalf("expected fallback KillProcessTree on elevated PID 8888, got %d", gotPID)
	}
}

func TestSessionErrorStdOutRemapping(t *testing.T) {
	scriptPath := writeTempScript(t, "errscript.au3", strings.Join([]string{
		"Local $ok = 1",
		"Local $boom = $undeclaredVar + 1",
		"ConsoleWrite($boom & @CRLF)",
	}, "\n"))

	var (
		mu       sync.Mutex
		planRef  *InstrumentPlan
		procCfg  processConfig
		proc     = newMockProcess(9001)
		launched = make(chan struct{})
	)

	h := newDAPTestHarness(t, SessionOptions{
		Version: "test",
		Instrument: func(opts InstrumentOptions) (*InstrumentPlan, error) {
			plan, err := Instrument(opts)
			if err != nil {
				return nil, err
			}
			mu.Lock()
			planRef = plan
			mu.Unlock()
			return plan, nil
		},
		LaunchProcess: func(ctx context.Context, cfg processConfig) (runningProcess, error) {
			mu.Lock()
			procCfg = cfg
			mu.Unlock()
			close(launched)
			return proc, nil
		},
	})

	h.call("initialize", nil)
	h.waitEvent("initialized", 2*time.Second)
	h.call("launch", LaunchRequestArguments{Program: scriptPath})
	<-launched

	mu.Lock()
	plan := planRef
	onOut := procCfg.OnOutput
	mu.Unlock()

	// Locate the exact shadow line corresponding to original line 2 (`$boom = $undeclaredVar + 1`).
	shadowBytes, err := os.ReadFile(plan.ShadowEntryPath)
	if err != nil {
		t.Fatalf("read shadow entry %s: %v", plan.ShadowEntryPath, err)
	}
	shadowLineNum := 0
	for i, ln := range strings.Split(string(shadowBytes), "\n") {
		if strings.Contains(ln, "$undeclaredVar") {
			shadowLineNum = i + 1
			break
		}
	}
	if shadowLineNum == 0 {
		t.Fatalf("could not locate $undeclaredVar line in shadow file")
	}

	rawErrLine := fmt.Sprintf("\"%s\" (%d) : ==> Variable used without being declared.:\n", plan.ShadowEntryPath, shadowLineNum)
	onOut("stdout", rawErrLine)
	proc.finish(1, nil)

	out := h.waitOutputContaining("Variable used without being declared", 2*time.Second)
	wantPrefix := fmt.Sprintf("\"%s\" (2) : ==>", scriptPath)
	if !strings.Contains(out.Output, wantPrefix) {
		t.Fatalf("expected remapped /ErrorStdOut containing %q, got %q", wantPrefix, out.Output)
	}

	exitedEv := h.waitEvent("exited", 2*time.Second)
	var exitedBody ExitedEventBody
	_ = json.Unmarshal(exitedEv.Body, &exitedBody)
	if exitedBody.ExitCode != 1 {
		t.Fatalf("expected exitCode 1, got %d", exitedBody.ExitCode)
	}
	h.waitEvent("terminated", 2*time.Second)
}

func TestResolveAutoItExe(t *testing.T) {
	dir := t.TempDir()
	x86Exe := filepath.Join(dir, "AutoIt3.exe")
	x64Exe := filepath.Join(dir, "AutoIt3_x64.exe")
	if err := os.WriteFile(x86Exe, []byte("x86"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(x64Exe, []byte("x64"), 0o755); err != nil {
		t.Fatal(err)
	}

	install := workspace.AutoItInstall{
		InstallDir: dir,
		AutoItExe:  x86Exe,
	}

	tests := []struct {
		name       string
		aiPath     string
		mode       useX64Mode
		planUseX64 bool
		install    workspace.AutoItInstall
		want       string
		wantErr    bool
	}{
		{
			name:    "auto default picks x86 from install dir",
			mode:    useX64Auto,
			install: install,
			want:    x86Exe,
		},
		{
			name:       "auto with plan UseX64 picks x64",
			mode:       useX64Auto,
			planUseX64: true,
			install:    install,
			want:       x64Exe,
		},
		{
			name:    "explicit useX64=true upgrades aiPath AutoIt3.exe to x64",
			aiPath:  x86Exe,
			mode:    useX64ForceTrue,
			install: install,
			want:    x64Exe,
		},
		{
			name:    "explicit useX64=false downgrades aiPath AutoIt3_x64.exe to x86",
			aiPath:  x64Exe,
			mode:    useX64ForceFalse,
			install: install,
			want:    x86Exe,
		},
		{
			name:    "aiPath directory picks x64 when forced",
			aiPath:  dir,
			mode:    useX64ForceTrue,
			install: workspace.AutoItInstall{},
			want:    x64Exe,
		},
		{
			name:    "missing configured aiPath returns error",
			aiPath:  filepath.Join(dir, "missing.exe"),
			mode:    useX64Auto,
			install: install,
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveAutoItExe(tc.aiPath, tc.mode, tc.planUseX64, tc.install)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("resolveAutoItExe = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestParseHitCondition(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		{"", 0},
		{"5", 5},
		{">= 3", 3},
		{"==10", 10},
		{"> 4", 4},
		{"=7", 7},
		{"0", 0},
		{"-2", 0},
		{"invalid", 0},
	}
	for _, tc := range cases {
		if got := parseHitCondition(tc.in); got != tc.want {
			t.Errorf("parseHitCondition(%q) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestSessionPreLaunchBreakpointsVerifiedOnLaunch(t *testing.T) {
	scriptPath := writeTempScript(t, "prelaunch.au3", strings.Join([]string{
		"; comment line 1",
		"Local $a = 10",
		"Local $b = $a * 2",
		"ConsoleWrite($b & @CRLF)",
	}, "\n"))

	var (
		mu       sync.Mutex
		pipeAddr string
		token    string
		proc     = newMockProcess(3101)
	)

	h := newDAPTestHarness(t, SessionOptions{
		Version: "test",
		Instrument: func(opts InstrumentOptions) (*InstrumentPlan, error) {
			plan, err := Instrument(opts)
			if err != nil {
				return nil, err
			}
			mu.Lock()
			pipeAddr = opts.PipeName
			token = opts.SessionToken
			mu.Unlock()
			return plan, nil
		},
		LaunchProcess: func(ctx context.Context, cfg processConfig) (runningProcess, error) {
			return proc, nil
		},
	})

	// 1. initialize -> initialized event
	h.call("initialize", nil)
	h.waitEvent("initialized", 2*time.Second)

	// 2. Client sends setBreakpoints BEFORE launch completes (common VS Code ordering!).
	bpResp := h.call("setBreakpoints", SetBreakpointsArguments{
		Source: Source{Path: scriptPath},
		Breakpoints: []SourceBreakpoint{
			{Line: 1}, // comment line -> should snap to line 2 once instrumented
			{Line: 3, Condition: "$a == 10"},
		},
	})
	if !bpResp.Success {
		t.Fatalf("pre-launch setBreakpoints failed: %s", bpResp.Message)
	}
	var preBody SetBreakpointsResponseBody
	if err := json.Unmarshal(bpResp.Body, &preBody); err != nil {
		t.Fatalf("unmarshal pre-launch setBreakpoints: %v", err)
	}
	if len(preBody.Breakpoints) != 2 {
		t.Fatalf("expected 2 breakpoints, got %d", len(preBody.Breakpoints))
	}
	id1, id2 := preBody.Breakpoints[0].ID, preBody.Breakpoints[1].ID
	if id1 <= 0 || id2 <= 0 || id1 == id2 {
		t.Fatalf("expected distinct positive pre-launch breakpoint IDs, got %d, %d", id1, id2)
	}
	if preBody.Breakpoints[0].Verified || preBody.Breakpoints[1].Verified {
		t.Fatalf("expected pre-launch breakpoints initially unverified, got %+v", preBody.Breakpoints)
	}

	// 3. launch -> must emit `breakpoint` ("changed") events reusing exact IDs id1 & id2!
	launchResp := h.call("launch", LaunchRequestArguments{Program: scriptPath})
	if !launchResp.Success {
		t.Fatalf("launch failed: %s", launchResp.Message)
	}

	ev1 := h.waitEvent("breakpoint", 2*time.Second)
	ev2 := h.waitEvent("breakpoint", 2*time.Second)

	var ch1, ch2 BreakpointEventBody
	if err := json.Unmarshal(ev1.Body, &ch1); err != nil {
		t.Fatalf("unmarshal breakpoint event 1: %v", err)
	}
	if err := json.Unmarshal(ev2.Body, &ch2); err != nil {
		t.Fatalf("unmarshal breakpoint event 2: %v", err)
	}
	if ch1.Reason != "changed" || ch1.Breakpoint.ID != id1 || !ch1.Breakpoint.Verified || ch1.Breakpoint.Line != 2 {
		t.Fatalf("unexpected breakpoint event 1 (want id=%d verified line=2): %+v", id1, ch1)
	}
	if ch1.Breakpoint.Source == nil || ch1.Breakpoint.Source.Path != scriptPath {
		t.Fatalf("expected source path %q on breakpoint event 1, got %+v", scriptPath, ch1.Breakpoint.Source)
	}
	if ch2.Reason != "changed" || ch2.Breakpoint.ID != id2 || !ch2.Breakpoint.Verified || ch2.Breakpoint.Line != 3 {
		t.Fatalf("unexpected breakpoint event 2 (want id=%d verified line=3): %+v", id2, ch2)
	}

	// 4. configurationDone + connect mock runtime -> config includes both resolved breakpoints.
	h.call("configurationDone", nil)
	mu.Lock()
	addr, tok := pipeAddr, token
	mu.Unlock()

	rt := dialMockRuntime(t, addr)
	defer rt.close()
	rt.send(map[string]any{"type": "hello", "token": tok, "pid": 3101, "elevated": false})

	cfgCmd := rt.readCmd(2 * time.Second)
	if cfgCmd["cmd"] != "config" {
		t.Fatalf("expected config cmd, got %+v", cfgCmd)
	}
	bps := cfgCmd["breakpoints"].(map[string]any)["1"].([]any)
	if len(bps) != 2 {
		t.Fatalf("expected 2 breakpoints in config after pre-launch resolution, got %+v", cfgCmd)
	}
	if int(bps[0].(map[string]any)["line"].(float64)) != 2 || int(bps[1].(map[string]any)["line"].(float64)) != 3 {
		t.Fatalf("unexpected resolved breakpoint lines in config: %+v", bps)
	}

	rt.send(map[string]any{"type": "exited", "exitCode": 0})
	rt.close()
	proc.finish(0, nil)
	h.waitEvent("terminated", 2*time.Second)
}

func TestSessionEntryFunctionAutoBreakInspectStepAndCleanup(t *testing.T) {
	scriptPath := writeTempScript(t, "func_debug.au3", strings.Join([]string{
		`Opt("MustDeclareVars", 1)`,      // 1
		`Global Const $gBias = 5`,        // 2
		`While 1`,                        // 3 (skipped)
		`    Sleep(100)`,                 // 4 (skipped)
		`WEnd`,                           // 5 (skipped)
		``,                               // 6
		`Func Calc($a, $b)`,              // 7
		`    ; compute total`,            // 8
		`    Local $sum = $a + $b`,       // 9 -> EntryFunctionLine!
		`    Local $out = $sum + $gBias`, // 10
		`    Return $out`,                // 11 -> user breakpoint
		`EndFunc`,                        // 12
	}, "\n"))

	var (
		mu        sync.Mutex
		pipeAddr  string
		token     string
		shadowDir string
		planRef   *InstrumentPlan
		proc      = newMockProcess(7701)
	)

	h := newDAPTestHarness(t, SessionOptions{
		Version: "test",
		Instrument: func(opts InstrumentOptions) (*InstrumentPlan, error) {
			plan, err := Instrument(opts)
			if err != nil {
				return nil, err
			}
			mu.Lock()
			pipeAddr = opts.PipeName
			token = opts.SessionToken
			shadowDir = opts.ShadowDir
			planRef = plan
			mu.Unlock()
			return plan, nil
		},
		LaunchProcess: func(ctx context.Context, cfg processConfig) (runningProcess, error) {
			return proc, nil
		},
	})

	h.call("initialize", nil)
	h.waitEvent("initialized", 2*time.Second)

	launchResp := h.call("launch", LaunchRequestArguments{
		Program:       scriptPath,
		EntryFunction: "calc",
		EntryArgs:     "10, 20",
	})
	if !launchResp.Success {
		t.Fatalf("launch with entryFunction failed: %s", launchResp.Message)
	}

	// Verify helpful debug console message uses declared function name and entryArgs.
	h.waitOutputContaining("[AutoIt DAP] Debugging function Calc(10, 20)...", 2*time.Second)

	mu.Lock()
	addr, tok, sDir, plan := pipeAddr, token, shadowDir, planRef
	mu.Unlock()
	if plan == nil || plan.EntryFunctionName != "Calc" || plan.EntryFunctionFileID != 1 || plan.EntryFunctionLine != 9 {
		t.Fatalf("unexpected entryFunction plan metadata: %+v", plan)
	}

	// User sets a breakpoint on line 11 only (NOT on EntryFunctionLine=9).
	bpResp := h.call("setBreakpoints", SetBreakpointsArguments{
		Source:      Source{Path: scriptPath},
		Breakpoints: []SourceBreakpoint{{Line: 11}},
	})
	if !bpResp.Success {
		t.Fatalf("setBreakpoints failed: %s", bpResp.Message)
	}

	h.call("configurationDone", nil)

	rt := dialMockRuntime(t, addr)
	defer rt.close()
	rt.send(map[string]any{"type": "hello", "token": tok, "pid": 7701, "elevated": false})

	// Initial config MUST contain both user BP (line 11) and internal one-shot BP (line 9), with stopOnEntry=false.
	cfgCmd := rt.readCmd(2 * time.Second)
	if cfgCmd["cmd"] != "config" || cfgCmd["stopOnEntry"] != false {
		t.Fatalf("expected config with stopOnEntry=false, got %+v", cfgCmd)
	}
	bps := cfgCmd["breakpoints"].(map[string]any)["1"].([]any)
	if len(bps) != 2 {
		t.Fatalf("expected 2 breakpoints (user line 11 + internal line 9), got %+v", bps)
	}
	foundUser, foundEntry := false, false
	for _, raw := range bps {
		ln := int(raw.(map[string]any)["line"].(float64))
		if ln == 11 {
			foundUser = true
		}
		if ln == 9 {
			foundEntry = true
		}
	}
	if !foundUser || !foundEntry {
		t.Fatalf("expected lines 11 and 9 in initial config breakpoints, got %+v", bps)
	}

	// Runtime hits auto-injected one-shot breakpoint on line 9 inside Calc.
	rt.send(map[string]any{
		"type":     "stopped",
		"reason":   "breakpoint",
		"fileId":   1,
		"line":     9,
		"error":    0,
		"extended": 0,
		"stack": []map[string]any{
			{"id": 0, "name": "Calc", "fileId": 1, "line": 9},
			{"id": 1, "name": "<main>", "fileId": 1, "line": 1},
		},
	})

	// Session MUST immediately clear the one-shot breakpoint while preserving user's line 11 BP!
	clearCmd := rt.readCmd(2 * time.Second)
	if clearCmd["cmd"] != "setBreakpoints" || int(clearCmd["fileId"].(float64)) != 1 {
		t.Fatalf("expected setBreakpoints cleanup command after entryFunction stop, got %+v", clearCmd)
	}
	remaining := clearCmd["breakpoints"].([]any)
	if len(remaining) != 1 || int(remaining[0].(map[string]any)["line"].(float64)) != 11 {
		t.Fatalf("expected only user breakpoint line 11 to remain after cleanup, got %+v", remaining)
	}

	// DAP client receives stopped event with reason="entry".
	stopEv := h.waitEvent("stopped", 2*time.Second)
	var stopBody StoppedEventBody
	_ = json.Unmarshal(stopEv.Body, &stopBody)
	if stopBody.Reason != "entry" || stopBody.ThreadID != 1 {
		t.Fatalf("expected stopped reason=entry at EntryFunctionLine, got %+v", stopBody)
	}

	// Inspect stackTrace and Locals (parameters $a, $b).
	stResp := h.call("stackTrace", StackTraceArguments{ThreadID: 1})
	var stBody StackTraceResponseBody
	_ = json.Unmarshal(stResp.Body, &stBody)
	if len(stBody.StackFrames) < 1 || stBody.StackFrames[0].Name != "Calc" || stBody.StackFrames[0].Line != 9 {
		t.Fatalf("unexpected stackTrace at EntryFunctionLine: %+v", stBody)
	}

	scResp := h.call("scopes", ScopesArguments{FrameID: 0})
	var scBody ScopesResponseBody
	_ = json.Unmarshal(scResp.Body, &scBody)
	localsRef := scBody.Scopes[0].VariablesReference

	varSeq := h.sendRequest("variables", VariablesArguments{VariablesReference: localsRef})
	varsCmd := rt.readCmd(2 * time.Second)
	if varsCmd["cmd"] != "vars" || varsCmd["scope"] != "locals" {
		t.Fatalf("expected vars/locals cmd, got %+v", varsCmd)
	}
	rt.send(map[string]any{
		"type":  "vars",
		"reqId": int(varsCmd["reqId"].(float64)),
		"items": []map[string]any{
			{"name": "$a", "type": "Int32", "value": "10", "expandable": false, "path": "$a"},
			{"name": "$b", "type": "Int32", "value": "20", "expandable": false, "path": "$b"},
		},
	})
	varsResp := h.waitResponse(varSeq, 2*time.Second)
	var varsBody VariablesResponseBody
	_ = json.Unmarshal(varsResp.Body, &varsBody)
	if len(varsBody.Variables) != 2 || varsBody.Variables[0].Name != "$a" || varsBody.Variables[0].Value != "10" || varsBody.Variables[1].Value != "20" {
		t.Fatalf("unexpected params/locals: %+v", varsBody)
	}

	// Step next, then continue to user breakpoint on line 11.
	nextResp := h.call("next", NextArguments{ThreadID: 1})
	if !nextResp.Success {
		t.Fatalf("next failed: %s", nextResp.Message)
	}
	if cmd := rt.readCmd(2 * time.Second); cmd["cmd"] != "next" {
		t.Fatalf("expected next IPC cmd, got %+v", cmd)
	}

	rt.send(map[string]any{
		"type":     "stopped",
		"reason":   "breakpoint",
		"fileId":   1,
		"line":     11,
		"error":    0,
		"extended": 0,
		"stack":    []map[string]any{{"id": 0, "name": "Calc", "fileId": 1, "line": 11}},
	})
	stopEv2 := h.waitEvent("stopped", 2*time.Second)
	var stopBody2 StoppedEventBody
	_ = json.Unmarshal(stopEv2.Body, &stopBody2)
	if stopBody2.Reason != "breakpoint" {
		t.Fatalf("expected user breakpoint stop reason=breakpoint, got %+v", stopBody2)
	}

	// Continue -> harness logs return value and exits cleanly.
	contResp := h.call("continue", ContinueArguments{ThreadID: 1})
	if !contResp.Success {
		t.Fatalf("continue failed: %s", contResp.Message)
	}
	if cmd := rt.readCmd(2 * time.Second); cmd["cmd"] != "continue" {
		t.Fatalf("expected continue IPC cmd, got %+v", cmd)
	}

	rt.send(map[string]any{"type": "output", "category": "stdout", "text": "[AutoIt DAP] Calc returned (Int32): 35 (@error=0, @extended=0)\n"})
	h.waitOutputContaining("[AutoIt DAP] Calc returned (Int32): 35", 2*time.Second)

	rt.send(map[string]any{"type": "exited", "exitCode": 0})
	rt.close()
	proc.finish(0, nil)

	h.waitEvent("exited", 2*time.Second)
	h.waitEvent("terminated", 2*time.Second)

	if _, err := os.Stat(sDir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected shadowDir %s cleaned up, err=%v", sDir, err)
	}
}

func TestSessionEntryFunctionPreservesUserBreakpointOnFirstLine(t *testing.T) {
	scriptPath := writeTempScript(t, "func_userbp.au3", strings.Join([]string{
		`Func Fact($n)`,                // 1
		`    If $n <= 1 Then Return 1`, // 2 -> EntryFunctionLine AND user breakpoint!
		`    Return $n * Fact($n - 1)`, // 3
		`EndFunc`,                      // 4
	}, "\n"))

	var (
		mu       sync.Mutex
		pipeAddr string
		token    string
		proc     = newMockProcess(7702)
	)

	h := newDAPTestHarness(t, SessionOptions{
		Version: "test",
		Instrument: func(opts InstrumentOptions) (*InstrumentPlan, error) {
			plan, err := Instrument(opts)
			if err != nil {
				return nil, err
			}
			mu.Lock()
			pipeAddr = opts.PipeName
			token = opts.SessionToken
			mu.Unlock()
			return plan, nil
		},
		LaunchProcess: func(ctx context.Context, cfg processConfig) (runningProcess, error) {
			return proc, nil
		},
	})

	h.call("initialize", nil)
	h.waitEvent("initialized", 2*time.Second)

	launchResp := h.call("launch", LaunchRequestArguments{
		Program:       scriptPath,
		EntryFunction: "Fact",
		EntryArgs:     "3",
	})
	if !launchResp.Success {
		t.Fatalf("launch failed: %s", launchResp.Message)
	}

	// User explicitly sets a breakpoint on EntryFunctionLine=2.
	bpResp := h.call("setBreakpoints", SetBreakpointsArguments{
		Source:      Source{Path: scriptPath},
		Breakpoints: []SourceBreakpoint{{Line: 2}},
	})
	if !bpResp.Success {
		t.Fatalf("setBreakpoints failed: %s", bpResp.Message)
	}
	h.call("configurationDone", nil)

	mu.Lock()
	addr, tok := pipeAddr, token
	mu.Unlock()

	rt := dialMockRuntime(t, addr)
	defer rt.close()
	rt.send(map[string]any{"type": "hello", "token": tok, "pid": 7702, "elevated": false})

	// Config MUST NOT duplicate line 2.
	cfgCmd := rt.readCmd(2 * time.Second)
	bps := cfgCmd["breakpoints"].(map[string]any)["1"].([]any)
	if len(bps) != 1 || int(bps[0].(map[string]any)["line"].(float64)) != 2 {
		t.Fatalf("expected single non-duplicated breakpoint at line 2, got %+v", bps)
	}

	// Hitting line 2 must report reason="breakpoint" and MUST NOT clear the user's breakpoint.
	rt.send(map[string]any{
		"type":     "stopped",
		"reason":   "breakpoint",
		"fileId":   1,
		"line":     2,
		"error":    0,
		"extended": 0,
		"stack":    []map[string]any{{"id": 0, "name": "Fact", "fileId": 1, "line": 2}},
	})
	stopEv := h.waitEvent("stopped", 2*time.Second)
	var stopBody StoppedEventBody
	_ = json.Unmarshal(stopEv.Body, &stopBody)
	if stopBody.Reason != "breakpoint" {
		t.Fatalf("expected user breakpoint reason=breakpoint, got %+v", stopBody)
	}

	// Next command sent to runtime should be our `continue` (no spurious `setBreakpoints` removal).
	h.call("continue", ContinueArguments{ThreadID: 1})
	if cmd := rt.readCmd(2 * time.Second); cmd["cmd"] != "continue" {
		t.Fatalf("expected continue directly without clearing user breakpoint, got %+v", cmd)
	}

	rt.send(map[string]any{"type": "exited", "exitCode": 0})
	rt.close()
	proc.finish(0, nil)
	h.waitEvent("terminated", 2*time.Second)
}

func TestSessionEntryFunctionNotFoundError(t *testing.T) {
	scriptPath := writeTempScript(t, "nofunc.au3", "Func Existing()\n\tReturn 1\nEndFunc\n")

	var (
		mu        sync.Mutex
		shadowDir string
	)

	h := newDAPTestHarness(t, SessionOptions{
		Version: "test",
		Instrument: func(opts InstrumentOptions) (*InstrumentPlan, error) {
			mu.Lock()
			shadowDir = opts.ShadowDir
			mu.Unlock()
			return Instrument(opts)
		},
		LaunchProcess: func(ctx context.Context, cfg processConfig) (runningProcess, error) {
			t.Fatalf("LaunchProcess must not be called when entryFunction is missing")
			return nil, nil
		},
	})

	h.call("initialize", nil)
	h.waitEvent("initialized", 2*time.Second)

	launchResp := h.call("launch", LaunchRequestArguments{
		Program:       scriptPath,
		EntryFunction: "MissingFunc",
	})
	if launchResp.Success {
		t.Fatalf("expected launch to fail for missing entryFunction")
	}
	if !strings.Contains(launchResp.Message, `entryFunction "MissingFunc" not found`) {
		t.Fatalf("unexpected error message: %q", launchResp.Message)
	}

	mu.Lock()
	sDir := shadowDir
	mu.Unlock()
	if sDir != "" {
		if _, err := os.Stat(sDir); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("expected shadowDir %s cleaned up on launch failure, err=%v", sDir, err)
		}
	}
}

func TestSessionCrossUserElevationHandoffAdminB(t *testing.T) {
	scriptPath := writeTempScript(t, "cross_admin.au3", strings.Join([]string{
		"Local $step = 1",
		`If Not IsAdmin() Then ShellExecute(@AutoItExe, '"' & @ScriptName & '"', @ScriptDir, "runas")`,
		"Local $after = 2",
		"ConsoleWrite($after & @CRLF)",
	}, "\n"))

	var (
		mu        sync.Mutex
		pipeAddr  string
		token     string
		shadowDir string
		procA     = newMockProcess(4101)
	)

	h := newDAPTestHarness(t, SessionOptions{
		Version: "test",
		Instrument: func(opts InstrumentOptions) (*InstrumentPlan, error) {
			plan, err := Instrument(opts)
			if err != nil {
				return nil, err
			}
			mu.Lock()
			pipeAddr = opts.PipeName
			token = opts.SessionToken
			shadowDir = opts.ShadowDir
			mu.Unlock()
			return plan, nil
		},
		LaunchProcess: func(ctx context.Context, cfg processConfig) (runningProcess, error) {
			return procA, nil
		},
	})

	h.call("initialize", nil)
	h.waitEvent("initialized", 2*time.Second)
	if resp := h.call("launch", LaunchRequestArguments{
		Program:            scriptPath,
		FollowElevation:    new(true),
		ElevationTimeoutMs: 5000,
	}); !resp.Success {
		t.Fatalf("launch failed: %s", resp.Message)
	}
	h.call("setBreakpoints", SetBreakpointsArguments{
		Source:      Source{Path: scriptPath},
		Breakpoints: []SourceBreakpoint{{Line: 3}},
	})
	h.call("configurationDone", nil)

	mu.Lock()
	addr, tok, sDir := pipeAddr, token, shadowDir
	mu.Unlock()

	// Process A runs as StandardA (non-admin) and requests Over-the-Shoulder UAC elevation.
	rtA := dialMockRuntime(t, addr)
	defer rtA.close()
	rtA.send(map[string]any{"type": "hello", "token": tok, "pid": 4101, "elevated": false, "user": "StandardA"})
	if cmd := rtA.readCmd(2 * time.Second); cmd["cmd"] != "config" {
		t.Fatalf("expected config for Process A, got %+v", cmd)
	}

	rtA.send(map[string]any{"type": "elevating", "pid": 4101})
	h.waitOutputContaining("requested elevation", 2*time.Second)
	rtA.send(map[string]any{"type": "exited", "exitCode": 0})
	rtA.close()
	procA.finish(0, nil)

	h.assertNoEvent("terminated", 120*time.Millisecond)

	// Process B connects as different elevated user AdminB.
	rtB := dialMockRuntime(t, addr)
	defer rtB.close()
	rtB.send(map[string]any{"type": "hello", "token": tok, "pid": 4102, "elevated": true, "user": "AdminB"})

	h.waitOutputContaining("Connected to elevated AutoIt3 process (PID 4102, user AdminB) after cross-user elevation handoff.", 2*time.Second)

	cfgB := rtB.readCmd(2 * time.Second)
	if cfgB["cmd"] != "config" {
		t.Fatalf("expected config re-sync for AdminB, got %+v", cfgB)
	}
	bpsB := cfgB["breakpoints"].(map[string]any)["1"].([]any)
	if len(bpsB) != 1 || int(bpsB[0].(map[string]any)["line"].(float64)) != 3 {
		t.Fatalf("expected breakpoint line 3 re-synced to AdminB, got %+v", cfgB)
	}

	rtB.send(map[string]any{
		"type":     "stopped",
		"reason":   "breakpoint",
		"fileId":   1,
		"line":     3,
		"error":    0,
		"extended": 0,
		"stack":    []map[string]any{{"id": 0, "name": "<main>", "fileId": 1, "line": 3}},
	})
	h.waitEvent("stopped", 2*time.Second)

	rtB.send(map[string]any{"type": "exited", "exitCode": 0})
	rtB.close()

	h.waitEvent("exited", 2*time.Second)
	h.waitEvent("terminated", 2*time.Second)
	if _, err := os.Stat(sDir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected shadowDir %s cleaned up, err=%v", sDir, err)
	}
}

func TestSessionCrossUserNonAdminHandoffRunAsUser(t *testing.T) {
	scriptPath := writeTempScript(t, "cross_nonadmin.au3", strings.Join([]string{
		"Local $step = 1",
		`ShellExecute(@AutoItExe, '"' & @ScriptFullPath & '"', @ScriptDir, "runasuser")`,
		"Local $after = 2",
	}, "\n"))

	var (
		mu        sync.Mutex
		pipeAddr  string
		token     string
		shadowDir string
		procA     = newMockProcess(4201)
	)

	h := newDAPTestHarness(t, SessionOptions{
		Version: "test",
		Instrument: func(opts InstrumentOptions) (*InstrumentPlan, error) {
			plan, err := Instrument(opts)
			if err != nil {
				return nil, err
			}
			mu.Lock()
			pipeAddr = opts.PipeName
			token = opts.SessionToken
			shadowDir = opts.ShadowDir
			mu.Unlock()
			return plan, nil
		},
		LaunchProcess: func(ctx context.Context, cfg processConfig) (runningProcess, error) {
			return procA, nil
		},
	})

	h.call("initialize", nil)
	h.waitEvent("initialized", 2*time.Second)
	if resp := h.call("launch", LaunchRequestArguments{
		Program:            scriptPath,
		FollowElevation:    new(true),
		ElevationTimeoutMs: 5000,
	}); !resp.Success {
		t.Fatalf("launch failed: %s", resp.Message)
	}
	h.call("setBreakpoints", SetBreakpointsArguments{
		Source:      Source{Path: scriptPath},
		Breakpoints: []SourceBreakpoint{{Line: 3}},
	})
	h.call("configurationDone", nil)

	mu.Lock()
	addr, tok, sDir := pipeAddr, token, shadowDir
	mu.Unlock()

	// Process A runs as StandardA and launches a different non-admin user via "runasuser" / RunAs.
	rtA := dialMockRuntime(t, addr)
	defer rtA.close()
	rtA.send(map[string]any{"type": "hello", "token": tok, "pid": 4201, "elevated": false, "user": "StandardA"})
	_ = rtA.readCmd(2 * time.Second)

	rtA.send(map[string]any{"type": "elevating", "pid": 4201})
	h.waitOutputContaining("requested elevation", 2*time.Second)
	rtA.send(map[string]any{"type": "exited", "exitCode": 0})
	rtA.close()
	procA.finish(0, nil)

	h.assertNoEvent("terminated", 120*time.Millisecond)

	// Process B connects as different non-admin user OperatorC (elevated=false!).
	rtC := dialMockRuntime(t, addr)
	defer rtC.close()
	rtC.send(map[string]any{"type": "hello", "token": tok, "pid": 4202, "elevated": false, "user": "OperatorC"})

	h.waitOutputContaining("Connected to AutoIt3 process (PID 4202, user OperatorC) after cross-user elevation handoff.", 2*time.Second)

	cfgC := rtC.readCmd(2 * time.Second)
	if cfgC["cmd"] != "config" {
		t.Fatalf("expected config re-sync for OperatorC, got %+v", cfgC)
	}

	rtC.send(map[string]any{
		"type":     "stopped",
		"reason":   "breakpoint",
		"fileId":   1,
		"line":     3,
		"error":    0,
		"extended": 0,
		"stack":    []map[string]any{{"id": 0, "name": "<main>", "fileId": 1, "line": 3}},
	})
	h.waitEvent("stopped", 2*time.Second)

	rtC.send(map[string]any{"type": "exited", "exitCode": 7})
	rtC.close()

	exitedEv := h.waitEvent("exited", 2*time.Second)
	var exitedBody ExitedEventBody
	_ = json.Unmarshal(exitedEv.Body, &exitedBody)
	if exitedBody.ExitCode != 7 {
		t.Fatalf("expected OperatorC exitCode 7, got %d", exitedBody.ExitCode)
	}
	h.waitEvent("terminated", 2*time.Second)
	if _, err := os.Stat(sDir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected shadowDir %s cleaned up, err=%v", sDir, err)
	}
}

func TestSessionShellExecuteWaitCrossUserHandoff(t *testing.T) {
	scriptPath := writeTempScript(t, "shellexec_wait.au3", strings.Join([]string{
		"Local $step = 1",
		`If Not IsAdmin() Then ShellExecuteWait(@AutoItExe, '"' & @ScriptName & '"', @ScriptDir, "runas")`,
		"Local $after = 2",
	}, "\n"))

	var (
		mu       sync.Mutex
		pipeAddr string
		token    string
		procA    = newMockProcess(4301)
	)

	h := newDAPTestHarness(t, SessionOptions{
		Version: "test",
		Instrument: func(opts InstrumentOptions) (*InstrumentPlan, error) {
			plan, err := Instrument(opts)
			if err != nil {
				return nil, err
			}
			mu.Lock()
			pipeAddr = opts.PipeName
			token = opts.SessionToken
			mu.Unlock()
			return plan, nil
		},
		LaunchProcess: func(ctx context.Context, cfg processConfig) (runningProcess, error) {
			return procA, nil
		},
	})

	h.call("initialize", nil)
	h.waitEvent("initialized", 2*time.Second)
	h.call("launch", LaunchRequestArguments{Program: scriptPath, FollowElevation: new(true)})
	h.call("setBreakpoints", SetBreakpointsArguments{
		Source:      Source{Path: scriptPath},
		Breakpoints: []SourceBreakpoint{{Line: 3}},
	})
	h.call("configurationDone", nil)

	mu.Lock()
	addr, tok := pipeAddr, token
	mu.Unlock()

	// Process A blocks inside ShellExecuteWait (stays connected & running while Process B runs).
	rtA := dialMockRuntime(t, addr)
	defer rtA.close()
	rtA.send(map[string]any{"type": "hello", "token": tok, "pid": 4301, "elevated": false, "user": "StandardA"})
	_ = rtA.readCmd(2 * time.Second)
	rtA.send(map[string]any{"type": "elevating", "pid": 4301})

	// Process B connects as AdminB while Process A is still blocked in ShellExecuteWait.
	rtB := dialMockRuntime(t, addr)
	defer rtB.close()
	rtB.send(map[string]any{"type": "hello", "token": tok, "pid": 4302, "elevated": true, "user": "AdminB"})

	h.waitOutputContaining("Connected to elevated AutoIt3 process (PID 4302, user AdminB) after cross-user elevation handoff.", 2*time.Second)
	if !rtA.waitClosed(2 * time.Second) {
		t.Fatal("expected superseded Process A pipe connection to be closed on ShellExecuteWait handoff")
	}

	cfgB := rtB.readCmd(2 * time.Second)
	if cfgB["cmd"] != "config" {
		t.Fatalf("expected config for Process B, got %+v", cfgB)
	}

	rtB.send(map[string]any{
		"type":     "stopped",
		"reason":   "breakpoint",
		"fileId":   1,
		"line":     3,
		"error":    0,
		"extended": 0,
		"stack":    []map[string]any{{"id": 0, "name": "<main>", "fileId": 1, "line": 3}},
	})
	h.waitEvent("stopped", 2*time.Second)

	// Process B finishes cleanly; session terminates promptly while Process A unblocks.
	rtB.send(map[string]any{"type": "exited", "exitCode": 0})
	rtB.close()
	h.waitEvent("exited", 2*time.Second)
	h.waitEvent("terminated", 2*time.Second)
	procA.finish(0, nil)
}

func TestSessionElevateFailedCancelsWaitImmediately(t *testing.T) {
	scriptPath := writeTempScript(t, "uac_dyn_cancel.au3", strings.Join([]string{
		`ShellExecute(@AutoItExe, '"' & @ScriptFullPath & '"', @ScriptDir, "runas")`,
		`Exit`,
	}, "\n"))

	var (
		mu        sync.Mutex
		pipeAddr  string
		token     string
		shadowDir string
		procA     = newMockProcess(4401)
	)

	h := newDAPTestHarness(t, SessionOptions{
		Version: "test",
		Instrument: func(opts InstrumentOptions) (*InstrumentPlan, error) {
			plan, err := Instrument(opts)
			if err != nil {
				return nil, err
			}
			mu.Lock()
			pipeAddr = opts.PipeName
			token = opts.SessionToken
			shadowDir = opts.ShadowDir
			mu.Unlock()
			return plan, nil
		},
		LaunchProcess: func(ctx context.Context, cfg processConfig) (runningProcess, error) {
			return procA, nil
		},
	})

	h.call("initialize", nil)
	h.waitEvent("initialized", 2*time.Second)
	// Use a 60s elevation timeout to prove elevate_failed cancels waiting immediately.
	h.call("launch", LaunchRequestArguments{
		Program:            scriptPath,
		FollowElevation:    new(true),
		ElevationTimeoutMs: 60000,
	})
	h.call("configurationDone", nil)

	mu.Lock()
	addr, tok, sDir := pipeAddr, token, shadowDir
	mu.Unlock()

	rtA := dialMockRuntime(t, addr)
	defer rtA.close()
	rtA.send(map[string]any{"type": "hello", "token": tok, "pid": 4401, "elevated": false, "user": "StandardA"})
	_ = rtA.readCmd(2 * time.Second)

	start := time.Now()
	rtA.send(map[string]any{"type": "elevating", "pid": 4401})
	rtA.send(map[string]any{"type": "elevate_failed", "pid": 4401, "error": 1})
	rtA.send(map[string]any{"type": "exited", "exitCode": 0})
	rtA.close()
	procA.finish(0, nil)

	h.waitOutputContaining("Elevation request from process (PID 4401) failed or was cancelled (@error=1).", 2*time.Second)
	h.waitEvent("exited", 2*time.Second)
	h.waitEvent("terminated", 2*time.Second)

	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("expected immediate termination after elevate_failed, took %v", elapsed)
	}
	if _, err := os.Stat(sDir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected shadowDir %s cleaned up, err=%v", sDir, err)
	}
}

func TestSessionElevateFailedContinuesDebuggingProcessA(t *testing.T) {
	scriptPath := writeTempScript(t, "uac_fallback.au3", strings.Join([]string{
		`ShellExecute(@AutoItExe, '"' & @ScriptFullPath & '"', @ScriptDir, "runas")`,
		`Local $fallback = 1`,
	}, "\n"))

	var (
		mu       sync.Mutex
		pipeAddr string
		token    string
		procA    = newMockProcess(4501)
	)

	h := newDAPTestHarness(t, SessionOptions{
		Version: "test",
		Instrument: func(opts InstrumentOptions) (*InstrumentPlan, error) {
			plan, err := Instrument(opts)
			if err != nil {
				return nil, err
			}
			mu.Lock()
			pipeAddr = opts.PipeName
			token = opts.SessionToken
			mu.Unlock()
			return plan, nil
		},
		LaunchProcess: func(ctx context.Context, cfg processConfig) (runningProcess, error) {
			return procA, nil
		},
	})

	h.call("initialize", nil)
	h.waitEvent("initialized", 2*time.Second)
	h.call("launch", LaunchRequestArguments{
		Program:            scriptPath,
		FollowElevation:    new(true),
		ElevationTimeoutMs: 60000,
	})
	h.call("setBreakpoints", SetBreakpointsArguments{
		Source:      Source{Path: scriptPath},
		Breakpoints: []SourceBreakpoint{{Line: 2}},
	})
	h.call("configurationDone", nil)

	mu.Lock()
	addr, tok := pipeAddr, token
	mu.Unlock()

	rtA := dialMockRuntime(t, addr)
	defer rtA.close()
	rtA.send(map[string]any{"type": "hello", "token": tok, "pid": 4501, "elevated": false, "user": "StandardA"})
	_ = rtA.readCmd(2 * time.Second)

	// UAC fails, but Process A continues executing without exiting.
	rtA.send(map[string]any{"type": "elevating", "pid": 4501})
	rtA.send(map[string]any{"type": "elevate_failed", "pid": 4501, "error": 1})
	h.waitOutputContaining("failed or was cancelled", 2*time.Second)

	// Process A still hits breakpoint on line 2 and resumes normally.
	rtA.send(map[string]any{
		"type":     "stopped",
		"reason":   "breakpoint",
		"fileId":   1,
		"line":     2,
		"error":    0,
		"extended": 0,
		"stack":    []map[string]any{{"id": 0, "name": "<main>", "fileId": 1, "line": 2}},
	})
	h.waitEvent("stopped", 2*time.Second)

	if resp := h.call("continue", ContinueArguments{ThreadID: 1}); !resp.Success {
		t.Fatalf("continue on Process A after elevate_failed failed: %s", resp.Message)
	}
	if cmd := rtA.readCmd(2 * time.Second); cmd["cmd"] != "continue" {
		t.Fatalf("expected continue cmd on Process A, got %+v", cmd)
	}

	rtA.send(map[string]any{"type": "exited", "exitCode": 0})
	rtA.close()
	procA.finish(0, nil)
	h.waitEvent("exited", 2*time.Second)
	h.waitEvent("terminated", 2*time.Second)
}
