//go:build !windows

package main

import "time"

// The app installs updates itself only on Windows; elsewhere its installer does.

func markInstalled(dir, ver string) {}

func waitForExit(pid string, limit time.Duration) {}
