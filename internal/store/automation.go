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

// RecordAutomationOccurrence ties a new run to a job, advances its next due
// time and gives the recording dispatcher the launch claim as of claimAt.
// observed is the Occurrences value the caller saw (0 when the job had no
// record). If another dispatcher recorded an occurrence meanwhile it returns
// ErrConflict and changes nothing. Call it in the transaction that inserts
// the run so the two commit together.
func (q *Q) RecordAutomationOccurrence(repo, team, job string, observed int, runID string, nextDue, claimAt time.Time) error {
	now := ts(time.Now())
	if observed == 0 {
		res, err := q.exec(`INSERT OR IGNORE INTO automation_jobs(repo,team,job,next_due,last_run_id,launched,launch_claim,occurrences,updated_at) VALUES(?,?,?,?,?,0,?,1,?)`,
			repo, team, job, ts(nextDue), runID, claimAt.UnixNano(), now)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrConflict
		}
		return nil
	}
	res, err := q.exec(`UPDATE automation_jobs SET next_due=?, last_run_id=?, launched=0, launch_claim=?, occurrences=occurrences+1, updated_at=? WHERE repo=? AND team=? AND job=? AND occurrences=?`,
		ts(nextDue), runID, claimAt.UnixNano(), now, repo, team, job, observed)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrConflict
	}
	return nil
}

// ClaimAutomationLaunch takes the right to start the runner for a job's
// unlaunched run. It succeeds for one caller at a time: only when nobody
// holds the claim or the holder's claim is older than staleBefore (a
// dispatcher that died between recording the run and launching it).
func (q *Q) ClaimAutomationLaunch(repo, team, job, runID string, now, staleBefore time.Time) (bool, error) {
	res, err := q.exec(`UPDATE automation_jobs SET launch_claim=?, updated_at=? WHERE repo=? AND team=? AND job=? AND last_run_id=? AND launched=0 AND (launch_claim=0 OR launch_claim<?)`,
		now.UnixNano(), ts(time.Now()), repo, team, job, runID, staleBefore.UnixNano())
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// ReleaseAutomationLaunch gives the launch claim up after the runner failed to
// start, so the next dispatch retries the same run at once.
func (q *Q) ReleaseAutomationLaunch(repo, team, job, runID string) error {
	_, err := q.exec(`UPDATE automation_jobs SET launch_claim=0 WHERE repo=? AND team=? AND job=? AND last_run_id=? AND launched=0`, repo, team, job, runID)
	return err
}

// MarkAutomationLaunched records that the runner for a job's latest run was
// started.
func (q *Q) MarkAutomationLaunched(repo, team, job, runID string) error {
	return q.execOne(`UPDATE automation_jobs SET launched=1, updated_at=? WHERE repo=? AND team=? AND job=? AND last_run_id=?`, ts(time.Now()), repo, team, job, runID)
}
