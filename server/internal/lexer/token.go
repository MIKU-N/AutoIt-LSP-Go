package lexer

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"
)

// Position represents a 0-based position in a source document.
// Line is 0-based, Character is 0-based UTF-16 code units (matching the LSP specification),
// and Offset is the 0-based byte offset into the original source string.
type Position struct {
	Line      int
	Character int
	Offset    int
}

// Compare compares p with other by Line then Character.
// It returns -1 if p < other, 0 if p == other, and +1 if p > other.
func (p Position) Compare(other Position) int {
	if p.Line < other.Line {
		return -1
	}
	if p.Line > other.Line {
		return 1
	}
	if p.Character < other.Character {
		return -1
	}
	if p.Character > other.Character {
		return 1
	}
	return 0
}

// Before reports whether p is strictly before other.
func (p Position) Before(other Position) bool {
	return p.Compare(other) < 0
}

// BeforeOrEqual reports whether p is before or equal to other.
func (p Position) BeforeOrEqual(other Position) bool {
	return p.Compare(other) <= 0
}

// After reports whether p is strictly after other.
func (p Position) After(other Position) bool {
	return p.Compare(other) > 0
}

// AfterOrEqual reports whether p is after or equal to other.
func (p Position) AfterOrEqual(other Position) bool {
	return p.Compare(other) >= 0
}

// Range represents a half-open [Start, End) span in a source document.
type Range struct {
	Start Position
	End   Position
}

// Contains reports whether (line, char) lies within [Start, End).
// For zero-width ranges (Start == End), it returns true iff (line, char) equals Start.
func (r Range) Contains(line, char int) bool {
	pos := Position{Line: line, Character: char}
	if r.Start.Compare(r.End) == 0 {
		return pos.Compare(r.Start) == 0
	}
	return pos.AfterOrEqual(r.Start) && pos.Before(r.End)
}

// ContainsInclusive reports whether (line, char) lies within [Start, End].
func (r Range) ContainsInclusive(line, char int) bool {
	pos := Position{Line: line, Character: char}
	return pos.AfterOrEqual(r.Start) && pos.BeforeOrEqual(r.End)
}

// TokenKind identifies the lexical category of a Token.
type TokenKind int

const (
	TokenEOF TokenKind = iota
	TokenNewline
	TokenIdent
	TokenVariable    // $foo
	TokenMacro       // @CRLF
	TokenNumber      // 123, 3.14, .5, 0xFF, 1.5e-10
	TokenString      // "..." or '...'
	TokenDirective   // #include, #include-once, #Region, #EndRegion, #AutoIt3Wrapper_*, #pragma, #NoTrayIcon, etc.
	TokenIncludePath // <...>, "...", or '...' target on #include lines
	TokenComment     // ;... and #cs...#ce
	TokenLParen      // (
	TokenRParen      // )
	TokenLBracket    // [
	TokenRBracket    // ]
	TokenComma       // ,
	TokenDot         // .
	TokenAssign      // =
	TokenOperator    // +=, -=, *=, /=, &=, ==, <>, <=, >=, <, >, +, -, *, /, ^, &, ?, :
	TokenUnknown
)

var tokenKindNames = [...]string{
	TokenEOF:         "EOF",
	TokenNewline:     "Newline",
	TokenIdent:       "Ident",
	TokenVariable:    "Variable",
	TokenMacro:       "Macro",
	TokenNumber:      "Number",
	TokenString:      "String",
	TokenDirective:   "Directive",
	TokenIncludePath: "IncludePath",
	TokenComment:     "Comment",
	TokenLParen:      "LParen",
	TokenRParen:      "RParen",
	TokenLBracket:    "LBracket",
	TokenRBracket:    "RBracket",
	TokenComma:       "Comma",
	TokenDot:         "Dot",
	TokenAssign:      "Assign",
	TokenOperator:    "Operator",
	TokenUnknown:     "Unknown",
}

// String returns a human-readable name for the TokenKind.
func (k TokenKind) String() string {
	if int(k) >= 0 && int(k) < len(tokenKindNames) {
		return tokenKindNames[k]
	}
	return fmt.Sprintf("TokenKind(%d)", int(k))
}

// Token represents a single lexical unit in an AutoIt3 source file.
type Token struct {
	Kind  TokenKind
	Text  string
	Lower string
	Range Range
}

// CommentBlock records the span of a #cs/#comments-start ... #ce/#comments-end block.
type CommentBlock struct {
	StartLine int
	EndLine   int
	Range     Range
}

// LexError represents a non-fatal lexical issue (e.g., unclosed string or unclosed #cs block).
type LexError struct {
	Message string
	Range   Range
}

// LexResult holds the complete output of lexing an AutoIt3 document.
type LexResult struct {
	// Tokens contains all logical non-comment tokens in source order, with `_` line
	// continuations transparently joined while preserving every token's exact physical Range.
	// Always ends with a TokenEOF token.
	Tokens []Token
	// Comments contains all `;...` line comments and `#cs...#ce` block comments in source order.
	Comments []Token
	// CommentBlocks contains spans for all `#cs...#ce` / `#comments-start...#comments-end` blocks.
	CommentBlocks []CommentBlock
	// Lines provides byte offset <-> 0-based UTF-16 LSP Position conversion and line text lookup.
	Lines *LineIndex
	// Errors contains any non-fatal lexical errors encountered.
	Errors []LexError
}

// utf8BOM is the UTF-8 Byte Order Mark sequence (U+FEFF).
const utf8BOM = "\xef\xbb\xbf"

// LineIndex maps between byte offsets and 0-based UTF-16 LSP Positions,
// and provides O(1) line text lookup.
// If the input starts with a UTF-8 BOM, line 0 begins immediately after the BOM
// so that LSP Character positions start at 0 while Offset remains exact in source.
type LineIndex struct {
	source     string
	bomLen     int
	lineStarts []int
	lineEnds   []int
}

// NewLineIndex builds a LineIndex for source.
func NewLineIndex(source string) *LineIndex {
	bomLen := 0
	if strings.HasPrefix(source, utf8BOM) {
		bomLen = len(utf8BOM)
	}

	// Cap initial pre-allocation to avoid large wasted backing arrays on files
	// with huge single-line strings or binary hex blobs; trim excess after scan.
	estLines := min(len(source)/40+8, 1024)
	starts := make([]int, 0, estLines)
	ends := make([]int, 0, estLines)

	lineStart := bomLen
	for i := bomLen; i < len(source); {
		b := source[i]
		if b == '\r' {
			starts = append(starts, lineStart)
			ends = append(ends, i)
			if i+1 < len(source) && source[i+1] == '\n' {
				i += 2
			} else {
				i++
			}
			lineStart = i
			continue
		}
		if b == '\n' {
			starts = append(starts, lineStart)
			ends = append(ends, i)
			i++
			lineStart = i
			continue
		}
		i++
	}

	starts = append(starts, lineStart)
	ends = append(ends, len(source))

	return &LineIndex{
		source:     source,
		bomLen:     bomLen,
		lineStarts: shrinkSlice(starts),
		lineEnds:   shrinkSlice(ends),
	}
}

// shrinkSlice returns nil for empty slices, clips slices whose capacity is close
// to their length, and copies significantly over-allocated slices into an exact-sized
// backing array so oversized transient buffers can be GC'd promptly.
func shrinkSlice[S ~[]E, E any](s S) S {
	if len(s) == 0 {
		return nil
	}
	if cap(s) <= len(s)+len(s)/4+8 {
		return slices.Clip(s)
	}
	out := make(S, len(s))
	copy(out, s)
	return out
}

// Source returns the original source string indexed by this LineIndex.
func (li *LineIndex) Source() string {
	return li.source
}

// HasBOM reports whether the source string started with a UTF-8 BOM.
func (li *LineIndex) HasBOM() bool {
	return li.bomLen > 0
}

// LineCount returns the total number of lines (always >= 1).
func (li *LineIndex) LineCount() int {
	return len(li.lineStarts)
}

// LineText returns the text of the 0-based line without its trailing line ending.
// Returns "" if line is out of bounds.
func (li *LineIndex) LineText(line int) string {
	if line < 0 || line >= len(li.lineStarts) {
		return ""
	}
	return li.source[li.lineStarts[line]:li.lineEnds[line]]
}

// LineStartOffset returns the byte offset of the start of the 0-based line.
func (li *LineIndex) LineStartOffset(line int) int {
	if line < 0 {
		return li.bomLen
	}
	if line >= len(li.lineStarts) {
		return len(li.source)
	}
	return li.lineStarts[line]
}

// LineEndOffset returns the byte offset of the end of the 0-based line (excluding \r/\n).
func (li *LineIndex) LineEndOffset(line int) int {
	if line < 0 {
		return li.bomLen
	}
	if line >= len(li.lineEnds) {
		return len(li.source)
	}
	return li.lineEnds[line]
}

// LineUTF16Len returns the length of the 0-based line in UTF-16 code units.
func (li *LineIndex) LineUTF16Len(line int) int {
	return utf16Len(li.LineText(line))
}

// PositionAt converts a byte offset in source into a 0-based UTF-16 LSP Position.
func (li *LineIndex) PositionAt(offset int) Position {
	if offset < li.bomLen {
		offset = li.bomLen
	}
	if offset > len(li.source) {
		offset = len(li.source)
	}

	// Find the first line starting strictly after offset, then step back one.
	line := max(sort.Search(len(li.lineStarts), func(i int) bool {
		return li.lineStarts[i] > offset
	})-1, 0)

	limit := min(offset, li.lineEnds[line])

	char := utf16Len(li.source[li.lineStarts[line]:limit])
	return Position{
		Line:      line,
		Character: char,
		Offset:    offset,
	}
}

// OffsetAt converts a 0-based LSP (line, utf16Char) position into a byte offset in source.
func (li *LineIndex) OffsetAt(line, char int) int {
	if line < 0 {
		return li.bomLen
	}
	if line >= len(li.lineStarts) {
		return len(li.source)
	}
	start := li.lineStarts[line]
	end := li.lineEnds[line]
	if char <= 0 {
		return start
	}

	col := 0
	for i := start; i < end; {
		if col >= char {
			return i
		}
		if li.source[i] < utf8.RuneSelf {
			col++
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(li.source[i:end])
		units := runeUTF16Len(r)
		if col+units > char {
			return i
		}
		col += units
		i += size
	}
	return end
}

// utf16Len computes the number of UTF-16 code units needed to encode s.
func utf16Len(s string) int {
	n := 0
	for i := 0; i < len(s); {
		if s[i] < utf8.RuneSelf {
			n++
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		n += runeUTF16Len(r)
		i += size
	}
	return n
}

// runeUTF16Len returns the number of UTF-16 code units for a decoded rune (1 for BMP, 2 for astral).
func runeUTF16Len(r rune) int {
	if r >= 0x10000 {
		return 2
	}
	return 1
}
