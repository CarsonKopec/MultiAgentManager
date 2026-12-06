package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// A database written before the delegation and automation migrations still
// opens, keeps its runs and gains the new tables.
func TestMigrationFromVersion4KeepsRuns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		if _, err := db.Exec(migrations[i]); err != nil {
			t.Fatalf("migration %d: %v", i+1, err)
		}
		if _, err := db.Exec(`INSERT INTO schema_migrations VALUES (?, ?)`, i+1, ts(time.Now())); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO runs(id,status,goal,repo_path,data_policy,config_json,config_hash,created_at) VALUES('r-old','running','old goal','/r','mixed','{}','h',?)`, ts(time.Now())); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO questions(id,run_id,asker,addressee,text,status,message_id,created_at) VALUES('q-old','r-old','developer','human','?','open','m',?)`, ts(time.Now())); err != nil {
		t.Fatal(err)
	}
	db.Close()

	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if st.SchemaVersion() != len(migrations) {
		t.Errorf("schema version %d", st.SchemaVersion())
	}
	run, err := st.GetRun("r-old")
	if err != nil || run.Goal != "old goal" || run.Source != "" {
		t.Fatalf("%+v %v", run, err)
	}
	qs, err := st.ListQuestions("r-old", true)
	if err != nil || len(qs) != 1 || qs[0].Addressee != "human" || qs[0].RoutedFrom != "" || qs[0].Escalated {
		t.Fatalf("%+v %v", qs, err)
	}
}

func TestAutomationOccurrenceIsRecordedOnce(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	due := time.Now().Add(time.Hour)
	now := time.Now()
	if err := st.Tx(func(tx *Tx) error { return tx.RecordAutomationOccurrence("r", "t", "j", 0, "run1", due) }); err != nil {
		t.Fatal(err)
	}
	// A competing dispatcher that saw no record loses.
	err = st.Tx(func(tx *Tx) error { return tx.RecordAutomationOccurrence("r", "t", "j", 0, "run2", due) })
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("second insert: %v", err)
	}
	if err := st.Tx(func(tx *Tx) error { return tx.RecordAutomationOccurrence("r", "t", "j", 1, "run3", due) }); err != nil {
		t.Fatal(err)
	}
	err = st.Tx(func(tx *Tx) error { return tx.RecordAutomationOccurrence("r", "t", "j", 1, "run4", due) })
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("stale update: %v", err)
	}
	j, err := st.GetAutomationJob("r", "t", "j")
	if err != nil || j.RunID != "run3" || j.Occurrences != 2 || j.Launched {
		t.Fatalf("%+v %v", j, err)
	}
	// The recording dispatcher holds the launch claim; others wait until it is stale.
	// pid 0 is a process that is gone; 777 is alive.
	alive := func(pid int) bool { return pid == 777 }
	claimAs := func(owner string, pid int, at time.Time) bool {
		ok, err := st.ClaimAutomationLaunch("r", "t", "j", "run3", owner, pid, at, at.Add(-time.Minute), alive)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	claim := func(owner string, at time.Time) bool { return claimAs(owner, 0, at) }
	if !claim("a", now) {
		t.Error("an unclaimed run could not be claimed")
	}
	if claim("b", now.Add(10*time.Second)) {
		t.Error("a fresh claim was taken over")
	}
	if !claim("b", now.Add(2*time.Minute)) {
		t.Error("a stale claim was not taken over")
	}
	if ok, _ := st.RefreshAutomationLaunch("r", "t", "j", "run3", "a", now.Add(2*time.Minute)); ok {
		t.Error("the former holder still holds the claim")
	}
	if err := st.ReleaseAutomationLaunch("r", "t", "j", "run3", "a"); err != nil { // not a's to release
		t.Fatal(err)
	}
	if claim("c", now.Add(2*time.Minute+time.Second)) {
		t.Error("a's release freed b's claim")
	}
	if err := st.ReleaseAutomationLaunch("r", "t", "j", "run3", "b"); err != nil {
		t.Fatal(err)
	}
	if !claim("c", now.Add(2*time.Minute+2*time.Second)) {
		t.Error("a released claim was not available")
	}
	// A stale claim whose process is still alive (a suspended launcher) is not taken.
	if err := st.ReleaseAutomationLaunch("r", "t", "j", "run3", "c"); err != nil {
		t.Fatal(err)
	}
	if !claimAs("live", 777, now.Add(3*time.Minute)) {
		t.Fatal("could not claim")
	}
	if claim("thief", now.Add(10*time.Minute)) {
		t.Error("a claim held by a live process was taken over")
	}
	if err := st.ReleaseAutomationLaunch("r", "t", "j", "run3", "live"); err != nil {
		t.Fatal(err)
	}
	if !claim("c", now.Add(11*time.Minute)) {
		t.Fatal("could not claim after release")
	}
	if err := st.MarkAutomationLaunched("r", "t", "j", "run3", "b"); err == nil {
		t.Error("a non-owner completed the launch")
	}
	if err := st.MarkAutomationLaunched("r", "t", "j", "run3", "c"); err != nil {
		t.Fatal(err)
	}
	if j, _ = st.GetAutomationJob("r", "t", "j"); !j.Launched {
		t.Error("not marked launched")
	}
}
