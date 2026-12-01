// Package execm runs bounded commands locally or in disposable containers
// and guarantees the whole process tree stops on cancellation.
package execm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Spec describes one command execution.
type Spec struct {
	Dir        string // host directory; mounted at /workspace in a container
	Command    string
	Timeout    time.Duration
	MaxOutput  int    // bytes returned to the caller (head and tail kept)
	OutputFile string // when set, the full output (capped) is written here
	Mode       string // local | container
	Image      string
	Network    string // none | bridge
	CPUs       string
	Memory     string
	ReadOnly   bool
	Env        []string
	Name       string // operation id used for container naming
	OnStart    func(pid int)
}

// Result of an execution.
type Result struct {
	ExitCode    int
	Output      string
	Truncated   bool
	TotalBytes  int64
	Duration    time.Duration
	TimedOut    bool
	Cancelled   bool
	Environment string
	StartErr    error
}

// Passed reports a zero exit without timeout or cancellation.
func (r Result) Passed() bool {
	return r.StartErr == nil && r.ExitCode == 0 && !r.TimedOut && !r.Cancelled
}

const maxFileOutput = 50 << 20

// Run executes the spec. It never panics and always returns a Result.
func Run(ctx context.Context, spec Spec) Result {
	if spec.MaxOutput <= 0 {
		spec.MaxOutput = 64 << 10
	}
	if spec.Timeout <= 0 {
		spec.Timeout = 10 * time.Minute
	}
	var (
		name string
		args []string
		env  string
	)
	containerName := ""
	switch spec.Mode {
	case "container":
		containerName = "crew-" + sanitizeName(spec.Name)
		mount := spec.Dir + ":/workspace"
		if spec.ReadOnly {
			mount += ":ro"
		}
		net := spec.Network
		if net == "" {
			net = "none"
		}
		args = []string{"run", "--rm", "--name", containerName, "--network", net,
			"--pids-limit", "512", "--security-opt", "no-new-privileges", "--cap-drop", "ALL",
			"-v", mount, "-w", "/workspace"}
		if spec.CPUs != "" {
			args = append(args, "--cpus", spec.CPUs)
		}
		if spec.Memory != "" {
			args = append(args, "--memory", spec.Memory)
		}
		if runtime.GOOS != "windows" {
			args = append(args, "--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()))
		}
		for _, e := range spec.Env {
			args = append(args, "-e", e)
		}
		args = append(args, spec.Image, "sh", "-c", spec.Command)
		name = "docker"
		env = fmt.Sprintf("container:%s network=%s", spec.Image, net)
	default:
		sh, shArgs := Shell()
		name = sh
		args = append(shArgs, spec.Command)
		env = "local:" + filepath.Base(sh)
	}

	ctx, cancel := context.WithTimeout(ctx, spec.Timeout)
	defer cancel()

	cmd := exec.Command(name, args...)
	if spec.Mode != "container" {
		cmd.Dir = spec.Dir
	}
	cmd.Env = append(os.Environ(), spec.Env...)
	setProcessGroup(cmd)

	out := newCapture(spec.MaxOutput, spec.OutputFile)
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.Stdin = nil

	start := time.Now()
	res := Result{Environment: env}
	if err := cmd.Start(); err != nil {
		res.StartErr = err
		res.ExitCode = -1
		res.Output = err.Error()
		return res
	}
	if spec.OnStart != nil {
		spec.OnStart(cmd.Process.Pid)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	var waitErr error
	select {
	case waitErr = <-done:
	case <-ctx.Done():
		if containerName != "" {
			kctx, kc := context.WithTimeout(context.Background(), 15*time.Second)
			_ = exec.CommandContext(kctx, "docker", "kill", containerName).Run()
			kc()
		}
		KillTree(cmd.Process.Pid)
		select {
		case waitErr = <-done:
		case <-time.After(10 * time.Second):
			waitErr = errors.New("process did not exit after termination")
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			res.TimedOut = true
		} else {
			res.Cancelled = true
		}
	}
	res.Duration = time.Since(start)
	out.Close()
	res.Output, res.Truncated, res.TotalBytes = out.Result()
	res.ExitCode = exitCode(waitErr)
	if res.TimedOut {
		res.Output += fmt.Sprintf("\n[crew] command timed out after %s; process tree terminated", spec.Timeout)
	}
	if res.Cancelled {
		res.Output += "\n[crew] command cancelled; process tree terminated"
	}
	return res
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if c := ee.ExitCode(); c >= 0 {
			return c
		}
	}
	return -1
}

func sanitizeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return fmt.Sprint(time.Now().UnixNano())
	}
	return b.String()
}

var (
	shellOnce sync.Once
	shellPath string
	shellArgs []string
)

// Shell returns the shell used for local execution: $CREW_SHELL, Git Bash on
// Windows, else sh; cmd.exe as a last resort on Windows.
func Shell() (string, []string) {
	shellOnce.Do(func() {
		if s := os.Getenv("CREW_SHELL"); s != "" {
			shellPath, shellArgs = s, []string{"-c"}
			return
		}
		if runtime.GOOS == "windows" {
			for _, c := range gitBashCandidates() {
				if st, err := os.Stat(c); err == nil && !st.IsDir() {
					shellPath, shellArgs = c, []string{"-c"}
					return
				}
			}
			shellPath, shellArgs = "cmd.exe", []string{"/C"}
			return
		}
		shellPath, shellArgs = "/bin/sh", []string{"-c"}
	})
	return shellPath, append([]string(nil), shellArgs...)
}

func gitBashCandidates() []string {
	var c []string
	if g, err := exec.LookPath("git"); err == nil {
		// <Git>\cmd\git.exe or <Git>\bin\git.exe -> <Git>\bin\bash.exe
		root := filepath.Dir(filepath.Dir(g))
		c = append(c, filepath.Join(root, "bin", "bash.exe"), filepath.Join(root, "usr", "bin", "bash.exe"))
	}
	for _, env := range []string{"ProgramFiles", "ProgramW6432", "LocalAppData"} {
		if v := os.Getenv(env); v != "" {
			c = append(c, filepath.Join(v, "Git", "bin", "bash.exe"), filepath.Join(v, "Programs", "Git", "bin", "bash.exe"))
		}
	}
	return c
}

// ContainerAvailable checks that the container runtime responds.
func ContainerAvailable(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "info", "--format", "{{.ServerVersion}}").CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return fmt.Errorf("container runtime unavailable: %s", msg)
	}
	return nil
}

// ImagePresent reports whether an image exists locally (no implicit pulls).
func ImagePresent(ctx context.Context, image string) bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "docker", "image", "inspect", image).Run() == nil
}

// capture keeps the head and tail of output in memory and optionally the
// whole stream in a file.
type capture struct {
	mu        sync.Mutex
	max       int
	head      bytes.Buffer
	tail      []byte
	total     int64
	file      *os.File
	fileBytes int64
}

func newCapture(max int, path string) *capture {
	c := &capture{max: max}
	if path != "" {
		_ = os.MkdirAll(filepath.Dir(path), 0o700)
		if f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600); err == nil {
			c.file = f
		}
	}
	return c
}

func (c *capture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	written := len(p)
	c.total += int64(written)
	if c.file != nil && c.fileBytes < maxFileOutput {
		n := len(p)
		if c.fileBytes+int64(n) > maxFileOutput {
			n = int(maxFileOutput - c.fileBytes)
		}
		w, _ := c.file.Write(p[:n])
		c.fileBytes += int64(w)
	}
	half := c.max / 2
	if c.head.Len() < half {
		room := half - c.head.Len()
		if room > len(p) {
			room = len(p)
		}
		c.head.Write(p[:room])
		p = p[room:]
	}
	if len(p) > 0 {
		c.tail = append(c.tail, p...)
		if len(c.tail) > half {
			c.tail = c.tail[len(c.tail)-half:]
		}
	}
	return written, nil
}

func (c *capture) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.file != nil {
		if c.fileBytes >= maxFileOutput {
			io.WriteString(c.file, "\n[crew] output file capped\n")
		}
		c.file.Close()
		c.file = nil
	}
}

func (c *capture) Result() (string, bool, int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	kept := int64(c.head.Len() + len(c.tail))
	if c.total <= kept {
		return c.head.String() + string(c.tail), false, c.total
	}
	return c.head.String() + fmt.Sprintf("\n\n[crew] … %d bytes omitted …\n\n", c.total-kept) + string(c.tail), true, c.total
}

// Configure puts a command in its own process group so KillTree can stop
// all of its descendants.
func Configure(cmd *exec.Cmd) { setProcessGroup(cmd) }
