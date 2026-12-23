package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/protocol"
)

func writeFramedJSON(t *testing.T, w io.Writer, msg any) {
	t.Helper()
	payload, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("marshal message: %v", err)
	}
	if err := protocol.WriteFrame(w, payload); err != nil {
		t.Fatalf("write frame: %v", err)
	}
}

func readResponseByID(t *testing.T, br *bufio.Reader, wantID string) protocol.Message {
	t.Helper()
	for {
		payload, err := protocol.ReadFrame(br)
		if err != nil {
			t.Fatalf("read frame while waiting for id=%s: %v", wantID, err)
		}
		var m protocol.Message
		if err := json.Unmarshal(payload, &m); err != nil {
			t.Fatalf("unmarshal frame (%s): %v", string(payload), err)
		}
		// Skip server-initiated notifications (e.g. publishDiagnostics / logMessage).
		if m.Method != "" && len(bytes.TrimSpace(m.ID)) == 0 {
			continue
		}
		if protocol.CanonicalID(m.ID) == wantID {
			return m
		}
		t.Fatalf("unexpected response id %s (want %s): %s", protocol.CanonicalID(m.ID), wantID, string(payload))
	}
}

func TestMainVersionFlag(t *testing.T) {
	for _, args := range [][]string{{"-version"}, {"--version"}, {"--stdio", "--version"}} {
		var stdout, stderr bytes.Buffer
		code := runWithIO(args, bytes.NewReader(nil), &stdout, &stderr)
		if code != 0 {
			t.Fatalf("args %v: expected exit code 0, got %d (stderr=%q)", args, code, stderr.String())
		}
		want := fmt.Sprintf("autoit-lsp %s\n", version)
		if stdout.String() != want {
			t.Fatalf("args %v: expected stdout %q, got %q", args, want, stdout.String())
		}
	}
}

func TestMainStdioFlagsAndLifecycle(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"no flags", []string{}},
		{"double-dash --stdio", []string{"--stdio"}},
		{"single-dash -stdio", []string{"-stdio"}},
		{"explicit --stdio=true", []string{"--stdio=true"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c2sR, c2sW := io.Pipe()
			s2cR, s2cW := io.Pipe()
			var stderr bytes.Buffer

			codeCh := make(chan int, 1)
			go func() {
				code := runWithIO(tc.args, c2sR, s2cW, &stderr)
				_ = s2cW.Close()
				codeCh <- code
			}()

			br := bufio.NewReader(s2cR)

			// 1. initialize -> wait for response
			writeFramedJSON(t, c2sW, map[string]any{
				"jsonrpc": "2.0",
				"id":      1,
				"method":  "initialize",
				"params": map[string]any{
					"rootUri": nil,
					"initializationOptions": map[string]any{
						"autoit": map[string]any{
							"enableDiagnostics": false,
							"workspace":         map[string]any{"enableBackgroundIndex": false},
						},
					},
				},
			})
			initMsg := readResponseByID(t, br, "1")
			if initMsg.Error != nil {
				t.Fatalf("initialize error: %+v", initMsg.Error)
			}
			var initRes protocol.InitializeResult
			if err := json.Unmarshal(initMsg.Result, &initRes); err != nil {
				t.Fatalf("unmarshal initialize result: %v", err)
			}
			if !initRes.Capabilities.HoverProvider {
				t.Fatalf("expected HoverProvider capability enabled")
			}

			// 2. initialized + $/setTrace + didOpen (real vscode-languageclient@9 notifications)
			writeFramedJSON(t, c2sW, map[string]any{
				"jsonrpc": "2.0",
				"method":  "initialized",
				"params":  map[string]any{},
			})
			writeFramedJSON(t, c2sW, map[string]any{
				"jsonrpc": "2.0",
				"method":  "$/setTrace",
				"params":  map[string]any{"value": "off"},
			})
			writeFramedJSON(t, c2sW, map[string]any{
				"jsonrpc": "2.0",
				"method":  "textDocument/didOpen",
				"params": map[string]any{
					"textDocument": map[string]any{
						"uri":        "untitled:test.au3",
						"languageId": "autoit",
						"version":    1,
						"text":       `MsgBox(0, "Title", "Hi")`,
					},
				},
			})

			// 3. hover on MsgBox -> wait for response
			writeFramedJSON(t, c2sW, map[string]any{
				"jsonrpc": "2.0",
				"id":      2,
				"method":  "textDocument/hover",
				"params": map[string]any{
					"textDocument": map[string]any{"uri": "untitled:test.au3"},
					"position":     map[string]any{"line": 0, "character": 2},
				},
			})
			hovMsg := readResponseByID(t, br, "2")
			if hovMsg.Error != nil {
				t.Fatalf("hover error: %+v", hovMsg.Error)
			}
			var hov protocol.Hover
			if err := json.Unmarshal(hovMsg.Result, &hov); err != nil {
				t.Fatalf("unmarshal hover result: %v", err)
			}
			if !strings.Contains(hov.Contents.Value, "MsgBox") {
				t.Fatalf("expected MsgBox hover markdown, got %q", hov.Contents.Value)
			}

			// 4. shutdown -> wait for response -> exit
			writeFramedJSON(t, c2sW, map[string]any{
				"jsonrpc": "2.0",
				"id":      3,
				"method":  "shutdown",
			})
			shutMsg := readResponseByID(t, br, "3")
			if shutMsg.Error != nil {
				t.Fatalf("shutdown error: %+v", shutMsg.Error)
			}

			writeFramedJSON(t, c2sW, map[string]any{
				"jsonrpc": "2.0",
				"method":  "exit",
			})
			_ = c2sW.Close()

			select {
			case code := <-codeCh:
				if code != 0 {
					t.Fatalf("args %v: expected exit code 0, got %d (stderr=%q)", tc.args, code, stderr.String())
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("args %v: timed out waiting for server exit", tc.args)
			}
			_ = s2cR.Close()
		})
	}
}

func TestMainExitWithoutShutdownReturns1(t *testing.T) {
	var in bytes.Buffer
	writeFramedJSON(t, &in, map[string]any{
		"jsonrpc": "2.0",
		"method":  "exit",
	})
	var stdout, stderr bytes.Buffer
	code := runWithIO([]string{"--stdio"}, bytes.NewReader(in.Bytes()), &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected exit code 1 when exit sent without shutdown, got %d", code)
	}
}

func TestMainInvalidFlagReturns2(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runWithIO([]string{"--unknown-flag-xyz"}, bytes.NewReader(nil), &stdout, &stderr)
	if code != 2 {
		t.Fatalf("expected exit code 2 for unknown flag, got %d", code)
	}
	if stdout.Len() != 0 {
		t.Fatalf("expected empty stdout on invalid flag, got %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "flag provided but not defined") {
		t.Fatalf("expected flag parse error on stderr, got %q", stderr.String())
	}
}

func TestMainLogFileFlagWithStdio(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "server.log")

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	var stderr bytes.Buffer

	codeCh := make(chan int, 1)
	go func() {
		code := runWithIO([]string{"--stdio", "-log-file", logPath}, c2sR, s2cW, &stderr)
		_ = s2cW.Close()
		codeCh <- code
	}()

	br := bufio.NewReader(s2cR)

	writeFramedJSON(t, c2sW, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params":  map[string]any{},
	})
	initMsg := readResponseByID(t, br, "1")
	if initMsg.Error != nil {
		t.Fatalf("initialize error: %+v", initMsg.Error)
	}

	writeFramedJSON(t, c2sW, map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "shutdown",
	})
	shutMsg := readResponseByID(t, br, "2")
	if shutMsg.Error != nil {
		t.Fatalf("shutdown error: %+v", shutMsg.Error)
	}

	writeFramedJSON(t, c2sW, map[string]any{
		"jsonrpc": "2.0",
		"method":  "exit",
	})
	_ = c2sW.Close()

	select {
	case code := <-codeCh:
		if code != 0 {
			t.Fatalf("expected exit code 0 with -log-file, got %d (stderr=%q)", code, stderr.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for server exit with -log-file")
	}
	_ = s2cR.Close()

	logData, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("failed to read log file %s: %v", logPath, err)
	}
	if !strings.Contains(string(logData), "initialized autoit-lsp") {
		t.Fatalf("expected initialization log entry in log file, got %q", string(logData))
	}
}

func TestMainDAPInitializeAndDisconnect(t *testing.T) {
	for _, args := range [][]string{{"--dap"}, {"-dap"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			c2sR, c2sW := io.Pipe()
			s2cR, s2cW := io.Pipe()
			var stderr bytes.Buffer

			codeCh := make(chan int, 1)
			go func() {
				code := runWithIO(args, c2sR, s2cW, &stderr)
				_ = s2cW.Close()
				codeCh <- code
			}()

			br := bufio.NewReader(s2cR)

			// 1. Send DAP initialize request.
			writeFramedJSON(t, c2sW, map[string]any{
				"seq":     1,
				"type":    "request",
				"command": "initialize",
				"arguments": map[string]any{
					"clientID":        "vscode",
					"adapterID":       "autoit",
					"linesStartAt1":   true,
					"columnsStartAt1": true,
				},
			})

			// Expect initialize response first, then initialized event.
			initPayload, err := protocol.ReadFrame(br)
			if err != nil {
				t.Fatalf("read initialize response: %v", err)
			}
			var initResp struct {
				Seq        int    `json:"seq"`
				Type       string `json:"type"`
				RequestSeq int    `json:"request_seq"`
				Success    bool   `json:"success"`
				Command    string `json:"command"`
				Body       struct {
					SupportsConfigurationDoneRequest  bool `json:"supportsConfigurationDoneRequest"`
					SupportsConditionalBreakpoints    bool `json:"supportsConditionalBreakpoints"`
					SupportsHitConditionalBreakpoints bool `json:"supportsHitConditionalBreakpoints"`
					SupportsLogPoints                 bool `json:"supportsLogPoints"`
					SupportsEvaluateForHovers         bool `json:"supportsEvaluateForHovers"`
					SupportsSetVariable               bool `json:"supportsSetVariable"`
					SupportsTerminateRequest          bool `json:"supportsTerminateRequest"`
				} `json:"body"`
			}
			if err := json.Unmarshal(initPayload, &initResp); err != nil {
				t.Fatalf("unmarshal initialize response (%s): %v", string(initPayload), err)
			}
			if initResp.Type != "response" || !initResp.Success || initResp.Command != "initialize" || initResp.RequestSeq != 1 {
				t.Fatalf("unexpected initialize response: %+v", initResp)
			}
			if !initResp.Body.SupportsConfigurationDoneRequest ||
				!initResp.Body.SupportsConditionalBreakpoints ||
				!initResp.Body.SupportsHitConditionalBreakpoints ||
				!initResp.Body.SupportsLogPoints ||
				!initResp.Body.SupportsEvaluateForHovers ||
				!initResp.Body.SupportsSetVariable ||
				!initResp.Body.SupportsTerminateRequest {
				t.Fatalf("missing expected DAP capabilities: %+v", initResp.Body)
			}

			evPayload, err := protocol.ReadFrame(br)
			if err != nil {
				t.Fatalf("read initialized event: %v", err)
			}
			var initEv struct {
				Seq   int    `json:"seq"`
				Type  string `json:"type"`
				Event string `json:"event"`
			}
			if err := json.Unmarshal(evPayload, &initEv); err != nil {
				t.Fatalf("unmarshal initialized event: %v", err)
			}
			if initEv.Type != "event" || initEv.Event != "initialized" || initEv.Seq <= initResp.Seq {
				t.Fatalf("unexpected initialized event: %+v (initResp.Seq=%d)", initEv, initResp.Seq)
			}

			// 2. Send DAP disconnect request.
			writeFramedJSON(t, c2sW, map[string]any{
				"seq":       2,
				"type":      "request",
				"command":   "disconnect",
				"arguments": map[string]any{"terminateDebuggee": false},
			})

			discPayload, err := protocol.ReadFrame(br)
			if err != nil {
				t.Fatalf("read disconnect response: %v", err)
			}
			var discResp struct {
				Seq        int    `json:"seq"`
				Type       string `json:"type"`
				RequestSeq int    `json:"request_seq"`
				Success    bool   `json:"success"`
				Command    string `json:"command"`
			}
			if err := json.Unmarshal(discPayload, &discResp); err != nil {
				t.Fatalf("unmarshal disconnect response: %v", err)
			}
			if discResp.Type != "response" || !discResp.Success || discResp.Command != "disconnect" || discResp.RequestSeq != 2 {
				t.Fatalf("unexpected disconnect response: %+v", discResp)
			}

			_ = c2sW.Close()

			select {
			case code := <-codeCh:
				if code != 0 {
					t.Fatalf("args %v: expected exit code 0, got %d (stderr=%q)", args, code, stderr.String())
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("args %v: timed out waiting for DAP server exit", args)
			}
			_ = s2cR.Close()
		})
	}
}

func TestApplyDefaultLSPMemoryLimit(t *testing.T) {
	prev := debug.SetMemoryLimit(-1)
	defer debug.SetMemoryLimit(prev)

	t.Run("sets default 512 MiB limit when GOMEMLIMIT is unset", func(t *testing.T) {
		t.Setenv("GOMEMLIMIT", "")
		debug.SetMemoryLimit(math.MaxInt64)
		applyDefaultLSPMemoryLimit()
		if got := debug.SetMemoryLimit(-1); got != defaultLSPMemoryLimit {
			t.Fatalf("debug.SetMemoryLimit(-1) = %d, want %d", got, defaultLSPMemoryLimit)
		}
	})

	t.Run("respects explicit GOMEMLIMIT environment variable", func(t *testing.T) {
		t.Setenv("GOMEMLIMIT", "off")
		debug.SetMemoryLimit(math.MaxInt64)
		applyDefaultLSPMemoryLimit()
		if got := debug.SetMemoryLimit(-1); got != math.MaxInt64 {
			t.Fatalf("expected explicit GOMEMLIMIT to leave limit untouched, got %d", got)
		}
	})
}
