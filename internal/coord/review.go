package coord

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"crew/internal/config"
	"crew/internal/ids"
	"crew/internal/model"
	"crew/internal/store"
	"crew/internal/tools"
	"crew/internal/workspace"
)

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
	ws := c.TaskWS(task)
	commit, err := ws.CommitCandidate(ctx, c.Red.String(msg), caller.Agent.Name)
	if errors.Is(err, workspace.ErrNoChanges) {
		head, _ := ws.Head(ctx)
		if head == c.Base || head == task.CandidateCommit || head == c.diffBase(ctx, task, head) {
			return tools.Errorf("there are no changes since the last candidate; make the changes first. If the approved plan needs no repository changes (an answer, analysis or advice), deliver it with submit_report instead")
		}
		if c.reviewedBefore(head) {
			return tools.Errorf("there are no changes since the last reviewed revision %s; make the changes first", short(head))
		}
		commit = head
	} else if err != nil {
		return tools.Errorf("could not record the candidate commit: %v", err)
	}
	diff, _ := ws.Diff(ctx, c.diffBase(ctx, task, commit), commit)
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
		if isAnswer(impl) {
			body = fmt.Sprintf("Review requested for %s's answer on task #%d. The answer is in your task brief; it changes no files. You review it once: your findings are added to the answer as notes for the human, and there is no revision round.\n\n%s", dev, impl.Seq, summary)
		} else if t.c.reportFor(t, impl.CandidateCommit) != nil {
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

// revisionLimit is the review-round limit for an implementation task, and
// its setting: reports get limits.max_report_revisions.
func (c *Coordinator) revisionLimit(q artifactLister, task *model.Task) (config.Limit, string) {
	if c.reportFor(q, task.CandidateCommit) != nil {
		return c.Cfg.Limits.ReportRevisions(), "max_report_revisions"
	}
	return c.Cfg.Limits.MaxReviewRevisions, "max_review_revisions"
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
	anyCheck bool     // the last problem is the require_checks rule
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
		g.anyCheck = true
		g.Problems = append(g.Problems, fmt.Sprintf("no passing check is recorded for revision %s; run run_check first", short(revision)))
	}
	return g
}

// withoutAnyCheckRule drops the require_checks rule (some check must pass),
// keeping the workflow.checks requirements.
func (g GateStatus) withoutAnyCheckRule() GateStatus {
	if !g.anyCheck {
		return g
	}
	g.Problems = g.Problems[:len(g.Problems)-1]
	g.OK = len(g.Problems) == 0
	g.anyCheck = false
	return g
}

// reviewedBefore reports whether commit was already approved for an earlier
// task.
func (c *Coordinator) reviewedBefore(commit string) bool {
	tasks, _ := c.St.ListTasks(c.RunID)
	for _, t := range tasks {
		if t.Kind == model.KindImplement && t.ReviewedCommit == commit {
			return true
		}
	}
	return false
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
	pws := c.TaskWS(parent)
	head, _ := pws.Head(ctx)
	dirty, _ := pws.Dirty(ctx)
	// A report changes no files, so there is nothing for checks to verify.
	if verdict == "approve" && c.reportFor(&c.St.Q, rev) == nil {
		g := c.CheckGate(&c.St.Q, rev)
		if ac := c.AgentCfg(caller.Agent.Name); ac != nil && ac.Backend == config.BackendCodeRabbit {
			// CodeRabbit cannot run checks; workflow.checks still gate it.
			g = g.withoutAnyCheckRule()
		}
		if !g.OK {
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
			} else if isAnswer(parent) {
				decision = "notes added to the answer"
			}
			t.Emit(model.EvReview, parent.ID, "", "coordinator",
				fmt.Sprintf("review panel on %s: %d of %d approved (quorum %s): %s", short(rev), approvals, len(panel), quorum, decision),
				map[string]any{"approvals": approvals, "reviews": len(panel), "quorum": quorum, "approved": approved})
		}
		// An answer is reviewed once: findings become notes, not a revision.
		if isAnswer(parent) {
			var err error
			out, err = t.noteAnswer(parent, rev, panel, caller.Agent.Name)
			return err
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
				out = tools.OK("Review recorded, but the workspace has uncommitted changes after the candidate; the worker must submit a new candidate. End your turn.")
				return nil
			}
			parent.ReviewedCommit = rev
			reason := fmt.Sprintf("approved at %s", short(rev))
			if len(panel) > 1 {
				reason = fmt.Sprintf("approved at %s by the review panel (%d of %d)", short(rev), approvals, len(panel))
			}
			if c.parallel() {
				// A part is complete once it is merged into the run branch.
				if err := t.Transition(parent, model.TaskReviewing, reason+"; merging into "+c.Branch, caller.Agent.Name); err != nil {
					return err
				}
				id := parent.ID
				t.After(func() { c.integrate(id) })
				out = tools.OK("Approval of %s recorded. The part is merged into the run branch next. End your turn.", short(rev))
				return nil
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
		most, key := c.revisionLimit(t, parent)
		// A small worker asked for changes a second time hands the part to
		// a large worker, with the findings.
		if parent.Revision >= 2 && !most.Reached(parent.Revision) {
			moved, err := t.handUp(parent, fmt.Sprintf("review asked for changes on revision %d too", parent.Revision), fb.String(), "coordinator")
			if err != nil {
				return err
			}
			if moved {
				out = tools.OK("Changes requested; the task moves to %s, a large worker, with your findings. End your turn.", t.agentName(parent.OwnerAgentID))
				return nil
			}
		}
		if _, _, err := t.postMessage(&model.Message{TaskID: parent.ID, Sender: caller.Agent.Name, Recipient: dev, Type: model.MsgMessage,
			Body: fb.String(), IdempotencyKey: "findings-" + r.ID}); err != nil {
			return err
		}
		if most.Reached(parent.Revision) {
			reason := fmt.Sprintf("review revision limit reached (%d); unresolved findings need a human decision. For more rounds: crew extend %s --revisions 2", most, c.RunID)
			t.Emit(model.EvLimit, parent.ID, "", "coordinator", reason, map[string]any{"limit": key, "findings": merged})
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
