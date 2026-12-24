package packaged

import (
	"path/filepath"
	"testing"
)

func TestBy(t *testing.T) {
	for program, want := range map[string]string{
		"/opt/homebrew/Cellar/switch-library-manager-web/2.0.59/libexec/switch-library-manager-web":                                     "Homebrew",
		"/home/linuxbrew/.linuxbrew/Cellar/switch-library-manager-web/2.0.59/libexec/switch-library-manager-web":                        "Homebrew",
		`C:\Users\me\AppData\Local\Microsoft\WinGet\Packages\DeLFuS77.SwitchLibraryManagerWeb_x\switch-library-manager-web\program.exe`: "winget",
		`C:\Games\switch-library-manager-web\switch-library-manager-web.exe`:                                                            "",
		"/opt/switch-library-manager-web/switch-library-manager-web":                                                                    "",
	} {
		if manager, ok := By(program); manager.Name != want || ok != (want != "") {
			t.Errorf("%s: %q", program, manager.Name)
		}
	}
}

// The data stays next to the program, but not in a folder a package manager replaces.
func TestDataFolder(t *testing.T) {
	home := t.TempDir()
	for _, name := range []string{"HOME", "XDG_CONFIG_HOME", "AppData"} {
		t.Setenv(name, home)
	}
	program := filepath.Join(home, "slmw", "switch-library-manager-web")
	if got := DataFolder(program); got != filepath.Dir(program) {
		t.Errorf("next to the program: %s", got)
	}
	brewed := filepath.Join(home, "Cellar", "switch-library-manager-web", "2.0.59", "libexec", "switch-library-manager-web")
	if got := DataFolder(brewed); got == filepath.Dir(brewed) || filepath.Base(got) != "switch-library-manager-web" {
		t.Errorf("in the folder Homebrew replaces: %s", got)
	}
}
