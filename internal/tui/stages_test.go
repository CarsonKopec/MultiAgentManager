package tui

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"crew/internal/coord"
	"crew/internal/model"
)

var ansi = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func plain(s string) string { return ansi.ReplaceAllString(s, "") }

func TestTasksSortByStage(t *testing.T) {
	ts := []*model.Task{
		{Seq: 4, Kind: model.KindReview}, {Seq: 5, Kind: model.KindGeneral}, {Seq: 2, Kind: model.KindImplement},
		{Seq: 1, Kind: model.KindPlan}, {Seq: 3, Kind: model.KindReview},
	}
	sortTasks(ts)
	var got []int
	for _, x := range ts {
		got = append(got, x.Seq)
	}
	if fmt.Sprint(got) != "[1 2 3 4 5]" {
		t.Fatalf("order %v", got)
	}
}

func TestPipeline(t *testing.T) {
	m := &Model{snap: &coord.Snapshot{Run: &model.Run{Status: model.RunRunning}, Tasks: []*model.Task{
		{Seq: 1, Kind: model.KindPlan, State: model.TaskCompleted},
		{Seq: 2, Kind: model.KindImplement, State: model.TaskRunning, Revision: 2},
		{Seq: 3, Kind: model.KindReview, State: model.TaskCompleted},
		{Seq: 4, Kind: model.KindReview, State: model.TaskChangesRequested},
	}}}
	got := plain(m.pipeline())
	for _, want := range []string{"✓ Plan ── ● Build rev 2 ── ◐ Review ×2 ── ○ Result"} {
		if !strings.Contains(got, want) {
			t.Errorf("pipeline %q lacks %q", got, want)
		}
	}
	m.snap.Run.Status = model.RunCompleted
	m.snap.Tasks = m.snap.Tasks[:1]
	if got := plain(m.pipeline()); !strings.Contains(got, "○ Build") || !strings.Contains(got, "✓ Result") {
		t.Errorf("pipeline %q", got)
	}
}

func TestPipelineShowsCI(t *testing.T) {
	ci := &model.CIStatus{PR: 7, State: model.CIRunning, Attempt: 2, Checks: []model.CICheck{
		{Name: "build", Workflow: "CI", Status: model.CICheckPassed, Required: true},
		{Name: "test", Workflow: "CI", Status: model.CICheckRunning, Required: true},
		{Name: "docs", Status: model.CICheckSkipped},
	}}
	m := &Model{snap: &coord.Snapshot{Run: &model.Run{Status: model.RunRunning}, CI: ci, Tasks: []*model.Task{
		{Seq: 1, Kind: model.KindPlan, State: model.TaskCompleted},
	}}}
	if got := plain(m.pipeline()); !strings.Contains(got, "○ Review ── ● CI 1/2 try 2 ── ○ Result") {
		t.Errorf("pipeline %q", got)
	}
	panel := plain(ciHeading(ci) + "\n" + strings.Join(m.ciLines(60), "\n"))
	for _, want := range []string{"CI · PR #7 · try 2", "● 1/2", "✓ CI / build", "◐ CI / test", "– docs"} {
		if !strings.Contains(panel, want) {
			t.Errorf("CI panel lacks %q:\n%s", want, panel)
		}
	}
	ci.State = model.CIFailed
	ci.Checks[1].Status, ci.Checks[1].Conclusion = model.CICheckFailed, "FAILURE"
	ci.CodeRabbit, ci.Comments = "reviewed", []model.Finding{{Text: "x"}}
	if got := plain(m.pipeline()); !strings.Contains(got, "✗ CI failed") {
		t.Errorf("pipeline %q", got)
	}
	panel = plain(strings.Join(m.ciLines(60), "\n"))
	if !strings.Contains(panel, "✗ CI / test failure") || !strings.Contains(panel, "CodeRabbit 1 comment(s)") {
		t.Errorf("CI panel:\n%s", panel)
	}
}

func TestToolCallsCollapse(t *testing.T) {
	at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	ev := func(seq int64, actor string, p model.TurnToolPayload) *model.Event {
		b, _ := json.Marshal(p)
		return &model.Event{Seq: seq, TaskID: "t1", Type: model.EvTurnTool, Actor: actor, Payload: b, CreatedAt: at}
	}
	text := func(seq int64, actor, s string) *model.Event {
		b, _ := json.Marshal(map[string]string{"text": s})
		return &model.Event{Seq: seq, TaskID: "t1", Type: model.EvTurnText, Actor: actor, Payload: b, CreatedAt: at}
	}
	m := &Model{snap: &coord.Snapshot{Tasks: []*model.Task{{ID: "t1", Seq: 1, Kind: model.KindImplement}}},
		timeline: map[string][]*model.Event{"t1": {
			text(1, "developer", "Looking around."),
			ev(2, "developer", model.TurnToolPayload{Name: "read_file", CallID: "a"}),
			ev(3, "developer", model.TurnToolPayload{Name: "read_file", CallID: "a", Status: "ok", Output: "x"}),
			ev(4, "developer", model.TurnToolPayload{Name: "read_file", CallID: "b"}),
			ev(5, "developer", model.TurnToolPayload{Name: "read_file", CallID: "b", Status: "ok", Output: "y"}),
			ev(6, "developer", model.TurnToolPayload{Name: "run_check", CallID: "c"}),
			ev(7, "developer", model.TurnToolPayload{Name: "run_check", CallID: "c", Status: "error", Output: "FAIL"}),
			ev(8, "developer", model.TurnToolPayload{Name: "github__create_issue", CallID: "d"}),
			text(9, "developer", "Done."),
		}}}
	got := plain(m.renderConversation(200))
	if !strings.Contains(got, "developer made 4 tool calls: read_file ×2, run_check (1 failed), github__create_issue (running)") {
		t.Fatalf("collapsed view:\n%s", got)
	}
	if strings.Contains(got, "◂") || strings.Count(got, "▸") != 1 {
		t.Fatalf("tool calls should be one line:\n%s", got)
	}
	m.expand = true
	got = plain(m.renderConversation(200))
	if strings.Count(got, "▸ read_file") != 2 || !strings.Contains(got, "◂ run_check error") {
		t.Fatalf("expanded view:\n%s", got)
	}
}
