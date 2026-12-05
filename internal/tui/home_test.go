package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/bubbles/textarea"
	tea "github.com/charmbracelet/bubbletea"

	"crew/internal/docref"
	"crew/internal/model"
	"crew/internal/store"
)

func typeText(m interface {
	Update(tea.Msg) (tea.Model, tea.Cmd)
}, s string) {
	for _, r := range s {
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
}

func TestRankFilesPrefersDocuments(t *testing.T) {
	files := []string{"src/spec_test.go", "docs/spec.md", "spec.go", "notes/SPECIAL.txt", "README.md"}
	got := rankFiles(files, "spec", 3)
	if len(got) != 3 || got[0] != "docs/spec.md" {
		t.Fatalf("got %v", got)
	}
	if all := rankFiles(files, "", 10); len(all) != len(files) || !strings.HasSuffix(all[0], ".md") {
		t.Fatalf("empty query should list everything, documents first: %v", all)
	}
}

func TestAtCompletion(t *testing.T) {
	ta := textarea.New()
	ta.SetWidth(80)
	ta.Focus()
	ac := newAtComplete(t.TempDir(), "")
	ac.files, ac.loaded = []string{"docs/spec.md", "docs/design notes.md", "main.go"}, true

	ta.InsertString("Build it per @sp")
	ac.refresh(&ta)
	if !ac.active || ac.matches[0] != "docs/spec.md" {
		t.Fatalf("popup: active=%v matches=%v", ac.active, ac.matches)
	}
	if !ac.handleKey(tea.KeyMsg{Type: tea.KeyTab}, &ta) {
		t.Fatal("tab should accept the selection")
	}
	if got := ta.Value(); got != "Build it per @docs/spec.md " {
		t.Fatalf("value %q", got)
	}
	ac.refresh(&ta)
	if ac.active {
		t.Fatal("the popup closes after a space")
	}

	// Paths with spaces are quoted; e-mail addresses never open the popup.
	ta.InsertString("and @design")
	ac.refresh(&ta)
	ac.handleKey(tea.KeyMsg{Type: tea.KeyEnter}, &ta)
	if !strings.HasSuffix(ta.Value(), `and @"docs/design notes.md" `) {
		t.Fatalf("value %q", ta.Value())
	}
	ta.InsertString("mail me@doc")
	ac.refresh(&ta)
	if ac.active {
		t.Fatal("an @ inside a word is not a reference")
	}

	// Esc dismisses the popup until the query changes.
	ta.InsertString(" @ma")
	ac.refresh(&ta)
	ac.handleKey(tea.KeyMsg{Type: tea.KeyEsc}, &ta)
	ac.refresh(&ta)
	if ac.active {
		t.Fatal("esc should keep the popup closed")
	}
	ta.InsertString("i")
	ac.refresh(&ta)
	if !ac.active || ac.matches[0] != "main.go" {
		t.Fatalf("typing reopens it: %v %v", ac.active, ac.matches)
	}
}

func TestHomeStartsRunWithDocuments(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "docs"), 0o755)
	os.WriteFile(filepath.Join(root, "docs", "spec.md"), []byte("# Spec\nBlue widgets.\n"), 0o644)
	st, err := store.Open(filepath.Join(t.TempDir(), "crew.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var gotGoal string
	var gotDocs []docref.Doc
	opts := HomeOptions{Dir: root, RepoRoot: root, Store: st,
		Team: func() TeamInfo { return TeamInfo{File: "team.yaml", Summary: "planner mock"} },
		Start: func(goal string, docs []docref.Doc) (string, error) {
			gotGoal, gotDocs = goal, docs
			return "r-test", nil
		}}
	m := &homeModel{opts: opts, ta: textarea.New(), ac: newAtComplete(root, root), team: opts.Team()}
	m.ta.Focus()
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	typeText(m, "Build what @docs/spec.md describes")
	if v := m.View(); !strings.Contains(v, "docs/spec.md") || !strings.Contains(v, "New run") {
		t.Fatalf("view:\n%s", v)
	}
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
	if cmd == nil || m.busy == "" {
		t.Fatalf("ctrl+s should start the run (flash %q)", m.flash)
	}
	m.Update(cmd())
	if m.result.RunID != "r-test" || gotGoal != "Build what @docs/spec.md describes" {
		t.Fatalf("result %+v goal %q", m.result, gotGoal)
	}
	if len(gotDocs) != 1 || gotDocs[0].Name != "docs/spec.md" || !strings.Contains(gotDocs[0].Content, "Blue widgets") {
		t.Fatalf("docs %+v", gotDocs)
	}

	// A missing reference keeps the operator on the home screen.
	m2 := &homeModel{opts: opts, ta: textarea.New(), ac: newAtComplete(root, root), team: opts.Team()}
	m2.ta.Focus()
	m2.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	typeText(m2, "Use @docs/nope.md")
	if _, cmd := m2.Update(tea.KeyMsg{Type: tea.KeyCtrlS}); cmd != nil || !strings.Contains(m2.flash, "no such file") {
		t.Fatalf("expected an error flash, got %q", m2.flash)
	}
}

// A run whose runner died shows as interrupted; enter resumes it and x,
// pressed twice, cancels it.
func TestHomeOffersToResumeOrCancelAnInterruptedRun(t *testing.T) {
	root := t.TempDir()
	st, err := store.Open(filepath.Join(t.TempDir(), "crew.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	run := &model.Run{ID: "r-dead", Status: model.RunRunning, Goal: "Improve the tool", RepoPath: root, Branch: "crew/r-dead",
		DataPolicy: "standard", ConfigJSON: []byte("{}"), CreatedAt: time.Now().Add(-48 * time.Hour)}
	if err := st.InsertRun(run); err != nil {
		t.Fatal(err)
	}
	var cancelled string
	opts := HomeOptions{Dir: root, RepoRoot: root, Store: st,
		Team:   func() TeamInfo { return TeamInfo{File: "team.yaml", Summary: "planner mock"} },
		Cancel: func(id string) error { cancelled = id; return nil }}
	m := &homeModel{opts: opts, ta: textarea.New(), ac: newAtComplete(root, root), team: opts.Team()}
	m.runs, m.stuck = m.loadRuns()
	m.focus = focusRuns
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	v := m.View()
	for _, want := range []string{"interrupted", "enter resume", "x cancel run", "1 interrupted"} {
		if !strings.Contains(v, want) {
			t.Errorf("view lacks %q:\n%s", want, v)
		}
	}
	key := func(s string) tea.Cmd {
		_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)})
		return cmd
	}
	if cmd := key("x"); cmd != nil || cancelled != "" || !strings.Contains(m.flash, "press x again") {
		t.Fatalf("the first x must only ask (flash %q)", m.flash)
	}
	key("j") // any other key keeps the run
	if key("x"); cancelled != "" {
		t.Fatal("x after another key cancelled without asking again")
	}
	cmd := key("x")
	if cmd == nil {
		t.Fatal("the second x did not cancel")
	}
	m.Update(cmd())
	if cancelled != "r-dead" || !strings.Contains(m.flash, "cancelled r-dead") {
		t.Fatalf("cancelled %q, flash %q", cancelled, m.flash)
	}
}

// A team that runs agent commands on the host says so under the team line.
func TestHomeWarnsAboutTheHostShell(t *testing.T) {
	root := t.TempDir()
	st, err := store.Open(filepath.Join(t.TempDir(), "crew.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	warn := "agent commands run directly on this machine, with no sandbox"
	opts := HomeOptions{Dir: root, RepoRoot: root, Store: st,
		Team: func() TeamInfo { return TeamInfo{File: "team.yaml", Summary: "planner mock", Warning: warn} }}
	m := &homeModel{opts: opts, ta: textarea.New(), ac: newAtComplete(root, root), team: opts.Team()}
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	if v := m.View(); !strings.Contains(v, "! "+warn) {
		t.Fatalf("the warning is missing:\n%s", v)
	}
	m.team.Warning = ""
	if v := m.View(); strings.Contains(v, warn) {
		t.Fatalf("a warning shows without one:\n%s", v)
	}
}
