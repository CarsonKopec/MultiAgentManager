package runner

import (
	"strings"
	"testing"
	"time"

	"crew/internal/config"
	"crew/internal/model"
)

func panelTeam(t *testing.T, quorum string) *config.Team {
	t.Helper()
	y := `schema_version: 1
agents:
  planner: {backend: mock}
  developer: {backend: mock}
  reviewer: {backend: mock, script: changes-once}
  reviewer-2: {role: reviewer, backend: mock}
workflow:
  approve_plan: false
  review_quorum: ` + quorum + `
execution: {mode: local}
`
	team, err := config.Parse([]byte(y), "panel")
	if err != nil {
		t.Fatal(err)
	}
	return team
}

// With quorum "all", one rejection sends merged findings back; the next
// revision needs every reviewer's approval again.
func TestReviewPanelAll(t *testing.T) {
	h := start(t, panelTeam(t, "all"), "Write the mock file")
	h.waitFor("run completion", 90*time.Second, func() bool { return h.status() == model.RunCompleted })
	reviews, _ := h.st.ListReviews(h.run.ID)
	if len(reviews) != 4 {
		t.Fatalf("expected 2 reviewers x 2 revisions = 4 reviews, got %d", len(reviews))
	}
	byRev := map[string]map[string]string{}
	for _, r := range reviews {
		if byRev[r.Revision] == nil {
			byRev[r.Revision] = map[string]string{}
		}
		byRev[r.Revision][r.Reviewer] = r.Verdict
	}
	if len(byRev) != 2 {
		t.Fatalf("expected two revisions, got %v", byRev)
	}
	for rev, v := range byRev {
		if len(v) != 2 {
			t.Fatalf("revision %s was not reviewed by both panel members: %v", rev, v)
		}
	}
	tasks, _ := h.st.ListTasks(h.run.ID)
	reviewTasks := 0
	for _, task := range tasks {
		if task.Kind == model.KindReview {
			reviewTasks++
			if !strings.Contains(task.Title, "(reviewer") {
				t.Errorf("panel review task title should name its reviewer: %q", task.Title)
			}
		}
	}
	if reviewTasks != 4 {
		t.Fatalf("expected 4 review tasks, got %d", reviewTasks)
	}
	msgs, _ := h.st.ListRunMessages(h.run.ID)
	merged := false
	for _, m := range msgs {
		if m.Recipient == "developer" && strings.Contains(m.Body, "by the review panel: 1 of 2 approved, quorum all") &&
			strings.Contains(m.Body, "From reviewer (changes_requested)") {
			merged = true
		}
	}
	if !merged {
		t.Fatal("the developer did not receive the panel's merged findings")
	}
}

// With quorum "any", one approval completes the change in a single round.
func TestReviewPanelAny(t *testing.T) {
	h := start(t, panelTeam(t, "any"), "Write the mock file")
	h.waitFor("run completion", 90*time.Second, func() bool { return h.status() == model.RunCompleted })
	reviews, _ := h.st.ListReviews(h.run.ID)
	if len(reviews) != 2 {
		t.Fatalf("quorum any should finish after one panel round (2 reviews), got %d", len(reviews))
	}
}
