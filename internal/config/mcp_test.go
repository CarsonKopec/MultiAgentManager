package config

import (
	"strings"
	"testing"
)

func TestMCPServers(t *testing.T) {
	good := base + `mcp_servers:
  github:
    command: github-mcp-server
    args: [stdio, --toolsets, "repos,issues,pull_requests"]
    env:
      GITHUB_PERSONAL_ACCESS_TOKEN: ${GITHUB_PERSONAL_ACCESS_TOKEN}
      GITHUB_TOOLSETS: repos
    agents: [developer, reviewer]
    approve: ["merge_*"]
  jenkins:
    url: https://jenkins.example.com/mcp-server/mcp
    basic_auth:
      user: ${JENKINS_USER}
      password: ${JENKINS_API_TOKEN}
    allow: ["get*", "search*"]
    deny: [replayBuild]
`
	team, err := Parse([]byte(good), "t")
	if err != nil {
		t.Fatal(err)
	}
	gh := team.MCPServers["github"]
	if gh.TimeoutSeconds != 60 || gh.Transport() != "stdio" || !gh.ServesAgent("developer", "developer") || gh.ServesAgent("planner", "planner") {
		t.Fatalf("github server %+v", gh)
	}
	if refs := strings.Join(team.MCPServers["jenkins"].EnvRefs(), ","); refs != "JENKINS_USER,JENKINS_API_TOKEN" {
		t.Fatalf("refs %s", refs)
	}
	eff := team.Effective()
	if !strings.Contains(eff, "mcp_servers.jenkins.http") || !strings.Contains(eff, "JENKINS_API_TOKEN (references only)") {
		t.Fatalf("effective:\n%s", eff)
	}
	// The pinned snapshot keeps the servers.
	b, _, _ := team.Snapshot()
	back, err := FromSnapshot(b)
	if err != nil || back.MCPServers["jenkins"].BasicAuth.Password != "${JENKINS_API_TOKEN}" {
		t.Fatalf("snapshot: %v %+v", err, back.MCPServers)
	}

	bad := base + `mcp_servers:
  GitHub:
    command: x
  both:
    command: x
    url: http://localhost:1/mcp
  leaky:
    command: x
    env:
      GITHUB_PERSONAL_ACCESS_TOKEN: abcdefgh12345678
  header:
    url: https://api.example.com/mcp
    headers:
      Authorization: Bearer abcdefgh12345678
  pat:
    command: x
    args: [--token, ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa]
  basic:
    url: https://user:pw@jenkins.example.com/mcp-server/mcp
    basic_auth: {user: me, password: hunter2hunter2}
  who:
    command: x
    agents: [nobody]
    allow: ["[bad"]
    timeout_seconds: 900
`
	_, err = Parse([]byte(bad), "t")
	if err == nil {
		t.Fatal("expected errors")
	}
	for _, want := range []string{
		"mcp_servers.GitHub: server names",
		"mcp_servers.both: set either command or url",
		"mcp_servers.leaky.env.GITHUB_PERSONAL_ACCESS_TOKEN: secrets must be referenced",
		"mcp_servers.header.headers.Authorization: credentials must be referenced",
		"mcp_servers.pat.args[1]: looks like a literal secret",
		"mcp_servers.basic.url: do not put credentials in the URL",
		"mcp_servers.basic.basic_auth.password: reference the token",
		`mcp_servers.who.agents: "nobody"`,
		`mcp_servers.who.allow: "[bad"`,
		"mcp_servers.who.timeout_seconds",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in:\n%v", want, err)
		}
	}
}

func TestMCPServersUnderLocalOnly(t *testing.T) {
	t.Setenv("CREW_ALLOW_LOCAL_EXEC", "1")
	doc := `schema_version: 1
data_policy: local_only
agents:
  planner: {backend: mock, permissions: plan}
  developer: {backend: mock, permissions: develop}
  reviewer: {backend: mock, permissions: review}
execution: {network: none}
mcp_servers:
  cloud:
    url: https://ci.example.com/mcp-server/mcp
    local: true
  unmarked:
    command: some-server
  ok:
    url: http://127.0.0.1:8080/mcp-server/mcp
    local: true
`
	_, err := Parse([]byte(doc), "t")
	if err == nil {
		t.Fatal("expected errors")
	}
	msg := err.Error()
	if !strings.Contains(msg, "mcp_servers.cloud.url") || !strings.Contains(msg, "mcp_servers.unmarked: data_policy local_only") || strings.Contains(msg, "mcp_servers.ok") {
		t.Fatalf("got:\n%s", msg)
	}
}

func TestExpandEnv(t *testing.T) {
	t.Setenv("CREW_TEST_USER", "ci-bot")
	got, missing := ExpandEnv("Basic ${CREW_TEST_USER}:${CREW_TEST_UNSET_VAR}")
	if got != "Basic ci-bot:" || len(missing) != 1 || missing[0] != "CREW_TEST_UNSET_VAR" {
		t.Fatalf("%q %v", got, missing)
	}
}
