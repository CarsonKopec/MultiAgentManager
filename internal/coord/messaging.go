package coord

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"crew/internal/ids"
	"crew/internal/model"
	"crew/internal/store"
)

const (
	maxMessageBytes  = 32 << 10
	maxPendingInbox  = 200
	inboxPageDefault = 50
)

// Caller identifies an authenticated agent making a tool call. The identity
// comes from the session credential, never from tool arguments.
type Caller struct {
	Agent   *model.Agent
	TurnID  string
	TaskID  string
	Workdir string
	// Writable is true only for the run worktree during a developer turn.
	Writable bool
	// Native is true for CLI backends that use their own file tools.
	Native bool
	// Images is true when the backend shows images in tool results to its
	// model; the others get a text placeholder for each image.
	Images bool
}

func sha(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func firstLine(s string, n int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len([]rune(s)) > n {
		s = string([]rune(s)[:n-1]) + "…"
	}
	return s
}

// postMessage records a message envelope and its pending delivery in the
// same transaction. Duplicate idempotency keys return the original message.
func (t *Txn) postMessage(m *model.Message) (*model.Message, bool, error) {
	if m.IdempotencyKey == "" {
		m.IdempotencyKey = ids.New("k")
	}
	if prev, err := t.MessageByKey(t.c.RunID, m.Sender, m.IdempotencyKey); err == nil {
		return prev, true, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, false, err
	}
	if len(m.Body) > maxMessageBytes {
		return nil, false, fmt.Errorf("message body exceeds %d bytes", maxMessageBytes)
	}
	m.SchemaVersion = model.SchemaVersion
	m.RunID = t.c.RunID
	if m.ID == "" {
		m.ID = ids.New("msg")
	}
	m.Body = t.c.Red.String(m.Body)
	m.CreatedAt = time.Now().UTC()
	if err := t.InsertMessage(m); err != nil {
		return nil, false, err
	}
	if m.Recipient != model.HumanName && m.Recipient != "" && m.Recipient != "*" {
		if err := t.EnqueueDelivery(t.c.RunID, m.ID, m.Recipient); err != nil {
			return nil, false, err
		}
	}
	summary := fmt.Sprintf("%s → %s: %s", m.Sender, m.Recipient, firstLine(m.Body, 120))
	t.Emit(model.EvMessage, m.TaskID, "", m.Sender, summary, m)
	return m, false, nil
}

// resolveTask returns the task a message belongs to (explicit or current).
func (c *Coordinator) resolveTask(q *store.Q, ref, current string) (*model.Task, error) {
	if ref == "" {
		ref = current
	}
	if ref == "" {
		return nil, errors.New("task_id is required (you have no current task)")
	}
	task, err := q.FindTask(c.RunID, ref)
	if err != nil {
		return nil, fmt.Errorf("task %q is not part of this run", ref)
	}
	return task, nil
}

// validateRecipient checks that a recipient exists and can accept messages.
func (t *Txn) validateRecipient(to, sender string) error {
	if to == model.HumanName {
		return nil
	}
	if to == sender {
		return errors.New("cannot message yourself")
	}
	if _, err := t.GetAgentByName(t.c.RunID, to); err != nil {
		return fmt.Errorf("unknown recipient %q (agents: %s, or human)", to, strings.Join(t.c.Cfg.AgentOrder, ", "))
	}
	n, err := t.CountPendingDeliveries(t.c.RunID, to)
	if err != nil {
		return err
	}
	if n >= maxPendingInbox {
		return fmt.Errorf("recipient %s has %d undelivered messages; wait for it to catch up", to, n)
	}
	return nil
}

// SendMessage queues an informational message. Ownership is unchanged.
func (c *Coordinator) SendMessage(sender, to, taskRef, currentTask, text, key string) (*model.Message, error) {
	var out *model.Message
	err := c.Update(func(t *Txn) error {
		if strings.TrimSpace(text) == "" {
			return errors.New("message text is empty")
		}
		if err := t.validateRecipient(to, sender); err != nil {
			return err
		}
		taskID := ""
		// A session's conversation need not be about a task.
		if !(c.session() && taskRef == "" && currentTask == "" && (sender == model.HumanName || to == model.HumanName)) {
			task, err := c.resolveTask(&t.Q, taskRef, currentTask)
			if err != nil {
				return err
			}
			taskID = task.ID
		}
		typ := model.MsgMessage
		m, _, err := t.postMessage(&model.Message{TaskID: taskID, Sender: sender, Recipient: to, Type: typ, Body: text, IdempotencyKey: key})
		out = m
		return err
	})
	return out, err
}

// waitCycle reports whether making asker wait on addressee would create a
// cycle of agents waiting on each other's answers.
func (t *Txn) waitCycle(asker, addressee string) (bool, error) {
	open, err := t.ListQuestions(t.c.RunID, true)
	if err != nil {
		return false, err
	}
	edges := map[string][]string{}
	for _, q := range open {
		if q.Addressee != model.HumanName {
			edges[q.Asker] = append(edges[q.Asker], q.Addressee)
		}
	}
	seen := map[string]bool{}
	var walk func(n string) bool
	walk = func(n string) bool {
		if n == asker {
			return true
		}
		if seen[n] {
			return false
		}
		seen[n] = true
		for _, m := range edges[n] {
			if walk(m) {
				return true
			}
		}
		return false
	}
	return walk(addressee), nil
}

// delegate is the agent that answers the human's questions
// (workflow.human_question_agent), or "".
func (c *Coordinator) delegate() string { return c.Cfg.Workflow.HumanQuestionAgent }

// delegateFor decides where a question for the human goes. It returns the
// delegate when it can take the question, otherwise "" and, when delegation
// is configured, why the human gets it.
func (t *Txn) delegateFor(asker string) (string, string) {
	d := t.c.delegate()
	if d == "" {
		return "", ""
	}
	if d == asker {
		return "", "the delegate itself is asking"
	}
	a, err := t.GetAgentByName(t.c.RunID, d)
	if err != nil {
		return "", "delegate " + d + " is not part of this run"
	}
	if a.State == model.AgentBlocked || a.State == model.AgentStopped {
		return "", "delegate " + d + " is " + string(a.State)
	}
	if err := t.validateRecipient(d, asker); err != nil {
		return "", err.Error()
	}
	if cyc, err := t.waitCycle(asker, d); err != nil || cyc {
		return "", "delegate " + d + " is waiting on an answer that depends on " + asker
	}
	return d, ""
}

// Ask creates a question and returns its id promptly. A question for the
// human goes to the configured delegate agent instead when there is one and
// it can take the question; the original destination is kept on the question.
func (c *Coordinator) Ask(asker, to, taskRef, currentTask, turnID, text, key string) (*model.Question, bool, error) {
	var out *model.Question
	var dup bool
	err := c.Update(func(t *Txn) error {
		if strings.TrimSpace(text) == "" {
			return errors.New("question is empty")
		}
		if err := t.validateRecipient(to, asker); err != nil {
			return err
		}
		task, err := c.resolveTask(&t.Q, taskRef, currentTask)
		if err != nil {
			return err
		}
		if to != model.HumanName {
			if cyc, err := t.waitCycle(asker, to); err != nil {
				return err
			} else if cyc {
				return fmt.Errorf("asking %s would create a wait cycle (%s is already waiting on an answer that depends on you); answer your open questions first or ask the human", to, to)
			}
		}
		routedFrom, note := "", ""
		dest := to
		if to == model.HumanName {
			if d, why := t.delegateFor(asker); d != "" {
				dest, routedFrom = d, model.HumanName
			} else if why != "" {
				note = " (not delegated: " + why + ")"
			}
		}
		qid := ids.New("q")
		m, isDup, err := t.postMessage(&model.Message{TaskID: task.ID, Sender: asker, Recipient: dest, Type: model.MsgQuestion,
			Body: text, QuestionID: qid, IdempotencyKey: key})
		if err != nil {
			return err
		}
		if isDup {
			dup = true
			out, err = t.GetQuestion(m.QuestionID)
			return err
		}
		q := &model.Question{ID: qid, RunID: c.RunID, TaskID: task.ID, Asker: asker, Addressee: dest, Text: m.Body,
			Status: model.QuestionOpen, MessageID: m.ID, AskerTurnID: turnID, CreatedAt: time.Now().UTC(), RoutedFrom: routedFrom}
		// With no question timeout a question waits until it is answered.
		if lim := c.Cfg.Limits.QuestionTimeoutMinutes; !lim.Unlimited() {
			deadline := q.CreatedAt.Add(lim.Minutes())
			q.Deadline = &deadline
		}
		if err := t.InsertQuestion(q); err != nil {
			return err
		}
		summary := fmt.Sprintf("%s asked %s: %s", asker, to, firstLine(text, 120))
		if routedFrom != "" {
			summary = fmt.Sprintf("%s asked %s; routed to %s (workflow.human_question_agent): %s", asker, to, dest, firstLine(text, 120))
		}
		t.Emit(model.EvQuestion, task.ID, "", asker, summary+note, q)
		out = q
		return nil
	})
	return out, dup, err
}

// Reply answers an open question. by is an agent name or "human".
func (c *Coordinator) Reply(by, questionID, text, key string) (*model.Message, error) {
	var out *model.Message
	err := c.Update(func(t *Txn) error {
		q, prev, err := t.openQuestion(by, questionID, key)
		if err != nil || prev != nil {
			out = prev
			return err
		}
		out, err = t.reply(by, q, text, key, nil)
		return err
	})
	return out, err
}

// openQuestion returns the open question by may answer. A question already
// answered by this idempotency key returns the earlier reply instead, so a
// retried call succeeds quietly.
func (t *Txn) openQuestion(by, questionID, key string) (*model.Question, *model.Message, error) {
	q, err := t.GetQuestion(questionID)
	if err != nil || q.RunID != t.c.RunID {
		return nil, nil, fmt.Errorf("unknown question %q", questionID)
	}
	if q.Status != model.QuestionOpen {
		if prev, err := t.MessageByKey(t.c.RunID, by, key); err == nil && key != "" {
			return q, prev, nil
		}
		return nil, nil, fmt.Errorf("question %s is %s", questionID, q.Status)
	}
	if q.Addressee != by && !(by == model.HumanName) {
		return nil, nil, fmt.Errorf("question %s is addressed to %s, not you", questionID, q.Addressee)
	}
	return q, nil, nil
}

// reply answers open question q, attaching artifacts (documents) to the
// reply, and resumes the asker when nothing else holds it.
func (t *Txn) reply(by string, q *model.Question, text, key string, artifacts []string) (*model.Message, error) {
	if strings.TrimSpace(text) == "" {
		return nil, errors.New("reply text is empty")
	}
	m, _, err := t.postMessage(&model.Message{TaskID: q.TaskID, Sender: by, Recipient: q.Asker, Type: model.MsgReply,
		Body: text, ReplyTo: q.MessageID, QuestionID: q.ID, IdempotencyKey: key, Artifacts: artifacts})
	if err != nil {
		return nil, err
	}
	if err := t.AnswerQuestion(q.ID, m.Body, by, m.ID, model.QuestionAnswered); err != nil {
		return nil, err
	}
	summary := fmt.Sprintf("%s answered %s: %s", by, q.ID, firstLine(text, 100))
	if q.RoutedFrom != "" {
		// The question was delegated: say who decided and what it replaced.
		if by == model.HumanName {
			summary = fmt.Sprintf("human answered %s (delegated to %s): %s", q.ID, t.c.delegate(), firstLine(text, 100))
		} else {
			summary = fmt.Sprintf("%s answered %s in place of the human (delegated): %s", by, q.ID, firstLine(text, 100))
		}
		// The delegate no longer needs the question in its inbox.
		if err := t.DropDelivery(t.c.RunID, q.MessageID, t.c.delegate()); err != nil {
			return nil, err
		}
	}
	t.Emit(model.EvQuestionAnswered, q.TaskID, "", by, summary,
		map[string]any{"question_id": q.ID, "answer": m.Body, "asker": q.Asker, "routed_from": q.RoutedFrom, "escalated": q.Escalated})
	return m, t.maybeResume(q.TaskID, q.Asker)
}

// Escalate returns a question that was routed to the delegate to the human,
// with the delegate's reason. It happens once per question: the question keeps
// its id, gets a fresh deadline for the human, and shows in the human's inbox.
func (c *Coordinator) Escalate(by, questionID, reason, key string) (*model.Question, error) {
	var out *model.Question
	err := c.Update(func(t *Txn) error {
		q, err := t.GetQuestion(questionID)
		if err != nil || q.RunID != c.RunID {
			return fmt.Errorf("unknown question %q", questionID)
		}
		if q.Status != model.QuestionOpen {
			return fmt.Errorf("question %s is %s", questionID, q.Status)
		}
		if q.Addressee != by {
			return fmt.Errorf("question %s is addressed to %s, not you", questionID, q.Addressee)
		}
		if q.RoutedFrom == "" {
			return fmt.Errorf("question %s was asked of you directly, not delegated from the human; answer it with reply or report_blocked", questionID)
		}
		if strings.TrimSpace(reason) == "" {
			return errors.New("a reason is required so the human knows what to decide")
		}
		out, err = t.escalate(q, reason, by)
		return err
	})
	return out, err
}

// maxEscalationBytes bounds each part (reason, question) quoted in the
// notice that an escalation sends the human.
const maxEscalationBytes = 8 << 10

func clipUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "… (shortened)"
}

// escalate hands an open delegated question to the human. Callers hold the
// transaction, so concurrent replies and escalations resolve to one outcome.
func (t *Txn) escalate(q *model.Question, reason, actor string) (*model.Question, error) {
	// Check the question as it is in this transaction before writing anything,
	// so nothing is half done.
	cur, err := t.GetQuestion(q.ID)
	if err != nil || cur.Status != model.QuestionOpen || cur.Escalated || cur.RoutedFrom == "" || cur.Addressee == model.HumanName {
		return nil, fmt.Errorf("question %s can no longer be escalated", q.ID)
	}
	var deadline *time.Time
	if lim := t.c.Cfg.Limits.QuestionTimeoutMinutes; !lim.Unlimited() {
		d := time.Now().Add(lim.Minutes()).UTC()
		deadline = &d
	}
	reason = clipUTF8(t.c.Red.String(reason), maxEscalationBytes)
	// The full question stays on its record; the notice quotes a bounded part
	// so it always fits a message.
	body := fmt.Sprintf("Question %s from %s needs a human decision (returned by %s): %s\n\nQuestion: %s", clipUTF8(q.ID, 64), clipUTF8(q.Asker, 128), clipUTF8(actor, 128), reason, clipUTF8(q.Text, maxEscalationBytes))
	// Redact first (it can change the length), then bound the whole notice
	// well inside the message limit, whatever the names and texts hold.
	body = clipUTF8(t.c.Red.String(body), maxMessageBytes-2048)
	if _, _, err := t.postMessage(&model.Message{TaskID: q.TaskID, Sender: actor, Recipient: model.HumanName, Type: model.MsgMessage,
		Body: body, QuestionID: q.ID, IdempotencyKey: "escalate-" + q.ID}); err != nil {
		return nil, err
	}
	if err := t.EscalateQuestion(q.ID, reason, deadline); err != nil {
		return nil, err
	}
	if err := t.DropDelivery(t.c.RunID, q.MessageID, t.c.delegate()); err != nil {
		return nil, err
	}
	q.Addressee, q.Escalated, q.EscalationReason, q.Deadline = model.HumanName, true, reason, deadline
	t.Emit(model.EvQuestion, q.TaskID, "", actor, fmt.Sprintf("%s returned %s to the human: %s", actor, q.ID, firstLine(reason, 140)), q)
	return q, nil
}

// maybeResume moves a waiting task back to the queue when nothing it waits
// on is outstanding.
func (t *Txn) maybeResume(taskID, asker string) error {
	if taskID == "" {
		return nil
	}
	task, err := t.GetTask(taskID)
	if err != nil {
		return err
	}
	owner := t.agentName(task.OwnerAgentID)
	if task.State != model.TaskWaiting || owner != asker {
		if a, err := t.GetAgentByName(t.c.RunID, asker); err == nil && a.State == model.AgentWaitingReply {
			if waiting, _ := t.openQuestionsBy(asker, ""); waiting == 0 {
				return t.SetAgentState(a, model.AgentIdle, "", "")
			}
		}
		return nil
	}
	if n, err := t.openQuestionsBy(asker, taskID); err != nil || n > 0 {
		return err
	}
	if aps, err := t.ListApprovals(t.c.RunID, true); err == nil {
		for _, a := range aps {
			if a.TaskID == taskID && a.Kind != model.ApproveTool {
				return nil
			}
		}
	}
	if a, err := t.GetAgentByName(t.c.RunID, asker); err == nil && a.State == model.AgentWaitingReply {
		_ = t.SetAgentState(a, model.AgentIdle, "", "")
	}
	return t.Transition(task, model.TaskQueued, "reply received", "coordinator")
}

func (t *Txn) openQuestionsBy(asker, taskID string) (int, error) {
	qs, err := t.ListQuestions(t.c.RunID, true)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, q := range qs {
		if q.Asker == asker && (taskID == "" || q.TaskID == taskID) {
			n++
		}
	}
	return n, nil
}

// Handoff transfers task ownership through a recorded coordinator operation.
func (c *Coordinator) Handoff(sender, to, taskRef, summary string, artifacts []string, key, actor string) (*model.Task, bool, error) {
	var out *model.Task
	var dup bool
	err := c.Update(func(t *Txn) error {
		if key != "" {
			if prev, err := t.MessageByKey(c.RunID, sender, key); err == nil {
				dup = true
				out, _ = t.GetTask(prev.TaskID)
				return nil
			}
		}
		task, err := c.resolveTask(&t.Q, taskRef, "")
		if err != nil {
			return err
		}
		if task.State.Terminal() {
			return fmt.Errorf("task #%d is %s", task.Seq, task.State)
		}
		from := t.agentName(task.OwnerAgentID)
		if sender != model.HumanName && from != sender {
			return fmt.Errorf("you do not own task #%d (owner: %s); only the owner can hand it off", task.Seq, from)
		}
		target, err := t.GetAgentByName(c.RunID, to)
		if err != nil {
			return fmt.Errorf("unknown agent %q", to)
		}
		if target.ID == task.OwnerAgentID {
			return fmt.Errorf("%s already owns task #%d", to, task.Seq)
		}
		if err := c.compatible(task, target); err != nil {
			return err
		}
		for _, a := range artifacts {
			if art, err := t.GetArtifact(a); err != nil || art.RunID != c.RunID {
				return fmt.Errorf("artifact %q is not part of this run", a)
			}
		}
		task.OwnerAgentID = target.ID
		task.IdleTurns = 0
		if task.State == model.TaskRunning || task.State == model.TaskBlocked {
			if err := t.Transition(task, model.TaskQueued, "handed off to "+to, sender); err != nil {
				return err
			}
		} else if err := t.UpdateTask(task); err != nil {
			return err
		}
		if err := t.InsertAssignment(ids.New("asg"), c.RunID, task.ID, target.ID, "handoff from "+from, actor); err != nil {
			return err
		}
		if _, _, err := t.postMessage(&model.Message{TaskID: task.ID, Sender: sender, Recipient: to, Type: model.MsgHandoff,
			Body: summary, Artifacts: artifacts, IdempotencyKey: key}); err != nil {
			return err
		}
		t.Emit(model.EvTaskAssigned, task.ID, target.ID, actor, fmt.Sprintf("#%d handed off %s → %s", task.Seq, from, to),
			map[string]any{"from": from, "to": to})
		out = task
		return nil
	})
	return out, dup, err
}

// compatible checks that an agent's permissions and data locality allow it
// to own a task.
func (c *Coordinator) compatible(task *model.Task, a *model.Agent) error {
	need := ""
	switch task.Kind {
	case model.KindPlan, model.KindCheck:
		need = "plan"
	case model.KindImplement:
		need = "develop"
	case model.KindReview:
		need = "review"
	}
	if need != "" && a.Permissions != need {
		return fmt.Errorf("%s has the %s profile; task #%d (%s) requires %s", a.Name, a.Permissions, task.Seq, task.Kind, need)
	}
	if c.Cfg.DataPolicy == "local_only" && a.Location != "local" {
		return fmt.Errorf("data policy local_only forbids assigning work to %s (%s)", a.Name, a.Location)
	}
	return nil
}

// InboxPage is the result of get_inbox.
type InboxPage struct {
	Messages   []*model.Message `json:"messages"`
	NextCursor int64            `json:"next_cursor"`
}

// Inbox returns messages for an agent after cursor and acknowledges the
// pending ones into the current turn.
func (c *Coordinator) Inbox(agent, turnID string, cursor int64) (*InboxPage, error) {
	var page InboxPage
	err := c.Update(func(t *Txn) error {
		msgs, err := t.Tx.Inbox(c.RunID, agent, cursor, inboxPageDefault)
		if err != nil {
			return err
		}
		page.Messages = msgs
		page.NextCursor = cursor
		if len(msgs) > 0 {
			page.NextCursor = msgs[len(msgs)-1].InboxSeq
			if turnID != "" {
				return t.MarkDelivered(c.RunID, agent, turnID, page.NextCursor)
			}
		}
		return nil
	})
	return &page, err
}

// FormatMessages renders messages for a prompt or tool result.
func FormatMessages(msgs []*model.Message) string {
	var b strings.Builder
	for _, m := range msgs {
		switch m.Type {
		case model.MsgQuestion:
			fmt.Fprintf(&b, "- [%s] QUESTION %s from %s (task %s): %s\n  → answer with reply(question_id=%q, text=...)\n", m.ID, m.QuestionID, m.Sender, m.TaskID, m.Body, m.QuestionID)
		case model.MsgReply:
			fmt.Fprintf(&b, "- [%s] REPLY to %s from %s: %s\n", m.ID, m.QuestionID, m.Sender, m.Body)
		case model.MsgHandoff:
			fmt.Fprintf(&b, "- [%s] HANDOFF from %s of task %s: %s\n", m.ID, m.Sender, m.TaskID, m.Body)
		default:
			fmt.Fprintf(&b, "- [%s] %s from %s (task %s): %s\n", m.ID, strings.ToUpper(string(m.Type)), m.Sender, m.TaskID, m.Body)
		}
	}
	return b.String()
}
