package config

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const globalDoc = `mcp_servers:
  proxmox:
    command: docker
    args: [run, -i, --rm, -e, PROXMOX_TOKEN_VALUE, ghcr.io/ry-ops/proxmox-mcp-server:3.1.2]
    env:
      PROXMOX_TOKEN_VALUE: ${PROXMOX_API_TOKEN}
    agents: [ops-lead, supervisor]   # an agent of some team, and a role
    allow: ["*"]
  proxmox-exec:
    command: crew
    args: [proxmox, mcp]
    env: {PROXMOX_HOST: pve01}
    timeout_seconds: 600
  github:
    url: https://api.githubcopilot.com/mcp/
    headers: {Authorization: "Bearer ${GITHUB_TOKEN}"}
  notes:
    command: notes-mcp
    local: true
`

func TestParseGlobal(t *testing.T) {
	g, err := ParseGlobal([]byte(globalDoc), "global.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if len(g.MCPServers) != 4 || g.MCPServers["github"].TimeoutSeconds != 60 || g.MCPServers["proxmox-exec"].TimeoutSeconds != 600 {
		t.Fatalf("servers %+v", g.MCPServers)
	}
	// An empty file, or only comments, has no servers.
	for _, doc := range []string{"", "# nothing yet\n"} {
		if g, err := ParseGlobal([]byte(doc), "global.yaml"); err != nil || len(g.MCPServers) != 0 {
			t.Errorf("%q: %v %v", doc, g.MCPServers, err)
		}
	}
	// A missing file too.
	if g, err := LoadGlobal(filepath.Join(t.TempDir(), "global.yaml")); err != nil || len(g.MCPServers) != 0 {
		t.Errorf("missing file: %v %v", g, err)
	}
	for doc, want := range map[string]string{
		"agents: {}\n": "field agents not found",
		"mcp_servers:\n  Bad_Name: {command: x}\n":                                "mcp_servers.Bad_Name: server names",
		"mcp_servers:\n  crew: {command: x}\n":                                    "not \"crew\"",
		"mcp_servers:\n  gh: {url: https://x/mcp, headers: {Authorization: t}}\n": "mcp_servers.gh.headers.Authorization",
		"mcp_servers:\n  gh: {command: x, env: {GITHUB_TOKEN: ghp_abc}}\n":        "secrets must be referenced",
		"mcp_servers:\n  gh: {command: x, timeout_seconds: 900}\n":                "timeout_seconds must be between 1 and 600",
	} {
		_, err := ParseGlobal([]byte(doc), "global.yaml")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", doc, err, want)
		}
	}
}

func TestAddGlobal(t *testing.T) {
	g, err := ParseGlobal([]byte(globalDoc), "/home/me/.config/crew/global.yaml")
	if err != nil {
		t.Fatal(err)
	}
	team, err := Parse([]byte(base+`mcp_servers:
  github: {command: github-mcp-server}
skip_global_mcp_servers: [notes]
`), "team.yaml")
	if err != nil {
		t.Fatal(err)
	}
	use := team.GlobalUse(g)
	if use["proxmox"] != "" || use["proxmox-exec"] != "" || !strings.Contains(use["github"], "its own github server") || !strings.Contains(use["notes"], "skipped") {
		t.Fatalf("use %q", use)
	}
	if added := strings.Join(team.AddGlobal(g), ","); added != "proxmox,proxmox-exec" {
		t.Fatalf("added %s", added)
	}
	if team.MCPServers["github"].Command != "github-mcp-server" {
		t.Error("the team's own github server was replaced")
	}
	if src := team.Sources["mcp_servers.proxmox"]; src != "global:/home/me/.config/crew/global.yaml" {
		t.Errorf("source %q", src)
	}
	team.MCPServers["proxmox"].Allow[0] = "changed"
	team.MCPServers["proxmox"].Env["PROXMOX_TOKEN_VALUE"] = "changed"
	if p := g.MCPServers["proxmox"]; p.Allow[0] != "*" || p.Env["PROXMOX_TOKEN_VALUE"] != "${PROXMOX_API_TOKEN}" {
		t.Error("changing the team's server changed the global one")
	}
	team.MCPServers["proxmox"].Allow[0], team.MCPServers["proxmox"].Env["PROXMOX_TOKEN_VALUE"] = "*", "${PROXMOX_API_TOKEN}"
	// The team still checks out: ops-lead is no agent of this team, and the
	// global servers it got are told apart from its own.
	if err := team.Validate(); err != nil {
		t.Fatalf("team with global servers: %v", err)
	}
	eff := team.Effective()
	if !regexp.MustCompile(`mcp_servers\.proxmox-exec\.stdio +crew proxmox mcp +\(global\.yaml\)`).MatchString(eff) ||
		!regexp.MustCompile(`mcp_servers\.github\.stdio +github-mcp-server +\(file\)`).MatchString(eff) {
		t.Errorf("effective:\n%s", eff)
	}
	// Loading again (a reload) keeps the global servers it already has.
	if again := team.GlobalUse(g); again["proxmox"] != "" {
		t.Errorf("a team with the global proxmox server goes without it: %q", again["proxmox"])
	}

	// "*" skips them all.
	all, _ := Parse([]byte(base+"skip_global_mcp_servers: [\"*\"]\n"), "team.yaml")
	if added := all.AddGlobal(g); len(added) != 0 {
		t.Errorf("skipped all, added %v", added)
	}
	if _, err := Parse([]byte(base+"skip_global_mcp_servers: [Proxmox]\n"), "team.yaml"); err == nil || !strings.Contains(err.Error(), "skip_global_mcp_servers") {
		t.Errorf("a bad name to skip: %v", err)
	}
}

func TestAddGlobalUnderLocalOnly(t *testing.T) {
	t.Setenv("CREW_ALLOW_LOCAL_EXEC", "1")
	g, err := ParseGlobal([]byte(globalDoc+`  local-http:
    url: http://127.0.0.1:9000/mcp
    local: true
  lan-http:
    url: http://192.168.1.5:9000/mcp
    local: true
`), "global.yaml")
	if err != nil {
		t.Fatal(err)
	}
	team, err := Parse([]byte(`schema_version: 1
data_policy: local_only
agents:
  planner: {backend: mock, permissions: plan}
  developer: {backend: mock, permissions: develop}
  reviewer: {backend: mock, permissions: review}
execution: {network: none}
`), "team.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if added := strings.Join(team.AddGlobal(g), ","); added != "local-http,notes" {
		t.Fatalf("a local_only team got %s", added)
	}
	use := team.GlobalUse(g)
	if !strings.Contains(use["proxmox"], "local_only") || !strings.Contains(use["lan-http"], "approved local endpoint") {
		t.Errorf("use %q", use)
	}
	if err := team.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestGlobalPath(t *testing.T) {
	dir := t.TempDir()
	for _, v := range []string{"APPDATA", "XDG_CONFIG_HOME", "HOME"} {
		t.Setenv(v, dir)
	}
	p, err := GlobalPath()
	if err != nil || filepath.Base(p) != "global.yaml" || filepath.Base(filepath.Dir(p)) != "crew" {
		t.Fatalf("%q %v", p, err)
	}
	os.MkdirAll(filepath.Dir(p), 0o700)
	os.WriteFile(p, []byte("mcp_servers:\n  x: {command: y}\n"), 0o600)
	if g, err := LoadGlobal(p); err != nil || g.MCPServers["x"] == nil || g.Path != p {
		t.Fatalf("%+v %v", g, err)
	}
}

// A settings page skips a server for every project, and uses it again, by
// writing the team file's skip_global_mcp_servers; null removes it.
func TestSkipGlobalEdit(t *testing.T) {
	out, err := Edit([]byte(base), []Change{{Path: []string{"skip_global_mcp_servers"}, Value: []any{"gh", "proxmox"}}})
	if err != nil {
		t.Fatal(err)
	}
	team, err := Parse(out, "team.yaml")
	if err != nil || strings.Join(team.SkipGlobalMCP, ",") != "gh,proxmox" {
		t.Fatalf("%v %v\n%s", team.SkipGlobalMCP, err, out)
	}
	out, err = Edit(out, []Change{{Path: []string{"skip_global_mcp_servers"}, Value: nil}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "skip_global") || string(out) != base {
		t.Fatalf("not removed:\n%s", out)
	}
}
