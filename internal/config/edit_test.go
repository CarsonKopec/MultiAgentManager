package config

import (
	"strings"
	"testing"
)

const editable = `# Team for this repository.
schema_version: 1

agents:
  planner:
    backend: claude-code   # plans
    model: opus
  developer:
    backend: codex
  reviewer:
    backend: gemini-cli

workflow:
  draft_pull_request: true
  checks:
    - go test ./...
    - go vet ./...

limits:
  max_review_revisions: 3 # keep it short
  max_total_turns: 60
`

func edit(t *testing.T, text string, changes ...Change) string {
	t.Helper()
	out, err := Edit([]byte(text), changes)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(out, "edited"); err != nil {
		t.Fatalf("the edited file is invalid: %v\n%s", err, out)
	}
	return string(out)
}

func TestEditReplacesAValueAndKeepsComments(t *testing.T) {
	got := edit(t, editable, Change{Path: []string{"limits", "max_review_revisions"}, Value: float64(5)},
		Change{Path: []string{"agents", "planner", "backend"}, Value: "codex"})
	want := strings.Replace(editable, "max_review_revisions: 3 # keep it short", "max_review_revisions: 5 # keep it short", 1)
	want = strings.Replace(want, "    backend: claude-code   # plans", "    backend: codex # plans", 1)
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestEditAddsKeysAndSections(t *testing.T) {
	got := edit(t, editable,
		Change{Path: []string{"limits", "max_run_minutes"}, Value: float64(90)},
		Change{Path: []string{"workflow", "ci", "on_failure"}, Value: "auto"},
		Change{Path: []string{"workflow", "ci", "required"}, Value: []any{"build", "test"}},
		Change{Path: []string{"execution", "mode"}, Value: "local"},
		Change{Path: []string{"agents", "reviewer", "options", "gate"}, Value: "minor"})
	for _, want := range []string{
		"  max_total_turns: 60\n  max_run_minutes: 90\n",
		"    - go vet ./...\n  ci:\n    on_failure: auto\n    required: [build, test]\n\nlimits:",
		"execution:\n  mode: local\n",
		"    backend: gemini-cli\n    options:\n      gate: minor\n\nworkflow:",
		"# Team for this repository.\nschema_version: 1\n\nagents:",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	team, _ := Parse([]byte(got), "x")
	if team.Workflow.CI.OnFailure != "auto" || strings.Join(team.Workflow.CI.Required, ",") != "build,test" || team.Limits.MaxRunMinutes != 90 {
		t.Fatalf("parsed: %+v %+v", team.Workflow.CI, team.Limits)
	}
}

func TestEditReplacesAListAndRemovesKeys(t *testing.T) {
	got := edit(t, editable,
		Change{Path: []string{"workflow", "checks"}, Value: []any{"make test"}},
		Change{Path: []string{"agents", "planner", "model"}, Value: nil},
		Change{Path: []string{"limits", "max_cost_usd"}, Value: nil})
	if !strings.Contains(got, "  draft_pull_request: true\n  checks: [make test]\n\nlimits:") {
		t.Fatalf("list not replaced:\n%s", got)
	}
	if strings.Contains(got, "model: opus") || !strings.Contains(got, "    backend: claude-code   # plans\n  developer:") {
		t.Fatalf("model not removed cleanly:\n%s", got)
	}
}

func TestEditQuotesAndKeepsLineEndings(t *testing.T) {
	crlf := strings.ReplaceAll(editable, "\n", "\r\n")
	got := edit(t, crlf, Change{Path: []string{"publish", "base"}, Value: "true"},
		Change{Path: []string{"agents", "developer", "instructions"}, Value: "line one\nline two: yes"})
	if strings.Count(got, "\n") != strings.Count(got, "\r\n") {
		t.Fatal("line endings changed")
	}
	team, _ := Parse([]byte(got), "x")
	if team.Publish.Base != "true" || team.Agents["developer"].Instructions != "line one\nline two: yes" {
		t.Fatalf("publish.base %q, instructions %q", team.Publish.Base, team.Agents["developer"].Instructions)
	}
}

func TestEditMCPServers(t *testing.T) {
	// Adding a server: each field is one change, maps become blocks.
	got := edit(t, editable,
		Change{Path: []string{"mcp_servers", "jenkins", "url"}, Value: "https://jenkins.example.com/mcp-server/mcp"},
		Change{Path: []string{"mcp_servers", "jenkins", "basic_auth"}, Value: map[string]any{"user": "${JENKINS_USER}", "password": "${JENKINS_API_TOKEN}"}},
		Change{Path: []string{"mcp_servers", "jenkins", "allow"}, Value: []any{"get*", "whoAmI"}},
		Change{Path: []string{"mcp_servers", "github", "command"}, Value: "github-mcp-server"},
		Change{Path: []string{"mcp_servers", "github", "env"}, Value: map[string]any{"GITHUB_PERSONAL_ACCESS_TOKEN": "${GITHUB_PERSONAL_ACCESS_TOKEN}"}},
	)
	want := `mcp_servers:
  jenkins:
    url: https://jenkins.example.com/mcp-server/mcp
    basic_auth:
      password: ${JENKINS_API_TOKEN}
      user: ${JENKINS_USER}
    allow: [get*, whoAmI]
  github:
    command: github-mcp-server
    env:
      GITHUB_PERSONAL_ACCESS_TOKEN: ${GITHUB_PERSONAL_ACCESS_TOKEN}
`
	if !strings.HasSuffix(got, want) {
		t.Fatalf("got:\n%s", got)
	}
	team, _ := Parse([]byte(got), "x")
	if j := team.MCPServers["jenkins"]; j == nil || j.BasicAuth == nil || j.BasicAuth.Password != "${JENKINS_API_TOKEN}" || team.MCPServers["github"].Env["GITHUB_PERSONAL_ACCESS_TOKEN"] == "" {
		t.Fatalf("parsed: %+v", team.MCPServers)
	}

	// Replacing a map rewrites its block; an empty map or nil removes it.
	got = edit(t, got,
		Change{Path: []string{"mcp_servers", "github", "env"}, Value: map[string]any{"GITHUB_TOKEN": "${GH_TOKEN}", "GITHUB_TOOLSETS": "repos,issues"}},
		Change{Path: []string{"mcp_servers", "jenkins", "allow"}, Value: nil},
	)
	if !strings.Contains(got, "    env:\n      GITHUB_TOKEN: ${GH_TOKEN}\n      GITHUB_TOOLSETS: repos,issues\n") || strings.Contains(got, "allow:") || strings.Contains(got, "GITHUB_PERSONAL_ACCESS_TOKEN") {
		t.Fatalf("got:\n%s", got)
	}
	got = edit(t, got, Change{Path: []string{"mcp_servers", "github", "env"}, Value: map[string]any{}}, Change{Path: []string{"mcp_servers", "jenkins"}, Value: nil})
	if strings.Contains(got, "jenkins") || strings.Contains(got, "env:") || !strings.HasSuffix(got, "mcp_servers:\n  github:\n    command: github-mcp-server\n") {
		t.Fatalf("got:\n%s", got)
	}
	if _, err := Edit([]byte(editable), []Change{{Path: []string{"mcp_servers", "x", "env"}, Value: map[string]any{"A": map[string]any{"b": 1}}}}); err == nil {
		t.Fatal("nested maps must be refused")
	}
}

func TestEditEmptySectionAndFile(t *testing.T) {
	got := edit(t, editable+"inference:\n", Change{Path: []string{"inference", "max_concurrent_requests_per_ollama_endpoint"}, Value: float64(2)})
	if !strings.HasSuffix(got, "inference:\n  max_concurrent_requests_per_ollama_endpoint: 2\n") {
		t.Fatalf("got:\n%s", got)
	}
	out, err := Edit(nil, []Change{{Path: []string{"limits", "max_total_turns"}, Value: float64(10)}})
	if err != nil || string(out) != "limits:\n  max_total_turns: 10\n" {
		t.Fatalf("empty file: %v %q", err, out)
	}
	if _, err := Edit([]byte("limits: {max_total_turns: 5}\n"), []Change{{Path: []string{"limits", "max_total_turns"}, Value: float64(6)}}); err == nil {
		t.Fatal("flow mappings must be refused")
	}
}
