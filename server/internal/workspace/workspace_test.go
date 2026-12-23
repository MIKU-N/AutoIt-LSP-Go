package workspace

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/parser"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/protocol"
)

func mustWriteFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("MkdirAll(%q): %v", p, err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile(%q): %v", p, err)
	}
}

func TestDetectAutoItInstallSafe(t *testing.T) {
	var wg sync.WaitGroup
	results := make([]AutoItInstall, 8)
	for i := range results {
		wg.Go(func() {
			results[i] = DetectAutoItInstall()
		})
	}
	wg.Wait()

	for i := 1; i < len(results); i++ {
		if !reflect.DeepEqual(results[0], results[i]) {
			t.Fatalf("DetectAutoItInstall mismatch between goroutines: %+v vs %+v", results[0], results[i])
		}
	}
	if runtime.GOOS != "windows" {
		if results[0].InstallDir != "" || results[0].StdIncludeDir != "" || len(results[0].UserIncludeDirs) != 0 {
			t.Fatalf("expected empty AutoItInstall on %s, got %+v", runtime.GOOS, results[0])
		}
	}
}

func TestURIAndPathRoundTrips(t *testing.T) {
	t.Run("Windows drive letters and percent-encoding", func(t *testing.T) {
		got1 := URIToPath("file:///C:/foo/bar.au3")
		want1 := filepath.FromSlash("C:/foo/bar.au3")
		if got1 != want1 {
			t.Fatalf("URIToPath(file:///C:/foo/bar.au3) = %q, want %q", got1, want1)
		}

		got2 := URIToPath("file:///c%3A/foo/bar.au3")
		if got2 != want1 {
			t.Fatalf("URIToPath(file:///c%%3A/foo/bar.au3) = %q, want %q", got2, want1)
		}

		uriFromWin := PathToURI(`C:\foo\bar.au3`)
		if uriFromWin != "file:///C:/foo/bar.au3" {
			t.Fatalf("PathToURI(C:\\foo\\bar.au3) = %q, want %q", uriFromWin, "file:///C:/foo/bar.au3")
		}

		uriFromLower := PathToURI(`c:/foo/sub/../bar.au3`)
		if uriFromLower != "file:///C:/foo/bar.au3" {
			t.Fatalf("PathToURI(c:/foo/sub/../bar.au3) = %q, want %q", uriFromLower, "file:///C:/foo/bar.au3")
		}
	})

	t.Run("Spaces and non-ASCII UTF-8", func(t *testing.T) {
		winPath := `C:\Program Files (x86)\AutoIt3\Include\测试 文件.au3`
		uri := PathToURI(winPath)
		if !strings.HasPrefix(uri, "file:///C:/Program%20Files%20") {
			t.Fatalf("unexpected encoded URI: %q", uri)
		}
		roundTrip := URIToPath(uri)
		want := filepath.FromSlash("C:/Program Files (x86)/AutoIt3/Include/测试 文件.au3")
		if roundTrip != want {
			t.Fatalf("round-trip URIToPath(%q) = %q, want %q", uri, roundTrip, want)
		}
		if PathToURI(roundTrip) != uri {
			t.Fatalf("second round-trip PathToURI(%q) = %q, want %q", roundTrip, PathToURI(roundTrip), uri)
		}
	})

	t.Run("UNC paths", func(t *testing.T) {
		unc := `\\fileserver\AutoItShare\libs\common.au3`
		uri := PathToURI(unc)
		if uri != "file://fileserver/AutoItShare/libs/common.au3" {
			t.Fatalf("PathToURI(UNC) = %q, want %q", uri, "file://fileserver/AutoItShare/libs/common.au3")
		}
		if got := URIToPath(uri); got != unc {
			t.Fatalf("URIToPath(UNC URI) = %q, want %q", got, unc)
		}
		if CanonicalURI("file://FileServer/AutoItShare/Libs/Common.au3") != CanonicalURI(uri) {
			t.Fatalf("CanonicalURI mismatch for UNC case variants")
		}
	})

	t.Run("POSIX paths and non-file URIs", func(t *testing.T) {
		if runtime.GOOS != "windows" {
			posix := "/tmp/my project/脚本.au3"
			uri := PathToURI(posix)
			if !strings.HasPrefix(uri, "file:///tmp/my%20project/") {
				t.Fatalf("PathToURI(POSIX) = %q", uri)
			}
			if got := URIToPath(uri); got != posix {
				t.Fatalf("URIToPath(POSIX URI) = %q, want %q", got, posix)
			}
		}

		if got := URIToPath("untitled:Untitled-1"); got != "" {
			t.Fatalf("URIToPath(untitled) = %q, want empty", got)
		}
		if got := CanonicalURI("untitled:Untitled-1"); got != "untitled:Untitled-1" {
			t.Fatalf("CanonicalURI(untitled) = %q, want untitled:Untitled-1", got)
		}
	})

	t.Run("CanonicalPath and CanonicalURI normalization", func(t *testing.T) {
		c1 := CanonicalPath(`C:\Work\Sub\..\Main.au3`)
		c2 := CanonicalPath(`c:/work/main.au3`)
		if c1 != "c:/work/main.au3" || c1 != c2 {
			t.Fatalf("CanonicalPath mismatch: %q vs %q", c1, c2)
		}

		u1 := CanonicalURI("file:///C:/Work/Sub/../Main.au3")
		u2 := CanonicalURI("file:///c%3A/work/main.au3")
		u3 := CanonicalURI(PathToURI(`C:\Work\Main.au3`))
		if u1 != u2 || u1 != u3 {
			t.Fatalf("CanonicalURI mismatch: u1=%q u2=%q u3=%q", u1, u2, u3)
		}
	})
}

func TestResolveIncludeRules(t *testing.T) {
	t.Run("Nested relative include uses including file directory", func(t *testing.T) {
		files := map[string]bool{
			CanonicalPath(`C:\proj\main.au3`):         true,
			CanonicalPath(`C:\proj\helper.au3`):       true, // distractor in root dir
			CanonicalPath(`C:\proj\sub\child.au3`):    true,
			CanonicalPath(`C:\proj\sub\helper.au3`):   true, // must be chosen for child.au3
			CanonicalPath(`C:\proj\shared\util.au3`):  true,
			CanonicalPath(`C:\AutoIt3\Include\h.au3`): true,
		}
		exists := func(p string) bool {
			return files[CanonicalPath(p)]
		}

		inc := parser.IncludeStmt{Path: "helper.au3", IsLibrary: false}
		got, ok := ResolveInclude(`C:\proj\sub\child.au3`, inc, []string{`C:\AutoIt3\Include`}, exists)
		if !ok {
			t.Fatalf("expected nested relative include to resolve")
		}
		if CanonicalPath(got) != CanonicalPath(`C:\proj\sub\helper.au3`) {
			t.Fatalf("nested relative include resolved to %q, want C:\\proj\\sub\\helper.au3", got)
		}

		parentInc := parser.IncludeStmt{Path: "../shared/util.au3", IsLibrary: false}
		gotParent, ok := ResolveInclude(`C:\proj\sub\child.au3`, parentInc, nil, exists)
		if !ok || CanonicalPath(gotParent) != CanonicalPath(`C:\proj\shared\util.au3`) {
			t.Fatalf("parent relative include = (%q, %v), want C:\\proj\\shared\\util.au3", gotParent, ok)
		}
	})

	t.Run("Angle bracket library vs quoted local search order", func(t *testing.T) {
		files := map[string]bool{
			CanonicalPath(`C:\std\Include\Foo.au3`):     true,
			CanonicalPath(`C:\user\Include\Foo.au3`):    true,
			CanonicalPath(`C:\proj\Foo.au3`):            true,
			CanonicalPath(`C:\std\Include\OnlyStd.au3`): true,
			CanonicalPath(`C:\proj\OnlyLocal.au3`):      true,
		}
		exists := func(p string) bool {
			return files[CanonicalPath(p)]
		}
		includeDirs := []string{`C:\std\Include`, `C:\user\Include`}
		fromFile := `C:\proj\main.au3`

		// `<Foo.au3>` must pick stdlib first.
		gotLib, ok := ResolveInclude(fromFile, parser.IncludeStmt{Path: "Foo.au3", IsLibrary: true}, includeDirs, exists)
		if !ok || CanonicalPath(gotLib) != CanonicalPath(`C:\std\Include\Foo.au3`) {
			t.Fatalf("<Foo.au3> resolved to (%q, %v), want stdlib", gotLib, ok)
		}

		// `"Foo.au3"` must pick local directory first.
		gotLocal, ok := ResolveInclude(fromFile, parser.IncludeStmt{Path: "Foo.au3", IsLibrary: false}, includeDirs, exists)
		if !ok || CanonicalPath(gotLocal) != CanonicalPath(`C:\proj\Foo.au3`) {
			t.Fatalf(`"Foo.au3" resolved to (%q, %v), want local dir`, gotLocal, ok)
		}

		// `<OnlyLocal.au3>` falls back to local directory when not in includeDirs.
		gotLibFallback, ok := ResolveInclude(fromFile, parser.IncludeStmt{Path: "OnlyLocal.au3", IsLibrary: true}, includeDirs, exists)
		if !ok || CanonicalPath(gotLibFallback) != CanonicalPath(`C:\proj\OnlyLocal.au3`) {
			t.Fatalf("<OnlyLocal.au3> fallback = (%q, %v), want local dir", gotLibFallback, ok)
		}

		// `"OnlyStd.au3"` falls back to includeDirs when not in local directory.
		gotLocalFallback, ok := ResolveInclude(fromFile, parser.IncludeStmt{Path: "OnlyStd.au3", IsLibrary: false}, includeDirs, exists)
		if !ok || CanonicalPath(gotLocalFallback) != CanonicalPath(`C:\std\Include\OnlyStd.au3`) {
			t.Fatalf(`"OnlyStd.au3" fallback = (%q, %v), want stdlib`, gotLocalFallback, ok)
		}
	})

	t.Run("Absolute path and real filesystem os.Stat fallback", func(t *testing.T) {
		tmp := t.TempDir()
		absFile := filepath.Join(tmp, "abs_lib.au3")
		dirPath := filepath.Join(tmp, "subdir.au3")
		mustWriteFile(t, absFile, "Func AbsFunc()\nEndFunc\n")
		if err := os.MkdirAll(dirPath, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}

		got, ok := ResolveInclude(filepath.Join(tmp, "main.au3"), parser.IncludeStmt{Path: absFile, IsLibrary: false}, nil, nil)
		if !ok || CanonicalPath(got) != CanonicalPath(absFile) {
			t.Fatalf("absolute include = (%q, %v), want %q", got, ok, absFile)
		}

		// Directories must not resolve as include files.
		if _, ok := ResolveInclude(filepath.Join(tmp, "main.au3"), parser.IncludeStmt{Path: "subdir.au3", IsLibrary: false}, nil, nil); ok {
			t.Fatalf("expected directory named subdir.au3 not to resolve as include file")
		}
	})
}

func TestIncludeGraphBidirectionalAndSiblings(t *testing.T) {
	g := NewIncludeGraph()

	mainURI := "file:///C:/Proj/main.au3"
	cfgURI := "file:///C:/Proj/config.au3"
	modAURI := "file:///C:/Proj/modA.au3"
	helperAURI := "file:///C:/Proj/helperA.au3"
	modBURI := "file:///C:/Proj/modB.au3"
	helperBURI := "file:///C:/Proj/helperB.au3"
	altAppURI := "file:///C:/Proj/altApp.au3"
	altOnlyURI := "file:///C:/Proj/altOnly.au3"

	g.Update(mainURI, []string{cfgURI, modAURI, modBURI})
	g.Update(modAURI, []string{helperAURI})
	g.Update(modBURI, []string{helperBURI})
	g.Update(altAppURI, []string{modAURI, altOnlyURI})

	// Downward closure of modA includes itself and helperA.
	downA := g.DownwardClosure("file:///c%3A/proj/modA.au3")
	if len(downA) != 2 {
		t.Fatalf("DownwardClosure(modA) len = %d, want 2: %v", len(downA), downA)
	}
	if _, ok := downA[CanonicalURI(modAURI)]; !ok {
		t.Fatalf("DownwardClosure(modA) missing self")
	}
	if _, ok := downA[CanonicalURI(helperAURI)]; !ok {
		t.Fatalf("DownwardClosure(modA) missing helperA")
	}

	// Reverse closure of helperA includes modA, main, and altApp (and excludes helperA itself).
	revHelperA := g.ReverseClosure(helperAURI)
	if _, hasSelf := revHelperA[CanonicalURI(helperAURI)]; hasSelf {
		t.Fatalf("ReverseClosure(helperA) should not include self")
	}
	for _, want := range []string{modAURI, mainURI, altAppURI} {
		if _, ok := revHelperA[CanonicalURI(want)]; !ok {
			t.Fatalf("ReverseClosure(helperA) missing %s", want)
		}
	}

	// RelatedFiles with no explicit entryPoints discovers siblings from both top-level roots.
	down, sibs := g.RelatedFiles(modAURI, nil)
	if len(down) != 2 {
		t.Fatalf("RelatedFiles downward len = %d, want 2", len(down))
	}
	for _, wantSib := range []string{mainURI, cfgURI, modBURI, helperBURI, altAppURI, altOnlyURI} {
		if _, ok := sibs[CanonicalURI(wantSib)]; !ok {
			t.Fatalf("RelatedFiles(no entryPoints) missing sibling %s", wantSib)
		}
	}

	// RelatedFiles with configured entryPoints prefers main.au3 and excludes altApp/altOnly.
	_, sibsPreferred := g.RelatedFiles(modAURI, []string{`C:\Proj\main.au3`})
	for _, wantSib := range []string{mainURI, cfgURI, modBURI, helperBURI} {
		if _, ok := sibsPreferred[CanonicalURI(wantSib)]; !ok {
			t.Fatalf("RelatedFiles(entryPoints=[main]) missing sibling %s", wantSib)
		}
	}
	if _, leaked := sibsPreferred[CanonicalURI(altOnlyURI)]; leaked {
		t.Fatalf("RelatedFiles(entryPoints=[main]) should not include altOnly.au3")
	}

	// Cycle safety: helperA -> main -> modA -> helperA.
	g.Update(helperAURI, []string{mainURI})
	cycleDown := g.DownwardClosure(mainURI)
	if len(cycleDown) != 6 {
		t.Fatalf("cycle DownwardClosure(main) len = %d, want 6", len(cycleDown))
	}
	cycleRev := g.ReverseClosure(mainURI)
	if _, hasSelf := cycleRev[CanonicalURI(mainURI)]; hasSelf {
		t.Fatalf("cycle ReverseClosure(main) must not include self")
	}
	if _, ok := cycleRev[CanonicalURI(helperAURI)]; !ok {
		t.Fatalf("cycle ReverseClosure(main) missing helperA")
	}

	// Remove vertex cleans both forward and reverse edges.
	g.Remove(modBURI)
	if len(g.Imports(modBURI)) != 0 || len(g.ImportedBy(modBURI)) != 0 {
		t.Fatalf("Remove(modB) did not clear edges")
	}
	if len(g.ImportedBy(helperBURI)) != 0 {
		t.Fatalf("Remove(modB) left stale reverse edge on helperB")
	}
}

func TestApplyContentChangesUTF16AndOverlayLifecycle(t *testing.T) {
	root := t.TempDir()
	inWsPath := filepath.Join(root, "script.au3")
	diskText := "Global $gDisk = 1\nFunc DiskFunc()\nEndFunc\n"
	mustWriteFile(t, inWsPath, diskText)

	ws := NewWorkspace(Config{Roots: []string{root}})
	uri := PathToURI(inWsPath)

	// Open with ASCII + Chinese BMP + astral emoji (surrogate pair = 2 UTF-16 code units).
	initial := "Local $sMsg = \"你好世界\"\r\nLocal $sEmoji = \"😀abc\"\r\nFunc OldName()\nEndFunc\n"
	ws.OpenDocument(uri, 1, initial)

	if !ws.IsOpen(uri) {
		t.Fatalf("expected document to be marked open")
	}

	// Incremental edit 1: replace "世界" (line 0, UTF-16 cols 17..19) with "AutoIt"
	// Line 0: `Local $sMsg = "` = 15 ASCII chars, `你` = col 15, `好` = col 16, `世` = col 17, `界` = col 18..19
	// Incremental edit 2: replace "abc" after "😀" (line 1, UTF-16 cols 19..22) with "XYZ"
	// Line 1: `Local $sEmoji = "` = 17 ASCII chars, `😀` = cols 17..19 (2 UTF-16 units), `a` = 19, `b` = 20, `c` = 21..22
	// Incremental edit 3: rename OldName -> NewName on line 2 (cols 5..12)
	doc, err := ws.ApplyContentChanges(uri, 2, []protocol.TextDocumentContentChangeEvent{
		{
			Range: &protocol.Range{
				Start: protocol.Position{Line: 0, Character: 17},
				End:   protocol.Position{Line: 0, Character: 19},
			},
			Text: "AutoIt",
		},
		{
			Range: &protocol.Range{
				Start: protocol.Position{Line: 1, Character: 19},
				End:   protocol.Position{Line: 1, Character: 22},
			},
			Text: "XYZ",
		},
		{
			Range: &protocol.Range{
				Start: protocol.Position{Line: 2, Character: 5},
				End:   protocol.Position{Line: 2, Character: 12},
			},
			Text: "NewName",
		},
	})
	if err != nil {
		t.Fatalf("ApplyContentChanges failed: %v", err)
	}

	gotSrc, gotVer, ok := ws.GetSource(uri)
	if !ok || gotVer != 2 {
		t.Fatalf("GetSource = (%q, %d, %v), want version 2", gotSrc, gotVer, ok)
	}
	wantSrc := "Local $sMsg = \"你好AutoIt\"\r\nLocal $sEmoji = \"😀XYZ\"\r\nFunc NewName()\nEndFunc\n"
	if gotSrc != wantSrc {
		t.Fatalf("incremental edit result:\ngot:  %q\nwant: %q", gotSrc, wantSrc)
	}
	if len(doc.Functions) != 1 || doc.Functions[0].Name != "NewName" {
		t.Fatalf("AST functions after edit = %+v, want [NewName]", doc.Functions)
	}
	if len(ws.FindFunctions("oldname")) != 0 {
		t.Fatalf("stale function OldName remained in index after edit")
	}
	if len(ws.FindFunctions("newname")) != 1 {
		t.Fatalf("NewName not indexed after edit")
	}

	// Full-text replacement via ApplyContentChanges (Range == nil).
	_, err = ws.ApplyContentChanges(uri, 3, []protocol.TextDocumentContentChangeEvent{
		{Text: "Func ReplacedFull()\nEndFunc\n"},
	})
	if err != nil {
		t.Fatalf("full-text ApplyContentChanges failed: %v", err)
	}
	if len(ws.FindFunctions("replacedfull")) != 1 || len(ws.FindFunctions("newname")) != 0 {
		t.Fatalf("index not updated after full-text ApplyContentChanges")
	}

	// Invalid inverted range returns error.
	if _, err := ws.ApplyContentChanges(uri, 4, []protocol.TextDocumentContentChangeEvent{
		{
			Range: &protocol.Range{
				Start: protocol.Position{Line: 1, Character: 0},
				End:   protocol.Position{Line: 0, Character: 0},
			},
			Text: "bad",
		},
	}); err == nil {
		t.Fatalf("expected error for inverted change range")
	}

	// Closing a workspace file reverts to disk version.
	ws.CloseDocument(uri)
	if ws.IsOpen(uri) {
		t.Fatalf("expected document not open after CloseDocument")
	}
	if len(ws.FindFunctions("diskfunc")) != 1 || len(ws.FindFunctions("replacedfull")) != 0 {
		t.Fatalf("expected CloseDocument on workspace file to revert to disk version")
	}

	// Opening and closing an outside-workspace / untitled document removes it cleanly.
	untitledURI := "untitled:Untitled-1"
	ws.OpenDocument(untitledURI, 1, "Func EphemeralFunc()\nEndFunc\n")
	if len(ws.FindFunctions("ephemeralfunc")) != 1 {
		t.Fatalf("expected untitled function to be indexed while open")
	}
	ws.CloseDocument(untitledURI)
	if _, found := ws.GetDocument(untitledURI); found {
		t.Fatalf("expected untitled doc to be removed on CloseDocument")
	}
	if len(ws.FindFunctions("ephemeralfunc")) != 0 {
		t.Fatalf("expected untitled function to be removed on CloseDocument")
	}
}

func TestScanWorkspaceExclusionsMaxFilesCancelAndOverlay(t *testing.T) {
	t.Run("Exclusions, .gitignore, and open overlay preservation", func(t *testing.T) {
		root := t.TempDir()

		// Root .gitignore with dir ignore, wildcard ignore, and negation.
		mustWriteFile(t, filepath.Join(root, ".gitignore"), strings.Join([]string{
			"# Comment",
			"ignored_dir/",
			"*.gen.au3",
			"!keep.gen.au3",
			"/root_secret.au3",
		}, "\n"))

		// Files that SHOULD be indexed.
		goodMain := filepath.Join(root, "main.au3")
		goodSub := filepath.Join(root, "src", "sub.au3")
		goodNegated := filepath.Join(root, "keep.gen.au3")
		goodSubSecret := filepath.Join(root, "src", "root_secret.au3") // not at root -> allowed
		mustWriteFile(t, goodMain, "Func DiskMain()\nEndFunc\n")
		mustWriteFile(t, goodSub, "Func SubHelper()\nEndFunc\n")
		mustWriteFile(t, goodNegated, "Func KeptGen()\nEndFunc\n")
		mustWriteFile(t, goodSubSecret, "Func SubSecret()\nEndFunc\n")

		// Files that MUST be skipped.
		mustWriteFile(t, filepath.Join(root, ".git", "hook.au3"), "Func SkipGit()\nEndFunc\n")
		mustWriteFile(t, filepath.Join(root, "node_modules", "pkg", "a.au3"), "Func SkipNM()\nEndFunc\n")
		mustWriteFile(t, filepath.Join(root, "BackUp", "main_old1.au3"), "Func SkipBackup()\nEndFunc\n")
		mustWriteFile(t, filepath.Join(root, "dist", "bundle.au3"), "Func SkipDist()\nEndFunc\n")
		mustWriteFile(t, filepath.Join(root, "build", "out.au3"), "Func SkipBuild()\nEndFunc\n")
		mustWriteFile(t, filepath.Join(root, "_old1.au3"), "Func SkipOldFile()\nEndFunc\n")
		mustWriteFile(t, filepath.Join(root, "compiled.a3x"), "Func SkipA3X()\nEndFunc\n")
		mustWriteFile(t, filepath.Join(root, "readme.txt"), "Func SkipTxt()\nEndFunc\n")
		mustWriteFile(t, filepath.Join(root, "ignored_dir", "x.au3"), "Func SkipGitIgnoreDir()\nEndFunc\n")
		mustWriteFile(t, filepath.Join(root, "foo.gen.au3"), "Func SkipGitIgnoreGlob()\nEndFunc\n")
		mustWriteFile(t, filepath.Join(root, "root_secret.au3"), "Func SkipRootSecret()\nEndFunc\n")
		mustWriteFile(t, filepath.Join(root, "vendor", "lib.au3"), "Func SkipCustomGlob()\nEndFunc\n")

		ws := NewWorkspace(Config{
			Roots:        []string{root},
			ExcludeGlobs: []string{"**/vendor/**"},
			MaxFiles:     100,
		})

		// Open main.au3 with unsaved edits BEFORE ScanWorkspace runs.
		mainURI := PathToURI(goodMain)
		ws.OpenDocument(mainURI, 1, "Func UnsavedOverlayMain()\nEndFunc\n")

		if err := ws.ScanWorkspace(t.Context()); err != nil {
			t.Fatalf("ScanWorkspace failed: %v", err)
		}

		// Overlay must NOT be overwritten by disk main.au3!
		if len(ws.FindFunctions("unsavedoverlaymain")) != 1 {
			t.Fatalf("open document overlay was lost during ScanWorkspace")
		}
		if len(ws.FindFunctions("diskmain")) != 0 {
			t.Fatalf("disk version overwrote open document overlay")
		}

		// Expected included files must be indexed.
		for _, fn := range []string{"subhelper", "keptgen", "subsecret"} {
			if len(ws.FindFunctions(fn)) != 1 {
				t.Fatalf("expected function %q to be indexed", fn)
			}
		}

		// Excluded files must NOT be indexed.
		for _, fn := range []string{
			"skipgit", "skipnm", "skipbackup", "skipdist", "skipbuild",
			"skipoldfile", "skipa3x", "skiptxt", "skipgitignoredir",
			"skipgitignoreglob", "skiprootsecret", "skipcustomglob",
		} {
			if len(ws.FindFunctions(fn)) != 0 {
				t.Fatalf("excluded function %q should not have been indexed", fn)
			}
		}
	})

	t.Run("MaxFiles early stop", func(t *testing.T) {
		root := t.TempDir()
		for i := range 25 {
			p := filepath.Join(root, fmt.Sprintf("f_%02d.au3", i))
			mustWriteFile(t, p, fmt.Sprintf("Func Fn%02d()\nEndFunc\n", i))
		}

		ws := NewWorkspace(Config{
			Roots:    []string{root},
			MaxFiles: 7,
		})
		if err := ws.ScanWorkspace(t.Context()); err != nil {
			t.Fatalf("ScanWorkspace failed: %v", err)
		}
		if got := ws.DocumentCount(); got != 7 {
			t.Fatalf("DocumentCount = %d, want exactly 7 (MaxFiles)", got)
		}
	})

	t.Run("MaxFiles zero disables limit", func(t *testing.T) {
		root := t.TempDir()
		for i := range 10 {
			p := filepath.Join(root, fmt.Sprintf("u_%02d.au3", i))
			mustWriteFile(t, p, fmt.Sprintf("Func Unlimited%02d()\nEndFunc\n", i))
		}

		ws := NewWorkspace(Config{
			Roots:    []string{root},
			MaxFiles: 0,
		})
		if got := ws.Config().MaxFiles; got != 0 {
			t.Fatalf("Config().MaxFiles = %d, want 0 (unlimited)", got)
		}
		if err := ws.ScanWorkspace(t.Context()); err != nil {
			t.Fatalf("ScanWorkspace failed: %v", err)
		}
		if got := ws.DocumentCount(); got != 10 {
			t.Fatalf("DocumentCount = %d, want 10 (unlimited)", got)
		}
	})

	t.Run("Context cancellation", func(t *testing.T) {
		root := t.TempDir()
		mustWriteFile(t, filepath.Join(root, "a.au3"), "Func A()\nEndFunc\n")

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		ws := NewWorkspace(Config{Roots: []string{root}})
		err := ws.ScanWorkspace(ctx)
		if err == nil {
			t.Fatalf("expected cancellation error from cancelled context")
		}
		if ws.DocumentCount() != 0 {
			t.Fatalf("expected 0 documents indexed on pre-cancelled context, got %d", ws.DocumentCount())
		}
	})
}

func TestInvertedIndicesMapKeysAndLazyExternalInclude(t *testing.T) {
	wsRoot := t.TempDir()
	extLibDir := t.TempDir()

	// External stdlib/UDF directory OUTSIDE workspace roots (tests lazy external indexing!).
	extBase := filepath.Join(extLibDir, "ExtBase.au3")
	extArray := filepath.Join(extLibDir, "ExtArray.au3")
	mustWriteFile(t, extBase, "Global Const $EXT_CONST = 42\nFunc _ExtBaseHelper()\nEndFunc\n")
	mustWriteFile(t, extArray, "#include <ExtBase.au3>\nFunc _ExtArraySort($aArr)\n\t_ExtBaseHelper()\nEndFunc\n")

	// Workspace files: main includes config, modA, modB.
	mainPath := filepath.Join(wsRoot, "main.au3")
	cfgPath := filepath.Join(wsRoot, "config.au3")
	modAPath := filepath.Join(wsRoot, "modA.au3")
	modBPath := filepath.Join(wsRoot, "modB.au3")

	mustWriteFile(t, cfgPath, strings.Join([]string{
		"Global $gAppConfig[]",
		`$gAppConfig.host = "127.0.0.1"`,
		`$gAppConfig["port"] = 8080`,
		"Global Const $APP_VERSION = '1.0'",
	}, "\n"))

	mustWriteFile(t, modAPath, strings.Join([]string{
		"#include <ExtArray.au3>",
		"Func _GetConfigValue($sKey)",
		"\tLocal $iLocal = 1",
		"\t_ExtArraySort($gAppConfig)",
		"\tReturn $gAppConfig.timeout",
		"EndFunc",
	}, "\n"))

	mustWriteFile(t, modBPath, strings.Join([]string{
		"Func _ShadowTest()",
		"\tLocal $gAppConfig[]",
		"\t$gAppConfig.secretLocalOnly = 1",
		"EndFunc",
		"Func _UseConfig()",
		"\tLocal $v = _GetConfigValue('host')",
		"\t$gAppConfig['retries'] = 3",
		"\tReturn $v",
		"EndFunc",
	}, "\n"))

	mustWriteFile(t, mainPath, strings.Join([]string{
		`#include "config.au3"`,
		`#include "modA.au3"`,
		`#include "modB.au3"`,
		"_UseConfig()",
	}, "\n"))

	ws := NewWorkspace(Config{
		Roots:        []string{wsRoot},
		IncludePaths: []string{extLibDir},
		EntryPoints:  []string{mainPath},
	})
	if err := ws.ScanWorkspace(t.Context()); err != nil {
		t.Fatalf("ScanWorkspace failed: %v", err)
	}

	// Before lazy external include indexing, external library is not yet in workspace docs.
	if len(ws.FindFunctions("_extarraysort")) != 0 {
		t.Fatalf("external library should not be indexed before lazy EnsureIncludedIndexed")
	}

	modAURI := PathToURI(modAPath)
	downward, siblings := ws.ScopedDocuments(modAURI)

	// Downward closure of modA must contain modA (first!), ExtArray.au3, and transitive ExtBase.au3!
	if len(downward) < 3 {
		t.Fatalf("expected >= 3 downward docs (modA + ExtArray + ExtBase), got %d", len(downward))
	}
	if CanonicalURI(downward[0].URI) != CanonicalURI(modAURI) {
		t.Fatalf("expected downward[0] to be modA.au3, got %q", downward[0].URI)
	}
	if len(ws.FindFunctions("_extarraysort")) != 1 {
		t.Fatalf("expected lazy indexing to index _ExtArraySort")
	}
	if len(ws.FindFunctions("_extbasehelper")) != 1 {
		t.Fatalf("expected lazy indexing to transitively index _ExtBaseHelper")
	}

	// Siblings of modA must include main.au3, config.au3, modB.au3.
	sibSet := make(map[string]bool, len(siblings))
	for _, d := range siblings {
		sibSet[CanonicalURI(d.URI)] = true
	}
	for _, p := range []string{mainPath, cfgPath, modBPath} {
		if !sibSet[CanonicalURI(PathToURI(p))] {
			t.Fatalf("ScopedDocuments(modA) missing sibling %s", p)
		}
	}

	// Inverted FindVariables & FindReferences.
	vars := ws.FindVariables("$APP_VERSION")
	if len(vars) != 1 || vars[0].Kind != protocol.SymbolKindConstant || vars[0].Var == nil || !vars[0].Var.IsConst {
		t.Fatalf("FindVariables($APP_VERSION) = %+v", vars)
	}
	callRefs := ws.FindReferences("_getconfigvalue", parser.RefFuncCall)
	if len(callRefs) != 1 || CanonicalURI(callRefs[0].URI) != CanonicalURI(PathToURI(modBPath)) {
		t.Fatalf("FindReferences(_getconfigvalue, RefFuncCall) = %+v", callRefs)
	}

	// SearchWorkspaceSymbols: subsequence/substring query & local-var exclusion.
	syms := ws.SearchWorkspaceSymbols("gcv", 10)
	if len(syms) == 0 || syms[0].Name != "_GetConfigValue" {
		t.Fatalf("SearchWorkspaceSymbols(gcv) = %+v, want _GetConfigValue first", syms)
	}
	localSyms := ws.SearchWorkspaceSymbols("$iLocal", 10)
	if len(localSyms) != 0 {
		t.Fatalf("function-local variable $iLocal should not appear in SearchWorkspaceSymbols: %+v", localSyms)
	}

	// MapKeysFor: global $gAppConfig across modA + siblings (config.au3, modB.au3),
	// excluding shadowed local $gAppConfig.secretLocalOnly inside _ShadowTest!
	keys := ws.MapKeysFor(modAURI, "$gAppConfig", "_getconfigvalue")
	wantKeys := []string{"host", "port", "retries", "timeout"}
	if !reflect.DeepEqual(keys, wantKeys) {
		t.Fatalf("MapKeysFor(global $gAppConfig) = %v, want %v", keys, wantKeys)
	}

	// Inside _ShadowTest where $gAppConfig is declared Local, only its local key is returned.
	shadowKeys := ws.MapKeysFor(PathToURI(modBPath), "$gAppConfig", "_shadowtest")
	wantShadow := []string{"secretLocalOnly"}
	if !reflect.DeepEqual(shadowKeys, wantShadow) {
		t.Fatalf("MapKeysFor(shadowed local $gAppConfig) = %v, want %v", shadowKeys, wantShadow)
	}

	// ResolveIncludeURI helper.
	resolvedURI, ok := ws.ResolveIncludeURI(modAURI, parser.IncludeStmt{Path: "ExtArray.au3", IsLibrary: true})
	if !ok || CanonicalURI(resolvedURI) != CanonicalURI(PathToURI(extArray)) {
		t.Fatalf("ResolveIncludeURI = (%q, %v), want %q", resolvedURI, ok, PathToURI(extArray))
	}

	// RemoveFile removes symbols and references cleanly.
	ws.RemoveFile(modBPath)
	if len(ws.FindFunctions("_useconfig")) != 0 {
		t.Fatalf("expected _UseConfig removed after RemoveFile")
	}
	if len(ws.FindReferences("_getconfigvalue", parser.RefFuncCall)) != 0 {
		t.Fatalf("expected references from modB removed after RemoveFile")
	}
}

func TestWorkspaceConcurrentAccessRace(t *testing.T) {
	root := t.TempDir()
	for i := range 12 {
		p := filepath.Join(root, fmt.Sprintf("mod_%d.au3", i))
		mustWriteFile(t, p, fmt.Sprintf("Global $gVal%d = %d\nFunc _ModFunc%d()\n\tReturn $gVal%d\nEndFunc\n", i, i, i, i))
	}

	ws := NewWorkspace(Config{Roots: []string{root}})
	openPath := filepath.Join(root, "mod_0.au3")
	openURI := PathToURI(openPath)

	var wg sync.WaitGroup

	// Background scanner goroutine.
	wg.Go(func() {
		_ = ws.ScanWorkspace(t.Context())
	})

	// Editor mutation goroutine.
	wg.Go(func() {
		for v := 1; v <= 15; v++ {
			ws.OpenDocument(openURI, v, fmt.Sprintf("Func _LiveEdit%d()\nEndFunc\n", v))
			_, _ = ws.ApplyContentChanges(openURI, v+100, []protocol.TextDocumentContentChangeEvent{
				{Text: fmt.Sprintf("Func _LiveEdit%d()\n\tLocal $x = %d\nEndFunc\n", v, v)},
			})
		}
		ws.CloseDocument(openURI)
	})

	// Query goroutines.
	for range 2 {
		wg.Go(func() {
			for range 20 {
				_ = ws.FindFunctions("_modfunc1")
				_ = ws.FindVariables("$gval1")
				_ = ws.FindReferences("$gval1", parser.RefVariable)
				_ = ws.SearchWorkspaceSymbols("mod", 10)
				_, _ = ws.ScopedDocuments(openURI)
				_ = ws.EffectiveIncludeDirs()
			}
		})
	}

	wg.Wait()
}

func stringPinsBuffer(s, buf string) bool {
	if len(s) == 0 || len(buf) == 0 {
		return false
	}
	p := uintptr(unsafe.Pointer(unsafe.StringData(s)))
	start := uintptr(unsafe.Pointer(unsafe.StringData(buf)))
	return p >= start && p < start+uintptr(len(buf))
}

func TestCompactedNonOpenDocsVsFullOpenDocs(t *testing.T) {
	root := t.TempDir()
	diskPath := filepath.Join(root, "bg.au3")
	mustWriteFile(t, diskPath, strings.Join([]string{
		`#include-once`,
		`Global Const $BG_CONST = 1`,
		`Func _BgFunc($x)`,
		`    Local $y = $BG_CONST + $x`,
		`    Return $y`,
		`EndFunc`,
	}, "\n"))

	ws := NewWorkspace(Config{Roots: []string{root}})
	if err := ws.ScanWorkspace(t.Context()); err != nil {
		t.Fatalf("ScanWorkspace: %v", err)
	}

	uri := PathToURI(diskPath)
	bgDoc, ok := ws.GetDocument(uri)
	if !ok || bgDoc == nil {
		t.Fatalf("expected scanned doc to be indexed")
	}
	if bgDoc.Lines != nil || bgDoc.Tokens != nil || bgDoc.Comments != nil || bgDoc.Calls != nil || bgDoc.References != nil {
		t.Fatalf("expected non-open scanned doc to be compacted (Lines=%v Tokens=%d Comments=%d Calls=%d Refs=%d)",
			bgDoc.Lines != nil, len(bgDoc.Tokens), len(bgDoc.Comments), len(bgDoc.Calls), len(bgDoc.References))
	}
	if len(bgDoc.Functions) != 1 || bgDoc.Functions[0].Name != "_BgFunc" {
		t.Fatalf("compacted doc lost Functions: %+v", bgDoc.Functions)
	}
	if len(ws.FindReferences("$bg_const", parser.RefVariable)) != 1 {
		t.Fatalf("expected inverted refIndex to remain populated after compacting non-open doc")
	}

	// Opening the file produces a full uncompacted AST.
	ws.OpenDocument(uri, 1, "Func _OpenEdit()\n\tReturn 1\nEndFunc\n")
	openDoc, ok := ws.GetDocument(uri)
	if !ok || openDoc.Lines == nil || len(openDoc.Tokens) == 0 {
		t.Fatalf("expected open document to keep full Lines and Tokens")
	}

	// Closing reverts to compacted on-disk AST.
	ws.CloseDocument(uri)
	revertedDoc, ok := ws.GetDocument(uri)
	if !ok || revertedDoc == nil {
		t.Fatalf("expected reverted workspace doc after CloseDocument")
	}
	if revertedDoc.Lines != nil || revertedDoc.Tokens != nil {
		t.Fatalf("expected CloseDocument on-disk restore to store compacted doc")
	}
	if len(ws.FindFunctions("_bgfunc")) != 1 || len(ws.FindFunctions("_openedit")) != 0 {
		t.Fatalf("expected inverted index to revert cleanly on CloseDocument")
	}
}

func TestIndexWatchedFileExclusionsAndMaxFiles(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()

	mustWriteFile(t, filepath.Join(root, ".gitignore"), "ignored_sub/\n*.gen.au3\n")

	good1 := filepath.Join(root, "a.au3")
	good2 := filepath.Join(root, "b.au3")
	good3 := filepath.Join(root, "c.au3")
	backup := filepath.Join(root, "BackUp", "a_old1.au3")
	oldFile := filepath.Join(root, "_old2.au3")
	vendorFile := filepath.Join(root, "vendor", "lib.au3")
	gitIgnored := filepath.Join(root, "ignored_sub", "x.au3")
	genIgnored := filepath.Join(root, "auto.gen.au3")
	txtFile := filepath.Join(root, "notes.txt")
	outsideFile := filepath.Join(outside, "ext.au3")

	mustWriteFile(t, good1, "Func _Good1()\nEndFunc\n")
	mustWriteFile(t, good2, "Func _Good2()\nEndFunc\n")
	mustWriteFile(t, good3, "Func _Good3()\nEndFunc\n")
	mustWriteFile(t, backup, "Func _SkipBackup()\nEndFunc\n")
	mustWriteFile(t, oldFile, "Func _SkipOld()\nEndFunc\n")
	mustWriteFile(t, vendorFile, "Func _SkipVendor()\nEndFunc\n")
	mustWriteFile(t, gitIgnored, "Func _SkipGitIgnore()\nEndFunc\n")
	mustWriteFile(t, genIgnored, "Func _SkipGen()\nEndFunc\n")
	mustWriteFile(t, txtFile, "Func _SkipTxt()\nEndFunc\n")
	mustWriteFile(t, outsideFile, "Func _SkipOutside()\nEndFunc\n")

	ws := NewWorkspace(Config{
		Roots:        []string{root},
		ExcludeGlobs: []string{"**/vendor/**"},
		MaxFiles:     2,
	})

	// Excluded and outside-root files must be ignored cleanly.
	for _, p := range []string{backup, oldFile, vendorFile, gitIgnored, genIgnored, txtFile, outsideFile} {
		doc, err := ws.IndexWatchedFile(p)
		if err != nil || doc != nil {
			t.Fatalf("IndexWatchedFile(%q) = (%v, %v), want (nil, nil)", p, doc, err)
		}
	}
	if ws.DocumentCount() != 0 {
		t.Fatalf("DocumentCount = %d, want 0 after excluded watched files", ws.DocumentCount())
	}

	// First two allowed files are indexed up to MaxFiles=2.
	if doc, err := ws.IndexWatchedFile(good1); err != nil || doc == nil {
		t.Fatalf("IndexWatchedFile(good1) = (%v, %v)", doc, err)
	}
	if doc, err := ws.IndexWatchedFile(good2); err != nil || doc == nil {
		t.Fatalf("IndexWatchedFile(good2) = (%v, %v)", doc, err)
	}
	if ws.DocumentCount() != 2 {
		t.Fatalf("DocumentCount = %d, want 2", ws.DocumentCount())
	}

	// Third new file must be skipped due to MaxFiles=2.
	if doc, err := ws.IndexWatchedFile(good3); err != nil || doc != nil {
		t.Fatalf("IndexWatchedFile(good3 over MaxFiles) = (%v, %v), want (nil, nil)", doc, err)
	}
	if ws.DocumentCount() != 2 {
		t.Fatalf("DocumentCount = %d, want 2 after MaxFiles cap", ws.DocumentCount())
	}

	// Updating an already-indexed file still succeeds even at MaxFiles cap.
	mustWriteFile(t, good1, "Func _Good1Updated()\nEndFunc\n")
	if doc, err := ws.IndexWatchedFile(good1); err != nil || doc == nil {
		t.Fatalf("IndexWatchedFile(good1 update) = (%v, %v)", doc, err)
	}
	if len(ws.FindFunctions("_good1updated")) != 1 || len(ws.FindFunctions("_good1")) != 0 {
		t.Fatalf("expected watched update of existing file to refresh index")
	}

	// Closing an excluded file opened directly must NOT restore it into the index.
	backupURI := PathToURI(backup)
	ws.OpenDocument(backupURI, 1, "Func _TempBackupOpen()\nEndFunc\n")
	ws.CloseDocument(backupURI)
	if _, found := ws.GetDocument(backupURI); found {
		t.Fatalf("excluded BackUp file should not be re-indexed on CloseDocument")
	}
}

func TestRemoveURIDirectoryPrefixAndUpdateConfigPruning(t *testing.T) {
	rootA := t.TempDir()
	rootB := t.TempDir()

	subA := filepath.Join(rootA, "sub", "a.au3")
	subNested := filepath.Join(rootA, "sub", "deep", "b.au3")
	subOpen := filepath.Join(rootA, "sub", "open.au3")
	sub2File := filepath.Join(rootA, "sub2", "keep.au3")
	vendorFile := filepath.Join(rootA, "vendor", "v.au3")
	rootBFile := filepath.Join(rootB, "other.au3")

	mustWriteFile(t, subA, "#include \"deep/b.au3\"\nFunc _SubA()\nEndFunc\n")
	mustWriteFile(t, subNested, "Func _SubNested()\nEndFunc\n")
	mustWriteFile(t, subOpen, "Func _SubOpenDisk()\nEndFunc\n")
	mustWriteFile(t, sub2File, "Func _Sub2Keep()\nEndFunc\n")
	mustWriteFile(t, vendorFile, "Func _VendorFn()\nEndFunc\n")
	mustWriteFile(t, rootBFile, "Func _RootBFn()\nEndFunc\n")

	ws := NewWorkspace(Config{Roots: []string{rootA, rootB}})
	if err := ws.ScanWorkspace(t.Context()); err != nil {
		t.Fatalf("ScanWorkspace: %v", err)
	}

	// Keep sub/open.au3 open so directory removal preserves open overlays.
	openURI := PathToURI(subOpen)
	ws.OpenDocument(openURI, 1, "Func _SubOpenOverlay()\nEndFunc\n")

	// Delete directory rootA/sub: must remove a.au3 and deep/b.au3, preserve sub/open.au3 and sub2/keep.au3.
	ws.RemoveURI(PathToURI(filepath.Join(rootA, "sub")))

	if _, found := ws.GetDocument(PathToURI(subA)); found {
		t.Errorf("sub/a.au3 should have been removed by directory RemoveURI")
	}
	if _, found := ws.GetDocument(PathToURI(subNested)); found {
		t.Errorf("sub/deep/b.au3 should have been removed by directory RemoveURI")
	}
	if len(ws.FindFunctions("_suba")) != 0 || len(ws.FindFunctions("_subnested")) != 0 {
		t.Errorf("functions from deleted directory remained in funcIndex")
	}
	if len(ws.Graph().Imports(PathToURI(subA))) != 0 || len(ws.Graph().ImportedBy(PathToURI(subNested))) != 0 {
		t.Errorf("graph edges from deleted directory were not cleaned")
	}
	if !ws.IsOpen(openURI) || len(ws.FindFunctions("_subopenoverlay")) != 1 {
		t.Errorf("open document under deleted directory must be preserved until CloseDocument")
	}
	if _, found := ws.GetDocument(PathToURI(sub2File)); !found {
		t.Errorf("sibling directory sub2/keep.au3 must NOT be removed by RemoveURI(sub)")
	}

	// UpdateConfig removing rootB and excluding vendor/** must prune both immediately.
	ws.UpdateConfig(Config{
		Roots:        []string{rootA},
		ExcludeGlobs: []string{"**/vendor/**"},
	})
	if _, found := ws.GetDocument(PathToURI(rootBFile)); found {
		t.Errorf("doc from removed rootB should be pruned by UpdateConfig")
	}
	if _, found := ws.GetDocument(PathToURI(vendorFile)); found {
		t.Errorf("doc matching new ExcludeGlobs should be pruned by UpdateConfig")
	}
	if len(ws.FindFunctions("_rootbfn")) != 0 || len(ws.FindFunctions("_vendorfn")) != 0 {
		t.Errorf("pruned functions remained in funcIndex after UpdateConfig")
	}
	if _, found := ws.GetDocument(PathToURI(sub2File)); !found {
		t.Errorf("remaining allowed workspace doc sub2/keep.au3 should stay indexed")
	}

	// AllFunctions returns only the remaining indexed functions in deterministic order.
	allFns := ws.AllFunctions()
	if len(allFns) != 2 || allFns[0].LowerName != "_sub2keep" || allFns[1].LowerName != "_subopenoverlay" {
		t.Fatalf("AllFunctions() = %+v, want [_sub2keep, _subopenoverlay]", allFns)
	}
}

func TestExternalIncludeLRUEvictionAndLocalRefFiltering(t *testing.T) {
	wsRoot := t.TempDir()
	extDir := t.TempDir()

	// Create 6 external include files; each has a global constant, a function, and local variable refs.
	extPaths := make([]string, 6)
	for i := range 6 {
		p := filepath.Join(extDir, fmt.Sprintf("Ext%d.au3", i))
		extPaths[i] = p
		mustWriteFile(t, p, fmt.Sprintf(strings.Join([]string{
			`Global Const $EXT_G_%d = %d`,
			`Func _ExtFn%d($pLocal)`,
			`    Local $iScratch = $pLocal + $EXT_G_%d`,
			`    Return $iScratch`,
			`EndFunc`,
		}, "\n"), i, i, i, i))
	}

	mainA := filepath.Join(wsRoot, "mainA.au3")
	mainB := filepath.Join(wsRoot, "mainB.au3")
	mustWriteFile(t, mainA, "#include <Ext0.au3>\n#include <Ext1.au3>\n")
	mustWriteFile(t, mainB, "#include <Ext2.au3>\n#include <Ext3.au3>\n#include <Ext4.au3>\n#include <Ext5.au3>\n")

	ws := NewWorkspace(Config{
		Roots:        []string{wsRoot},
		IncludePaths: []string{extDir},
	})
	ws.maxExternalDocs = 3

	if err := ws.ScanWorkspace(t.Context()); err != nil {
		t.Fatalf("ScanWorkspace: %v", err)
	}

	// Open mainA so Ext0 and Ext1 are protected by an active open document's closure.
	mainAURI := PathToURI(mainA)
	ws.OpenDocument(mainAURI, 1, "#include <Ext0.au3>\n#include <Ext1.au3>\n")
	ws.EnsureIncludedIndexed(mainAURI, defaultIncludeDepth)

	// External local vars ($iscratch, $plocal) must not pollute varIndex/refIndex,
	// while global constants ($ext_g_0) and functions (_extfn0) ARE indexed.
	if len(ws.FindVariables("$iscratch")) != 0 || len(ws.FindReferences("$iscratch", parser.RefVariable)) != 0 {
		t.Errorf("external non-open local variable $iScratch should not pollute varIndex/refIndex")
	}
	if len(ws.FindVariables("$ext_g_0")) != 1 || len(ws.FindReferences("$ext_g_0", parser.RefVariable)) != 1 {
		t.Errorf("external global $EXT_G_0 declaration and reference must remain indexed")
	}

	// Now index Ext2..Ext5 via closed mainB. Cap is 3; Ext0 & Ext1 are protected by open mainA,
	// so total non-open external docs must stay bounded at 3 and Ext0 & Ext1 must survive!
	ws.EnsureIncludedIndexed(PathToURI(mainB), defaultIncludeDepth)

	extIndexed := 0
	for _, p := range extPaths {
		if _, ok := ws.GetDocumentByPath(p); ok {
			extIndexed++
		}
	}
	if extIndexed > 3 {
		t.Fatalf("external doc count = %d, want <= 3 (LRU cap)", extIndexed)
	}
	if _, ok := ws.GetDocumentByPath(extPaths[0]); !ok {
		t.Errorf("Ext0.au3 in active open document closure should not be evicted")
	}
	if _, ok := ws.GetDocumentByPath(extPaths[1]); !ok {
		t.Errorf("Ext1.au3 in active open document closure should not be evicted")
	}

	// Closing mainA unprotects Ext0 & Ext1 cleanly.
	ws.CloseDocument(mainAURI)
}

func TestSubstringNonPinningInInvertedIndicesAndApplyContentChanges(t *testing.T) {
	root := t.TempDir()
	fileA := filepath.Join(root, "a.au3")
	fileB := filepath.Join(root, "b.au3")

	mustWriteFile(t, fileB, strings.Join([]string{
		`Global $shared_var = 1`,
		`Func shared_fn()`,
		`    Return $shared_var + shared_ref()`,
		`EndFunc`,
	}, "\n"))

	ws := NewWorkspace(Config{Roots: []string{root}})

	// Open fileA FIRST with a large padded lowercase source so it is the first inserter
	// of "$shared_var", "shared_fn", and "shared_ref" into w.varIndex/w.funcIndex/w.refIndex.
	bigPad := strings.Repeat("; huge padding line for pinning check\n", 4096)
	oldSrc := "Global $shared_var = 2\nFunc shared_fn()\n\tReturn $shared_var + shared_ref()\nEndFunc\n" + bigPad
	uriA := PathToURI(fileA)
	ws.OpenDocument(uriA, 1, oldSrc)

	// Index fileB so all three lowercase symbols are shared across two files.
	if _, err := ws.IndexFile(fileB); err != nil {
		t.Fatalf("IndexFile(fileB): %v", err)
	}

	// Edit fileA to a completely different tiny buffer, then check surviving outer map keys.
	ws.ChangeDocument(uriA, 2, "Func _tiny()\nEndFunc\n")

	ws.mu.RLock()
	for k := range ws.funcIndex {
		if stringPinsBuffer(k, oldSrc) {
			t.Errorf("funcIndex key %q still pins superseded fileA source buffer", k)
		}
	}
	for k := range ws.varIndex {
		if stringPinsBuffer(k, oldSrc) {
			t.Errorf("varIndex key %q still pins superseded fileA source buffer", k)
		}
	}
	for k := range ws.refIndex {
		if stringPinsBuffer(k, oldSrc) {
			t.Errorf("refIndex key %q still pins superseded fileA source buffer", k)
		}
	}
	ws.mu.RUnlock()
	runtime.KeepAlive(oldSrc)

	// Pure suffix deletion via ApplyContentChanges shrinking >50% must release the old backing buffer.
	shrinkURI := "untitled:shrink-test"
	largePrefix := "Local $x = 1\n"
	largeTail := strings.Repeat("; tail\n", 4096)
	largeInitial := largePrefix + largeTail
	ws.OpenDocument(shrinkURI, 1, largeInitial)

	if _, err := ws.ApplyContentChanges(shrinkURI, 2, []protocol.TextDocumentContentChangeEvent{
		{
			Range: &protocol.Range{
				Start: protocol.Position{Line: 1, Character: 0},
				End:   protocol.Position{Line: 4097, Character: 0},
			},
			Text: "",
		},
	}); err != nil {
		t.Fatalf("ApplyContentChanges shrink failed: %v", err)
	}

	gotText, _, ok := ws.GetSource(shrinkURI)
	if !ok || gotText != largePrefix {
		t.Fatalf("got shrunk text %q (ok=%v), want %q", gotText, ok, largePrefix)
	}
	if stringPinsBuffer(gotText, largeInitial) {
		t.Errorf("shrunk open document text still pins large pre-deletion backing array")
	}
	runtime.KeepAlive(largeInitial)
}

func TestWorkspaceConcurrentEnsureIncludeAndMemoryChurn(t *testing.T) {
	wsRoot := t.TempDir()
	extDir := t.TempDir()

	for i := range 20 {
		p := filepath.Join(extDir, fmt.Sprintf("Lib%02d.au3", i))
		body := strings.Repeat(fmt.Sprintf("; comment padding %d\n", i), 200)
		mustWriteFile(t, p, fmt.Sprintf("Global Const $C_%02d = %d\nFunc _LibFn%02d($a)\n\tLocal $tmp = $a + $C_%02d\n\tReturn $tmp\nEndFunc\n%s", i, i, i, i, body))
	}

	mainPath := filepath.Join(wsRoot, "main.au3")
	var incLines strings.Builder
	for i := range 20 {
		fmt.Fprintf(&incLines, "#include <Lib%02d.au3>\n", i)
	}
	incLines.WriteString("#include \"does_not_exist.au3\"\nFunc _Main()\nEndFunc\n")
	mustWriteFile(t, mainPath, incLines.String())

	ws := NewWorkspace(Config{
		Roots:        []string{wsRoot},
		IncludePaths: []string{extDir},
		MaxFiles:     100,
	})
	ws.maxExternalDocs = 8
	if err := ws.ScanWorkspace(t.Context()); err != nil {
		t.Fatalf("ScanWorkspace: %v", err)
	}

	mainURI := PathToURI(mainPath)

	// Concurrent EnsureIncludedIndexed (tests single-flight dedup & unresolved cooldown under -race).
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			ws.EnsureIncludedIndexed(mainURI, defaultIncludeDepth)
		})
	}
	wg.Wait()

	// Concurrent IndexFile vs RemoveURI race stress.
	tempFile := filepath.Join(wsRoot, "churn.au3")
	mustWriteFile(t, tempFile, "Func _Churn()\nEndFunc\n")
	for range 20 {
		var rwg sync.WaitGroup
		rwg.Go(func() { _, _ = ws.IndexFile(tempFile) })
		rwg.Go(func() { ws.RemoveURI(PathToURI(tempFile)) })
		rwg.Wait()
	}
	ws.RemoveURI(PathToURI(tempFile))
	if _, ok := ws.GetDocument(PathToURI(tempFile)); ok {
		t.Fatalf("churn.au3 should be removed after final RemoveURI")
	}

	// Verify external docs remain bounded and heap settles low after GC.
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	if ws.DocumentCount() > 1+ws.maxExternalDocs {
		t.Fatalf("DocumentCount() = %d, expected <= %d (1 workspace + %d external cap)",
			ws.DocumentCount(), 1+ws.maxExternalDocs, ws.maxExternalDocs)
	}
	if ms.HeapAlloc > 64<<20 {
		t.Fatalf("unexpectedly high HeapAlloc after GC: %d bytes", ms.HeapAlloc)
	}
}
