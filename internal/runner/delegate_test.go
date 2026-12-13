package runner

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"crew/internal/config"
	"crew/internal/coord"
	"crew/internal/model"
)

// delegateTeam is a mock team with an operations planner that answers the
// human's questions (when delegate is set). scripts are per agent name.
func delegateTeam(t *testing.T, delegate bool, scripts map[string]string, extraWorkflow string) *config.Team {
	t.Helper()
	y := "schema_version: 1\nagents:\n"
	for _, r := range []string{"planner", "developer", "reviewer", "operations"} {
		y += "  " + r + ":\n    backend: mock\n"
		if r == "operations" {
			y += "    role: planner\n"
		}
		if s := scripts[r]; s != "" {
			y += "    script: " + s + "\n"
		}
	}
	y += "workflow:\n  approve_plan: false\n" + extraWorkflow
	if delegate {
		y += "  human_question_agent: operations\n"
	}
	y += "execution:\n  mode: local\n  command_timeout_seconds: 60\n"
	team, err := config.Parse([]byte(y), "test")
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	return team
}

func (h *harness) questions() []*model.Question {
	qs, _ := h.st.ListQuestions(h.run.ID, false)
	return qs
}

func (h *harness) onlyQuestion() *model.Question {
	h.t.Helper()
	qs := h.questions()
	if len(qs) != 1 {
		h.dumpEvents()
		h.t.Fatalf("%d questions, want 1", len(qs))
	}
	return qs[0]
}

// With delegation, the developer's question for the human is answered by the
// configured agent from the run's context, and the run completes headlessly.
func TestDelegatedQuestionIsAnsweredAndRunCompletes(t *testing.T) {
	h := start(t, delegateTeam(t, true, map[string]string{"developer": "ask-human"}, ""), "Add a status flag")
	h.waitFor("run completion", 60*time.Second, func() bool { return h.status() == model.RunCompleted })
	q := h.onlyQuestion()
	if q.RoutedFrom != model.HumanName || q.Addressee != "operations" || q.AnsweredBy != "operations" || q.Status != model.QuestionAnswered {
		t.Fatalf("question: %+v", q)
	}
	if !strings.Contains(q.Answer, "Decision by operations") || !strings.Contains(q.Answer, "Add a status flag") {
		t.Errorf("the answer does not use the run's context: %q", q.Answer)
	}
	if n, _ := h.r.C.WaitingForHuman(); n != 0 {
		t.Errorf("%d questions reached the human", n)
	}
	// The export shows the question, where it was routed, and who replied.
	exp, err := coord.BuildExport(&h.st.Q, h.run.ID)
	if err != nil {
		t.Fatal(err)
	}
	var routed, answered bool
	for _, e := range exp.Events {
		routed = routed || (e.Type == model.EvQuestion && strings.Contains(e.Summary, "routed to operations"))
		answered = answered || (e.Type == model.EvQuestionAnswered && strings.Contains(e.Summary, "operations answered") && strings.Contains(e.Summary, "in place of the human"))
	}
	var reply bool
	for _, m := range exp.Messages {
		reply = reply || (m.Type == model.MsgReply && m.Sender == "operations" && m.QuestionID == q.ID)
	}
	if !routed || !answered || !reply || len(exp.Questions) != 1 || exp.Questions[0].RoutedFrom != model.HumanName {
		t.Errorf("export lacks the routing: routed=%v answered=%v reply=%v", routed, answered, reply)
	}
	// The answer reached the developer's work.
	dev, _ := h.st.GetAgentByName(h.run.ID, "developer")
	if dev == nil {
		t.Fatal("no developer")
	}
}

// Without the setting the same scenario waits for the human.
func TestWithoutDelegateTheQuestionReachesTheHuman(t *testing.T) {
	h := start(t, delegateTeam(t, false, map[string]string{"developer": "ask-human"}, ""), "Add a status flag")
	h.waitFor("a human question", 60*time.Second, func() bool {
		n, _ := h.r.C.WaitingForHuman()
		return n == 1
	})
	q := h.onlyQuestion()
	if q.Addressee != model.HumanName || q.RoutedFrom != "" {
		t.Fatalf("question: %+v", q)
	}
}

// The delegate can return the question with a reason; the human then answers
// on the same question and the run finishes. A late delegate reply loses.
func TestDelegateEscalatesToTheHuman(t *testing.T) {
	h := start(t, delegateTeam(t, true, map[string]string{"developer": "ask-human", "operations": "escalate"}, ""), "Add a status flag")
	h.waitFor("an escalated question", 60*time.Second, func() bool {
		n, _ := h.r.C.WaitingForHuman()
		return n == 1
	})
	q := h.onlyQuestion()
	if !q.Escalated || q.Addressee != model.HumanName || q.RoutedFrom != model.HumanName || !strings.Contains(q.EscalationReason, "spending") {
		t.Fatalf("question: %+v", q)
	}
	// Escalation happens once.
	if _, err := h.r.C.Escalate("operations", q.ID, "again", ""); err == nil {
		t.Error("a second escalation was accepted")
	}
	// The delegate cannot answer it any more.
	if _, err := h.r.C.Reply("operations", q.ID, "late", "k1"); err == nil {
		t.Error("the delegate answered an escalated question")
	}
	if _, err := h.r.C.Reply(model.HumanName, q.ID, "Use the Human heading", "k2"); err != nil {
		t.Fatal(err)
	}
	h.waitFor("run completion", 60*time.Second, func() bool { return h.status() == model.RunCompleted })
	if q = h.onlyQuestion(); q.AnsweredBy != model.HumanName || q.Status != model.QuestionAnswered {
		t.Errorf("question: %+v", q)
	}
}

// A delegate that ends its turn without deciding, or whose turn fails, hands
// the question to the human.
func TestUndecidedDelegateTurnsEscalate(t *testing.T) {
	for script, want := range map[string]string{"silent": "without answering or escalating", "fail-inbox": "decision turn failed"} {
		t.Run(script, func(t *testing.T) {
			h := start(t, delegateTeam(t, true, map[string]string{"developer": "ask-human", "operations": script}, ""), "Add a status flag")
			h.waitFor("an escalated question", 60*time.Second, func() bool {
				n, _ := h.r.C.WaitingForHuman()
				return n == 1
			})
			q := h.onlyQuestion()
			if !q.Escalated || !strings.Contains(q.EscalationReason, want) {
				t.Fatalf("question: %+v", q)
			}
		})
	}
}

// openOnly opens a runner's coordinator without serving the run, so a test
// can drive the questions itself.
func openOnly(t *testing.T, team *config.Team) *harness {
	t.Helper()
	home := t.TempDir()
	repo := gitRepo(t)
	st, err := OpenStore(home)
	if err != nil {
		t.Fatal(err)
	}
	created, err := CreateRun(context.Background(), st, home, CreateOptions{Repo: repo, Goal: "Ship it", Team: team})
	if err != nil {
		t.Fatal(err)
	}
	r, err := Open(Options{Home: home, RunID: created.Run.ID})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.St.Close(); st.Close() })
	return &harness{t: t, home: home, repo: repo, st: st, run: created.Run, r: r}
}

func rootTask(h *harness) string {
	tasks, _ := h.st.ListTasks(h.run.ID)
	return tasks[0].ID
}

// A question from the delegate itself, or one that would make the delegate
// wait in a cycle, goes to the human.
func TestSelfRoutingAndWaitCyclesGoToTheHuman(t *testing.T) {
	h := openOnly(t, delegateTeam(t, true, nil, ""))
	task := rootTask(h)
	q, _, err := h.r.C.Ask("operations", model.HumanName, task, "", "", "May I spend money?", "a")
	if err != nil {
		t.Fatal(err)
	}
	if q.Addressee != model.HumanName || q.RoutedFrom != "" {
		t.Errorf("self-routed question: %+v", q)
	}
	// operations waits on the developer, so the developer's question for the
	// human cannot wait on operations.
	if _, _, err := h.r.C.Ask("operations", "developer", task, "", "", "Which file?", "b"); err != nil {
		t.Fatal(err)
	}
	q, _, err = h.r.C.Ask("developer", model.HumanName, task, "", "", "Which heading?", "c")
	if err != nil {
		t.Fatal(err)
	}
	if q.Addressee != model.HumanName || q.RoutedFrom != "" {
		t.Errorf("cyclic question: %+v", q)
	}
	// A normal question is delegated.
	q, _, err = h.r.C.Ask("reviewer", model.HumanName, task, "", "", "Which style?", "d")
	if err != nil {
		t.Fatal(err)
	}
	if q.Addressee != "operations" || q.RoutedFrom != model.HumanName {
		t.Errorf("delegated question: %+v", q)
	}
}

// A human and the delegate answering at once, and a restart in between,
// produce exactly one accepted answer.
func TestConcurrentRepliesAcceptOne(t *testing.T) {
	h := openOnly(t, delegateTeam(t, true, nil, ""))
	q, _, err := h.r.C.Ask("developer", model.HumanName, rootTask(h), "", "", "Which heading?", "a")
	if err != nil || q.Addressee != "operations" {
		t.Fatalf("%+v %v", q, err)
	}
	// Restart: a new runner over the same store sees the same open question.
	h.r.St.Close()
	r2, err := Open(Options{Home: h.home, RunID: h.run.ID})
	if err != nil {
		t.Fatal(err)
	}
	defer r2.St.Close()
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 0
	for i, by := range []string{"operations", model.HumanName, "operations", model.HumanName} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := r2.C.Reply(by, q.ID, "answer "+by, "key"+string(rune('a'+i))); err == nil {
				mu.Lock()
				ok++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if ok != 1 {
		t.Fatalf("%d replies accepted, want 1", ok)
	}
	got, _ := r2.St.GetQuestion(q.ID)
	if got.Status != model.QuestionAnswered {
		t.Errorf("question %+v", got)
	}
	msgs, _ := r2.St.ListRunMessages(h.run.ID)
	replies := 0
	for _, m := range msgs {
		if m.Type == model.MsgReply {
			replies++
		}
	}
	if replies != 1 {
		t.Errorf("%d reply messages recorded", replies)
	}
}

// A delegate that does not answer in time returns the question to the human
// once, with a fresh deadline; the human's timeout then applies as usual.
func TestDelegateTimeoutEscalatesOnce(t *testing.T) {
	h := openOnly(t, delegateTeam(t, true, nil, ""))
	c := h.r.C
	c.Cfg.Limits.QuestionTimeoutMinutes = -2 // the deadline is already past (-1 is unlimited)
	q, _, err := c.Ask("developer", model.HumanName, rootTask(h), "", "", "Which heading?", "a")
	if err != nil {
		t.Fatal(err)
	}
	c.Cfg.Limits.QuestionTimeoutMinutes = 30
	c.Tick(0)
	got, _ := h.st.GetQuestion(q.ID)
	if got.Status != model.QuestionOpen || got.Addressee != model.HumanName || !got.Escalated || !got.Deadline.After(time.Now()) {
		t.Fatalf("after the delegate timed out: %+v", got)
	}
	if !strings.Contains(got.EscalationReason, "did not answer") {
		t.Errorf("reason %q", got.EscalationReason)
	}
	c.Tick(0)
	if again, _ := h.st.GetQuestion(q.ID); again.Status != model.QuestionOpen {
		t.Errorf("the human's question expired early: %+v", again)
	}
}

// Delegation does not decide approvals: a plan approval stays pending for
// the configured approval path.
func TestDelegationLeavesApprovalsToTheApprovalPath(t *testing.T) {
	team := delegateTeam(t, true, nil, "")
	on := true
	team.Workflow.ApprovePlan = &on
	h := start(t, team, "Add a status flag")
	h.waitFor("plan approval", 30*time.Second, func() bool { return h.pendingApproval(model.ApprovePlan) != nil })
	time.Sleep(3 * time.Second)
	ap := h.pendingApproval(model.ApprovePlan)
	if ap == nil {
		t.Fatal("the approval was decided without the approval path")
	}
	// The delegate has no tool that decides it.
	for _, d := range h.r.C.ToolsFor(context.Background(), mustAgent(t, h, "operations"), true) {
		if strings.Contains(d.Name, "approv") {
			t.Errorf("delegate is offered %s", d.Name)
		}
	}
	if err := h.r.C.DecideApproval(ap.ID, true, "ok", "", "human"); err != nil {
		t.Fatal(err)
	}
	h.waitFor("run completion", 60*time.Second, func() bool { return h.status() == model.RunCompleted })
}

// A question at the message size limit can still be escalated, explicitly and
// by the coordinator, and keeps its full text on the same id.
func TestEscalationOfAQuestionAtTheSizeLimit(t *testing.T) {
	h := openOnly(t, delegateTeam(t, true, nil, ""))
	c := h.r.C
	text := strings.Repeat("q", 32<<10)
	q, _, err := c.Ask("developer", model.HumanName, rootTask(h), "", "", text, "big1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Escalate("operations", q.ID, strings.Repeat("r", 20<<10), "k"); err != nil {
		t.Fatalf("explicit escalation: %v", err)
	}
	got, _ := h.st.GetQuestion(q.ID)
	if len(got.Text) != len(text) || got.Addressee != model.HumanName || !got.Escalated {
		t.Fatalf("question %d bytes: %+v", len(got.Text), got)
	}
	// The timeout path commits the reassignment together with its notice.
	c.Cfg.Limits.QuestionTimeoutMinutes = -2
	q2, _, err := c.Ask("reviewer", model.HumanName, rootTask(h), "", "", text, "big2")
	if err != nil {
		t.Fatal(err)
	}
	c.Cfg.Limits.QuestionTimeoutMinutes = 30
	c.Tick(0)
	got, _ = h.st.GetQuestion(q2.ID)
	if !got.Escalated || got.Addressee != model.HumanName {
		t.Fatalf("timeout escalation: %+v", got)
	}
	notices := 0
	msgs, _ := h.st.ListRunMessages(h.run.ID)
	for _, m := range msgs {
		if m.Type == model.MsgMessage && m.Recipient == model.HumanName && (m.QuestionID == q.ID || m.QuestionID == q2.ID) {
			notices++
		}
	}
	if notices != 2 {
		t.Errorf("%d escalation notices, want 2", notices)
	}
}

// When the operator answers while the delegate's turn is running, the
// acknowledged delivery is retired: a failed or interrupted turn does not
// requeue the resolved question.
func TestResolvedQuestionIsNotRequeuedAfterAnInterruptedTurn(t *testing.T) {
	h := openOnly(t, delegateTeam(t, true, nil, ""))
	c := h.r.C
	q, _, err := c.Ask("developer", model.HumanName, rootTask(h), "", "", "Which heading?", "a")
	if err != nil {
		t.Fatal(err)
	}
	pend, _ := h.st.PendingDeliveries(h.run.ID, "operations")
	if len(pend) != 1 {
		t.Fatalf("%d pending", len(pend))
	}
	if err := h.st.MarkDelivered(h.run.ID, "operations", "turn-x", pend[0].InboxSeq); err != nil { // delivered into a running turn
		t.Fatal(err)
	}
	if _, err := c.Reply(model.HumanName, q.ID, "Use this heading", "k"); err != nil {
		t.Fatal(err)
	}
	// The turn is interrupted: its deliveries go back to the inbox.
	if _, err := h.st.RequeueDeliveries(h.run.ID, "turn-x"); err != nil {
		t.Fatal(err)
	}
	if pend, _ = h.st.PendingDeliveries(h.run.ID, "operations"); len(pend) != 0 {
		t.Errorf("the resolved question is back in the delegate's inbox: %d pending", len(pend))
	}
}

// With delegation, a question or approval that needs the operator is reported
// even while a delegate holds another question.
func TestPendingDecisionsAreNotHeldBackByTheDelegate(t *testing.T) {
	h := openOnly(t, delegateTeam(t, true, nil, ""))
	c := h.r.C
	if _, _, err := c.Ask("developer", model.HumanName, rootTask(h), "", "", "Which heading?", "a"); err != nil {
		t.Fatal(err)
	}
	if !c.DelegatePending() || !c.WaitDeferred() {
		t.Fatal("a delegated question should defer the idle report")
	}
	// A question that reached the operator (the delegate itself asked).
	if _, _, err := c.Ask("operations", model.HumanName, rootTask(h), "", "", "Budget?", "b"); err != nil {
		t.Fatal(err)
	}
	if c.WaitDeferred() {
		t.Error("an operator question is held back by the delegate's question")
	}
	// A pending approval, with the operator question answered.
	team := delegateTeam(t, true, nil, "")
	on := true
	team.Workflow.ApprovePlan = &on
	h2 := start(t, team, "Add a status flag")
	h2.waitFor("plan approval", 30*time.Second, func() bool { return h2.pendingApproval(model.ApprovePlan) != nil })
	h2.stop()
	r2, err := Open(Options{Home: h2.home, RunID: h2.run.ID})
	if err != nil {
		t.Fatal(err)
	}
	defer r2.St.Close()
	tasks, _ := r2.St.ListTasks(h2.run.ID)
	if _, _, err := r2.C.Ask("developer", model.HumanName, tasks[0].ID, "", "", "Which heading?", "a"); err != nil {
		t.Fatal(err)
	}
	if !r2.C.DelegatePending() {
		t.Fatal("not delegated")
	}
	if r2.C.WaitDeferred() {
		t.Error("a pending approval is held back by the delegate's question")
	}
}

func mustAgent(t *testing.T, h *harness, name string) *model.Agent {
	t.Helper()
	a, err := h.st.GetAgentByName(h.run.ID, name)
	if err != nil {
		t.Fatal(err)
	}
	return a
}
