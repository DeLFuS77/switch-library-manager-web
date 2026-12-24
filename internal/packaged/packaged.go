// Package packaged tells whether the program was installed by a package manager, Homebrew or
// winget: that one updates it, and replaces its folder when it does.
package packaged

import (
	"os"
	"path/filepath"
	"strings"
)

// Manager is a package manager, and the command that updates the program with it.
type Manager struct {
	Name    string
	Command string
}

var (
	homebrew = Manager{Name: "Homebrew", Command: "brew upgrade switch-library-manager-web"}
	winget   = Manager{Name: "winget", Command: "winget upgrade DeLFuS77.SwitchLibraryManagerWeb"}
)

// By is the package manager that installed a program, by the folder it is in; false without one.
func By(program string) (Manager, bool) {
	if resolved, err := filepath.EvalSymlinks(program); err == nil {
		program = resolved
	}
	path := strings.ToLower(strings.ReplaceAll(program, `\`, "/"))
	switch {
	case strings.Contains(path, "/cellar/switch-library-manager-web/"):
		return homebrew, true
	case strings.Contains(path, "/winget/packages/delfus77.switchlibrarymanagerweb"):
		return winget, true
	}
	return Manager{}, false
}

// DataFolder is where the settings and the library are kept without SLM_DATA_DIR: next to the
// program, or in the folder of the settings of the user when a package manager installed it, as
// the folder of the program goes when it is updated.
func DataFolder(program string) string {
	if _, ok := By(program); ok {
		if folder, err := os.UserConfigDir(); err == nil {
			folder = filepath.Join(folder, "switch-library-manager-web")
			if err := os.MkdirAll(folder, 0o755); err == nil {
				return folder
			}
		}
	}
	return filepath.Dir(program)
}
