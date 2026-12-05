package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// crewName is the crew command-line program's file name on this system.
func crewName() string {
	if runtime.GOOS == "windows" {
		return "crew.exe"
	}
	return "crew"
}

// findCrew locates the crew program the app drives: CREW_BIN, then a copy
// shipped next to the app, then PATH, then the usual install folders.
func findCrew() (string, error) {
	if p := os.Getenv("CREW_BIN"); p != "" {
		if isFile(p) {
			return filepath.Abs(p)
		}
		return "", fmt.Errorf("CREW_BIN is set to %s, which is not a file", p)
	}
	self := selfPath()
	var cands []string
	if self != "" {
		dir := filepath.Dir(self)
		cands = append(cands, filepath.Join(dir, crewName()))
		if runtime.GOOS == "darwin" {
			// Inside crew.app: Contents/MacOS next to the app, or Contents/Resources.
			cands = append(cands, filepath.Join(dir, "..", "Resources", crewName()))
		}
	}
	if p, err := exec.LookPath("crew"); err == nil {
		cands = append(cands, p)
	}
	cands = append(cands, installDirs()...)
	for _, c := range cands {
		abs, err := filepath.Abs(c)
		if err != nil || !isFile(abs) || samePath(abs, self) {
			continue
		}
		return abs, nil
	}
	return "", errors.New("the crew program was not found. Install it (go install ./cmd/crew from the crew repository puts it in your Go bin folder), put it on PATH or next to this app, or set CREW_BIN to its path")
}

// installDirs are where crew usually ends up when PATH does not say.
func installDirs() []string {
	var out []string
	if d := os.Getenv("GOBIN"); d != "" {
		out = append(out, filepath.Join(d, crewName()))
	}
	for _, gp := range filepath.SplitList(os.Getenv("GOPATH")) {
		if gp != "" {
			out = append(out, filepath.Join(gp, "bin", crewName()))
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		out = append(out, filepath.Join(home, "go", "bin", crewName()), filepath.Join(home, ".local", "bin", crewName()))
	}
	if runtime.GOOS != "windows" {
		out = append(out, "/usr/local/bin/crew", "/opt/homebrew/bin/crew", "/usr/bin/crew")
	}
	return out
}

// selfPath is this program's resolved path, or empty.
func selfPath() string {
	p, err := os.Executable()
	if err != nil {
		return ""
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return p
}

func isFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// samePath compares two paths, ignoring case on Windows and macOS, whose
// file systems usually do.
func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if r, err := filepath.EvalSymlinks(a); err == nil {
		a = r
	}
	if r, err := filepath.EvalSymlinks(b); err == nil {
		b = r
	}
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.EqualFold(a, b)
	}
	return a == b
}
