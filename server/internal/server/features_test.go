package server

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/builtins"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/lexer"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/protocol"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/workspace"
)

func findCompletionItem(items []protocol.CompletionItem, label string) *protocol.CompletionItem {
	for i := range items {
		if items[i].Label == label {
			return &items[i]
		}
	}
	return nil
}

func TestAutoIncludeCuratedConstantsTransitiveSuppressAndLocalStdlib(t *testing.T) {
	dir := t.TempDir()

	// 1. Offline curated constants: $GUI_EVENT_CLOSE, $STDOUT_CHILD, $COLOR_RED auto-include their headers.
	src := "Local $evt = $GUI_EVENT_\nLocal $f = $STDOUT_\nLocal $c = $COLOR_\n"
	uri := writeTestFile(t, filepath.Join(dir, "offline.au3"), src)

	h := newTestHarness(t, Options{})
	h.initialize(dir, map[string]any{
		"enableDiagnostics": false,
		"workspace":         map[string]any{"enableBackgroundIndex": false},
		"completion":        map[string]any{"autoInsertInclude": true},
	})
	h.didOpen(uri, 1, src)

	var list protocol.CompletionList
	h.callOK("textDocument/completion", protocol.CompletionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
		Position:     posAfter(t, src, "$GUI_EVENT_"),
		Context: &protocol.CompletionContext{
			TriggerKind:      protocol.CompletionTriggerCharacter,
			TriggerCharacter: "$",
		},
	}, &list)

	for _, tc := range []struct {
		label  string
		header string
	}{
		{"$GUI_EVENT_CLOSE", "GUIConstantsEx.au3"},
		{"$STDOUT_CHILD", "AutoItConstants.au3"},
		{"$COLOR_RED", "ColorConstants.au3"},
	} {
		it := findCompletionItem(list.Items, tc.label)
		if it == nil {
			t.Fatalf("expected completion item %q", tc.label)
		}
		if len(it.AdditionalTextEdits) != 1 || it.AdditionalTextEdits[0].NewText != "#include <"+tc.header+">\n" {
			t.Fatalf("expected auto-include %q for %s, got %+v", tc.header, tc.label, it.AdditionalTextEdits)
		}
	}

	// 2. Transitive downward `#include` must suppress duplicate auto-include edits!
	commonPath := filepath.Join(dir, "common.au3")
	writeTestFile(t, commonPath, "#include <GUIConstantsEx.au3>\nGlobal Const $MY_COMMON = 1\n")
	transSrc := "#include \"common.au3\"\nLocal $evt = $GUI_EVENT_\n"
	transURI := writeTestFile(t, filepath.Join(dir, "trans.au3"), transSrc)
	h.didOpen(transURI, 1, transSrc)

	list = protocol.CompletionList{}
	h.callOK("textDocument/completion", protocol.CompletionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: transURI},
		Position:     posAfter(t, transSrc, "$GUI_EVENT_"),
	}, &list)
	guiClose := findCompletionItem(list.Items, "$GUI_EVENT_CLOSE")
	if guiClose == nil {
		t.Fatal("expected $GUI_EVENT_CLOSE in completion list")
	}
	if len(guiClose.AdditionalTextEdits) != 0 {
		t.Fatalf("expected 0 AdditionalTextEdits when GUIConstantsEx.au3 is transitively included via common.au3, got %+v", guiClose.AdditionalTextEdits)
	}

	// 3. Configure local AutoIt3 install via didChangeConfiguration (`aiPath`), verify async stdlib indexing!
	fakeInstall := t.TempDir()
	fakeExe := filepath.Join(fakeInstall, "AutoIt3.exe")
	writeTestFile(t, fakeExe, "")
	fakeInc := filepath.Join(fakeInstall, "Include")
	writeTestFile(t, filepath.Join(fakeInc, "MyLocalConstants.au3"), "Global Const $LOCAL_STD_MAGIC = 0x1234 ; custom stdlib magic\n")
	writeTestFile(t, filepath.Join(fakeInc, "MyLocal.au3"), "; Local stdlib helper.\nFunc _MyLocalStdHelper($vIn)\n    Return $vIn\nEndFunc\n")

	h.notify("workspace/didChangeConfiguration", protocol.DidChangeConfigurationParams{
		Settings: json.RawMessage(`{"autoit":{"aiPath":` + mustJSON(t, fakeExe) + `}}`),
	})

	// Wait briefly for the async stdlib worker pool triggered by didChangeConfiguration.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, ok := h.srv.ws.StdlibConstant("$local_std_magic"); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for async stdlib indexing after aiPath configuration change")
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Constant completion includes local stdlib constant with auto-include.
	list = protocol.CompletionList{}
	h.callOK("textDocument/completion", protocol.CompletionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
		Position:     posAfter(t, src, "$GUI_EVENT_"),
	}, &list)
	localConst := findCompletionItem(list.Items, "$LOCAL_STD_MAGIC")
	if localConst == nil {
		t.Fatal("expected $LOCAL_STD_MAGIC from local stdlib in $ completion")
	}
	if len(localConst.AdditionalTextEdits) != 1 || localConst.AdditionalTextEdits[0].NewText != "#include <MyLocalConstants.au3>\n" {
		t.Fatalf("unexpected auto-include edit for $LOCAL_STD_MAGIC: %+v", localConst.AdditionalTextEdits)
	}

	// General completion includes local stdlib UDF with auto-include.
	fnSrc := "_MyLocal\n"
	fnURI := writeTestFile(t, filepath.Join(dir, "fn_comp.au3"), fnSrc)
	h.didOpen(fnURI, 1, fnSrc)
	list = protocol.CompletionList{}
	h.callOK("textDocument/completion", protocol.CompletionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: fnURI},
		Position:     posAfter(t, fnSrc, "_MyLocal"),
	}, &list)
	localFn := findCompletionItem(list.Items, "_MyLocalStdHelper")
	if localFn == nil {
		t.Fatal("expected _MyLocalStdHelper from local stdlib in general completion")
	}
	if len(localFn.AdditionalTextEdits) != 1 || localFn.AdditionalTextEdits[0].NewText != "#include <MyLocal.au3>\n" {
		t.Fatalf("unexpected auto-include edit for _MyLocalStdHelper: %+v", localFn.AdditionalTextEdits)
	}
}

func TestSmarterIncludeInsertPlacement(t *testing.T) {
	dir := t.TempDir()
	h := newTestHarness(t, Options{})
	h.initialize(dir, map[string]any{
		"enableDiagnostics": false,
		"workspace":         map[string]any{"enableBackgroundIndex": false},
		"completion":        map[string]any{"autoInsertInclude": true},
	})

	// 1. File with full AutoIt3 top preamble (comments, #cs..#ce, #Region wrapper block, #RequireAdmin, #NoTrayIcon, #pragma).
	preambleSrc := strings.Join([]string{
		`; File header comment`,
		`#cs`,
		`Multi-line license header`,
		`#ce`,
		``,
		`#Region ;**** Directives created by AutoIt3Wrapper_GUI ****`,
		`#AutoIt3Wrapper_UseX64=y`,
		`#AutoIt3Wrapper_Res_Description=Demo`,
		`#EndRegion ;**** Directives created by AutoIt3Wrapper_GUI ****`,
		``,
		`#RequireAdmin`,
		`#NoTrayIcon`,
		`#pragma compile(Out, demo.exe)`,
		``,
		`Local $evt = $GUI_EVENT_CLOSE`,
	}, "\n") + "\n"
	uri := writeTestFile(t, filepath.Join(dir, "preamble.au3"), preambleSrc)
	h.didOpen(uri, 1, preambleSrc)

	guiPos := posOf(t, preambleSrc, "$GUI_EVENT_CLOSE")
	var actions []protocol.CodeAction
	h.callOK("textDocument/codeAction", protocol.CodeActionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
		Range:        protocol.Range{Start: guiPos, End: guiPos},
		Context:      protocol.CodeActionContext{Diagnostics: []protocol.Diagnostic{}},
	}, &actions)
	if len(actions) != 1 || actions[0].Edit == nil || len(actions[0].Edit.Changes[uri]) != 1 {
		t.Fatalf("expected 1 quickfix action for preamble.au3, got %+v", actions)
	}
	edit := actions[0].Edit.Changes[uri][0]
	// Line 12 is `#pragma compile(Out, demo.exe)`, so line 13 (right after #pragma, before blank line 13) is ideal!
	if edit.Range.Start.Line != 13 || edit.Range.Start.Character != 0 || edit.NewText != "#include <GUIConstantsEx.au3>\n" {
		t.Fatalf("expected include inserted at line 13 after top preamble, got %+v", edit)
	}

	// 2. File whose top #Region contains regular AutoIt code must NOT skip past the user code!
	codeRegionSrc := strings.Join([]string{
		`#Region Main App`,
		`Local $evt = $GUI_EVENT_CLOSE`,
		`#EndRegion`,
	}, "\n") + "\n"
	codeRegURI := writeTestFile(t, filepath.Join(dir, "code_region.au3"), codeRegionSrc)
	h.didOpen(codeRegURI, 1, codeRegionSrc)
	guiPos2 := posOf(t, codeRegionSrc, "$GUI_EVENT_CLOSE")
	actions = nil
	h.callOK("textDocument/codeAction", protocol.CodeActionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: codeRegURI},
		Range:        protocol.Range{Start: guiPos2, End: guiPos2},
		Context:      protocol.CodeActionContext{Diagnostics: []protocol.Diagnostic{}},
	}, &actions)
	if len(actions) != 1 || actions[0].Edit == nil || len(actions[0].Edit.Changes[codeRegURI]) != 1 {
		t.Fatalf("expected 1 quickfix action for code_region.au3, got %+v", actions)
	}
	edit2 := actions[0].Edit.Changes[codeRegURI][0]
	if edit2.Range.Start.Line != 0 || edit2.NewText != "#include <GUIConstantsEx.au3>\n" {
		t.Fatalf("expected include at line 0 when top #Region contains code, got %+v", edit2)
	}

	// 3. File with existing `#include` keeps inserting right after the last `#include`.
	existingIncSrc := strings.Join([]string{
		`#AutoIt3Wrapper_UseX64=y`,
		`#include <Array.au3>`,
		`Local $evt = $GUI_EVENT_CLOSE`,
	}, "\n") + "\n"
	existingURI := writeTestFile(t, filepath.Join(dir, "existing.au3"), existingIncSrc)
	h.didOpen(existingURI, 1, existingIncSrc)
	guiPos3 := posOf(t, existingIncSrc, "$GUI_EVENT_CLOSE")
	actions = nil
	h.callOK("textDocument/codeAction", protocol.CodeActionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: existingURI},
		Range:        protocol.Range{Start: guiPos3, End: guiPos3},
		Context:      protocol.CodeActionContext{Diagnostics: []protocol.Diagnostic{}},
	}, &actions)
	if len(actions) != 1 || actions[0].Edit == nil || len(actions[0].Edit.Changes[existingURI]) != 1 {
		t.Fatalf("expected 1 quickfix action for existing.au3, got %+v", actions)
	}
	edit3 := actions[0].Edit.Changes[existingURI][0]
	if edit3.Range.Start.Line != 2 || edit3.NewText != "#include <GUIConstantsEx.au3>\n" {
		t.Fatalf("expected include at line 2 after existing #include, got %+v", edit3)
	}
}

func TestCodeActionQuickFixMissingInclude(t *testing.T) {
	dir := t.TempDir()
	h := newTestHarness(t, Options{})
	initRes := h.initialize(dir, map[string]any{
		"enableDiagnostics": false,
		"workspace":         map[string]any{"enableBackgroundIndex": false},
	})

	if initRes.Capabilities.CodeActionProvider == nil || len(initRes.Capabilities.CodeActionProvider.CodeActionKinds) == 0 ||
		initRes.Capabilities.CodeActionProvider.CodeActionKinds[0] != protocol.CodeActionQuickFix {
		t.Fatalf("expected CodeActionProvider with quickfix capability, got %+v", initRes.Capabilities.CodeActionProvider)
	}

	src := strings.Join([]string{
		`#RequireAdmin`,
		``,
		`Local $evt = $GUI_EVENT_CLOSE`,
		`Local $a[2] = [1, 2]`,
		`_ArrayDisplay($a)`,
		`Local $flags = $STDOUT_CHILD`,
	}, "\n") + "\n"
	uri := writeTestFile(t, filepath.Join(dir, "actions.au3"), src)
	h.didOpen(uri, 1, src)

	// 1. Cursor on `$GUI_EVENT_CLOSE` -> Quick Fix `Add #include <GUIConstantsEx.au3>` inserted at line 1 (after #RequireAdmin).
	guiPos := posOf(t, src, "$GUI_EVENT_CLOSE")
	var actions []protocol.CodeAction
	h.callOK("textDocument/codeAction", protocol.CodeActionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
		Range:        protocol.Range{Start: guiPos, End: guiPos},
		Context:      protocol.CodeActionContext{Diagnostics: []protocol.Diagnostic{}},
	}, &actions)

	if len(actions) != 1 {
		t.Fatalf("expected 1 code action for $GUI_EVENT_CLOSE, got %+v", actions)
	}
	act := actions[0]
	if act.Title != "Add #include <GUIConstantsEx.au3>" || act.Kind != protocol.CodeActionQuickFix || !act.IsPreferred {
		t.Fatalf("unexpected code action metadata: %+v", act)
	}
	if act.Edit == nil || len(act.Edit.Changes[uri]) != 1 {
		t.Fatalf("unexpected code action edit: %+v", act.Edit)
	}
	ed := act.Edit.Changes[uri][0]
	if ed.Range.Start.Line != 1 || ed.NewText != "#include <GUIConstantsEx.au3>\n" {
		t.Fatalf("expected smarter preamble placement at line 1, got %+v", ed)
	}

	// 2. Cursor on `_ArrayDisplay` -> Quick Fix `Add #include <Array.au3>`.
	arrPos := posOf(t, src, "_ArrayDisplay")
	actions = nil
	h.callOK("textDocument/codeAction", protocol.CodeActionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
		Range:        protocol.Range{Start: arrPos, End: arrPos},
		Context:      protocol.CodeActionContext{Diagnostics: []protocol.Diagnostic{}},
	}, &actions)
	if len(actions) != 1 || actions[0].Title != "Add #include <Array.au3>" {
		t.Fatalf("expected Quick Fix for _ArrayDisplay, got %+v", actions)
	}

	// 3. Diagnostic-driven Quick Fix attaches matching Diagnostic.
	stdPos := posOf(t, src, "$STDOUT_CHILD")
	diag := protocol.Diagnostic{
		Range:    protocol.Range{Start: protocol.Position{Line: stdPos.Line, Character: 0}, End: protocol.Position{Line: stdPos.Line, Character: 1}},
		Severity: protocol.SeverityWarning,
		Source:   "AU3Check",
		Message:  "$STDOUT_CHILD: possibly used before declaration.",
	}
	actions = nil
	h.callOK("textDocument/codeAction", protocol.CodeActionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
		Range:        diag.Range,
		Context: protocol.CodeActionContext{
			Diagnostics: []protocol.Diagnostic{diag},
			Only:        []protocol.CodeActionKind{protocol.CodeActionQuickFix},
		},
	}, &actions)
	if len(actions) != 1 || actions[0].Title != "Add #include <AutoItConstants.au3>" {
		t.Fatalf("expected diagnostic Quick Fix for $STDOUT_CHILD, got %+v", actions)
	}
	if len(actions[0].Diagnostics) != 1 || actions[0].Diagnostics[0].Message != diag.Message {
		t.Fatalf("expected attached diagnostic on code action, got %+v", actions[0].Diagnostics)
	}

	// 4. `context.only = ["refactor"]` filters out quickfix actions.
	actions = nil
	h.callOK("textDocument/codeAction", protocol.CodeActionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
		Range:        protocol.Range{Start: guiPos, End: guiPos},
		Context: protocol.CodeActionContext{
			Only: []protocol.CodeActionKind{"refactor"},
		},
	}, &actions)
	if len(actions) != 0 {
		t.Fatalf("expected 0 actions when only=[refactor], got %+v", actions)
	}

	// 5. Once `#include <GUIConstantsEx.au3>` is added, Quick Fix disappears.
	withInc := "#RequireAdmin\n#include <GUIConstantsEx.au3>\n\nLocal $evt = $GUI_EVENT_CLOSE\n"
	h.didChange(uri, 2, protocol.TextDocumentContentChangeEvent{Text: withInc})
	guiPos2 := posOf(t, withInc, "$GUI_EVENT_CLOSE")
	actions = nil
	h.callOK("textDocument/codeAction", protocol.CodeActionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
		Range:        protocol.Range{Start: guiPos2, End: guiPos2},
		Context:      protocol.CodeActionContext{},
	}, &actions)
	if len(actions) != 0 {
		t.Fatalf("expected 0 actions after adding include, got %+v", actions)
	}
}

func TestDefinitionNativeMacroStdlibAndVirtualDocument(t *testing.T) {
	dir := t.TempDir()
	src := strings.Join([]string{
		`Local $sDir = @ScriptDir`,
		`MsgBox(0, "Title", $sDir)`,
		`Local $evt = $GUI_EVENT_CLOSE`,
		`Local $a[1] = [1]`,
		`_ArrayDisplay($a)`,
		`Local $m = $ONLY_IN_LOCAL_STDLIB`,
	}, "\n") + "\n"
	uri := writeTestFile(t, filepath.Join(dir, "nav_builtins.au3"), src)

	// --- Phase A: Offline mode (no local AutoIt3 Include dir) ---
	hOffline := newTestHarness(t, Options{})
	hOffline.initialize(dir, map[string]any{
		"enableDiagnostics": false,
		"workspace":         map[string]any{"enableBackgroundIndex": false},
	})
	hOffline.didOpen(uri, 1, src)

	// Fetch virtual stub via custom LSP request `autoit/virtualDocument`.
	var vdoc protocol.VirtualDocumentResult
	hOffline.callOK("autoit/virtualDocument", protocol.VirtualDocumentParams{
		URI: builtins.VirtualStubURI,
	}, &vdoc)
	if !strings.Contains(vdoc.Content, "Func MsgBox(") || !strings.Contains(vdoc.Content, "@ScriptDir") {
		t.Fatalf("virtual document missing expected stub declarations")
	}

	// Normalized casing/slash variant also works; unknown URI returns JSON-RPC error.
	var vdocNorm protocol.VirtualDocumentResult
	hOffline.callOK("autoit/virtualDocument", protocol.VirtualDocumentParams{
		URI: "autoit-builtin:/Builtins.au3",
	}, &vdocNorm)
	if vdocNorm.Content != vdoc.Content {
		t.Fatal("normalized virtual document URI did not return identical stub content")
	}
	errResp := hOffline.call("autoit/virtualDocument", protocol.VirtualDocumentParams{
		URI: "autoit-builtin:///does_not_exist.au3",
	})
	if errResp.Error == nil || errResp.Error.Code != protocol.CodeInvalidParams {
		t.Fatalf("expected CodeInvalidParams for unknown virtual URI, got %+v", errResp)
	}

	stubLines := lexer.NewLineIndex(vdoc.Content)
	sliceStub := func(r protocol.Range) string {
		s := stubLines.OffsetAt(r.Start.Line, r.Start.Character)
		e := stubLines.OffsetAt(r.End.Line, r.End.Character)
		return vdoc.Content[s:e]
	}

	// Check MsgBox, @ScriptDir, $GUI_EVENT_CLOSE, _ArrayDisplay all jump accurately into virtual stub.
	for _, tc := range []struct {
		needle string
		want   string
	}{
		{"MsgBox", "MsgBox"},
		{"@ScriptDir", "@ScriptDir"},
		{"$GUI_EVENT_CLOSE", "$GUI_EVENT_CLOSE"},
		{"_ArrayDisplay", "_ArrayDisplay"},
	} {
		var locs []protocol.Location
		hOffline.callOK("textDocument/definition", protocol.DefinitionParams{
			TextDocument: protocol.TextDocumentIdentifier{URI: uri},
			Position:     posOf(t, src, tc.needle),
		}, &locs)
		if len(locs) != 1 {
			t.Fatalf("offline definition(%s) = %+v, want 1 location", tc.needle, locs)
		}
		if locs[0].URI != builtins.VirtualStubURI {
			t.Fatalf("offline definition(%s).URI = %q, want %q", tc.needle, locs[0].URI, builtins.VirtualStubURI)
		}
		if got := sliceStub(locs[0].Range); !strings.EqualFold(got, tc.want) {
			t.Fatalf("offline definition(%s) range sliced %q, want %q", tc.needle, got, tc.want)
		}
	}

	// --- Phase B: Local AutoIt3 Include dir present ---
	fakeInstall := t.TempDir()
	fakeExe := filepath.Join(fakeInstall, "AutoIt3.exe")
	writeTestFile(t, fakeExe, "")
	fakeInc := filepath.Join(fakeInstall, "Include")

	guiExPath := filepath.Join(fakeInc, "GUIConstantsEx.au3")
	guiExURI := writeTestFile(t, guiExPath, "#include-once\n; Close event\nGlobal Const $GUI_EVENT_CLOSE = -3\n")
	arrayPath := filepath.Join(fakeInc, "Array.au3")
	arrayURI := writeTestFile(t, arrayPath, "#include-once\n; Display array\nFunc _ArrayDisplay(Const ByRef $aArray, $sTitle = 'ArrayDisplay')\nEndFunc\n")
	localOnlyPath := filepath.Join(fakeInc, "LocalOnlyConstants.au3")
	localOnlyURI := writeTestFile(t, localOnlyPath, "#include-once\nGlobal Const $ONLY_IN_LOCAL_STDLIB = 77\n")

	hLocal := newTestHarness(t, Options{})
	hLocal.initialize(dir, map[string]any{
		"aiPath":            fakeExe,
		"enableDiagnostics": false,
		"workspace":         map[string]any{"enableBackgroundIndex": false},
	})
	hLocal.didOpen(uri, 1, src)

	// Immediately test on-demand header fallback (even before waiting for async stdlib scan!).
	var locs []protocol.Location
	hLocal.callOK("textDocument/definition", protocol.DefinitionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
		Position:     posOf(t, src, "_ArrayDisplay"),
	}, &locs)
	if len(locs) != 1 || workspace.CanonicalURI(locs[0].URI) != workspace.CanonicalURI(arrayURI) || locs[0].Range.Start.Line != 2 {
		t.Fatalf("expected _ArrayDisplay to jump to real Array.au3 line 2, got %+v", locs)
	}

	// Ensure stdlib index is fully populated for local-only symbols.
	hLocal.srv.ws.EnsureStdlibIndexed()

	// $GUI_EVENT_CLOSE jumps to real GUIConstantsEx.au3 line 2!
	locs = nil
	hLocal.callOK("textDocument/definition", protocol.DefinitionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
		Position:     posOf(t, src, "$GUI_EVENT_CLOSE"),
	}, &locs)
	if len(locs) != 1 || workspace.CanonicalURI(locs[0].URI) != workspace.CanonicalURI(guiExURI) || locs[0].Range.Start.Line != 2 {
		t.Fatalf("expected $GUI_EVENT_CLOSE to jump to real GUIConstantsEx.au3 line 2, got %+v", locs)
	}

	// Local-only stdlib constant jumps to real LocalOnlyConstants.au3 line 1!
	locs = nil
	hLocal.callOK("textDocument/definition", protocol.DefinitionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
		Position:     posOf(t, src, "$ONLY_IN_LOCAL_STDLIB"),
	}, &locs)
	if len(locs) != 1 || workspace.CanonicalURI(locs[0].URI) != workspace.CanonicalURI(localOnlyURI) || locs[0].Range.Start.Line != 1 {
		t.Fatalf("expected $ONLY_IN_LOCAL_STDLIB to jump to real LocalOnlyConstants.au3 line 1, got %+v", locs)
	}

	// Native MsgBox still jumps to virtual stub even when local AutoIt3 is installed!
	locs = nil
	hLocal.callOK("textDocument/definition", protocol.DefinitionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
		Position:     posOf(t, src, "MsgBox"),
	}, &locs)
	if len(locs) != 1 || locs[0].URI != builtins.VirtualStubURI {
		t.Fatalf("expected native MsgBox to jump to virtual stub, got %+v", locs)
	}
}

func TestVirtualBuiltinURISafetyGuards(t *testing.T) {
	dir := t.TempDir()
	var execCalls atomic.Int32

	h := newTestHarness(t, Options{
		ExecFunc: func(_ context.Context, _ string, _ []string, _ string) ([]byte, error) {
			execCalls.Add(1)
			return nil, nil
		},
	})
	h.initialize(dir, map[string]any{
		"enableDiagnostics": true,
		"diagnostics":       map[string]any{"onType": true, "debounceMs": 20},
		"workspace":         map[string]any{"enableBackgroundIndex": false},
	})

	virtualURI := builtins.VirtualStubURI
	stubContent := h.srv.builtins.VirtualStub().Content

	// Sending didOpen / didChange / didSave / didClose for autoit-builtin: must NEVER
	// index the virtual doc or invoke AU3Check!
	h.didOpen(virtualURI, 1, stubContent)
	h.didChange(virtualURI, 2, protocol.TextDocumentContentChangeEvent{Text: stubContent + "\n"})
	h.notify("textDocument/didSave", protocol.DidSaveTextDocumentParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: virtualURI},
	})

	// Wait past debounce window to prove no diagnostic job was scheduled.
	time.Sleep(80 * time.Millisecond)

	if calls := execCalls.Load(); calls != 0 {
		t.Fatalf("expected 0 AU3Check invocations for autoit-builtin URI, got %d", calls)
	}
	if h.srv.ws.IsOpen(virtualURI) {
		t.Fatal("autoit-builtin URI must never be added to workspace openDocs")
	}
	if h.srv.ws.DocumentCount() != 0 {
		t.Fatalf("autoit-builtin URI must never be added to workspace index, got DocumentCount=%d", h.srv.ws.DocumentCount())
	}

	// prepareRename must return null on autoit-builtin URI.
	prepResp := h.call("textDocument/prepareRename", protocol.PrepareRenameParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: virtualURI},
		Position:     protocol.Position{Line: 0, Character: 0},
	})
	if prepResp.Error != nil || strings.TrimSpace(string(prepResp.Result)) != "null" {
		t.Fatalf("expected null prepareRename on virtual URI, got result=%s err=%v", string(prepResp.Result), prepResp.Error)
	}

	// rename must return an error on autoit-builtin URI.
	renResp := h.call("textDocument/rename", protocol.RenameParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: virtualURI},
		Position:     protocol.Position{Line: 0, Character: 0},
		NewName:      "NewName",
	})
	if renResp.Error == nil {
		t.Fatalf("expected rename error on virtual URI, got result=%s", string(renResp.Result))
	}

	// codeAction must return empty list on autoit-builtin URI.
	var actions []protocol.CodeAction
	h.callOK("textDocument/codeAction", protocol.CodeActionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: virtualURI},
		Range:        protocol.Range{},
		Context:      protocol.CodeActionContext{},
	}, &actions)
	if len(actions) != 0 {
		t.Fatalf("expected 0 code actions on virtual URI, got %+v", actions)
	}

	// didClose on virtual URI is a clean no-op.
	h.didClose(virtualURI)
	if calls := execCalls.Load(); calls != 0 {
		t.Fatalf("expected 0 AU3Check calls after virtual didClose, got %d", calls)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return string(b)
}

func TestCompletionLazyResolveCancelledAndCompactedDocSafety(t *testing.T) {
	dir := t.TempDir()
	modSrc := strings.Join([]string{
		`#include "helper.au3"`,
		`Func ExtraWorkspaceFn($x)`,
		`    Return $x`,
		`EndFunc`,
	}, "\n") + "\n"
	helperSrc := "Global Const $gHelperConst = 9\nFunc HelperFn()\n    Return $gHelperConst\nEndFunc\n"
	mainSrc := strings.Join([]string{
		`Local $MB_OK = 1`,
		`_ArrayDis`,
		`$GUI_EVENT_`,
	}, "\n") + "\n"

	writeTestFile(t, filepath.Join(dir, "helper.au3"), helperSrc)
	modURI := writeTestFile(t, filepath.Join(dir, "mod.au3"), modSrc)
	mainURI := writeTestFile(t, filepath.Join(dir, "main.au3"), mainSrc)

	fakeInstall := t.TempDir()
	fakeExe := filepath.Join(fakeInstall, "AutoIt3.exe")
	writeTestFile(t, fakeExe, "")
	writeTestFile(t, filepath.Join(fakeInstall, "Include", "MyResolve.au3"),
		"; Custom stdlib function docs.\nFunc _ResolveStdFn($a)\n    Return $a\nEndFunc\n")

	h := newTestHarness(t, Options{})
	initRes := h.initialize(dir, map[string]any{
		"aiPath":            fakeExe,
		"enableDiagnostics": false,
		"workspace":         map[string]any{"enableBackgroundIndex": false},
		"completion":        map[string]any{"autoInsertInclude": true},
	})
	if initRes.Capabilities.CompletionProvider == nil || !initRes.Capabilities.CompletionProvider.ResolveProvider {
		t.Fatalf("expected CompletionProvider.ResolveProvider=true, got %+v", initRes.Capabilities.CompletionProvider)
	}

	h.srv.ws.EnsureStdlibIndexed()
	if _, err := h.srv.ws.IndexFile(filepath.Join(dir, "mod.au3")); err != nil {
		t.Fatalf("IndexFile(mod.au3): %v", err)
	}
	h.didOpen(mainURI, 1, mainSrc)

	// 1. General completion includes workspace functions via AllFunctions(), omits heavy
	// builtin/stdlib Documentation up front, and preserves AdditionalTextEdits.
	var list protocol.CompletionList
	h.callOK("textDocument/completion", protocol.CompletionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: mainURI},
		Position:     posAfter(t, mainSrc, "_ArrayDis"),
	}, &list)

	if findCompletionItem(list.Items, "ExtraWorkspaceFn") == nil {
		t.Fatalf("expected ExtraWorkspaceFn from workspace AllFunctions() in general completion")
	}

	msgBox := findCompletionItem(list.Items, "MsgBox")
	if msgBox == nil {
		t.Fatal("expected MsgBox in general completion")
	}
	if msgBox.Documentation != nil {
		t.Fatalf("expected MsgBox Documentation to be deferred to completionItem/resolve, got %#v", msgBox.Documentation)
	}

	stdFn := findCompletionItem(list.Items, "_ResolveStdFn")
	if stdFn == nil {
		t.Fatal("expected _ResolveStdFn in general completion")
	}
	if stdFn.Documentation != nil {
		t.Fatalf("expected _ResolveStdFn Documentation to be deferred, got %#v", stdFn.Documentation)
	}
	if len(stdFn.AdditionalTextEdits) != 1 || stdFn.AdditionalTextEdits[0].NewText != "#include <MyResolve.au3>\n" {
		t.Fatalf("expected auto-include edit on _ResolveStdFn, got %+v", stdFn.AdditionalTextEdits)
	}

	// 2. completionItem/resolve lazily populates Markdown documentation for builtins & stdlib.
	var resolvedMsgBox protocol.CompletionItem
	h.callOK("completionItem/resolve", *msgBox, &resolvedMsgBox)
	if resolvedMsgBox.Documentation == nil {
		t.Fatalf("expected completionItem/resolve to populate MsgBox Documentation")
	}

	var resolvedStdFn protocol.CompletionItem
	h.callOK("completionItem/resolve", *stdFn, &resolvedStdFn)
	docJSON, _ := json.Marshal(resolvedStdFn.Documentation)
	if !strings.Contains(string(docJSON), "Custom stdlib function docs.") {
		t.Fatalf("expected completionItem/resolve to populate _ResolveStdFn docs, got %s", docJSON)
	}

	// 3. completionItem/resolve does NOT overwrite user-scoped symbols (sortText "0_".."3_") with builtin docs.
	userShadow := protocol.CompletionItem{
		Label:    "$MB_OK",
		Kind:     protocol.CompletionKindVariable,
		Detail:   "Local",
		SortText: "0_$mb_ok",
	}
	var resolvedUser protocol.CompletionItem
	h.callOK("completionItem/resolve", userShadow, &resolvedUser)
	if resolvedUser.Documentation != nil {
		t.Fatalf("expected user-scoped $MB_OK not to receive builtin docs on resolve, got %#v", resolvedUser.Documentation)
	}

	// 4. Cancelled contexts abort completion and references cleanly.
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := h.srv.handleCompletion(cancelledCtx, protocol.CompletionParams{
		TextDocumentPositionParams: protocol.TextDocumentPositionParams{
			TextDocument: protocol.TextDocumentIdentifier{URI: mainURI},
			Position:     posAfter(t, mainSrc, "_ArrayDis"),
		},
	}); err == nil {
		t.Fatal("expected error from handleCompletion with cancelled context")
	}
	if _, err := h.srv.handleReferences(cancelledCtx, protocol.ReferenceParams{
		TextDocumentPositionParams: protocol.TextDocumentPositionParams{
			TextDocument: protocol.TextDocumentIdentifier{URI: mainURI},
			Position:     posOf(t, mainSrc, "$MB_OK"),
		},
	}); err == nil {
		t.Fatal("expected error from handleReferences with cancelled context")
	}

	// 5. Compacted non-open documents (Lines == nil, Tokens == nil) never panic in handlers.
	compactedDoc, ok := h.srv.ws.GetDocument(modURI)
	if !ok || compactedDoc == nil {
		t.Fatal("expected mod.au3 in workspace")
	}
	if compactedDoc.Lines != nil || len(compactedDoc.Tokens) != 0 {
		t.Fatalf("expected non-open mod.au3 to be compacted, got Lines=%v Tokens=%d", compactedDoc.Lines != nil, len(compactedDoc.Tokens))
	}

	var docSyms []protocol.DocumentSymbol
	h.callOK("textDocument/documentSymbol", protocol.DocumentSymbolParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: modURI},
	}, &docSyms)
	if len(docSyms) == 0 || docSyms[0].Name != "ExtraWorkspaceFn" {
		t.Fatalf("expected documentSymbol on compacted doc to still list ExtraWorkspaceFn, got %+v", docSyms)
	}

	var links []protocol.DocumentLink
	h.callOK("textDocument/documentLink", protocol.DocumentLinkParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: modURI},
	}, &links)
	if len(links) != 1 {
		t.Fatalf("expected 1 documentLink on compacted doc, got %+v", links)
	}

	var folds []protocol.FoldingRange
	h.callOK("textDocument/foldingRange", protocol.FoldingRangeParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: modURI},
	}, &folds)

	var actions []protocol.CodeAction
	h.callOK("textDocument/codeAction", protocol.CodeActionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: modURI},
		Range:        protocol.Range{},
		Context:      protocol.CodeActionContext{},
	}, &actions)

	_ = h.call("textDocument/hover", protocol.HoverParams{
		TextDocumentPositionParams: protocol.TextDocumentPositionParams{
			TextDocument: protocol.TextDocumentIdentifier{URI: modURI},
			Position:     protocol.Position{Line: 1, Character: 6},
		},
	})
	_ = h.call("textDocument/completion", protocol.CompletionParams{
		TextDocumentPositionParams: protocol.TextDocumentPositionParams{
			TextDocument: protocol.TextDocumentIdentifier{URI: modURI},
			Position:     protocol.Position{Line: 1, Character: 6},
		},
	})
}
