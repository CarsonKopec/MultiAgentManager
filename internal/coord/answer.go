package coord

import (
	"context"
	"fmt"
	"os"
	"strings"

	"crew/internal/ids"
	"crew/internal/model"
	"crew/internal/tools"
)

// answerPrefix titles the task that carries the planner's own answer to a
// question. It stands where the implementation task would: a reviewer
// checks the answer once, and their findings are added to it as notes
// instead of starting a revision round.
const answerPrefix = "Answer: "

// isAnswer reports whether an implementation task carries a direct answer.
func isAnswer(t *model.Task) bool {
	return t != nil && t.Kind == model.KindImplement && strings.HasPrefix(t.Title, answerPrefix)
}

// answersQuestions reports whether the planner may answer questions itself
// (workflow.answer_questions).
func (c *Coordinator) answersQuestions() bool {
	return c.Cfg.Workflow.AnswerQuestions == nil || *c.Cfg.Workflow.AnswerQuestions
}

// SubmitAnswer completes planning with the planner's own answer when the
// request is a question that needs no repository changes. No plan is
// written or approved and no developer turn runs. Like a report, the answer
// is bound to an empty commit so its review stays tied to an exact
// revision; it is reviewed once (see noteAnswer).
func (c *Coordinator) SubmitAnswer(ctx context.Context, caller Caller, summary, answer string) tools.Result {
	if !c.answersQuestions() {
		return tools.Errorf("this team does not answer questions directly (workflow.answer_questions: false); write a plan with submit_plan")
	}
	task, err := c.St.GetTask(caller.TaskID)
	if err != nil || task.Kind != model.KindPlan {
		return tools.Errorf("submit_answer is only valid during a planning task turn")
	}
	if task.OwnerAgentID != caller.Agent.ID {
		return tools.Errorf("you do not own planning task #%d", task.Seq)
	}
	if task.State != model.TaskRunning {
		return tools.Errorf("planning task #%d is %s; it was already submitted", task.Seq, task.State)
	}
	if strings.TrimSpace(answer) == "" {
		return tools.Errorf("the answer is empty; pass the complete answer in Markdown")
	}
	// The answer is recorded in the run workspace; work in progress there
	// must not be disturbed.
	tasks, _ := c.St.ListTasks(c.RunID)
	for _, x := range tasks {
		if (x.Kind == model.KindImplement || x.Kind == model.KindReview) && !x.State.Terminal() {
			return tools.Errorf("task #%d is still in progress in the run workspace, so this request cannot be answered directly; write a plan with submit_plan instead", x.Seq)
		}
	}
	if dirty, st := c.WS.Dirty(ctx); dirty {
		return tools.Errorf("the run workspace has uncommitted changes:\n%s\nWrite a plan with submit_plan instead", limit(st, 2000))
	}
	title := strings.TrimPrefix(task.Title, "Plan: ")
	msg := fmt.Sprintf("crew: answer to %s\n\n%s\n\nRun: %s\nTask: #%d", title, summary, c.RunID, task.Seq)
	commit, err := c.WS.CommitEmpty(ctx, c.Red.String(msg), caller.Agent.Name)
	if err != nil {
		return tools.Errorf("could not record the answer revision: %v", err)
	}
	var reviewTasks []*model.Task
	err = c.Update(func(t *Txn) error {
		task, err := t.GetTask(task.ID)
		if err != nil {
			return err
		}
		if task.State != model.TaskRunning || task.OwnerAgentID != caller.Agent.ID {
			return fmt.Errorf("planning task #%d changed state while recording the answer (%s)", task.Seq, task.State)
		}
		if err := t.Transition(task, model.TaskCompleted, "answered directly; no plan needed", caller.Agent.Name); err != nil {
			return err
		}
		seq, err := t.NextTaskSeq(c.RunID)
		if err != nil {
			return err
		}
		ans := &model.Task{ID: ids.New("t"), RunID: c.RunID, ParentID: task.ID, Seq: seq, Kind: model.KindImplement,
			Title: answerPrefix + title, Description: task.Description, State: model.TaskQueued, OwnerAgentID: caller.Agent.ID,
			CandidateCommit: commit, Revision: 1}
		if err := t.InsertTask(ans); err != nil {
			return err
		}
		if err := t.InsertAssignment(ids.New("asg"), c.RunID, ans.ID, caller.Agent.ID, "answered the question", caller.Agent.Name); err != nil {
			return err
		}
		t.Emit(model.EvTaskCreated, ans.ID, caller.Agent.ID, caller.Agent.Name, fmt.Sprintf("#%d answer by %s", seq, caller.Agent.Name), ans)
		art, err := t.SaveArtifact(ans.ID, "report", commit, []byte(answer))
		if err != nil {
			return err
		}
		if err := t.Transition(ans, model.TaskReadyForReview, "answer", caller.Agent.Name); err != nil {
			return err
		}
		t.Emit(model.EvReport, ans.ID, caller.Agent.ID, caller.Agent.Name, fmt.Sprintf("answer submitted (%s): %s", humanBytes(len(answer)), firstLine(summary, 120)),
			map[string]any{"commit": commit, "revision": 1, "artifact": art.ID, "answer": true, "summary": c.Red.String(summary), "text": c.Red.String(answer)})
		if aps, err := t.ListApprovals(c.RunID, true); err == nil {
			for _, a := range aps {
				if a.Kind == model.ApprovePublish && a.Revision != commit {
					_ = t.Tx.DecideApproval(a.ID, model.ApprovalExpired, "coordinator", "superseded by "+commit[:10], "")
				}
			}
		}
		reviewTasks, err = t.createReviewTasks(ans, summary, art.ID)
		return err
	})
	if err != nil {
		return tools.Errorf("%v", err)
	}
	var who []string
	for _, rt := range reviewTasks {
		who = append(who, fmt.Sprintf("#%d %s", rt.Seq, c.AgentName(rt.OwnerAgentID)))
	}
	return tools.OK("Answer recorded; no plan is needed. Review requested from %s; their findings will be added to your answer as notes. Your turn is done: end it now.",
		strings.Join(who, ", "))
}

// noteAnswer completes an answer once its review panel has decided. There
// is no revision round: reviewers' findings (and any request for changes)
// are appended to the answer as notes for the human.
func (t *Txn) noteAnswer(parent *model.Task, rev string, panel []*model.Review, actor string) (tools.Result, error) {
	notes, n := answerNotes(panel)
	reason := "answer approved"
	if notes != "" {
		reason = "answered; reviewer notes added"
		text := ""
		if a := t.c.reportFor(t, rev); a != nil {
			b, err := os.ReadFile(a.Path)
			if err != nil {
				return tools.Result{}, fmt.Errorf("read the answer: %w", err)
			}
			text = strings.TrimRight(string(b), "\n") + "\n\n"
		}
		full := text + notes
		art, err := t.SaveArtifact(parent.ID, "report", rev, []byte(full))
		if err != nil {
			return tools.Result{}, err
		}
		t.Emit(model.EvReport, parent.ID, "", "coordinator", fmt.Sprintf("reviewer notes added to the answer (%d finding(s))", n),
			map[string]any{"commit": rev, "revision": parent.Revision, "artifact": art.ID, "answer": true, "notes": true, "text": t.c.Red.String(notes)})
	}
	parent.ReviewedCommit = rev
	if err := t.Transition(parent, model.TaskCompleted, reason, actor); err != nil {
		return tools.Result{}, err
	}
	out := tools.OK("Review recorded. The answer is complete; there is no revision round. End your turn.")
	if notes != "" {
		out = tools.OK("Review recorded. Your findings were added to the answer as notes for the human; there is no revision round. End your turn.")
	}
	return out, t.afterTaskTerminal()
}

// answerNotes renders the reviewers' findings as a notes section, and
// counts them. Reviewers who approved without findings add nothing.
func answerNotes(panel []*model.Review) (string, int) {
	var b strings.Builder
	n := 0
	for _, r := range panel {
		if r.Verdict == "approve" && len(r.Findings) == 0 {
			continue
		}
		verdict := "approved"
		if r.Verdict != "approve" {
			verdict = "asked for changes"
		}
		fmt.Fprintf(&b, "**%s** (%s): %s\n", r.Reviewer, verdict, strings.TrimSpace(r.Summary))
		if len(r.Findings) > 0 {
			b.WriteString("\n")
		}
		for i, f := range r.Findings {
			n++
			loc := f.File
			if f.Line > 0 {
				loc = fmt.Sprintf("%s:%d", f.File, f.Line)
			}
			if loc != "" {
				loc = " `" + loc + "`"
			}
			sev := ""
			if f.Severity != "" {
				sev = " [" + f.Severity + "]"
			}
			fmt.Fprintf(&b, "%d.%s%s %s\n", i+1, sev, loc, strings.TrimSpace(f.Text))
		}
		b.WriteString("\n")
	}
	if b.Len() == 0 {
		return "", 0
	}
	return "---\n\n## Reviewer notes\n\n_The answer was reviewed once. These notes were not worked into the answer above; read them alongside it._\n\n" +
		strings.TrimRight(b.String(), "\n") + "\n", n
}
