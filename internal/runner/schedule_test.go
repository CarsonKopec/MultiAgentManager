package runner

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"crew/internal/config"
	"crew/internal/model"
	"crew/internal/store"
)

const companyYAML = `schema_version: 1
agents:
  operations:
    role: planner
    backend: mock
  engineering-planner:
    role: planner
    backend: mock
  marketing-planner:
    role: planner
    backend: mock
    script: brief
  developer:
    backend: mock
    script: release
  reviewer:
    backend: mock
workflow:
  human_question_agent: operations
  approve_plan: false
execution:
  mode: local
  command_timeout_seconds: 60
automations:
  marketing:
    planner: marketing-planner
    interval_minutes: 60
    task: "Write a launch brief using the company brief @docs/company.md"
  engineering:
    planner: engineering-planner
    interval_minutes: 30
    task: "Implement the next backlog item and write release notes"
`

func exec_git(dir string, args ...string) (string, error) {
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	return string(out), err
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type schedHarness struct {
	t      *testing.T
	home   string
	repo   string
	team   *config.Team
	teamFn string
	clk    *clock
	st     *store.Store

	mu       sync.Mutex
	launched []string
	failNext bool
}

func newSched(t *testing.T, yaml string) *schedHarness {
	t.Helper()
	home, repo := t.TempDir(), gitRepo(t)
	if err := os.MkdirAll(filepath.Join(repo, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "docs", "company.md"), []byte("# Company brief\nWe sell widgets.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	team, err := config.Parse([]byte(yaml), "test")
	if err != nil {
		t.Fatal(err)
	}
	st, err := OpenStore(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return &schedHarness{t: t, home: home, repo: repo, team: team, teamFn: filepath.Join(repo, "team.yaml"),
		clk: &clock{t: time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)}, st: st}
}

func (h *schedHarness) scheduler(st *store.Store) *Scheduler {
	return &Scheduler{St: st, Home: h.home, Repo: h.repo, TeamPath: h.teamFn, Team: h.team, Now: h.clk.now, RecoverAfter: time.Nanosecond,
		Launch: func(runID string) error {
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.failNext {
				h.failNext = false
				return errors.New("runner would not start")
			}
			h.launched = append(h.launched, runID)
			return nil
		}}
}

func (h *schedHarness) dispatch(s *Scheduler) map[string]Outcome {
	h.t.Helper()
	outs, err := s.Dispatch(context.Background())
	if err != nil {
		h.t.Fatal(err)
	}
	m := map[string]Outcome{}
	for _, o := range outs {
		m[o.Job] = o
	}
	return m
}

func (h *schedHarness) runs() []*model.Run {
	rs, _ := h.st.ListRuns(100)
	return rs
}

func (h *schedHarness) setStatus(runID string, st model.RunStatus) {
	h.t.Helper()
	if err := h.st.Tx(func(tx *store.Tx) error { return tx.SetRunStatus(runID, st, "") }); err != nil {
		h.t.Fatal(err)
	}
}

func TestFirstDispatchStartsEachDueJobOnce(t *testing.T) {
	h := newSched(t, companyYAML)
	s := h.scheduler(h.st)
	outs := h.dispatch(s)
	for _, job := range []string{"marketing", "engineering"} {
		if outs[job].Action != "started" || outs[job].RunID == "" {
			t.Fatalf("%s: %+v", job, outs[job])
		}
	}
	runs := h.runs()
	if len(runs) != 2 || len(h.launched) != 2 {
		t.Fatalf("%d runs, %d launches", len(runs), len(h.launched))
	}
	for job, planner := range map[string]string{"marketing": "marketing-planner", "engineering": "engineering-planner"} {
		run, err := h.st.GetRun(outs[job].RunID)
		if err != nil {
			t.Fatal(err)
		}
		if run.Source != "automation:"+job {
			t.Errorf("%s: source %q", job, run.Source)
		}
		tasks, _ := h.st.ListTasks(run.ID)
		owner, _ := h.st.GetAgent(tasks[0].OwnerAgentID)
		if owner.Name != planner {
			t.Errorf("%s: planned by %s, want %s", job, owner.Name, planner)
		}
		pinned, err := config.FromSnapshot(run.ConfigJSON)
		if err != nil || pinned.Workflow.HumanQuestionAgent != "operations" || len(pinned.Automations) != 2 {
			t.Errorf("%s: configuration not pinned: %v", job, err)
		}
	}
	// The company brief the marketing task references is snapshotted.
	arts, _ := h.st.ListArtifacts(outs["marketing"].RunID)
	found := false
	for _, a := range arts {
		if a.Name == "docs/company.md" {
			b, _ := os.ReadFile(a.Path)
			found = strings.Contains(string(b), "We sell widgets")
		}
	}
	if !found {
		t.Errorf("company brief not attached: %+v", arts)
	}
	// Without a planner named, the operations agent is not the default.
	if len(outs) != 2 {
		t.Errorf("outcomes %+v", outs)
	}
}

func TestRepeatedAndRestartedDispatchDoNotDuplicate(t *testing.T) {
	h := newSched(t, companyYAML)
	h.dispatch(h.scheduler(h.st))
	h.dispatch(h.scheduler(h.st)) // repeated
	// A restarted watcher: a new scheduler and a new store handle.
	st2, err := OpenStore(h.home)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	outs := h.dispatch(h.scheduler(st2))
	for job, o := range outs {
		if o.Action != "waiting" {
			t.Errorf("%s: %+v", job, o)
		}
	}
	if n := len(h.runs()); n != 2 {
		t.Fatalf("%d runs, want 2", n)
	}
}

func TestCompetingDispatchersStartOneRunPerJob(t *testing.T) {
	h := newSched(t, companyYAML)
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		st, err := OpenStore(h.home)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = h.scheduler(st).Dispatch(context.Background())
		}()
	}
	wg.Wait()
	counts := map[string]int{}
	for _, r := range h.runs() {
		counts[r.Source]++
	}
	if counts["automation:marketing"] != 1 || counts["automation:engineering"] != 1 {
		t.Fatalf("runs by job: %v", counts)
	}
	// The losers left no worktrees behind.
	entries, _ := os.ReadDir(filepath.Join(h.home, "runs"))
	if len(entries) != 2 {
		t.Errorf("%d run directories, want 2", len(entries))
	}
}

func TestMissedIntervalsCoalesceIntoOneRun(t *testing.T) {
	h := newSched(t, companyYAML)
	s := h.scheduler(h.st)
	first := h.dispatch(s)
	for _, o := range first {
		h.setStatus(o.RunID, model.RunCompleted)
	}
	h.clk.add(30 * time.Minute) // engineering is due again, marketing is not
	outs := h.dispatch(s)
	if outs["engineering"].Action != "started" || outs["marketing"].Action != "not-due" {
		t.Fatalf("%+v", outs)
	}
	h.setStatus(outs["engineering"].RunID, model.RunCompleted)
	// Ten intervals pass while nothing is watching.
	h.clk.add(5*time.Hour + 10*time.Minute)
	outs = h.dispatch(s)
	if outs["engineering"].Action != "started" || outs["marketing"].Action != "started" {
		t.Fatalf("%+v", outs)
	}
	if n := len(h.runs()); n != 5 {
		t.Fatalf("%d runs, want 5 (one per due occurrence, none for missed ones)", n)
	}
	jobs, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range jobs {
		if !j.NextDue.After(h.clk.now()) {
			t.Errorf("%s next due %v is not after now %v", j.Job, j.NextDue, h.clk.now())
		}
		if j.NextDue.Sub(h.clk.now()) > time.Duration(j.Interval)*time.Minute {
			t.Errorf("%s next due %v is more than one interval away", j.Job, j.NextDue)
		}
	}
}

func TestLaunchFailureRecoversTheSameRun(t *testing.T) {
	h := newSched(t, companyYAML)
	s := h.scheduler(h.st)
	h.failNext = true
	outs := h.dispatch(s)
	var failed Outcome
	for _, o := range outs {
		if o.Action == "failed" {
			failed = o
		}
	}
	if failed.RunID == "" || failed.Err == nil {
		t.Fatalf("%+v", outs)
	}
	before := len(h.runs())
	outs = h.dispatch(s)
	if o := outs[failed.Job]; o.Action != "recovered" || o.RunID != failed.RunID {
		t.Fatalf("%+v", o)
	}
	if len(h.runs()) != before || len(h.launched) != 2 {
		t.Errorf("%d runs (was %d), %d launches", len(h.runs()), before, len(h.launched))
	}
	// Launched now: the next dispatch has nothing to recover.
	if o := h.dispatch(s)[failed.Job]; o.Action != "waiting" {
		t.Errorf("%+v", o)
	}
}

// A dispatcher that died after recording an occurrence leaves an unlaunched
// run holding a launch claim. Once the claim is stale, competing dispatchers
// start its runner exactly once.
func TestCompetingRecoveriesLaunchOnce(t *testing.T) {
	h := newSched(t, companyYAML)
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
	// A dispatcher took the launch claim and died.
	if ok, err := h.st.ClaimAutomationLaunch(repo, team, "engineering", created.Run.ID, "dsp-dead", 0, h.clk.now(), h.clk.now().Add(-time.Minute), nil); err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	// While its claim is fresh it may still be starting the runner.
	if o := h.dispatch(s)["engineering"]; o.Action != "waiting" || o.RunID != created.Run.ID {
		t.Fatalf("%+v", o)
	}
	h.clk.add(2 * time.Minute)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		st, err := OpenStore(h.home)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = h.scheduler(st).Dispatch(context.Background())
		}()
	}
	wg.Wait()
	n := 0
	for _, id := range h.launched {
		if id == created.Run.ID {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("the unlaunched run was launched %d times: %v", n, h.launched)
	}
}

// A dispatcher stopped right after it recorded the occurrence launches
// nothing, and leaves the run for a later dispatch to start.
func TestCancellationAfterRecordingLaunchesNothing(t *testing.T) {
	h := newSched(t, companyYAML)
	delete(h.team.Automations, "marketing")
	s := h.scheduler(h.st)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.Logf = func(string, ...any) { cancel() } // logged once the run is recorded
	_, _ = s.Dispatch(ctx)
	if len(h.launched) != 0 {
		t.Fatalf("launched %d runner(s) after cancellation", len(h.launched))
	}
	if o := h.dispatch(h.scheduler(h.st))["engineering"]; o.Action != "recovered" || len(h.launched) != 1 {
		t.Fatalf("%+v, %d launches", o, len(h.launched))
	}
}

// A dispatcher that is slow between recording and starting loses its claim to
// a recovering one, and must not start the runner a second time.
func TestFormerHolderDoesNotLaunchAfterRecovery(t *testing.T) {
	h := newSched(t, companyYAML)
	delete(h.team.Automations, "marketing")
	s := h.scheduler(h.st)
	other := h.scheduler(h.st)
	s.Logf = func(string, ...any) {
		h.clk.add(2 * time.Minute)
		h.dispatch(other)
	}
	if o := h.dispatch(s)["engineering"]; o.Action == "failed" {
		t.Fatalf("%+v", o)
	}
	if len(h.launched) != 1 {
		t.Fatalf("the occurrence was launched %d times", len(h.launched))
	}
}

// Stopping the dispatcher while it refreshes its launch claim launches nothing
// and leaves the run recoverable.
func TestCancelDuringLaunchRefresh(t *testing.T) {
	h := newSched(t, companyYAML)
	delete(h.team.Automations, "marketing")
	s := h.scheduler(h.st)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reads := 0
	s.Now = func() time.Time {
		reads++
		if reads == 3 { // the clock read that stamps the refresh
			cancel()
		}
		return h.clk.now()
	}
	_, _ = s.Dispatch(ctx)
	if ctx.Err() == nil || len(h.launched) != 0 {
		t.Fatalf("context error %v, launches %d", ctx.Err(), len(h.launched))
	}
	if o := h.dispatch(h.scheduler(h.st))["engineering"]; o.Action != "recovered" || len(h.launched) != 1 {
		t.Fatalf("%+v, %d launches", o, len(h.launched))
	}
}

// Stopping inside the occurrence-recording transaction records nothing: the
// schedule does not advance and no run is left behind.
func TestCancelBeforeRecordingAdvancesNothing(t *testing.T) {
	h := newSched(t, companyYAML)
	delete(h.team.Automations, "marketing")
	ctx, cancel := context.WithCancel(context.Background())
	s := h.scheduler(h.st)
	s.Now = func() time.Time { return h.clk.now() }
	s.Logf = nil
	cancel()
	_, _ = s.Dispatch(ctx)
	jobs, _ := s.Status()
	if len(h.runs()) != 0 || len(h.launched) != 0 || jobs[0].Occurrences != 0 {
		t.Fatalf("%d runs, %d launches, %d occurrences", len(h.runs()), len(h.launched), jobs[0].Occurrences)
	}
}

// A launcher that is slow inside startup (its process lives, its claim is
// long stale) is not overtaken: a recovering dispatcher leaves the run to it,
// so the runner starts once.
func TestStartupCanOutliveItsClaim(t *testing.T) {
	h := newSched(t, companyYAML)
	delete(h.team.Automations, "marketing")
	s := h.scheduler(h.st)
	other := h.scheduler(h.st)
	doLaunch := s.Launch
	s.Launch = func(id string) error {
		h.clk.add(2 * time.Minute)
		if o := h.dispatch(other)["engineering"]; o.Action != "waiting" {
			t.Errorf("a recovering dispatcher got %+v", o)
		}
		return doLaunch(id)
	}
	_, _ = s.Dispatch(context.Background())
	if len(h.launched) != 1 {
		t.Fatalf("the occurrence was launched %d times", len(h.launched))
	}
}

// A claim held by a live dispatcher is not taken over, and a claim is only
// released by its owner.
func TestLaunchClaimsBelongToTheirOwner(t *testing.T) {
	h := newSched(t, companyYAML)
	s := h.scheduler(h.st)
	repo, team := s.key()
	def := h.team.Automations["engineering"]
	created, err := CreateRun(context.Background(), h.st, h.home, CreateOptions{Repo: h.repo, Goal: def.Task, Team: h.team, Planner: def.Planner, Source: "automation:engineering",
		InTx: func(tx *store.Tx, run *model.Run) error {
			return tx.RecordAutomationOccurrence(repo, team, "engineering", 0, run.ID, h.clk.now().Add(time.Hour))
		}})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Run.ID
	now := h.clk.now()
	if ok, _ := h.st.ClaimAutomationLaunch(repo, team, "engineering", id, "a", 0, now, now.Add(-time.Minute), nil); !ok {
		t.Fatal("first claim")
	}
	if ok, _ := h.st.ClaimAutomationLaunch(repo, team, "engineering", id, "b", 0, now.Add(time.Second), now.Add(-time.Minute), nil); ok {
		t.Error("a live claim was taken")
	}
	_ = h.st.ReleaseAutomationLaunch(repo, team, "engineering", id, "b") // not b's to release
	if ok, _ := h.st.RefreshAutomationLaunch(repo, team, "engineering", id, "a", now); !ok {
		t.Error("the owner lost its claim to another's release")
	}
	if ok, _ := h.st.ClaimAutomationLaunch(repo, team, "engineering", id, "b", 0, now.Add(5*time.Minute), now.Add(4*time.Minute), nil); !ok {
		t.Error("a stale claim was not taken")
	}
	if ok, _ := h.st.RefreshAutomationLaunch(repo, team, "engineering", id, "a", now); ok {
		t.Error("the former holder still holds the claim")
	}
	if err := h.st.MarkAutomationLaunched(repo, team, "engineering", id, "a"); err == nil {
		t.Error("the former holder completed the launch")
	}
}

// Stopping the dispatcher (a cancelled context) records and launches nothing more.
func TestCancelledDispatchStartsNothing(t *testing.T) {
	h := newSched(t, companyYAML)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := h.scheduler(h.st).Dispatch(ctx); err == nil {
		t.Error("a cancelled dispatch succeeded")
	}
	if len(h.runs()) != 0 || len(h.launched) != 0 {
		t.Errorf("%d runs, %d launches", len(h.runs()), len(h.launched))
	}
}

func TestUnfinishedRunHoldsOnlyItsJob(t *testing.T) {
	for _, state := range []model.RunStatus{model.RunPaused, model.RunBlocked, model.RunRunning} {
		t.Run(string(state), func(t *testing.T) {
			h := newSched(t, companyYAML)
			s := h.scheduler(h.st)
			first := h.dispatch(s)
			h.setStatus(first["marketing"].RunID, state)
			h.setStatus(first["engineering"].RunID, model.RunCompleted)
			h.clk.add(2 * time.Hour)
			outs := h.dispatch(s)
			if outs["marketing"].Action != "waiting" {
				t.Errorf("marketing: %+v", outs["marketing"])
			}
			if outs["engineering"].Action != "started" {
				t.Errorf("engineering: %+v", outs["engineering"])
			}
			// Once the held run ends, the job goes on.
			h.setStatus(first["marketing"].RunID, model.RunCancelled)
			if o := h.dispatch(s)["marketing"]; o.Action != "started" {
				t.Errorf("marketing after the run ended: %+v", o)
			}
		})
	}
}

func TestFailedPreparationRecordsNothing(t *testing.T) {
	h := newSched(t, companyYAML)
	if err := os.Remove(filepath.Join(h.repo, "docs", "company.md")); err != nil {
		t.Fatal(err)
	}
	s := h.scheduler(h.st)
	outs := h.dispatch(s)
	if outs["marketing"].Action != "failed" || !strings.Contains(outs["marketing"].Err.Error(), "company.md") {
		t.Fatalf("%+v", outs["marketing"])
	}
	if outs["engineering"].Action != "started" {
		t.Errorf("another job is held back by it: %+v", outs["engineering"])
	}
	if n := len(h.runs()); n != 1 {
		t.Fatalf("%d runs, want only the engineering run", n)
	}
	// Once the file is back the job starts on the next dispatch.
	if err := os.WriteFile(filepath.Join(h.repo, "docs", "company.md"), []byte("back\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if o := h.dispatch(s)["marketing"]; o.Action != "started" {
		t.Errorf("%+v", o)
	}
}

func TestPrunedRunDoesNotHoldItsJob(t *testing.T) {
	h := newSched(t, companyYAML)
	s := h.scheduler(h.st)
	first := h.dispatch(s)
	h.clk.add(2 * time.Hour)
	if err := h.st.DeleteRun(first["marketing"].RunID); err != nil {
		t.Fatal(err)
	}
	jobs, _ := s.Status()
	for _, j := range jobs {
		if j.Job == "marketing" && j.RunStatus != "removed" {
			t.Errorf("status of a removed run: %+v", j)
		}
	}
	if o := h.dispatch(s)["marketing"]; o.Action != "started" || o.RunID == first["marketing"].RunID {
		t.Errorf("%+v", o)
	}
}

func TestInvalidJobsFailBeforeAnyWork(t *testing.T) {
	for name, bad := range map[string]string{
		"planner":  strings.Replace(companyYAML, "planner: marketing-planner", "planner: nobody", 1),
		"role":     strings.Replace(companyYAML, "planner: marketing-planner", "planner: developer", 1),
		"interval": strings.Replace(companyYAML, "interval_minutes: 60", "interval_minutes: 0", 1),
		"task":     strings.Replace(companyYAML, `task: "Implement the next backlog item and write release notes"`, `task: ""`, 1),
		"delegate": strings.Replace(companyYAML, "human_question_agent: operations", "human_question_agent: ghost", 1),
		"overflow": strings.Replace(companyYAML, "interval_minutes: 60", "interval_minutes: 9007199254740992", 1),
		"review planner": strings.Replace(companyYAML, "    script: brief\n", "    script: brief\n    permissions: review\n", 1),
		"profile":  strings.Replace(companyYAML, "human_question_agent: operations", "human_question_agent: developer", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := config.Parse([]byte(bad), "test"); err == nil {
				t.Fatal("the team file was accepted")
			}
		})
	}
}

// The mock company works end to end: a reviewed marketing brief and, separately,
// a reviewed engineering change with a passing check and release notes, each
// found from its job's run id.
func TestCompanyMockWorkflow(t *testing.T) {
	h := newSched(t, companyYAML)
	s := h.scheduler(h.st)
	var runners sync.WaitGroup
	s.Launch = func(runID string) error {
		r, err := Open(Options{Home: h.home, RunID: runID})
		if err != nil {
			return err
		}
		runners.Add(1)
		go func() {
			defer runners.Done()
			defer r.St.Close()
			_ = r.Run(context.Background())
		}()
		return nil
	}
	t.Cleanup(runners.Wait) // runs before the temporary directory is removed
	outs := h.dispatch(s)
	waitRun := func(id string) *model.Run {
		deadline := time.Now().Add(90 * time.Second)
		for time.Now().Before(deadline) {
			if run, err := h.st.GetRun(id); err == nil && run.Status.Terminal() {
				return run
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatalf("run %s did not finish", id)
		return nil
	}
	mk, eng := waitRun(outs["marketing"].RunID), waitRun(outs["engineering"].RunID)
	for _, r := range []*model.Run{mk, eng} {
		if r.Status != model.RunCompleted {
			t.Fatalf("run %s: %s %s", r.ID, r.Status, r.StatusReason)
		}
	}
	// Marketing: a reviewed brief.
	tasks, _ := h.st.ListTasks(mk.ID)
	var brief *model.Task
	for _, task := range tasks {
		if task.Kind == model.KindImplement && strings.HasPrefix(task.Title, "Answer: ") {
			brief = task
		}
	}
	if brief == nil || brief.ReviewedCommit == "" {
		t.Fatalf("no reviewed brief: %+v", brief)
	}
	arts, _ := h.st.ListArtifacts(mk.ID)
	text := ""
	for _, a := range arts {
		if a.Kind == "report" && a.Revision == brief.ReviewedCommit {
			b, _ := os.ReadFile(a.Path)
			text = string(b)
		}
	}
	for _, want := range []string{"## Audience", "## Message", "## Draft copy"} {
		if !strings.Contains(text, want) {
			t.Errorf("the brief lacks %q:\n%s", want, text)
		}
	}
	// Engineering: a reviewed change with a passing check and release notes.
	tasks, _ = h.st.ListTasks(eng.ID)
	var impl *model.Task
	for _, task := range tasks {
		if task.Kind == model.KindImplement {
			impl = task
		}
	}
	if impl == nil || impl.State != model.TaskCompleted || impl.ReviewedCommit == "" {
		t.Fatalf("no reviewed change: %+v", impl)
	}
	checks, _ := h.st.ListChecks(eng.ID)
	passed := false
	for _, c := range checks {
		passed = passed || (c.Revision == impl.ReviewedCommit && c.Status == model.CheckPassed)
	}
	if !passed {
		t.Errorf("no passing check on %s: %+v", impl.ReviewedCommit, checks)
	}
	notes, err := exec_git(eng.WorktreePath, "show", impl.ReviewedCommit+":RELEASE_NOTES.md")
	if err != nil || !strings.Contains(notes, "Release notes") {
		t.Errorf("release notes: %q %v", notes, err)
	}
	if mk.ID == eng.ID {
		t.Error("both jobs share a run")
	}
}
