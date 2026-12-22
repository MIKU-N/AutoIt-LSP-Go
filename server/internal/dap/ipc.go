package dap

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	// maxIPCLineBytes caps a single newline-delimited JSON IPC message (16 MiB)
	// so large variable/array responses work reliably while guarding against runaway input.
	maxIPCLineBytes = 16 * 1024 * 1024
)

var (
	// ErrServerClosed is returned by IPCServer.Accept after Close is called.
	ErrServerClosed = errors.New("dap ipc server closed")

	// ErrAccessDenied indicates process termination failed due to OS privilege boundaries (e.g. UAC).
	ErrAccessDenied = errors.New("access denied")

	// ErrElevationCancelled indicates the user cancelled or denied a UAC elevation prompt.
	ErrElevationCancelled = errors.New("elevation cancelled")

	utf8BOM = []byte{0xEF, 0xBB, 0xBF}
)

// IPCConn represents a single bidirectional stream between the DAP server
// and an AutoIt3 debug runtime process.
type IPCConn interface {
	io.ReadWriteCloser
}

// IPCServer listens for incoming runtime IPC connections.
// Implementations MUST support multiple sequential and overlapping connections
// to accommodate Process A -> elevated Process B UAC/runas handoffs.
type IPCServer interface {
	Address() string
	Accept(ctx context.Context) (IPCConn, error)
	Close() error
}

// --- Runtime -> DAP newline-delimited UTF-8 JSON wire messages ---

type ipcEnvelope struct {
	Type string `json:"type"`
}

type ipcHelloMsg struct {
	Type     string `json:"type"`
	Token    string `json:"token"`
	PID      int    `json:"pid"`
	Elevated bool   `json:"elevated"`
	User     string `json:"user,omitempty"`
}

type ipcElevatingMsg struct {
	Type string `json:"type"`
	PID  int    `json:"pid"`
}

type ipcElevateFailedMsg struct {
	Type  string `json:"type"`
	PID   int    `json:"pid"`
	Error int    `json:"error"`
}

type ipcStackFrame struct {
	ID     int    `json:"id"`
	Name   string `json:"name"`
	FileID int    `json:"fileId"`
	Line   int    `json:"line"`
}

type ipcStoppedMsg struct {
	Type     string          `json:"type"`
	Reason   string          `json:"reason"`
	FileID   int             `json:"fileId"`
	Line     int             `json:"line"`
	Error    int             `json:"error"`
	Extended int             `json:"extended"`
	Stack    []ipcStackFrame `json:"stack"`
}

type ipcOutputMsg struct {
	Type     string `json:"type"`
	Category string `json:"category"`
	Text     string `json:"text"`
}

type ipcVarItem struct {
	Name       string `json:"name"`
	Type       string `json:"type"`
	Value      string `json:"value"`
	Expandable bool   `json:"expandable"`
	Path       string `json:"path"`
}

type ipcVarsMsg struct {
	Type  string       `json:"type"`
	ReqID int          `json:"reqId"`
	Items []ipcVarItem `json:"items"`
}

type ipcEvalMsg struct {
	Type       string `json:"type"`
	ReqID      int    `json:"reqId"`
	OK         bool   `json:"ok"`
	ValueType  string `json:"valueType"`
	Value      string `json:"value"`
	Expandable bool   `json:"expandable"`
	Path       string `json:"path"`
	Error      string `json:"error"`
}

type ipcSetVarMsg struct {
	Type      string `json:"type"`
	ReqID     int    `json:"reqId"`
	OK        bool   `json:"ok"`
	ValueType string `json:"valueType"`
	Value     string `json:"value"`
	Error     string `json:"error"`
}

type ipcExitedMsg struct {
	Type     string `json:"type"`
	ExitCode int    `json:"exitCode"`
}

// --- DAP -> Runtime newline-delimited UTF-8 JSON wire messages ---

type ipcBreakpoint struct {
	Line int    `json:"line"`
	Cond string `json:"cond"`
	Hit  int    `json:"hit"`
	Log  string `json:"log"`
}

type ipcConfigCmd struct {
	Cmd         string                     `json:"cmd"`
	Breakpoints map[string][]ipcBreakpoint `json:"breakpoints"`
	StopOnEntry bool                       `json:"stopOnEntry"`
}

type ipcSetBreakpointsCmd struct {
	Cmd         string          `json:"cmd"`
	FileID      int             `json:"fileId"`
	Breakpoints []ipcBreakpoint `json:"breakpoints"`
}

type ipcSimpleCmd struct {
	Cmd string `json:"cmd"`
}

type ipcVarsCmd struct {
	Cmd     string `json:"cmd"`
	ReqID   int    `json:"reqId"`
	Scope   string `json:"scope"`
	FrameID int    `json:"frameId"`
	Path    string `json:"path"`
}

type ipcEvalCmd struct {
	Cmd     string `json:"cmd"`
	ReqID   int    `json:"reqId"`
	FrameID int    `json:"frameId"`
	Expr    string `json:"expr"`
}

type ipcSetVarCmd struct {
	Cmd     string `json:"cmd"`
	ReqID   int    `json:"reqId"`
	Scope   string `json:"scope"`
	FrameID int    `json:"frameId"`
	Name    string `json:"name"`
	Value   string `json:"value"`
}

// writeIPCJSON marshals v as compact single-line UTF-8 JSON terminated by '\n' and writes it to w.
func writeIPCJSON(w io.Writer, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal ipc command: %w", err)
	}
	data = append(data, '\n')
	for len(data) > 0 {
		n, werr := w.Write(data)
		if werr != nil {
			return werr
		}
		data = data[n:]
	}
	return nil
}

// readIPCLine reads one newline-delimited UTF-8 JSON line from r, enforcing maxIPCLineBytes.
func readIPCLine(r *bufio.Reader) ([]byte, error) {
	var buf bytes.Buffer
	for {
		chunk, isPrefix, err := r.ReadLine()
		if len(chunk) > 0 {
			if buf.Len()+len(chunk) > maxIPCLineBytes {
				return nil, fmt.Errorf("ipc message exceeds %d bytes", maxIPCLineBytes)
			}
			buf.Write(chunk)
		}
		if err != nil {
			if errors.Is(err, io.EOF) && buf.Len() > 0 {
				break
			}
			return nil, err
		}
		if !isPrefix {
			break
		}
	}
	line := bytes.TrimPrefix(buf.Bytes(), utf8BOM)
	line = bytes.TrimSpace(line)
	return line, nil
}

func ipcPipeNameForToken(token string) string {
	clean := strings.TrimSpace(token)
	return `\\.\pipe\autoit-dap-` + clean
}
