package store

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// openAt creates a database with only the first n migrations applied, as an
// earlier crew left it.
func openAt(t *testing.T, path string, n int, appliedAt time.Time) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		if _, err := db.Exec(migrations[i]); err != nil {
			t.Fatalf("migration %d: %v", i+1, err)
		}
		if _, err := db.Exec(`INSERT INTO schema_migrations VALUES (?, ?)`, i+1, ts(appliedAt)); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func near(t *testing.T, what string, got, want time.Duration) {
	t.Helper()
	if d := got - want; d < -5*time.Second || d > 5*time.Second {
		t.Errorf("%s: elapsed %v, want about %v", what, got, want)
	}
}

// Runs from before the waiting clock counted every hour since they
// started; after the upgrade they count only their turns' time.
func TestUpgradeCountsOnlyOldRunsTurnTime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "crew.db")
	now := time.Now().UTC()
	ago := func(d time.Duration) string { return ts(now.Add(-d)) }
	db := openAt(t, path, 3, now.Add(-time.Hour))
	run := func(id string, created, started time.Duration, finished, pausedAt string, pausedMs int64) {
		var fin, pa any
		if finished != "" {
			fin = finished
		}
		if pausedAt != "" {
			pa = pausedAt
		}
		if _, err := db.Exec(`INSERT INTO runs(id,status,goal,repo_path,data_policy,config_json,config_hash,created_at,started_at,finished_at,paused_at,paused_ms)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, id, "running", "g", "/r", "standard", "{}", "h", ago(created), ago(started), fin, pa, pausedMs); err != nil {
			t.Fatal(err)
		}
	}
	turn := func(id, runID string, from, to time.Duration) {
		if _, err := db.Exec(`INSERT INTO turns(id,run_id,agent_id,purpose,status,started_at,ended_at) VALUES(?,?,?,?,?,?,?)`,
			id, runID, "a", "owner", "completed", ago(from), ago(to)); err != nil {
			t.Fatal(err)
		}
	}
	// Blocked for days after 30 minutes of turns.
	run("old-open", 48*time.Hour, 48*time.Hour, "", "", 0)
	turn("t1", "old-open", 48*time.Hour, 48*time.Hour-20*time.Minute)
	turn("t2", "old-open", 30*time.Hour, 30*time.Hour-10*time.Minute)
	// Finished after 5 minutes of turns.
	run("old-done", 24*time.Hour, 24*time.Hour, ago(23*time.Hour), "", 0)
	turn("t3", "old-done", 24*time.Hour, 24*time.Hour-5*time.Minute)
	// Paused for the last two hours, after an hour paused earlier.
	run("old-paused", 10*time.Hour, 10*time.Hour, "", ago(2*time.Hour), time.Hour.Milliseconds())
	turn("t4", "old-paused", 9*time.Hour, 9*time.Hour-15*time.Minute)
	// Created after the waiting clock existed: left alone.
	run("new", 30*time.Minute, 30*time.Minute, "", "", 0)
	db.Close()

	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	get := func(id string) time.Duration {
		r, err := st.GetRun(id)
		if err != nil {
			t.Fatal(err)
		}
		return r.Elapsed(time.Now())
	}
	near(t, "blocked run", get("old-open"), 30*time.Minute)
	near(t, "finished run", get("old-done"), 5*time.Minute)
	near(t, "paused run", get("old-paused"), 15*time.Minute)
	near(t, "new run", get("new"), 30*time.Minute)
	// The old unfinished run waits from now on, until a runner has work.
	if r, _ := st.GetRun("old-open"); r.WaitingAt == nil {
		t.Error("the old run's waiting clock is not running")
	}
}

// A runner that dies stops the clock at its last heartbeat; the next one
// to take the run over counts the time since as waiting.
func TestTakingOverFromADeadRunnerLeavesOutTheDowntime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "crew.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now().UTC()
	started := now.Add(-time.Hour)
	if _, err := st.db.Exec(`INSERT INTO runs(id,status,goal,repo_path,data_policy,config_json,config_hash,created_at,started_at,runner_instance,runner_beat)
		VALUES('r','running','g','/r','standard','{}','h',?,?,'dead',?)`, ts(started), ts(started), ts(now.Add(-40*time.Minute))); err != nil {
		t.Fatal(err)
	}
	r, _ := st.GetRun("r")
	near(t, "dead runner", r.Elapsed(now), 20*time.Minute)

	ok, err := st.AcquireRunner("r", 1, "next", 20*time.Second)
	if err != nil || !ok {
		t.Fatalf("acquire: %v %v", ok, err)
	}
	if err := st.SetRunWaiting("r", false); err != nil { // the new runner has work
		t.Fatal(err)
	}
	r, _ = st.GetRun("r")
	near(t, "after takeover", r.Elapsed(time.Now()), 20*time.Minute)
	// Renewing its own lease does not touch the clock.
	if ok, err := st.AcquireRunner("r", 1, "next", 20*time.Second); err != nil || !ok {
		t.Fatalf("re-acquire: %v %v", ok, err)
	}
	if r, _ = st.GetRun("r"); r.WaitingAt != nil {
		t.Error("re-acquiring started the waiting clock")
	}
}
