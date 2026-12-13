package runner

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"crew/internal/model"
)

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, _ := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	return strings.TrimSpace(string(out))
}

func (h *harness) remove(opt RemoveOptions) (*Removed, error) {
	run, err := h.st.GetRun(h.run.ID)
	if err != nil {
		h.t.Fatal(err)
	}
	return RemoveRun(context.Background(), h.st, h.home, run, opt)
}

// Removing a finished answer run deletes its checkouts, directory, branch
// and records, and keeps the reviewed answer.
func TestRemoveRunKeepsTheAnswer(t *testing.T) {
	h := start(t, mockTeam(t, "", map[string]string{"planner": "answer"}), "What does this repository do?")
	h.waitFor("run completion", 60*time.Second, func() bool { return h.status() == model.RunCompleted })
	h.stop()
	dir := RunDir(h.home, h.run.ID)
	reports := filepath.Join(h.home, "reports")

	dry, err := h.remove(RemoveOptions{ReportsDir: reports, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(dry.Reports) != 1 || dry.KeptBranch != "" {
		t.Fatalf("dry run: %+v", dry)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("a dry run removed the run directory: %v", err)
	}

	res, err := h.remove(RemoveOptions{ReportsDir: reports})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.GetRun(h.run.ID); err == nil {
		t.Error("the run's records are still there")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the run directory is still there: %v", err)
	}
	if wt := gitOut(t, h.repo, "worktree", "list"); strings.Contains(wt, h.run.ID) {
		t.Errorf("worktrees left behind:\n%s", wt)
	}
	if b := gitOut(t, h.repo, "branch", "--list", h.run.Branch); b != "" {
		t.Errorf("branch %s kept: %q (%s)", h.run.Branch, b, res.KeptBranch)
	}
	if len(res.Reports) != 1 {
		t.Fatalf("kept reports: %v", res.Reports)
	}
	b, err := os.ReadFile(res.Reports[0])
	if err != nil || !strings.Contains(string(b), "Nothing needs to change") {
		t.Fatalf("kept answer %s: %v %q", res.Reports[0], err, b)
	}
}

// A branch with code that is neither merged nor pushed survives removal
// unless DeleteBranch says otherwise; a run a runner serves is never
// removed, and an unfinished one only when asked.
func TestRemoveRunGuardsWork(t *testing.T) {
	h := start(t, mockTeam(t, "workflow:\n  approve_plan: false\n  apply: off\n", nil), "Add a CREW_MOCK.md file")
	h.waitFor("run completion", 60*time.Second, func() bool { return h.status() == model.RunCompleted })
	h.stop()
	res, err := h.remove(RemoveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.KeptBranch, "not merged or pushed") {
		t.Errorf("kept branch: %q", res.KeptBranch)
	}
	if b := gitOut(t, h.repo, "branch", "--list", h.run.Branch); b == "" {
		t.Error("the branch with unmerged code was deleted")
	}

	u := start(t, mockTeam(t, "", nil), "Add a CREW_MOCK.md file")
	u.waitFor("plan approval", 30*time.Second, func() bool { return u.pendingApproval(model.ApprovePlan) != nil })
	if _, err := u.remove(RemoveOptions{Unfinished: true}); !errors.Is(err, ErrRunnerServing) {
		t.Fatalf("removing a served run: %v", err)
	}
	u.stop()
	if _, err := u.remove(RemoveOptions{}); err == nil || !strings.Contains(err.Error(), "cancel it first") {
		t.Fatalf("removing an unfinished run: %v", err)
	}
	if _, err := u.remove(RemoveOptions{Unfinished: true, DeleteBranch: true}); err != nil {
		t.Fatal(err)
	}
	if b := gitOut(t, u.repo, "branch", "--list", u.run.Branch); b != "" {
		t.Errorf("branch kept despite DeleteBranch: %q", b)
	}
}
