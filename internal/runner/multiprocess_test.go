package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"crew/internal/config"
	"crew/internal/model"
	"crew/internal/store"
)

// The multi-process tests run a second OS process: the test binary itself,
// started with CREW_MP_MODE set, which plays one scheduler process.
//
//	dispatch: dispatches once at the given time; it must find the run held
//	crash:    takes the run's startup lock and its launch claim, then dies
//	          without releasing either
func childScheduler(t *testing.T) (*Scheduler, *store.Store) {
	t.Helper()
	home, repo := os.Getenv("CREW_MP_HOME"), os.Getenv("CREW_MP_REPO")
	now, err := time.Parse(time.RFC3339Nano, os.Getenv("CREW_MP_NOW"))
	if err != nil {
		t.Fatal(err)
	}
	team, err := config.Parse([]byte(companyYAML), "test")
	if err != nil {
		t.Fatal(err)
	}
	delete(team.Automations, "marketing")
	st, err := OpenStore(home)
	if err != nil {
		t.Fatal(err)
	}
	return &Scheduler{St: st, Home: home, Repo: repo, TeamPath: filepath.Join(repo, "team.yaml"), Team: team,
		Now: func() time.Time { return now }, Launch: func(string) error { t.Error("the child process launched a runner"); return nil }}, st
}

func TestMultiProcessChild(t *testing.T) {
	switch os.Getenv("CREW_MP_MODE") {
	case "":
		t.Skip("run by the multi-process tests")
	case "dispatch":
		s, st := childScheduler(t)
		defer st.Close()
		out, err := s.Dispatch(context.Background())
		if err != nil || len(out) != 1 || out[0].Action != "waiting" {
			t.Fatalf("a second process overtook a live startup: %+v, %v", out, err)
		}
	case "crash":
		s, st := childScheduler(t)
		repo, team := s.key()
		runID := os.Getenv("CREW_MP_RUN")
		if _, ok, err := tryLock(filepath.Join(RunDir(s.Home, runID), "launch.lock")); err != nil || !ok {
			t.Fatalf("lock: %v %v", ok, err)
		}
		if ok, err := st.ClaimAutomationLaunch(repo, team, "engineering", runID, "dsp-crashed", s.now(), s.now().Add(-time.Minute)); err != nil || !ok {
			t.Fatalf("claim: %v %v", ok, err)
		}
		os.Exit(0) // dies holding both
	}
}

func runChild(t *testing.T, h *schedHarness, mode, runID string, at time.Time) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestMultiProcessChild$")
	cmd.Env = append(os.Environ(), "CREW_MP_MODE="+mode, "CREW_MP_HOME="+h.home, "CREW_MP_REPO="+h.repo,
		"CREW_MP_NOW="+at.Format(time.RFC3339Nano), "CREW_MP_RUN="+runID)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("child %s: %v\n%s", mode, err, out)
	}
}

// A live launcher keeps its run against a second OS process however stale its
// claim looks, and starts the runner once.
func TestLiveLaunchIsProtectedAcrossProcesses(t *testing.T) {
	h := newSched(t, companyYAML)
	delete(h.team.Automations, "marketing")
	s := h.scheduler(h.st)
	original := s.Launch
	s.Launch = func(id string) error {
		runChild(t, h, "dispatch", id, h.clk.now().Add(10*time.Minute))
		return original(id)
	}
	_, _ = s.Dispatch(context.Background())
	if len(h.launched) != 1 {
		t.Fatalf("the occurrence was launched %d times", len(h.launched))
	}
}

// A dispatcher that dies in startup (holding its lock and claim) is recovered
// at once by another process: the OS released its lock.
func TestCrashedLauncherIsRecoveredAcrossProcesses(t *testing.T) {
	h := newSched(t, companyYAML)
	delete(h.team.Automations, "marketing")
	s := h.scheduler(h.st)
	repo, team := s.key()
	def := h.team.Automations["engineering"]
	created, err := CreateRun(context.Background(), h.st, h.home, CreateOptions{Repo: h.repo, Goal: def.Task, Team: h.team, Planner: def.Planner, Source: "automation:engineering",
		InTx: func(tx *store.Tx, run *model.Run) error {
			return tx.RecordAutomationOccurrence(repo, team, "engineering", 0, run.ID, h.clk.now().Add(30*time.Minute))
		}})
	if err != nil {
		t.Fatal(err)
	}
	runChild(t, h, "crash", created.Run.ID, h.clk.now())
	o := h.dispatch(s)["engineering"]
	if o.Action != "recovered" || o.RunID != created.Run.ID || len(h.launched) != 1 {
		t.Fatalf("%+v, %d launches", o, len(h.launched))
	}
}
