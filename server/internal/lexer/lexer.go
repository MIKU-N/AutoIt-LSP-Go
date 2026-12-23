package lexer

import (
	"slices"
	"strings"
	"unicode/utf8"
)

// Lex tokenizes an AutoIt3 source string into logical tokens, comments, comment blocks,
// a UTF-16 line index, and any non-fatal lexical errors.
// It never panics, even on malformed, binary, or half-typed input.
func Lex(source string) *LexResult {
	lines := NewLineIndex(source)
	// Cap initial token slice pre-allocation so files dominated by comments or
	// large embedded binary/hex strings do not allocate huge empty token arrays.
	estTokens := min(len(source)/20+8, 1024)
	l := &scanner{
		src:         source,
		lines:       lines,
		atLineStart: true,
		tokens:      make([]Token, 0, estTokens),
	}

	// Strip leading UTF-8 BOM while keeping byte Offset accurate in source.
	if lines.HasBOM() {
		l.offset = len(utf8BOM)
	}

	l.scanAll()

	eofPos := l.pos()
	l.tokens = append(l.tokens, Token{
		Kind:  TokenEOF,
		Range: Range{Start: eofPos, End: eofPos},
	})

	return &LexResult{
		Tokens:        shrinkSlice(l.tokens),
		Comments:      shrinkSlice(l.comments),
		CommentBlocks: shrinkSlice(l.commentBlocks),
		Lines:         lines,
		Errors:        shrinkSlice(l.errors),
	}
}

type scanner struct {
	src   string
	lines *LineIndex

	offset int
	line   int
	col    int // 0-based UTF-16 code units on current line

	atLineStart         bool
	prevWasHorizSpace   bool
	expectIncludeTarget bool

	tokens        []Token
	comments      []Token
	commentBlocks []CommentBlock
	errors        []LexError
}

func (s *scanner) pos() Position {
	return Position{
		Line:      s.line,
		Character: s.col,
		Offset:    s.offset,
	}
}

func (s *scanner) eof() bool {
	return s.offset >= len(s.src)
}

func (s *scanner) peek() byte {
	if s.offset >= len(s.src) {
		return 0
	}
	return s.src[s.offset]
}

func (s *scanner) peekAt(delta int) byte {
	idx := s.offset + delta
	if idx < 0 || idx >= len(s.src) {
		return 0
	}
	return s.src[idx]
}

// advanceASCII advances by one ASCII byte (must not be '\r' or '\n').
func (s *scanner) advanceASCII() byte {
	b := s.src[s.offset]
	s.offset++
	s.col++
	return b
}

// advanceRune advances by one UTF-8 rune (must not be '\r' or '\n').
func (s *scanner) advanceRune() (rune, int) {
	if s.src[s.offset] < utf8.RuneSelf {
		r := rune(s.src[s.offset])
		s.offset++
		s.col++
		return r, 1
	}
	r, size := utf8.DecodeRuneInString(s.src[s.offset:])
	s.offset += size
	s.col += runeUTF16Len(r)
	return r, size
}

// consumeNewline consumes \r\n, \n, or \r and updates line/col.
func (s *scanner) consumeNewline() string {
	start := s.offset
	if s.src[s.offset] == '\r' {
		s.offset++
		if !s.eof() && s.src[s.offset] == '\n' {
			s.offset++
		}
	} else if s.src[s.offset] == '\n' {
		s.offset++
	}
	s.line++
	s.col = 0
	return s.src[start:s.offset]
}

// skipToEOL advances to (but not past) the next \r, \n, or EOF.
func (s *scanner) skipToEOL() {
	for !s.eof() {
		b := s.src[s.offset]
		if b == '\r' || b == '\n' {
			return
		}
		if b < utf8.RuneSelf {
			s.offset++
			s.col++
		} else {
			s.advanceRune()
		}
	}
}

func (s *scanner) emit(kind TokenKind, start Position) {
	end := s.pos()
	text := s.src[start.Offset:end.Offset]
	var lower string
	switch kind {
	case TokenIdent, TokenVariable, TokenMacro, TokenDirective, TokenIncludePath:
		lower = strings.ToLower(text)
	case TokenLParen, TokenRParen, TokenLBracket, TokenRBracket, TokenComma, TokenDot, TokenAssign, TokenOperator:
		lower = text
	}
	s.tokens = append(s.tokens, Token{
		Kind:  kind,
		Text:  text,
		Lower: lower,
		Range: Range{Start: start, End: end},
	})
}

func (s *scanner) emitComment(start Position) {
	end := s.pos()
	text := s.src[start.Offset:end.Offset]
	s.comments = append(s.comments, Token{
		Kind:  TokenComment,
		Text:  text,
		Range: Range{Start: start, End: end},
	})
}

func (s *scanner) addError(msg string, r Range) {
	s.errors = append(s.errors, LexError{
		Message: msg,
		Range:   r,
	})
}

func (s *scanner) scanAll() {
	for !s.eof() {
		b := s.peek()

		// Horizontal whitespace.
		if b == ' ' || b == '\t' {
			for !s.eof() && (s.peek() == ' ' || s.peek() == '\t') {
				s.advanceASCII()
			}
			s.prevWasHorizSpace = true
			continue
		}

		// Line endings.
		if b == '\r' || b == '\n' {
			start := s.pos()
			text := s.consumeNewline()
			end := s.pos()
			s.tokens = append(s.tokens, Token{
				Kind:  TokenNewline,
				Text:  text,
				Lower: text,
				Range: Range{Start: start, End: end},
			})
			s.atLineStart = true
			s.prevWasHorizSpace = false
			s.expectIncludeTarget = false
			continue
		}

		// Line comment `;...`.
		if b == ';' {
			start := s.pos()
			s.skipToEOL()
			s.emitComment(start)
			s.atLineStart = false
			s.prevWasHorizSpace = false
			s.expectIncludeTarget = false
			continue
		}

		// Include target right after `#include`.
		if s.expectIncludeTarget {
			if b == '<' || b == '"' || b == '\'' {
				s.expectIncludeTarget = false
				s.atLineStart = false
				s.prevWasHorizSpace = false
				s.scanIncludeTarget(b)
				continue
			}
			s.expectIncludeTarget = false
		}

		// Directives and #cs/#ce block comments.
		if b == '#' {
			if s.atLineStart {
				if kwLen, isStart, isEnd := matchBlockCommentDirective(s.src[s.offset:]); kwLen > 0 {
					if isStart {
						s.scanBlockComment()
						// After #cs...#ce ends, we sit at the end of the #ce line (before its newline).
						s.atLineStart = false
						s.prevWasHorizSpace = false
						continue
					}
					if isEnd {
						start := s.pos()
						for range kwLen {
							s.advanceASCII()
						}
						end := s.pos()
						s.emit(TokenDirective, start)
						s.addError("unmatched #ce/#comments-end directive", Range{Start: start, End: end})
						s.skipToEOL()
						s.atLineStart = false
						s.prevWasHorizSpace = false
						continue
					}
				}
			}
			s.atLineStart = false
			s.prevWasHorizSpace = false
			s.scanDirective()
			continue
		}

		// Line continuation `_` preceded by whitespace and followed by optional ws + optional `;comment` + newline.
		if b == '_' && s.prevWasHorizSpace && s.isLineContinuation() {
			s.consumeLineContinuation()
			continue
		}

		s.atLineStart = false
		s.prevWasHorizSpace = false

		// Strings ("..." and '...') with doubled-quote escaping.
		if b == '"' || b == '\'' {
			s.scanString(b)
			continue
		}

		// Variables ($foo).
		if b == '$' {
			s.scanPrefixedIdent(TokenVariable)
			continue
		}

		// Macros (@CRLF).
		if b == '@' {
			s.scanPrefixedIdent(TokenMacro)
			continue
		}

		// Numbers: digits or leading '.' followed by a digit (e.g. .5).
		if isDigit(b) || (b == '.' && isDigit(s.peekAt(1))) {
			s.scanNumber()
			continue
		}

		// Identifiers and keywords.
		if isIdentStart(b) {
			s.scanIdent()
			continue
		}

		// Punctuation and operators.
		s.scanPunctOrOp()
	}
}

// matchBlockCommentDirective checks whether s begins with #cs, #comments-start, #ce, or #comments-end
// followed by a valid delimiter (whitespace, ';', '\r', '\n', or EOF).
func matchBlockCommentDirective(s string) (kwLen int, isStart bool, isEnd bool) {
	if len(s) < 3 || s[0] != '#' {
		return 0, false, false
	}

	// Scan the directive keyword [A-Za-z0-9_-]+ after '#'.
	i := 1
	for i < len(s) && isDirectiveChar(s[i]) {
		i++
	}
	// Must be followed by EOF, whitespace, ';', or newline to form a valid block comment directive.
	if i < len(s) {
		next := s[i]
		if next != ' ' && next != '\t' && next != '\r' && next != '\n' && next != ';' {
			return 0, false, false
		}
	}

	kw := strings.ToLower(s[:i])
	switch kw {
	case "#cs", "#comments-start":
		return i, true, false
	case "#ce", "#comments-end":
		return i, false, true
	default:
		return 0, false, false
	}
}

// scanBlockComment scans a possibly nested #cs/#comments-start ... #ce/#comments-end block.
func (s *scanner) scanBlockComment() {
	outerStart := s.pos()
	stack := []Position{outerStart}

	// Consume the rest of the opening #cs line.
	s.skipToEOL()

	for len(stack) > 0 && !s.eof() {
		if s.peek() == '\r' || s.peek() == '\n' {
			s.consumeNewline()
		}
		if s.eof() {
			break
		}

		// Skip leading horizontal whitespace on the line.
		for !s.eof() && (s.peek() == ' ' || s.peek() == '\t') {
			s.advanceASCII()
		}
		if s.eof() {
			break
		}

		if kwLen, isStart, isEnd := matchBlockCommentDirective(s.src[s.offset:]); kwLen > 0 {
			if isStart {
				stack = append(stack, s.pos())
				s.skipToEOL()
				continue
			}
			if isEnd {
				openPos := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				s.skipToEOL()
				closeEnd := s.pos()
				s.commentBlocks = append(s.commentBlocks, CommentBlock{
					StartLine: openPos.Line,
					EndLine:   closeEnd.Line,
					Range:     Range{Start: openPos, End: closeEnd},
				})
				if len(stack) == 0 {
					s.emitComment(outerStart)
					return
				}
				continue
			}
		}

		// Regular line inside the block comment.
		s.skipToEOL()
	}

	// Reached EOF with unclosed #cs block(s).
	eofPos := s.pos()
	for _, openPos := range slices.Backward(stack) {
		r := Range{Start: openPos, End: eofPos}
		s.addError("unclosed #cs/#comments-start comment block", r)
		s.commentBlocks = append(s.commentBlocks, CommentBlock{
			StartLine: openPos.Line,
			EndLine:   eofPos.Line,
			Range:     r,
		})
	}
	s.emitComment(outerStart)
}

// isLineContinuation reports whether the '_' at s.offset is a valid AutoIt3 line continuation:
// '_' followed only by optional horizontal whitespace, an optional `; comment`, and a line break.
func (s *scanner) isLineContinuation() bool {
	i := s.offset + 1
	// Must not be part of an identifier (e.g. `_foo` or `_1`).
	if i < len(s.src) && isIdentPart(s.src[i]) {
		return false
	}
	for i < len(s.src) && (s.src[i] == ' ' || s.src[i] == '\t') {
		i++
	}
	if i >= len(s.src) {
		return false
	}
	if s.src[i] == ';' {
		for i < len(s.src) && s.src[i] != '\r' && s.src[i] != '\n' {
			i++
		}
	}
	if i < len(s.src) && (s.src[i] == '\r' || s.src[i] == '\n') {
		return true
	}
	return false
}

// consumeLineContinuation consumes `_`, optional spaces/tabs, optional trailing `;` comment
// (recording it in Comments), and the line break without emitting TokenNewline.
func (s *scanner) consumeLineContinuation() {
	// Skip `_`.
	s.advanceASCII()
	// Skip horizontal whitespace after `_`.
	for !s.eof() && (s.peek() == ' ' || s.peek() == '\t') {
		s.advanceASCII()
	}
	// Preserve any trailing inline comment on the continued line.
	if !s.eof() && s.peek() == ';' {
		cStart := s.pos()
		s.skipToEOL()
		s.emitComment(cStart)
	}
	// Consume the line ending without emitting TokenNewline.
	if !s.eof() && (s.peek() == '\r' || s.peek() == '\n') {
		s.consumeNewline()
	}
	// Logically still inside the same statement, so atLineStart stays false.
	s.atLineStart = false
	s.prevWasHorizSpace = false
}

// scanDirective scans a `#directive` token.
func (s *scanner) scanDirective() {
	start := s.pos()
	s.advanceASCII() // consume '#'
	for !s.eof() && isDirectiveChar(s.peek()) {
		s.advanceASCII()
	}
	s.emit(TokenDirective, start)

	lower := s.tokens[len(s.tokens)-1].Lower
	switch {
	case lower == "#include":
		s.expectIncludeTarget = true
	case lower == "#region" ||
		lower == "#endregion" ||
		strings.HasPrefix(lower, "#autoit3wrapper_") ||
		strings.HasPrefix(lower, "#tidy_") ||
		strings.HasPrefix(lower, "#au3stripper_") ||
		strings.HasPrefix(lower, "#obfuscator_"):
		// Free-text preprocessor/wrapper directives run to EOL without AutoIt expression lexing
		// (prevents false unclosed-string errors on apostrophes like `#Region Bob's Helpers`).
		s.skipToEOL()
	}
}

// scanIncludeTarget scans `<...>`, `"..."`, or `'...'` following `#include`.
func (s *scanner) scanIncludeTarget(open byte) {
	start := s.pos()
	closeChar := open
	if open == '<' {
		closeChar = '>'
	}
	s.advanceASCII() // consume opening delimiter

	closed := false
	for !s.eof() {
		b := s.peek()
		if b == '\r' || b == '\n' {
			break
		}
		if b == closeChar {
			s.advanceASCII()
			closed = true
			break
		}
		if b < utf8.RuneSelf {
			s.advanceASCII()
		} else {
			s.advanceRune()
		}
	}

	end := s.pos()
	s.emit(TokenIncludePath, start)
	if !closed {
		s.addError("unclosed #include path", Range{Start: start, End: end})
	}
}

// scanString scans a single- or double-quoted AutoIt3 string literal.
// AutoIt3 escapes embedded quotes by doubling them (doubled double or single quotes); backslash is literal.
func (s *scanner) scanString(quote byte) {
	start := s.pos()
	s.advanceASCII() // consume opening quote

	closed := false
	for !s.eof() {
		b := s.peek()
		if b == '\r' || b == '\n' {
			break
		}
		if b == quote {
			s.advanceASCII()
			if !s.eof() && s.peek() == quote {
				// Doubled quote escape: consume second quote and stay inside string.
				s.advanceASCII()
				continue
			}
			closed = true
			break
		}
		if b < utf8.RuneSelf {
			s.advanceASCII()
		} else {
			s.advanceRune()
		}
	}

	end := s.pos()
	s.emit(TokenString, start)
	if !closed {
		s.addError("unclosed string literal", Range{Start: start, End: end})
	}
}

// scanPrefixedIdent scans `$variable` or `@macro`.
func (s *scanner) scanPrefixedIdent(kind TokenKind) {
	start := s.pos()
	s.advanceASCII() // consume '$' or '@'
	for !s.eof() && isIdentPart(s.peek()) {
		s.advanceASCII()
	}
	s.emit(kind, start)
}

// scanIdent scans an ASCII identifier or keyword.
func (s *scanner) scanIdent() {
	start := s.pos()
	s.advanceASCII()
	for !s.eof() && isIdentPart(s.peek()) {
		s.advanceASCII()
	}
	s.emit(TokenIdent, start)
}

// scanNumber scans integer, hex (0x...), float (3.14, .5), and scientific notation numbers.
func (s *scanner) scanNumber() {
	start := s.pos()

	// Hexadecimal literal: 0x... or 0X...
	if s.peek() == '0' && (s.peekAt(1) == 'x' || s.peekAt(1) == 'X') && isHexDigit(s.peekAt(2)) {
		s.advanceASCII() // '0'
		s.advanceASCII() // 'x'/'X'
		for !s.eof() && isHexDigit(s.peek()) {
			s.advanceASCII()
		}
		s.emit(TokenNumber, start)
		return
	}

	// Leading decimal point (e.g. `.5`).
	if s.peek() == '.' {
		s.advanceASCII()
		for !s.eof() && isDigit(s.peek()) {
			s.advanceASCII()
		}
	} else {
		for !s.eof() && isDigit(s.peek()) {
			s.advanceASCII()
		}
		if !s.eof() && s.peek() == '.' && isDigit(s.peekAt(1)) {
			s.advanceASCII() // '.'
			for !s.eof() && isDigit(s.peek()) {
				s.advanceASCII()
			}
		}
	}

	// Optional scientific exponent: e/E [+-]? digits.
	if !s.eof() && (s.peek() == 'e' || s.peek() == 'E') {
		delta := 1
		if s.peekAt(delta) == '+' || s.peekAt(delta) == '-' {
			delta++
		}
		if isDigit(s.peekAt(delta)) {
			s.advanceASCII() // 'e'/'E'
			if s.peek() == '+' || s.peek() == '-' {
				s.advanceASCII()
			}
			for !s.eof() && isDigit(s.peek()) {
				s.advanceASCII()
			}
		}
	}

	s.emit(TokenNumber, start)
}

// scanPunctOrOp scans single/multi-character operators, punctuation, or unknown runes.
func (s *scanner) scanPunctOrOp() {
	start := s.pos()
	b := s.peek()
	next := s.peekAt(1)

	switch b {
	case '(':
		s.advanceASCII()
		s.emit(TokenLParen, start)
	case ')':
		s.advanceASCII()
		s.emit(TokenRParen, start)
	case '[':
		s.advanceASCII()
		s.emit(TokenLBracket, start)
	case ']':
		s.advanceASCII()
		s.emit(TokenRBracket, start)
	case ',':
		s.advanceASCII()
		s.emit(TokenComma, start)
	case '.':
		s.advanceASCII()
		s.emit(TokenDot, start)
	case '=':
		s.advanceASCII()
		if next == '=' {
			s.advanceASCII()
			s.emit(TokenOperator, start)
		} else {
			s.emit(TokenAssign, start)
		}
	case '+':
		s.advanceASCII()
		if next == '=' {
			s.advanceASCII()
		}
		s.emit(TokenOperator, start)
	case '-':
		s.advanceASCII()
		if next == '=' {
			s.advanceASCII()
		}
		s.emit(TokenOperator, start)
	case '*':
		s.advanceASCII()
		if next == '=' {
			s.advanceASCII()
		}
		s.emit(TokenOperator, start)
	case '/':
		s.advanceASCII()
		if next == '=' {
			s.advanceASCII()
		}
		s.emit(TokenOperator, start)
	case '&':
		s.advanceASCII()
		if next == '=' {
			s.advanceASCII()
		}
		s.emit(TokenOperator, start)
	case '<':
		s.advanceASCII()
		if next == '>' || next == '=' {
			s.advanceASCII()
		}
		s.emit(TokenOperator, start)
	case '>':
		s.advanceASCII()
		if next == '=' {
			s.advanceASCII()
		}
		s.emit(TokenOperator, start)
	case '^', '?', ':':
		s.advanceASCII()
		s.emit(TokenOperator, start)
	default:
		// Consume one full UTF-8 rune so we always make forward progress cleanly.
		s.advanceRune()
		s.emit(TokenUnknown, start)
	}
}

func isDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func isHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func isIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isIdentPart(b byte) bool {
	return isIdentStart(b) || isDigit(b)
}

func isDirectiveChar(b byte) bool {
	return isIdentPart(b) || b == '-'
}
