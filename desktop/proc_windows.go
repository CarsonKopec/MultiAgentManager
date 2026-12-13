//go:build windows

package main

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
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

// hasBackdrop reports whether Windows draws Mica behind the window: Windows
// 11 22H2 (build 22621) and later. Older versions would get a blur that
// looks out of place, so the window stays opaque there.
func hasBackdrop() bool { return windows.RtlGetVersion().BuildNumber >= 22621 }

// loadShellEnv does nothing on Windows: apps started from Explorer already
// get the user's environment.
func loadShellEnv() error { return nil }
