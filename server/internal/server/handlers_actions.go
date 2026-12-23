package server

import (
	"context"
	"fmt"
	"strings"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/builtins"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/lexer"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/parser"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/protocol"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/workspace"
)

// handleCodeAction implements `textDocument/codeAction`, offering `quickfix` actions
// to insert missing `#include <Header.au3>` directives for official AutoIt3 global
// constants and UDF/WinAPIEx functions in or near the requested range or diagnostics.
func (s *Server) handleCodeAction(ctx context.Context, params protocol.CodeActionParams) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	uri := params.TextDocument.URI
	if uri == "" || builtins.IsVirtualStubURI(uri) {
		return []protocol.CodeAction{}, nil
	}

	if !codeActionKindsAllowQuickFix(params.Context.Only) {
		return []protocol.CodeAction{}, nil
	}

	doc, ok := s.ws.GetDocument(uri)
	if !ok || doc == nil {
		return []protocol.CodeAction{}, nil
	}

	s.ws.EnsureIncludedIndexed(uri, defaultIncludeDepth)
	downward, siblings := s.ws.ScopedDocuments(uri)

	type headerEntry struct {
		header string
		diags  []protocol.Diagnostic
		seenD  map[int]struct{}
	}
	var ordered []*headerEntry
	byLowerHeader := make(map[string]*headerEntry)

	recordToken := func(tok lexer.Token, diagIdx int) {
		if tok.Kind != lexer.TokenVariable && tok.Kind != lexer.TokenIdent {
			return
		}
		if isInsideComment(doc, tok.Range.Start.Line, tok.Range.Start.Character) {
			return
		}
		if doc.IncludeAt(tok.Range.Start.Line, tok.Range.Start.Character) != nil {
			return
		}
		if tok.Kind == lexer.TokenVariable {
			if len(tok.Text) <= 1 {
				return
			}
			if isVariableDefinedInScope(doc, downward, siblings, tok.Range.Start.Line, tok.Lower) {
				return
			}
		} else {
			if tok.Lower == "" || isAutoItKeyword(tok.Lower) || isPrecededByDot(doc, tok) {
				return
			}
			if isFunctionDefinedInScope(doc, downward, siblings, tok.Lower) {
				return
			}
		}

		header := s.requiredIncludeForToken(tok)
		if header == "" {
			return
		}
		if docOrDownwardHasInclude(doc, downward, header) {
			return
		}

		lowerHeader := strings.ToLower(header)
		entry := byLowerHeader[lowerHeader]
		if entry == nil {
			entry = &headerEntry{
				header: header,
				seenD:  make(map[int]struct{}),
			}
			byLowerHeader[lowerHeader] = entry
			ordered = append(ordered, entry)
		}
		if diagIdx >= 0 && diagIdx < len(params.Context.Diagnostics) {
			if _, dup := entry.seenD[diagIdx]; !dup {
				entry.seenD[diagIdx] = struct{}{}
				entry.diags = append(entry.diags, params.Context.Diagnostics[diagIdx])
			}
		}
	}

	// 1. Inspect tokens overlapping or touching params.Range.
	for _, tok := range tokensInRange(doc, params.Range) {
		recordToken(tok, -1)
	}

	// 2. Inspect tokens covered by or referenced in params.Context.Diagnostics.
	for i, diag := range params.Context.Diagnostics {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		matchedAny := false
		for _, tok := range tokensInRange(doc, diag.Range) {
			recordToken(tok, i)
			matchedAny = true
		}
		// Fallback for line-level or slightly offset AU3Check diagnostics: match any symbol
		// token on the diagnostic's start line whose name appears in the diagnostic message.
		if diag.Message != "" {
			lowerMsg := strings.ToLower(diag.Message)
			for _, tok := range tokensOnLine(doc, diag.Range.Start.Line) {
				if tok.Kind != lexer.TokenVariable && tok.Kind != lexer.TokenIdent {
					continue
				}
				if tok.Lower != "" && strings.Contains(lowerMsg, tok.Lower) {
					recordToken(tok, i)
					matchedAny = true
				}
			}
		}
		_ = matchedAny
	}

	if len(ordered) == 0 {
		return []protocol.CodeAction{}, nil
	}

	anchor := computeIncludeInsertAnchor(doc)
	actions := make([]protocol.CodeAction, 0, len(ordered))
	for _, item := range ordered {
		edit := anchor.editFor(item.header)
		actions = append(actions, protocol.CodeAction{
			Title:       fmt.Sprintf("Add #include <%s>", item.header),
			Kind:        protocol.CodeActionQuickFix,
			Diagnostics: item.diags,
			IsPreferred: true,
			Edit: &protocol.WorkspaceEdit{
				Changes: map[protocol.DocumentURI][]protocol.TextEdit{
					uri: {edit},
				},
			},
		})
	}
	return actions, nil
}

func codeActionKindsAllowQuickFix(only []protocol.CodeActionKind) bool {
	if len(only) == 0 {
		return true
	}
	for _, k := range only {
		s := strings.ToLower(strings.TrimSpace(string(k)))
		if s == "" || s == string(protocol.CodeActionQuickFix) || strings.HasPrefix(s, string(protocol.CodeActionQuickFix)+".") {
			return true
		}
	}
	return false
}

func (s *Server) requiredIncludeForToken(tok lexer.Token) string {
	switch tok.Kind {
	case lexer.TokenVariable:
		if sym, ok := s.ws.StdlibConstant(tok.Lower); ok && sym.Header != "" {
			return sym.Header
		}
		if comp, ok := s.builtins.LookupCompletion(tok.Text); ok && comp.RequiredInclude != "" {
			return comp.RequiredInclude
		}
		if hov, ok := s.builtins.LookupHover(tok.Text); ok && hov.RequiredInclude != "" {
			return hov.RequiredInclude
		}
		return ""

	case lexer.TokenIdent:
		if sym, ok := s.ws.StdlibFunction(tok.Lower); ok && sym.Header != "" {
			return sym.Header
		}
		if sig, ok := s.builtins.LookupFunction(tok.Text); ok && sig.RequiredInclude != "" {
			return sig.RequiredInclude
		}
		if comp, ok := s.builtins.LookupCompletion(tok.Text); ok && comp.RequiredInclude != "" {
			return comp.RequiredInclude
		}
		if hov, ok := s.builtins.LookupHover(tok.Text); ok && hov.RequiredInclude != "" {
			return hov.RequiredInclude
		}
		return ""

	default:
		return ""
	}
}

func isVariableDefinedInScope(doc *parser.Document, downward, siblings []*parser.Document, line int, lowerName string) bool {
	if doc == nil || lowerName == "" {
		return false
	}
	if enclosing := doc.EnclosingFunction(line); enclosing != nil {
		for _, p := range enclosing.Params {
			if p.LowerName == lowerName {
				return true
			}
		}
		for _, v := range doc.Variables {
			if v.LowerName == lowerName && v.FuncName == enclosing.LowerName && isLocalVarScope(v.Scope) {
				return true
			}
		}
	}
	for _, v := range doc.Variables {
		if v.LowerName == lowerName && isGlobalVarDecl(v) {
			return true
		}
	}
	selfKey := workspace.CanonicalURI(doc.URI)
	for _, d := range downward {
		if d == nil || workspace.CanonicalURI(d.URI) == selfKey {
			continue
		}
		for _, v := range d.Variables {
			if v.LowerName == lowerName && isGlobalVarDecl(v) {
				return true
			}
		}
	}
	for _, d := range siblings {
		if d == nil {
			continue
		}
		for _, v := range d.Variables {
			if v.LowerName == lowerName && isGlobalVarDecl(v) {
				return true
			}
		}
	}
	return false
}

func isFunctionDefinedInScope(doc *parser.Document, downward, siblings []*parser.Document, lowerName string) bool {
	if doc == nil || lowerName == "" {
		return false
	}
	for _, fn := range doc.Functions {
		if fn.LowerName == lowerName {
			return true
		}
	}
	selfKey := workspace.CanonicalURI(doc.URI)
	for _, d := range downward {
		if d == nil || workspace.CanonicalURI(d.URI) == selfKey {
			continue
		}
		for _, fn := range d.Functions {
			if fn.LowerName == lowerName {
				return true
			}
		}
	}
	for _, d := range siblings {
		if d == nil {
			continue
		}
		for _, fn := range d.Functions {
			if fn.LowerName == lowerName {
				return true
			}
		}
	}
	return false
}

func tokensInRange(doc *parser.Document, r protocol.Range) []lexer.Token {
	if doc == nil || len(doc.Tokens) == 0 {
		return nil
	}

	var out []lexer.Token
	seen := make(map[int]struct{})

	add := func(tok lexer.Token) {
		if tok.Kind == lexer.TokenNewline || tok.Kind == lexer.TokenEOF {
			return
		}
		if _, dup := seen[tok.Range.Start.Offset]; dup {
			return
		}
		seen[tok.Range.Start.Offset] = struct{}{}
		out = append(out, tok)
	}

	if tok, ok := doc.TokenAt(r.Start.Line, r.Start.Character); ok {
		add(tok)
	}
	if r.End != r.Start {
		if tok, ok := doc.TokenAt(r.End.Line, r.End.Character); ok {
			add(tok)
		}
	}

	startPos := lexer.Position{Line: r.Start.Line, Character: r.Start.Character}
	endPos := lexer.Position{Line: r.End.Line, Character: r.End.Character}

	for _, tok := range doc.Tokens {
		if tok.Kind == lexer.TokenNewline || tok.Kind == lexer.TokenEOF {
			continue
		}
		if tok.Range.Start.After(endPos) {
			break
		}
		if tok.Range.End.Before(startPos) {
			continue
		}
		add(tok)
	}
	return out
}

func tokensOnLine(doc *parser.Document, line int) []lexer.Token {
	if doc == nil || len(doc.Tokens) == 0 || line < 0 {
		return nil
	}
	var out []lexer.Token
	for _, tok := range doc.Tokens {
		if tok.Kind == lexer.TokenNewline || tok.Kind == lexer.TokenEOF {
			continue
		}
		if tok.Range.Start.Line > line {
			break
		}
		if tok.Range.Start.Line == line {
			out = append(out, tok)
		}
	}
	return out
}
