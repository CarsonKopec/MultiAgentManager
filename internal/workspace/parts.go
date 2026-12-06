package workspace

// Parallel developers: each implementation task (a part of the plan) gets
// its own branch and worktree, cut from the run branch, so developers never
// edit the same copy. An approved part is merged into the run branch; one
// that conflicts gets the run branch merged into its copy, with conflict
// markers for its developer to resolve.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Part returns the manager for implementation task seq's own copy: branch
// <run branch>-t<seq>, worktree <run dir>/tasks/t<seq>. Nothing is created;
// see Ensure.
func (m *Manager) Part(seq int) *Manager {
	return &Manager{Repo: m.Repo, RunDir: m.RunDir, Branch: fmt.Sprintf("%s-t%d", m.Branch, seq),
		Worktree: filepath.Join(m.RunDir, "tasks", fmt.Sprintf("t%d", seq)), Base: m.Base}
}

// Ensure creates the copy on its branch, cut from commit from, unless it
// exists. A branch left by an earlier worktree is checked out again.
func (m *Manager) Ensure(ctx context.Context, from string) error {
	if _, err := os.Stat(m.Worktree); err == nil {
		if head, err := Git(ctx, m.Worktree, "rev-parse", "HEAD"); err == nil && head != "" {
			return nil
		}
		m.forget(ctx, m.Worktree)
	}
	if err := os.MkdirAll(filepath.Dir(m.Worktree), 0o700); err != nil {
		return err
	}
	if _, err := Git(ctx, m.Repo, "rev-parse", "--verify", "-q", "refs/heads/"+m.Branch); err == nil {
		_, err := Git(ctx, m.Repo, "worktree", "add", m.Worktree, m.Branch)
		return err
	}
	_, err := Git(ctx, m.Repo, "worktree", "add", "-b", m.Branch, m.Worktree, from)
	return err
}

// Merged describes a part merged into the run branch.
type Merged struct {
	Commit      string // the run branch after the merge
	FastForward bool
}

// MergeIn merges commit into this worktree's branch (the run branch): a
// fast-forward when the branch has not moved, otherwise a merge commit. A
// conflict is aborted, leaving the worktree as it was, and returned as an
// *ApplyError with Reason ApplyConflict. A merge left half-done by a crash
// is aborted first; nothing else writes to the run worktree in parallel
// mode.
func (m *Manager) MergeIn(ctx context.Context, commit, message string) (*Merged, error) {
	if _, err := Git(ctx, m.Worktree, "rev-parse", "-q", "--verify", "MERGE_HEAD"); err == nil {
		_, _ = Git(ctx, m.Worktree, "merge", "--abort")
	}
	if _, err := Git(ctx, m.Worktree, "merge-base", "--is-ancestor", commit, "HEAD"); err == nil {
		head, err := m.Head(ctx)
		return &Merged{Commit: head}, err
	}
	_, ancestorErr := Git(ctx, m.Worktree, "merge-base", "--is-ancestor", "HEAD", commit)
	if _, err := Git(ctx, m.Worktree, identity("crew", "merge", "--no-verify", "--no-edit", "--ff", "-m", message, commit)...); err != nil {
		if files := unmerged(ctx, m.Worktree); len(files) > 0 {
			_, _ = Git(ctx, m.Worktree, "merge", "--abort")
			return nil, &ApplyError{Reason: ApplyConflict, Files: files, Msg: "the part conflicts with work merged into the run branch since it started"}
		}
		return nil, err
	}
	head, err := m.Head(ctx)
	if err != nil {
		return nil, err
	}
	return &Merged{Commit: head, FastForward: ancestorErr == nil}, nil
}

// MergeFrom merges rev (the run branch) into this worktree, leaving any
// conflicts in the files, with markers, for the developer to resolve; their
// next candidate commit concludes the merge. It returns the conflicted
// files: none when the merge went through on its own.
func (m *Manager) MergeFrom(ctx context.Context, rev, message string) ([]string, error) {
	_, err := Git(ctx, m.Worktree, identity("crew", "merge", "--no-verify", "--no-edit", "--no-ff", "-m", message, rev)...)
	if err == nil {
		return nil, nil
	}
	if files := unmerged(ctx, m.Worktree); len(files) > 0 {
		return files, nil
	}
	return nil, err
}

// Merging reports whether a merge is waiting to be concluded in the
// worktree (conflicts being resolved).
func (m *Manager) Merging(ctx context.Context) bool {
	_, err := Git(ctx, m.Worktree, "rev-parse", "-q", "--verify", "MERGE_HEAD")
	return err == nil
}

// ForkPoint is where commit's history meets the run branch: the base a
// part's changes are measured from.
func (m *Manager) ForkPoint(ctx context.Context, runBranch, commit string) string {
	fp, err := Git(ctx, m.Repo, "merge-base", "refs/heads/"+runBranch, commit)
	if err != nil {
		return m.Base
	}
	return fp
}

// PartBranches lists the branches of the run's parts (<run branch>-t<N>).
func PartBranches(ctx context.Context, repo, runBranch string) []string {
	out, err := Git(ctx, repo, "for-each-ref", "--format=%(refname:short)", "refs/heads/"+runBranch+"-t*")
	if err != nil {
		return nil
	}
	var names []string
	for _, n := range nonEmptyLines(out) {
		if strings.HasPrefix(n, runBranch+"-t") {
			names = append(names, n)
		}
	}
	return names
}

// identity prefixes git args with crew's committer identity, no signing and
// no repository hooks.
func identity(who string, args ...string) []string {
	return append([]string{"-c", "user.name=" + who, "-c", "user.email=crew@localhost", "-c", "commit.gpgsign=false",
		"-c", "core.hooksPath=" + os.DevNull}, args...)
}

// DeletePartBranches deletes the branches of the run's parts whose commits
// are in the run branch or the repository's checked-out branch, or every
// one with force. It returns the ones kept (unmerged work of a part that
// never completed). Call it while the run branch still exists.
func (m *Manager) DeletePartBranches(ctx context.Context, force bool) (kept []string) {
	for _, b := range PartBranches(ctx, m.Repo, m.Branch) {
		if !force {
			_, inRun := Git(ctx, m.Repo, "merge-base", "--is-ancestor", "refs/heads/"+b, "refs/heads/"+m.Branch)
			_, inHead := Git(ctx, m.Repo, "merge-base", "--is-ancestor", "refs/heads/"+b, "HEAD")
			if inRun != nil && inHead != nil {
				kept = append(kept, b)
				continue
			}
		}
		if _, err := Git(ctx, m.Repo, "branch", "-D", b); err != nil {
			kept = append(kept, b)
		}
	}
	return kept
}
