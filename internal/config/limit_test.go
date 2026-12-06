package config

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

const mockAgents = "schema_version: 1\nagents:\n  planner: { backend: mock, permissions: plan }\n  developer: { backend: mock, permissions: develop }\n  reviewer: { backend: mock, permissions: review, max_turn_minutes: unlimited }\n"

// Every limit can be switched off with unlimited, and the words people use
// for it all work.
func TestLimitsCanBeUnlimited(t *testing.T) {
	team, err := Parse([]byte(mockAgents+`workflow:
  draft_pull_request: true
  ci:
    max_fix_attempts: unlimited
    timeout_minutes: none
limits:
  max_total_turns: unlimited
  max_review_revisions: no limit
  max_run_minutes: Unlimited
  question_timeout_minutes: unlimited
  max_turn_minutes: unlimited
  max_steps_per_turn: unlimited
  max_idle_turns: -1
  max_cost_usd: unlimited
`), "unlimited")
	if err != nil {
		t.Fatal(err)
	}
	l := team.Limits
	for name, v := range map[string]Limit{
		"max_total_turns": l.MaxTotalTurns, "max_review_revisions": l.MaxReviewRevisions, "max_run_minutes": l.MaxRunMinutes,
		"question_timeout_minutes": l.QuestionTimeoutMinutes, "max_turn_minutes": l.MaxTurnMinutes, "max_steps_per_turn": l.MaxStepsPerTurn,
		"max_idle_turns": l.MaxIdleTurns, "workflow.ci.max_fix_attempts": team.Workflow.CI.MaxFixAttempts,
		"workflow.ci.timeout_minutes": team.Workflow.CI.TimeoutMinutes, "agents.reviewer.max_turn_minutes": team.Agents["reviewer"].MaxTurnMinutes,
	} {
		if !v.Unlimited() {
			t.Errorf("%s = %v, want unlimited", name, v)
		}
	}
	if !l.ReportRevisions().Unlimited() || !l.MaxReportRevisions.Unlimited() {
		t.Errorf("with no code review limit, reports have none either: %v", l.ReportRevisions())
	}
	if l.MaxCostUSD != 0 {
		t.Errorf("max_cost_usd: unlimited = %v, want no cost limit", l.MaxCostUSD)
	}
	if out := team.Effective(); !strings.Contains(out, "limits.max_total_turns") || !strings.Contains(out, "unlimited") {
		t.Errorf("crew config should show unlimited limits:\n%s", out)
	}

	// The pinned snapshot keeps them off.
	b, _, err := team.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"max_total_turns":-1`) {
		t.Errorf("snapshot: %s", b)
	}
	back, err := FromSnapshot(b)
	if err != nil || !back.Limits.MaxTotalTurns.Unlimited() || !back.Agents["reviewer"].MaxTurnMinutes.Unlimited() {
		t.Fatalf("snapshot round trip: %v %+v", err, back.Limits)
	}
}

func TestLimitValuesAreChecked(t *testing.T) {
	for _, bad := range []string{"limits:\n  max_total_turns: lots\n", "limits:\n  max_run_minutes: -5\n", "limits:\n  max_cost_usd: plenty\n"} {
		_, err := Parse([]byte(mockAgents+bad), "bad")
		if err == nil {
			t.Errorf("accepted %q", bad)
			continue
		}
		if !strings.Contains(err.Error(), "unlimited") {
			t.Errorf("the error for %q should mention unlimited: %v", bad, err)
		}
	}
	// A limit set to a word is still checked for unknown fields around it.
	if _, err := Parse([]byte(mockAgents+"limits:\n  max_total_turns: unlimited\n  max_turns: 4\n"), "typo"); err == nil || !strings.Contains(err.Error(), "max_turns") {
		t.Errorf("unknown field next to an unlimited limit: %v", err)
	}
}

func TestLimitHelpers(t *testing.T) {
	if NoLimit.Reached(1_000_000) || !Limit(3).Reached(3) || Limit(3).Reached(2) {
		t.Error("Reached")
	}
	if NoLimit.Minutes() != 0 || Limit(2).Minutes() != 2*time.Minute {
		t.Error("Minutes")
	}
	if NoLimit.Plus(5) != NoLimit || Limit(5).Plus(5) != 10 {
		t.Error("Plus")
	}
	if NoLimit.String() != "unlimited" || Limit(7).String() != "7" {
		t.Error("String")
	}
	for in, want := range map[string]Limit{"unlimited": NoLimit, " None ": NoLimit, "no limit": NoLimit, "12": 12} {
		if got, err := ParseLimit(in); err != nil || got != want {
			t.Errorf("ParseLimit(%q) = %v, %v", in, got, err)
		}
	}
	if _, err := ParseLimit("many"); err == nil {
		t.Error("ParseLimit accepted a word that is not no limit")
	}
	var l Limit
	if err := json.Unmarshal([]byte(`"unlimited"`), &l); err != nil || !l.Unlimited() {
		t.Errorf("JSON \"unlimited\": %v %v", l, err)
	}
	if err := json.Unmarshal([]byte(`-1`), &l); err != nil || !l.Unlimited() {
		t.Errorf("JSON -1: %v %v", l, err)
	}
}

func TestEnvCanLiftTheTurnLimit(t *testing.T) {
	t.Setenv("CREW_MAX_TOTAL_TURNS", "unlimited")
	team, err := Parse([]byte(mockAgents), "env")
	if err != nil {
		t.Fatal(err)
	}
	if !team.Limits.MaxTotalTurns.Unlimited() || team.Sources["limits.max_total_turns"] != "env:CREW_MAX_TOTAL_TURNS" {
		t.Fatalf("max_total_turns %v from %s", team.Limits.MaxTotalTurns, team.Sources["limits.max_total_turns"])
	}
}

// The team editor writes unlimited as a plain word, which loads back.
func TestEditWritesUnlimited(t *testing.T) {
	out, err := Edit([]byte(mockAgents+"limits:\n  max_total_turns: 60\n"), []Change{{Path: []string{"limits", "max_total_turns"}, Value: "unlimited"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "  max_total_turns: unlimited\n") {
		t.Fatalf("edited file:\n%s", out)
	}
	team, err := Parse(out, "edited")
	if err != nil || !team.Limits.MaxTotalTurns.Unlimited() {
		t.Fatalf("edited file does not load as unlimited: %v", err)
	}
}

// workflow.apply is auto unless the work goes to a pull request, and only
// auto or off are accepted.
func TestApplyDefault(t *testing.T) {
	team, err := Parse([]byte(mockAgents), "apply")
	if err != nil || team.Workflow.Apply != ApplyAuto || team.Sources["workflow.apply"] != "default" {
		t.Fatalf("apply = %q (%s), %v", team.Workflow.Apply, team.Sources["workflow.apply"], err)
	}
	if err := team.Override("workflow.draft_pull_request", "true"); err != nil || team.Workflow.Apply != ApplyOff {
		t.Fatalf("with a pull request, apply = %q, %v", team.Workflow.Apply, err)
	}
	pr, err := Parse([]byte(mockAgents+"workflow:\n  draft_pull_request: true\n  apply: auto\n"), "both")
	if err != nil || pr.Workflow.Apply != ApplyAuto {
		t.Fatalf("an explicit apply: auto stays: %q, %v", pr.Workflow.Apply, err)
	}
	if _, err := Parse([]byte(mockAgents+"workflow:\n  apply: sometimes\n"), "bad"); err == nil || !strings.Contains(err.Error(), "workflow.apply") {
		t.Fatalf("apply: sometimes: %v", err)
	}
	if !strings.Contains(team.Effective(), "workflow.apply") {
		t.Error("crew config should show workflow.apply")
	}
}
