package dap

import _ "embed"

//go:embed runtime/au3dap_runtime.au3
var au3dapRuntimeScript string

// RuntimeScript returns the embedded pure-AutoIt3 debug runtime source (without UTF-8 BOM).
func RuntimeScript() string {
	return au3dapRuntimeScript
}
