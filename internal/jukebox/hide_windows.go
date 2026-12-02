//go:build windows

package jukebox

import (
	"os/exec"
	"syscall"
)

// hideWindow keeps the console of a program run from the tray app out of sight.
func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
}
