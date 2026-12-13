package workspace

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// A git that crashes during "worktree add" leaves a locked registration with
// an empty commondir. Checkout must recover instead of failing every retry.
func TestCheckoutRecoversFromBrokenRegistration(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "test"},
		{"config", "core.autocrlf", "false"},
	} {
		if _, err := Git(ctx, repo, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Git(ctx, repo, "add", "."); err != nil {
		t.Fatal(err)
	}
	if _, err := Git(ctx, repo, "commit", "-q", "-m", "one"); err != nil {
		t.Fatal(err)
	}
	head, err := Git(ctx, repo, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	runDir := t.TempDir()
	path := filepath.Join(runDir, "snapshot")

	// What the crash left behind.
	admin := filepath.Join(repo, ".git", "worktrees", "snapshot")
	if err := os.MkdirAll(admin, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"gitdir":    filepath.ToSlash(filepath.Join(path, ".git")) + "\n",
		"locked":    "initializing",
		"commondir": "",
	} {
		if err := os.WriteFile(filepath.Join(admin, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Git(ctx, repo, "worktree", "add", "--detach", "-f", path, head); err == nil {
		t.Fatal("expected the broken registration to make a plain add fail")
	}

	m := New(repo, runDir, "", "", head)
	got, err := m.Checkout(ctx, "snapshot", head)
	if err != nil {
		t.Fatalf("Checkout: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(got, "a.txt")); err != nil || string(b) != "a\n" {
		t.Fatalf("checkout content: %q, %v", b, err)
	}
	// A second checkout of the same commit reuses it.
	if again, err := m.Checkout(ctx, "snapshot", head); err != nil || again != got {
		t.Fatalf("reuse: %q, %v", again, err)
	}
}
