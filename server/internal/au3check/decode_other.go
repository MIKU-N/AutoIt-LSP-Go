//go:build !windows

package au3check

import "os/exec"

// DecodeOutput converts raw AU3Check process output into a UTF-8 string.
// On non-Windows platforms it strips an optional UTF-8 BOM and returns string(raw).
func DecodeOutput(raw []byte, codePage string) string {
	if len(raw) == 0 {
		return ""
	}
	_ = codePage
	return string(stripUTF8BOM(raw))
}

func configureCommand(_ *exec.Cmd) {}
