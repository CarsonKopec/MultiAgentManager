package runner

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"crew/internal/config"
	"crew/internal/coord"
	"crew/internal/model"
	"crew/internal/store"
)

func gitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(dir, "README.md"), []byte("# sample\n"), 0o644)
	run("add", ".")
	run("commit", "-q", "-m", "init")
	return dir
}

func mockTeam(t *testing.T, extra string, scripts map[string]string) *config.Team {
	t.Helper()
	y := "schema_version: 1\nagents:\n"
	for _, r := range []string{"planner", "developer", "reviewer"} {
		y += "  " + r + ":\n    backend: mock\n"
		if s := scripts[r]; s != "" {
			y += "    script: " + s + "\n"
		}
	}
	y += "execution:\n  mode: local\n  command_timeout_seconds: 60\n" + extra
	team, err := config.Parse([]byte(y), "test")
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	return team
}

type harness struct {
	t      *testing.T
	home   string
	repo   string
	st     *store.Store
	run    *model.Run
	r      *Runner
	cancel context.CancelFunc
	done   chan error
}

func start(t *testing.T, team *config.Team, goal string) *harness {
	t.Helper()
	home := t.TempDir()
	repo := gitRepo(t)
	st, err := OpenStore(home)
	if err != nil {
		t.Fatal(err)
	}
	created, err := CreateRun(context.Background(), st, home, CreateOptions{Repo: repo, Goal: goal, Team: team})
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, home: home, repo: repo, st: st, run: created.Run}
	h.startRunner()
	t.Cleanup(func() {
		h.stop()
		st.Close()
	})
	return h
}

func (h *harness) startRunner() {
	var lw io.Writer
	if os.Getenv("CREW_TEST_LOG") != "" {
		lw = os.Stderr
	}
	r, err := Open(Options{Home: h.home, RunID: h.run.ID, LogOut: lw})
	if err != nil {
		h.t.Fatal(err)
	}
	h.r = r
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	h.done = make(chan error, 1)
	go func() { h.done <- r.Run(ctx) }()
}

func (h *harness) stop() {
	if h.cancel != nil {
		h.cancel()
		select {
		case <-h.done:
		case <-time.After(30 * time.Second):
			h.t.Log("runner did not stop")
		}
		h.r.St.Close()
		h.cancel = nil
	}
}

func (h *harness) waitFor(what string, timeout time.Duration, cond func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	h.dumpEvents()
	h.t.Fatalf("timed out waiting for %s", what)
}

func (h *harness) dumpEvents() {
	evs, _ := h.st.EventsAfter(h.run.ID, 0, "", 2000)
	for _, e := range evs {
		h.t.Logf("%4d %-20s %s", e.Seq, e.Type, e.Summary)
	}
}

func (h *harness) pendingApproval(kind model.ApprovalKind) *model.Approval {
	aps, _ := h.st.ListApprovals(h.run.ID, true)
	for _, a := range aps {
		if a.Kind == kind {
			return a
		}
	}
	return nil
}

func (h *harness) status() model.RunStatus {
	r, _ := h.st.GetRun(h.run.ID)
	return r.Status
}

func TestEndToEndMockRun(t *testing.T) {
	h := start(t, mockTeam(t, "", nil), "Add a CREW_MOCK.md file")
	h.waitFor("plan approval", 30*time.Second, func() bool { return h.pendingApproval(model.ApprovePlan) != nil })
	ap := h.pendingApproval(model.ApprovePlan)
	if err := h.r.C.DecideApproval(ap.ID, true, "looks good", "", "human"); err != nil {
		t.Fatal(err)
	}
	h.waitFor("run completion", 60*time.Second, func() bool { return h.status() == model.RunCompleted })

	tasks, _ := h.st.ListTasks(h.run.ID)
	var impl *model.Task
	kinds := map[model.TaskKind]int{}
	for _, task := range tasks {
		kinds[task.Kind]++
		if task.Kind == model.KindImplement {
			impl = task
		}
		if task.State != model.TaskCompleted {
			t.Errorf("task #%d %s is %s", task.Seq, task.Kind, task.State)
		}
	}
	if kinds[model.KindPlan] != 1 || kinds[model.KindImplement] != 1 || kinds[model.KindReview] != 1 {
		t.Fatalf("unexpected tasks: %v", kinds)
	}
	if impl.ReviewedCommit == "" || impl.ReviewedCommit != impl.CandidateCommit {
		t.Fatalf("reviewed %q candidate %q", impl.ReviewedCommit, impl.CandidateCommit)
	}
	run, _ := h.st.GetRun(h.run.ID)
	head, _ := exec.Command("git", "-C", run.WorktreePath, "rev-parse", "HEAD").Output()
	if strings.TrimSpace(string(head)) != impl.ReviewedCommit {
		t.Fatalf("worktree HEAD %s != reviewed %s", head, impl.ReviewedCommit)
	}
	b, err := os.ReadFile(filepath.Join(run.WorktreePath, "CREW_MOCK.md"))
	if err != nil || !strings.Contains(string(b), "CREW_MOCK.md") {
		t.Fatalf("CREW_MOCK.md: %v %q", err, b)
	}
	// The approved work lands in the operator's folder: the branch they have
	// checked out fast-forwards to the reviewed commit.
	h.waitFor("the work applied to the repository", 30*time.Second, func() bool {
		_, err := os.Stat(filepath.Join(h.repo, "CREW_MOCK.md"))
		return err == nil
	})
	if got := gitOut(t, h.repo, "rev-parse", "HEAD"); got != impl.ReviewedCommit {
		t.Fatalf("repository HEAD %s, want the reviewed commit %s", got, impl.ReviewedCommit)
	}
	if snap, err := coord.BuildSnapshot(&h.st.Q, h.run.ID); err != nil || snap.Apply == nil ||
		snap.Apply.State != coord.ApplyApplied || snap.Apply.Branch != "main" || !snap.Apply.FastForward {
		t.Fatalf("apply state: %+v %v", snap.Apply, err)
	}
	checks, _ := h.st.ListChecks(h.run.ID)
	passedOnFinal := false
	for _, c := range checks {
		if c.Revision == impl.ReviewedCommit && c.Status == model.CheckPassed {
			passedOnFinal = true
		}
	}
	if !passedOnFinal {
		t.Fatal("no passing check bound to the final revision")
	}
}

func TestQuestionToHumanAndRestart(t *testing.T) {
	h := start(t, mockTeam(t, "workflow:\n  approve_plan: false\n", map[string]string{"developer": "ask-human"}), "Write the mock file")
	var q *model.Question
	h.waitFor("developer question", 30*time.Second, func() bool {
		qs, _ := h.st.ListQuestions(h.run.ID, true)
		for _, x := range qs {
			if x.Addressee == model.HumanName {
				q = x
				return true
			}
		}
		return false
	})
	h.waitFor("task waiting", 10*time.Second, func() bool {
		task, _ := h.st.GetTask(q.TaskID)
		return task.State == model.TaskWaiting
	})
	// Restart the runner while the question is open: state must survive.
	h.stop()
	h.startRunner()
	if _, err := h.r.C.Reply(model.HumanName, q.ID, "Crew Heading", "reply-1"); err != nil {
		t.Fatal(err)
	}
	// A duplicate delivery of the same reply has no further effect.
	if _, err := h.r.C.Reply(model.HumanName, q.ID, "Crew Heading", "reply-1"); err != nil {
		t.Fatalf("duplicate reply should be idempotent: %v", err)
	}
	h.waitFor("run completion", 60*time.Second, func() bool { return h.status() == model.RunCompleted })
	run, _ := h.st.GetRun(h.run.ID)
	b, _ := os.ReadFile(filepath.Join(run.WorktreePath, "CREW_MOCK.md"))
	if !strings.Contains(string(b), "# Crew Heading") {
		t.Fatalf("answer not used: %q", b)
	}
	msgs, _ := h.st.ListRunMessages(h.run.ID)
	replies := 0
	for _, m := range msgs {
		if m.Type == model.MsgReply && m.QuestionID == q.ID {
			replies++
		}
	}
	if replies != 1 {
		t.Fatalf("expected one effective reply, got %d", replies)
	}
}

func TestChangesRequestedThenApproved(t *testing.T) {
	h := start(t, mockTeam(t, "workflow:\n  approve_plan: false\n", map[string]string{"reviewer": "changes-once"}), "Write the mock file")
	h.waitFor("run completion", 90*time.Second, func() bool { return h.status() == model.RunCompleted })
	reviews, _ := h.st.ListReviews(h.run.ID)
	if len(reviews) != 2 || reviews[0].Verdict != "changes_requested" || reviews[1].Verdict != "approve" {
		t.Fatalf("unexpected reviews: %+v", reviews)
	}
	if reviews[0].Revision == reviews[1].Revision {
		t.Fatal("approval must be bound to a new candidate revision")
	}
}

func TestReviewRevisionLimitBlocks(t *testing.T) {
	team := mockTeam(t, "workflow:\n  approve_plan: false\nlimits:\n  max_review_revisions: 1\n", map[string]string{"reviewer": "changes-once"})
	h := start(t, team, "Write the mock file")
	h.waitFor("blocked implementation", 60*time.Second, func() bool {
		tasks, _ := h.st.ListTasks(h.run.ID)
		for _, task := range tasks {
			if task.Kind == model.KindImplement && task.State == model.TaskBlocked {
				return strings.Contains(task.StateReason, "revision limit")
			}
		}
		return false
	})
}

func TestAuthFailureBlocksAndReassignRecovers(t *testing.T) {
	h := start(t, mockTeam(t, "workflow:\n  approve_plan: false\n", map[string]string{"planner": "fail-auth"}), "Write the mock file")
	h.waitFor("blocked planning task", 30*time.Second, func() bool {
		tasks, _ := h.st.ListTasks(h.run.ID)
		return len(tasks) > 0 && tasks[0].State == model.TaskBlocked && strings.HasPrefix(tasks[0].StateReason, "auth")
	})
	// Explicit reassignment to a compatible agent is required; the developer
	// lacks the plan profile and must be refused.
	if err := h.r.C.Reassign("1", "developer", "human"); err == nil {
		t.Fatal("reassigning planning to the developer must be refused")
	}
}

func TestPolicyDeniesOutOfProfileTool(t *testing.T) {
	h := start(t, mockTeam(t, "", nil), "anything")
	agent, _ := h.st.GetAgentByName(h.run.ID, "reviewer")
	res := h.r.C.CallTool(context.Background(), coord.Caller{Agent: agent, Workdir: h.repo}, "write_file", []byte(`{"path":"x.txt","content":"x"}`))
	if !res.IsError || !strings.Contains(res.Text, "denied by crew policy") {
		t.Fatalf("expected denial, got %+v", res)
	}
	evs, _ := h.st.EventsAfter(h.run.ID, 0, "", 1000)
	found := false
	for _, e := range evs {
		if e.Type == model.EvPolicyDenied {
			found = true
		}
	}
	if !found {
		t.Fatal("denial was not recorded")
	}
	if _, err := os.Stat(filepath.Join(h.repo, "x.txt")); err == nil {
		t.Fatal("denied write happened")
	}
}

func TestCancelStopsRunningCommand(t *testing.T) {
	h := start(t, mockTeam(t, "workflow:\n  approve_plan: false\n", map[string]string{"planner": "slow"}), "anything")
	h.waitFor("planner running", 20*time.Second, func() bool {
		a, _ := h.st.GetAgentByName(h.run.ID, "planner")
		return a.State == model.AgentRunning
	})
	if err := h.r.C.RequestCancel("human"); err != nil {
		t.Fatal(err)
	}
	h.r.wake()
	h.waitFor("cancelled", 30*time.Second, func() bool { return h.status() == model.RunCancelled })
	tasks, _ := h.st.ListTasks(h.run.ID)
	for _, task := range tasks {
		if task.State != model.TaskCancelled {
			t.Fatalf("task #%d is %s", task.Seq, task.State)
		}
	}
}

// A task whose answer is a report finishes without code changes: the
// developer submits the report, the reviewer approves it without checks, and
// publication is skipped because no files changed.
func TestReportDeliverable(t *testing.T) {
	team := mockTeam(t, "workflow:\n  draft_pull_request: true\n", map[string]string{"developer": "report"})
	h := start(t, team, "How could this repository be improved?")
	h.waitFor("plan approval", 30*time.Second, func() bool { return h.pendingApproval(model.ApprovePlan) != nil })
	if err := h.r.C.DecideApproval(h.pendingApproval(model.ApprovePlan).ID, true, "", "", "human"); err != nil {
		t.Fatal(err)
	}
	h.waitFor("run completion", 60*time.Second, func() bool { return h.status() == model.RunCompleted })
	run, _ := h.st.GetRun(h.run.ID)
	if !strings.Contains(run.StatusReason, "report") {
		t.Fatalf("status reason %q", run.StatusReason)
	}
	if aps, _ := h.st.ListApprovals(h.run.ID, false); len(aps) > 0 {
		for _, a := range aps {
			if a.Kind == model.ApprovePublish {
				t.Fatal("a report must not ask to publish")
			}
		}
	}
	tasks, _ := h.st.ListTasks(h.run.ID)
	var impl *model.Task
	for _, task := range tasks {
		if task.Kind == model.KindImplement {
			impl = task
		}
	}
	if impl == nil || impl.State != model.TaskCompleted || impl.ReviewedCommit == "" {
		t.Fatalf("implementation task: %+v", impl)
	}
	arts, _ := h.st.ListArtifacts(h.run.ID)
	found := false
	for _, a := range arts {
		if a.Kind == "report" && a.Revision == impl.ReviewedCommit {
			b, _ := os.ReadFile(a.Path)
			found = strings.Contains(string(b), "Nothing needs to change")
		}
	}
	if !found {
		t.Fatal("the approved report was not stored")
	}
	diff, _ := exec.Command("git", "-C", run.WorktreePath, "diff", "--stat", run.BaseCommit, "HEAD").Output()
	if strings.TrimSpace(string(diff)) != "" {
		t.Fatalf("a report must not change files: %s", diff)
	}
}
