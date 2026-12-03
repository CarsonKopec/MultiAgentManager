package coord

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"crew/internal/ids"
	"crew/internal/model"
	"crew/internal/workspace"
)

func (t *Txn) requestApproval(ap *model.Approval, ttl time.Duration) error {
	ap.Binding = ids.Hash(string(ap.Kind), ap.Action, ap.Target, string(ap.Args), ap.Revision)
	ap.CreatedAt = time.Now().UTC()
	if ttl > 0 {
		exp := ap.CreatedAt.Add(ttl)
		ap.ExpiresAt = &exp
	}
	if err := t.InsertApproval(ap); err != nil {
		return err
	}
	t.Emit(model.EvApprovalRequest, ap.TaskID, "", ap.Requester, fmt.Sprintf("approval requested (%s): %s", ap.Kind, ap.Action), ap)
	return nil
}

// ---- approvals ----------------------------------------------------------

// DecideApproval records a human decision. For plans, edited replaces the
// plan body (the edited plan becomes a new version authored by the human).
func (c *Coordinator) DecideApproval(id string, approve bool, note, edited, actor string) error {
	var publish bool
	err := c.Update(func(t *Txn) error {
		ap, err := t.GetApproval(id)
		if err != nil || ap.RunID != c.RunID {
			return fmt.Errorf("unknown approval %q", id)
		}
		if ap.Status != model.ApprovalPending {
			return fmt.Errorf("approval %s is already %s", id, ap.Status)
		}
		if ap.ExpiresAt != nil && time.Now().After(*ap.ExpiresAt) {
			_ = t.Tx.DecideApproval(id, model.ApprovalExpired, "coordinator", "expired", "")
			return fmt.Errorf("approval %s expired; a new request is required", id)
		}
		status := model.ApprovalRejected
		if approve {
			status = model.ApprovalApproved
		}
		if err := t.Tx.DecideApproval(id, status, actor, c.Red.String(note), c.Red.String(edited)); err != nil {
			return err
		}
		t.Emit(model.EvApprovalDecided, ap.TaskID, "", actor, fmt.Sprintf("%s %s: %s", actor, status, ap.Action),
			map[string]any{"approval_id": id, "status": status, "note": note, "edited": edited != ""})
		var msgBody string
		if approve {
			msgBody = fmt.Sprintf("APPROVED: %s", ap.Action)
		} else {
			msgBody = fmt.Sprintf("REJECTED: %s", ap.Action)
		}
		if note != "" {
			msgBody += "\nNote: " + note
		}
		switch ap.Kind {
		case model.ApprovePlan:
			task, err := t.GetTask(ap.TaskID)
			if err != nil {
				return err
			}
			var args struct {
				Version int `json:"plan_version"`
			}
			_ = json.Unmarshal(ap.Args, &args)
			plans, err := t.ListPlans(c.RunID)
			if err != nil {
				return err
			}
			var plan *model.Plan
			for _, p := range plans {
				if p.Version == args.Version {
					plan = p
				}
			}
			if plan == nil || plan.Status != "proposed" {
				return fmt.Errorf("plan v%d is no longer the proposed plan", args.Version)
			}
			planner := t.agentName(task.OwnerAgentID)
			if _, _, err := t.postMessage(&model.Message{TaskID: task.ID, Sender: model.HumanName, Recipient: planner,
				Type: model.MsgDecision, Body: msgBody, IdempotencyKey: "decision-" + id}); err != nil {
				return err
			}
			if !approve {
				_ = t.SetPlanStatus(c.RunID, plan.Version, "rejected")
				task.IdleTurns = 0
				return t.Transition(task, model.TaskQueued, "plan rejected; revise and resubmit", actor)
			}
			if strings.TrimSpace(edited) != "" && strings.TrimSpace(edited) != strings.TrimSpace(plan.Body) {
				_ = t.SetPlanStatus(c.RunID, plan.Version, "superseded")
				v, err := t.NextPlanVersion(c.RunID)
				if err != nil {
					return err
				}
				np := &model.Plan{ID: ids.New("plan"), RunID: c.RunID, TaskID: task.ID, Version: v, Author: plan.Author,
					Summary: plan.Summary + " (edited by " + actor + ")", Body: c.Red.String(edited), Criteria: plan.Criteria,
					Status: "proposed", EditedBy: actor, CreatedAt: time.Now().UTC()}
				if err := t.InsertPlan(np); err != nil {
					return err
				}
				t.Emit(model.EvPlanProposed, task.ID, "", actor, fmt.Sprintf("plan v%d edited by %s", v, actor), np)
				plan = np
			}
			return t.approvePlan(task, plan, actor)
		case model.ApprovePublish:
			if approve {
				publish = true
				return nil
			}
			return t.finishRun(model.RunCompleted, "completed; draft pull request declined by "+actor)
		case model.ApproveCIFix:
			if approve {
				return t.ciFixFor(ap.Revision)
			}
			run, err := t.GetRun(c.RunID)
			if err != nil {
				return err
			}
			return t.finishRun(model.RunCompleted, fmt.Sprintf("completed; draft pull request %s; CI failed and %s chose not to fix it", run.PRURL, actor))
		case model.ApproveTool:
			// The waiting tool call observes the decision.
		}
		return nil
	})
	if err != nil {
		return err
	}
	c.signalApproval(id)
	if publish {
		go c.Publish(context.Background(), id)
	}
	return nil
}

func (c *Coordinator) signalApproval(id string) {
	c.approvalWaitMu.Lock()
	if ch, ok := c.approvalWait[id]; ok {
		close(ch)
		delete(c.approvalWait, id)
	}
	c.approvalWaitMu.Unlock()
}

// RequestToolApproval asks the human to approve a native tool action and
// blocks until a decision, expiry, or cancellation.
func (c *Coordinator) RequestToolApproval(ctx context.Context, caller Caller, action, target string, args json.RawMessage) (bool, string) {
	ap := &model.Approval{ID: ids.New("ap"), RunID: c.RunID, TaskID: caller.TaskID, Kind: model.ApproveTool,
		Action: action, Target: target, Args: args, Revision: c.headOrEmpty(caller.Workdir), Requester: caller.Agent.Name, Status: model.ApprovalPending}
	ch := make(chan struct{})
	c.approvalWaitMu.Lock()
	c.approvalWait[ap.ID] = ch
	c.approvalWaitMu.Unlock()
	if err := c.Update(func(t *Txn) error {
		if err := t.requestApproval(ap, 15*time.Minute); err != nil {
			return err
		}
		a, err := t.GetAgent(caller.Agent.ID)
		if err != nil {
			return err
		}
		return t.SetAgentState(a, model.AgentWaitingApproval, action, caller.TaskID)
	}); err != nil {
		return false, err.Error()
	}
	defer func() {
		_ = c.Update(func(t *Txn) error {
			a, err := t.GetAgent(caller.Agent.ID)
			if err != nil {
				return err
			}
			if a.State == model.AgentWaitingApproval {
				return t.SetAgentState(a, model.AgentRunning, "", caller.TaskID)
			}
			return nil
		})
	}()
	timer := time.NewTimer(15 * time.Minute)
	defer timer.Stop()
	select {
	case <-ch:
	case <-ctx.Done():
		_ = c.St.DecideApproval(ap.ID, model.ApprovalExpired, "coordinator", "turn cancelled", "")
		c.LogEvent(model.EvApprovalDecided, caller.TaskID, "", "coordinator", "approval expired: turn cancelled", map[string]any{"approval_id": ap.ID})
		return false, "the turn was cancelled"
	case <-timer.C:
		_ = c.St.DecideApproval(ap.ID, model.ApprovalExpired, "coordinator", "timed out", "")
		c.LogEvent(model.EvApprovalDecided, caller.TaskID, "", "coordinator", "approval expired without a decision", map[string]any{"approval_id": ap.ID})
		return false, "no decision within 15 minutes"
	}
	got, err := c.St.GetApproval(ap.ID)
	if err != nil {
		return false, err.Error()
	}
	return got.Status == model.ApprovalApproved, got.Note
}

func (c *Coordinator) headOrEmpty(dir string) string {
	if dir == "" {
		return ""
	}
	h, _ := workspace.Git(context.Background(), dir, "rev-parse", "HEAD")
	return h
}
