//go:build !windows

package dap

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"sync"
	"syscall"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/au3check"
)

func createShadowDir(_ bool, _ *log.Logger) (string, error) {
	return os.MkdirTemp("", "autoit-dap-*")
}

func applyShadowDirCrossUserACL(_ string) error {
	return nil
}

func startPlatformProcess(_ context.Context, cfg processConfig) (runningProcess, error) {
	if cfg.RunAsAdmin {
		return nil, errors.New("runAsAdmin is only supported on Windows")
	}

	args := make([]string, 0, len(cfg.Args)+2)
	args = append(args, "/ErrorStdOut", cfg.ShadowEntry)
	args = append(args, cfg.Args...)

	cmd := exec.Command(cfg.ExePath, args...)
	if cfg.Cwd != "" {
		cmd.Dir = cfg.Cwd
	}

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("create stdout pipe: %w", err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("create stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", cfg.ExePath, err)
	}

	p := &otherProcess{
		cmd: cmd,
		pid: cmd.Process.Pid,
	}

	p.ioWg.Go(func() {
		streamProcessPipe(stdoutPipe, "stdout", cfg.OutputCodePage, cfg.OnOutput)
	})
	p.ioWg.Go(func() {
		streamProcessPipe(stderrPipe, "stderr", cfg.OutputCodePage, cfg.OnOutput)
	})

	return p, nil
}

type otherProcess struct {
	cmd   *exec.Cmd
	pid   int
	ioWg  sync.WaitGroup
	waitM sync.Once
	code  int
	err   error
}

func (p *otherProcess) PID() int {
	return p.pid
}

func (p *otherProcess) Wait() (int, error) {
	p.waitM.Do(func() {
		p.ioWg.Wait()
		err := p.cmd.Wait()
		if err != nil {
			if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
				p.code = exitErr.ExitCode()
				return
			}
			p.code = 1
			p.err = err
			return
		}
		p.code = 0
	})
	return p.code, p.err
}

func (p *otherProcess) KillTree(pid int) error {
	target := pid
	if target <= 0 {
		target = p.pid
	}
	return killProcessTree(target)
}

func killProcessTree(pid int) error {
	if pid <= 0 {
		return nil
	}
	err := syscall.Kill(pid, syscall.SIGKILL)
	if err == nil || errors.Is(err, syscall.ESRCH) {
		return nil
	}
	if errors.Is(err, syscall.EPERM) {
		return fmt.Errorf("%w: cannot terminate PID %d", ErrAccessDenied, pid)
	}
	return err
}

func streamProcessPipe(r io.Reader, category, codePage string, onOutput func(category, text string)) {
	if r == nil || onOutput == nil {
		return
	}
	br := bufio.NewReaderSize(r, 16*1024)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			decoded := au3check.DecodeOutput(line, codePage)
			if decoded != "" {
				onOutput(category, decoded)
			}
		}
		if err != nil {
			return
		}
	}
}
