package coord

import (
	"context"
	"fmt"
	"os"
	"strings"

	"crew/internal/model"
	"crew/internal/tools"
)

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
	ws := c.TaskWS(task)
	if dirty, st := ws.Dirty(ctx); dirty {
		return tools.Errorf("the workspace has uncommitted changes:\n%s\nA report must leave the repository unchanged: revert these changes, or submit them with submit_for_review", limit(st, 2000))
	}
	head, err := ws.Head(ctx)
	if err != nil {
		return tools.Errorf("cannot read the workspace revision: %v", err)
	}
	if diff, _ := ws.Diff(ctx, c.diffBase(ctx, task, head), head); strings.TrimSpace(diff) != "" {
		return tools.Errorf("the branch already changes files since the base commit; submit those changes with submit_for_review and put the analysis in its summary")
	}
	msg := fmt.Sprintf("crew: report for %s (revision %d)\n\n%s\n\nRun: %s\nTask: #%d", strings.TrimPrefix(task.Title, "Implement: "), task.Revision+1, summary, c.RunID, task.Seq)
	commit, err := ws.CommitEmpty(ctx, c.Red.String(msg), caller.Agent.Name)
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
