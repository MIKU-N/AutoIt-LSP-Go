package protocol

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestFrameRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	msg1 := []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`)
	msg2 := []byte(`{"jsonrpc":"2.0","method":"initialized","params":{}}`)

	if err := WriteFrame(&buf, msg1); err != nil {
		t.Fatalf("WriteFrame(msg1): %v", err)
	}
	if err := WriteFrame(&buf, msg2); err != nil {
		t.Fatalf("WriteFrame(msg2): %v", err)
	}

	// Verify exact LSP header prefix
	if !strings.HasPrefix(buf.String(), "Content-Length: ") || !strings.Contains(buf.String(), "\r\n\r\n") {
		t.Fatalf("unexpected wire framing: %q", buf.String())
	}

	r := bufio.NewReader(&buf)
	got1, err := ReadFrame(r)
	if err != nil {
		t.Fatalf("ReadFrame(1): %v", err)
	}
	if !bytes.Equal(got1, msg1) {
		t.Errorf("frame 1 = %s, want %s", got1, msg1)
	}

	got2, err := ReadFrame(r)
	if err != nil {
		t.Fatalf("ReadFrame(2): %v", err)
	}
	if !bytes.Equal(got2, msg2) {
		t.Errorf("frame 2 = %s, want %s", got2, msg2)
	}

	if _, err := ReadFrame(r); !errors.Is(err, io.EOF) {
		t.Errorf("ReadFrame(EOF) err = %v, want io.EOF", err)
	}
}

func TestReadFrameWithExtraHeadersAndErrors(t *testing.T) {
	raw := "Content-Type: application/vscode-jsonrpc; charset=utf-8\r\ncontent-length: 2\r\n\r\n{}"
	got, err := ReadFrame(bufio.NewReader(strings.NewReader(raw)))
	if err != nil {
		t.Fatalf("ReadFrame with extra header failed: %v", err)
	}
	if string(got) != "{}" {
		t.Errorf("got %q, want {}", got)
	}

	// Missing Content-Length
	if _, err := ReadFrame(bufio.NewReader(strings.NewReader("X-Other: 1\r\n\r\n"))); err == nil {
		t.Error("expected error for missing Content-Length")
	}

	// Invalid Content-Length
	if _, err := ReadFrame(bufio.NewReader(strings.NewReader("Content-Length: -5\r\n\r\n"))); err == nil {
		t.Error("expected error for negative Content-Length")
	}
}

func TestResponseMessageMarshalCompliance(t *testing.T) {
	// Success with nil result MUST emit `"result":null` and no `"error"`.
	okNil, err := json.Marshal(ResponseMessage{
		JSONRPC: JSONRPCVersion,
		ID:      json.RawMessage(`1`),
		Result:  nil,
	})
	if err != nil {
		t.Fatalf("Marshal okNil: %v", err)
	}
	if !strings.Contains(string(okNil), `"result":null`) {
		t.Errorf("okNil = %s, want explicit \"result\":null", okNil)
	}
	if strings.Contains(string(okNil), `"error"`) {
		t.Errorf("okNil = %s, must not contain \"error\"", okNil)
	}

	// Error response MUST emit `"error"` and MUST NOT emit `"result"`.
	errResp, err := json.Marshal(ResponseMessage{
		JSONRPC: JSONRPCVersion,
		ID:      json.RawMessage(`"abc"`),
		Error:   NewError(CodeMethodNotFound, "not found"),
	})
	if err != nil {
		t.Fatalf("Marshal errResp: %v", err)
	}
	if strings.Contains(string(errResp), `"result"`) {
		t.Errorf("errResp = %s, must not contain \"result\"", errResp)
	}
	if !strings.Contains(string(errResp), `"id":"abc"`) || !strings.Contains(string(errResp), `"code":-32601`) {
		t.Errorf("errResp = %s, unexpected error payload", errResp)
	}
}

func TestPublishDiagnosticsAndCompletionListNonNullArrays(t *testing.T) {
	diagBytes, err := json.Marshal(PublishDiagnosticsParams{
		URI:         "file:///test.au3",
		Diagnostics: nil,
	})
	if err != nil {
		t.Fatalf("Marshal PublishDiagnosticsParams: %v", err)
	}
	if !strings.Contains(string(diagBytes), `"diagnostics":[]`) {
		t.Errorf("diagBytes = %s, want \"diagnostics\":[]", diagBytes)
	}

	compBytes, err := json.Marshal(CompletionList{
		IsIncomplete: false,
		Items:        nil,
	})
	if err != nil {
		t.Fatalf("Marshal CompletionList: %v", err)
	}
	if !strings.Contains(string(compBytes), `"items":[]`) {
		t.Errorf("compBytes = %s, want \"items\":[]", compBytes)
	}
}

func TestConnConcurrentRequestsAndCancellation(t *testing.T) {
	clientToServerR, clientToServerW := io.Pipe()
	serverToClientR, serverToClientW := io.Pipe()

	slowStarted := make(chan struct{})
	slowCancelled := make(chan struct{})

	handler := HandlerFunc(func(ctx context.Context, req *RequestMessage) (any, error) {
		switch req.Method {
		case "slow":
			close(slowStarted)
			<-ctx.Done()
			close(slowCancelled)
			return nil, ctx.Err()
		case "fast":
			return map[string]string{"ok": "fast"}, nil
		case "nilResult":
			return nil, nil
		default:
			return nil, NewError(CodeMethodNotFound, "unknown method")
		}
	})

	conn := NewConn(clientToServerR, serverToClientW, handler)
	serveErrCh := make(chan error, 1)
	go func() {
		serveErrCh <- conn.Serve(t.Context())
		_ = serverToClientW.Close()
	}()

	writeMsg := func(v any) {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal request: %v", err)
		}
		if err := WriteFrame(clientToServerW, b); err != nil {
			t.Fatalf("WriteFrame: %v", err)
		}
	}

	// 1. Send slow request (ID=1) and wait until it is running.
	writeMsg(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "slow"})
	select {
	case <-slowStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for slow request to start")
	}

	// 2. Send fast request (ID="req-2") while slow is blocked — must complete immediately.
	writeMsg(map[string]any{"jsonrpc": "2.0", "id": "req-2", "method": "fast"})

	clientReader := bufio.NewReader(serverToClientR)
	frame, err := ReadFrame(clientReader)
	if err != nil {
		t.Fatalf("ReadFrame(fast): %v", err)
	}
	var fastResp Message
	if err := json.Unmarshal(frame, &fastResp); err != nil {
		t.Fatalf("Unmarshal fastResp: %v", err)
	}
	if CanonicalID(fastResp.ID) != `"req-2"` || fastResp.Error != nil {
		t.Fatalf("unexpected fastResp: %+v", fastResp)
	}

	// 3. Cancel slow request via $/cancelRequest.
	writeMsg(map[string]any{
		"jsonrpc": "2.0",
		"method":  "$/cancelRequest",
		"params":  map[string]any{"id": 1},
	})

	select {
	case <-slowCancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for slow request cancellation")
	}

	frame, err = ReadFrame(clientReader)
	if err != nil {
		t.Fatalf("ReadFrame(slow): %v", err)
	}
	var slowResp Message
	if err := json.Unmarshal(frame, &slowResp); err != nil {
		t.Fatalf("Unmarshal slowResp: %v", err)
	}
	if CanonicalID(slowResp.ID) != "1" {
		t.Errorf("slowResp.ID = %s, want 1", slowResp.ID)
	}
	if slowResp.Error == nil || slowResp.Error.Code != CodeRequestCancelled {
		t.Errorf("slowResp.Error = %+v, want CodeRequestCancelled (%d)", slowResp.Error, CodeRequestCancelled)
	}

	// 4. Verify nil result returns explicit `"result":null`.
	writeMsg(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "nilResult"})
	frame, err = ReadFrame(clientReader)
	if err != nil {
		t.Fatalf("ReadFrame(nilResult): %v", err)
	}
	if !strings.Contains(string(frame), `"result":null`) {
		t.Errorf("nilResult wire response = %s, want explicit \"result\":null", frame)
	}

	// 5. Close input pipe and verify clean Serve exit.
	_ = clientToServerW.Close()
	select {
	case err := <-serveErrCh:
		if err != nil {
			t.Fatalf("Serve returned unexpected error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Serve to exit")
	}
}

func TestConnNotificationOrderingAndConcurrentNotify(t *testing.T) {
	clientToServerR, clientToServerW := io.Pipe()
	serverToClientR, serverToClientW := io.Pipe()

	var (
		mu       sync.Mutex
		docState string
	)

	handler := HandlerFunc(func(ctx context.Context, req *RequestMessage) (any, error) {
		switch req.Method {
		case "textDocument/didChange":
			var p struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(req.Params, &p)
			mu.Lock()
			docState = p.Text
			mu.Unlock()
			return nil, nil
		case "textDocument/hover":
			mu.Lock()
			s := docState
			mu.Unlock()
			return Hover{Contents: MarkupContent{Kind: MarkupKindMarkdown, Value: s}}, nil
		default:
			return nil, nil
		}
	})

	conn := NewConn(clientToServerR, serverToClientW, handler)
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- conn.Serve(t.Context())
		_ = serverToClientW.Close()
	}()

	// Send didChange immediately followed by hover; synchronous notification
	// processing guarantees hover observes the updated docState.
	for _, msg := range []any{
		map[string]any{"jsonrpc": "2.0", "method": "textDocument/didChange", "params": map[string]any{"text": "v1"}},
		map[string]any{"jsonrpc": "2.0", "method": "textDocument/didChange", "params": map[string]any{"text": "v2"}},
		map[string]any{"jsonrpc": "2.0", "id": 10, "method": "textDocument/hover"},
	} {
		b, _ := json.Marshal(msg)
		if err := WriteFrame(clientToServerW, b); err != nil {
			t.Fatalf("WriteFrame: %v", err)
		}
	}

	// Concurrently emit server->client notifications to exercise writeMu under -race.
	var notifyWG sync.WaitGroup
	for range 4 {
		notifyWG.Go(func() {
			_ = conn.LogMessage(MessageTypeInfo, "hello")
			_ = conn.PublishDiagnostics(PublishDiagnosticsParams{URI: "file:///a.au3"})
		})
	}

	clientReader := bufio.NewReader(serverToClientR)
	seenHover := false
	seenDiag := 0
	seenLog := 0
	for i := range 9 {
		frame, err := ReadFrame(clientReader)
		if err != nil {
			t.Fatalf("ReadFrame %d: %v", i, err)
		}
		var m Message
		if err := json.Unmarshal(frame, &m); err != nil {
			t.Fatalf("Unmarshal %d: %v", i, err)
		}
		switch {
		case CanonicalID(m.ID) == "10":
			var h Hover
			if err := json.Unmarshal(m.Result, &h); err != nil {
				t.Fatalf("Unmarshal Hover: %v", err)
			}
			if h.Contents.Value != "v2" {
				t.Errorf("hover observed docState = %q, want v2", h.Contents.Value)
			}
			seenHover = true
		case m.Method == "textDocument/publishDiagnostics":
			seenDiag++
		case m.Method == "window/logMessage":
			seenLog++
		}
	}
	notifyWG.Wait()

	if !seenHover || seenDiag != 4 || seenLog != 4 {
		t.Errorf("seenHover=%v seenDiag=%d seenLog=%d, want true, 4, 4", seenHover, seenDiag, seenLog)
	}

	// Exercise Shutdown cleanly.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_ = clientToServerW.Close()
	if err := conn.Shutdown(ctx); err != nil {
		t.Errorf("Shutdown: %v", err)
	}
	if err := <-serveDone; err != nil {
		t.Errorf("Serve: %v", err)
	}
}

func TestConnUnknownNotificationProducesNoResponse(t *testing.T) {
	clientToServerR, clientToServerW := io.Pipe()
	serverToClientR, serverToClientW := io.Pipe()

	handler := HandlerFunc(func(ctx context.Context, req *RequestMessage) (any, error) {
		switch req.Method {
		case "ping":
			return "pong", nil
		default:
			// Even if a handler returns a JSON-RPC error for an unknown notification
			// (e.g. `$/setTrace`), Conn must NOT emit any response on the wire.
			return nil, NewError(CodeMethodNotFound, "method not found: "+req.Method)
		}
	})

	conn := NewConn(clientToServerR, serverToClientW, handler)
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- conn.Serve(t.Context())
		_ = serverToClientW.Close()
	}()

	for _, msg := range []any{
		map[string]any{"jsonrpc": "2.0", "method": "$/setTrace", "params": map[string]any{"value": "verbose"}},
		map[string]any{"jsonrpc": "2.0", "method": "$/unknownNotification", "params": map[string]any{}},
		map[string]any{"jsonrpc": "2.0", "id": 42, "method": "ping"},
	} {
		b, err := json.Marshal(msg)
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		if err := WriteFrame(clientToServerW, b); err != nil {
			t.Fatalf("WriteFrame: %v", err)
		}
	}

	clientReader := bufio.NewReader(serverToClientR)
	frame, err := ReadFrame(clientReader)
	if err != nil {
		t.Fatalf("ReadFrame: %v", err)
	}
	var resp Message
	if err := json.Unmarshal(frame, &resp); err != nil {
		t.Fatalf("Unmarshal resp: %v", err)
	}
	if CanonicalID(resp.ID) != "42" || resp.Error != nil {
		t.Fatalf("expected first wire frame to be ping response id=42, got %s", frame)
	}
	if string(resp.Result) != `"pong"` {
		t.Errorf("resp.Result = %s, want \"pong\"", resp.Result)
	}

	_ = clientToServerW.Close()
	if _, err := ReadFrame(clientReader); !errors.Is(err, io.EOF) {
		t.Errorf("expected EOF after single ping response (no extra notification replies), got err=%v", err)
	}
	if err := <-serveDone; err != nil {
		t.Errorf("Serve: %v", err)
	}
}

type trackingMarshaler struct {
	marshaled *atomic.Bool
}

func (m trackingMarshaler) MarshalJSON() ([]byte, error) {
	m.marshaled.Store(true)
	return []byte(`{"heavy":"payload"}`), nil
}

func TestConnCancelledRequestSkipsMarshaling(t *testing.T) {
	clientToServerR, clientToServerW := io.Pipe()
	serverToClientR, serverToClientW := io.Pipe()

	var marshaled atomic.Bool
	started := make(chan struct{})

	handler := HandlerFunc(func(ctx context.Context, req *RequestMessage) (any, error) {
		close(started)
		// Wait until cancelled, then deliberately return a non-nil result with nil error
		// (simulating a handler that did not check ctx before returning).
		<-ctx.Done()
		return trackingMarshaler{marshaled: &marshaled}, nil
	})

	conn := NewConn(clientToServerR, serverToClientW, handler)
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- conn.Serve(t.Context())
		_ = serverToClientW.Close()
	}()

	writeMsg := func(v any) {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		if err := WriteFrame(clientToServerW, b); err != nil {
			t.Fatalf("WriteFrame: %v", err)
		}
	}

	writeMsg(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "textDocument/completion"})
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for handler start")
	}

	writeMsg(map[string]any{
		"jsonrpc": "2.0",
		"method":  "$/cancelRequest",
		"params":  map[string]any{"id": 1},
	})

	clientReader := bufio.NewReader(serverToClientR)
	frame, err := ReadFrame(clientReader)
	if err != nil {
		t.Fatalf("ReadFrame: %v", err)
	}
	var resp Message
	if err := json.Unmarshal(frame, &resp); err != nil {
		t.Fatalf("Unmarshal resp: %v", err)
	}
	if resp.Error == nil || resp.Error.Code != CodeRequestCancelled {
		t.Fatalf("expected CodeRequestCancelled (%d), got %+v", CodeRequestCancelled, resp)
	}
	if marshaled.Load() {
		t.Fatal("expected cancelled response result NOT to be marshaled")
	}

	_ = clientToServerW.Close()
	if err := <-serveDone; err != nil {
		t.Errorf("Serve: %v", err)
	}
}

func TestConnConcurrencyBoundAndQueuedCancellation(t *testing.T) {
	clientToServerR, clientToServerW := io.Pipe()
	serverToClientR, serverToClientW := io.Pipe()

	var (
		active    atomic.Int32
		maxActive atomic.Int32
		entered3  atomic.Bool
	)
	slotFilled := make(chan struct{}, 2)
	release := make(chan struct{})

	handler := HandlerFunc(func(ctx context.Context, req *RequestMessage) (any, error) {
		if CanonicalID(req.ID) == "3" {
			entered3.Store(true)
		}
		cur := active.Add(1)
		for {
			prev := maxActive.Load()
			if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer active.Add(-1)

		slotFilled <- struct{}{}
		select {
		case <-release:
			return "ok", nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})

	conn := NewConn(clientToServerR, serverToClientW, handler)
	if cap(conn.reqSem) != defaultMaxConcurrentRequests {
		t.Fatalf("expected default reqSem capacity %d, got %d", defaultMaxConcurrentRequests, cap(conn.reqSem))
	}
	// Narrow semaphore to 2 slots to deterministically verify queueing and cancellation.
	conn.reqSem = make(chan struct{}, 2)

	serveDone := make(chan error, 1)
	go func() {
		serveDone <- conn.Serve(t.Context())
		_ = serverToClientW.Close()
	}()

	writeMsg := func(v any) {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		if err := WriteFrame(clientToServerW, b); err != nil {
			t.Fatalf("WriteFrame: %v", err)
		}
	}

	// Fill both concurrency slots.
	writeMsg(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "slow"})
	writeMsg(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "slow"})
	for range 2 {
		select {
		case <-slotFilled:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for semaphore slots to fill")
		}
	}

	// Enqueue a 3rd request, then cancel it while slots 1 & 2 are still busy.
	writeMsg(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "slow"})
	writeMsg(map[string]any{
		"jsonrpc": "2.0",
		"method":  "$/cancelRequest",
		"params":  map[string]any{"id": 3},
	})

	clientReader := bufio.NewReader(serverToClientR)
	frame, err := ReadFrame(clientReader)
	if err != nil {
		t.Fatalf("ReadFrame(cancelled queued req): %v", err)
	}
	var resp3 Message
	if err := json.Unmarshal(frame, &resp3); err != nil {
		t.Fatalf("Unmarshal resp3: %v", err)
	}
	if CanonicalID(resp3.ID) != "3" || resp3.Error == nil || resp3.Error.Code != CodeRequestCancelled {
		t.Fatalf("expected queued request 3 to be cancelled immediately, got %+v", resp3)
	}
	if entered3.Load() {
		t.Fatal("queued request 3 must not enter handler while semaphore is full")
	}

	// Release slots 1 & 2 and verify both finish cleanly.
	close(release)
	gotIDs := make(map[string]bool)
	for range 2 {
		frame, err := ReadFrame(clientReader)
		if err != nil {
			t.Fatalf("ReadFrame(completed): %v", err)
		}
		var resp Message
		if err := json.Unmarshal(frame, &resp); err != nil {
			t.Fatalf("Unmarshal resp: %v", err)
		}
		if resp.Error != nil {
			t.Fatalf("unexpected error for %s: %+v", CanonicalID(resp.ID), resp.Error)
		}
		gotIDs[CanonicalID(resp.ID)] = true
	}
	if !gotIDs["1"] || !gotIDs["2"] {
		t.Fatalf("expected responses for ids 1 and 2, got %+v", gotIDs)
	}
	if got := maxActive.Load(); got > 2 {
		t.Fatalf("max concurrent handlers = %d, want <= 2", got)
	}

	_ = clientToServerW.Close()
	if err := <-serveDone; err != nil {
		t.Errorf("Serve: %v", err)
	}
}
