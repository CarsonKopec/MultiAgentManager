package coord

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"crew/internal/ids"
	"crew/internal/model"
	"crew/internal/store"
)

// TurnStart is everything the runner needs to dispatch a turn.
type TurnStart struct {
	Turn    *model.Turn
	Agent   *model.Agent
	Task    *model.Task // nil for inbox turns without a task
	Pending []*model.Message
	Purpose string
}

// ErrNotSchedulable is returned when a turn may not start now.
var ErrNotSchedulable = errors.New("not schedulable")

// BeginTurn atomically claims a task (or the agent's inbox), records the
// turn, and acknowledges pending deliveries into it.
func (c *Coordinator) BeginTurn(agentID, taskID, purpose string, lease time.Duration) (*TurnStart, error) {
	var ts *TurnStart
	err := c.Update(func(t *Txn) error {
		run, err := t.GetRun(c.RunID)
		if err != nil {
			return err
		}
		if run.Status != model.RunRunning {
			return fmt.Errorf("%w: run is %s", ErrNotSchedulable, run.Status)
		}
		if used, _, bounded := t.limitUsage(run); bounded && c.Cfg.Limits.MaxTotalTurns.Reached(used) {
			return fmt.Errorf("%w: turn limit", ErrNotSchedulable)
		}
		a, err := t.GetAgent(agentID)
		if err != nil {
			return err
		}
		if a.State == model.AgentRunning || a.State == model.AgentWaitingApproval {
			return fmt.Errorf("%w: %s is busy", ErrNotSchedulable, a.Name)
		}
		var task *model.Task
		if taskID != "" {
			task, err = t.GetTask(taskID)
			if err != nil {
				return err
			}
		}
		if purpose == "owner" {
			if task == nil || task.State != model.TaskQueued || task.OwnerAgentID != a.ID {
				return fmt.Errorf("%w: task not queued for %s", ErrNotSchedulable, a.Name)
			}
		}
		if _, err := t.IncRunTurns(c.RunID); err != nil {
			return err
		}
		turn := &model.Turn{ID: ids.New("turn"), RunID: c.RunID, AgentID: a.ID, TaskID: taskID, Purpose: purpose,
			Status: "running", StartedAt: time.Now().UTC()}
		if err := t.InsertTurn(turn, c.Instance); err != nil {
			return err
		}
		if purpose == "owner" {
			exp := time.Now().Add(lease).UTC()
			task.LeaseOwner = c.Instance + "/" + turn.ID
			task.LeaseExpires = &exp
			task.Attempts++
			if err := t.Transition(task, model.TaskRunning, "", a.Name); err != nil {
				return err
			}
			if task.Kind == model.KindReview && task.ParentID != "" {
				if parent, err := t.GetTask(task.ParentID); err == nil && parent.State == model.TaskReadyForReview {
					if err := t.Transition(parent, model.TaskReviewing, fmt.Sprintf("%s reviewing %s", a.Name, short(task.CandidateCommit)), a.Name); err != nil {
						return err
					}
				}
			}
		}
		if err := t.SetAgentState(a, model.AgentRunning, purpose, taskID); err != nil {
			return err
		}
		pending, err := t.PendingDeliveries(c.RunID, a.Name)
		if err != nil {
			return err
		}
		if len(pending) > 0 {
			if err := t.MarkDelivered(c.RunID, a.Name, turn.ID, pending[len(pending)-1].InboxSeq); err != nil {
				return err
			}
		}
		label := "inbox"
		if task != nil {
			label = fmt.Sprintf("#%d %s", task.Seq, task.Kind)
		}
		t.Emit(model.EvTurnStarted, taskID, a.ID, a.Name, fmt.Sprintf("%s started a turn (%s, %s)", a.Name, label, purpose),
			map[string]any{"turn_id": turn.ID, "purpose": purpose, "delivered": len(pending)})
		ts = &TurnStart{Turn: turn, Agent: a, Task: task, Pending: pending, Purpose: purpose}
		return nil
	})
	return ts, err
}

// Failure kinds reported by adapters.
const (
	FailAuth         = "auth"
	FailQuota        = "quota"
	FailNetwork      = "network"
	FailIncompatible = "incompatible"
	FailContext      = "context_exhausted"
	FailModel        = "model_unavailable"
	FailMemory       = "out_of_memory"
	FailMalformed    = "malformed_tool_calls"
	FailTimeout      = "timeout"
	FailCancelled    = "cancelled"
	FailPolicy       = "policy"
	FailSessionLost  = "session_lost"
	FailOther        = "error"
)

// Transient failures are retried with backoff before blocking the task.
func transient(kind string) bool {
	switch kind {
	case FailNetwork, FailTimeout, FailOther, FailQuota, FailSessionLost:
		return true
	}
	return false
}

// TurnOutcome is what the runner reports when a turn ends.
type TurnOutcome struct {
	Err           error
	FailureKind   string
	CostUSD       float64
	CostKnown     bool
	InputTokens   int64
	OutputTokens  int64
	NativeSession string
	FinalText     string
	// ResetAt is when the usage limit behind a quota failure resets, when
	// the backend said; PaymentNeeded marks an exhausted balance, which
	// waiting does not clear.
	ResetAt       time.Time
	PaymentNeeded bool
}

// EndTurn records the outcome and decides the task's next state.
func (c *Coordinator) EndTurn(ts *TurnStart, out TurnOutcome) error {
	return c.Update(func(t *Txn) error {
		now := time.Now().UTC()
		turn := ts.Turn
		turn.EndedAt = &now
		turn.CostUSD = out.CostUSD
		turn.Tokens = out.InputTokens + out.OutputTokens
		a, err := t.GetAgent(ts.Agent.ID)
		if err != nil {
			return err
		}
		run, err := t.GetRun(c.RunID)
		if err != nil {
			return err
		}
		if err := t.AddRunUsage(c.RunID, out.CostUSD, out.CostKnown, out.InputTokens, out.OutputTokens); err != nil {
			return err
		}
		if err := t.AddAgentUsage(a.ID, out.CostUSD, out.CostKnown, turn.Tokens); err != nil {
			return err
		}
		if out.CostKnown || turn.Tokens > 0 {
			usage := fmt.Sprintf("%s usage: %d tokens, cost unavailable", a.Name, turn.Tokens)
			if out.CostKnown {
				usage = fmt.Sprintf("%s usage: $%.4f, %d tokens", a.Name, out.CostUSD, turn.Tokens)
			}
			t.Emit(model.EvUsage, turn.TaskID, a.ID, a.Name, usage,
				map[string]any{"cost_usd": out.CostUSD, "cost_known": out.CostKnown, "input_tokens": out.InputTokens, "output_tokens": out.OutputTokens})
		}
		if out.FailureKind == FailSessionLost {
			// The runner could not continue in a new conversation either;
			// the next attempt starts one.
			_ = t.SetAgentSession(a.ID, "")
		} else if out.NativeSession != "" && out.NativeSession != a.SessionID {
			_ = t.SetAgentSession(a.ID, out.NativeSession)
			_ = t.InsertSession(ids.New("ses"), c.RunID, a.ID, a.Backend, out.NativeSession, "active", "turn "+turn.ID)
		}

		var task *model.Task
		if turn.TaskID != "" {
			task, _ = t.GetTask(turn.TaskID)
		}
		// Questions that reached the delegate only after this turn started
		// have not been seen yet; they are not this turn's to decide.
		unseen := map[string]bool{}
		if a.Name == c.delegate() {
			if pend, err := t.PendingDeliveries(c.RunID, a.Name); err == nil {
				for _, m := range pend {
					unseen[m.ID] = true
				}
			}
		}
		ownerTurn := ts.Purpose == "owner" && task != nil && task.OwnerAgentID == a.ID
		nextAgent, agentReason := model.AgentIdle, ""

		switch {
		case out.Err != nil:
			kind := out.FailureKind
			if kind == "" {
				kind = FailOther
			}
			turn.Error = c.Red.String(out.Err.Error())
			turn.FailureKind = kind
			if kind == FailCancelled {
				turn.Status = "cancelled"
			} else {
				turn.Status = "failed"
			}
			// At-least-once: messages delivered into a failed turn go back
			// to the inbox. Agents deduplicate by message id.
			if _, err := t.RequeueDeliveries(c.RunID, turn.ID); err != nil {
				return err
			}
			if until, known, ok := t.limitWait(a, turn.ID, out, now); ok {
				// The agent waits out its usage limit and then continues.
				turn.Disposition = "limited"
				if err := t.RefundRunTurn(c.RunID); err != nil {
					return err
				}
				when := resumeAt(until, now)
				next := "continues " + when
				agentReason = next + ", when its usage limit resets"
				summary := fmt.Sprintf("%s hit a usage limit (%s); continues %s", a.Name, a.Backend, when)
				if !known {
					next = "tries again " + when
					agentReason = next + "; its usage limit did not say when it resets"
					summary = fmt.Sprintf("%s hit a usage limit (%s) that did not say when it resets; tries again %s", a.Name, a.Backend, when)
				}
				if ownerTurn && task.State == model.TaskRunning {
					task.Attempts = max(0, task.Attempts-1)
					if err := t.Transition(task, model.TaskQueued, fmt.Sprintf("%s hit a usage limit; %s", a.Name, next), "coordinator"); err != nil {
						return err
					}
				}
				nextAgent = model.AgentWaitingLimit
				t.Emit(model.EvAgentLimited, turn.TaskID, a.ID, a.Name, summary,
					map[string]any{"until": until.UTC(), "known": known, "backend": a.Backend, "turn_id": turn.ID})
			} else if ownerTurn && task.State == model.TaskRunning {
				switch {
				case kind == FailCancelled:
					if run.Status != model.RunCancelling {
						if err := t.Transition(task, model.TaskQueued, "turn cancelled", "coordinator"); err != nil {
							return err
						}
					}
				case transient(kind) && task.Attempts < 3:
					if err := t.Transition(task, model.TaskQueued, fmt.Sprintf("retrying after %s (attempt %d/3): %s", kind, task.Attempts, firstLine(turn.Error, 160)), "coordinator"); err != nil {
						return err
					}
				default:
					reason := fmt.Sprintf("%s: %s", kind, firstLine(turn.Error, 240))
					moved, err := t.handUp(task, "its turn failed ("+reason+")", "", "coordinator")
					if err != nil {
						return err
					}
					if moved {
						turn.Disposition = "handed_up"
						break
					}
					if err := t.Transition(task, model.TaskBlocked, reason, "coordinator"); err != nil {
						return err
					}
					nextAgent, agentReason = model.AgentBlocked, reason
				}
			} else if kind != FailCancelled && !transient(kind) {
				nextAgent, agentReason = model.AgentBlocked, fmt.Sprintf("%s: %s", kind, firstLine(turn.Error, 200))
			}
		default:
			turn.Status = "completed"
			if ownerTurn && task.State == model.TaskRunning {
				open, err := t.openQuestionsBy(a.Name, task.ID)
				if err != nil {
					return err
				}
				if open > 0 {
					turn.Disposition = "waiting"
					if err := t.Transition(task, model.TaskWaiting, fmt.Sprintf("waiting for %d answer(s)", open), a.Name); err != nil {
						return err
					}
					nextAgent, agentReason = model.AgentWaitingReply, "waiting for answers"
				} else {
					task.IdleTurns++
					if c.Cfg.Limits.MaxIdleTurns.Reached(task.IdleTurns) {
						turn.Disposition = "no_progress"
						reason := fmt.Sprintf("%s ended %d turns without submitting, asking or reporting a blocker", a.Name, task.IdleTurns)
						moved, err := t.handUp(task, fmt.Sprintf("it ended %d turns without progress", task.IdleTurns), "", "coordinator")
						if err != nil {
							return err
						}
						if moved {
							turn.Disposition = "handed_up"
						} else if err := t.Transition(task, model.TaskBlocked, reason, "coordinator"); err != nil {
							return err
						}
					} else {
						turn.Disposition = "yielded"
						if err := t.Transition(task, model.TaskQueued, "turn ended without submission; continuing", a.Name); err != nil {
							return err
						}
					}
				}
			} else if ownerTurn {
				turn.Disposition = string(task.State)
				task.Attempts = 0
				task.IdleTurns = 0
				_ = t.UpdateTask(task)
			} else {
				turn.Disposition = "inbox"
				if n, _ := t.openQuestionsBy(a.Name, ""); n > 0 {
					nextAgent, agentReason = model.AgentWaitingReply, "waiting for answers"
				}
				if c.chatTurn(ts) {
					if err := t.replyToHuman(turn, out.FinalText); err != nil {
						return err
					}
				}
			}
		}
		if a.Name == c.delegate() && !run.Status.Terminal() && turn.FailureKind != FailCancelled && turn.Disposition != "limited" {
			reason := fmt.Sprintf("%s ended its turn without answering or escalating", a.Name)
			if out.Err != nil {
				reason = fmt.Sprintf("%s's decision turn failed (%s)", a.Name, turn.FailureKind)
			}
			if err := t.escalateUndecided(a.Name, reason, unseen); err != nil {
				return err
			}
		}
		if err := t.FinishTurn(turn); err != nil {
			return err
		}
		if run.Status.Terminal() {
			nextAgent, agentReason = model.AgentStopped, string(run.Status)
		}
		if err := t.SetAgentState(a, nextAgent, agentReason, ""); err != nil {
			return err
		}
		summary := fmt.Sprintf("%s ended turn: %s", a.Name, turn.Status)
		if turn.Disposition != "" {
			summary += " (" + turn.Disposition + ")"
		}
		if turn.Error != "" {
			summary += " — " + turn.FailureKind + ": " + firstLine(turn.Error, 160)
		}
		t.Emit(model.EvTurnEnded, turn.TaskID, a.ID, a.Name, summary, map[string]any{"turn_id": turn.ID, "status": turn.Status,
			"disposition": turn.Disposition, "failure_kind": turn.FailureKind, "error": turn.Error})
		if run.Status == model.RunRunning {
			return t.afterTaskTerminalIfAny(task)
		}
		return nil
	})
}

// escalateUndecided returns the delegate's open, delegated questions to the
// human, except those whose message (in unseen) it has not received yet.
func (t *Txn) escalateUndecided(delegate, reason string, unseen map[string]bool) error {
	qs, err := t.ListQuestions(t.c.RunID, true)
	if err != nil {
		return err
	}
	for _, q := range qs {
		if q.Addressee != delegate || q.RoutedFrom == "" || q.Escalated || unseen[q.MessageID] {
			continue
		}
		if _, err := t.escalate(q, reason, "coordinator"); err != nil {
			return err
		}
	}
	return nil
}

func (t *Txn) afterTaskTerminalIfAny(task *model.Task) error {
	if task == nil || !task.State.Terminal() {
		return nil
	}
	return t.afterTaskTerminal()
}

// SetWaiting starts or stops the run's waiting clock. The runner calls it
// when no agent works and none can start (the run waits on the operator,
// CI or a limit) and again when work resumes; waiting time does not count
// toward limits.max_run_minutes.
func (c *Coordinator) SetWaiting(waiting bool) error {
	return c.Update(func(t *Txn) error { return t.SetRunWaiting(c.RunID, waiting) })
}

// TickResult tells the runner about limit actions.
type TickResult struct {
	CancelActive bool
	Reason       string
}

type pendingEscalation struct{ id, why string }

// Tick expires questions and approvals and enforces run limits.
func (c *Coordinator) Tick(activeTurns int) TickResult {
	var res TickResult
	var toEscalate []pendingEscalation
	defer func() {
		// Each escalation is its own transaction: if any write fails, it is
		// rolled back whole and retried on the next tick.
		for _, e := range toEscalate {
			_ = c.Update(func(t *Txn) error {
				q, err := t.GetQuestion(e.id)
				if err != nil || q.Status != model.QuestionOpen || q.Escalated || q.Addressee == model.HumanName {
					return nil
				}
				_, err = t.escalate(q, e.why, "coordinator")
				return err
			})
		}
	}()
	_ = c.Update(func(t *Txn) error {
		toEscalate = toEscalate[:0] // a retried transaction starts over
		now := time.Now()
		run, err := t.GetRun(c.RunID)
		if err != nil || run.Status.Terminal() {
			return err
		}
		qs, _ := t.ListQuestions(c.RunID, true)
		for _, q := range qs {
			if q.RoutedFrom != "" && !q.Escalated && q.Addressee != model.HumanName {
				// A delegate that cannot take the question, or is out of time,
				// hands it to the human once, with time for a human to answer.
				why := ""
				if a, err := t.GetAgentByName(c.RunID, q.Addressee); err != nil || a.State == model.AgentBlocked || a.State == model.AgentStopped {
					why = fmt.Sprintf("delegate %s is unavailable", q.Addressee)
				} else if q.Deadline != nil && !now.Before(*q.Deadline) {
					why = fmt.Sprintf("delegate %s did not answer within %d minutes", q.Addressee, c.Cfg.Limits.QuestionTimeoutMinutes)
				}
				// The escalation commits (or fails) on its own below; until it
				// does, the question stays with the delegate and never expires.
				if why != "" {
					toEscalate = append(toEscalate, pendingEscalation{q.ID, why})
				}
				continue
			}
			if q.Deadline == nil || now.Before(*q.Deadline) {
				continue
			}
			if err := t.AnswerQuestion(q.ID, "", "coordinator", "", model.QuestionExpired); err != nil {
				continue
			}
			reason := fmt.Sprintf("question %s to %s timed out after %d minutes; human decision needed", q.ID, q.Addressee, c.Cfg.Limits.QuestionTimeoutMinutes)
			t.Emit(model.EvQuestionExpired, q.TaskID, "", "coordinator", reason, q)
			ownTask := false
			if task, err := t.GetTask(q.TaskID); err == nil && task.State == model.TaskWaiting && t.agentName(task.OwnerAgentID) == q.Asker {
				_ = t.Transition(task, model.TaskBlocked, reason, "coordinator")
				ownTask = true
			}
			if a, err := t.GetAgentByName(c.RunID, q.Asker); err == nil && a.State == model.AgentWaitingReply {
				if ownTask {
					_ = t.SetAgentState(a, model.AgentBlocked, reason, "")
				} else if waiting, _ := t.openQuestionsBy(q.Asker, ""); waiting == 0 {
					// Asked while helping on someone else's task: nothing of
					// the asker's own is stuck, so it stays available.
					_ = t.SetAgentState(a, model.AgentIdle, reason, "")
				}
			}
		}
		aps, _ := t.ListApprovals(c.RunID, true)
		for _, a := range aps {
			if a.ExpiresAt == nil || now.Before(*a.ExpiresAt) || a.Kind == model.ApproveTool {
				continue
			}
			_ = t.Tx.DecideApproval(a.ID, model.ApprovalExpired, "coordinator", "expired", "")
			reason := fmt.Sprintf("approval %s expired: %s", a.ID, a.Action)
			t.Emit(model.EvApprovalDecided, a.TaskID, "", "coordinator", reason, map[string]any{"approval_id": a.ID, "status": "expired"})
			if task, err := t.GetTask(a.TaskID); err == nil && task.State == model.TaskWaiting {
				_ = t.Transition(task, model.TaskBlocked, reason, "coordinator")
			}
			if (a.Kind == model.ApprovePublish || a.Kind == model.ApproveCIFix) && run.Status == model.RunRunning {
				_ = t.SetRunStatus(c.RunID, model.RunBlocked, reason)
				t.Emit(model.EvRunStatus, "", "", "coordinator", reason, map[string]any{"status": model.RunBlocked})
			}
		}
		// An agent whose usage limit has reset is free again, whether or not
		// it still has work.
		agents, _ := t.ListAgents(c.RunID)
		for _, a := range agents {
			if a.State == model.AgentWaitingLimit && !now.Before(limitUntil(t, c.RunID, a.ID)) {
				_ = t.SetAgentState(a, model.AgentIdle, "", "")
			}
		}
		if run.Status != model.RunRunning {
			return nil
		}
		// With every task finished the run is only waiting (on publication,
		// CI or a decision); the limits bound agent work, not waiting.
		if tasks, err := t.ListTasks(c.RunID); err == nil && len(tasks) > 0 {
			waiting := activeTurns == 0
			for _, task := range tasks {
				if !task.State.Terminal() {
					waiting = false
				}
			}
			if waiting {
				return nil
			}
		}
		// A session is bounded per request, with no overall time limit.
		turnsUsed, costUsed, _ := t.limitUsage(run)
		timed := !c.Cfg.Limits.MaxRunMinutes.Unlimited() && !c.session()
		var limit, next string
		switch {
		case c.Cfg.Limits.MaxTotalTurns.Reached(turnsUsed) && activeTurns == 0:
			limit = fmt.Sprintf("turn limit reached (%d turns)", c.Cfg.Limits.MaxTotalTurns)
			next = fmt.Sprintf("to continue: crew extend %s --turns 20", c.RunID)
		case timed && run.Elapsed(now) > c.Cfg.Limits.MaxRunMinutes.Minutes():
			limit = fmt.Sprintf("time limit reached (%d minutes)", c.Cfg.Limits.MaxRunMinutes)
			next = fmt.Sprintf("to continue: crew extend %s --minutes 30", c.RunID)
			res.CancelActive = activeTurns > 0
		case c.Cfg.Limits.MaxCostUSD > 0 && run.CostKnown && costUsed >= float64(c.Cfg.Limits.MaxCostUSD):
			limit = fmt.Sprintf("cost limit reached ($%.2f)", c.Cfg.Limits.MaxCostUSD)
			next = fmt.Sprintf("to continue: crew extend %s --cost 5", c.RunID)
			res.CancelActive = activeTurns > 0
		}
		if limit == "" {
			return nil
		}
		res.Reason = limit
		return t.blockRunForLimit(limit, next)
	})
	return res
}

// blockRunForLimit stops scheduling and records unresolved findings and the
// existing work so the operator can decide; next says how to continue.
func (t *Txn) blockRunForLimit(reason, next string) error {
	if next != "" {
		reason += "; " + next
	}
	if err := t.SetRunStatus(t.c.RunID, model.RunBlocked, reason); err != nil {
		return err
	}
	tasks, _ := t.ListTasks(t.c.RunID)
	reviews, _ := t.ListReviews(t.c.RunID)
	var unresolved []string
	var work []string
	for _, task := range tasks {
		if task.Kind != model.KindImplement || task.State.Terminal() {
			continue
		}
		if task.CandidateCommit != "" {
			work = append(work, fmt.Sprintf("#%d candidate %s (revision %d) on %s", task.Seq, short(task.CandidateCommit), task.Revision, t.c.Branch))
		}
		for i := len(reviews) - 1; i >= 0; i-- {
			r := reviews[i]
			if r.TaskID == task.ID && r.Verdict == "changes_requested" {
				for _, f := range r.Findings {
					unresolved = append(unresolved, fmt.Sprintf("#%d [%s] %s %s", task.Seq, f.Severity, f.File, f.Text))
				}
				break
			}
		}
	}
	t.Emit(model.EvLimit, "", "", "coordinator", "run blocked: "+reason+"; scheduling stopped",
		map[string]any{"reason": reason, "unresolved_findings": unresolved, "existing_work": work})
	t.Emit(model.EvRunStatus, "", "", "coordinator", "run blocked: "+reason, map[string]any{"status": model.RunBlocked, "reason": reason})
	return nil
}

// Schedulable describes a turn the runner may start.
type Schedulable struct {
	AgentID string
	TaskID  string
	Purpose string
	Writer  bool
}

// NextTurns lists turns that could start now, in priority order: owner work
// first (by task sequence), then inbox turns for agents with pending
// messages. busyAgents and busyTasks are agents/tasks with active turns.
func (c *Coordinator) NextTurns(busyAgents, busyTasks map[string]bool, checksRunning func(rev string) bool) ([]Schedulable, error) {
	// Read every input in one transaction: a commit landing between separate
	// reads could expose a new message without the task it belongs to.
	var (
		run          *model.Run
		tasks        []*model.Task
		agents       []*model.Agent
		pendingFirst = map[string]string{} // agent name -> task of first pending message
		limited      = map[string]bool{}   // agents waiting out a usage limit
	)
	err := c.St.Tx(func(tx *store.Tx) error {
		var err error
		if run, err = tx.GetRun(c.RunID); err != nil || run.Status != model.RunRunning {
			return err
		}
		if tasks, err = tx.ListTasks(c.RunID); err != nil {
			return err
		}
		if agents, err = tx.ListAgents(c.RunID); err != nil {
			return err
		}
		for _, a := range agents {
			if msgs, err := tx.PendingDeliveries(c.RunID, a.Name); err == nil && len(msgs) > 0 {
				pendingFirst[a.Name] = msgs[0].TaskID
			}
			if a.State == model.AgentWaitingLimit && time.Now().Before(limitUntil(tx, c.RunID, a.ID)) {
				limited[a.ID] = true
			}
		}
		return nil
	})
	if err != nil || run == nil || run.Status != model.RunRunning {
		return nil, err
	}
	byID := map[string]*model.Agent{}
	for _, a := range agents {
		byID[a.ID] = a
	}
	var out []Schedulable
	claimed := map[string]bool{}
	implActive := false
	for _, task := range tasks {
		if task.Kind == model.KindImplement && !task.State.Terminal() && task.State != model.TaskQueued {
			implActive = true
		}
	}
	firstOpenImpl := ""
	for _, task := range tasks {
		if task.Kind == model.KindImplement && !task.State.Terminal() {
			firstOpenImpl = task.ID
			break
		}
	}
	for _, task := range tasks {
		if task.State != model.TaskQueued || busyTasks[task.ID] {
			continue
		}
		a := byID[task.OwnerAgentID]
		if a == nil || busyAgents[a.ID] || claimed[a.ID] || a.State == model.AgentStopped || limited[a.ID] {
			continue
		}
		if task.Attempts > 0 && strings.HasPrefix(task.StateReason, "retrying") {
			backoff := time.Duration(1<<uint(min(task.Attempts, 6))) * 5 * time.Second
			if time.Since(task.UpdatedAt) < backoff {
				continue
			}
		}
		writer := task.Kind == model.KindImplement
		if writer && !c.parallel() {
			// Implementation tasks share one worktree: run them in order.
			// With several developers each part has its own copy.
			if task.ID != firstOpenImpl || (implActive && task.State != model.TaskQueued) {
				continue
			}
		}
		if task.Kind == model.KindReview && checksRunning != nil && checksRunning(task.CandidateCommit) {
			continue
		}
		claimed[a.ID] = true
		out = append(out, Schedulable{AgentID: a.ID, TaskID: task.ID, Purpose: "owner", Writer: writer})
	}
	for _, a := range agents {
		if busyAgents[a.ID] || claimed[a.ID] || a.State == model.AgentStopped || a.State == model.AgentBlocked || limited[a.ID] {
			continue
		}
		taskID, ok := pendingFirst[a.Name]
		if !ok {
			continue
		}
		// An agent with queued owner work gets its messages in that turn.
		ownsQueued := false
		for _, task := range tasks {
			if task.OwnerAgentID == a.ID && task.State == model.TaskQueued {
				ownsQueued = true
			}
		}
		if ownsQueued {
			continue
		}
		// Inbox turns answer messages; they never get write access.
		out = append(out, Schedulable{AgentID: a.ID, TaskID: taskID, Purpose: "inbox"})
	}
	return out, nil
}

// RetryPending reports whether a queued task is only waiting out a retry
// backoff, so the run is not idle.
func (c *Coordinator) RetryPending() bool {
	tasks, err := c.St.ListTasks(c.RunID)
	if err != nil {
		return false
	}
	for _, t := range tasks {
		if t.State == model.TaskQueued && t.Attempts > 0 && strings.HasPrefix(t.StateReason, "retrying") {
			return true
		}
	}
	return false
}

// DelegatePending reports whether a question for the human is with the
// delegate agent. The run is not stuck then: the delegate answers it, or the
// coordinator returns it to the human.
func (c *Coordinator) DelegatePending() bool {
	qs, _ := c.St.ListQuestions(c.RunID, true)
	for _, q := range qs {
		if q.RoutedFrom != "" && !q.Escalated && q.Addressee != model.HumanName {
			return true
		}
	}
	return false
}

// WaitDeferred reports whether an idle run is only waiting for an agent: one
// is waiting out a usage limit, or a question is with the delegate. When the
// team delegates its questions, a question that already reached the operator
// or a pending approval is actionable now, so it is reported instead of being
// held back by an agent's wait (a delegate that is itself limited, say).
func (c *Coordinator) WaitDeferred() bool {
	if c.delegate() != "" {
		if q, a := c.WaitingForHuman(); q+a > 0 {
			return false
		}
	}
	return c.LimitPending() || c.DelegatePending()
}

// WaitingForHuman reports open human questions and pending approvals.
func (c *Coordinator) WaitingForHuman() (questions, approvals int) {
	qs, _ := c.St.ListQuestions(c.RunID, true)
	for _, q := range qs {
		if q.Addressee == model.HumanName {
			questions++
		}
	}
	aps, _ := c.St.ListApprovals(c.RunID, true)
	approvals = len(aps)
	return
}
