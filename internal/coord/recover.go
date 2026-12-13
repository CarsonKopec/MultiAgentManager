package coord

import (
	"context"
	"fmt"
	"strings"
	"time"

	"crew/internal/execm"
	"crew/internal/model"
)

// Reconcile repairs state left by a runner that stopped unexpectedly:
// interrupted turns, expired leases, undelivered messages, orphaned
// processes, running checks, pending tool approvals and the workspace.
// It reports what it found before any further scheduling.
func (c *Coordinator) Reconcile(ctx context.Context) ([]string, error) {
	var notes []string
	turns, err := c.St.ListTurns(c.RunID, "running")
	if err != nil {
		return nil, err
	}
	type wsState struct {
		dirty        bool
		status, head string
	}
	states := map[string]wsState{}
	if all, err := c.St.ListTasks(c.RunID); err == nil {
		for _, task := range all {
			if task.Kind == model.KindImplement && task.State == model.TaskRunning {
				ws := c.TaskWS(task)
				d, st := ws.Dirty(ctx)
				h, _ := ws.Head(ctx)
				states[task.ID] = wsState{d, st, h}
			}
		}
	}
	err = c.Update(func(t *Txn) error {
		for _, turn := range turns {
			if turn.PID > 0 && execm.Alive(turn.PID) {
				execm.KillTree(turn.PID)
				notes = append(notes, fmt.Sprintf("terminated orphaned backend process %d from turn %s", turn.PID, turn.ID))
			}
			now := time.Now().UTC()
			turn.Status = "interrupted"
			turn.EndedAt = &now
			turn.Error = "runner stopped during the turn"
			turn.FailureKind = "interrupted"
			if err := t.FinishTurn(turn); err != nil {
				return err
			}
			if n, _ := t.RequeueDeliveries(c.RunID, turn.ID); n > 0 {
				notes = append(notes, fmt.Sprintf("re-queued %d message delivery(ies) from interrupted turn %s", n, turn.ID))
			}
		}
		tasks, err := t.ListTasks(c.RunID)
		if err != nil {
			return err
		}
		for _, task := range tasks {
			if task.State != model.TaskRunning {
				continue
			}
			if strings.HasPrefix(task.LeaseOwner, c.Instance+"/") {
				continue
			}
			reason := "previous turn interrupted by runner restart"
			if task.Kind == model.KindImplement {
				ws := states[task.ID]
				dirty, status, head := ws.dirty, ws.status, ws.head
				if dirty {
					reason += "; workspace has uncommitted changes"
					t.Emit(model.EvWorkspace, task.ID, "", "coordinator",
						fmt.Sprintf("interrupted turn left uncommitted changes at %s", short(head)),
						map[string]any{"head": head, "status": limit(status, 8000)})
					notes = append(notes, fmt.Sprintf("task #%d: workspace at %s has uncommitted changes from the interrupted turn:\n%s", task.Seq, short(head), limit(status, 2000)))
				} else {
					notes = append(notes, fmt.Sprintf("task #%d: workspace clean at %s", task.Seq, short(head)))
				}
			}
			if task.Attempts > 0 {
				task.Attempts--
			}
			if err := t.Transition(task, model.TaskQueued, reason, "coordinator"); err != nil {
				return err
			}
		}
		agents, _ := t.ListAgents(c.RunID)
		for _, a := range agents {
			if a.State == model.AgentRunning || a.State == model.AgentWaitingApproval {
				_ = t.SetAgentState(a, model.AgentIdle, "reconciled after restart", "")
			}
			// Messages the operator sent a blocked agent before messages
			// woke agents would otherwise never be delivered.
			if a.State == model.AgentBlocked {
				msgs, _ := t.PendingDeliveries(c.RunID, a.Name)
				for _, m := range msgs {
					if m.Sender == model.HumanName {
						if err := t.wake(a.Name, "a message from the human was waiting"); err != nil {
							return err
						}
						notes = append(notes, fmt.Sprintf("%s was blocked with a message from the human waiting; it gets a turn to read it", a.Name))
						break
					}
				}
			}
		}
		if n, _ := t.MarkRunningChecks(c.RunID, model.CheckError, "interrupted by runner restart"); n > 0 {
			notes = append(notes, fmt.Sprintf("%d running check(s) marked as interrupted; their results are unknown", n))
		}
		aps, _ := t.ListApprovals(c.RunID, true)
		for _, a := range aps {
			if a.Kind == model.ApproveTool {
				_ = t.Tx.DecideApproval(a.ID, model.ApprovalExpired, "coordinator", "requesting tool call ended with the runner", "")
			}
		}
		ext, _ := t.ListExternal(c.RunID)
		for _, x := range ext {
			if x.Kind == "apply" && x.Status == "in_progress" {
				// git either merged or not; the run page reads the repository.
				_ = t.SetExternalStatus(x.ID, "failed", `{"message":"interrupted when the runner stopped"}`)
				continue
			}
			if x.Status == "in_progress" || x.Status == "pending" {
				notes = append(notes, fmt.Sprintf("external action %s (%s) was %s; it will be reconciled against the remote before any retry", x.ID, x.Kind, x.Status))
			}
		}
		if len(notes) > 0 {
			t.Emit(model.EvRunReconciled, "", "", "coordinator", "recovered after restart: "+fmt.Sprint(len(notes))+" item(s)", map[string]any{"notes": notes})
		}
		return nil
	})
	if err != nil {
		return notes, err
	}
	// Parts approved just before the runner stopped are merged now.
	for _, id := range c.pendingIntegrations() {
		c.integrate(id)
		notes = append(notes, "merged an approved part into "+c.Branch+" that was waiting when the runner stopped")
	}
	return notes, nil
}

// PendingExternal returns the approval id of a publication that was in
// flight when the runner stopped, if any.
func (c *Coordinator) PendingExternal() string {
	ext, _ := c.St.ListExternal(c.RunID)
	for _, x := range ext {
		if x.Status == "in_progress" || x.Status == "pending" || x.Status == "uncertain" {
			var req struct {
				Approval string `json:"approval_id"`
			}
			_ = jsonUnmarshal(x.Request, &req)
			if req.Approval != "" {
				return req.Approval
			}
		}
	}
	return ""
}
