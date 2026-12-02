//go:build !windows

package jukebox

import "os/exec"

func hideWindow(cmd *exec.Cmd) {}
