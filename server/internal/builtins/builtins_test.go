package builtins

import (
	"strings"
	"testing"
)

func TestLoadAndDefault(t *testing.T) {
	reg, err := Load()
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if reg == nil {
		t.Fatal("Load() returned nil Registry")
	}

	def1 := Default()
	def2 := Default()
	if def1 != def2 {
		t.Fatal("Default() must return the same cached singleton instance")
	}

	if got := reg.SignatureCount(); got < 3400 {
		t.Errorf("SignatureCount() = %d, want >= 3400", got)
	}
	if got := reg.HoverCount(); got < 5200 {
		t.Errorf("HoverCount() = %d, want >= 5200", got)
	}
	if got := reg.CompletionCount(); got < 5400 {
		t.Errorf("CompletionCount() = %d, want >= 5400", got)
	}
}

func TestLookupFunctionCaseInsensitive(t *testing.T) {
	reg := Default()

	// Built-in core function
	for _, query := range []string{"MsgBox", "msgbox", "MSGBOX"} {
		sig, ok := reg.LookupFunction(query)
		if !ok || sig == nil {
			t.Fatalf("LookupFunction(%q) not found", query)
		}
		if sig.Name != "MsgBox" {
			t.Errorf("LookupFunction(%q).Name = %q, want %q", query, sig.Name, "MsgBox")
		}
		if len(sig.Params) < 3 {
			t.Errorf("MsgBox params = %d, want >= 3", len(sig.Params))
		}
		if sig.Documentation == "" {
			t.Errorf("MsgBox documentation should be non-empty")
		}
		if sig.RequiredInclude != "" {
			t.Errorf("MsgBox RequiredInclude = %q, want empty", sig.RequiredInclude)
		}
	}

	// UDF function with RequiredInclude
	udf, ok := reg.LookupFunction("_arrayadd")
	if !ok || udf == nil {
		t.Fatal("LookupFunction(_arrayadd) not found")
	}
	if udf.Name != "_ArrayAdd" {
		t.Errorf("udf.Name = %q, want _ArrayAdd", udf.Name)
	}
	if udf.RequiredInclude != "Array.au3" {
		t.Errorf("_ArrayAdd RequiredInclude = %q, want Array.au3", udf.RequiredInclude)
	}
	if len(udf.Params) == 0 {
		t.Error("_ArrayAdd should have parameter docs")
	}

	// WinAPIEx function with RequiredInclude
	winapi, ok := reg.LookupFunction("_winapi_clsidfromprogid")
	if !ok || winapi == nil {
		t.Fatal("LookupFunction(_winapi_clsidfromprogid) not found")
	}
	if winapi.RequiredInclude != "WinAPICom.au3" {
		t.Errorf("_WinAPI_CLSIDFromProgID RequiredInclude = %q, want WinAPICom.au3", winapi.RequiredInclude)
	}

	// Normalized include filename typo check (WinAPITheme.au3)
	themeFn, ok := reg.LookupFunction("_WinAPI_OpenThemeData")
	if !ok || themeFn == nil {
		t.Fatal("LookupFunction(_WinAPI_OpenThemeData) not found")
	}
	if themeFn.RequiredInclude != "WinAPITheme.au3" {
		t.Errorf("_WinAPI_OpenThemeData RequiredInclude = %q, want WinAPITheme.au3", themeFn.RequiredInclude)
	}

	// Keywords and macros must not match LookupFunction (prevents bogus signature help)
	for _, nonFunc := range []string{"If", "@CRLF", "$MB_OK", "NonExistentFunc12345", ""} {
		if sig, ok := reg.LookupFunction(nonFunc); ok || sig != nil {
			t.Errorf("LookupFunction(%q) unexpectedly matched %+v", nonFunc, sig)
		}
	}
}

func TestLookupHoverAllCategories(t *testing.T) {
	reg := Default()

	cases := []struct {
		query       string
		wantName    string
		wantKind    int
		wantInclude string
		wantSig     bool
	}{
		{"msgbox", "MsgBox", 3, "", true},
		{"_ARRAYADD", "_ArrayAdd", 3, "Array.au3", true},
		{"@crlf", "@CRLF", 6, "", false},
		{"if", "If", 14, "", false},
		{"#pragma", "#pragma", 14, "", false},
		{"$mb_ok", "$MB_OK", 21, "MsgBoxConstants.au3", false},
		{"$bs_checkbox", "$BS_CHECKBOX", 21, "ButtonConstants.au3", false},
		{"#autoit3wrapper_usex64", "#AutoIt3Wrapper_UseX64", 14, "", false},
	}

	for _, tc := range cases {
		h, ok := reg.LookupHover(tc.query)
		if !ok || h == nil {
			t.Fatalf("LookupHover(%q) not found", tc.query)
		}
		if h.Name != tc.wantName {
			t.Errorf("LookupHover(%q).Name = %q, want %q", tc.query, h.Name, tc.wantName)
		}
		if h.Kind != tc.wantKind {
			t.Errorf("LookupHover(%q).Kind = %d, want %d", tc.query, h.Kind, tc.wantKind)
		}
		if h.RequiredInclude != tc.wantInclude {
			t.Errorf("LookupHover(%q).RequiredInclude = %q, want %q", tc.query, h.RequiredInclude, tc.wantInclude)
		}
		if tc.wantSig && h.Signature == "" {
			t.Errorf("LookupHover(%q).Signature should be non-empty", tc.query)
		}
		if h.Documentation == "" {
			t.Errorf("LookupHover(%q).Documentation should be non-empty", tc.query)
		}
		md := h.Markdown()
		if md == "" {
			t.Errorf("LookupHover(%q).Markdown() should be non-empty", tc.query)
		}
		if tc.wantInclude != "" && !strings.Contains(strings.ToLower(md), strings.ToLower(tc.wantInclude)) {
			t.Errorf("LookupHover(%q).Markdown() missing include %q:\n%s", tc.query, tc.wantInclude, md)
		}
	}
}

func TestCompletionsIntegrityAndSnippets(t *testing.T) {
	reg := Default()
	items := reg.Completions()
	if len(items) < 5400 {
		t.Fatalf("len(Completions()) = %d, want >= 5400", len(items))
	}

	withInclude := 0
	withSnippet := 0
	for _, it := range items {
		if it.Label == "" {
			t.Fatal("found completion entry with empty Label")
		}
		if it.Kind < 1 || it.Kind > 25 {
			t.Errorf("completion %q has invalid LSP kind %d (want 1..25)", it.Label, it.Kind)
		}
		if it.RequiredInclude != "" {
			withInclude++
			if !strings.HasSuffix(strings.ToLower(it.RequiredInclude), ".au3") {
				t.Errorf("completion %q has non-.au3 RequiredInclude %q", it.Label, it.RequiredInclude)
			}
		}
		if it.IsSnippet {
			withSnippet++
			if it.InsertText == "" {
				t.Errorf("snippet completion %q has empty InsertText", it.Label)
			}
		}
	}

	if withInclude < 4500 {
		t.Errorf("completions with RequiredInclude = %d, want >= 4500", withInclude)
	}
	if withSnippet < 20 {
		t.Errorf("snippet completions = %d, want >= 20", withSnippet)
	}

	pragma, ok := reg.LookupCompletion("#PRAGMA")
	if !ok || pragma == nil {
		t.Fatal("LookupCompletion(#PRAGMA) not found")
	}
	if !pragma.IsSnippet || !strings.Contains(pragma.InsertText, "${1:") {
		t.Errorf("#pragma snippet not preserved: %+v", pragma)
	}
}

func TestIsBuiltin(t *testing.T) {
	reg := Default()

	for _, name := range []string{"MsgBox", "msgbox", "_ArrayAdd", "@CRLF", "EndFunc", "$MB_OK", "#AutoIt3Wrapper_UseX64", "{CAPSLOCK}"} {
		if !reg.IsBuiltin(name) {
			t.Errorf("IsBuiltin(%q) = false, want true", name)
		}
	}
	for _, name := range []string{"", "MyCustomUserFunc", "$myLocalVar"} {
		if reg.IsBuiltin(name) {
			t.Errorf("IsBuiltin(%q) = true, want false", name)
		}
	}

	var nilReg *Registry
	if nilReg.IsBuiltin("MsgBox") {
		t.Error("nil Registry IsBuiltin should return false")
	}
	if _, ok := nilReg.LookupFunction("MsgBox"); ok {
		t.Error("nil Registry LookupFunction should return false")
	}
	if _, ok := nilReg.LookupHover("MsgBox"); ok {
		t.Error("nil Registry LookupHover should return false")
	}
}
