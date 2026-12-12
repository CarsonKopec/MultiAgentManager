package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"crew/internal/config"
	"crew/internal/coord"
	"crew/internal/events"
	"crew/internal/execm"
	"crew/internal/ids"
	"crew/internal/model"
	"crew/internal/redact"
	"crew/internal/store"
)

// Spawn starts a detached runner process for a run and waits until it
// serves. The runner keeps going after the CLI or TUI exits.
func Spawn(home, runID string) error { return SpawnContext(context.Background(), home, runID) }

// Test hooks: the process start, and a point after the spawn is prepared.
var (
	startProcess  = func(cmd *exec.Cmd) error { return cmd.Start() }
	spawnPrepared = func() {}
)

// SpawnContext is Spawn that stops before creating the process when ctx is
// done. A runner that already started keeps going (and is waited for).
//
// Spawn never touches runner.json: the runner publishes its endpoint after it
// wins the coordinator lease and removes only its own, so overlapping starts
// (a scheduler's recovery and an operator's resume) cannot unpublish a live
// runner. A stale file is harmless: Alive checks the process and dials it.
func SpawnContext(ctx context.Context, home, runID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, ok := Alive(home, runID); ok {
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	dir := RunDir(home, runID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	logf, err := os.OpenFile(filepath.Join(dir, "runner.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer logf.Close()
	if abs, err := filepath.Abs(home); err == nil {
		home = abs
	}
	cmd := exec.Command(exe, "runner", "--run", runID)
	// Run from the run directory: an inherited working directory would keep
	// the operator's checkout busy (on Windows it cannot be renamed or
	// deleted) for as long as the runner lives.
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CREW_HOME="+home)
	cmd.Stdout = logf
	cmd.Stderr = logf
	cmd.Stdin = nil
	execm.Detach(cmd)
	spawnPrepared()
	// The last point to stop: once the process exists it is left alone.
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := startProcess(cmd); err != nil {
		return fmt.Errorf("start runner: %w", err)
	}
	pid := cmd.Process.Pid
	_ = cmd.Process.Release()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := Alive(home, runID); ok {
			return nil
		}
		if !execm.Alive(pid) {
			b, _ := os.ReadFile(filepath.Join(dir, "runner.log"))
			tail := string(b)
			if len(tail) > 1500 {
				tail = tail[len(tail)-1500:]
			}
			return fmt.Errorf("runner exited during startup:\n%s", tail)
		}
		time.Sleep(150 * time.Millisecond)
	}
	return fmt.Errorf("runner did not start within 20s; see %s", filepath.Join(dir, "runner.log"))
}

// Offline performs a coordinator operation on a run that has no live
// runner, holding the coordinator lease for its duration so it never races
// a runner.
func Offline(home, runID string, fn func(c *coord.Coordinator) error) error {
	st, err := OpenStore(home)
	if err != nil {
		return err
	}
	defer st.Close()
	run, err := st.FindRun(runID)
	if err != nil {
		return err
	}
	inst := ids.New("cli")
	ok, err := st.AcquireRunner(run.ID, os.Getpid(), inst, 20*time.Second)
	if err != nil {
		return err
	}
	if !ok {
		return ErrLeaseHeld
	}
	defer st.ReleaseRunner(run.ID, inst)
	cfg, err := config.FromSnapshot(run.ConfigJSON)
	if err != nil {
		return err
	}
	c := coord.New(st, run, cfg, events.New(), redact.New(), RunDir(home, run.ID), inst)
	return fn(c)
}

// ReadOnly gives fn a coordinator for reading a run that has no live
// runner (snapshots, diffs, artifacts). It takes no lease, so fn must not
// change anything.
func ReadOnly(home, runID string, fn func(c *coord.Coordinator) error) error {
	st, err := OpenStore(home)
	if err != nil {
		return err
	}
	defer st.Close()
	run, err := st.FindRun(runID)
	if err != nil {
		return err
	}
	cfg, err := config.FromSnapshot(run.ConfigJSON)
	if err != nil {
		return err
	}
	return fn(coord.New(st, run, cfg, events.New(), redact.New(), RunDir(home, run.ID), "read-only"))
}

// EnsureRunner starts a runner for a non-terminal run if none is serving.
func EnsureRunner(home string, run *model.Run) error {
	return EnsureRunnerContext(context.Background(), home, run)
}

// EnsureRunnerContext is EnsureRunner that does not start a process once ctx
// is done.
func EnsureRunnerContext(ctx context.Context, home string, run *model.Run) error {
	if run.Status.Terminal() {
		return nil
	}
	if _, ok := Alive(home, run.ID); ok {
		return nil
	}
	return SpawnContext(ctx, home, run.ID)
}

// Status of a run for CLI output.
type Status struct {
	Run    *model.Run `json:"run"`
	Runner string     `json:"runner"`
	// Interrupted: the run should be making progress but its runner
	// stopped (see model.Run.Interrupted). Resume or cancel it.
	Interrupted bool          `json:"interrupted,omitempty"`
	Tasks       []*model.Task `json:"tasks,omitempty"`
	Questions   int           `json:"open_human_questions"`
	Approvals   int           `json:"pending_approvals"`
}

// LoadStatus summarizes a run directly from the store.
func LoadStatus(st *store.Store, home string, run *model.Run, detail bool) *Status {
	s := &Status{Run: run, Runner: "stopped"}
	if _, ok := Alive(home, run.ID); ok {
		s.Runner = "running"
	}
	qs, _ := st.ListQuestions(run.ID, true)
	for _, q := range qs {
		if q.Addressee == model.HumanName {
			s.Questions++
		}
	}
	aps, _ := st.ListApprovals(run.ID, true)
	s.Approvals = len(aps)
	s.Interrupted = s.Runner != "running" && run.Interrupted(time.Now(), s.Questions+s.Approvals > 0 || st.SessionWaiting(run))
	if detail {
		s.Tasks, _ = st.ListTasks(run.ID)
	}
	run.ConfigJSON = nil
	return s
}

// WaitTerminal blocks until a run reaches a terminal state or ctx ends.
func WaitTerminal(ctx context.Context, st *store.Store, runID string) (*model.Run, error) {
	for {
		run, err := st.GetRun(runID)
		if err != nil {
			return nil, err
		}
		if run.Status.Terminal() {
			return run, nil
		}
		select {
		case <-ctx.Done():
			return run, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}
