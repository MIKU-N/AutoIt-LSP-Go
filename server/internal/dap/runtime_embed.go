package dap

import (
	_ "embed"
	"strings"
)

//go:embed runtime/au3dap_runtime.au3
var au3dapRuntimeScript string

// RuntimeScript returns the embedded pure-AutoIt3 debug runtime source (without UTF-8 BOM, LF-only).
func RuntimeScript() string {
	s := strings.ReplaceAll(au3dapRuntimeScript, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}
