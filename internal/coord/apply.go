package coord

// Applying a run's approved work to the operator's repository: the agents
// work in the run's own copy, and once the work is approved crew merges it
// into the branch checked out in the operator's folder (workflow.apply:
// auto), or when they press Apply.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"crew/internal/config"
	"crew/internal/ids"
	"crew/internal/model"
	"crew/internal/store"
	"crew/internal/workspace"
)

// Apply states.
const (
	ApplyReady   = "ready"   // approved work the repository does not have yet
	ApplyApplied = "applied" // the branch checked out in the repository has it
	ApplyFailed  = "failed"  // the last attempt changed nothing; Reason says why
)

// ApplyState describes a finished run's approved work and whether it is in
// the operator's repository.
type ApplyState struct {
	State  string `json:"state"`
	Commit string `json:"commit"`
	Repo   string `json:"repo"`
	// Branch is the branch the work went into, or would go into (the one
	// checked out now).
	Branch      string     `json:"branch,omitempty"`
	FastForward bool       `json:"fast_forward,omitempty"`
	Reason      string     `json:"reason,omitempty"` // workspace.Apply* when failed
	Message     string     `json:"message,omitempty"`
	Files       []string   `json:"files,omitempty"`
	Actor       string     `json:"actor,omitempty"`
	At          *time.Time `json:"at,omitempty"`
}

// ErrNothingToApply: the run has no approved change to files.
var ErrNothingToApply = errors.New("the run has no approved changes to apply")

// applyRecord is an apply attempt's outcome, kept as an external action's
// result.
type applyRecord struct {
	Commit      string   `json:"commit"`
	Branch      string   `json:"branch,omitempty"`
	From        string   `json:"from,omitempty"`
	To          string   `json:"to,omitempty"`
	FastForward bool     `json:"fast_forward,omitempty"`
	Already     bool     `json:"already,omitempty"`
	Reason      string   `json:"reason,omitempty"`
	Message     string   `json:"message,omitempty"`
	Files       []string `json:"files,omitempty"`
	Actor       string   `json:"actor"`
}

// approvedCommit is the run's approved work: the reviewed commit of the
// last implementation task that completed.
func approvedCommit(tasks []*model.Task) string {
	if t := lastCompleted(tasks); t != nil {
		return t.ReviewedCommit
	}
	return ""
}

// lastCompleted is the implementation task that completed last. Each one
// builds on those before it: in order in one worktree, or (parallel parts)
// merged into the run branch one after another, where ReviewedCommit is
// the run branch with the part merged in.
func lastCompleted(tasks []*model.Task) *model.Task {
	var last *model.Task
	for _, t := range tasks {
		if t.Kind != model.KindImplement || t.State != model.TaskCompleted || t.ReviewedCommit == "" {
			continue
		}
		if last == nil || !t.UpdatedAt.Before(last.UpdatedAt) {
			last = t
		}
	}
	return last
}

// changesFiles reports whether commit's files differ from base's. A report
// is an empty commit, so it has nothing to apply.
func changesFiles(ctx context.Context, repo, base, commit string) bool {
	a, err1 := workspace.Git(ctx, repo, "rev-parse", "--verify", "-q", commit+"^{tree}")
	b, err2 := workspace.Git(ctx, repo, "rev-parse", "--verify", "-q", base+"^{tree}")
	return err1 == nil && err2 == nil && a != b
}

// ApplyToRepo merges the run's approved work into the branch checked out
// in the operator's repository and records the outcome. It returns
// ErrNothingToApply when there is no approved change, and the state with a
// *workspace.ApplyError when git refused.
func (c *Coordinator) ApplyToRepo(ctx context.Context, actor string) (*ApplyState, error) {
	c.applyMu.Lock()
	defer c.applyMu.Unlock()
	// The runner stays up until the merge is done.
	defer c.trackOp(ids.New("apply"), func() {})()
	tasks, err := c.St.ListTasks(c.RunID)
	if err != nil {
		return nil, err
	}
	commit := approvedCommit(tasks)
	if commit == "" || !changesFiles(ctx, c.Repo, c.Base, commit) {
		return nil, ErrNothingToApply
	}
	run, err := c.St.GetRun(c.RunID)
	if err != nil {
		return nil, err
	}
	msg := fmt.Sprintf("Merge crew run %s: %s", c.RunID, firstLine(run.Goal, 72))
	req, _ := json.Marshal(map[string]any{"commit": commit, "repo": c.Repo, "actor": actor})
	x, err := c.St.UpsertExternal(&model.ExternalAction{ID: ids.New("ext"), RunID: c.RunID, Kind: "apply",
		IdempotencyKey: ids.Hash(c.RunID, "apply", commit, ids.New("try")), Status: "in_progress", Request: req})
	if err != nil {
		return nil, err
	}
	rec := applyRecord{Commit: commit, Actor: actor}
	applied, aerr := workspace.Apply(ctx, c.Repo, commit, msg)
	status, summary, typ := "succeeded", "", model.EvApplied
	if aerr != nil {
		status, typ = "failed", model.EvApplyFailed
		rec.Message = aerr.Error()
		var ae *workspace.ApplyError
		if errors.As(aerr, &ae) {
			rec.Reason, rec.Message, rec.Files = ae.Reason, ae.Msg, ae.Files
		}
		summary = "the approved work was not applied to " + c.Repo + ": " + aerr.Error()
	} else {
		rec.Branch, rec.From, rec.To, rec.FastForward, rec.Already = applied.Branch, applied.From, applied.To, applied.FastForward, applied.Already
		how := "merged"
		switch {
		case applied.Already:
			how = "already had it"
		case applied.FastForward:
			how = "fast-forwarded"
		}
		summary = fmt.Sprintf("approved work %s applied to %s in %s (%s)", short(commit), applied.Branch, c.Repo, how)
	}
	b, _ := json.Marshal(rec)
	if err := c.Update(func(t *Txn) error {
		if err := t.SetExternalStatus(x.ID, status, string(b)); err != nil {
			return err
		}
		t.Emit(typ, "", "", actor, summary, rec)
		return nil
	}); err != nil && aerr == nil {
		return nil, err
	}
	now := time.Now().UTC()
	st := &ApplyState{State: ApplyApplied, Commit: commit, Repo: c.Repo, Branch: rec.Branch, FastForward: rec.FastForward,
		Actor: actor, At: &now}
	if aerr != nil {
		st.State, st.Reason, st.Message, st.Files = ApplyFailed, rec.Reason, rec.Message, rec.Files
		st.Branch, _ = workspace.Contains(ctx, c.Repo, commit)
	}
	return st, aerr
}

// autoApply applies a completed run's work when workflow.apply is auto.
// Failure is recorded and shown on the run; it does not change the run.
func (c *Coordinator) autoApply() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	_, _ = c.ApplyToRepo(ctx, "coordinator")
}

// applyOnFinish schedules auto-apply for a run that just completed.
func (t *Txn) applyOnFinish(st model.RunStatus) {
	if st == model.RunCompleted && t.c.Cfg.Workflow.Apply == config.ApplyAuto {
		t.After(t.c.autoApply)
	}
}

// LatestApply describes a finished run's approved work and whether the
// operator's repository has it; nil while the run is going, or when it
// changed no files.
func LatestApply(q *store.Q, run *model.Run, tasks []*model.Task) *ApplyState {
	// A session's work can be applied between requests.
	finished := run.Status.Terminal() || (run.IsSession() && inFlight(tasks) == nil)
	if !finished || run.RepoPath == "" {
		return nil
	}
	if _, err := os.Stat(run.RepoPath); err != nil {
		return nil
	}
	commit := approvedCommit(tasks)
	if commit == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if !changesFiles(ctx, run.RepoPath, run.BaseCommit, commit) {
		return nil
	}
	st := &ApplyState{State: ApplyReady, Commit: commit, Repo: run.RepoPath}
	var last *model.ExternalAction
	var rec applyRecord
	ext, _ := q.ListExternal(run.ID)
	for i := len(ext) - 1; i >= 0; i-- {
		if ext[i].Kind != "apply" {
			continue
		}
		var r applyRecord
		if json.Unmarshal([]byte(ext[i].Result), &r) == nil && r.Commit == commit {
			last, rec = ext[i], r
			break
		}
	}
	if last != nil {
		at := last.UpdatedAt
		st.Actor, st.At = rec.Actor, &at
	}
	// Applied by crew, and that branch still has it.
	if last != nil && last.Status == "succeeded" && rec.Branch != "" {
		if _, err := workspace.Git(ctx, run.RepoPath, "merge-base", "--is-ancestor", commit, "refs/heads/"+rec.Branch); err == nil {
			st.State, st.Branch, st.FastForward = ApplyApplied, rec.Branch, rec.FastForward
			return st
		}
	}
	branch, has := workspace.Contains(ctx, run.RepoPath, commit)
	st.Branch = branch
	if has {
		// Merged by hand, or after a failed attempt.
		st.State, st.Actor = ApplyApplied, ""
		return st
	}
	if last != nil && last.Status == "failed" {
		st.State, st.Reason, st.Message, st.Files = ApplyFailed, rec.Reason, rec.Message, rec.Files
	}
	return st
}

// ApplyMessage is a one-line description of an apply attempt for people.
func ApplyMessage(st *ApplyState, err error) string {
	if errors.Is(err, ErrNothingToApply) {
		return "Nothing to apply: the run made no approved change to files."
	}
	if err != nil {
		if m := err.Error(); strings.HasPrefix(m, "Not applied: ") || strings.HasPrefix(m, "Nothing to apply: ") {
			return m // described by the runner
		}
		return "Not applied: " + err.Error()
	}
	if st == nil {
		return ""
	}
	where := st.Repo
	if st.Branch != "" {
		where = st.Branch + " in " + st.Repo
	}
	if st.FastForward {
		return fmt.Sprintf("Applied %s to %s (fast-forward).", short(st.Commit), where)
	}
	return fmt.Sprintf("Applied %s to %s.", short(st.Commit), strings.TrimSpace(where))
}
