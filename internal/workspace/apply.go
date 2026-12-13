package workspace

// Applying a run's work: crew merges the approved commit into the branch
// checked out in the operator's repository, so the files land in the folder
// they work in. The agents never write there; only this merge does.

import (
	"context"
	"fmt"
	"os"
	"strings"
)

// Applied describes work merged into the repository.
type Applied struct {
	Branch      string `json:"branch"`
	From        string `json:"from"` // the branch's commit before the merge
	To          string `json:"to"`   // and after
	FastForward bool   `json:"fast_forward"`
	// Already: the branch had the work (merged by hand, or applied before).
	Already bool `json:"already"`
}

// Reasons Apply refuses.
const (
	ApplyDetached     = "detached"      // no branch is checked out
	ApplyBusy         = "busy"          // a merge, rebase or cherry-pick is in progress
	ApplyLocalChanges = "local_changes" // uncommitted changes would be overwritten
	ApplyConflict     = "conflict"      // the work conflicts with the branch
)

// ApplyError says why Apply changed nothing, and which files are involved.
type ApplyError struct {
	Reason string
	Files  []string
	Msg    string
}

func (e *ApplyError) Error() string {
	if len(e.Files) == 0 {
		return e.Msg
	}
	files := e.Files
	more := ""
	if len(files) > 5 {
		files, more = files[:5], fmt.Sprintf(" and %d more", len(e.Files)-5)
	}
	return fmt.Sprintf("%s (%s%s)", e.Msg, strings.Join(files, ", "), more)
}

// Apply merges commit into the branch checked out in repo: a fast-forward
// when the branch has not moved since the run started, otherwise a merge
// commit. It changes nothing, and returns an *ApplyError, when no branch is
// checked out, a merge or rebase is in progress, uncommitted changes in the
// folder would be overwritten, or the work conflicts with the branch.
// Repository hooks do not run.
func Apply(ctx context.Context, repo, commit, message string) (*Applied, error) {
	branch, err := Git(ctx, repo, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil || branch == "" {
		return nil, &ApplyError{Reason: ApplyDetached, Msg: "the repository has no branch checked out (detached HEAD); check out the branch the work should go into, then apply"}
	}
	from, err := Git(ctx, repo, "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	if _, err := Git(ctx, repo, "merge-base", "--is-ancestor", commit, "HEAD"); err == nil {
		return &Applied{Branch: branch, From: from, To: from, Already: true}, nil
	}
	if op := inProgress(ctx, repo); op != "" {
		return nil, &ApplyError{Reason: ApplyBusy, Msg: fmt.Sprintf("a %s is in progress in the repository; finish or abort it, then apply", op)}
	}
	_, ancestorErr := Git(ctx, repo, "merge-base", "--is-ancestor", "HEAD", commit)
	ff := ancestorErr == nil
	_, err = Git(ctx, repo, "-c", "user.name=crew", "-c", "user.email=crew@localhost", "-c", "commit.gpgsign=false",
		"-c", "core.hooksPath="+os.DevNull, "merge", "--no-verify", "--no-edit", "--ff", "-m", message, commit)
	if err != nil {
		msg := err.Error()
		if strings.Contains(msg, "would be overwritten") {
			return nil, &ApplyError{Reason: ApplyLocalChanges, Files: listedFiles(msg),
				Msg: "files in the repository that are not committed would be overwritten; commit, stash or move them, then apply"}
		}
		if files := unmerged(ctx, repo); len(files) > 0 {
			_, _ = Git(ctx, repo, "merge", "--abort")
			return nil, &ApplyError{Reason: ApplyConflict, Files: files,
				Msg: fmt.Sprintf("the work conflicts with commits on %s since the run started; merge it by hand with git merge %s", branch, short(commit))}
		}
		return nil, err
	}
	to, err := Git(ctx, repo, "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	return &Applied{Branch: branch, From: from, To: to, FastForward: ff}, nil
}

// Contains reports whether the branch checked out in repo has commit.
func Contains(ctx context.Context, repo, commit string) (branch string, ok bool) {
	branch, _ = Git(ctx, repo, "symbolic-ref", "--quiet", "--short", "HEAD")
	_, err := Git(ctx, repo, "merge-base", "--is-ancestor", commit, "HEAD")
	return branch, err == nil
}

// inProgress names an unfinished merge, rebase, cherry-pick or revert.
func inProgress(ctx context.Context, repo string) string {
	for ref, op := range map[string]string{"MERGE_HEAD": "merge", "CHERRY_PICK_HEAD": "cherry-pick", "REVERT_HEAD": "revert"} {
		if _, err := Git(ctx, repo, "rev-parse", "-q", "--verify", ref); err == nil {
			return op
		}
	}
	for _, dir := range []string{"rebase-merge", "rebase-apply"} {
		if p, err := Git(ctx, repo, "rev-parse", "--path-format=absolute", "--git-path", dir); err == nil {
			if _, err := os.Stat(p); err == nil {
				return "rebase"
			}
		}
	}
	return ""
}

// unmerged lists files left in conflict.
func unmerged(ctx context.Context, repo string) []string {
	out, _ := Git(ctx, repo, "diff", "--name-only", "--diff-filter=U")
	return nonEmptyLines(out)
}

// listedFiles reads the indented file list git prints after "would be
// overwritten".
func listedFiles(msg string) []string {
	var files []string
	listing := false
	for _, line := range strings.Split(msg, "\n") {
		switch {
		case strings.Contains(line, "would be overwritten"):
			listing = true
		case listing && (strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "    ")):
			if f := strings.TrimSpace(line); f != "" {
				files = append(files, f)
			}
		default:
			listing = false
		}
	}
	return files
}

func nonEmptyLines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

func short(rev string) string {
	if len(rev) > 10 {
		return rev[:10]
	}
	return rev
}
