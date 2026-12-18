//go:build !windows

package workspace

import "sync"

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

// DetectAutoItInstall returns an empty AutoItInstall on non-Windows platforms.
// It is cached via sync.Once and safe to call repeatedly from any goroutine.
func DetectAutoItInstall() AutoItInstall {
	detectInstallOnce.Do(func() {
		cachedInstall = AutoItInstall{}
	})
	return cachedInstall
}
