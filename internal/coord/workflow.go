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
// With several workers, parts split the work: each becomes an
// implementation task built in parallel by a worker of the part's size.
func (c *Coordinator) SubmitPlan(caller Caller, summary, body string, criteria []string, parts []planPart) tools.Result {
	var res tools.Result
	if len(parts) == 1 {
		parts = nil // one part is the whole plan
	}
	if len(parts) > 0 && !c.parallel() {
		return tools.Errorf("this team has one worker, so the plan cannot be split into parts; submit it without parts")
	}
	for i, p := range parts {
		if err := c.checkPart(caller.Agent.Name, i, p); err != nil {
			return tools.Errorf("%v", err)
		}
	}
	if len(parts) > 12 {
		return tools.Errorf("at most 12 parts (got %d); combine related work", len(parts))
	}
	body = withParts(body, parts)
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
		res = tools.OK("Plan v%d recorded and approved by policy. Implementation is assigned to the workers. End your turn now.", v)
		return nil
	})
	if err != nil {
		return tools.Errorf("%v", err)
	}
	return res
}

// approvePlan marks the plan approved, completes planning and creates the
// implementation task owned by a worker: one task per part when the plan is
// split, each given to a worker of the part's size from the supervisor's
// group first, then the shared workers.
func (t *Txn) approvePlan(planTask *model.Task, p *model.Plan, actor string) error {
	if err := t.SetPlanStatus(t.c.RunID, p.Version, "approved"); err != nil {
		return err
	}
	planTask.PlanVersion = p.Version
	if err := t.Transition(planTask, model.TaskCompleted, fmt.Sprintf("plan v%d approved by %s", p.Version, actor), actor); err != nil {
		return err
	}
	t.Emit(model.EvPlanApproved, planTask.ID, "", actor, fmt.Sprintf("plan v%d approved by %s", p.Version, actor), map[string]any{"version": p.Version})
	supervisor := t.agentName(planTask.OwnerAgentID)
	if len(t.c.Cfg.WorkersFor(supervisor)) == 0 {
		return errors.New("no worker configured")
	}
	title := strings.TrimPrefix(planTask.Title, "Plan: ")
	parts := []planPart{{Title: title}}
	if t.c.parallel() {
		if pp := parsePlanParts(p.Body); len(pp) > 1 {
			parts = pp
		}
	}
	type made struct {
		task *model.Task
		dev  *model.Agent
	}
	var all []made
	for i, part := range parts {
		dev, err := t.pickWorker(supervisor, part.Size, part.Worker)
		if err != nil {
			return err
		}
		seq, err := t.NextTaskSeq(t.c.RunID)
		if err != nil {
			return err
		}
		impl := &model.Task{ID: ids.New("t"), RunID: t.c.RunID, ParentID: planTask.ID, Seq: seq, Kind: model.KindImplement,
			Title: "Implement: " + title, Description: planTask.Description, State: model.TaskQueued, OwnerAgentID: dev.ID, PlanVersion: p.Version}
		if len(parts) > 1 {
			impl.Title = fmt.Sprintf("Implement: %s (part %d of %d)", part.Title, i+1, len(parts))
			impl.Description = fmt.Sprintf("Part %d of %d of the approved plan: %s\n\n%s\n\nBuild only this part; the other parts are built at the same time by other workers in their own copies (see \"Parts\" in the plan). The original request:\n\n%s",
				i+1, len(parts), part.Title, part.Description, planTask.Description)
		}
		if err := t.InsertTask(impl); err != nil {
			return err
		}
		if err := t.InsertAssignment(ids.New("asg"), t.c.RunID, impl.ID, dev.ID, "plan approved", actor); err != nil {
			return err
		}
		t.Emit(model.EvTaskCreated, impl.ID, dev.ID, actor, fmt.Sprintf("#%d implement created for %s", seq, dev.Name), impl)
		all = append(all, made{impl, dev})
	}
	planner := supervisor
	for i, m := range all {
		body := fmt.Sprintf("Plan v%d approved by %s. You own the implementation.\n\n%s", p.Version, actor, p.Summary)
		key := fmt.Sprintf("plan-approved-%d", p.Version)
		if len(all) > 1 {
			var others []string
			for j, o := range all {
				if j != i {
					others = append(others, fmt.Sprintf("part %d (%s) by %s, task #%d", j+1, parts[j].Title, o.dev.Name, o.task.Seq))
				}
			}
			body = fmt.Sprintf("Plan v%d approved by %s. You own part %d of %d: %s.\n\n%s\n\nThe other parts are built at the same time: %s. Each part is reviewed and merged into the run branch on its own; if yours depends on another part's interface, agree on it with that worker by message rather than building their part.",
				p.Version, actor, i+1, len(all), parts[i].Title, p.Summary, strings.Join(others, "; "))
			key = fmt.Sprintf("plan-approved-%d-part-%d", p.Version, i+1)
		}
		if _, _, err := t.postMessage(&model.Message{TaskID: m.task.ID, Sender: planner, Recipient: m.dev.Name, Type: model.MsgHandoff,
			Body: body, IdempotencyKey: key}); err != nil {
			return err
		}
	}
	return nil
}

// afterTaskTerminal decides whether the run is finished, needs publication,
// or continues.
func (t *Txn) afterTaskTerminal() error {
	tasks, err := t.ListTasks(t.c.RunID)
	if err != nil {
		return err
	}
	completedImpl := 0
	for _, task := range tasks {
		if !task.State.Terminal() {
			return nil
		}
		if task.Kind == model.KindImplement && task.State == model.TaskCompleted {
			completedImpl++
		}
	}
	final := lastCompleted(tasks)
	if final == nil {
		for _, task := range tasks {
			if task.Kind == model.KindImplement && task.State == model.TaskCompleted {
				final = task
			}
		}
	}
	run, err := t.GetRun(t.c.RunID)
	if err != nil {
		return err
	}
	if run.Status.Terminal() {
		return nil
	}
	// The supervisor checks its plan's combined result before the run
	// finishes or publishes.
	if started, err := t.startChecks(tasks, run); err != nil || started {
		return err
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
