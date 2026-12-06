package runner

import (
	"testing"
	"time"

	"crew/internal/coord"
	"crew/internal/model"
)

func (h *harness) agentState(name string) model.AgentState {
	a, err := h.st.GetAgentByName(h.run.ID, name)
	if err != nil {
		h.t.Fatal(err)
	}
	return a.State
}

func (h *harness) planTask() *model.Task {
	tasks, _ := h.st.ListTasks(h.run.ID)
	for _, task := range tasks {
		if task.Kind == model.KindPlan {
			return task
		}
	}
	h.t.Fatal("no plan task")
	return nil
}

// askedHuman records a question from asker to the human on task, as if asked
// an hour ago and already past its deadline, with asker waiting for it.
func (h *harness) askedHuman(asker string, task *model.Task, id string) {
	h.t.Helper()
	err := h.r.C.Update(func(t *coord.Txn) error {
		a, err := t.GetAgentByName(h.run.ID, asker)
		if err != nil {
			return err
		}
		past := time.Now().Add(-time.Minute)
		if err := t.InsertQuestion(&model.Question{ID: id, RunID: h.run.ID, TaskID: task.ID, Asker: asker, Addressee: model.HumanName,
			Text: "Which way?", Status: model.QuestionOpen, CreatedAt: time.Now().Add(-time.Hour), Deadline: &past}); err != nil {
			return err
		}
		return t.SetAgentState(a, model.AgentWaitingReply, "", "")
	})
	if err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) blockAgent(name string) {
	h.t.Helper()
	err := h.r.C.Update(func(t *coord.Txn) error {
		a, err := t.GetAgentByName(h.run.ID, name)
		if err != nil {
			return err
		}
		return t.SetAgentState(a, model.AgentBlocked, "question to human timed out", "")
	})
	if err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) pendingFor(name string) int {
	msgs, _ := h.st.PendingDeliveries(h.run.ID, name)
	return len(msgs)
}

// A question that times out while an agent helps on someone else's task
// leaves the agent free; one on its own task still blocks the task, and a
// message from the operator unblocks both.
func TestTimedOutQuestionsAndTheOperatorsMessage(t *testing.T) {
	h := start(t, mockTeam(t, "workflow:\n  approve_plan: true\n", nil), "Write the mock file")
	h.waitFor("plan approval", 30*time.Second, func() bool { return h.pendingApproval(model.ApprovePlan) != nil })
	plan := h.planTask()

	// The developer asked the human while answering on the planner's task.
	h.askedHuman("developer", plan, "q-side")
	h.r.C.Tick(0)
	if st := h.agentState("developer"); st != model.AgentIdle {
		t.Fatalf("developer after its side question timed out: %s", st)
	}
	if task, _ := h.st.GetTask(plan.ID); task.State != model.TaskWaiting {
		t.Fatalf("the planner's task changed: %s", task.State)
	}

	// The planner asked about its own task: that task and the planner block.
	h.askedHuman("planner", plan, "q-own")
	h.r.C.Tick(0)
	if task, _ := h.st.GetTask(plan.ID); task.State != model.TaskBlocked || h.agentState("planner") != model.AgentBlocked {
		t.Fatalf("own question timed out: task %s, planner %s", task.State, h.agentState("planner"))
	}

	// The operator's message wakes the planner and requeues its task.
	if _, err := h.r.C.HumanMessage("planner", "", "Continue with the simplest approach.", "k-continue"); err != nil {
		t.Fatal(err)
	}
	if st := h.agentState("planner"); st == model.AgentBlocked {
		t.Fatalf("planner still blocked after the operator's message")
	}
	requeued := false
	for _, e := range h.events(model.EvTaskTransition) {
		if e.TaskID == plan.ID && e.Actor == model.HumanName {
			requeued = true
		}
	}
	if !requeued {
		h.dumpEvents()
		t.Fatal("the planner's blocked task was not requeued by the message")
	}
}

// A blocked agent with a message from the operator waiting, left by a
// version that did not wake agents, is woken when the runner restarts.
func TestRestartDeliversTheOperatorsWaitingMessage(t *testing.T) {
	h := start(t, mockTeam(t, "workflow:\n  approve_plan: true\n", nil), "Write the mock file")
	h.waitFor("plan approval", 30*time.Second, func() bool { return h.pendingApproval(model.ApprovePlan) != nil })
	h.blockAgent("developer")
	// SendMessage does not wake the agent, as HumanMessage did not before.
	if _, err := h.r.C.SendMessage(model.HumanName, "developer", h.planTask().ID, "", "What were the questions?", "k-old"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	if h.pendingFor("developer") != 1 || h.agentState("developer") != model.AgentBlocked {
		t.Fatalf("setup: %d pending, developer %s", h.pendingFor("developer"), h.agentState("developer"))
	}

	h.stop()
	h.startRunner()
	h.waitFor("the message delivered", 30*time.Second, func() bool {
		return h.pendingFor("developer") == 0 && h.agentState("developer") != model.AgentBlocked
	})
}
