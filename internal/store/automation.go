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
// due time; nobody holds its launch claim yet. observed is the Occurrences
// value the caller saw (0 when the job had no record). If another dispatcher
// recorded an occurrence meanwhile it returns ErrConflict and changes
// nothing. Call it in the transaction that inserts the run so the two commit
// together.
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
	res, err := q.exec(`UPDATE automation_jobs SET next_due=?, last_run_id=?, launched=0, launch_owner='', launch_claim=0, occurrences=occurrences+1, updated_at=? WHERE repo=? AND team=? AND job=? AND occurrences=?`,
		ts(nextDue), runID, now, repo, team, job, observed)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrConflict
	}
	return nil
}

// ClaimAutomationLaunch takes the right to start the runner for a job's
// unlaunched run, for the dispatcher named owner. It succeeds for one caller
// at a time: when nobody holds the claim, or the holder last confirmed it
// before staleBefore and alive(holder) is false. alive says whether the
// holder is a launcher still running in this process, so a slow one is not
// overtaken and then resumed, while a claim left by a crashed process (whose
// owner token no live launcher bears) goes stale and is recovered. Nothing
// depends on process ids, which the OS recycles.
func (q *Q) ClaimAutomationLaunch(repo, team, job, runID, owner string, now, staleBefore time.Time, alive func(owner string) bool) (bool, error) {
	var run, curOwner string
	var launched int
	var curClaim int64
	err := q.ex.QueryRowContext(q.ctx, `SELECT last_run_id,launched,launch_owner,launch_claim FROM automation_jobs WHERE repo=? AND team=? AND job=?`,
		repo, team, job).Scan(&run, &launched, &curOwner, &curClaim)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if run != runID || launched == 1 {
		return false, nil
	}
	if curOwner != "" {
		if curClaim >= staleBefore.UnixNano() || (alive != nil && alive(curOwner)) {
			return false, nil
		}
	}
	// Compare and swap on what was just read, so two claimants cannot both win.
	res, err := q.exec(`UPDATE automation_jobs SET launch_owner=?, launch_claim=?, updated_at=? WHERE repo=? AND team=? AND job=? AND last_run_id=? AND launched=0 AND launch_owner=? AND launch_claim=?`,
		owner, now.UnixNano(), ts(time.Now()), repo, team, job, runID, curOwner, curClaim)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// RefreshAutomationLaunch confirms that owner still holds the claim and
// renews it as of now. A dispatcher calls it right before starting the
// process: false means another dispatcher took over, and it must not start it.
func (q *Q) RefreshAutomationLaunch(repo, team, job, runID, owner string, now time.Time) (bool, error) {
	res, err := q.exec(`UPDATE automation_jobs SET launch_claim=? WHERE repo=? AND team=? AND job=? AND last_run_id=? AND launched=0 AND launch_owner=?`,
		now.UnixNano(), repo, team, job, runID, owner)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// ReleaseAutomationLaunch gives owner's claim up (the runner failed to start,
// or the dispatcher was stopped), so the next dispatch retries the same run
// at once. A claim held by someone else is left alone.
func (q *Q) ReleaseAutomationLaunch(repo, team, job, runID, owner string) error {
	_, err := q.exec(`UPDATE automation_jobs SET launch_owner='', launch_claim=0 WHERE repo=? AND team=? AND job=? AND last_run_id=? AND launched=0 AND launch_owner=?`,
		repo, team, job, runID, owner)
	return err
}

// MarkAutomationLaunched records that owner started the runner for a job's
// latest run. It fails with ErrNotFound if owner no longer holds the claim.
func (q *Q) MarkAutomationLaunched(repo, team, job, runID, owner string) error {
	return q.execOne(`UPDATE automation_jobs SET launched=1, updated_at=? WHERE repo=? AND team=? AND job=? AND last_run_id=? AND launch_owner=?`,
		ts(time.Now()), repo, team, job, runID, owner)
}
