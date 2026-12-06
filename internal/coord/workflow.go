package coord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"crew/internal/ids"
	"crew/internal/model"
	"crew/internal/tools"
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
	// A pull request that already exists gets the newly reviewed commit (a
	// CI fix, or a task added while CI ran) pushed to it.
	pushed := ""
	if run.PRURL != "" {
		pushed = t.lastPushed()
	}
	if t.c.Cfg.Workflow.DraftPullRequest && (run.PRURL == "" || (pushed != "" && final.ReviewedCommit != pushed)) {
		from := t.c.Base
		if pushed != "" {
			from = pushed
		}
		if diff, err := t.c.WS.Diff(context.Background(), from, final.ReviewedCommit); err == nil && strings.TrimSpace(diff) == "" {
			if run.PRURL != "" {
				if t.c.WatchingCI() {
					return nil
				}
				return t.finishRun(model.RunCompleted, "completed; draft pull request "+run.PRURL+"; nothing new to push")
			}
			return t.finishRun(model.RunCompleted, "completed; the result is a report, so there is nothing to publish")
		}
		if t.c.Cfg.DataPolicy == "local_only" {
			return t.finishRun(model.RunCompleted, "completed; publication is disabled by data policy local_only")
		}
		// The review and the reviewer's turn both end here; ask once.
		if aps, err := t.ListApprovals(t.c.RunID, false); err == nil {
			for _, a := range aps {
				if a.Kind == model.ApprovePublish && a.Revision == final.ReviewedCommit && (a.Status == model.ApprovalPending || a.Status == model.ApprovalApproved) {
					return nil
				}
			}
		}
		title := strings.TrimPrefix(strings.TrimPrefix(final.Title, "Implement: "), ciFixPrefix)
		action := fmt.Sprintf("Push %s and open a draft pull request", t.c.Branch)
		if run.PRURL != "" {
			action = fmt.Sprintf("Push %s to %s (updates %s)", short(final.ReviewedCommit), t.c.Branch, run.PRURL)
		}
		args, _ := json.Marshal(map[string]any{"remote": t.c.Cfg.Publish.Remote, "branch": t.c.Branch, "base": t.c.Cfg.Publish.Base, "title": title})
		ap := &model.Approval{ID: ids.New("ap"), RunID: t.c.RunID, TaskID: final.ID, Kind: model.ApprovePublish,
			Action: action, Target: t.c.Cfg.Publish.Remote,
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
	if run.PRURL != "" {
		if t.c.WatchingCI() {
			return nil // the CI watcher finishes the run
		}
		return t.finishRun(model.RunCompleted, "completed; draft pull request "+run.PRURL)
	}
	return t.finishRun(model.RunCompleted, "all tasks completed")
}

func (t *Txn) finishRun(st model.RunStatus, reason string) error {
	if err := t.SetRunStatus(t.c.RunID, st, reason); err != nil {
		return err
	}
	t.Emit(model.EvRunStatus, "", "", "coordinator", fmt.Sprintf("run %s: %s", st, reason), map[string]any{"status": st, "reason": reason})
	t.applyOnFinish(st)
	agents, _ := t.ListAgents(t.c.RunID)
	for _, a := range agents {
		if a.State != model.AgentRunning {
			_ = t.SetAgentState(a, model.AgentStopped, string(st), "")
		}
	}
	return nil
}
