//go:build windows

package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/windows/registry"
)

// uninstallKey is where the installer lists crew in Installed apps.
const uninstallKey = `Software\Microsoft\Windows\CurrentVersion\Uninstall\crew`

// markInstalled updates the version Installed apps shows, when the installer
// put the app in dir.
func markInstalled(dir, ver string) {
	k, err := registry.OpenKey(registry.CURRENT_USER, uninstallKey, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return
	}
	defer k.Close()
	if loc, _, err := k.GetStringValue("InstallLocation"); err != nil || !strings.EqualFold(filepath.Clean(loc), filepath.Clean(dir)) {
		return
	}
	_ = k.SetStringValue("DisplayVersion", ver)
}

// waitForExit waits, for a while, for the process with the given ID to end.
func waitForExit(pid string, limit time.Duration) {
	n, err := strconv.Atoi(pid)
	if err != nil {
		return
	}
	p, err := os.FindProcess(n)
	if err != nil {
		return
	}
	done := make(chan struct{})
	go func() {
		_, _ = p.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(limit):
	}
}
