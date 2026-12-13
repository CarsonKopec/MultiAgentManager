package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// applyRepo is a repository on main with one commit, and a branch "work"
// holding a commit that adds work.txt (what a run's branch looks like).
func applyRepo(t *testing.T) (repo, work string) {
	t.Helper()
	ctx := context.Background()
	repo = t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := Git(ctx, repo, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	git("init", "-q", "-b", "main")
	git("config", "user.email", "test@example.com")
	git("config", "user.name", "test")
	git("config", "core.autocrlf", "false")
	write(t, repo, "a.txt", "a\n")
	git("add", ".")
	git("commit", "-q", "-m", "one")
	git("checkout", "-q", "-b", "work")
	write(t, repo, "work.txt", "done\n")
	write(t, repo, "a.txt", "a\nchanged by the run\n")
	git("add", ".")
	git("commit", "-q", "-m", "the run's work")
	work = git("rev-parse", "HEAD")
	git("checkout", "-q", "main")
	return repo, work
}

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestApplyFastForwards(t *testing.T) {
	ctx := context.Background()
	repo, work := applyRepo(t)
	got, err := Apply(ctx, repo, work, "Merge the run")
	if err != nil {
		t.Fatal(err)
	}
	if !got.FastForward || got.Branch != "main" || got.To != work || got.Already {
		t.Fatalf("applied: %+v", got)
	}
	if read(t, repo, "work.txt") != "done\n" {
		t.Fatal("the work is not in the folder")
	}
	// Applying again changes nothing.
	again, err := Apply(ctx, repo, work, "Merge the run")
	if err != nil || !again.Already || again.To != work {
		t.Fatalf("again: %+v %v", again, err)
	}
	if branch, ok := Contains(ctx, repo, work); !ok || branch != "main" {
		t.Fatalf("Contains = %q %v", branch, ok)
	}
}

// When the branch moved on since the run started, the work is merged in
// with a merge commit, and the operator's own commits stay.
func TestApplyMergesWhenTheBranchMoved(t *testing.T) {
	ctx := context.Background()
	repo, work := applyRepo(t)
	write(t, repo, "mine.txt", "operator's change\n")
	if _, err := Git(ctx, repo, "add", "mine.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := Git(ctx, repo, "commit", "-q", "-m", "mine"); err != nil {
		t.Fatal(err)
	}
	got, err := Apply(ctx, repo, work, "Merge crew run r-1: the goal")
	if err != nil {
		t.Fatal(err)
	}
	if got.FastForward || got.To == work {
		t.Fatalf("expected a merge commit: %+v", got)
	}
	if read(t, repo, "work.txt") != "done\n" || read(t, repo, "mine.txt") != "operator's change\n" {
		t.Fatal("both the work and the operator's commit should be in the folder")
	}
	msg, _ := Git(ctx, repo, "log", "-1", "--format=%s%n%an <%ae>")
	if !strings.Contains(msg, "Merge crew run r-1: the goal") || !strings.Contains(msg, "crew <crew@localhost>") {
		t.Fatalf("merge commit: %q", msg)
	}
}

// Uncommitted changes to a file the work changes stop the merge; nothing in
// the folder changes.
func TestApplyStopsForLocalChanges(t *testing.T) {
	ctx := context.Background()
	repo, work := applyRepo(t)
	write(t, repo, "a.txt", "a\nedited, not committed\n")
	_, err := Apply(ctx, repo, work, "Merge the run")
	var ae *ApplyError
	if !errors.As(err, &ae) || ae.Reason != ApplyLocalChanges {
		t.Fatalf("err = %v", err)
	}
	if !slices.Contains(ae.Files, "a.txt") {
		t.Fatalf("files: %v", ae.Files)
	}
	if read(t, repo, "a.txt") != "a\nedited, not committed\n" {
		t.Fatal("the operator's edit was touched")
	}
	if _, err := os.Stat(filepath.Join(repo, "work.txt")); err == nil {
		t.Fatal("the work landed anyway")
	}
	// Uncommitted changes elsewhere do not stand in the way.
	if _, err := Git(ctx, repo, "checkout", "--", "a.txt"); err != nil {
		t.Fatal(err)
	}
	write(t, repo, "notes.txt", "scratch\n")
	if _, err := Apply(ctx, repo, work, "Merge the run"); err != nil {
		t.Fatalf("unrelated untracked file: %v", err)
	}
}

// A conflict is aborted, so the folder is left as it was.
func TestApplyAbortsAConflict(t *testing.T) {
	ctx := context.Background()
	repo, work := applyRepo(t)
	write(t, repo, "a.txt", "a\nthe operator's line\n")
	if _, err := Git(ctx, repo, "commit", "-q", "-am", "mine"); err != nil {
		t.Fatal(err)
	}
	before, _ := Git(ctx, repo, "rev-parse", "HEAD")
	_, err := Apply(ctx, repo, work, "Merge the run")
	var ae *ApplyError
	if !errors.As(err, &ae) || ae.Reason != ApplyConflict || !slices.Contains(ae.Files, "a.txt") {
		t.Fatalf("err = %v", err)
	}
	after, _ := Git(ctx, repo, "rev-parse", "HEAD")
	status, _ := Git(ctx, repo, "status", "--porcelain")
	if after != before || status != "" || inProgress(ctx, repo) != "" {
		t.Fatalf("the folder was left changed: head %s→%s, status %q", before, after, status)
	}
}

func TestApplyNeedsABranch(t *testing.T) {
	ctx := context.Background()
	repo, work := applyRepo(t)
	if _, err := Git(ctx, repo, "checkout", "-q", "--detach"); err != nil {
		t.Fatal(err)
	}
	_, err := Apply(ctx, repo, work, "Merge the run")
	var ae *ApplyError
	if !errors.As(err, &ae) || ae.Reason != ApplyDetached {
		t.Fatalf("err = %v", err)
	}
}

func TestListedFiles(t *testing.T) {
	msg := "git merge: exit status 1\nerror: Your local changes to the following files would be overwritten by merge:\n\ta.txt\n\tdir/b.txt\nPlease commit your changes or stash them before you merge.\nAborting"
	if got := listedFiles(msg); !slices.Equal(got, []string{"a.txt", "dir/b.txt"}) {
		t.Fatalf("listedFiles = %v", got)
	}
}
