//go:build !windows

package main

import (
	"os/exec"
	"runtime"
)

// hideWindow is only needed on Windows.
func hideWindow(cmd *exec.Cmd) {}

// newConsole is only needed on Windows.
func newConsole(cmd *exec.Cmd) {}

// hasBackdrop reports whether the window shows the system backdrop: macOS
// vibrancy behind the sidebar. Linux windows stay opaque.
func hasBackdrop() bool { return runtime.GOOS == "darwin" }
