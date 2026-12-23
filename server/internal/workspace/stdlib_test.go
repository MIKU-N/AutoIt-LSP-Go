package workspace

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/parser"
)

func TestDeriveStdIncludeDir(t *testing.T) {
	root := t.TempDir()
	incDir := filepath.Join(root, "Include")
	if err := os.MkdirAll(incDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	exePath := filepath.Join(root, "AutoIt3.exe")
	mustWriteFile(t, exePath, "")

	if got := DeriveStdIncludeDir(exePath); CanonicalPath(got) != CanonicalPath(incDir) {
		t.Errorf("DeriveStdIncludeDir(AutoIt3.exe) = %q, want %q", got, incDir)
	}
	if got := DeriveStdIncludeDir(root); CanonicalPath(got) != CanonicalPath(incDir) {
		t.Errorf("DeriveStdIncludeDir(installDir) = %q, want %q", got, incDir)
	}
	if got := DeriveStdIncludeDir(incDir); CanonicalPath(got) != CanonicalPath(incDir) {
		t.Errorf("DeriveStdIncludeDir(Include) = %q, want %q", got, incDir)
	}
	if got := DeriveStdIncludeDir(filepath.Join(root, "NonExistent.exe")); CanonicalPath(got) != CanonicalPath(incDir) {
		t.Errorf("DeriveStdIncludeDir(sibling NonExistent.exe) = %q, want %q", got, incDir)
	}
}

func TestStdlibIndexExtractionHeaderPreferenceAndConcurrency(t *testing.T) {
	incDir := filepath.Join(t.TempDir(), "Include")

	// Canonical public header GUIConstantsEx.au3
	guiExPath := filepath.Join(incDir, "GUIConstantsEx.au3")
	mustWriteFile(t, guiExPath, strings.Join([]string{
		`#include-once`,
		`Global Const $GUI_EVENT_CLOSE = -3 ; dialog box is being closed`,
		`Global Enum $GUI_CUSTOM_ENUM_A = 10, $GUI_CUSTOM_ENUM_B`,
		`Global Const $__GUI_INTERNAL_PRIVATE = 999`,
	}, "\n")+"\n")

	// Deprecated wrapper GUIConstants.au3 redefining $GUI_EVENT_CLOSE (must lose to GUIConstantsEx.au3!)
	mustWriteFile(t, filepath.Join(incDir, "GUIConstants.au3"), strings.Join([]string{
		`#include-once`,
		`Global Const $GUI_EVENT_CLOSE = -3`,
	}, "\n")+"\n")

	// Umbrella Constants.au3 vs specific CustomConstants.au3
	mustWriteFile(t, filepath.Join(incDir, "Constants.au3"), "Global Const $CUSTOM_FLAG = 1\n")
	customConstPath := filepath.Join(incDir, "CustomConstants.au3")
	mustWriteFile(t, customConstPath, "Global Const $CUSTOM_FLAG = 1 ; preferred specific header\n")

	// Canonical Array.au3 vs unrelated ZOther.au3 defining same function
	arrayPath := filepath.Join(incDir, "Array.au3")
	mustWriteFile(t, arrayPath, strings.Join([]string{
		`#include-once`,
		`; Adds an element to the array.`,
		`Func _ArrayCustomTest(ByRef $aArray, $vValue = 0)`,
		`    Local Const $LOCAL_IGNORED = 1`,
		`    Return 1`,
		`EndFunc`,
		``,
		`Func __ArrayInternalHelper()`,
		`    Return 0`,
		`EndFunc`,
	}, "\n")+"\n")
	mustWriteFile(t, filepath.Join(incDir, "ZOther.au3"), "Func _ArrayCustomTest()\nEndFunc\n")

	ws := NewWorkspace(Config{
		StdIncludeDir: incDir,
	})

	// EnsureStdlibIndexed must populate cleanly and be safe for concurrent callers.
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			ws.EnsureStdlibIndexed()
			_, _ = ws.StdlibConstant("$gui_event_close")
			_, _ = ws.StdlibFunction("_arraycustomtest")
			_ = ws.AllStdlibConstants()
			_ = ws.AllStdlibFunctions()
		})
	}
	wg.Wait()

	// 1. $GUI_EVENT_CLOSE prefers GUIConstantsEx.au3 over deprecated GUIConstants.au3.
	cClose, ok := ws.StdlibConstant("$gui_event_close")
	if !ok {
		t.Fatal("StdlibConstant($gui_event_close) not found")
	}
	if cClose.Name != "$GUI_EVENT_CLOSE" || cClose.Header != "GUIConstantsEx.au3" {
		t.Fatalf("unexpected $GUI_EVENT_CLOSE stdlib entry: %+v", cClose)
	}
	if CanonicalURI(cClose.URI) != CanonicalURI(PathToURI(guiExPath)) {
		t.Errorf("cClose.URI = %q, want %q", cClose.URI, PathToURI(guiExPath))
	}
	if cClose.SelectionRange.Start.Line != 1 {
		t.Errorf("cClose line = %d, want 1", cClose.SelectionRange.Start.Line)
	}
	if cClose.Detail != "= -3" {
		t.Errorf("cClose.Detail = %q, want %q", cClose.Detail, "= -3")
	}
	if !strings.Contains(cClose.DocComment, "dialog box is being closed") {
		t.Errorf("cClose.DocComment = %q, want inline comment", cClose.DocComment)
	}

	// 2. Global Enum constants extracted cleanly.
	cEnumB, ok := ws.StdlibConstant("$GUI_CUSTOM_ENUM_B")
	if !ok || !cEnumB.IsEnum || cEnumB.Header != "GUIConstantsEx.au3" {
		t.Fatalf("unexpected Global Enum entry: ok=%v sym=%+v", ok, cEnumB)
	}

	// 3. Specific *Constants.au3 beats umbrella Constants.au3.
	cFlag, ok := ws.StdlibConstant("$custom_flag")
	if !ok || cFlag.Header != "CustomConstants.au3" || CanonicalURI(cFlag.URI) != CanonicalURI(PathToURI(customConstPath)) {
		t.Fatalf("expected CustomConstants.au3 for $CUSTOM_FLAG, got ok=%v sym=%+v", ok, cFlag)
	}

	// 4. Function stem matching prefers Array.au3 over ZOther.au3.
	fn, ok := ws.StdlibFunction("_ARRAYCUSTOMTEST")
	if !ok {
		t.Fatal("StdlibFunction(_ARRAYCUSTOMTEST) not found")
	}
	if fn.Name != "_ArrayCustomTest" || fn.Header != "Array.au3" {
		t.Fatalf("unexpected _ArrayCustomTest entry: %+v", fn)
	}
	if CanonicalURI(fn.URI) != CanonicalURI(PathToURI(arrayPath)) {
		t.Errorf("fn.URI = %q, want %q", fn.URI, PathToURI(arrayPath))
	}
	if fn.SelectionRange.Start.Line != 2 {
		t.Errorf("fn line = %d, want 2", fn.SelectionRange.Start.Line)
	}
	if len(fn.Params) != 2 || !fn.Params[0].ByRef || fn.Params[1].DefaultText != "0" {
		t.Errorf("unexpected fn.Params: %+v", fn.Params)
	}
	if !strings.Contains(fn.DocComment, "Adds an element") {
		t.Errorf("unexpected fn.DocComment: %q", fn.DocComment)
	}

	// 5. Internal __* functions, $__* constants, and function-local constants must be excluded.
	if _, found := ws.StdlibFunction("__arrayinternalhelper"); found {
		t.Error("internal __ArrayInternalHelper must not be indexed in public stdlib")
	}
	if _, found := ws.StdlibConstant("$__gui_internal_private"); found {
		t.Error("internal $__GUI_INTERNAL_PRIVATE must not be indexed in public stdlib")
	}
	if _, found := ws.StdlibConstant("$local_ignored"); found {
		t.Error("function-local constant $LOCAL_IGNORED must not be indexed in public stdlib")
	}

	// 6. Stdlib scanning must NOT pollute mutable workspace DocumentCount.
	if ws.DocumentCount() != 0 {
		t.Errorf("DocumentCount() = %d, want 0 (stdlib must stay isolated from user workspace index)", ws.DocumentCount())
	}

	// 7. ResolveStdlibHeader resolves directly from StdIncludeDir.
	resolvedPath, ok := ws.ResolveStdlibHeader("Array.au3")
	if !ok || CanonicalPath(resolvedPath) != CanonicalPath(arrayPath) {
		t.Fatalf("ResolveStdlibHeader(Array.au3) = (%q, %v), want %q", resolvedPath, ok, arrayPath)
	}

	// 8. Updating StdIncludeDir to empty and re-scanning clears the stdlib index cleanly.
	ws.UpdateConfig(Config{StdIncludeDir: ""})
	if err := ws.ScanStdlib(t.Context()); err != nil {
		t.Fatalf("ScanStdlib(empty) error: %v", err)
	}
	if fnCnt, cCnt := ws.StdlibCounts(); fnCnt != 0 || cCnt != 0 {
		t.Errorf("expected cleared stdlib index, got funcs=%d consts=%d", fnCnt, cCnt)
	}
}

func TestExtractStdlibFileSymbolsDoesNotPinRawSource(t *testing.T) {
	pad := strings.Repeat("; stdlib padding comment\n", 2048)
	raw := strings.Join([]string{
		`#include-once`,
		`Global Const $std_flag = 42 ; inline constant description`,
		`; single line function doc`,
		`Func _std_helper($arg = "default_val")`,
		`    Return $arg`,
		`EndFunc`,
		pad,
	}, "\n")

	doc := parser.Parse("file:///Include/TestStd.au3", raw)
	funcs, consts := extractStdlibFileSymbols(doc, "TestStd.au3")
	if len(funcs) != 1 || len(consts) != 1 {
		t.Fatalf("got funcs=%d consts=%d, want 1 and 1", len(funcs), len(consts))
	}

	rawStart := uintptr(unsafe.Pointer(unsafe.StringData(raw)))
	rawEnd := rawStart + uintptr(len(raw))
	assertUnpinned := func(label, s string) {
		t.Helper()
		if len(s) == 0 {
			return
		}
		p := uintptr(unsafe.Pointer(unsafe.StringData(s)))
		if p >= rawStart && p < rawEnd {
			t.Errorf("%s (%q) still pins raw stdlib source buffer", label, s)
		}
	}

	fn := funcs[0]
	assertUnpinned("Func.Name", fn.Name)
	assertUnpinned("Func.LowerName", fn.LowerName)
	assertUnpinned("Func.Signature", fn.Signature)
	assertUnpinned("Func.Detail", fn.Detail)
	assertUnpinned("Func.DocComment", fn.DocComment)
	for _, p := range fn.Params {
		assertUnpinned("Param.Name", p.Name)
		assertUnpinned("Param.LowerName", p.LowerName)
		assertUnpinned("Param.DefaultText", p.DefaultText)
	}

	c := consts[0]
	assertUnpinned("Const.Name", c.Name)
	assertUnpinned("Const.LowerName", c.LowerName)
	assertUnpinned("Const.Signature", c.Signature)
	assertUnpinned("Const.Detail", c.Detail)
	assertUnpinned("Const.DocComment", c.DocComment)
	runtime.KeepAlive(raw)
}
