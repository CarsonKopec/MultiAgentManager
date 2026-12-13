package main

// Servers: crew on another machine, such as a container on a Proxmox node,
// reached over SSH. The app shows one place at a time: this computer, or a
// server, where it runs `crew api` over SSH. Each place keeps its own page
// settings (projects, drafts, the page last open).
//
// The app can also keep this computer linked to a server while it is open
// (crew link): the server then reaches this computer's sessions, and work
// queued for it while it was off runs.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type serverConfig struct {
	Servers []string `json:"servers"` // SSH addresses, as ssh takes them
	Current string   `json:"current"` // the place shown; "" for this computer
	Link    string   `json:"link"`    // the server this computer links to while the app is open
}

func serversPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "crew", "desktop-servers.json"), nil
}

func readServers() serverConfig {
	var c serverConfig
	if p, err := serversPath(); err == nil {
		if b, err := os.ReadFile(p); err == nil {
			_ = json.Unmarshal(b, &c)
		}
	}
	if c.Servers == nil {
		c.Servers = []string{} // the page reads a list, never null
	}
	return c
}

func writeServers(c serverConfig) error {
	p, err := serversPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

var sshHost = regexp.MustCompile(`^[A-Za-z0-9_.@:%\[\]-]{1,200}$`)

func checkHost(host string) error {
	if !sshHost.MatchString(host) || strings.HasPrefix(host, "-") {
		return fmt.Errorf("%q is not an SSH address; write it as you would after ssh, such as root@crew.lan", host)
	}
	return nil
}

func hasServer(c serverConfig, host string) bool {
	for _, s := range c.Servers {
		if s == host {
			return true
		}
	}
	return false
}

// remote is the server the app shows, or "" for this computer.
func (a *App) remote() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.server
}

func sshArgs(host, command string) []string {
	return []string{"-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=15", "-o", "ServerAliveInterval=30", "-o", "ServerAliveCountMax=3", host, command}
}

// apiCommand makes the `crew api` process for the place shown.
func (a *App) apiCommand() (*exec.Cmd, error) {
	if host := a.remote(); host != "" {
		<-a.envReady
		return exec.Command("ssh", sshArgs(host, "crew api")...), nil
	}
	bin, err := a.crew()
	if err != nil {
		return nil, err
	}
	return exec.Command(bin, "api"), nil
}

// onServer runs a shell command on the server and returns what it printed;
// a failure carries what it said on stderr.
func onServer(ctx context.Context, host, command string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "ssh", sshArgs(host, command)...)
	hideWindow(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return out, errors.New(sshHint(msg))
		}
		return out, err
	}
	return out, nil
}

// sshHint explains the SSH failures people meet first.
func sshHint(msg string) string {
	switch {
	case strings.Contains(msg, "Permission denied"):
		return msg + "\nThe app logs in with your SSH key, without a password prompt. Add your key to the server once: ssh-copy-id USER@HOST (on Windows: type $env:USERPROFILE\\.ssh\\id_ed25519.pub | ssh USER@HOST \"cat >> ~/.ssh/authorized_keys\")."
	case strings.Contains(msg, "Host key verification failed"):
		return msg + "\nConnect once in a terminal (ssh USER@HOST) to accept the server's host key."
	case strings.Contains(msg, "crew: command not found"), strings.Contains(msg, "crew: not found"):
		return msg + "\ncrew is not installed on the server for this user; see the README's \"crew on a server\" section."
	}
	return msg
}

// ---- bound methods ------------------------------------------------------------

// ServersState is the app's servers, for the page.
type ServersState struct {
	Servers []string `json:"servers"`
	Current string   `json:"current"`
	Link    string   `json:"link"`
	Linked  bool     `json:"linked"` // crew link is running from the app
}

// Servers lists the servers the app knows.
func (a *App) Servers() ServersState {
	c := readServers()
	a.mu.Lock()
	linked := a.link != nil
	a.mu.Unlock()
	return ServersState{Servers: c.Servers, Current: a.remote(), Link: c.Link, Linked: linked}
}

// CheckServer connects to a server and returns its crew version.
func (a *App) CheckServer(host string) (string, error) {
	if err := checkHost(host); err != nil {
		return "", err
	}
	<-a.envReady
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := onServer(ctx, host, "crew version")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// AddServer remembers a server.
func (a *App) AddServer(host string) error {
	if err := checkHost(host); err != nil {
		return err
	}
	c := readServers()
	if !hasServer(c, host) {
		c.Servers = append(c.Servers, host)
	}
	return writeServers(c)
}

// RemoveServer forgets a server; the app shows this computer if it showed
// that server, and stops linking to it.
func (a *App) RemoveServer(host string) error {
	c := readServers()
	kept := c.Servers[:0]
	for _, s := range c.Servers {
		if s != host {
			kept = append(kept, s)
		}
	}
	c.Servers = kept
	if c.Link == host {
		c.Link = ""
		a.stopLink()
	}
	if c.Current == host {
		c.Current = ""
		a.mu.Lock()
		a.server = ""
		a.mu.Unlock()
		a.api.restart()
	}
	return writeServers(c)
}

// UseServer shows a server ("" for this computer). The page reloads after.
func (a *App) UseServer(host string) (Info, error) {
	c := readServers()
	if host != "" && !hasServer(c, host) {
		return Info{}, fmt.Errorf("%s is not one of the app's servers", host)
	}
	c.Current = host
	if err := writeServers(c); err != nil {
		return Info{}, err
	}
	a.mu.Lock()
	a.server = host
	a.files = map[string]fileList{}
	a.mu.Unlock()
	a.api.restart()
	return a.Info(), nil
}

// SetLink keeps this computer linked to a server while the app is open
// ("" stops it).
func (a *App) SetLink(host string) error {
	c := readServers()
	if host != "" && !hasServer(c, host) {
		return fmt.Errorf("%s is not one of the app's servers", host)
	}
	c.Link = host
	if err := writeServers(c); err != nil {
		return err
	}
	a.stopLink()
	if host != "" {
		return a.startLink(host)
	}
	return nil
}

// startLink runs crew link for host until the app closes. If crew link
// already runs (started at login), that one keeps linking.
func (a *App) startLink(host string) error {
	bin, err := a.crew()
	if err != nil {
		return err
	}
	cmd := exec.Command(bin, "link", "--server", host, "--quiet")
	hideWindow(cmd)
	var errs bytes.Buffer
	cmd.Stderr = &errs
	if err := cmd.Start(); err != nil {
		return err
	}
	a.mu.Lock()
	a.link = cmd
	a.mu.Unlock()
	go func() {
		err := cmd.Wait()
		a.mu.Lock()
		if a.link == cmd {
			a.link = nil
		}
		a.mu.Unlock()
		if msg := strings.TrimSpace(errs.String()); msg != "" {
			a.logf("crew link: %s", lastLines(msg, 5))
		} else if err != nil {
			a.logf("crew link: %v", err)
		}
	}()
	return nil
}

func (a *App) stopLink() {
	a.mu.Lock()
	cmd := a.link
	a.link = nil
	a.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

func lastLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// ---- what the page asks of the place shown, on a server ---------------------------

func (a *App) remoteRepoRoot(host, dir string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := onServer(ctx, host, "git -C "+shellQuote(dir)+" rev-parse --show-toplevel")
	if err != nil {
		return "", fmt.Errorf("%s on %s is not inside a git repository (%v)", dir, host, err)
	}
	return strings.TrimSpace(string(out)), nil
}

func (a *App) remoteFiles(host, repo string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return onServer(ctx, host, "git -C "+shellQuote(repo)+" ls-files -z --cached --others --exclude-standard")
}

func (a *App) remoteCrew(host string, args []string, dir string) (CrewOutput, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	line := "crew"
	for _, arg := range args {
		line += " " + shellQuote(arg)
	}
	if dir != "" {
		line = "cd " + shellQuote(dir) + " && " + line
	}
	cmd := exec.CommandContext(ctx, "ssh", sshArgs(host, line)...)
	hideWindow(cmd)
	out, err := cmd.CombinedOutput()
	res := CrewOutput{Output: string(out)}
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		res.Code = ee.ExitCode()
		if res.Code == 255 { // ssh itself failed
			res.Output = sshHint(strings.TrimSpace(res.Output))
		}
	case err != nil:
		return res, err
	}
	return res, nil
}

// remoteTerminal opens a terminal here attached to a run on the server.
func (a *App) remoteTerminal(host, run, dir string) error {
	if !runID.MatchString(run) {
		return fmt.Errorf("not a run id: %.40s", run)
	}
	home, _ := os.UserHomeDir()
	return runInTerminal([]string{"ssh", "-t", host, "cd " + shellQuote(dir) + " && crew attach " + run}, home)
}

func (a *App) onServerError(host, what string) error {
	return fmt.Errorf("%s is on the server %s; open it there (VS Code's Remote-SSH can open the folder)", what, host)
}
