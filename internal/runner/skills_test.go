package runner

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"crew/internal/config"
	"crew/internal/coord"
	"crew/internal/model"
)

// The skills of a plugin the team enables are attached to each run and
// reach only the kinds of agent the plugin names: in full on a first turn,
// and through read_document.
func TestPluginSkillsInPrompts(t *testing.T) {
	home := t.TempDir()
	repo := gitRepo(t)
	st, err := OpenStore(home)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	team := mockTeam(t, "", nil)
	team.Skills = []*config.Skill{
		{Name: "kds-studio/skills/video/SKILL.md", Plugin: "kds-studio", Agents: []string{"worker"}, Content: "# Video production\n\nCall studio_get_project before you change a storyboard.\n"},
		{Name: "kds-studio/skills/video/references/animation-api.md", Plugin: "kds-studio", Agents: []string{"worker"}, Resource: true, Content: "# Animation API\n\nmove_to(x, y) moves a sprite.\n"},
		{Name: "kds-studio/skills/review/SKILL.md", Plugin: "kds-studio", Agents: []string{"reviewer"}, Content: "# Reviewing videos\n\nWatch the whole render.\n"},
	}
	ctx := context.Background()
	created, err := CreateRun(ctx, st, home, CreateOptions{Repo: repo, Goal: "Make the explainer video", Team: team})
	if err != nil {
		t.Fatal(err)
	}
	evs, _ := st.EventsAfter(created.Run.ID, 0, "", 200)
	attached := 0
	for _, e := range evs {
		if e.Type == model.EvDocument && strings.Contains(e.Summary, "from the kds-studio plugin attached for worker") && strings.Contains(e.Summary, "with 1 file it refers to") {
			attached++
		}
	}
	if attached != 1 {
		t.Errorf("want one event for the worker's skill, got %d", attached)
	}

	r, err := Open(Options{Home: home, RunID: created.Run.ID})
	if err != nil {
		t.Fatal(err)
	}
	defer r.St.Close()
	tasks, _ := r.St.ListTasks(created.Run.ID)
	task := tasks[0]
	dev, _ := r.St.GetAgentByName(created.Run.ID, "developer")
	planner, _ := r.St.GetAgentByName(created.Run.ID, "planner")

	prompt := r.C.TurnPrompt(ctx, &coord.TurnStart{Turn: &model.Turn{ID: "turn-1"}, Agent: dev, Task: task, Purpose: "owner"}, created.Run.WorktreePath, false)
	for _, want := range []string{
		"Skills from the plugins the team enabled (kds-studio)",
		"### Skill kds-studio/skills/video/SKILL.md",
		"Call studio_get_project before you change a storyboard.",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the worker's prompt lacks %q", want)
		}
	}
	if strings.Contains(prompt, "Watch the whole render.") {
		t.Error("the worker must not get the reviewer's skill")
	}
	// A file that comes with the skill is listed, not shown.
	if !strings.Contains(prompt, "Files that come with the skills") || !strings.Contains(prompt, "- kds-studio/skills/video/references/animation-api.md (") || strings.Contains(prompt, "move_to(x, y)") {
		t.Errorf("the skill's files must be listed by name only:\n%s", prompt)
	}
	if p := r.C.TurnPrompt(ctx, &coord.TurnStart{Turn: &model.Turn{ID: "turn-2"}, Agent: planner, Task: task, Purpose: "owner"}, created.Run.WorktreePath, false); strings.Contains(p, "kds-studio/skills") {
		t.Error("the planner gets neither skill")
	}

	list := r.C.CallTool(ctx, coord.Caller{Agent: dev, TurnID: "turn-1", TaskID: task.ID}, "read_document", json.RawMessage(`{}`))
	if list.IsError || !strings.Contains(list.Text, "kds-studio/skills/video/SKILL.md") || strings.Contains(list.Text, "review/SKILL.md") {
		t.Fatalf("worker's list: %+v", list)
	}
	page := r.C.CallTool(ctx, coord.Caller{Agent: dev, TurnID: "turn-1", TaskID: task.ID}, "read_document", json.RawMessage(`{"name":"kds-studio/skills/video/SKILL.md"}`))
	if page.IsError || !strings.Contains(page.Text, "studio_get_project") {
		t.Fatalf("worker's read: %+v", page)
	}
	// The path the skill gives, relative to its folder, finds the file.
	ref := r.C.CallTool(ctx, coord.Caller{Agent: dev, TurnID: "turn-1", TaskID: task.ID}, "read_document", json.RawMessage(`{"name":"references/animation-api.md"}`))
	if ref.IsError || !strings.Contains(ref.Text, "move_to(x, y)") {
		t.Fatalf("worker's read of a skill file: %+v", ref)
	}
	if miss := r.C.CallTool(ctx, coord.Caller{Agent: planner, TurnID: "turn-2", TaskID: task.ID}, "read_document", json.RawMessage(`{"name":"kds-studio/skills/video/SKILL.md"}`)); !miss.IsError {
		t.Fatalf("the planner must not read the worker's skill: %+v", miss)
	}
}
