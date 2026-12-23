package server

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/builtins"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/lexer"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/parser"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/protocol"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/workspace"
)

const maxHoverMapKeys = 30

// handleCompletion implements `textDocument/completion`.
func (s *Server) handleCompletion(ctx context.Context, params protocol.CompletionParams) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	empty := &protocol.CompletionList{
		IsIncomplete: false,
		Items:        []protocol.CompletionItem{},
	}

	uri := params.TextDocument.URI
	pos := params.Position
	doc, ok := s.ws.GetDocument(uri)
	if !ok || doc == nil {
		return empty, nil
	}

	if isInsideComment(doc, pos.Line, pos.Character) {
		return empty, nil
	}

	linePrefix := lineTextBeforeCursor(doc, pos.Line, pos.Character)

	// Inside a string literal: only offer Send() key commands when typing `{...`.
	if isInsideAutoItString(linePrefix) {
		items, err := s.completeSendKeys(ctx, linePrefix)
		if err != nil {
			return nil, err
		}
		if len(items) > 0 {
			return &protocol.CompletionList{
				IsIncomplete: false,
				Items:        items,
			}, nil
		}
		return empty, nil
	}

	// 1. `$map.` dot-access -> Map keys from Workspace.MapKeysFor.
	if mapName, isMapDot := extractDotMapAccess(linePrefix); isMapDot {
		funcName := ""
		if fn := doc.EnclosingFunction(pos.Line); fn != nil {
			funcName = fn.LowerName
		}
		keys := s.ws.MapKeysFor(uri, strings.ToLower(mapName), funcName)
		items := make([]protocol.CompletionItem, 0, len(keys))
		for i, key := range keys {
			if i&255 == 0 && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			items = append(items, protocol.CompletionItem{
				Label:    key,
				Kind:     protocol.CompletionKindProperty,
				Detail:   fmt.Sprintf("Map key of %s", mapName),
				SortText: "0_" + strings.ToLower(key),
			})
		}
		return &protocol.CompletionList{
			IsIncomplete: false,
			Items:        items,
		}, nil
	}

	// Non-map dot access (e.g. `$obj.Method.` or `GetObj().`): avoid polluting with global symbols.
	if endsWithDotAccess(linePrefix) {
		return empty, nil
	}

	triggerChar := ""
	if params.Context != nil {
		triggerChar = params.Context.TriggerCharacter
	}

	sigil := leadingPrefixSigil(linePrefix)
	if sigil == 0 && len(triggerChar) == 1 {
		switch triggerChar[0] {
		case '#', '@', '$':
			sigil = triggerChar[0]
		}
	}

	autoInclude := s.getSettings().Completion.AutoInsertInclude

	var (
		items []protocol.CompletionItem
		err   error
	)
	switch sigil {
	case '#':
		items, err = s.completeDirectives(ctx)
	case '@':
		items, err = s.completeMacros(ctx)
	case '$':
		items, err = s.completeVariables(ctx, doc, uri, pos.Line, autoInclude)
	default:
		items, err = s.completeGeneral(ctx, doc, uri, autoInclude)
	}
	if err != nil {
		return nil, err
	}
	return &protocol.CompletionList{
		IsIncomplete: false,
		Items:        items,
	}, nil
}

// handleCompletionResolve implements `completionItem/resolve`, lazily populating
// rich Markdown documentation for stdlib and built-in items so `textDocument/completion`
// responses avoid materializing megabytes of unused docs on every keystroke.
func (s *Server) handleCompletionResolve(ctx context.Context, item protocol.CompletionItem) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if item.Documentation != nil || item.Label == "" {
		return item, nil
	}

	// Only attach stdlib/builtin docs when the item is not a user-scoped symbol
	// (user locals/doc/downward/sibling items carry sort prefixes "0_".."3_").
	isBuiltinOrStdlib := item.SortText == "" ||
		strings.HasPrefix(item.SortText, "4_") ||
		strings.HasPrefix(item.Label, "#") ||
		strings.HasPrefix(item.Label, "@") ||
		strings.HasPrefix(item.Label, "{")
	if !isBuiltinOrStdlib {
		return item, nil
	}

	lower := strings.ToLower(item.Label)
	if strings.HasPrefix(item.Label, "$") {
		if sym, ok := s.ws.StdlibConstant(lower); ok {
			docText := formatStdlibConstantMarkdown(sym)
			if sym.DocComment == "" {
				if be, found := s.builtins.LookupCompletion(sym.Name); found && be.Documentation != "" {
					docText = be.Documentation
				}
			}
			if docText != "" {
				item.Documentation = protocol.MarkupContent{
					Kind:  protocol.MarkupKindMarkdown,
					Value: docText,
				}
				return item, nil
			}
		}
	} else if item.Kind == protocol.CompletionKindFunction {
		if sym, ok := s.ws.StdlibFunction(lower); ok {
			docText := formatStdlibFuncMarkdown(sym)
			if sym.DocComment == "" {
				if be, found := s.builtins.LookupCompletion(sym.Name); found && be.Documentation != "" {
					docText = be.Documentation
				}
			}
			if docText != "" {
				item.Documentation = protocol.MarkupContent{
					Kind:  protocol.MarkupKindMarkdown,
					Value: docText,
				}
				return item, nil
			}
		}
	}

	if entry, ok := s.builtins.LookupCompletion(item.Label); ok && entry.Documentation != "" {
		item.Documentation = protocol.MarkupContent{
			Kind:  protocol.MarkupKindMarkdown,
			Value: entry.Documentation,
		}
	}
	return item, nil
}

func (s *Server) completeSendKeys(ctx context.Context, linePrefix string) ([]protocol.CompletionItem, error) {
	// Check if the current token inside the string starts with `{`.
	i := len(linePrefix) - 1
	for i >= 0 && (isIdentChar(linePrefix[i]) || linePrefix[i] == ' ') {
		i--
	}
	if i < 0 || linePrefix[i] != '{' {
		return nil, nil
	}

	var items []protocol.CompletionItem
	for idx, entry := range s.builtins.Completions() {
		if idx&255 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !strings.HasPrefix(entry.Label, "{") {
			continue
		}
		items = append(items, builtinToCompletionItem(entry, "0_", nil))
	}
	return items, nil
}

func (s *Server) completeDirectives(ctx context.Context) ([]protocol.CompletionItem, error) {
	all := s.builtins.Completions()
	items := make([]protocol.CompletionItem, 0, 64)
	for i, entry := range all {
		if i&255 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !strings.HasPrefix(entry.Label, "#") {
			continue
		}
		items = append(items, builtinToCompletionItem(entry, "0_", nil))
	}
	return items, nil
}

func (s *Server) completeMacros(ctx context.Context) ([]protocol.CompletionItem, error) {
	all := s.builtins.Completions()
	items := make([]protocol.CompletionItem, 0, 128)
	for i, entry := range all {
		if i&255 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !strings.HasPrefix(entry.Label, "@") {
			continue
		}
		items = append(items, builtinToCompletionItem(entry, "0_", nil))
	}
	return items, nil
}

func (s *Server) completeVariables(ctx context.Context, doc *parser.Document, uri protocol.DocumentURI, line int, autoInclude bool) ([]protocol.CompletionItem, error) {
	seen := make(map[string]struct{})
	items := make([]protocol.CompletionItem, 0, 256)

	addVar := func(name, lower, detail string, kind protocol.CompletionItemKind, sortPrefix string) {
		if lower == "" || len(name) <= 1 {
			return
		}
		if _, dup := seen[lower]; dup {
			return
		}
		seen[lower] = struct{}{}
		items = append(items, protocol.CompletionItem{
			Label:    name,
			Kind:     kind,
			Detail:   detail,
			SortText: sortPrefix + lower,
		})
	}

	// 1. Enclosing function parameters and local/static/implicit-local variables.
	if enclosing := doc.EnclosingFunction(line); enclosing != nil {
		for _, p := range enclosing.Params {
			kind := protocol.CompletionKindVariable
			if p.Const {
				kind = protocol.CompletionKindConstant
			}
			addVar(p.Name, p.LowerName, formatParamDetail(p), kind, "0_")
		}
		for _, v := range doc.Variables {
			if v.FuncName == enclosing.LowerName && isLocalVarScope(v.Scope) {
				addVar(v.Name, v.LowerName, formatVarDetail(v), varCompletionKind(v), "0_")
			}
		}
	}

	// 2. Current document global/const/enum/script-level variables.
	for _, v := range doc.Variables {
		if isGlobalVarDecl(v) {
			addVar(v.Name, v.LowerName, formatVarDetail(v), varCompletionKind(v), "1_")
		}
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// 3. Downward `#include` documents and sibling modules.
	selfKey := workspace.CanonicalURI(doc.URI)
	downward, siblings := s.ws.ScopedDocuments(uri)

	for _, d := range downward {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if d == nil || workspace.CanonicalURI(d.URI) == selfKey {
			continue
		}
		srcFile := displayFileName(d.URI)
		for _, v := range d.Variables {
			if isGlobalVarDecl(v) {
				detail := formatVarDetail(v)
				if srcFile != "" {
					detail += " (" + srcFile + ")"
				}
				addVar(v.Name, v.LowerName, detail, varCompletionKind(v), "2_")
			}
		}
	}

	for _, d := range siblings {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if d == nil {
			continue
		}
		srcFile := displayFileName(d.URI)
		for _, v := range d.Variables {
			if isGlobalVarDecl(v) {
				detail := formatVarDetail(v)
				if srcFile != "" {
					detail += " (" + srcFile + ")"
				}
				addVar(v.Name, v.LowerName, detail, varCompletionKind(v), "3_")
			}
		}
	}

	// 4. Local AutoIt3 stdlib constants (`Include\*.au3`); rich docs are resolved lazily.
	var incEdits *includeEditBuilder
	if autoInclude {
		incEdits = newIncludeEditBuilder(doc, downward)
	}
	for i, sym := range s.ws.AllStdlibConstants() {
		if i&255 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if sym.LowerName == "" || len(sym.Name) <= 1 {
			continue
		}
		if _, dup := seen[sym.LowerName]; dup {
			continue
		}
		seen[sym.LowerName] = struct{}{}

		header := sym.Header
		if autoInclude && header == "" {
			if be, ok := s.builtins.LookupCompletion(sym.Name); ok {
				header = be.RequiredInclude
			}
		}

		var addEdits []protocol.TextEdit
		if incEdits != nil && header != "" {
			addEdits = incEdits.editsFor(header)
		}

		kind := protocol.CompletionKindConstant
		if sym.IsEnum {
			kind = protocol.CompletionKindEnumMember
		}
		items = append(items, protocol.CompletionItem{
			Label:               sym.Name,
			Kind:                kind,
			Detail:              formatStdlibConstantDetail(sym),
			SortText:            "4_" + sym.LowerName,
			AdditionalTextEdits: addEdits,
		})
	}

	// 5. Built-in / curated offline official constants (`$...`), with optional auto-include edit.
	for i, entry := range s.builtins.Completions() {
		if i&255 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !strings.HasPrefix(entry.Label, "$") {
			continue
		}
		lower := strings.ToLower(entry.Label)
		if _, dup := seen[lower]; dup {
			continue
		}
		seen[lower] = struct{}{}

		var addEdits []protocol.TextEdit
		if incEdits != nil && entry.RequiredInclude != "" {
			addEdits = incEdits.editsFor(entry.RequiredInclude)
		}
		items = append(items, builtinToCompletionItem(entry, "4_", addEdits))
	}

	return items, nil
}

func (s *Server) completeGeneral(ctx context.Context, doc *parser.Document, uri protocol.DocumentURI, autoInclude bool) ([]protocol.CompletionItem, error) {
	seen := make(map[string]struct{})
	items := make([]protocol.CompletionItem, 0, 512)

	addFunc := func(fn parser.FuncDecl, srcURI protocol.DocumentURI, sortPrefix string) {
		if fn.LowerName == "" {
			return
		}
		if _, dup := seen[fn.LowerName]; dup {
			return
		}
		seen[fn.LowerName] = struct{}{}

		detail := formatFuncSignature(fn)
		if srcURI != "" && workspace.CanonicalURI(srcURI) != workspace.CanonicalURI(doc.URI) {
			if base := displayFileName(srcURI); base != "" {
				detail += " — " + base
			}
		}
		var docContent any
		if fn.DocComment != "" {
			docContent = protocol.MarkupContent{
				Kind:  protocol.MarkupKindMarkdown,
				Value: fn.DocComment,
			}
		}
		items = append(items, protocol.CompletionItem{
			Label:         fn.Name,
			Kind:          protocol.CompletionKindFunction,
			Detail:        detail,
			Documentation: docContent,
			SortText:      sortPrefix + fn.LowerName,
		})
	}

	// 1. Current document functions.
	for _, fn := range doc.Functions {
		addFunc(fn, doc.URI, "0_")
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// 2. Downward `#include` functions.
	selfKey := workspace.CanonicalURI(doc.URI)
	downward, siblings := s.ws.ScopedDocuments(uri)

	for _, d := range downward {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if d == nil || workspace.CanonicalURI(d.URI) == selfKey {
			continue
		}
		for _, fn := range d.Functions {
			addFunc(fn, d.URI, "1_")
		}
	}

	// 3. Sibling module functions.
	for _, d := range siblings {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if d == nil {
			continue
		}
		for _, fn := range d.Functions {
			addFunc(fn, d.URI, "2_")
		}
	}

	// 4. Other workspace-indexed functions (direct funcIndex snapshot; avoids SearchWorkspaceSymbols).
	for i, sym := range s.ws.AllFunctions() {
		if i&255 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if sym.Func == nil {
			continue
		}
		addFunc(*sym.Func, sym.URI, "3_")
	}

	// 5. Local AutoIt3 stdlib UDF / WinAPIEx functions (`Include\*.au3`); docs resolved lazily.
	var incEdits *includeEditBuilder
	if autoInclude {
		incEdits = newIncludeEditBuilder(doc, downward)
	}
	for i, sym := range s.ws.AllStdlibFunctions() {
		if i&255 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if sym.LowerName == "" {
			continue
		}
		if _, dup := seen[sym.LowerName]; dup {
			continue
		}
		seen[sym.LowerName] = struct{}{}

		header := sym.Header
		if autoInclude && header == "" {
			if be, ok := s.builtins.LookupCompletion(sym.Name); ok {
				header = be.RequiredInclude
			}
		}
		detail := sym.Signature
		if header != "" {
			if detail != "" {
				detail += " — " + header
			} else {
				detail = "(Requires: #include <" + header + ">)"
			}
		}

		var addEdits []protocol.TextEdit
		if incEdits != nil && header != "" {
			addEdits = incEdits.editsFor(header)
		}

		items = append(items, protocol.CompletionItem{
			Label:               sym.Name,
			Kind:                protocol.CompletionKindFunction,
			Detail:              detail,
			SortText:            "4_" + sym.LowerName,
			AdditionalTextEdits: addEdits,
		})
	}

	// 6. Built-in functions, UDFs, WinAPIEx functions, and AutoIt3 keywords.
	for i, entry := range s.builtins.Completions() {
		if i&255 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if entry.Label == "" {
			continue
		}
		first := entry.Label[0]
		if first == '#' || first == '@' || first == '$' || first == '{' {
			continue
		}
		lower := strings.ToLower(entry.Label)
		if _, dup := seen[lower]; dup {
			continue
		}
		seen[lower] = struct{}{}

		var addEdits []protocol.TextEdit
		if incEdits != nil && entry.RequiredInclude != "" {
			addEdits = incEdits.editsFor(entry.RequiredInclude)
		}
		items = append(items, builtinToCompletionItem(entry, "4_", addEdits))
	}

	return items, nil
}

func varCompletionKind(v parser.VarDecl) protocol.CompletionItemKind {
	if v.IsConst {
		return protocol.CompletionKindConstant
	}
	if v.IsEnum {
		return protocol.CompletionKindEnumMember
	}
	return protocol.CompletionKindVariable
}

func builtinToCompletionItem(entry builtins.CompletionEntry, sortPrefix string, addEdits []protocol.TextEdit) protocol.CompletionItem {
	item := protocol.CompletionItem{
		Label:               entry.Label,
		Kind:                protocol.CompletionItemKind(entry.Kind),
		Detail:              entry.Detail,
		SortText:            sortPrefix + strings.ToLower(entry.Label),
		AdditionalTextEdits: addEdits,
	}
	if entry.InsertText != "" {
		item.InsertText = entry.InsertText
		if entry.IsSnippet {
			item.InsertTextFormat = protocol.InsertTextFormatSnippet
		} else {
			item.InsertTextFormat = protocol.InsertTextFormatPlainText
		}
	}
	return item
}

type includeInsertAnchor struct {
	pos       protocol.Position
	prefixNew bool
}

// computeIncludeInsertAnchor locates the insertion point right after the last
// existing `#include` / `#include-once` line when present; otherwise after any
// leading file-header comments (`;` / `#cs..#ce`), `#AutoIt3Wrapper_*` / `#Region`
// wrapper blocks, `#RequireAdmin`, `#NoTrayIcon`, and `#pragma` directives at the
// top of the file.
func computeIncludeInsertAnchor(doc *parser.Document) includeInsertAnchor {
	insertLine := 0
	hasExistingInclude := false

	if doc != nil {
		for _, inc := range doc.Includes {
			hasExistingInclude = true
			if next := inc.Range.End.Line + 1; next > insertLine {
				insertLine = next
			}
		}
		if doc.HasIncludeOnce {
			for _, tok := range doc.Tokens {
				if tok.Kind == lexer.TokenDirective && tok.Lower == "#include-once" {
					hasExistingInclude = true
					if next := tok.Range.End.Line + 1; next > insertLine {
						insertLine = next
					}
				}
			}
		}
		if !hasExistingInclude {
			insertLine = findPreambleEndLine(doc)
		}
	}

	if doc != nil && doc.Lines != nil && doc.Lines.LineCount() > 0 && insertLine >= doc.Lines.LineCount() {
		lastLine := doc.Lines.LineCount() - 1
		endChar := doc.Lines.LineUTF16Len(lastLine)
		return includeInsertAnchor{
			pos:       protocol.Position{Line: lastLine, Character: endChar},
			prefixNew: true,
		}
	}

	return includeInsertAnchor{
		pos: protocol.Position{Line: insertLine, Character: 0},
	}
}

func (a includeInsertAnchor) editFor(header string) protocol.TextEdit {
	newText := "#include <" + header + ">\n"
	if a.prefixNew {
		newText = "\n#include <" + header + ">"
	}
	return protocol.TextEdit{
		Range:   protocol.Range{Start: a.pos, End: a.pos},
		NewText: newText,
	}
}

// includeEditBuilder computes the document's include insertion anchor at most once
// per completion request and memoizes header presence and TextEdit slices by header name.
type includeEditBuilder struct {
	doc            *parser.Document
	downward       []*parser.Document
	anchorComputed bool
	anchor         includeInsertAnchor
	hasHeader      map[string]bool
	editCache      map[string][]protocol.TextEdit
}

func newIncludeEditBuilder(doc *parser.Document, downward []*parser.Document) *includeEditBuilder {
	return &includeEditBuilder{
		doc:       doc,
		downward:  downward,
		hasHeader: make(map[string]bool),
		editCache: make(map[string][]protocol.TextEdit),
	}
}

func (b *includeEditBuilder) editsFor(header string) []protocol.TextEdit {
	if strings.TrimSpace(header) == "" {
		return nil
	}
	key := strings.ToLower(header)
	if has, cached := b.hasHeader[key]; cached {
		if has {
			return nil
		}
		return b.editCache[key]
	}
	has := docOrDownwardHasInclude(b.doc, b.downward, header)
	b.hasHeader[key] = has
	if has {
		return nil
	}
	if !b.anchorComputed {
		b.anchor = computeIncludeInsertAnchor(b.doc)
		b.anchorComputed = true
	}
	edits := []protocol.TextEdit{b.anchor.editFor(header)}
	b.editCache[key] = edits
	return edits
}

// docHasInclude checks case-insensitively whether doc already includes header.
func docHasInclude(doc *parser.Document, header string) bool {
	if doc == nil || strings.TrimSpace(header) == "" {
		return false
	}
	target := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(header), `\`, "/"))
	targetHasSlash := strings.Contains(target, "/")

	for _, inc := range doc.Includes {
		incPath := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(inc.Path), `\`, "/"))
		if incPath == "" {
			continue
		}
		if incPath == target {
			return true
		}
		if !targetHasSlash && path.Base(incPath) == target {
			return true
		}
	}
	return false
}

// docOrDownwardHasInclude checks case-insensitively whether header is already included
// directly in doc OR transitively via any document in doc's downward include closure
// (or matches doc/downward's own filename).
func docOrDownwardHasInclude(doc *parser.Document, downward []*parser.Document, header string) bool {
	if strings.TrimSpace(header) == "" {
		return false
	}
	if docHasInclude(doc, header) {
		return true
	}
	if doc != nil && uriMatchesHeader(doc.URI, header) {
		return true
	}
	for _, d := range downward {
		if d == nil {
			continue
		}
		if uriMatchesHeader(d.URI, header) || docHasInclude(d, header) {
			return true
		}
	}
	return false
}

func uriMatchesHeader(uri protocol.DocumentURI, header string) bool {
	target := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(header), `\`, "/"))
	if target == "" || uri == "" {
		return false
	}
	p := workspace.URIToPath(uri)
	if p == "" {
		p = uri
	}
	norm := strings.ToLower(strings.ReplaceAll(p, `\`, "/"))
	if strings.Contains(target, "/") {
		return norm == target || strings.HasSuffix(norm, "/"+target)
	}
	return path.Base(norm) == target
}

func findPreambleEndLine(doc *parser.Document) int {
	if doc == nil || doc.Lines == nil || doc.Lines.LineCount() == 0 {
		return 0
	}

	lineCount := doc.Lines.LineCount()

	// Map starting lines of `#cs..#ce` / `#comments-start..#comments-end` blocks to their end lines.
	commentBlockEnd := make(map[int]int)
	for _, c := range doc.Comments {
		if strings.HasPrefix(c.Text, "#") {
			if prev, ok := commentBlockEnd[c.Range.Start.Line]; !ok || c.Range.End.Line > prev {
				commentBlockEnd[c.Range.Start.Line] = c.Range.End.Line
			}
		}
	}

	// Map starting lines of `#Region ... #EndRegion` blocks to their RegionBlock.
	regionByStart := make(map[int]parser.RegionBlock, len(doc.Regions))
	for _, reg := range doc.Regions {
		if prev, ok := regionByStart[reg.StartLine]; !ok || reg.EndLine > prev.EndLine {
			regionByStart[reg.StartLine] = reg
		}
	}

	// Map directive line -> logical end line (handles `_` line continuations).
	directiveLineEnd := make(map[int]int)
	for i := 0; i < len(doc.Tokens); i++ {
		tok := doc.Tokens[i]
		if tok.Kind != lexer.TokenDirective {
			continue
		}
		startLine := tok.Range.Start.Line
		endLine := tok.Range.End.Line
		for j := i + 1; j < len(doc.Tokens); j++ {
			if doc.Tokens[j].Kind == lexer.TokenNewline || doc.Tokens[j].Kind == lexer.TokenEOF {
				break
			}
			if doc.Tokens[j].Range.End.Line > endLine {
				endLine = doc.Tokens[j].Range.End.Line
			}
		}
		if prev, ok := directiveLineEnd[startLine]; !ok || endLine > prev {
			directiveLineEnd[startLine] = endLine
		}
	}

	lastPreambleEnd := 0
	for line := 0; line < lineCount; {
		trimmed := strings.TrimSpace(doc.Lines.LineText(line))
		if trimmed == "" {
			line++
			continue
		}
		if endLine, ok := commentBlockEnd[line]; ok {
			line = endLine + 1
			lastPreambleEnd = line
			continue
		}
		if strings.HasPrefix(trimmed, ";") {
			line++
			lastPreambleEnd = line
			continue
		}
		if reg, ok := regionByStart[line]; ok && isPreambleRegionBlock(doc, reg, commentBlockEnd) {
			line = reg.EndLine + 1
			lastPreambleEnd = line
			continue
		}
		if isPreambleDirectiveLine(trimmed) {
			endLine := line
			if mapped, ok := directiveLineEnd[line]; ok && mapped > endLine {
				endLine = mapped
			}
			line = endLine + 1
			lastPreambleEnd = line
			continue
		}
		break
	}

	return lastPreambleEnd
}

func isPreambleRegionBlock(doc *parser.Document, reg parser.RegionBlock, commentBlockEnd map[int]int) bool {
	if doc == nil || doc.Lines == nil || reg.EndLine <= reg.StartLine {
		return false
	}
	for line := reg.StartLine + 1; line < reg.EndLine; {
		trimmed := strings.TrimSpace(doc.Lines.LineText(line))
		if trimmed == "" || strings.HasPrefix(trimmed, ";") {
			line++
			continue
		}
		if endLine, ok := commentBlockEnd[line]; ok {
			line = endLine + 1
			continue
		}
		dir := leadingDirectiveLower(trimmed)
		if dir == "#region" || dir == "#endregion" || isPreambleDirectiveLower(dir) {
			line++
			continue
		}
		return false
	}
	return true
}

func isPreambleDirectiveLine(trimmed string) bool {
	return isPreambleDirectiveLower(leadingDirectiveLower(trimmed))
}

func leadingDirectiveLower(trimmed string) string {
	if !strings.HasPrefix(trimmed, "#") {
		return ""
	}
	end := 1
	for end < len(trimmed) {
		c := trimmed[end]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			end++
			continue
		}
		break
	}
	if end <= 1 {
		return ""
	}
	return strings.ToLower(trimmed[:end])
}

func isPreambleDirectiveLower(dir string) bool {
	if dir == "" {
		return false
	}
	if strings.HasPrefix(dir, "#autoit3wrapper_") ||
		strings.HasPrefix(dir, "#au3stripper_") ||
		strings.HasPrefix(dir, "#tidy_") ||
		strings.HasPrefix(dir, "#obfuscator_") {
		return true
	}
	switch dir {
	case "#requireadmin", "#notrayicon", "#pragma":
		return true
	default:
		return false
	}
}

func formatStdlibConstantDetail(sym workspace.StdlibSymbol) string {
	if sym.Detail != "" && sym.Header != "" {
		return sym.Detail + " (" + sym.Header + ")"
	}
	if sym.Detail != "" {
		return sym.Detail
	}
	if sym.Header != "" {
		return "(" + sym.Header + ")"
	}
	return "Global Const"
}

func formatStdlibConstantMarkdown(sym workspace.StdlibSymbol) string {
	var b strings.Builder
	if sym.Signature != "" {
		b.WriteString("```autoit\n")
		b.WriteString(sym.Signature)
		b.WriteString("\n```")
	}
	if sym.DocComment != "" {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(sym.DocComment)
	}
	if sym.Header != "" {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString("```autoit\n#include <")
		b.WriteString(sym.Header)
		b.WriteString(">\n```")
	}
	return b.String()
}

func formatStdlibFuncMarkdown(sym workspace.StdlibSymbol) string {
	var b strings.Builder
	if sym.Signature != "" {
		b.WriteString("```autoit\n")
		b.WriteString(sym.Signature)
		b.WriteString("\n```")
	}
	if sym.DocComment != "" {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(sym.DocComment)
	}
	if sym.Header != "" {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString("```autoit\n#include <")
		b.WriteString(sym.Header)
		b.WriteString(">\n```")
	}
	return b.String()
}

// handleHover implements `textDocument/hover`.
func (s *Server) handleHover(ctx context.Context, params protocol.HoverParams) (any, error) {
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

	// 1. Cursor on `#include` -> show resolved path and resolution status.
	if inc := doc.IncludeAt(pos.Line, pos.Character); inc != nil {
		r := toProtoRange(inc.Range)
		var b strings.Builder
		b.WriteString("```autoit\n#include ")
		if inc.RawPath != "" {
			b.WriteString(inc.RawPath)
		} else if inc.IsLibrary {
			b.WriteString("<" + inc.Path + ">")
		} else {
			b.WriteString(`"` + inc.Path + `"`)
		}
		b.WriteString("\n```\n\n")

		if targetURI, resolved := s.ws.ResolveIncludeURI(doc.URI, *inc); resolved {
			targetPath := workspace.URIToPath(targetURI)
			if targetPath == "" {
				targetPath = targetURI
			}
			b.WriteString("Resolved: `")
			b.WriteString(targetPath)
			b.WriteString("`")
		} else {
			b.WriteString("Unresolved include file")
		}

		return &protocol.Hover{
			Contents: protocol.MarkupContent{
				Kind:  protocol.MarkupKindMarkdown,
				Value: b.String(),
			},
			Range: &r,
		}, nil
	}

	tok, ok := doc.TokenAt(pos.Line, pos.Character)
	if !ok {
		return nil, nil
	}

	tokRange := toProtoRange(tok.Range)

	switch tok.Kind {
	case lexer.TokenVariable:
		if md := s.hoverForUserVariable(doc, uri, pos.Line, tok.Lower); md != "" {
			return &protocol.Hover{
				Contents: protocol.MarkupContent{
					Kind:  protocol.MarkupKindMarkdown,
					Value: md,
				},
				Range: &tokRange,
			}, nil
		}
		if entry, found := s.builtins.LookupHover(tok.Text); found {
			return &protocol.Hover{
				Contents: protocol.MarkupContent{
					Kind:  protocol.MarkupKindMarkdown,
					Value: entry.Markdown(),
				},
				Range: &tokRange,
			}, nil
		}
		if sym, found := s.ws.StdlibConstant(tok.Lower); found {
			return &protocol.Hover{
				Contents: protocol.MarkupContent{
					Kind:  protocol.MarkupKindMarkdown,
					Value: formatStdlibConstantMarkdown(sym),
				},
				Range: &tokRange,
			}, nil
		}
		return nil, nil

	case lexer.TokenIdent:
		if isPrecededByDot(doc, tok) {
			for _, ma := range doc.MapAccesses {
				if ma.Range.ContainsInclusive(pos.Line, pos.Character) && ma.LowerKey == tok.Lower {
					md := fmt.Sprintf("```autoit\n(Map key) %s.%s\n```", ma.MapName, ma.Key)
					return &protocol.Hover{
						Contents: protocol.MarkupContent{
							Kind:  protocol.MarkupKindMarkdown,
							Value: md,
						},
						Range: &tokRange,
					}, nil
				}
			}
			return nil, nil
		}
		if !isAutoItKeyword(tok.Lower) {
			if fn, srcDoc := s.resolveUserFunction(doc, uri, tok.Lower, s.getSettings().Definition.FallbackToWorkspace); fn != nil {
				return &protocol.Hover{
					Contents: protocol.MarkupContent{
						Kind:  protocol.MarkupKindMarkdown,
						Value: formatUserFuncHover(*fn, srcDoc),
					},
					Range: &tokRange,
				}, nil
			}
		}
		if entry, found := s.builtins.LookupHover(tok.Text); found {
			return &protocol.Hover{
				Contents: protocol.MarkupContent{
					Kind:  protocol.MarkupKindMarkdown,
					Value: entry.Markdown(),
				},
				Range: &tokRange,
			}, nil
		}
		if sym, found := s.ws.StdlibFunction(tok.Lower); found {
			return &protocol.Hover{
				Contents: protocol.MarkupContent{
					Kind:  protocol.MarkupKindMarkdown,
					Value: formatStdlibFuncMarkdown(sym),
				},
				Range: &tokRange,
			}, nil
		}
		return nil, nil

	case lexer.TokenMacro, lexer.TokenDirective:
		if entry, found := s.builtins.LookupHover(tok.Text); found {
			return &protocol.Hover{
				Contents: protocol.MarkupContent{
					Kind:  protocol.MarkupKindMarkdown,
					Value: entry.Markdown(),
				},
				Range: &tokRange,
			}, nil
		}
		return nil, nil

	default:
		return nil, nil
	}
}

func (s *Server) hoverForUserVariable(doc *parser.Document, uri protocol.DocumentURI, line int, lowerName string) string {
	if lowerName == "" {
		return ""
	}

	s.ws.EnsureIncludedIndexed(uri, defaultIncludeDepth)

	enclosing := doc.EnclosingFunction(line)
	funcLower := ""
	if enclosing != nil {
		funcLower = enclosing.LowerName
	}

	// 1. Enclosing function parameter (rich ParamDecl details including ByRef/Const/Default).
	if enclosing != nil {
		for _, p := range enclosing.Params {
			if p.LowerName == lowerName {
				var b strings.Builder
				b.WriteString("```autoit\n(parameter) ")
				b.WriteString(formatParam(p))
				b.WriteString("\n```")
				appendMapKeysMarkdown(&b, s.ws.MapKeysFor(uri, lowerName, funcLower))
				return b.String()
			}
		}
	}

	v, srcDoc := s.resolveUserVariable(doc, uri, funcLower, lowerName, s.getSettings().Definition.FallbackToWorkspace)
	if v == nil {
		return ""
	}

	var b strings.Builder
	b.WriteString("```autoit\n")
	declPrefix := formatVarDetail(*v)
	if declPrefix != "" {
		b.WriteString(declPrefix)
		b.WriteByte(' ')
	}
	b.WriteString(v.Name)
	if v.IsMap {
		b.WriteString("[]")
	}
	b.WriteString("\n```")

	keys := s.ws.MapKeysFor(uri, lowerName, funcLower)
	if v.IsMap || len(keys) > 0 {
		appendMapKeysMarkdown(&b, keys)
	}

	if srcDoc != nil && srcDoc.URI != "" {
		if base := displayFileName(srcDoc.URI); base != "" {
			b.WriteString("\n\n*Defined in `")
			b.WriteString(base)
			b.WriteString("`*")
		}
	}

	return b.String()
}

func appendMapKeysMarkdown(b *strings.Builder, keys []string) {
	if len(keys) == 0 {
		return
	}
	b.WriteString("\n\n**Map keys:** ")
	limit := len(keys)
	truncated := false
	if limit > maxHoverMapKeys {
		limit = maxHoverMapKeys
		truncated = true
	}
	for i := range limit {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteByte('`')
		b.WriteString(keys[i])
		b.WriteByte('`')
	}
	if truncated {
		fmt.Fprintf(b, ", ... (+%d more)", len(keys)-limit)
	}
}

func (s *Server) resolveUserVariable(
	doc *parser.Document,
	uri protocol.DocumentURI,
	funcLower string,
	lowerName string,
	fallbackToWorkspace bool,
) (*parser.VarDecl, *parser.Document) {
	// 1. Explicit local/static/for/param in enclosing function.
	if funcLower != "" {
		for i := range doc.Variables {
			v := &doc.Variables[i]
			if v.LowerName == lowerName && v.FuncName == funcLower && isExplicitLocalVarScope(v.Scope) {
				return v, doc
			}
		}
	}

	// 2. Current document global/const/enum/script-level declarations.
	for i := range doc.Variables {
		v := &doc.Variables[i]
		if v.LowerName == lowerName && isGlobalVarDecl(*v) {
			return v, doc
		}
	}

	// 3. Downward `#include` documents & sibling modules.
	selfKey := workspace.CanonicalURI(doc.URI)
	downward, siblings := s.ws.ScopedDocuments(uri)

	for _, d := range downward {
		if d == nil || workspace.CanonicalURI(d.URI) == selfKey {
			continue
		}
		for i := range d.Variables {
			v := &d.Variables[i]
			if v.LowerName == lowerName && isGlobalVarDecl(*v) {
				return v, d
			}
		}
	}

	for _, d := range siblings {
		if d == nil {
			continue
		}
		for i := range d.Variables {
			v := &d.Variables[i]
			if v.LowerName == lowerName && isGlobalVarDecl(*v) {
				return v, d
			}
		}
	}

	// 4. Implicit local inside enclosing function.
	if funcLower != "" {
		for i := range doc.Variables {
			v := &doc.Variables[i]
			if v.LowerName == lowerName && v.FuncName == funcLower && v.Scope == parser.ScopeImplicitLocal {
				return v, doc
			}
		}
	}

	// 5. Optional workspace-wide fallback.
	if fallbackToWorkspace {
		for _, entry := range s.ws.FindVariables(lowerName) {
			if entry.Var != nil && isGlobalVarScope(entry.Scope, entry.FuncName) {
				srcDoc, _ := s.ws.GetDocument(entry.URI)
				return entry.Var, srcDoc
			}
		}
	}

	return nil, nil
}

func (s *Server) resolveUserFunction(
	doc *parser.Document,
	uri protocol.DocumentURI,
	lowerName string,
	fallbackToWorkspace bool,
) (*parser.FuncDecl, *parser.Document) {
	if lowerName == "" {
		return nil, nil
	}

	// 1. Current document.
	for i := range doc.Functions {
		if doc.Functions[i].LowerName == lowerName {
			return &doc.Functions[i], doc
		}
	}

	// 2. Downward `#include` documents.
	selfKey := workspace.CanonicalURI(doc.URI)
	downward, siblings := s.ws.ScopedDocuments(uri)

	for _, d := range downward {
		if d == nil || workspace.CanonicalURI(d.URI) == selfKey {
			continue
		}
		for i := range d.Functions {
			if d.Functions[i].LowerName == lowerName {
				return &d.Functions[i], d
			}
		}
	}

	// 3. Sibling modules.
	for _, d := range siblings {
		if d == nil {
			continue
		}
		for i := range d.Functions {
			if d.Functions[i].LowerName == lowerName {
				return &d.Functions[i], d
			}
		}
	}

	// 4. Optional workspace fallback.
	if fallbackToWorkspace {
		for _, entry := range s.ws.FindFunctions(lowerName) {
			if entry.Func != nil {
				srcDoc, _ := s.ws.GetDocument(entry.URI)
				return entry.Func, srcDoc
			}
		}
	}

	return nil, nil
}

func formatUserFuncHover(fn parser.FuncDecl, srcDoc *parser.Document) string {
	var b strings.Builder
	b.WriteString("```autoit\n")
	b.WriteString(formatFuncSignature(fn))
	b.WriteString("\n```")

	if fn.DocComment != "" {
		b.WriteString("\n\n")
		b.WriteString(fn.DocComment)
	}
	if srcDoc != nil && srcDoc.URI != "" {
		if base := displayFileName(srcDoc.URI); base != "" {
			b.WriteString("\n\n*Defined in `")
			b.WriteString(base)
			b.WriteString("`*")
		}
	}
	return b.String()
}

// handleSignatureHelp implements `textDocument/signatureHelp`.
func (s *Server) handleSignatureHelp(ctx context.Context, params protocol.SignatureHelpParams) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	uri := params.TextDocument.URI
	pos := params.Position
	doc, ok := s.ws.GetDocument(uri)
	if !ok || doc == nil {
		return nil, nil
	}

	callee, activeParam, ok := doc.CallContextAt(pos.Line, pos.Character)
	if !ok || callee == "" {
		return nil, nil
	}

	s.ws.EnsureIncludedIndexed(uri, defaultIncludeDepth)
	lowerCallee := strings.ToLower(callee)

	// 1. User / included / workspace functions take priority over builtins.
	if fn, srcDoc := s.resolveUserFunction(doc, uri, lowerCallee, true); fn != nil {
		return buildUserSignatureHelp(*fn, srcDoc, activeParam), nil
	}

	// 2. Built-in / UDF / WinAPIEx functions.
	if entry, found := s.builtins.LookupFunction(callee); found {
		return buildBuiltinSignatureHelp(entry, activeParam), nil
	}

	// 3. Local AutoIt3 standard library UDF functions.
	if sym, found := s.ws.StdlibFunction(lowerCallee); found {
		return buildStdlibSignatureHelp(sym, activeParam), nil
	}

	return nil, nil
}

func buildStdlibSignatureHelp(sym workspace.StdlibSymbol, activeParam int) *protocol.SignatureHelp {
	paramInfos := make([]protocol.ParameterInformation, 0, len(sym.Params))
	paramLabels := make([]string, 0, len(sym.Params))
	for _, p := range sym.Params {
		lbl := formatParam(p)
		paramLabels = append(paramLabels, lbl)
		paramInfos = append(paramInfos, protocol.ParameterInformation{
			Label: lbl,
		})
	}
	clamped := clampActiveParam(activeParam, len(paramInfos))
	sigLabel := sym.Name + "(" + strings.Join(paramLabels, ", ") + ")"

	var docParts []string
	if sym.DocComment != "" {
		docParts = append(docParts, sym.DocComment)
	}
	if sym.Header != "" {
		docParts = append(docParts, fmt.Sprintf("```autoit\n#include <%s>\n```", sym.Header))
	}

	sig := protocol.SignatureInformation{
		Label:           sigLabel,
		Parameters:      paramInfos,
		ActiveParameter: &clamped,
	}
	if len(docParts) > 0 {
		sig.Documentation = protocol.MarkupContent{
			Kind:  protocol.MarkupKindMarkdown,
			Value: strings.Join(docParts, "\n\n"),
		}
	}

	return &protocol.SignatureHelp{
		Signatures:      []protocol.SignatureInformation{sig},
		ActiveSignature: 0,
		ActiveParameter: clamped,
	}
}

func buildUserSignatureHelp(fn parser.FuncDecl, srcDoc *parser.Document, activeParam int) *protocol.SignatureHelp {
	paramInfos := make([]protocol.ParameterInformation, 0, len(fn.Params))
	paramLabels := make([]string, 0, len(fn.Params))

	for _, p := range fn.Params {
		lbl := formatParam(p)
		paramLabels = append(paramLabels, lbl)
		paramInfos = append(paramInfos, protocol.ParameterInformation{
			Label: lbl,
		})
	}

	clamped := clampActiveParam(activeParam, len(paramInfos))
	sigLabel := fn.Name + "(" + strings.Join(paramLabels, ", ") + ")"

	var docParts []string
	if fn.DocComment != "" {
		docParts = append(docParts, fn.DocComment)
	}
	if srcDoc != nil && srcDoc.URI != "" {
		if base := displayFileName(srcDoc.URI); base != "" {
			docParts = append(docParts, fmt.Sprintf("*Defined in `%s`*", base))
		}
	}

	sig := protocol.SignatureInformation{
		Label:           sigLabel,
		Parameters:      paramInfos,
		ActiveParameter: &clamped,
	}
	if len(docParts) > 0 {
		sig.Documentation = protocol.MarkupContent{
			Kind:  protocol.MarkupKindMarkdown,
			Value: strings.Join(docParts, "\n\n"),
		}
	}

	return &protocol.SignatureHelp{
		Signatures:      []protocol.SignatureInformation{sig},
		ActiveSignature: 0,
		ActiveParameter: clamped,
	}
}

func buildBuiltinSignatureHelp(entry *builtins.SignatureEntry, activeParam int) *protocol.SignatureHelp {
	paramInfos := make([]protocol.ParameterInformation, 0, len(entry.Params))
	for _, p := range entry.Params {
		info := protocol.ParameterInformation{
			Label: p.Label,
		}
		if p.Documentation != "" {
			info.Documentation = protocol.MarkupContent{
				Kind:  protocol.MarkupKindMarkdown,
				Value: p.Documentation,
			}
		}
		paramInfos = append(paramInfos, info)
	}

	clamped := clampActiveParam(activeParam, len(paramInfos))

	var docBuilder strings.Builder
	if entry.Documentation != "" {
		docBuilder.WriteString(entry.Documentation)
	}
	if entry.RequiredInclude != "" && !strings.Contains(strings.ToLower(entry.Documentation), strings.ToLower(entry.RequiredInclude)) {
		if docBuilder.Len() > 0 {
			docBuilder.WriteString("\n\n")
		}
		docBuilder.WriteString("```autoit\n#include <")
		docBuilder.WriteString(entry.RequiredInclude)
		docBuilder.WriteString(">\n```")
	}

	sig := protocol.SignatureInformation{
		Label:           entry.Label,
		Parameters:      paramInfos,
		ActiveParameter: &clamped,
	}
	if docBuilder.Len() > 0 {
		sig.Documentation = protocol.MarkupContent{
			Kind:  protocol.MarkupKindMarkdown,
			Value: docBuilder.String(),
		}
	}

	return &protocol.SignatureHelp{
		Signatures:      []protocol.SignatureInformation{sig},
		ActiveSignature: 0,
		ActiveParameter: clamped,
	}
}

func clampActiveParam(activeParam, paramCount int) int {
	if paramCount <= 0 || activeParam < 0 {
		return 0
	}
	if activeParam >= paramCount {
		return paramCount - 1
	}
	return activeParam
}

func formatParam(p parser.ParamDecl) string {
	var parts []string
	if p.Const {
		parts = append(parts, "Const")
	}
	if p.ByRef {
		parts = append(parts, "ByRef")
	}
	parts = append(parts, p.Name)
	out := strings.Join(parts, " ")
	if p.HasDefault && p.DefaultText != "" {
		out += " = " + p.DefaultText
	}
	return out
}

func formatFuncParamsOnly(fn parser.FuncDecl) string {
	if len(fn.Params) == 0 {
		return "()"
	}
	parts := make([]string, len(fn.Params))
	for i, p := range fn.Params {
		parts[i] = formatParam(p)
	}
	return "(" + strings.Join(parts, ", ") + ")"
}

func formatFuncSignature(fn parser.FuncDecl) string {
	prefix := "Func "
	if fn.Volatile {
		prefix = "Volatile Func "
	}
	return prefix + fn.Name + formatFuncParamsOnly(fn)
}

func displayFileName(uri protocol.DocumentURI) string {
	if p := workspace.URIToPath(uri); p != "" {
		return filepath.Base(p)
	}
	trimmed := strings.TrimSpace(uri)
	if trimmed == "" {
		return ""
	}
	return path.Base(trimmed)
}

func lineTextBeforeCursor(doc *parser.Document, line, char int) string {
	if doc == nil || doc.Lines == nil {
		return ""
	}
	if line < 0 || line >= doc.Lines.LineCount() {
		return ""
	}
	src := doc.Lines.Source()
	startOff := doc.Lines.LineStartOffset(line)
	cursorOff := doc.Lines.OffsetAt(line, char)
	if startOff < 0 {
		startOff = 0
	}
	if cursorOff < startOff {
		cursorOff = startOff
	}
	if cursorOff > len(src) {
		cursorOff = len(src)
	}
	return src[startOff:cursorOff]
}

// isInsideAutoItString reports whether the end of linePrefix is inside an unclosed
// AutoIt3 single- or double-quoted string literal (handling doubled quote escapes).
func isInsideAutoItString(linePrefix string) bool {
	var quote byte
	for i := 0; i < len(linePrefix); i++ {
		c := linePrefix[i]
		if quote != 0 {
			if c == quote {
				if i+1 < len(linePrefix) && linePrefix[i+1] == quote {
					i++ // doubled quote escape inside string
					continue
				}
				quote = 0
			}
			continue
		}
		if c == ';' {
			return false
		}
		if c == '"' || c == '\'' {
			quote = c
		}
	}
	return quote != 0
}

// extractDotMapAccess detects a trailing `$mapName.<partialKey>` expression in linePrefix
// and returns the `$mapName` (e.g. "$mUser").
func extractDotMapAccess(linePrefix string) (string, bool) {
	i := len(linePrefix)
	// Skip optional partial key identifier after '.'.
	for i > 0 && isIdentChar(linePrefix[i-1]) {
		i--
	}
	if i == 0 || linePrefix[i-1] != '.' {
		return "", false
	}
	dotIdx := i - 1

	// Walk back over the variable name before '.'.
	nameEnd := dotIdx
	nameStart := nameEnd
	for nameStart > 0 && isIdentChar(linePrefix[nameStart-1]) {
		nameStart--
	}
	if nameStart == nameEnd || nameStart == 0 || linePrefix[nameStart-1] != '$' {
		return "", false
	}
	dollarIdx := nameStart - 1
	if dollarIdx > 0 && isIdentChar(linePrefix[dollarIdx-1]) {
		return "", false
	}
	return linePrefix[dollarIdx:nameEnd], true
}

func endsWithDotAccess(linePrefix string) bool {
	i := len(linePrefix)
	for i > 0 && isIdentChar(linePrefix[i-1]) {
		i--
	}
	return i > 0 && linePrefix[i-1] == '.'
}

func leadingPrefixSigil(linePrefix string) byte {
	i := len(linePrefix)
	for i > 0 && (isIdentChar(linePrefix[i-1]) || linePrefix[i-1] == '-') {
		// Allow '-' for directives like `#include-once`, `#comments-start`.
		if linePrefix[i-1] == '-' {
			// Only consume '-' if there is a '#' earlier in the current non-space token.
			j := i - 1
			for j > 0 && (isIdentChar(linePrefix[j-1]) || linePrefix[j-1] == '-') {
				j--
			}
			if j > 0 && linePrefix[j-1] == '#' {
				i = j
				break
			}
			break
		}
		i--
	}
	if i == 0 {
		return 0
	}
	sigil := linePrefix[i-1]
	if sigil == '#' || sigil == '@' || sigil == '$' {
		if i-1 == 0 || !isIdentChar(linePrefix[i-2]) {
			return sigil
		}
	}
	return 0
}
