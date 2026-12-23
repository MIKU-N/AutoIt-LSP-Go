package au3check

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/parser"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/protocol"
)

func TestParseOutputLargeLineAndCRLFAndLF(t *testing.T) {
	primary := `C:\Program Files (x86)\My Proj\big.au3`
	incFile := `C:\Program Files (x86)\My Proj\inc\helper.au3`

	// Mix CRLF, LF, banner/summary lines, >10,000-line numbers, >100 columns, and case-insensitive severities.
	output := strings.Join([]string{
		"AutoIt3 Syntax Checker v3.3.16.1  Copyright (c) 2007-2013 Tylo & AutoIt Team",
		"",
		fmt.Sprintf(`"%s"(12345,105) : error: $tooDeep: undeclared global variable.`, primary) + "\r",
		"Local $x = $tooDeep\r",
		"~~~~~~~~~~~^\r",
		fmt.Sprintf(`"%s"(42,7) : Warning: $unused: declared, but not used in func.`, primary),
		fmt.Sprintf(`"%s"(99999,12) : ERROR: syntax error`, incFile) + "\r",
		fmt.Sprintf(`%s - 2 error(s), 1 warning(s)`, primary),
	}, "\n")

	byFile := ParseOutput(output, primary, "", nil)

	primaryDiags, ok := byFile[primary]
	if !ok {
		t.Fatalf("expected entry for primary file %q", primary)
	}
	if len(primaryDiags) != 2 {
		t.Fatalf("expected 2 diagnostics for primary file, got %d: %+v", len(primaryDiags), primaryDiags)
	}

	d0 := primaryDiags[0]
	if d0.Range.Start.Line != 12344 || d0.Range.Start.Character != 104 || d0.Range.End.Character != 105 {
		t.Errorf("unexpected range for line 12345, col 105: %+v", d0.Range)
	}
	if d0.Severity != protocol.SeverityError {
		t.Errorf("expected SeverityError, got %v", d0.Severity)
	}
	if d0.Source != DiagnosticSource {
		t.Errorf("expected source %q, got %q", DiagnosticSource, d0.Source)
	}
	if d0.Message != "$tooDeep: undeclared global variable." {
		t.Errorf("unexpected message: %q", d0.Message)
	}

	d1 := primaryDiags[1]
	if d1.Range.Start.Line != 41 || d1.Range.Start.Character != 6 || d1.Range.End.Character != 7 {
		t.Errorf("unexpected range for warning: %+v", d1.Range)
	}
	if d1.Severity != protocol.SeverityWarning {
		t.Errorf("expected SeverityWarning, got %v", d1.Severity)
	}

	incDiags, ok := byFile[incFile]
	if !ok || len(incDiags) != 1 {
		t.Fatalf("expected 1 diagnostic for included file %q, got %+v", incFile, incDiags)
	}
	if incDiags[0].Range.Start.Line != 99998 || incDiags[0].Range.Start.Character != 11 {
		t.Errorf("unexpected range for included file: %+v", incDiags[0].Range)
	}
	if incDiags[0].Severity != protocol.SeverityError {
		t.Errorf("expected SeverityError for uppercase ERROR, got %v", incDiags[0].Severity)
	}

	// Clean run still includes an empty non-nil entry for primaryPath so old diagnostics are cleared.
	clean := ParseOutput("big.au3 - 0 error(s), 0 warning(s)\r\n", primary, "", nil)
	cleanDiags, exists := clean[primary]
	if !exists {
		t.Fatalf("expected primary file entry on clean output")
	}
	if cleanDiags == nil || len(cleanDiags) != 0 {
		t.Errorf("expected empty non-nil slice on clean output, got %#v", cleanDiags)
	}
}

func TestParseOutputTokenRangeExpansion(t *testing.T) {
	mainPath := "/workspace/main.au3"
	incPath := "/workspace/inc.au3"

	mainSrc := strings.Join([]string{
		"Local $x = $undeclaredVar + 1",
		"Local $y = MissingFunc(1, 2)",
		"    ",
		"Local $z = 42",
	}, "\n")
	incSrc := "Global $sharedBad = $otherMissing\n"

	mainDoc := parser.Parse("file:///workspace/main.au3", mainSrc)
	incDoc := parser.Parse("file:///workspace/inc.au3", incSrc)

	lookup := func(p string) *parser.Document {
		if pathsEqual(p, mainPath) {
			return mainDoc
		}
		if pathsEqual(p, incPath) {
			return incDoc
		}
		return nil
	}

	// Line 1: `$undeclaredVar` starts at 0-based col 11 (1-based 12), ends at 0-based col 25 (1-based 26).
	// Line 2: `MissingFunc` starts at 0-based col 11 (1-based 12), `(` is at 0-based col 22 (1-based 23).
	// Line 3: whitespace only (`    `, len 4), col 1 -> fallback [0, 4].
	// Line 4: `Local $z = 42` (len 13), col 50 (past EOL) -> fallback [12, 13].
	// Included file line 1: `$otherMissing` starts at 0-based col 20 (1-based 21), ends at 33 (1-based 34).
	output := strings.Join([]string{
		fmt.Sprintf(`"%s"(1,12) : error: $undeclaredVar: undeclared global variable.`, mainPath),
		fmt.Sprintf(`"%s"(1,26) : warning: $undeclaredVar: possibly used before declaration.`, mainPath),
		fmt.Sprintf(`"%s"(2,23) : error: MissingFunc(): undefined function.`, mainPath),
		fmt.Sprintf(`"%s"(3,1) : error: unexpected blank token`, mainPath),
		fmt.Sprintf(`"%s"(4,50) : error: missing closing token`, mainPath),
		fmt.Sprintf(`"%s"(1,21) : error: $otherMissing: undeclared global variable.`, incPath),
	}, "\n")

	byFile := ParseOutput(output, mainPath, "", lookup)

	mainDiags := byFile[mainPath]
	if len(mainDiags) != 5 {
		t.Fatalf("expected 5 main diagnostics, got %d", len(mainDiags))
	}

	// 1. Start of `$undeclaredVar` expands to [11, 25).
	wantVarRange := protocol.Range{
		Start: protocol.Position{Line: 0, Character: 11},
		End:   protocol.Position{Line: 0, Character: 25},
	}
	if mainDiags[0].Range != wantVarRange {
		t.Errorf("diag[0] range = %+v, want %+v", mainDiags[0].Range, wantVarRange)
	}

	// 2. End of `$undeclaredVar` (col 26 -> 0-based 25) sticks to `$undeclaredVar` [11, 25).
	if mainDiags[1].Range != wantVarRange {
		t.Errorf("diag[1] sticky-end range = %+v, want %+v", mainDiags[1].Range, wantVarRange)
	}

	// 3. `(` in `MissingFunc(): undefined function.` expands to `MissingFunc` [11, 22).
	wantFuncRange := protocol.Range{
		Start: protocol.Position{Line: 1, Character: 11},
		End:   protocol.Position{Line: 1, Character: 22},
	}
	if mainDiags[2].Range != wantFuncRange {
		t.Errorf("diag[2] func call range = %+v, want %+v", mainDiags[2].Range, wantFuncRange)
	}

	// 4. Whitespace line fallback: [0, 4).
	wantWSRange := protocol.Range{
		Start: protocol.Position{Line: 2, Character: 0},
		End:   protocol.Position{Line: 2, Character: 4},
	}
	if mainDiags[3].Range != wantWSRange {
		t.Errorf("diag[3] whitespace fallback range = %+v, want %+v", mainDiags[3].Range, wantWSRange)
	}

	// 5. Past-EOL fallback clamped to [12, 13).
	wantEOLRange := protocol.Range{
		Start: protocol.Position{Line: 3, Character: 12},
		End:   protocol.Position{Line: 3, Character: 13},
	}
	if mainDiags[4].Range != wantEOLRange {
		t.Errorf("diag[4] past-EOL fallback range = %+v, want %+v", mainDiags[4].Range, wantEOLRange)
	}

	// 6. Included file AST lookup expands `$otherMissing` to [20, 33).
	incDiags := byFile[incPath]
	if len(incDiags) != 1 {
		t.Fatalf("expected 1 inc diagnostic, got %d", len(incDiags))
	}
	wantIncRange := protocol.Range{
		Start: protocol.Position{Line: 0, Character: 20},
		End:   protocol.Position{Line: 0, Character: 33},
	}
	if incDiags[0].Range != wantIncRange {
		t.Errorf("inc diag range = %+v, want %+v", incDiags[0].Range, wantIncRange)
	}
}

func TestRunnerTempFileRemapAndCleanup(t *testing.T) {
	origDir := t.TempDir()
	origFile := filepath.Join(origDir, "dirty_script.au3")
	incFile := filepath.Join(origDir, "helper.au3")

	dirtySource := "#include \"helper.au3\"\nLocal $a = $dirtyMissing\n"
	incSource := "Global $b = $incMissing\n"
	mainDoc := parser.Parse("file://"+filepath.ToSlash(origFile), dirtySource)
	incDoc := parser.Parse("file://"+filepath.ToSlash(incFile), incSource)

	var capturedArgs []string
	var capturedDir string
	var capturedTempFile string
	var capturedTempContent string

	runner := NewRunner(Config{
		CheckPath:    "/fake/AU3Check.exe",
		IncludePaths: []string{"/std/Include"},
		ExecFunc: func(ctx context.Context, exe string, args []string, dir string) ([]byte, error) {
			capturedArgs = append([]string(nil), args...)
			capturedDir = dir
			capturedTempFile = args[len(args)-1]

			data, err := os.ReadFile(capturedTempFile)
			if err != nil {
				return nil, fmt.Errorf("temp file missing during exec: %w", err)
			}
			capturedTempContent = string(data)

			out := fmt.Sprintf(
				"\"%s\"(2,12) : error: $dirtyMissing: undeclared global variable.\r\n\"%s\"(1,13) : warning: $incMissing: possibly used before declaration.\r\n",
				capturedTempFile,
				incFile,
			)
			return []byte(out), &ExitCodeError{Code: 2}
		},
	})

	res, err := runner.Check(t.Context(), CheckRequest{
		FilePath:    origFile,
		Source:      dirtySource,
		UseTempFile: true,
		Doc:         mainDoc,
		LookupDoc: func(p string) *parser.Document {
			if pathsEqual(p, incFile) {
				return incDoc
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Check returned unexpected error: %v", err)
	}
	if res.Skipped {
		t.Fatalf("expected Skipped=false")
	}
	if capturedTempContent != dirtySource {
		t.Errorf("temp file content mismatch: got %q, want %q", capturedTempContent, dirtySource)
	}
	if capturedDir != origDir {
		t.Errorf("exec dir = %q, want %q", capturedDir, origDir)
	}

	// Verify -q and -I <origDir> and -I /std/Include were passed.
	if len(capturedArgs) < 6 || capturedArgs[0] != "-q" {
		t.Fatalf("unexpected args: %v", capturedArgs)
	}
	if !hasFlagPair(capturedArgs, "-I", origDir) {
		t.Errorf("expected -I %q in args %v", origDir, capturedArgs)
	}
	if !hasFlagPair(capturedArgs, "-I", "/std/Include") {
		t.Errorf("expected -I /std/Include in args %v", capturedArgs)
	}

	// Verify temp file and its temp directory were cleaned up after Check returned.
	if _, statErr := os.Stat(capturedTempFile); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("expected temp file %q to be deleted, stat err = %v", capturedTempFile, statErr)
	}
	if _, statErr := os.Stat(filepath.Dir(capturedTempFile)); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("expected temp dir %q to be deleted, stat err = %v", filepath.Dir(capturedTempFile), statErr)
	}

	// Verify temp file diagnostics were remapped to origFile (and NOT left under capturedTempFile).
	if _, exists := res.ByFile[capturedTempFile]; exists {
		t.Errorf("temp path %q leaked into Result.ByFile", capturedTempFile)
	}
	origDiags := res.ByFile[origFile]
	if len(origDiags) != 1 {
		t.Fatalf("expected 1 remapped diagnostic for %q, got %+v", origFile, origDiags)
	}
	wantRange := protocol.Range{
		Start: protocol.Position{Line: 1, Character: 11},
		End:   protocol.Position{Line: 1, Character: 24},
	}
	if origDiags[0].Range != wantRange {
		t.Errorf("remapped diagnostic range = %+v, want %+v", origDiags[0].Range, wantRange)
	}

	incDiags := res.ByFile[incFile]
	if len(incDiags) != 1 {
		t.Fatalf("expected 1 diagnostic for included file %q, got %+v", incFile, incDiags)
	}
	wantIncRange := protocol.Range{
		Start: protocol.Position{Line: 0, Character: 12},
		End:   protocol.Position{Line: 0, Character: 23},
	}
	if incDiags[0].Range != wantIncRange {
		t.Errorf("included file diagnostic range = %+v, want %+v", incDiags[0].Range, wantIncRange)
	}
}

func TestRunnerSingleFlightCancellation(t *testing.T) {
	started1 := make(chan struct{})
	var callNum atomic.Int32

	runner := NewRunner(Config{
		CheckPath:     "/fake/AU3Check.exe",
		MaxConcurrent: 2,
		ExecFunc: func(ctx context.Context, exe string, args []string, dir string) ([]byte, error) {
			n := callNum.Add(1)
			if n == 1 {
				close(started1)
				<-ctx.Done()
				return nil, ctx.Err()
			}
			out := fmt.Sprintf(`"%s"(1,1) : warning: fresh result`, args[len(args)-1])
			return []byte(out), &ExitCodeError{Code: 1}
		},
	})

	docPath := "/workspace/main.au3"
	var err1 error
	var res1 *Result
	done1 := make(chan struct{})

	go func() {
		defer close(done1)
		res1, err1 = runner.Check(t.Context(), CheckRequest{FilePath: docPath})
	}()

	// Wait until check #1 is actively running inside ExecFunc.
	<-started1

	// Launch check #2 for the same document; this must immediately cancel check #1.
	res2, err2 := runner.Check(t.Context(), CheckRequest{FilePath: docPath})
	if err2 != nil {
		t.Fatalf("check #2 failed: %v", err2)
	}
	if res2 == nil || len(res2.ByFile[docPath]) != 1 || res2.ByFile[docPath][0].Message != "fresh result" {
		t.Fatalf("unexpected check #2 result: %+v", res2)
	}

	<-done1
	if !errors.Is(err1, context.Canceled) {
		t.Errorf("expected check #1 to be canceled, got res=%+v err=%v", res1, err1)
	}
	if res1 != nil {
		t.Errorf("expected nil result for canceled check #1, got %+v", res1)
	}
}

func TestRunnerConcurrencySemaphore(t *testing.T) {
	var inFlight atomic.Int32
	var maxObserved atomic.Int32

	runner := NewRunner(Config{
		CheckPath:     "/fake/AU3Check.exe",
		MaxConcurrent: 2,
		ExecFunc: func(ctx context.Context, exe string, args []string, dir string) ([]byte, error) {
			cur := inFlight.Add(1)
			for {
				prev := maxObserved.Load()
				if cur <= prev || maxObserved.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer inFlight.Add(-1)

			select {
			case <-time.After(20 * time.Millisecond):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return []byte("0 error(s), 0 warning(s)"), nil
		},
	})

	const totalJobs = 6
	var wg sync.WaitGroup
	errs := make(chan error, totalJobs)

	for i := range totalJobs {
		wg.Go(func() {
			res, err := runner.Check(t.Context(), CheckRequest{
				FilePath: fmt.Sprintf("/workspace/file_%d.au3", i),
			})
			if err != nil {
				errs <- err
				return
			}
			if res.Skipped {
				errs <- fmt.Errorf("file_%d unexpectedly skipped", i)
			}
		})
	}

	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent Check failed: %v", err)
	}

	if got := maxObserved.Load(); got > 2 {
		t.Errorf("concurrency semaphore exceeded: maxObserved = %d, want <= 2", got)
	}
	if got := maxObserved.Load(); got < 1 {
		t.Errorf("expected at least 1 execution, got %d", got)
	}
}

func TestRunnerExitCodesAndSkipConditions(t *testing.T) {
	t.Run("exit codes 0, 1, 2, 3, and launch error", func(t *testing.T) {
		docPath := "/workspace/test.au3"

		cases := []struct {
			name        string
			output      string
			execErr     error
			wantErr     bool
			wantDiagLen int
		}{
			{
				name:        "exit 0 clean",
				output:      "test.au3 - 0 error(s), 0 warning(s)\n",
				execErr:     nil,
				wantErr:     false,
				wantDiagLen: 0,
			},
			{
				name:        "exit 1 warning",
				output:      fmt.Sprintf(`"%s"(1,1) : warning: $a: declared, but not used.`, docPath),
				execErr:     &ExitCodeError{Code: 1},
				wantErr:     false,
				wantDiagLen: 1,
			},
			{
				name:        "exit 2 syntax error",
				output:      fmt.Sprintf(`"%s"(2,5) : error: syntax error`, docPath),
				execErr:     &ExitCodeError{Code: 2},
				wantErr:     false,
				wantDiagLen: 1,
			},
			{
				name:        "exit 3 fatal include error with diagnostic",
				output:      fmt.Sprintf(`"%s"(1,10) : error: can't open include file <missing.au3>`, docPath),
				execErr:     &ExitCodeError{Code: 3},
				wantErr:     false,
				wantDiagLen: 1,
			},
			{
				name:    "exit 3 usage error without diagnostics",
				output:  "Usage: Au3Check [-q] [-d] file.au3\n",
				execErr: &ExitCodeError{Code: 3, Message: "usage error"},
				wantErr: true,
			},
			{
				name:    "launch failure ErrNotFound",
				output:  "",
				execErr: exec.ErrNotFound,
				wantErr: true,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				r := NewRunner(Config{
					CheckPath: "/fake/AU3Check.exe",
					ExecFunc: func(ctx context.Context, exe string, args []string, dir string) ([]byte, error) {
						return []byte(tc.output), tc.execErr
					},
				})
				res, err := r.Check(t.Context(), CheckRequest{FilePath: docPath})
				if tc.wantErr {
					if err == nil {
						t.Fatalf("expected error, got nil (res=%+v)", res)
					}
					return
				}
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if len(res.ByFile[docPath]) != tc.wantDiagLen {
					t.Errorf("got %d diagnostics, want %d: %+v", len(res.ByFile[docPath]), tc.wantDiagLen, res.ByFile[docPath])
				}
			})
		}
	})

	t.Run("timeout returns DeadlineExceeded", func(t *testing.T) {
		r := NewRunner(Config{
			CheckPath: "/fake/AU3Check.exe",
			Timeout:   25 * time.Millisecond,
			ExecFunc: func(ctx context.Context, exe string, args []string, dir string) ([]byte, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			},
		})
		_, err := r.Check(t.Context(), CheckRequest{FilePath: "/workspace/slow.au3"})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("expected context.DeadlineExceeded, got %v", err)
		}
	})

	t.Run("skip directive and backup files", func(t *testing.T) {
		var execCalls atomic.Int32
		r := NewRunner(Config{
			CheckPath: "/fake/AU3Check.exe",
			ExecFunc: func(ctx context.Context, exe string, args []string, dir string) ([]byte, error) {
				execCalls.Add(1)
				return nil, nil
			},
		})

		// 1. #AutoIt3Wrapper_Run_AU3Check=n via parsed Doc.
		disabledSrc := "#AutoIt3Wrapper_Run_AU3Check=n ; skip in this file\nLocal $x = 1\n"
		res, err := r.Check(t.Context(), CheckRequest{
			FilePath: "/workspace/disabled.au3",
			Source:   disabledSrc,
			Doc:      parser.Parse("file:///workspace/disabled.au3", disabledSrc),
		})
		if err != nil || !res.Skipped {
			t.Errorf("expected Skipped=true for Run_AU3Check=n (doc), got res=%+v err=%v", res, err)
		}

		// 2. #AutoIt3Wrapper_Run_AU3Check=N via Source without Doc.
		res, err = r.Check(t.Context(), CheckRequest{
			FilePath: "/workspace/disabled2.au3",
			Source:   "  #AutoIt3Wrapper_Run_AU3Check = N\nLocal $x = 1\n",
		})
		if err != nil || !res.Skipped {
			t.Errorf("expected Skipped=true for Run_AU3Check=N (source), got res=%+v err=%v", res, err)
		}

		// 3. BackUp/ directory and _old1.au3 skipped.
		for _, ignored := range []string{
			`/workspace/BackUp/main.au3`,
			`C:\proj\BackUp\sub\script.au3`,
			`/workspace/script_old1.au3`,
			`C:\proj\_old1.au3`,
			`C:\proj\test_old.au3`,
		} {
			res, err = r.Check(t.Context(), CheckRequest{FilePath: ignored})
			if err != nil || !res.Skipped {
				t.Errorf("expected Skipped=true for %q, got res=%+v err=%v", ignored, res, err)
			}
		}

		if execCalls.Load() != 0 {
			t.Errorf("expected 0 ExecFunc calls for skipped files, got %d", execCalls.Load())
		}

		// 4. Commented-out directive (#cs..#ce or ;) must NOT skip.
		commentedSrc := "; #AutoIt3Wrapper_Run_AU3Check=n\n#cs\n#AutoIt3Wrapper_Run_AU3Check=n\n#ce\nLocal $ok = 1\n"
		res, err = r.Check(t.Context(), CheckRequest{
			FilePath: "/workspace/active.au3",
			Source:   commentedSrc,
			Doc:      parser.Parse("file:///workspace/active.au3", commentedSrc),
		})
		if err != nil || res.Skipped {
			t.Errorf("commented Run_AU3Check=n should not skip: res=%+v err=%v", res, err)
		}

		// 5. Override `=n` followed by `=y` must NOT skip.
		overrideSrc := "#AutoIt3Wrapper_Run_AU3Check=n\n#AutoIt3Wrapper_Run_AU3Check=y\nLocal $ok = 1\n"
		res, err = r.Check(t.Context(), CheckRequest{
			FilePath: "/workspace/override.au3",
			Source:   overrideSrc,
		})
		if err != nil || res.Skipped {
			t.Errorf("Run_AU3Check=y after =n should not skip: res=%+v err=%v", res, err)
		}

		if execCalls.Load() != 2 {
			t.Errorf("expected 2 ExecFunc calls for non-skipped files, got %d", execCalls.Load())
		}

		// 6. Empty CheckPath skips cleanly.
		r.UpdateConfig(Config{CheckPath: ""})
		res, err = r.Check(t.Context(), CheckRequest{FilePath: "/workspace/main.au3"})
		if err != nil || !res.Skipped {
			t.Errorf("empty CheckPath should skip: res=%+v err=%v", res, err)
		}
	})
}

func TestShouldIgnoreFile(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{`C:\proj\BackUp\main.au3`, true},
		{`C:\proj\backup\sub\main.au3`, true},
		{`/home/dev/BackUp/test.au3`, true},
		{`BackUp/test.au3`, true},
		{`C:\proj\script_old1.au3`, true},
		{`C:\proj\script_old.au3`, true},
		{`/proj/_old1.au3`, true},
		{`/proj/test_old23.au3`, true},
		{`/proj/test_old_bak.au3`, true},
		{`C:\proj\MyBackUp\main.au3`, false},
		{`C:\proj\BackUp.au3`, false},
		{`/proj/my_older.au3`, false},
		{`/proj/main.au3`, false},
		{``, false},
	}

	for _, tc := range cases {
		if got := ShouldIgnoreFile(tc.path); got != tc.want {
			t.Errorf("ShouldIgnoreFile(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

func TestRunnerSafeAU3CheckParams(t *testing.T) {
	src := "#AutoIt3Wrapper_AU3Check_Parameters=-d -w 1 -w- 3 -v 1 -U -I \"C:\\My Libs\" && calc.exe ; inline comment\nLocal $x = 1\n"
	doc := parser.Parse("file:///workspace/params.au3", src)

	var gotArgs []string
	r := NewRunner(Config{
		CheckPath: "/fake/AU3Check.exe",
		ExecFunc: func(ctx context.Context, exe string, args []string, dir string) ([]byte, error) {
			gotArgs = append([]string(nil), args...)
			return nil, nil
		},
	})

	_, err := r.Check(t.Context(), CheckRequest{
		FilePath: "/workspace/params.au3",
		Source:   src,
		Doc:      doc,
	})
	if err != nil {
		t.Fatalf("Check failed: %v", err)
	}

	wantArgs := []string{
		"-q",
		"-d",
		"-w", "1",
		"-w-", "3",
		"-v", "1",
		"-U",
		"-I", `C:\My Libs`,
		"/workspace/params.au3",
	}
	if !reflect.DeepEqual(gotArgs, wantArgs) {
		t.Errorf("args = %#v, want %#v", gotArgs, wantArgs)
	}

	// Verify ParseAU3CheckFlags directly with synthetic params & unsafe tokens.
	sanitized := ParseAU3CheckFlags([]string{"-q", "-d", "-w1", "-w-2", "-v2", "-U", "-I", "/extra libs", "--evil", "; rm -rf /", "-w", "notnum"})
	wantSanitized := []string{"-q", "-d", "-w", "1", "-w-", "2", "-v", "2", "-U", "-I", "/extra libs"}
	if !reflect.DeepEqual(sanitized, wantSanitized) {
		t.Errorf("ParseAU3CheckFlags = %#v, want %#v", sanitized, wantSanitized)
	}
}

func TestOwnerTrackerStaleAndSharedIncludes(t *testing.T) {
	tracker := NewOwnerTracker()

	diagMainA := protocol.Diagnostic{
		Range:    protocol.Range{Start: protocol.Position{Line: 1, Character: 0}, End: protocol.Position{Line: 1, Character: 5}},
		Severity: protocol.SeverityError,
		Source:   DiagnosticSource,
		Message:  "error in mainA",
	}
	diagSharedA := protocol.Diagnostic{
		Range:    protocol.Range{Start: protocol.Position{Line: 10, Character: 2}, End: protocol.Position{Line: 10, Character: 8}},
		Severity: protocol.SeverityError,
		Source:   DiagnosticSource,
		Message:  "shared error from A",
	}
	diagMainB := protocol.Diagnostic{
		Range:    protocol.Range{Start: protocol.Position{Line: 3, Character: 0}, End: protocol.Position{Line: 3, Character: 4}},
		Severity: protocol.SeverityWarning,
		Source:   DiagnosticSource,
		Message:  "warning in mainB",
	}
	diagSharedB := protocol.Diagnostic{
		Range:    protocol.Range{Start: protocol.Position{Line: 20, Character: 1}, End: protocol.Position{Line: 20, Character: 9}},
		Severity: protocol.SeverityError,
		Source:   DiagnosticSource,
		Message:  "shared error from B",
	}

	mainA := `C:\proj\mainA.au3`
	mainB := `C:\proj\mainB.au3`
	onlyAInc := `C:\proj\onlyA.au3`
	sharedInc := `C:\proj\shared.au3`

	// 1. mainA produces errors in mainA, onlyA.au3, and shared.au3.
	pub := tracker.Update(mainA, map[string][]protocol.Diagnostic{
		mainA:     {diagMainA},
		onlyAInc:  {diagSharedA},
		sharedInc: {diagSharedA},
	})
	if len(pub) != 3 || len(pub[mainA]) != 1 || len(pub[onlyAInc]) != 1 || len(pub[sharedInc]) != 1 {
		t.Fatalf("step 1 unexpected publish map: %+v", pub)
	}

	// 2. mainB produces errors in mainB and shared.au3 (including a duplicate of diagSharedA + diagSharedB).
	pub = tracker.Update(mainB, map[string][]protocol.Diagnostic{
		mainB:     {diagMainB},
		sharedInc: {diagSharedA, diagSharedB},
	})
	if len(pub[mainB]) != 1 {
		t.Fatalf("step 2 expected 1 diag on mainB, got %+v", pub[mainB])
	}
	// Duplicate diagSharedA from both owners should be deduplicated -> 2 unique diagnostics on shared.au3.
	if len(pub[sharedInc]) != 2 {
		t.Fatalf("step 2 expected 2 deduplicated diags on shared.au3, got %+v", pub[sharedInc])
	}

	// 3. mainA re-checks cleanly (0 errors in mainA, onlyA.au3, shared.au3).
	pub = tracker.Update(mainA, map[string][]protocol.Diagnostic{
		mainA: {},
	})
	if d, ok := pub[mainA]; !ok || len(d) != 0 {
		t.Errorf("step 3 expected empty publish for mainA, got ok=%v d=%+v", ok, d)
	}
	if d, ok := pub[onlyAInc]; !ok || len(d) != 0 {
		t.Errorf("step 3 expected stale include onlyA.au3 cleared with [], got ok=%v d=%+v", ok, d)
	}
	// shared.au3 MUST keep mainB's diagnostics!
	if d, ok := pub[sharedInc]; !ok || len(d) != 2 {
		t.Errorf("step 3 expected shared.au3 to preserve mainB's 2 diagnostics, got ok=%v d=%+v", ok, d)
	}

	// 4. Re-add mainA error on shared.au3 (only diagSharedA) and onlyAInc, then close mainA via ClearOwner.
	tracker.Update(mainA, map[string][]protocol.Diagnostic{
		mainA:     {diagMainA},
		onlyAInc:  {diagSharedA},
		sharedInc: {diagSharedA},
	})
	toClear := tracker.ClearOwner(mainA)
	wantClear := []string{mainA, onlyAInc}
	if !reflect.DeepEqual(toClear, wantClear) {
		t.Errorf("step 4 ClearOwner(mainA) = %v, want %v (shared.au3 must remain owned by mainB)", toClear, wantClear)
	}
	if rem := tracker.DiagnosticsFor(sharedInc); len(rem) != 2 {
		t.Errorf("step 4 shared.au3 remaining diags = %+v, want 2", rem)
	}

	// 5. Close mainB -> now mainB AND shared.au3 are both cleared!
	toClear = tracker.ClearOwner(mainB)
	wantClearB := []string{mainB, sharedInc}
	if !reflect.DeepEqual(toClear, wantClearB) {
		t.Errorf("step 5 ClearOwner(mainB) = %v, want %v", toClear, wantClearB)
	}
	if rem := tracker.DiagnosticsFor(sharedInc); len(rem) != 0 {
		t.Errorf("step 5 expected 0 remaining diags on shared.au3, got %+v", rem)
	}

	// 6. Verify RemoveOwner returns shrunk diagnostics for shared include when one owner closes.
	tracker.Update(mainA, map[string][]protocol.Diagnostic{
		mainA:     {diagMainA},
		sharedInc: {diagSharedA},
	})
	tracker.Update(mainB, map[string][]protocol.Diagnostic{
		mainB:     {diagMainB},
		sharedInc: {diagSharedB},
	})
	remPub := tracker.RemoveOwner(mainA)
	if len(remPub[mainA]) != 0 {
		t.Errorf("step 6 expected mainA cleared, got %+v", remPub[mainA])
	}
	if len(remPub[sharedInc]) != 1 || remPub[sharedInc][0].Message != diagSharedB.Message {
		t.Errorf("step 6 expected shared.au3 shrunk to mainB's diag, got %+v", remPub[sharedInc])
	}

	// 7. ClearAll clears all remaining files.
	clearedAll := tracker.ClearAll()
	if !reflect.DeepEqual(clearedAll, []string{mainB, sharedInc}) {
		t.Errorf("step 7 ClearAll = %v, want [%s %s]", clearedAll, mainB, sharedInc)
	}

	// 8. Concurrent updates and clears must be race-free under `go test -race`.
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			owner := fmt.Sprintf(`/workspace/main_%d.au3`, i)
			for j := range 20 {
				tracker.Update(owner, map[string][]protocol.Diagnostic{
					owner:     {diagMainA},
					sharedInc: {diagSharedA},
				})
				_ = tracker.DiagnosticsFor(sharedInc)
				if j%3 == 0 {
					_ = tracker.ClearOwner(owner)
				}
			}
			_ = tracker.RemoveOwner(owner)
		})
	}
	wg.Wait()
	if rem := tracker.DiagnosticsFor(sharedInc); len(rem) != 0 {
		t.Errorf("step 8 expected 0 remaining diagnostics after all owners removed, got %+v", rem)
	}
}

func TestDecodeOutputAndParseCodePage(t *testing.T) {
	// UTF-8 BOM stripping and plain UTF-8 decoding (works identically on Linux & Windows).
	bomInput := append([]byte{0xEF, 0xBB, 0xBF}, []byte("\"测试.au3\"(1,1) : error: 语法错误\r\n")...)
	got := DecodeOutput(bomInput, "auto")
	want := "\"测试.au3\"(1,1) : error: 语法错误\r\n"
	if got != want {
		t.Errorf("DecodeOutput(BOM UTF-8) = %q, want %q", got, want)
	}
	if DecodeOutput(nil, "auto") != "" {
		t.Errorf("DecodeOutput(nil) should return empty string")
	}

	// On Windows, verify CP936 (GBK) bytes decode accurately into UTF-8 via MultiByteToWideChar.
	if runtime.GOOS == "windows" {
		// "中文" in GBK / CP936: 0xD6 0xD0 0xCE 0xC4
		gbkBytes := []byte{0xD6, 0xD0, 0xCE, 0xC4}
		for _, cp := range []string{"936", "cp936", "gbk"} {
			if decoded := DecodeOutput(gbkBytes, cp); decoded != "中文" {
				t.Errorf("DecodeOutput(GBK, %q) = %q, want %q", cp, decoded, "中文")
			}
		}
	}

	cpCases := []struct {
		input  string
		wantCP uint32
		auto   bool
		ok     bool
	}{
		{"", 0, true, true},
		{"auto", 0, true, true},
		{"AUTO", 0, true, true},
		{"utf8", 65001, false, true},
		{"UTF-8", 65001, false, true},
		{"65001", 65001, false, true},
		{"cp65001", 65001, false, true},
		{"936", 936, false, true},
		{"cp936", 936, false, true},
		{"gbk", 936, false, true},
		{"gb18030", 54936, false, true},
		{"big5", 950, false, true},
		{"cp950", 950, false, true},
		{"shift_jis", 932, false, true},
		{"cp932", 932, false, true},
		{"windows-1252", 1252, false, true},
		{"cp1252", 1252, false, true},
		{"0", 0, false, false},
		{"999999", 0, false, false},
		{"bogus-encoding", 0, false, false},
	}

	for _, tc := range cpCases {
		cp, isAuto, ok := parseCodePage(tc.input)
		if cp != tc.wantCP || isAuto != tc.auto || ok != tc.ok {
			t.Errorf("parseCodePage(%q) = (%d, %v, %v), want (%d, %v, %v)",
				tc.input, cp, isAuto, ok, tc.wantCP, tc.auto, tc.ok)
		}
	}
}

func hasFlagPair(args []string, flag, value string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag && args[i+1] == value {
			return true
		}
	}
	return false
}

func stringAliases(sub, parent string) bool {
	if len(sub) == 0 || len(parent) == 0 {
		return false
	}
	subPtr := uintptr(unsafe.Pointer(unsafe.StringData(sub)))
	parentStart := uintptr(unsafe.Pointer(unsafe.StringData(parent)))
	parentEnd := parentStart + uintptr(len(parent))
	return subPtr >= parentStart && subPtr < parentEnd
}

func TestParseOutputClonesStrings(t *testing.T) {
	primary := `C:\proj\main.au3`
	incPath := `C:\proj\inc\helper.au3`

	// Embed diagnostic lines inside a large output string so any uncloned substring
	// would pin the entire backing array in OwnerTracker.
	var sb strings.Builder
	sb.WriteString(strings.Repeat("padding-line-without-diagnostics\n", 8192))
	fmt.Fprintf(&sb, "\"%s\"(10,5) : error: $missingMain: undeclared global variable.\r\n", primary)
	fmt.Fprintf(&sb, "\"%s\"(3,12) : warning: $unusedInc: declared, but not used.\r\n", incPath)
	sb.WriteString(strings.Repeat("trailing-padding-line\n", 4096))
	output := sb.String()

	byFile := ParseOutput(output, primary, "", nil)
	tracker := NewOwnerTracker()
	pub := tracker.Update(primary, byFile)

	// Keep output live across pointer comparisons so newly allocated strings cannot
	// legitimately reuse output's address range.
	defer runtime.KeepAlive(output)

	for fileKey, diags := range byFile {
		if stringAliases(fileKey, output) {
			t.Errorf("ParseOutput map key %q aliases full AU3Check output buffer", fileKey)
		}
		for _, d := range diags {
			if stringAliases(d.Message, output) {
				t.Errorf("ParseOutput diagnostic message %q aliases full AU3Check output buffer", d.Message)
			}
		}
	}

	if len(pub[incPath]) != 1 {
		t.Fatalf("expected 1 tracked diagnostic for %q, got %+v", incPath, pub[incPath])
	}
	for fileKey, diags := range pub {
		if stringAliases(fileKey, output) {
			t.Errorf("OwnerTracker display path %q aliases full AU3Check output buffer", fileKey)
		}
		for _, d := range diags {
			if stringAliases(d.Message, output) {
				t.Errorf("OwnerTracker diagnostic message %q aliases full AU3Check output buffer", d.Message)
			}
		}
	}
}

func TestParseOutputCompactedLookupDocLazyLexAndFallback(t *testing.T) {
	tmpDir := t.TempDir()
	mainPath := filepath.Join(tmpDir, "main.au3")
	incPath := filepath.Join(tmpDir, "inc.au3")
	missingPath := filepath.Join(tmpDir, "deleted_inc.au3")
	unindexedPath := filepath.Join(tmpDir, "unindexed_inc.au3")

	mainSrc := "#include \"inc.au3\"\nLocal $x = 1\n"
	incSrc := strings.Join([]string{
		"Global $sharedBad = $otherMissing",
		"Local $y = MissingFunc(1, 2)",
	}, "\n")
	unindexedSrc := "Local $v = $evictedVar\n"

	if err := os.WriteFile(incPath, []byte(incSrc), 0o600); err != nil {
		t.Fatalf("write inc.au3: %v", err)
	}
	if err := os.WriteFile(unindexedPath, []byte(unindexedSrc), 0o600); err != nil {
		t.Fatalf("write unindexed_inc.au3: %v", err)
	}

	mainDoc := parser.Parse("file://"+filepath.ToSlash(mainPath), mainSrc)
	// Simulate compacted non-open Workspace.docs entries (Lines == nil, Tokens == nil).
	compactedIncDoc := parser.Parse("file://"+filepath.ToSlash(incPath), incSrc)
	compactedIncDoc.Lines = nil
	compactedIncDoc.Tokens = nil

	compactedMissingDoc := &parser.Document{URI: "file://" + filepath.ToSlash(missingPath)}

	lookup := func(p string) *parser.Document {
		switch {
		case pathsEqual(p, mainPath):
			return mainDoc
		case pathsEqual(p, incPath):
			return compactedIncDoc
		case pathsEqual(p, missingPath):
			return compactedMissingDoc
		default:
			return nil
		}
	}

	output := strings.Join([]string{
		fmt.Sprintf(`"%s"(1,21) : error: $otherMissing: undeclared global variable.`, incPath),
		fmt.Sprintf(`"%s"(2,23) : error: MissingFunc(): undefined function.`, incPath),
		fmt.Sprintf(`"%s"(5,9) : error: $gone: undeclared global variable.`, missingPath),
		fmt.Sprintf(`"%s"(1,12) : error: $evictedVar: undeclared global variable.`, unindexedPath),
	}, "\n")

	byFile := ParseOutput(output, mainPath, "", lookup)

	// 1. Compacted readable included file lazily lexed for exact token & call-ident expansion.
	incDiags := byFile[incPath]
	if len(incDiags) != 2 {
		t.Fatalf("expected 2 inc diagnostics, got %d: %+v", len(incDiags), incDiags)
	}
	wantVarRange := protocol.Range{
		Start: protocol.Position{Line: 0, Character: 20},
		End:   protocol.Position{Line: 0, Character: 33},
	}
	if incDiags[0].Range != wantVarRange {
		t.Errorf("compacted inc var range = %+v, want %+v", incDiags[0].Range, wantVarRange)
	}
	wantFuncRange := protocol.Range{
		Start: protocol.Position{Line: 1, Character: 11},
		End:   protocol.Position{Line: 1, Character: 22},
	}
	if incDiags[1].Range != wantFuncRange {
		t.Errorf("compacted inc func range = %+v, want %+v", incDiags[1].Range, wantFuncRange)
	}
	// Ensure caller's compacted Document was NOT mutated or retained with lexed buffers.
	if compactedIncDoc.Lines != nil || len(compactedIncDoc.Tokens) != 0 {
		t.Errorf("compactedIncDoc was mutated: Lines=%v len(Tokens)=%d", compactedIncDoc.Lines != nil, len(compactedIncDoc.Tokens))
	}

	// 2. Compacted unreadable/deleted included file falls back cleanly to raw [col0, col0+1].
	missingDiags := byFile[missingPath]
	if len(missingDiags) != 1 {
		t.Fatalf("expected 1 missing-file diagnostic, got %+v", missingDiags)
	}
	wantRawRange := protocol.Range{
		Start: protocol.Position{Line: 4, Character: 8},
		End:   protocol.Position{Line: 4, Character: 9},
	}
	if missingDiags[0].Range != wantRawRange {
		t.Errorf("unreadable compacted fallback range = %+v, want %+v", missingDiags[0].Range, wantRawRange)
	}

	// 3. Unindexed/evicted on-disk included file (LookupDoc returns nil) still lazily expands.
	unindexedDiags := byFile[unindexedPath]
	if len(unindexedDiags) != 1 {
		t.Fatalf("expected 1 unindexed-file diagnostic, got %+v", unindexedDiags)
	}
	wantEvictedRange := protocol.Range{
		Start: protocol.Position{Line: 0, Character: 11},
		End:   protocol.Position{Line: 0, Character: 22},
	}
	if unindexedDiags[0].Range != wantEvictedRange {
		t.Errorf("unindexed on-disk range = %+v, want %+v", unindexedDiags[0].Range, wantEvictedRange)
	}

	// 4. End-to-end through Runner.Check with compacted LookupDoc.
	r := NewRunner(Config{
		CheckPath: "/fake/AU3Check.exe",
		ExecFunc: func(ctx context.Context, exe string, args []string, dir string) ([]byte, error) {
			return []byte(fmt.Sprintf(`"%s"(1,21) : error: $otherMissing: undeclared global variable.`, incPath)), &ExitCodeError{Code: 2}
		},
	})
	res, err := r.Check(t.Context(), CheckRequest{
		FilePath: mainPath,
		Source:   mainSrc,
		Doc:      mainDoc,
		LookupDoc: func(p string) *parser.Document {
			if pathsEqual(p, incPath) {
				return compactedIncDoc
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Runner.Check failed: %v", err)
	}
	if len(res.ByFile[incPath]) != 1 || res.ByFile[incPath][0].Range != wantVarRange {
		t.Errorf("Runner.Check compacted inc diagnostics = %+v, want range %+v", res.ByFile[incPath], wantVarRange)
	}
}

func TestLimitedBufferAndBoundedExecWaitDelay(t *testing.T) {
	t.Run("limitedBuffer caps capture and drains excess", func(t *testing.T) {
		lb := newLimitedBuffer(10)
		n, err := lb.Write([]byte("012345"))
		if err != nil || n != 6 || lb.Truncated() {
			t.Fatalf("first write: n=%d err=%v truncated=%v", n, err, lb.Truncated())
		}
		n, err = lb.Write([]byte("6789ABCDEF"))
		if err != nil || n != 10 || !lb.Truncated() {
			t.Fatalf("second write: n=%d err=%v truncated=%v", n, err, lb.Truncated())
		}
		n, err = lb.Write([]byte("more"))
		if err != nil || n != 4 || !lb.Truncated() {
			t.Fatalf("third write: n=%d err=%v truncated=%v", n, err, lb.Truncated())
		}
		if got := string(lb.Bytes()); got != "0123456789" {
			t.Errorf("Bytes() = %q, want %q", got, "0123456789")
		}

		zero := newLimitedBuffer(0)
		n, err = zero.Write([]byte("abc"))
		if err != nil || n != 3 || !zero.Truncated() || len(zero.Bytes()) != 0 {
			t.Errorf("zero-limit buffer: n=%d err=%v truncated=%v bytes=%q", n, err, zero.Truncated(), zero.Bytes())
		}
	})

	t.Run("execCommandBounded caps subprocess stdout without EPIPE", func(t *testing.T) {
		t.Setenv("GO_WANT_AU3CHECK_HELPER", "flood")
		out, err := execCommandBounded(
			t.Context(),
			os.Args[0],
			[]string{"-test.run=^TestAU3CheckHelperProcess$"},
			"",
			256,
			2*time.Second,
		)
		if err != nil {
			t.Fatalf("execCommandBounded(flood) returned error: %v", err)
		}
		if len(out) != 256 {
			t.Errorf("captured len = %d, want 256", len(out))
		}
		if !strings.HasPrefix(string(out), "FLOOD-LINE-") {
			t.Errorf("unexpected captured prefix: %q", string(out[:min(len(out), 32)]))
		}
	})

	t.Run("execCommandBounded WaitDelay unblocks lingering grandchild pipe", func(t *testing.T) {
		pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
		t.Cleanup(func() {
			raw, err := os.ReadFile(pidFile)
			if err != nil {
				return
			}
			pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
			if err != nil || pid <= 0 {
				return
			}
			if proc, err := os.FindProcess(pid); err == nil {
				_ = proc.Kill()
			}
		})

		t.Setenv("GO_WANT_AU3CHECK_HELPER", "waitdelay")
		t.Setenv("GO_AU3CHECK_PID_FILE", pidFile)

		start := time.Now()
		out, err := execCommandBounded(
			t.Context(),
			os.Args[0],
			[]string{"-test.run=^TestAU3CheckHelperProcess$"},
			"",
			4096,
			150*time.Millisecond,
		)
		elapsed := time.Since(start)

		if !errors.Is(err, exec.ErrWaitDelay) {
			t.Fatalf("expected exec.ErrWaitDelay, got err=%v (elapsed=%v, out=%q)", err, elapsed, string(out))
		}
		if elapsed >= 2*time.Second {
			t.Errorf("WaitDelay took too long: %v (grandchild sleeps 3s)", elapsed)
		}
		if !strings.Contains(string(out), "parent-exiting") {
			t.Errorf("expected captured output before WaitDelay, got %q", string(out))
		}
	})
}

func TestAU3CheckHelperProcess(t *testing.T) {
	mode := os.Getenv("GO_WANT_AU3CHECK_HELPER")
	if mode == "" {
		return
	}

	switch mode {
	case "flood":
		// Emit >128 KiB (exceeding typical 64 KiB OS pipe buffers) to prove
		// limitedBuffer drains excess bytes without blocking or causing EPIPE.
		chunk := []byte("FLOOD-LINE-0123456789abcdef0123\n")
		for range 4096 {
			_, _ = os.Stdout.Write(chunk)
		}
		os.Exit(0)

	case "waitdelay":
		grandchild := exec.Command(os.Args[0], "-test.run=^TestAU3CheckHelperProcess$")
		env := make([]string, 0, len(os.Environ())+1)
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "GO_WANT_AU3CHECK_HELPER=") {
				env = append(env, kv)
			}
		}
		grandchild.Env = append(env, "GO_WANT_AU3CHECK_HELPER=holdpipe")
		grandchild.Stdout = os.Stdout
		grandchild.Stderr = os.Stderr
		if err := grandchild.Start(); err != nil {
			os.Exit(2)
		}
		if pidFile := os.Getenv("GO_AU3CHECK_PID_FILE"); pidFile != "" {
			_ = os.WriteFile(pidFile, []byte(strconv.Itoa(grandchild.Process.Pid)), 0o600)
		}
		_, _ = os.Stdout.WriteString("parent-exiting\n")
		os.Exit(0)

	case "holdpipe":
		time.Sleep(3 * time.Second)
		os.Exit(0)
	}
}
