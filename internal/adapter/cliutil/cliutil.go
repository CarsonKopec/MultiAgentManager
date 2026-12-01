// Package cliutil runs CLI backends as managed child processes.
package cliutil

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"crew/internal/execm"
)

// Proc describes one backend process invocation.
type Proc struct {
	Name   string
	Args   []string
	Dir    string
	Env    []string
	Stdin  string
	OnPID  func(int)
	OnLine func(line []byte) // called for each stdout line
	// OnStderr is called with stderr output as it arrives, so callers can
	// react to prompts (for example an interactive sign-in) without waiting.
	OnStderr func(chunk []byte)
}

// Run starts the process, streams stdout lines, and kills the whole process
// tree when ctx ends. It returns stderr (bounded) and the exit error.
func Run(ctx context.Context, p Proc) (string, error) {
	cmd := exec.Command(p.Name, p.Args...)
	cmd.Dir = p.Dir
	cmd.Env = p.Env
	execm.Configure(cmd)
	if p.Stdin != "" {
		cmd.Stdin = strings.NewReader(p.Stdin)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	var stderr boundedBuf
	stderr.max = 64 << 10
	stderr.onWrite = p.OnStderr
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return "", err
	}
	if p.OnPID != nil {
		p.OnPID(cmd.Process.Pid)
	}
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			execm.KillTree(cmd.Process.Pid)
		case <-done:
		}
	}()
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		if p.OnLine != nil {
			line := bytes.TrimSpace(sc.Bytes())
			if len(line) > 0 {
				p.OnLine(append([]byte(nil), line...))
			}
		}
	}
	_, _ = io.Copy(io.Discard, stdout)
	err = cmd.Wait()
	close(done)
	if ctx.Err() != nil {
		return stderr.String(), ctx.Err()
	}
	return stderr.String(), err
}

type boundedBuf struct {
	mu      sync.Mutex
	b       bytes.Buffer
	max     int
	onWrite func([]byte)
}

func (w *boundedBuf) Write(p []byte) (int, error) {
	if w.onWrite != nil {
		w.onWrite(append([]byte(nil), p...))
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if room := w.max - w.b.Len(); room > 0 {
		if len(p) > room {
			w.b.Write(p[:room])
		} else {
			w.b.Write(p)
		}
	}
	return len(p), nil
}

func (w *boundedBuf) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

var semver = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)`)

// Version runs `<bin> --version` and returns the first semantic version.
func Version(ctx context.Context, bin string, args ...string) (string, [3]int, error) {
	if len(args) == 0 {
		args = []string{"--version"}
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
	if err != nil {
		return strings.TrimSpace(string(out)), [3]int{}, err
	}
	m := semver.FindStringSubmatch(string(out))
	if m == nil {
		return strings.TrimSpace(string(out)), [3]int{}, fmt.Errorf("cannot parse version from %q", strings.TrimSpace(string(out)))
	}
	var v [3]int
	for i := 0; i < 3; i++ {
		v[i], _ = strconv.Atoi(m[i+1])
	}
	return m[0], v, nil
}

// AtLeast compares semantic versions.
func AtLeast(v, min [3]int) bool {
	for i := 0; i < 3; i++ {
		if v[i] != min[i] {
			return v[i] > min[i]
		}
	}
	return true
}
