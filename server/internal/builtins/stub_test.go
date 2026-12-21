package builtins

import (
	"strings"
	"testing"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/lexer"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/parser"
)

func TestExtraConstantsMergedWithoutOverwriting(t *testing.T) {
	reg := Default()

	cases := []struct {
		name        string
		wantInclude string
	}{
		{"$GUI_EVENT_CLOSE", "GUIConstantsEx.au3"},
		{"$GUI_SHOW", "GUIConstantsEx.au3"},
		{"$GUI_HIDE", "GUIConstantsEx.au3"},
		{"$GUI_ENABLE", "GUIConstantsEx.au3"},
		{"$GUI_DISABLE", "GUIConstantsEx.au3"},
		{"$GUI_CHECKED", "GUIConstantsEx.au3"},
		{"$GUI_UNCHECKED", "GUIConstantsEx.au3"},
		{"$GUI_FOCUS", "GUIConstantsEx.au3"},
		{"$GUI_BKCOLOR_TRANSPARENT", "GUIConstantsEx.au3"},
		{"$GUI_DOCKALL", "GUIConstantsEx.au3"},
		{"$GUI_DOCKAUTO", "GUIConstantsEx.au3"},
		{"$GUI_DOCKLEFT", "GUIConstantsEx.au3"},
		{"$GUI_DOCKRIGHT", "GUIConstantsEx.au3"},
		{"$GUI_DOCKTOP", "GUIConstantsEx.au3"},
		{"$GUI_DOCKBOTTOM", "GUIConstantsEx.au3"},
		{"$GUI_DOCKWIDTH", "GUIConstantsEx.au3"},
		{"$GUI_DOCKHEIGHT", "GUIConstantsEx.au3"},
		{"$GUI_DOCKHCENTER", "GUIConstantsEx.au3"},
		{"$GUI_DOCKVCENTER", "GUIConstantsEx.au3"},
		{"$GUI_DOCKSIZE", "GUIConstantsEx.au3"},
		{"$GUI_DOCKBORDERS", "GUIConstantsEx.au3"},
		{"$GUI_DOCKMENUBAR", "GUIConstantsEx.au3"},
		{"$GUI_DOCKSTATEBAR", "GUIConstantsEx.au3"},
		{"$GUI_DOCKNONE", "GUIConstantsEx.au3"},
		{"$GUI_SS_DEFAULT_GUI", "GUIConstantsEx.au3"},
		{"$STDOUT_CHILD", "AutoItConstants.au3"},
		{"$STDERR_CHILD", "AutoItConstants.au3"},
		{"$STDERR_MERGED", "AutoItConstants.au3"},
		{"$STDIN_CHILD", "AutoItConstants.au3"},
		{"$OPT_COORDSRELATIVE", "AutoItConstants.au3"},
		{"$UBOUND_DIMENSIONS", "AutoItConstants.au3"},
		{"$UBOUND_ROWS", "AutoItConstants.au3"},
		{"$UBOUND_COLUMNS", "AutoItConstants.au3"},
		{"$COLOR_BLACK", "ColorConstants.au3"},
		{"$COLOR_WHITE", "ColorConstants.au3"},
		{"$COLOR_RED", "ColorConstants.au3"},
		{"$COLOR_GREEN", "ColorConstants.au3"},
		{"$COLOR_BLUE", "ColorConstants.au3"},
		{"$COLOR_YELLOW", "ColorConstants.au3"},
		{"$COLOR_GRAY", "ColorConstants.au3"},
		{"$BS_PUSHBUTTON", "ButtonConstants.au3"},
		{"$BS_DEFPUSHBUTTON", "ButtonConstants.au3"},
		{"$BS_CHECKBOX", "ButtonConstants.au3"},
		{"$BS_AUTOCHECKBOX", "ButtonConstants.au3"},
		{"$BS_RADIOBUTTON", "ButtonConstants.au3"},
		{"$BS_GROUPBOX", "ButtonConstants.au3"},
		{"$SE_UTF8", "StringConstants.au3"},
		{"$SE_UTF16", "StringConstants.au3"},
		{"$WS_CAPTION", "WindowsConstants.au3"},
		{"$WS_SYSMENU", "WindowsConstants.au3"},
		{"$WS_EX_TOPMOST", "WindowsConstants.au3"},
		{"$WS_EX_ACCEPTFILES", "WindowsConstants.au3"},
		{"$WS_EX_TOOLWINDOW", "WindowsConstants.au3"},
	}

	for _, tc := range cases {
		if !reg.IsBuiltin(tc.name) {
			t.Errorf("IsBuiltin(%q) = false, want true", tc.name)
		}
		comp, ok := reg.LookupCompletion(strings.ToLower(tc.name))
		if !ok || comp == nil {
			t.Fatalf("LookupCompletion(%q) not found", tc.name)
		}
		if comp.RequiredInclude != tc.wantInclude {
			t.Errorf("LookupCompletion(%q).RequiredInclude = %q, want %q", tc.name, comp.RequiredInclude, tc.wantInclude)
		}
		hov, ok := reg.LookupHover(strings.ToUpper(tc.name))
		if !ok || hov == nil {
			t.Fatalf("LookupHover(%q) not found", tc.name)
		}
		if hov.RequiredInclude != tc.wantInclude {
			t.Errorf("LookupHover(%q).RequiredInclude = %q, want %q", tc.name, hov.RequiredInclude, tc.wantInclude)
		}
	}

	// Verify existing builtins.json.gz entry ($BS_CHECKBOX) was NOT overwritten by extra_constants.
	bsCheck, ok := reg.LookupHover("$BS_CHECKBOX")
	if !ok || bsCheck == nil {
		t.Fatal("$BS_CHECKBOX hover missing")
	}
	if bsCheck.Signature != "" {
		t.Errorf("expected existing $BS_CHECKBOX hover from builtins.json.gz to remain untouched, got Signature=%q", bsCheck.Signature)
	}
}

func TestVirtualStubGenerationDeterministicAndValidSyntax(t *testing.T) {
	reg1, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	reg2, err := Load()
	if err != nil {
		t.Fatalf("second Load() error: %v", err)
	}

	stub1 := reg1.VirtualStub()
	stub2 := reg2.VirtualStub()
	if stub1 == nil || stub2 == nil {
		t.Fatal("VirtualStub() returned nil")
	}
	if stub1.URI != VirtualStubURI {
		t.Fatalf("stub.URI = %q, want %q", stub1.URI, VirtualStubURI)
	}
	if stub1.Content == "" {
		t.Fatal("stub.Content is empty")
	}
	if stub1.Content != stub2.Content {
		t.Fatal("VirtualStub() content is not deterministic across loads")
	}

	if stub1.FunctionCount() < 3400 {
		t.Errorf("FunctionCount() = %d, want >= 3400", stub1.FunctionCount())
	}
	if stub1.MacroCount() < 90 {
		t.Errorf("MacroCount() = %d, want >= 90", stub1.MacroCount())
	}
	if stub1.ConstantCount() < 1700 {
		t.Errorf("ConstantCount() = %d, want >= 1700", stub1.ConstantCount())
	}

	// Parse the generated stub with the AutoIt3 parser: must produce 0 syntax errors.
	doc := parser.Parse(stub1.URI, stub1.Content)
	if len(doc.SyntaxErrors) != 0 {
		limit := len(doc.SyntaxErrors)
		if limit > 10 {
			limit = 10
		}
		t.Fatalf("VirtualStub generated %d syntax errors (first %d): %+v", len(doc.SyntaxErrors), limit, doc.SyntaxErrors[:limit])
	}

	// Verify exact UTF-16 range extraction for native functions, macros, constants, and UDFs.
	li := lexer.NewLineIndex(stub1.Content)
	sliceRange := func(r StubRange) string {
		s := li.OffsetAt(r.StartLine, r.StartChar)
		e := li.OffsetAt(r.EndLine, r.EndChar)
		return stub1.Content[s:e]
	}

	funcChecks := []struct {
		query   string
		want    string
		wantURL string
	}{
		{"msgbox", "MsgBox", "https://www.autoitscript.com/autoit3/docs/functions/MsgBox.htm"},
		{"StringSplit", "StringSplit", "https://www.autoitscript.com/autoit3/docs/functions/StringSplit.htm"},
		{"AdlibRegister", "AdlibRegister", "https://www.autoitscript.com/autoit3/docs/functions/AdlibRegister.htm"},
		{"MouseClick", "MouseClick", "https://www.autoitscript.com/autoit3/docs/functions/MouseClick.htm"},
		{"_arrayadd", "_ArrayAdd", "https://www.autoitscript.com/autoit3/docs/libfunctions/_ArrayAdd.htm"},
		{"_WinAPI_CreateFile", "_WinAPI_CreateFile", "https://www.autoitscript.com/autoit3/docs/libfunctions/_WinAPI_CreateFile.htm"},
	}
	for _, tc := range funcChecks {
		r, ok := stub1.LookupFunctionRange(tc.query)
		if !ok {
			t.Fatalf("LookupFunctionRange(%q) not found", tc.query)
		}
		if got := sliceRange(r); got != tc.want {
			t.Errorf("LookupFunctionRange(%q) sliced %q, want %q (line=%q)", tc.query, got, tc.want, li.LineText(r.StartLine))
		}
		lineText := li.LineText(r.StartLine)
		if !strings.HasPrefix(lineText, "Func "+tc.want+"(") {
			t.Errorf("expected Func declaration on line %d, got %q", r.StartLine, lineText)
		}
		prevLine := li.LineText(r.StartLine - 1)
		if !strings.Contains(prevLine, tc.wantURL) {
			t.Errorf("expected docs URL %q on line %d, got %q", tc.wantURL, r.StartLine-1, prevLine)
		}
	}

	for _, macro := range []string{"@ScriptDir", "@error", "@CRLF", "@SW_SHOW"} {
		r, ok := stub1.LookupMacroRange(strings.ToLower(macro))
		if !ok {
			t.Fatalf("LookupMacroRange(%q) not found", macro)
		}
		if got := sliceRange(r); !strings.EqualFold(got, macro) {
			t.Errorf("LookupMacroRange(%q) sliced %q, want %q", macro, got, macro)
		}
		prevLine := li.LineText(r.StartLine - 1)
		if !strings.Contains(prevLine, autoitDocsMacrosURL) {
			t.Errorf("expected macro docs URL on line %d, got %q", r.StartLine-1, prevLine)
		}
	}

	for _, cn := range []string{"$GUI_EVENT_CLOSE", "$STDOUT_CHILD", "$COLOR_RED", "$MB_OK"} {
		r, ok := stub1.LookupConstantRange(strings.ToLower(cn))
		if !ok {
			t.Fatalf("LookupConstantRange(%q) not found", cn)
		}
		if got := sliceRange(r); got != cn {
			t.Errorf("LookupConstantRange(%q) sliced %q, want %q", cn, got, cn)
		}
		lineText := li.LineText(r.StartLine)
		if !strings.HasPrefix(lineText, "Global Const "+cn+" = ") {
			t.Errorf("expected Global Const line for %s, got %q", cn, lineText)
		}
	}
}

func TestVirtualStubURIMatching(t *testing.T) {
	validURIs := []string{
		"autoit-builtin:///builtins.au3",
		"AUTOIT-BUILTIN:///Builtins.au3",
		"autoit-builtin:/builtins.au3",
		"autoit-builtin:builtins.au3",
	}
	for _, u := range validURIs {
		if !IsVirtualStubURI(u) {
			t.Errorf("IsVirtualStubURI(%q) = false, want true", u)
		}
		if !IsBuiltinStubDocumentURI(u) {
			t.Errorf("IsBuiltinStubDocumentURI(%q) = false, want true", u)
		}
	}

	invalidStubURIs := []string{
		"",
		"file:///builtins.au3",
		"untitled:builtins.au3",
		"autoit-builtin:///other.au3",
		"autoit-builtin:///sub/builtins.au3",
	}
	for _, u := range invalidStubURIs {
		if IsBuiltinStubDocumentURI(u) {
			t.Errorf("IsBuiltinStubDocumentURI(%q) = true, want false", u)
		}
	}
}
