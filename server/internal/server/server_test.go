package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/au3check"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/protocol"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/workspace"
)

// lspTestHarness connects a real Server and protocol.Conn over in-memory io.Pipe()
// streams to exercise the full JSON-RPC 2.0 wire protocol end-to-end.
type lspTestHarness struct {
	t      *testing.T
	srv    *Server
	conn   *protocol.Conn
	c2sW   *io.PipeWriter
	s2cR   *io.PipeReader
	writeM sync.Mutex

	nextID atomic.Int64

	pendingMu sync.Mutex
	pending   map[string]chan protocol.Message

	diagMu     sync.Mutex
	diagQueues map[string][]protocol.PublishDiagnosticsParams
	diagNotify chan struct{}

	logMu     sync.Mutex
	logMsgs   []protocol.LogMessageParams
	logNotify chan struct{}

	serveDone chan error
	readDone  chan struct{}
	closed    bool
}

func newTestHarness(t *testing.T, opts Options) *lspTestHarness {
	t.Helper()

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()

	if opts.Version == "" {
		opts.Version = "0.1.0-test"
	}
	srv := New(opts)
	conn := protocol.NewConn(c2sR, s2cW, srv)
	srv.AttachConn(conn)

	h := &lspTestHarness{
		t:          t,
		srv:        srv,
		conn:       conn,
		c2sW:       c2sW,
		s2cR:       s2cR,
		pending:    make(map[string]chan protocol.Message),
		diagQueues: make(map[string][]protocol.PublishDiagnosticsParams),
		diagNotify: make(chan struct{}, 1),
		logNotify:  make(chan struct{}, 1),
		serveDone:  make(chan error, 1),
		readDone:   make(chan struct{}),
	}

	go func() {
		err := conn.Serve(context.Background())
		_ = s2cW.Close()
		h.serveDone <- err
	}()

	go h.readLoop()

	t.Cleanup(func() {
		h.closeClean()
	})

	return h
}

func (h *lspTestHarness) readLoop() {
	defer close(h.readDone)
	br := bufio.NewReader(h.s2cR)
	for {
		payload, err := protocol.ReadFrame(br)
		if err != nil {
			return
		}
		var msg protocol.Message
		if err := json.Unmarshal(payload, &msg); err != nil {
			continue
		}
		if msg.Method != "" && len(bytes.TrimSpace(msg.ID)) == 0 {
			switch msg.Method {
			case "textDocument/publishDiagnostics":
				var p protocol.PublishDiagnosticsParams
				if err := json.Unmarshal(msg.Params, &p); err == nil {
					ck := workspace.CanonicalURI(p.URI)
					h.diagMu.Lock()
					h.diagQueues[ck] = append(h.diagQueues[ck], p)
					h.diagMu.Unlock()
					select {
					case h.diagNotify <- struct{}{}:
					default:
					}
				}
			case "window/logMessage":
				var p protocol.LogMessageParams
				if err := json.Unmarshal(msg.Params, &p); err == nil {
					h.logMu.Lock()
					h.logMsgs = append(h.logMsgs, p)
					h.logMu.Unlock()
					select {
					case h.logNotify <- struct{}{}:
					default:
					}
				}
			}
			continue
		}

		idKey := protocol.CanonicalID(msg.ID)
		h.pendingMu.Lock()
		ch := h.pending[idKey]
		delete(h.pending, idKey)
		h.pendingMu.Unlock()
		if ch != nil {
			ch <- msg
		}
	}
}

func (h *lspTestHarness) sendRaw(v any) {
	h.t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		h.t.Fatalf("marshal jsonrpc message: %v", err)
	}
	h.writeM.Lock()
	err = protocol.WriteFrame(h.c2sW, data)
	h.writeM.Unlock()
	if err != nil {
		h.t.Fatalf("write jsonrpc frame: %v", err)
	}
}

func (h *lspTestHarness) call(method string, params any) protocol.Message {
	h.t.Helper()
	id := h.nextID.Add(1)
	rawID := json.RawMessage(fmt.Sprintf("%d", id))
	idKey := protocol.CanonicalID(rawID)

	ch := make(chan protocol.Message, 1)
	h.pendingMu.Lock()
	h.pending[idKey] = ch
	h.pendingMu.Unlock()

	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			h.t.Fatalf("marshal params for %s: %v", method, err)
		}
		rawParams = b
	}

	h.sendRaw(protocol.RequestMessage{
		JSONRPC: protocol.JSONRPCVersion,
		ID:      rawID,
		Method:  method,
		Params:  rawParams,
	})

	select {
	case resp := <-ch:
		return resp
	case <-time.After(5 * time.Second):
		h.t.Fatalf("timed out waiting for response to %s (id=%d)", method, id)
		return protocol.Message{}
	}
}

func (h *lspTestHarness) callOK(method string, params any, dst any) {
	h.t.Helper()
	resp := h.call(method, params)
	if resp.Error != nil {
		h.t.Fatalf("%s returned unexpected RPC error: %v", method, resp.Error)
	}
	if dst != nil && len(bytes.TrimSpace(resp.Result)) > 0 {
		if err := json.Unmarshal(resp.Result, dst); err != nil {
			h.t.Fatalf("unmarshal %s result (%s): %v", method, string(resp.Result), err)
		}
	}
}

func (h *lspTestHarness) notify(method string, params any) {
	h.t.Helper()
	h.sendRaw(protocol.NotificationMessage{
		JSONRPC: protocol.JSONRPCVersion,
		Method:  method,
		Params:  params,
	})
}

func (h *lspTestHarness) initialize(rootDir string, autoitOpts map[string]any) protocol.InitializeResult {
	h.t.Helper()
	var initOpts json.RawMessage
	if autoitOpts != nil {
		b, err := json.Marshal(map[string]any{"autoit": autoitOpts})
		if err != nil {
			h.t.Fatalf("marshal init options: %v", err)
		}
		initOpts = b
	}

	params := protocol.InitializeParams{
		InitializationOptions: initOpts,
	}
	if rootDir != "" {
		uri := workspace.PathToURI(rootDir)
		params.RootURI = uri
		params.WorkspaceFolders = []protocol.WorkspaceFolder{
			{URI: uri, Name: filepath.Base(rootDir)},
		}
	}

	var res protocol.InitializeResult
	h.callOK("initialize", params, &res)
	h.notify("initialized", struct{}{})
	return res
}

func (h *lspTestHarness) didOpen(uri protocol.DocumentURI, version int, text string) {
	h.t.Helper()
	h.notify("textDocument/didOpen", protocol.DidOpenTextDocumentParams{
		TextDocument: protocol.TextDocumentItem{
			URI:        uri,
			LanguageID: "autoit",
			Version:    version,
			Text:       text,
		},
	})
}

func (h *lspTestHarness) didChange(uri protocol.DocumentURI, version int, changes ...protocol.TextDocumentContentChangeEvent) {
	h.t.Helper()
	h.notify("textDocument/didChange", protocol.DidChangeTextDocumentParams{
		TextDocument: protocol.VersionedTextDocumentIdentifier{
			TextDocumentIdentifier: protocol.TextDocumentIdentifier{URI: uri},
			Version:                version,
		},
		ContentChanges: changes,
	})
}

func (h *lspTestHarness) didSave(uri protocol.DocumentURI, text *string) {
	h.t.Helper()
	h.notify("textDocument/didSave", protocol.DidSaveTextDocumentParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
		Text:         text,
	})
}

func (h *lspTestHarness) didClose(uri protocol.DocumentURI) {
	h.t.Helper()
	h.notify("textDocument/didClose", protocol.DidCloseTextDocumentParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
	})
}

func (h *lspTestHarness) waitDiagnostics(uri protocol.DocumentURI, timeout time.Duration, pred func(protocol.PublishDiagnosticsParams) bool) protocol.PublishDiagnosticsParams {
	h.t.Helper()
	wantCanon := workspace.CanonicalURI(uri)
	deadline := time.After(timeout)
	var last protocol.PublishDiagnosticsParams
	var sawAny bool

	for {
		h.diagMu.Lock()
		q := h.diagQueues[wantCanon]
		if len(q) > 0 {
			p := q[0]
			h.diagQueues[wantCanon] = q[1:]
			h.diagMu.Unlock()
			last = p
			sawAny = true
			if pred == nil || pred(p) {
				return p
			}
			continue
		}
		h.diagMu.Unlock()

		select {
		case <-h.diagNotify:
		case <-deadline:
			h.t.Fatalf("timed out waiting for matching diagnostics on %s (sawAny=%v, last=%+v)", uri, sawAny, last)
			return protocol.PublishDiagnosticsParams{}
		}
	}
}

func (h *lspTestHarness) waitLogMessage(timeout time.Duration, pred func(protocol.LogMessageParams) bool) protocol.LogMessageParams {
	h.t.Helper()
	deadline := time.After(timeout)
	for {
		h.logMu.Lock()
		for _, m := range h.logMsgs {
			if pred == nil || pred(m) {
				h.logMu.Unlock()
				return m
			}
		}
		snapshot := append([]protocol.LogMessageParams(nil), h.logMsgs...)
		h.logMu.Unlock()

		select {
		case <-h.logNotify:
		case <-deadline:
			h.t.Fatalf("timed out waiting for matching window/logMessage (received=%+v)", snapshot)
			return protocol.LogMessageParams{}
		}
	}
}

func (h *lspTestHarness) allLogMessages() []protocol.LogMessageParams {
	h.logMu.Lock()
	defer h.logMu.Unlock()
	return append([]protocol.LogMessageParams(nil), h.logMsgs...)
}

func (h *lspTestHarness) closeClean() {
	if h.closed {
		return
	}
	h.closed = true

	// Gracefully shut down if not already stopped.
	select {
	case <-h.serveDone:
		_ = h.c2sW.Close()
		_ = h.s2cR.Close()
		<-h.readDone
		h.srv.Close()
		return
	default:
	}

	_ = h.call("shutdown", nil)
	h.notify("exit", nil)
	_ = h.c2sW.Close()

	select {
	case err := <-h.serveDone:
		if err != nil {
			h.t.Errorf("Serve returned error on clean shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		h.t.Errorf("timed out waiting for Serve to finish after shutdown+exit")
	}

	_ = h.s2cR.Close()
	<-h.readDone
	h.srv.Close()
}

func writeTestFile(t *testing.T, path, content string) protocol.DocumentURI {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return workspace.PathToURI(path)
}

func posOf(t *testing.T, src, needle string) protocol.Position {
	t.Helper()
	idx := strings.Index(src, needle)
	if idx < 0 {
		t.Fatalf("needle %q not found in source:\n%s", needle, src)
	}
	return offsetToPos(src, idx)
}

func posAfter(t *testing.T, src, needle string) protocol.Position {
	t.Helper()
	idx := strings.Index(src, needle)
	if idx < 0 {
		t.Fatalf("needle %q not found in source:\n%s", needle, src)
	}
	return offsetToPos(src, idx+len(needle))
}

func offsetToPos(src string, offset int) protocol.Position {
	line := 0
	col := 0
	for i := 0; i < offset && i < len(src); i++ {
		if src[i] == '\n' {
			line++
			col = 0
		} else if src[i] != '\r' {
			col++
		}
	}
	return protocol.Position{Line: line, Character: col}
}

func TestInitializeCapabilitiesAndExitCodes(t *testing.T) {
	t.Run("clean shutdown then exit returns code 0", func(t *testing.T) {
		h := newTestHarness(t, Options{Version: "1.2.3"})
		res := h.initialize("", map[string]any{
			"enableDiagnostics": false,
			"workspace": map[string]any{
				"enableBackgroundIndex": false,
			},
		})

		if res.ServerInfo == nil || res.ServerInfo.Name != "autoit-lsp" || res.ServerInfo.Version != "1.2.3" {
			t.Fatalf("unexpected ServerInfo: %+v", res.ServerInfo)
		}
		caps := res.Capabilities
		if caps.TextDocumentSync == nil || !caps.TextDocumentSync.OpenClose ||
			caps.TextDocumentSync.Change != protocol.SyncIncremental ||
			caps.TextDocumentSync.Save == nil || !caps.TextDocumentSync.Save.IncludeText {
			t.Fatalf("unexpected TextDocumentSync capabilities: %+v", caps.TextDocumentSync)
		}
		if caps.CompletionProvider == nil || len(caps.CompletionProvider.TriggerCharacters) != 4 {
			t.Fatalf("unexpected CompletionProvider: %+v", caps.CompletionProvider)
		}
		if !caps.HoverProvider || !caps.DefinitionProvider || !caps.ReferencesProvider ||
			!caps.DocumentSymbolProvider || !caps.WorkspaceSymbolProvider || !caps.FoldingRangeProvider {
			t.Fatalf("missing required boolean capabilities: %+v", caps)
		}
		if caps.SignatureHelpProvider == nil || len(caps.SignatureHelpProvider.TriggerCharacters) < 2 {
			t.Fatalf("unexpected SignatureHelpProvider: %+v", caps.SignatureHelpProvider)
		}
		if caps.DocumentLinkProvider == nil {
			t.Fatalf("expected non-nil DocumentLinkProvider")
		}
		renameMap, ok := caps.RenameProvider.(map[string]any)
		if !ok || renameMap["prepareProvider"] != true {
			t.Fatalf("expected RenameProvider with prepareProvider=true, got %#v", caps.RenameProvider)
		}

		// Explicitly run shutdown + exit and verify exit code 0.
		h.callOK("shutdown", nil, nil)
		h.notify("exit", nil)
		_ = h.c2sW.Close()

		select {
		case err := <-h.serveDone:
			if err != nil {
				t.Fatalf("Serve returned error: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Serve did not terminate after shutdown+exit")
		}
		if got := h.srv.ExitCode(); got != 0 {
			t.Fatalf("expected ExitCode 0 after shutdown+exit, got %d", got)
		}
		h.closed = true
		_ = h.s2cR.Close()
		<-h.readDone
	})

	t.Run("exit without shutdown returns code 1", func(t *testing.T) {
		h := newTestHarness(t, Options{})
		h.initialize("", map[string]any{"enableDiagnostics": false})
		h.notify("exit", nil)
		_ = h.c2sW.Close()

		select {
		case err := <-h.serveDone:
			if err != nil {
				t.Fatalf("Serve returned error: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Serve did not terminate after exit")
		}
		if got := h.srv.ExitCode(); got != 1 {
			t.Fatalf("expected ExitCode 1 when exit sent without shutdown, got %d", got)
		}
		h.closed = true
		_ = h.s2cR.Close()
		<-h.readDone
	})
}

func TestHoverBuiltinAndUserUDF(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "helper.au3"), "; helper\nGlobal Const $gHelperVer = 1\n")

	mainSrc := strings.Join([]string{
		`#include "helper.au3"`,
		`Global Const $gTimeout = 5000`,
		`Global $gCfg[]`,
		`$gCfg.host = "localhost"`,
		`$gCfg["port"] = 8080`,
		`; Computes the sum of two values.`,
		`Func MyAdd($a, ByRef $b = 1)`,
		`    Return $a + $b`,
		`EndFunc`,
		`MsgBox($MB_OK, "Hi", @CRLF & MyAdd(1, 2) & $gTimeout & $gCfg.host)`,
	}, "\n") + "\n"
	mainURI := writeTestFile(t, filepath.Join(dir, "main.au3"), mainSrc)

	h := newTestHarness(t, Options{})
	h.initialize(dir, map[string]any{
		"enableDiagnostics": false,
		"workspace":         map[string]any{"enableBackgroundIndex": false},
	})
	h.didOpen(mainURI, 1, mainSrc)

	// 1. Built-in function hover (`MsgBox`)
	var hov protocol.Hover
	h.callOK("textDocument/hover", protocol.HoverParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: mainURI},
		Position:     posOf(t, mainSrc, "MsgBox"),
	}, &hov)
	if !strings.Contains(hov.Contents.Value, "MsgBox") {
		t.Fatalf("expected MsgBox hover docs, got: %q", hov.Contents.Value)
	}

	// 2. Built-in macro hover (`@CRLF`)
	hov = protocol.Hover{}
	h.callOK("textDocument/hover", protocol.HoverParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: mainURI},
		Position:     posOf(t, mainSrc, "@CRLF"),
	}, &hov)
	if hov.Contents.Value == "" {
		t.Fatalf("expected @CRLF hover content, got empty")
	}

	// 3. Built-in constant hover (`$MB_OK`)
	hov = protocol.Hover{}
	h.callOK("textDocument/hover", protocol.HoverParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: mainURI},
		Position:     posOf(t, mainSrc, "$MB_OK"),
	}, &hov)
	if !strings.Contains(hov.Contents.Value, "MsgBoxConstants.au3") {
		t.Fatalf("expected $MB_OK hover to mention MsgBoxConstants.au3, got: %q", hov.Contents.Value)
	}

	// 4. User UDF hover (`MyAdd`) -> signature + doc comment + filename
	hov = protocol.Hover{}
	h.callOK("textDocument/hover", protocol.HoverParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: mainURI},
		Position:     posOf(t, mainSrc, "MyAdd(1"),
	}, &hov)
	if !strings.Contains(hov.Contents.Value, "Func MyAdd($a, ByRef $b = 1)") ||
		!strings.Contains(hov.Contents.Value, "Computes the sum of two values.") ||
		!strings.Contains(hov.Contents.Value, "main.au3") {
		t.Fatalf("unexpected MyAdd hover markdown:\n%s", hov.Contents.Value)
	}

	// 5. User Global Const variable hover (`$gTimeout`)
	hov = protocol.Hover{}
	h.callOK("textDocument/hover", protocol.HoverParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: mainURI},
		Position:     posOf(t, mainSrc, "$gTimeout &"),
	}, &hov)
	if !strings.Contains(hov.Contents.Value, "Global Const") || !strings.Contains(hov.Contents.Value, "$gTimeout") {
		t.Fatalf("unexpected $gTimeout hover:\n%s", hov.Contents.Value)
	}

	// 6. User Map variable hover (`$gCfg`) -> shows Map keys
	hov = protocol.Hover{}
	h.callOK("textDocument/hover", protocol.HoverParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: mainURI},
		Position:     posOf(t, mainSrc, "$gCfg.host)"),
	}, &hov)
	if !strings.Contains(hov.Contents.Value, "host") || !strings.Contains(hov.Contents.Value, "port") {
		t.Fatalf("expected Map keys in $gCfg hover, got:\n%s", hov.Contents.Value)
	}

	// 7. `#include` hover -> shows resolved path
	hov = protocol.Hover{}
	h.callOK("textDocument/hover", protocol.HoverParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: mainURI},
		Position:     posOf(t, mainSrc, "helper.au3"),
	}, &hov)
	if !strings.Contains(hov.Contents.Value, "Resolved:") || !strings.Contains(hov.Contents.Value, "helper.au3") {
		t.Fatalf("expected resolved include path in hover, got:\n%s", hov.Contents.Value)
	}
}

func TestCompletionMapKeysAndAutoInsertInclude(t *testing.T) {
	dir := t.TempDir()
	src := strings.Join([]string{
		`#include-once`,
		`#include <File.au3>`,
		``,
		`Func TestComp($pArg)`,
		`    Local $mUser[]`,
		`    $mUser.name = "Alice"`,
		`    $mUser["email"] = "a@b.c"`,
		`    $mUser.`,
		`    _ArrayDis`,
		`    $MB_O`,
		`    @CR`,
		`    #inc`,
		`EndFunc`,
	}, "\n") + "\n"
	uri := writeTestFile(t, filepath.Join(dir, "comp.au3"), src)

	h := newTestHarness(t, Options{})
	h.initialize(dir, map[string]any{
		"enableDiagnostics": false,
		"workspace":         map[string]any{"enableBackgroundIndex": false},
		"completion":        map[string]any{"autoInsertInclude": true},
	})
	h.didOpen(uri, 1, src)

	// 1. `$mUser.` Map key completion
	var list protocol.CompletionList
	h.callOK("textDocument/completion", protocol.CompletionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
		Position:     posAfter(t, src, "\"a@b.c\"\n    $mUser."),
		Context: &protocol.CompletionContext{
			TriggerKind:      protocol.CompletionTriggerCharacter,
			TriggerCharacter: ".",
		},
	}, &list)

	foundName, foundEmail := false, false
	for _, it := range list.Items {
		if it.Kind != protocol.CompletionKindProperty {
			t.Fatalf("expected CompletionKindProperty for map key %q, got %d", it.Label, it.Kind)
		}
		if it.Label == "name" {
			foundName = true
		}
		if it.Label == "email" {
			foundEmail = true
		}
	}
	if !foundName || !foundEmail {
		t.Fatalf("expected map keys 'name' and 'email', got items: %+v", list.Items)
	}

	// 2. General completion: `_ArrayDisplay` should attach AdditionalTextEdits inserting `#include <Array.au3>\n` at line 2
	list = protocol.CompletionList{}
	h.callOK("textDocument/completion", protocol.CompletionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
		Position:     posAfter(t, src, "_ArrayDis"),
	}, &list)

	var arrayItem *protocol.CompletionItem
	for i := range list.Items {
		if list.Items[i].Label == "_ArrayDisplay" {
			arrayItem = &list.Items[i]
			break
		}
	}
	if arrayItem == nil {
		t.Fatalf("expected _ArrayDisplay in general completion items")
	}
	if len(arrayItem.AdditionalTextEdits) != 1 {
		t.Fatalf("expected 1 AdditionalTextEdit for _ArrayDisplay, got %+v", arrayItem.AdditionalTextEdits)
	}
	edit := arrayItem.AdditionalTextEdits[0]
	if edit.NewText != "#include <Array.au3>\n" || edit.Range.Start.Line != 2 || edit.Range.Start.Character != 0 {
		t.Fatalf("unexpected autoInsertInclude edit: %+v", edit)
	}

	// 3. `$` prefix completion: scoped param + local + builtin `$MB_OK` with autoInsertInclude
	list = protocol.CompletionList{}
	h.callOK("textDocument/completion", protocol.CompletionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
		Position:     posAfter(t, src, "$MB_O"),
		Context: &protocol.CompletionContext{
			TriggerKind:      protocol.CompletionTriggerCharacter,
			TriggerCharacter: "$",
		},
	}, &list)

	var mbOK *protocol.CompletionItem
	foundParam, foundLocal := false, false
	for i := range list.Items {
		switch list.Items[i].Label {
		case "$pArg":
			foundParam = true
		case "$mUser":
			foundLocal = true
		case "$MB_OK":
			mbOK = &list.Items[i]
		}
	}
	if !foundParam || !foundLocal || mbOK == nil {
		t.Fatalf("expected $pArg, $mUser, and $MB_OK in $ completions (param=%v local=%v mbOK=%v)", foundParam, foundLocal, mbOK != nil)
	}
	if len(mbOK.AdditionalTextEdits) != 1 || mbOK.AdditionalTextEdits[0].NewText != "#include <MsgBoxConstants.au3>\n" {
		t.Fatalf("expected autoInsertInclude for $MB_OK, got %+v", mbOK.AdditionalTextEdits)
	}

	// 4. `@` macro completion and `#` directive completion
	list = protocol.CompletionList{}
	h.callOK("textDocument/completion", protocol.CompletionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
		Position:     posAfter(t, src, "@CR"),
	}, &list)
	foundMacro := false
	for _, it := range list.Items {
		if it.Label == "@CRLF" {
			foundMacro = true
			break
		}
	}
	if !foundMacro {
		t.Fatalf("expected @CRLF in macro completions")
	}

	list = protocol.CompletionList{}
	h.callOK("textDocument/completion", protocol.CompletionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
		Position:     posAfter(t, src, "#inc"),
	}, &list)
	foundDirective := false
	for _, it := range list.Items {
		if it.Label == "#include" {
			foundDirective = true
			break
		}
	}
	if !foundDirective {
		t.Fatalf("expected #include in directive completions")
	}

	// 5. Case-insensitive dedup: once `#include <array.au3>` is added, _ArrayDisplay has NO AdditionalTextEdits
	srcWithArray := strings.Replace(src, "#include <File.au3>\n", "#include <File.au3>\n#include <array.au3>\n", 1)
	h.didChange(uri, 2, protocol.TextDocumentContentChangeEvent{Text: srcWithArray})

	list = protocol.CompletionList{}
	h.callOK("textDocument/completion", protocol.CompletionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
		Position:     posAfter(t, srcWithArray, "_ArrayDis"),
	}, &list)

	arrayItem = nil
	for i := range list.Items {
		if list.Items[i].Label == "_ArrayDisplay" {
			arrayItem = &list.Items[i]
			break
		}
	}
	if arrayItem == nil {
		t.Fatalf("expected _ArrayDisplay after adding include")
	}
	if len(arrayItem.AdditionalTextEdits) != 0 {
		t.Fatalf("expected 0 AdditionalTextEdits when Array.au3 already included, got %+v", arrayItem.AdditionalTextEdits)
	}
}

func TestSignatureHelpNestedAndContinuation(t *testing.T) {
	dir := t.TempDir()
	src := strings.Join([]string{
		`; Adds three numbers.`,
		`Func OuterFunc($first, $second, $third = 0)`,
		`    Return $first + $second + $third`,
		`EndFunc`,
		``,
		`Func InnerFunc($x, $y)`,
		`    Return $x + $y`,
		`EndFunc`,
		``,
		`OuterFunc(InnerFunc(1, 2), _`,
		`    3, 4, 5)`,
		`MsgBox(0, "Title", "Body")`,
	}, "\n") + "\n"
	uri := writeTestFile(t, filepath.Join(dir, "sig.au3"), src)

	h := newTestHarness(t, Options{})
	h.initialize(dir, map[string]any{
		"enableDiagnostics": false,
		"workspace":         map[string]any{"enableBackgroundIndex": false},
	})
	h.didOpen(uri, 1, src)

	// 1. Nested inner call: `InnerFunc(1, |2)` -> InnerFunc, activeParameter = 1
	var sig protocol.SignatureHelp
	h.callOK("textDocument/signatureHelp", protocol.SignatureHelpParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
		Position:     posAfter(t, src, "InnerFunc(1, "),
	}, &sig)
	if len(sig.Signatures) != 1 || !strings.HasPrefix(sig.Signatures[0].Label, "InnerFunc(") || sig.ActiveParameter != 1 {
		t.Fatalf("unexpected inner signature help: %+v", sig)
	}

	// 2. Across `_` line continuation: on second line before `3` -> OuterFunc, activeParameter = 1
	sig = protocol.SignatureHelp{}
	h.callOK("textDocument/signatureHelp", protocol.SignatureHelpParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
		Position:     posOf(t, src, "3, 4, 5)"),
	}, &sig)
	if len(sig.Signatures) != 1 || !strings.HasPrefix(sig.Signatures[0].Label, "OuterFunc(") || sig.ActiveParameter != 1 {
		t.Fatalf("unexpected continuation signature help: %+v", sig)
	}

	// 3. Overflow parameter clamping: 4th arg `5` in 3-param OuterFunc -> clamped to 2
	sig = protocol.SignatureHelp{}
	h.callOK("textDocument/signatureHelp", protocol.SignatureHelpParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
		Position:     posOf(t, src, "5)"),
	}, &sig)
	if len(sig.Signatures) != 1 || sig.ActiveParameter != 2 {
		t.Fatalf("expected ActiveParameter clamped to 2, got %+v", sig)
	}

	// 4. Built-in function signature help (`MsgBox`)
	sig = protocol.SignatureHelp{}
	h.callOK("textDocument/signatureHelp", protocol.SignatureHelpParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
		Position:     posOf(t, src, `"Body")`),
	}, &sig)
	if len(sig.Signatures) != 1 || !strings.Contains(sig.Signatures[0].Label, "MsgBox") || sig.ActiveParameter != 2 {
		t.Fatalf("unexpected MsgBox signature help: %+v", sig)
	}
}

func TestDefinitionSameFileIncludeDownwardAndSibling(t *testing.T) {
	dir := t.TempDir()

	mainSrc := "#include \"shared.au3\"\n#include \"consumer.au3\"\n"
	sharedSrc := strings.Join([]string{
		`Global $gSharedCfg = 42`,
		`Func SharedHelper($v)`,
		`    Return $v + $gSharedCfg`,
		`EndFunc`,
	}, "\n") + "\n"
	consumerSrc := strings.Join([]string{
		`Func RunConsumer()`,
		`    Local $gLocal = 10`,
		`    Return SharedHelper($gSharedCfg + $gLocal)`,
		`EndFunc`,
	}, "\n") + "\n"
	leafSrc := strings.Join([]string{
		`#include "shared.au3"`,
		`Func RunLeaf()`,
		`    Return SharedHelper(99)`,
		`EndFunc`,
	}, "\n") + "\n"

	mainURI := writeTestFile(t, filepath.Join(dir, "main.au3"), mainSrc)
	sharedURI := writeTestFile(t, filepath.Join(dir, "shared.au3"), sharedSrc)
	consumerURI := writeTestFile(t, filepath.Join(dir, "consumer.au3"), consumerSrc)
	leafURI := writeTestFile(t, filepath.Join(dir, "leaf.au3"), leafSrc)

	h := newTestHarness(t, Options{})
	h.initialize(dir, map[string]any{
		"enableDiagnostics": false,
		// Disable workspace fallback to prove sibling resolution goes through main.au3's include graph!
		"definition": map[string]any{"fallbackToWorkspace": false},
		"workspace":  map[string]any{"enableBackgroundIndex": true},
	})

	// Wait until background scan has indexed main.au3 + shared.au3.
	deadline := time.Now().Add(5 * time.Second)
	for {
		var syms []protocol.SymbolInformation
		h.callOK("workspace/symbol", protocol.WorkspaceSymbolParams{Query: "SharedHelper"}, &syms)
		if len(syms) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("background workspace scan did not index SharedHelper in time")
		}
		time.Sleep(15 * time.Millisecond)
	}

	h.didOpen(mainURI, 1, mainSrc)
	h.didOpen(consumerURI, 1, consumerSrc)
	h.didOpen(leafURI, 1, leafSrc)

	// 1. Same-file local variable definition (`$gLocal`)
	var locs []protocol.Location
	h.callOK("textDocument/definition", protocol.DefinitionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: consumerURI},
		Position:     posOf(t, consumerSrc, "$gLocal)"),
	}, &locs)
	if len(locs) != 1 || workspace.CanonicalURI(locs[0].URI) != workspace.CanonicalURI(consumerURI) || locs[0].Range.Start.Line != 1 {
		t.Fatalf("unexpected same-file local var definition: %+v", locs)
	}

	// 2. `#include` path jump (`main.au3` -> `shared.au3` {0,0})
	locs = nil
	h.callOK("textDocument/definition", protocol.DefinitionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: mainURI},
		Position:     posOf(t, mainSrc, "shared.au3"),
	}, &locs)
	if len(locs) != 1 || workspace.CanonicalURI(locs[0].URI) != workspace.CanonicalURI(sharedURI) ||
		locs[0].Range.Start.Line != 0 || locs[0].Range.Start.Character != 0 {
		t.Fatalf("unexpected #include definition jump: %+v", locs)
	}

	// 3. Downward include definition (`leaf.au3` -> `shared.au3`)
	locs = nil
	h.callOK("textDocument/definition", protocol.DefinitionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: leafURI},
		Position:     posOf(t, leafSrc, "SharedHelper"),
	}, &locs)
	if len(locs) != 1 || workspace.CanonicalURI(locs[0].URI) != workspace.CanonicalURI(sharedURI) || locs[0].Range.Start.Line != 1 {
		t.Fatalf("unexpected downward include definition: %+v", locs)
	}

	// 4. Sibling module function definition (`consumer.au3` -> `shared.au3` via `main.au3`!)
	locs = nil
	h.callOK("textDocument/definition", protocol.DefinitionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: consumerURI},
		Position:     posOf(t, consumerSrc, "SharedHelper"),
	}, &locs)
	if len(locs) != 1 || workspace.CanonicalURI(locs[0].URI) != workspace.CanonicalURI(sharedURI) || locs[0].Range.Start.Line != 1 {
		t.Fatalf("expected sibling function definition in shared.au3, got: %+v", locs)
	}

	// 5. Sibling module global variable definition (`consumer.au3` -> `$gSharedCfg` in `shared.au3`!)
	locs = nil
	h.callOK("textDocument/definition", protocol.DefinitionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: consumerURI},
		Position:     posOf(t, consumerSrc, "$gSharedCfg"),
	}, &locs)
	if len(locs) != 1 || workspace.CanonicalURI(locs[0].URI) != workspace.CanonicalURI(sharedURI) || locs[0].Range.Start.Line != 0 {
		t.Fatalf("expected sibling global var definition in shared.au3, got: %+v", locs)
	}
}

func TestReferencesSymbolsLinksFoldingAndRename(t *testing.T) {
	dir := t.TempDir()

	modSrc := strings.Join([]string{
		`#cs`,
		`Block comment`,
		`#ce`,
		`#Region Core Helpers`,
		`Global Const $gRate = 2`,
		`Global $gStore[]`,
		`$gStore.alpha = 1`,
		`$gStore["beta"] = 2`,
		``,
		`Func CalcVal($x)`,
		`    Local $tmp = $x * $gRate`,
		`    If $tmp > 0 Then`,
		`        Return $tmp`,
		`    EndIf`,
		`    Return 0`,
		`EndFunc`,
		``,
		`Func OtherFunc()`,
		`    Local $tmp = 99`,
		`    Return $tmp`,
		`EndFunc`,
		`#EndRegion`,
	}, "\n") + "\n"

	appSrc := strings.Join([]string{
		`#include "mod.au3"`,
		`; a comment`,
		`Local $res = CalcVal($gRate)`,
		`Local $res2 = CalcVal(5)`,
		`MsgBox(0, "hello", @CRLF)`,
	}, "\n") + "\n"

	modURI := writeTestFile(t, filepath.Join(dir, "mod.au3"), modSrc)
	appURI := writeTestFile(t, filepath.Join(dir, "app.au3"), appSrc)

	h := newTestHarness(t, Options{})
	h.initialize(dir, map[string]any{
		"enableDiagnostics": false,
		"workspace":         map[string]any{"enableBackgroundIndex": false},
	})
	h.didOpen(modURI, 1, modSrc)
	h.didOpen(appURI, 1, appSrc)

	// 1. References: local variable `$tmp` stays strictly inside `CalcVal` (does NOT include `OtherFunc`)
	var refs []protocol.Location
	h.callOK("textDocument/references", protocol.ReferenceParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: modURI},
		Position:     posOf(t, modSrc, "$tmp > 0"),
		Context:      protocol.ReferenceContext{IncludeDeclaration: true},
	}, &refs)
	if len(refs) != 3 {
		t.Fatalf("expected 3 scoped references (decl+2 uses) for $tmp in CalcVal, got %d: %+v", len(refs), refs)
	}
	for _, r := range refs {
		if r.Range.Start.Line > 15 {
			t.Fatalf("local $tmp reference leaked into OtherFunc: %+v", r)
		}
	}

	// 2. References: function `CalcVal` with includeDeclaration false vs true (zero duplicates)
	refs = nil
	h.callOK("textDocument/references", protocol.ReferenceParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: modURI},
		Position:     posOf(t, modSrc, "CalcVal($x)"),
		Context:      protocol.ReferenceContext{IncludeDeclaration: false},
	}, &refs)
	if len(refs) != 2 {
		t.Fatalf("expected 2 non-declaration references for CalcVal, got %d: %+v", len(refs), refs)
	}

	refs = nil
	h.callOK("textDocument/references", protocol.ReferenceParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: modURI},
		Position:     posOf(t, modSrc, "CalcVal($x)"),
		Context:      protocol.ReferenceContext{IncludeDeclaration: true},
	}, &refs)
	if len(refs) != 3 {
		t.Fatalf("expected 3 references (incl decl) for CalcVal, got %d: %+v", len(refs), refs)
	}

	// 3. DocumentSymbol: hierarchical Functions + Param/Local children + Global Const + Map keys + Region
	var docSyms []protocol.DocumentSymbol
	h.callOK("textDocument/documentSymbol", protocol.DocumentSymbolParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: modURI},
	}, &docSyms)

	var foundCalc, foundRate, foundStore, foundRegion bool
	for _, sym := range docSyms {
		switch sym.Name {
		case "CalcVal":
			foundCalc = true
			if sym.Kind != protocol.SymbolKindFunction || len(sym.Children) < 2 {
				t.Fatalf("expected CalcVal function with Param+Local children, got %+v", sym)
			}
		case "$gRate":
			foundRate = true
			if sym.Kind != protocol.SymbolKindConstant {
				t.Fatalf("expected $gRate SymbolKindConstant, got %d", sym.Kind)
			}
		case "$gStore":
			foundStore = true
			if len(sym.Children) != 2 {
				t.Fatalf("expected $gStore Map with 2 key children (alpha, beta), got %+v", sym.Children)
			}
		case "Core Helpers":
			foundRegion = true
			if sym.Kind != protocol.SymbolKindNamespace {
				t.Fatalf("expected region SymbolKindNamespace, got %d", sym.Kind)
			}
		}
	}
	if !foundCalc || !foundRate || !foundStore || !foundRegion {
		t.Fatalf("missing document symbols (calc=%v rate=%v store=%v region=%v): %+v",
			foundCalc, foundRate, foundStore, foundRegion, docSyms)
	}

	// 4. WorkspaceSymbol
	var wsSyms []protocol.SymbolInformation
	h.callOK("workspace/symbol", protocol.WorkspaceSymbolParams{Query: "Calc"}, &wsSyms)
	if len(wsSyms) == 0 || wsSyms[0].Name != "CalcVal" {
		t.Fatalf("expected CalcVal from workspace/symbol, got %+v", wsSyms)
	}

	// 5. DocumentLink on `app.au3`
	var links []protocol.DocumentLink
	h.callOK("textDocument/documentLink", protocol.DocumentLinkParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: appURI},
	}, &links)
	if len(links) != 1 || workspace.CanonicalURI(links[0].Target) != workspace.CanonicalURI(modURI) {
		t.Fatalf("expected 1 DocumentLink targeting mod.au3, got %+v", links)
	}

	// 6. FoldingRange on `mod.au3`
	var folds []protocol.FoldingRange
	h.callOK("textDocument/foldingRange", protocol.FoldingRangeParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: modURI},
	}, &folds)
	hasCommentFold, hasRegionFold, hasCodeFold := false, false, false
	for _, f := range folds {
		switch f.Kind {
		case protocol.FoldingKindComment:
			hasCommentFold = true
		case protocol.FoldingKindRegion:
			hasRegionFold = true
		case "":
			hasCodeFold = true
		}
	}
	if !hasCommentFold || !hasRegionFold || !hasCodeFold {
		t.Fatalf("expected comment, region, and code fold ranges, got %+v", folds)
	}

	// 7. PrepareRename rejects keywords, builtins, macros, comments, and strings
	rejectPositions := []struct {
		name string
		uri  protocol.DocumentURI
		pos  protocol.Position
	}{
		{"keyword Func", modURI, posOf(t, modSrc, "Func CalcVal")},
		{"builtin MsgBox", appURI, posOf(t, appSrc, "MsgBox")},
		{"macro @CRLF", appURI, posOf(t, appSrc, "@CRLF")},
		{"comment", appURI, posOf(t, appSrc, "a comment")},
		{"string", appURI, posOf(t, appSrc, "hello")},
	}
	for _, tc := range rejectPositions {
		resp := h.call("textDocument/prepareRename", protocol.PrepareRenameParams{
			TextDocument: protocol.TextDocumentIdentifier{URI: tc.uri},
			Position:     tc.pos,
		})
		if resp.Error != nil {
			t.Fatalf("prepareRename on %s returned unexpected error: %v", tc.name, resp.Error)
		}
		if strings.TrimSpace(string(resp.Result)) != "null" {
			t.Fatalf("expected null prepareRename result for %s, got %s", tc.name, string(resp.Result))
		}
	}

	// 8. PrepareRename + Rename on local variable `$tmp` (omitting '$' -> automatically preserved!)
	var prep protocol.PrepareRenameResult
	h.callOK("textDocument/prepareRename", protocol.PrepareRenameParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: modURI},
		Position:     posOf(t, modSrc, "$tmp > 0"),
	}, &prep)
	if prep.Placeholder != "$tmp" {
		t.Fatalf("expected prepareRename placeholder $tmp, got %+v", prep)
	}

	var edit protocol.WorkspaceEdit
	h.callOK("textDocument/rename", protocol.RenameParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: modURI},
		Position:     posOf(t, modSrc, "$tmp > 0"),
		NewName:      "localSum", // intentionally omit '$' to verify prefix preservation
	}, &edit)
	if len(edit.Changes) != 1 || len(edit.Changes[modURI]) != 3 {
		t.Fatalf("expected 3 scoped edits in mod.au3 only, got %+v", edit.Changes)
	}
	for _, te := range edit.Changes[modURI] {
		if te.NewText != "$localSum" {
			t.Fatalf("expected preserved '$' prefix '$localSum', got %q", te.NewText)
		}
		if te.Range.Start.Line > 15 {
			t.Fatalf("local rename leaked outside CalcVal: %+v", te)
		}
	}

	// 9. Rename user function `CalcVal` across both `mod.au3` and `app.au3`
	edit = protocol.WorkspaceEdit{}
	h.callOK("textDocument/rename", protocol.RenameParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: modURI},
		Position:     posOf(t, modSrc, "CalcVal($x)"),
		NewName:      "ComputeVal",
	}, &edit)
	if len(edit.Changes[modURI]) != 1 || len(edit.Changes[appURI]) != 2 {
		t.Fatalf("expected 1 edit in mod.au3 and 2 edits in app.au3, got %+v", edit.Changes)
	}
}

func TestDiagnosticsIncrementalMockAU3CheckReverseSaveAndClose(t *testing.T) {
	dir := t.TempDir()
	libPath := filepath.Join(dir, "lib.au3")
	mainPath := filepath.Join(dir, "main.au3")

	libClean := "Func LibFn()\n    Return 1\nEndFunc\n"
	mainClean := "#include \"lib.au3\"\nLocal $v = LibFn()\n"

	libURI := writeTestFile(t, libPath, libClean)
	mainURI := writeTestFile(t, mainPath, mainClean)

	type execRecord struct {
		args []string
		dir  string
	}
	var recMu sync.Mutex
	var records []execRecord

	mockExec := func(_ context.Context, _ string, args []string, workDir string) ([]byte, error) {
		recMu.Lock()
		records = append(records, execRecord{args: append([]string(nil), args...), dir: workDir})
		recMu.Unlock()

		if len(args) == 0 {
			return nil, nil
		}
		target := args[len(args)-1]
		data, err := os.ReadFile(target)
		if err != nil {
			return nil, err
		}
		content := string(data)

		var out strings.Builder
		exitCode := 0
		if strings.Contains(content, "$BROKEN") {
			fmt.Fprintf(&out, "\"%s\"(2,12) : error: $BROKEN: possibly used before declaration.\r\n", target)
			exitCode = 2
		}
		if strings.Contains(content, `#include "lib.au3"`) {
			if libBytes, err := os.ReadFile(libPath); err == nil && strings.Contains(string(libBytes), "LIB_WARN") {
				fmt.Fprintf(&out, "\"%s\"(1,6) : warning: lib warning triggered.\r\n", libPath)
				if exitCode == 0 {
					exitCode = 1
				}
			}
		}

		if exitCode != 0 {
			return []byte(out.String()), &au3check.ExitCodeError{Code: exitCode}
		}
		return []byte(out.String()), nil
	}

	h := newTestHarness(t, Options{ExecFunc: mockExec})
	h.initialize(dir, map[string]any{
		"checkPath":         "mock-au3check",
		"enableDiagnostics": true,
		"diagnostics": map[string]any{
			"onType":        true,
			"debounceMs":    30,
			"maxConcurrent": 2,
		},
		"workspace": map[string]any{
			"enableBackgroundIndex": false,
		},
	})

	// 1. didOpen `main.au3` -> runs on real file (`UseTempFile: false`) and publishes 0 diagnostics.
	h.didOpen(mainURI, 1, mainClean)
	p := h.waitDiagnostics(mainURI, 3*time.Second, func(d protocol.PublishDiagnosticsParams) bool {
		return len(d.Diagnostics) == 0
	})
	if len(p.Diagnostics) != 0 {
		t.Fatalf("expected 0 initial diagnostics, got %+v", p.Diagnostics)
	}

	recMu.Lock()
	if len(records) == 0 || workspace.CanonicalPath(records[0].args[len(records[0].args)-1]) != workspace.CanonicalPath(mainPath) {
		recMu.Unlock()
		t.Fatalf("expected didOpen on existing disk file to check real path %q, got %+v", mainPath, records)
	}
	recMu.Unlock()

	// 2. Incremental didChange replacing `LibFn()` with `$BROKEN` -> debounced temp-file check!
	startPos := posOf(t, mainClean, "LibFn()")
	endPos := posAfter(t, mainClean, "LibFn()")
	h.didChange(mainURI, 2, protocol.TextDocumentContentChangeEvent{
		Range: &protocol.Range{Start: startPos, End: endPos},
		Text:  "$BROKEN",
	})

	p = h.waitDiagnostics(mainURI, 3*time.Second, func(d protocol.PublishDiagnosticsParams) bool {
		return len(d.Diagnostics) == 1
	})
	if p.Diagnostics[0].Source != au3check.DiagnosticSource || !strings.Contains(p.Diagnostics[0].Message, "$BROKEN") {
		t.Fatalf("unexpected AU3Check diagnostic: %+v", p.Diagnostics[0])
	}

	// Verify the incremental check used a temp file + `-I <dir>` and remapped diagnostics back to mainURI.
	recMu.Lock()
	lastRec := records[len(records)-1]
	recMu.Unlock()
	if workspace.CanonicalPath(lastRec.args[len(lastRec.args)-1]) == workspace.CanonicalPath(mainPath) {
		t.Fatalf("expected on-type didChange to use temp file, got real path args: %v", lastRec.args)
	}
	hasOrigInclude := false
	for i := 0; i+1 < len(lastRec.args); i++ {
		if lastRec.args[i] == "-I" && workspace.CanonicalPath(lastRec.args[i+1]) == workspace.CanonicalPath(dir) {
			hasOrigInclude = true
			break
		}
	}
	if !hasOrigInclude {
		t.Fatalf("expected temp-file AU3Check invocation to include -I %q, got args: %v", dir, lastRec.args)
	}

	// 3. Open `lib.au3`, write warning marker to disk, send `didSave` -> must re-check open reverse-dependent `main.au3`!
	h.didOpen(libURI, 1, libClean)
	_ = h.waitDiagnostics(libURI, 3*time.Second, nil)

	libUpdated := "Func LibFn() ; LIB_WARN\n    Return 2\nEndFunc\n"
	writeTestFile(t, libPath, libUpdated)
	h.didSave(libURI, &libUpdated)

	// Expect `lib.au3` to receive the warning produced when `main.au3` is reverse-rechecked!
	p = h.waitDiagnostics(libURI, 3*time.Second, func(d protocol.PublishDiagnosticsParams) bool {
		for _, diag := range d.Diagnostics {
			if strings.Contains(diag.Message, "lib warning triggered") {
				return true
			}
		}
		return false
	})
	if p.Diagnostics[0].Severity != protocol.SeverityWarning {
		t.Fatalf("expected warning severity from reverse recheck, got %+v", p.Diagnostics[0])
	}

	// 4. `didClose` `main.au3` -> clears diagnostics owned by `main.au3` (both `main.au3` and the warning on `lib.au3`)!
	h.didClose(mainURI)
	p = h.waitDiagnostics(mainURI, 3*time.Second, func(d protocol.PublishDiagnosticsParams) bool {
		return len(d.Diagnostics) == 0
	})
	if len(p.Diagnostics) != 0 {
		t.Fatalf("expected empty diagnostics on didClose for main.au3, got %+v", p.Diagnostics)
	}
	p = h.waitDiagnostics(libURI, 3*time.Second, func(d protocol.PublishDiagnosticsParams) bool {
		return len(d.Diagnostics) == 0
	})
	if len(p.Diagnostics) != 0 {
		t.Fatalf("expected main.au3's owned warning on lib.au3 to be cleared on didClose, got %+v", p.Diagnostics)
	}

	// 5. `didChangeConfiguration` disabling `enableDiagnostics` clears diagnostics on open docs.
	broken2Path := filepath.Join(dir, "broken2.au3")
	broken2Src := "; header\nLocal $z = $BROKEN\n"
	broken2URI := writeTestFile(t, broken2Path, broken2Src)
	h.didOpen(broken2URI, 1, broken2Src)
	_ = h.waitDiagnostics(broken2URI, 3*time.Second, func(d protocol.PublishDiagnosticsParams) bool {
		return len(d.Diagnostics) == 1
	})

	h.notify("workspace/didChangeConfiguration", protocol.DidChangeConfigurationParams{
		Settings: json.RawMessage(`{"autoit":{"enableDiagnostics":false}}`),
	})
	p = h.waitDiagnostics(broken2URI, 3*time.Second, func(d protocol.PublishDiagnosticsParams) bool {
		return len(d.Diagnostics) == 0
	})
	if len(p.Diagnostics) != 0 {
		t.Fatalf("expected diagnostics cleared when enableDiagnostics=false, got %+v", p.Diagnostics)
	}
}

func TestDiagnosticsFallbackSyntaxErrorsWithoutCheckPath(t *testing.T) {
	// No ExecFunc and unavailable checkPath -> falls back cleanly to lightweight parser syntax errors
	// (using a guaranteed-nonexistent path so this test behaves identically even if AutoIt3 is installed).
	missingCheckPath := filepath.Join(t.TempDir(), "nonexistent-au3check.exe")
	h := newTestHarness(t, Options{})
	h.initialize("", map[string]any{
		"checkPath":         missingCheckPath,
		"enableDiagnostics": true,
		"diagnostics": map[string]any{
			"onType":     true,
			"debounceMs": 25,
		},
		"workspace": map[string]any{
			"enableBackgroundIndex": false,
		},
	})

	uri := "untitled:Untitled-1"
	broken := "Func UnclosedFunc()\n    Local $a = 1\n"
	h.didOpen(uri, 1, broken)

	p := h.waitDiagnostics(uri, 3*time.Second, func(d protocol.PublishDiagnosticsParams) bool {
		return len(d.Diagnostics) > 0
	})
	if p.Diagnostics[0].Source != syntaxDiagnosticSource {
		t.Fatalf("expected fallback syntax diagnostic source %q, got %+v", syntaxDiagnosticSource, p.Diagnostics[0])
	}

	// Fixing the unclosed Func clears the diagnostic.
	fixed := broken + "EndFunc\n"
	h.didChange(uri, 2, protocol.TextDocumentContentChangeEvent{Text: fixed})
	p = h.waitDiagnostics(uri, 3*time.Second, func(d protocol.PublishDiagnosticsParams) bool {
		return len(d.Diagnostics) == 0
	})
	if len(p.Diagnostics) != 0 {
		t.Fatalf("expected 0 diagnostics after fix, got %+v", p.Diagnostics)
	}

	// Re-introduce error then close -> didClose clears via OwnerTracker.
	h.didChange(uri, 3, protocol.TextDocumentContentChangeEvent{Text: broken})
	_ = h.waitDiagnostics(uri, 3*time.Second, func(d protocol.PublishDiagnosticsParams) bool {
		return len(d.Diagnostics) > 0
	})

	h.didClose(uri)
	p = h.waitDiagnostics(uri, 3*time.Second, func(d protocol.PublishDiagnosticsParams) bool {
		return len(d.Diagnostics) == 0
	})
	if len(p.Diagnostics) != 0 {
		t.Fatalf("expected 0 diagnostics after didClose, got %+v", p.Diagnostics)
	}
}

func TestVSCodeClientCompatibility(t *testing.T) {
	h := newTestHarness(t, Options{})

	// Initialize using Windows percent-encoded drive URI (`file:///c%3A/...`) like VS Code sends on Windows.
	winRootURI := "file:///c%3A/Users/Dev/AutoItProj"
	var initRes protocol.InitializeResult
	h.callOK("initialize", protocol.InitializeParams{
		RootURI: winRootURI,
		WorkspaceFolders: []protocol.WorkspaceFolder{
			{URI: winRootURI, Name: "AutoItProj"},
		},
		InitializationOptions: json.RawMessage(`{"autoit":{"enableDiagnostics":false,"workspace":{"enableBackgroundIndex":false},"includePaths":["C:\\CustomLib"]}}`),
	}, &initRes)
	h.notify("initialized", struct{}{})

	// Unknown / trace notifications from vscode-languageclient@9 must be silently ignored.
	h.notify("$/setTrace", map[string]any{"value": "verbose"})
	h.notify("custom/unknownNotification", map[string]any{"foo": "bar"})

	// Null, empty, and partial didChangeConfiguration payloads must not reset existing settings.
	h.notify("workspace/didChangeConfiguration", protocol.DidChangeConfigurationParams{
		Settings: json.RawMessage(`null`),
	})
	h.notify("workspace/didChangeConfiguration", protocol.DidChangeConfigurationParams{
		Settings: json.RawMessage(`{}`),
	})
	h.notify("workspace/didChangeConfiguration", protocol.DidChangeConfigurationParams{
		Settings: json.RawMessage(`{"autoit":{"lsp":{"logLevel":"debug"}}}`),
	})

	// Open with percent-encoded lowercase drive URI, query definition with canonical uppercase drive URI.
	openURI := "file:///c%3A/Users/Dev/AutoItProj/main.au3"
	queryURI := "file:///C:/Users/Dev/AutoItProj/main.au3"
	src := "Func WinHelper($v)\n    Return $v\nEndFunc\nWinHelper(1)\n"
	h.didOpen(openURI, 1, src)

	var locs []protocol.Location
	h.callOK("textDocument/definition", protocol.DefinitionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: queryURI},
		Position:     posOf(t, src, "WinHelper(1)"),
	}, &locs)
	if len(locs) != 1 || locs[0].Range.Start.Line != 0 {
		t.Fatalf("expected definition via Windows drive URI normalization, got %+v", locs)
	}

	// Verify partial config update preserved earlier includePaths and enableDiagnostics=false.
	cfg := h.srv.getSettings()
	if cfg.EnableDiagnostics {
		t.Fatalf("expected partial didChangeConfiguration to preserve EnableDiagnostics=false")
	}
	if len(cfg.IncludePaths) != 1 || cfg.IncludePaths[0] != `C:\CustomLib` {
		t.Fatalf("expected partial didChangeConfiguration to preserve IncludePaths, got %+v", cfg.IncludePaths)
	}
	if cfg.LSP.LogLevel != "debug" {
		t.Fatalf("expected partial didChangeConfiguration to apply logLevel=debug, got %q", cfg.LSP.LogLevel)
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type errWriter struct {
	err error
}

func (w errWriter) Write([]byte) (int, error) {
	return 0, w.err
}

func TestWindowLogMessageAndStderrSuppression(t *testing.T) {
	t.Run("connected without log file emits window/logMessage and writes nothing to stderr", func(t *testing.T) {
		var stderrBuf syncBuffer
		logger := log.New(&stderrBuf, "[autoit-lsp] ", log.LstdFlags)

		h := newTestHarness(t, Options{
			Version:   "0.2.1",
			Logger:    logger,
			LogToFile: false,
		})
		h.initialize("", map[string]any{
			"enableDiagnostics": false,
			"workspace":         map[string]any{"enableBackgroundIndex": false},
			"lsp":               map[string]any{"logLevel": "info"},
		})

		// Initialize emits an Info window/logMessage without redundant INFO tag or timestamp.
		initLog := h.waitLogMessage(3*time.Second, func(m protocol.LogMessageParams) bool {
			return strings.Contains(m.Message, "initialized autoit-lsp v0.2.1")
		})
		if initLog.Type != protocol.MessageTypeInfo {
			t.Fatalf("expected MessageTypeInfo (%d) for initialize log, got %d (%+v)", protocol.MessageTypeInfo, initLog.Type, initLog)
		}
		if strings.HasPrefix(initLog.Message, "INFO ") || strings.Contains(initLog.Message, "[autoit-lsp]") {
			t.Fatalf("expected clean window/logMessage without logger prefix/tag, got %q", initLog.Message)
		}

		// Debug is suppressed while logLevel is "info".
		h.srv.logDebug("suppressed debug line")

		// Switch logLevel to debug via didChangeConfiguration and emit all levels.
		h.notify("workspace/didChangeConfiguration", protocol.DidChangeConfigurationParams{
			Settings: json.RawMessage(`{"autoit":{"lsp":{"logLevel":"debug"}}}`),
		})
		cfgDebug := h.waitLogMessage(3*time.Second, func(m protocol.LogMessageParams) bool {
			return strings.Contains(m.Message, "configuration updated")
		})
		if cfgDebug.Type != protocol.MessageTypeDebug {
			t.Fatalf("expected MessageTypeDebug (%d) for config debug log, got %d (%+v)", protocol.MessageTypeDebug, cfgDebug.Type, cfgDebug)
		}

		h.srv.logError("sample error %d", 1)
		h.srv.logWarn("sample warn %d", 2)
		h.srv.logInfo("sample info %d", 3)
		h.srv.logDebug("sample debug %d", 4)

		cases := []struct {
			needle   string
			wantType protocol.MessageType
		}{
			{"sample error 1", protocol.MessageTypeError},
			{"sample warn 2", protocol.MessageTypeWarning},
			{"sample info 3", protocol.MessageTypeInfo},
			{"sample debug 4", protocol.MessageTypeDebug},
		}
		for _, tc := range cases {
			got := h.waitLogMessage(3*time.Second, func(m protocol.LogMessageParams) bool {
				return m.Message == tc.needle
			})
			if got.Type != tc.wantType {
				t.Fatalf("message %q: expected MessageType %d, got %d", tc.needle, tc.wantType, got.Type)
			}
		}

		// Verify suppressed debug message never appeared.
		for _, m := range h.allLogMessages() {
			if strings.Contains(m.Message, "suppressed debug line") {
				t.Fatalf("unexpected suppressed debug message in window/logMessage: %+v", m)
			}
		}

		// Shutdown also logs at Info level via window/logMessage.
		h.closeClean()
		shutLog := h.waitLogMessage(3*time.Second, func(m protocol.LogMessageParams) bool {
			return strings.Contains(m.Message, "shutdown requested")
		})
		if shutLog.Type != protocol.MessageTypeInfo {
			t.Fatalf("expected MessageTypeInfo (%d) for shutdown log, got %d", protocol.MessageTypeInfo, shutLog.Type)
		}

		if got := stderrBuf.String(); got != "" {
			t.Fatalf("expected ZERO bytes written to stderr logger while connected (LogToFile=false), got %q", got)
		}
	})

	t.Run("connected with LogToFile=true writes both file logger and window/logMessage", func(t *testing.T) {
		var fileBuf syncBuffer
		logger := log.New(&fileBuf, "[autoit-lsp] ", log.LstdFlags)

		h := newTestHarness(t, Options{
			Version:   "0.2.1",
			Logger:    logger,
			LogToFile: true,
		})
		h.initialize("", map[string]any{
			"enableDiagnostics": false,
			"workspace":         map[string]any{"enableBackgroundIndex": false},
			"lsp":               map[string]any{"logLevel": "debug"},
		})

		h.srv.logError("file-and-lsp error")
		h.srv.logWarn("file-and-lsp warn")
		h.srv.logInfo("file-and-lsp info")
		h.srv.logDebug("file-and-lsp debug")

		for _, tc := range []struct {
			msg      string
			wantType protocol.MessageType
			fileTag  string
		}{
			{"file-and-lsp error", protocol.MessageTypeError, "ERROR file-and-lsp error"},
			{"file-and-lsp warn", protocol.MessageTypeWarning, "WARN file-and-lsp warn"},
			{"file-and-lsp info", protocol.MessageTypeInfo, "INFO file-and-lsp info"},
			{"file-and-lsp debug", protocol.MessageTypeDebug, "DEBUG file-and-lsp debug"},
		} {
			got := h.waitLogMessage(3*time.Second, func(m protocol.LogMessageParams) bool {
				return m.Message == tc.msg
			})
			if got.Type != tc.wantType {
				t.Fatalf("message %q: expected MessageType %d, got %d", tc.msg, tc.wantType, got.Type)
			}
			if !strings.Contains(fileBuf.String(), tc.fileTag) {
				t.Fatalf("expected file logger to contain %q, got %q", tc.fileTag, fileBuf.String())
			}
		}
	})

	t.Run("detached server (conn == nil) falls back cleanly to logger", func(t *testing.T) {
		var fallbackBuf syncBuffer
		logger := log.New(&fallbackBuf, "[autoit-lsp] ", 0)

		srv := New(Options{
			Version:   "0.2.1",
			Logger:    logger,
			LogToFile: false,
		})
		defer srv.Close()

		srv.stateMu.Lock()
		srv.logLvl = logLevelDebug
		srv.stateMu.Unlock()

		srv.logError("detached error")
		srv.logWarn("detached warn")
		srv.logInfo("detached info")
		srv.logDebug("detached debug")

		out := fallbackBuf.String()
		for _, want := range []string{
			"ERROR detached error",
			"WARN detached warn",
			"INFO detached info",
			"DEBUG detached debug",
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("expected detached logger fallback to contain %q, got %q", want, out)
			}
		}
	})

	t.Run("broken LSP transport keeps INFO/WARN/DEBUG off stderr and preserves ERROR", func(t *testing.T) {
		var stderrBuf syncBuffer
		logger := log.New(&stderrBuf, "[autoit-lsp] ", 0)

		srv := New(Options{
			Version:   "0.2.1",
			Logger:    logger,
			LogToFile: false,
		})
		defer srv.Close()

		brokenConn := protocol.NewConn(bytes.NewReader(nil), errWriter{err: io.ErrClosedPipe}, srv)
		srv.AttachConn(brokenConn)

		srv.stateMu.Lock()
		srv.logLvl = logLevelDebug
		srv.stateMu.Unlock()

		srv.logInfo("lost info")
		srv.logWarn("lost warn")
		srv.logDebug("lost debug")
		if got := stderrBuf.String(); got != "" {
			t.Fatalf("expected INFO/WARN/DEBUG never to leak to stderr even on write failure, got %q", got)
		}

		srv.logError("critical transport failure")
		if got := stderrBuf.String(); !strings.Contains(got, "ERROR critical transport failure") {
			t.Fatalf("expected ERROR to fall back to stderr when window/logMessage fails, got %q", got)
		}
	})
}

func TestDiagGenCleanupAndDirectoryDeletion(t *testing.T) {
	dir := t.TempDir()
	fileA := filepath.Join(dir, "a.au3")
	srcA := "Local $x = 1\n"
	uriA := writeTestFile(t, fileA, srcA)
	ckA := workspace.CanonicalURI(uriA)

	h := newTestHarness(t, Options{
		ExecFunc: func(_ context.Context, _ string, _ []string, _ string) ([]byte, error) {
			return nil, nil
		},
	})
	h.initialize(dir, map[string]any{
		"checkPath":         "mock-au3check",
		"enableDiagnostics": true,
		"diagnostics":       map[string]any{"onType": true, "debounceMs": 20},
		"workspace":         map[string]any{"enableBackgroundIndex": false},
	})

	// 1. didOpen populates diagGen with gen1 > 0.
	h.didOpen(uriA, 1, srcA)
	_ = h.waitDiagnostics(uriA, 3*time.Second, nil)

	h.srv.diagMu.Lock()
	gen1 := h.srv.diagGen[ckA]
	h.srv.diagMu.Unlock()
	if gen1 == 0 {
		t.Fatalf("expected non-zero diagGen after didOpen")
	}

	// 2. didClose deletes diagGen and recentSaves entries so closed URIs never accumulate.
	h.didSave(uriA, &srcA)
	_ = h.waitDiagnostics(uriA, 3*time.Second, nil)
	h.didClose(uriA)
	// Synchronize through read loop via a harmless request.
	var syms []protocol.SymbolInformation
	h.callOK("workspace/symbol", protocol.WorkspaceSymbolParams{Query: "nope"}, &syms)

	h.srv.diagMu.Lock()
	diagGenLen := len(h.srv.diagGen)
	recentLen := len(h.srv.recentSaves)
	h.srv.diagMu.Unlock()
	if diagGenLen != 0 || recentLen != 0 {
		t.Fatalf("expected empty diagGen and recentSaves after didClose, got diagGen=%d recentSaves=%d", diagGenLen, recentLen)
	}

	// 3. Re-opening the same URI assigns a strictly higher monotonic generation (no collision with gen1).
	h.didOpen(uriA, 2, srcA)
	_ = h.waitDiagnostics(uriA, 3*time.Second, nil)

	h.srv.diagMu.Lock()
	gen2 := h.srv.diagGen[ckA]
	h.srv.diagMu.Unlock()
	if gen2 <= gen1 {
		t.Fatalf("expected monotonic diagGen on reopen: gen2=%d <= gen1=%d", gen2, gen1)
	}

	// 4. clearAllDiagnostics (enableDiagnostics=false) clears diagGen completely.
	h.notify("workspace/didChangeConfiguration", protocol.DidChangeConfigurationParams{
		Settings: json.RawMessage(`{"autoit":{"enableDiagnostics":false}}`),
	})
	h.callOK("workspace/symbol", protocol.WorkspaceSymbolParams{Query: "nope"}, &syms)

	h.srv.diagMu.Lock()
	diagGenLen = len(h.srv.diagGen)
	h.srv.diagMu.Unlock()
	if diagGenLen != 0 {
		t.Fatalf("expected diagGen cleared when enableDiagnostics=false, got len=%d", diagGenLen)
	}

	// 5. FileDeleted for a directory cleans all child URIs in diagGen while keeping siblings intact.
	subDir := filepath.Join(dir, "sub")
	child1CK := workspace.CanonicalURI(workspace.PathToURI(filepath.Join(subDir, "one.au3")))
	child2CK := workspace.CanonicalURI(workspace.PathToURI(filepath.Join(subDir, "nested", "two.au3")))
	keepCK := workspace.CanonicalURI(workspace.PathToURI(filepath.Join(dir, "sub2", "keep.au3")))

	h.srv.diagMu.Lock()
	h.srv.diagGen[child1CK] = 100
	h.srv.diagGen[child2CK] = 101
	h.srv.diagGen[keepCK] = 102
	h.srv.diagMu.Unlock()

	h.notify("workspace/didChangeWatchedFiles", protocol.DidChangeWatchedFilesParams{
		Changes: []protocol.FileEvent{
			{URI: workspace.PathToURI(subDir), Type: protocol.FileDeleted},
		},
	})
	h.callOK("workspace/symbol", protocol.WorkspaceSymbolParams{Query: "nope"}, &syms)

	h.srv.diagMu.Lock()
	_, hasChild1 := h.srv.diagGen[child1CK]
	_, hasChild2 := h.srv.diagGen[child2CK]
	_, hasKeep := h.srv.diagGen[keepCK]
	h.srv.diagMu.Unlock()

	if hasChild1 || hasChild2 {
		t.Fatalf("expected directory FileDeleted to remove child diagGen entries (child1=%v child2=%v)", hasChild1, hasChild2)
	}
	if !hasKeep {
		t.Fatalf("expected sibling directory entry %q to remain untouched", keepCK)
	}
}

func TestWatchedFilesExclusionsAndSaveEchoDedup(t *testing.T) {
	dir := t.TempDir()
	outsideDir := t.TempDir()

	libPath := filepath.Join(dir, "lib.au3")
	mainPath := filepath.Join(dir, "main.au3")
	validPath := filepath.Join(dir, "valid.au3")
	backupPath := filepath.Join(dir, "BackUp", "main_old1.au3")
	distPath := filepath.Join(dir, "dist", "bundle.au3")
	outsidePath := filepath.Join(outsideDir, "ext.au3")

	libSrc := "Func LibAlpha()\n    Return 1\nEndFunc\n"
	mainSrc := "#include \"lib.au3\"\nLocal $v = LibAlpha()\n"
	validSrc := "Func WatchedValidFn()\n    Return 42\nEndFunc\n"

	libURI := writeTestFile(t, libPath, libSrc)
	mainURI := writeTestFile(t, mainPath, mainSrc)
	validURI := writeTestFile(t, validPath, validSrc)
	backupURI := writeTestFile(t, backupPath, "Func ShouldNotIndexBackup()\nEndFunc\n")
	distURI := writeTestFile(t, distPath, "Func ShouldNotIndexDist()\nEndFunc\n")
	outsideURI := writeTestFile(t, outsidePath, "Func ShouldNotIndexOutside()\nEndFunc\n")

	var (
		execMu    sync.Mutex
		execCount = make(map[string]int)
	)
	mockExec := func(_ context.Context, _ string, args []string, _ string) ([]byte, error) {
		if len(args) == 0 {
			return nil, nil
		}
		target := workspace.CanonicalPath(args[len(args)-1])
		execMu.Lock()
		execCount[target]++
		execMu.Unlock()
		return nil, nil
	}

	h := newTestHarness(t, Options{ExecFunc: mockExec})
	h.initialize(dir, map[string]any{
		"checkPath":         "mock-au3check",
		"enableDiagnostics": true,
		"diagnostics":       map[string]any{"onType": false, "debounceMs": 20, "maxConcurrent": 2},
		"workspace":         map[string]any{"enableBackgroundIndex": false},
	})

	// 1. Watched file events must index valid workspace files (compacted) and skip excluded/outside files.
	h.notify("workspace/didChangeWatchedFiles", protocol.DidChangeWatchedFilesParams{
		Changes: []protocol.FileEvent{
			{URI: validURI, Type: protocol.FileCreated},
			{URI: backupURI, Type: protocol.FileCreated},
			{URI: distURI, Type: protocol.FileCreated},
			{URI: outsideURI, Type: protocol.FileCreated},
		},
	})
	var syms []protocol.SymbolInformation
	h.callOK("workspace/symbol", protocol.WorkspaceSymbolParams{Query: "WatchedValidFn"}, &syms)
	if len(syms) != 1 || syms[0].Name != "WatchedValidFn" {
		t.Fatalf("expected valid watched file to be indexed, got %+v", syms)
	}
	if validDoc, ok := h.srv.ws.GetDocument(validURI); !ok || validDoc == nil {
		t.Fatal("expected valid.au3 in workspace docs")
	} else if validDoc.Lines != nil || len(validDoc.Tokens) != 0 {
		t.Fatalf("expected non-open watched doc to be compacted (Lines=%v, Tokens=%d)", validDoc.Lines != nil, len(validDoc.Tokens))
	}

	for name, uri := range map[string]protocol.DocumentURI{
		"BackUp":  backupURI,
		"dist":    distURI,
		"outside": outsideURI,
	} {
		if _, ok := h.srv.ws.GetDocument(uri); ok {
			t.Fatalf("excluded/outside watched file %s (%s) must NOT be indexed", name, uri)
		}
	}

	// 2. didSave on an open file followed immediately by FileChanged watcher echo must NOT
	// double-trigger diagnostics on the saved file or its open reverse dependents.
	h.didOpen(libURI, 1, libSrc)
	_ = h.waitDiagnostics(libURI, 3*time.Second, nil)
	h.didOpen(mainURI, 1, mainSrc)
	_ = h.waitDiagnostics(mainURI, 3*time.Second, nil)

	execMu.Lock()
	clear(execCount)
	execMu.Unlock()

	libUpdated := "Func LibAlpha()\n    Return 2\nEndFunc\n"
	writeTestFile(t, libPath, libUpdated)
	h.didSave(libURI, &libUpdated)
	h.notify("workspace/didChangeWatchedFiles", protocol.DidChangeWatchedFilesParams{
		Changes: []protocol.FileEvent{
			{URI: libURI, Type: protocol.FileChanged},
		},
	})

	_ = h.waitDiagnostics(libURI, 3*time.Second, nil)
	_ = h.waitDiagnostics(mainURI, 3*time.Second, nil)
	// Wait briefly to confirm no duplicate echo check fires.
	time.Sleep(80 * time.Millisecond)

	execMu.Lock()
	libCalls := execCount[workspace.CanonicalPath(libPath)]
	mainCalls := execCount[workspace.CanonicalPath(mainPath)]
	execMu.Unlock()
	if libCalls != 1 || mainCalls != 1 {
		t.Fatalf("expected exactly 1 AU3Check run each for lib.au3 and reverse-dependent main.au3 after save+watcher echo, got lib=%d main=%d", libCalls, mainCalls)
	}
}
