// Package workspace manages the Git worktree, branch, candidate commits and
// isolated checkouts used by a run.
package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"crew/internal/execm"
)

// ErrNoChanges is returned when a candidate commit would be empty.
var ErrNoChanges = errors.New("no changes to commit")

// Git runs git in dir and returns trimmed stdout. Stderr is included in the
// error.
func Git(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.quotepath=off"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0")
	execm.Background(cmd)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return strings.TrimRight(out.String(), "\n"), fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
	}
	return strings.TrimRight(out.String(), "\r\n"), nil
}

// Manager operates on one run's workspace.
type Manager struct {
	Repo     string // repository top level (the operator's checkout, never modified)
	RunDir   string
	Branch   string
	Worktree string
	Base     string
}

// Prepared describes a newly created run workspace.
type Prepared struct {
	Repo, Base, Branch, Worktree string
	Warnings                     []string
}

// Prepare creates a dedicated branch and worktree for a run from a recorded
// base commit. It never touches the operator's working directory.
func Prepare(ctx context.Context, repo, runID, runDir, baseRef string) (*Prepared, error) {
	top, err := Git(ctx, repo, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("%s is not a git repository: %w", repo, err)
	}
	top = filepath.Clean(top)
	if baseRef == "" {
		baseRef = "HEAD"
	}
	base, err := Git(ctx, top, "rev-parse", "--verify", baseRef+"^{commit}")
	if err != nil {
		return nil, fmt.Errorf("cannot resolve base %q (does the repository have a commit?): %w", baseRef, err)
	}
	p := &Prepared{Repo: top, Base: base, Branch: "crew/" + runID, Worktree: filepath.Join(runDir, "worktree")}
	if st, _ := Git(ctx, top, "status", "--porcelain"); strings.TrimSpace(st) != "" {
		p.Warnings = append(p.Warnings, "the repository has uncommitted changes; they stay in your working directory and are not part of the run base "+base[:10])
	}
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return nil, err
	}
	if _, err := os.Stat(p.Worktree); err == nil {
		// Recovering a run whose worktree already exists.
		if head, err := Git(ctx, p.Worktree, "rev-parse", "HEAD"); err == nil && head != "" {
			return p, nil
		}
	}
	if _, err := Git(ctx, top, "worktree", "add", "-b", p.Branch, p.Worktree, base); err != nil {
		return nil, err
	}
	return p, nil
}

// New returns a manager for an existing run workspace.
func New(repo, runDir, branch, worktree, base string) *Manager {
	return &Manager{Repo: repo, RunDir: runDir, Branch: branch, Worktree: worktree, Base: base}
}

// Head returns the worktree HEAD commit.
func (m *Manager) Head(ctx context.Context) (string, error) {
	return Git(ctx, m.Worktree, "rev-parse", "HEAD")
}

// Status returns `git status --porcelain` for the worktree.
func (m *Manager) Status(ctx context.Context) (string, error) {
	return Git(ctx, m.Worktree, "status", "--porcelain", "--untracked-files=all")
}

// Dirty reports whether the worktree has uncommitted changes.
func (m *Manager) Dirty(ctx context.Context) (bool, string) {
	st, err := m.Status(ctx)
	if err != nil {
		return true, err.Error()
	}
	return strings.TrimSpace(st) != "", st
}

// CommitCandidate stages everything in the worktree and records a candidate
// commit. Repository hooks are not executed on the host.
func (m *Manager) CommitCandidate(ctx context.Context, message, author string) (string, error) {
	if _, err := Git(ctx, m.Worktree, "add", "-A"); err != nil {
		return "", err
	}
	// A merge being concluded (resolved conflicts) is a commit even when
	// the result matches HEAD.
	if _, err := Git(ctx, m.Worktree, "diff", "--cached", "--quiet"); err == nil && !m.Merging(ctx) {
		return "", ErrNoChanges
	}
	name := "crew " + author
	if _, err := Git(ctx, m.Worktree, "-c", "user.name="+name, "-c", "user.email=crew@localhost",
		"-c", "commit.gpgsign=false", "commit", "--no-verify", "-q", "-m", message); err != nil {
		return "", err
	}
	return m.Head(ctx)
}

// CommitEmpty records an empty candidate commit. A report deliverable is bound
// to one so reviews and approvals stay tied to an exact revision.
func (m *Manager) CommitEmpty(ctx context.Context, message, author string) (string, error) {
	name := "crew " + author
	if _, err := Git(ctx, m.Worktree, "-c", "user.name="+name, "-c", "user.email=crew@localhost",
		"-c", "commit.gpgsign=false", "commit", "--allow-empty", "--no-verify", "-q", "-m", message); err != nil {
		return "", err
	}
	return m.Head(ctx)
}

// Checkout creates (or reuses) a detached, isolated checkout of commit under
// the run directory.
func (m *Manager) Checkout(ctx context.Context, name, commit string) (string, error) {
	path := filepath.Join(m.RunDir, name)
	if _, err := os.Stat(path); err == nil {
		if head, err := Git(ctx, path, "rev-parse", "HEAD"); err == nil && head == commit {
			if st, _ := Git(ctx, path, "status", "--porcelain"); strings.TrimSpace(st) == "" {
				return path, nil
			}
		}
		m.Remove(ctx, path)
	}
	if _, err := Git(ctx, m.Repo, "worktree", "add", "--detach", "-f", path, commit); err != nil {
		// A git that crashed or was killed mid-add leaves a half-registered
		// worktree (locked, empty commondir) that fails every later add.
		// Clear it and try once more.
		if !m.forget(ctx, path) {
			return "", err
		}
		if _, err := Git(ctx, m.Repo, "worktree", "add", "--detach", "-f", path, commit); err != nil {
			return "", err
		}
	}
	return path, nil
}

// forget removes path and the repository's worktree registration for it,
// even a broken or locked one. It reports whether anything was removed.
func (m *Manager) forget(ctx context.Context, path string) bool {
	removed := false
	if _, err := os.Stat(path); err == nil {
		removed = os.RemoveAll(path) == nil
	}
	common, err := Git(ctx, m.Repo, "rev-parse", "--git-common-dir")
	if err != nil {
		return removed
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(m.Repo, common)
	}
	want := filepath.Clean(filepath.Join(path, ".git"))
	entries, _ := os.ReadDir(filepath.Join(common, "worktrees"))
	for _, e := range entries {
		admin := filepath.Join(common, "worktrees", e.Name())
		b, err := os.ReadFile(filepath.Join(admin, "gitdir"))
		if err != nil {
			continue
		}
		got := filepath.Clean(filepath.FromSlash(strings.TrimSpace(string(b))))
		if got == want || (runtime.GOOS == "windows" && strings.EqualFold(got, want)) {
			if os.RemoveAll(admin) == nil {
				removed = true
			}
		}
	}
	_, _ = Git(ctx, m.Repo, "worktree", "prune")
	return removed
}

// Destroy removes every checkout the run made (its worktree, snapshot and
// review checkouts) and then the run directory. Only worktrees registered
// under the run directory are touched; the run's branch is kept.
func (m *Manager) Destroy(ctx context.Context) error {
	if out, err := Git(ctx, m.Repo, "worktree", "list", "--porcelain"); err == nil {
		for _, line := range strings.Split(out, "\n") {
			p, ok := strings.CutPrefix(strings.TrimSpace(line), "worktree ")
			if !ok {
				continue
			}
			p = filepath.Clean(filepath.FromSlash(p))
			if !inside(m.RunDir, p) {
				continue
			}
			m.Remove(ctx, p)
			if _, err := os.Stat(p); err == nil {
				m.forget(ctx, p)
			}
		}
	}
	if err := os.RemoveAll(m.RunDir); err != nil {
		return err
	}
	_, _ = Git(ctx, m.Repo, "worktree", "prune")
	return nil
}

// inside reports whether p is inside dir (not dir itself), ignoring case
// on Windows.
func inside(dir, p string) bool {
	if runtime.GOOS == "windows" {
		dir, p = strings.ToLower(dir), strings.ToLower(p)
	}
	rel, err := filepath.Rel(filepath.Clean(dir), p)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// UnsavedWork says why deleting the run's branch would lose work: it has
// commits that change files and are neither merged into the repository's
// checked-out branch nor on a remote. It returns "" when deleting the
// branch loses nothing (or there is no branch).
func (m *Manager) UnsavedWork(ctx context.Context) string {
	tip, err := Git(ctx, m.Repo, "rev-parse", "--verify", "-q", "refs/heads/"+m.Branch)
	if err != nil || tip == "" {
		return ""
	}
	if m.Base != "" {
		if diff, err := Git(ctx, m.Repo, "diff", "--stat", m.Base, tip); err == nil && strings.TrimSpace(diff) == "" {
			return "" // only reports and answers: empty commits
		}
	}
	if _, err := Git(ctx, m.Repo, "merge-base", "--is-ancestor", tip, "HEAD"); err == nil {
		return ""
	}
	if r, err := Git(ctx, m.Repo, "branch", "-r", "--contains", tip); err == nil && strings.TrimSpace(r) != "" {
		return ""
	}
	if m.Base != "" {
		if n, err := Git(ctx, m.Repo, "rev-list", "--count", m.Base+".."+tip); err == nil {
			return fmt.Sprintf("%s has %s commit(s) that are not merged or pushed", m.Branch, n)
		}
	}
	return fmt.Sprintf("%s has commits that are not merged or pushed", m.Branch)
}

// DeleteBranch deletes the run's branch, if it still exists.
func (m *Manager) DeleteBranch(ctx context.Context) error {
	if _, err := Git(ctx, m.Repo, "rev-parse", "--verify", "-q", "refs/heads/"+m.Branch); err != nil {
		return nil
	}
	_, err := Git(ctx, m.Repo, "branch", "-D", m.Branch)
	return err
}

// Remove deletes an isolated checkout.
func (m *Manager) Remove(ctx context.Context, path string) {
	if _, err := Git(ctx, m.Repo, "worktree", "remove", "--force", path); err != nil {
		_ = os.RemoveAll(path)
		_, _ = Git(ctx, m.Repo, "worktree", "prune")
	}
}

// Diff returns the diff between two revisions.
func (m *Manager) Diff(ctx context.Context, from, to string) (string, error) {
	return Git(ctx, m.Worktree, "diff", "--no-color", "--stat", "--patch", from, to)
}

// WorkspaceDiff returns committed and uncommitted changes relative to base,
// including untracked files.
func (m *Manager) WorkspaceDiff(ctx context.Context) (string, error) {
	// Intent-to-add makes untracked files visible to diff without staging content.
	_, _ = Git(ctx, m.Worktree, "add", "-N", "--all")
	return Git(ctx, m.Worktree, "diff", "--no-color", "--stat", "--patch", m.Base)
}

// SafePath resolves rel inside root and rejects paths that escape it or
// touch Git metadata.
func SafePath(root, rel string) (string, error) {
	if rel == "" {
		rel = "."
	}
	if filepath.IsAbs(rel) || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, `\`) || filepath.VolumeName(rel) != "" {
		return "", fmt.Errorf("path %q must be relative to the workspace", rel)
	}
	clean := filepath.Clean(filepath.FromSlash(rel))
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes the workspace", rel)
	}
	parts := strings.Split(filepath.ToSlash(clean), "/")
	for _, p := range parts {
		if strings.EqualFold(p, ".git") {
			return "", fmt.Errorf("path %q refers to git metadata", rel)
		}
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	full := filepath.Join(rootAbs, clean)
	// Resolve symlinks on the deepest existing ancestor.
	probe := full
	for {
		if _, err := os.Lstat(probe); err == nil {
			break
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			break
		}
		probe = parent
	}
	if real, err := filepath.EvalSymlinks(probe); err == nil {
		rootReal, _ := filepath.EvalSymlinks(rootAbs)
		if rootReal == "" {
			rootReal = rootAbs
		}
		if !within(rootReal, real) {
			return "", fmt.Errorf("path %q resolves outside the workspace", rel)
		}
	}
	return full, nil
}

func within(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel))
}

// Within reports whether p is inside root (both absolute).
func Within(root, p string) bool {
	r, _ := filepath.Abs(root)
	a, _ := filepath.Abs(p)
	return within(r, a)
}

// RemoteURL returns the URL of a remote, or an error if it is missing.
func RemoteURL(ctx context.Context, repo, remote string) (string, error) {
	return Git(ctx, repo, "remote", "get-url", remote)
}
