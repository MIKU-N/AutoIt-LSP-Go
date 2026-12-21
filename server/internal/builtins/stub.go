package builtins

import (
	"net/url"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	// VirtualStubScheme is the custom URI scheme for read-only AutoIt3 built-in stubs.
	VirtualStubScheme = "autoit-builtin"
	// VirtualStubURI is the canonical URI for the generated built-in declaration stub.
	VirtualStubURI = "autoit-builtin:///builtins.au3"

	autoitDocsFunctionsBase    = "https://www.autoitscript.com/autoit3/docs/functions/"
	autoitDocsLibFunctionsBase = "https://www.autoitscript.com/autoit3/docs/libfunctions/"
	autoitDocsMacrosURL        = "https://www.autoitscript.com/autoit3/docs/macros.htm"
)

// StubRange is a 0-based UTF-16 LSP range inside the virtual stub document.
type StubRange struct {
	StartLine int
	StartChar int
	EndLine   int
	EndChar   int
}

// VirtualStub holds the deterministic read-only AutoIt3 declaration stub
// (`autoit-builtin:///builtins.au3`) and exact UTF-16 selection ranges for
// native built-in functions, macros, constants, and offline UDF fallbacks.
type VirtualStub struct {
	URI     string
	Content string

	funcs  map[string]StubRange
	macros map[string]StubRange
	consts map[string]StubRange
}

// IsVirtualStubURI reports whether uri uses the `autoit-builtin:` URI scheme.
func IsVirtualStubURI(uri string) bool {
	trimmed := strings.TrimSpace(uri)
	return len(trimmed) > len(VirtualStubScheme) &&
		strings.EqualFold(trimmed[:len(VirtualStubScheme)], VirtualStubScheme) &&
		trimmed[len(VirtualStubScheme)] == ':'
}

// IsBuiltinStubDocumentURI reports whether uri refers to the canonical
// `builtins.au3` virtual document under the `autoit-builtin:` scheme
// (accepting normalized slash/casing variants).
func IsBuiltinStubDocumentURI(uri string) bool {
	if !IsVirtualStubURI(uri) {
		return false
	}
	trimmed := strings.TrimSpace(uri)
	if u, err := url.Parse(trimmed); err == nil {
		combined := strings.TrimLeft(u.Host+"/"+u.Path, "/")
		if u.Opaque != "" {
			combined = strings.TrimLeft(u.Opaque, "/")
		}
		return strings.EqualFold(combined, "builtins.au3")
	}
	rest := strings.TrimLeft(trimmed[len(VirtualStubScheme)+1:], "/")
	return strings.EqualFold(rest, "builtins.au3")
}

// LookupFunctionRange returns the exact UTF-16 range of the function name
// identifier inside the virtual stub (case-insensitive).
func (v *VirtualStub) LookupFunctionRange(name string) (StubRange, bool) {
	if v == nil || name == "" {
		return StubRange{}, false
	}
	r, ok := v.funcs[strings.ToLower(strings.TrimSpace(name))]
	return r, ok
}

// LookupMacroRange returns the exact UTF-16 range of the `@Macro` token
// inside the virtual stub (case-insensitive).
func (v *VirtualStub) LookupMacroRange(name string) (StubRange, bool) {
	if v == nil || name == "" {
		return StubRange{}, false
	}
	r, ok := v.macros[strings.ToLower(strings.TrimSpace(name))]
	return r, ok
}

// LookupConstantRange returns the exact UTF-16 range of the `$CONSTANT` token
// inside the virtual stub (case-insensitive).
func (v *VirtualStub) LookupConstantRange(name string) (StubRange, bool) {
	if v == nil || name == "" {
		return StubRange{}, false
	}
	r, ok := v.consts[strings.ToLower(strings.TrimSpace(name))]
	return r, ok
}

// FunctionCount returns the number of functions indexed in the virtual stub.
func (v *VirtualStub) FunctionCount() int {
	if v == nil {
		return 0
	}
	return len(v.funcs)
}

// MacroCount returns the number of macros indexed in the virtual stub.
func (v *VirtualStub) MacroCount() int {
	if v == nil {
		return 0
	}
	return len(v.macros)
}

// ConstantCount returns the number of constants indexed in the virtual stub.
func (v *VirtualStub) ConstantCount() int {
	if v == nil {
		return 0
	}
	return len(v.consts)
}

type stubMacroEntry struct {
	name string
	doc  string
}

type stubConstEntry struct {
	name            string
	detail          string
	doc             string
	signature       string
	requiredInclude string
}

type stubBuilder struct {
	b    strings.Builder
	line int
}

func (sb *stubBuilder) writeLine(s string) int {
	ln := sb.line
	sb.b.WriteString(s)
	sb.b.WriteByte('\n')
	sb.line++
	return ln
}

func (sb *stubBuilder) writeBlank() {
	sb.b.WriteByte('\n')
	sb.line++
}

func (sb *stubBuilder) writeCommentBlock(prefix, text string) {
	cleaned := strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	if cleaned == "" {
		return
	}
	lines := strings.Split(cleaned, "\n")
	for i, raw := range lines {
		ln := strings.TrimSpace(raw)
		if ln == "" {
			continue
		}
		if i == 0 && prefix != "" {
			sb.writeLine("; " + prefix + ln)
		} else if prefix != "" {
			sb.writeLine(";   " + ln)
		} else {
			sb.writeLine("; " + ln)
		}
	}
}

func buildVirtualStub(r *Registry) *VirtualStub {
	stub := &VirtualStub{
		URI:    VirtualStubURI,
		funcs:  make(map[string]StubRange),
		macros: make(map[string]StubRange),
		consts: make(map[string]StubRange),
	}
	if r == nil {
		return stub
	}

	var nativeFuncs []*SignatureEntry
	var udfFuncs []*SignatureEntry
	seenFunc := make(map[string]struct{}, len(r.signatures))
	for i := range r.signatures {
		sig := &r.signatures[i]
		key := strings.ToLower(strings.TrimSpace(sig.Name))
		if key == "" {
			continue
		}
		if _, dup := seenFunc[key]; dup {
			continue
		}
		seenFunc[key] = struct{}{}
		if sig.RequiredInclude == "" {
			nativeFuncs = append(nativeFuncs, sig)
		} else {
			udfFuncs = append(udfFuncs, sig)
		}
	}

	sort.Slice(nativeFuncs, func(i, j int) bool {
		return strings.ToLower(nativeFuncs[i].Name) < strings.ToLower(nativeFuncs[j].Name)
	})
	sort.Slice(udfFuncs, func(i, j int) bool {
		return strings.ToLower(udfFuncs[i].Name) < strings.ToLower(udfFuncs[j].Name)
	})

	// Collect unique macros and constants from hovers and completions.
	macroMap := make(map[string]stubMacroEntry)
	constMap := make(map[string]stubConstEntry)

	for i := range r.hovers {
		h := &r.hovers[i]
		if h.Name == "" {
			continue
		}
		key := strings.ToLower(h.Name)
		switch h.Name[0] {
		case '@':
			if _, ok := macroMap[key]; !ok {
				macroMap[key] = stubMacroEntry{
					name: h.Name,
					doc:  h.Documentation,
				}
			}
		case '$':
			if _, ok := constMap[key]; !ok {
				constMap[key] = stubConstEntry{
					name:            h.Name,
					detail:          h.Detail,
					doc:             h.Documentation,
					signature:       h.Signature,
					requiredInclude: h.RequiredInclude,
				}
			}
		}
	}

	for i := range r.completions {
		c := &r.completions[i]
		if c.Label == "" {
			continue
		}
		key := strings.ToLower(c.Label)
		switch c.Label[0] {
		case '@':
			if _, ok := macroMap[key]; !ok {
				macroMap[key] = stubMacroEntry{
					name: c.Label,
					doc:  c.Documentation,
				}
			}
		case '$':
			if _, ok := constMap[key]; !ok {
				constMap[key] = stubConstEntry{
					name:            c.Label,
					detail:          c.Detail,
					doc:             c.Documentation,
					requiredInclude: c.RequiredInclude,
				}
			}
		}
	}

	macros := make([]stubMacroEntry, 0, len(macroMap))
	for _, m := range macroMap {
		macros = append(macros, m)
	}
	sort.Slice(macros, func(i, j int) bool {
		return strings.ToLower(macros[i].name) < strings.ToLower(macros[j].name)
	})

	consts := make([]stubConstEntry, 0, len(constMap))
	for _, c := range constMap {
		consts = append(consts, c)
	}
	sort.Slice(consts, func(i, j int) bool {
		return strings.ToLower(consts[i].name) < strings.ToLower(consts[j].name)
	})

	var sb stubBuilder
	// Estimate size upfront (~2 MB) to minimize buffer reallocations.
	sb.b.Grow(2 * 1024 * 1024)

	sb.writeLine("; =============================================================================")
	sb.writeLine("; AutoIt3 Built-in Declarations (Read-Only Virtual Stub)")
	sb.writeLine("; URI: " + VirtualStubURI)
	sb.writeLine(";")
	sb.writeLine("; Generated by AutoIt-LSP-Go for Go to Definition & Peek Definition.")
	sb.writeLine("; Native AutoIt3 functions and macros are implemented in C++ inside AutoIt3.exe.")
	sb.writeLine("; Official UDFs and constants resolve to local AutoIt3\\Include\\*.au3 files when")
	sb.writeLine("; AutoIt3 is installed; this stub provides an offline declaration fallback.")
	sb.writeLine("; =============================================================================")
	sb.writeBlank()

	// Section 1: Native built-in functions.
	sb.writeLine("#Region Native AutoIt3 Built-in Functions")
	sb.writeBlank()
	for _, sig := range nativeFuncs {
		emitStubFunction(&sb, stub, sig, false)
	}
	sb.writeLine("#EndRegion Native AutoIt3 Built-in Functions")
	sb.writeBlank()

	// Section 2: Native macros.
	sb.writeLine("#Region Native AutoIt3 Macros")
	sb.writeBlank()
	for _, m := range macros {
		sb.writeCommentBlock("", m.doc)
		sb.writeLine("; Docs: " + autoitDocsMacrosURL)
		ln := sb.writeLine(m.name)
		stub.macros[strings.ToLower(m.name)] = StubRange{
			StartLine: ln,
			StartChar: 0,
			EndLine:   ln,
			EndChar:   utf16Len(m.name),
		}
		sb.writeBlank()
	}
	sb.writeLine("#EndRegion Native AutoIt3 Macros")
	sb.writeBlank()

	// Section 3: Official constants (offline fallback).
	sb.writeLine("#Region Official AutoIt3 Constants (Offline Fallback)")
	sb.writeBlank()
	constPrefix := "Global Const "
	constStartChar := utf16Len(constPrefix)
	for _, c := range consts {
		if c.requiredInclude != "" {
			sb.writeLine("; Requires: #include <" + c.requiredInclude + ">")
		}
		if c.detail != "" {
			sb.writeLine("; Category: " + sanitizeSingleLine(c.detail))
		}
		val, desc := extractConstantValueAndDesc(c)
		sb.writeCommentBlock("", desc)
		declLine := constPrefix + c.name + " = " + val
		ln := sb.writeLine(declLine)
		stub.consts[strings.ToLower(c.name)] = StubRange{
			StartLine: ln,
			StartChar: constStartChar,
			EndLine:   ln,
			EndChar:   constStartChar + utf16Len(c.name),
		}
		sb.writeBlank()
	}
	sb.writeLine("#EndRegion Official AutoIt3 Constants (Offline Fallback)")
	sb.writeBlank()

	// Section 4: Official UDF / WinAPIEx functions (offline fallback).
	sb.writeLine("#Region Official AutoIt3 UDF / WinAPIEx Functions (Offline Fallback)")
	sb.writeBlank()
	for _, sig := range udfFuncs {
		emitStubFunction(&sb, stub, sig, true)
	}
	sb.writeLine("#EndRegion Official AutoIt3 UDF / WinAPIEx Functions (Offline Fallback)")

	stub.Content = sb.b.String()
	return stub
}

func emitStubFunction(sb *stubBuilder, stub *VirtualStub, sig *SignatureEntry, isUDF bool) {
	if sig.RequiredInclude != "" {
		sb.writeLine("; Requires: #include <" + sig.RequiredInclude + ">")
	}
	if sig.Label != "" {
		sb.writeLine("; Signature: " + sanitizeSingleLine(sig.Label))
	}
	if sig.Documentation != "" {
		sb.writeCommentBlock("Description: ", sig.Documentation)
	}
	if len(sig.Params) > 0 {
		sb.writeLine("; Parameters:")
		for _, p := range sig.Params {
			lbl := sanitizeSingleLine(p.Label)
			doc := sanitizeSingleLine(p.Documentation)
			if lbl == "" {
				continue
			}
			if doc != "" {
				sb.writeLine(";   " + lbl + " - " + doc)
			} else {
				sb.writeLine(";   " + lbl)
			}
		}
	}
	sb.writeLine("; Docs: " + docsURLForFunction(sig.Name, isUDF))

	params := buildStubParamList(sig.Params)
	funcPrefix := "Func "
	declLine := funcPrefix + sig.Name + "(" + params + ")"
	ln := sb.writeLine(declLine)
	startChar := utf16Len(funcPrefix)
	stub.funcs[strings.ToLower(sig.Name)] = StubRange{
		StartLine: ln,
		StartChar: startChar,
		EndLine:   ln,
		EndChar:   startChar + utf16Len(sig.Name),
	}
	sb.writeLine("EndFunc")
	sb.writeBlank()
}

func docsURLForFunction(name string, isUDF bool) string {
	if isUDF || strings.HasPrefix(name, "_") {
		return autoitDocsLibFunctionsBase + name + ".htm"
	}
	return autoitDocsFunctionsBase + name + ".htm"
}

// buildStubParamList converts documentation ParamDoc entries into a syntactically
// valid AutoIt3 Func parameter list (deduplicated `$ident` names, valid `Const`/`ByRef`
// modifiers, and `= Default` on optional parameters and any following parameters).
func buildStubParamList(params []ParamDoc) string {
	if len(params) == 0 {
		return ""
	}

	type renderedParam struct {
		isConst  bool
		isByRef  bool
		name     string
		optional bool
	}

	used := make(map[string]int, len(params))
	out := make([]renderedParam, 0, len(params))
	seenOptional := false

	for _, p := range params {
		raw := strings.TrimSpace(p.Label)
		if raw == "" {
			continue
		}

		isOpt := seenOptional ||
			strings.Contains(raw, "[") ||
			strings.Contains(strings.ToLower(p.Documentation), "[optional]")

		// Strip surrounding optional brackets.
		clean := strings.TrimSpace(strings.Trim(raw, "[]"))

		// Some native docs combine two parameters like "x, y" into one ParamDoc.
		parts := strings.Split(clean, ",")
		for _, part := range parts {
			seg := strings.TrimSpace(part)
			if seg == "" {
				continue
			}

			var isConst, isByRef bool
			words := strings.Fields(seg)
			idx := 0
			for idx < len(words) {
				lw := strings.ToLower(words[idx])
				if lw == "const" {
					isConst = true
					idx++
					continue
				}
				if lw == "byref" {
					isByRef = true
					idx++
					continue
				}
				break
			}
			rest := strings.Join(words[idx:], "_")
			ident := sanitizeAutoItParamName(rest)
			if ident == "" {
				ident = "vParam"
			}

			lowerIdent := strings.ToLower(ident)
			if cnt, dup := used[lowerIdent]; dup {
				cnt++
				used[lowerIdent] = cnt
				ident = ident + "_" + itoaSimple(cnt)
			} else {
				used[lowerIdent] = 1
			}

			if isOpt {
				seenOptional = true
			}
			out = append(out, renderedParam{
				isConst:  isConst,
				isByRef:  isByRef,
				name:     "$" + ident,
				optional: seenOptional,
			})
		}
	}

	if len(out) == 0 {
		return ""
	}

	rendered := make([]string, 0, len(out))
	for _, rp := range out {
		var b strings.Builder
		if rp.isConst {
			b.WriteString("Const ")
		}
		if rp.isByRef {
			b.WriteString("ByRef ")
		}
		b.WriteString(rp.name)
		if rp.optional {
			b.WriteString(" = Default")
		}
		rendered = append(rendered, b.String())
	}
	return strings.Join(rendered, ", ")
}

func sanitizeAutoItParamName(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimLeft(s, "$")
	var b strings.Builder
	b.Grow(len(s))
	lastUnderscore := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if isAlphaNum {
			b.WriteByte(c)
			lastUnderscore = false
		} else if c == '_' || c == ' ' || c == '-' || c == '/' || c == ':' || c == '.' {
			if b.Len() > 0 && !lastUnderscore {
				b.WriteByte('_')
				lastUnderscore = true
			}
		}
	}
	res := strings.Trim(b.String(), "_")
	if res == "" {
		return ""
	}
	if res[0] >= '0' && res[0] <= '9' {
		res = "p" + res
	}
	return res
}

func itoaSimple(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

func sanitizeSingleLine(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return strings.TrimSpace(s)
}

// extractConstantValueAndDesc extracts a syntactically safe AutoIt3 literal initializer
// (e.g. `-3`, `0x0001`, `"left"`, or `Default`) and clean comment prose from a constant entry.
func extractConstantValueAndDesc(c stubConstEntry) (string, string) {
	val := ""
	// 1. Prefer explicit `Global Const $X = <val>` from Signature when present.
	if eqIdx := strings.IndexByte(c.signature, '='); eqIdx >= 0 {
		cand := strings.TrimSpace(c.signature[eqIdx+1:])
		if isSafeAutoItLiteral(cand) {
			val = cand
		}
	}

	// 2. Strip fenced `#include` blocks from prose and extract leading `` `= <val>` `` if present.
	doc := strings.ReplaceAll(c.doc, "\r\n", "\n")
	if fenceIdx := strings.Index(doc, "```"); fenceIdx >= 0 {
		doc = strings.TrimSpace(doc[:fenceIdx])
	}

	trimmed := strings.TrimSpace(doc)
	if strings.HasPrefix(trimmed, "`=") {
		if endTick := strings.IndexByte(trimmed[1:], '`'); endTick >= 0 {
			inner := strings.TrimSpace(trimmed[2 : 1+endTick])
			if val == "" && isSafeAutoItLiteral(inner) {
				val = inner
			}
			trimmed = strings.TrimSpace(trimmed[2+endTick:])
		}
	}

	if val == "" {
		val = "Default"
	}
	return val, trimmed
}

func isSafeAutoItLiteral(s string) bool {
	if s == "" || len(s) > 80 {
		return false
	}
	if strings.ContainsAny(s, "\r\n;") {
		return false
	}
	// Quoted string literal.
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		q := s[0]
		inner := s[1 : len(s)-1]
		return !strings.ContainsRune(inner, rune(q))
	}
	// Keywords True / False / Null / Default.
	switch strings.ToLower(s) {
	case "true", "false", "null", "default":
		return true
	}
	// Signed integer, float, or hex literal (e.g. -3, 0x0001, 0X400, 1.5).
	t := s
	if t[0] == '-' || t[0] == '+' {
		t = t[1:]
	}
	if t == "" {
		return false
	}
	if len(t) > 2 && t[0] == '0' && (t[1] == 'x' || t[1] == 'X') {
		for i := 2; i < len(t); i++ {
			c := t[i]
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
				return false
			}
		}
		return true
	}
	dots := 0
	for i := 0; i < len(t); i++ {
		c := t[i]
		if c == '.' {
			dots++
			if dots > 1 {
				return false
			}
			continue
		}
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func utf16Len(s string) int {
	n := 0
	for i := 0; i < len(s); {
		if s[i] < utf8.RuneSelf {
			n++
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
		i += size
	}
	return n
}
