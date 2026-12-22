package dap

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/lexer"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/parser"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/workspace"
)

const (
	utf8BOMBytes    = "\xef\xbb\xbf"
	runtimeFileName = "__au3dap_runtime.au3"
	maxChunkChars   = 900
)

// InstrumentOptions configures AutoIt3 source instrumentation for a debug session.
type InstrumentOptions struct {
	EntryFile       string
	ShadowDir       string
	PipeName        string // e.g. `\\.\pipe\autoit-dap-<token>`
	SessionToken    string
	IncludeDirs     []string
	StdIncludeDir   string
	JustMyCode      bool
	FollowElevation bool
	EntryFunction   string
	EntryArgs       string
}

// InstrumentedFile describes a single instrumented AutoIt3 file in the shadow directory.
type InstrumentedFile struct {
	ID              int
	OriginalPath    string
	CanonicalPath   string
	ShadowPath      string
	ExecutableLines map[int]bool // 1-based original lines with stop hooks
}

// InstrumentPlan describes the complete instrumented shadow workspace and source mapping.
type InstrumentPlan struct {
	ShadowDir           string
	ShadowEntryPath     string
	RuntimePath         string
	Files               map[int]*InstrumentedFile
	FileIDByPath        map[string]int // keyed by workspace.CanonicalPath(origPath)
	SourceMap           *SourceMap
	HasRequireAdmin     bool
	UseX64              bool
	EntryFunctionName   string
	EntryFunctionFileID int
	EntryFunctionLine   int // 1-based original line of first executable statement inside EntryFunction (0 if empty)
}

type parsedFileInfo struct {
	file         *InstrumentedFile
	source       string
	doc          *parser.Document
	includeMap   map[int]string // 0-based line -> shadow include basename when rewritten
	funcLocals   map[string][]string
	funcByRefs   map[string][]string
	isEntry      bool
	hasUseX64Set bool
	useX64       bool
}

// Instrument walks EntryFile and its user #include graph, writes the embedded AutoIt3 debug
// runtime and UTF-8 BOM instrumented shadow copies into ShadowDir, and returns the InstrumentPlan.
func Instrument(opts InstrumentOptions) (*InstrumentPlan, error) {
	if strings.TrimSpace(opts.EntryFile) == "" {
		return nil, fmt.Errorf("dap instrument: EntryFile is required")
	}
	if strings.TrimSpace(opts.ShadowDir) == "" {
		return nil, fmt.Errorf("dap instrument: ShadowDir is required")
	}

	entryAbs, err := filepath.Abs(opts.EntryFile)
	if err != nil {
		entryAbs = opts.EntryFile
	}
	if info, err := os.Stat(entryAbs); err != nil {
		return nil, fmt.Errorf("dap instrument: stat entry file %q: %w", entryAbs, err)
	} else if info.IsDir() {
		return nil, fmt.Errorf("dap instrument: entry path %q is a directory", entryAbs)
	}

	if err := os.MkdirAll(opts.ShadowDir, 0o755); err != nil {
		return nil, fmt.Errorf("dap instrument: create shadow dir %q: %w", opts.ShadowDir, err)
	}

	plan := &InstrumentPlan{
		ShadowDir:    opts.ShadowDir,
		RuntimePath:  filepath.Join(opts.ShadowDir, runtimeFileName),
		Files:        make(map[int]*InstrumentedFile),
		FileIDByPath: make(map[string]int),
		SourceMap:    newSourceMap(),
	}

	searchDirs := buildIncludeSearchDirs(opts.StdIncludeDir, opts.IncludeDirs)
	state := &instrumenter{
		opts:          opts,
		entryPath:     entryAbs,
		entryDir:      pathDir(entryAbs),
		entryName:     pathBase(entryAbs),
		plan:          plan,
		searchDirs:    searchDirs,
		nextID:        1,
		globalSeen:    make(map[string]bool),
		parsedByOrder: make([]*parsedFileInfo, 0, 4),
	}

	// Pass 1: discover and parse entry + recursive user #include files.
	entryInfo, err := state.discoverFile(entryAbs, true)
	if err != nil {
		return nil, err
	}
	plan.ShadowEntryPath = entryInfo.file.ShadowPath

	// If single-function debugging is requested, locate the target Func (entry file first, then user #includes).
	if targetFunc := strings.TrimSpace(opts.EntryFunction); targetFunc != "" {
		targetLower := strings.ToLower(targetFunc)
		for _, pf := range state.parsedByOrder {
			for _, fn := range pf.doc.Functions {
				if fn.LowerName == targetLower {
					plan.EntryFunctionName = fn.Name
					plan.EntryFunctionFileID = pf.file.ID
					break
				}
			}
			if plan.EntryFunctionFileID != 0 {
				break
			}
		}
		if plan.EntryFunctionFileID == 0 {
			return nil, fmt.Errorf("entryFunction %q not found", targetFunc)
		}
	}

	// Write embedded runtime with UTF-8 BOM.
	if err := writeUTF8BOMFile(plan.RuntimePath, RuntimeScript()); err != nil {
		return nil, fmt.Errorf("dap instrument: write runtime: %w", err)
	}

	// Pass 2: emit instrumented shadow files and populate SourceMap.
	for _, pf := range state.parsedByOrder {
		content, shadowToOrig := state.emitShadowFile(pf)
		if err := writeUTF8BOMFile(pf.file.ShadowPath, content); err != nil {
			return nil, fmt.Errorf("dap instrument: write shadow file %q: %w", pf.file.ShadowPath, err)
		}
		plan.SourceMap.addFile(pf.file.ID, pf.file.OriginalPath, pf.file.ShadowPath, shadowToOrig, pf.file.ExecutableLines)
	}

	return plan, nil
}

type instrumenter struct {
	opts          InstrumentOptions
	entryPath     string
	entryDir      string
	entryName     string
	plan          *InstrumentPlan
	searchDirs    []string
	nextID        int
	globalSeen    map[string]bool
	globalNames   []string
	parsedByOrder []*parsedFileInfo
}

func buildIncludeSearchDirs(stdDir string, extraDirs []string) []string {
	dirs := make([]string, 0, len(extraDirs)+1)
	if strings.TrimSpace(stdDir) != "" {
		dirs = append(dirs, stdDir)
	}
	for _, d := range extraDirs {
		if strings.TrimSpace(d) != "" {
			dirs = append(dirs, d)
		}
	}
	return dirs
}

func (in *instrumenter) discoverFile(origPath string, isEntry bool) (*parsedFileInfo, error) {
	canon := workspace.CanonicalPath(origPath)
	if id, exists := in.plan.FileIDByPath[canon]; exists {
		for _, pf := range in.parsedByOrder {
			if pf.file.ID == id {
				return pf, nil
			}
		}
	}

	src, err := readSourceFile(origPath)
	if err != nil {
		return nil, fmt.Errorf("dap instrument: read %q: %w", origPath, err)
	}

	id := in.nextID
	in.nextID++
	shadowBase := fmt.Sprintf("f%d_%s", id, sanitizeShadowBase(pathBase(origPath)))
	shadowPath := filepath.Join(in.opts.ShadowDir, shadowBase)

	instFile := &InstrumentedFile{
		ID:              id,
		OriginalPath:    origPath,
		CanonicalPath:   canon,
		ShadowPath:      shadowPath,
		ExecutableLines: make(map[int]bool),
	}
	in.plan.Files[id] = instFile
	in.plan.FileIDByPath[canon] = id

	doc := parser.Parse(string(workspace.PathToURI(origPath)), src)

	pf := &parsedFileInfo{
		file:       instFile,
		source:     src,
		doc:        doc,
		includeMap: make(map[int]string),
		funcLocals: make(map[string][]string),
		funcByRefs: make(map[string][]string),
		isEntry:    isEntry,
	}
	in.parsedByOrder = append(in.parsedByOrder, pf)

	// Detect directives (#RequireAdmin, #AutoIt3Wrapper_UseX64=y/n).
	in.scanDirectives(pf)
	if isEntry && pf.hasUseX64Set {
		in.plan.UseX64 = pf.useX64
	}

	// Collect per-function locals/ByRef params and top-level/Global variables.
	in.collectVariables(pf)

	// Recursively discover user #includes.
	for _, inc := range doc.Includes {
		resolved, ok := workspace.ResolveInclude(origPath, inc, in.searchDirs, nil)
		if !ok {
			continue
		}
		if in.opts.JustMyCode && isUnderDir(resolved, in.opts.StdIncludeDir) {
			// Preserve stdlib include as-is when JustMyCode is enabled.
			continue
		}
		childInfo, err := in.discoverFile(resolved, false)
		if err != nil {
			return nil, err
		}
		pf.includeMap[inc.Range.Start.Line] = pathBase(childInfo.file.ShadowPath)
	}

	return pf, nil
}

func (in *instrumenter) scanDirectives(pf *parsedFileInfo) {
	for _, tok := range pf.doc.Tokens {
		if tok.Kind != lexer.TokenDirective {
			continue
		}
		switch tok.Lower {
		case "#requireadmin":
			in.plan.HasRequireAdmin = true
		case "#autoit3wrapper_usex64":
			lineText := pf.doc.Lines.LineText(tok.Range.Start.Line)
			if val, ok := parseDirectiveBoolValue(lineText); ok {
				pf.hasUseX64Set = true
				pf.useX64 = val
			}
		}
	}
}

func parseDirectiveBoolValue(lineText string) (bool, bool) {
	_, rest, ok := strings.Cut(lineText, "=")
	if !ok {
		return false, false
	}
	rest, _, _ = strings.Cut(rest, ";")
	v := strings.ToLower(strings.TrimSpace(rest))
	switch v {
	case "y", "yes", "true", "1":
		return true, true
	case "n", "no", "false", "0":
		return false, true
	default:
		return false, false
	}
}

func (in *instrumenter) collectVariables(pf *parsedFileInfo) {
	funcSeen := make(map[string]map[string]bool)
	byRefSeen := make(map[string]map[string]bool)

	for _, fn := range pf.doc.Functions {
		if funcSeen[fn.LowerName] == nil {
			funcSeen[fn.LowerName] = make(map[string]bool)
		}
		if byRefSeen[fn.LowerName] == nil {
			byRefSeen[fn.LowerName] = make(map[string]bool)
		}
		for _, p := range fn.Params {
			clean := strings.TrimPrefix(p.Name, "$")
			low := strings.ToLower(clean)
			if clean == "" || strings.HasPrefix(low, "__au3dap_") {
				continue
			}
			if !funcSeen[fn.LowerName][low] {
				funcSeen[fn.LowerName][low] = true
				pf.funcLocals[fn.LowerName] = append(pf.funcLocals[fn.LowerName], clean)
			}
			if p.ByRef && !byRefSeen[fn.LowerName][low] {
				byRefSeen[fn.LowerName][low] = true
				pf.funcByRefs[fn.LowerName] = append(pf.funcByRefs[fn.LowerName], clean)
			}
		}
	}

	for _, v := range pf.doc.Variables {
		clean := strings.TrimPrefix(v.Name, "$")
		low := strings.ToLower(clean)
		if clean == "" || strings.HasPrefix(low, "__au3dap_") {
			continue
		}
		if v.FuncName == "" || v.Scope == parser.ScopeGlobal || v.Scope == parser.ScopeImplicitGlobal {
			if !in.globalSeen[low] {
				in.globalSeen[low] = true
				in.globalNames = append(in.globalNames, clean)
			}
			continue
		}
		if funcSeen[v.FuncName] == nil {
			funcSeen[v.FuncName] = make(map[string]bool)
		}
		if !funcSeen[v.FuncName][low] {
			funcSeen[v.FuncName][low] = true
			pf.funcLocals[v.FuncName] = append(pf.funcLocals[v.FuncName], clean)
		}
	}
}

type blockState struct {
	kind     string // "if", "for", "while", "do", "switch", "select", "with"
	seenCase bool
}

type shadowBuilder struct {
	lines        []string
	shadowToOrig []int
}

func (b *shadowBuilder) addLine(line string, origLine int) {
	b.lines = append(b.lines, line)
	b.shadowToOrig = append(b.shadowToOrig, origLine)
}

func (b *shadowBuilder) addMultiline(text string, startOrigLine int, maxOrigLine int) {
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	parts := strings.Split(normalized, "\n")
	for idx, part := range parts {
		ln := startOrigLine + idx
		if maxOrigLine > 0 && ln > maxOrigLine {
			ln = maxOrigLine
		}
		b.addLine(part, ln)
	}
}

func (b *shadowBuilder) String() string {
	if len(b.lines) == 0 {
		return ""
	}
	return strings.Join(b.lines, "\n") + "\n"
}

func (in *instrumenter) emitShadowFile(pf *parsedFileInfo) (string, []int) {
	stmts := splitStatements(pf.doc.Tokens)
	var sb shadowBuilder

	startIdx := 0
	if pf.isEntry {
		// Emit leading non-#include header directives (#include-once, #RequireAdmin, #NoTrayIcon, #pragma, #AutoIt3Wrapper_*, etc.)
		// before the runtime preamble so directives remain at the top while runtime initializes before any #include or code.
		for startIdx < len(stmts) && isLeadingHeaderDirective(stmts[startIdx]) {
			stmt := stmts[startIdx]
			origLine := stmt[0].Range.Start.Line + 1
			in.emitDirective(&sb, pf, stmt, origLine)
			startIdx++
		}
		in.emitEntryPreamble(&sb)
	}

	var (
		inFunc         bool
		inTargetFunc   bool
		curFuncLow     string
		curByRefs      []string
		blockStack     []blockState
		skipBlockStack []string
		skipTopLevel   = pf.isEntry && in.plan.EntryFunctionName != ""
		targetFuncLow  = strings.ToLower(in.plan.EntryFunctionName)
		awaitSwitch    = func() bool {
			if len(blockStack) == 0 {
				return false
			}
			top := blockStack[len(blockStack)-1]
			return (top.kind == "switch" || top.kind == "select") && !top.seenCase
		}
	)

	for i := startIdx; i < len(stmts); i++ {
		stmt := stmts[i]
		if len(stmt) == 0 {
			continue
		}
		first := stmt[0]
		origLine := first.Range.Start.Line + 1
		endOrigLine := stmt[len(stmt)-1].Range.End.Line + 1

		// 1. Directives: never inject hooks before directives.
		if first.Kind == lexer.TokenDirective {
			in.emitDirective(&sb, pf, stmt, origLine)
			continue
		}

		// 2. Function headers (`Func ...`, `Volatile Func ...`, `Func Volatile ...`).
		if isFuncHeader(stmt) {
			funcName, funcLower := extractFuncName(stmt)
			rewritten := in.rewriteTokensText(pf.source, stmt, true)
			sb.addMultiline(rewritten, origLine, endOrigLine)

			inFunc = true
			inTargetFunc = in.plan.EntryFunctionFileID == pf.file.ID && targetFuncLow != "" && funcLower == targetFuncLow
			curFuncLow = funcLower
			curByRefs = pf.funcByRefs[funcLower]
			blockStack = nil
			skipBlockStack = nil

			in.emitFuncPrologue(&sb, pf.file.ID, funcName, origLine, pf.funcLocals[funcLower])
			continue
		}

		// 3. `EndFunc`.
		if first.Kind == lexer.TokenIdent && first.Lower == "endfunc" {
			if inFunc {
				sb.addLine("\t$__au3dap_e = @error", origLine)
				sb.addLine("\t$__au3dap_x = @extended", origLine)
				sb.addLine("\t__au3dap_Leave()", origLine)
				sb.addLine("\tSetError($__au3dap_e, $__au3dap_x)", origLine)
			}
			sb.addLine("EndFunc", origLine)
			inFunc = false
			inTargetFunc = false
			curFuncLow = ""
			curByRefs = nil
			blockStack = nil
			continue
		}

		// 3b. Single-function debugging: skip top-level imperative statements in the entry file only,
		// keeping directives, top-level declarations (Global/Local/Static/Dim/Const/Enum), Opt(...),
		// and all Func ... EndFunc definitions intact.
		if skipTopLevel && !inFunc {
			if shouldSkipTopLevelStatement(stmt, &skipBlockStack) {
				continue
			}
		}

		// 4. Control-flow keywords that MUST NOT receive a stop hook before them.
		if first.Kind == lexer.TokenIdent {
			switch first.Lower {
			case "case":
				if len(blockStack) > 0 {
					top := &blockStack[len(blockStack)-1]
					if top.kind == "switch" || top.kind == "select" {
						top.seenCase = true
					}
				}
				rewritten := in.rewriteTokensText(pf.source, stmt, false)
				sb.addMultiline(rewritten, origLine, endOrigLine)
				continue

			case "elseif", "else":
				rewritten := in.rewriteTokensText(pf.source, stmt, false)
				sb.addMultiline(rewritten, origLine, endOrigLine)
				continue

			case "endif":
				popBlock(&blockStack, "if")
				sb.addLine("EndIf", origLine)
				continue

			case "endswitch":
				popBlock(&blockStack, "switch")
				sb.addLine("EndSwitch", origLine)
				continue

			case "endselect":
				popBlock(&blockStack, "select")
				sb.addLine("EndSelect", origLine)
				continue

			case "next":
				popBlock(&blockStack, "for")
				sb.addLine("Next", origLine)
				continue

			case "wend":
				popBlock(&blockStack, "while")
				sb.addLine("WEnd", origLine)
				continue

			case "endwith":
				popBlock(&blockStack, "with")
				sb.addLine("EndWith", origLine)
				continue
			}
		}

		// 5. Never inject hooks in the forbidden zone between Switch/Select and the first Case.
		canHook := !awaitSwitch()

		// 6. Emit stop hook for executable statement.
		if canHook {
			pf.file.ExecutableLines[origLine] = true
			if inTargetFunc && in.plan.EntryFunctionLine == 0 {
				in.plan.EntryFunctionLine = origLine
			}
			in.emitStopHook(&sb, pf.file.ID, origLine, inFunc, curByRefs)
		}

		// 7. Track block openers/closers & emit statement (handling single-line If expansion & Return rewrite).
		in.emitExecutableStatement(&sb, pf, stmt, origLine, endOrigLine, inFunc, &blockStack)
	}

	if skipTopLevel {
		in.emitEntryFunctionHarness(&sb)
	}

	_ = curFuncLow
	return sb.String(), sb.shadowToOrig
}

func (in *instrumenter) emitEntryFunctionHarness(sb *shadowBuilder) {
	funcName := in.plan.EntryFunctionName
	callArgs := in.rewriteEntryArgs(in.opts.EntryArgs)

	sb.addLine("", 0)
	sb.addLine("; --- [AutoIt DAP] Single-function debug entry harness ---", 0)
	sb.addLine(fmt.Sprintf("$__au3dap_rv = %s(%s)", funcName, callArgs), 0)
	sb.addLine("$__au3dap_e = @error", 0)
	sb.addLine("$__au3dap_x = @extended", 0)
	sb.addLine(`Global $__au3dap_ft = "", $__au3dap_fd = "", $__au3dap_fe = False`, 0)
	sb.addLine("__au3dap_FormatVal($__au3dap_rv, $__au3dap_ft, $__au3dap_fd, $__au3dap_fe)", 0)
	sb.addLine(
		fmt.Sprintf(
			`__au3dap_ConsoleWrite(%s & $__au3dap_ft & "): " & $__au3dap_fd & " (@error=" & $__au3dap_e & ", @extended=" & $__au3dap_x & ")" & @CRLF)`,
			quoteAutoItString("[AutoIt DAP] "+funcName+" returned ("),
		),
		0,
	)
}

func (in *instrumenter) rewriteEntryArgs(rawArgs string) string {
	trimmed := strings.TrimSpace(rawArgs)
	if trimmed == "" {
		return ""
	}
	trimmed = strings.ReplaceAll(trimmed, "\r\n", " ")
	trimmed = strings.ReplaceAll(trimmed, "\r", " ")
	trimmed = strings.ReplaceAll(trimmed, "\n", " ")
	trimmed = strings.TrimSpace(trimmed)
	if trimmed == "" {
		return ""
	}
	lexRes := lexer.Lex(trimmed)
	toks := make([]lexer.Token, 0, len(lexRes.Tokens))
	for _, tok := range lexRes.Tokens {
		if tok.Kind == lexer.TokenNewline || tok.Kind == lexer.TokenEOF {
			continue
		}
		toks = append(toks, tok)
	}
	if len(toks) == 0 {
		return ""
	}
	return in.rewriteTokensText(trimmed, toks, false)
}

func (in *instrumenter) emitEntryPreamble(sb *shadowBuilder) {
	sb.addLine(`#include "`+runtimeFileName+`"`, 1)
	sb.addLine(`Global $__au3dap_e = 0, $__au3dap_x = 0, $__au3dap_i = 0, $__au3dap_rv = 0, $__au3dap_ln = 0`, 1)

	for _, chunk := range chunkPipeSeparated(in.globalNames, maxChunkChars) {
		sb.addLine(`__au3dap_AddGlobals(`+quoteAutoItString(chunk)+`)`, 1)
	}

	followFlag := "False"
	if in.opts.FollowElevation {
		followFlag = "True"
	}
	initCall := fmt.Sprintf(
		`__au3dap_Init(%s, %s, %s, %s, %s)`,
		quoteAutoItString(in.opts.PipeName),
		quoteAutoItString(in.opts.SessionToken),
		quoteAutoItString(in.entryPath),
		quoteAutoItString(in.plan.ShadowEntryPath),
		followFlag,
	)
	sb.addLine(initCall, 1)
}

func (in *instrumenter) emitFuncPrologue(sb *shadowBuilder, fileID int, funcName string, headerLine int, locals []string) {
	sb.addLine("\tLocal $__au3dap_e = 0, $__au3dap_x = 0, $__au3dap_i = 0, $__au3dap_rv = 0", headerLine)
	chunks := chunkPipeSeparated(locals, maxChunkChars)
	switch len(chunks) {
	case 0:
		sb.addLine("\tLocal $__au3dap_ln = 0", headerLine)
	case 1:
		sb.addLine("\tLocal $__au3dap_ln = __au3dap_SplitNames("+quoteAutoItString(chunks[0])+")", headerLine)
	default:
		sb.addLine("\tLocal $__au3dap_ln = "+quoteAutoItString(chunks[0]), headerLine)
		for _, ch := range chunks[1:] {
			sb.addLine("\t$__au3dap_ln &= "+quoteAutoItString("|"+ch), headerLine)
		}
		sb.addLine("\t$__au3dap_ln = __au3dap_SplitNames($__au3dap_ln)", headerLine)
	}
	sb.addLine(fmt.Sprintf("\t__au3dap_Enter(%s, %d, %d)", quoteAutoItString(funcName), fileID, headerLine), headerLine)
}

func (in *instrumenter) emitStopHook(sb *shadowBuilder, fileID, origLine int, inFunc bool, byRefs []string) {
	if !inFunc {
		sb.addLine("$__au3dap_e = @error", origLine)
		sb.addLine("$__au3dap_x = @extended", origLine)
		sb.addLine(fmt.Sprintf("While __au3dap_Wait(%d, %d, $__au3dap_e, $__au3dap_x)", fileID, origLine), origLine)
		sb.addLine("WEnd", origLine)
		sb.addLine("SetError($__au3dap_e, $__au3dap_x)", origLine)
		return
	}

	sb.addLine("\t$__au3dap_e = @error", origLine)
	sb.addLine("\t$__au3dap_x = @extended", origLine)
	sb.addLine(fmt.Sprintf("\tWhile __au3dap_Wait(%d, %d, $__au3dap_e, $__au3dap_x)", fileID, origLine), origLine)
	sb.addLine("\t\tSwitch $__au3dap_Op", origLine)
	sb.addLine("\t\t\tCase 1", origLine)
	sb.addLine("\t\t\t\tFor $__au3dap_i = 0 To UBound($__au3dap_ln) - 1", origLine)
	sb.addLine("\t\t\t\t\tIf IsDeclared($__au3dap_ln[$__au3dap_i]) = -1 Then __au3dap_AddLocal($__au3dap_ln[$__au3dap_i], Eval($__au3dap_ln[$__au3dap_i]))", origLine)
	sb.addLine("\t\t\t\tNext", origLine)
	for _, br := range byRefs {
		q := quoteAutoItString(br)
		sb.addLine("\t\t\t\tIf IsDeclared("+q+") = 1 Then __au3dap_AddLocal("+q+", Eval("+q+"))", origLine)
	}
	sb.addLine("\t\t\tCase 2", origLine)
	sb.addLine("\t\t\t\t$__au3dap_Res = Execute($__au3dap_Arg)", origLine)
	sb.addLine("\t\t\t\t$__au3dap_ResErr = @error", origLine)
	sb.addLine("\t\t\tCase 3", origLine)
	sb.addLine("\t\t\t\t$__au3dap_Res = Execute($__au3dap_Arg2)", origLine)
	sb.addLine("\t\t\t\t$__au3dap_ResErr = @error", origLine)
	sb.addLine("\t\t\t\tIf $__au3dap_ResErr = 0 And Not Assign($__au3dap_Arg, $__au3dap_Res, 4) Then $__au3dap_ResErr = 2", origLine)
	sb.addLine("\t\tEndSwitch", origLine)
	sb.addLine("\tWEnd", origLine)
	sb.addLine("\tSetError($__au3dap_e, $__au3dap_x)", origLine)
}

func (in *instrumenter) emitExecutableStatement(
	sb *shadowBuilder,
	pf *parsedFileInfo,
	stmt []lexer.Token,
	origLine int,
	endOrigLine int,
	inFunc bool,
	blockStack *[]blockState,
) {
	if len(stmt) == 0 {
		return
	}
	first := stmt[0]

	if first.Kind == lexer.TokenIdent {
		switch first.Lower {
		case "if":
			thenIdx := findTopLevelThen(stmt)
			if thenIdx > 0 && thenIdx < len(stmt)-1 {
				// Single-line `If <cond> Then <stmt>`: expand into multi-line `If <cond> Then ... EndIf`.
				condTokens := stmt[1:thenIdx]
				bodyTokens := stmt[thenIdx+1:]
				condText := in.rewriteTokensText(pf.source, condTokens, false)
				sb.addMultiline("If "+condText+" Then", origLine, endOrigLine)
				// Emit expanded body without duplicating the line's stop hook; handle nested single-line If or Return.
				var nestedBlocks []blockState
				in.emitExecutableStatement(sb, pf, bodyTokens, origLine, endOrigLine, inFunc, &nestedBlocks)
				sb.addLine("EndIf", origLine)
				return
			}
			if thenIdx == len(stmt)-1 {
				*blockStack = append(*blockStack, blockState{kind: "if"})
			}
			rewritten := in.rewriteTokensText(pf.source, stmt, false)
			sb.addMultiline(rewritten, origLine, endOrigLine)
			return

		case "for":
			*blockStack = append(*blockStack, blockState{kind: "for"})
			rewritten := in.rewriteTokensText(pf.source, stmt, false)
			sb.addMultiline(rewritten, origLine, endOrigLine)
			return

		case "while":
			*blockStack = append(*blockStack, blockState{kind: "while"})
			rewritten := in.rewriteTokensText(pf.source, stmt, false)
			sb.addMultiline(rewritten, origLine, endOrigLine)
			return

		case "do":
			*blockStack = append(*blockStack, blockState{kind: "do"})
			rewritten := in.rewriteTokensText(pf.source, stmt, false)
			sb.addMultiline(rewritten, origLine, endOrigLine)
			return

		case "until":
			popBlock(blockStack, "do")
			rewritten := in.rewriteTokensText(pf.source, stmt, false)
			sb.addMultiline(rewritten, origLine, endOrigLine)
			return

		case "switch":
			*blockStack = append(*blockStack, blockState{kind: "switch", seenCase: false})
			rewritten := in.rewriteTokensText(pf.source, stmt, false)
			sb.addMultiline(rewritten, origLine, endOrigLine)
			return

		case "select":
			*blockStack = append(*blockStack, blockState{kind: "select", seenCase: false})
			rewritten := in.rewriteTokensText(pf.source, stmt, false)
			sb.addMultiline(rewritten, origLine, endOrigLine)
			return

		case "with":
			*blockStack = append(*blockStack, blockState{kind: "with"})
			rewritten := in.rewriteTokensText(pf.source, stmt, false)
			sb.addMultiline(rewritten, origLine, endOrigLine)
			return

		case "return":
			if inFunc {
				in.emitFuncReturn(sb, pf, stmt, origLine, endOrigLine)
				return
			}
		}
	}

	rewritten := in.rewriteTokensText(pf.source, stmt, false)
	sb.addMultiline(rewritten, origLine, endOrigLine)
}

func (in *instrumenter) emitFuncReturn(
	sb *shadowBuilder,
	pf *parsedFileInfo,
	stmt []lexer.Token,
	origLine int,
	endOrigLine int,
) {
	if len(stmt) == 1 {
		sb.addLine("\t$__au3dap_e = @error", origLine)
		sb.addLine("\t$__au3dap_x = @extended", origLine)
		sb.addLine("\t__au3dap_Leave()", origLine)
		sb.addLine("\tReturn SetError($__au3dap_e, $__au3dap_x, 0)", origLine)
		return
	}

	exprText := in.rewriteTokensText(pf.source, stmt[1:], false)
	sb.addMultiline("\t$__au3dap_rv = "+exprText, origLine, endOrigLine)
	sb.addLine("\t$__au3dap_e = @error", origLine)
	sb.addLine("\t$__au3dap_x = @extended", origLine)
	sb.addLine("\t__au3dap_Leave()", origLine)
	sb.addLine("\tReturn SetError($__au3dap_e, $__au3dap_x, $__au3dap_rv)", origLine)
}

func (in *instrumenter) emitDirective(sb *shadowBuilder, pf *parsedFileInfo, stmt []lexer.Token, origLine int) {
	dir := stmt[0]
	if dir.Lower == "#include" {
		if shadowBase, rewritten := pf.includeMap[dir.Range.Start.Line]; rewritten {
			sb.addLine(`#include "`+shadowBase+`"`, origLine)
			return
		}
	}

	// Preserve full directive line text (important for free-text directives such as
	// #Region, #EndRegion, and #AutoIt3Wrapper_* where the lexer calls skipToEOL).
	startLine := dir.Range.Start.Line
	endLine := stmt[len(stmt)-1].Range.End.Line
	for ln := startLine; ln <= endLine; ln++ {
		sb.addLine(strings.TrimSpace(pf.doc.Lines.LineText(ln)), ln+1)
	}
}

// rewriteTokensText extracts the exact raw source slice covered by stmt and applies token-level
// rewrites for macros (@ScriptDir, @ScriptFullPath, @ScriptName, @ScriptLineNumber) and
// wrapped built-in calls (ConsoleWrite, ConsoleWriteError, ShellExecute, ShellExecuteWait,
// RunAs, RunAsWait).
func (in *instrumenter) rewriteTokensText(source string, stmt []lexer.Token, isFuncHeaderStmt bool) string {
	if len(stmt) == 0 {
		return ""
	}
	baseStart := stmt[0].Range.Start.Offset
	baseEnd := stmt[len(stmt)-1].Range.End.Offset
	if baseStart < 0 || baseEnd < baseStart || baseEnd > len(source) {
		return ""
	}

	funcNameTokIdx := -1
	if isFuncHeaderStmt {
		funcNameTokIdx = findFuncNameTokenIdx(stmt)
	}

	var b strings.Builder
	b.Grow(baseEnd - baseStart + 32)
	cursor := baseStart

	for i, tok := range stmt {
		repl, shouldReplace := in.tokenReplacement(stmt, i, funcNameTokIdx)
		if !shouldReplace {
			continue
		}
		if tok.Range.Start.Offset < cursor || tok.Range.End.Offset > baseEnd {
			continue
		}
		b.WriteString(source[cursor:tok.Range.Start.Offset])
		b.WriteString(repl)
		cursor = tok.Range.End.Offset
	}

	b.WriteString(source[cursor:baseEnd])
	return b.String()
}

func (in *instrumenter) tokenReplacement(stmt []lexer.Token, idx int, funcNameTokIdx int) (string, bool) {
	tok := stmt[idx]

	switch tok.Kind {
	case lexer.TokenMacro:
		switch tok.Lower {
		case "@scriptdir":
			return quoteAutoItString(in.entryDir), true
		case "@scriptfullpath":
			return quoteAutoItString(in.entryPath), true
		case "@scriptname":
			return quoteAutoItString(in.entryName), true
		case "@scriptlinenumber":
			return strconv.Itoa(tok.Range.Start.Line + 1), true
		}

	case lexer.TokenIdent:
		if idx == funcNameTokIdx {
			return "", false
		}
		// Never rewrite member accesses such as `$obj.ConsoleWrite(...)` or `$obj.ShellExecute(...)`.
		if idx > 0 && stmt[idx-1].Kind == lexer.TokenDot {
			return "", false
		}
		// Only rewrite direct calls `Name(...)`.
		if idx+1 >= len(stmt) || stmt[idx+1].Kind != lexer.TokenLParen {
			return "", false
		}
		switch tok.Lower {
		case "consolewrite":
			return "__au3dap_ConsoleWrite", true
		case "consolewriteerror":
			return "__au3dap_ConsoleWriteError", true
		case "shellexecute":
			if in.opts.FollowElevation {
				return "__au3dap_ShellExecute", true
			}
		case "shellexecutewait":
			if in.opts.FollowElevation {
				return "__au3dap_ShellExecuteWait", true
			}
		case "runas":
			if in.opts.FollowElevation {
				return "__au3dap_RunAs", true
			}
		case "runaswait":
			if in.opts.FollowElevation {
				return "__au3dap_RunAsWait", true
			}
		}
	}

	return "", false
}

func splitStatements(tokens []lexer.Token) [][]lexer.Token {
	var stmts [][]lexer.Token
	start := 0
	for i, tok := range tokens {
		if tok.Kind == lexer.TokenNewline || tok.Kind == lexer.TokenEOF {
			if start < i {
				stmts = append(stmts, tokens[start:i])
			}
			start = i + 1
		}
	}
	return stmts
}

func isLeadingHeaderDirective(stmt []lexer.Token) bool {
	if len(stmt) == 0 || stmt[0].Kind != lexer.TokenDirective {
		return false
	}
	// Stop before `#include`, `#Region`, and `#EndRegion` so runtime initializes
	// before any included file executes and never splits a #Region block.
	switch stmt[0].Lower {
	case "#include", "#region", "#endregion":
		return false
	default:
		return true
	}
}

func isFuncHeader(stmt []lexer.Token) bool {
	if len(stmt) < 2 || stmt[0].Kind != lexer.TokenIdent {
		return false
	}
	if stmt[0].Lower == "func" {
		return true
	}
	if stmt[0].Lower == "volatile" && stmt[1].Kind == lexer.TokenIdent && stmt[1].Lower == "func" {
		return true
	}
	return false
}

func findFuncNameTokenIdx(stmt []lexer.Token) int {
	if len(stmt) < 2 || stmt[0].Kind != lexer.TokenIdent {
		return -1
	}
	if stmt[0].Lower == "volatile" && stmt[1].Kind == lexer.TokenIdent && stmt[1].Lower == "func" {
		if len(stmt) >= 3 && stmt[2].Kind == lexer.TokenIdent {
			return 2
		}
		return -1
	}
	if stmt[0].Lower == "func" {
		if stmt[1].Kind == lexer.TokenIdent && stmt[1].Lower == "volatile" {
			if len(stmt) >= 3 && stmt[2].Kind == lexer.TokenIdent {
				return 2
			}
			return -1
		}
		if stmt[1].Kind == lexer.TokenIdent {
			return 1
		}
	}
	return -1
}

func extractFuncName(stmt []lexer.Token) (string, string) {
	idx := findFuncNameTokenIdx(stmt)
	if idx < 0 {
		return "<anonymous>", "<anonymous>"
	}
	return stmt[idx].Text, stmt[idx].Lower
}

func findTopLevelThen(stmt []lexer.Token) int {
	parenDepth := 0
	bracketDepth := 0
	for i := 1; i < len(stmt); i++ {
		switch stmt[i].Kind {
		case lexer.TokenLParen:
			parenDepth++
		case lexer.TokenRParen:
			if parenDepth > 0 {
				parenDepth--
			}
		case lexer.TokenLBracket:
			bracketDepth++
		case lexer.TokenRBracket:
			if bracketDepth > 0 {
				bracketDepth--
			}
		case lexer.TokenIdent:
			if parenDepth == 0 && bracketDepth == 0 && stmt[i].Lower == "then" {
				return i
			}
		}
	}
	return -1
}

func popBlock(stack *[]blockState, kind string) {
	s := *stack
	for i, v := range slices.Backward(s) {
		if v.kind == kind {
			*stack = s[:i]
			return
		}
	}
}

func popStringBlock(stack *[]string, kind string) {
	s := *stack
	for i, v := range slices.Backward(s) {
		if v == kind {
			*stack = s[:i]
			return
		}
	}
}

func isTopLevelKeptStatement(stmt []lexer.Token) bool {
	if len(stmt) == 0 || stmt[0].Kind != lexer.TokenIdent {
		return false
	}
	switch stmt[0].Lower {
	case "global", "local", "static", "dim", "const", "enum":
		return true
	case "opt", "autoitsetoption":
		return len(stmt) >= 2 && stmt[1].Kind == lexer.TokenLParen
	default:
		return false
	}
}

func shouldSkipTopLevelStatement(stmt []lexer.Token, skipBlockStack *[]string) bool {
	if len(stmt) == 0 {
		return true
	}
	first := stmt[0]
	if len(*skipBlockStack) > 0 {
		if first.Kind == lexer.TokenIdent {
			switch first.Lower {
			case "if":
				if findTopLevelThen(stmt) == len(stmt)-1 {
					*skipBlockStack = append(*skipBlockStack, "if")
				}
			case "for":
				*skipBlockStack = append(*skipBlockStack, "for")
			case "while":
				*skipBlockStack = append(*skipBlockStack, "while")
			case "do":
				*skipBlockStack = append(*skipBlockStack, "do")
			case "switch":
				*skipBlockStack = append(*skipBlockStack, "switch")
			case "select":
				*skipBlockStack = append(*skipBlockStack, "select")
			case "with":
				*skipBlockStack = append(*skipBlockStack, "with")
			case "endif":
				popStringBlock(skipBlockStack, "if")
			case "next":
				popStringBlock(skipBlockStack, "for")
			case "wend":
				popStringBlock(skipBlockStack, "while")
			case "until":
				popStringBlock(skipBlockStack, "do")
			case "endswitch":
				popStringBlock(skipBlockStack, "switch")
			case "endselect":
				popStringBlock(skipBlockStack, "select")
			case "endwith":
				popStringBlock(skipBlockStack, "with")
			}
		}
		return true
	}

	if isTopLevelKeptStatement(stmt) {
		return false
	}

	if first.Kind == lexer.TokenIdent {
		switch first.Lower {
		case "if":
			if findTopLevelThen(stmt) == len(stmt)-1 {
				*skipBlockStack = append(*skipBlockStack, "if")
			}
		case "for":
			*skipBlockStack = append(*skipBlockStack, "for")
		case "while":
			*skipBlockStack = append(*skipBlockStack, "while")
		case "do":
			*skipBlockStack = append(*skipBlockStack, "do")
		case "switch":
			*skipBlockStack = append(*skipBlockStack, "switch")
		case "select":
			*skipBlockStack = append(*skipBlockStack, "select")
		case "with":
			*skipBlockStack = append(*skipBlockStack, "with")
		}
	}
	return true
}

func isUnderDir(filePath, dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	cf := workspace.CanonicalPath(filePath)
	cd := strings.TrimRight(workspace.CanonicalPath(dir), "/")
	if cd == "" {
		return false
	}
	return cf == cd || strings.HasPrefix(cf, cd+"/")
}

func sanitizeShadowBase(base string) string {
	if base == "" {
		return "script.au3"
	}
	var b strings.Builder
	b.Grow(len(base))
	for i := 0; i < len(base); i++ {
		c := base[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	res := b.String()
	if res == "" || res == "." || res == ".." {
		res = "script.au3"
	}
	if !strings.HasSuffix(strings.ToLower(res), ".au3") {
		res += ".au3"
	}
	return res
}

func quoteAutoItString(s string) string {
	if !strings.ContainsAny(s, "\"\r\n") {
		return `"` + s + `"`
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			b.WriteString(`""`)
		case '\r':
			b.WriteString(`" & @CR & "`)
		case '\n':
			b.WriteString(`" & @LF & "`)
		default:
			b.WriteByte(s[i])
		}
	}
	b.WriteByte('"')
	return b.String()
}

func chunkPipeSeparated(items []string, maxLen int) []string {
	if len(items) == 0 {
		return nil
	}
	var chunks []string
	var cur strings.Builder
	for _, item := range items {
		if item == "" {
			continue
		}
		if cur.Len() > 0 && cur.Len()+1+len(item) > maxLen {
			chunks = append(chunks, cur.String())
			cur.Reset()
		}
		if cur.Len() > 0 {
			cur.WriteByte('|')
		}
		cur.WriteString(item)
	}
	if cur.Len() > 0 {
		chunks = append(chunks, cur.String())
	}
	return chunks
}

func readSourceFile(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	// Transparently decode UTF-16LE / UTF-16BE AutoIt scripts if present.
	if len(raw) >= 2 {
		if raw[0] == 0xFF && raw[1] == 0xFE {
			return decodeUTF16(raw[2:], binary.LittleEndian), nil
		}
		if raw[0] == 0xFE && raw[1] == 0xFF {
			return decodeUTF16(raw[2:], binary.BigEndian), nil
		}
	}
	return string(raw), nil
}

func decodeUTF16(b []byte, order binary.ByteOrder) string {
	n := len(b) / 2
	u16 := make([]uint16, n)
	for i := range n {
		u16[i] = order.Uint16(b[i*2 : i*2+2])
	}
	return string(utf16.Decode(u16))
}

func writeUTF8BOMFile(path string, content string) error {
	var buf bytes.Buffer
	buf.Grow(len(utf8BOMBytes) + len(content))
	buf.WriteString(utf8BOMBytes)
	buf.WriteString(content)
	return os.WriteFile(path, buf.Bytes(), 0o644)
}

// sortedFileIDs returns sorted file IDs for deterministic iteration if needed.
func (p *InstrumentPlan) sortedFileIDs() []int {
	if p == nil || len(p.Files) == 0 {
		return nil
	}
	return slices.Sorted(maps.Keys(p.Files))
}
