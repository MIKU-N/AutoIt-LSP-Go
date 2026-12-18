//go:build windows

package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/sys/windows/registry"
)

// AutoItInstall describes a detected local AutoIt3 installation and user library paths.
type AutoItInstall struct {
	InstallDir      string
	AutoItExe       string
	CheckExe        string
	StdIncludeDir   string
	UserIncludeDirs []string
}

var (
	detectInstallOnce sync.Once
	cachedInstall     AutoItInstall
)

// DetectAutoItInstall inspects the Windows registry and standard installation directories
// once and returns the cached AutoIt3 installation metadata.
// It uses the native Win32 registry API via golang.org/x/sys/windows/registry with zero
// external subprocesses and is safe for concurrent calls.
func DetectAutoItInstall() AutoItInstall {
	detectInstallOnce.Do(func() {
		cachedInstall = detectAutoItInstallWindows()
	})

	res := cachedInstall
	if len(cachedInstall.UserIncludeDirs) > 0 {
		res.UserIncludeDirs = make([]string, len(cachedInstall.UserIncludeDirs))
		copy(res.UserIncludeDirs, cachedInstall.UserIncludeDirs)
	}
	return res
}

func detectAutoItInstallWindows() AutoItInstall {
	installDir := detectInstallDirWindows()
	userIncludes := detectUserIncludeDirsWindows()

	var info AutoItInstall
	info.UserIncludeDirs = userIncludes

	if installDir != "" {
		info.InstallDir = installDir
		if exe := filepath.Join(installDir, "AutoIt3.exe"); isExistingFile(exe) {
			info.AutoItExe = exe
		}
		if check := filepath.Join(installDir, "AU3Check.exe"); isExistingFile(check) {
			info.CheckExe = check
		}
		if inc := filepath.Join(installDir, "Include"); isExistingDir(inc) {
			info.StdIncludeDir = inc
		}
	}

	return info
}

func detectInstallDirWindows() string {
	var candidates []string

	// Check 64-bit, default, and WOW6432Node HKLM registry locations.
	type regProbe struct {
		subkey string
		access uint32
	}
	probes := []regProbe{
		{`SOFTWARE\AutoIt v3\AutoIt`, registry.QUERY_VALUE},
		{`SOFTWARE\AutoIt v3\AutoIt`, registry.QUERY_VALUE | registry.WOW64_64KEY},
		{`SOFTWARE\AutoIt v3\AutoIt`, registry.QUERY_VALUE | registry.WOW64_32KEY},
		{`SOFTWARE\WOW6432Node\AutoIt v3\AutoIt`, registry.QUERY_VALUE},
		{`SOFTWARE\WOW6432Node\AutoIt v3\AutoIt`, registry.QUERY_VALUE | registry.WOW64_64KEY},
	}

	for _, probe := range probes {
		if val, ok := readRegistryString(registry.LOCAL_MACHINE, probe.subkey, "InstallDir", probe.access); ok {
			candidates = append(candidates, val)
		}
	}

	// Standard Windows installation directory fallbacks.
	if pf86 := strings.TrimSpace(os.Getenv("ProgramFiles(x86)")); pf86 != "" {
		candidates = append(candidates, filepath.Join(pf86, "AutoIt3"))
	}
	if pf := strings.TrimSpace(os.Getenv("ProgramFiles")); pf != "" {
		candidates = append(candidates, filepath.Join(pf, "AutoIt3"))
	}
	candidates = append(candidates,
		`C:\Program Files (x86)\AutoIt3`,
		`C:\Program Files\AutoIt3`,
		`C:\AutoIt3`,
	)

	seen := make(map[string]struct{}, len(candidates))
	var includeOnlyFallback string

	for _, raw := range candidates {
		dir := cleanWindowsDir(raw)
		if dir == "" {
			continue
		}
		key := strings.ToLower(dir)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}

		if isExistingFile(filepath.Join(dir, "AutoIt3.exe")) {
			return dir
		}
		if includeOnlyFallback == "" && isExistingDir(filepath.Join(dir, "Include")) {
			includeOnlyFallback = dir
		}
	}

	return includeOnlyFallback
}

func detectUserIncludeDirsWindows() []string {
	raw, ok := readRegistryString(registry.CURRENT_USER, `Software\AutoIt v3\AutoIt`, "Include", registry.QUERY_VALUE)
	if !ok {
		raw, ok = readRegistryString(registry.CURRENT_USER, `Software\AutoIt v3\AutoIt`, "Include", registry.QUERY_VALUE|registry.WOW64_32KEY)
		if !ok {
			return nil
		}
	}

	parts := strings.Split(raw, ";")
	dirs := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))

	for _, seg := range parts {
		dir := cleanWindowsDir(seg)
		if dir == "" {
			continue
		}
		key := strings.ToLower(dir)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		if isExistingDir(dir) {
			dirs = append(dirs, dir)
		}
	}

	return dirs
}

func readRegistryString(root registry.Key, subkey, valueName string, access uint32) (string, bool) {
	k, err := registry.OpenKey(root, subkey, access)
	if err != nil {
		return "", false
	}
	defer k.Close()

	val, valType, err := k.GetStringValue(valueName)
	if err != nil {
		return "", false
	}
	if valType == registry.EXPAND_SZ {
		if expanded, expErr := registry.ExpandString(val); expErr == nil {
			val = expanded
		}
	}
	val = strings.TrimSpace(val)
	if val == "" {
		return "", false
	}
	return val, true
}

func cleanWindowsDir(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.Trim(s, `"'`)
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	s = filepath.Clean(s)
	// Strip trailing separator except for drive roots like `C:\`.
	if len(s) > 3 {
		s = strings.TrimRight(s, `\/`)
	}
	return s
}

func isExistingFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func isExistingDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}
