//go:build !windows

package main

import "os/exec"

// hideWindow is only needed on Windows.
func hideWindow(cmd *exec.Cmd) {}

// newConsole is only needed on Windows.
func newConsole(cmd *exec.Cmd) {}
