package server

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/builtins"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/lexer"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/parser"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/protocol"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/workspace"
)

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

func isAutoItKeyword(lower string) bool {
	return autoitKeywords[lower]
}

func toProtoRange(r lexer.Range) protocol.Range {
	return protocol.Range{
		Start: protocol.Position{Line: r.Start.Line, Character: r.Start.Character},
		End:   protocol.Position{Line: r.End.Line, Character: r.End.Character},
	}
}

func isLocalVarScope(scope parser.VarScope) bool {
	return scope == parser.ScopeLocal || scope == parser.ScopeParam || scope == parser.ScopeImplicitLocal
}

func isExplicitLocalVarScope(scope parser.VarScope) bool {
	return scope == parser.ScopeLocal || scope == parser.ScopeParam
}

func isGlobalVarDecl(v parser.VarDecl) bool {
	return v.Scope == parser.ScopeGlobal || v.Scope == parser.ScopeImplicitGlobal || v.FuncName == ""
}

func isGlobalVarScope(scope parser.VarScope, funcName string) bool {
	return scope == parser.ScopeGlobal || scope == parser.ScopeImplicitGlobal || funcName == ""
}

func hasExplicitLocalVarInFunc(doc *parser.Document, lowerVar, funcLower string) bool {
	if doc == nil || lowerVar == "" || funcLower == "" {
		return false
	}
	for _, v := range doc.Variables {
		if v.LowerName == lowerVar && v.FuncName == funcLower && isExplicitLocalVarScope(v.Scope) {
			return true
		}
	}
	return false
}

func hasAnyLocalVarInFunc(doc *parser.Document, lowerVar, funcLower string) bool {
	if doc == nil || lowerVar == "" || funcLower == "" {
		return false
	}
	for _, v := range doc.Variables {
		if v.LowerName == lowerVar && v.FuncName == funcLower && isLocalVarScope(v.Scope) {
			return true
		}
	}
	return false
}

func isInsideComment(doc *parser.Document, line, char int) bool {
	if doc == nil || len(doc.Comments) == 0 {
		return false
	}
	pos := lexer.Position{Line: line, Character: char}
	idx := sort.Search(len(doc.Comments), func(i int) bool {
		return doc.Comments[i].Range.End.After(pos)
	})
	if idx < len(doc.Comments) {
		return doc.Comments[idx].Range.Contains(line, char)
	}
	return false
}

func isPrecededByDot(doc *parser.Document, tok lexer.Token) bool {
	if doc == nil || len(doc.Tokens) == 0 {
		return false
	}
	idx := sort.Search(len(doc.Tokens), func(i int) bool {
		return doc.Tokens[i].Range.Start.AfterOrEqual(tok.Range.Start)
	})
	for i := idx; i < len(doc.Tokens); i++ {
		if doc.Tokens[i].Range.Start.Compare(tok.Range.Start) != 0 {
			break
		}
		if doc.Tokens[i].Kind == tok.Kind {
			return i > 0 && doc.Tokens[i-1].Kind == lexer.TokenDot
		}
	}
	return false
}

type locKey struct {
	canonURI  string
	startLine int
	startChar int
	endLine   int
	endChar   int
}

type locationCollector struct {
	seen map[locKey]struct{}
	locs []protocol.Location
}

func newLocationCollector() *locationCollector {
	return &locationCollector{
		seen: make(map[locKey]struct{}),
	}
}

func (c *locationCollector) add(uri protocol.DocumentURI, r protocol.Range) {
	if uri == "" {
		return
	}
	k := locKey{
		canonURI:  workspace.CanonicalURI(uri),
		startLine: r.Start.Line,
		startChar: r.Start.Character,
		endLine:   r.End.Line,
		endChar:   r.End.Character,
	}
	if _, dup := c.seen[k]; dup {
		return
	}
	c.seen[k] = struct{}{}
	c.locs = append(c.locs, protocol.Location{
		URI:   uri,
		Range: r,
	})
}

func (c *locationCollector) addLexerRange(uri protocol.DocumentURI, r lexer.Range) {
	c.add(uri, toProtoRange(r))
}

func (c *locationCollector) sorted() []protocol.Location {
	if len(c.locs) == 0 {
		return []protocol.Location{}
	}
	slices.SortFunc(c.locs, func(a, b protocol.Location) int {
		return cmp.Or(
			cmp.Compare(a.URI, b.URI),
			cmp.Compare(a.Range.Start.Line, b.Range.Start.Line),
			cmp.Compare(a.Range.Start.Character, b.Range.Start.Character),
			cmp.Compare(a.Range.End.Line, b.Range.End.Line),
			cmp.Compare(a.Range.End.Character, b.Range.End.Character),
		)
	})
	return c.locs
}

// handleDefinition implements `textDocument/definition`.
func (s *Server) handleDefinition(ctx context.Context, params protocol.DefinitionParams) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	uri := params.TextDocument.URI
	pos := params.Position
	doc, ok := s.ws.GetDocument(uri)
	if !ok || doc == nil {
		return nil, nil
	}

	if isInsideComment(doc, pos.Line, pos.Character) {
		return nil, nil
	}

	// 1. Cursor on an `#include` statement -> resolve target file and jump to {0, 0}.
	if inc := doc.IncludeAt(pos.Line, pos.Character); inc != nil {
		if targetURI, resolved := s.ws.ResolveIncludeURI(doc.URI, *inc); resolved {
			return []protocol.Location{
				{
					URI: targetURI,
					Range: protocol.Range{
						Start: protocol.Position{Line: 0, Character: 0},
						End:   protocol.Position{Line: 0, Character: 0},
					},
				},
			}, nil
		}
		return nil, nil
	}

	tok, ok := doc.TokenAt(pos.Line, pos.Character)
	if !ok {
		return nil, nil
	}

	// Ensure external/transitive includes are indexed before scoped symbol lookups.
	s.ws.EnsureIncludedIndexed(uri, defaultIncludeDepth)

	switch tok.Kind {
	case lexer.TokenVariable:
		return s.findVariableDefinition(doc, uri, pos.Line, tok.Lower), nil
	case lexer.TokenIdent:
		if isAutoItKeyword(tok.Lower) || isPrecededByDot(doc, tok) {
			return nil, nil
		}
		return s.findFunctionDefinition(doc, uri, tok.Lower), nil
	case lexer.TokenMacro:
		return s.findMacroDefinition(tok.Lower), nil
	default:
		return nil, nil
	}
}

func (s *Server) findVariableDefinition(doc *parser.Document, uri protocol.DocumentURI, line int, lowerName string) []protocol.Location {
	if lowerName == "" {
		return nil
	}

	enclosing := doc.EnclosingFunction(line)
	funcLower := ""
	if enclosing != nil {
		funcLower = enclosing.LowerName
	}

	// 1. Explicit enclosing function params & Local/Static/For variables.
	if funcLower != "" {
		col := newLocationCollector()
		for _, v := range doc.Variables {
			if v.LowerName == lowerName && v.FuncName == funcLower && isExplicitLocalVarScope(v.Scope) {
				col.addLexerRange(doc.URI, v.SelectionRange)
			}
		}
		if len(col.locs) > 0 {
			return col.locs
		}
	}

	// 2. Current document global/const/enum/script-level declarations.
	col := newLocationCollector()
	for _, v := range doc.Variables {
		if v.LowerName == lowerName && isGlobalVarDecl(v) {
			col.addLexerRange(doc.URI, v.SelectionRange)
		}
	}
	if len(col.locs) > 0 {
		return col.locs
	}

	// 3. Downward `#include` documents (skipping self, which is downward[0]).
	selfKey := workspace.CanonicalURI(doc.URI)
	downward, siblings := s.ws.ScopedDocuments(uri)

	for _, d := range downward {
		if d == nil || workspace.CanonicalURI(d.URI) == selfKey {
			continue
		}
		for _, v := range d.Variables {
			if v.LowerName == lowerName && isGlobalVarDecl(v) {
				col.addLexerRange(d.URI, v.SelectionRange)
			}
		}
	}
	if len(col.locs) > 0 {
		return col.locs
	}

	// 4. Sibling modules via shared entry scripts.
	for _, d := range siblings {
		if d == nil {
			continue
		}
		for _, v := range d.Variables {
			if v.LowerName == lowerName && isGlobalVarDecl(v) {
				col.addLexerRange(d.URI, v.SelectionRange)
			}
		}
	}
	if len(col.locs) > 0 {
		return col.locs
	}

	// 5. Implicit local assignment inside enclosing function (when no global declaration matched).
	if funcLower != "" {
		for _, v := range doc.Variables {
			if v.LowerName == lowerName && v.FuncName == funcLower && v.Scope == parser.ScopeImplicitLocal {
				col.addLexerRange(doc.URI, v.SelectionRange)
			}
		}
		if len(col.locs) > 0 {
			return col.locs
		}
	}

	// 6. Optional workspace-wide fallback.
	if s.getSettings().Definition.FallbackToWorkspace {
		for _, entry := range s.ws.FindVariables(lowerName) {
			if isGlobalVarScope(entry.Scope, entry.FuncName) {
				col.addLexerRange(entry.URI, entry.SelectionRange)
			}
		}
		if len(col.locs) > 0 {
			return col.locs
		}
	}

	// 7. Local AutoIt3 standard library constant (`Include\*.au3`).
	if sym, ok := s.ws.StdlibConstant(lowerName); ok && sym.URI != "" {
		col.addLexerRange(sym.URI, sym.SelectionRange)
		return col.locs
	}

	// 8. Built-in constant whose RequiredInclude resolves locally in standardIncludeDir.
	if reqInc := s.builtinConstantInclude(lowerName); reqInc != "" {
		if loc, ok := s.findSymbolInStdlibHeader(reqInc, lowerName, false); ok {
			return []protocol.Location{loc}
		}
	}

	// 9. Virtual read-only built-in declaration stub (`autoit-builtin:///builtins.au3`).
	if stub := s.builtins.VirtualStub(); stub != nil {
		if r, ok := stub.LookupConstantRange(lowerName); ok {
			return []protocol.Location{{URI: stub.URI, Range: stubRangeToProto(r)}}
		}
	}

	return nil
}

func (s *Server) findFunctionDefinition(doc *parser.Document, uri protocol.DocumentURI, lowerName string) []protocol.Location {
	if lowerName == "" {
		return nil
	}

	// 1. Current document.
	col := newLocationCollector()
	for _, fn := range doc.Functions {
		if fn.LowerName == lowerName {
			col.addLexerRange(doc.URI, fn.SelectionRange)
		}
	}
	if len(col.locs) > 0 {
		return col.locs
	}

	// 2. Downward `#include` documents.
	selfKey := workspace.CanonicalURI(doc.URI)
	downward, siblings := s.ws.ScopedDocuments(uri)

	for _, d := range downward {
		if d == nil || workspace.CanonicalURI(d.URI) == selfKey {
			continue
		}
		for _, fn := range d.Functions {
			if fn.LowerName == lowerName {
				col.addLexerRange(d.URI, fn.SelectionRange)
			}
		}
	}
	if len(col.locs) > 0 {
		return col.locs
	}

	// 3. Sibling modules via shared entry scripts.
	for _, d := range siblings {
		if d == nil {
			continue
		}
		for _, fn := range d.Functions {
			if fn.LowerName == lowerName {
				col.addLexerRange(d.URI, fn.SelectionRange)
			}
		}
	}
	if len(col.locs) > 0 {
		return col.locs
	}

	// 4. Optional workspace-wide fallback.
	if s.getSettings().Definition.FallbackToWorkspace {
		for _, entry := range s.ws.FindFunctions(lowerName) {
			col.addLexerRange(entry.URI, entry.SelectionRange)
		}
		if len(col.locs) > 0 {
			return col.locs
		}
	}

	// 5. Local AutoIt3 standard library UDF (`Include\*.au3`).
	if sym, ok := s.ws.StdlibFunction(lowerName); ok && sym.URI != "" {
		col.addLexerRange(sym.URI, sym.SelectionRange)
		return col.locs
	}

	// 6. Built-in UDF whose RequiredInclude resolves locally in standardIncludeDir.
	if sig, ok := s.builtins.LookupFunction(lowerName); ok && sig.RequiredInclude != "" {
		if loc, ok := s.findSymbolInStdlibHeader(sig.RequiredInclude, lowerName, true); ok {
			return []protocol.Location{loc}
		}
	}

	// 7. Virtual read-only built-in declaration stub (`autoit-builtin:///builtins.au3`)
	//    covering native C++ built-in functions and offline UDF fallbacks.
	if stub := s.builtins.VirtualStub(); stub != nil {
		if r, ok := stub.LookupFunctionRange(lowerName); ok {
			return []protocol.Location{{URI: stub.URI, Range: stubRangeToProto(r)}}
		}
	}

	return nil
}

func (s *Server) findMacroDefinition(lowerName string) []protocol.Location {
	if lowerName == "" {
		return nil
	}
	if stub := s.builtins.VirtualStub(); stub != nil {
		if r, ok := stub.LookupMacroRange(lowerName); ok {
			return []protocol.Location{{URI: stub.URI, Range: stubRangeToProto(r)}}
		}
	}
	return nil
}

func (s *Server) builtinConstantInclude(lowerName string) string {
	if comp, ok := s.builtins.LookupCompletion(lowerName); ok && comp.RequiredInclude != "" {
		return comp.RequiredInclude
	}
	if hov, ok := s.builtins.LookupHover(lowerName); ok && hov.RequiredInclude != "" {
		return hov.RequiredInclude
	}
	return ""
}

// findSymbolInStdlibHeader resolves header on disk (without mutating the user workspace
// index) and locates lowerName's declaration range inside the header or its direct includes.
func (s *Server) findSymbolInStdlibHeader(header, lowerName string, isFunc bool) (protocol.Location, bool) {
	headerPath, ok := s.ws.ResolveStdlibHeader(header)
	if !ok || headerPath == "" {
		return protocol.Location{}, false
	}

	loadReadOnlyDoc := func(p string) *parser.Document {
		if existing, found := s.ws.GetDocumentByPath(p); found && existing != nil {
			return existing
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		return parser.Parse(workspace.PathToURI(p), string(data))
	}

	searchDoc := func(d *parser.Document) (protocol.Location, bool) {
		if d == nil {
			return protocol.Location{}, false
		}
		if isFunc {
			for _, fn := range d.Functions {
				if fn.LowerName == lowerName {
					return protocol.Location{URI: d.URI, Range: toProtoRange(fn.SelectionRange)}, true
				}
			}
			return protocol.Location{}, false
		}
		for _, v := range d.Variables {
			if v.LowerName == lowerName && isGlobalVarDecl(v) {
				return protocol.Location{URI: d.URI, Range: toProtoRange(v.SelectionRange)}, true
			}
		}
		return protocol.Location{}, false
	}

	primary := loadReadOnlyDoc(headerPath)
	if loc, found := searchDoc(primary); found {
		return loc, true
	}

	// Follow direct includes from wrapper/umbrella headers (1 hop) if the symbol is re-exported.
	if primary != nil && len(primary.Includes) > 0 {
		incDirs := s.ws.EffectiveIncludeDirs()
		visited := map[string]struct{}{
			workspace.CanonicalPath(headerPath): {},
		}
		for _, inc := range primary.Includes {
			targetPath, resolved := workspace.ResolveInclude(headerPath, inc, incDirs, nil)
			if !resolved || targetPath == "" {
				continue
			}
			ck := workspace.CanonicalPath(targetPath)
			if _, dup := visited[ck]; dup {
				continue
			}
			visited[ck] = struct{}{}
			if loc, found := searchDoc(loadReadOnlyDoc(targetPath)); found {
				return loc, true
			}
		}
	}

	return protocol.Location{}, false
}

func stubRangeToProto(r builtins.StubRange) protocol.Range {
	return protocol.Range{
		Start: protocol.Position{Line: r.StartLine, Character: r.StartChar},
		End:   protocol.Position{Line: r.EndLine, Character: r.EndChar},
	}
}

// handleReferences implements `textDocument/references`.
func (s *Server) handleReferences(ctx context.Context, params protocol.ReferenceParams) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	uri := params.TextDocument.URI
	pos := params.Position
	doc, ok := s.ws.GetDocument(uri)
	if !ok || doc == nil {
		return []protocol.Location{}, nil
	}

	if isInsideComment(doc, pos.Line, pos.Character) {
		return []protocol.Location{}, nil
	}

	tok, ok := doc.TokenAt(pos.Line, pos.Character)
	if !ok {
		return []protocol.Location{}, nil
	}

	s.ws.EnsureIncludedIndexed(uri, defaultIncludeDepth)
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	return s.collectSymbolLocations(ctx, doc, uri, pos.Line, tok, params.Context.IncludeDeclaration)
}

// collectSymbolLocations gathers deduplicated locations for a variable or function token,
// enforcing strict function-local scoping for local/parameter variables and shadowing checks
// for global variables. Shared by both `textDocument/references` and `textDocument/rename`.
func (s *Server) collectSymbolLocations(
	ctx context.Context,
	doc *parser.Document,
	uri protocol.DocumentURI,
	line int,
	tok lexer.Token,
	includeDeclaration bool,
) ([]protocol.Location, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	col := newLocationCollector()

	switch tok.Kind {
	case lexer.TokenVariable:
		if len(tok.Text) <= 1 {
			return []protocol.Location{}, nil
		}
		if enclosing := doc.EnclosingFunction(line); enclosing != nil && s.isScopedLocalVariable(doc, uri, tok.Lower, enclosing.LowerName) {
			// Strictly confined to the enclosing function of the current document.
			if includeDeclaration {
				for _, v := range doc.Variables {
					if v.LowerName == tok.Lower && v.FuncName == enclosing.LowerName && isLocalVarScope(v.Scope) {
						col.addLexerRange(doc.URI, v.SelectionRange)
					}
				}
			}
			for i, ref := range doc.References {
				if i&255 == 0 && ctx.Err() != nil {
					return nil, ctx.Err()
				}
				if ref.Kind == parser.RefVariable && ref.LowerName == tok.Lower && ref.FuncName == enclosing.LowerName {
					col.addLexerRange(doc.URI, ref.Range)
				}
			}
			return col.sorted(), nil
		}

		// Global / script-level variable across workspace.
		// Track which (canonicalURI, funcLower) pairs explicitly shadow tok.Lower with a local/param.
		shadowed := make(map[string]map[string]bool)
		varDecls := s.ws.FindVariables(tok.Lower)
		for i, entry := range varDecls {
			if i&255 == 0 && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if entry.FuncName != "" && isExplicitLocalVarScope(entry.Scope) {
				ck := workspace.CanonicalURI(entry.URI)
				if shadowed[ck] == nil {
					shadowed[ck] = make(map[string]bool)
				}
				shadowed[ck][entry.FuncName] = true
			}
		}

		isShadowed := func(refURI protocol.DocumentURI, funcName string) bool {
			if funcName == "" {
				return false
			}
			ck := workspace.CanonicalURI(refURI)
			if m := shadowed[ck]; m != nil && m[funcName] {
				return true
			}
			return false
		}

		for i, entry := range varDecls {
			if i&255 == 0 && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if isGlobalVarScope(entry.Scope, entry.FuncName) {
				if includeDeclaration {
					col.addLexerRange(entry.URI, entry.SelectionRange)
				}
			} else if entry.Scope == parser.ScopeImplicitLocal && !isShadowed(entry.URI, entry.FuncName) {
				// First assignment to a global variable inside a function in another file
				// is parsed as ScopeImplicitLocal; include it as a reference site.
				col.addLexerRange(entry.URI, entry.SelectionRange)
			}
		}

		for i, ref := range s.ws.FindReferences(tok.Lower, parser.RefVariable) {
			if i&255 == 0 && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if isShadowed(ref.URI, ref.FuncName) {
				continue
			}
			col.addLexerRange(ref.URI, ref.Range)
		}
		return col.sorted(), nil

	case lexer.TokenIdent:
		if isAutoItKeyword(tok.Lower) || isPrecededByDot(doc, tok) {
			return []protocol.Location{}, nil
		}
		if includeDeclaration {
			for i, fn := range s.ws.FindFunctions(tok.Lower) {
				if i&255 == 0 && ctx.Err() != nil {
					return nil, ctx.Err()
				}
				col.addLexerRange(fn.URI, fn.SelectionRange)
			}
		}
		for i, ref := range s.ws.FindReferences(tok.Lower, parser.RefFuncCall) {
			if i&255 == 0 && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			col.addLexerRange(ref.URI, ref.Range)
		}
		for i, ref := range s.ws.FindReferences(tok.Lower, parser.RefIdent) {
			if i&255 == 0 && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			col.addLexerRange(ref.URI, ref.Range)
		}
		return col.sorted(), nil

	default:
		return []protocol.Location{}, nil
	}
}

// isScopedLocalVariable reports whether lowerVar inside funcLower of doc resolves to a
// function-local variable (explicit Local/Static/For/Param, or ScopeImplicitLocal when no
// global declaration exists in the workspace).
func (s *Server) isScopedLocalVariable(doc *parser.Document, uri protocol.DocumentURI, lowerVar, funcLower string) bool {
	if doc == nil || lowerVar == "" || funcLower == "" {
		return false
	}
	if hasExplicitLocalVarInFunc(doc, lowerVar, funcLower) {
		return true
	}
	if !hasAnyLocalVarInFunc(doc, lowerVar, funcLower) {
		return false
	}
	// Implicit local: treat as local only if no global declaration exists in scope/workspace.
	for _, entry := range s.ws.FindVariables(lowerVar) {
		if isGlobalVarScope(entry.Scope, entry.FuncName) {
			return false
		}
	}
	// Also check if an include hasn't been indexed yet.
	s.ws.EnsureIncludedIndexed(uri, defaultIncludeDepth)
	for _, entry := range s.ws.FindVariables(lowerVar) {
		if isGlobalVarScope(entry.Scope, entry.FuncName) {
			return false
		}
	}
	return true
}

// handleDocumentSymbol implements `textDocument/documentSymbol`.
func (s *Server) handleDocumentSymbol(ctx context.Context, params protocol.DocumentSymbolParams) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	doc, ok := s.ws.GetDocument(params.TextDocument.URI)
	if !ok || doc == nil {
		return []protocol.DocumentSymbol{}, nil
	}

	// Collect distinct Map key accesses grouped by (lowerMapName, funcName).
	type mapScopeKey struct {
		lowerMap string
		funcName string
	}
	mapKeysByScope := make(map[mapScopeKey][]protocol.DocumentSymbol)
	mapKeySeen := make(map[mapScopeKey]map[string]struct{})
	addMapKey := func(mk mapScopeKey, ma parser.MapKeyAccess) {
		if ma.Key == "" {
			return
		}
		if mapKeySeen[mk] == nil {
			mapKeySeen[mk] = make(map[string]struct{})
		}
		if _, dup := mapKeySeen[mk][ma.LowerKey]; dup {
			return
		}
		mapKeySeen[mk][ma.LowerKey] = struct{}{}
		r := toProtoRange(ma.Range)
		mapKeysByScope[mk] = append(mapKeysByScope[mk], protocol.DocumentSymbol{
			Name:           ma.Key,
			Detail:         "Map key",
			Kind:           protocol.SymbolKindKey,
			Range:          r,
			SelectionRange: r,
		})
	}

	// Identify which functions shadow a map variable locally so script-level maps only
	// absorb non-shadowed map accesses inside functions.
	localVarsByFunc := make(map[string]map[string]bool)
	for _, v := range doc.Variables {
		if v.FuncName != "" && isLocalVarScope(v.Scope) {
			if localVarsByFunc[v.FuncName] == nil {
				localVarsByFunc[v.FuncName] = make(map[string]bool)
			}
			localVarsByFunc[v.FuncName][v.LowerName] = true
		}
	}

	for _, ma := range doc.MapAccesses {
		if ma.FuncName != "" && localVarsByFunc[ma.FuncName][ma.LowerMapName] {
			addMapKey(mapScopeKey{lowerMap: ma.LowerMapName, funcName: ma.FuncName}, ma)
		} else {
			addMapKey(mapScopeKey{lowerMap: ma.LowerMapName, funcName: ""}, ma)
		}
	}

	// Group function-local variables by FuncName.
	varsByFunc := make(map[string][]parser.VarDecl)
	var topLevelVars []parser.VarDecl
	for _, v := range doc.Variables {
		if v.FuncName != "" {
			varsByFunc[v.FuncName] = append(varsByFunc[v.FuncName], v)
		} else {
			topLevelVars = append(topLevelVars, v)
		}
	}

	symbols := make([]protocol.DocumentSymbol, 0, len(doc.Functions)+len(topLevelVars)+len(doc.Regions))

	// 1. Functions with Param + Local children.
	for _, fn := range doc.Functions {
		if fn.Name == "" {
			continue
		}
		fnRange := toProtoRange(fn.Range)
		fnSel := clampRangeInside(fnRange, toProtoRange(fn.SelectionRange))

		var children []protocol.DocumentSymbol
		seenChild := make(map[string]bool)

		for _, p := range fn.Params {
			if p.Name == "" {
				continue
			}
			pRange := clampRangeInside(fnRange, toProtoRange(p.Range))
			pSel := clampRangeInside(pRange, toProtoRange(p.SelectionRange))
			kind := protocol.SymbolKindVariable
			if p.Const {
				kind = protocol.SymbolKindConstant
			}
			var keyChildren []protocol.DocumentSymbol
			if rawKeys := mapKeysByScope[mapScopeKey{lowerMap: p.LowerName, funcName: fn.LowerName}]; len(rawKeys) > 0 {
				keyChildren = clampChildSymbols(pRange, rawKeys)
			}
			children = append(children, protocol.DocumentSymbol{
				Name:           p.Name,
				Detail:         formatParamDetail(p),
				Kind:           kind,
				Range:          pRange,
				SelectionRange: pSel,
				Children:       keyChildren,
			})
			seenChild["param:"+p.LowerName] = true
		}

		for _, v := range varsByFunc[fn.LowerName] {
			if v.Name == "" {
				continue
			}
			if v.Scope == parser.ScopeParam && seenChild["param:"+v.LowerName] {
				continue
			}
			vRange := clampRangeInside(fnRange, toProtoRange(v.Range))
			vSel := clampRangeInside(vRange, toProtoRange(v.SelectionRange))
			var keyChildren []protocol.DocumentSymbol
			if v.IsMap {
				if rawKeys := mapKeysByScope[mapScopeKey{lowerMap: v.LowerName, funcName: fn.LowerName}]; len(rawKeys) > 0 {
					keyChildren = rawKeys
					vRange = expandRangeForChildren(fnRange, vRange, keyChildren)
					keyChildren = clampChildSymbols(vRange, keyChildren)
				}
			}
			children = append(children, protocol.DocumentSymbol{
				Name:           v.Name,
				Detail:         formatVarDetail(v),
				Kind:           varSymbolKind(v),
				Range:          vRange,
				SelectionRange: vSel,
				Children:       keyChildren,
			})
		}

		symbols = append(symbols, protocol.DocumentSymbol{
			Name:           fn.Name,
			Detail:         formatFuncParamsOnly(fn),
			Kind:           protocol.SymbolKindFunction,
			Range:          fnRange,
			SelectionRange: fnSel,
			Children:       children,
		})
	}

	// 2. Script-level Global/Const/Enum/Map variables.
	for _, v := range topLevelVars {
		if v.Name == "" {
			continue
		}
		vRange := toProtoRange(v.Range)
		vSel := clampRangeInside(vRange, toProtoRange(v.SelectionRange))
		var keyChildren []protocol.DocumentSymbol
		if rawKeys := mapKeysByScope[mapScopeKey{lowerMap: v.LowerName, funcName: ""}]; len(rawKeys) > 0 && v.IsMap {
			keyChildren = rawKeys
			vRange = expandRangeForChildren(docFullRange(doc), vRange, keyChildren)
			keyChildren = clampChildSymbols(vRange, keyChildren)
		}
		symbols = append(symbols, protocol.DocumentSymbol{
			Name:           v.Name,
			Detail:         formatVarDetail(v),
			Kind:           varSymbolKind(v),
			Range:          vRange,
			SelectionRange: vSel,
			Children:       keyChildren,
		})
	}

	// 3. `#Region ... #EndRegion` blocks.
	for _, reg := range doc.Regions {
		name := strings.TrimSpace(reg.Name)
		if name == "" {
			name = "#Region"
		}
		startLine := reg.StartLine
		endLine := max(reg.EndLine, startLine)
		startEndChar := 0
		endEndChar := 0
		if doc.Lines != nil {
			startEndChar = doc.Lines.LineUTF16Len(startLine)
			endEndChar = doc.Lines.LineUTF16Len(endLine)
		}
		fullRange := protocol.Range{
			Start: protocol.Position{Line: startLine, Character: 0},
			End:   protocol.Position{Line: endLine, Character: endEndChar},
		}
		selRange := protocol.Range{
			Start: protocol.Position{Line: startLine, Character: 0},
			End:   protocol.Position{Line: startLine, Character: startEndChar},
		}
		symbols = append(symbols, protocol.DocumentSymbol{
			Name:           name,
			Detail:         "#Region",
			Kind:           protocol.SymbolKindNamespace,
			Range:          fullRange,
			SelectionRange: selRange,
		})
	}

	slices.SortStableFunc(symbols, func(a, b protocol.DocumentSymbol) int {
		return cmp.Or(
			cmp.Compare(a.Range.Start.Line, b.Range.Start.Line),
			cmp.Compare(a.Range.Start.Character, b.Range.Start.Character),
		)
	})

	return symbols, nil
}

func varSymbolKind(v parser.VarDecl) protocol.SymbolKind {
	if v.IsConst {
		return protocol.SymbolKindConstant
	}
	if v.IsEnum {
		return protocol.SymbolKindEnumMember
	}
	if v.IsMap {
		return protocol.SymbolKindObject
	}
	return protocol.SymbolKindVariable
}

func formatVarDetail(v parser.VarDecl) string {
	var parts []string
	if len(v.Keywords) > 0 {
		parts = append(parts, strings.Join(v.Keywords, " "))
	} else {
		switch v.Scope {
		case parser.ScopeGlobal:
			parts = append(parts, "Global")
		case parser.ScopeLocal:
			parts = append(parts, "Local")
		case parser.ScopeParam:
			parts = append(parts, "Param")
		case parser.ScopeImplicitGlobal:
			parts = append(parts, "Global (implicit)")
		case parser.ScopeImplicitLocal:
			parts = append(parts, "Local (implicit)")
		}
	}
	if v.IsMap {
		parts = append(parts, "Map")
	}
	return strings.Join(parts, " ")
}

func formatParamDetail(p parser.ParamDecl) string {
	var parts []string
	if p.Const {
		parts = append(parts, "Const")
	}
	if p.ByRef {
		parts = append(parts, "ByRef")
	}
	parts = append(parts, "Param")
	if p.HasDefault && p.DefaultText != "" {
		parts = append(parts, "= "+p.DefaultText)
	}
	return strings.Join(parts, " ")
}

func docFullRange(doc *parser.Document) protocol.Range {
	if doc == nil || doc.Lines == nil || doc.Lines.LineCount() == 0 {
		return protocol.Range{}
	}
	lastLine := doc.Lines.LineCount() - 1
	return protocol.Range{
		Start: protocol.Position{Line: 0, Character: 0},
		End:   protocol.Position{Line: lastLine, Character: doc.Lines.LineUTF16Len(lastLine)},
	}
}

func posBefore(a, b protocol.Position) bool {
	if a.Line != b.Line {
		return a.Line < b.Line
	}
	return a.Character < b.Character
}

func clampRangeInside(outer, inner protocol.Range) protocol.Range {
	res := inner
	if posBefore(res.Start, outer.Start) {
		res.Start = outer.Start
	}
	if posBefore(outer.End, res.Start) {
		res.Start = outer.End
	}
	if posBefore(res.End, res.Start) {
		res.End = res.Start
	}
	if posBefore(outer.End, res.End) {
		res.End = outer.End
	}
	return res
}

// expandRangeForChildren ensures a Map variable's outer DocumentSymbol.Range spans all of its
// key children (without exceeding bound), satisfying VS Code's strict containment invariant.
func expandRangeForChildren(bound, base protocol.Range, children []protocol.DocumentSymbol) protocol.Range {
	out := base
	for _, ch := range children {
		if posBefore(ch.Range.Start, out.Start) && !posBefore(ch.Range.Start, bound.Start) {
			out.Start = ch.Range.Start
		}
		if posBefore(out.End, ch.Range.End) && !posBefore(bound.End, ch.Range.End) {
			out.End = ch.Range.End
		}
	}
	return out
}

func clampChildSymbols(parentRange protocol.Range, children []protocol.DocumentSymbol) []protocol.DocumentSymbol {
	out := make([]protocol.DocumentSymbol, len(children))
	for i, ch := range children {
		ch.Range = clampRangeInside(parentRange, ch.Range)
		ch.SelectionRange = clampRangeInside(ch.Range, ch.SelectionRange)
		out[i] = ch
	}
	return out
}

// handleWorkspaceSymbol implements `workspace/symbol`.
func (s *Server) handleWorkspaceSymbol(ctx context.Context, params protocol.WorkspaceSymbolParams) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	entries := s.ws.SearchWorkspaceSymbols(params.Query, defaultWorkspaceLimit)
	out := make([]protocol.SymbolInformation, 0, len(entries))
	for i, e := range entries {
		if i&255 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		out = append(out, protocol.SymbolInformation{
			Name:          e.Name,
			Kind:          e.Kind,
			ContainerName: e.ContainerName,
			Location: protocol.Location{
				URI:   e.URI,
				Range: toProtoRange(e.SelectionRange),
			},
		})
	}
	return out, nil
}

// handleDocumentLink implements `textDocument/documentLink`.
func (s *Server) handleDocumentLink(ctx context.Context, params protocol.DocumentLinkParams) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	doc, ok := s.ws.GetDocument(params.TextDocument.URI)
	if !ok || doc == nil {
		return []protocol.DocumentLink{}, nil
	}

	links := make([]protocol.DocumentLink, 0, len(doc.Includes))
	for _, inc := range doc.Includes {
		targetURI, resolved := s.ws.ResolveIncludeURI(doc.URI, inc)
		if !resolved {
			continue
		}
		links = append(links, protocol.DocumentLink{
			Range:   toProtoRange(inc.PathRange),
			Target:  targetURI,
			Tooltip: workspace.URIToPath(targetURI),
		})
	}
	return links, nil
}

// handleFoldingRange implements `textDocument/foldingRange`.
func (s *Server) handleFoldingRange(ctx context.Context, params protocol.FoldingRangeParams) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	doc, ok := s.ws.GetDocument(params.TextDocument.URI)
	if !ok || doc == nil {
		return []protocol.FoldingRange{}, nil
	}

	ranges := make([]protocol.FoldingRange, 0, len(doc.FoldBlocks))
	for _, fb := range doc.FoldBlocks {
		if fb.EndLine <= fb.StartLine {
			continue
		}
		var kind protocol.FoldingRangeKind
		switch fb.Kind {
		case "comment":
			kind = protocol.FoldingKindComment
		case "region":
			kind = protocol.FoldingKindRegion
		}
		ranges = append(ranges, protocol.FoldingRange{
			StartLine: fb.StartLine,
			EndLine:   fb.EndLine,
			Kind:      kind,
		})
	}
	return ranges, nil
}

func (s *Server) resolveRenameTarget(doc *parser.Document, pos protocol.Position) (lexer.Token, bool, bool) {
	if doc == nil {
		return lexer.Token{}, false, false
	}
	if isInsideComment(doc, pos.Line, pos.Character) {
		return lexer.Token{}, false, false
	}
	if doc.IncludeAt(pos.Line, pos.Character) != nil {
		return lexer.Token{}, false, false
	}

	tok, ok := doc.TokenAt(pos.Line, pos.Character)
	if !ok {
		return lexer.Token{}, false, false
	}

	switch tok.Kind {
	case lexer.TokenVariable:
		if len(tok.Text) <= 1 {
			return lexer.Token{}, false, false
		}
		// Reject built-in constants (e.g. $MB_OK, $GUI_EVENT_CLOSE).
		if s.builtins.IsBuiltin(tok.Text) {
			return lexer.Token{}, false, false
		}
		return tok, true, true

	case lexer.TokenIdent:
		if tok.Lower == "" || isAutoItKeyword(tok.Lower) || isPrecededByDot(doc, tok) {
			return lexer.Token{}, false, false
		}
		// Reject built-in functions, UDFs, keywords, and macros.
		if s.builtins.IsBuiltin(tok.Text) {
			return lexer.Token{}, false, false
		}
		return tok, false, true

	default:
		// Reject strings, numbers, macros (@...), directives (#...), punctuation, operators.
		return lexer.Token{}, false, false
	}
}

// handlePrepareRename implements `textDocument/prepareRename`.
func (s *Server) handlePrepareRename(ctx context.Context, params protocol.PrepareRenameParams) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if builtins.IsVirtualStubURI(params.TextDocument.URI) {
		return nil, nil
	}

	doc, ok := s.ws.GetDocument(params.TextDocument.URI)
	if !ok || doc == nil {
		return nil, nil
	}

	tok, _, valid := s.resolveRenameTarget(doc, params.Position)
	if !valid {
		return nil, nil
	}

	return &protocol.PrepareRenameResult{
		Range:       toProtoRange(tok.Range),
		Placeholder: tok.Text,
	}, nil
}

// handleRename implements `textDocument/rename`.
func (s *Server) handleRename(ctx context.Context, params protocol.RenameParams) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	uri := params.TextDocument.URI
	if builtins.IsVirtualStubURI(uri) {
		return nil, protocol.NewError(protocol.CodeInvalidParams, "cannot rename symbols in read-only virtual document")
	}
	doc, ok := s.ws.GetDocument(uri)
	if !ok || doc == nil {
		return nil, protocol.NewError(protocol.CodeInvalidParams, "document not found")
	}

	tok, isVar, valid := s.resolveRenameTarget(doc, params.Position)
	if !valid {
		return nil, protocol.NewError(protocol.CodeInvalidParams, "cannot rename this symbol")
	}

	newName, err := validateAndNormalizeRenameName(params.NewName, isVar)
	if err != nil {
		return nil, protocol.NewError(protocol.CodeInvalidParams, err.Error())
	}

	s.ws.EnsureIncludedIndexed(uri, defaultIncludeDepth)
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	locs, err := s.collectSymbolLocations(ctx, doc, uri, params.Position.Line, tok, true)
	if err != nil {
		return nil, err
	}
	changes := make(map[protocol.DocumentURI][]protocol.TextEdit)
	for _, loc := range locs {
		changes[loc.URI] = append(changes[loc.URI], protocol.TextEdit{
			Range:   loc.Range,
			NewText: newName,
		})
	}

	return &protocol.WorkspaceEdit{
		Changes: changes,
	}, nil
}

func validateAndNormalizeRenameName(raw string, isVar bool) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", fmt.Errorf("new name cannot be empty")
	}

	if isVar {
		if !strings.HasPrefix(name, "$") {
			name = "$" + name
		}
		if len(name) < 2 {
			return "", fmt.Errorf("invalid variable name %q", raw)
		}
		for i := 1; i < len(name); i++ {
			if !isIdentChar(name[i]) {
				return "", fmt.Errorf("invalid variable name %q", raw)
			}
		}
		return name, nil
	}

	if !isIdentStart(name[0]) {
		return "", fmt.Errorf("invalid identifier name %q", raw)
	}
	for i := 1; i < len(name); i++ {
		if !isIdentChar(name[i]) {
			return "", fmt.Errorf("invalid identifier name %q", raw)
		}
	}
	if isAutoItKeyword(strings.ToLower(name)) {
		return "", fmt.Errorf("cannot rename symbol to keyword %q", name)
	}
	return name, nil
}

func isIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isIdentChar(b byte) bool {
	return isIdentStart(b) || (b >= '0' && b <= '9')
}
