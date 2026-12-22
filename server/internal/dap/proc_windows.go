//go:build windows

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
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/au3check"
	"golang.org/x/sys/windows"
)

var (
	shell32DLL        = windows.NewLazySystemDLL("shell32.dll")
	procShellExecuteW = shell32DLL.NewProc("ShellExecuteW")
)

// createShadowDir creates the per-session shadow directory for instrumented scripts.
// When crossUser is true, it prefers %ProgramData%\autoit-dap-* (outside User A's
// private profile, avoiding EFS/profile ACL barriers during Over-the-Shoulder UAC,
// "runasuser", or RunAs/RunAsWait handoffs), falling back to os.MkdirTemp if
// %ProgramData% is unavailable, and applies a protected inheritable DACL granting
// read/execute access to Authenticated Users (AU) while restricting modification
// and deletion to SYSTEM, Administrators, and the current user.
func createShadowDir(crossUser bool, logger *log.Logger) (string, error) {
	if !crossUser {
		return os.MkdirTemp("", "autoit-dap-*")
	}

	var dir string
	var err error
	tried := ""
	for _, envKey := range []string{"ProgramData", "ALLUSERSPROFILE"} {
		base := strings.TrimSpace(os.Getenv(envKey))
		if base == "" || strings.EqualFold(base, tried) {
			continue
		}
		tried = base
		dir, err = os.MkdirTemp(base, "autoit-dap-*")
		if err == nil {
			break
		}
		if logger != nil {
			logger.Printf("DEBUG failed to create shadow directory under %%%s%% (%q): %v", envKey, base, err)
		}
	}
	if dir == "" {
		dir, err = os.MkdirTemp("", "autoit-dap-*")
		if err != nil {
			return "", err
		}
	}

	if aclErr := applyShadowDirCrossUserACL(dir); aclErr != nil && logger != nil {
		logger.Printf("WARN failed to apply cross-user read ACL to shadow directory %q: %v", dir, aclErr)
	}
	return dir, nil
}

func applyShadowDirCrossUserACL(dir string) error {
	sidStr, err := currentUserSIDString()
	if err != nil {
		return err
	}

	sddl := fmt.Sprintf("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;%s)(A;OICI;GRGX;;;AU)", sidStr)
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return fmt.Errorf("build shadow dir security descriptor: %w", err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("extract shadow dir DACL: %w", err)
	}
	if dacl == nil {
		return errors.New("shadow dir security descriptor has nil DACL")
	}

	err = windows.SetNamedSecurityInfo(
		dir,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil,
		nil,
		dacl,
		nil,
	)
	runtime.KeepAlive(sd)
	if err != nil {
		return fmt.Errorf("SetNamedSecurityInfo(%s): %w", dir, err)
	}
	return nil
}

func startPlatformProcess(ctx context.Context, cfg processConfig) (runningProcess, error) {
	if cfg.RunAsAdmin {
		return startElevatedProcessWindows(cfg), nil
	}
	return startNormalProcessWindows(cfg)
}

type normalWinProcess struct {
	cmd   *exec.Cmd
	pid   int
	ioWg  sync.WaitGroup
	waitM sync.Once
	code  int
	err   error
}

func startNormalProcessWindows(cfg processConfig) (runningProcess, error) {
	args := make([]string, 0, len(cfg.Args)+2)
	args = append(args, "/ErrorStdOut", cfg.ShadowEntry)
	args = append(args, cfg.Args...)

	cmd := exec.Command(cfg.ExePath, args...)
	if cfg.Cwd != "" {
		cmd.Dir = cfg.Cwd
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NO_WINDOW,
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

	p := &normalWinProcess{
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

func (p *normalWinProcess) PID() int {
	return p.pid
}

func (p *normalWinProcess) Wait() (int, error) {
	p.waitM.Do(func() {
		// Drain stdout/stderr completely before returning so /ErrorStdOut lines are
		// emitted and remapped before the session processes exit/termination.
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

func (p *normalWinProcess) KillTree(pid int) error {
	target := pid
	if target <= 0 {
		target = p.pid
	}
	return killProcessTree(target)
}

// elevatedWinProcess launches AutoIt3 via shell32.dll ShellExecuteW("runas") inside Wait()
// so DAP `launch` responds immediately while the Windows UAC dialog is visible.
type elevatedWinProcess struct {
	cfg   processConfig
	waitM sync.Once
	err   error
}

func startElevatedProcessWindows(cfg processConfig) runningProcess {
	return &elevatedWinProcess{cfg: cfg}
}

func (p *elevatedWinProcess) PID() int {
	return 0
}

func (p *elevatedWinProcess) Wait() (int, error) {
	p.waitM.Do(func() {
		p.err = shellExecuteRunAs(p.cfg)
	})
	if p.err != nil {
		return 1, p.err
	}
	return 0, nil
}

func (p *elevatedWinProcess) KillTree(pid int) error {
	return killProcessTree(pid)
}

func shellExecuteRunAs(cfg processConfig) error {
	if err := procShellExecuteW.Find(); err != nil {
		return fmt.Errorf("resolve shell32.dll ShellExecuteW: %w", err)
	}

	verbPtr, err := windows.UTF16PtrFromString("runas")
	if err != nil {
		return err
	}
	filePtr, err := windows.UTF16PtrFromString(cfg.ExePath)
	if err != nil {
		return err
	}

	params := buildWindowsParams(cfg.ShadowEntry, cfg.Args)
	paramsPtr, err := windows.UTF16PtrFromString(params)
	if err != nil {
		return err
	}

	var dirPtr *uint16
	if cfg.Cwd != "" {
		dirPtr, err = windows.UTF16PtrFromString(cfg.Cwd)
		if err != nil {
			return err
		}
	}

	r1, _, lastErr := procShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verbPtr)),
		uintptr(unsafe.Pointer(filePtr)),
		uintptr(unsafe.Pointer(paramsPtr)),
		uintptr(unsafe.Pointer(dirPtr)),
		uintptr(windows.SW_SHOWNORMAL),
	)
	runtime.KeepAlive(verbPtr)
	runtime.KeepAlive(filePtr)
	runtime.KeepAlive(paramsPtr)
	runtime.KeepAlive(dirPtr)

	if r1 <= 32 {
		if r1 == 5 || errors.Is(lastErr, windows.ERROR_CANCELLED) {
			return fmt.Errorf("%w: ShellExecuteW returned %d (%v)", ErrElevationCancelled, r1, lastErr)
		}
		return fmt.Errorf("ShellExecuteW(runas) failed with code %d: %v", r1, lastErr)
	}
	return nil
}

func buildWindowsParams(shadowEntry string, args []string) string {
	parts := make([]string, 0, len(args)+2)
	parts = append(parts, "/ErrorStdOut", syscall.EscapeArg(shadowEntry))
	for _, a := range args {
		parts = append(parts, syscall.EscapeArg(a))
	}
	return strings.Join(parts, " ")
}

func killProcessTree(pid int) error {
	if pid <= 0 {
		return nil
	}

	// Perform a locale-independent UAC / privilege check before invoking taskkill.
	h, openErr := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid))
	if openErr != nil {
		if errors.Is(openErr, windows.ERROR_ACCESS_DENIED) {
			return fmt.Errorf("%w: cannot terminate PID %d", ErrAccessDenied, pid)
		}
		if errors.Is(openErr, windows.ERROR_INVALID_PARAMETER) {
			return nil
		}
	} else {
		_ = windows.CloseHandle(h)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "taskkill", "/PID", strconv.Itoa(pid), "/T", "/F")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NO_WINDOW,
	}
	rawOut, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}

	out := au3check.DecodeOutput(rawOut, "")
	lower := strings.ToLower(out)
	if strings.Contains(lower, "access is denied") || strings.Contains(out, "拒绝访问") {
		return fmt.Errorf("%w: taskkill PID %d: %s", ErrAccessDenied, pid, strings.TrimSpace(out))
	}
	if strings.Contains(lower, "not found") || strings.Contains(lower, "not running") {
		return nil
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok && exitErr.ExitCode() == 128 {
		// Exit code 128 indicates the target PID had already exited.
		return nil
	}
	return fmt.Errorf("taskkill PID %d failed: %w (%s)", pid, err, strings.TrimSpace(out))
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
