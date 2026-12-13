package runner

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"crew/internal/config"
	"crew/internal/coord"
	"crew/internal/model"
)

// The CI tests publish to a local bare repository and stand in for the
// GitHub CLI with this test binary: CREW_GH points crew at it, and TestMain
// answers as gh when CREW_FAKE_GH_DIR is set and it was not started as a
// test.

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && !strings.HasPrefix(os.Args[1], "-test.") {
		if dir := os.Getenv("CREW_FAKE_GH_DIR"); dir != "" {
			os.Exit(fakeGH(dir, os.Args[1:]))
		}
		if sc := os.Getenv("CREW_FAKE_CODERABBIT"); sc != "" {
			os.Exit(fakeCodeRabbit(sc, os.Args[1:]))
		}
	}
	os.Exit(m.Run())
}

// fakeCodeRabbit answers `coderabbit review --agent` with one finding below
// the default gate ("minor") or above it on the first review ("major-once").
func fakeCodeRabbit(scenario string, args []string) int {
	if len(args) < 2 || args[0] != "review" {
		return 1
	}
	marker := filepath.Join(os.Getenv("CREW_FAKE_CODERABBIT_DIR"), "reviewed")
	_, seen := os.Stat(marker)
	_ = os.WriteFile(marker, []byte("1"), 0o600)
	sev := "minor"
	if scenario == "major-once" && seen != nil {
		sev = "major"
	}
	b, _ := json.Marshal(map[string]any{"type": "finding", "severity": sev, "fileName": "CREW_MOCK.md", "startLine": 1, "title": "Heading", "comment": "Use a more specific heading."})
	fmt.Println(string(b))
	fmt.Println(`{"type":"complete","status":"review_completed","findings":1}`)
	return 0
}

const fakePR = "https://github.com/example/repo/pull/7"

type fakeGHState struct {
	Branch   string         `json:"branch"`
	Created  bool           `json:"created"`
	Seen     []string       `json:"seen"`  // head commits in the order they were first seen
	Polls    map[string]int `json:"polls"` // pr view calls per head commit
	Comments []string       `json:"comments"`
}

// fakeGH implements the gh commands crew uses. The scenario file decides the
// checks: "pass", "fail-once" (the first published commit fails a test) or
// "coderabbit" (checks pass; CodeRabbit comments on the first commit).
func fakeGH(dir string, args []string) int {
	statePath := filepath.Join(dir, "state.json")
	var st fakeGHState
	if b, err := os.ReadFile(statePath); err == nil {
		_ = json.Unmarshal(b, &st)
	}
	if st.Polls == nil {
		st.Polls = map[string]int{}
	}
	defer func() {
		b, _ := json.Marshal(st)
		_ = os.WriteFile(statePath, b, 0o600)
	}()
	scenario, _ := os.ReadFile(filepath.Join(dir, "scenario"))
	sc := strings.TrimSpace(string(scenario))
	f, _ := os.OpenFile(filepath.Join(dir, "calls.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	fmt.Fprintln(f, strings.Join(args, " "))
	f.Close()
	head := func() string {
		out, _ := exec.Command("git", "--git-dir", os.Getenv("CREW_FAKE_GH_REMOTE"), "rev-parse", "refs/heads/"+st.Branch).Output()
		return strings.TrimSpace(string(out))
	}
	arg := func(name string) string {
		for i, a := range args {
			if a == name && i+1 < len(args) {
				return args[i+1]
			}
		}
		return ""
	}
	cmd := strings.Join(args[:min(2, len(args))], " ")
	switch {
	case cmd == "pr list":
		if st.Created {
			fmt.Printf(`[{"url":%q}]`+"\n", fakePR)
		} else {
			fmt.Println("[]")
		}
	case cmd == "pr create":
		st.Created, st.Branch = true, arg("--head")
		fmt.Println(fakePR)
	case cmd == "pr comment":
		st.Comments = append(st.Comments, arg("--body"))
	case cmd == "pr view":
		h := head()
		idx := -1
		for i, s := range st.Seen {
			if s == h {
				idx = i
			}
		}
		if idx < 0 {
			st.Seen = append(st.Seen, h)
			idx = len(st.Seen) - 1
		}
		st.Polls[h]++
		var rollup []map[string]any
		if st.Polls[h] == 1 {
			rollup = []map[string]any{
				{"__typename": "CheckRun", "name": "build", "workflowName": "CI", "status": "IN_PROGRESS", "startedAt": "2026-01-01T00:00:00Z", "completedAt": "0001-01-01T00:00:00Z"},
				{"__typename": "StatusContext", "context": "ci/jenkins", "state": "PENDING", "targetUrl": "https://jenkins.example/job/1"},
			}
		} else {
			test := "SUCCESS"
			if sc == "fail-once" && idx == 0 {
				test = "FAILURE"
			}
			rollup = []map[string]any{
				{"__typename": "CheckRun", "name": "build", "workflowName": "CI", "status": "COMPLETED", "conclusion": "SUCCESS", "detailsUrl": "https://github.com/example/repo/actions/runs/101/job/1"},
				{"__typename": "CheckRun", "name": "test", "workflowName": "CI", "status": "COMPLETED", "conclusion": test, "detailsUrl": "https://github.com/example/repo/actions/runs/101/job/2"},
				{"__typename": "CheckRun", "name": "docs", "workflowName": "CI", "status": "COMPLETED", "conclusion": "SKIPPED"},
				{"__typename": "StatusContext", "context": "ci/jenkins", "state": "SUCCESS", "targetUrl": "https://jenkins.example/job/1"},
			}
			if sc == "coderabbit" {
				rollup = append(rollup, map[string]any{"__typename": "StatusContext", "context": "CodeRabbit", "state": "SUCCESS", "description": "Review completed"})
			}
		}
		b, _ := json.Marshal(map[string]any{"number": 7, "state": "OPEN", "headRefOid": h, "statusCheckRollup": rollup})
		fmt.Println(string(b))
	case cmd == "run view":
		fmt.Println("test\tRun go test\t--- FAIL: TestGreeting (0.00s)")
		fmt.Println("test\tRun go test\t    greeting_test.go:9: want \"hello\", got \"\"")
	case len(args) == 2 && args[0] == "api" && strings.Contains(args[1], "/reviews"):
		fmt.Printf(`[{"user":{"login":"coderabbitai[bot]"},"commit_id":%q,"state":"COMMENTED"}]`+"\n", head())
	case len(args) == 2 && args[0] == "api" && strings.Contains(args[1], "/comments"):
		h := head()
		if sc == "coderabbit" && len(st.Seen) > 0 && st.Seen[0] == h {
			b, _ := json.Marshal([]map[string]any{
				{"id": 1, "user": map[string]any{"login": "coderabbitai[bot]"}, "commit_id": h, "path": "CREW_MOCK.md", "line": 1,
					"body": "_⚠️ Potential issue_\n\n**Say which revision this is.**\n\n<!-- fingerprinting:abc -->\n<details>\n<summary>🤖 Prompt for AI Agents</summary>\n\nIn CREW_MOCK.md line 1, name the revision.\n</details>"},
				{"id": 2, "user": map[string]any{"login": "someone"}, "commit_id": h, "path": "README.md", "line": 1, "body": "not from CodeRabbit"},
				{"id": 3, "user": map[string]any{"login": "coderabbitai[bot]"}, "commit_id": h, "path": "CREW_MOCK.md", "line": 1, "body": "a reply", "in_reply_to_id": 1},
			})
			fmt.Println(string(b))
		} else {
			fmt.Println("[]")
		}
	default:
		fmt.Fprintf(os.Stderr, "fake gh: unsupported command %q\n", strings.Join(args, " "))
		return 1
	}
	return 0
}

// ciHarness starts a run that publishes to a local bare repository through
// the fake gh.
func ciHarness(t *testing.T, scenario, workflow string) (*harness, string, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "scenario"), []byte(scenario), 0o600); err != nil {
		t.Fatal(err)
	}
	bare := filepath.Join(t.TempDir(), "remote.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init --bare: %v %s", err, out)
	}
	t.Setenv("CREW_GH", exe)
	t.Setenv("CREW_FAKE_GH_DIR", dir)
	t.Setenv("CREW_FAKE_GH_REMOTE", bare)
	team := mockTeam(t, "workflow:\n  draft_pull_request: true\n  approve_publication: false\n"+workflow, nil)
	h := start(t, team, "Add a CREW_MOCK.md file")
	if out, err := exec.Command("git", "-C", h.repo, "remote", "add", "origin", bare).CombinedOutput(); err != nil {
		t.Fatalf("git remote add: %v %s", err, out)
	}
	h.waitFor("plan approval", 30*time.Second, func() bool { return h.pendingApproval(model.ApprovePlan) != nil })
	if err := h.r.C.DecideApproval(h.pendingApproval(model.ApprovePlan).ID, true, "", "", "human"); err != nil {
		t.Fatal(err)
	}
	return h, dir, bare
}

func (h *harness) ciWatches() []*model.CIStatus {
	ext, _ := h.st.ListExternal(h.run.ID)
	var out []*model.CIStatus
	for _, x := range ext {
		if x.Kind == "ci" {
			var st model.CIStatus
			_ = json.Unmarshal([]byte(x.Result), &st)
			out = append(out, &st)
		}
	}
	return out
}

func remoteHead(t *testing.T, bare, branch string) string {
	out, err := exec.Command("git", "--git-dir", bare, "rev-parse", "refs/heads/"+branch).Output()
	if err != nil {
		t.Fatalf("remote head: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func TestCIFailureIsFixedAndPushed(t *testing.T) {
	h, _, bare := ciHarness(t, "fail-once", "  ci:\n    poll_seconds: 1\n    on_failure: auto\n")
	h.waitFor("run completion", 120*time.Second, func() bool { return h.status() == model.RunCompleted })
	run, _ := h.st.GetRun(h.run.ID)
	if !strings.Contains(run.StatusReason, "CI passed") || run.PRURL != fakePR {
		h.dumpEvents()
		t.Fatalf("status %q, PR %q", run.StatusReason, run.PRURL)
	}
	watches := h.ciWatches()
	if len(watches) != 2 || watches[0].State != model.CIFailed || watches[1].State != model.CIPassed || watches[1].Attempt != 2 {
		t.Fatalf("CI watches: %+v", watches)
	}
	// The skipped check does not decide; the Jenkins status does.
	passed, failed, pending, total := watches[1].Counts()
	if total != 3 || passed != 3 || failed != 0 || pending != 0 {
		t.Fatalf("final counts: %d passed, %d failed, %d pending of %d", passed, failed, pending, total)
	}
	if watches[0].LogArtifact == "" {
		t.Fatal("the failed run's log was not saved")
	}
	tasks, _ := h.st.ListTasks(h.run.ID)
	var fix *model.Task
	for _, task := range tasks {
		if task.Kind == model.KindImplement && strings.HasPrefix(task.Title, "Fix CI: ") {
			fix = task
		}
	}
	if fix == nil || fix.State != model.TaskCompleted {
		t.Fatalf("CI fix task: %+v", fix)
	}
	if !strings.Contains(fix.Description, "CI / test") || !strings.Contains(fix.Description, "FAIL: TestGreeting") {
		t.Fatalf("the fix task does not describe the failure:\n%s", fix.Description)
	}
	if got := remoteHead(t, bare, run.Branch); got != fix.ReviewedCommit {
		t.Fatalf("remote has %s, the reviewed fix is %s", got, fix.ReviewedCommit)
	}
	arts, _ := h.st.ListArtifacts(h.run.ID)
	attached := false
	for _, a := range arts {
		if a.Kind == coord.DocumentKind && a.TaskID == fix.ID && strings.HasPrefix(a.Name, "ci-log-pr7") {
			attached = true
		}
	}
	if !attached {
		t.Fatal("the CI log was not attached to the fix task")
	}
	snap, _ := coord.BuildSnapshot(&h.st.Q, h.run.ID)
	if snap.CI == nil || snap.CI.State != model.CIPassed || snap.CI.PR != 7 {
		t.Fatalf("snapshot CI: %+v", snap.CI)
	}
}

func TestCIFailureDeclined(t *testing.T) {
	h, _, _ := ciHarness(t, "fail-once", "  ci:\n    poll_seconds: 1\n")
	h.waitFor("CI fix approval", 90*time.Second, func() bool { return h.pendingApproval(model.ApproveCIFix) != nil })
	ap := h.pendingApproval(model.ApproveCIFix)
	if !strings.Contains(ap.Action, "PR #7") || !strings.Contains(ap.Action, "test") {
		t.Fatalf("approval action %q", ap.Action)
	}
	if run, _ := h.st.GetRun(h.run.ID); run.Status != model.RunRunning {
		t.Fatalf("waiting for the decision, the run is %s", run.Status)
	}
	if err := h.r.C.DecideApproval(ap.ID, false, "", "", "human"); err != nil {
		t.Fatal(err)
	}
	h.waitFor("run completion", 30*time.Second, func() bool { return h.status() == model.RunCompleted })
	run, _ := h.st.GetRun(h.run.ID)
	if !strings.Contains(run.StatusReason, "chose not to fix") {
		t.Fatalf("status %q", run.StatusReason)
	}
}

func TestCodeRabbitCommentsGoToTheDeveloper(t *testing.T) {
	h, dir, _ := ciHarness(t, "coderabbit", "  ci:\n    poll_seconds: 1\n    on_failure: auto\n    coderabbit: request\n")
	h.waitFor("run completion", 120*time.Second, func() bool { return h.status() == model.RunCompleted })
	watches := h.ciWatches()
	if len(watches) != 2 || watches[0].State != model.CIFailed || len(watches[0].Comments) != 1 || watches[1].State != model.CIPassed {
		h.dumpEvents()
		t.Fatalf("CI watches: %+v", watches)
	}
	c := watches[0].Comments[0]
	if c.Severity != "major" || c.File != "CREW_MOCK.md" || c.Line != 1 || strings.Contains(c.Text, "fingerprinting") || !strings.Contains(c.Text, "name the revision") {
		t.Fatalf("CodeRabbit comment: %+v", c)
	}
	var st fakeGHState
	b, _ := os.ReadFile(filepath.Join(dir, "state.json"))
	_ = json.Unmarshal(b, &st)
	if len(st.Comments) != 2 || st.Comments[0] != "@coderabbitai review" {
		t.Fatalf("review requests posted: %q", st.Comments)
	}
	tasks, _ := h.st.ListTasks(h.run.ID)
	for _, task := range tasks {
		if strings.HasPrefix(task.Title, "Fix CI: ") && !strings.Contains(task.Description, "Say which revision this is") {
			t.Fatalf("the fix task lacks CodeRabbit's comment:\n%s", task.Description)
		}
	}
}

func TestCodeRabbitReviewer(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CREW_CODERABBIT", exe)
	t.Setenv("CREW_FAKE_CODERABBIT", "major-once")
	t.Setenv("CREW_FAKE_CODERABBIT_DIR", t.TempDir())
	y := "schema_version: 1\nagents:\n  planner:\n    backend: mock\n  developer:\n    backend: mock\n  rabbit:\n    role: reviewer\n    backend: coderabbit\n" +
		"execution:\n  mode: local\n  command_timeout_seconds: 60\n"
	team, err := config.Parse([]byte(y), "test")
	if err != nil {
		t.Fatal(err)
	}
	if team.Agents["rabbit"].MaxTurnMinutes != 45 {
		t.Fatalf("coderabbit turn limit %d", team.Agents["rabbit"].MaxTurnMinutes)
	}
	h := start(t, team, "Add a CREW_MOCK.md file")
	h.waitFor("plan approval", 30*time.Second, func() bool { return h.pendingApproval(model.ApprovePlan) != nil })
	if err := h.r.C.DecideApproval(h.pendingApproval(model.ApprovePlan).ID, true, "", "", "human"); err != nil {
		t.Fatal(err)
	}
	h.waitFor("run completion", 90*time.Second, func() bool { return h.status() == model.RunCompleted })
	reviews, _ := h.st.ListReviews(h.run.ID)
	if len(reviews) != 2 || reviews[0].Verdict != "changes_requested" || reviews[1].Verdict != "approve" || reviews[0].Reviewer != "rabbit" {
		h.dumpEvents()
		t.Fatalf("reviews: %+v", reviews)
	}
	if f := reviews[0].Findings; len(f) != 1 || f[0].Severity != "major" || f[0].File != "CREW_MOCK.md" {
		t.Fatalf("findings: %+v", f)
	}
}
