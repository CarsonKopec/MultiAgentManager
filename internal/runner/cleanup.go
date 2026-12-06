package runner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"crew/internal/model"
	"crew/internal/store"
	"crew/internal/workspace"
)

// Deliverable is a reviewed report or answer: a run's written result.
type Deliverable struct {
	*model.Artifact
	Task  *model.Task `json:"-"`
	Kind  string      `json:"deliverable"` // report or answer
	Label string      `json:"label"`       // how review left it
}

// Deliverables returns the reports and answers accepted by review, in task
// order. An answer whose reviewers added notes is the annotated copy.
func Deliverables(st *store.Store, runID string) []Deliverable {
	tasks, _ := st.ListTasks(runID)
	arts, _ := st.ListArtifacts(runID)
	var out []Deliverable
	for _, t := range tasks {
		if t.Kind != model.KindImplement || t.ReviewedCommit == "" {
			continue
		}
		var last *model.Artifact
		for _, a := range arts {
			if a.Kind == "report" && a.Revision == t.ReviewedCommit {
				last = a
			}
		}
		if last == nil {
			continue
		}
		d := Deliverable{Artifact: last, Task: t, Kind: "report", Label: "approved"}
		if strings.HasPrefix(t.Title, "Answer: ") {
			d.Kind = "answer"
			if strings.Contains(t.StateReason, "notes") {
				d.Label = "reviewed once, with reviewer notes"
			}
		}
		out = append(out, d)
	}
	return out
}

// RemoveOptions say what removing a run keeps.
type RemoveOptions struct {
	// Unfinished allows removing a run that has not finished. A run a
	// runner is serving is never removed.
	Unfinished bool
	// DeleteBranch deletes the run's branch even when it has commits that
	// are not merged or pushed.
	DeleteBranch bool
	// ReportsDir keeps copies of the run's reviewed reports and answers
	// there; "" keeps none.
	ReportsDir string
	// DryRun reports what would be removed without removing it.
	DryRun bool
}

// Removed describes a removed run.
type Removed struct {
	Run        *model.Run `json:"run"`
	Reports    []string   `json:"reports,omitempty"`     // kept copies
	KeptBranch string     `json:"kept_branch,omitempty"` // why the branch stayed
	Bytes      int64      `json:"bytes"`                 // the run directory's size
}

// ErrRunnerServing refuses to remove a run its runner is serving.
var ErrRunnerServing = errors.New("a runner is serving the run; cancel it first")

// RemoveRun deletes a run: its worktree, snapshot and review checkouts, its
// directory (logs, artifacts, documents) and its records. Its branch goes
// too unless it holds commits that are not merged or pushed. Reviewed
// reports and answers are copied to opt.ReportsDir first.
func RemoveRun(ctx context.Context, st *store.Store, home string, run *model.Run, opt RemoveOptions) (*Removed, error) {
	if _, ok := Alive(home, run.ID); ok {
		return nil, ErrRunnerServing
	}
	if !run.Status.Terminal() {
		if run.RunnerBeat != nil && time.Since(*run.RunnerBeat) < model.StaleBeat {
			return nil, ErrRunnerServing
		}
		if !opt.Unfinished {
			return nil, fmt.Errorf("run %s is %s; cancel it first, or remove it anyway with --force", run.ID, run.Status)
		}
	}
	dir := RunDir(home, run.ID)
	out := &Removed{Run: run, Bytes: dirSize(dir)}
	ws := workspace.New(run.RepoPath, dir, run.Branch, run.WorktreePath, run.BaseCommit)
	keep := ""
	if run.Branch != "" && !opt.DeleteBranch {
		keep = ws.UnsavedWork(ctx)
	}
	out.KeptBranch = keep
	if opt.ReportsDir != "" {
		for i, d := range Deliverables(st, run.ID) {
			name := run.ID + ".md"
			if i > 0 {
				name = fmt.Sprintf("%s-%d.md", run.ID, d.Task.Seq)
			}
			path := filepath.Join(opt.ReportsDir, name)
			out.Reports = append(out.Reports, path)
			if opt.DryRun {
				continue
			}
			b, err := os.ReadFile(d.Path)
			if err != nil {
				return nil, fmt.Errorf("keep the %s of %s: %w", d.Kind, run.ID, err)
			}
			if err := os.MkdirAll(opt.ReportsDir, 0o755); err != nil {
				return nil, err
			}
			if opt.ReportsDir == ReportsDir(home) {
				ignoreReports(home)
			}
			head := fmt.Sprintf("<!-- crew %s for run %s (%s), task #%d -->\n\n", d.Kind, run.ID, d.Label, d.Task.Seq)
			if err := os.WriteFile(path, append([]byte(head), b...), 0o644); err != nil {
				return nil, err
			}
		}
	}
	if opt.DryRun {
		return out, nil
	}
	if err := ws.Destroy(ctx); err != nil {
		return nil, fmt.Errorf("remove the checkouts of %s: %w", run.ID, err)
	}
	// Parts built in parallel have branches of their own.
	if run.Branch != "" {
		if parts := ws.DeletePartBranches(ctx, opt.DeleteBranch); len(parts) > 0 {
			note := "part branches with unmerged work kept: " + strings.Join(parts, ", ")
			if out.KeptBranch != "" {
				note = out.KeptBranch + "; " + note
			}
			out.KeptBranch = note
		}
	}
	if run.Branch != "" && keep == "" {
		if err := ws.DeleteBranch(ctx); err != nil {
			out.KeptBranch = err.Error()
		}
	}
	if err := st.DeleteRun(run.ID); err != nil {
		return nil, err
	}
	return out, nil
}

// ReportsDir is where removing runs keeps their reports: the state
// directory's reports folder, kept out of Git with the rest of the state.
func ReportsDir(home string) string { return filepath.Join(home, "reports") }

// ignoreReports adds the reports folder to a state directory's .gitignore
// written by an earlier crew.
func ignoreReports(home string) {
	ignore := filepath.Join(home, ".gitignore")
	if b, err := os.ReadFile(ignore); err == nil && strings.Contains(string(b), "crew.db") && !strings.Contains(string(b), "reports/") {
		_ = os.WriteFile(ignore, append([]byte(strings.TrimRight(string(b), "\r\n")+"\n"), "reports/\n"...), 0o644)
	}
}

func dirSize(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}
