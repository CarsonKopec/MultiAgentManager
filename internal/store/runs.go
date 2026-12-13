package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"crew/internal/model"
)

// ---- runs ---------------------------------------------------------------

const runCols = `id,status,status_reason,goal,issue_ref,repo_path,base_commit,branch,worktree_path,data_policy,config_json,config_hash,total_turns,runner_pid,runner_beat,created_at,started_at,finished_at,cost_usd,cost_known,input_tokens,output_tokens,paused_ms,paused_at,pr_url,waiting_ms,waiting_at,source`

func scanRun(sc interface{ Scan(...any) error }) (*model.Run, error) {
	var r model.Run
	var cfg, created string
	var beat, started, finished, paused, waiting sql.NullString
	var costKnown int
	err := sc.Scan(&r.ID, &r.Status, &r.StatusReason, &r.Goal, &r.IssueRef, &r.RepoPath, &r.BaseCommit, &r.Branch, &r.WorktreePath,
		&r.DataPolicy, &cfg, &r.ConfigHash, &r.TotalTurns, &r.RunnerPID, &beat, &created, &started, &finished,
		&r.CostUSD, &costKnown, &r.InputTokens, &r.OutputTokens, &r.PausedMillis, &paused, &r.PRURL, &r.WaitingMillis, &waiting, &r.Source)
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
	r.WaitingAt = parseTP(waiting)
	r.CostKnown = costKnown == 1
	return &r, nil
}

func (q *Q) InsertRun(r *model.Run) error {
	_, err := q.exec(`INSERT INTO runs(id,status,goal,issue_ref,repo_path,base_commit,branch,worktree_path,data_policy,config_json,config_hash,created_at,source)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.ID, r.Status, r.Goal, r.IssueRef, r.RepoPath, r.BaseCommit, r.Branch, r.WorktreePath, r.DataPolicy, string(r.ConfigJSON), r.ConfigHash, ts(r.CreatedAt), r.Source)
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
		// Paused time is counted as paused, not also as waiting.
		if err := q.SetRunWaiting(id, false); err != nil {
			return err
		}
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

// SetRunWaiting starts or stops the run's waiting clock. Time while it runs
// does not count toward the run's time limit. A paused run's time already
// counts as paused, so the waiting clock does not start then.
func (q *Q) SetRunWaiting(id string, waiting bool) error {
	r, err := q.GetRun(id)
	if err != nil {
		return err
	}
	if waiting {
		if r.WaitingAt != nil || r.PausedAt != nil {
			return nil
		}
		return q.execOne(`UPDATE runs SET waiting_at=? WHERE id=?`, ts(time.Now()), id)
	}
	if r.WaitingAt == nil {
		return nil
	}
	add := max(0, time.Since(*r.WaitingAt).Milliseconds())
	return q.execOne(`UPDATE runs SET waiting_at=NULL, waiting_ms=waiting_ms+? WHERE id=?`, add, id)
}

// DeleteRun removes a run's records: its tasks, conversations, events and
// everything else that refers to it.
func (q *Q) DeleteRun(id string) error {
	res, err := q.exec(`DELETE FROM runs WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("run %s not found", id)
	}
	return nil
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

// RefundRunTurn takes back a turn from the run's count, for a turn the
// backend refused for a usage limit: waiting out the limit should not use up
// limits.max_total_turns.
func (q *Q) RefundRunTurn(id string) error {
	return q.execOne(`UPDATE runs SET total_turns=MAX(total_turns-1, 0) WHERE id=?`, id)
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
// other live runner holds it (heartbeat older than staleAfter). Taking over
// from a runner that stopped without releasing the run (it crashed or was
// killed) starts the waiting clock at that runner's last heartbeat: the run
// had no runner since.
func (q *Q) AcquireRunner(id string, pid int, instance string, staleAfter time.Duration) (bool, error) {
	cutoff := ts(time.Now().Add(-staleAfter))
	res, err := q.exec(`UPDATE runs SET runner_pid=?, runner_instance=?, runner_beat=?,
		waiting_at = CASE WHEN waiting_at IS NULL AND paused_at IS NULL AND finished_at IS NULL AND started_at IS NOT NULL
			AND runner_beat IS NOT NULL AND runner_instance<>'' AND runner_instance<>? THEN runner_beat ELSE waiting_at END
		WHERE id=? AND (runner_instance='' OR runner_instance=? OR runner_beat IS NULL OR runner_beat < ?)`,
		pid, instance, ts(time.Now()), instance, id, instance, cutoff)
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
	// Runs recorded before the roles were renamed keep the old names.
	switch a.Role {
	case "planner":
		a.Role = "supervisor"
	case "developer":
		a.Role = "worker"
	}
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

// SetSessionStatus marks an agent's recorded conversation, e.g. lost.
func (q *Q) SetSessionStatus(runID, agentID, native, status, reason string) error {
	_, err := q.exec(`UPDATE sessions SET status=?, reason=? WHERE run_id=? AND agent_id=? AND native_id=?`, status, reason, runID, agentID, native)
	return err
}

func (q *Q) InsertSession(id, runID, agentID, backend, native, status, reason string) error {
	_, err := q.exec(`INSERT INTO sessions(id,run_id,agent_id,backend,native_id,status,reason,created_at) VALUES(?,?,?,?,?,?,?,?)`,
		id, runID, agentID, backend, native, status, reason, ts(time.Now()))
	return err
}

// SessionWaiting reports whether a session waits only for the human's next
// message: no request is being worked on and no message waits for its
// supervisor. Such a session needs no runner; the next message starts one.
func (q *Q) SessionWaiting(run *model.Run) bool {
	if !run.IsSession() || run.Status != model.RunRunning {
		return false
	}
	tasks, err := q.ListTasks(run.ID)
	if err != nil {
		return false
	}
	for _, t := range tasks {
		if !t.State.Terminal() {
			return false
		}
	}
	n, err := q.CountPendingDeliveries(run.ID, run.SessionLead())
	return err == nil && n == 0
}
