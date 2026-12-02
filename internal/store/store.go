// Package store persists runs and their records in SQLite.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"crew/internal/model"

	_ "modernc.org/sqlite"
)

// ErrNotFound is returned when a record does not exist.
var ErrNotFound = errors.New("not found")

// ErrConflict is returned when an optimistic version check fails.
var ErrConflict = errors.New("version conflict")

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Q holds query methods usable inside or outside a transaction.
type Q struct {
	ex  execer
	ctx context.Context
}

// Store is the database handle.
type Store struct {
	Q
	db   *sql.DB
	Path string
}

// Tx is a transaction with the same query methods.
type Tx struct {
	Q
	tx *sql.Tx
}

// Open opens (creating if needed) the database and applies migrations.
func Open(path string) (*Store, error) {
	abs, _ := filepath.Abs(path)
	dsn := "file:" + filepath.ToSlash(abs) +
		"?_pragma=busy_timeout(15000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// One connection serializes writers inside this process; WAL lets other
	// processes (status, export) read concurrently.
	db.SetMaxOpenConns(1)
	s := &Store{Q: Q{ex: db, ctx: context.Background()}, db: db, Path: abs}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate %s: %w", abs, err)
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate() error {
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		return err
	}
	var cur int
	if err := s.db.QueryRow(`SELECT COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&cur); err != nil {
		return err
	}
	if cur > len(migrations) {
		return fmt.Errorf("database schema version %d is newer than this build supports (%d); upgrade crew", cur, len(migrations))
	}
	for i := cur; i < len(migrations); i++ {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
		if _, err := tx.Exec(`INSERT INTO schema_migrations(version, applied_at) VALUES (?, ?)`, i+1, ts(time.Now())); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// SchemaVersion returns the applied migration version.
func (s *Store) SchemaVersion() int {
	var v int
	_ = s.db.QueryRow(`SELECT COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&v)
	return v
}

// Tx runs fn in a transaction, retrying on SQLITE_BUSY.
func (s *Store) Tx(fn func(tx *Tx) error) error {
	var lastErr error
	for attempt := 0; attempt < 5; attempt++ {
		sqlTx, err := s.db.BeginTx(context.Background(), nil)
		if err != nil {
			if isBusy(err) {
				lastErr = err
				time.Sleep(time.Duration(50*(attempt+1)) * time.Millisecond)
				continue
			}
			return err
		}
		tx := &Tx{Q: Q{ex: sqlTx, ctx: context.Background()}, tx: sqlTx}
		if err := fn(tx); err != nil {
			sqlTx.Rollback()
			return err
		}
		if err := sqlTx.Commit(); err != nil {
			if isBusy(err) {
				lastErr = err
				continue
			}
			return err
		}
		return nil
	}
	return lastErr
}

func isBusy(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "SQLITE_BUSY") || strings.Contains(err.Error(), "database is locked"))
}

// ---- time helpers -------------------------------------------------------

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func tsp(t *time.Time) any {
	if t == nil {
		return nil
	}
	return ts(*t)
}

func parseT(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

func parseTP(ns sql.NullString) *time.Time {
	if !ns.Valid || ns.String == "" {
		return nil
	}
	t := parseT(ns.String)
	return &t
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (q *Q) exec(query string, args ...any) (sql.Result, error) {
	return q.ex.ExecContext(q.ctx, query, args...)
}

func (q *Q) execOne(query string, args ...any) error {
	res, err := q.exec(query, args...)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ---- runs ---------------------------------------------------------------

const runCols = `id,status,status_reason,goal,issue_ref,repo_path,base_commit,branch,worktree_path,data_policy,config_json,config_hash,total_turns,runner_pid,runner_beat,created_at,started_at,finished_at,cost_usd,cost_known,input_tokens,output_tokens,paused_ms,paused_at,pr_url`

func scanRun(sc interface{ Scan(...any) error }) (*model.Run, error) {
	var r model.Run
	var cfg, created string
	var beat, started, finished, paused sql.NullString
	var costKnown int
	err := sc.Scan(&r.ID, &r.Status, &r.StatusReason, &r.Goal, &r.IssueRef, &r.RepoPath, &r.BaseCommit, &r.Branch, &r.WorktreePath,
		&r.DataPolicy, &cfg, &r.ConfigHash, &r.TotalTurns, &r.RunnerPID, &beat, &created, &started, &finished,
		&r.CostUSD, &costKnown, &r.InputTokens, &r.OutputTokens, &r.PausedMillis, &paused, &r.PRURL)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	r.ConfigJSON = json.RawMessage(cfg)
	r.CreatedAt = parseT(created)
	r.RunnerBeat = parseTP(beat)
	r.StartedAt = parseTP(started)
	r.FinishedAt = parseTP(finished)
	r.PausedAt = parseTP(paused)
	r.CostKnown = costKnown == 1
	return &r, nil
}

func (q *Q) InsertRun(r *model.Run) error {
	_, err := q.exec(`INSERT INTO runs(id,status,goal,issue_ref,repo_path,base_commit,branch,worktree_path,data_policy,config_json,config_hash,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.ID, r.Status, r.Goal, r.IssueRef, r.RepoPath, r.BaseCommit, r.Branch, r.WorktreePath, r.DataPolicy, string(r.ConfigJSON), r.ConfigHash, ts(r.CreatedAt))
	return err
}

func (q *Q) GetRun(id string) (*model.Run, error) {
	return scanRun(q.ex.QueryRowContext(q.ctx, `SELECT `+runCols+` FROM runs WHERE id=?`, id))
}

// FindRun resolves a full or unique-prefix run id.
func (q *Q) FindRun(prefix string) (*model.Run, error) {
	if r, err := q.GetRun(prefix); err == nil {
		return r, nil
	}
	rows, err := q.ex.QueryContext(q.ctx, `SELECT id FROM runs WHERE id LIKE ? ORDER BY created_at DESC LIMIT 2`, prefix+"%")
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	switch len(ids) {
	case 0:
		return nil, fmt.Errorf("run %q: %w", prefix, ErrNotFound)
	case 1:
		return q.GetRun(ids[0])
	}
	return nil, fmt.Errorf("run id %q is ambiguous", prefix)
}

func (q *Q) ListRuns(limit int) ([]*model.Run, error) {
	rows, err := q.ex.QueryContext(q.ctx, `SELECT `+runCols+` FROM runs ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (q *Q) SetRunStatus(id string, st model.RunStatus, reason string) error {
	now := time.Now()
	var fin any
	if st.Terminal() {
		fin = ts(now)
	}
	return q.execOne(`UPDATE runs SET status=?, status_reason=?, finished_at=COALESCE(?, finished_at), version=version+1 WHERE id=?`, st, reason, fin, id)
}

func (q *Q) SetRunStarted(id string) error {
	return q.execOne(`UPDATE runs SET started_at=COALESCE(started_at, ?) WHERE id=?`, ts(time.Now()), id)
}

func (q *Q) SetRunWorkspace(id, base, branch, worktree string) error {
	return q.execOne(`UPDATE runs SET base_commit=?, branch=?, worktree_path=? WHERE id=?`, base, branch, worktree, id)
}

func (q *Q) SetRunPaused(id string, paused bool) error {
	if paused {
		return q.execOne(`UPDATE runs SET paused_at=COALESCE(paused_at, ?) WHERE id=?`, ts(time.Now()), id)
	}
	r, err := q.GetRun(id)
	if err != nil {
		return err
	}
	if r.PausedAt == nil {
		return nil
	}
	add := time.Since(*r.PausedAt).Milliseconds()
	return q.execOne(`UPDATE runs SET paused_at=NULL, paused_ms=paused_ms+? WHERE id=?`, add, id)
}

func (q *Q) SetRunConfig(id string, cfg []byte) error {
	return q.execOne(`UPDATE runs SET config_json=? WHERE id=?`, string(cfg), id)
}

func (q *Q) SetRunPR(id, url string) error {
	return q.execOne(`UPDATE runs SET pr_url=? WHERE id=?`, url, id)
}

func (q *Q) AddRunUsage(id string, cost float64, costKnown bool, in, out int64) error {
	return q.execOne(`UPDATE runs SET cost_usd=cost_usd+?, cost_known=MAX(cost_known, ?), input_tokens=input_tokens+?, output_tokens=output_tokens+? WHERE id=?`,
		cost, b2i(costKnown), in, out, id)
}

func (q *Q) IncRunTurns(id string) (int, error) {
	if err := q.execOne(`UPDATE runs SET total_turns=total_turns+1 WHERE id=?`, id); err != nil {
		return 0, err
	}
	var n int
	err := q.ex.QueryRowContext(q.ctx, `SELECT total_turns FROM runs WHERE id=?`, id).Scan(&n)
	return n, err
}

// AcquireRunner claims the coordinator lease for a run. It succeeds when no
// other live runner holds it (heartbeat older than staleAfter).
func (q *Q) AcquireRunner(id string, pid int, instance string, staleAfter time.Duration) (bool, error) {
	cutoff := ts(time.Now().Add(-staleAfter))
	res, err := q.exec(`UPDATE runs SET runner_pid=?, runner_instance=?, runner_beat=? WHERE id=? AND (runner_instance='' OR runner_instance=? OR runner_beat IS NULL OR runner_beat < ?)`,
		pid, instance, ts(time.Now()), id, instance, cutoff)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

func (q *Q) HeartbeatRunner(id, instance string) (bool, error) {
	res, err := q.exec(`UPDATE runs SET runner_beat=? WHERE id=? AND runner_instance=?`, ts(time.Now()), id, instance)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

func (q *Q) ReleaseRunner(id, instance string) error {
	_, err := q.exec(`UPDATE runs SET runner_instance='', runner_pid=0, runner_beat=NULL WHERE id=? AND runner_instance=?`, id, instance)
	return err
}

// ---- agents -------------------------------------------------------------

const agentCols = `id,run_id,name,role,backend,model,endpoint,location,permissions,state,state_reason,current_task,session_id,turn_count,cost_usd,cost_known,tokens`

func scanAgent(sc interface{ Scan(...any) error }) (*model.Agent, error) {
	var a model.Agent
	var ck int
	err := sc.Scan(&a.ID, &a.RunID, &a.Name, &a.Role, &a.Backend, &a.Model, &a.Endpoint, &a.Location, &a.Permissions,
		&a.State, &a.StateReason, &a.CurrentTask, &a.SessionID, &a.TurnCount, &a.CostUSD, &ck, &a.Tokens)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	a.CostKnown = ck == 1
	return &a, err
}

func (q *Q) InsertAgent(a *model.Agent) error {
	_, err := q.exec(`INSERT INTO agents(id,run_id,name,role,backend,model,endpoint,location,permissions,state) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		a.ID, a.RunID, a.Name, a.Role, a.Backend, a.Model, a.Endpoint, a.Location, a.Permissions, a.State)
	return err
}

func (q *Q) GetAgent(id string) (*model.Agent, error) {
	return scanAgent(q.ex.QueryRowContext(q.ctx, `SELECT `+agentCols+` FROM agents WHERE id=?`, id))
}

func (q *Q) GetAgentByName(runID, name string) (*model.Agent, error) {
	return scanAgent(q.ex.QueryRowContext(q.ctx, `SELECT `+agentCols+` FROM agents WHERE run_id=? AND name=?`, runID, name))
}

func (q *Q) ListAgents(runID string) ([]*model.Agent, error) {
	rows, err := q.ex.QueryContext(q.ctx, `SELECT `+agentCols+` FROM agents WHERE run_id=? ORDER BY rowid`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.Agent
	for rows.Next() {
		a, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (q *Q) SetAgentState(id string, st model.AgentState, reason, task string) error {
	return q.execOne(`UPDATE agents SET state=?, state_reason=?, current_task=? WHERE id=?`, st, reason, task, id)
}

func (q *Q) SetAgentSession(id, session string) error {
	return q.execOne(`UPDATE agents SET session_id=? WHERE id=?`, session, id)
}

func (q *Q) AddAgentUsage(id string, cost float64, costKnown bool, tokens int64) error {
	return q.execOne(`UPDATE agents SET turn_count=turn_count+1, cost_usd=cost_usd+?, cost_known=MAX(cost_known,?), tokens=tokens+? WHERE id=?`,
		cost, b2i(costKnown), tokens, id)
}

func (q *Q) InsertSession(id, runID, agentID, backend, native, status, reason string) error {
	_, err := q.exec(`INSERT INTO sessions(id,run_id,agent_id,backend,native_id,status,reason,created_at) VALUES(?,?,?,?,?,?,?,?)`,
		id, runID, agentID, backend, native, status, reason, ts(time.Now()))
	return err
}

// ---- tasks --------------------------------------------------------------

const taskCols = `id,run_id,parent_id,seq,kind,title,description,state,state_reason,owner_agent_id,version,lease_owner,lease_expires,candidate_commit,reviewed_commit,revision,plan_version,idle_turns,attempts,created_at,updated_at`

func scanTask(sc interface{ Scan(...any) error }) (*model.Task, error) {
	var t model.Task
	var lease sql.NullString
	var created, updated string
	err := sc.Scan(&t.ID, &t.RunID, &t.ParentID, &t.Seq, &t.Kind, &t.Title, &t.Description, &t.State, &t.StateReason,
		&t.OwnerAgentID, &t.Version, &t.LeaseOwner, &lease, &t.CandidateCommit, &t.ReviewedCommit, &t.Revision, &t.PlanVersion,
		&t.IdleTurns, &t.Attempts, &created, &updated)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	t.LeaseExpires = parseTP(lease)
	t.CreatedAt = parseT(created)
	t.UpdatedAt = parseT(updated)
	return &t, nil
}

func (q *Q) NextTaskSeq(runID string) (int, error) {
	var n int
	err := q.ex.QueryRowContext(q.ctx, `SELECT COALESCE(MAX(seq),0)+1 FROM tasks WHERE run_id=?`, runID).Scan(&n)
	return n, err
}

func (q *Q) InsertTask(t *model.Task) error {
	now := ts(time.Now())
	_, err := q.exec(`INSERT INTO tasks(id,run_id,parent_id,seq,kind,title,description,state,owner_agent_id,revision,plan_version,candidate_commit,version,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,1,?,?)`,
		t.ID, t.RunID, t.ParentID, t.Seq, t.Kind, t.Title, t.Description, t.State, t.OwnerAgentID, t.Revision, t.PlanVersion, t.CandidateCommit, now, now)
	if err == nil {
		t.Version = 1
		t.CreatedAt, t.UpdatedAt = time.Now().UTC(), time.Now().UTC()
	}
	return err
}

func (q *Q) GetTask(id string) (*model.Task, error) {
	return scanTask(q.ex.QueryRowContext(q.ctx, `SELECT `+taskCols+` FROM tasks WHERE id=?`, id))
}

// FindTask resolves an id, a "#seq" or a bare sequence number within a run.
func (q *Q) FindTask(runID, ref string) (*model.Task, error) {
	ref = strings.TrimPrefix(strings.TrimSpace(ref), "#")
	if t, err := q.GetTask(ref); err == nil && t.RunID == runID {
		return t, nil
	}
	var seq int
	if _, err := fmt.Sscanf(ref, "%d", &seq); err == nil {
		return scanTask(q.ex.QueryRowContext(q.ctx, `SELECT `+taskCols+` FROM tasks WHERE run_id=? AND seq=?`, runID, seq))
	}
	return nil, fmt.Errorf("task %q: %w", ref, ErrNotFound)
}

func (q *Q) ListTasks(runID string) ([]*model.Task, error) {
	rows, err := q.ex.QueryContext(q.ctx, `SELECT `+taskCols+` FROM tasks WHERE run_id=? ORDER BY seq`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// UpdateTask writes mutable task fields with an optimistic version check.
func (q *Q) UpdateTask(t *model.Task) error {
	res, err := q.exec(`UPDATE tasks SET state=?, state_reason=?, owner_agent_id=?, version=version+1, lease_owner=?, lease_expires=?,
		candidate_commit=?, reviewed_commit=?, revision=?, plan_version=?, idle_turns=?, attempts=?, title=?, description=?, updated_at=?
		WHERE id=? AND version=?`,
		t.State, t.StateReason, t.OwnerAgentID, t.LeaseOwner, tsp(t.LeaseExpires), t.CandidateCommit, t.ReviewedCommit,
		t.Revision, t.PlanVersion, t.IdleTurns, t.Attempts, t.Title, t.Description, ts(time.Now()), t.ID, t.Version)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("task %s: %w", t.ID, ErrConflict)
	}
	t.Version++
	return nil
}

func (q *Q) InsertAssignment(id, runID, taskID, agentID, reason, actor string) error {
	_, err := q.exec(`INSERT INTO assignments(id,run_id,task_id,agent_id,reason,actor,created_at) VALUES(?,?,?,?,?,?,?)`,
		id, runID, taskID, agentID, reason, actor, ts(time.Now()))
	return err
}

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

const qCols = `id,run_id,task_id,asker,addressee,text,status,answer,answered_by,message_id,asker_turn_id,deadline,created_at,answered_at`

func scanQuestion(sc interface{ Scan(...any) error }) (*model.Question, error) {
	var x model.Question
	var deadline, answered sql.NullString
	var created string
	err := sc.Scan(&x.ID, &x.RunID, &x.TaskID, &x.Asker, &x.Addressee, &x.Text, &x.Status, &x.Answer, &x.AnsweredBy, &x.MessageID, &x.AskerTurnID, &deadline, &created, &answered)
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
	_, err := q.exec(`INSERT INTO questions(id,run_id,task_id,asker,addressee,text,status,message_id,asker_turn_id,deadline,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		x.ID, x.RunID, x.TaskID, x.Asker, x.Addressee, x.Text, x.Status, x.MessageID, x.AskerTurnID, tsp(x.Deadline), ts(x.CreatedAt))
	return err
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

// ---- plans --------------------------------------------------------------

func (q *Q) NextPlanVersion(runID string) (int, error) {
	var n int
	err := q.ex.QueryRowContext(q.ctx, `SELECT COALESCE(MAX(version),0)+1 FROM plans WHERE run_id=?`, runID).Scan(&n)
	return n, err
}

func (q *Q) InsertPlan(p *model.Plan) error {
	crit, _ := json.Marshal(p.Criteria)
	_, err := q.exec(`INSERT INTO plans(id,run_id,task_id,version,author,summary,body,criteria_json,status,edited_by,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		p.ID, p.RunID, p.TaskID, p.Version, p.Author, p.Summary, p.Body, string(crit), p.Status, p.EditedBy, ts(p.CreatedAt))
	return err
}

func (q *Q) SetPlanStatus(runID string, version int, status string) error {
	return q.execOne(`UPDATE plans SET status=? WHERE run_id=? AND version=?`, status, runID, version)
}

func (q *Q) ListPlans(runID string) ([]*model.Plan, error) {
	rows, err := q.ex.QueryContext(q.ctx, `SELECT id,run_id,task_id,version,author,summary,body,criteria_json,status,edited_by,created_at FROM plans WHERE run_id=? ORDER BY version`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.Plan
	for rows.Next() {
		var p model.Plan
		var crit, created string
		if err := rows.Scan(&p.ID, &p.RunID, &p.TaskID, &p.Version, &p.Author, &p.Summary, &p.Body, &crit, &p.Status, &p.EditedBy, &created); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(crit), &p.Criteria)
		p.CreatedAt = parseT(created)
		out = append(out, &p)
	}
	return out, rows.Err()
}

// ApprovedPlan returns the latest approved plan, or nil.
func (q *Q) ApprovedPlan(runID string) (*model.Plan, error) {
	plans, err := q.ListPlans(runID)
	if err != nil {
		return nil, err
	}
	for i := len(plans) - 1; i >= 0; i-- {
		if plans[i].Status == "approved" {
			return plans[i], nil
		}
	}
	return nil, nil
}

// ---- reviews ------------------------------------------------------------

func (q *Q) InsertReview(r *model.Review) error {
	f, _ := json.Marshal(r.Findings)
	_, err := q.exec(`INSERT INTO reviews(id,run_id,task_id,revision,reviewer,verdict,summary,findings_json,created_at) VALUES(?,?,?,?,?,?,?,?,?)`,
		r.ID, r.RunID, r.TaskID, r.Revision, r.Reviewer, r.Verdict, r.Summary, string(f), ts(r.CreatedAt))
	return err
}

func (q *Q) ListReviews(runID string) ([]*model.Review, error) {
	rows, err := q.ex.QueryContext(q.ctx, `SELECT id,run_id,task_id,revision,reviewer,verdict,summary,findings_json,created_at FROM reviews WHERE run_id=? ORDER BY created_at`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.Review
	for rows.Next() {
		var r model.Review
		var f, created string
		if err := rows.Scan(&r.ID, &r.RunID, &r.TaskID, &r.Revision, &r.Reviewer, &r.Verdict, &r.Summary, &f, &created); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(f), &r.Findings)
		r.CreatedAt = parseT(created)
		out = append(out, &r)
	}
	return out, rows.Err()
}

// ---- artifacts ----------------------------------------------------------

func (q *Q) InsertArtifact(a *model.Artifact) error {
	_, err := q.exec(`INSERT INTO artifacts(id,run_id,task_id,kind,name,path,sha256,size,revision,created_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		a.ID, a.RunID, a.TaskID, a.Kind, a.Name, a.Path, a.SHA256, a.Size, a.Revision, ts(a.CreatedAt))
	return err
}

func (q *Q) GetArtifact(id string) (*model.Artifact, error) {
	var a model.Artifact
	var created string
	err := q.ex.QueryRowContext(q.ctx, `SELECT id,run_id,task_id,kind,name,path,sha256,size,revision,created_at FROM artifacts WHERE id=?`, id).
		Scan(&a.ID, &a.RunID, &a.TaskID, &a.Kind, &a.Name, &a.Path, &a.SHA256, &a.Size, &a.Revision, &created)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	a.CreatedAt = parseT(created)
	return &a, err
}

func (q *Q) ListArtifacts(runID string) ([]*model.Artifact, error) {
	rows, err := q.ex.QueryContext(q.ctx, `SELECT id,run_id,task_id,kind,name,path,sha256,size,revision,created_at FROM artifacts WHERE run_id=? ORDER BY created_at, id`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.Artifact
	for rows.Next() {
		var a model.Artifact
		var created string
		if err := rows.Scan(&a.ID, &a.RunID, &a.TaskID, &a.Kind, &a.Name, &a.Path, &a.SHA256, &a.Size, &a.Revision, &created); err != nil {
			return nil, err
		}
		a.CreatedAt = parseT(created)
		out = append(out, &a)
	}
	return out, rows.Err()
}

// ---- checks -------------------------------------------------------------

const checkCols = `id,run_id,task_id,revision,command,environment,required,requested_by,status,exit_code,started_at,finished_at,duration_ms,output_artifact_id,summary`

func scanCheck(sc interface{ Scan(...any) error }) (*model.Check, error) {
	var c model.Check
	var req int
	var exit sql.NullInt64
	var started string
	var fin sql.NullString
	err := sc.Scan(&c.ID, &c.RunID, &c.TaskID, &c.Revision, &c.Command, &c.Environment, &req, &c.RequestedBy, &c.Status, &exit, &started, &fin, &c.DurationMS, &c.OutputID, &c.Summary)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	c.Required = req == 1
	if exit.Valid {
		v := int(exit.Int64)
		c.ExitCode = &v
	}
	c.StartedAt = parseT(started)
	c.FinishedAt = parseTP(fin)
	return &c, nil
}

func (q *Q) InsertCheck(c *model.Check) error {
	_, err := q.exec(`INSERT INTO checks(id,run_id,task_id,revision,command,environment,required,requested_by,status,started_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		c.ID, c.RunID, c.TaskID, c.Revision, c.Command, c.Environment, b2i(c.Required), c.RequestedBy, c.Status, ts(c.StartedAt))
	return err
}

func (q *Q) FinishCheck(c *model.Check) error {
	var exit any
	if c.ExitCode != nil {
		exit = *c.ExitCode
	}
	return q.execOne(`UPDATE checks SET status=?, exit_code=?, finished_at=?, duration_ms=?, output_artifact_id=?, summary=? WHERE id=?`,
		c.Status, exit, tsp(c.FinishedAt), c.DurationMS, c.OutputID, c.Summary, c.ID)
}

func (q *Q) GetCheck(id string) (*model.Check, error) {
	return scanCheck(q.ex.QueryRowContext(q.ctx, `SELECT `+checkCols+` FROM checks WHERE id=?`, id))
}

func (q *Q) ListChecks(runID string) ([]*model.Check, error) {
	rows, err := q.ex.QueryContext(q.ctx, `SELECT `+checkCols+` FROM checks WHERE run_id=? ORDER BY started_at`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.Check
	for rows.Next() {
		c, err := scanCheck(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (q *Q) MarkRunningChecks(runID string, st model.CheckStatus, summary string) (int64, error) {
	res, err := q.exec(`UPDATE checks SET status=?, summary=?, finished_at=? WHERE run_id=? AND status='running'`, st, summary, ts(time.Now()), runID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ---- turns --------------------------------------------------------------

func (q *Q) InsertTurn(t *model.Turn, instance string) error {
	_, err := q.exec(`INSERT INTO turns(id,run_id,agent_id,task_id,purpose,status,runner_instance,started_at) VALUES(?,?,?,?,?,?,?,?)`,
		t.ID, t.RunID, t.AgentID, t.TaskID, t.Purpose, t.Status, instance, ts(t.StartedAt))
	return err
}

func (q *Q) SetTurnPID(id string, pid int) error {
	return q.execOne(`UPDATE turns SET pid=? WHERE id=?`, pid, id)
}

// LastCompletedTurnStart returns when the agent's most recent completed turn
// began, on one task (or on any task when taskID is empty), ignoring the turn
// exclude. It is zero when there is none.
func (q *Q) LastCompletedTurnStart(runID, agentID, taskID, exclude string) time.Time {
	query := `SELECT started_at FROM turns WHERE run_id=? AND agent_id=? AND id<>? AND status='completed'`
	args := []any{runID, agentID, exclude}
	if taskID != "" {
		query += ` AND task_id=?`
		args = append(args, taskID)
	}
	query += ` ORDER BY started_at DESC LIMIT 1`
	var s string
	if err := q.ex.QueryRowContext(q.ctx, query, args...).Scan(&s); err != nil {
		return time.Time{}
	}
	return parseT(s)
}

func (q *Q) FinishTurn(t *model.Turn) error {
	return q.execOne(`UPDATE turns SET status=?, disposition=?, error=?, failure_kind=?, ended_at=?, cost_usd=?, tokens=? WHERE id=?`,
		t.Status, t.Disposition, t.Error, t.FailureKind, tsp(t.EndedAt), t.CostUSD, t.Tokens, t.ID)
}

func (q *Q) ListTurns(runID string, status string) ([]*model.Turn, error) {
	query := `SELECT id,run_id,agent_id,task_id,purpose,status,disposition,error,failure_kind,pid,started_at,ended_at,cost_usd,tokens FROM turns WHERE run_id=?`
	args := []any{runID}
	if status != "" {
		query += ` AND status=?`
		args = append(args, status)
	}
	rows, err := q.ex.QueryContext(q.ctx, query+` ORDER BY started_at`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.Turn
	for rows.Next() {
		var t model.Turn
		var started string
		var ended sql.NullString
		if err := rows.Scan(&t.ID, &t.RunID, &t.AgentID, &t.TaskID, &t.Purpose, &t.Status, &t.Disposition, &t.Error, &t.FailureKind, &t.PID, &started, &ended, &t.CostUSD, &t.Tokens); err != nil {
			return nil, err
		}
		t.StartedAt = parseT(started)
		t.EndedAt = parseTP(ended)
		out = append(out, &t)
	}
	return out, rows.Err()
}

// ---- managed tool calls and conversations ------------------------------

func (q *Q) InsertToolCall(c *model.ToolCall) error {
	_, err := q.exec(`INSERT OR IGNORE INTO tool_calls(id,run_id,turn_id,agent_id,name,args_json,status,created_at) VALUES(?,?,?,?,?,?,?,?)`,
		c.ID, c.RunID, c.TurnID, c.AgentID, c.Name, string(c.Args), c.Status, ts(time.Now()))
	return err
}

func (q *Q) FinishToolCall(id, status, result string) error {
	return q.execOne(`UPDATE tool_calls SET status=?, result=?, completed_at=? WHERE id=?`, status, result, ts(time.Now()), id)
}

func (q *Q) GetToolCall(id string) (*model.ToolCall, error) {
	var c model.ToolCall
	var args, created string
	err := q.ex.QueryRowContext(q.ctx, `SELECT id,run_id,turn_id,agent_id,name,args_json,status,result,created_at FROM tool_calls WHERE id=?`, id).
		Scan(&c.ID, &c.RunID, &c.TurnID, &c.AgentID, &c.Name, &args, &c.Status, &c.Result, &created)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	c.Args = json.RawMessage(args)
	c.CreatedAt = parseT(created)
	return &c, err
}

// UnfinishedToolCalls lists managed tool calls that started but never
// recorded a result.
func (q *Q) UnfinishedToolCalls(runID, agentID string) ([]*model.ToolCall, error) {
	rows, err := q.ex.QueryContext(q.ctx, `SELECT id,run_id,turn_id,agent_id,name,args_json,status,result,created_at FROM tool_calls WHERE run_id=? AND agent_id=? AND status='started' ORDER BY created_at`, runID, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.ToolCall
	for rows.Next() {
		var c model.ToolCall
		var args, created string
		if err := rows.Scan(&c.ID, &c.RunID, &c.TurnID, &c.AgentID, &c.Name, &args, &c.Status, &c.Result, &created); err != nil {
			return nil, err
		}
		c.Args = json.RawMessage(args)
		c.CreatedAt = parseT(created)
		out = append(out, &c)
	}
	return out, rows.Err()
}

func (q *Q) SaveConversation(runID, agentID string, data []byte) error {
	_, err := q.exec(`INSERT INTO conversations(run_id,agent_id,data,updated_at) VALUES(?,?,?,?)
		ON CONFLICT(run_id,agent_id) DO UPDATE SET data=excluded.data, updated_at=excluded.updated_at`, runID, agentID, string(data), ts(time.Now()))
	return err
}

func (q *Q) LoadConversation(runID, agentID string) ([]byte, error) {
	var s string
	err := q.ex.QueryRowContext(q.ctx, `SELECT data FROM conversations WHERE run_id=? AND agent_id=?`, runID, agentID).Scan(&s)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return []byte(s), err
}

func (q *Q) DeleteConversation(runID, agentID string) error {
	_, err := q.exec(`DELETE FROM conversations WHERE run_id=? AND agent_id=?`, runID, agentID)
	return err
}

// ---- external actions ---------------------------------------------------

func scanExternal(sc interface{ Scan(...any) error }) (*model.ExternalAction, error) {
	var x model.ExternalAction
	var req, created, updated string
	err := sc.Scan(&x.ID, &x.RunID, &x.Kind, &x.IdempotencyKey, &x.Status, &req, &x.Result, &created, &updated)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	x.Request = json.RawMessage(req)
	x.CreatedAt = parseT(created)
	x.UpdatedAt = parseT(updated)
	return &x, nil
}

const extCols = `id,run_id,kind,idempotency_key,status,request_json,result,created_at,updated_at`

func (q *Q) UpsertExternal(x *model.ExternalAction) (*model.ExternalAction, error) {
	now := ts(time.Now())
	_, err := q.exec(`INSERT OR IGNORE INTO external_actions(`+extCols+`) VALUES(?,?,?,?,?,?,?,?,?)`,
		x.ID, x.RunID, x.Kind, x.IdempotencyKey, x.Status, string(x.Request), x.Result, now, now)
	if err != nil {
		return nil, err
	}
	return scanExternal(q.ex.QueryRowContext(q.ctx, `SELECT `+extCols+` FROM external_actions WHERE idempotency_key=?`, x.IdempotencyKey))
}

func (q *Q) SetExternalStatus(id, status, result string) error {
	return q.execOne(`UPDATE external_actions SET status=?, result=?, updated_at=? WHERE id=?`, status, result, ts(time.Now()), id)
}

func (q *Q) ListExternal(runID string) ([]*model.ExternalAction, error) {
	rows, err := q.ex.QueryContext(q.ctx, `SELECT `+extCols+` FROM external_actions WHERE run_id=? ORDER BY created_at`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.ExternalAction
	for rows.Next() {
		x, err := scanExternal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// ---- events -------------------------------------------------------------

func (q *Q) InsertEvent(e *model.Event) error {
	res, err := q.exec(`INSERT INTO events(run_id,type,task_id,agent_id,actor,summary,payload,created_at) VALUES(?,?,?,?,?,?,?,?)`,
		e.RunID, e.Type, e.TaskID, e.AgentID, e.Actor, e.Summary, string(e.Payload), ts(e.CreatedAt))
	if err != nil {
		return err
	}
	e.Seq, err = res.LastInsertId()
	return err
}

func scanEvent(sc interface{ Scan(...any) error }) (*model.Event, error) {
	var e model.Event
	var payload, created string
	if err := sc.Scan(&e.Seq, &e.RunID, &e.Type, &e.TaskID, &e.AgentID, &e.Actor, &e.Summary, &payload, &created); err != nil {
		return nil, err
	}
	if payload != "" {
		e.Payload = json.RawMessage(payload)
	}
	e.CreatedAt = parseT(created)
	return &e, nil
}

// EventsAfter returns events with seq > cursor, optionally for one task.
func (q *Q) EventsAfter(runID string, cursor int64, taskID string, limit int) ([]*model.Event, error) {
	query := `SELECT seq,run_id,type,task_id,agent_id,actor,summary,payload,created_at FROM events WHERE run_id=? AND seq>?`
	args := []any{runID, cursor}
	if taskID != "" {
		query += ` AND task_id=?`
		args = append(args, taskID)
	}
	query += ` ORDER BY seq LIMIT ?`
	args = append(args, limit)
	rows, err := q.ex.QueryContext(q.ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.Event
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// TaskTimeline returns the most recent events for a task, oldest first.
func (q *Q) TaskTimeline(runID, taskID string, limit int) ([]*model.Event, error) {
	rows, err := q.ex.QueryContext(q.ctx, `SELECT seq,run_id,type,task_id,agent_id,actor,summary,payload,created_at FROM
		(SELECT * FROM events WHERE run_id=? AND task_id=? ORDER BY seq DESC LIMIT ?) ORDER BY seq`, runID, taskID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.Event
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (q *Q) LastEventSeq(runID string) (int64, error) {
	var n int64
	err := q.ex.QueryRowContext(q.ctx, `SELECT COALESCE(MAX(seq),0) FROM events WHERE run_id=?`, runID).Scan(&n)
	return n, err
}
