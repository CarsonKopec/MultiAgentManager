package runner

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"crew/internal/config"
	"crew/internal/docref"
	"crew/internal/ids"
	"crew/internal/model"
	"crew/internal/store"
)

// Scheduler starts runs for a team's recurring jobs (the team file's
// automations). Each due job gets one run through CreateRun and the
// detached runner. A job has at most one unfinished run, so a paused,
// blocked or waiting run holds back that job's next occurrence only.
//
// Progress is durable in the store, keyed by repository, team file and job:
// the occurrence's run and the next due time are recorded in the transaction
// that creates the run, so repeated, concurrent or restarted dispatchers
// cannot start an occurrence twice.
type Scheduler struct {
	St       *store.Store
	Home     string
	Repo     string
	TeamPath string
	Team     *config.Team
	// Now is the clock; tests inject their own.
	Now func() time.Time
	// Launch starts the detached runner for a run. Default: EnsureRunner.
	Launch func(runID string) error
	// RecoverAfter is how long a recorded run may wait for its runner before
	// a later dispatch starts it. Default 30s.
	RecoverAfter time.Duration
	Logf         func(format string, args ...any)

	// beforeRecord is a test hook: it runs inside the recording transaction,
	// before the cancellation check that guards it.
	beforeRecord func()
}

// Outcome of one job in a dispatch.
type Outcome struct {
	Job   string
	RunID string
	// Action is one of: started, recovered, waiting (an unfinished run holds
	// the job), not-due, lost-race, failed.
	Action string
	Detail string
	Err    error
}

// JobStatus describes a job for `crew automate list`.
type JobStatus struct {
	Job         string
	Interval    int
	Planner     string
	NextDue     time.Time // zero: due on the next dispatch
	RunID       string
	RunStatus   string
	Unfinished  bool
	Occurrences int
}

func (s *Scheduler) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Scheduler) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

func (s *Scheduler) key() (repo, team string) {
	repo, team = s.Repo, s.TeamPath
	if a, err := filepath.Abs(repo); err == nil {
		repo = a
	}
	if a, err := filepath.Abs(team); err == nil {
		team = a
	}
	return filepath.Clean(repo), filepath.Clean(team)
}

func (s *Scheduler) launch(ctx context.Context, runID string) error {
	if s.Launch != nil {
		return s.Launch(runID)
	}
	run, err := s.St.GetRun(runID)
	if err != nil {
		return err
	}
	return EnsureRunnerContext(ctx, s.Home, run) // nothing is spawned once stopped
}

// Check validates the team and its jobs without creating anything.
func (s *Scheduler) Check() error {
	if err := s.Team.Validate(); err != nil {
		return err
	}
	if len(s.Team.Automations) == 0 {
		return errors.New("the team file defines no automations")
	}
	return nil
}

// Status lists every job with its next due time and latest run.
func (s *Scheduler) Status() ([]JobStatus, error) {
	repo, team := s.key()
	var out []JobStatus
	for _, name := range s.Team.AutomationNames() {
		def := s.Team.Automations[name]
		js := JobStatus{Job: name, Interval: def.IntervalMinutes, Planner: def.Planner}
		row, err := s.St.GetAutomationJob(repo, team, name)
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return nil, err
		default:
			js.NextDue, js.RunID, js.Occurrences = row.NextDue, row.RunID, row.Occurrences
			if row.RunID != "" {
				if run, err := s.St.GetRun(row.RunID); err == nil {
					js.RunStatus = string(run.Status)
					js.Unfinished = !run.Status.Terminal()
				} else {
					js.RunStatus = "removed"
				}
			}
		}
		out = append(out, js)
	}
	return out, nil
}

// Dispatch starts a run for every job that is due, once, and returns what it
// did for each job. A failure on one job does not stop the others.
func (s *Scheduler) Dispatch(ctx context.Context) ([]Outcome, error) {
	if err := s.Check(); err != nil {
		return nil, err
	}
	var out []Outcome
	for _, name := range s.Team.AutomationNames() {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		o := s.dispatchJob(ctx, name)
		o.Job = name
		out = append(out, o)
	}
	return out, nil
}

func (s *Scheduler) dispatchJob(ctx context.Context, name string) Outcome {
	def := s.Team.Automations[name]
	repo, team := s.key()
	now := s.now()
	row, err := s.St.GetAutomationJob(repo, team, name)
	observed := 0
	switch {
	case errors.Is(err, store.ErrNotFound):
		row = nil
	case err != nil:
		return Outcome{Action: "failed", Err: err}
	default:
		observed = row.Occurrences
	}
	if row != nil && row.RunID != "" {
		run, err := s.St.GetRun(row.RunID)
		switch {
		case err == nil && !run.Status.Terminal():
			// The occurrence's run is unfinished. If its runner never started
			// (a crash between recording and launching), start it now.
			// Only one dispatcher may start it: the claim is taken in the
			// store, and one held by a dispatcher that died goes stale.
			if !row.Launched {
				started, err := s.claimAndStart(ctx, repo, team, name, row.RunID)
				if err != nil {
					return Outcome{Action: "failed", RunID: row.RunID, Err: err}
				}
				if started {
					return Outcome{Action: "recovered", RunID: row.RunID, Detail: "started the runner that never launched"}
				}
			}
			return Outcome{Action: "waiting", RunID: row.RunID, Detail: fmt.Sprintf("run %s is still %s", row.RunID, run.Status)}
		case err != nil && !errors.Is(err, store.ErrNotFound):
			return Outcome{Action: "failed", Err: err}
		}
	}
	if row != nil && now.Before(row.NextDue) {
		return Outcome{Action: "not-due", Detail: "next " + row.NextDue.Local().Format(time.RFC3339)}
	}
	// A run is only worth preparing when the job is due and idle. Attach the
	// files the task references, relative to the repository.
	if err := ctx.Err(); err != nil { // stopped: record and launch nothing more
		return Outcome{Action: "failed", Err: err}
	}
	docs, err := docref.Resolve(def.Task, s.Repo, s.Repo)
	if err != nil {
		return Outcome{Action: "failed", Err: err}
	}
	interval := time.Duration(def.IntervalMinutes) * time.Minute
	next := now.Add(interval)
	if row != nil {
		// Missed intervals collapse into this one occurrence: the next due
		// time is the first slot of the original cadence after now.
		next = row.NextDue
		if missed := now.Sub(next) / interval; missed >= 0 {
			next = next.Add((missed + 1) * interval)
		}
	}
	var runID string
	created, err := CreateRun(ctx, s.St, s.Home, CreateOptions{
		Repo: s.Repo, Goal: def.Task, Team: s.Team, Documents: docs,
		Planner: def.Planner, Source: "automation:" + name,
		InTx: func(tx *store.Tx, run *model.Run) error {
			runID = run.ID
			// Stopped while preparing: record nothing, so the schedule does
			// not advance and the run is rolled back.
			if s.beforeRecord != nil {
				s.beforeRecord()
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			return tx.RecordAutomationOccurrence(repo, team, name, observed, run.ID, next)
		},
	})
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			return Outcome{Action: "lost-race", Detail: "another dispatcher started this occurrence"}
		}
		return Outcome{Action: "failed", Err: err}
	}
	runID = created.Run.ID
	s.logf("job %s: run %s created", name, runID)
	// The occurrence is recorded. If the dispatcher was stopped meanwhile, or
	// starting fails, a later dispatch starts this same run.
	started, err := s.claimAndStart(ctx, repo, team, name, runID)
	switch {
	case err != nil:
		return Outcome{Action: "failed", RunID: runID, Err: err}
	case !started:
		return Outcome{Action: "waiting", RunID: runID, Detail: "another dispatcher is starting it"}
	}
	return Outcome{Action: "started", RunID: runID}
}

// minClaimAge keeps a launch claim from going stale while its holder is
// still starting the runner (starting waits up to 20 seconds).
const minClaimAge = 30 * time.Second

// claimAndStart takes the launch claim of a recorded run, if nobody holds it,
// and starts its runner. started is false when another dispatcher holds the
// claim. The claim is stamped now, after any slow preparation, and checked
// again right before the process starts, so a dispatcher that lost the claim
// never starts it; its release and completion apply only to its own claim.
// A stopped dispatcher or a failed start gives its claim up so the next
// dispatch retries the same run at once.
func (s *Scheduler) claimAndStart(ctx context.Context, repo, team, job, runID string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	grace := max(s.RecoverAfter, minClaimAge)
	owner := ids.New("dsp")
	// While this call runs, its claim is live: another dispatcher in this
	// process does not take it over however stale it looks. A claim left by a
	// crashed process has no live owner and is recovered once stale.
	activeLaunches.Store(owner, true)
	defer activeLaunches.Delete(owner)
	now := s.now()
	ok, err := s.St.ClaimAutomationLaunch(repo, team, job, runID, owner, now, now.Add(-grace), launchIsLive)
	if err != nil || !ok {
		return false, err
	}
	// Every way out before the launch is recorded gives the claim up (only
	// ours: the release is conditional on the owner), so the next dispatch,
	// by this watcher or another, recovers the run without waiting.
	launched := false
	defer func() {
		if launched {
			return
		}
		for i := 0; i < 3; i++ {
			if s.St.ReleaseAutomationLaunch(repo, team, job, runID, owner) == nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	held, err := s.St.RefreshAutomationLaunch(repo, team, job, runID, owner, s.now())
	if err != nil {
		return false, err
	}
	if !held {
		return false, nil
	}
	// Stopped during the claim: nothing starts, and the run stays recoverable.
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := s.launch(ctx, runID); err != nil {
		return false, fmt.Errorf("start the runner for %s: %w", runID, err)
	}
	launched = true // the runner exists now; a failed record is retried below
	var markErr error
	for i := 0; i < 3; i++ {
		if markErr = s.St.MarkAutomationLaunched(repo, team, job, runID, owner); markErr == nil {
			return true, nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	// The claim is left to go stale: a later dispatch finds the runner alive
	// (starting it is then a no-op) and records the launch.
	return true, fmt.Errorf("started the runner for %s but could not record it: %w", runID, markErr)
}

// activeLaunches holds the owner tokens of launches running in this process.
var activeLaunches sync.Map

func launchIsLive(owner string) bool {
	_, ok := activeLaunches.Load(owner)
	return ok
}
