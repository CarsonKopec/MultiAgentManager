package runner

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"crew/internal/model"
)

// answerTask returns the run's answer task, or nil.
func (h *harness) answerTask() *model.Task {
	tasks, _ := h.st.ListTasks(h.run.ID)
	for _, task := range tasks {
		if task.Kind == model.KindImplement && strings.HasPrefix(task.Title, "Answer: ") {
			return task
		}
	}
	return nil
}

// lastReport returns the text of the newest report saved for a revision.
func (h *harness) lastReport(rev string) string {
	arts, _ := h.st.ListArtifacts(h.run.ID)
	text := ""
	for _, a := range arts {
		if a.Kind == "report" && a.Revision == rev {
			b, _ := os.ReadFile(a.Path)
			text = string(b)
		}
	}
	return text
}

// A question takes the short path: the planner answers it, a reviewer
// checks it once, and the run completes without plan approval, a developer
// turn or publication.
func TestQuestionIsAnsweredDirectly(t *testing.T) {
	team := mockTeam(t, "workflow:\n  draft_pull_request: true\n", map[string]string{"planner": "answer"})
	h := start(t, team, "How could this repository be improved?")
	h.waitFor("run completion", 60*time.Second, func() bool { return h.status() == model.RunCompleted })
	run, _ := h.st.GetRun(h.run.ID)
	if !strings.Contains(run.StatusReason, "report") {
		t.Fatalf("status reason %q", run.StatusReason)
	}
	aps, _ := h.st.ListApprovals(h.run.ID, false)
	for _, a := range aps {
		t.Errorf("unexpected %s approval: %s", a.Kind, a.Action)
	}
	dev, _ := h.st.GetAgentByName(h.run.ID, "developer")
	turns, _ := h.st.ListTurns(h.run.ID, "")
	for _, tn := range turns {
		if tn.AgentID == dev.ID {
			t.Errorf("the developer ran a turn (%s)", tn.Purpose)
		}
	}
	plans, _ := h.st.ListPlans(h.run.ID)
	if len(plans) != 0 {
		t.Errorf("%d plan(s) were written", len(plans))
	}
	ans := h.answerTask()
	if ans == nil || ans.State != model.TaskCompleted || ans.ReviewedCommit == "" {
		h.dumpEvents()
		t.Fatalf("answer task: %+v", ans)
	}
	planner, _ := h.st.GetAgentByName(h.run.ID, "planner")
	if ans.OwnerAgentID != planner.ID {
		t.Errorf("the answer belongs to %s, not the planner", ans.OwnerAgentID)
	}
	text := h.lastReport(ans.ReviewedCommit)
	if !strings.Contains(text, "Nothing needs to change") {
		t.Fatalf("answer not stored: %q", text)
	}
	if strings.Contains(text, "Reviewer notes") {
		t.Errorf("an approval without findings added notes:\n%s", text)
	}
	diff, _ := exec.Command("git", "-C", run.WorktreePath, "diff", "--stat", run.BaseCommit, "HEAD").Output()
	if strings.TrimSpace(string(diff)) != "" {
		t.Fatalf("an answer must not change files: %s", diff)
	}
}

// Review findings on an answer become notes on it instead of a revision
// round, so a question cannot get stuck at the revision limit.
func TestReviewFindingsBecomeNotesOnTheAnswer(t *testing.T) {
	team := mockTeam(t, "limits:\n  max_review_revisions: 1\n", map[string]string{"planner": "answer", "reviewer": "changes-once"})
	h := start(t, team, "What does this repository do?")
	h.waitFor("run completion", 60*time.Second, func() bool { return h.status() == model.RunCompleted })
	ans := h.answerTask()
	if ans == nil || ans.State != model.TaskCompleted {
		h.dumpEvents()
		t.Fatalf("answer task: %+v", ans)
	}
	if ans.Revision != 1 {
		t.Errorf("answer revision %d, want 1 (no revision round)", ans.Revision)
	}
	if !strings.Contains(ans.StateReason, "notes") {
		t.Errorf("answer completed with %q", ans.StateReason)
	}
	reviews, _ := h.st.ListReviews(h.run.ID)
	if len(reviews) != 1 {
		t.Errorf("%d reviews, want 1", len(reviews))
	}
	text := h.lastReport(ans.ReviewedCommit)
	for _, want := range []string{"Nothing needs to change", "## Reviewer notes", "reviewer** (asked for changes)", "Mention the revision in the heading area."} {
		if !strings.Contains(text, want) {
			t.Errorf("annotated answer lacks %q:\n%s", want, text)
		}
	}
}

// With workflow.answer_questions off, the planner is not offered
// submit_answer and its prompt asks for a plan.
func TestAnsweringQuestionsCanBeTurnedOff(t *testing.T) {
	h := start(t, mockTeam(t, "workflow:\n  answer_questions: false\n", nil), "How could this repository be improved?")
	planner, _ := h.st.GetAgentByName(h.run.ID, "planner")
	for _, d := range h.r.C.ToolsFor(context.Background(), planner, true) {
		if d.Name == "submit_answer" {
			t.Error("submit_answer is offered")
		}
	}
	if p := h.r.C.SystemPrompt(planner, false); strings.Contains(p, "submit_answer") || !strings.Contains(p, "plan a report") {
		t.Errorf("planner prompt:\n%s", p)
	}
	h.waitFor("plan approval", 30*time.Second, func() bool { return h.pendingApproval(model.ApprovePlan) != nil })
}
