package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"crew/internal/config"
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
