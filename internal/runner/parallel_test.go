package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"crew/internal/config"
	"crew/internal/model"
)

// parallelTeam has two developers, so a plan with parts is built in
// parallel, each part in its own copy.
func parallelTeam(t *testing.T, plannerScript, extra string) *config.Team {
	t.Helper()
	y := "schema_version: 1\nagents:\n" +
		"  planner:\n    backend: mock\n    script: " + plannerScript + "\n" +
		"  developer:\n    backend: mock\n" +
		"  developer2:\n    backend: mock\n    role: developer\n" +
		"  reviewer:\n    backend: mock\n" +
		"workflow:\n  approve_plan: false\n" + extra +
		"execution:\n  mode: local\n  command_timeout_seconds: 60\n"
	team, err := config.Parse([]byte(y), "test")
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	return team
}

func (h *harness) implTasks() []*model.Task {
	tasks, _ := h.st.ListTasks(h.run.ID)
	var out []*model.Task
	for _, x := range tasks {
		if x.Kind == model.KindImplement {
			out = append(out, x)
		}
	}
	return out
}

func (h *harness) events(typ string) []*model.Event {
	evs, _ := h.st.EventsAfter(h.run.ID, 0, "", 5000)
	var out []*model.Event
	for _, e := range evs {
		if e.Type == typ {
			out = append(out, e)
		}
	}
	return out
}

// Two developers build the two parts of a plan at the same time, each in
// its own copy; each part is reviewed, merged into the run branch, and the
// result lands in the operator's folder.
func TestParallelDevelopersBuildParts(t *testing.T) {
	team := parallelTeam(t, "parts", "")
	if !team.Parallel() || team.Execution.MaxWritersPerRun != 2 || team.Execution.MaxConcurrentTurns != 3 {
		t.Fatalf("parallel %v, writers %d, turns %d", team.Parallel(), team.Execution.MaxWritersPerRun, team.Execution.MaxConcurrentTurns)
	}
	h := start(t, team, "Add two files")
	h.waitFor("run completion", 90*time.Second, func() bool { return h.status() == model.RunCompleted })

	impl := h.implTasks()
	if len(impl) != 2 {
		t.Fatalf("implementation tasks: %d", len(impl))
	}
	if impl[0].OwnerAgentID == impl[1].OwnerAgentID {
		t.Error("both parts went to the same developer")
	}
	for i, task := range impl {
		if task.State != model.TaskCompleted || !strings.Contains(task.Title, "(part ") {
			t.Errorf("part %d: %s %q", i+1, task.State, task.Title)
		}
		// Each part was built in its own copy on its own branch.
		if b := gitOut(t, h.repo, "branch", "--list", h.run.Branch+"-t*"); !strings.Contains(b, h.run.Branch+"-t") {
			t.Errorf("no part branches: %q", b)
		}
	}
	if n := len(h.events(model.EvIntegrated)); n != 2 {
		t.Errorf("task.integrated events: %d", n)
	}
	run, _ := h.st.GetRun(h.run.ID)
	for _, f := range []string{"PART_1.md", "PART_2.md"} {
		if _, err := os.Stat(filepath.Join(run.WorktreePath, f)); err != nil {
			t.Errorf("%s is not in the run branch: %v", f, err)
		}
	}
	h.waitFor("the work applied to the repository", 30*time.Second, func() bool {
		_, e1 := os.Stat(filepath.Join(h.repo, "PART_1.md"))
		_, e2 := os.Stat(filepath.Join(h.repo, "PART_2.md"))
		return e1 == nil && e2 == nil
	})

	// Removing the run deletes the merged part branches too.
	h.stop()
	if _, err := h.remove(RemoveOptions{}); err != nil {
		t.Fatal(err)
	}
	if b := gitOut(t, h.repo, "branch", "--list", "crew/*"); b != "" {
		t.Errorf("branches left: %q", b)
	}
}

// The part merged second conflicts with the first: it goes back to its
// developer with the conflict in their copy, and the resolved part is
// reviewed and merged.
func TestParallelPartConflictGoesBack(t *testing.T) {
	h := start(t, parallelTeam(t, "parts-conflict", "  apply: off\n"), "Write the shared file")
	h.waitFor("run completion", 120*time.Second, func() bool { return h.status() == model.RunCompleted })

	conflicts := 0
	for _, e := range h.events(model.EvWorkspace) {
		if strings.Contains(e.Summary, "conflicts with") {
			conflicts++
		}
	}
	if conflicts != 1 {
		h.dumpEvents()
		t.Fatalf("conflict events: %d", conflicts)
	}
	for _, task := range h.implTasks() {
		if task.State != model.TaskCompleted {
			t.Errorf("#%d is %s", task.Seq, task.State)
		}
	}
	run, _ := h.st.GetRun(h.run.ID)
	b, err := os.ReadFile(filepath.Join(run.WorktreePath, "SHARED.md"))
	if err != nil || !strings.Contains(string(b), "Both parts, resolved.") || strings.Contains(string(b), "<<<<<<<") {
		t.Fatalf("SHARED.md on the run branch: %v %q", err, b)
	}
	if n := len(h.events(model.EvIntegrated)); n != 2 {
		t.Errorf("task.integrated events: %d", n)
	}
}

func TestOneDeveloperCannotSplitThePlan(t *testing.T) {
	h := start(t, mockTeam(t, "workflow:\n  approve_plan: false\n", map[string]string{"planner": "parts"}), "Add two files")
	h.waitFor("the plan refused", 30*time.Second, func() bool {
		for _, e := range h.events(model.EvTurnTool) {
			if strings.Contains(string(e.Payload), "cannot be split into parts") {
				return true
			}
		}
		return false
	})
}
