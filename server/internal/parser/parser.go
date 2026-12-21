package parser

import (
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/lexer"
)

// Parse lexes and parses an AutoIt3 source string into a fault-tolerant Document AST.
// It never panics, even on malformed or partially typed source files.
func Parse(uri, source string) *Document {
	lexRes := lexer.Lex(source)

	doc := &Document{
		URI:      uri,
		Lines:    lexRes.Lines,
		Tokens:   lexRes.Tokens,
		Comments: lexRes.Comments,
	}

	for _, err := range lexRes.Errors {
		doc.SyntaxErrors = append(doc.SyntaxErrors, ParseError{
			Message: err.Message,
			Range:   err.Range,
		})
	}

	for _, cb := range lexRes.CommentBlocks {
		if cb.EndLine > cb.StartLine {
			doc.FoldBlocks = append(doc.FoldBlocks, FoldBlock{
				StartLine: cb.StartLine,
				EndLine:   cb.EndLine,
				Kind:      "comment",
			})
		}
	}

	p := &parserState{
		doc:            doc,
		source:         source,
		codeLines:      collectCodeLines(lexRes.Tokens),
		commentsByEnd:  indexCommentsByEndLine(lexRes.Comments),
		globalDeclared: make(map[string]bool),
		funcDeclared:   make(map[string]map[string]bool),
	}

	p.parseAll()
	return doc
}

type blockEntry struct {
	kind      string // "if", "for", "while", "do", "switch", "select", "with"
	startLine int
	startPos  lexer.Range
}

type regionEntry struct {
	name      string
	startLine int
	startPos  lexer.Range
}

type parserState struct {
	doc    *Document
	source string

	codeLines     map[int]bool
	commentsByEnd map[int][]lexer.Token

	currentFunc    *FuncDecl
	blockStack     []blockEntry
	regionStack    []regionEntry
	globalDeclared map[string]bool
	funcDeclared   map[string]map[string]bool
}

func collectCodeLines(tokens []lexer.Token) map[int]bool {
	lines := make(map[int]bool)
	for _, tok := range tokens {
		if tok.Kind == lexer.TokenNewline || tok.Kind == lexer.TokenEOF {
			continue
		}
		lines[tok.Range.Start.Line] = true
		lines[tok.Range.End.Line] = true
	}
	return lines
}

func indexCommentsByEndLine(comments []lexer.Token) map[int][]lexer.Token {
	m := make(map[int][]lexer.Token, len(comments))
	for _, c := range comments {
		m[c.Range.End.Line] = append(m[c.Range.End.Line], c)
	}
	return m
}

func (p *parserState) currentFuncLower() string {
	if p.currentFunc != nil {
		return p.currentFunc.LowerName
	}
	return ""
}

func (p *parserState) markDeclared(lowerName string, scope VarScope, funcLower string) {
	if scope == ScopeGlobal || scope == ScopeImplicitGlobal || funcLower == "" {
		p.globalDeclared[lowerName] = true
		return
	}
	if p.funcDeclared[funcLower] == nil {
		p.funcDeclared[funcLower] = make(map[string]bool)
	}
	p.funcDeclared[funcLower][lowerName] = true
}

func (p *parserState) isDeclaredInCurrentScope(lowerName string) bool {
	if p.currentFunc != nil {
		if fm := p.funcDeclared[p.currentFunc.LowerName]; fm != nil && fm[lowerName] {
			return true
		}
		return p.globalDeclared[lowerName]
	}
	return p.globalDeclared[lowerName]
}

func (p *parserState) addError(msg string, r lexer.Range) {
	p.doc.SyntaxErrors = append(p.doc.SyntaxErrors, ParseError{
		Message: msg,
		Range:   r,
	})
}

func (p *parserState) parseAll() {
	tokens := p.doc.Tokens
	stmtStart := 0
	for i := 0; i < len(tokens); i++ {
		if tokens[i].Kind == lexer.TokenNewline || tokens[i].Kind == lexer.TokenEOF {
			if stmtStart < i {
				p.parseStatement(tokens[stmtStart:i])
			}
			stmtStart = i + 1
		}
	}

	// Close any unclosed structures gracefully at EOF.
	eofPos := p.eofPosition()
	lastLine := p.doc.Lines.LineCount() - 1
	if lastLine < 0 {
		lastLine = 0
	}

	for i := len(p.blockStack) - 1; i >= 0; i-- {
		blk := p.blockStack[i]
		p.addError("unclosed "+displayBlockName(blk.kind)+" block", blk.startPos)
	}
	p.blockStack = nil

	if p.currentFunc != nil {
		p.addError("unclosed Func block", p.currentFunc.SelectionRange)
		p.currentFunc.EndLine = lastLine
		p.currentFunc.Range.End = eofPos
		if p.currentFunc.EndLine > p.currentFunc.Range.Start.Line {
			p.doc.FoldBlocks = append(p.doc.FoldBlocks, FoldBlock{
				StartLine: p.currentFunc.Range.Start.Line,
				EndLine:   p.currentFunc.EndLine,
				Kind:      "",
			})
		}
		p.doc.Functions = append(p.doc.Functions, *p.currentFunc)
		p.currentFunc = nil
	}

	for i := len(p.regionStack) - 1; i >= 0; i-- {
		reg := p.regionStack[i]
		p.addError("unclosed #Region", reg.startPos)
	}
	p.regionStack = nil

	sort.SliceStable(p.doc.FoldBlocks, func(i, j int) bool {
		if p.doc.FoldBlocks[i].StartLine != p.doc.FoldBlocks[j].StartLine {
			return p.doc.FoldBlocks[i].StartLine < p.doc.FoldBlocks[j].StartLine
		}
		return p.doc.FoldBlocks[i].EndLine < p.doc.FoldBlocks[j].EndLine
	})
}

func (p *parserState) eofPosition() lexer.Position {
	if n := len(p.doc.Tokens); n > 0 {
		return p.doc.Tokens[n-1].Range.End
	}
	return lexer.Position{}
}

func (p *parserState) parseStatement(stmt []lexer.Token) {
	if len(stmt) == 0 {
		return
	}

	first := stmt[0]

	// 1. Preprocessor / wrapper directives.
	if first.Kind == lexer.TokenDirective {
		p.parseDirective(stmt)
		return
	}

	// 2. Keyword-led statements.
	if first.Kind == lexer.TokenIdent {
		switch first.Lower {
		case "volatile":
			if len(stmt) >= 2 && stmt[1].Kind == lexer.TokenIdent && stmt[1].Lower == "func" {
				p.parseFuncDecl(stmt, true, 2)
				return
			}
		case "func":
			if len(stmt) >= 2 && stmt[1].Kind == lexer.TokenIdent && stmt[1].Lower == "volatile" {
				p.parseFuncDecl(stmt, true, 2)
				return
			}
			p.parseFuncDecl(stmt, false, 1)
			return
		case "endfunc":
			p.parseEndFunc(stmt)
			return
		case "global", "local", "static", "dim", "const", "enum":
			p.parseVarDecl(stmt)
			return
		case "if":
			p.parseIfStmt(stmt)
			return
		case "elseif":
			p.scanExpression(stmt[1:])
			return
		case "else":
			if len(stmt) > 1 {
				p.scanExpression(stmt[1:])
			}
			return
		case "endif":
			p.closeBlock("if", first.Range)
			return
		case "for":
			p.parseForStmt(stmt)
			return
		case "next":
			p.closeBlock("for", first.Range)
			return
		case "while":
			p.pushBlock("while", first.Range)
			p.scanExpression(stmt[1:])
			return
		case "wend":
			p.closeBlock("while", first.Range)
			return
		case "do":
			p.pushBlock("do", first.Range)
			if len(stmt) > 1 {
				p.scanExpression(stmt[1:])
			}
			return
		case "until":
			p.closeBlock("do", first.Range)
			p.scanExpression(stmt[1:])
			return
		case "switch":
			p.pushBlock("switch", first.Range)
			p.scanExpression(stmt[1:])
			return
		case "endswitch":
			p.closeBlock("switch", first.Range)
			return
		case "select":
			p.pushBlock("select", first.Range)
			return
		case "endselect":
			p.closeBlock("select", first.Range)
			return
		case "with":
			p.pushBlock("with", first.Range)
			p.scanExpression(stmt[1:])
			return
		case "endwith":
			p.closeBlock("with", first.Range)
			return
		case "case", "return", "exit", "continueloop", "exitloop", "redim":
			p.scanExpression(stmt[1:])
			return
		}
	}

	// 3. Bare variable assignment (`$var = expr`) — implicit declaration if undeclared in scope.
	if first.Kind == lexer.TokenVariable && len(first.Text) > 1 && len(stmt) >= 2 && stmt[1].Kind == lexer.TokenAssign {
		p.parseBareAssign(stmt)
		return
	}

	// 4. General expression statement (calls, assignments to array/map elements, compound assigns, etc.).
	p.scanExpression(stmt)
}

func (p *parserState) parseDirective(stmt []lexer.Token) {
	dir := stmt[0]
	switch dir.Lower {
	case "#include":
		if len(stmt) < 2 {
			return
		}
		target := stmt[1]
		if target.Kind != lexer.TokenIncludePath && target.Kind != lexer.TokenString {
			return
		}
		raw := target.Text
		if len(raw) == 0 {
			return
		}
		open := raw[0]
		isLib := open == '<'
		closeDelim := open
		if isLib {
			closeDelim = '>'
		}

		inner := raw[1:]
		pathStart := lexer.Position{
			Line:      target.Range.Start.Line,
			Character: target.Range.Start.Character + 1,
			Offset:    target.Range.Start.Offset + 1,
		}
		pathEnd := target.Range.End
		if len(raw) >= 2 && raw[len(raw)-1] == closeDelim {
			inner = raw[1 : len(raw)-1]
			pathEnd = lexer.Position{
				Line:      target.Range.End.Line,
				Character: target.Range.End.Character - 1,
				Offset:    target.Range.End.Offset - 1,
			}
		}

		p.doc.Includes = append(p.doc.Includes, IncludeStmt{
			Path:      cleanIncludePath(inner),
			RawPath:   raw,
			IsLibrary: isLib,
			Range:     lexer.Range{Start: dir.Range.Start, End: target.Range.End},
			PathRange: lexer.Range{Start: pathStart, End: pathEnd},
		})

	case "#include-once":
		p.doc.HasIncludeOnce = true

	case "#region":
		line := dir.Range.Start.Line
		lineText := p.doc.Lines.LineText(line)
		name := extractDirectiveRest(lineText, dir.Text)
		p.regionStack = append(p.regionStack, regionEntry{
			name:      name,
			startLine: line,
			startPos:  dir.Range,
		})

	case "#endregion":
		endLine := dir.Range.Start.Line
		if len(p.regionStack) == 0 {
			p.addError("unmatched #EndRegion", dir.Range)
			return
		}
		reg := p.regionStack[len(p.regionStack)-1]
		p.regionStack = p.regionStack[:len(p.regionStack)-1]
		p.doc.Regions = append(p.doc.Regions, RegionBlock{
			Name:      reg.name,
			StartLine: reg.startLine,
			EndLine:   endLine,
		})
		if endLine > reg.startLine {
			p.doc.FoldBlocks = append(p.doc.FoldBlocks, FoldBlock{
				StartLine: reg.startLine,
				EndLine:   endLine,
				Kind:      "region",
			})
		}

	case "#autoit3wrapper_au3check_parameters":
		lineText := p.doc.Lines.LineText(dir.Range.Start.Line)
		if eqIdx := strings.IndexByte(lineText, '='); eqIdx >= 0 {
			val := lineText[eqIdx+1:]
			// Last directive wins, matching AutoIt3Wrapper/AU3Check behavior.
			p.doc.AU3CheckParams = parseAU3CheckParams(val)
		}

	default:
		// Scan trailing tokens for directives like #forcedef / #forceref / #OnAutoItStartRegister.
		if len(stmt) > 1 {
			p.scanExpression(stmt[1:])
		}
	}
}

func extractDirectiveRest(lineText, directiveText string) string {
	lowerLine := strings.ToLower(lineText)
	lowerDir := strings.ToLower(directiveText)
	idx := strings.Index(lowerLine, lowerDir)
	if idx < 0 {
		return ""
	}
	return strings.TrimSpace(lineText[idx+len(directiveText):])
}

func cleanIncludePath(rawInner string) string {
	s := strings.TrimSpace(rawInner)
	if s == "" {
		return ""
	}
	isUNC := strings.HasPrefix(s, `\\`) || strings.HasPrefix(s, `//`)
	normalized := strings.ReplaceAll(s, `\`, `/`)
	cleaned := path.Clean(normalized)
	if isUNC && !strings.HasPrefix(cleaned, "//") {
		if strings.HasPrefix(cleaned, "/") {
			cleaned = "/" + cleaned
		} else {
			cleaned = "//" + cleaned
		}
	}
	return cleaned
}

// parseAU3CheckParams extracts supported AU3Check parameters (-q, -d, -w <n>, -w- <n>),
// ignoring -v verbosity flags to keep AU3Check output parseable.
func parseAU3CheckParams(raw string) []string {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return nil
	}
	var out []string
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		switch {
		case f == "-q" || f == "-d":
			out = append(out, f)
		case f == "-w" || f == "-w-":
			if i+1 < len(fields) && isAllDigits(fields[i+1]) {
				out = append(out, f, fields[i+1])
				i++
			}
		case strings.HasPrefix(f, "-w-") && len(f) > 3 && isAllDigits(f[3:]):
			out = append(out, "-w-", f[3:])
		case strings.HasPrefix(f, "-w") && !strings.HasPrefix(f, "-w-") && len(f) > 2 && isAllDigits(f[2:]):
			out = append(out, "-w", f[2:])
		case f == "-v":
			// Skip verbosity level argument if present.
			if i+1 < len(fields) && isAllDigits(fields[i+1]) {
				i++
			}
		}
	}
	return out
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func (p *parserState) parseFuncDecl(stmt []lexer.Token, volatile bool, nameIdx int) {
	// If a previous Func was never closed, close it gracefully before starting the new one.
	if p.currentFunc != nil {
		p.addError("unclosed Func block", p.currentFunc.SelectionRange)
		prevEndLine := stmt[0].Range.Start.Line - 1
		if prevEndLine < p.currentFunc.Range.Start.Line {
			prevEndLine = p.currentFunc.Range.Start.Line
		}
		p.currentFunc.EndLine = prevEndLine
		p.currentFunc.Range.End = lexer.Position{
			Line:      prevEndLine,
			Character: p.doc.Lines.LineUTF16Len(prevEndLine),
			Offset:    p.doc.Lines.LineEndOffset(prevEndLine),
		}
		if p.currentFunc.EndLine > p.currentFunc.Range.Start.Line {
			p.doc.FoldBlocks = append(p.doc.FoldBlocks, FoldBlock{
				StartLine: p.currentFunc.Range.Start.Line,
				EndLine:   p.currentFunc.EndLine,
				Kind:      "",
			})
		}
		p.doc.Functions = append(p.doc.Functions, *p.currentFunc)
		p.currentFunc = nil
		p.flushUnclosedBlocks()
	}

	if nameIdx >= len(stmt) || stmt[nameIdx].Kind != lexer.TokenIdent {
		p.addError("expected function name after Func", stmt[0].Range)
		return
	}

	nameTok := stmt[nameIdx]
	headerEnd := stmt[len(stmt)-1].Range.End
	fn := &FuncDecl{
		Name:           nameTok.Text,
		LowerName:      nameTok.Lower,
		Volatile:       volatile,
		DocComment:     p.extractDocComment(stmt[0].Range.Start.Line),
		Range:          lexer.Range{Start: stmt[0].Range.Start, End: headerEnd},
		SelectionRange: nameTok.Range,
		BodyStartLine:  headerEnd.Line + 1,
		EndLine:        headerEnd.Line,
	}

	p.currentFunc = fn

	// Parse parameter list between '(' and matching ')'.
	lparenIdx := nameIdx + 1
	if lparenIdx < len(stmt) && stmt[lparenIdx].Kind == lexer.TokenLParen {
		rparenIdx := findMatchingRParen(stmt, lparenIdx)
		var paramTokens []lexer.Token
		if rparenIdx > lparenIdx {
			paramTokens = stmt[lparenIdx+1 : rparenIdx]
		} else {
			// Unclosed '(' in half-typed function header — still parse parameters so far!
			paramTokens = stmt[lparenIdx+1:]
		}

		for _, seg := range splitTopLevelCommas(paramTokens) {
			param, defaultExpr, ok := p.parseParamSegment(seg)
			if !ok {
				continue
			}
			fn.Params = append(fn.Params, param)
			p.doc.Variables = append(p.doc.Variables, VarDecl{
				Name:           param.Name,
				LowerName:      param.LowerName,
				Scope:          ScopeParam,
				IsConst:        param.Const,
				FuncName:       fn.LowerName,
				Range:          param.Range,
				SelectionRange: param.SelectionRange,
			})
			p.markDeclared(param.LowerName, ScopeParam, fn.LowerName)
			if len(defaultExpr) > 0 {
				p.scanExpression(defaultExpr)
			}
		}
	}
}

func (p *parserState) parseParamSegment(seg []lexer.Token) (ParamDecl, []lexer.Token, bool) {
	if len(seg) == 0 {
		return ParamDecl{}, nil, false
	}

	var byRef, isConst bool
	idx := 0
modLoop:
	for idx < len(seg) && seg[idx].Kind == lexer.TokenIdent {
		switch seg[idx].Lower {
		case "byref":
			byRef = true
			idx++
		case "const":
			isConst = true
			idx++
		default:
			break modLoop
		}
	}

	if idx >= len(seg) || seg[idx].Kind != lexer.TokenVariable || len(seg[idx].Text) <= 1 {
		return ParamDecl{}, nil, false
	}

	varTok := seg[idx]
	param := ParamDecl{
		Name:           varTok.Text,
		LowerName:      varTok.Lower,
		ByRef:          byRef,
		Const:          isConst,
		Range:          lexer.Range{Start: seg[0].Range.Start, End: seg[len(seg)-1].Range.End},
		SelectionRange: varTok.Range,
	}

	var defaultExpr []lexer.Token
	if idx+1 < len(seg) && seg[idx+1].Kind == lexer.TokenAssign {
		param.HasDefault = true
		if idx+2 < len(seg) {
			defaultExpr = seg[idx+2:]
			startOff := defaultExpr[0].Range.Start.Offset
			endOff := defaultExpr[len(defaultExpr)-1].Range.End.Offset
			if startOff >= 0 && endOff >= startOff && endOff <= len(p.source) {
				param.DefaultText = strings.TrimSpace(p.source[startOff:endOff])
			}
		}
	}

	return param, defaultExpr, true
}

func (p *parserState) parseEndFunc(stmt []lexer.Token) {
	if p.currentFunc == nil {
		p.addError("unexpected EndFunc without matching Func", stmt[0].Range)
		return
	}

	p.flushUnclosedBlocks()

	endLine := stmt[0].Range.Start.Line
	p.currentFunc.EndLine = endLine
	p.currentFunc.Range.End = stmt[len(stmt)-1].Range.End
	if endLine > p.currentFunc.Range.Start.Line {
		p.doc.FoldBlocks = append(p.doc.FoldBlocks, FoldBlock{
			StartLine: p.currentFunc.Range.Start.Line,
			EndLine:   endLine,
			Kind:      "",
		})
	}
	p.doc.Functions = append(p.doc.Functions, *p.currentFunc)
	p.currentFunc = nil
}

func (p *parserState) flushUnclosedBlocks() {
	for i := len(p.blockStack) - 1; i >= 0; i-- {
		blk := p.blockStack[i]
		p.addError("unclosed "+displayBlockName(blk.kind)+" block", blk.startPos)
	}
	p.blockStack = nil
}

// extractDocComment collects contiguous full-line `;` comments (or a `#cs...#ce` block)
// immediately preceding funcStartLine, stopping at any blank line or code line.
func (p *parserState) extractDocComment(funcStartLine int) string {
	targetLine := funcStartLine - 1
	if targetLine < 0 {
		return ""
	}

	// Check for an immediately preceding `#cs ... #ce` block comment.
	if cs := p.commentsByEnd[targetLine]; len(cs) == 1 && !p.codeLines[targetLine] {
		c := cs[0]
		if c.Range.Start.Line < c.Range.End.Line {
			return cleanBlockDocComment(c.Text)
		}
	}

	var rawLines []string
	for line := targetLine; line >= 0; line-- {
		if p.codeLines[line] {
			break
		}
		cs := p.commentsByEnd[line]
		if len(cs) != 1 || cs[0].Range.Start.Line != line {
			break
		}
		text := cs[0].Text
		if !strings.HasPrefix(text, ";") {
			break
		}
		cleaned := strings.TrimPrefix(text, ";")
		cleaned = strings.TrimPrefix(cleaned, " ")
		rawLines = append(rawLines, cleaned)
	}

	if len(rawLines) == 0 {
		return ""
	}
	// Reverse to restore top-to-bottom source order.
	for i, j := 0, len(rawLines)-1; i < j; i, j = i+1, j-1 {
		rawLines[i], rawLines[j] = rawLines[j], rawLines[i]
	}
	return strings.Join(rawLines, "\n")
}

func cleanBlockDocComment(text string) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if len(lines) <= 2 {
		return ""
	}
	return strings.TrimSpace(strings.Join(lines[1:len(lines)-1], "\n"))
}

func (p *parserState) parseVarDecl(stmt []lexer.Token) {
	var (
		keywords  []string
		hasGlobal bool
		hasLocal  bool
		hasConst  bool
		hasEnum   bool
	)

	idx := 0
kwLoop:
	for idx < len(stmt) && stmt[idx].Kind == lexer.TokenIdent {
		switch stmt[idx].Lower {
		case "global":
			hasGlobal = true
			keywords = append(keywords, stmt[idx].Text)
			idx++
		case "local":
			hasLocal = true
			keywords = append(keywords, stmt[idx].Text)
			idx++
		case "static", "dim":
			keywords = append(keywords, stmt[idx].Text)
			idx++
		case "const":
			hasConst = true
			keywords = append(keywords, stmt[idx].Text)
			idx++
		case "enum":
			hasEnum = true
			keywords = append(keywords, stmt[idx].Text)
			idx++
		default:
			break kwLoop
		}
	}

	// Handle `Enum Step *2 $a, $b` / `Enum Step +10 $a, $b` / `Enum Step -1 $a`.
	if hasEnum && idx < len(stmt) && stmt[idx].Kind == lexer.TokenIdent && stmt[idx].Lower == "step" {
		idx++ // consume `Step`
		for idx < len(stmt) && stmt[idx].Kind != lexer.TokenVariable {
			idx++
		}
	}

	if idx >= len(stmt) {
		return
	}

	var scope VarScope
	switch {
	case hasGlobal:
		scope = ScopeGlobal
	case hasLocal:
		scope = ScopeLocal
	default:
		if p.currentFunc != nil {
			scope = ScopeLocal
		} else {
			scope = ScopeGlobal
		}
	}

	funcLower := p.currentFuncLower()
	if scope == ScopeGlobal {
		funcLower = ""
	}

	segments := splitTopLevelCommas(stmt[idx:])
	for _, seg := range segments {
		if len(seg) == 0 {
			continue
		}
		if seg[0].Kind != lexer.TokenVariable || len(seg[0].Text) <= 1 {
			// Malformed segment — still scan expressions for references.
			p.scanExpression(seg)
			continue
		}

		varTok := seg[0]
		// Empty brackets `$m[]` with no `= [...]` initializer denotes an AutoIt3 Map.
		isMap := len(seg) == 3 && seg[1].Kind == lexer.TokenLBracket && seg[2].Kind == lexer.TokenRBracket

		kwCopy := make([]string, len(keywords))
		copy(kwCopy, keywords)

		p.doc.Variables = append(p.doc.Variables, VarDecl{
			Name:           varTok.Text,
			LowerName:      varTok.Lower,
			Scope:          scope,
			Keywords:       kwCopy,
			IsConst:        hasConst,
			IsEnum:         hasEnum,
			IsMap:          isMap,
			FuncName:       funcLower,
			Range:          lexer.Range{Start: varTok.Range.Start, End: seg[len(seg)-1].Range.End},
			SelectionRange: varTok.Range,
		})
		p.markDeclared(varTok.Lower, scope, funcLower)

		// Scan dimensions and/or initializer expressions (after the declared variable token).
		if len(seg) > 1 {
			p.scanExpression(seg[1:])
		}
	}
}

func (p *parserState) parseBareAssign(stmt []lexer.Token) {
	varTok := stmt[0]
	funcLower := p.currentFuncLower()

	if p.isDeclaredInCurrentScope(varTok.Lower) {
		p.doc.References = append(p.doc.References, SymbolRef{
			Name:      varTok.Text,
			LowerName: varTok.Lower,
			Kind:      RefVariable,
			FuncName:  funcLower,
			Range:     varTok.Range,
		})
	} else {
		scope := ScopeImplicitGlobal
		declFunc := ""
		if p.currentFunc != nil {
			scope = ScopeImplicitLocal
			declFunc = funcLower
		}
		p.doc.Variables = append(p.doc.Variables, VarDecl{
			Name:           varTok.Text,
			LowerName:      varTok.Lower,
			Scope:          scope,
			FuncName:       declFunc,
			Range:          lexer.Range{Start: varTok.Range.Start, End: stmt[len(stmt)-1].Range.End},
			SelectionRange: varTok.Range,
		})
		p.markDeclared(varTok.Lower, scope, declFunc)
	}

	if len(stmt) > 2 {
		p.scanExpression(stmt[2:])
	}
}

func (p *parserState) parseIfStmt(stmt []lexer.Token) {
	// Locate top-level `Then` keyword (parenDepth == 0 && bracketDepth == 0).
	thenIdx := -1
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
				thenIdx = i
			}
		}
		if thenIdx >= 0 {
			break
		}
	}

	if thenIdx < 0 {
		// Incomplete/half-typed `If <cond>` without `Then`: scan condition without corrupting block stack.
		p.scanExpression(stmt[1:])
		return
	}

	// Scan condition expression between `If` and `Then`.
	p.scanExpression(stmt[1:thenIdx])

	if thenIdx == len(stmt)-1 {
		// Multi-line `If <cond> Then`: expects a matching `EndIf`.
		p.pushBlock("if", stmt[0].Range)
		return
	}

	// Single-line `If <cond> Then <stmt>`: does NOT push onto blockStack.
	p.parseStatement(stmt[thenIdx+1:])
}

func (p *parserState) parseForStmt(stmt []lexer.Token) {
	p.pushBlock("for", stmt[0].Range)
	if len(stmt) < 2 {
		return
	}

	// AutoIt3 `For $i = ... To ...` and `For $item In $col` implicitly declare the loop variable in local scope.
	if stmt[1].Kind == lexer.TokenVariable && len(stmt[1].Text) > 1 {
		varTok := stmt[1]
		funcLower := p.currentFuncLower()
		if p.isDeclaredInCurrentScope(varTok.Lower) {
			p.doc.References = append(p.doc.References, SymbolRef{
				Name:      varTok.Text,
				LowerName: varTok.Lower,
				Kind:      RefVariable,
				FuncName:  funcLower,
				Range:     varTok.Range,
			})
		} else {
			scope := ScopeImplicitGlobal
			declFunc := ""
			if p.currentFunc != nil {
				scope = ScopeLocal
				declFunc = funcLower
			}
			p.doc.Variables = append(p.doc.Variables, VarDecl{
				Name:           varTok.Text,
				LowerName:      varTok.Lower,
				Scope:          scope,
				Keywords:       []string{"For"},
				FuncName:       declFunc,
				Range:          varTok.Range,
				SelectionRange: varTok.Range,
			})
			p.markDeclared(varTok.Lower, scope, declFunc)
		}
		p.scanExpression(stmt[2:])
		return
	}

	p.scanExpression(stmt[1:])
}

func (p *parserState) pushBlock(kind string, r lexer.Range) {
	p.blockStack = append(p.blockStack, blockEntry{
		kind:      kind,
		startLine: r.Start.Line,
		startPos:  r,
	})
}

func (p *parserState) closeBlock(kind string, closeRange lexer.Range) {
	// Search from top of blockStack for a matching opener.
	matchIdx := -1
	for i := len(p.blockStack) - 1; i >= 0; i-- {
		if p.blockStack[i].kind == kind {
			matchIdx = i
			break
		}
	}

	if matchIdx < 0 {
		p.addError("unexpected "+displayCloserName(kind)+" without matching "+displayBlockName(kind), closeRange)
		return
	}

	// Report any unclosed inner blocks above the matched opener.
	for i := len(p.blockStack) - 1; i > matchIdx; i-- {
		blk := p.blockStack[i]
		p.addError("unclosed "+displayBlockName(blk.kind)+" block", blk.startPos)
	}

	opener := p.blockStack[matchIdx]
	p.blockStack = p.blockStack[:matchIdx]

	endLine := closeRange.Start.Line
	if endLine > opener.startLine {
		p.doc.FoldBlocks = append(p.doc.FoldBlocks, FoldBlock{
			StartLine: opener.startLine,
			EndLine:   endLine,
			Kind:      "",
		})
	}
}

func displayBlockName(kind string) string {
	switch kind {
	case "if":
		return "If"
	case "for":
		return "For"
	case "while":
		return "While"
	case "do":
		return "Do"
	case "switch":
		return "Switch"
	case "select":
		return "Select"
	case "with":
		return "With"
	default:
		return kind
	}
}

func displayCloserName(kind string) string {
	switch kind {
	case "if":
		return "EndIf"
	case "for":
		return "Next"
	case "while":
		return "WEnd"
	case "do":
		return "Until"
	case "switch":
		return "EndSwitch"
	case "select":
		return "EndSelect"
	case "with":
		return "EndWith"
	default:
		return kind
	}
}

// scanExpression extracts function calls, variable references, identifier references,
// Map key accesses (`$m.key`, `$m["key"]`, `$m['key']`), and Opt("MustDeclareVars", 1)
// from an arbitrary slice of tokens.
func (p *parserState) scanExpression(tokens []lexer.Token) {
	if len(tokens) == 0 {
		return
	}

	funcLower := p.currentFuncLower()
	matchParen := precomputeMatchingParens(tokens)

	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]

		switch tok.Kind {
		case lexer.TokenVariable:
			if len(tok.Text) <= 1 {
				continue
			}
			p.doc.References = append(p.doc.References, SymbolRef{
				Name:      tok.Text,
				LowerName: tok.Lower,
				Kind:      RefVariable,
				FuncName:  funcLower,
				Range:     tok.Range,
			})

			// Check dot notation Map key access: `$m.key` (excluding method calls `$obj.Method(...)`).
			if i+2 < len(tokens) && tokens[i+1].Kind == lexer.TokenDot && tokens[i+2].Kind == lexer.TokenIdent {
				isMethodCall := i+3 < len(tokens) && tokens[i+3].Kind == lexer.TokenLParen
				if !isMethodCall {
					keyTok := tokens[i+2]
					p.doc.MapAccesses = append(p.doc.MapAccesses, MapKeyAccess{
						MapName:      tok.Text,
						LowerMapName: tok.Lower,
						Key:          keyTok.Text,
						LowerKey:     keyTok.Lower,
						FuncName:     funcLower,
						Range:        lexer.Range{Start: tok.Range.Start, End: keyTok.Range.End},
					})
					i += 2
				}
				continue
			}

			// Check bracket string Map key access: `$m["key"]` or `$m['key']`.
			if i+3 < len(tokens) &&
				tokens[i+1].Kind == lexer.TokenLBracket &&
				tokens[i+2].Kind == lexer.TokenString &&
				tokens[i+3].Kind == lexer.TokenRBracket {
				key := unquoteAutoItString(tokens[i+2].Text)
				if key != "" {
					p.doc.MapAccesses = append(p.doc.MapAccesses, MapKeyAccess{
						MapName:      tok.Text,
						LowerMapName: tok.Lower,
						Key:          key,
						LowerKey:     strings.ToLower(key),
						FuncName:     funcLower,
						Range:        lexer.Range{Start: tok.Range.Start, End: tokens[i+3].Range.End},
					})
					i += 3
				}
				continue
			}

		case lexer.TokenIdent:
			// Skip member identifiers/methods directly following `.` (e.g. `$obj.Prop`, `.Method()`).
			if i > 0 && tokens[i-1].Kind == lexer.TokenDot {
				continue
			}
			if isKeyword(tok.Lower) {
				continue
			}

			// Function call: `Callee(...)`.
			if i+1 < len(tokens) && tokens[i+1].Kind == lexer.TokenLParen {
				rparenIdx := matchParen[i+1]
				var argTokens []lexer.Token
				endPos := tokens[len(tokens)-1].Range.End
				if rparenIdx > i+1 {
					argTokens = tokens[i+2 : rparenIdx]
					endPos = tokens[rparenIdx].Range.End
				} else if i+2 < len(tokens) {
					argTokens = tokens[i+2:]
				}

				argSegs := splitTopLevelCommas(argTokens)
				var argRanges []lexer.Range
				if len(argSegs) > 0 {
					argRanges = make([]lexer.Range, 0, len(argSegs))
					for _, seg := range argSegs {
						if len(seg) > 0 {
							argRanges = append(argRanges, lexer.Range{
								Start: seg[0].Range.Start,
								End:   seg[len(seg)-1].Range.End,
							})
						}
					}
				}

				p.doc.Calls = append(p.doc.Calls, CallSite{
					Callee:      tok.Text,
					LowerCallee: tok.Lower,
					Range:       lexer.Range{Start: tok.Range.Start, End: endPos},
					ArgRanges:   argRanges,
				})
				p.doc.References = append(p.doc.References, SymbolRef{
					Name:      tok.Text,
					LowerName: tok.Lower,
					Kind:      RefFuncCall,
					FuncName:  funcLower,
					Range:     tok.Range,
				})

				// Detect Opt("MustDeclareVars", 1) / AutoItSetOption("MustDeclareVars", 1).
				if (tok.Lower == "opt" || tok.Lower == "autoitsetoption") && len(argSegs) >= 2 {
					p.checkMustDeclareVars(argSegs[0], argSegs[1])
				}
				continue
			}

			// Standalone non-keyword identifier reference (e.g. first-class function reference).
			p.doc.References = append(p.doc.References, SymbolRef{
				Name:      tok.Text,
				LowerName: tok.Lower,
				Kind:      RefIdent,
				FuncName:  funcLower,
				Range:     tok.Range,
			})
		}
	}
}

func (p *parserState) checkMustDeclareVars(optArg, valArg []lexer.Token) {
	if len(optArg) != 1 || optArg[0].Kind != lexer.TokenString {
		return
	}
	optName := strings.ToLower(unquoteAutoItString(optArg[0].Text))
	if optName != "mustdeclarevars" {
		return
	}
	if len(valArg) != 1 {
		return
	}
	switch valArg[0].Kind {
	case lexer.TokenNumber:
		if n, err := strconv.ParseInt(valArg[0].Text, 0, 64); err == nil {
			p.doc.HasMustDeclareVars = n != 0
		}
	case lexer.TokenIdent:
		if valArg[0].Lower == "true" {
			p.doc.HasMustDeclareVars = true
		} else if valArg[0].Lower == "false" {
			p.doc.HasMustDeclareVars = false
		}
	}
}

func precomputeMatchingParens(tokens []lexer.Token) []int {
	match := make([]int, len(tokens))
	for i := range match {
		match[i] = -1
	}
	var stack []int
	for i, tok := range tokens {
		switch tok.Kind {
		case lexer.TokenLParen:
			stack = append(stack, i)
		case lexer.TokenRParen:
			if len(stack) > 0 {
				open := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				match[open] = i
			}
		}
	}
	return match
}

func findMatchingRParen(tokens []lexer.Token, lparenIdx int) int {
	depth := 0
	for i := lparenIdx; i < len(tokens); i++ {
		switch tokens[i].Kind {
		case lexer.TokenLParen:
			depth++
		case lexer.TokenRParen:
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// splitTopLevelCommas splits tokens by TokenComma at parenDepth == 0 && bracketDepth == 0.
func splitTopLevelCommas(tokens []lexer.Token) [][]lexer.Token {
	if len(tokens) == 0 {
		return nil
	}
	var parts [][]lexer.Token
	parenDepth := 0
	bracketDepth := 0
	start := 0
	for i, tok := range tokens {
		switch tok.Kind {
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
		case lexer.TokenComma:
			if parenDepth == 0 && bracketDepth == 0 {
				if start < i {
					parts = append(parts, tokens[start:i])
				}
				start = i + 1
			}
		}
	}
	if start < len(tokens) {
		parts = append(parts, tokens[start:])
	}
	return parts
}

// unquoteAutoItString removes surrounding quotes and unescapes AutoIt3 doubled double or single quotes.
func unquoteAutoItString(raw string) string {
	if len(raw) < 2 {
		return ""
	}
	q := raw[0]
	if q != '"' && q != '\'' {
		return raw
	}
	inner := raw[1:]
	if raw[len(raw)-1] == q {
		inner = raw[1 : len(raw)-1]
	}
	if q == '"' {
		return strings.ReplaceAll(inner, `""`, `"`)
	}
	return strings.ReplaceAll(inner, `''`, `'`)
}

var autoitKeywords = map[string]bool{
	"and":          true,
	"byref":        true,
	"case":         true,
	"const":        true,
	"continuecase": true,
	"continueloop": true,
	"default":      true,
	"dim":          true,
	"do":           true,
	"else":         true,
	"elseif":       true,
	"endfunc":      true,
	"endif":        true,
	"endselect":    true,
	"endswitch":    true,
	"endwith":      true,
	"enum":         true,
	"exit":         true,
	"exitloop":     true,
	"false":        true,
	"for":          true,
	"func":         true,
	"global":       true,
	"if":           true,
	"in":           true,
	"local":        true,
	"next":         true,
	"not":          true,
	"null":         true,
	"or":           true,
	"redim":        true,
	"return":       true,
	"select":       true,
	"static":       true,
	"step":         true,
	"switch":       true,
	"then":         true,
	"to":           true,
	"true":         true,
	"until":        true,
	"volatile":     true,
	"wend":         true,
	"while":        true,
	"with":         true,
}

func isKeyword(lower string) bool {
	return autoitKeywords[lower]
}
