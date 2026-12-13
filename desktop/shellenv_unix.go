//go:build !windows

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"os"
	"os/exec"
	"runtime"
	"time"
)

// loadShellEnv copies the login shell's environment into this process, so
// crew, its runners and the agent CLIs they start see the PATH and variables
// a terminal would. An app started from the Dock, Finder or a desktop
// launcher otherwise gets a minimal environment without them.
func loadShellEnv() error {
	if os.Getenv("CREW_DESKTOP_SKIP_SHELL_ENV") != "" || os.Getenv("CREW_DESKTOP_PROBE") != "" {
		return nil
	}
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/bash"
		if runtime.GOOS == "darwin" {
			shell = "/bin/zsh"
		}
	}
	self := selfPath()
	if self == "" {
		return nil
	}
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	marker := "__CREW_ENV_" + hex.EncodeToString(b) + "__"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// An interactive login shell reads the same startup files a terminal does.
	cmd := exec.CommandContext(ctx, shell, "-i", "-l", "-c", shellQuote(self)+" "+printEnvFlag+" "+marker)
	cmd.Stdin = nil
	cmd.Stderr = io.Discard
	cmd.Env = append(os.Environ(), "CREW_DESKTOP_PROBE=1", "DISABLE_AUTO_UPDATE=true", "ZSH_TMUX_AUTOSTART=false", "ZSH_TMUX_AUTOSTARTED=true")
	out, err := cmd.Output()
	if len(out) == 0 && err != nil {
		return err
	}
	env, err := parseEnvOutput(out, marker)
	if err != nil {
		return err
	}
	for k, v := range env {
		if !shellOnly[k] {
			_ = os.Setenv(k, v)
		}
	}
	return nil
}
