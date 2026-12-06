package config

import (
	"strings"
	"testing"
)

func TestResearcherRole(t *testing.T) {
	y := strings.Replace(base, "agents:\n", "agents:\n  researcher:\n    backend: claude-code\n", 1)
	team, err := Parse([]byte(y), "x")
	if err != nil {
		t.Fatal(err)
	}
	r := team.Agents["researcher"]
	if r.Role != RoleResearcher || r.Permissions != PermResearch {
		t.Errorf("researcher role %q, permissions %q", r.Role, r.Permissions)
	}
	// The team file's order is kept.
	if got := strings.Join(team.AgentOrder, ","); got != "researcher,planner,developer,reviewer" {
		t.Errorf("agent order %s", got)
	}
	// A team works without a researcher; several are allowed.
	y = strings.Replace(base, "agents:\n", "agents:\n  scout:\n    backend: codex\n    role: researcher\n  librarian:\n    backend: gemini-cli\n    role: researcher\n", 1)
	if team, err = Parse([]byte(y), "x"); err != nil {
		t.Fatal(err)
	}
	if got := team.AgentsByRole(RoleResearcher); len(got) != 2 {
		t.Errorf("researchers: %v", got)
	}
}

func TestResearchProfileGoesWithTheRole(t *testing.T) {
	for _, tc := range []struct{ agent, want string }{
		{"  researcher:\n    backend: codex\n    permissions: plan\n", "the researcher role and the research profile go together"},
		{"  helper:\n    backend: codex\n    role: planner\n    permissions: research\n", "the researcher role and the research profile go together"},
		{"  researcher:\n    backend: codex\n    permissions: develop\n", "only developer agents may use the develop profile"},
		{"  helper:\n    backend: codex\n    role: scout\n", "unknown role \"scout\" (planner, developer, reviewer, researcher)"},
		{"  researcher:\n    backend: coderabbit\n", "coderabbit only reviews code"},
	} {
		_, err := Parse([]byte(strings.Replace(base, "agents:\n", "agents:\n"+tc.agent, 1)), "x")
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: got %v, want %q", tc.agent, err, tc.want)
		}
	}
}
