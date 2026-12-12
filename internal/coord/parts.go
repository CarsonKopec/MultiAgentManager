package coord

// Parallel developers. A team with several developers splits an approved
// plan into parts (submit_plan's parts, kept in the plan under "## Parts").
// Each part is an implementation task built in its own copy of the
// repository (workspace.Part), reviewed on its own, and then merged into
// the run branch. A part that conflicts with parts merged before it goes
// back to its developer with the conflict in their copy.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"crew/internal/ids"
	"crew/internal/model"
	"crew/internal/workspace"
)

// planPart is one part of a plan, built by one worker. Size asks for a
// small or large worker; Worker names one.
type planPart struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	Size        string `json:"size,omitempty"`
	Worker      string `json:"worker,omitempty"`
}

const partsHeading = "## Parts"

var partHeading = regexp.MustCompile(`(?m)^### Part (\d+): *(.*)$`)

// partAssignment is the line under a part's heading that says who builds
// it, for example "Size: small · Worker: helper".
var partAssignment = regexp.MustCompile(`^(?:Size: *(small|large))? *(?:·)? *(?:Worker: *(\S+))?$`)

// assignmentLine renders a part's size and worker, or "" when neither is set.
func (p planPart) assignmentLine() string {
	var f []string
	if p.Size != "" {
		f = append(f, "Size: "+p.Size)
	}
	if p.Worker != "" {
		f = append(f, "Worker: "+p.Worker)
	}
	return strings.Join(f, " · ")
}

// withParts appends the parts to a plan body in the form parsePlanParts
// reads back, so the human sees (and may edit) how the work is split.
func withParts(body string, parts []planPart) string {
	if len(parts) == 0 {
		return body
	}
	var b strings.Builder
	b.WriteString(strings.TrimRight(body, "\n"))
	b.WriteString("\n\n" + partsHeading + "\n\nEach part is built by one worker in its own copy, reviewed, and merged into the run branch.\n")
	for i, p := range parts {
		fmt.Fprintf(&b, "\n### Part %d: %s\n\n", i+1, strings.TrimSpace(p.Title))
		if line := p.assignmentLine(); line != "" {
			b.WriteString(line + "\n\n")
		}
		fmt.Fprintf(&b, "%s\n", strings.TrimSpace(p.Description))
	}
	return b.String()
}

// parsePlanParts reads the parts section of an approved plan; nil when the
// plan has no parts (or one).
func parsePlanParts(body string) []planPart {
	i := strings.Index(body, "\n"+partsHeading+"\n")
	if i < 0 {
		if !strings.HasPrefix(body, partsHeading+"\n") {
			return nil
		}
		i = -1
	}
	sec := body[i+1:]
	locs := partHeading.FindAllStringSubmatchIndex(sec, -1)
	var parts []planPart
	for n, loc := range locs {
		end := len(sec)
		if n+1 < len(locs) {
			end = locs[n+1][0]
		}
		// A later "## " heading ends the section.
		desc := sec[loc[1]:end]
		if j := strings.Index(desc, "\n## "); j >= 0 {
			desc = desc[:j]
		}
		title := strings.TrimSpace(sec[loc[4]:loc[5]])
		if title == "" {
			title = fmt.Sprintf("Part %d", n+1)
		}
		part := planPart{Title: title}
		desc = strings.TrimSpace(desc)
		first, rest, _ := strings.Cut(desc, "\n")
		if m := partAssignment.FindStringSubmatch(strings.TrimSpace(first)); m != nil && (m[1] != "" || m[2] != "") {
			part.Size, part.Worker = m[1], m[2]
			desc = strings.TrimSpace(rest)
		}
		part.Description = desc
		parts = append(parts, part)
	}
	if len(parts) < 2 {
		return nil
	}
	return parts
}

// parallel reports whether developers build in their own copies.
func (c *Coordinator) parallel() bool { return c.Cfg.Parallel() }

// TaskWS is the workspace an implementation task is built in: its own copy
// in parallel mode, otherwise the run worktree.
func (c *Coordinator) TaskWS(task *model.Task) *workspace.Manager {
	if task == nil || task.Kind != model.KindImplement || !c.parallel() {
		return c.WS
	}
	return c.WS.Part(task.Seq)
}

// PrepareTaskWS makes sure an implementation task's copy exists before its
// developer works: in parallel mode it is cut from the run branch as it is
// now, with every part merged so far.
func (c *Coordinator) PrepareTaskWS(ctx context.Context, task *model.Task) (*workspace.Manager, error) {
	ws := c.TaskWS(task)
	if ws == c.WS {
		return ws, nil
	}
	c.integrateMu.Lock()
	defer c.integrateMu.Unlock()
	head, err := c.WS.Head(ctx)
	if err != nil {
		return nil, err
	}
	return ws, ws.Ensure(ctx, head)
}

// diffBase is where a candidate's changes start: the run's base commit, or
// for a part, where its copy meets the run branch.
func (c *Coordinator) diffBase(ctx context.Context, task *model.Task, commit string) string {
	if task == nil || !c.parallel() || task.Kind != model.KindImplement || commit == "" {
		return c.Base
	}
	return c.WS.ForkPoint(ctx, c.Branch, commit)
}

// integrate merges an approved part into the run branch and completes its
// task, or sends it back to its developer when it conflicts.
func (c *Coordinator) integrate(taskID string) {
	c.integrateMu.Lock()
	defer c.integrateMu.Unlock()
	defer c.trackOp(ids.New("merge"), func() {})()
	ctx := context.Background()
	task, err := c.St.GetTask(taskID)
	if err != nil || task.State != model.TaskReviewing || task.ReviewedCommit == "" {
		return
	}
	rev := task.ReviewedCommit
	part := strings.TrimPrefix(task.Title, "Implement: ")
	merged, err := c.WS.MergeIn(ctx, rev, fmt.Sprintf("crew: merge #%d %s\n\nRun: %s", task.Seq, part, c.RunID))
	var ae *workspace.ApplyError
	switch {
	case err == nil:
		_ = c.Update(func(t *Txn) error {
			task, err := t.GetTask(taskID)
			if err != nil || task.State != model.TaskReviewing || task.ReviewedCommit != rev {
				return err
			}
			// The part is now in the run branch at merged.Commit; that is the
			// commit later publication and Apply build on.
			task.ReviewedCommit = merged.Commit
			how := "merged"
			if merged.FastForward || merged.Commit == rev {
				how = "fast-forwarded"
			}
			if err := t.Transition(task, model.TaskCompleted, fmt.Sprintf("approved at %s; %s into %s at %s", short(rev), how, c.Branch, short(merged.Commit)), "coordinator"); err != nil {
				return err
			}
			t.Emit(model.EvIntegrated, task.ID, "", "coordinator", fmt.Sprintf("#%d %s %s into %s (%s)", task.Seq, part, how, c.Branch, short(merged.Commit)),
				map[string]any{"commit": rev, "merged": merged.Commit, "fast_forward": merged.FastForward})
			return t.afterTaskTerminal()
		})
	case errors.As(err, &ae) && ae.Reason == workspace.ApplyConflict:
		c.conflicted(ctx, task, rev, ae.Files)
	default:
		reason := "could not merge the approved part into " + c.Branch + ": " + firstLine(err.Error(), 300)
		_ = c.Update(func(t *Txn) error {
			task, err := t.GetTask(taskID)
			if err != nil || task.State != model.TaskReviewing {
				return err
			}
			t.Emit(model.EvWorkspace, task.ID, "", "coordinator", reason, nil)
			return t.Transition(task, model.TaskBlocked, reason, "coordinator")
		})
	}
}

// conflicted sends a part that conflicts with the run branch back to its
// developer: the run branch is merged into their copy, leaving conflict
// markers, and the resolved result is reviewed again.
func (c *Coordinator) conflicted(ctx context.Context, task *model.Task, rev string, files []string) {
	ws := c.TaskWS(task)
	left, err := ws.MergeFrom(ctx, c.Branch, fmt.Sprintf("crew: merge %s into #%d", c.Branch, task.Seq))
	_ = c.Update(func(t *Txn) error {
		task, gerr := t.GetTask(task.ID)
		if gerr != nil || task.State != model.TaskReviewing || task.ReviewedCommit != rev {
			return gerr
		}
		task.ReviewedCommit = ""
		dev := t.agentName(task.OwnerAgentID)
		var body string
		switch {
		case err != nil:
			body = fmt.Sprintf("Your approved part (%s) conflicts with work merged into the run branch %s since you started, in: %s. crew could not merge the run branch into your copy (%v). Merge %s into your workspace, resolve the conflicts keeping both sides' intent, run the checks, and call submit_for_review again.",
				short(rev), c.Branch, strings.Join(files, ", "), err, c.Branch)
		case len(left) > 0:
			body = fmt.Sprintf("Your approved part (%s) conflicts with work merged into the run branch %s since you started. crew merged %s into your copy; these files have conflict markers: %s. Resolve every conflict keeping both sides' intent (the other parts are approved work), run the checks, and call submit_for_review again. The resolved revision is reviewed again.",
				short(rev), c.Branch, c.Branch, strings.Join(left, ", "))
		default:
			body = fmt.Sprintf("Your approved part (%s) conflicted with work merged into the run branch %s since you started (%s). crew merged %s into your copy and git resolved it on its own; check the result, run the checks, and call submit_for_review again.",
				short(rev), c.Branch, strings.Join(files, ", "), c.Branch)
		}
		if _, _, err := t.postMessage(&model.Message{TaskID: task.ID, Sender: "coordinator", Recipient: dev, Type: model.MsgMessage,
			Body: body, IdempotencyKey: "conflict-" + task.ID + "-" + rev}); err != nil {
			return err
		}
		t.Emit(model.EvWorkspace, task.ID, "", "coordinator", fmt.Sprintf("#%d conflicts with %s in %s; sent back to %s", task.Seq, c.Branch, strings.Join(files, ", "), dev),
			map[string]any{"commit": rev, "files": files, "conflicts": left})
		if err := t.Transition(task, model.TaskChangesRequested, "conflicts with parts merged before it", "coordinator"); err != nil {
			return err
		}
		return t.Transition(task, model.TaskQueued, "resolve the merge conflicts with "+c.Branch, "coordinator")
	})
}

// pendingIntegrations lists approved parts not yet merged into the run
// branch (the runner stopped in between).
func (c *Coordinator) pendingIntegrations() []string {
	if !c.parallel() {
		return nil
	}
	tasks, _ := c.St.ListTasks(c.RunID)
	var out []string
	for _, t := range tasks {
		if t.Kind == model.KindImplement && t.State == model.TaskReviewing && t.ReviewedCommit != "" {
			out = append(out, t.ID)
		}
	}
	return out
}

// leastBusy picks the agent with the fewest unfinished tasks of kind, in
// team order on a tie.
func (t *Txn) leastBusy(names []string, kind model.TaskKind) (*model.Agent, error) {
	if len(names) == 0 {
		return nil, errors.New("no agent for the role")
	}
	tasks, err := t.ListTasks(t.c.RunID)
	if err != nil {
		return nil, err
	}
	load := map[string]int{}
	for _, x := range tasks {
		if x.Kind == kind && !x.State.Terminal() {
			load[x.OwnerAgentID]++
		}
	}
	var best *model.Agent
	for _, n := range names {
		a, err := t.GetAgentByName(t.c.RunID, n)
		if err != nil {
			return nil, err
		}
		if a.State == model.AgentStopped {
			continue
		}
		if best == nil || load[a.ID] < load[best.ID] {
			best = a
		}
	}
	if best == nil {
		return t.GetAgentByName(t.c.RunID, names[0])
	}
	return best, nil
}
