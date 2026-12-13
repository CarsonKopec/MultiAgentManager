package main

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"crew/internal/discordbot"
	"crew/internal/hub"
	"crew/internal/model"
	"crew/internal/runner"
)

func serverEnv(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("CREW_HOME", t.TempDir())
	t.Setenv("APPDATA", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("HOME", dir)
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// fakePC answers the server like a linked computer with one session.
type fakePC struct {
	mu    sync.Mutex
	calls []string
}

func (p *fakePC) handle(method string, params json.RawMessage) (any, error) {
	p.mu.Lock()
	p.calls = append(p.calls, method+" "+string(params))
	p.mu.Unlock()
	switch method {
	case "runs":
		return []*runner.Status{{Runner: "running", Run: &model.Run{ID: "r-pc-1", Goal: "Fix the build", Source: model.SessionPrefix + "lead",
			RepoPath: `C:\code\app`, Status: model.RunRunning, CreatedAt: time.Now()}}}, nil
	case "supervisors":
		return []string{"lead"}, nil
	case "start_session":
		return map[string]any{"run_id": "r-pc-2"}, nil
	case "message":
		return map[string]any{"id": "m1"}, nil
	}
	return nil, errors.New("not here: " + method)
}

func (p *fakePC) link(t *testing.T, h *hub.Hub) (stop func()) {
	hubEnd, pcEnd := net.Pipe()
	go h.Attach(hubEnd)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = hub.Answer(pcEnd, pcEnd, hub.Hello{Machine: "pc", Projects: []hub.Project{{Name: "app", Repo: `C:\code\app`}}}, nil, p.handle)
	}()
	eventually(t, "the link", func() bool { return h.Online("pc") })
	return func() {
		pcEnd.Close()
		<-done
		eventually(t, "the link to end", func() bool { return !h.Online("pc") })
	}
}

func (p *fakePC) called(prefix string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, c := range p.calls {
		if strings.HasPrefix(c, prefix) {
			out = append(out, c)
		}
	}
	return out
}

// The server's Discord bot sees a linked computer's sessions and projects,
// reaches them while it is on, and queues for it while it is off.
func TestServerReachesALinkedComputer(t *testing.T) {
	serverEnv(t)
	h, err := hub.Open(hubDir())
	if err != nil {
		t.Fatal(err)
	}
	b := newHubBackend(h)
	pc := &fakePC{}
	stop := pc.link(t, h)

	list, err := b.Sessions()
	if err != nil || len(list) != 1 || list[0].ID != "r-pc-1" || list[0].Repo != `pc:C:\code\app` || list[0].Lead != "lead" || !list[0].Live {
		t.Fatalf("sessions %+v %v", list, err)
	}
	projects, _ := b.Projects()
	if len(projects) != 1 || projects[0].Name != "app (pc)" || projects[0].Repo != `pc:C:\code\app` {
		t.Fatalf("projects %+v", projects)
	}
	if sups, err := b.Supervisors(`pc:C:\code\app`); err != nil || len(sups) != 1 || sups[0] != "lead" {
		t.Fatalf("supervisors %v %v", sups, err)
	}
	if got := pc.called("supervisors"); len(got) != 1 || !strings.Contains(got[0], `"repo":"C:\\code\\app"`) {
		t.Fatalf("supervisors call: %v", got)
	}
	if err := b.Say("r-pc-1", "lead", "hi", "discord-d1"); err != nil {
		t.Fatal(err)
	}
	if got := pc.called("message"); len(got) != 1 || !strings.Contains(got[0], `"run":"r-pc-1"`) {
		t.Fatalf("message: %v", got)
	}

	// The computer goes off: what Discord asks waits.
	stop()
	var q *discordbot.Queued
	if err := b.Say("r-pc-1", "lead", "and the tests", "discord-d2"); !errors.As(err, &q) || q.Machine != "pc" {
		t.Fatalf("say while off: %v", err)
	}
	if _, err := b.Act("r-pc-1", "pause"); !errors.As(err, &q) {
		t.Fatalf("act while off: %v", err)
	}
	if run, _, err := b.Start(`pc:C:\code\app`, "lead", "Update the deps"); run != "" || !errors.As(err, &q) {
		t.Fatalf("start while off: %q %v", run, err)
	}
	if n := len(h.Queue()); n != 3 {
		t.Fatalf("queued %d", n)
	}
	if s := b.Settled(); len(s) != 0 {
		t.Fatalf("settled before it ran: %+v", s)
	}
	// A restarted server still knows the session is the computer's.
	b = newHubBackend(h)
	if b.machineOf("r-pc-1") != "pc" {
		t.Fatal("forgot where r-pc-1 is")
	}

	// Back on: the queue runs, oldest first, and Discord hears how it went.
	stop = pc.link(t, h)
	defer stop()
	eventually(t, "the queue to run", func() bool {
		for _, it := range h.Queue() {
			if it.Status == hub.Queued {
				return false
			}
		}
		return true
	})
	if got := pc.called("message"); len(got) != 2 || !strings.Contains(got[1], "and the tests") {
		t.Fatalf("messages: %v", got)
	}
	if got := pc.called("start_session"); len(got) != 1 || !strings.Contains(got[0], `"message":"Update the deps"`) {
		t.Fatalf("start: %v", got)
	}
	settled := b.Settled()
	if len(settled) != 3 || settled[0].Kind != "message" || settled[0].Key != "discord-d2" || settled[0].Err != "" ||
		settled[1].Kind != "act" || settled[1].Err == "" || settled[2].Kind != "start" || settled[2].Err != "" {
		t.Fatalf("settled: %+v", settled)
	}
	if again := b.Settled(); len(again) != 0 {
		t.Fatalf("settled twice: %+v", again)
	}
	if b.machineOf("r-pc-2") != "pc" {
		t.Fatal("the queued session's run is not known to be the computer's")
	}
}

// A linked computer answers only what the bot and queued work need.
func TestLinkedComputerRefusesSettings(t *testing.T) {
	serverEnv(t)
	handle := linkHandler(newAPIServer(nil))
	for _, m := range []string{"set_key", "delete_key", "set_team", "set_global_tools", "delete_run", "add_project"} {
		if _, err := handle(m, json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "may not") {
			t.Errorf("%s: %v", m, err)
		}
	}
	if res, err := handle("version", nil); err != nil || res == nil {
		t.Fatalf("version: %v %v", res, err)
	}
}

func TestProjectsAddAndRemove(t *testing.T) {
	serverEnv(t)
	repo := gitInit(t, "first")
	root, err := addProject(repo, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := addProject(repo, ""); err != nil {
		t.Fatal("adding twice:", err)
	}
	list := knownProjects()
	if len(list) != 1 || sameRepoKey(list[0].Repo) != sameRepoKey(root) {
		t.Fatalf("projects %+v", list)
	}
	if _, err := addProject(t.TempDir(), ""); err == nil {
		t.Fatal("added a folder that is not a repository")
	}
	// A URL is cloned: a local repository's file URL stands in for GitHub.
	if gitURL.MatchString(repo) {
		t.Fatal("a folder looks like a URL")
	}
	into := filepath.Join(t.TempDir(), "copy")
	cloned, err := addProject("file://"+filepath.ToSlash(repo), into)
	if err != nil || sameRepoKey(cloned) != sameRepoKey(into) || len(knownProjects()) != 2 {
		t.Fatalf("clone: %q %v %+v", cloned, err, knownProjects())
	}
	if _, err := addProject("file://"+filepath.ToSlash(repo), into); err == nil {
		t.Fatal("cloned over an existing folder")
	}
	if err := removeProject("copy"); err != nil {
		t.Fatal("remove by name:", err)
	}
	if err := removeProject(root); err != nil || len(knownProjects()) != 0 {
		t.Fatalf("remove: %v %+v", err, knownProjects())
	}
	if err := removeProject(root); err == nil {
		t.Fatal("removed twice")
	}
}

// crew hub attach, which crew link runs over SSH, joins the link to the
// server's hub; the computer answers with the real API.
func TestHubAttachJoinsTheLink(t *testing.T) {
	short, err := os.MkdirTemp("", "cs") // socket paths are limited
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(short)
	t.Setenv("APPDATA", short)
	t.Setenv("XDG_CONFIG_HOME", short)
	t.Setenv("CREW_HOME", t.TempDir())
	h, _ := hub.Open(hubDir())
	l, err := hub.Listen(hubDir())
	if err != nil {
		t.Skipf("no unix sockets: %v", err)
	}
	defer l.Close()
	go func() { _ = h.Serve(l) }()

	exe, _ := os.Executable()
	cmd := exec.Command(exe, "hub", "attach")
	cmd.Env = append(os.Environ(), "CREW_TEST_AS_CREW=1")
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		_ = hub.Answer(out, in, hub.Hello{Machine: "pc", Version: "test"}, nil, linkHandler(newAPIServer(io.Discard)))
	}()
	eventually(t, "the link through crew hub attach", func() bool { return h.Online("pc") })
	var v struct {
		Version string `json:"version"`
	}
	if err := h.Call("pc", "version", nil, &v); err != nil || v.Version != version {
		t.Fatalf("version %+v %v", v, err)
	}
	if err := h.Call("pc", "set_key", map[string]string{"name": "X", "value": "y"}, nil); err == nil {
		t.Fatal("the server changed a key on the computer")
	}
	in.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("crew hub attach: %v %s", err, stderr.String())
	}
	eventually(t, "the link to end", func() bool { return !h.Online("pc") })
}
