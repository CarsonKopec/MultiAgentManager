package runner

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"crew/internal/config"
	"crew/internal/model"
)

func researchTeam(t *testing.T, plannerScript string, researcher bool) *config.Team {
	t.Helper()
	y := "schema_version: 1\nagents:\n" +
		"  planner:\n    backend: mock\n    script: " + plannerScript + "\n"
	if researcher {
		y += "  researcher:\n    backend: mock\n"
	}
	y += "  developer:\n    backend: mock\n" +
		"  reviewer:\n    backend: mock\n" +
		"workflow:\n  approve_plan: false\n  apply: off\n" +
		"execution:\n  mode: local\n  command_timeout_seconds: 60\n"
	team, err := config.Parse([]byte(y), "test")
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	return team
}

// The planner asks the researcher before planning: its task waits, the
// researcher investigates read-only and saves its findings as a document
// for the whole team, and the planner is resumed with them.
func TestResearcherAnswersThePlanner(t *testing.T) {
	h := start(t, researchTeam(t, "research", true), "Add a file")
	h.waitFor("run completion", 90*time.Second, func() bool { return h.status() == model.RunCompleted })

	arts, _ := h.st.ListArtifacts(h.run.ID)
	var doc *model.Artifact
	for _, a := range arts {
		if a.Kind == "document" && strings.HasPrefix(a.Name, "research/") {
			doc = a
		}
	}
	if doc == nil {
		h.dumpEvents()
		t.Fatal("no research document")
	}
	if doc.Name != "research/1-where-the-change-belongs.md" || doc.TaskID != "" {
		t.Errorf("document %q on task %q", doc.Name, doc.TaskID)
	}
	b, _ := os.ReadFile(doc.Path)
	for _, want := range []string{"# Where the change belongs", "Researched by researcher for planner", "## Findings", "a new file at the root is safe"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("findings lack %q:\n%s", want, b)
		}
	}

	agents, _ := h.st.ListAgents(h.run.ID)
	ids := map[string]string{}
	for _, a := range agents {
		ids[a.ID] = a.Name
	}
	turns, _ := h.st.ListTurns(h.run.ID, "")
	planner, researcher := 0, 0
	for _, turn := range turns {
		switch ids[turn.AgentID] {
		case "planner":
			if turn.Purpose == "owner" {
				planner++
			}
		case "researcher":
			researcher++
			if turn.Purpose != "inbox" {
				t.Errorf("researcher turn %s has purpose %s", turn.ID, turn.Purpose)
			}
		}
	}
	// Planning before and after the research, then the check of the work.
	if planner != 3 || researcher != 1 {
		t.Errorf("planner owner turns %d, researcher turns %d", planner, researcher)
	}
	answered := false
	for _, e := range h.events(model.EvQuestionAnswered) {
		answered = answered || e.Actor == "researcher"
	}
	if !answered {
		t.Error("the researcher answered no question")
	}
	// The researcher only read.
	for _, e := range h.events(model.EvTurnTool) {
		p := string(e.Payload)
		if e.Actor == "researcher" && (strings.Contains(p, "write_file") || strings.Contains(p, "run_command")) {
			t.Errorf("the researcher edited or ran something: %s", p)
		}
	}
}

func TestNoResearcherHidesTheTool(t *testing.T) {
	h := start(t, researchTeam(t, "default", false), "Add a file")
	h.waitFor("run completion", 90*time.Second, func() bool { return h.status() == model.RunCompleted })
	planner, _ := h.st.GetAgentByName(h.run.ID, "planner")
	for _, d := range h.r.C.ToolsFor(context.Background(), planner, true) {
		if d.Name == "request_research" || d.Name == "submit_findings" {
			t.Errorf("planner is offered %s with no researcher on the team", d.Name)
		}
	}
	if !strings.Contains(h.r.C.SystemPrompt(planner, false), "Your job as supervisor") || strings.Contains(h.r.C.SystemPrompt(planner, false), "request_research") {
		t.Error("the planner's instructions mention research with no researcher")
	}
}

func TestResearcherTools(t *testing.T) {
	h := start(t, researchTeam(t, "default", true), "Add a file")
	h.waitFor("run completion", 90*time.Second, func() bool { return h.status() == model.RunCompleted })
	offered := func(name string) map[string]bool {
		a, _ := h.st.GetAgentByName(h.run.ID, name)
		m := map[string]bool{}
		for _, d := range h.r.C.ToolsFor(context.Background(), a, true) {
			m[d.Name] = true
		}
		return m
	}
	r := offered("researcher")
	for _, want := range []string{"submit_findings", "read_file", "search_files", "reply", "read_document"} {
		if !r[want] {
			t.Errorf("researcher lacks %s", want)
		}
	}
	for _, not := range []string{"write_file", "edit_file", "apply_patch", "run_command", "run_check", "submit_plan", "submit_review", "request_research"} {
		if r[not] {
			t.Errorf("researcher is offered %s", not)
		}
	}
	for _, who := range []string{"planner", "developer", "reviewer"} {
		m := offered(who)
		if !m["request_research"] || m["submit_findings"] {
			t.Errorf("%s: request_research %v, submit_findings %v", who, m["request_research"], m["submit_findings"])
		}
	}
	researcher, _ := h.st.GetAgentByName(h.run.ID, "researcher")
	if p := h.r.C.SystemPrompt(researcher, false); !strings.Contains(p, "Your job as researcher") {
		t.Error("no researcher instructions")
	}
}
