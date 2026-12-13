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

func parseTeam(t *testing.T, y string) *config.Team {
	t.Helper()
	team, err := config.Parse([]byte("schema_version: 1\n"+y+"execution:\n  mode: local\n  command_timeout_seconds: 60\n"), "test")
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	return team
}

func (h *harness) kindTasks(kind model.TaskKind) []*model.Task {
	tasks, _ := h.st.ListTasks(h.run.ID)
	var out []*model.Task
	for _, x := range tasks {
		if x.Kind == kind {
			out = append(out, x)
		}
	}
	return out
}

func (h *harness) agentName(id string) string {
	if a, err := h.st.GetAgent(id); err == nil {
		return a.Name
	}
	return id
}

// The supervisor gives the core part to a large worker and the contained
// part to the small worker. The small worker gets stuck and reports a
// blocker; the part moves to the large worker, who finishes it. Once both
// parts are merged the supervisor checks the combined work and accepts it.
func TestSmallWorkerHandsUpAStuckPart(t *testing.T) {
	team := parseTeam(t, "agents:\n"+
		"  supervisor:\n    backend: mock\n    script: sized\n"+
		"  builder:\n    role: worker\n    backend: mock\n"+
		"  helper:\n    role: worker\n    backend: mock\n    size: small\n    script: stuck\n"+
		"  reviewer:\n    backend: mock\n"+
		"workflow:\n  approve_plan: false\n")
	h := start(t, team, "Add two files")
	h.waitFor("run completion", 120*time.Second, func() bool { return h.status() == model.RunCompleted })

	impl := h.implTasks()
	if len(impl) != 2 {
		h.dumpEvents()
		t.Fatalf("implementation tasks: %d", len(impl))
	}
	for _, task := range impl {
		if task.State != model.TaskCompleted || h.agentName(task.OwnerAgentID) != "builder" {
			t.Errorf("%q: %s, owner %s", task.Title, task.State, h.agentName(task.OwnerAgentID))
		}
	}
	moved := 0
	for _, e := range h.events(model.EvTaskAssigned) {
		if strings.Contains(e.Summary, "moved from helper to builder") {
			moved++
		}
	}
	if moved != 1 {
		h.dumpEvents()
		t.Errorf("hand-ups: %d", moved)
	}
	checks := h.kindTasks(model.KindCheck)
	if len(checks) != 1 || checks[0].State != model.TaskCompleted || h.agentName(checks[0].OwnerAgentID) != "supervisor" {
		h.dumpEvents()
		t.Fatalf("checks: %+v", checks)
	}
	run, _ := h.st.GetRun(h.run.ID)
	for _, f := range []string{"PART_1.md", "PART_2.md"} {
		if _, err := os.Stat(filepath.Join(run.WorktreePath, f)); err != nil {
			t.Errorf("%s is not in the run branch: %v", f, err)
		}
	}
}

// A team file with the old names (planner, developer) still runs, with the
// agents read as supervisor and worker. The supervisor's check finds
// something missing and sends a follow-up part; the follow-up is built,
// reviewed and merged, and the second check accepts the work.
func TestSupervisorCheckSendsAFollowup(t *testing.T) {
	team := parseTeam(t, "agents:\n"+
		"  planner:\n    backend: mock\n    script: followup\n"+
		"  developer:\n    backend: mock\n"+
		"  reviewer:\n    backend: mock\n"+
		"workflow:\n  approve_plan: false\n")
	for n, role := range map[string]string{"planner": config.RoleSupervisor, "developer": config.RoleWorker} {
		if got := team.Agents[n].Role; got != role {
			t.Errorf("%s reads as %s", n, got)
		}
	}
	h := start(t, team, "Write the mock file")
	h.waitFor("run completion", 120*time.Second, func() bool { return h.status() == model.RunCompleted })

	checks := h.kindTasks(model.KindCheck)
	if len(checks) != 2 {
		h.dumpEvents()
		t.Fatalf("checks: %d", len(checks))
	}
	for _, c := range checks {
		if c.State != model.TaskCompleted {
			t.Errorf("check #%d: %s", c.Seq, c.State)
		}
	}
	var followup *model.Task
	for _, task := range h.implTasks() {
		if strings.HasSuffix(task.Title, "(follow-up)") {
			followup = task
		}
	}
	if followup == nil || followup.State != model.TaskCompleted || followup.ParentID != checks[0].ID {
		h.dumpEvents()
		t.Fatalf("follow-up: %+v", followup)
	}
	run, _ := h.st.GetRun(h.run.ID)
	for _, f := range []string{"CREW_MOCK.md", "FOLLOWUP.md"} {
		if _, err := os.Stat(filepath.Join(run.WorktreePath, f)); err != nil {
			t.Errorf("%s is not in the run branch: %v", f, err)
		}
	}
}

// With two supervisors that each have their own worker, the parts of a plan
// go only to the workers in the planning supervisor's group.
func TestSupervisorGroupsKeepTheirWorkers(t *testing.T) {
	team := parseTeam(t, "agents:\n"+
		"  lead-a:\n    role: supervisor\n    backend: mock\n    script: parts\n"+
		"  lead-b:\n    role: supervisor\n    backend: mock\n    script: parts\n"+
		"  worker-a:\n    role: worker\n    backend: mock\n    supervisor: lead-a\n"+
		"  worker-b:\n    role: worker\n    backend: mock\n    supervisor: lead-b\n"+
		"  reviewer:\n    backend: mock\n"+
		"workflow:\n  approve_plan: false\n  supervisor_check: false\n")
	h := start(t, team, "Add two files")
	h.waitFor("run completion", 120*time.Second, func() bool { return h.status() == model.RunCompleted })

	plans := h.kindTasks(model.KindPlan)
	if len(plans) != 1 {
		t.Fatalf("plans: %d", len(plans))
	}
	lead := h.agentName(plans[0].OwnerAgentID)
	want := map[string]string{"lead-a": "worker-a", "lead-b": "worker-b"}[lead]
	impl := h.implTasks()
	if want == "" || len(impl) != 2 {
		t.Fatalf("plan by %s, %d parts", lead, len(impl))
	}
	for _, task := range impl {
		if got := h.agentName(task.OwnerAgentID); got != want {
			t.Errorf("%q went to %s, not %s in %s's group", task.Title, got, want, lead)
		}
	}
	if n := len(h.kindTasks(model.KindCheck)); n != 0 {
		t.Errorf("checks with supervisor_check off: %d", n)
	}
}
