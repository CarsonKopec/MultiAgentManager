package store

import (
	"database/sql"
	"encoding/json"
	"time"

	"crew/internal/model"
)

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
