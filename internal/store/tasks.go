package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"crew/internal/model"
)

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
