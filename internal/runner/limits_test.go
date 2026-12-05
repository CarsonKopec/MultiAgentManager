package runner

import (
	"strings"
	"testing"
	"time"

	"crew/internal/model"
)

// A task stopped at the review revision limit says how to continue, and
// extending the revisions sends it back to its developer.
func TestExtendRevisionsRequeuesBlockedTask(t *testing.T) {
	team := mockTeam(t, "workflow:\n  approve_plan: false\nlimits:\n  max_review_revisions: 1\n", map[string]string{"reviewer": "changes-once"})
	h := start(t, team, "Write the mock file")
	var reason string
	h.waitFor("blocked implementation", 60*time.Second, func() bool {
		tasks, _ := h.st.ListTasks(h.run.ID)
		for _, task := range tasks {
			if task.Kind == model.KindImplement && task.State == model.TaskBlocked {
				reason = task.StateReason
				return true
			}
		}
		return false
	})
	if want := "crew extend " + h.run.ID + " --revisions"; !strings.Contains(reason, want) {
		t.Fatalf("block reason %q should say %q", reason, want)
	}
	if err := h.r.C.ExtendLimits(0, 0, 1, 0, "human"); err != nil {
		t.Fatal(err)
	}
	h.waitFor("run completion after extending", 60*time.Second, func() bool { return h.status() == model.RunCompleted })
}

// A report gets more review rounds than a code change: one stuck at the
// code limit still completes.
func TestReportsGetMoreReviewRounds(t *testing.T) {
	team := mockTeam(t, "workflow:\n  approve_plan: false\nlimits:\n  max_review_revisions: 1\n", map[string]string{"developer": "report", "reviewer": "changes-once"})
	h := start(t, team, "How could this repository be improved?")
	h.waitFor("run completion", 60*time.Second, func() bool { return h.status() == model.RunCompleted || h.status() == model.RunBlocked })
	if s := h.status(); s != model.RunCompleted {
		h.dumpEvents()
		t.Fatalf("run %s: the report stopped at the code review limit", s)
	}
}

// The cost limit can be extended like the others, but only when the run
// has one.
func TestExtendCost(t *testing.T) {
	h := start(t, mockTeam(t, "limits:\n  max_cost_usd: 1.5\n", nil), "Write the mock file")
	if err := h.r.C.ExtendLimits(0, 0, 0, 2, "human"); err != nil {
		t.Fatal(err)
	}
	if got := h.r.C.Cfg.Limits.MaxCostUSD; got != 3.5 {
		t.Fatalf("cost limit %v, want 3.5", got)
	}
	run, _ := h.st.GetRun(h.run.ID)
	if !strings.Contains(string(run.ConfigJSON), `"max_cost_usd":3.5`) {
		t.Errorf("the pinned configuration was not updated")
	}
	if err := h.r.C.ExtendLimits(0, 0, 0, -1, "human"); err == nil {
		t.Error("a negative extension was accepted")
	}
	n := start(t, mockTeam(t, "", nil), "Write the mock file")
	if err := n.r.C.ExtendLimits(0, 0, 0, 5, "human"); err == nil || !strings.Contains(err.Error(), "no cost limit") {
		t.Fatalf("extending a missing cost limit: %v", err)
	}
}

// While the run waits on the operator its clock stops, so waiting does not
// use up limits.max_run_minutes.
func TestWaitingForApprovalStopsTheClock(t *testing.T) {
	h := start(t, mockTeam(t, "", nil), "Write the mock file")
	h.waitFor("plan approval and waiting clock", 30*time.Second, func() bool {
		run, _ := h.st.GetRun(h.run.ID)
		return h.pendingApproval(model.ApprovePlan) != nil && run.WaitingAt != nil
	})
	run, _ := h.st.GetRun(h.run.ID)
	before := run.Elapsed(time.Now())
	time.Sleep(1500 * time.Millisecond)
	run, _ = h.st.GetRun(h.run.ID)
	if d := run.Elapsed(time.Now()) - before; d > 300*time.Millisecond {
		t.Fatalf("elapsed grew by %v while waiting for approval", d)
	}
	if err := h.r.C.DecideApproval(h.pendingApproval(model.ApprovePlan).ID, true, "", "", "human"); err != nil {
		t.Fatal(err)
	}
	h.waitFor("run completion", 60*time.Second, func() bool { return h.status() == model.RunCompleted })
	run, _ = h.st.GetRun(h.run.ID)
	if run.WaitingMillis < 1000 {
		t.Fatalf("waiting time %dms should include the wait for approval", run.WaitingMillis)
	}
}

// The run's clock stops when its runner does: time with no runner does not
// count toward the run's time limit. The next runner restarts the clock
// once it has work.
func TestClockStopsWithTheRunner(t *testing.T) {
	team := mockTeam(t, "workflow:\n  approve_plan: false\n", map[string]string{"developer": "slow"})
	h := start(t, team, "Write the mock file")
	h.waitFor("developer working", 30*time.Second, func() bool {
		tasks, _ := h.st.ListTasks(h.run.ID)
		for _, task := range tasks {
			if task.Kind == model.KindImplement && task.State == model.TaskRunning {
				r, _ := h.st.GetRun(h.run.ID)
				return r.WaitingAt == nil
			}
		}
		return false
	})
	h.stop()
	r, _ := h.st.GetRun(h.run.ID)
	if r.WaitingAt == nil {
		t.Fatal("the clock kept running after the runner stopped")
	}
	before := r.Elapsed(time.Now())
	time.Sleep(2 * time.Second)
	r, _ = h.st.GetRun(h.run.ID)
	if after := r.Elapsed(time.Now()); after-before > 500*time.Millisecond {
		t.Fatalf("elapsed went from %v to %v with no runner", before, after)
	}

	h.startRunner()
	h.waitFor("clock running again", 30*time.Second, func() bool {
		r, _ := h.st.GetRun(h.run.ID)
		return r.WaitingAt == nil
	})
	r, _ = h.st.GetRun(h.run.ID)
	if r.WaitingMillis < 2000 {
		t.Fatalf("waiting time %dms should include the 2s without a runner", r.WaitingMillis)
	}
}
