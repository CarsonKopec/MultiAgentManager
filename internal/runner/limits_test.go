package runner

import (
	"strings"
	"testing"
	"time"

	"crew/internal/config"
	"crew/internal/coord"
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
	if err := h.r.C.ExtendLimits(0, 0, 0, -2, "human"); err == nil {
		t.Error("a negative extension was accepted")
	}
	// NoLimit (-1) switches the cost limit off.
	if err := h.r.C.ExtendLimits(0, 0, 0, -1, "human"); err != nil {
		t.Fatal(err)
	}
	if got := h.r.C.Cfg.Limits.MaxCostUSD; got != 0 {
		t.Fatalf("cost limit %v after removing it", got)
	}
	n := start(t, mockTeam(t, "", nil), "Write the mock file")
	if err := n.r.C.ExtendLimits(0, 0, 0, 5, "human"); err == nil || !strings.Contains(err.Error(), "no cost limit") {
		t.Fatalf("extending a missing cost limit: %v", err)
	}
}

// A run stopped by its turn limit carries on once the limit is switched
// off, and from then on nothing about turns stops it.
func TestRemovingTheTurnLimitResumesTheRun(t *testing.T) {
	h := start(t, mockTeam(t, "workflow:\n  approve_plan: false\nlimits:\n  max_total_turns: 1\n", nil), "Write the mock file")
	h.waitFor("turn limit", 60*time.Second, func() bool { return h.status() == model.RunBlocked })
	if run, _ := h.st.GetRun(h.run.ID); !strings.Contains(run.StatusReason, "turn limit") {
		t.Fatalf("blocked for %q, want the turn limit", run.StatusReason)
	}
	if err := h.r.C.ExtendLimits(int(config.NoLimit), 0, 0, 0, "human"); err != nil {
		t.Fatal(err)
	}
	if !h.r.C.Cfg.Limits.MaxTotalTurns.Unlimited() {
		t.Fatalf("max_total_turns %v", h.r.C.Cfg.Limits.MaxTotalTurns)
	}
	h.waitFor("run completion without a turn limit", 60*time.Second, func() bool { return h.status() == model.RunCompleted })
	run, _ := h.st.GetRun(h.run.ID)
	if !strings.Contains(string(run.ConfigJSON), `"max_total_turns":-1`) {
		t.Errorf("the pinned configuration still has a turn limit")
	}
	var lifted bool
	evs, _ := h.st.EventsAfter(h.run.ID, 0, "", 2000)
	for _, e := range evs {
		lifted = lifted || (e.Type == model.EvLimit && strings.Contains(e.Summary, "no turn limit"))
	}
	if !lifted {
		t.Error("removing the limit was not recorded")
	}
	// Extending a limit that is already off changes nothing.
	if err := h.r.C.ExtendLimits(20, 0, 0, 0, "human"); err != nil || !h.r.C.Cfg.Limits.MaxTotalTurns.Unlimited() {
		t.Fatalf("extending an unlimited limit: %v, now %v", err, h.r.C.Cfg.Limits.MaxTotalTurns)
	}
}

// With every limit off a run works normally, and a question to the human
// has no deadline: it waits until it is answered.
func TestUnlimitedRun(t *testing.T) {
	extra := "workflow:\n  approve_plan: false\nlimits:\n  max_total_turns: unlimited\n  max_run_minutes: unlimited\n  max_review_revisions: unlimited\n" +
		"  question_timeout_minutes: unlimited\n  max_turn_minutes: unlimited\n  max_steps_per_turn: unlimited\n  max_idle_turns: unlimited\n"
	h := start(t, mockTeam(t, extra, map[string]string{"developer": "ask-human", "reviewer": "changes-once"}), "Write the mock file")
	var q *model.Question
	h.waitFor("developer question", 30*time.Second, func() bool {
		qs, _ := h.st.ListQuestions(h.run.ID, true)
		for _, x := range qs {
			if x.Addressee == model.HumanName {
				q = x
				return true
			}
		}
		return false
	})
	if q.Deadline != nil {
		t.Errorf("a question with no timeout has a deadline: %v", q.Deadline)
	}
	if _, err := h.r.C.Reply(model.HumanName, q.ID, "Crew Heading", "reply-1"); err != nil {
		t.Fatal(err)
	}
	h.waitFor("run completion", 60*time.Second, func() bool { return h.status() == model.RunCompleted })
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

// limitEvents returns the run's agent.limited events.
func (h *harness) limitEvents() []*model.Event {
	evs, _ := h.st.EventsAfter(h.run.ID, 0, "", 2000)
	var out []*model.Event
	for _, e := range evs {
		if e.Type == model.EvAgentLimited {
			out = append(out, e)
		}
	}
	return out
}

// An agent refused for a usage limit waits until the limit resets and then
// continues: the task never blocks and the refused turn is not counted.
func TestUsageLimitWaitsForTheReset(t *testing.T) {
	team := mockTeam(t, "workflow:\n  approve_plan: false\n", map[string]string{"developer": "limit-once"})
	h := start(t, team, "Write the mock file")
	h.waitFor("the developer waiting out its limit", 30*time.Second, func() bool {
		a, err := h.st.GetAgentByName(h.run.ID, "developer")
		return err == nil && a.State == model.AgentWaitingLimit
	})
	h.waitFor("run completion", 60*time.Second, func() bool { return h.status() == model.RunCompleted })

	evs := h.limitEvents()
	if len(evs) != 1 || !strings.Contains(string(evs[0].Payload), `"known":true`) || !strings.Contains(evs[0].Summary, "developer hit a usage limit") {
		h.dumpEvents()
		t.Fatalf("want one agent.limited event with a known reset, got %d", len(evs))
	}
	all, _ := h.st.EventsAfter(h.run.ID, 0, "", 2000)
	for _, e := range all {
		if e.Type == model.EvTaskTransition && strings.Contains(e.Summary, "→ BLOCKED") {
			t.Fatalf("a task blocked: %s", e.Summary)
		}
	}
	run, _ := h.st.GetRun(h.run.ID)
	turns, _ := h.st.ListTurns(h.run.ID, "")
	if run.TotalTurns != len(turns)-1 {
		t.Fatalf("run counts %d turns of %d; the refused turn should not count", run.TotalTurns, len(turns))
	}
}

// A limit that does not say when it resets is tried again after a wait.
func TestUsageLimitWithoutResetTimeTriesAgain(t *testing.T) {
	polls := coord.LimitPolls
	coord.LimitPolls = []time.Duration{time.Second}
	t.Cleanup(func() { coord.LimitPolls = polls })
	team := mockTeam(t, "workflow:\n  approve_plan: false\n", map[string]string{"developer": "limit-unknown-once"})
	h := start(t, team, "Write the mock file")
	h.waitFor("run completion", 60*time.Second, func() bool { return h.status() == model.RunCompleted })
	evs := h.limitEvents()
	if len(evs) != 1 || !strings.Contains(string(evs[0].Payload), `"known":false`) {
		h.dumpEvents()
		t.Fatalf("want one agent.limited event without a reset time, got %d", len(evs))
	}
}

// While an agent waits out a long limit the run keeps running with its clock
// stopped, and retrying the task tries again at once.
func TestRetryDuringUsageLimitTriesNow(t *testing.T) {
	team := mockTeam(t, "workflow:\n  approve_plan: false\n", map[string]string{"developer": "limit-long-once"})
	h := start(t, team, "Write the mock file")
	var task *model.Task
	h.waitFor("the task waiting for the limit", 30*time.Second, func() bool {
		tasks, _ := h.st.ListTasks(h.run.ID)
		for _, t := range tasks {
			if t.Kind == model.KindImplement && t.State == model.TaskQueued && strings.Contains(t.StateReason, "hit a usage limit; continues") {
				task = t
				return true
			}
		}
		return false
	})
	h.waitFor("the waiting clock", 10*time.Second, func() bool {
		run, _ := h.st.GetRun(h.run.ID)
		return run.WaitingAt != nil
	})
	if s := h.status(); s != model.RunRunning || !h.r.C.LimitPending() {
		t.Fatalf("run %s, limit pending %v; want a running run waiting on the limit", s, h.r.C.LimitPending())
	}
	time.Sleep(3 * time.Second) // no turn starts before the reset
	if tasks, _ := h.st.ListTasks(h.run.ID); tasks[task.Seq-1].State != model.TaskQueued {
		t.Fatalf("task #%d is %s before its agent's limit reset", task.Seq, tasks[task.Seq-1].State)
	}
	if err := h.r.C.RetryTask(task.ID, "human"); err != nil {
		t.Fatal(err)
	}
	h.waitFor("run completion", 60*time.Second, func() bool { return h.status() == model.RunCompleted })
}
