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
	if err := st.MarkAutomationLaunched("r", "t", "j", "run3"); err != nil {
		t.Fatal(err)
	}
	if j, _ = st.GetAutomationJob("r", "t", "j"); !j.Launched {
		t.Error("not marked launched")
	}
}
