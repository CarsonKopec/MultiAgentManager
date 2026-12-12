package coord

// Sessions: a run that is a conversation with one supervisor (the lead).
// The human's messages reach the lead as chat turns, and its reply goes back
// into the conversation. When the human asks for work, the lead submits a
// plan from the chat; it is approved (workflow.approve_plan), built by the
// workers, reviewed and checked like a run's plan. A finished request does
// not end the session: crew notes the outcome in the conversation and waits
// for the next message. The human ends the session, and asks for the pull
// request when they want one.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"crew/internal/config"
	"crew/internal/ids"
	"crew/internal/model"
	"crew/internal/tools"
)

// SessionLead is the supervisor a session talks with; empty for a run.
func (c *Coordinator) SessionLead() string { return c.lead }

func (c *Coordinator) session() bool { return c.lead != "" }

// SessionWaiting reports whether the session waits only for the human's
// next message (see store.Q.SessionWaiting).
func (c *Coordinator) SessionWaiting() bool {
	run, err := c.St.GetRun(c.RunID)
	return err == nil && c.St.SessionWaiting(run)
}

// chatTurn reports whether a turn is the lead answering the human in a
// session.
func (c *Coordinator) chatTurn(ts *TurnStart) bool {
	return c.session() && ts.Purpose == "inbox" && ts.Agent.Name == c.lead
}

// sessionRequest is the plan task of the request a session is working on,
// or the latest one; nil before the first.
func sessionRequest(tasks []*model.Task) *model.Task {
	var last *model.Task
	for _, t := range tasks {
		if t.Kind == model.KindPlan && t.ParentID == "" && (last == nil || t.Seq > last.Seq) {
			last = t
		}
	}
	return last
}

// inFlight is the first unfinished task, if any work is still going.
func inFlight(tasks []*model.Task) *model.Task {
	for _, t := range tasks {
		if !t.State.Terminal() {
			return t
		}
	}
	return nil
}

// startRequest records a new request from a chat turn: a plan task the lead
// owns, already being planned, so the plan submitted in the same turn
// belongs to it.
func (t *Txn) startRequest(lead *model.Agent, request, summary string) (*model.Task, error) {
	tasks, err := t.ListTasks(t.c.RunID)
	if err != nil {
		return nil, err
	}
	if busy := inFlight(tasks); busy != nil {
		return nil, fmt.Errorf("work for an earlier request is still going (#%d %s, %s). Tell the human you will start this once it is done; you are told when it finishes", busy.Seq, busy.Title, busy.State)
	}
	request = strings.TrimSpace(request)
	if request == "" {
		request = strings.TrimSpace(summary)
	}
	if request == "" {
		return nil, errors.New("submit_plan in a session needs the request: what the human asked for, in a sentence or two")
	}
	seq, err := t.NextTaskSeq(t.c.RunID)
	if err != nil {
		return nil, err
	}
	task := &model.Task{ID: ids.New("t"), RunID: t.c.RunID, Seq: seq, Kind: model.KindPlan, Title: "Plan: " + firstLine(request, 80),
		Description: t.c.Red.String(request), State: model.TaskRunning, OwnerAgentID: lead.ID}
	if err := t.InsertTask(task); err != nil {
		return nil, err
	}
	if err := t.InsertAssignment(ids.New("asg"), t.c.RunID, task.ID, lead.ID, "requested in the session", model.HumanName); err != nil {
		return nil, err
	}
	t.Emit(model.EvTaskCreated, task.ID, lead.ID, lead.Name, fmt.Sprintf("#%d request taken on by %s", seq, lead.Name), task)
	return task, nil
}

// requestOutcome ends the session's latest request once all its work is
// over: done when a part (or an answer) was finished, otherwise cancelled
// or not finished.
func (t *Txn) requestOutcome(tasks []*model.Task) error {
	req := sessionRequest(tasks)
	if req == nil {
		return nil
	}
	built, parts, cancelled := 0, 0, true
	for _, x := range tasks {
		if x.Kind != model.KindImplement || !sameRequest(tasks, x, req) {
			continue
		}
		parts++
		if x.State == model.TaskCompleted {
			built++
		}
		if x.State != model.TaskCancelled {
			cancelled = false
		}
	}
	switch {
	case built > 0:
		return t.finishRun(model.RunCompleted, "all tasks completed")
	case req.State == model.TaskCancelled || (parts > 0 && cancelled):
		return t.finishRun(model.RunCancelled, "the request was cancelled")
	case parts == 0 && req.State == model.TaskCompleted:
		return nil // nothing was asked of the workers
	}
	reason := "no part was finished"
	if req.StateReason != "" && req.State != model.TaskCompleted {
		reason = req.StateReason
	}
	return t.finishRun(model.RunFailed, reason)
}

// requestFinished stands in for finishing the run in a session: the
// request's outcome is noted in the conversation and the session waits for
// the human's next message.
func (t *Txn) requestFinished(st model.RunStatus, reason string) error {
	tasks, err := t.ListTasks(t.c.RunID)
	if err != nil {
		return err
	}
	req := sessionRequest(tasks)
	title, rootID := "the request", ""
	if req != nil {
		title, rootID = strings.TrimPrefix(req.Title, "Plan: "), req.ID
	}
	detail := strings.TrimSpace(strings.TrimPrefix(reason, "completed;"))
	var body string
	switch st {
	case model.RunCompleted:
		switch {
		case detail == "all tasks completed" && t.c.Cfg.Workflow.Apply == config.ApplyAuto:
			body = fmt.Sprintf("Done: %s. The reviewed work is on %s, and crew is applying it to your checkout (workflow.apply: auto). Ask %s to open a draft pull request when you want one.", title, t.c.Branch, t.c.lead)
			t.applyOnFinish(st)
		case detail == "all tasks completed":
			body = fmt.Sprintf("Done: %s. The reviewed work is on %s; ask %s to open a draft pull request, or apply it to your checkout, when you are ready.", title, t.c.Branch, t.c.lead)
		case strings.HasPrefix(detail, "draft pull request "):
			body = "Published: " + detail + "."
		default:
			body = fmt.Sprintf("Done: %s (%s).", title, detail)
		}
	case model.RunCancelled:
		body = fmt.Sprintf("Cancelled: %s (%s).", title, detail)
	default:
		body = fmt.Sprintf("Not finished: %s (%s). Tell %s what to do next.", title, detail, t.c.lead)
	}
	key := "session-" + rootID + "-" + sha([]byte(string(st) + reason))[:12]
	if _, dup, err := t.postMessage(&model.Message{TaskID: rootID, Sender: "coordinator", Recipient: model.HumanName, Type: model.MsgSystem,
		Body: body, IdempotencyKey: key}); err != nil || dup {
		return err
	}
	t.Emit(model.EvSession, rootID, "", "coordinator", body, map[string]any{"status": st, "reason": reason})
	return nil
}

// replyToHuman posts the lead's answer from a chat turn to the conversation.
func (t *Txn) replyToHuman(turn *model.Turn, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if len(text) > maxMessageBytes {
		text = clipUTF8(text, maxMessageBytes-200) + "\n\n(The reply was cut here: it was longer than a message can be.)"
	}
	_, _, err := t.postMessage(&model.Message{TaskID: turn.TaskID, Sender: t.c.lead, Recipient: model.HumanName, Type: model.MsgMessage,
		Body: text, IdempotencyKey: "reply-" + turn.ID})
	return err
}

// EndSession closes a session the human is done with. Work still going
// must finish (or be cancelled) first.
func (c *Coordinator) EndSession(actor string) error {
	if !c.session() {
		return errors.New("this run is not a session")
	}
	return c.Update(func(t *Txn) error {
		run, err := t.GetRun(c.RunID)
		if err != nil {
			return err
		}
		if run.Status.Terminal() {
			return nil
		}
		tasks, err := t.ListTasks(c.RunID)
		if err != nil {
			return err
		}
		if busy := inFlight(tasks); busy != nil {
			return fmt.Errorf("work is still going (#%d %s, %s); wait for it, or cancel the session", busy.Seq, busy.Title, busy.State)
		}
		return t.closeRun(model.RunCompleted, "session ended by "+actor)
	})
}

// PublishSession asks to push the session's reviewed work and open (or
// update) its draft pull request, as workflow.approve_publication says.
// It returns what happens next, for the human or the lead.
func (c *Coordinator) PublishSession(actor string) (string, error) {
	if !c.session() {
		return "", errors.New("publishing on request is for sessions; a run publishes when it finishes")
	}
	var out string
	err := c.Update(func(t *Txn) error {
		run, err := t.GetRun(c.RunID)
		if err != nil {
			return err
		}
		if run.Status.Terminal() {
			return fmt.Errorf("the session is %s", run.Status)
		}
		tasks, err := t.ListTasks(c.RunID)
		if err != nil {
			return err
		}
		if busy := inFlight(tasks); busy != nil {
			return fmt.Errorf("work is still going (#%d %s); publish once it is done", busy.Seq, busy.Title)
		}
		final := lastCompleted(tasks)
		if final == nil {
			return errors.New("nothing is finished yet: there is no reviewed work to publish")
		}
		if t.c.Cfg.DataPolicy == "local_only" {
			return errors.New("publication is disabled by data policy local_only")
		}
		pushed := ""
		if run.PRURL != "" {
			pushed = t.lastPushed()
			if pushed == final.ReviewedCommit {
				out = "The pull request already has the latest work: " + run.PRURL
				return nil
			}
		}
		from := c.Base
		if pushed != "" {
			from = pushed
		}
		if diff, err := c.WS.Diff(context.Background(), from, final.ReviewedCommit); err == nil && strings.TrimSpace(diff) == "" {
			return errors.New("the finished work changes no files (a report), so there is nothing to publish")
		}
		ap, err := t.publishApproval(run, final, actor)
		if err != nil {
			return err
		}
		switch {
		case ap == nil:
			out = "Publication is already waiting for approval or under way."
		case ap.Status == model.ApprovalPending:
			out = "Waiting for the human's approval: " + ap.Action
		default:
			out = ap.Action + ": under way."
		}
		return nil
	})
	return out, err
}

// publishApproval asks to publish final (approval kind publish) unless one
// is already pending or approved for it; nil when there is one. Without
// workflow.approve_publication it is approved at once and published.
func (t *Txn) publishApproval(run *model.Run, final *model.Task, requester string) (*model.Approval, error) {
	if aps, err := t.ListApprovals(t.c.RunID, false); err == nil {
		for _, a := range aps {
			if a.Kind == model.ApprovePublish && a.Revision == final.ReviewedCommit && (a.Status == model.ApprovalPending || a.Status == model.ApprovalApproved) {
				return nil, nil
			}
		}
	}
	title := strings.TrimPrefix(strings.TrimPrefix(final.Title, "Implement: "), ciFixPrefix)
	if t.c.session() {
		if req := sessionRequestFor(t, final); req != nil {
			title = strings.TrimPrefix(req.Title, "Plan: ")
		}
	}
	action := fmt.Sprintf("Push %s and open a draft pull request", t.c.Branch)
	if run.PRURL != "" {
		action = fmt.Sprintf("Push %s to %s (updates %s)", short(final.ReviewedCommit), t.c.Branch, run.PRURL)
	}
	args := mustJSON(map[string]any{"remote": t.c.Cfg.Publish.Remote, "branch": t.c.Branch, "base": t.c.Cfg.Publish.Base, "title": title})
	ap := &model.Approval{ID: ids.New("ap"), RunID: t.c.RunID, TaskID: final.ID, Kind: model.ApprovePublish,
		Action: action, Target: t.c.Cfg.Publish.Remote,
		Args: args, Revision: final.ReviewedCommit, Requester: requester, Status: model.ApprovalPending}
	if *t.c.Cfg.Workflow.ApprovePublication {
		return ap, t.requestApproval(ap, 24*time.Hour)
	}
	ap.Status = model.ApprovalApproved
	if err := t.requestApproval(ap, 0); err != nil {
		return nil, err
	}
	_ = t.Tx.DecideApproval(ap.ID, model.ApprovalApproved, "policy", "approve_publication: false", "")
	t.After(func() { go t.c.Publish(context.Background(), ap.ID) })
	return ap, nil
}

// sessionRequestFor finds the request (root plan task) a task belongs to.
func sessionRequestFor(t *Txn, task *model.Task) *model.Task {
	for x, n := task, 0; x != nil && n < 20; n++ {
		if x.Kind == model.KindPlan && x.ParentID == "" {
			return x
		}
		if x.ParentID == "" {
			return nil
		}
		p, err := t.GetTask(x.ParentID)
		if err != nil {
			return nil
		}
		x = p
	}
	return nil
}

// OpenPullRequest is the lead's open_pull_request tool: the human asked
// for the pull request in the conversation.
func (c *Coordinator) OpenPullRequest(caller Caller) tools.Result {
	if !c.session() || caller.Agent.Name != c.lead {
		return tools.Errorf("open_pull_request is only for the supervisor of a session; a run publishes when it finishes")
	}
	msg, err := c.PublishSession(caller.Agent.Name)
	if err != nil {
		return tools.Errorf("%v", err)
	}
	return tools.OK("%s. Tell the human.", strings.TrimSuffix(msg, "."))
}

// limitUsage is the turns and cost the limits bound. For a run, all of
// them. A session is bounded per request: the request in progress counts
// from when it started (bounded is false between requests, when only the
// human's messages start turns).
func (t *Txn) limitUsage(run *model.Run) (turns int, cost float64, bounded bool) {
	if !t.c.session() {
		return run.TotalTurns, run.CostUSD, true
	}
	tasks, err := t.ListTasks(t.c.RunID)
	if err != nil || inFlight(tasks) == nil {
		return 0, 0, false
	}
	req := sessionRequest(tasks)
	if req == nil {
		return 0, 0, false
	}
	all, _ := t.ListTurns(t.c.RunID, "")
	for _, x := range all {
		if !x.StartedAt.Before(req.CreatedAt) {
			turns++
			cost += x.CostUSD
		}
	}
	return turns, cost, true
}

// sessionSection tells the lead where the session stands: its branch, pull
// request and the requests so far.
func (c *Coordinator) sessionSection(run *model.Run) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\n## Session\nYou are in a conversation with the human: %s. The work lands on branch %s", run.Goal, c.Branch)
	if run.PRURL != "" {
		fmt.Fprintf(&b, "; draft pull request %s", run.PRURL)
	}
	b.WriteString(".\n")
	tasks, _ := c.St.ListTasks(c.RunID)
	var lines []string
	for _, t := range tasks {
		if t.Kind != model.KindPlan || t.ParentID != "" {
			continue
		}
		state := string(t.State)
		var built, open int
		for _, x := range tasks {
			if x.Kind == model.KindImplement && sameRequest(tasks, x, t) {
				if x.State == model.TaskCompleted {
					built++
				} else if !x.State.Terminal() {
					open++
				}
			}
		}
		switch {
		case open > 0:
			state = fmt.Sprintf("being built (%d part(s) open)", open)
		case t.State == model.TaskWaiting:
			state = "plan waiting for the human's approval"
		case t.State == model.TaskCompleted && built > 0:
			state = fmt.Sprintf("done (%d part(s) built and reviewed)", built)
		}
		lines = append(lines, fmt.Sprintf("- #%d %s: %s", t.Seq, strings.TrimPrefix(t.Title, "Plan: "), state))
	}
	if len(lines) > 0 {
		if len(lines) > 15 {
			lines = append([]string{fmt.Sprintf("- (%d earlier requests)", len(lines)-15)}, lines[len(lines)-15:]...)
		}
		b.WriteString("Requests so far:\n" + strings.Join(lines, "\n") + "\n")
	}
	return b.String()
}

// sameRequest reports whether task x belongs to request root.
func sameRequest(tasks []*model.Task, x, root *model.Task) bool {
	byID := map[string]*model.Task{}
	for _, t := range tasks {
		byID[t.ID] = t
	}
	for n := 0; x != nil && n < 20; n++ {
		if x.ID == root.ID {
			return true
		}
		x = byID[x.ParentID]
	}
	return false
}

// conversationSection is the recent conversation, so the lead keeps the
// thread even when its backend starts a new conversation. The messages this
// turn answers are listed apart ("New messages for you").
func (c *Coordinator) conversationSection(ts *TurnStart) string {
	msgs, err := c.St.ListRunMessages(c.RunID)
	if err != nil {
		return ""
	}
	pending := map[string]bool{}
	for _, m := range ts.Pending {
		pending[m.ID] = true
	}
	var lines []string
	for _, m := range msgs {
		if pending[m.ID] || !(m.Recipient == model.HumanName || m.Sender == model.HumanName) {
			continue
		}
		who := m.Sender
		if who == model.HumanName {
			who = "human"
		}
		lines = append(lines, fmt.Sprintf("**%s:** %s", who, clipUTF8(strings.TrimSpace(m.Body), 1500)))
	}
	if len(lines) == 0 {
		return ""
	}
	if len(lines) > 16 {
		lines = lines[len(lines)-16:]
	}
	return "\n## Conversation so far (latest last)\n" + strings.Join(lines, "\n\n") + "\n"
}

// chatInstruction is what the lead does in a chat turn.
func (c *Coordinator) chatInstruction() string {
	return `Answer the human's new messages above: this is a conversation, so write your reply as your final message. It is shown to the human as your answer (do not also send it with send_message). Read the repository as you need to; your workspace is a read-only copy of the session branch.
- Questions, explanations and advice: answer them yourself.
- Work on the repository (changes, fixes, features, reports from the team): call submit_plan with the request (what the human asked for, in a sentence or two), the plan and acceptance criteria. Your workers build it, reviewers review it, and you check the result as usual; you are told when it is done. Then tell the human what you planned. If work for an earlier request is still going, say so and take the new one on when that is done.
- When the human asks for the pull request, call open_pull_request.
- If the request is unclear, ask in your reply; do not guess at large work.
Do not edit files yourself. End your turn after replying.
`
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
