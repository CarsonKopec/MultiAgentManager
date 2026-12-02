package coord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"crew/internal/docref"
	"crew/internal/ids"
	"crew/internal/model"
	"crew/internal/store"
	"crew/internal/tools"
	"crew/internal/workspace"
)

// ---- planning -----------------------------------------------------------

// SubmitPlan records a proposed plan and requests approval when required.
func (c *Coordinator) SubmitPlan(caller Caller, summary, body string, criteria []string) tools.Result {
	var res tools.Result
	err := c.Update(func(t *Txn) error {
		task, err := t.GetTask(caller.TaskID)
		if err != nil || task.Kind != model.KindPlan {
			return errors.New("submit_plan is only valid during a planning task turn")
		}
		if task.OwnerAgentID != caller.Agent.ID {
			return fmt.Errorf("you do not own planning task #%d", task.Seq)
		}
		if task.State != model.TaskRunning {
			return fmt.Errorf("planning task #%d is %s; a plan was already submitted", task.Seq, task.State)
		}
		v, err := t.NextPlanVersion(c.RunID)
		if err != nil {
			return err
		}
		if plans, _ := t.ListPlans(c.RunID); plans != nil {
			for _, p := range plans {
				if p.Status == "proposed" {
					_ = t.SetPlanStatus(c.RunID, p.Version, "superseded")
				}
			}
		}
		p := &model.Plan{ID: ids.New("plan"), RunID: c.RunID, TaskID: task.ID, Version: v, Author: caller.Agent.Name,
			Summary: c.Red.String(summary), Body: c.Red.String(body), Criteria: criteria, Status: "proposed", CreatedAt: time.Now().UTC()}
		if err := t.InsertPlan(p); err != nil {
			return err
		}
		task.PlanVersion = v
		t.Emit(model.EvPlanProposed, task.ID, caller.Agent.ID, caller.Agent.Name, fmt.Sprintf("plan v%d proposed: %s", v, firstLine(summary, 100)), p)
		if *c.Cfg.Workflow.ApprovePlan {
			args, _ := json.Marshal(map[string]any{"plan_version": v, "plan_sha256": sha([]byte(p.Body))})
			ap := &model.Approval{ID: ids.New("ap"), RunID: c.RunID, TaskID: task.ID, Kind: model.ApprovePlan,
				Action: fmt.Sprintf("Approve plan v%d and start implementation", v), Target: c.Branch, Args: args,
				Revision: c.Base, Requester: caller.Agent.Name, Status: model.ApprovalPending}
			if err := t.requestApproval(ap, 24*time.Hour); err != nil {
				return err
			}
			if err := t.Transition(task, model.TaskWaiting, "awaiting plan approval", caller.Agent.Name); err != nil {
				return err
			}
			res = tools.OK("Plan v%d recorded and sent to the human for approval (approval %s). Your planning work is done: end your turn now.", v, ap.ID)
			return nil
		}
		if err := t.approvePlan(task, p, "policy"); err != nil {
			return err
		}
		res = tools.OK("Plan v%d recorded and approved by policy. Implementation is assigned to the developer. End your turn now.", v)
		return nil
	})
	if err != nil {
		return tools.Errorf("%v", err)
	}
	return res
}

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

// approvePlan marks the plan approved, completes planning and creates the
// implementation task owned by the developer.
func (t *Txn) approvePlan(planTask *model.Task, p *model.Plan, actor string) error {
	if err := t.SetPlanStatus(t.c.RunID, p.Version, "approved"); err != nil {
		return err
	}
	planTask.PlanVersion = p.Version
	if err := t.Transition(planTask, model.TaskCompleted, fmt.Sprintf("plan v%d approved by %s", p.Version, actor), actor); err != nil {
		return err
	}
	t.Emit(model.EvPlanApproved, planTask.ID, "", actor, fmt.Sprintf("plan v%d approved by %s", p.Version, actor), map[string]any{"version": p.Version})
	devName := t.c.Cfg.AgentsByRole("developer")
	if len(devName) == 0 {
		return errors.New("no developer configured")
	}
	dev, err := t.GetAgentByName(t.c.RunID, devName[0])
	if err != nil {
		return err
	}
	seq, err := t.NextTaskSeq(t.c.RunID)
	if err != nil {
		return err
	}
	title := strings.TrimPrefix(planTask.Title, "Plan: ")
	impl := &model.Task{ID: ids.New("t"), RunID: t.c.RunID, ParentID: planTask.ID, Seq: seq, Kind: model.KindImplement,
		Title: "Implement: " + title, Description: planTask.Description, State: model.TaskQueued, OwnerAgentID: dev.ID, PlanVersion: p.Version}
	if err := t.InsertTask(impl); err != nil {
		return err
	}
	if err := t.InsertAssignment(ids.New("asg"), t.c.RunID, impl.ID, dev.ID, "plan approved", actor); err != nil {
		return err
	}
	t.Emit(model.EvTaskCreated, impl.ID, dev.ID, actor, fmt.Sprintf("#%d implement created for %s", seq, dev.Name), impl)
	planner := t.agentName(planTask.OwnerAgentID)
	_, _, err = t.postMessage(&model.Message{TaskID: impl.ID, Sender: planner, Recipient: dev.Name, Type: model.MsgHandoff,
		Body:           fmt.Sprintf("Plan v%d approved by %s. You own the implementation.\n\n%s", p.Version, actor, p.Summary),
		IdempotencyKey: fmt.Sprintf("plan-approved-%d", p.Version)})
	return err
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

// ---- candidates and review ----------------------------------------------

// SubmitForReview records the worktree as a candidate commit and creates a
// review task bound to that exact revision.
func (c *Coordinator) SubmitForReview(ctx context.Context, caller Caller, summary string) tools.Result {
	task, err := c.St.GetTask(caller.TaskID)
	if err != nil || task.Kind != model.KindImplement {
		return tools.Errorf("submit_for_review is only valid during an implementation task turn")
	}
	if task.OwnerAgentID != caller.Agent.ID {
		return tools.Errorf("you do not own task #%d", task.Seq)
	}
	if task.State != model.TaskRunning {
		return tools.Errorf("task #%d is %s; it can only be submitted while you are working on it", task.Seq, task.State)
	}
	if !caller.Writable {
		return tools.Errorf("this turn has no write access to the run workspace")
	}
	msg := fmt.Sprintf("crew: %s (revision %d)\n\n%s\n\nRun: %s\nTask: #%d", strings.TrimPrefix(task.Title, "Implement: "), task.Revision+1, summary, c.RunID, task.Seq)
	commit, err := c.WS.CommitCandidate(ctx, c.Red.String(msg), caller.Agent.Name)
	if errors.Is(err, workspace.ErrNoChanges) {
		head, _ := c.WS.Head(ctx)
		if head == c.Base || head == task.CandidateCommit {
			return tools.Errorf("there are no changes since the last candidate; make the changes first. If the approved plan needs no repository changes (an answer, analysis or advice), deliver it with submit_report instead")
		}
		commit = head
	} else if err != nil {
		return tools.Errorf("could not record the candidate commit: %v", err)
	}
	diff, _ := c.WS.Diff(ctx, c.Base, commit)
	var reviewTasks []*model.Task
	err = c.Update(func(t *Txn) error {
		task, err := t.GetTask(task.ID)
		if err != nil {
			return err
		}
		if task.State != model.TaskRunning || task.OwnerAgentID != caller.Agent.ID {
			return fmt.Errorf("task #%d changed state while committing (%s)", task.Seq, task.State)
		}
		task.CandidateCommit = commit
		task.ReviewedCommit = ""
		task.Revision++
		task.IdleTurns = 0
		art, err := t.SaveArtifact(task.ID, "patch", commit, []byte(diff))
		if err != nil {
			return err
		}
		if err := t.Transition(task, model.TaskReadyForReview, fmt.Sprintf("candidate %s (revision %d)", commit[:10], task.Revision), caller.Agent.Name); err != nil {
			return err
		}
		t.Emit(model.EvCommit, task.ID, caller.Agent.ID, caller.Agent.Name, fmt.Sprintf("candidate commit %s (revision %d)", commit[:10], task.Revision),
			map[string]any{"commit": commit, "revision": task.Revision, "patch_artifact": art.ID, "summary": summary})
		// A new candidate invalidates approvals tied to older candidates.
		if aps, err := t.ListApprovals(c.RunID, true); err == nil {
			for _, a := range aps {
				if a.Kind == model.ApprovePublish && a.Revision != commit {
					_ = t.Tx.DecideApproval(a.ID, model.ApprovalExpired, "coordinator", "superseded by "+commit[:10], "")
				}
			}
		}
		reviewTasks, err = t.createReviewTasks(task, summary, art.ID)
		return err
	})
	if err != nil {
		return tools.Errorf("%v", err)
	}
	c.startRequiredChecks(task.ID, commit)
	var who []string
	for _, rt := range reviewTasks {
		who = append(who, fmt.Sprintf("#%d %s", rt.Seq, c.AgentName(rt.OwnerAgentID)))
	}
	return tools.OK("Candidate commit %s (revision %d) recorded. Review requested from %s. Your turn is done: end it now. You will be resumed if changes are requested.",
		commit[:10], task.Revision+1, strings.Join(who, ", "))
}

// SubmitReport delivers a written report as the candidate when the approved
// plan needs no repository changes. The report is bound to an empty commit so
// reviews, approvals and the run history stay tied to an exact revision, and
// it is reviewed like any other candidate.
func (c *Coordinator) SubmitReport(ctx context.Context, caller Caller, summary, report string) tools.Result {
	task, err := c.St.GetTask(caller.TaskID)
	if err != nil || task.Kind != model.KindImplement {
		return tools.Errorf("submit_report is only valid during an implementation task turn")
	}
	if task.OwnerAgentID != caller.Agent.ID {
		return tools.Errorf("you do not own task #%d", task.Seq)
	}
	if task.State != model.TaskRunning {
		return tools.Errorf("task #%d is %s; it can only be submitted while you are working on it", task.Seq, task.State)
	}
	if !caller.Writable {
		return tools.Errorf("this turn has no write access to the run workspace")
	}
	if strings.TrimSpace(report) == "" {
		return tools.Errorf("the report is empty; pass the complete report in Markdown")
	}
	if dirty, st := c.WS.Dirty(ctx); dirty {
		return tools.Errorf("the workspace has uncommitted changes:\n%s\nA report must leave the repository unchanged: revert these changes, or submit them with submit_for_review", limit(st, 2000))
	}
	head, err := c.WS.Head(ctx)
	if err != nil {
		return tools.Errorf("cannot read the workspace revision: %v", err)
	}
	if diff, _ := c.WS.Diff(ctx, c.Base, head); strings.TrimSpace(diff) != "" {
		return tools.Errorf("the branch already changes files since the base commit; submit those changes with submit_for_review and put the analysis in its summary")
	}
	msg := fmt.Sprintf("crew: report for %s (revision %d)\n\n%s\n\nRun: %s\nTask: #%d", strings.TrimPrefix(task.Title, "Implement: "), task.Revision+1, summary, c.RunID, task.Seq)
	commit, err := c.WS.CommitEmpty(ctx, c.Red.String(msg), caller.Agent.Name)
	if err != nil {
		return tools.Errorf("could not record the report revision: %v", err)
	}
	var reviewTasks []*model.Task
	err = c.Update(func(t *Txn) error {
		task, err := t.GetTask(task.ID)
		if err != nil {
			return err
		}
		if task.State != model.TaskRunning || task.OwnerAgentID != caller.Agent.ID {
			return fmt.Errorf("task #%d changed state while recording the report (%s)", task.Seq, task.State)
		}
		task.CandidateCommit = commit
		task.ReviewedCommit = ""
		task.Revision++
		task.IdleTurns = 0
		art, err := t.SaveArtifact(task.ID, "report", commit, []byte(report))
		if err != nil {
			return err
		}
		if err := t.Transition(task, model.TaskReadyForReview, fmt.Sprintf("report (revision %d)", task.Revision), caller.Agent.Name); err != nil {
			return err
		}
		t.Emit(model.EvReport, task.ID, caller.Agent.ID, caller.Agent.Name, fmt.Sprintf("report submitted as revision %d (%s): %s", task.Revision, humanBytes(len(report)), firstLine(summary, 120)),
			map[string]any{"commit": commit, "revision": task.Revision, "artifact": art.ID, "summary": c.Red.String(summary), "text": c.Red.String(report)})
		if aps, err := t.ListApprovals(c.RunID, true); err == nil {
			for _, a := range aps {
				if a.Kind == model.ApprovePublish && a.Revision != commit {
					_ = t.Tx.DecideApproval(a.ID, model.ApprovalExpired, "coordinator", "superseded by "+commit[:10], "")
				}
			}
		}
		reviewTasks, err = t.createReviewTasks(task, summary, art.ID)
		return err
	})
	if err != nil {
		return tools.Errorf("%v", err)
	}
	var who []string
	for _, rt := range reviewTasks {
		who = append(who, fmt.Sprintf("#%d %s", rt.Seq, c.AgentName(rt.OwnerAgentID)))
	}
	return tools.OK("Report recorded as revision %d. Review requested from %s. Your turn is done: end it now. You will be resumed if changes are requested.",
		task.Revision+1, strings.Join(who, ", "))
}

// artifactLister is satisfied by the store and by transactions.
type artifactLister interface {
	ListArtifacts(runID string) ([]*model.Artifact, error)
}

// reportFor returns the report bound to a candidate revision, or nil when the
// candidate is a code change.
func (c *Coordinator) reportFor(q artifactLister, rev string) *model.Artifact {
	if rev == "" {
		return nil
	}
	arts, _ := q.ListArtifacts(c.RunID)
	for i := len(arts) - 1; i >= 0; i-- {
		if arts[i].Kind == "report" && arts[i].Revision == rev {
			return arts[i]
		}
	}
	return nil
}

// readReport returns a report's text, truncated to n bytes.
func readReport(a *model.Artifact, n int) string {
	b, err := os.ReadFile(a.Path)
	if err != nil {
		return "(the report could not be read: " + err.Error() + ")"
	}
	return limit(string(b), n)
}

func humanBytes(n int) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.1f KB", float64(n)/1024)
}

// createReviewTasks creates one review task per reviewer agent, all bound to
// the same candidate commit. With several reviewers (often the same provider
// on different models) they form a review panel decided by
// workflow.review_quorum once every member has submitted a verdict.
func (t *Txn) createReviewTasks(impl *model.Task, summary, patchArtifact string) ([]*model.Task, error) {
	names := t.c.Cfg.AgentsByRole("reviewer")
	if len(names) == 0 {
		return nil, errors.New("no reviewer configured")
	}
	dev := t.agentName(impl.OwnerAgentID)
	var arts []string
	if patchArtifact != "" {
		arts = []string{patchArtifact}
	}
	panel := len(names) > 1
	var out []*model.Task
	for _, name := range names {
		rev, err := t.GetAgentByName(t.c.RunID, name)
		if err != nil {
			return nil, err
		}
		seq, err := t.NextTaskSeq(t.c.RunID)
		if err != nil {
			return nil, err
		}
		title := fmt.Sprintf("Review #%d revision %d", impl.Seq, impl.Revision)
		if panel {
			title += " (" + rev.Name + ")"
		}
		rt := &model.Task{ID: ids.New("t"), RunID: t.c.RunID, ParentID: impl.ID, Seq: seq, Kind: model.KindReview,
			Title: title, Description: summary, State: model.TaskQueued, OwnerAgentID: rev.ID, PlanVersion: impl.PlanVersion,
			Revision: impl.Revision, CandidateCommit: impl.CandidateCommit}
		if err := t.InsertTask(rt); err != nil {
			return nil, err
		}
		if err := t.InsertAssignment(ids.New("asg"), t.c.RunID, rt.ID, rev.ID, "review requested", "coordinator"); err != nil {
			return nil, err
		}
		t.Emit(model.EvTaskCreated, rt.ID, rev.ID, "coordinator", fmt.Sprintf("#%d review of %s created for %s", seq, impl.CandidateCommit[:10], rev.Name), rt)
		body := fmt.Sprintf("Review requested for task #%d, revision %d, commit %s.\n\n%s", impl.Seq, impl.Revision, impl.CandidateCommit, summary)
		if t.c.reportFor(t, impl.CandidateCommit) != nil {
			body = fmt.Sprintf("Review requested for the report on task #%d, revision %d. The report is in your task brief; it changes no files.\n\n%s", impl.Seq, impl.Revision, summary)
		}
		if panel {
			body += fmt.Sprintf("\n\nYou are one of %d reviewers on a panel (quorum: %s). Review independently; the panel decides once every reviewer has submitted.", len(names), t.c.Cfg.Workflow.ReviewQuorum)
		}
		if _, _, err := t.postMessage(&model.Message{TaskID: rt.ID, Sender: dev, Recipient: rev.Name, Type: model.MsgMessage,
			Body: body, Artifacts: arts, IdempotencyKey: "review-request-" + impl.CandidateCommit + "-" + rev.Name}); err != nil {
			return nil, err
		}
		out = append(out, rt)
	}
	return out, nil
}

// panelApproved applies the review quorum to submitted verdicts.
func panelApproved(quorum string, approvals, submitted int) bool {
	if submitted == 0 {
		return false
	}
	switch quorum {
	case "any":
		return approvals >= 1
	case "majority":
		return approvals*2 > submitted
	}
	return approvals == submitted
}

// GateStatus explains whether a revision satisfies the check requirements.
type GateStatus struct {
	OK       bool     `json:"ok"`
	Problems []string `json:"problems,omitempty"`
	Passed   int      `json:"passed"`
	Pending  int      `json:"pending"`
}

// CheckGate evaluates checks recorded for a revision.
func (c *Coordinator) CheckGate(q *store.Q, revision string) GateStatus {
	checks, _ := q.ListChecks(c.RunID)
	g := GateStatus{OK: true}
	latestRequired := map[string]*model.Check{}
	for _, ch := range checks {
		if ch.Revision != revision {
			continue
		}
		switch ch.Status {
		case model.CheckPassed:
			g.Passed++
		case model.CheckRunning:
			g.Pending++
		}
		if ch.Required {
			latestRequired[ch.Command] = ch
		}
	}
	for _, cmd := range c.Cfg.Workflow.Checks {
		ch := latestRequired[cmd]
		switch {
		case ch == nil:
			g.OK = false
			g.Problems = append(g.Problems, fmt.Sprintf("required check %q has not run on %s", cmd, short(revision)))
		case ch.Status == model.CheckRunning:
			g.OK = false
			g.Problems = append(g.Problems, fmt.Sprintf("required check %q is still running", cmd))
		case ch.Status != model.CheckPassed:
			g.OK = false
			g.Problems = append(g.Problems, fmt.Sprintf("required check %q %s on %s", cmd, ch.Status, short(revision)))
		}
	}
	if *c.Cfg.Workflow.RequireChecks && g.Passed == 0 {
		g.OK = false
		g.Problems = append(g.Problems, fmt.Sprintf("no passing check is recorded for revision %s; run run_check first", short(revision)))
	}
	return g
}

// short abbreviates a commit hash, keeping a "+wip-…" workspace suffix.
func short(s string) string {
	base, suffix := s, ""
	if i := strings.Index(s, "+"); i >= 0 {
		base, suffix = s[:i], s[i:]
	}
	if len(base) > 10 {
		base = base[:10]
	}
	return base + suffix
}

// SubmitReview records a verdict on the reviewed revision and advances the
// implementation task.
func (c *Coordinator) SubmitReview(ctx context.Context, caller Caller, verdict, summary string, findings []model.Finding) tools.Result {
	rt, err := c.St.GetTask(caller.TaskID)
	if err != nil || rt.Kind != model.KindReview {
		return tools.Errorf("submit_review is only valid during a review task turn")
	}
	if rt.OwnerAgentID != caller.Agent.ID || rt.State != model.TaskRunning {
		return tools.Errorf("you are not actively reviewing task #%d", rt.Seq)
	}
	parent, err := c.St.GetTask(rt.ParentID)
	if err != nil {
		return tools.Errorf("review task has no implementation task")
	}
	rev := rt.CandidateCommit
	if parent.CandidateCommit != rev {
		return tools.Errorf("revision %s was superseded by %s; this review is obsolete", short(rev), short(parent.CandidateCommit))
	}
	// Workspace state is inspected outside the lock; a change after the
	// candidate invalidates the review.
	head, _ := c.WS.Head(ctx)
	dirty, _ := c.WS.Dirty(ctx)
	// A report changes no files, so there is nothing for checks to verify.
	if verdict == "approve" && c.reportFor(&c.St.Q, rev) == nil {
		if g := c.CheckGate(&c.St.Q, rev); !g.OK {
			return tools.Errorf("cannot approve revision %s yet:\n- %s", short(rev), strings.Join(g.Problems, "\n- "))
		}
	}
	var out tools.Result
	err = c.Update(func(t *Txn) error {
		rt, err := t.GetTask(rt.ID)
		if err != nil {
			return err
		}
		parent, err := t.GetTask(parent.ID)
		if err != nil {
			return err
		}
		r := &model.Review{ID: ids.New("rev"), RunID: c.RunID, TaskID: parent.ID, Revision: rev, Reviewer: caller.Agent.Name,
			Verdict: verdict, Summary: c.Red.String(summary), Findings: findings, CreatedAt: time.Now().UTC()}
		if err := t.InsertReview(r); err != nil {
			return err
		}
		t.Emit(model.EvReview, parent.ID, caller.Agent.ID, caller.Agent.Name,
			fmt.Sprintf("review of %s: %s (%d findings)", short(rev), verdict, len(findings)), r)
		if err := t.Transition(rt, model.TaskCompleted, "verdict: "+verdict, caller.Agent.Name); err != nil {
			return err
		}
		// The panel is every review task for this candidate. It decides only
		// once each member has submitted (or was cancelled).
		tasks, err := t.ListTasks(c.RunID)
		if err != nil {
			return err
		}
		pending, members := 0, 0
		for _, x := range tasks {
			if x.Kind == model.KindReview && x.ParentID == parent.ID && x.CandidateCommit == rev {
				members++
				if !x.State.Terminal() {
					pending++
				}
			}
		}
		if pending > 0 {
			t.Emit(model.EvLog, parent.ID, caller.Agent.ID, "coordinator",
				fmt.Sprintf("review panel on %s: %s from %s; waiting for %d of %d reviewer(s)", short(rev), verdict, caller.Agent.Name, pending, members), nil)
			out = tools.OK("Review recorded. %d of %d panel reviewer(s) have not submitted yet; the panel decides when all have. End your turn.", pending, members)
			return nil
		}
		all, err := t.ListReviews(c.RunID)
		if err != nil {
			return err
		}
		var panel []*model.Review
		approvals := 0
		for _, x := range all {
			if x.TaskID == parent.ID && x.Revision == rev {
				panel = append(panel, x)
				if x.Verdict == "approve" {
					approvals++
				}
			}
		}
		quorum := c.Cfg.Workflow.ReviewQuorum
		approved := panelApproved(quorum, approvals, len(panel))
		if len(panel) > 1 {
			decision := "changes requested"
			if approved {
				decision = "approved"
			}
			t.Emit(model.EvReview, parent.ID, "", "coordinator",
				fmt.Sprintf("review panel on %s: %d of %d approved (quorum %s): %s", short(rev), approvals, len(panel), quorum, decision),
				map[string]any{"approvals": approvals, "reviews": len(panel), "quorum": quorum, "approved": approved})
		}
		if approved {
			switch {
			case head != rev && head != "":
				// A new commit appeared after the reviewed candidate.
				parent.CandidateCommit = head
				parent.Revision++
				if err := t.Transition(parent, model.TaskReadyForReview, fmt.Sprintf("new commit %s after review; re-review required", short(head)), "coordinator"); err != nil {
					return err
				}
				if _, err := t.createReviewTasks(parent, "A new commit appeared after the previous approval; it requires its own review and checks.", ""); err != nil {
					return err
				}
				t.After(func() { c.startRequiredChecks(parent.ID, head) })
				out = tools.OK("Review recorded, but the workspace moved to %s after the reviewed candidate. A new review was requested. End your turn.", short(head))
				return nil
			case dirty:
				if err := t.Transition(parent, model.TaskChangesRequested, "uncommitted changes after candidate", "coordinator"); err != nil {
					return err
				}
				if err := t.Transition(parent, model.TaskQueued, "submit the uncommitted changes as a new candidate", "coordinator"); err != nil {
					return err
				}
				out = tools.OK("Review recorded, but the workspace has uncommitted changes after the candidate; the developer must submit a new candidate. End your turn.")
				return nil
			}
			parent.ReviewedCommit = rev
			reason := fmt.Sprintf("approved at %s", short(rev))
			if len(panel) > 1 {
				reason = fmt.Sprintf("approved at %s by the review panel (%d of %d)", short(rev), approvals, len(panel))
			}
			if err := t.Transition(parent, model.TaskCompleted, reason, caller.Agent.Name); err != nil {
				return err
			}
			out = tools.OK("Approval of %s recorded. The implementation task is complete. End your turn.", short(rev))
			if len(panel) > 1 {
				out = tools.OK("Review recorded. The panel approved %s (%d of %d, quorum %s); the implementation task is complete. End your turn.", short(rev), approvals, len(panel), quorum)
			}
			return t.afterTaskTerminal()
		}
		// Changes requested: merge every rejecting reviewer's findings into
		// one message so the developer addresses them in a single revision.
		var merged []model.Finding
		var fb strings.Builder
		if len(panel) > 1 {
			fmt.Fprintf(&fb, "Changes requested on revision %d (%s) by the review panel: %d of %d approved, quorum %s.\n", parent.Revision, short(rev), approvals, len(panel), quorum)
		}
		n := 0
		for _, pr := range panel {
			if pr.Verdict == "approve" && len(pr.Findings) == 0 {
				continue
			}
			if len(panel) > 1 {
				fmt.Fprintf(&fb, "\nFrom %s (%s): %s\n", pr.Reviewer, pr.Verdict, pr.Summary)
			} else {
				fmt.Fprintf(&fb, "Changes requested on revision %d (%s): %s\n", parent.Revision, short(rev), pr.Summary)
			}
			for _, f := range pr.Findings {
				n++
				loc := f.File
				if f.Line > 0 {
					loc = fmt.Sprintf("%s:%d", f.File, f.Line)
				}
				fmt.Fprintf(&fb, "%d. [%s] %s %s\n", n, f.Severity, loc, f.Text)
				merged = append(merged, f)
			}
		}
		if err := t.Transition(parent, model.TaskChangesRequested, fmt.Sprintf("%d finding(s) on revision %d", len(merged), parent.Revision), caller.Agent.Name); err != nil {
			return err
		}
		dev := t.agentName(parent.OwnerAgentID)
		if _, _, err := t.postMessage(&model.Message{TaskID: parent.ID, Sender: caller.Agent.Name, Recipient: dev, Type: model.MsgMessage,
			Body: fb.String(), IdempotencyKey: "findings-" + r.ID}); err != nil {
			return err
		}
		if parent.Revision >= c.Cfg.Limits.MaxReviewRevisions {
			reason := fmt.Sprintf("review revision limit reached (%d); unresolved findings need a human decision", c.Cfg.Limits.MaxReviewRevisions)
			t.Emit(model.EvLimit, parent.ID, "", "coordinator", reason, map[string]any{"limit": "max_review_revisions", "findings": merged})
			out = tools.OK("Changes requested. The review revision limit is reached, so the task is blocked for a human decision. End your turn.")
			return t.Transition(parent, model.TaskBlocked, reason, "coordinator")
		}
		out = tools.OK("Changes requested; the findings were sent to %s. End your turn.", dev)
		return t.Transition(parent, model.TaskQueued, "address review findings", "coordinator")
	})
	if err != nil {
		return tools.Errorf("%v", err)
	}
	return out
}

// afterTaskTerminal decides whether the run is finished, needs publication,
// or continues.
func (t *Txn) afterTaskTerminal() error {
	tasks, err := t.ListTasks(t.c.RunID)
	if err != nil {
		return err
	}
	var final *model.Task
	completedImpl := 0
	for _, task := range tasks {
		if !task.State.Terminal() {
			return nil
		}
		if task.Kind == model.KindImplement && task.State == model.TaskCompleted {
			completedImpl++
			final = task
		}
	}
	run, err := t.GetRun(t.c.RunID)
	if err != nil {
		return err
	}
	if run.Status.Terminal() {
		return nil
	}
	if completedImpl == 0 {
		allCancelled := true
		for _, task := range tasks {
			if task.State != model.TaskCancelled {
				allCancelled = false
			}
		}
		if allCancelled {
			return t.finishRun(model.RunCancelled, "all tasks cancelled")
		}
		return t.finishRun(model.RunFailed, "no implementation task completed")
	}
	if t.c.Cfg.Workflow.DraftPullRequest && run.PRURL == "" {
		if diff, err := t.c.WS.Diff(context.Background(), t.c.Base, final.ReviewedCommit); err == nil && strings.TrimSpace(diff) == "" {
			return t.finishRun(model.RunCompleted, "completed; the result is a report, so there is nothing to publish")
		}
		if t.c.Cfg.DataPolicy == "local_only" {
			return t.finishRun(model.RunCompleted, "completed; publication is disabled by data policy local_only")
		}
		args, _ := json.Marshal(map[string]any{"remote": t.c.Cfg.Publish.Remote, "branch": t.c.Branch, "base": t.c.Cfg.Publish.Base, "title": strings.TrimPrefix(final.Title, "Implement: ")})
		ap := &model.Approval{ID: ids.New("ap"), RunID: t.c.RunID, TaskID: final.ID, Kind: model.ApprovePublish,
			Action: fmt.Sprintf("Push %s and open a draft pull request", t.c.Branch), Target: t.c.Cfg.Publish.Remote,
			Args: args, Revision: final.ReviewedCommit, Requester: "coordinator", Status: model.ApprovalPending}
		if *t.c.Cfg.Workflow.ApprovePublication {
			return t.requestApproval(ap, 24*time.Hour)
		}
		ap.Status = model.ApprovalApproved
		if err := t.requestApproval(ap, 0); err != nil {
			return err
		}
		_ = t.Tx.DecideApproval(ap.ID, model.ApprovalApproved, "policy", "approve_publication: false", "")
		t.After(func() { go t.c.Publish(context.Background(), ap.ID) })
		return nil
	}
	return t.finishRun(model.RunCompleted, "all tasks completed")
}

func (t *Txn) finishRun(st model.RunStatus, reason string) error {
	if err := t.SetRunStatus(t.c.RunID, st, reason); err != nil {
		return err
	}
	t.Emit(model.EvRunStatus, "", "", "coordinator", fmt.Sprintf("run %s: %s", st, reason), map[string]any{"status": st, "reason": reason})
	agents, _ := t.ListAgents(t.c.RunID)
	for _, a := range agents {
		if a.State != model.AgentRunning {
			_ = t.SetAgentState(a, model.AgentStopped, string(st), "")
		}
	}
	return nil
}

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
	planners := t.c.Cfg.AgentsByRole("planner")
	if len(planners) == 0 {
		return nil, errors.New("no planner configured")
	}
	pl, err := t.GetAgentByName(t.c.RunID, planners[0])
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
		return t.finishRun(model.RunCancelled, reason)
	})
}

// RetryTask moves a blocked task back to the queue.
func (c *Coordinator) RetryTask(ref, actor string) error {
	return c.Update(func(t *Txn) error {
		task, err := t.FindTask(c.RunID, ref)
		if err != nil {
			return err
		}
		if task.State != model.TaskBlocked {
			return fmt.Errorf("task #%d is %s; only blocked tasks can be retried", task.Seq, task.State)
		}
		task.IdleTurns, task.Attempts = 0, 0
		to := model.TaskQueued
		if task.Kind == model.KindImplement && task.Revision >= c.Cfg.Limits.MaxReviewRevisions {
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
// updated and the change recorded.
func (c *Coordinator) ExtendLimits(turns, minutes, revisions int, actor string) error {
	return c.Update(func(t *Txn) error {
		c.Cfg.Limits.MaxTotalTurns += turns
		c.Cfg.Limits.MaxRunMinutes += minutes
		c.Cfg.Limits.MaxReviewRevisions += revisions
		c.Cfg.Sources["limits.max_total_turns"] = "extended by " + actor
		b, _, err := c.Cfg.Snapshot()
		if err != nil {
			return err
		}
		if err := t.SetRunConfig(c.RunID, b); err != nil {
			return err
		}
		t.Emit(model.EvLimit, "", "", actor, fmt.Sprintf("limits extended by %s: +%d turns, +%d minutes, +%d review revisions", actor, turns, minutes, revisions),
			map[string]any{"max_total_turns": c.Cfg.Limits.MaxTotalTurns, "max_run_minutes": c.Cfg.Limits.MaxRunMinutes, "max_review_revisions": c.Cfg.Limits.MaxReviewRevisions})
		return nil
	})
}

// HumanMessage sends a message from the operator to an agent.
func (c *Coordinator) HumanMessage(to, taskRef, text, key string, docs ...docref.Doc) (*model.Message, error) {
	m, err := c.humanMessage(to, taskRef, text, key, docs)
	return m, err
}

func (c *Coordinator) humanMessage(to, taskRef, text, key string, docs []docref.Doc) (*model.Message, error) {
	if taskRef == "" {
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
