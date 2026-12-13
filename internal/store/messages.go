package store

import (
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"crew/internal/model"
)

// ---- messages and deliveries -------------------------------------------

const msgCols = `id,run_id,task_id,seq,schema_version,sender,recipient,type,body,reply_to,question_id,artifacts_json,idempotency_key,created_at`

func scanMessage(sc interface{ Scan(...any) error }, extra ...any) (*model.Message, error) {
	var m model.Message
	var arts, created string
	dest := []any{&m.ID, &m.RunID, &m.TaskID, &m.Seq, &m.SchemaVersion, &m.Sender, &m.Recipient, &m.Type, &m.Body, &m.ReplyTo, &m.QuestionID, &arts, &m.IdempotencyKey, &created}
	dest = append(dest, extra...)
	err := sc.Scan(dest...)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(arts), &m.Artifacts)
	m.CreatedAt = parseT(created)
	return &m, nil
}

// MessageByKey returns an existing message for an idempotency key.
func (q *Q) MessageByKey(runID, sender, key string) (*model.Message, error) {
	return scanMessage(q.ex.QueryRowContext(q.ctx, `SELECT `+msgCols+` FROM messages WHERE run_id=? AND sender=? AND idempotency_key=?`, runID, sender, key))
}

func (q *Q) GetMessage(id string) (*model.Message, error) {
	return scanMessage(q.ex.QueryRowContext(q.ctx, `SELECT `+msgCols+` FROM messages WHERE id=?`, id))
}

// InsertMessage assigns the per-task sequence number and records the message.
func (q *Q) InsertMessage(m *model.Message) error {
	if err := q.ex.QueryRowContext(q.ctx, `SELECT COALESCE(MAX(seq),0)+1 FROM messages WHERE run_id=? AND task_id=?`, m.RunID, m.TaskID).Scan(&m.Seq); err != nil {
		return err
	}
	arts, _ := json.Marshal(m.Artifacts)
	if m.Artifacts == nil {
		arts = []byte("[]")
	}
	_, err := q.exec(`INSERT INTO messages(`+msgCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		m.ID, m.RunID, m.TaskID, m.Seq, m.SchemaVersion, m.Sender, m.Recipient, m.Type, m.Body, m.ReplyTo, m.QuestionID, string(arts), m.IdempotencyKey, ts(m.CreatedAt))
	return err
}

func (q *Q) ListTaskMessages(runID, taskID string) ([]*model.Message, error) {
	rows, err := q.ex.QueryContext(q.ctx, `SELECT `+msgCols+` FROM messages WHERE run_id=? AND task_id=? ORDER BY seq`, runID, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.Message
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (q *Q) ListRunMessages(runID string) ([]*model.Message, error) {
	rows, err := q.ex.QueryContext(q.ctx, `SELECT `+msgCols+` FROM messages WHERE run_id=? ORDER BY created_at, seq`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.Message
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// EnqueueDelivery records a pending delivery; duplicates are ignored.
func (q *Q) EnqueueDelivery(runID, messageID, recipient string) error {
	_, err := q.exec(`INSERT OR IGNORE INTO deliveries(run_id,message_id,recipient,status,created_at) VALUES(?,?,?,?,?)`,
		runID, messageID, recipient, "pending", ts(time.Now()))
	return err
}

// PendingDeliveries returns undelivered messages for a recipient in inbox order.
func (q *Q) PendingDeliveries(runID, recipient string) ([]*model.Message, error) {
	rows, err := q.ex.QueryContext(q.ctx, `SELECT m.`+strings.ReplaceAll(msgCols, ",", ",m.")+`, d.id FROM deliveries d JOIN messages m ON m.id=d.message_id
		WHERE d.run_id=? AND d.recipient=? AND d.status='pending' ORDER BY d.id`, runID, recipient)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.Message
	for rows.Next() {
		var inbox int64
		m, err := scanMessage(rows, &inbox)
		if err != nil {
			return nil, err
		}
		m.InboxSeq = inbox
		out = append(out, m)
	}
	return out, rows.Err()
}

func (q *Q) CountPendingDeliveries(runID, recipient string) (int, error) {
	var n int
	err := q.ex.QueryRowContext(q.ctx, `SELECT COUNT(*) FROM deliveries WHERE run_id=? AND recipient=? AND status='pending'`, runID, recipient).Scan(&n)
	return n, err
}

// MarkDelivered acknowledges delivery of messages into a recipient turn.
func (q *Q) MarkDelivered(runID, recipient, turnID string, upTo int64) error {
	_, err := q.exec(`UPDATE deliveries SET status='delivered', turn_id=?, delivered_at=? WHERE run_id=? AND recipient=? AND status='pending' AND id<=?`,
		turnID, ts(time.Now()), runID, recipient, upTo)
	return err
}

// DropDelivery retires a delivery that is no longer needed, whether it is
// still pending or was already delivered into a turn: it no longer belongs to
// that turn, so a failed or interrupted turn does not requeue it.
func (q *Q) DropDelivery(runID, messageID, recipient string) error {
	_, err := q.exec(`UPDATE deliveries SET status='delivered', turn_id='', delivered_at=COALESCE(delivered_at, ?) WHERE run_id=? AND message_id=? AND recipient=? AND status IN ('pending','delivered')`,
		ts(time.Now()), runID, messageID, recipient)
	return err
}

// RequeueDeliveries resets deliveries that went into turns that never
// completed (at-least-once delivery).
func (q *Q) RequeueDeliveries(runID, turnID string) (int64, error) {
	res, err := q.exec(`UPDATE deliveries SET status='pending', turn_id='', delivered_at=NULL WHERE run_id=? AND turn_id=?`, runID, turnID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Inbox returns messages for a recipient after a cursor (delivery id).
func (q *Q) Inbox(runID, recipient string, cursor int64, limit int) ([]*model.Message, error) {
	rows, err := q.ex.QueryContext(q.ctx, `SELECT m.`+strings.ReplaceAll(msgCols, ",", ",m.")+`, d.id FROM deliveries d JOIN messages m ON m.id=d.message_id
		WHERE d.run_id=? AND d.recipient=? AND d.id>? ORDER BY d.id LIMIT ?`, runID, recipient, cursor, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.Message
	for rows.Next() {
		var inbox int64
		m, err := scanMessage(rows, &inbox)
		if err != nil {
			return nil, err
		}
		m.InboxSeq = inbox
		out = append(out, m)
	}
	return out, rows.Err()
}

// ---- questions ----------------------------------------------------------

const qCols = `id,run_id,task_id,asker,addressee,text,status,answer,answered_by,message_id,asker_turn_id,deadline,created_at,answered_at,routed_from,escalated,escalation_reason`

func scanQuestion(sc interface{ Scan(...any) error }) (*model.Question, error) {
	var x model.Question
	var deadline, answered sql.NullString
	var created string
	var esc int
	err := sc.Scan(&x.ID, &x.RunID, &x.TaskID, &x.Asker, &x.Addressee, &x.Text, &x.Status, &x.Answer, &x.AnsweredBy, &x.MessageID, &x.AskerTurnID, &deadline, &created, &answered,
		&x.RoutedFrom, &esc, &x.EscalationReason)
	x.Escalated = esc == 1
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	x.Deadline = parseTP(deadline)
	x.AnsweredAt = parseTP(answered)
	x.CreatedAt = parseT(created)
	return &x, nil
}

func (q *Q) InsertQuestion(x *model.Question) error {
	_, err := q.exec(`INSERT INTO questions(id,run_id,task_id,asker,addressee,text,status,message_id,asker_turn_id,deadline,created_at,routed_from) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		x.ID, x.RunID, x.TaskID, x.Asker, x.Addressee, x.Text, x.Status, x.MessageID, x.AskerTurnID, tsp(x.Deadline), ts(x.CreatedAt), x.RoutedFrom)
	return err
}

// EscalateQuestion hands an open, routed question back to the human with a
// fresh deadline. It succeeds once per question: a second call, or a call on a
// question that is answered or already with the human, returns ErrNotFound.
func (q *Q) EscalateQuestion(id, reason string, deadline *time.Time) error {
	return q.execOne(`UPDATE questions SET addressee='human', escalated=1, escalation_reason=?, deadline=? WHERE id=? AND status='open' AND escalated=0 AND routed_from<>'' AND addressee<>'human'`,
		reason, tsp(deadline), id)
}

func (q *Q) GetQuestion(id string) (*model.Question, error) {
	return scanQuestion(q.ex.QueryRowContext(q.ctx, `SELECT `+qCols+` FROM questions WHERE id=?`, id))
}

func (q *Q) AnswerQuestion(id, answer, by, msgID string, st model.QuestionStatus) error {
	return q.execOne(`UPDATE questions SET status=?, answer=?, answered_by=?, answer_message_id=?, answered_at=? WHERE id=? AND status='open'`,
		st, answer, by, msgID, ts(time.Now()), id)
}

func (q *Q) ListQuestions(runID string, onlyOpen bool) ([]*model.Question, error) {
	query := `SELECT ` + qCols + ` FROM questions WHERE run_id=?`
	if onlyOpen {
		query += ` AND status='open'`
	}
	rows, err := q.ex.QueryContext(q.ctx, query+` ORDER BY created_at`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.Question
	for rows.Next() {
		x, err := scanQuestion(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// ---- approvals ----------------------------------------------------------

const apCols = `id,run_id,task_id,kind,action,target,args_json,revision,requester,status,decided_by,note,edited,binding,expires_at,created_at,decided_at`

func scanApproval(sc interface{ Scan(...any) error }) (*model.Approval, error) {
	var a model.Approval
	var args, created string
	var exp, decided sql.NullString
	err := sc.Scan(&a.ID, &a.RunID, &a.TaskID, &a.Kind, &a.Action, &a.Target, &args, &a.Revision, &a.Requester, &a.Status,
		&a.DecidedBy, &a.Note, &a.Edited, &a.Binding, &exp, &created, &decided)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	a.Args = json.RawMessage(args)
	a.ExpiresAt = parseTP(exp)
	a.CreatedAt = parseT(created)
	a.DecidedAt = parseTP(decided)
	return &a, nil
}

func (q *Q) InsertApproval(a *model.Approval) error {
	args := string(a.Args)
	if args == "" {
		args = "{}"
	}
	_, err := q.exec(`INSERT INTO approvals(id,run_id,task_id,kind,action,target,args_json,revision,requester,status,binding,expires_at,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		a.ID, a.RunID, a.TaskID, a.Kind, a.Action, a.Target, args, a.Revision, a.Requester, a.Status, a.Binding, tsp(a.ExpiresAt), ts(a.CreatedAt))
	return err
}

func (q *Q) GetApproval(id string) (*model.Approval, error) {
	return scanApproval(q.ex.QueryRowContext(q.ctx, `SELECT `+apCols+` FROM approvals WHERE id=?`, id))
}

func (q *Q) DecideApproval(id string, st model.ApprovalStatus, by, note, edited string) error {
	return q.execOne(`UPDATE approvals SET status=?, decided_by=?, note=?, edited=?, decided_at=? WHERE id=? AND status='pending'`,
		st, by, note, edited, ts(time.Now()), id)
}

func (q *Q) ListApprovals(runID string, onlyPending bool) ([]*model.Approval, error) {
	query := `SELECT ` + apCols + ` FROM approvals WHERE run_id=?`
	if onlyPending {
		query += ` AND status='pending'`
	}
	rows, err := q.ex.QueryContext(q.ctx, query+` ORDER BY created_at`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.Approval
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
