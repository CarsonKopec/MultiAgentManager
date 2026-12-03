package coderabbit

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"crew/internal/adapter"
	"crew/internal/config"
	"crew/internal/model"
	"crew/internal/tools"
)

// The test binary stands in for the CodeRabbit CLI when CREW_FAKE_CODERABBIT
// names a scenario.
func TestMain(m *testing.M) {
	if sc := os.Getenv("CREW_FAKE_CODERABBIT"); sc != "" && len(os.Args) > 1 && !strings.HasPrefix(os.Args[1], "-test.") {
		os.Exit(fakeCLI(sc, os.Args[1:]))
	}
	os.Exit(m.Run())
}

func emit(v any) {
	b, _ := json.Marshal(v)
	fmt.Println(string(b))
}

func fakeCLI(scenario string, args []string) int {
	if log := os.Getenv("CREW_FAKE_CODERABBIT_LOG"); log != "" {
		f, _ := os.OpenFile(log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		fmt.Fprintln(f, strings.Join(args, " "))
		f.Close()
	}
	switch {
	case args[0] == "--version":
		fmt.Println("0.9.7")
		return 0
	case args[0] == "auth":
		emit(map[string]any{"authenticated": scenario != "logged-out"})
		return 0
	}
	switch scenario {
	case "findings":
		emit(map[string]any{"type": "review_context", "expectedDuration": "7m"})
		emit(map[string]any{"type": "heartbeat"})
		emit(map[string]any{"type": "finding", "severity": "major", "fileName": "app.go", "startLine": 3, "endLine": 5,
			"title": "Nil map write", "comment": "m is nil here.", "codegenInstructions": "Initialize m before writing."})
		emit(map[string]any{"type": "finding", "severity": "minor", "fileName": "README.md", "startLine": 1, "comment": "Typo."})
		emit(map[string]any{"type": "complete", "status": "review_completed", "findings": 2})
	case "clean":
		emit(map[string]any{"type": "complete", "status": "review_completed", "findings": 0})
	case "detached":
		branch, _ := exec.Command("git", "rev-parse", "--abbrev-ref", "HEAD").Output()
		if strings.TrimSpace(string(branch)) == "HEAD" {
			emit(map[string]any{"type": "error", "errorType": "git", "message": "cannot review a detached HEAD; check out a branch"})
			return 1
		}
		emit(map[string]any{"type": "complete", "status": "review_completed", "findings": 0})
	case "auth":
		emit(map[string]any{"type": "error", "errorType": "auth", "status": "environment_unsupported"})
		return 1
	case "skipped":
		emit(map[string]any{"type": "complete", "status": "review_skipped", "message": "No changes detected"})
	}
	return 0
}

type call struct {
	name string
	args map[string]any
}

type fakeHost struct {
	calls  []call
	text   []string
	reject string // CallTool fails the first approve with this text
}

func (h *fakeHost) CallTool(_ context.Context, name string, raw json.RawMessage) tools.Result {
	var args map[string]any
	_ = json.Unmarshal(raw, &args)
	h.calls = append(h.calls, call{name, args})
	if name == "submit_review" && h.reject != "" && args["verdict"] == "approve" {
		msg := h.reject
		h.reject = ""
		return tools.Errorf("%s", msg)
	}
	return tools.OK("recorded")
}
func (h *fakeHost) Bridge() adapter.BridgeInfo { return adapter.BridgeInfo{} }
func (h *fakeHost) DecideNative(context.Context, string, []string, string, json.RawMessage) (bool, string) {
	return false, ""
}
func (h *fakeHost) LoadConversation() ([]byte, error) { return nil, nil }
func (h *fakeHost) SaveConversation([]byte) error     { return nil }
func (h *fakeHost) BeginToolCall(string, string, json.RawMessage) (*model.ToolCall, error) {
	return &model.ToolCall{}, nil
}
func (h *fakeHost) EndToolCall(string, string, string)     {}
func (h *fakeHost) UnfinishedToolCalls() []*model.ToolCall { return nil }
func (h *fakeHost) Emit(e adapter.Event) {
	if e.Kind == adapter.EvText {
		h.text = append(h.text, e.Text)
	}
}
func (h *fakeHost) SetPID(int)                       {}
func (h *fakeHost) BridgeUsed() bool                 { return false }
func (h *fakeHost) Redact(s string) string           { return s }
func (h *fakeHost) AgentEnv(keep ...string) []string { return os.Environ() }

func (h *fakeHost) reviews() []map[string]any {
	var out []map[string]any
	for _, c := range h.calls {
		if c.name == "submit_review" {
			out = append(out, c.args)
		}
	}
	return out
}

// candidate makes a repository with a base commit and a candidate commit,
// checked out detached like a reviewer's isolated checkout.
func candidate(t *testing.T) (dir, base string) {
	t.Helper()
	dir = t.TempDir()
	git := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(dir, "app.go"), []byte("package app\n"), 0o644)
	git("add", ".")
	git("commit", "-q", "-m", "base")
	base = git("rev-parse", "HEAD")
	os.WriteFile(filepath.Join(dir, "app.go"), []byte("package app\n\nvar m map[string]int\n"), 0o644)
	git("commit", "-q", "-am", "candidate")
	git("checkout", "-q", "--detach")
	return dir, base
}

const reviewPrompt = "# crew turn\n## Task #3 [review] Review #2 revision 1\nid: t-1\n\n## What to do now\nReview candidate abc.\n"

func runTurn(t *testing.T, scenario string, h *fakeHost, opts map[string]any, prompt string) (adapter.TurnResult, error, string, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir, base := candidate(t)
	log := filepath.Join(t.TempDir(), "calls.log")
	t.Setenv("CREW_CODERABBIT", exe)
	t.Setenv("CREW_FAKE_CODERABBIT", scenario)
	t.Setenv("CREW_FAKE_CODERABBIT_LOG", log)
	req := adapter.TurnRequest{RunID: "r-test", TurnID: "turn-1", AgentName: "rabbit", Role: config.RoleReviewer,
		Agent: config.Agent{Backend: config.BackendCodeRabbit, Options: opts}, Workdir: dir, Base: base, Purpose: "owner",
		Prompt: prompt, ScratchDir: t.TempDir(), Host: h}
	res, err := (&CodeRabbit{}).RunTurn(context.Background(), req)
	return res, err, log, dir
}

func TestFindingsAboveTheGateRequestChanges(t *testing.T) {
	h := &fakeHost{}
	_, err, log, _ := runTurn(t, "findings", h, nil, reviewPrompt)
	if err != nil {
		t.Fatal(err)
	}
	rs := h.reviews()
	if len(rs) != 1 || rs[0]["verdict"] != "changes_requested" {
		t.Fatalf("reviews: %+v", rs)
	}
	fs := rs[0]["findings"].([]any)
	first := fs[0].(map[string]any)
	if len(fs) != 2 || first["severity"] != "major" || first["file"] != "app.go" || first["line"] != float64(3) ||
		!strings.Contains(first["text"].(string), "How to fix: Initialize m") {
		t.Fatalf("findings: %+v", fs)
	}
	b, _ := os.ReadFile(log)
	if !strings.Contains(string(b), "review --agent --committed --base-commit ") {
		t.Fatalf("CLI calls:\n%s", b)
	}
}

func TestGateOptionAndCleanReviewApprove(t *testing.T) {
	h := &fakeHost{}
	if _, err, _, _ := runTurn(t, "findings", h, map[string]any{"gate": "critical"}, reviewPrompt); err != nil {
		t.Fatal(err)
	}
	if rs := h.reviews(); len(rs) != 1 || rs[0]["verdict"] != "approve" || len(rs[0]["findings"].([]any)) != 2 {
		t.Fatalf("below the gate: %+v", rs)
	}
	h = &fakeHost{}
	if _, err, _, _ := runTurn(t, "clean", h, nil, reviewPrompt); err != nil {
		t.Fatal(err)
	}
	if rs := h.reviews(); len(rs) != 1 || rs[0]["verdict"] != "approve" {
		t.Fatalf("clean: %+v", rs)
	}
}

func TestDetachedCheckoutRetriesOnATemporaryBranch(t *testing.T) {
	h := &fakeHost{}
	_, err, log, dir := runTurn(t, "detached", h, nil, reviewPrompt)
	if err != nil {
		t.Fatal(err)
	}
	if rs := h.reviews(); len(rs) != 1 || rs[0]["verdict"] != "approve" {
		t.Fatalf("reviews: %+v", rs)
	}
	b, _ := os.ReadFile(log)
	if strings.Count(string(b), "review --agent") != 2 {
		t.Fatalf("expected a retry:\n%s", b)
	}
	out, _ := exec.Command("git", "-C", dir, "branch", "--list", "crew-review/*").Output()
	if strings.TrimSpace(string(out)) != "" {
		t.Fatalf("temporary branch left behind: %s", out)
	}
}

func TestAuthFailureIsClassified(t *testing.T) {
	_, err, _, _ := runTurn(t, "auth", &fakeHost{}, nil, reviewPrompt)
	if adapter.KindOf(err) != "auth" || !strings.Contains(err.Error(), "coderabbit auth login") {
		t.Fatalf("err %v (kind %s)", err, adapter.KindOf(err))
	}
}

func TestSkippedReviewIsNotAnApproval(t *testing.T) {
	h := &fakeHost{}
	_, err, _, _ := runTurn(t, "skipped", h, nil, reviewPrompt)
	if err == nil || len(h.reviews()) != 0 {
		t.Fatalf("err %v, reviews %+v", err, h.reviews())
	}
}

func TestReportsAndInboxTurnsSkipTheCLI(t *testing.T) {
	h := &fakeHost{}
	_, err, log, _ := runTurn(t, "findings", h, nil, reviewPrompt+"\n### Report (revision 1)\n# Findings\n")
	if err != nil {
		t.Fatal(err)
	}
	if rs := h.reviews(); len(rs) != 1 || rs[0]["verdict"] != "approve" {
		t.Fatalf("report: %+v", rs)
	}
	h = &fakeHost{}
	if _, err, _, _ = runTurn(t, "findings", h, nil, "QUESTION q-abc123 from developer: why?\n"); err != nil {
		t.Fatal(err)
	}
	if len(h.calls) != 1 || h.calls[0].name != "reply" || h.calls[0].args["question_id"] != "q-abc123" {
		t.Fatalf("inbox calls: %+v", h.calls)
	}
	if b, _ := os.ReadFile(log); strings.Contains(string(b), "review") {
		t.Fatalf("the CLI ran for a report:\n%s", b)
	}
}

func TestRejectedApprovalBecomesChangesRequested(t *testing.T) {
	h := &fakeHost{reject: "cannot approve revision abc yet:\n- required check \"go test ./...\" failed on abc"}
	if _, err, _, _ := runTurn(t, "clean", h, nil, reviewPrompt); err != nil {
		t.Fatal(err)
	}
	rs := h.reviews()
	if len(rs) != 2 || rs[1]["verdict"] != "changes_requested" || !strings.Contains(rs[1]["summary"].(string), "cannot be approved") {
		t.Fatalf("reviews: %+v", rs)
	}
}

func TestProbe(t *testing.T) {
	exe, _ := os.Executable()
	t.Setenv("CREW_CODERABBIT", exe)
	t.Setenv("CREW_FAKE_CODERABBIT", "clean")
	p := (&CodeRabbit{}).Probe(context.Background(), config.Agent{Backend: config.BackendCodeRabbit}, false)
	if !p.OK || p.Version != "0.9.7" || p.Auth != "logged in" {
		t.Fatalf("probe: %+v", p)
	}
	t.Setenv("CREW_FAKE_CODERABBIT", "logged-out")
	if p := (&CodeRabbit{}).Probe(context.Background(), config.Agent{Backend: config.BackendCodeRabbit}, false); p.OK || len(p.Problems) == 0 {
		t.Fatalf("logged out probe: %+v", p)
	}
}
