//go:build windows

package main

import (
	"os/exec"
	"syscall"
)

const (
	createNewConsole = 0x00000010
	createNoWindow   = 0x08000000
)

// hideWindow keeps a console program from opening a console window: the
// app has none for it to share.
func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow, HideWindow: true}
}

// newConsole gives a console program a window of its own.
func newConsole(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNewConsole}
}

// loadShellEnv does nothing on Windows: apps started from Explorer already
// get the user's environment.
func loadShellEnv() error { return nil }
