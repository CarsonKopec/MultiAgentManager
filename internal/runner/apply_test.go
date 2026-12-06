package runner

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"crew/internal/coord"
	"crew/internal/model"
	"crew/internal/workspace"
)

func (h *harness) applyState() *coord.ApplyState {
	h.t.Helper()
	snap, err := coord.BuildSnapshot(&h.st.Q, h.run.ID)
	if err != nil {
		h.t.Fatal(err)
	}
	return snap.Apply
}

func (h *harness) hasEvent(typ string) bool {
	evs, _ := h.st.EventsAfter(h.run.ID, 0, "", 2000)
	for _, e := range evs {
		if e.Type == typ {
			return true
		}
	}
	return false
}

// applyOffline applies a finished run's work the way crew apply and the
// apps do when no runner serves the run.
func (h *harness) applyOffline() (*coord.ApplyState, error) {
	var st *coord.ApplyState
	err := Offline(h.home, h.run.ID, func(c *coord.Coordinator) error {
		var err error
		st, err = c.ApplyToRepo(context.Background(), model.HumanName)
		return err
	})
	return st, err
}

// With workflow.apply off, the work stays on the run's branch until the
// operator applies it.
func TestApplyOffWaitsForTheOperator(t *testing.T) {
	h := start(t, mockTeam(t, "workflow:\n  approve_plan: false\n  apply: off\n", nil), "Add a CREW_MOCK.md file")
	h.waitFor("run completion", 60*time.Second, func() bool { return h.status() == model.RunCompleted })
	h.stop()
	if _, err := os.Stat(filepath.Join(h.repo, "CREW_MOCK.md")); err == nil {
		t.Fatal("the work was applied although workflow.apply is off")
	}
	st := h.applyState()
	if st == nil || st.State != coord.ApplyReady || st.Branch != "main" {
		t.Fatalf("before applying: %+v", st)
	}

	got, err := h.applyOffline()
	if err != nil {
		t.Fatal(err)
	}
	if got.State != coord.ApplyApplied || got.Branch != "main" || !got.FastForward {
		t.Fatalf("applied: %+v", got)
	}
	if _, err := os.Stat(filepath.Join(h.repo, "CREW_MOCK.md")); err != nil {
		t.Fatal("the work is not in the operator's folder")
	}
	if st := h.applyState(); st == nil || st.State != coord.ApplyApplied || st.Actor != model.HumanName {
		t.Fatalf("after applying: %+v", st)
	}
	if !h.hasEvent(model.EvApplied) {
		t.Error("no run.applied event")
	}
	// Applying twice changes nothing.
	if _, err := h.applyOffline(); err != nil {
		t.Fatalf("second apply: %v", err)
	}
}

// A file in the operator's folder that the work would overwrite stops the
// merge: the run still completes, the file is untouched, and the run page
// says why. Once the file is out of the way, Apply works.
func TestApplyStopsForTheOperatorsFiles(t *testing.T) {
	h := start(t, mockTeam(t, "workflow:\n  approve_plan: false\n", nil), "Add a CREW_MOCK.md file")
	mine := filepath.Join(h.repo, "CREW_MOCK.md")
	if err := os.WriteFile(mine, []byte("the operator's own notes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.waitFor("run completion", 60*time.Second, func() bool { return h.status() == model.RunCompleted })
	h.waitFor("the failed apply", 30*time.Second, func() bool { return h.hasEvent(model.EvApplyFailed) })
	h.stop()
	if b, _ := os.ReadFile(mine); string(b) != "the operator's own notes\n" {
		t.Fatalf("the operator's file was changed: %q", b)
	}
	st := h.applyState()
	if st == nil || st.State != coord.ApplyFailed || st.Reason != workspace.ApplyLocalChanges || !slices.Contains(st.Files, "CREW_MOCK.md") {
		t.Fatalf("apply state: %+v", st)
	}
	if !strings.Contains(st.Message, "not committed") {
		t.Errorf("message: %q", st.Message)
	}

	if err := os.Remove(mine); err != nil {
		t.Fatal(err)
	}
	if _, err := h.applyOffline(); err != nil {
		t.Fatal(err)
	}
	if st := h.applyState(); st == nil || st.State != coord.ApplyApplied {
		t.Fatalf("after moving the file: %+v", st)
	}
}

// A report changes no files, so there is nothing to apply.
func TestNothingToApplyForAnAnswer(t *testing.T) {
	h := start(t, mockTeam(t, "", map[string]string{"planner": "answer"}), "What does this repository do?")
	h.waitFor("run completion", 60*time.Second, func() bool { return h.status() == model.RunCompleted })
	h.stop()
	if st := h.applyState(); st != nil {
		t.Fatalf("apply state for an answer: %+v", st)
	}
	if _, err := h.applyOffline(); err != coord.ErrNothingToApply {
		t.Fatalf("applying an answer: %v", err)
	}
	if h.hasEvent(model.EvApplied) || h.hasEvent(model.EvApplyFailed) {
		t.Error("an answer run tried to apply")
	}
}
