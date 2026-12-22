//go:build windows

package dap

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"sync"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	pipeBufferSize = 64 * 1024
)

// winPipeServer implements IPCServer on Windows using overlapped Win32 Named Pipes
// with an explicit DACL allowing SYSTEM (SY), BUILTIN\Administrators (BA), and the
// current user SID full access while granting Authenticated Users (AU) client-only
// read/write (GRGW) so cross-user elevated (Over-the-Shoulder UAC), "runasuser",
// and RunAs/RunAsWait AutoIt3 processes can connect. Local-only isolation and
// per-session authentication are enforced by PIPE_REJECT_REMOTE_CLIENTS,
// FILE_FLAG_FIRST_PIPE_INSTANCE, the 128-bit cryptographic random pipe name,
// and constant-time hello.token verification.
type winPipeServer struct {
	address string
	namePtr *uint16
	sd      *windows.SECURITY_DESCRIPTOR
	sa      windows.SecurityAttributes

	closeEvent windows.Handle

	// acceptMu guards the lifetime of closeEvent and sd against concurrent Accept calls.
	// Lock order: acceptMu (outer) -> mu (inner). Never acquire acceptMu while holding mu.
	acceptMu   sync.RWMutex
	mu         sync.Mutex
	closed     bool
	nextHandle windows.Handle
	firstUsed  bool
}

// NewIPCServer creates a Windows Named Pipe IPC server bound to \\.\pipe\autoit-dap-<token>.
// The first pipe instance is created synchronously before returning so a newly launched
// AutoIt3 process can connect immediately without racing Accept().
func NewIPCServer(token string) (IPCServer, error) {
	address := ipcPipeNameForToken(token)
	namePtr, err := windows.UTF16PtrFromString(address)
	if err != nil {
		return nil, fmt.Errorf("encode pipe name %q: %w", address, err)
	}

	sd, err := buildPipeSecurityDescriptor()
	if err != nil {
		return nil, err
	}

	closeEv, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return nil, fmt.Errorf("create pipe close event: %w", err)
	}

	srv := &winPipeServer{
		address:    address,
		namePtr:    namePtr,
		sd:         sd,
		closeEvent: closeEv,
		sa: windows.SecurityAttributes{
			Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
			SecurityDescriptor: sd,
			InheritHandle:      0,
		},
	}

	first, err := srv.createPipeInstance(true)
	if err != nil {
		_ = windows.CloseHandle(closeEv)
		return nil, err
	}
	srv.nextHandle = first
	srv.firstUsed = true

	return srv, nil
}

func currentUserSIDString() (string, error) {
	tok := windows.GetCurrentProcessToken()
	tu, err := tok.GetTokenUser()
	if err != nil {
		return "", fmt.Errorf("query current process user SID: %w", err)
	}
	if tu == nil || tu.User.Sid == nil {
		return "", errors.New("current process token user SID is nil")
	}
	return tu.User.Sid.String(), nil
}

func buildPipeSecurityDescriptor() (*windows.SECURITY_DESCRIPTOR, error) {
	sidStr, err := currentUserSIDString()
	if err != nil {
		return nil, err
	}

	sddl := fmt.Sprintf("D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;GA;;;%s)(A;;GRGW;;;AU)", sidStr)
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return nil, fmt.Errorf("build named pipe security descriptor: %w", err)
	}
	return sd, nil
}

func (s *winPipeServer) Address() string {
	return s.address
}

func (s *winPipeServer) createPipeInstance(first bool) (windows.Handle, error) {
	openMode := uint32(windows.PIPE_ACCESS_DUPLEX | windows.FILE_FLAG_OVERLAPPED)
	if first {
		openMode |= windows.FILE_FLAG_FIRST_PIPE_INSTANCE
	}
	pipeMode := uint32(windows.PIPE_TYPE_BYTE | windows.PIPE_READMODE_BYTE | windows.PIPE_WAIT | windows.PIPE_REJECT_REMOTE_CLIENTS)

	h, err := windows.CreateNamedPipe(
		s.namePtr,
		openMode,
		pipeMode,
		windows.PIPE_UNLIMITED_INSTANCES,
		pipeBufferSize,
		pipeBufferSize,
		0,
		&s.sa,
	)
	runtime.KeepAlive(s)
	if err != nil {
		return windows.InvalidHandle, fmt.Errorf("CreateNamedPipe(%s): %w", s.address, err)
	}
	return h, nil
}

// Accept waits for the next client connection on the named pipe.
// It creates a fresh listening instance before returning the accepted connection so
// overlapping connections (e.g. elevated Process B connecting while Process A closes)
// always have an available pipe instance.
func (s *winPipeServer) Accept(ctx context.Context) (IPCConn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	s.acceptMu.RLock()
	defer s.acceptMu.RUnlock()

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, ErrServerClosed
	}
	h := s.nextHandle
	s.nextHandle = 0
	if h == 0 || h == windows.InvalidHandle {
		var err error
		h, err = s.createPipeInstance(!s.firstUsed)
		if err != nil {
			s.mu.Unlock()
			return nil, err
		}
		s.firstUsed = true
	}
	s.mu.Unlock()

	if err := s.waitConnect(ctx, h); err != nil {
		_ = windows.CloseHandle(h)
		return nil, err
	}

	// Pre-create the next pipe instance immediately so another process (e.g. elevated Process B)
	// can connect without waiting for the next Accept() iteration.
	s.mu.Lock()
	if !s.closed && (s.nextHandle == 0 || s.nextHandle == windows.InvalidHandle) {
		if nextH, err := s.createPipeInstance(false); err == nil {
			s.nextHandle = nextH
		}
	}
	s.mu.Unlock()

	conn, err := newWinPipeConn(h, true)
	if err != nil {
		_ = windows.DisconnectNamedPipe(h)
		_ = windows.CloseHandle(h)
		return nil, err
	}
	return conn, nil
}

func (s *winPipeServer) waitConnect(ctx context.Context, h windows.Handle) error {
	connectEv, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return fmt.Errorf("create connect event: %w", err)
	}
	defer windows.CloseHandle(connectEv)

	var ov windows.Overlapped
	ov.HEvent = connectEv

	err = windows.ConnectNamedPipe(h, &ov)
	if err == nil || errors.Is(err, windows.ERROR_PIPE_CONNECTED) {
		return nil
	}
	if !errors.Is(err, windows.ERROR_IO_PENDING) {
		return fmt.Errorf("ConnectNamedPipe: %w", err)
	}

	// Optional context cancellation event bridged to WaitForMultipleObjects.
	ctxEv, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CancelIoEx(h, &ov)
		var transferred uint32
		_ = windows.GetOverlappedResult(h, &ov, &transferred, true)
		return fmt.Errorf("create ctx cancel event: %w", err)
	}
	defer windows.CloseHandle(ctxEv)

	stopWatch := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		select {
		case <-ctx.Done():
			_ = windows.SetEvent(ctxEv)
		case <-stopWatch:
		}
	}()
	defer func() {
		close(stopWatch)
		<-watchDone
	}()

	handles := []windows.Handle{connectEv, s.closeEvent, ctxEv}
	waitRes, waitErr := windows.WaitForMultipleObjects(handles, false, windows.INFINITE)
	if waitErr != nil {
		_ = windows.CancelIoEx(h, &ov)
		var transferred uint32
		_ = windows.GetOverlappedResult(h, &ov, &transferred, true)
		return fmt.Errorf("wait ConnectNamedPipe: %w", waitErr)
	}

	switch waitRes {
	case windows.WAIT_OBJECT_0:
		var transferred uint32
		if err := windows.GetOverlappedResult(h, &ov, &transferred, false); err != nil {
			if errors.Is(err, windows.ERROR_PIPE_CONNECTED) {
				return nil
			}
			return fmt.Errorf("GetOverlappedResult(ConnectNamedPipe): %w", err)
		}
		return nil
	case windows.WAIT_OBJECT_0 + 1:
		_ = windows.CancelIoEx(h, &ov)
		var transferred uint32
		_ = windows.GetOverlappedResult(h, &ov, &transferred, true)
		return ErrServerClosed
	case windows.WAIT_OBJECT_0 + 2:
		_ = windows.CancelIoEx(h, &ov)
		var transferred uint32
		_ = windows.GetOverlappedResult(h, &ov, &transferred, true)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return context.Canceled
	default:
		_ = windows.CancelIoEx(h, &ov)
		var transferred uint32
		_ = windows.GetOverlappedResult(h, &ov, &transferred, true)
		return fmt.Errorf("unexpected WaitForMultipleObjects result: %d", waitRes)
	}
}

func (s *winPipeServer) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	h := s.nextHandle
	s.nextHandle = 0
	closeEv := s.closeEvent
	s.mu.Unlock()

	// Wake any in-flight waitConnect() before waiting on acceptMu.Lock().
	if closeEv != 0 && closeEv != windows.InvalidHandle {
		_ = windows.SetEvent(closeEv)
	}
	if h != 0 && h != windows.InvalidHandle {
		_ = windows.CancelIoEx(h, nil)
		_ = windows.CloseHandle(h)
	}

	// Wait for all active Accept() calls to finish using closeEvent and sd before clearing them.
	s.acceptMu.Lock()
	defer s.acceptMu.Unlock()

	s.mu.Lock()
	remainingH := s.nextHandle
	s.nextHandle = 0
	// s.sd is allocated on the Go heap by windows.SecurityDescriptorFromString (which already
	// calls LocalFree on the temporary Win32 buffer), so it must be left to the Go GC.
	s.sd = nil
	s.sa.SecurityDescriptor = nil
	s.closeEvent = windows.InvalidHandle
	s.mu.Unlock()

	if remainingH != 0 && remainingH != windows.InvalidHandle {
		_ = windows.CancelIoEx(remainingH, nil)
		_ = windows.CloseHandle(remainingH)
	}
	if closeEv != 0 && closeEv != windows.InvalidHandle {
		_ = windows.CloseHandle(closeEv)
	}
	return nil
}

// DialIPC connects to an existing Windows Named Pipe server (used primarily in tests).
func DialIPC(address string) (IPCConn, error) {
	namePtr, err := windows.UTF16PtrFromString(address)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(
		namePtr,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		0,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OVERLAPPED,
		0,
	)
	if err != nil {
		return nil, fmt.Errorf("CreateFile(%s): %w", address, err)
	}
	conn, err := newWinPipeConn(h, false)
	if err != nil {
		_ = windows.CloseHandle(h)
		return nil, err
	}
	return conn, nil
}

// winPipeConn provides full-duplex overlapped Read/Write with race-free Close cancellation.
type winPipeConn struct {
	h          windows.Handle
	isServer   bool
	readEvent  windows.Handle
	writeEvent windows.Handle
	closeEvent windows.Handle

	ioMu    sync.RWMutex
	readMu  sync.Mutex
	writeMu sync.Mutex

	closed    atomic.Bool
	closeOnce sync.Once
}

func newWinPipeConn(h windows.Handle, isServer bool) (*winPipeConn, error) {
	readEv, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return nil, err
	}
	writeEv, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(readEv)
		return nil, err
	}
	closeEv, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(readEv)
		_ = windows.CloseHandle(writeEv)
		return nil, err
	}
	return &winPipeConn{
		h:          h,
		isServer:   isServer,
		readEvent:  readEv,
		writeEvent: writeEv,
		closeEvent: closeEv,
	}, nil
}

func (c *winPipeConn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	c.readMu.Lock()
	defer c.readMu.Unlock()

	c.ioMu.RLock()
	defer c.ioMu.RUnlock()

	if c.closed.Load() {
		return 0, io.EOF
	}

	_ = windows.ResetEvent(c.readEvent)
	var ov windows.Overlapped
	ov.HEvent = c.readEvent

	var n uint32
	err := windows.ReadFile(c.h, p, &n, &ov)
	if err == nil {
		return int(n), nil
	}
	if isPipeEOF(err) {
		return int(n), io.EOF
	}
	if !errors.Is(err, windows.ERROR_IO_PENDING) {
		return int(n), err
	}

	waitRes, waitErr := windows.WaitForMultipleObjects([]windows.Handle{c.readEvent, c.closeEvent}, false, windows.INFINITE)
	if waitErr != nil {
		_ = windows.CancelIoEx(c.h, &ov)
		_ = windows.GetOverlappedResult(c.h, &ov, &n, true)
		return 0, waitErr
	}
	if waitRes != windows.WAIT_OBJECT_0 {
		_ = windows.CancelIoEx(c.h, &ov)
		_ = windows.GetOverlappedResult(c.h, &ov, &n, true)
		return 0, io.EOF
	}

	err = windows.GetOverlappedResult(c.h, &ov, &n, false)
	if err != nil {
		if isPipeEOF(err) || errors.Is(err, windows.ERROR_OPERATION_ABORTED) {
			return int(n), io.EOF
		}
		return int(n), err
	}
	if n == 0 {
		return 0, io.EOF
	}
	return int(n), nil
}

func (c *winPipeConn) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	c.ioMu.RLock()
	defer c.ioMu.RUnlock()

	if c.closed.Load() {
		return 0, io.ErrClosedPipe
	}

	total := 0
	for total < len(p) {
		_ = windows.ResetEvent(c.writeEvent)
		var ov windows.Overlapped
		ov.HEvent = c.writeEvent

		var n uint32
		err := windows.WriteFile(c.h, p[total:], &n, &ov)
		if err != nil {
			if !errors.Is(err, windows.ERROR_IO_PENDING) {
				return total + int(n), err
			}
			waitRes, waitErr := windows.WaitForMultipleObjects([]windows.Handle{c.writeEvent, c.closeEvent}, false, windows.INFINITE)
			if waitErr != nil {
				_ = windows.CancelIoEx(c.h, &ov)
				_ = windows.GetOverlappedResult(c.h, &ov, &n, true)
				return total, waitErr
			}
			if waitRes != windows.WAIT_OBJECT_0 {
				_ = windows.CancelIoEx(c.h, &ov)
				_ = windows.GetOverlappedResult(c.h, &ov, &n, true)
				return total, io.ErrClosedPipe
			}
			if err = windows.GetOverlappedResult(c.h, &ov, &n, false); err != nil {
				return total + int(n), err
			}
		}
		if n == 0 {
			return total, io.ErrShortWrite
		}
		total += int(n)
	}
	return total, nil
}

func (c *winPipeConn) Close() error {
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		_ = windows.SetEvent(c.closeEvent)
		_ = windows.CancelIoEx(c.h, nil)

		// Wait until any in-flight Read/Write finishes draining GetOverlappedResult.
		c.ioMu.Lock()
		if c.isServer {
			_ = windows.DisconnectNamedPipe(c.h)
		}
		_ = windows.CloseHandle(c.h)
		_ = windows.CloseHandle(c.readEvent)
		_ = windows.CloseHandle(c.writeEvent)
		_ = windows.CloseHandle(c.closeEvent)
		c.h = windows.InvalidHandle
		c.ioMu.Unlock()
	})
	return nil
}

func isPipeEOF(err error) bool {
	return errors.Is(err, windows.ERROR_BROKEN_PIPE) ||
		errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED) ||
		errors.Is(err, windows.ERROR_NO_DATA)
}
