package dap

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/parser"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/workspace"
)

func assertValidShadowFiles(t *testing.T, plan *InstrumentPlan) {
	t.Helper()

	// Runtime file must exist with UTF-8 BOM and 0 syntax errors.
	rtRaw, err := os.ReadFile(plan.RuntimePath)
	if err != nil {
		t.Fatalf("read runtime shadow file %q: %v", plan.RuntimePath, err)
	}
	if !bytes.HasPrefix(rtRaw, []byte(utf8BOMBytes)) {
		t.Errorf("runtime shadow file %q missing UTF-8 BOM", plan.RuntimePath)
	}
	rtDoc := parser.Parse("file:///__au3dap_runtime.au3", string(rtRaw))
	if len(rtDoc.SyntaxErrors) > 0 {
		t.Errorf("runtime shadow file has %d syntax errors: %+v", len(rtDoc.SyntaxErrors), rtDoc.SyntaxErrors)
	}

	for id, f := range plan.Files {
		raw, err := os.ReadFile(f.ShadowPath)
		if err != nil {
			t.Fatalf("read shadow file #%d %q: %v", id, f.ShadowPath, err)
		}
		if !bytes.HasPrefix(raw, []byte(utf8BOMBytes)) {
			t.Errorf("shadow file #%d %q missing UTF-8 BOM", id, f.ShadowPath)
		}
		text := string(raw)
		for lnIdx, line := range strings.Split(text, "\n") {
			if len(line) >= 4095 {
				t.Errorf("shadow file %q line %d exceeds 4095-char AutoIt3 limit (%d chars)", f.ShadowPath, lnIdx+1, len(line))
			}
		}

		doc := parser.Parse(string(workspace.PathToURI(f.ShadowPath)), text)
		if len(doc.SyntaxErrors) > 0 {
			for _, se := range doc.SyntaxErrors {
				t.Errorf("shadow file %q syntax error at line %d: %s", f.ShadowPath, se.Range.Start.Line+1, se.Message)
			}
			t.Fatalf("shadow file %q must parse with 0 syntax errors\n--- content ---\n%s", f.ShadowPath, text)
		}
	}
}

func readShadowText(t *testing.T, p string) string {
	t.Helper()
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read shadow file %q: %v", p, err)
	}
	return strings.TrimPrefix(string(raw), utf8BOMBytes)
}

func TestInstrumentBasicUTF8BOMAndUnicode(t *testing.T) {
	tmp := t.TempDir()
	entry := filepath.Join(tmp, "main.au3")
	shadowDir := filepath.Join(tmp, "shadow")

	src := strings.Join([]string{
		`Global $gGreeting = "你好世界"`,
		`Local $res = Add(2, 3)`,
		`ConsoleWrite($gGreeting & " = " & $res & @CRLF)`,
		``,
		`Func Add($a, $b)`,
		`	Local $sum = $a + $b`,
		`	Return $sum`,
		`EndFunc`,
	}, "\n")
	if err := os.WriteFile(entry, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	plan, err := Instrument(InstrumentOptions{
		EntryFile:       entry,
		ShadowDir:       shadowDir,
		PipeName:        `\\.\pipe\autoit-dap-tok123`,
		SessionToken:    "tok123",
		JustMyCode:      true,
		FollowElevation: true,
	})
	if err != nil {
		t.Fatalf("Instrument failed: %v", err)
	}

	assertValidShadowFiles(t, plan)

	if len(plan.Files) != 1 {
		t.Fatalf("expected 1 instrumented file, got %d", len(plan.Files))
	}
	if plan.FileIDByPath[workspace.CanonicalPath(entry)] != 1 {
		t.Fatalf("expected entry file ID 1, got %d", plan.FileIDByPath[workspace.CanonicalPath(entry)])
	}
	if plan.HasRequireAdmin {
		t.Error("expected HasRequireAdmin=false")
	}
	if plan.UseX64 {
		t.Error("expected UseX64=false")
	}

	shadow := readShadowText(t, plan.ShadowEntryPath)
	mustHave := []string{
		`#include "__au3dap_runtime.au3"`,
		`__au3dap_AddGlobals("gGreeting|res")`,
		`__au3dap_Init("\\.\pipe\autoit-dap-tok123", "tok123"`,
		`__au3dap_ConsoleWrite($gGreeting & " = " & $res & @CRLF)`,
		`__au3dap_Enter("Add", 1, 5)`,
		`__au3dap_SplitNames("a|b|sum")`,
		`If IsDeclared($__au3dap_ln[$__au3dap_i]) = -1 Then __au3dap_AddLocal($__au3dap_ln[$__au3dap_i], Eval($__au3dap_ln[$__au3dap_i]))`,
		`__au3dap_Leave()`,
		`Return SetError($__au3dap_e, $__au3dap_x, $__au3dap_rv)`,
	}
	for _, needle := range mustHave {
		if !strings.Contains(shadow, needle) {
			t.Errorf("shadow entry missing %q\n--- shadow ---\n%s", needle, shadow)
		}
	}
}

func TestInstrumentRecursiveIncludesJustMyCodeAndCircular(t *testing.T) {
	tmp := t.TempDir()
	projDir := filepath.Join(tmp, "proj")
	subDir := filepath.Join(projDir, "sub")
	stdDir := filepath.Join(tmp, "stdinclude")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stdDir, 0o755); err != nil {
		t.Fatal(err)
	}

	entry := filepath.Join(projDir, "main.au3")
	helper := filepath.Join(projDir, "helper.au3")
	util := filepath.Join(subDir, "util.au3")
	stdArray := filepath.Join(stdDir, "Array.au3")

	mustWrite := func(p, content string) {
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite(stdArray, "#include-once\nFunc _ArrayDisplay($a)\n\tReturn 1\nEndFunc\n")
	mustWrite(util, "#include-once\n#include \"../main.au3\"\nGlobal $gUtil = 99\nFunc UtilLine()\n\tReturn @ScriptLineNumber\nEndFunc\n")
	mustWrite(helper, "#include-once\n#include \"sub/util.au3\"\nFunc HelperDir()\n\tReturn @ScriptDir\nEndFunc\n")
	mustWrite(entry, "#include <Array.au3>\n#include \"helper.au3\"\nLocal $v = HelperDir()\nConsoleWrite($v & UtilLine())\n")

	// Case 1: JustMyCode = true (skip StdIncludeDir)
	shadowJMC := filepath.Join(tmp, "shadow_jmc")
	planJMC, err := Instrument(InstrumentOptions{
		EntryFile:     entry,
		ShadowDir:     shadowJMC,
		PipeName:      `\\.\pipe\autoit-dap-jmc`,
		SessionToken:  "jmc",
		StdIncludeDir: stdDir,
		JustMyCode:    true,
	})
	if err != nil {
		t.Fatalf("Instrument(JustMyCode=true) failed: %v", err)
	}
	assertValidShadowFiles(t, planJMC)

	if len(planJMC.Files) != 3 {
		t.Fatalf("expected 3 instrumented user files (main, helper, util), got %d", len(planJMC.Files))
	}
	if _, hasStd := planJMC.FileIDByPath[workspace.CanonicalPath(stdArray)]; hasStd {
		t.Error("Array.au3 in StdIncludeDir must NOT be instrumented when JustMyCode=true")
	}

	entryShadow := readShadowText(t, planJMC.ShadowEntryPath)
	if !strings.Contains(entryShadow, `#include <Array.au3>`) {
		t.Errorf("stdlib #include <Array.au3> should be preserved verbatim\n%s", entryShadow)
	}
	helperID := planJMC.FileIDByPath[workspace.CanonicalPath(helper)]
	utilID := planJMC.FileIDByPath[workspace.CanonicalPath(util)]
	if !strings.Contains(entryShadow, fmt.Sprintf(`#include "f%d_helper.au3"`, helperID)) {
		t.Errorf("user include helper.au3 not rewritten to shadow file\n%s", entryShadow)
	}
	if !strings.Contains(entryShadow, `__au3dap_AddGlobals("v|gUtil")`) && !strings.Contains(entryShadow, `gUtil`) {
		t.Errorf("global $gUtil from included util.au3 should be registered in entry preamble\n%s", entryShadow)
	}

	helperShadow := readShadowText(t, planJMC.Files[helperID].ShadowPath)
	if !strings.Contains(helperShadow, "#include-once") {
		t.Errorf("helper shadow must preserve #include-once\n%s", helperShadow)
	}
	if !strings.Contains(helperShadow, fmt.Sprintf(`#include "f%d_util.au3"`, utilID)) {
		t.Errorf("helper shadow did not rewrite sub/util.au3 include\n%s", helperShadow)
	}
	// @ScriptDir inside helper.au3 must rewrite to entry script's directory!
	if !strings.Contains(helperShadow, quoteAutoItString(projDir)) {
		t.Errorf("helper shadow @ScriptDir should resolve to entry dir %q\n%s", projDir, helperShadow)
	}

	utilShadow := readShadowText(t, planJMC.Files[utilID].ShadowPath)
	// Line 5 of util.au3 is `Return @ScriptLineNumber`
	if !strings.Contains(utilShadow, "$__au3dap_rv = 5") {
		t.Errorf("util shadow @ScriptLineNumber should resolve to original line 5\n%s", utilShadow)
	}

	// Case 2: JustMyCode = false (instrument StdIncludeDir too)
	shadowAll := filepath.Join(tmp, "shadow_all")
	planAll, err := Instrument(InstrumentOptions{
		EntryFile:     entry,
		ShadowDir:     shadowAll,
		PipeName:      `\\.\pipe\autoit-dap-all`,
		SessionToken:  "all",
		StdIncludeDir: stdDir,
		JustMyCode:    false,
	})
	if err != nil {
		t.Fatalf("Instrument(JustMyCode=false) failed: %v", err)
	}
	assertValidShadowFiles(t, planAll)
	if len(planAll.Files) != 4 {
		t.Fatalf("expected 4 instrumented files when JustMyCode=false, got %d", len(planAll.Files))
	}
	if _, hasStd := planAll.FileIDByPath[workspace.CanonicalPath(stdArray)]; !hasStd {
		t.Error("Array.au3 should be instrumented when JustMyCode=false")
	}
}

func TestInstrumentDirectivesRequireAdminAndUseX64(t *testing.T) {
	tmp := t.TempDir()
	entry := filepath.Join(tmp, "admin.au3")
	inc := filepath.Join(tmp, "elev.au3")

	// Commented directives must NOT trigger flags; real directives in entry and include MUST.
	if err := os.WriteFile(inc, []byte("#include-once\n#RequireAdmin\nGlobal $gElev = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	entrySrc := strings.Join([]string{
		`#Region Header's Directives`,
		`#AutoIt3Wrapper_UseX64=y ; build x64`,
		`#NoTrayIcon`,
		`#include "elev.au3"`,
		`#EndRegion`,
		`Local $a = 1`,
	}, "\n")
	if err := os.WriteFile(entry, []byte(entrySrc), 0o644); err != nil {
		t.Fatal(err)
	}

	plan, err := Instrument(InstrumentOptions{
		EntryFile:    entry,
		ShadowDir:    filepath.Join(tmp, "shadow"),
		PipeName:     `\\.\pipe\autoit-dap-adm`,
		SessionToken: "adm",
	})
	if err != nil {
		t.Fatalf("Instrument failed: %v", err)
	}
	assertValidShadowFiles(t, plan)

	if !plan.HasRequireAdmin {
		t.Error("expected HasRequireAdmin=true when included file contains #RequireAdmin")
	}
	if !plan.UseX64 {
		t.Error("expected UseX64=true for #AutoIt3Wrapper_UseX64=y")
	}

	// Verify directives are not executable lines.
	entryFile := plan.Files[1]
	for _, dirLine := range []int{1, 2, 3, 4, 5} {
		if entryFile.ExecutableLines[dirLine] {
			t.Errorf("directive line %d should not be marked executable", dirLine)
		}
	}
	if !entryFile.ExecutableLines[6] {
		t.Error("line 6 (`Local $a = 1`) should be executable")
	}

	// Commented-out #RequireAdmin and #AutoIt3Wrapper_UseX64=y must NOT trigger detection.
	entry2 := filepath.Join(tmp, "commented.au3")
	commentedSrc := strings.Join([]string{
		`; #RequireAdmin`,
		`; #AutoIt3Wrapper_UseX64=y`,
		`#cs`,
		`#RequireAdmin`,
		`#AutoIt3Wrapper_UseX64=y`,
		`#ce`,
		`Local $s = "#RequireAdmin"`,
	}, "\n")
	if err := os.WriteFile(entry2, []byte(commentedSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	plan2, err := Instrument(InstrumentOptions{
		EntryFile:    entry2,
		ShadowDir:    filepath.Join(tmp, "shadow2"),
		PipeName:     `\\.\pipe\autoit-dap-c`,
		SessionToken: "c",
	})
	if err != nil {
		t.Fatalf("Instrument(commented) failed: %v", err)
	}
	assertValidShadowFiles(t, plan2)
	if plan2.HasRequireAdmin {
		t.Error("commented/string #RequireAdmin must not set HasRequireAdmin")
	}
	if plan2.UseX64 {
		t.Error("commented #AutoIt3Wrapper_UseX64 must not set UseX64")
	}
}

func TestInstrumentMacrosAndCallWrapping(t *testing.T) {
	tmp := t.TempDir()
	entry := filepath.Join(tmp, "macros.au3")

	src := strings.Join([]string{
		`Local $d = @ScriptDir`,
		`Local $p = @ScriptFullPath`,
		`Local $n = @ScriptName`,
		`Local $l = @ScriptLineNumber`,
		`Local $lit = "@ScriptDir @ScriptFullPath @ScriptName @ScriptLineNumber ConsoleWrite()"`,
		`; @ScriptDir @ScriptLineNumber ConsoleWrite("ignored")`,
		`ConsoleWrite("out")`,
		`ConsoleWriteError("err")`,
		`$oObj.ConsoleWrite("member")`,
		`ShellExecute(@AutoItExe, '"' & @ScriptFullPath & '"', @ScriptDir, "runas")`,
		`ShellExecuteWait(@ScriptFullPath, "", @ScriptDir, "runas")`,
		`$oShell.ShellExecute("member")`,
	}, "\n")
	if err := os.WriteFile(entry, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	planFollow, err := Instrument(InstrumentOptions{
		EntryFile:       entry,
		ShadowDir:       filepath.Join(tmp, "shadow_follow"),
		PipeName:        `\\.\pipe\autoit-dap-m1`,
		SessionToken:    "m1",
		FollowElevation: true,
	})
	if err != nil {
		t.Fatalf("Instrument(FollowElevation=true) failed: %v", err)
	}
	assertValidShadowFiles(t, planFollow)
	s1 := readShadowText(t, planFollow.ShadowEntryPath)

	checks := []string{
		`Local $d = ` + quoteAutoItString(tmp),
		`Local $p = ` + quoteAutoItString(entry),
		`Local $n = "macros.au3"`,
		`Local $l = 4`,
		`Local $lit = "@ScriptDir @ScriptFullPath @ScriptName @ScriptLineNumber ConsoleWrite()"`,
		`__au3dap_ConsoleWrite("out")`,
		`__au3dap_ConsoleWriteError("err")`,
		`$oObj.ConsoleWrite("member")`,
		`__au3dap_ShellExecute(@AutoItExe,`,
		`__au3dap_ShellExecuteWait(` + quoteAutoItString(entry),
		`$oShell.ShellExecute("member")`,
	}
	for _, c := range checks {
		if !strings.Contains(s1, c) {
			t.Errorf("expected %q in shadow output\n--- shadow ---\n%s", c, s1)
		}
	}

	// When FollowElevation=false, ShellExecute/ShellExecuteWait must NOT be wrapped.
	planNoFollow, err := Instrument(InstrumentOptions{
		EntryFile:       entry,
		ShadowDir:       filepath.Join(tmp, "shadow_nofollow"),
		PipeName:        `\\.\pipe\autoit-dap-m2`,
		SessionToken:    "m2",
		FollowElevation: false,
	})
	if err != nil {
		t.Fatalf("Instrument(FollowElevation=false) failed: %v", err)
	}
	assertValidShadowFiles(t, planNoFollow)
	s2 := readShadowText(t, planNoFollow.ShadowEntryPath)
	if strings.Contains(s2, "__au3dap_ShellExecute") {
		t.Errorf("ShellExecute must not be wrapped when FollowElevation=false\n%s", s2)
	}
}

func TestInstrumentControlFlowContinuationsNestedCommentsAndReturns(t *testing.T) {
	tmp := t.TempDir()
	entry := filepath.Join(tmp, "controlflow.au3")

	src := strings.Join([]string{
		`Opt("MustDeclareVars", 1)`,
		`#cs outer comment`,
		`	#cs nested comment`,
		`	Func FakeFunc()`,
		`	#ce`,
		`	If $fake Then`,
		`#ce`,
		`Global $gRes = ComplexFunc(1, _`,
		`	2)`,
		``,
		`Volatile Func ComplexFunc($a, _ ; line continuation in Func header`,
		`	ByRef $b)`,
		`	Local $x = $a + _`,
		`		$b`,
		`	If $x = 1 Then $x = 10`,
		`	If $x = 2 Then Return SetError(1, 2, "two")`,
		`	If $x = 3 Then If $a = 1 Then Return`,
		`	If $x > 5 Then`,
		`		$x += 1`,
		`	ElseIf $x > 0 Then`,
		`		$x -= 1`,
		`	Else`,
		`		$x = 0`,
		`	EndIf`,
		`	Switch $x`,
		`		; comment between Switch and first Case must never get a hook`,
		`		Case 1`,
		`			$x = 11`,
		`			ContinueCase`,
		`		Case 2`,
		`			$x = 22`,
		`		Case Else`,
		`			$x = 99`,
		`	EndSwitch`,
		`	Select`,
		`		; comment between Select and first Case`,
		`		Case $x > 50`,
		`			$x = 50`,
		`		Case Else`,
		`			$x = 0`,
		`	EndSelect`,
		`	Local $k = 0`,
		`	Do`,
		`		$k += 1`,
		`	Until $k >= 2`,
		`	For $i = 1 To 2`,
		`		$x += $i`,
		`	Next`,
		`	While $k > 0`,
		`		$k -= 1`,
		`	WEnd`,
		`	Return $x`,
		`EndFunc`,
		``,
		`Func ImplicitReturn($v)`,
		`	Local $t = $v * 2`,
		`EndFunc`,
	}, "\n")
	if err := os.WriteFile(entry, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	plan, err := Instrument(InstrumentOptions{
		EntryFile:    entry,
		ShadowDir:    filepath.Join(tmp, "shadow"),
		PipeName:     `\\.\pipe\autoit-dap-cf`,
		SessionToken: "cf",
	})
	if err != nil {
		t.Fatalf("Instrument failed: %v", err)
	}
	assertValidShadowFiles(t, plan)

	shadow := readShadowText(t, plan.ShadowEntryPath)
	lines := strings.Split(shadow, "\n")

	// Assert NO hook exists between `Switch $x` and `Case 1`, or between `Select` and `Case $x > 50`.
	for i, ln := range lines {
		trim := strings.TrimSpace(ln)
		if strings.HasPrefix(trim, "Switch ") && trim != "Switch $__au3dap_Op" {
			if i+1 >= len(lines) || !strings.HasPrefix(strings.TrimSpace(lines[i+1]), "Case ") {
				t.Errorf("unexpected statement between Switch and first Case: line %d=%q, next=%q", i+1, trim, lines[i+1])
			}
		}
		if trim == "Select" {
			if i+1 >= len(lines) || !strings.HasPrefix(strings.TrimSpace(lines[i+1]), "Case ") {
				t.Errorf("unexpected statement between Select and first Case: line %d=%q, next=%q", i+1, trim, lines[i+1])
			}
		}
		if strings.HasPrefix(trim, "ElseIf ") || trim == "Else" {
			if i > 0 && strings.Contains(lines[i-1], "__au3dap_") {
				t.Errorf("hook must not be injected immediately before %q (prev line: %q)", trim, lines[i-1])
			}
		}
	}

	// Verify single-line If statements were expanded to multi-line If...EndIf.
	if !strings.Contains(shadow, "If $x = 1 Then\n$x = 10\nEndIf") {
		t.Errorf("single-line If was not expanded cleanly\n%s", shadow)
	}
	if !strings.Contains(shadow, "If $x = 2 Then\n\t$__au3dap_rv = SetError(1, 2, \"two\")") {
		t.Errorf("single-line If Return was not expanded & rewritten cleanly\n%s", shadow)
	}
	// Verify bare Return inside nested single-line If preserves @error/@extended & calls Leave.
	if !strings.Contains(shadow, "Return SetError($__au3dap_e, $__au3dap_x, 0)") {
		t.Errorf("bare Return rewrite missing\n%s", shadow)
	}
	// Verify ByRef param fallback check emitted in ComplexFunc.
	if !strings.Contains(shadow, `If IsDeclared("b") = 1 Then __au3dap_AddLocal("b", Eval("b"))`) {
		t.Errorf("ByRef param global fallback check missing\n%s", shadow)
	}

	// Verify non-executable structural lines are NOT in ExecutableLines.
	exec := plan.Files[1].ExecutableLines
	nonExecLines := []int{2, 3, 4, 5, 6, 7, 11, 12, 20, 22, 24, 26, 27, 30, 32, 34, 36, 37, 39, 41, 48, 51, 53, 55, 57}
	for _, ln := range nonExecLines {
		if exec[ln] {
			t.Errorf("line %d should NOT be in ExecutableLines", ln)
		}
	}
	// Verify executable lines ARE present (including `Until $k >= 2` on line 45 and `ContinueCase` on line 29).
	mustExecLines := []int{1, 8, 13, 15, 16, 17, 18, 19, 25, 28, 29, 35, 42, 43, 44, 45, 46, 49, 52, 56}
	for _, ln := range mustExecLines {
		if !exec[ln] {
			t.Errorf("line %d SHOULD be in ExecutableLines", ln)
		}
	}
}

func TestInstrumentLongVariableListChunking(t *testing.T) {
	tmp := t.TempDir()
	entry := filepath.Join(tmp, "manyvars.au3")

	var b strings.Builder
	b.WriteString("Opt(\"MustDeclareVars\", 1)\n")
	for i := range 200 {
		fmt.Fprintf(&b, "Global $gVeryLongGlobalVariableNameNumber_%03d = %d\n", i, i)
	}
	b.WriteString("Func ManyLocals()\n")
	for i := range 200 {
		fmt.Fprintf(&b, "\tLocal $vVeryLongLocalVariableNameNumber_%03d = %d\n", i, i)
	}
	b.WriteString("\tReturn $vVeryLongLocalVariableNameNumber_000\n")
	b.WriteString("EndFunc\n")

	if err := os.WriteFile(entry, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	plan, err := Instrument(InstrumentOptions{
		EntryFile:    entry,
		ShadowDir:    filepath.Join(tmp, "shadow"),
		PipeName:     `\\.\pipe\autoit-dap-chunk`,
		SessionToken: "chunk",
	})
	if err != nil {
		t.Fatalf("Instrument failed: %v", err)
	}
	assertValidShadowFiles(t, plan)

	shadow := readShadowText(t, plan.ShadowEntryPath)
	if !strings.Contains(shadow, "$__au3dap_ln &=") {
		t.Error("expected long local variable list to be chunked using `$__au3dap_ln &=`")
	}
	if strings.Count(shadow, "__au3dap_AddGlobals(") < 2 {
		t.Error("expected long global variable list to be chunked across multiple __au3dap_AddGlobals calls")
	}
}

func TestSourceMapLookupNearestAndRemapErrorLine(t *testing.T) {
	tmp := t.TempDir()
	entry := filepath.Join(tmp, "errtest.au3")
	src := strings.Join([]string{
		`; line 1 comment`,
		`; line 2 comment`,
		`Local $a = 1`,
		``,
		`Local $b = 2`,
		`; trailing comment`,
	}, "\n")
	if err := os.WriteFile(entry, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	plan, err := Instrument(InstrumentOptions{
		EntryFile:    entry,
		ShadowDir:    filepath.Join(tmp, "shadow"),
		PipeName:     `\\.\pipe\autoit-dap-sm`,
		SessionToken: "sm",
	})
	if err != nil {
		t.Fatalf("Instrument failed: %v", err)
	}
	sm := plan.SourceMap

	// NearestExecutableLine tests.
	cases := []struct {
		req  int
		want int
		ok   bool
	}{
		{1, 3, true},  // comment -> snaps forward to 3
		{2, 3, true},  // comment -> snaps forward to 3
		{3, 3, true},  // exact executable line
		{4, 5, true},  // blank line -> snaps forward to 5
		{5, 5, true},  // exact executable line
		{6, 5, true},  // trailing comment past last exec -> snaps back to 5
		{99, 5, true}, // far past EOF -> snaps back to 5
	}
	for _, tc := range cases {
		got, ok := sm.NearestExecutableLine(1, tc.req)
		if ok != tc.ok || got != tc.want {
			t.Errorf("NearestExecutableLine(1, %d) = (%d, %v), want (%d, %v)", tc.req, got, ok, tc.want, tc.ok)
		}
	}
	if _, ok := sm.NearestExecutableLine(999, 1); ok {
		t.Error("expected ok=false for unknown fileID")
	}

	// Find exact shadow line corresponding to `Local $b = 2` (original line 5).
	shadowText := readShadowText(t, plan.ShadowEntryPath)
	shadowLineOfB := 0
	for idx, line := range strings.Split(shadowText, "\n") {
		if strings.TrimSpace(line) == "Local $b = 2" {
			shadowLineOfB = idx + 1
			break
		}
	}
	if shadowLineOfB == 0 {
		t.Fatalf("could not locate `Local $b = 2` in shadow file:\n%s", shadowText)
	}

	origPath, origLine, ok := sm.LookupOriginal(plan.ShadowEntryPath, shadowLineOfB)
	if !ok || origPath != entry || origLine != 5 {
		t.Fatalf("LookupOriginal(%q, %d) = (%q, %d, %v), want (%q, 5, true)",
			plan.ShadowEntryPath, shadowLineOfB, origPath, origLine, ok, entry)
	}

	// Basename fallback lookup (e.g., Windows-formatted path pointing to same shadow file basename).
	winFakePath := `C:\Users\Dev\Temp\shadow\` + filepath.Base(plan.ShadowEntryPath)
	origPath2, origLine2, ok2 := sm.LookupOriginal(winFakePath, shadowLineOfB)
	if !ok2 || origPath2 != entry || origLine2 != 5 {
		t.Fatalf("LookupOriginal basename fallback failed: (%q, %d, %v)", origPath2, origLine2, ok2)
	}

	// Out-of-bounds LookupOriginal returns ok=false.
	if _, _, ok := sm.LookupOriginal(plan.ShadowEntryPath, 0); ok {
		t.Error("expected ok=false for shadowLine=0")
	}
	if _, _, ok := sm.LookupOriginal(plan.ShadowEntryPath, 99999); ok {
		t.Error("expected ok=false for out-of-range shadowLine")
	}

	// RemapErrorLine across AutoIt3 /ErrorStdOut formats.
	errInput := fmt.Sprintf(
		"\"%s\" (%d) : ==> Variable used without being declared.:\n"+
			"\"%s\"(%d,10) : error: syntax error\n"+
			"Line %d  (File \"%s\"):\n"+
			"%s (%d) : ==> Bad subscript\n"+
			"\"C:\\other\\unrelated.au3\" (77) : ==> untouched",
		plan.ShadowEntryPath, shadowLineOfB,
		winFakePath, shadowLineOfB,
		shadowLineOfB, plan.ShadowEntryPath,
		winFakePath, shadowLineOfB,
	)
	remapped := sm.RemapErrorLine(errInput)
	wantLines := []string{
		fmt.Sprintf(`"%s" (5) : ==> Variable used without being declared.:`, entry),
		fmt.Sprintf(`"%s"(5,10) : error: syntax error`, entry),
		fmt.Sprintf(`Line 5  (File "%s"):`, entry),
		fmt.Sprintf(`%s (5) : ==> Bad subscript`, entry),
		`"C:\other\unrelated.au3" (77) : ==> untouched`,
	}
	gotLines := strings.Split(remapped, "\n")
	if len(gotLines) != len(wantLines) {
		t.Fatalf("remapped line count %d != %d\n%s", len(gotLines), len(wantLines), remapped)
	}
	for i := range wantLines {
		if gotLines[i] != wantLines[i] {
			t.Errorf("RemapErrorLine line %d:\n got: %s\nwant: %s", i+1, gotLines[i], wantLines[i])
		}
	}

	// Nil SourceMap safety.
	var nilSM *SourceMap
	if _, _, ok := nilSM.LookupOriginal("a.au3", 1); ok {
		t.Error("nil SourceMap LookupOriginal should return false")
	}
	if _, ok := nilSM.NearestExecutableLine(1, 1); ok {
		t.Error("nil SourceMap NearestExecutableLine should return false")
	}
	if got := nilSM.RemapErrorLine("hello"); got != "hello" {
		t.Errorf("nil SourceMap RemapErrorLine = %q, want %q", got, "hello")
	}
}

func TestInstrumentEntryFunctionBasicAndSkippedTopLevel(t *testing.T) {
	tmp := t.TempDir()
	entry := filepath.Join(tmp, "app.au3")
	shadowDir := filepath.Join(tmp, "shadow")

	src := strings.Join([]string{
		`#NoTrayIcon`,                          // 1
		`#Region Config`,                       // 2
		`Opt("MustDeclareVars", 1)`,            // 3
		`Global Const $gFactor = 3`,            // 4
		`Global Enum $eOne = 1, $eTwo`,         // 5
		`Local $gLabel = "sum"`,                // 6
		`#EndRegion`,                           // 7
		`Main()`,                               // 8 (skipped)
		`MsgBox(0, "Skip", "TopLevelMsg")`,     // 9 (skipped)
		`If $gFactor > 0 Then Main()`,          // 10 (skipped single-line If)
		`While 1`,                              // 11 (skipped block)
		`	Local $loopOnly = 99`,                // 12 (skipped inside block)
		`	If $loopOnly > 0 Then`,               // 13 (skipped nested block)
		`		Sleep(10)`,                          // 14 (skipped)
		`	EndIf`,                               // 15 (skipped)
		`WEnd`,                                 // 16 (skipped)
		`For $k = 1 To 3`,                      // 17 (skipped block)
		`	ConsoleWrite($k)`,                    // 18 (skipped)
		`Next`,                                 // 19 (skipped)
		`Switch $gFactor`,                      // 20 (skipped block)
		`	Case 3`,                              // 21 (skipped)
		`		Global $skipInSwitch = 1`,           // 22 (skipped inside block)
		`EndSwitch`,                            // 23 (skipped)
		``,                                     // 24
		`Func Main()`,                          // 25
		`	MsgBox(0, "Main", "InsideMainFunc")`, // 26 (kept inside Func)
		`EndFunc`,                              // 27
		``,                                     // 28
		`Func Compute($a, $b = 2)`,             // 29
		`	; leading comment inside target function`, // 30
		``,                                   // 31
		`	Local $sum = ($a + $b) * $gFactor`, // 32 -> EntryFunctionLine!
		`	Return SetError(0, 7, $sum)`,       // 33
		`EndFunc`,                            // 34
	}, "\n")
	if err := os.WriteFile(entry, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	plan, err := Instrument(InstrumentOptions{
		EntryFile:     entry,
		ShadowDir:     shadowDir,
		PipeName:      `\\.\pipe\autoit-dap-ef1`,
		SessionToken:  "ef1",
		EntryFunction: "compute", // lowercase to verify case-insensitive lookup
		EntryArgs:     "4, 5",
	})
	if err != nil {
		t.Fatalf("Instrument(EntryFunction) failed: %v", err)
	}

	assertValidShadowFiles(t, plan)

	if plan.EntryFunctionName != "Compute" {
		t.Errorf("EntryFunctionName = %q, want %q", plan.EntryFunctionName, "Compute")
	}
	if plan.EntryFunctionFileID != 1 {
		t.Errorf("EntryFunctionFileID = %d, want 1", plan.EntryFunctionFileID)
	}
	if plan.EntryFunctionLine != 32 {
		t.Errorf("EntryFunctionLine = %d, want 32", plan.EntryFunctionLine)
	}

	shadow := readShadowText(t, plan.ShadowEntryPath)

	// Verify directives, top-level declarations, Opt, Func definitions, and entry harness are present.
	mustContain := []string{
		`#NoTrayIcon`,
		`#Region Config`,
		`Opt("MustDeclareVars", 1)`,
		`Global Const $gFactor = 3`,
		`Global Enum $eOne = 1, $eTwo`,
		`Local $gLabel = "sum"`,
		`#EndRegion`,
		`MsgBox(0, "Main", "InsideMainFunc")`,
		`Func Compute($a, $b = 2)`,
		`__au3dap_Enter("Compute", 1, 29)`,
		`$__au3dap_rv = Compute(4, 5)`,
		`$__au3dap_e = @error`,
		`$__au3dap_x = @extended`,
		`Global $__au3dap_ft = "", $__au3dap_fd = "", $__au3dap_fe = False`,
		`__au3dap_FormatVal($__au3dap_rv, $__au3dap_ft, $__au3dap_fd, $__au3dap_fe)`,
		`__au3dap_ConsoleWrite("[AutoIt DAP] Compute returned (" & $__au3dap_ft & "): " & $__au3dap_fd & " (@error=" & $__au3dap_e & ", @extended=" & $__au3dap_x & ")" & @CRLF)`,
	}
	for _, needle := range mustContain {
		if !strings.Contains(shadow, needle) {
			t.Errorf("shadow entry missing %q\n--- shadow ---\n%s", needle, shadow)
		}
	}

	// Verify skipped top-level imperative statements are NOT emitted.
	mustNotContain := []string{
		`TopLevelMsg`,
		`$loopOnly`,
		`Sleep(10)`,
		`For $k = 1 To 3`,
		`$skipInSwitch`,
	}
	for _, needle := range mustNotContain {
		if strings.Contains(shadow, needle) {
			t.Errorf("shadow entry should have skipped top-level %q\n--- shadow ---\n%s", needle, shadow)
		}
	}
	// Ensure standalone top-level `Main()` call was skipped (only `Func Main()` remains).
	for ln := range strings.SplitSeq(shadow, "\n") {
		if strings.TrimSpace(ln) == "Main()" {
			t.Errorf("top-level Main() call should have been skipped\n--- shadow ---\n%s", shadow)
		}
	}

	// Skipped top-level lines must NOT be marked executable; target function line 32 MUST be.
	exec := plan.Files[1].ExecutableLines
	for _, skippedLn := range []int{8, 9, 10, 11, 12, 13, 14, 17, 18, 20, 22} {
		if exec[skippedLn] {
			t.Errorf("skipped top-level line %d must not be in ExecutableLines", skippedLn)
		}
	}
	if !exec[32] || !exec[33] {
		t.Errorf("target function lines 32 and 33 must be in ExecutableLines (got 32=%v, 33=%v)", exec[32], exec[33])
	}

	// Static Opt("MustDeclareVars", 1) verification: every $__au3dap_* variable used in the
	// shadow entry file must be explicitly declared in either the shadow entry or au3dap_runtime.au3.
	rtDoc := parser.Parse("file:///__au3dap_runtime.au3", RuntimeScript())
	rtGlobals := make(map[string]bool)
	for _, v := range rtDoc.Variables {
		if v.FuncName == "" || v.Scope == parser.ScopeGlobal {
			rtGlobals[v.LowerName] = true
		}
	}
	shadowDoc := parser.Parse(string(workspace.PathToURI(plan.ShadowEntryPath)), shadow)
	for _, v := range shadowDoc.Variables {
		if !strings.HasPrefix(v.LowerName, "$__au3dap_") || rtGlobals[v.LowerName] {
			continue
		}
		if v.Scope == parser.ScopeImplicitGlobal || v.Scope == parser.ScopeImplicitLocal {
			t.Errorf("harness/runtime variable %q at shadow line %d is undeclared (scope=%s)", v.Name, v.Range.Start.Line+1, v.Scope)
		}
	}
}

func TestInstrumentEntryFunctionFromIncludeAndEmptyFunc(t *testing.T) {
	tmp := t.TempDir()
	entry := filepath.Join(tmp, "main.au3")
	helper := filepath.Join(tmp, "helper.au3")

	helperSrc := strings.Join([]string{
		`#include-once`,                     // 1
		`Global $gHelperInit = 1`,           // 2
		`ConsoleWrite("helper top-level")`,  // 3 (must stay in included file!)
		`Volatile Func FromInclude($sPath)`, // 4
		`	; doc comment`,                    // 5
		`	Return $sPath & "\ok"`,            // 6 -> EntryFunctionLine!
		`EndFunc`,                           // 7
		`Func EmptyHelper()`,                // 8
		`	; intentionally empty`,            // 9
		`EndFunc`,                           // 10
	}, "\n")
	entrySrc := strings.Join([]string{
		`#include "helper.au3"`,
		`ConsoleWrite("entry top-level skipped")`,
		`Func LocalOnly()`,
		`	Return 1`,
		`EndFunc`,
	}, "\n")
	if err := os.WriteFile(helper, []byte(helperSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(entry, []byte(entrySrc), 0o644); err != nil {
		t.Fatal(err)
	}

	// Case 1: target function lives in user #include file, with @ScriptDir macro in EntryArgs.
	plan, err := Instrument(InstrumentOptions{
		EntryFile:     entry,
		ShadowDir:     filepath.Join(tmp, "shadow_inc"),
		PipeName:      `\\.\pipe\autoit-dap-inc`,
		SessionToken:  "inc",
		EntryFunction: "frominclude",
		EntryArgs:     "@ScriptDir",
	})
	if err != nil {
		t.Fatalf("Instrument(include EntryFunction) failed: %v", err)
	}
	assertValidShadowFiles(t, plan)

	helperID := plan.FileIDByPath[workspace.CanonicalPath(helper)]
	if helperID <= 1 {
		t.Fatalf("expected helper file ID > 1, got %d", helperID)
	}
	if plan.EntryFunctionName != "FromInclude" {
		t.Errorf("EntryFunctionName = %q, want %q", plan.EntryFunctionName, "FromInclude")
	}
	if plan.EntryFunctionFileID != helperID {
		t.Errorf("EntryFunctionFileID = %d, want %d", plan.EntryFunctionFileID, helperID)
	}
	if plan.EntryFunctionLine != 6 {
		t.Errorf("EntryFunctionLine = %d, want 6", plan.EntryFunctionLine)
	}

	entryShadow := readShadowText(t, plan.ShadowEntryPath)
	if strings.Contains(entryShadow, "entry top-level skipped") {
		t.Errorf("entry file top-level imperative statement should be skipped\n%s", entryShadow)
	}
	wantCall := fmt.Sprintf("$__au3dap_rv = FromInclude(%s)", quoteAutoItString(tmp))
	if !strings.Contains(entryShadow, wantCall) {
		t.Errorf("expected rewritten macro call %q in harness\n%s", wantCall, entryShadow)
	}

	helperShadow := readShadowText(t, plan.Files[helperID].ShadowPath)
	if !strings.Contains(helperShadow, `__au3dap_ConsoleWrite("helper top-level")`) {
		t.Errorf("included file top-level statements must NOT be skipped\n%s", helperShadow)
	}

	// Case 2: empty target function -> EntryFunctionLine == 0.
	planEmpty, err := Instrument(InstrumentOptions{
		EntryFile:     entry,
		ShadowDir:     filepath.Join(tmp, "shadow_empty"),
		PipeName:      `\\.\pipe\autoit-dap-empty`,
		SessionToken:  "empty",
		EntryFunction: "EmptyHelper",
	})
	if err != nil {
		t.Fatalf("Instrument(EmptyHelper) failed: %v", err)
	}
	assertValidShadowFiles(t, planEmpty)
	if planEmpty.EntryFunctionName != "EmptyHelper" {
		t.Errorf("EntryFunctionName = %q, want EmptyHelper", planEmpty.EntryFunctionName)
	}
	if planEmpty.EntryFunctionFileID != helperID {
		t.Errorf("EntryFunctionFileID = %d, want %d", planEmpty.EntryFunctionFileID, helperID)
	}
	if planEmpty.EntryFunctionLine != 0 {
		t.Errorf("EntryFunctionLine = %d, want 0 for empty function", planEmpty.EntryFunctionLine)
	}
}

func TestInstrumentEntryFunctionNotFound(t *testing.T) {
	tmp := t.TempDir()
	entry := filepath.Join(tmp, "missing.au3")
	src := strings.Join([]string{
		`#cs`,
		`Func CommentedOut()`,
		`	Return 1`,
		`EndFunc`,
		`#ce`,
		`Func RealFunc()`,
		`	Return 2`,
		`EndFunc`,
	}, "\n")
	if err := os.WriteFile(entry, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, target := range []string{"NoSuchFunc", "CommentedOut"} {
		_, err := Instrument(InstrumentOptions{
			EntryFile:     entry,
			ShadowDir:     filepath.Join(tmp, "shadow_"+target),
			PipeName:      `\\.\pipe\autoit-dap-nf`,
			SessionToken:  "nf",
			EntryFunction: target,
		})
		if err == nil {
			t.Fatalf("expected error for missing entryFunction %q, got nil", target)
		}
		want := fmt.Sprintf("entryFunction %q not found", target)
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err.Error(), want)
		}
	}
}

func TestInstrumentCrossUserElevationWrappingAndUserIncludeShadowing(t *testing.T) {
	tmp := t.TempDir()
	projDir := filepath.Join(tmp, "proj")
	userIncDir := filepath.Join(tmp, "hkcu_user_includes")
	userIncSubDir := filepath.Join(userIncDir, "sub")
	stdDir := filepath.Join(tmp, "stdinclude")
	for _, d := range []string{projDir, userIncSubDir, stdDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	stdArray := filepath.Join(stdDir, "Array.au3")
	userLib := filepath.Join(userIncDir, "MyUserLib.au3")
	userSubLib := filepath.Join(userIncSubDir, "SubLib.au3")
	entry := filepath.Join(projDir, "elev_cross.au3")

	mustWrite := func(p, content string) {
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite(stdArray, "#include-once\nFunc _ArrayDisplay($a)\n\tReturn 1\nEndFunc\n")
	mustWrite(userSubLib, "#include-once\nGlobal $gSubVal = 7\n")
	mustWrite(userLib, "#include-once\n#include \"sub/SubLib.au3\"\nFunc UserHelper()\n\tReturn $gSubVal\nEndFunc\n")
	mustWrite(entry, strings.Join([]string{
		`Opt("MustDeclareVars", 1)`,
		`#include <Array.au3>`,
		`#include <MyUserLib.au3>`,
		`Global $gRes = UserHelper()`,
		`ShellExecute(@AutoItExe, '"' & @ScriptName & '"', @ScriptDir, "runas")`,
		`ShellExecute(@ScriptName, "", @ScriptDir, "runasuser")`,
		`ShellExecuteWait(@AutoItExe, '/AutoIt3ExecuteScript "' & @ScriptName & '"', @ScriptDir, "runas")`,
		`ShellExecute(@AutoItExe, "C:/mixed/slashes/elev_cross.au3", "", "runasuser")`,
		`RunAs("AdminB", ".", "pass", 0, '"' & @AutoItExe & '" "' & @ScriptFullPath & '"', @ScriptDir)`,
		`RunAsWait("OperatorC", "", "pass", 0, '"' & @AutoItExe & '" "' & @ScriptName & '"', @ScriptDir)`,
		`$oProc.RunAs("ignored")`,
		`$oProc.RunAsWait("ignored")`,
		`Func CustomWrapper()`,
		`	Return 1`,
		`EndFunc`,
	}, "\n"))

	planFollow, err := Instrument(InstrumentOptions{
		EntryFile:       entry,
		ShadowDir:       filepath.Join(tmp, "shadow_follow"),
		PipeName:        `\\.\pipe\autoit-dap-cu1`,
		SessionToken:    "cu1",
		IncludeDirs:     []string{userIncDir, stdDir},
		StdIncludeDir:   stdDir,
		JustMyCode:      true,
		FollowElevation: true,
	})
	if err != nil {
		t.Fatalf("Instrument(FollowElevation=true) failed: %v", err)
	}
	assertValidShadowFiles(t, planFollow)

	// Verify HKCU UserIncludeDirs files (including transitive sub-includes) ARE shadowed even when JustMyCode=true,
	// while StdIncludeDir (Array.au3) is NOT shadowed.
	if _, hasStd := planFollow.FileIDByPath[workspace.CanonicalPath(stdArray)]; hasStd {
		t.Error("Array.au3 in StdIncludeDir must not be instrumented when JustMyCode=true")
	}
	userLibID, hasUserLib := planFollow.FileIDByPath[workspace.CanonicalPath(userLib)]
	if !hasUserLib {
		t.Fatal("HKCU UserIncludeDir file MyUserLib.au3 MUST be shadowed into ShadowDir when JustMyCode=true")
	}
	userSubID, hasUserSub := planFollow.FileIDByPath[workspace.CanonicalPath(userSubLib)]
	if !hasUserSub {
		t.Fatal("transitive include sub/SubLib.au3 inside UserIncludeDir MUST be shadowed into ShadowDir")
	}

	shadowEntry := readShadowText(t, planFollow.ShadowEntryPath)
	mustHave := []string{
		`#include <Array.au3>`,
		fmt.Sprintf(`#include "f%d_MyUserLib.au3"`, userLibID),
		`__au3dap_ShellExecute(@AutoItExe, '"' & "elev_cross.au3" & '"', ` + quoteAutoItString(projDir) + `, "runas")`,
		`__au3dap_ShellExecute("elev_cross.au3", "", ` + quoteAutoItString(projDir) + `, "runasuser")`,
		`__au3dap_ShellExecuteWait(@AutoItExe, '/AutoIt3ExecuteScript "' & "elev_cross.au3" & '"', ` + quoteAutoItString(projDir) + `, "runas")`,
		`__au3dap_ShellExecute(@AutoItExe, "C:/mixed/slashes/elev_cross.au3", "", "runasuser")`,
		`__au3dap_RunAs("AdminB", ".", "pass", 0, '"' & @AutoItExe & '" "' & ` + quoteAutoItString(entry) + ` & '"', ` + quoteAutoItString(projDir) + `)`,
		`__au3dap_RunAsWait("OperatorC", "", "pass", 0, '"' & @AutoItExe & '" "' & "elev_cross.au3" & '"', ` + quoteAutoItString(projDir) + `)`,
		`$oProc.RunAs("ignored")`,
		`$oProc.RunAsWait("ignored")`,
	}
	for _, needle := range mustHave {
		if !strings.Contains(shadowEntry, needle) {
			t.Errorf("shadow entry missing %q\n--- shadow ---\n%s", needle, shadowEntry)
		}
	}

	shadowUserLib := readShadowText(t, planFollow.Files[userLibID].ShadowPath)
	if !strings.Contains(shadowUserLib, fmt.Sprintf(`#include "f%d_SubLib.au3"`, userSubID)) {
		t.Errorf("shadowed MyUserLib.au3 did not rewrite sub/SubLib.au3 include\n%s", shadowUserLib)
	}

	// When FollowElevation=false, RunAs / RunAsWait / ShellExecute / ShellExecuteWait must NOT be wrapped.
	planNoFollow, err := Instrument(InstrumentOptions{
		EntryFile:       entry,
		ShadowDir:       filepath.Join(tmp, "shadow_nofollow"),
		PipeName:        `\\.\pipe\autoit-dap-cu2`,
		SessionToken:    "cu2",
		IncludeDirs:     []string{userIncDir, stdDir},
		StdIncludeDir:   stdDir,
		JustMyCode:      true,
		FollowElevation: false,
	})
	if err != nil {
		t.Fatalf("Instrument(FollowElevation=false) failed: %v", err)
	}
	assertValidShadowFiles(t, planNoFollow)
	shadowNoFollow := readShadowText(t, planNoFollow.ShadowEntryPath)
	for _, forbidden := range []string{"__au3dap_ShellExecute", "__au3dap_RunAs"} {
		if strings.Contains(shadowNoFollow, forbidden) {
			t.Errorf("must not wrap %s when FollowElevation=false\n%s", forbidden, shadowNoFollow)
		}
	}
}
