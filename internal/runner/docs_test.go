package runner

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"crew/internal/coord"
	"crew/internal/docref"
	"crew/internal/model"
)

// Documents referenced with @path reach every agent: in full on its first
// turn for a task, then as a one-line entry, and always through
// read_document.
func TestDocumentsInPrompts(t *testing.T) {
	home := t.TempDir()
	repo := gitRepo(t)
	st, err := OpenStore(home)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	spec := "# Spec\n\nThe widget must be blue.\n" + strings.Repeat("filler line\n", 7000)
	created, err := CreateRun(context.Background(), st, home, CreateOptions{Repo: repo, Goal: "Build the widget from @docs/spec.md",
		Team: mockTeam(t, "", nil), Documents: []docref.Doc{{Name: "docs/spec.md", Ref: "docs/spec.md", Content: spec}}})
	if err != nil {
		t.Fatal(err)
	}
	r, err := Open(Options{Home: home, RunID: created.Run.ID})
	if err != nil {
		t.Fatal(err)
	}
	defer r.St.Close()
	ctx := context.Background()
	planner, _ := r.St.GetAgentByName(created.Run.ID, "planner")
	tasks, _ := r.St.ListTasks(created.Run.ID)
	task := tasks[0]

	ts := &coord.TurnStart{Turn: &model.Turn{ID: "turn-2"}, Agent: planner, Task: task, Purpose: "owner"}
	first := r.C.TurnPrompt(ctx, ts, created.Run.WorktreePath, false)
	if !strings.Contains(first, `<document name="docs/spec.md">`) || !strings.Contains(first, "The widget must be blue.") {
		t.Fatalf("first turn must include the document:\n%s", first)
	}
	if strings.Count(first, "filler line") >= 7000 || !strings.Contains(first, "read the rest with read_document") {
		t.Fatal("documents larger than the inline budget must be truncated with a pointer to read_document")
	}

	// After a completed turn in the same session the document is listed only.
	done := time.Now().UTC().Add(time.Second)
	if err := r.St.InsertTurn(&model.Turn{ID: "turn-1", RunID: created.Run.ID, AgentID: planner.ID, TaskID: task.ID, Purpose: "owner",
		Status: "completed", StartedAt: done}, "test"); err != nil {
		t.Fatal(err)
	}
	planner.SessionID = "session-1"
	later := r.C.TurnPrompt(ctx, ts, created.Run.WorktreePath, false)
	if strings.Contains(later, "<document") || !strings.Contains(later, "- docs/spec.md (") {
		t.Fatalf("later turns list the document by name:\n%s", later)
	}

	// A new session (for example after a reset) sees it in full again.
	planner.SessionID = ""
	if again := r.C.TurnPrompt(ctx, ts, created.Run.WorktreePath, false); !strings.Contains(again, "<document") {
		t.Fatal("a new session must see the document in full")
	}

	caller := coord.Caller{Agent: planner, TurnID: "turn-2", TaskID: task.ID}
	list := r.C.CallTool(ctx, caller, "read_document", json.RawMessage(`{}`))
	if list.IsError || !strings.Contains(list.Text, "docs/spec.md") {
		t.Fatalf("list: %+v", list)
	}
	page := r.C.CallTool(ctx, caller, "read_document", json.RawMessage(`{"name":"spec.md","offset":3,"limit":2}`))
	if page.IsError || !strings.Contains(page.Text, "lines 3-4 of") || !strings.Contains(page.Text, "The widget must be blue.") {
		t.Fatalf("page: %+v", page)
	}
	if miss := r.C.CallTool(ctx, caller, "read_document", json.RawMessage(`{"name":"nope.md"}`)); !miss.IsError || !strings.Contains(miss.Text, "docs/spec.md") {
		t.Fatalf("missing: %+v", miss)
	}

	// A message with a document attaches it to the recipient's task and shows
	// it in full on the next turn even though the agent has seen the task.
	dev, _ := r.St.GetAgentByName(created.Run.ID, "developer")
	m, err := r.C.HumanMessage("planner", task.ID, "Also follow @notes.md", "k1", docref.Doc{Name: "notes.md", Content: "Use rounded corners."})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Artifacts) != 1 || !strings.Contains(m.Body, "[attached: notes.md]") {
		t.Fatalf("message: %+v", m)
	}
	planner.SessionID = "session-1"
	ts.Pending = []*model.Message{m}
	withMsg := r.C.TurnPrompt(ctx, ts, created.Run.WorktreePath, false)
	if !strings.Contains(withMsg, `<document name="notes.md">`) || strings.Contains(withMsg, `<document name="docs/spec.md">`) {
		t.Fatalf("the message's document is shown in full, the old one by name:\n%s", withMsg)
	}
	_ = dev
}
