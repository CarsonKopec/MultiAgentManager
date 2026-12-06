package runner

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Stopping inside the recording transaction itself (after the run is
// prepared) rolls everything back: no run, no schedule progress, no leftovers.
func TestCancelInsideTheRecordingTransactionRecordsNothing(t *testing.T) {
	h := newSched(t, companyYAML)
	delete(h.team.Automations, "marketing")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := h.scheduler(h.st)
	s.beforeRecord = cancel
	outs, _ := s.Dispatch(ctx)
	jobs, _ := s.Status()
	if len(outs) != 1 || outs[0].Action != "failed" || len(h.runs()) != 0 || len(h.launched) != 0 || jobs[0].Occurrences != 0 {
		t.Fatalf("%+v, %d runs, %d launches, %d occurrences", outs, len(h.runs()), len(h.launched), jobs[0].Occurrences)
	}
	if entries, _ := os.ReadDir(filepath.Join(h.home, "runs")); len(entries) != 0 {
		t.Errorf("%d run directories left behind", len(entries))
	}
	// Dispatched again, the job starts normally.
	if o := h.dispatch(h.scheduler(h.st))["engineering"]; o.Action != "started" {
		t.Errorf("%+v", o)
	}
}

// A failed refresh gives the claim up, so the same watcher recovers the
// recorded run on its next dispatch without being restarted.
func TestRefreshFailureCanRetryInTheSameWatcher(t *testing.T) {
	h := newSched(t, companyYAML)
	delete(h.team.Automations, "marketing")
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(h.st.Path)+"?_pragma=busy_timeout(15000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER fail_refresh BEFORE UPDATE OF launch_claim ON automation_jobs WHEN old.launch_owner <> '' AND new.launch_owner = old.launch_owner BEGIN SELECT RAISE(ABORT, 'simulated refresh failure'); END`); err != nil {
		t.Fatal(err)
	}
	s := h.scheduler(h.st)
	first, err := s.Dispatch(context.Background())
	if err != nil || len(first) != 1 || first[0].Action != "failed" || first[0].RunID == "" {
		t.Fatalf("first dispatch: %+v, %v", first, err)
	}
	if _, err := db.Exec(`DROP TRIGGER fail_refresh`); err != nil {
		t.Fatal(err)
	}
	if o := h.dispatch(s)["engineering"]; o.Action != "recovered" || len(h.launched) != 1 {
		t.Fatalf("transient failure prevented recovery: %+v, %d launches", o, len(h.launched))
	}
}

// Production startup: stopping while the process is prepared creates no
// process, and Spawn leaves an existing endpoint file alone.
func TestSpawnStopsBeforeCreatingTheProcess(t *testing.T) {
	home := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := 0
	oldStart, oldPrep := startProcess, spawnPrepared
	startProcess = func(*exec.Cmd) error { started++; return nil }
	spawnPrepared = cancel // Ctrl+C arrives while the command is prepared
	defer func() { startProcess, spawnPrepared = oldStart, oldPrep }()
	runDir := RunDir(home, "r-spawn")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(runDir, "runner.json")
	if err := os.WriteFile(stale, []byte(`{"pid":1,"instance":"old"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SpawnContext(ctx, home, "r-spawn"); err == nil || started != 0 {
		t.Fatalf("err %v, %d processes started", err, started)
	}
	if _, err := os.Stat(stale); err != nil {
		t.Errorf("Spawn removed the endpoint file: %v", err)
	}
}

// A runner shutting down removes only its own endpoint, so a newer runner's
// published endpoint survives an older one's cleanup.
func TestShutdownKeepsANewerRunnersEndpoint(t *testing.T) {
	h := start(t, mockTeam(t, "", nil), "Add a CREW_MOCK.md file")
	file := filepath.Join(h.r.RunDir, "runner.json")
	h.waitFor("the endpoint", 20*time.Second, func() bool { _, err := os.Stat(file); return err == nil })
	b, _ := os.ReadFile(file)
	other := strings.Replace(string(b), h.r.Instance, "rn-newer", 1)
	if other == string(b) {
		t.Fatalf("instance %s not in %s", h.r.Instance, b)
	}
	if err := os.WriteFile(file, []byte(other), 0o600); err != nil {
		t.Fatal(err)
	}
	h.stop()
	if got, err := os.ReadFile(file); err != nil || !strings.Contains(string(got), "rn-newer") {
		t.Errorf("the newer endpoint was removed: %v %s", err, got)
	}
}
