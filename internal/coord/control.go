package coord

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"crew/internal/config"
	"crew/internal/docref"
	"crew/internal/ids"
	"crew/internal/model"
)

// ---- run control --------------------------------------------------------

// CreateTask adds a human-requested task, which starts with planning.
func (c *Coordinator) CreateTask(description, actor string, docs ...docref.Doc) (*model.Task, error) {
	var out *model.Task
	err := c.Update(func(t *Txn) error {
		run, err := t.GetRun(c.RunID)
		if err != nil {
			return err
		}
		if run.Status.Terminal() {
			return fmt.Errorf("run is %s", run.Status)
		}
		task, err := t.createPlanTask(description, actor)
		if err != nil {
			return err
		}
		out = task
		_, err = t.AttachDocuments(task.ID, docs, actor)
		return err
	})
	return out, err
}

func (t *Txn) createPlanTask(description, actor string) (*model.Task, error) {
	planners := t.c.Cfg.AgentsByRole(config.RoleSupervisor)
	if len(planners) == 0 {
		return nil, errors.New("no supervisor configured")
	}
	if d := t.c.delegate(); d != "" && len(planners) > 1 {
		// The agent that answers the human's questions plans only when no
		// other planner can.
		planners = slices.DeleteFunc(slices.Clone(planners), func(n string) bool { return n == d })
	}
	// With several supervisors, each request goes to the one with the least
	// planning in progress, so requests are planned side by side.
	pl, err := t.leastBusy(planners, model.KindPlan)
	if err != nil {
		return nil, err
	}
	seq, err := t.NextTaskSeq(t.c.RunID)
	if err != nil {
		return nil, err
	}
	task := &model.Task{ID: ids.New("t"), RunID: t.c.RunID, Seq: seq, Kind: model.KindPlan,
		Title: "Plan: " + firstLine(description, 80), Description: t.c.Red.String(description), State: model.TaskQueued, OwnerAgentID: pl.ID}
	if err := t.InsertTask(task); err != nil {
		return nil, err
	}
	if err := t.InsertAssignment(ids.New("asg"), t.c.RunID, task.ID, pl.ID, "task created", actor); err != nil {
		return nil, err
	}
	t.Emit(model.EvTaskCreated, task.ID, pl.ID, actor, fmt.Sprintf("#%d plan created for %s", seq, pl.Name), task)
	_, _, err = t.postMessage(&model.Message{TaskID: task.ID, Sender: actor, Recipient: pl.Name, Type: model.MsgMessage,
		Body: description, IdempotencyKey: "task-" + task.ID})
	return task, err
}

// Pause stops new turns; active turns continue to their boundary.
func (c *Coordinator) Pause(actor string) error {
	return c.Update(func(t *Txn) error {
		run, err := t.GetRun(c.RunID)
		if err != nil {
			return err
		}
		if run.Status != model.RunRunning && run.Status != model.RunBlocked {
			return fmt.Errorf("run is %s", run.Status)
		}
		if err := t.SetRunStatus(c.RunID, model.RunPaused, "paused by "+actor); err != nil {
			return err
		}
		_ = t.SetRunPaused(c.RunID, true)
		t.Emit(model.EvRunStatus, "", "", actor, "run paused by "+actor+"; no new turns will start", map[string]any{"status": model.RunPaused})
		return nil
	})
}

// Resume continues scheduling.
func (c *Coordinator) Resume(actor string) error {
	return c.Update(func(t *Txn) error {
		run, err := t.GetRun(c.RunID)
		if err != nil {
			return err
		}
		switch run.Status {
		case model.RunPaused, model.RunBlocked, model.RunCreated, model.RunRunning:
		default:
			return fmt.Errorf("run is %s and cannot resume", run.Status)
		}
		if run.Status == model.RunRunning {
			return nil
		}
		if err := t.SetRunStatus(c.RunID, model.RunRunning, "resumed by "+actor); err != nil {
			return err
		}
		_ = t.SetRunPaused(c.RunID, false)
		_ = t.SetRunStarted(c.RunID)
		t.Emit(model.EvRunStatus, "", "", actor, "run resumed by "+actor, map[string]any{"status": model.RunRunning})
		return nil
	})
}

// RequestCancel marks the run as cancelling; the runner stops active work
// and then calls FinalizeCancel.
func (c *Coordinator) RequestCancel(actor string) error {
	return c.Update(func(t *Txn) error {
		run, err := t.GetRun(c.RunID)
		if err != nil {
			return err
		}
		if run.Status.Terminal() || run.Status == model.RunCancelling {
			return nil
		}
		if err := t.SetRunStatus(c.RunID, model.RunCancelling, "cancellation requested by "+actor); err != nil {
			return err
		}
		t.Emit(model.EvRunStatus, "", "", actor, "cancellation requested by "+actor+"; stopping active turns and commands", map[string]any{"status": model.RunCancelling})
		return nil
	})
}

// FinalizeCancel cancels remaining tasks once no work is active.
func (c *Coordinator) FinalizeCancel(uncertain []string) error {
	return c.Update(func(t *Txn) error {
		tasks, err := t.ListTasks(c.RunID)
		if err != nil {
			return err
		}
		for _, task := range tasks {
			if !task.State.Terminal() {
				if err := t.Transition(task, model.TaskCancelled, "run cancelled", "coordinator"); err != nil {
					return err
				}
			}
		}
		qs, _ := t.ListQuestions(c.RunID, true)
		for _, q := range qs {
			_ = t.AnswerQuestion(q.ID, "", "coordinator", "", model.QuestionExpired)
		}
		aps, _ := t.ListApprovals(c.RunID, true)
		for _, a := range aps {
			_ = t.Tx.DecideApproval(a.ID, model.ApprovalExpired, "coordinator", "run cancelled", "")
		}
		reason := "cancelled; all managed processes stopped"
		if len(uncertain) > 0 {
			reason = "cancelled; uncertain execution state: " + strings.Join(uncertain, "; ")
			t.Emit(model.EvWorkspace, "", "", "coordinator", "uncertain state after cancellation", map[string]any{"uncertain": uncertain})
		}
		return t.closeRun(model.RunCancelled, reason)
	})
}

// RetryTask moves a blocked task back to the queue. For a task whose agent
// is waiting out a usage limit, it tries again now.
func (c *Coordinator) RetryTask(ref, actor string) error {
	return c.Update(func(t *Txn) error {
		task, err := t.FindTask(c.RunID, ref)
		if err != nil {
			return err
		}
		if task.State == model.TaskQueued {
			if a, err := t.GetAgent(task.OwnerAgentID); err == nil && a.State == model.AgentWaitingLimit {
				return t.SetAgentState(a, model.AgentIdle, "retry requested by "+actor, "")
			}
		}
		if task.State != model.TaskBlocked {
			return fmt.Errorf("task #%d is %s; only blocked tasks can be retried", task.Seq, task.State)
		}
		task.IdleTurns, task.Attempts = 0, 0
		to := model.TaskQueued
		if most, _ := c.revisionLimit(t, task); task.Kind == model.KindImplement && most.Reached(task.Revision) {
			return fmt.Errorf("task #%d reached the review revision limit; extend limits first (palette: extend limits)", task.Seq)
		}
		if a, err := t.GetAgent(task.OwnerAgentID); err == nil && a.State == model.AgentBlocked {
			_ = t.SetAgentState(a, model.AgentIdle, "", "")
		}
		return t.Transition(task, to, "retry requested by "+actor, actor)
	})
}

// Reassign moves a task to another compatible agent. The new owner works from
// the durable context bundle; native session history does not move.
func (c *Coordinator) Reassign(ref, to, actor string) error {
	task, err := c.St.FindTask(c.RunID, ref)
	if err != nil {
		return err
	}
	if _, _, err := c.Handoff(model.HumanName, to, task.ID, fmt.Sprintf("Task #%d reassigned to you by %s. Continue from the context bundle.", task.Seq, actor), nil, "reassign-"+task.ID+"-"+to+"-"+fmt.Sprint(task.Version), actor); err != nil {
		return err
	}
	a, err := c.Agent(to)
	if err != nil {
		return err
	}
	_ = c.St.InsertSession(ids.New("ses"), c.RunID, a.ID, a.Backend, "", "reassigned", fmt.Sprintf("task #%d reassigned by %s", task.Seq, actor))
	return nil
}

// ExtendLimits deliberately raises run limits; the pinned configuration is
// updated and the change recorded. NoLimit (-1) for a limit switches it off:
// the run has no turn, time, review revision or cost limit from then on.
// What the limits stopped carries on: a blocked run resumes, and with more
// review revisions a task stopped at the old limit goes back to its
// developer.
func (c *Coordinator) ExtendLimits(turns, minutes, revisions int, costUSD float64, actor string) error {
	lift := func(n int) bool { return n == int(config.NoLimit) }
	for _, n := range []int{turns, minutes, revisions} {
		if n < 0 && !lift(n) {
			return errors.New("limits can only be extended, not reduced")
		}
	}
	liftCost := costUSD == float64(config.NoLimit)
	if costUSD < 0 && !liftCost {
		return errors.New("limits can only be extended, not reduced")
	}
	if costUSD != 0 && c.Cfg.Limits.MaxCostUSD <= 0 {
		return errors.New("this run has no cost limit (limits.max_cost_usd is not set), so there is none to extend")
	}
	return c.Update(func(t *Txn) error {
		l := &c.Cfg.Limits
		oldReview, oldReport := l.MaxReviewRevisions, l.ReportRevisions()
		var what []string
		raise := func(lim *config.Limit, n int, key, unit, off string) {
			switch {
			case n == 0:
				return
			case lift(n):
				*lim = config.NoLimit
				what = append(what, off)
			case lim.Unlimited():
				return
			default:
				*lim = lim.Plus(n)
				what = append(what, fmt.Sprintf("+%d %s (now %d)", n, unit, *lim))
			}
			c.Cfg.Sources[key] = "extended by " + actor
		}
		raise(&l.MaxTotalTurns, turns, "limits.max_total_turns", "turns", "no turn limit")
		raise(&l.MaxRunMinutes, minutes, "limits.max_run_minutes", "minutes", "no time limit")
		raise(&l.MaxReviewRevisions, revisions, "limits.max_review_revisions", "review revisions", "no review revision limit")
		if revisions != 0 {
			if lift(revisions) {
				l.MaxReportRevisions = config.NoLimit
			} else {
				l.MaxReportRevisions = oldReport.Plus(revisions)
			}
			c.Cfg.Sources["limits.max_report_revisions"] = "extended by " + actor
		}
		switch {
		case liftCost:
			l.MaxCostUSD = 0
			what = append(what, "no cost limit")
			c.Cfg.Sources["limits.max_cost_usd"] = "removed by " + actor
		case costUSD > 0:
			l.MaxCostUSD += config.Cost(costUSD)
			what = append(what, fmt.Sprintf("+$%.2f cost (now $%.2f)", costUSD, l.MaxCostUSD))
			c.Cfg.Sources["limits.max_cost_usd"] = "extended by " + actor
		}
		if len(what) == 0 {
			what = append(what, "no change; those limits are already off")
		}
		b, _, err := c.Cfg.Snapshot()
		if err != nil {
			return err
		}
		if err := t.SetRunConfig(c.RunID, b); err != nil {
			return err
		}
		t.Emit(model.EvLimit, "", "", actor, fmt.Sprintf("limits extended by %s: %s", actor, strings.Join(what, ", ")),
			map[string]any{"max_total_turns": l.MaxTotalTurns, "max_run_minutes": l.MaxRunMinutes, "max_review_revisions": l.MaxReviewRevisions,
				"max_report_revisions": l.MaxReportRevisions, "max_cost_usd": l.MaxCostUSD})
		if revisions != 0 {
			tasks, err := t.ListTasks(c.RunID)
			if err != nil {
				return err
			}
			for _, task := range tasks {
				if task.Kind != model.KindImplement || task.State != model.TaskBlocked {
					continue
				}
				// Only tasks stopped at their revision limit go back.
				old, now := oldReview, l.MaxReviewRevisions
				if c.reportFor(t, task.CandidateCommit) != nil {
					old, now = oldReport, l.MaxReportRevisions
				}
				if old.Unlimited() || task.Revision < int(old) || now.Reached(task.Revision) {
					continue
				}
				task.IdleTurns, task.Attempts = 0, 0
				if a, err := t.GetAgent(task.OwnerAgentID); err == nil && a.State == model.AgentBlocked {
					_ = t.SetAgentState(a, model.AgentIdle, "", "")
				}
				if err := t.Transition(task, model.TaskQueued, "address review findings (review revisions extended by "+actor+")", actor); err != nil {
					return err
				}
			}
		}
		run, err := t.GetRun(c.RunID)
		if err != nil || run.Status != model.RunBlocked {
			return err
		}
		if err := t.SetRunStatus(c.RunID, model.RunRunning, "resumed by "+actor+" after extending limits"); err != nil {
			return err
		}
		t.Emit(model.EvRunStatus, "", "", actor, "run resumed by "+actor+" after extending limits", map[string]any{"status": model.RunRunning})
		return nil
	})
}

// HumanMessage sends a message from the operator to an agent. A blocked
// agent is woken so the message reaches it (see wake).
func (c *Coordinator) HumanMessage(to, taskRef, text, key string, docs ...docref.Doc) (*model.Message, error) {
	m, err := c.humanMessage(to, taskRef, text, key, docs)
	if err != nil {
		return m, err
	}
	return m, c.Update(func(t *Txn) error { return t.wake(to, "message from the human") })
}

// wake lets the operator's message reach a blocked agent: the agent gets
// turns again, and its own tasks that are blocked go back to the queue, as
// with crew retry, so the message can unblock the work ("continue", or the
// decision the agent asked for). A task stopped at its revision limit stays
// blocked: limits change only through crew extend.
func (t *Txn) wake(name, reason string) error {
	a, err := t.GetAgentByName(t.c.RunID, name)
	if err != nil {
		return nil
	}
	if a.State == model.AgentBlocked {
		if err := t.SetAgentState(a, model.AgentIdle, reason, ""); err != nil {
			return err
		}
	}
	tasks, err := t.ListTasks(t.c.RunID)
	if err != nil {
		return err
	}
	for _, task := range tasks {
		if task.OwnerAgentID != a.ID || task.State != model.TaskBlocked {
			continue
		}
		if most, _ := t.c.revisionLimit(t, task); task.Kind == model.KindImplement && most.Reached(task.Revision) {
			continue
		}
		task.IdleTurns, task.Attempts = 0, 0
		if err := t.Transition(task, model.TaskQueued, reason, model.HumanName); err != nil {
			return err
		}
	}
	return nil
}

func (c *Coordinator) humanMessage(to, taskRef, text, key string, docs []docref.Doc) (*model.Message, error) {
	// In a session, what the human says to the lead is conversation, not
	// about the last task.
	if taskRef == "" && !(c.session() && to == c.lead) {
		// Default to the recipient's current or most recent task.
		if a, err := c.Agent(to); err == nil {
			taskRef = a.CurrentTask
			if taskRef == "" {
				if tasks, _ := c.St.ListTasks(c.RunID); len(tasks) > 0 {
					for i := len(tasks) - 1; i >= 0; i-- {
						if tasks[i].OwnerAgentID == a.ID {
							taskRef = tasks[i].ID
							break
						}
					}
					if taskRef == "" {
						taskRef = tasks[len(tasks)-1].ID
					}
				}
			}
		}
	}
	if len(docs) == 0 {
		return c.SendMessage(model.HumanName, to, taskRef, "", text, key)
	}
	// Documents travel with the message: they are attached to its task and
	// listed on the message, so the recipient sees them in full next turn.
	var out *model.Message
	err := c.Update(func(t *Txn) error {
		if strings.TrimSpace(text) == "" {
			return errors.New("message text is empty")
		}
		if err := t.validateRecipient(to, model.HumanName); err != nil {
			return err
		}
		if prev, err := t.MessageByKey(c.RunID, model.HumanName, key); err == nil {
			out = prev
			return nil
		}
		taskID := ""
		if taskRef != "" {
			task, err := c.resolveTask(&t.Q, taskRef, "")
			if err != nil {
				return err
			}
			taskID = task.ID
		}
		arts, err := t.AttachDocuments(taskID, docs, model.HumanName)
		if err != nil {
			return err
		}
		var ids, names []string
		for _, a := range arts {
			ids = append(ids, a.ID)
			names = append(names, a.Name)
		}
		body := text + "\n\n[attached: " + strings.Join(names, ", ") + "]"
		m, _, err := t.postMessage(&model.Message{TaskID: taskID, Sender: model.HumanName, Recipient: to, Type: model.MsgMessage,
			Body: body, Artifacts: ids, IdempotencyKey: key})
		out = m
		return err
	})
	return out, err
}
