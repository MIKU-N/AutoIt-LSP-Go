//go:build !windows

package dap

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

type acceptResult struct {
	conn IPCConn
	err  error
}

type netIPCServer struct {
	network  string
	address  string
	sockFile string
	ln       net.Listener

	accepted chan acceptResult
	closed   chan struct{}
	closeMu  sync.Once
	wg       sync.WaitGroup
}

// NewIPCServer creates a cross-platform Unix domain socket (falling back to loopback TCP
// if the socket path exceeds platform limits) implementing IPCServer for non-Windows
// development and deterministic CI testing.
func NewIPCServer(token string) (IPCServer, error) {
	shortToken := strings.TrimSpace(token)
	if len(shortToken) > 24 {
		shortToken = shortToken[:24]
	}
	if shortToken == "" {
		shortToken = "session"
	}

	sockPath := filepath.Join(os.TempDir(), fmt.Sprintf("au3dap-%s.sock", shortToken))
	if len(sockPath) < 96 {
		_ = os.Remove(sockPath)
		if ln, err := net.Listen("unix", sockPath); err == nil {
			_ = os.Chmod(sockPath, 0o600)
			return startNetIPCServer("unix", sockPath, sockPath, ln), nil
		}
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen dap ipc fallback tcp: %w", err)
	}
	return startNetIPCServer("tcp", ln.Addr().String(), "", ln), nil
}

func startNetIPCServer(network, address, sockFile string, ln net.Listener) *netIPCServer {
	s := &netIPCServer{
		network:  network,
		address:  address,
		sockFile: sockFile,
		ln:       ln,
		accepted: make(chan acceptResult, 8),
		closed:   make(chan struct{}),
	}
	s.wg.Add(1)
	go s.acceptLoop()
	return s
}

func (s *netIPCServer) acceptLoop() {
	defer s.wg.Done()
	for {
		c, err := s.ln.Accept()
		if err != nil {
			select {
			case <-s.closed:
				return
			default:
			}
			select {
			case s.accepted <- acceptResult{err: err}:
			case <-s.closed:
				return
			}
			return
		}
		select {
		case s.accepted <- acceptResult{conn: c}:
		case <-s.closed:
			_ = c.Close()
			return
		}
	}
}

func (s *netIPCServer) Address() string {
	return s.address
}

func (s *netIPCServer) Accept(ctx context.Context) (IPCConn, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.closed:
		return nil, ErrServerClosed
	case res := <-s.accepted:
		if res.err != nil {
			select {
			case <-s.closed:
				return nil, ErrServerClosed
			default:
				return nil, res.err
			}
		}
		return res.conn, nil
	}
}

func (s *netIPCServer) Close() error {
	var closeErr error
	s.closeMu.Do(func() {
		close(s.closed)
		closeErr = s.ln.Close()
		s.wg.Wait()
		for {
			select {
			case res := <-s.accepted:
				if res.conn != nil {
					_ = res.conn.Close()
				}
			default:
				if s.sockFile != "" {
					_ = os.Remove(s.sockFile)
				}
				return
			}
		}
	})
	return closeErr
}

// DialIPC connects to an IPCServer address created by NewIPCServer on non-Windows platforms.
func DialIPC(address string) (IPCConn, error) {
	if strings.HasPrefix(address, "/") || strings.HasSuffix(address, ".sock") {
		return net.Dial("unix", address)
	}
	return net.Dial("tcp", address)
}
