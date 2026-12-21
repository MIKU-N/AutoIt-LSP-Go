// Package builtins embeds and indexes static AutoIt3 built-in documentation,
// function signatures, UDF/WinAPIEx metadata, macros, keywords, constants,
// and directives for Hover, SignatureHelp, and Completion.
package builtins

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
)

//go:embed data/builtins.json.gz
var embeddedData []byte

// ParamDoc describes a single parameter in a built-in or UDF function signature.
type ParamDoc struct {
	Label         string `json:"label"`
	Documentation string `json:"documentation,omitempty"`
}

// SignatureEntry holds signature help and hover data for a built-in or UDF function.
type SignatureEntry struct {
	Name            string     `json:"name"`
	Label           string     `json:"label"`
	Documentation   string     `json:"documentation,omitempty"`
	Params          []ParamDoc `json:"params,omitempty"`
	Detail          string     `json:"detail,omitempty"`
	RequiredInclude string     `json:"requiredInclude,omitempty"`
}

// HoverEntry holds static hover documentation for any AutoIt3 built-in symbol
// (functions, UDFs, WinAPIEx functions, macros, keywords, constants, directives).
type HoverEntry struct {
	Name            string `json:"name"`
	Kind            int    `json:"kind"`
	Signature       string `json:"signature,omitempty"`
	Documentation   string `json:"documentation,omitempty"`
	Detail          string `json:"detail,omitempty"`
	RequiredInclude string `json:"requiredInclude,omitempty"`
}

// Markdown renders a clean Markdown hover body for this entry.
func (h *HoverEntry) Markdown() string {
	if h == nil {
		return ""
	}
	var b strings.Builder
	if h.Signature != "" {
		b.WriteString("```autoit\n")
		b.WriteString(h.Signature)
		b.WriteString("\n```")
	}
	if h.Documentation != "" {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(h.Documentation)
	}
	if h.RequiredInclude != "" && !strings.Contains(strings.ToLower(h.Documentation), strings.ToLower(h.RequiredInclude)) {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString("```autoit\n#include <")
		b.WriteString(h.RequiredInclude)
		b.WriteString(">\n```")
	}
	return b.String()
}

// CompletionEntry represents a static AutoIt3 completion item using standard
// LSP 3.17 CompletionItemKind values (1..25).
type CompletionEntry struct {
	Label           string `json:"label"`
	Kind            int    `json:"kind"`
	Detail          string `json:"detail,omitempty"`
	Documentation   string `json:"documentation,omitempty"`
	InsertText      string `json:"insertText,omitempty"`
	IsSnippet       bool   `json:"isSnippet,omitempty"`
	RequiredInclude string `json:"requiredInclude,omitempty"`
}

type dataset struct {
	Version     int               `json:"version"`
	Signatures  []SignatureEntry  `json:"signatures"`
	Hovers      []HoverEntry      `json:"hovers"`
	Completions []CompletionEntry `json:"completions"`
}

// Registry is an immutable, goroutine-safe lookup index over all embedded
// AutoIt3 built-in functions, UDFs, macros, keywords, constants, and directives.
type Registry struct {
	signatures  []SignatureEntry
	hovers      []HoverEntry
	completions []CompletionEntry

	funcByLower map[string]*SignatureEntry
	hovByLower  map[string]*HoverEntry
	compByLower map[string]*CompletionEntry

	stubOnce sync.Once
	stub     *VirtualStub
}

var (
	defaultOnce sync.Once
	defaultReg  *Registry
	defaultErr  error
)

// Load decodes the embedded gzipped JSON dataset into a new Registry.
func Load() (*Registry, error) {
	return loadFromGzip(embeddedData)
}

func loadFromGzip(gz []byte) (*Registry, error) {
	gr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, fmt.Errorf("builtins: open gzip reader: %w", err)
	}
	defer gr.Close()

	var ds dataset
	if err := json.NewDecoder(gr).Decode(&ds); err != nil {
		return nil, fmt.Errorf("builtins: decode dataset: %w", err)
	}

	mergeExtraConstants(&ds)

	reg := &Registry{
		signatures:  ds.Signatures,
		hovers:      ds.Hovers,
		completions: ds.Completions,
		funcByLower: make(map[string]*SignatureEntry, len(ds.Signatures)),
		hovByLower:  make(map[string]*HoverEntry, len(ds.Hovers)),
		compByLower: make(map[string]*CompletionEntry, len(ds.Completions)),
	}

	for i := range reg.signatures {
		entry := &reg.signatures[i]
		key := strings.ToLower(entry.Name)
		if key != "" {
			reg.funcByLower[key] = entry
		}
	}
	for i := range reg.hovers {
		entry := &reg.hovers[i]
		key := strings.ToLower(entry.Name)
		if key != "" {
			reg.hovByLower[key] = entry
		}
	}
	for i := range reg.completions {
		entry := &reg.completions[i]
		key := strings.ToLower(entry.Label)
		if key != "" {
			reg.compByLower[key] = entry
		}
	}

	return reg, nil
}

// Default returns the process-wide cached Registry singleton.
// It panics only if the compile-time embedded dataset cannot be decoded.
func Default() *Registry {
	defaultOnce.Do(func() {
		defaultReg, defaultErr = Load()
	})
	if defaultErr != nil {
		panic(defaultErr)
	}
	return defaultReg
}

// LookupFunction looks up a built-in or UDF function signature case-insensitively.
func (r *Registry) LookupFunction(name string) (*SignatureEntry, bool) {
	if r == nil || name == "" {
		return nil, false
	}
	entry, ok := r.funcByLower[strings.ToLower(name)]
	return entry, ok
}

// LookupHover looks up hover documentation for any built-in symbol
// (functions, UDFs, macros, keywords, constants, directives) case-insensitively.
func (r *Registry) LookupHover(name string) (*HoverEntry, bool) {
	if r == nil || name == "" {
		return nil, false
	}
	entry, ok := r.hovByLower[strings.ToLower(name)]
	return entry, ok
}

// LookupCompletion looks up a static completion entry case-insensitively.
func (r *Registry) LookupCompletion(name string) (*CompletionEntry, bool) {
	if r == nil || name == "" {
		return nil, false
	}
	entry, ok := r.compByLower[strings.ToLower(name)]
	return entry, ok
}

// Completions returns the read-only slice of all static AutoIt3 completion items.
// Callers must not mutate the returned slice.
func (r *Registry) Completions() []CompletionEntry {
	if r == nil {
		return nil
	}
	return r.completions
}

// IsBuiltin reports whether name matches any embedded AutoIt3 function, UDF,
// macro, keyword, constant, directive, or static completion item (case-insensitively).
func (r *Registry) IsBuiltin(name string) bool {
	if r == nil || name == "" {
		return false
	}
	key := strings.ToLower(name)
	if _, ok := r.funcByLower[key]; ok {
		return true
	}
	if _, ok := r.hovByLower[key]; ok {
		return true
	}
	_, ok := r.compByLower[key]
	return ok
}

// SignatureCount returns the number of callable built-in and UDF function signatures.
func (r *Registry) SignatureCount() int {
	if r == nil {
		return 0
	}
	return len(r.signatures)
}

// HoverCount returns the number of indexed hover documentation entries.
func (r *Registry) HoverCount() int {
	if r == nil {
		return 0
	}
	return len(r.hovers)
}

// CompletionCount returns the number of static completion items.
func (r *Registry) CompletionCount() int {
	if r == nil {
		return 0
	}
	return len(r.completions)
}

// VirtualStub returns the lazily generated, immutable read-only AutoIt3 declaration
// stub (`autoit-builtin:///builtins.au3`) with exact UTF-16 selection ranges for
// native functions, macros, constants, and offline UDF fallbacks.
func (r *Registry) VirtualStub() *VirtualStub {
	if r == nil {
		return nil
	}
	r.stubOnce.Do(func() {
		r.stub = buildVirtualStub(r)
	})
	return r.stub
}
