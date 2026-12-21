package dap

import (
	"strings"
	"testing"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/parser"
)

func TestRuntimeScriptCleanAndNoTCP(t *testing.T) {
	src := RuntimeScript()
	if strings.TrimSpace(src) == "" {
		t.Fatal("RuntimeScript() returned empty string")
	}
	if strings.HasPrefix(src, utf8BOMBytes) {
		t.Error("embedded au3dap_runtime.au3 must not contain a UTF-8 BOM in source (BOM is written dynamically to shadow dir)")
	}
	if strings.Contains(src, "\r") {
		t.Error("embedded au3dap_runtime.au3 must use LF-only line endings")
	}

	lower := strings.ToLower(src)
	if strings.Contains(lower, "tcpstartup") || strings.Contains(lower, "tcpshutdown") {
		t.Error("au3dap_runtime.au3 must not use TCPStartup/TCPShutdown")
	}

	for i, line := range strings.Split(src, "\n") {
		if len(line) >= 4095 {
			t.Errorf("au3dap_runtime.au3 line %d exceeds AutoIt3 4095-char limit (%d chars)", i+1, len(line))
		}
		if strings.HasSuffix(line, " ") || strings.HasSuffix(line, "\t") {
			t.Errorf("au3dap_runtime.au3 line %d has trailing whitespace", i+1)
		}
	}
}

func TestRuntimeScriptParsesZeroErrorsAndMustDeclareVarsSafe(t *testing.T) {
	src := RuntimeScript()
	doc := parser.Parse("file:///__au3dap_runtime.au3", src)

	if len(doc.SyntaxErrors) > 0 {
		for _, err := range doc.SyntaxErrors {
			t.Errorf("syntax error at line %d: %s", err.Range.Start.Line+1, err.Message)
		}
		t.Fatalf("au3dap_runtime.au3 must parse with 0 syntax errors, got %d", len(doc.SyntaxErrors))
	}

	if !doc.HasIncludeOnce {
		t.Error("au3dap_runtime.au3 should include #include-once")
	}

	// Verify all functions and global variables use the __au3dap_ namespace prefix.
	funcSet := make(map[string]bool, len(doc.Functions))
	for _, fn := range doc.Functions {
		funcSet[fn.LowerName] = true
		if !strings.HasPrefix(fn.LowerName, "__au3dap_") {
			t.Errorf("runtime function %q must use __au3dap_ prefix", fn.Name)
		}
	}

	requiredFuncs := []string{
		"__au3dap_splitnames",
		"__au3dap_addglobals",
		"__au3dap_init",
		"__au3dap_enter",
		"__au3dap_leave",
		"__au3dap_wait",
		"__au3dap_addlocal",
		"__au3dap_consolewrite",
		"__au3dap_consolewriteerror",
		"__au3dap_shellexecute",
		"__au3dap_shellexecutewait",
		"__au3dap_onexit",
	}
	for _, req := range requiredFuncs {
		if !funcSet[req] {
			t.Errorf("required runtime function %q missing from au3dap_runtime.au3", req)
		}
	}

	// Static Opt("MustDeclareVars", 1) verification:
	// 1. No implicit global or implicit local declarations.
	// 2. Every variable reference resolves to an explicit Global, Local, or Param declaration.
	declaredGlobals := make(map[string]bool)
	declaredLocals := make(map[string]map[string]bool)

	for _, v := range doc.Variables {
		if v.Scope == parser.ScopeImplicitGlobal || v.Scope == parser.ScopeImplicitLocal {
			t.Errorf("undeclared implicit variable %q at line %d (scope=%s, func=%q)",
				v.Name, v.Range.Start.Line+1, v.Scope, v.FuncName)
		}
		if v.FuncName == "" || v.Scope == parser.ScopeGlobal {
			if !strings.HasPrefix(v.LowerName, "$__au3dap_") {
				t.Errorf("runtime global variable %q must use $__au3dap_ prefix", v.Name)
			}
			declaredGlobals[v.LowerName] = true
		} else {
			if declaredLocals[v.FuncName] == nil {
				declaredLocals[v.FuncName] = make(map[string]bool)
			}
			declaredLocals[v.FuncName][v.LowerName] = true
		}
	}

	for _, ref := range doc.References {
		if ref.Kind != parser.RefVariable {
			continue
		}
		if declaredGlobals[ref.LowerName] {
			continue
		}
		if ref.FuncName != "" && declaredLocals[ref.FuncName] != nil && declaredLocals[ref.FuncName][ref.LowerName] {
			continue
		}
		t.Errorf("variable reference %q at line %d (func=%q) is not explicitly declared (MustDeclareVars violation)",
			ref.Name, ref.Range.Start.Line+1, ref.FuncName)
	}

	// Verify runtime never registers ObjEvent (must not clobber user COM error handlers).
	for _, call := range doc.Calls {
		if call.LowerCallee == "objevent" {
			t.Errorf("au3dap_runtime.au3 must not call ObjEvent (line %d)", call.Range.Start.Line+1)
		}
	}

	// Verify no runtime function executing IsDeclared/Eval/Execute/Assign declares unprefixed
	// parameters or locals (which would shadow user Globals in AutoIt3).
	dynamicScopeFuncs := make(map[string]bool)
	for _, call := range doc.Calls {
		switch call.LowerCallee {
		case "isdeclared", "eval", "execute", "assign":
			if fn := doc.EnclosingFunction(call.Range.Start.Line); fn != nil {
				dynamicScopeFuncs[fn.LowerName] = true
			}
		}
	}
	if len(dynamicScopeFuncs) == 0 {
		t.Fatal("expected at least one runtime function calling IsDeclared/Eval/Execute/Assign")
	}
	for _, v := range doc.Variables {
		if v.FuncName != "" && dynamicScopeFuncs[v.FuncName] {
			if !strings.HasPrefix(v.LowerName, "$__au3dap_") {
				t.Errorf("variable %q in dynamic-scope function %q (line %d) must use $__au3dap_ prefix to avoid shadowing user Globals",
					v.Name, v.FuncName, v.Range.Start.Line+1)
			}
		}
	}
}

func TestRuntimeScriptRegressionGuards(t *testing.T) {
	src := RuntimeScript()

	// Guard #1: __au3dap_PopBufferedLine must not use ANSI BinaryToString(..., 1)
	// which corrupts byte offsets on DBCS Windows locales (CP936/CP932/CP949).
	if strings.Contains(src, "BinaryToString($__au3dap_ReadBin, 1)") {
		t.Error("__au3dap_PopBufferedLine must not use BinaryToString(..., 1) for LF scanning (breaks on DBCS locales)")
	}
	if !strings.Contains(src, `StringInStr($sHex, "0A"`) || !strings.Contains(src, `Mod($iPos, 2) = 1`) {
		t.Error("__au3dap_PopBufferedLine should scan raw hex byte boundaries for 0x0A")
	}

	// Guard #2: Map expansion must use dedicated $__au3dap_MapExpTmp so nested
	// __au3dap_IsMap calls inside __au3dap_BuildVarItem cannot clobber $__au3dap_TmpVal.
	if !strings.Contains(src, `Global $__au3dap_MapExpTmp = 0`) || !strings.Contains(src, `Execute("$__au3dap_MapExpTmp["`) {
		t.Error("__au3dap_ExpandValueJson must use dedicated $__au3dap_MapExpTmp for Map expansion")
	}
	if strings.Contains(src, `Execute("$__au3dap_TmpVal["`) {
		t.Error("__au3dap_ExpandValueJson must not reuse $__au3dap_TmpVal for Map indexing")
	}
}

func TestRuntimeScriptProtocolAndWin32PipeContract(t *testing.T) {
	src := RuntimeScript()

	mustContain := []string{
		// Win32 Named Pipe APIs & UTF-8 framing
		`kernel32.dll`,
		`WaitNamedPipeW`,
		`CreateFileW`,
		`ReadFile`,
		`WriteFile`,
		`PeekNamedPipe`,
		`CloseHandle`,
		`StringToBinary`,
		`BinaryToString`,
		`OnAutoItExitRegister("__au3dap_OnExit")`,
		// Runtime -> DAP message types and confirmed valueType field
		`"type":"hello"`,
		`"type":"elevating"`,
		`"type":"stopped"`,
		`"type":"output"`,
		`"type":"vars"`,
		`"type":"eval"`,
		`"type":"setvar"`,
		`"type":"exited"`,
		`"valueType":`,
		// DAP -> Runtime commands
		`Case "config"`,
		`Case "setBreakpoints"`,
		`Case "continue"`,
		`Case "next"`,
		`Case "stepIn"`,
		`Case "stepOut"`,
		`Case "pause"`,
		`Case "vars"`,
		`Case "eval"`,
		`Case "setvar"`,
		`Case "terminate"`,
		// Safe value formatting helpers
		`UBound`,
		`IsMap`,
		`MapKeys`,
		`IsDllStruct`,
		`IsBinary`,
		`IsHWnd`,
		`IsPtr`,
		`IsFunc`,
		`IsObj`,
		`ObjName`,
	}

	for _, needle := range mustContain {
		if !strings.Contains(src, needle) {
			t.Errorf("au3dap_runtime.au3 missing expected contract token %q", needle)
		}
	}
}
