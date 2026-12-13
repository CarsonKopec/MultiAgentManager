package coord

// Supervisors and workers. A supervisor plans a request and splits it into
// parts, each sized for a small or large worker (or naming one); crew gives
// each part to a worker from the supervisor's own group first, then from the
// shared workers. A small worker that gets stuck hands its part to a large
// worker, which continues in the same copy. Once every part is built,
// reviewed and merged, the supervisor checks the combined result: it accepts
// the work, or sends follow-up parts (limits.max_followup_rounds).

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"crew/internal/config"
	"crew/internal/ids"
	"crew/internal/model"
	"crew/internal/tools"
	"crew/internal/workspace"
)

// supervisorFor is the supervisor that leads a task: the owner of the plan
// or check it came from ("" when it has none).
func (t *Txn) supervisorFor(task *model.Task) string {
	for i := 0; task != nil && i < 64; i++ {
		if task.Kind == model.KindPlan || task.Kind == model.KindCheck {
			return t.agentName(task.OwnerAgentID)
		}
		if task.ParentID == "" {
			return ""
		}
		p, err := t.GetTask(task.ParentID)
		if err != nil {
			return ""
		}
		task = p
	}
	return ""
}

// checkPart validates a part's size and worker for a supervisor's plan.
func (c *Coordinator) checkPart(supervisor string, i int, p planPart) error {
	if strings.TrimSpace(p.Title) == "" || strings.TrimSpace(p.Description) == "" {
		return fmt.Errorf("part %d needs a title and a description", i+1)
	}
	if p.Size != "" && p.Size != config.SizeSmall && p.Size != config.SizeLarge {
		return fmt.Errorf("part %d: size must be small or large (got %q)", i+1, p.Size)
	}
	if p.Worker != "" && !slices.Contains(c.Cfg.WorkersFor(supervisor), p.Worker) {
		return fmt.Errorf("part %d: %q is not one of your workers (%s)", i+1, p.Worker, strings.Join(c.Cfg.WorkersFor(supervisor), ", "))
	}
	return nil
}

// pickWorker chooses who builds a part of supervisor's plan: the named
// worker, else the least busy worker of the asked size (the supervisor's
// own group first on a tie), else the least busy of any size.
func (t *Txn) pickWorker(supervisor, size, named string) (*model.Agent, error) {
	names := t.c.Cfg.WorkersFor(supervisor)
	if len(names) == 0 {
		return nil, errors.New("no worker configured")
	}
	if named != "" && slices.Contains(names, named) {
		return t.GetAgentByName(t.c.RunID, named)
	}
	if size != "" {
		var sized []string
		for _, n := range names {
			if t.c.Cfg.WorkerSize(n) == size {
				sized = append(sized, n)
			}
		}
		if len(sized) > 0 {
			names = sized
		}
	}
	return t.leastBusy(names, model.KindImplement)
}

// handUp hands a small worker's part to a large worker when the small one
// gets stuck (why says how), so the work goes on instead of blocking. The
// large worker continues in the same copy, from the small worker's work so
// far. It reports whether the part moved.
func (t *Txn) handUp(task *model.Task, why, detail, actor string) (bool, error) {
	if task.Kind != model.KindImplement || isAnswer(task) {
		return false, nil
	}
	from, err := t.GetAgent(task.OwnerAgentID)
	if err != nil {
		return false, nil
	}
	if a := t.c.Cfg.Agents[from.Name]; a == nil || a.Role != config.RoleWorker || t.c.Cfg.WorkerSize(from.Name) != config.SizeSmall {
		return false, nil
	}
	var large []string
	for _, n := range t.c.Cfg.WorkersFor(t.supervisorFor(task)) {
		if t.c.Cfg.WorkerSize(n) == config.SizeLarge {
			large = append(large, n)
		}
	}
	if len(large) == 0 {
		return false, nil
	}
	to, err := t.leastBusy(large, model.KindImplement)
	if err != nil || to.State == model.AgentStopped {
		return false, nil
	}
	task.OwnerAgentID = to.ID
	task.IdleTurns = 0
	reason := fmt.Sprintf("moved from %s (small worker) to %s: %s", from.Name, to.Name, why)
	if err := t.Transition(task, model.TaskQueued, reason, actor); err != nil {
		return false, err
	}
	if err := t.InsertAssignment(ids.New("asg"), t.c.RunID, task.ID, to.ID, "escalated from "+from.Name, actor); err != nil {
		return false, err
	}
	body := fmt.Sprintf("Task #%d moves to you from %s, a small worker, because %s. Its copy keeps %s's work so far: see what is there (the changed files, the review history) and finish the task.", task.Seq, from.Name, why, from.Name)
	if detail = strings.TrimSpace(detail); detail != "" {
		body += "\n\n" + detail
	}
	if _, _, err := t.postMessage(&model.Message{TaskID: task.ID, Sender: "coordinator", Recipient: to.Name, Type: model.MsgHandoff,
		Body: body, IdempotencyKey: fmt.Sprintf("escalate-%s-%s", task.ID, to.ID)}); err != nil {
		return false, err
	}
	t.Emit(model.EvTaskAssigned, task.ID, to.ID, actor, fmt.Sprintf("#%d moved from %s to %s: %s", task.Seq, from.Name, to.Name, why),
		map[string]any{"from": from.Name, "to": to.Name, "escalated": true, "why": why})
	return true, nil
}

// checkTree is one plan's work: the parts built so far and the checks of it.
type checkTree struct {
	root      *model.Task
	built     []*model.Task
	checks    int
	lastCheck int
}

// checkTrees groups a run's built work by the plan it came from.
func (t *Txn) checkTrees(tasks []*model.Task) []*checkTree {
	byID := map[string]*model.Task{}
	for _, x := range tasks {
		byID[x.ID] = x
	}
	rootOf := func(x *model.Task) *model.Task {
		for i := 0; x != nil && x.ParentID != "" && i < 64; i++ {
			p := byID[x.ParentID]
			if p == nil {
				break
			}
			x = p
		}
		return x
	}
	trees := map[string]*checkTree{}
	for _, x := range tasks {
		r := rootOf(x)
		if r == nil || r.Kind != model.KindPlan {
			continue
		}
		tr := trees[r.ID]
		if tr == nil {
			tr = &checkTree{root: r}
			trees[r.ID] = tr
		}
		switch x.Kind {
		case model.KindCheck:
			tr.checks++
			tr.lastCheck = max(tr.lastCheck, x.Seq)
		case model.KindImplement:
			if x.State == model.TaskCompleted && x.ReviewedCommit != "" && !isAnswer(x) && !strings.HasPrefix(x.Title, ciFixPrefix) &&
				t.c.reportFor(t, x.ReviewedCommit) == nil {
				tr.built = append(tr.built, x)
			}
		}
	}
	out := make([]*checkTree, 0, len(trees))
	for _, tr := range trees {
		out = append(out, tr)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].root.Seq < out[j].root.Seq })
	return out
}

// startChecks gives each plan whose parts are all built, reviewed and merged
// since its last check to its supervisor to check. It reports whether a
// check started, in which case the run goes on.
func (t *Txn) startChecks(tasks []*model.Task, run *model.Run) (bool, error) {
	// A run's pull request ends it; a session keeps taking requests after.
	if !t.c.Cfg.Workflow.Supervising() || (run.PRURL != "" && !t.c.session()) {
		return false, nil
	}
	started := false
	for _, tr := range t.checkTrees(tasks) {
		var fresh []*model.Task
		for _, b := range tr.built {
			if b.Seq > tr.lastCheck {
				fresh = append(fresh, b)
			}
		}
		if len(fresh) == 0 {
			continue
		}
		sup, err := t.GetAgent(tr.root.OwnerAgentID)
		if err != nil {
			return false, err
		}
		seq, err := t.NextTaskSeq(t.c.RunID)
		if err != nil {
			return false, err
		}
		title := strings.TrimPrefix(tr.root.Title, "Plan: ")
		chk := &model.Task{ID: ids.New("t"), RunID: t.c.RunID, ParentID: tr.root.ID, Seq: seq, Kind: model.KindCheck,
			Title: "Check: " + title, Description: tr.root.Description, State: model.TaskQueued, OwnerAgentID: sup.ID, PlanVersion: tr.root.PlanVersion}
		if err := t.InsertTask(chk); err != nil {
			return false, err
		}
		if err := t.InsertAssignment(ids.New("asg"), t.c.RunID, chk.ID, sup.ID, "parts built", "coordinator"); err != nil {
			return false, err
		}
		t.Emit(model.EvTaskCreated, chk.ID, sup.ID, "coordinator", fmt.Sprintf("#%d check created for %s", seq, sup.Name), chk)
		var b strings.Builder
		fmt.Fprintf(&b, "The work on your plan is built, reviewed and merged into %s:\n", t.c.Branch)
		for _, x := range fresh {
			fmt.Fprintf(&b, "- #%d %s, by %s (%s)\n", x.Seq, strings.TrimPrefix(x.Title, "Implement: "), t.agentName(x.OwnerAgentID), short(x.ReviewedCommit))
		}
		b.WriteString("Check that it does what the request and the plan ask, and that the parts fit together. Then accept it with accept_work, or send what is missing with request_followup.")
		if _, _, err := t.postMessage(&model.Message{TaskID: chk.ID, Sender: "coordinator", Recipient: sup.Name, Type: model.MsgMessage,
			Body: b.String(), IdempotencyKey: "check-" + chk.ID}); err != nil {
			return false, err
		}
		started = true
	}
	return started, nil
}

// followupsLeft is how many more times a check of a plan can send
// follow-up parts, or -1 for no limit. Each earlier check of the same plan
// sent one round.
func (c *Coordinator) followupsLeft(tasks []*model.Task, check *model.Task) int {
	lim := c.Cfg.Limits.MaxFollowupRounds
	if lim.Unlimited() {
		return -1
	}
	earlier := 0
	for _, x := range tasks {
		if x.Kind == model.KindCheck && x.ParentID == check.ParentID && x.Seq < check.Seq {
			earlier++
		}
	}
	return max(0, int(lim)-earlier)
}

// checkTask returns the check task the caller is working on.
func (t *Txn) checkTask(caller Caller, tool string) (*model.Task, error) {
	task, err := t.GetTask(caller.TaskID)
	if err != nil || task.Kind != model.KindCheck {
		return nil, fmt.Errorf("%s is only valid while you check your plan's combined work", tool)
	}
	if task.OwnerAgentID != caller.Agent.ID {
		return nil, fmt.Errorf("you do not own check #%d", task.Seq)
	}
	if task.State != model.TaskRunning {
		return nil, fmt.Errorf("check #%d is %s; it was already decided", task.Seq, task.State)
	}
	return task, nil
}

// AcceptWork records the supervisor's acceptance of the combined result.
func (c *Coordinator) AcceptWork(caller Caller, summary string) tools.Result {
	err := c.Update(func(t *Txn) error {
		task, err := t.checkTask(caller, "accept_work")
		if err != nil {
			return err
		}
		if _, _, err := t.postMessage(&model.Message{TaskID: task.ID, Sender: caller.Agent.Name, Recipient: model.HumanName, Type: model.MsgMessage,
			Body: "Checked the combined work and accepted it: " + c.Red.String(summary), IdempotencyKey: "accept-" + task.ID}); err != nil {
			return err
		}
		if err := t.Transition(task, model.TaskCompleted, "accepted by "+caller.Agent.Name, caller.Agent.Name); err != nil {
			return err
		}
		return t.afterTaskTerminal()
	})
	if err != nil {
		return tools.Errorf("%v", err)
	}
	return tools.OK("Work accepted. End your turn.")
}

// RequestFollowup sends the work a check found missing to the workers: one
// implementation task per part, built, reviewed and merged like the plan's
// parts, and checked again afterwards.
func (c *Coordinator) RequestFollowup(caller Caller, summary string, parts []planPart) tools.Result {
	if len(parts) == 0 {
		return tools.Errorf("request_followup needs at least one part")
	}
	if len(parts) > 12 {
		return tools.Errorf("at most 12 follow-up parts (got %d); combine related work", len(parts))
	}
	for i, p := range parts {
		if err := c.checkPart(caller.Agent.Name, i, p); err != nil {
			return tools.Errorf("%v", err)
		}
	}
	var res tools.Result
	err := c.Update(func(t *Txn) error {
		check, err := t.checkTask(caller, "request_followup")
		if err != nil {
			return err
		}
		tasks, err := t.ListTasks(c.RunID)
		if err != nil {
			return err
		}
		if c.followupsLeft(tasks, check) == 0 {
			return fmt.Errorf("no follow-up rounds are left (limits.max_followup_rounds is %s): accept the work with accept_work, or call report_blocked if it needs a human decision", c.Cfg.Limits.MaxFollowupRounds)
		}
		root, err := t.GetTask(check.ParentID)
		if err != nil {
			return err
		}
		var names []string
		for i, part := range parts {
			dev, err := t.pickWorker(caller.Agent.Name, part.Size, part.Worker)
			if err != nil {
				return err
			}
			seq, err := t.NextTaskSeq(c.RunID)
			if err != nil {
				return err
			}
			impl := &model.Task{ID: ids.New("t"), RunID: c.RunID, ParentID: check.ID, Seq: seq, Kind: model.KindImplement,
				Title: "Implement: " + strings.TrimSpace(part.Title) + " (follow-up)", State: model.TaskQueued, OwnerAgentID: dev.ID, PlanVersion: check.PlanVersion,
				Description: fmt.Sprintf("Follow-up from %s's check of the combined work: %s\n\n%s\n\nWhat the check found: %s\n\nThe original request:\n\n%s",
					caller.Agent.Name, part.Title, part.Description, c.Red.String(summary), root.Description)}
			if err := t.InsertTask(impl); err != nil {
				return err
			}
			if err := t.InsertAssignment(ids.New("asg"), c.RunID, impl.ID, dev.ID, "follow-up", caller.Agent.Name); err != nil {
				return err
			}
			t.Emit(model.EvTaskCreated, impl.ID, dev.ID, caller.Agent.Name, fmt.Sprintf("#%d follow-up created for %s", seq, dev.Name), impl)
			body := fmt.Sprintf("%s checked the combined work and sends you a follow-up (task #%d): %s\n\n%s", caller.Agent.Name, seq, part.Title, part.Description)
			if _, _, err := t.postMessage(&model.Message{TaskID: impl.ID, Sender: caller.Agent.Name, Recipient: dev.Name, Type: model.MsgHandoff,
				Body: body, IdempotencyKey: fmt.Sprintf("followup-%s-%d", check.ID, i+1)}); err != nil {
				return err
			}
			names = append(names, fmt.Sprintf("#%d to %s", seq, dev.Name))
		}
		if err := t.Transition(check, model.TaskCompleted, fmt.Sprintf("follow-up requested: %s", strings.Join(names, ", ")), caller.Agent.Name); err != nil {
			return err
		}
		res = tools.OK("Follow-up sent: %s. You check the work again once it is built, reviewed and merged. End your turn.", strings.Join(names, ", "))
		return nil
	})
	if err != nil {
		return tools.Errorf("%v", err)
	}
	return res
}

// checkSection shows a supervisor what its check covers: each part with
// who built it and how it was reviewed, and the combined change.
func (c *Coordinator) checkSection(ctx context.Context, task *model.Task) string {
	tasks, _ := c.St.ListTasks(c.RunID)
	var b strings.Builder
	b.WriteString("\n### Work to check\n")
	under := map[string]bool{task.ParentID: true}
	for _, x := range tasks {
		if x.Kind == model.KindCheck && x.ParentID == task.ParentID {
			under[x.ID] = true
		}
	}
	reviews, _ := c.St.ListReviews(c.RunID)
	for _, x := range tasks {
		if x.Kind != model.KindImplement || !under[x.ParentID] {
			continue
		}
		fmt.Fprintf(&b, "- #%d %s · %s · %s", x.Seq, strings.TrimPrefix(x.Title, "Implement: "), c.AgentName(x.OwnerAgentID), x.State.Label())
		if x.ReviewedCommit != "" {
			fmt.Fprintf(&b, " · %s", short(x.ReviewedCommit))
		}
		for i := len(reviews) - 1; i >= 0; i-- {
			if r := reviews[i]; r.TaskID == x.ID {
				fmt.Fprintf(&b, "\n    last review by %s: %s", r.Reviewer, firstLine(r.Summary, 300))
				break
			}
		}
		b.WriteString("\n")
	}
	if stat, err := workspace.Git(ctx, c.WS.Worktree, "diff", "--stat", c.Base, "HEAD"); err == nil && strings.TrimSpace(stat) != "" {
		fmt.Fprintf(&b, "\n### Combined change (%s..HEAD)\n%s\n", short(c.Base), limit(stat, 6000))
	}
	if diff, err := workspace.Git(ctx, c.WS.Worktree, "diff", c.Base, "HEAD"); err == nil && strings.TrimSpace(diff) != "" {
		fmt.Fprintf(&b, "\n```diff\n%s\n```\n", limit(c.Red.String(diff), 40000))
	}
	return b.String()
}

// teamNote tells a supervisor who its workers are, and a worker who leads it.
func (c *Coordinator) teamNote(a *model.Agent) string {
	switch a.Role {
	case config.RoleSupervisor:
		var rows []string
		for _, n := range c.Cfg.WorkersFor(a.Name) {
			w := c.Cfg.Agents[n]
			group := "shared"
			if w.Supervisor != "" {
				group = "your group"
			}
			model := w.Model
			if model == "" {
				model = "default model"
			}
			rows = append(rows, fmt.Sprintf("  - %s: %s worker, %s %s, %s", n, c.Cfg.WorkerSize(n), w.Backend, model, group))
		}
		return "- Your workers:\n" + strings.Join(rows, "\n") + "\n"
	case config.RoleWorker:
		size := c.Cfg.WorkerSize(a.Name)
		note := fmt.Sprintf("You are a %s worker.", size)
		if size == config.SizeSmall {
			note += " You get contained parts. If a part is beyond you, call report_blocked with what you found: it moves to a large worker, who continues from your work."
		}
		if s := c.Cfg.Agents[a.Name].Supervisor; s != "" {
			note += fmt.Sprintf(" Your supervisor is %s: ask them about the plan's intent.", s)
		} else {
			note += " Ask the supervisor whose plan you are building about the plan's intent."
		}
		return note + "\n"
	}
	return ""
}
