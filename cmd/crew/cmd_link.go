// crew link: keep this computer linked to the operator's crew server while
// it is on. The server reaches this computer's sessions through the link
// (for Discord), and work queued for it while it was off runs as soon as it
// links. crew link also runs this computer's own scheduled jobs, including
// ones that came due while it was off. The crew app starts it while it is
// open; it can also start at login.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"crew/internal/execm"
	"crew/internal/hub"
	"crew/internal/runner"
)

type linkConfig struct {
	Server string `json:"server"` // USER@HOST, as ssh takes it
	Name   string `json:"name"`   // this computer's name on the server
}

func linkConfigPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "crew", "link.json"), nil
}

func readLinkConfig() linkConfig {
	var c linkConfig
	if p, err := linkConfigPath(); err == nil {
		if b, err := os.ReadFile(p); err == nil {
			_ = json.Unmarshal(b, &c)
		}
	}
	return c
}

func writeLinkConfig(c linkConfig) error {
	p, err := linkConfigPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	return os.WriteFile(p, append(b, '\n'), 0o600)
}

// machineName is this computer's name on the server.
func machineName(c linkConfig) string {
	if c.Name != "" {
		return c.Name
	}
	h, err := os.Hostname()
	if err != nil || h == "" {
		return "computer"
	}
	return strings.ToLower(h)
}

func cmdLink(args []string) error {
	sub := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("link", flag.ContinueOnError)
	server := fs.String("server", "", "")
	name := fs.String("name", "", "")
	noJobs := fs.Bool("no-jobs", false, "")
	quiet := fs.Bool("quiet", false, "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	cfg := readLinkConfig()
	switch sub {
	case "status":
		state := "not running"
		if linkRunning() {
			state = "running"
		}
		if cfg.Server == "" {
			fmt.Printf("crew link is %s; no server is set (crew link --server USER@HOST).\n", state)
		} else {
			fmt.Printf("crew link is %s; server %s, this computer is %q there.\n", state, cfg.Server, machineName(cfg))
		}
		return nil
	case "forget":
		cfg.Server = ""
		return writeLinkConfig(cfg)
	case "":
	default:
		return usageErr("usage: crew link [--server USER@HOST] [--name NAME] [--no-jobs] | crew link status | crew link forget")
	}
	if *server != "" || *name != "" {
		if *server != "" {
			cfg.Server = *server
		}
		if *name != "" {
			cfg.Name = *name
		}
		if err := writeLinkConfig(cfg); err != nil {
			return err
		}
	}
	if cfg.Server == "" && *noJobs {
		return usageErr("crew link needs a server: crew link --server USER@HOST")
	}
	// One crew link per user: the crew app may start one while another runs
	// from login.
	unlock, err := linkLock()
	if err != nil {
		if *quiet {
			return nil
		}
		return err
	}
	defer unlock()

	logf := func(format string, a ...any) {
		eprintf("%s %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(format, a...))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if !*noJobs {
		go jobsLoop(ctx, 30*time.Second, logf)
	}
	if cfg.Server == "" {
		logf("running this computer's scheduled jobs; no server is set (crew link --server USER@HOST links to one)")
		<-ctx.Done()
		return nil
	}
	machine := machineName(cfg)
	handle := linkHandler(newAPIServer(io.Discard))
	wait := 5 * time.Second
	for ctx.Err() == nil {
		logf("linking to %s as %q", cfg.Server, machine)
		began := time.Now()
		err := linkOnce(ctx, cfg.Server, machine, handle, logf)
		if ctx.Err() != nil {
			break
		}
		if time.Since(began) > 2*time.Minute {
			wait = 5 * time.Second
		}
		logf("the link to %s ended: %v (again in %s)", cfg.Server, err, wait)
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
		if wait *= 2; wait > 2*time.Minute {
			wait = 2 * time.Minute
		}
	}
	return nil
}

// linkOnce links over one SSH connection until it ends.
func linkOnce(ctx context.Context, server, machine string, handle func(string, json.RawMessage) (any, error), logf func(string, ...any)) error {
	cmd := exec.CommandContext(ctx, "ssh", "-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=15",
		"-o", "ServerAliveInterval=30", "-o", "ServerAliveCountMax=3", server, "crew", "hub", "attach")
	execm.Background(cmd)
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var errs tail
	cmd.Stderr = &errs
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("could not run ssh (is OpenSSH installed?): %w", err)
	}
	projects := knownProjects()
	hellos := make(chan hub.Hello, 1)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(30 * time.Second):
			}
			if now := knownProjects(); projectsChanged(projects, now) {
				projects = now
				select {
				case hellos <- hub.Hello{Machine: machine, Version: version, Projects: now}:
				default:
				}
			}
		}
	}()
	var linked sync.Once
	answer := func(method string, params json.RawMessage) (any, error) {
		linked.Do(func() { logf("linked: %s can reach this computer", server) })
		return handle(method, params)
	}
	err = hub.Answer(out, in, hub.Hello{Machine: machine, Version: version, Projects: projects}, hellos, answer)
	close(done)
	_ = in.Close()
	werr := cmd.Wait()
	if msg := strings.TrimSpace(errs.String()); msg != "" {
		return errors.New(msg)
	}
	if werr != nil {
		return werr
	}
	return err
}

func projectsChanged(a, b []hub.Project) bool {
	if len(a) != len(b) {
		return true
	}
	for i := range a {
		if a[i] != b[i] {
			return true
		}
	}
	return false
}

// tail keeps the end of what a command writes.
type tail struct{ b []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > 2000 {
		t.b = t.b[len(t.b)-2000:]
	}
	return len(p), nil
}

func (t *tail) String() string { return string(t.b) }

func linkLockFile() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "crew", "link.lock")
}

// linkLock holds an OS lock on a file while crew link runs, so a second one
// stops. The OS lets go of it however crew link ends, killed included. (A
// unix socket did this before; on Windows a killed process can leave its
// socket file behind for good, and no crew link could start again.)
func linkLock() (unlock func(), err error) {
	p := linkLockFile()
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	unlock, ok, err := runner.TryLock(p)
	if err != nil {
		return nil, fmt.Errorf("crew link could not start: %w", err)
	}
	if !ok {
		return nil, errors.New("crew link is already running on this computer")
	}
	return unlock, nil
}

func linkRunning() bool {
	unlock, ok, err := runner.TryLock(linkLockFile())
	if err != nil {
		return false
	}
	if ok {
		unlock()
	}
	return !ok
}
