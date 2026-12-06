package store

import (
	"database/sql"
	"time"
)

// AutomationJob is the durable progress of one recurring job, keyed by
// repository, team file and job name.
type AutomationJob struct {
	Repo, Team, Job string
	// NextDue is when the job may start its next run.
	NextDue time.Time
	// RunID is the run started for the latest occurrence; Launched says its
	// runner process was started.
	RunID    string
	Launched bool
	// Occurrences counts the runs recorded; it is the version that makes
	// competing dispatchers record an occurrence once.
	Occurrences int
	UpdatedAt   time.Time
}

// GetAutomationJob returns a job's progress, or ErrNotFound for a job that
// has not started yet.
func (q *Q) GetAutomationJob(repo, team, job string) (*AutomationJob, error) {
	var j AutomationJob
	var due, upd string
	var launched int
	err := q.ex.QueryRowContext(q.ctx, `SELECT repo,team,job,next_due,last_run_id,launched,occurrences,updated_at FROM automation_jobs WHERE repo=? AND team=? AND job=?`,
		repo, team, job).Scan(&j.Repo, &j.Team, &j.Job, &due, &j.RunID, &launched, &j.Occurrences, &upd)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	j.NextDue, j.UpdatedAt, j.Launched = parseT(due), parseT(upd), launched == 1
	return &j, nil
}

// RecordAutomationOccurrence ties a new run to a job and advances its next
// due time. observed is the Occurrences value the caller saw (0 when the job
// had no record). If another dispatcher recorded an occurrence meanwhile it
// returns ErrConflict and changes nothing. Call it in the transaction that
// inserts the run so the two commit together.
func (q *Q) RecordAutomationOccurrence(repo, team, job string, observed int, runID string, nextDue time.Time) error {
	now := ts(time.Now())
	if observed == 0 {
		res, err := q.exec(`INSERT OR IGNORE INTO automation_jobs(repo,team,job,next_due,last_run_id,launched,occurrences,updated_at) VALUES(?,?,?,?,?,0,1,?)`,
			repo, team, job, ts(nextDue), runID, now)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrConflict
		}
		return nil
	}
	res, err := q.exec(`UPDATE automation_jobs SET next_due=?, last_run_id=?, launched=0, occurrences=occurrences+1, updated_at=? WHERE repo=? AND team=? AND job=? AND occurrences=?`,
		ts(nextDue), runID, now, repo, team, job, observed)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrConflict
	}
	return nil
}

// MarkAutomationLaunched records that the runner for a job's latest run was
// started.
func (q *Q) MarkAutomationLaunched(repo, team, job, runID string) error {
	return q.execOne(`UPDATE automation_jobs SET launched=1, updated_at=? WHERE repo=? AND team=? AND job=? AND last_run_id=?`, ts(time.Now()), repo, team, job, runID)
}
