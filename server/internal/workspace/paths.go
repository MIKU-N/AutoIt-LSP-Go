package workspace

import (
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/parser"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/protocol"
)

// URIToPath converts an LSP file:// DocumentURI into a local filesystem path.
// It handles Windows drive letters (`file:///C:/foo/bar.au3`, `file:///c%3A/foo/bar.au3`),
// UNC paths (`file://server/share/file.au3`), percent-encoding (spaces, UTF-8),
// and POSIX paths (`file:///tmp/file.au3`). Non-file URIs (such as `untitled:...`) return "".
func URIToPath(uri protocol.DocumentURI) string {
	raw := strings.TrimSpace(uri)
	if raw == "" {
		return ""
	}
	if !hasFileScheme(raw) {
		return ""
	}

	u, err := url.Parse(raw)
	if err != nil {
		return fallbackURIToPath(raw)
	}
	if !strings.EqualFold(u.Scheme, "file") {
		return ""
	}

	host := u.Host
	p := u.Path

	// Handle malformed 2-slash Windows drive URI such as `file://C:/foo/bar.au3`.
	if isWindowsDriveHost(host) {
		p = "/" + host + p
		host = ""
	}

	// UNC URI: `file://server/share/dir/file.au3` (ignore `localhost`).
	if host != "" && !strings.EqualFold(host, "localhost") {
		cleanRest := cleanSlashPath(p)
		return `\\` + host + strings.ReplaceAll(cleanRest, "/", `\`)
	}

	// Windows drive path: `/C:/foo/bar.au3` or `/c:/foo/bar.au3`.
	if isLeadingSlashDrive(p) {
		drive := strings.ToUpper(p[1:2]) + ":"
		rest := p[3:]
		if rest == "" {
			rest = "/"
		}
		cleanRest := cleanSlashPath(rest)
		combined := drive + cleanRest
		return filepath.FromSlash(combined)
	}

	if p == "" {
		return ""
	}

	clean := cleanSlashPath(p)
	return filepath.FromSlash(clean)
}

// PathToURI converts a filesystem path into a normalized RFC 8089 `file://` DocumentURI.
// It supports Windows drive paths (`C:\foo\bar.au3`, `c:/foo/bar.au3`), Windows UNC paths
// (`\\server\share\file.au3`), and POSIX paths (`/tmp/file.au3`), properly percent-encoding
// spaces, `#`, `%`, and non-ASCII UTF-8 characters.
func PathToURI(p string) protocol.DocumentURI {
	raw := strings.TrimSpace(p)
	if raw == "" {
		return ""
	}

	// Windows UNC path (`\\server\share\...`, or `//server/share/...` on Windows).
	if isUNCPath(raw) {
		trimmed := strings.ReplaceAll(raw, `\`, "/")
		trimmed = strings.TrimLeft(trimmed, "/")
		if trimmed == "" {
			return ""
		}
		host, rest, hasRest := strings.Cut(trimmed, "/")
		if host == "" {
			return ""
		}
		cleanRest := "/"
		if hasRest {
			cleanRest = cleanSlashPath("/" + rest)
		}
		u := &url.URL{
			Scheme: "file",
			Host:   host,
			Path:   cleanRest,
		}
		return u.String()
	}

	// Windows drive path (`C:\foo\bar.au3` or `c:/foo/bar.au3`).
	if isWindowsDrivePath(raw) {
		slashed := strings.ReplaceAll(raw, `\`, "/")
		drive := strings.ToUpper(slashed[:1]) + ":"
		rest := slashed[2:]
		if rest == "" {
			rest = "/"
		} else if rest[0] != '/' {
			rest = "/" + rest
		}
		cleanRest := cleanSlashPath(rest)
		u := &url.URL{
			Scheme: "file",
			Path:   "/" + drive + cleanRest,
		}
		return u.String()
	}

	// Relative path: resolve to absolute path using OS conventions.
	if !strings.HasPrefix(raw, "/") && !filepath.IsAbs(raw) {
		if abs, err := filepath.Abs(raw); err == nil {
			raw = abs
			// On Windows, filepath.Abs yields a drive or UNC path; re-dispatch cleanly.
			if isUNCPath(raw) || isWindowsDrivePath(raw) {
				return PathToURI(raw)
			}
		}
	}

	slashed := filepath.ToSlash(raw)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	clean := cleanSlashPath(slashed)
	u := &url.URL{
		Scheme: "file",
		Path:   clean,
	}
	return u.String()
}

// CanonicalPath returns a normalized cache key for a filesystem path.
// It unifies path separators to `/`, cleans `.` / `..` segments, and lowercases
// on Windows/macOS or whenever a Windows drive letter or UNC path is detected.
func CanonicalPath(p string) string {
	raw := strings.TrimSpace(p)
	if raw == "" {
		return ""
	}

	if isUNCPath(raw) {
		slashed := strings.ReplaceAll(raw, `\`, "/")
		trimmed := strings.TrimLeft(slashed, "/")
		if trimmed == "" {
			return ""
		}
		host, rest, hasRest := strings.Cut(trimmed, "/")
		if host == "" {
			return ""
		}
		cleanRest := "/"
		if hasRest {
			cleanRest = cleanSlashPath("/" + rest)
		}
		return strings.ToLower("//" + host + cleanRest)
	}

	if isWindowsDrivePath(raw) {
		slashed := strings.ReplaceAll(raw, `\`, "/")
		drive := strings.ToLower(slashed[:2])
		rest := slashed[2:]
		if rest == "" {
			return drive + "/"
		}
		if rest[0] == '/' {
			return drive + strings.ToLower(cleanSlashPath(rest))
		}
		return drive + strings.ToLower(path.Clean(rest))
	}

	if runtime.GOOS == "windows" {
		slashed := strings.ReplaceAll(raw, `\`, "/")
		return strings.ToLower(cleanSlashPath(slashed))
	}

	clean := filepath.ToSlash(filepath.Clean(raw))
	if runtime.GOOS == "darwin" {
		return strings.ToLower(clean)
	}
	return clean
}

// CanonicalURI returns a normalized cache key for a DocumentURI so equivalent URIs
// (such as `file:///C:/Foo/Bar.au3`, `file:///c%3A/foo/bar.au3`, and `file:///C:/Foo/Sub/../Bar.au3`)
// map to the exact same key. For non-file URIs (e.g. `untitled:Untitled-1`), it returns
// the trimmed URI unchanged.
func CanonicalURI(uri protocol.DocumentURI) string {
	raw := strings.TrimSpace(uri)
	if raw == "" {
		return ""
	}
	if !hasFileScheme(raw) {
		return raw
	}

	fsPath := URIToPath(raw)
	if fsPath == "" {
		return strings.ToLower(raw)
	}

	norm := PathToURI(fsPath)
	if isCaseInsensitivePath(fsPath) {
		return strings.ToLower(norm)
	}
	return norm
}

// ResolveInclude resolves an AutoIt3 `#include` directive following AutoIt3's official search rules:
//   - Absolute path: checked directly.
//   - Library include (`#include <...>`): searches `includeDirs` in exact order first
//     (stdlib Include, user HKCU Include, configured `autoit.includePaths`), then falls back
//     to `filepath.Dir(fromFile)`.
//   - Relative include (`#include "..."` or `'...'`): searches `filepath.Dir(fromFile)` FIRST
//     (relative to the including file's own directory), then falls back to `includeDirs`.
//
// If fileExists is nil, it defaults to checking os.Stat for an existing non-directory file.
func ResolveInclude(fromFile string, inc parser.IncludeStmt, includeDirs []string, fileExists func(string) bool) (string, bool) {
	incPath := strings.TrimSpace(inc.Path)
	if incPath == "" {
		return "", false
	}
	if fileExists == nil {
		fileExists = defaultFileExists
	}

	// 1. Absolute include path: check directly without prefixing search dirs.
	if isAbsoluteIncludePath(incPath) {
		candidate := cleanPreservingStyle(incPath)
		if fileExists(candidate) {
			return candidate, true
		}
		return "", false
	}

	fromDir := dirOfPath(fromFile)

	// 2. Build ordered, deduplicated candidate directories.
	dirs := make([]string, 0, len(includeDirs)+1)
	seen := make(map[string]struct{}, len(includeDirs)+1)
	addDir := func(d string) {
		d = strings.TrimSpace(d)
		if d == "" {
			return
		}
		key := CanonicalPath(d)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		dirs = append(dirs, d)
	}

	if inc.IsLibrary {
		// `#include <...>`: standard/user/configured includeDirs first, then including file's dir.
		for _, d := range includeDirs {
			addDir(d)
		}
		addDir(fromDir)
	} else {
		// `#include "..."` / `'...'`: including file's own dir first, then includeDirs fallback.
		addDir(fromDir)
		for _, d := range includeDirs {
			addDir(d)
		}
	}

	for _, dir := range dirs {
		candidate := joinIncludePath(dir, incPath)
		if candidate != "" && fileExists(candidate) {
			return candidate, true
		}
	}

	return "", false
}

func defaultFileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func hasFileScheme(uri string) bool {
	return len(uri) >= 5 && strings.EqualFold(uri[:5], "file:")
}

func fallbackURIToPath(raw string) string {
	rest := raw[5:]
	if strings.HasPrefix(rest, "//") {
		rest = rest[2:]
	}
	if unescaped, err := url.PathUnescape(rest); err == nil {
		rest = unescaped
	}
	if isLeadingSlashDrive(rest) {
		drive := strings.ToUpper(rest[1:2]) + ":"
		tail := rest[3:]
		if tail == "" {
			tail = "/"
		}
		return filepath.FromSlash(drive + cleanSlashPath(tail))
	}
	if rest == "" {
		return ""
	}
	return filepath.FromSlash(cleanSlashPath(rest))
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isWindowsDriveHost(host string) bool {
	return len(host) == 2 && isASCIIAlpha(host[0]) && host[1] == ':'
}

func isLeadingSlashDrive(p string) bool {
	return len(p) >= 3 && p[0] == '/' && isASCIIAlpha(p[1]) && p[2] == ':' &&
		(len(p) == 3 || p[3] == '/' || p[3] == '\\')
}

func isWindowsDrivePath(p string) bool {
	return len(p) >= 2 && isASCIIAlpha(p[0]) && p[1] == ':' &&
		(len(p) == 2 || p[2] == '/' || p[2] == '\\')
}

func isUNCPath(p string) bool {
	if strings.HasPrefix(p, `\\`) {
		return true
	}
	return runtime.GOOS == "windows" && strings.HasPrefix(p, "//")
}

func isCaseInsensitivePath(p string) bool {
	return runtime.GOOS == "windows" || runtime.GOOS == "darwin" || isWindowsDrivePath(p) || isUNCPath(p)
}

func isAbsoluteIncludePath(p string) bool {
	if isWindowsDrivePath(p) && len(p) >= 3 && (p[2] == '/' || p[2] == '\\') {
		return true
	}
	if strings.HasPrefix(p, `\\`) {
		return true
	}
	if strings.HasPrefix(p, "/") {
		return true
	}
	return filepath.IsAbs(p)
}

func cleanSlashPath(p string) string {
	slashed := strings.ReplaceAll(p, `\`, "/")
	if slashed == "" {
		return ""
	}
	return path.Clean(slashed)
}

func cleanPreservingStyle(p string) string {
	if isUNCPath(p) {
		slashed := strings.ReplaceAll(p, `\`, "/")
		trimmed := strings.TrimLeft(slashed, "/")
		host, rest, hasRest := strings.Cut(trimmed, "/")
		cleanRest := "/"
		if hasRest {
			cleanRest = cleanSlashPath("/" + rest)
		}
		return `\\` + host + strings.ReplaceAll(cleanRest, "/", `\`)
	}
	if isWindowsDrivePath(p) {
		useBackslash := runtime.GOOS == "windows" || strings.Contains(p, `\`)
		slashed := strings.ReplaceAll(p, `\`, "/")
		drive := strings.ToUpper(slashed[:1]) + ":"
		rest := slashed[2:]
		if rest == "" {
			rest = "/"
		}
		combined := drive + cleanSlashPath(rest)
		if useBackslash {
			return strings.ReplaceAll(combined, "/", `\`)
		}
		return combined
	}
	return filepath.Clean(filepath.FromSlash(strings.ReplaceAll(p, `\`, "/")))
}

// dirOfPath returns the parent directory of p, handling Windows drive/UNC paths
// accurately even when executing on Linux or macOS.
func dirOfPath(p string) string {
	raw := strings.TrimSpace(p)
	if raw == "" {
		return ""
	}

	if isUNCPath(raw) {
		slashed := strings.ReplaceAll(raw, `\`, "/")
		trimmed := strings.TrimLeft(slashed, "/")
		host, rest, hasRest := strings.Cut(trimmed, "/")
		if !hasRest {
			return `\\` + host
		}
		parent := path.Dir("/" + rest)
		return `\\` + host + strings.ReplaceAll(parent, "/", `\`)
	}

	if isWindowsDrivePath(raw) {
		useBackslash := runtime.GOOS == "windows" || strings.Contains(raw, `\`)
		slashed := strings.ReplaceAll(raw, `\`, "/")
		drive := slashed[:2]
		rest := slashed[2:]
		if rest == "" || rest == "/" {
			if useBackslash {
				return drive + `\`
			}
			return drive + "/"
		}
		parent := path.Dir(cleanSlashPath(rest))
		combined := drive + parent
		if useBackslash {
			return strings.ReplaceAll(combined, "/", `\`)
		}
		return combined
	}

	dir := filepath.Dir(raw)
	if dir == "." && !strings.ContainsAny(raw, `/\`) {
		return ""
	}
	return dir
}

// joinIncludePath joins baseDir and relInc, preserving Windows path conventions
// even when executing unit tests on Linux or macOS.
func joinIncludePath(baseDir, relInc string) string {
	relSlashed := strings.ReplaceAll(strings.TrimSpace(relInc), `\`, "/")
	if relSlashed == "" {
		return ""
	}

	if isUNCPath(baseDir) {
		slashed := strings.ReplaceAll(baseDir, `\`, "/")
		trimmed := strings.TrimLeft(slashed, "/")
		host, rest, hasRest := strings.Cut(trimmed, "/")
		baseRest := "/"
		if hasRest {
			baseRest = "/" + rest
		}
		joined := cleanSlashPath(baseRest + "/" + relSlashed)
		return `\\` + host + strings.ReplaceAll(joined, "/", `\`)
	}

	if isWindowsDrivePath(baseDir) {
		useBackslash := runtime.GOOS == "windows" || strings.Contains(baseDir, `\`)
		slashed := strings.ReplaceAll(baseDir, `\`, "/")
		drive := slashed[:2]
		rest := slashed[2:]
		if rest == "" {
			rest = "/"
		}
		joined := cleanSlashPath(rest + "/" + relSlashed)
		combined := drive + joined
		if useBackslash {
			return strings.ReplaceAll(combined, "/", `\`)
		}
		return combined
	}

	return filepath.Join(baseDir, filepath.FromSlash(relSlashed))
}
