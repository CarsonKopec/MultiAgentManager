package store

import (
	"database/sql"
	"encoding/json"
	"errors"

	"crew/internal/model"
)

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

// LatestAgentEvent returns an agent's newest event of a type, or ErrNotFound.
func (q *Q) LatestAgentEvent(runID, agentID, typ string) (*model.Event, error) {
	e, err := scanEvent(q.ex.QueryRowContext(q.ctx, `SELECT seq,run_id,type,task_id,agent_id,actor,summary,payload,created_at FROM events
		WHERE run_id=? AND agent_id=? AND type=? ORDER BY seq DESC LIMIT 1`, runID, agentID, typ))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return e, err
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

// AgentTexts returns the payloads of an agent's newest turn.text events,
// newest first.
func (q *Q) AgentTexts(runID, agentID string, limit int) ([]json.RawMessage, error) {
	rows, err := q.ex.QueryContext(q.ctx, `SELECT payload FROM events WHERE run_id=? AND agent_id=? AND type=? ORDER BY seq DESC LIMIT ?`,
		runID, agentID, model.EvTurnText, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []json.RawMessage
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, json.RawMessage(p))
	}
	return out, rows.Err()
}

func (q *Q) LastEventSeq(runID string) (int64, error) {
	var n int64
	err := q.ex.QueryRowContext(q.ctx, `SELECT COALESCE(MAX(seq),0) FROM events WHERE run_id=?`, runID).Scan(&n)
	return n, err
}
