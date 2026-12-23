package lexer

import (
	"strings"
	"testing"
)

func nonEOFNonNewline(tokens []Token) []Token {
	out := make([]Token, 0, len(tokens))
	for _, t := range tokens {
		if t.Kind == TokenEOF || t.Kind == TokenNewline {
			continue
		}
		out = append(out, t)
	}
	return out
}

func TestLineIndex_UTF16AndBOM(t *testing.T) {
	// Line 0: `Local $s = "你好😀" & $x`
	// UTF-16 positions on line 0:
	//   `Local $s = "` -> 12 ASCII chars (0..11)
	//   `你` -> 1 UTF-16 unit (col 12), 3 UTF-8 bytes
	//   `好` -> 1 UTF-16 unit (col 13), 3 UTF-8 bytes
	//   `😀` (U+1F600) -> 2 UTF-16 units (col 14..15), 4 UTF-8 bytes
	//   `"` -> col 16
	//   ` & ` -> cols 17, 18, 19
	//   `$x` -> cols 20..22
	line0 := "Local $s = \"你好😀\" & $x"
	line1 := "Return $s"
	src := "\xef\xbb\xbf" + line0 + "\r\n" + line1

	li := NewLineIndex(src)
	if !li.HasBOM() {
		t.Fatalf("expected HasBOM() = true")
	}
	if li.LineCount() != 2 {
		t.Fatalf("LineCount() = %d, want 2", li.LineCount())
	}
	if got := li.LineText(0); got != line0 {
		t.Fatalf("LineText(0) = %q, want %q", got, line0)
	}
	if got := li.LineText(1); got != line1 {
		t.Fatalf("LineText(1) = %q, want %q", got, line1)
	}
	if got := li.LineUTF16Len(0); got != 22 {
		t.Fatalf("LineUTF16Len(0) = %d, want 22", got)
	}

	xByteOff := strings.Index(src, "$x")
	pos := li.PositionAt(xByteOff)
	if pos.Line != 0 || pos.Character != 20 || pos.Offset != xByteOff {
		t.Fatalf("PositionAt($x) = %+v, want {Line:0 Character:20 Offset:%d}", pos, xByteOff)
	}
	if gotOff := li.OffsetAt(0, 20); gotOff != xByteOff {
		t.Fatalf("OffsetAt(0, 20) = %d, want %d", gotOff, xByteOff)
	}

	// Offset inside surrogate pair (col 15) should snap to start of 😀 rune.
	emojiOff := strings.Index(src, "😀")
	if gotOff := li.OffsetAt(0, 15); gotOff != emojiOff {
		t.Fatalf("OffsetAt(0, 15) = %d, want %d", gotOff, emojiOff)
	}
	if gotOff := li.OffsetAt(0, 16); gotOff != emojiOff+len("😀") {
		t.Fatalf("OffsetAt(0, 16) = %d, want %d", gotOff, emojiOff+len("😀"))
	}

	// Line 1 start.
	retOff := strings.Index(src, "Return")
	pos1 := li.PositionAt(retOff)
	if pos1.Line != 1 || pos1.Character != 0 || pos1.Offset != retOff {
		t.Fatalf("PositionAt(Return) = %+v, want {Line:1 Character:0 Offset:%d}", pos1, retOff)
	}
	if gotOff := li.OffsetAt(1, 0); gotOff != retOff {
		t.Fatalf("OffsetAt(1, 0) = %d, want %d", gotOff, retOff)
	}
}

func TestLex_UTF16ColumnsAndBOM(t *testing.T) {
	src := "\xef\xbb\xbfLocal $s = \"中文😀\" & $y"
	res := Lex(src)
	if len(res.Errors) != 0 {
		t.Fatalf("unexpected lex errors: %+v", res.Errors)
	}

	toks := nonEOFNonNewline(res.Tokens)
	// Expected: Local, $s, =, "中文😀", &, $y
	if len(toks) != 6 {
		t.Fatalf("got %d tokens, want 6: %+v", len(toks), toks)
	}

	// Local starts at col 0 (BOM skipped), byte offset 3.
	if toks[0].Kind != TokenIdent || toks[0].Text != "Local" || toks[0].Lower != "local" {
		t.Fatalf("tok[0] = %+v", toks[0])
	}
	if toks[0].Range.Start.Line != 0 || toks[0].Range.Start.Character != 0 || toks[0].Range.Start.Offset != 3 {
		t.Fatalf("tok[0].Range.Start = %+v, want {0, 0, 3}", toks[0].Range.Start)
	}

	// String "中文😀": cols 11..17 (`"`=11, `中`=12, `文`=13, `😀`=14..15, `"`=16 -> End=17)
	strTok := toks[3]
	if strTok.Kind != TokenString || strTok.Text != "\"中文😀\"" {
		t.Fatalf("strTok = %+v", strTok)
	}
	if strTok.Range.Start.Character != 11 || strTok.Range.End.Character != 17 {
		t.Fatalf("strTok cols = [%d, %d), want [11, 17)", strTok.Range.Start.Character, strTok.Range.End.Character)
	}
	if src[strTok.Range.Start.Offset:strTok.Range.End.Offset] != strTok.Text {
		t.Fatalf("byte slice mismatch for strTok")
	}

	// $y starts at col 20 (`"` ended at 17, ` `=17, `&`=18, ` `=19, `$y`=20..22).
	yTok := toks[5]
	if yTok.Kind != TokenVariable || yTok.Text != "$y" {
		t.Fatalf("yTok = %+v", yTok)
	}
	if yTok.Range.Start.Character != 20 || yTok.Range.End.Character != 22 {
		t.Fatalf("yTok cols = [%d, %d), want [20, 22)", yTok.Range.Start.Character, yTok.Range.End.Character)
	}
}

func TestLex_NestedBlockComments(t *testing.T) {
	src := strings.Join([]string{
		"#cs outer start",
		"  #COMMENTS-START inner start",
		"  Local $ignored = 1",
		"  #comments-end inner end",
		"  Local $stillIgnored = 2",
		"#CE outer end",
		"#customDirective",
		"#cs_not_comment",
		"Local $real = 3",
	}, "\n")

	res := Lex(src)
	if len(res.Errors) != 0 {
		t.Fatalf("unexpected errors: %+v", res.Errors)
	}
	if len(res.Comments) != 1 {
		t.Fatalf("got %d comments, want 1: %+v", len(res.Comments), res.Comments)
	}
	if res.Comments[0].Range.Start.Line != 0 || res.Comments[0].Range.End.Line != 5 {
		t.Fatalf("outer comment lines = %d..%d, want 0..5", res.Comments[0].Range.Start.Line, res.Comments[0].Range.End.Line)
	}
	if len(res.CommentBlocks) != 2 {
		t.Fatalf("got %d CommentBlocks, want 2: %+v", len(res.CommentBlocks), res.CommentBlocks)
	}
	// Inner block closes first (lines 1..3), outer closes second (lines 0..5).
	if res.CommentBlocks[0].StartLine != 1 || res.CommentBlocks[0].EndLine != 3 {
		t.Fatalf("CommentBlocks[0] = %+v, want lines 1..3", res.CommentBlocks[0])
	}
	if res.CommentBlocks[1].StartLine != 0 || res.CommentBlocks[1].EndLine != 5 {
		t.Fatalf("CommentBlocks[1] = %+v, want lines 0..5", res.CommentBlocks[1])
	}

	toks := nonEOFNonNewline(res.Tokens)
	// Expected: #customDirective, #cs_not_comment, Local, $real, =, 3
	if len(toks) != 6 {
		t.Fatalf("got %d tokens, want 6: %+v", len(toks), toks)
	}
	if toks[0].Kind != TokenDirective || toks[0].Text != "#customDirective" {
		t.Fatalf("toks[0] = %+v", toks[0])
	}
	if toks[1].Kind != TokenDirective || toks[1].Text != "#cs_not_comment" {
		t.Fatalf("toks[1] = %+v", toks[1])
	}
	if toks[2].Text != "Local" || toks[2].Range.Start.Line != 8 {
		t.Fatalf("toks[2] = %+v, want Local on line 8", toks[2])
	}
}

func TestLex_UnclosedBlockCommentAndUnmatchedCE(t *testing.T) {
	t.Run("unclosed #cs", func(t *testing.T) {
		res := Lex("#cs\nLocal $x = 1\n")
		if len(res.Errors) != 1 {
			t.Fatalf("got %d errors, want 1: %+v", len(res.Errors), res.Errors)
		}
		if len(nonEOFNonNewline(res.Tokens)) != 0 {
			t.Fatalf("expected no code tokens inside unclosed #cs, got %+v", res.Tokens)
		}
	})

	t.Run("unmatched #ce", func(t *testing.T) {
		res := Lex("#ce stray\nLocal $x = 1")
		if len(res.Errors) != 1 {
			t.Fatalf("got %d errors, want 1: %+v", len(res.Errors), res.Errors)
		}
		toks := nonEOFNonNewline(res.Tokens)
		if len(toks) < 4 || toks[len(toks)-3].Text != "$x" {
			t.Fatalf("expected recovery after unmatched #ce, got %+v", toks)
		}
	})
}

func TestLex_LineContinuationWithInlineComments(t *testing.T) {
	src := strings.Join([]string{
		`Local $s = "hello " & _ ; first part`,
		`    "中文 " & _ ; 中文注释`,
		`    "world"`,
		`Local $next = 1`,
	}, "\n")

	res := Lex(src)
	if len(res.Errors) != 0 {
		t.Fatalf("unexpected errors: %+v", res.Errors)
	}
	if len(res.Comments) != 2 {
		t.Fatalf("got %d comments, want 2: %+v", len(res.Comments), res.Comments)
	}
	if res.Comments[0].Text != "; first part" || res.Comments[0].Range.Start.Line != 0 {
		t.Fatalf("comment[0] = %+v", res.Comments[0])
	}
	if res.Comments[1].Text != "; 中文注释" || res.Comments[1].Range.Start.Line != 1 {
		t.Fatalf("comment[1] = %+v", res.Comments[1])
	}

	// Verify there is NO TokenNewline between line 0, line 1, and line 2,
	// and ONE TokenNewline separating `"world"` from `Local $next = 1`.
	var newlineLines []int
	for _, tok := range res.Tokens {
		if tok.Kind == TokenNewline {
			newlineLines = append(newlineLines, tok.Range.Start.Line)
		}
	}
	if len(newlineLines) != 1 || newlineLines[0] != 2 {
		t.Fatalf("newlineLines = %v, want [2]", newlineLines)
	}

	// Verify exact physical line/column preserved on continued tokens.
	toks := nonEOFNonNewline(res.Tokens)
	// [0]Local [1]$s [2]= [3]"hello " [4]& [5]"中文 " [6]& [7]"world" [8]Local [9]$next [10]= [11]1
	if len(toks) != 12 {
		t.Fatalf("got %d tokens, want 12: %+v", len(toks), toks)
	}
	if toks[5].Text != `"中文 "` || toks[5].Range.Start.Line != 1 || toks[5].Range.Start.Character != 4 || toks[5].Range.End.Character != 9 {
		t.Fatalf("toks[5] = %+v, want line 1 cols [4, 9)", toks[5])
	}
	if toks[7].Text != `"world"` || toks[7].Range.Start.Line != 2 || toks[7].Range.Start.Character != 4 {
		t.Fatalf("toks[7] = %+v, want line 2 col 4", toks[7])
	}
	if toks[8].Text != "Local" || toks[8].Range.Start.Line != 3 || toks[8].Range.Start.Character != 0 {
		t.Fatalf("toks[8] = %+v, want line 3 col 0", toks[8])
	}
}

func TestLex_StringsDoubledQuotesAndBackslash(t *testing.T) {
	tests := []struct {
		name     string
		src      string
		wantText string
		wantErr  bool
	}{
		{
			name:     "double-quoted doubled escape",
			src:      `"a""b"`,
			wantText: `"a""b"`,
		},
		{
			name:     "single-quoted doubled escape",
			src:      `'don''t'`,
			wantText: `'don''t'`,
		},
		{
			name:     "literal backslash before closing quote",
			src:      `"C:\Users\Admin\"`,
			wantText: `"C:\Users\Admin\"`,
		},
		{
			name:     "only escaped quote inside quotes",
			src:      `""""`,
			wantText: `""""`,
		},
		{
			name:     "empty double string",
			src:      `""`,
			wantText: `""`,
		},
		{
			name:     "unclosed double string",
			src:      `"unterminated`,
			wantText: `"unterminated`,
			wantErr:  true,
		},
		{
			name:     "unclosed triple quote",
			src:      `"""`,
			wantText: `"""`,
			wantErr:  true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := Lex(tc.src)
			if tc.wantErr && len(res.Errors) == 0 {
				t.Fatalf("expected lex error, got none")
			}
			if !tc.wantErr && len(res.Errors) != 0 {
				t.Fatalf("unexpected errors: %+v", res.Errors)
			}
			toks := nonEOFNonNewline(res.Tokens)
			if len(toks) != 1 || toks[0].Kind != TokenString || toks[0].Text != tc.wantText {
				t.Fatalf("got tokens %+v, want single TokenString %q", toks, tc.wantText)
			}
		})
	}
}

func TestLex_IncludeFormsAndDirectives(t *testing.T) {
	src := strings.Join([]string{
		`#include-once`,
		`  #Include <Array.au3>`,
		`#INCLUDE "sub\helper.au3" ; relative`,
		`#include 'single.au3'`,
		`#Region Bob's Helpers`,
		`#AutoIt3Wrapper_AU3Check_Parameters=-q -d -w- 3`,
		`#NoTrayIcon`,
		`#pragma compile(Out, test.exe)`,
		`#EndRegion Bob's Helpers`,
	}, "\n")

	res := Lex(src)
	if len(res.Errors) != 0 {
		t.Fatalf("unexpected errors (apostrophes in #Region must not fail): %+v", res.Errors)
	}

	toks := nonEOFNonNewline(res.Tokens)
	type wantTok struct {
		kind  TokenKind
		text  string
		lower string
	}
	wants := []wantTok{
		{TokenDirective, "#include-once", "#include-once"},
		{TokenDirective, "#Include", "#include"},
		{TokenIncludePath, "<Array.au3>", "<array.au3>"},
		{TokenDirective, "#INCLUDE", "#include"},
		{TokenIncludePath, `"sub\helper.au3"`, `"sub\helper.au3"`},
		{TokenDirective, "#include", "#include"},
		{TokenIncludePath, `'single.au3'`, `'single.au3'`},
		{TokenDirective, "#Region", "#region"},
		{TokenDirective, "#AutoIt3Wrapper_AU3Check_Parameters", "#autoit3wrapper_au3check_parameters"},
		{TokenDirective, "#NoTrayIcon", "#notrayicon"},
		{TokenDirective, "#pragma", "#pragma"},
		{TokenIdent, "compile", "compile"},
		{TokenLParen, "(", "("},
		{TokenIdent, "Out", "out"},
		{TokenComma, ",", ","},
		{TokenIdent, "test", "test"},
		{TokenDot, ".", "."},
		{TokenIdent, "exe", "exe"},
		{TokenRParen, ")", ")"},
		{TokenDirective, "#EndRegion", "#endregion"},
	}

	if len(toks) != len(wants) {
		t.Fatalf("got %d tokens, want %d:\n%#v", len(toks), len(wants), toks)
	}
	for i, w := range wants {
		if toks[i].Kind != w.kind || toks[i].Text != w.text || toks[i].Lower != w.lower {
			t.Errorf("tok[%d] = {%v %q %q}, want {%v %q %q}",
				i, toks[i].Kind, toks[i].Text, toks[i].Lower, w.kind, w.text, w.lower)
		}
	}
}

func TestLex_NumbersVariablesMacrosAndOperators(t *testing.T) {
	src := `Local $v1 = 0xFF + 0X0 + 123 + 3.14 + .5 + 1.5e10 + 2.3E-5 + 3e+8
$v1 += 1
$v1 -= 1
$v1 *= 2
$v1 /= 2
$v1 &= @CRLF
If $v1 == 1 And $v1 <> 2 And $v1 <= 3 And $v1 >= 0 And $v1 < 5 And $v1 > 0 Then
$x = ($v1 ^ 2) ? $v1 : $1`

	res := Lex(src)
	if len(res.Errors) != 0 {
		t.Fatalf("unexpected errors: %+v", res.Errors)
	}

	toks := nonEOFNonNewline(res.Tokens)
	wantNumbers := []string{"0xFF", "0X0", "123", "3.14", ".5", "1.5e10", "2.3E-5", "3e+8"}
	var gotNumbers []string
	var gotMacros []string
	var gotOps []string
	var gotVars []string

	for _, tok := range toks {
		switch tok.Kind {
		case TokenNumber:
			if tok.Range.Start.Line == 0 {
				gotNumbers = append(gotNumbers, tok.Text)
			}
		case TokenMacro:
			gotMacros = append(gotMacros, tok.Text)
		case TokenOperator:
			gotOps = append(gotOps, tok.Text)
		case TokenVariable:
			gotVars = append(gotVars, tok.Text)
		}
	}

	if strings.Join(gotNumbers, ",") != strings.Join(wantNumbers, ",") {
		t.Errorf("line 0 numbers = %v, want %v", gotNumbers, wantNumbers)
	}
	if len(gotMacros) != 1 || gotMacros[0] != "@CRLF" {
		t.Errorf("macros = %v, want [@CRLF]", gotMacros)
	}
	// Ensure numeric-named variable `$1` is lexed as TokenVariable.
	if gotVars[len(gotVars)-1] != "$1" {
		t.Errorf("last variable = %q, want $1", gotVars[len(gotVars)-1])
	}

	requiredOps := []string{"+=", "-=", "*=", "/=", "&=", "==", "<>", "<=", ">=", "<", ">", "^", "?", ":"}
	opSet := make(map[string]bool, len(gotOps))
	for _, op := range gotOps {
		opSet[op] = true
	}
	for _, req := range requiredOps {
		if !opSet[req] {
			t.Errorf("missing expected operator %q in %v", req, gotOps)
		}
	}
}

func TestLex_CompactAllocationsAndSkipUnusedLower(t *testing.T) {
	// ~350 KB script dominated by a large #cs...#ce block comment and a 256 KB uppercase hex string.
	hexPayload := strings.Repeat("ABCDEF0123456789", 16*1024) // 256 KB
	blockComment := "#cs\n" + strings.Repeat("UPPERCASE BLOCK COMMENT LINE\n", 4096) + "#ce\n"
	src := blockComment + "; UPPERCASE LINE COMMENT\nLocal $bBlob = \"" + hexPayload + "\"\nLocal $n = 0xDEADBEEF\n"

	res := Lex(src)
	if len(res.Errors) != 0 {
		t.Fatalf("unexpected lex errors: %+v", res.Errors)
	}

	// Token slice capacity must be shrunk tightly to actual token count (not len(src)/6 ≈ 60k+ tokens).
	if cap(res.Tokens) > 64 || cap(res.Tokens) != len(res.Tokens) {
		t.Errorf("cap(res.Tokens) = %d (len=%d), expected exact tightly shrunk capacity <= 64", cap(res.Tokens), len(res.Tokens))
	}

	// Both block and line comments must not allocate unused Lower copies.
	if len(res.Comments) != 2 {
		t.Fatalf("got %d comments, want 2", len(res.Comments))
	}
	for i, c := range res.Comments {
		if c.Lower != "" {
			t.Fatalf("comment[%d].Lower = %q, want empty (unused)", i, c.Lower)
		}
	}

	// TokenString and TokenNumber must not allocate unused Lower copies, while
	// TokenIdent and TokenVariable retain lowercased forms.
	var sawString, sawNumber, sawIdent, sawVar bool
	for _, tok := range res.Tokens {
		switch tok.Kind {
		case TokenString:
			sawString = true
			if tok.Lower != "" {
				t.Errorf("TokenString.Lower = %q, want empty", tok.Lower)
			}
		case TokenNumber:
			sawNumber = true
			if tok.Lower != "" {
				t.Errorf("TokenNumber.Lower = %q, want empty", tok.Lower)
			}
		case TokenIdent:
			sawIdent = true
			if tok.Lower != strings.ToLower(tok.Text) {
				t.Errorf("TokenIdent.Lower = %q, want %q", tok.Lower, strings.ToLower(tok.Text))
			}
		case TokenVariable:
			sawVar = true
			if tok.Lower != strings.ToLower(tok.Text) {
				t.Errorf("TokenVariable.Lower = %q, want %q", tok.Lower, strings.ToLower(tok.Text))
			}
		}
	}
	if !sawString || !sawNumber || !sawIdent || !sawVar {
		t.Fatalf("missing expected token kinds: str=%v num=%v ident=%v var=%v", sawString, sawNumber, sawIdent, sawVar)
	}
}
