package parser

import (
	"reflect"
	"runtime"
	"strings"
	"testing"
	"unsafe"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/lexer"
)

func TestParse_FunctionsVolatileParamsAndDocComments(t *testing.T) {
	src := strings.Join([]string{
		`Global $g_Init = 1 ; trailing comment must NOT be attached to next Func`,
		`Func _NoDoc()`,
		`    Return 0`,
		`EndFunc`,
		``,
		`; #FUNCTION# ====================`,
		`; Name...........: _Compute`,
		`; Description ...: Computes value`,
		`; ===============================`,
		`Volatile Func _Compute(ByRef $aOut, Const $sName = ")*',", _`,
		`    $iFlag = Default)`,
		`    Return $iFlag`,
		`EndFunc`,
		``,
		`Func Volatile _PostVolatile($x)`,
		`    Return $x`,
		`EndFunc`,
	}, "\n")

	doc := Parse("file:///test.au3", src)
	if len(doc.SyntaxErrors) != 0 {
		t.Fatalf("unexpected syntax errors: %+v", doc.SyntaxErrors)
	}
	if len(doc.Functions) != 3 {
		t.Fatalf("got %d functions, want 3: %+v", len(doc.Functions), doc.Functions)
	}

	// Function 0: _NoDoc should NOT steal trailing comment from line 0.
	f0 := doc.Functions[0]
	if f0.Name != "_NoDoc" || f0.LowerName != "_nodoc" || f0.Volatile {
		t.Fatalf("f0 = %+v", f0)
	}
	if f0.DocComment != "" {
		t.Errorf("f0.DocComment = %q, want empty (must not steal inline comment)", f0.DocComment)
	}
	if f0.Range.Start.Line != 1 || f0.EndLine != 3 || f0.BodyStartLine != 2 {
		t.Errorf("f0 lines = start:%d body:%d end:%d, want 1/2/3", f0.Range.Start.Line, f0.BodyStartLine, f0.EndLine)
	}

	// Function 1: Volatile Func _Compute across `_` continuation with tricky default string.
	f1 := doc.Functions[1]
	if f1.Name != "_Compute" || !f1.Volatile {
		t.Fatalf("f1 = %+v, want Volatile _Compute", f1)
	}
	if !strings.Contains(f1.DocComment, "#FUNCTION#") || !strings.Contains(f1.DocComment, "Computes value") {
		t.Errorf("f1.DocComment = %q, expected #FUNCTION# header", f1.DocComment)
	}
	if f1.Range.Start.Line != 9 || f1.BodyStartLine != 11 || f1.EndLine != 12 {
		t.Errorf("f1 lines = start:%d body:%d end:%d, want 9/11/12", f1.Range.Start.Line, f1.BodyStartLine, f1.EndLine)
	}
	if len(f1.Params) != 3 {
		t.Fatalf("f1 params = %d, want 3: %+v", len(f1.Params), f1.Params)
	}
	if f1.Params[0].Name != "$aOut" || !f1.Params[0].ByRef || f1.Params[0].Const || f1.Params[0].HasDefault {
		t.Errorf("param[0] = %+v", f1.Params[0])
	}
	if f1.Params[1].Name != "$sName" || f1.Params[1].ByRef || !f1.Params[1].Const || !f1.Params[1].HasDefault || f1.Params[1].DefaultText != `")*',"` {
		t.Errorf("param[1] = %+v", f1.Params[1])
	}
	if f1.Params[2].Name != "$iFlag" || !f1.Params[2].HasDefault || f1.Params[2].DefaultText != "Default" {
		t.Errorf("param[2] = %+v", f1.Params[2])
	}

	// Function 2: Func Volatile _PostVolatile
	f2 := doc.Functions[2]
	if f2.Name != "_PostVolatile" || !f2.Volatile || len(f2.Params) != 1 {
		t.Fatalf("f2 = %+v, want Volatile _PostVolatile($x)", f2)
	}

	// EnclosingFunction check
	if got := doc.EnclosingFunction(0); got != nil {
		t.Errorf("EnclosingFunction(0) = %+v, want nil", got)
	}
	if got := doc.EnclosingFunction(11); got == nil || got.Name != "_Compute" {
		t.Errorf("EnclosingFunction(11) = %+v, want _Compute", got)
	}
	if got := doc.EnclosingFunction(15); got == nil || got.Name != "_PostVolatile" {
		t.Errorf("EnclosingFunction(15) = %+v, want _PostVolatile", got)
	}
}

func TestParse_VariablesNonFalsePositiveEnumAndBareAssignments(t *testing.T) {
	src := strings.Join([]string{
		`Global Const $A = 1, $B = 2`,
		`Global Enum Step *2 $BIT0 = 1, $BIT1, $BIT2`,
		`$implicitGlobal = 42`,
		`$implicitGlobal = 99`,
		`Func TestVars($p)`,
		`    Local Static $sCount = 0`,
		`    Local $r = Foo($x, $y), $r2 = Bar($z)`,
		`    $implicitLocal = $r + $p`,
		`    $implicitLocal = 2`,
		`    $implicitGlobal = 3`,
		`    For $i = 1 To 10`,
		`        ConsoleWrite($i)`,
		`    Next`,
		`EndFunc`,
	}, "\n")

	doc := Parse("file:///vars.au3", src)
	if len(doc.SyntaxErrors) != 0 {
		t.Fatalf("unexpected errors: %+v", doc.SyntaxErrors)
	}

	type varCheck struct {
		name     string
		scope    VarScope
		isConst  bool
		isEnum   bool
		funcName string
	}
	var got []varCheck
	for _, v := range doc.Variables {
		got = append(got, varCheck{
			name:     v.Name,
			scope:    v.Scope,
			isConst:  v.IsConst,
			isEnum:   v.IsEnum,
			funcName: v.FuncName,
		})
	}

	want := []varCheck{
		{"$A", ScopeGlobal, true, false, ""},
		{"$B", ScopeGlobal, true, false, ""},
		{"$BIT0", ScopeGlobal, false, true, ""},
		{"$BIT1", ScopeGlobal, false, true, ""},
		{"$BIT2", ScopeGlobal, false, true, ""},
		{"$implicitGlobal", ScopeImplicitGlobal, false, false, ""},
		{"$p", ScopeParam, false, false, "testvars"},
		{"$sCount", ScopeLocal, false, false, "testvars"},
		{"$r", ScopeLocal, false, false, "testvars"},
		{"$r2", ScopeLocal, false, false, "testvars"},
		{"$implicitLocal", ScopeImplicitLocal, false, false, "testvars"},
		{"$i", ScopeLocal, false, false, "testvars"},
	}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Variables mismatch:\n got: %+v\nwant: %+v", got, want)
	}

	// Crucial non-false-positive check: $x, $y, $z inside Foo($x, $y) / Bar($z)
	// MUST NOT be in Variables, and MUST be in References as RefVariable!
	refVars := make(map[string]int)
	refCalls := make(map[string]int)
	for _, r := range doc.References {
		switch r.Kind {
		case RefVariable:
			refVars[r.LowerName]++
		case RefFuncCall:
			refCalls[r.LowerName]++
		}
	}
	for _, name := range []string{"$x", "$y", "$z", "$r", "$p", "$implicitlocal", "$implicitglobal", "$i"} {
		if refVars[name] == 0 {
			t.Errorf("expected RefVariable for %q, got refs=%v", name, refVars)
		}
	}
	for _, fn := range []string{"foo", "bar", "consolewrite"} {
		if refCalls[fn] == 0 {
			t.Errorf("expected RefFuncCall for %q, got calls=%v", fn, refCalls)
		}
	}
}

func TestParse_SingleLineVsMultiLineIfAndFoldBlocks(t *testing.T) {
	src := strings.Join([]string{
		`#Region Helpers`,
		`#cs`,
		`block comment`,
		`#ce`,
		`Func Run($a)`,
		`    If $a > 0 Then Return 1`,
		`    If $a < 0 Then _`,
		`        Return -1`,
		`    If $a = 0 Then`,
		`        For $i = 1 To 3`,
		`            While $a < 2`,
		`                $a += 1`,
		`            WEnd`,
		`        Next`,
		`    EndIf`,
		`    Do`,
		`        $a -= 1`,
		`    Until $a <= 0`,
		`    Switch $a`,
		`        Case 0`,
		`            Select`,
		`                Case True`,
		`            EndSelect`,
		`    EndSwitch`,
		`    With $a`,
		`        .Val = 1`,
		`    EndWith`,
		`EndFunc`,
		`#EndRegion Helpers`,
	}, "\n")

	doc := Parse("file:///fold.au3", src)
	if len(doc.SyntaxErrors) != 0 {
		t.Fatalf("unexpected syntax errors (single-line If must not corrupt nesting): %+v", doc.SyntaxErrors)
	}

	if len(doc.Regions) != 1 || doc.Regions[0].Name != "Helpers" || doc.Regions[0].StartLine != 0 || doc.Regions[0].EndLine != 28 {
		t.Fatalf("Regions = %+v, want single Region Helpers 0..28", doc.Regions)
	}

	wantFolds := []FoldBlock{
		{StartLine: 0, EndLine: 28, Kind: "region"},
		{StartLine: 1, EndLine: 3, Kind: "comment"},
		{StartLine: 4, EndLine: 27, Kind: ""},
		{StartLine: 8, EndLine: 14, Kind: ""},
		{StartLine: 9, EndLine: 13, Kind: ""},
		{StartLine: 10, EndLine: 12, Kind: ""},
		{StartLine: 15, EndLine: 17, Kind: ""},
		{StartLine: 18, EndLine: 23, Kind: ""},
		{StartLine: 20, EndLine: 22, Kind: ""},
		{StartLine: 24, EndLine: 26, Kind: ""},
	}
	if !reflect.DeepEqual(doc.FoldBlocks, wantFolds) {
		t.Fatalf("FoldBlocks mismatch:\n got: %+v\nwant: %+v", doc.FoldBlocks, wantFolds)
	}
}

func TestParse_MapsAndKeyAccesses(t *testing.T) {
	src := strings.Join([]string{
		`Global $gMap[]`,
		`Local $aAutoArray[] = [1, 2, 3]`,
		`$gMap.host = "localhost"`,
		`$gMap["port"] = 8080`,
		`Func InitUser()`,
		`    Local $mUser[]`,
		`    $mUser.name = "Alice"`,
		`    $mUser['role'] = "admin"`,
		`    ConsoleWrite($mUser.name & $gMap["port"])`,
		`EndFunc`,
	}, "\n")

	doc := Parse("file:///maps.au3", src)
	if len(doc.SyntaxErrors) != 0 {
		t.Fatalf("unexpected errors: %+v", doc.SyntaxErrors)
	}

	mapFlags := make(map[string]bool)
	for _, v := range doc.Variables {
		mapFlags[v.Name] = v.IsMap
	}
	if !mapFlags["$gMap"] {
		t.Errorf("expected $gMap IsMap=true")
	}
	if mapFlags["$aAutoArray"] {
		t.Errorf("expected $aAutoArray[] = [1,2,3] IsMap=false")
	}
	if !mapFlags["$mUser"] {
		t.Errorf("expected $mUser IsMap=true")
	}

	type accessCheck struct {
		mapName  string
		key      string
		funcName string
	}
	var got []accessCheck
	for _, a := range doc.MapAccesses {
		got = append(got, accessCheck{a.MapName, a.Key, a.FuncName})
	}
	want := []accessCheck{
		{"$gMap", "host", ""},
		{"$gMap", "port", ""},
		{"$mUser", "name", "inituser"},
		{"$mUser", "role", "inituser"},
		{"$mUser", "name", "inituser"},
		{"$gMap", "port", "inituser"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("MapAccesses mismatch:\n got: %+v\nwant: %+v", got, want)
	}
}

func TestParse_IncludesMustDeclareVarsAndAU3CheckParams(t *testing.T) {
	src := strings.Join([]string{
		`#include-once`,
		`#include <Array.au3>`,
		`#Include "sub\helper.au3"`,
		`#INCLUDE 'local.au3'`,
		`#AutoIt3Wrapper_AU3Check_Parameters=-w- 3`,
		`#AutoIt3Wrapper_AU3Check_Parameters=-q -d -v 2 -w- 3 -w 5`,
		`Opt("MustDeclareVars", 1)`,
	}, "\n")

	doc := Parse("file:///main.au3", src)
	if len(doc.SyntaxErrors) != 0 {
		t.Fatalf("unexpected errors: %+v", doc.SyntaxErrors)
	}
	if !doc.HasIncludeOnce {
		t.Errorf("expected HasIncludeOnce = true")
	}
	if !doc.HasMustDeclareVars {
		t.Errorf("expected HasMustDeclareVars = true")
	}

	wantParams := []string{"-q", "-d", "-w-", "3", "-w", "5"}
	if !reflect.DeepEqual(doc.AU3CheckParams, wantParams) {
		t.Errorf("AU3CheckParams = %v, want %v", doc.AU3CheckParams, wantParams)
	}

	if len(doc.Includes) != 3 {
		t.Fatalf("got %d includes, want 3: %+v", len(doc.Includes), doc.Includes)
	}
	if doc.Includes[0].Path != "Array.au3" || !doc.Includes[0].IsLibrary {
		t.Errorf("Includes[0] = %+v", doc.Includes[0])
	}
	// Exact inner PathRange for `#include <Array.au3>`: cols [10, 19)
	if doc.Includes[0].PathRange.Start.Character != 10 || doc.Includes[0].PathRange.End.Character != 19 {
		t.Errorf("Includes[0].PathRange = %+v, want cols [10, 19)", doc.Includes[0].PathRange)
	}
	if doc.Includes[1].Path != "sub/helper.au3" || doc.Includes[1].IsLibrary {
		t.Errorf("Includes[1] = %+v", doc.Includes[1])
	}
	if doc.Includes[2].Path != "local.au3" || doc.Includes[2].IsLibrary {
		t.Errorf("Includes[2] = %+v", doc.Includes[2])
	}

	// IncludeAt test
	if inc := doc.IncludeAt(2, 12); inc == nil || inc.Path != "sub/helper.au3" {
		t.Errorf("IncludeAt(2, 12) = %+v, want sub/helper.au3", inc)
	}
	if inc := doc.IncludeAt(6, 0); inc != nil {
		t.Errorf("IncludeAt(6, 0) = %+v, want nil", inc)
	}
}

func TestDocument_CallContextAt(t *testing.T) {
	src := strings.Join([]string{
		`Foo(Bar(1, 2), )`,
		`MsgBox(0, _ ; inline comment`,
		`    "标题", _`,
		`    "内容")`,
		`If ($a = Foo(1, (2 + 3), $arr[1, 2], )) Then`,
		`Func DeclOnly($a, $b)`,
		`EndFunc`,
	}, "\n")

	doc := Parse("file:///sig.au3", src)

	tests := []struct {
		name       string
		line       int
		char       int
		wantCallee string
		wantParam  int
		wantOK     bool
	}{
		{
			name:       "outer call after closed inner call Foo(Bar(1, 2), |)",
			line:       0,
			char:       15,
			wantCallee: "Foo",
			wantParam:  1,
			wantOK:     true,
		},
		{
			name:       "inside inner nested call Foo(Bar(1, |2), )",
			line:       0,
			char:       11,
			wantCallee: "Bar",
			wantParam:  1,
			wantOK:     true,
		},
		{
			name:   "after closing paren Foo(Bar(1, 2), )|",
			line:   0,
			char:   16,
			wantOK: false,
		},
		{
			name:       "across line continuation param 1",
			line:       2,
			char:       4,
			wantCallee: "MsgBox",
			wantParam:  1,
			wantOK:     true,
		},
		{
			name:       "across line continuation param 2",
			line:       3,
			char:       6,
			wantCallee: "MsgBox",
			wantParam:  2,
			wantOK:     true,
		},
		{
			name:       "inside grouping paren inside call Foo(1, (2 + |3), ...)",
			line:       4,
			char:       21,
			wantCallee: "Foo",
			wantParam:  1,
			wantOK:     true,
		},
		{
			name:       "commas inside array brackets do not advance param Foo(1, (2 + 3), $arr[1, 2], |)",
			line:       4,
			char:       37,
			wantCallee: "Foo",
			wantParam:  3,
			wantOK:     true,
		},
		{
			name:   "If grouping paren is not a function call",
			line:   4,
			char:   5,
			wantOK: false,
		},
		{
			name:   "Func declaration header is not a call",
			line:   5,
			char:   18,
			wantOK: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			callee, param, ok := doc.CallContextAt(tc.line, tc.char)
			if ok != tc.wantOK || callee != tc.wantCallee || param != tc.wantParam {
				t.Errorf("CallContextAt(%d, %d) = (%q, %d, %v), want (%q, %d, %v)",
					tc.line, tc.char, callee, param, ok, tc.wantCallee, tc.wantParam, tc.wantOK)
			}
		})
	}
}

func TestDocument_TokenAtUTF16(t *testing.T) {
	// Line 0: `Local $msg = "你好😀" & $target`
	// UTF-16 columns:
	//   `Local` [0,5), `$msg` [6,10), `=` [11,12), `"你好😀"` [13,19), `&` [20,21), `$target` [22,29)
	src := "Local $msg = \"你好😀\" & $target"
	doc := Parse("file:///utf16.au3", src)

	tok, ok := doc.TokenAt(0, 22)
	if !ok || tok.Kind != lexer.TokenVariable || tok.Text != "$target" {
		t.Fatalf("TokenAt(0, 22) = (%+v, %v), want $target", tok, ok)
	}
	// Cursor right at end of $target at EOF (col 29).
	tokEnd, ok := doc.TokenAt(0, 29)
	if !ok || tokEnd.Kind != lexer.TokenVariable || tokEnd.Text != "$target" {
		t.Fatalf("TokenAt(0, 29) = (%+v, %v), want $target", tokEnd, ok)
	}
	// Whitespace between `Local` and `$msg`: col 5 is right at end of `Local` (cursor-sticky),
	// whereas middle of multiple spaces returns false.
	tokSticky, ok := doc.TokenAt(0, 5)
	if !ok || tokSticky.Text != "Local" {
		t.Fatalf("TokenAt(0, 5) = (%+v, %v), want Local", tokSticky, ok)
	}

	docSpaces := Parse("file:///sp.au3", "Local   $x")
	if tokSp, ok := docSpaces.TokenAt(0, 6); ok {
		t.Fatalf("TokenAt(0, 6) inside spaces = %+v, want false", tokSp)
	}
}

func TestParse_FaultToleranceOnMalformedCode(t *testing.T) {
	src := strings.Join([]string{
		`Func `,
		`EndIf`,
		`EndFunc`,
		`Func Broken($a = "unterminated`,
		`    If $a > 0 Then`,
		`        Local $x = MyCall(1, `,
		`    If $a < 0`,
		`#cs`,
		`unclosed comment`,
	}, "\n")

	doc := Parse("file:///malformed.au3", src)
	if doc == nil {
		t.Fatalf("Parse returned nil")
	}
	if len(doc.SyntaxErrors) == 0 {
		t.Fatalf("expected syntax errors on malformed input")
	}
	// Fault-tolerance: partial function `Broken`, param `$a`, local `$x`, and call `MyCall`
	// should all still be recovered cleanly without panicking!
	if len(doc.Functions) != 1 || doc.Functions[0].Name != "Broken" {
		t.Fatalf("Functions = %+v, want [Broken]", doc.Functions)
	}
	if len(doc.Functions[0].Params) != 1 || doc.Functions[0].Params[0].Name != "$a" {
		t.Fatalf("Broken.Params = %+v, want [$a]", doc.Functions[0].Params)
	}

	foundX := false
	for _, v := range doc.Variables {
		if v.Name == "$x" && v.FuncName == "broken" {
			foundX = true
		}
	}
	if !foundX {
		t.Errorf("expected recovered Local $x inside Broken, got Variables=%+v", doc.Variables)
	}

	callee, param, ok := doc.CallContextAt(5, 29)
	if !ok || callee != "MyCall" || param != 1 {
		t.Errorf("CallContextAt(5, 29) on half-typed call = (%q, %d, %v), want (MyCall, 1, true)", callee, param, ok)
	}
}

func stringPinsSource(s, src string) bool {
	if len(s) == 0 || len(src) == 0 {
		return false
	}
	p := uintptr(unsafe.Pointer(unsafe.StringData(s)))
	start := uintptr(unsafe.Pointer(unsafe.StringData(src)))
	return p >= start && p < start+uintptr(len(src))
}

func TestDocument_CompactStripsHeavyFieldsAndUnpinsSource(t *testing.T) {
	pad := strings.Repeat("; padding comment line\n", 2048)
	src := strings.Join([]string{
		`#include-once`,
		`#include <array.au3>`,
		`#AutoIt3Wrapper_AU3Check_Parameters=-q -d`,
		`#Region Section`,
		`Global Const $g_cfg = 1`,
		`Global $m[]`,
		`$m.key = 1`,
		`; single line doc`,
		`Func my_func($param = "def")`,
		`    Local $v = $g_cfg`,
		`    my_other($v)`,
		`EndFunc`,
		`#EndRegion`,
		pad,
	}, "\n")

	doc := Parse("file:///compact.au3", src)
	if doc.Lines == nil || len(doc.Tokens) == 0 || len(doc.Comments) == 0 || len(doc.Calls) == 0 {
		t.Fatalf("expected full uncompacted document before Compact()")
	}

	doc.Compact()

	// Heavy open-editor-only fields must be cleared.
	if doc.Lines != nil {
		t.Errorf("expected doc.Lines == nil after Compact()")
	}
	if doc.Tokens != nil {
		t.Errorf("expected doc.Tokens == nil after Compact()")
	}
	if doc.Comments != nil {
		t.Errorf("expected doc.Comments == nil after Compact()")
	}
	if doc.Calls != nil {
		t.Errorf("expected doc.Calls == nil after Compact()")
	}
	if doc.FoldBlocks != nil {
		t.Errorf("expected doc.FoldBlocks == nil after Compact()")
	}
	if doc.Regions != nil {
		t.Errorf("expected doc.Regions == nil after Compact()")
	}
	if doc.SyntaxErrors != nil {
		t.Errorf("expected doc.SyntaxErrors == nil after Compact()")
	}

	// Structural fields must remain intact and must not pin src's backing array.
	if !doc.HasIncludeOnce || len(doc.Includes) != 1 || len(doc.Functions) != 1 || len(doc.Variables) < 3 || len(doc.MapAccesses) != 1 || len(doc.References) == 0 || len(doc.AU3CheckParams) != 2 {
		t.Fatalf("structural fields lost after Compact(): inc=%d fn=%d var=%d map=%d ref=%d params=%v",
			len(doc.Includes), len(doc.Functions), len(doc.Variables), len(doc.MapAccesses), len(doc.References), doc.AU3CheckParams)
	}

	check := func(label, s string) {
		t.Helper()
		if stringPinsSource(s, src) {
			t.Errorf("%s (%q) still pins original source buffer after Compact()", label, s)
		}
	}

	for _, inc := range doc.Includes {
		check("Include.Path", inc.Path)
		check("Include.RawPath", inc.RawPath)
	}
	for _, fn := range doc.Functions {
		check("Func.Name", fn.Name)
		check("Func.LowerName", fn.LowerName)
		check("Func.DocComment", fn.DocComment)
		for _, p := range fn.Params {
			check("Param.Name", p.Name)
			check("Param.LowerName", p.LowerName)
			check("Param.DefaultText", p.DefaultText)
		}
	}
	for _, v := range doc.Variables {
		check("Var.Name", v.Name)
		check("Var.LowerName", v.LowerName)
		check("Var.FuncName", v.FuncName)
		for _, kw := range v.Keywords {
			check("Var.Keyword", kw)
		}
	}
	for _, ma := range doc.MapAccesses {
		check("Map.MapName", ma.MapName)
		check("Map.LowerMapName", ma.LowerMapName)
		check("Map.Key", ma.Key)
		check("Map.LowerKey", ma.LowerKey)
		check("Map.FuncName", ma.FuncName)
	}
	for _, r := range doc.References {
		check("Ref.Name", r.Name)
		check("Ref.LowerName", r.LowerName)
		check("Ref.FuncName", r.FuncName)
	}
	for _, param := range doc.AU3CheckParams {
		check("AU3CheckParam", param)
	}
	runtime.KeepAlive(src)
}
