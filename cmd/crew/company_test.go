package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"crew/internal/config"
	"crew/internal/model"
	"crew/internal/runner"
)

// Every preset is a valid team file, and the company preset wires the
// operations agent, two named planners and two jobs.
func TestPresetsParse(t *testing.T) {
	for name, body := range presets {
		if name == "grok-ollama" || name == "local" {
			continue // placeholders the operator replaces
		}
		if _, err := config.Parse([]byte(body), name); err != nil {
			t.Errorf("preset %s: %v", name, err)
		}
	}
	team, err := config.Parse([]byte(presets["company"]), "company")
	if err != nil {
		t.Fatal(err)
	}
	if team.Workflow.HumanQuestionAgent != "operations" || *team.Workflow.ApprovePlan {
		t.Errorf("workflow: %+v", team.Workflow)
	}
	if len(team.Automations) != 2 || team.Automations["marketing"].Planner != "marketing-planner" || team.Automations["engineering"].Planner != "engineering-planner" {
		t.Errorf("automations: %+v", team.Automations)
	}
	for _, n := range []string{"operations", "engineering-planner", "marketing-planner", "developer", "reviewer"} {
		if team.Agents[n] == nil {
			t.Errorf("no agent %s", n)
		}
	}
	found := false
	for _, p := range presetInfo {
		found = found || p.Name == "company"
	}
	if !found {
		t.Error("the company preset is not offered by the home screen")
	}
}

func gitInit(t *testing.T, subject string) string {
	t.Helper()
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", subject}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return repo
}

// The documented credential-free setup (crew init --preset company-mock)
// produces a reviewed launch brief that reflects the repository's actual
// recent commit (the repository keeps no changelog), and a separate reviewed
// engineering change with a passing check and release notes. Each is found
// from its job's run id.
func TestCompanyMockPresetWorkflow(t *testing.T) {
	// A generic subject: only the changed path says what changed.
	repo := gitInit(t, "fix")
	if err := os.MkdirAll(filepath.Join(repo, "internal", "widget"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "internal", "widget", "parser.go"), []byte("package widget\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "fix"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	home := t.TempDir()
	t.Setenv("CREW_HOME", home)
	team := filepath.Join(repo, "team.yaml")
	if code := run([]string{"init", "--preset", "company-mock", "--file", team}); code != exitOK {
		t.Fatalf("crew init exited %d", code)
	}
	cfg, err := loadTeam(team, nil)
	if err != nil {
		t.Fatal(err)
	}
	st, err := runner.OpenStore(home)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var runners sync.WaitGroup
	s := &runner.Scheduler{St: st, Home: home, Repo: repo, TeamPath: team, Team: cfg,
		Launch: func(runID string) error {
			r, err := runner.Open(runner.Options{Home: home, RunID: runID})
			if err != nil {
				return err
			}
			runners.Add(1)
			go func() {
				defer runners.Done()
				defer r.St.Close()
				_ = r.Run(context.Background())
			}()
			return nil
		}}
	t.Cleanup(runners.Wait)
	outs, err := s.Dispatch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, o := range outs {
		if o.Action != "started" {
			t.Fatalf("%+v", o)
		}
		ids[o.Job] = o.RunID
	}
	for job, id := range ids {
		deadline := time.Now().Add(90 * time.Second)
		for {
			r, _ := st.GetRun(id)
			if r != nil && r.Status.Terminal() {
				if r.Status != model.RunCompleted {
					t.Fatalf("%s run %s: %s %s", job, id, r.Status, r.StatusReason)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s run %s did not finish", job, id)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	// Marketing: the reviewed brief names the real commit.
	tasks, _ := st.ListTasks(ids["marketing"])
	var brief *model.Task
	for _, tk := range tasks {
		if tk.Kind == model.KindImplement && strings.HasPrefix(tk.Title, "Answer: ") {
			brief = tk
		}
	}
	if brief == nil || brief.ReviewedCommit == "" {
		t.Fatalf("no reviewed brief: %+v", brief)
	}
	arts, _ := st.ListArtifacts(ids["marketing"])
	text := ""
	for _, a := range arts {
		if a.Kind == "report" && a.Revision == brief.ReviewedCommit {
			b, _ := os.ReadFile(a.Path)
			text = string(b)
		}
	}
	for _, want := range []string{"## Audience", "## Message", "## Draft copy", "internal/widget/parser.go"} {
		if !strings.Contains(text, want) {
			t.Errorf("the brief lacks %q:\n%s", want, text)
		}
	}
	// Engineering: a reviewed change with release notes and a passing check.
	tasks, _ = st.ListTasks(ids["engineering"])
	var impl *model.Task
	for _, tk := range tasks {
		if tk.Kind == model.KindImplement {
			impl = tk
		}
	}
	if impl == nil || impl.State != model.TaskCompleted || impl.ReviewedCommit == "" {
		t.Fatalf("no reviewed change: %+v", impl)
	}
	checks, _ := st.ListChecks(ids["engineering"])
	passed := false
	for _, c := range checks {
		passed = passed || (c.Revision == impl.ReviewedCommit && c.Status == model.CheckPassed)
	}
	r, _ := st.GetRun(ids["engineering"])
	notes, err := exec.Command("git", "-C", r.WorktreePath, "show", impl.ReviewedCommit+":RELEASE_NOTES.md").CombinedOutput()
	if !passed || err != nil || !strings.Contains(string(notes), "Release notes") {
		t.Errorf("passed=%v notes=%q err=%v", passed, notes, err)
	}
}

// The watcher schedules nothing from a team file that no longer loads, is
// invalid, or has lost its last job, and resumes when it is fixed.
func TestWatchPassFollowsTheTeamFile(t *testing.T) {
	good, err := config.Parse([]byte(presets["company-mock"]), "good")
	if err != nil {
		t.Fatal(err)
	}
	empty, err := config.Parse([]byte(strings.Split(presets["company-mock"], "\nautomations:")[0]), "empty")
	if err != nil {
		t.Fatal(err)
	}
	invalid := *good
	invalid.Automations = map[string]*config.Automation{"x": {Task: "t", IntervalMinutes: 0}}
	cases := []struct {
		name string
		load func() (*runner.Scheduler, error)
		want bool
	}{
		{"valid", func() (*runner.Scheduler, error) { return &runner.Scheduler{Team: good}, nil }, true},
		{"unreadable", func() (*runner.Scheduler, error) { return nil, os.ErrNotExist }, false},
		{"invalid", func() (*runner.Scheduler, error) { return &runner.Scheduler{Team: &invalid}, nil }, false},
		{"no jobs left", func() (*runner.Scheduler, error) { return &runner.Scheduler{Team: empty}, nil }, false},
	}
	for _, c := range cases {
		dispatched := false
		err := watchPass(context.Background(), c.load, func(context.Context, *runner.Scheduler) error { dispatched = true; return nil })
		if dispatched != c.want || (err == nil) != c.want {
			t.Errorf("%s: dispatched=%v err=%v", c.name, dispatched, err)
		}
	}
}

// crew automate list shows each job before and without any run.
func TestAutomateList(t *testing.T) {
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "init"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	t.Setenv("CREW_HOME", t.TempDir())
	team := filepath.Join(repo, "team.yaml")
	if err := os.WriteFile(team, []byte(strings.ReplaceAll(presets["company"], "claude-code", "mock")), 0o644); err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w
	code := run([]string{"automate", "list", "--repo", repo, "--team", team})
	w.Close()
	os.Stdout = old
	buf := make([]byte, 8192)
	n, _ := r.Read(buf)
	out := string(buf[:n])
	if code != exitOK || !strings.Contains(out, "marketing") || !strings.Contains(out, "engineering") || !strings.Contains(out, "on the next dispatch") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if code := run([]string{"automate", "bogus"}); code != exitUsage {
		t.Errorf("bogus subcommand exited %d", code)
	}
	// A team without jobs is a usage error, not an empty success.
	plain := filepath.Join(repo, "plain.yaml")
	_ = os.WriteFile(plain, []byte(strings.ReplaceAll(presets["mock"], "\n", "\n")), 0o644)
	if code := run([]string{"automate", "once", "--repo", repo, "--team", plain}); code != exitUsage {
		t.Errorf("a team without automations exited %d", code)
	}
}
