package protocol

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
)

// MaxMessageSize limits a single LSP Content-Length frame to prevent OOM on corrupt input.
const MaxMessageSize = 64 * 1024 * 1024 // 64 MiB

// defaultMaxConcurrentRequests caps concurrently executing LSP request handlers so
// rapid bursts (e.g. cancelled completions) cannot exhaust memory simultaneously.
const defaultMaxConcurrentRequests = 64

// Handler processes incoming LSP requests and notifications.
//
// For notifications (req.IsNotification() == true), Handle is invoked
// sequentially on the connection's read loop to preserve document-sync ordering,
// and its return values are ignored.
//
// For requests (req.IsNotification() == false), Handle is invoked concurrently
// in its own goroutine with a per-request cancellable context (`$/cancelRequest`),
// and the returned result or error is encoded as a JSON-RPC 2.0 response.
type Handler interface {
	Handle(ctx context.Context, req *RequestMessage) (any, error)
}

// HandlerFunc adapts a function to the Handler interface.
type HandlerFunc func(ctx context.Context, req *RequestMessage) (any, error)

// Handle calls f(ctx, req).
func (f HandlerFunc) Handle(ctx context.Context, req *RequestMessage) (any, error) {
	return f(ctx, req)
}

// Conn manages a bidirectional LSP JSON-RPC 2.0 connection over an io.Reader
// and io.Writer using standard Content-Length framing.
type Conn struct {
	r       *bufio.Reader
	w       *bufio.Writer
	handler Handler
	reqSem  chan struct{}

	writeMu sync.Mutex

	mu        sync.Mutex
	inflight  map[string]context.CancelFunc
	shutting  bool
	closed    bool
	serveStop context.CancelFunc

	wg sync.WaitGroup
}

// NewConn creates a new JSON-RPC connection backed by r and w.
func NewConn(r io.Reader, w io.Writer, handler Handler) *Conn {
	return &Conn{
		r:        bufio.NewReaderSize(r, 64*1024),
		w:        bufio.NewWriterSize(w, 64*1024),
		handler:  handler,
		reqSem:   make(chan struct{}, defaultMaxConcurrentRequests),
		inflight: make(map[string]context.CancelFunc),
	}
}

// ReadFrame reads one Content-Length framed JSON-RPC payload from r.
func ReadFrame(r *bufio.Reader) ([]byte, error) {
	contentLength := -1
	sawHeader := false

	for {
		line, err := r.ReadString('\n')
		if err != nil {
			if errors.Is(err, io.EOF) && !sawHeader && len(line) == 0 {
				return nil, io.EOF
			}
			return nil, fmt.Errorf("read header: %w", err)
		}

		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "" {
			if !sawHeader {
				// Ignore stray blank lines before headers.
				continue
			}
			break
		}

		sawHeader = true
		before, after, ok := strings.Cut(trimmed, ":")
		if !ok {
			return nil, fmt.Errorf("malformed LSP header line: %q", trimmed)
		}

		name := strings.TrimSpace(before)
		value := strings.TrimSpace(after)
		if strings.EqualFold(name, "Content-Length") {
			n, convErr := strconv.Atoi(value)
			if convErr != nil || n < 0 {
				return nil, fmt.Errorf("invalid Content-Length header: %q", value)
			}
			if n > MaxMessageSize {
				return nil, fmt.Errorf("Content-Length %d exceeds limit %d", n, MaxMessageSize)
			}
			contentLength = n
		}
	}

	if contentLength < 0 {
		return nil, errors.New("missing Content-Length header")
	}

	payload := make([]byte, contentLength)
	if _, err := io.ReadFull(r, payload); err != nil {
		return nil, fmt.Errorf("read body (%d bytes): %w", contentLength, err)
	}
	return payload, nil
}

// WriteFrame writes one Content-Length framed payload to w and flushes if w is a *bufio.Writer.
func WriteFrame(w io.Writer, payload []byte) error {
	header := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(payload))
	if _, err := io.WriteString(w, header); err != nil {
		return err
	}
	if _, err := w.Write(payload); err != nil {
		return err
	}
	if bw, ok := w.(*bufio.Writer); ok {
		return bw.Flush()
	}
	return nil
}

// CanonicalID normalizes a JSON-RPC request ID into a stable map key so
// numeric and string IDs match reliably during `$/cancelRequest`.
func CanonicalID(id json.RawMessage) string {
	trimmed := bytes.TrimSpace(id)
	if len(trimmed) == 0 {
		return ""
	}
	var compacted bytes.Buffer
	if err := json.Compact(&compacted, trimmed); err == nil {
		return compacted.String()
	}
	return string(trimmed)
}

// Notify sends a JSON-RPC 2.0 notification from the server to the client.
// It is safe for concurrent use by multiple goroutines.
func (c *Conn) Notify(method string, params any) error {
	msg := NotificationMessage{
		JSONRPC: JSONRPCVersion,
		Method:  method,
		Params:  params,
	}
	return c.writeJSON(msg)
}

// PublishDiagnostics is a convenience helper for `textDocument/publishDiagnostics`.
func (c *Conn) PublishDiagnostics(params PublishDiagnosticsParams) error {
	if params.Diagnostics == nil {
		params.Diagnostics = []Diagnostic{}
	}
	return c.Notify("textDocument/publishDiagnostics", params)
}

// LogMessage is a convenience helper for `window/logMessage`.
func (c *Conn) LogMessage(typ MessageType, message string) error {
	return c.Notify("window/logMessage", LogMessageParams{
		Type:    typ,
		Message: message,
	})
}

func (c *Conn) reply(id json.RawMessage, result any, respErr *ResponseError) error {
	msg := ResponseMessage{
		JSONRPC: JSONRPCVersion,
		ID:      id,
		Result:  result,
		Error:   respErr,
	}
	return c.writeJSON(msg)
}

func (c *Conn) writeJSON(v any) error {
	payload, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal jsonrpc message: %w", err)
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return WriteFrame(c.w, payload)
}

// CancelRequest cancels an in-flight request matching id, returning true if found.
func (c *Conn) CancelRequest(id json.RawMessage) bool {
	key := CanonicalID(id)
	if key == "" {
		return false
	}
	c.mu.Lock()
	cancel, ok := c.inflight[key]
	c.mu.Unlock()
	if ok && cancel != nil {
		cancel()
	}
	return ok
}

// Shutdown stops accepting new requests, cancels all in-flight requests, and
// waits for active handlers to finish or for ctx to expire.
// Callers must not invoke Shutdown from inside a request Handler (deadlock);
// return nil from the LSP `shutdown` request and call Stop() on `exit`.
func (c *Conn) Shutdown(ctx context.Context) error {
	c.mu.Lock()
	c.shutting = true
	stop := c.serveStop
	cancels := make([]context.CancelFunc, 0, len(c.inflight))
	for _, fn := range c.inflight {
		cancels = append(cancels, fn)
	}
	c.mu.Unlock()

	if stop != nil {
		stop()
	}
	for _, fn := range cancels {
		fn()
	}

	done := make(chan struct{})
	go func() {
		c.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Stop signals the Serve loop to stop reading after the current frame.
func (c *Conn) Stop() {
	c.mu.Lock()
	c.closed = true
	stop := c.serveStop
	c.mu.Unlock()
	if stop != nil {
		stop()
	}
}

// Serve runs the main read/dispatch loop until EOF, ctx cancellation, or Stop().
// Before returning, Serve cancels remaining in-flight request contexts and waits
// for all spawned request goroutines to complete so no writes occur after return.
func (c *Conn) Serve(ctx context.Context) error {
	serveCtx, serveCancel := context.WithCancel(ctx)
	defer serveCancel()

	c.mu.Lock()
	c.serveStop = serveCancel
	alreadyStopped := c.closed || c.shutting
	c.mu.Unlock()
	if alreadyStopped {
		return nil
	}

	defer func() {
		serveCancel()
		c.cancelAllInflight()
		c.wg.Wait()
	}()

	for {
		if serveCtx.Err() != nil {
			return nil
		}

		payload, err := ReadFrame(c.r)
		if err != nil {
			if errors.Is(err, io.EOF) || serveCtx.Err() != nil {
				return nil
			}
			return err
		}

		var req RequestMessage
		if err := json.Unmarshal(payload, &req); err != nil {
			_ = c.reply(json.RawMessage("null"), nil, NewError(CodeParseError, fmt.Sprintf("parse error: %v", err)))
			continue
		}

		if req.Method == "" {
			if !req.IsNotification() {
				_ = c.reply(req.ID, nil, NewError(CodeInvalidRequest, "missing method"))
			}
			continue
		}

		// Handle `$/cancelRequest` immediately on the read loop so cancellation
		// never queues behind other work.
		if req.Method == "$/cancelRequest" {
			var cancelParams CancelParams
			if err := json.Unmarshal(req.Params, &cancelParams); err == nil {
				c.CancelRequest(cancelParams.ID)
			}
			continue
		}

		// Notifications execute sequentially on the read loop to preserve
		// strict document-state ordering (didOpen -> didChange -> completion).
		if req.IsNotification() {
			if c.handler != nil {
				_, _ = c.handler.Handle(serveCtx, &req)
			}
			// If handler triggered Stop() (e.g. on `exit`), terminate loop cleanly.
			c.mu.Lock()
			stopped := c.closed
			c.mu.Unlock()
			if stopped {
				return nil
			}
			continue
		}

		// Requests execute concurrently with per-request cancellation contexts.
		c.dispatchRequest(serveCtx, &req)
	}
}

func (c *Conn) dispatchRequest(parentCtx context.Context, req *RequestMessage) {
	idKey := CanonicalID(req.ID)
	reqCtx, cancel := context.WithCancel(parentCtx)

	c.mu.Lock()
	if c.shutting {
		c.mu.Unlock()
		cancel()
		_ = c.reply(req.ID, nil, NewError(CodeInvalidRequest, "server is shutting down"))
		return
	}
	if idKey != "" {
		c.inflight[idKey] = cancel
	}
	c.wg.Add(1)
	c.mu.Unlock()

	reqCopy := *req
	go func() {
		defer c.wg.Done()
		defer func() {
			cancel()
			if idKey != "" {
				c.mu.Lock()
				delete(c.inflight, idKey)
				c.mu.Unlock()
			}
		}()

		if reqCtx.Err() != nil {
			_ = c.reply(reqCopy.ID, nil, NewError(CodeRequestCancelled, "request cancelled"))
			return
		}
		if c.reqSem != nil {
			select {
			case c.reqSem <- struct{}{}:
				defer func() { <-c.reqSem }()
			case <-reqCtx.Done():
				_ = c.reply(reqCopy.ID, nil, NewError(CodeRequestCancelled, "request cancelled"))
				return
			}
			if reqCtx.Err() != nil {
				_ = c.reply(reqCopy.ID, nil, NewError(CodeRequestCancelled, "request cancelled"))
				return
			}
		}

		if c.handler == nil {
			_ = c.reply(reqCopy.ID, nil, NewError(CodeMethodNotFound, fmt.Sprintf("no handler for %s", reqCopy.Method)))
			return
		}

		result, err := c.handler.Handle(reqCtx, &reqCopy)
		if err != nil {
			if rpcErr, ok := errors.AsType[*ResponseError](err); ok {
				_ = c.reply(reqCopy.ID, nil, rpcErr)
				return
			}
			if errors.Is(err, context.Canceled) || reqCtx.Err() != nil {
				_ = c.reply(reqCopy.ID, nil, NewError(CodeRequestCancelled, "request cancelled"))
				return
			}
			_ = c.reply(reqCopy.ID, nil, NewError(CodeInternalError, err.Error()))
			return
		}
		if reqCtx.Err() != nil {
			_ = c.reply(reqCopy.ID, nil, NewError(CodeRequestCancelled, "request cancelled"))
			return
		}

		_ = c.reply(reqCopy.ID, result, nil)
	}()
}

func (c *Conn) cancelAllInflight() {
	c.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(c.inflight))
	for _, fn := range c.inflight {
		cancels = append(cancels, fn)
	}
	c.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
}
