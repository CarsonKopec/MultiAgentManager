package config

import (
	"strings"
	"testing"
)

const base = `schema_version: 1
agents:
  planner:
    backend: claude-code
    permissions: plan
  developer:
    backend: codex
    permissions: develop
  reviewer:
    backend: gemini-cli
    permissions: review
workflow:
  approve_plan: true
  draft_pull_request: true
  approve_publication: true
execution:
  mode: container
  max_concurrent_turns: 2
  max_writers_per_run: 1
limits:
  max_total_turns: 60
  max_review_revisions: 3
  max_run_minutes: 60
  question_timeout_minutes: 30
`

func TestSpecExampleIsValid(t *testing.T) {
	team, err := Parse([]byte(base), "spec")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(team.AgentOrder, ","); got != "planner,developer,reviewer" {
		t.Fatalf("agent order %s", got)
	}
	if team.Sources["execution.mode"] != "file:spec" || team.Sources["execution.network"] != "default" {
		t.Fatalf("sources not tracked: %v", team.Sources)
	}
	if team.AgentLocation("planner") != "cloud" {
		t.Fatal("claude-code is a cloud backend")
	}
}

func TestUnknownFieldsAreRejected(t *testing.T) {
	_, err := Parse([]byte(base+"surprise: true\n"), "x")
	if err == nil || !strings.Contains(err.Error(), "surprise") {
		t.Fatalf("expected unknown field error, got %v", err)
	}
	_, err = Parse([]byte(strings.Replace(base, "permissions: plan", "permissions: plan\n    colour: blue", 1)), "x")
	if err == nil || !strings.Contains(err.Error(), "colour") {
		t.Fatalf("expected unknown agent field error, got %v", err)
	}
}

func TestPlaceholdersAndRoleProblems(t *testing.T) {
	y := `schema_version: 1
agents:
  planner: {backend: grok, model: "<available-xai-tool-capable-model>", api_key_env: XAI_API_KEY, permissions: plan}
  developer: {backend: ollama, model: "<installed-tool-capable-model>", permissions: review}
  reviewer: {backend: ollama, model: llama3.1, permissions: develop}
`
	_, err := Parse([]byte(y), "x")
	if err == nil {
		t.Fatal("expected errors")
	}
	for _, want := range []string{"placeholder", "developer role requires the develop profile", "only developer agents may use the develop profile"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in:\n%v", want, err)
		}
	}
}

func TestLocalOnlyPolicy(t *testing.T) {
	bad := strings.Replace(base, "schema_version: 1", "schema_version: 1\ndata_policy: local_only", 1)
	bad = strings.Replace(bad, "mode: container", "mode: container\n  network: bridge", 1)
	_, err := Parse([]byte(bad), "x")
	if err == nil {
		t.Fatal("cloud backends must be rejected under local_only")
	}
	for _, want := range []string{"cloud backend", "draft_pull_request", "network must be none"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in:\n%v", want, err)
		}
	}
	good := `schema_version: 1
data_policy: local_only
agents:
  planner: {backend: ollama, model: qwen3:8b}
  developer: {backend: ollama, model: qwen3:8b}
  reviewer: {backend: ollama, model: qwen3:8b, endpoint: "http://10.0.0.5:11434"}
`
	_, err = Parse([]byte(good), "x")
	if err == nil || !strings.Contains(err.Error(), "not a loopback address") {
		t.Fatalf("remote endpoint must be rejected unless approved: %v", err)
	}
	approved := good + "inference:\n  approved_local_endpoints: [\"http://10.0.0.5:11434\"]\n"
	team, err := Parse([]byte(approved), "x")
	if err != nil {
		t.Fatal(err)
	}
	if team.Execution.Network != "none" {
		t.Fatal("local_only defaults network to none")
	}
}

func TestModelValidation(t *testing.T) {
	y := strings.Replace(base, "backend: claude-code", "backend: claude-code\n    model: gpt-5", 1)
	if _, err := Parse([]byte(y), "x"); err == nil || !strings.Contains(err.Error(), "not a Claude Code model") {
		t.Fatalf("expected model error, got %v", err)
	}
	y = strings.Replace(base, "backend: claude-code", "backend: claude-code\n    model: sonnet", 1)
	if _, err := Parse([]byte(y), "x"); err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotRoundTrip(t *testing.T) {
	team, err := Parse([]byte(base), "x")
	if err != nil {
		t.Fatal(err)
	}
	b, h1, _ := team.Snapshot()
	back, err := FromSnapshot(b)
	if err != nil {
		t.Fatal(err)
	}
	_, h2, _ := back.Snapshot()
	if h1 != h2 {
		t.Fatal("pinned configuration must round-trip exactly")
	}
}

func TestEffortValidation(t *testing.T) {
	ok := strings.Replace(base, "backend: codex", "backend: codex\n    model: gpt-6.2-sol\n    effort: ultra", 1)
	if _, err := Parse([]byte(ok), "x"); err != nil {
		t.Fatalf("codex accepts ultra: %v", err)
	}
	bad := strings.Replace(base, "backend: claude-code", "backend: claude-code\n    effort: ultra", 1)
	if _, err := Parse([]byte(bad), "x"); err == nil || !strings.Contains(err.Error(), "not a claude-code effort") {
		t.Fatalf("claude-code has no ultra effort: %v", err)
	}
	bad = strings.Replace(base, "backend: gemini-cli", "backend: gemini-cli\n    effort: high", 1)
	if _, err := Parse([]byte(bad), "x"); err == nil || !strings.Contains(err.Error(), "does not take a reasoning effort") {
		t.Fatalf("gemini-cli takes no effort: %v", err)
	}
}

func TestCIDefaultsAndValidation(t *testing.T) {
	team, err := Parse([]byte(base), "spec")
	if err != nil {
		t.Fatal(err)
	}
	ci := team.Workflow.CI
	if !team.Workflow.Watching() || ci.TimeoutMinutes != 60 || ci.PollSeconds != 30 || ci.OnFailure != "ask" || ci.MaxFixAttempts != 2 || ci.CodeRabbit != "off" {
		t.Fatalf("CI defaults: %+v", ci)
	}
	off := strings.Replace(base, "  approve_publication: true\n", "  approve_publication: true\n  ci:\n    watch: false\n", 1)
	if team, err := Parse([]byte(off), "off"); err != nil || team.Workflow.Watching() {
		t.Fatalf("watch false: %v", err)
	}
	bad := strings.Replace(base, "  approve_publication: true\n", "  approve_publication: true\n  ci:\n    on_failure: sometimes\n    coderabbit: maybe\n", 1)
	_, err = Parse([]byte(bad), "bad")
	if err == nil || !strings.Contains(err.Error(), "workflow.ci.on_failure") || !strings.Contains(err.Error(), "workflow.ci.coderabbit") {
		t.Fatalf("expected CI validation errors, got %v", err)
	}
}

func TestCodeRabbitBackend(t *testing.T) {
	y := strings.Replace(base, "    backend: gemini-cli\n", "    backend: coderabbit\n    options:\n      gate: minor\n", 1)
	team, err := Parse([]byte(y), "rabbit")
	if err != nil {
		t.Fatal(err)
	}
	if team.Agents["reviewer"].MaxTurnMinutes != 45 || team.AgentLocation("reviewer") != "cloud" {
		t.Fatalf("coderabbit defaults: %+v", team.Agents["reviewer"])
	}
	y = strings.Replace(base, "    backend: codex\n", "    backend: coderabbit\n", 1)
	if _, err := Parse([]byte(y), "dev"); err == nil || !strings.Contains(err.Error(), "only reviews code") {
		t.Fatalf("a coderabbit developer must be rejected: %v", err)
	}
	y = strings.Replace(base, "    backend: gemini-cli\n", "    backend: coderabbit\n    options:\n      gate: severe\n", 1)
	if _, err := Parse([]byte(y), "gate"); err == nil || !strings.Contains(err.Error(), "options.gate") {
		t.Fatalf("a bad gate must be rejected: %v", err)
	}
}

// Limits default high enough for real work; reports get more review
// rounds than code, and runs pinned before max_report_revisions existed
// get its default.
func TestLimitDefaults(t *testing.T) {
	team, err := Parse([]byte("schema_version: 1\nagents:\n  planner: { backend: mock, permissions: plan }\n  developer: { backend: mock, permissions: develop }\n  reviewer: { backend: mock, permissions: review }\n"), "defaults")
	if err != nil {
		t.Fatal(err)
	}
	l := team.Limits
	if l.MaxTotalTurns != 100 || l.MaxReviewRevisions != 5 || l.ReportRevisions() != 8 || l.MaxRunMinutes != 120 || l.MaxTurnMinutes != 30 || l.MaxStepsPerTurn != 60 {
		t.Fatalf("defaults: %+v", l)
	}
	if got := (Limits{MaxReviewRevisions: 3}).ReportRevisions(); got != 8 {
		t.Errorf("a run pinned without max_report_revisions gets %d report rounds, want 8", got)
	}
	if got := (Limits{MaxReviewRevisions: 12}).ReportRevisions(); got != 12 {
		t.Errorf("a higher max_review_revisions should carry over to reports, got %d", got)
	}
}
