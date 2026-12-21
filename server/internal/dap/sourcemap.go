package dap

import (
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/workspace"
)

// SourceMap translates line numbers between instrumented shadow files and original user source files,
// snaps requested breakpoint lines to valid executable lines, and remaps AutoIt3 /ErrorStdOut lines.
type SourceMap struct {
	byShadowCanon map[string]*shadowFileMap
	byShadowBase  map[string]*shadowFileMap
	ambigBase     map[string]bool
	execLines     map[int][]int // fileID -> sorted 1-based original executable line numbers
}

type shadowFileMap struct {
	fileID       int
	originalPath string
	shadowPath   string
	shadowToOrig []int // 0-indexed: shadowToOrig[shadowLine-1] = 1-based original line (0 if unmapped)
}

var (
	// Matches AutoIt3 /ErrorStdOut and Au3Check quoted paths:
	//   "C:\...\f1_main.au3" (42) : ==> ...
	//   "C:\...\f1_main.au3"(42,10) : error: ...
	reQuotedErrorLine = regexp.MustCompile(`"([^"\r\n]+)"(\s*)\((\d+)(,\s*\d+)?\)`)

	// Matches AutoIt3 banner format:
	//   Line 42  (File "C:\...\f1_main.au3"):
	reFileBannerErrorLine = regexp.MustCompile(`(?i)\bLine(\s+)(\d+)(\s+)\(File\s+"([^"\r\n]+)"\)`)

	// Matches unquoted line-start .au3 error lines:
	//   C:\...\f1_main.au3 (42) : ==> ...
	reUnquotedErrorLine = regexp.MustCompile(`(?m)^([^\s"()\r\n][^()\r\n]*?\.[Aa][Uu]3)(\s*)\((\d+)(,\s*\d+)?\)`)
)

// newSourceMap initializes an empty SourceMap.
func newSourceMap() *SourceMap {
	return &SourceMap{
		byShadowCanon: make(map[string]*shadowFileMap),
		byShadowBase:  make(map[string]*shadowFileMap),
		ambigBase:     make(map[string]bool),
		execLines:     make(map[int][]int),
	}
}

// addFile registers a shadow file's line mapping and executable original lines in the SourceMap.
func (m *SourceMap) addFile(fileID int, origPath, shadowPath string, shadowToOrig []int, execSet map[int]bool) {
	if m == nil {
		return
	}
	copied := make([]int, len(shadowToOrig))
	copy(copied, shadowToOrig)

	entry := &shadowFileMap{
		fileID:       fileID,
		originalPath: origPath,
		shadowPath:   shadowPath,
		shadowToOrig: copied,
	}

	canon := workspace.CanonicalPath(shadowPath)
	if canon != "" {
		m.byShadowCanon[canon] = entry
	}

	base := strings.ToLower(pathBase(shadowPath))
	if base != "" && !m.ambigBase[base] {
		if existing, exists := m.byShadowBase[base]; exists && existing != entry {
			delete(m.byShadowBase, base)
			m.ambigBase[base] = true
		} else {
			m.byShadowBase[base] = entry
		}
	}

	if len(execSet) > 0 {
		lines := make([]int, 0, len(execSet))
		for ln := range execSet {
			if ln > 0 {
				lines = append(lines, ln)
			}
		}
		sort.Ints(lines)
		m.execLines[fileID] = lines
	}
}

// LookupOriginal maps a 1-based line in a shadow file back to the original source file path and 1-based line.
func (m *SourceMap) LookupOriginal(shadowPath string, shadowLine int) (origPath string, origLine int, ok bool) {
	if m == nil || shadowPath == "" || shadowLine < 1 {
		return "", 0, false
	}

	entry := m.byShadowCanon[workspace.CanonicalPath(shadowPath)]
	if entry == nil {
		base := strings.ToLower(pathBase(shadowPath))
		if base != "" && !m.ambigBase[base] {
			entry = m.byShadowBase[base]
		}
	}
	if entry == nil || shadowLine > len(entry.shadowToOrig) {
		return "", 0, false
	}

	orig := entry.shadowToOrig[shadowLine-1]
	if orig < 1 {
		return "", 0, false
	}
	return entry.originalPath, orig, true
}

// NearestExecutableLine returns the nearest valid 1-based executable line for fileID.
// If requestedLine is executable, it returns requestedLine; otherwise it snaps forward to the
// next executable line, or falls back to the last executable line if requestedLine is past the end.
func (m *SourceMap) NearestExecutableLine(fileID int, requestedLine int) (int, bool) {
	if m == nil {
		return 0, false
	}
	lines := m.execLines[fileID]
	if len(lines) == 0 {
		return 0, false
	}
	idx := sort.SearchInts(lines, requestedLine)
	if idx < len(lines) {
		return lines[idx], true
	}
	return lines[len(lines)-1], true
}

// RemapErrorLine rewrites AutoIt3 /ErrorStdOut shadow file paths and 1-based line numbers
// back to their corresponding original source file paths and 1-based line numbers.
func (m *SourceMap) RemapErrorLine(text string) string {
	if m == nil || text == "" {
		return text
	}

	out := reQuotedErrorLine.ReplaceAllStringFunc(text, func(match string) string {
		sub := reQuotedErrorLine.FindStringSubmatch(match)
		if len(sub) < 5 {
			return match
		}
		lineNum, err := strconv.Atoi(sub[3])
		if err != nil {
			return match
		}
		origPath, origLine, ok := m.LookupOriginal(sub[1], lineNum)
		if !ok {
			return match
		}
		return `"` + origPath + `"` + sub[2] + "(" + strconv.Itoa(origLine) + sub[4] + ")"
	})

	out = reFileBannerErrorLine.ReplaceAllStringFunc(out, func(match string) string {
		sub := reFileBannerErrorLine.FindStringSubmatch(match)
		if len(sub) < 5 {
			return match
		}
		lineNum, err := strconv.Atoi(sub[2])
		if err != nil {
			return match
		}
		origPath, origLine, ok := m.LookupOriginal(sub[4], lineNum)
		if !ok {
			return match
		}
		return "Line" + sub[1] + strconv.Itoa(origLine) + sub[3] + `(File "` + origPath + `")`
	})

	out = reUnquotedErrorLine.ReplaceAllStringFunc(out, func(match string) string {
		sub := reUnquotedErrorLine.FindStringSubmatch(match)
		if len(sub) < 5 {
			return match
		}
		lineNum, err := strconv.Atoi(sub[3])
		if err != nil {
			return match
		}
		origPath, origLine, ok := m.LookupOriginal(sub[1], lineNum)
		if !ok {
			return match
		}
		return origPath + sub[2] + "(" + strconv.Itoa(origLine) + sub[4] + ")"
	})

	return out
}

// pathBase returns the final path segment, splitting on both '/' and '\' so Windows
// paths behave identically when running tests on POSIX hosts.
func pathBase(p string) string {
	p = strings.TrimRight(p, `/\`)
	if p == "" {
		return ""
	}
	idx := strings.LastIndexAny(p, `/\`)
	if idx < 0 {
		return p
	}
	return p[idx+1:]
}

// pathDir returns the directory portion of p without a trailing slash/backslash
// (matching AutoIt3's @ScriptDir semantics) across both Windows and POSIX paths.
func pathDir(p string) string {
	p = strings.TrimRight(p, `/\`)
	if p == "" {
		return ""
	}
	idx := strings.LastIndexAny(p, `/\`)
	if idx < 0 {
		return ""
	}
	if idx == 0 {
		return p[:1]
	}
	return p[:idx]
}
