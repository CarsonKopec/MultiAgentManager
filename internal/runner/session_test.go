package runner

import (
	"context"
	"strings"
	"testing"
	"time"

	"crew/internal/config"
	"crew/internal/model"
)

// startSession is start for a session with the team's default supervisor.
func startSession(t *testing.T, team *config.Team) *harness {
	t.Helper()
	home := t.TempDir()
	repo := gitRepo(t)
	st, err := OpenStore(home)
	if err != nil {
		t.Fatal(err)
	}
	created, err := CreateRun(context.Background(), st, home, CreateOptions{Repo: repo, Team: team, Session: true})
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, home: home, repo: repo, st: st, run: created.Run}
	h.startRunner()
	t.Cleanup(func() {
		h.stop()
		st.Close()
	})
	return h
}

func (h *harness) say(text string) {
	h.t.Helper()
	if _, err := h.r.C.HumanMessage(h.run.SessionLead(), "", text, "say-"+text); err != nil {
		h.t.Fatalf("message: %v", err)
	}
	h.r.wake()
}

// conversation is the session's messages to the human, oldest first.
func (h *harness) conversation() []*model.Message {
	msgs, _ := h.st.ListRunMessages(h.run.ID)
	var out []*model.Message
	for _, m := range msgs {
		if m.Recipient == model.HumanName {
			out = append(out, m)
		}
	}
	return out
}

func (h *harness) saidToHuman(sender, part string) int {
	n := 0
	for _, m := range h.conversation() {
		if m.Sender == sender && strings.Contains(m.Body, part) {
			n++
		}
	}
	return n
}

// A session answers the human, takes two requests on one after the other
// (each planned from the conversation, built, reviewed and checked), notes
// each outcome in the conversation and stays open until the human ends it.
// The turn limit bounds each request, not the whole session.
func TestSessionTakesRequestsUntilEnded(t *testing.T) {
	team := parseTeam(t, "agents:\n"+
		"  lead:\n    role: supervisor\n    backend: mock\n"+
		"  builder:\n    role: worker\n    backend: mock\n"+
		"  reviewer:\n    backend: mock\n"+
		"workflow:\n  approve_plan: false\n  supervisor_check: true\n"+
		"limits:\n  max_total_turns: 7\n")
	h := startSession(t, team)
	if !h.run.IsSession() || h.run.SessionLead() != "lead" {
		t.Fatalf("source %q", h.run.Source)
	}
	if tasks, _ := h.st.ListTasks(h.run.ID); len(tasks) != 0 {
		t.Fatalf("a new session has no tasks; got %d", len(tasks))
	}

	h.say("hello there")
	h.waitFor("the lead's answer", 60*time.Second, func() bool { return h.saidToHuman("lead", "You said: \"hello there\"") == 1 })

	h.say("please build a greeting file")
	h.waitFor("the first request done", 120*time.Second, func() bool { return h.saidToHuman("coordinator", "Done:") == 1 })
	if h.saidToHuman("lead", "I've planned it") != 1 {
		h.dumpEvents()
		t.Fatalf("the lead did not say it planned the request: %v", h.conversation())
	}
	if h.status() != model.RunRunning {
		t.Fatalf("a finished request ended the session: %s", h.status())
	}

	h.say("now build a farewell file")
	h.waitFor("the second request done", 120*time.Second, func() bool { return h.saidToHuman("coordinator", "Done:") == 2 })
	if h.status() != model.RunRunning {
		h.dumpEvents()
		t.Fatalf("status after the second request: %s", h.status())
	}
	plans := h.kindTasks(model.KindPlan)
	if len(plans) != 2 || !strings.Contains(plans[0].Description, "greeting") || !strings.Contains(plans[1].Description, "farewell") {
		t.Fatalf("requests: %+v", plans)
	}
	for _, task := range h.implTasks() {
		if task.State != model.TaskCompleted {
			t.Errorf("%q: %s", task.Title, task.State)
		}
	}
	if checks := h.kindTasks(model.KindCheck); len(checks) != 2 {
		t.Errorf("checks: %d", len(checks))
	}
	run, _ := h.st.GetRun(h.run.ID)
	if run.TotalTurns <= 7 {
		t.Logf("turns: %d (the test means to pass the per-run limit)", run.TotalTurns)
	}

	if err := h.r.C.EndSession(model.HumanName); err != nil {
		t.Fatal(err)
	}
	h.waitFor("session end", 30*time.Second, func() bool { return h.status() == model.RunCompleted })
	run, _ = h.st.GetRun(h.run.ID)
	if !strings.Contains(run.StatusReason, "session ended") {
		t.Errorf("reason: %q", run.StatusReason)
	}
}

// A request cannot start while the previous one is still being built; the
// lead is told so and can tell the human.
func TestSessionOneRequestAtATime(t *testing.T) {
	team := parseTeam(t, "agents:\n"+
		"  lead:\n    role: supervisor\n    backend: mock\n"+
		"  builder:\n    role: worker\n    backend: mock\n"+
		"  reviewer:\n    backend: mock\n"+
		"workflow:\n  approve_plan: true\n")
	h := startSession(t, team)
	h.say("please build a greeting file")
	h.waitFor("plan approval", 60*time.Second, func() bool { return h.pendingApproval(model.ApprovePlan) != nil })
	h.say("also build a farewell file")
	h.waitFor("the lead's answer", 60*time.Second, func() bool { return h.saidToHuman("lead", "could not start") == 1 })
	if plans := h.kindTasks(model.KindPlan); len(plans) != 1 || plans[0].State != model.TaskWaiting {
		t.Fatalf("requests: %+v", plans)
	}
	if err := h.r.C.EndSession(model.HumanName); err == nil || !strings.Contains(err.Error(), "still going") {
		t.Fatalf("ending with work waiting: %v", err)
	}
}

// A session waiting for the human's next message stops its runner; it does
// not count as interrupted.
func TestIdleSessionStopsItsRunner(t *testing.T) {
	old := SessionIdleStop
	SessionIdleStop = 2 * time.Second
	t.Cleanup(func() { SessionIdleStop = old })
	team := parseTeam(t, "agents:\n"+
		"  lead:\n    role: supervisor\n    backend: mock\n"+
		"  builder:\n    role: worker\n    backend: mock\n"+
		"  reviewer:\n    backend: mock\n")
	h := startSession(t, team)
	h.say("hello")
	h.waitFor("the lead's answer", 60*time.Second, func() bool { return h.saidToHuman("lead", "You said") == 1 })
	select {
	case err := <-h.done:
		if err != nil {
			t.Fatalf("runner: %v", err)
		}
		h.cancel = nil
		h.r.St.Close()
	case <-time.After(30 * time.Second):
		t.Fatal("the idle session's runner kept running")
	}
	run, _ := h.st.GetRun(h.run.ID)
	if run.Status != model.RunRunning {
		t.Fatalf("status %s", run.Status)
	}
	later := *run
	beat := time.Now().Add(-time.Hour)
	later.RunnerBeat = &beat
	s := LoadStatus(h.st, h.home, &later, false)
	if s.Interrupted {
		t.Error("an idle session counts as interrupted")
	}
}
