package config

import (
	"strings"
	"testing"
)

// Team files written with the old role names still load: planner and
// developer read as supervisor and worker, by name and by role.
func TestOldRoleNames(t *testing.T) {
	team, err := Parse([]byte(`schema_version: 1
agents:
  planner: { backend: claude-code }
  lead-2: { role: planner, backend: codex }
  developer: { backend: codex }
  builder: { role: developer, backend: codex }
  reviewer: { backend: gemini-cli }
automations:
  nightly: { task: tidy up, interval_minutes: 60, planner: lead-2 }
`), "x")
	if err != nil {
		t.Fatal(err)
	}
	for n, want := range map[string]string{"planner": RoleSupervisor, "lead-2": RoleSupervisor, "developer": RoleWorker, "builder": RoleWorker} {
		if got := team.Agents[n].Role; got != want {
			t.Errorf("%s: role %q, want %q", n, got, want)
		}
	}
	if got := team.AgentsByRole(RolePlanner); strings.Join(got, ",") != "planner,lead-2" {
		t.Errorf("supervisors by the old name: %v", got)
	}
	if team.Agents["developer"].Size != SizeLarge || team.Sources["agents.developer.size"] != "default" {
		t.Errorf("a worker is large unless set: %q (%s)", team.Agents["developer"].Size, team.Sources["agents.developer.size"])
	}
	if j := team.Automations["nightly"]; j.Lead() != "lead-2" {
		t.Errorf("job supervisor %q", j.Lead())
	}
	if !team.Workflow.Supervising() || team.Limits.MaxFollowupRounds != 2 {
		t.Errorf("supervisor check %v, follow-up rounds %v", team.Workflow.Supervising(), team.Limits.MaxFollowupRounds)
	}

	// A run pinned before the rename reads the new names, and its supervisor
	// does not start checking work it was not set up to check.
	snap := []byte(`{"schema_version":1,"agents":{"planner":{"role":"planner","backend":"mock"},"developer":{"role":"developer","backend":"mock"}},"agent_order":["planner","developer"],"workflow":{}}`)
	old, err := FromSnapshot(snap)
	if err != nil {
		t.Fatal(err)
	}
	if old.Agents["planner"].Role != RoleSupervisor || old.Agents["developer"].Role != RoleWorker || old.Workflow.Supervising() {
		t.Errorf("old snapshot: %+v %+v supervising=%v", old.Agents["planner"], old.Agents["developer"], old.Workflow.Supervising())
	}
}

// Supervisors lead groups of workers; workers with no supervisor are shared.
func TestSupervisorGroups(t *testing.T) {
	team, err := Parse([]byte(`schema_version: 1
agents:
  lead-web: { role: supervisor, backend: claude-code, model: opus }
  lead-api: { role: supervisor, backend: claude-code, model: opus }
  web-1: { role: worker, backend: claude-code, model: sonnet, supervisor: lead-web }
  web-2: { role: worker, backend: claude-code, model: haiku, size: small, supervisor: lead-web }
  api-1: { role: worker, backend: codex, supervisor: lead-api }
  helper: { role: worker, backend: claude-code, model: haiku, size: small }
  reviewer: { backend: claude-code }
`), "x")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(team.WorkersFor("lead-web"), ","); got != "web-1,web-2,helper" {
		t.Errorf("lead-web's workers: %s", got)
	}
	if got := strings.Join(team.WorkersFor("lead-api"), ","); got != "api-1,helper" {
		t.Errorf("lead-api's workers: %s", got)
	}
	if got := len(team.WorkersFor("")); got != 4 {
		t.Errorf("no supervisor: %d workers", got)
	}
	if team.WorkerSize("web-2") != SizeSmall || team.WorkerSize("web-1") != SizeLarge {
		t.Error("sizes")
	}
	if !team.Parallel() || team.Execution.MaxWritersPerRun != 4 {
		t.Errorf("parallel %v, writers %d", team.Parallel(), team.Execution.MaxWritersPerRun)
	}
	if out := team.Effective(); !strings.Contains(out, "agents.web-2.size") || !strings.Contains(out, "agents.web-2.supervisor") || !strings.Contains(out, "workflow.supervisor_check") {
		t.Errorf("effective view:\n%s", out)
	}
}

func TestSupervisorProblems(t *testing.T) {
	head := "schema_version: 1\nagents:\n  reviewer: { backend: claude-code }\n"
	for _, tc := range []struct{ agents, want string }{
		{"  supervisor: { backend: claude-code }\n  worker: { backend: codex, size: medium }\n", `agents.worker.size must be small or large (got "medium")`},
		{"  supervisor: { backend: claude-code, size: small }\n  worker: { backend: codex }\n", "agents.supervisor.size: only workers have a size"},
		{"  supervisor: { backend: claude-code }\n  worker: { backend: codex, supervisor: boss }\n", `agents.worker.supervisor: no agent named "boss"`},
		{"  supervisor: { backend: claude-code }\n  worker: { backend: codex, supervisor: reviewer }\n", `agents.worker.supervisor: "reviewer" is a reviewer, not a supervisor`},
		{"  supervisor: { backend: claude-code }\n  worker: { backend: codex }\n  scout: { role: researcher, backend: codex, supervisor: supervisor }\n", "agents.scout.supervisor: only workers belong to a supervisor's group"},
		// Every worker is in lead-a's group, so lead-b has nobody to assign to.
		{"  lead-a: { role: supervisor, backend: claude-code }\n  lead-b: { role: supervisor, backend: claude-code }\n  worker: { backend: codex, supervisor: lead-a }\n", "agents.lead-b: this supervisor has no workers"},
		{"  worker: { backend: codex }\n", "a supervisor agent is required"},
		{"  supervisor: { backend: claude-code }\n", "a worker agent is required"},
		{"  supervisor: { backend: claude-code }\n  worker: { backend: codex }\nlimits:\n  max_followup_rounds: -3\n", "limits.max_followup_rounds must be positive"},
		{"  supervisor: { backend: claude-code }\n  worker: { backend: codex }\nautomations:\n  j: { task: x, interval_minutes: 5, supervisor: supervisor, planner: worker }\n", "supervisor (\"supervisor\") and planner (\"worker\") name the same setting"},
	} {
		_, err := Parse([]byte(head+tc.agents), "x")
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: got %v, want %q", tc.agents, err, tc.want)
		}
	}
	// Follow-ups can be unlimited, and the check can be switched off.
	team, err := Parse([]byte(head+"  supervisor: { backend: claude-code }\n  worker: { backend: codex }\nworkflow:\n  supervisor_check: false\nlimits:\n  max_followup_rounds: unlimited\n"), "x")
	if err != nil {
		t.Fatal(err)
	}
	if team.Workflow.Supervising() || !team.Limits.MaxFollowupRounds.Unlimited() {
		t.Errorf("supervising %v, rounds %v", team.Workflow.Supervising(), team.Limits.MaxFollowupRounds)
	}
}
