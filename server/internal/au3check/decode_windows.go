//go:build windows

package au3check

import (
	"os/exec"
	"runtime"
	"syscall"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/windows"
)

const createNoWindow = 0x08000000

var (
	kernel32DLL             = windows.NewLazySystemDLL("kernel32.dll")
	procGetACP              = kernel32DLL.NewProc("GetACP")
	procMultiByteToWideChar = kernel32DLL.NewProc("MultiByteToWideChar")
)

// DecodeOutput converts raw AU3Check process output into a UTF-8 string.
//
// When codePage is "" or "auto", DecodeOutput first strips an optional UTF-8 BOM
// and checks whether raw is already valid UTF-8. If not, it queries the active
// Windows ANSI code page via kernel32.dll GetACP and decodes via MultiByteToWideChar
// (accurately handling CP936/GBK, CP950/Big5, CP932/Shift-JIS, CP1252, etc.).
// Explicit code pages such as "936", "cp936", "gbk", "65001", "utf8", and "utf-8"
// are decoded directly via MultiByteToWideChar.
func DecodeOutput(raw []byte, codePage string) string {
	if len(raw) == 0 {
		return ""
	}

	cp, isAuto, ok := parseCodePage(codePage)
	if !ok {
		isAuto = true
	}

	if isAuto {
		trimmed := stripUTF8BOM(raw)
		if utf8.Valid(trimmed) {
			return string(trimmed)
		}
		cp = getACP()
	}

	if cp == cpUTF8 {
		trimmed := stripUTF8BOM(raw)
		if len(trimmed) == 0 {
			return ""
		}
		if utf8.Valid(trimmed) {
			return string(trimmed)
		}
		if decoded, ok := multiByteToUTF8(cpUTF8, trimmed); ok {
			return stripUTF8BOMString(decoded)
		}
		return string(trimmed)
	}

	if decoded, ok := multiByteToUTF8(cp, raw); ok {
		return stripUTF8BOMString(decoded)
	}

	// Fallback if MultiByteToWideChar cannot decode with the requested code page.
	return string(stripUTF8BOM(raw))
}

func getACP() uint32 {
	if err := procGetACP.Find(); err != nil {
		return cpUTF8
	}
	r1, _, _ := procGetACP.Call()
	cp := uint32(r1)
	if cp == 0 {
		return cpUTF8
	}
	return cp
}

func multiByteToUTF8(cp uint32, raw []byte) (string, bool) {
	if len(raw) == 0 {
		return "", true
	}
	if err := procMultiByteToWideChar.Find(); err != nil {
		return "", false
	}

	// Query required UTF-16 buffer length (dwFlags=0 works across all code pages including UTF-8 & GB18030).
	r1, _, _ := procMultiByteToWideChar.Call(
		uintptr(cp),
		0,
		uintptr(unsafe.Pointer(&raw[0])),
		uintptr(len(raw)),
		0,
		0,
	)
	runtime.KeepAlive(raw)

	needed := int(int32(r1))
	if needed <= 0 {
		return "", false
	}

	wide := make([]uint16, needed)
	r2, _, _ := procMultiByteToWideChar.Call(
		uintptr(cp),
		0,
		uintptr(unsafe.Pointer(&raw[0])),
		uintptr(len(raw)),
		uintptr(unsafe.Pointer(&wide[0])),
		uintptr(len(wide)),
	)
	runtime.KeepAlive(raw)
	runtime.KeepAlive(wide)

	written := int(int32(r2))
	if written <= 0 {
		return "", false
	}
	if written > len(wide) {
		written = len(wide)
	}

	return string(utf16.Decode(wide[:written])), true
}

// configureCommand prevents flashing console windows when spawning AU3Check.exe on Windows.
func configureCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindow,
	}
}
