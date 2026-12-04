package tui

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"crew/internal/config"
	"crew/internal/model"
	"crew/internal/runner"
)

func setup(t *testing.T) (*Model, *runner.Runner, func()) {
	t.Helper()
	home := t.TempDir()
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"commit", "--allow-empty", "-q", "-m", "init"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	team, err := config.Parse([]byte("schema_version: 1\nagents:\n  planner: {backend: mock}\n  developer: {backend: mock}\n  reviewer: {backend: mock}\nexecution: {mode: local}\n"), "t")
	if err != nil {
		t.Fatal(err)
	}
	st, err := runner.OpenStore(home)
	if err != nil {
		t.Fatal(err)
	}
	created, err := runner.CreateRun(context.Background(), st, home, runner.CreateOptions{Repo: repo, Goal: "Add a feature", Team: team})
	if err != nil {
		t.Fatal(err)
	}
	r, err := runner.Open(runner.Options{Home: home, RunID: created.Run.ID})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	m := newModel(Options{Home: home, RunID: created.Run.ID, Store: st})
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 42})
	return m, r, func() {
		if m.client != nil {
			m.client.Close()
		}
		cancel()
		<-done
		r.St.Close()
		st.Close()
	}
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 300; i++ {
		if cond() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func key(m *Model, k string) tea.Cmd {
	var msg tea.KeyMsg
	switch k {
	case "enter":
		msg = tea.KeyMsg{Type: tea.KeyEnter}
	case "esc":
		msg = tea.KeyMsg{Type: tea.KeyEscape}
	case "tab":
		msg = tea.KeyMsg{Type: tea.KeyTab}
	case "ctrl+s":
		msg = tea.KeyMsg{Type: tea.KeyCtrlS}
	default:
		msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
	}
	_, cmd := m.Update(msg)
	return cmd
}

// run executes a command and feeds its message back, without blocking on
// long-lived subscriptions.
func run(m *Model, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	ch := make(chan tea.Msg, 1)
	go func() { ch <- cmd() }()
	select {
	case msg := <-ch:
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, c := range batch {
				run(m, c)
			}
			return
		}
		if _, ok := msg.(tea.QuitMsg); ok {
			return
		}
		m.Update(msg)
	case <-time.After(2 * time.Second):
	}
}

func TestTUIApprovePlanAndViews(t *testing.T) {
	m, r, cleanup := setup(t)
	defer cleanup()
	waitUntil(t, "plan approval", func() bool {
		aps, _ := r.St.ListApprovals(r.RunID, true)
		return len(aps) == 1
	})
	msg := m.connect(0)()
	if _, ok := msg.(connectedMsg); !ok {
		t.Fatalf("expected connection, got %T", msg)
	}
	m.Update(msg)
	run(m, m.fetchTimeline(m.selectedTask().ID))
	view := m.View()
	for _, want := range []string{"Team", "Tasks", "planner", "Needs you", "Approve plan v1", "i to review", "Conversation", "waiting"} {
		if !strings.Contains(view, want) {
			t.Fatalf("view lacks %q:\n%s", want, view)
		}
	}
	// Open pending input and the plan approval.
	key(m, "i")
	if !strings.Contains(m.View(), "APPROVAL") {
		t.Fatalf("input modal missing approval:\n%s", m.View())
	}
	key(m, "enter")
	v := m.View()
	if !strings.Contains(v, "Plan v1") || !strings.Contains(v, "Acceptance criteria") || !strings.Contains(v, "Revision:") {
		t.Fatalf("approval modal must show the exact action, target, requester and revision:\n%s", v)
	}
	run(m, key(m, "a"))
	waitUntil(t, "run completion", func() bool {
		run, _ := r.St.GetRun(r.RunID)
		return run.Status == model.RunCompleted
	})
	run(m, m.fetchSnapshot())
	// Every view renders for every task.
	for i := range m.snap.Tasks {
		m.sel = i
		for _, k := range []string{"c", "P", "d", "t"} {
			run(m, key(m, k))
			if out := m.View(); out == "" {
				t.Fatalf("empty view for %s", k)
			}
		}
	}
	m.sel = 1 // implement task
	run(m, key(m, "d"))
	if !strings.Contains(m.View(), "CREW_MOCK.md") {
		t.Fatalf("diff view should show the candidate change:\n%s", m.View())
	}
	run(m, key(m, "t"))
	if !strings.Contains(m.View(), "✓ passed") {
		t.Fatalf("checks view should show the passing check:\n%s", m.View())
	}
	// Palette, help and resize down to an unsupported size.
	key(m, ":")
	if !strings.Contains(m.View(), "Cancel run") {
		t.Fatal("palette missing commands")
	}
	key(m, "esc")
	key(m, "?")
	if !strings.Contains(m.View(), "detach") {
		t.Fatal("help missing")
	}
	key(m, "esc")
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 10})
	if !strings.Contains(m.View(), "needs at least") {
		t.Fatal("tiny terminal not handled")
	}
	m.Update(tea.WindowSizeMsg{Width: 200, Height: 60})
	_ = m.View()
}

func TestTUISanitizesUntrustedOutput(t *testing.T) {
	m, r, cleanup := setup(t)
	defer cleanup()
	waitUntil(t, "first task", func() bool {
		tasks, _ := r.St.ListTasks(r.RunID)
		return len(tasks) > 0
	})
	run(m, m.fetchSnapshot())
	task := m.selectedTask()
	evil := "hello \x1b]0;pwned\x07\x1b[2J\x1b[31mred\r\n\u202eevil"
	payload, _ := json.Marshal(map[string]any{"text": evil})
	m.timeline[task.ID] = []*model.Event{{Seq: 1, Type: model.EvTurnText, TaskID: task.ID, Actor: "planner", Payload: payload, CreatedAt: time.Now()}}
	m.refreshViewport()
	out := m.View()
	for _, bad := range []string{"\x1b]0;", "\x1b[2J", "\u202e", "\x07"} {
		if strings.Contains(out, bad) {
			t.Fatalf("unsanitized sequence %q reached the screen", bad)
		}
	}
	if !strings.Contains(out, "hello") || !strings.Contains(out, "red") {
		t.Fatal("legitimate text was lost")
	}
	_ = filepath.Join
}
