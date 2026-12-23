package parser

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/lexer"
)

// VarScope classifies the declaration scope of a variable.
type VarScope int

const (
	ScopeGlobal VarScope = iota
	ScopeLocal
	ScopeParam
	ScopeImplicitGlobal
	ScopeImplicitLocal
)

var varScopeNames = [...]string{
	ScopeGlobal:         "global",
	ScopeLocal:          "local",
	ScopeParam:          "param",
	ScopeImplicitGlobal: "implicit_global",
	ScopeImplicitLocal:  "implicit_local",
}

// String returns a human-readable name for VarScope.
func (s VarScope) String() string {
	if int(s) >= 0 && int(s) < len(varScopeNames) {
		return varScopeNames[s]
	}
	return fmt.Sprintf("VarScope(%d)", int(s))
}

// RefKind classifies a non-declaration symbol reference in source code.
type RefKind int

const (
	RefFuncCall RefKind = iota
	RefVariable
	RefIdent
)

var refKindNames = [...]string{
	RefFuncCall: "func_call",
	RefVariable: "variable",
	RefIdent:    "ident",
}

// String returns a human-readable name for RefKind.
func (k RefKind) String() string {
	if int(k) >= 0 && int(k) < len(refKindNames) {
		return refKindNames[k]
	}
	return fmt.Sprintf("RefKind(%d)", int(k))
}

// IncludeStmt represents an `#include` directive.
type IncludeStmt struct {
	Path      string      // cleaned inner include path (delimiters stripped, trimmed, '/' normalized)
	RawPath   string      // raw target token text as written in source (e.g. `<Array.au3>`, `"sub\a.au3"`)
	IsLibrary bool        // true if delimited with <...>, false for "..." or '...'
	Range     lexer.Range // whole #include statement
	PathRange lexer.Range // exact inner path range (excluding delimiters) for DocumentLink & Go to Definition
}

// ParamDecl represents a single parameter in a Func header.
type ParamDecl struct {
	Name           string // original casing, including leading '$'
	LowerName      string // lowercased Name
	ByRef          bool
	Const          bool
	HasDefault     bool
	DefaultText    string      // raw source text of the default value expression
	Range          lexer.Range // full parameter declaration span
	SelectionRange lexer.Range // parameter variable token ($name) span
}

// FuncDecl represents a `Func ... EndFunc` declaration.
type FuncDecl struct {
	Name           string // original casing
	LowerName      string // lowercased Name
	Volatile       bool
	Params         []ParamDecl
	DocComment     string      // preceding `;` comment block / `#FUNCTION#` header
	Range          lexer.Range // full Func..EndFunc range
	SelectionRange lexer.Range // function name token range
	BodyStartLine  int         // first line of the function body
	EndLine        int         // EndFunc line (or EOF line if unclosed)
}

// VarDecl represents an explicit, parameter, loop, or implicit variable declaration.
type VarDecl struct {
	Name           string // original casing, including leading '$'
	LowerName      string // lowercased Name
	Scope          VarScope
	Keywords       []string // declaration keywords in source order (e.g. ["Global", "Const"])
	IsConst        bool
	IsEnum         bool
	IsMap          bool        // declared as empty map `$m[]`
	FuncName       string      // enclosing function lowercase name, or "" at script level
	Range          lexer.Range // declaration span
	SelectionRange lexer.Range // variable token ($name) span
}

// MapKeyAccess represents a Map key access via dot (`$m.key`) or string bracket (`$m["key"]`, `$m['key']`) notation.
type MapKeyAccess struct {
	MapName      string      // map variable name (e.g. "$mUser")
	LowerMapName string      // lowercased MapName
	Key          string      // unquoted key name
	LowerKey     string      // lowercased Key
	FuncName     string      // enclosing function lowercase name, or "" at script level
	Range        lexer.Range // range spanning `$m.key` or `$m["key"]`
}

// RegionBlock represents a `#Region ... #EndRegion` block.
type RegionBlock struct {
	Name      string
	StartLine int
	EndLine   int
}

// FoldBlock represents a foldable code, comment, or region block.
type FoldBlock struct {
	StartLine int
	EndLine   int
	Kind      string // "comment", "region", or ""
}

// SymbolRef represents a non-declaration symbol reference for inverted reference indexing & Rename.
// Declaration sites are stored in Document.Functions and Document.Variables without duplication.
type SymbolRef struct {
	Name      string
	LowerName string
	Kind      RefKind
	FuncName  string // enclosing function lowercase name, or "" at script level
	Range     lexer.Range
}

// CallSite represents a function invocation `Callee(...)`.
type CallSite struct {
	Callee      string
	LowerCallee string
	Range       lexer.Range // callee start through closing ')' (or last token if unclosed)
}

// ParseError represents a non-fatal lexical or structural diagnostic.
type ParseError struct {
	Message string
	Range   lexer.Range
}

// Document is the fault-tolerant structural AST produced by Parse.
type Document struct {
	URI                string
	Lines              *lexer.LineIndex
	Tokens             []lexer.Token
	Comments           []lexer.Token
	Includes           []IncludeStmt
	HasIncludeOnce     bool
	Functions          []FuncDecl
	Variables          []VarDecl
	MapAccesses        []MapKeyAccess
	Regions            []RegionBlock
	FoldBlocks         []FoldBlock
	References         []SymbolRef
	Calls              []CallSite
	HasMustDeclareVars bool
	AU3CheckParams     []string
	SyntaxErrors       []ParseError
}

// Compact strips heavy open-editor-only fields (Lines, Tokens, Comments, Calls,
// FoldBlocks, Regions, SyntaxErrors), shrinks retained slices to exact length,
// and clones every retained string so the original source buffer can be GC'd
// immediately. Callers must invoke Compact before storing pointers to Elements
// of Functions or Variables.
func (d *Document) Compact() {
	if d == nil {
		return
	}

	d.Lines = nil
	d.Tokens = nil
	d.Comments = nil
	d.Calls = nil
	d.FoldBlocks = nil
	d.Regions = nil
	d.SyntaxErrors = nil

	// Local interning map breaks all ties to the original source backing array
	// while deduplicating repeated identifiers, FuncNames, and declaration keywords.
	intern := make(map[string]string, 32)
	cloneStr := func(s string) string {
		if s == "" {
			return ""
		}
		if v, ok := intern[s]; ok {
			return v
		}
		c := strings.Clone(s)
		intern[c] = c
		return c
	}

	d.URI = strings.Clone(d.URI)

	d.Includes = shrinkSlice(d.Includes)
	for i := range d.Includes {
		d.Includes[i].Path = cloneStr(d.Includes[i].Path)
		d.Includes[i].RawPath = cloneStr(d.Includes[i].RawPath)
	}

	d.Functions = shrinkSlice(d.Functions)
	for i := range d.Functions {
		fn := &d.Functions[i]
		fn.Name = cloneStr(fn.Name)
		fn.LowerName = cloneStr(fn.LowerName)
		// DocComments are usually unique per function; clone directly without polluting intern.
		fn.DocComment = strings.Clone(fn.DocComment)
		fn.Params = shrinkSlice(fn.Params)
		for j := range fn.Params {
			p := &fn.Params[j]
			p.Name = cloneStr(p.Name)
			p.LowerName = cloneStr(p.LowerName)
			p.DefaultText = cloneStr(p.DefaultText)
		}
	}

	d.Variables = shrinkSlice(d.Variables)
	for i := range d.Variables {
		v := &d.Variables[i]
		v.Name = cloneStr(v.Name)
		v.LowerName = cloneStr(v.LowerName)
		v.FuncName = cloneStr(v.FuncName)
		v.Keywords = shrinkSlice(v.Keywords)
		for j := range v.Keywords {
			v.Keywords[j] = cloneStr(v.Keywords[j])
		}
	}

	d.MapAccesses = shrinkSlice(d.MapAccesses)
	for i := range d.MapAccesses {
		ma := &d.MapAccesses[i]
		ma.MapName = cloneStr(ma.MapName)
		ma.LowerMapName = cloneStr(ma.LowerMapName)
		ma.Key = cloneStr(ma.Key)
		ma.LowerKey = cloneStr(ma.LowerKey)
		ma.FuncName = cloneStr(ma.FuncName)
	}

	d.References = shrinkSlice(d.References)
	for i := range d.References {
		r := &d.References[i]
		r.Name = cloneStr(r.Name)
		r.LowerName = cloneStr(r.LowerName)
		r.FuncName = cloneStr(r.FuncName)
	}

	d.AU3CheckParams = shrinkSlice(d.AU3CheckParams)
	for i := range d.AU3CheckParams {
		d.AU3CheckParams[i] = cloneStr(d.AU3CheckParams[i])
	}
}

func shrinkSlice[S ~[]E, E any](s S) S {
	if len(s) == 0 {
		return nil
	}
	if cap(s) == len(s) {
		return s
	}
	out := make(S, len(s))
	copy(out, s)
	return out
}

// TokenAt returns the logical token at the 0-based LSP (line, utf16Char) position using binary search.
// It ignores TokenNewline and TokenEOF. If (line, char) lies immediately at the end of an
// identifier-like token (e.g. cursor right after `MyFunc|` or `$var|`) and no other token starts
// at (line, char), that preceding token is returned.
func (d *Document) TokenAt(line, char int) (lexer.Token, bool) {
	if d == nil || len(d.Tokens) == 0 {
		return lexer.Token{}, false
	}

	pos := lexer.Position{Line: line, Character: char}
	idx := sort.Search(len(d.Tokens), func(i int) bool {
		return d.Tokens[i].Range.End.After(pos)
	})

	if idx < len(d.Tokens) {
		tok := d.Tokens[idx]
		if tok.Kind != lexer.TokenNewline && tok.Kind != lexer.TokenEOF && tok.Range.Contains(line, char) {
			return tok, true
		}
	}

	// Cursor right at the end of an identifier/variable/macro/directive/include-path token.
	j := idx - 1
	for j >= 0 && d.Tokens[j].Kind == lexer.TokenEOF {
		j--
	}
	if j >= 0 {
		prev := d.Tokens[j]
		if isCursorStickyToken(prev.Kind) && prev.Range.End.Compare(pos) == 0 {
			return prev, true
		}
	}

	return lexer.Token{}, false
}

func isCursorStickyToken(kind lexer.TokenKind) bool {
	switch kind {
	case lexer.TokenIdent, lexer.TokenVariable, lexer.TokenMacro, lexer.TokenDirective, lexer.TokenIncludePath:
		return true
	default:
		return false
	}
}

// EnclosingFunction returns the FuncDecl whose line span contains the 0-based line, or nil.
func (d *Document) EnclosingFunction(line int) *FuncDecl {
	if d == nil || len(d.Functions) == 0 {
		return nil
	}

	// Functions are non-overlapping and sorted by Range.Start.Line.
	idx := sort.Search(len(d.Functions), func(i int) bool {
		return d.Functions[i].Range.Start.Line > line
	}) - 1
	if idx < 0 {
		return nil
	}
	fn := &d.Functions[idx]
	if line >= fn.Range.Start.Line && line <= fn.EndLine {
		return fn
	}
	return nil
}

// IncludeAt returns the IncludeStmt covering the 0-based LSP (line, utf16Char) position, or nil.
func (d *Document) IncludeAt(line, char int) *IncludeStmt {
	if d == nil || len(d.Includes) == 0 {
		return nil
	}
	for i := range d.Includes {
		if d.Includes[i].Range.ContainsInclusive(line, char) {
			return &d.Includes[i]
		}
	}
	return nil
}

// CallContextAt determines the innermost active function call and 0-based active parameter index
// at the 0-based LSP (line, utf16Char) cursor position, for textDocument/signatureHelp.
// Because Document.Tokens already joins `_` line continuations and tokenizes strings/comments,
// this works seamlessly across line continuations, nested calls, grouping parentheses, and array brackets.
func (d *Document) CallContextAt(line, char int) (callee string, activeParam int, ok bool) {
	if d == nil || len(d.Tokens) == 0 {
		return "", 0, false
	}

	pos := lexer.Position{Line: line, Character: char}

	// Find the first token whose Start is >= pos (or EOF).
	cursorIdx := sort.Search(len(d.Tokens), func(i int) bool {
		if d.Tokens[i].Kind == lexer.TokenEOF {
			return true
		}
		return d.Tokens[i].Range.Start.AfterOrEqual(pos)
	})

	// Walk back to the start of the current logical statement (stopping at TokenNewline).
	stmtStart := cursorIdx
	for stmtStart > 0 && d.Tokens[stmtStart-1].Kind != lexer.TokenNewline {
		stmtStart--
	}
	if stmtStart >= cursorIdx {
		return "", 0, false
	}

	// Do not trigger call signature help inside a `Func` / `Volatile Func` declaration header.
	first := d.Tokens[stmtStart]
	if first.Kind == lexer.TokenIdent {
		if first.Lower == "func" {
			return "", 0, false
		}
		if first.Lower == "volatile" && stmtStart+1 < cursorIdx &&
			d.Tokens[stmtStart+1].Kind == lexer.TokenIdent && d.Tokens[stmtStart+1].Lower == "func" {
			return "", 0, false
		}
	}

	type callFrame struct {
		callee       string
		isCall       bool
		commaCount   int
		bracketDepth int
	}

	var stack []callFrame
	for i := stmtStart; i < cursorIdx; i++ {
		tok := d.Tokens[i]
		switch tok.Kind {
		case lexer.TokenLParen:
			frame := callFrame{}
			if i > stmtStart && d.Tokens[i-1].Kind == lexer.TokenIdent {
				prev := d.Tokens[i-1]
				precededByDot := i >= stmtStart+2 && d.Tokens[i-2].Kind == lexer.TokenDot
				if !precededByDot && !isKeyword(prev.Lower) {
					frame.callee = prev.Text
					frame.isCall = true
				}
			}
			stack = append(stack, frame)
		case lexer.TokenRParen:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		case lexer.TokenLBracket:
			if len(stack) > 0 {
				stack[len(stack)-1].bracketDepth++
			}
		case lexer.TokenRBracket:
			if len(stack) > 0 && stack[len(stack)-1].bracketDepth > 0 {
				stack[len(stack)-1].bracketDepth--
			}
		case lexer.TokenComma:
			if len(stack) > 0 && stack[len(stack)-1].bracketDepth == 0 {
				stack[len(stack)-1].commaCount++
			}
		}
	}

	// Return the innermost open function call frame (skipping plain grouping parentheses).
	for _, s := range slices.Backward(stack) {
		if s.isCall {
			return s.callee, s.commaCount, true
		}
	}
	return "", 0, false
}
