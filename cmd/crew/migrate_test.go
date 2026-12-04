package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"crew/internal/config"
	"crew/internal/docref"
	"crew/internal/model"
	"crew/internal/runner"
	"crew/internal/store"
)

func testRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "."}, {"commit", "-q", "-m", "init"}} {
		if args[0] == "add" {
			os.WriteFile(filepath.Join(dir, "README.md"), []byte("# sample\n"), 0o644)
		}
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

func testTeam(t *testing.T) *config.Team {
	t.Helper()
	team, err := config.Parse([]byte("schema_version: 1\nagents:\n  planner:\n    backend: mock\n  developer:\n    backend: mock\n  reviewer:\n    backend: mock\nexecution:\n  mode: local\n"), "test")
	if err != nil {
		t.Fatal(err)
	}
	return team
}

func createIn(t *testing.T, state, repo, goal string, docs ...docref.Doc) *model.Run {
	t.Helper()
	st, err := runner.OpenStore(state)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c, err := runner.CreateRun(context.Background(), st, state, runner.CreateOptions{Repo: repo, Goal: goal, Team: testTeam(t), Documents: docs})
	if err != nil {
		t.Fatal(err)
	}
	return c.Run
}

func summaries(t *testing.T, st *store.Store, runID string) []string {
	t.Helper()
	evs, err := st.EventsAfter(runID, 0, "", 1000)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range evs {
		out = append(out, e.Summary)
	}
	return out
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func TestMigrateMovesRunsIntoTheirRepository(t *testing.T) {
	user := t.TempDir()
	t.Setenv("USERPROFILE", user)
	t.Setenv("HOME", user)
	t.Setenv("CREW_HOME", "")
	legacy := filepath.Join(user, ".crew")
	repo := testRepo(t)

	// The repository already keeps a newer run itself; its event numbers
	// overlap the old database's.
	dest, err := runner.PrepareProject(repo)
	if err != nil {
		t.Fatal(err)
	}
	newer := createIn(t, dest, repo, "newer run")

	// Two runs from before: one of this repository, one of a repository
	// that has since been deleted.
	old := createIn(t, legacy, repo, "old run", docref.Doc{Name: "spec.md", Content: "the spec"})
	gone := testRepo(t)
	orphan := createIn(t, legacy, gone, "orphaned run")
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	lst, err := runner.OpenStore(legacy)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		lst.InsertEvent(&model.Event{RunID: old.ID, Type: model.EvRunStatus, Actor: "test", Summary: fmt.Sprintf("later %d", i), CreatedAt: time.Now()})
	}
	want := summaries(t, lst, old.ID)
	lst.Close()

	if got := runner.LegacyState(); !runner.SamePath(got, legacy) {
		t.Fatalf("legacy state %q", got)
	}
	var out bytes.Buffer
	res, err := migrateRuns(legacy, true, &out)
	if err != nil || res.moved != 1 || res.kept != 1 {
		t.Fatalf("dry run: %+v %v\n%s", res, err, out.String())
	}
	if _, err := os.Stat(runner.RunDir(legacy, old.ID)); err != nil {
		t.Fatal("dry run moved the run directory")
	}

	out.Reset()
	res, err = migrateRuns(legacy, false, &out)
	if err != nil || res.moved != 1 || res.kept != 1 {
		t.Fatalf("migrate: %+v %v\n%s", res, err, out.String())
	}
	if !strings.Contains(out.String(), "is gone") {
		t.Fatalf("orphaned run not reported:\n%s", out.String())
	}
	if _, err := os.Stat(res.backup); err != nil {
		t.Fatalf("backup: %v", err)
	}

	dst, err := runner.OpenStore(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	moved, err := dst.GetRun(old.ID)
	if err != nil {
		t.Fatalf("moved run: %v", err)
	}
	if _, err := dst.GetRun(newer.ID); err != nil {
		t.Fatalf("existing run: %v", err)
	}
	if got := summaries(t, dst, old.ID); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("events\n got %q\nwant %q", got, want)
	}
	agents, _ := dst.ListAgents(old.ID)
	tasks, _ := dst.ListTasks(old.ID)
	if len(agents) != 3 || len(tasks) != 1 {
		t.Fatalf("agents %d tasks %d", len(agents), len(tasks))
	}

	// The run directory moved, and Git knows where its worktree is now.
	newDir := runner.RunDir(dest, old.ID)
	if !runner.SamePath(moved.WorktreePath, filepath.Join(newDir, "worktree")) {
		t.Fatalf("worktree path %s", moved.WorktreePath)
	}
	if _, err := os.Stat(runner.RunDir(legacy, old.ID)); !os.IsNotExist(err) {
		t.Fatalf("old run directory still there: %v", err)
	}
	git(t, moved.WorktreePath, "status", "--porcelain")
	if list := git(t, repo, "worktree", "list", "--porcelain"); !strings.Contains(strings.ToLower(filepath.ToSlash(list)), strings.ToLower(filepath.ToSlash(moved.WorktreePath))) {
		t.Fatalf("git worktree list:\n%s", list)
	}
	arts, _ := dst.ListArtifacts(old.ID)
	if len(arts) != 1 || !strings.HasPrefix(strings.ToLower(arts[0].Path), strings.ToLower(newDir)) {
		t.Fatalf("artifacts: %+v", arts)
	}
	if b, err := os.ReadFile(arts[0].Path); err != nil || !strings.Contains(string(b), "the spec") {
		t.Fatalf("artifact file: %v", err)
	}
	// crew's state stays out of the repository's Git status.
	if s := git(t, repo, "status", "--porcelain"); strings.TrimSpace(s) != "" {
		t.Fatalf("git status:\n%s", s)
	}

	// The orphaned run stays in the old database, which is still searched.
	lst, err = runner.OpenStore(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := lst.CountRuns(); n != 1 {
		t.Fatalf("old database has %d runs", n)
	}
	if _, err := lst.GetRun(orphan.ID); err != nil {
		t.Fatal(err)
	}
	lst.Close()

	// Commands run anywhere find runs in either place.
	t.Chdir(t.TempDir())
	for _, c := range []struct {
		id, dir string
	}{{old.ID, dest}, {newer.ID, dest}, {orphan.ID, legacy}} {
		r, dir, err := locateRun(c.id)
		if err != nil || r.ID != c.id || !runner.SamePath(dir, c.dir) {
			t.Fatalf("locate %s: %v in %s, want %s", c.id, err, dir, c.dir)
		}
	}
	all, err := listStatuses(10, nil)
	if err != nil || len(all) != 3 {
		t.Fatalf("listed %d runs: %v", len(all), err)
	}

	// Once nothing is left there, the old database goes (its backup stays).
	if err := os.MkdirAll(gone, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(gone)
	git(t, gone, "init", "-q")
	if _, err := migrateRuns(legacy, false, &out); err != nil {
		t.Fatal(err)
	}
	if runner.LegacyState() != "" {
		t.Fatalf("old database still there:\n%s", out.String())
	}
	if _, _, err := locateRun(orphan.ID); err != nil {
		t.Fatalf("locate after the last move: %v", err)
	}
}
