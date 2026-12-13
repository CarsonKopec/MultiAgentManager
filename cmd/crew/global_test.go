package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"crew/internal/config"
)

const globalTeam = `schema_version: 1
agents:
  lead: {backend: mock, role: supervisor}
  developer: {backend: mock, role: worker}
  reviewer: {backend: mock, role: reviewer}
mcp_servers:
  jenkins: {url: https://jenkins.example.com/mcp-server/mcp}
`

// The servers for every project, written through the API the settings
// pages use, reach every team that crew loads.
func TestGlobalTools(t *testing.T) {
	serverEnv(t)
	api := newAPIServer(nil)
	call := func(method string, params any) (*teamInfo, error) {
		b, _ := json.Marshal(params)
		res, err := api.handle(method, b)
		if err != nil {
			return nil, err
		}
		return res.(*teamInfo), nil
	}
	info, err := call("global_tools", nil)
	if err != nil || info.Exists || !info.Valid || len(info.Team.MCPServers) != 0 {
		t.Fatalf("before any: %+v %v", info, err)
	}
	add := []config.Change{
		{Path: []string{"mcp_servers", "proxmox-exec", "command"}, Value: "crew"},
		{Path: []string{"mcp_servers", "proxmox-exec", "args"}, Value: []any{"proxmox", "mcp"}},
		{Path: []string{"mcp_servers", "proxmox-exec", "env"}, Value: map[string]any{"PROXMOX_HOST": "pve01"}},
		{Path: []string{"mcp_servers", "proxmox-exec", "allow"}, Value: []any{"*"}},
		{Path: []string{"mcp_servers", "proxmox-exec", "timeout_seconds"}, Value: 600},
		{Path: []string{"mcp_servers", "jenkins", "url"}, Value: "https://other.example.com/mcp"},
		{Path: []string{"mcp_servers", "gh", "url"}, Value: "https://api.githubcopilot.com/mcp/"},
		{Path: []string{"mcp_servers", "gh", "headers"}, Value: map[string]any{"Authorization": "Bearer ${GITHUB_TOKEN}"}},
	}
	info, err = call("set_global_tools", map[string]any{"changes": add})
	if err != nil {
		t.Fatal(err)
	}
	if !info.Exists || !info.Valid || len(info.Team.MCPServers) != 3 || info.Team.MCPServers["proxmox-exec"].TimeoutSeconds != 600 {
		t.Fatalf("after adding: %+v", info)
	}
	data, _ := os.ReadFile(info.Path)
	if !strings.HasPrefix(string(data), "# MCP servers every project's team can use") {
		t.Errorf("global.yaml:\n%s", data)
	}
	var reason string
	for _, k := range info.Env.Keys {
		if k.Name == "GITHUB_TOKEN" {
			reason = k.Team
		}
	}
	if reason != "needed by the gh MCP server (every project)" {
		t.Errorf("GITHUB_TOKEN: %q", reason)
	}

	// A change that does not check out is refused, and nothing is written;
	// so is one over a file that changed since it was read.
	if _, err := call("set_global_tools", map[string]any{"changes": []config.Change{{Path: []string{"mcp_servers", "gh", "headers"}, Value: map[string]any{"Authorization": "Bearer ghp_0123456789abcdefghijABCDEFGHIJ012345"}}}}); err == nil || !strings.Contains(err.Error(), "every project") {
		t.Errorf("a literal token: %v", err)
	}
	if _, err := call("set_global_tools", map[string]any{"if_hash": "stale", "changes": add[:1]}); err == nil || !strings.Contains(err.Error(), "changed on disk") {
		t.Errorf("a stale hash: %v", err)
	}
	if again, _ := os.ReadFile(info.Path); string(again) != string(data) {
		t.Error("a refused change was written")
	}

	// A team gets the servers it has no server of its own for.
	dir := t.TempDir()
	path := filepath.Join(dir, "team.yaml")
	os.WriteFile(path, []byte(globalTeam), 0o600)
	team, err := loadTeam(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if team.MCPServers["proxmox-exec"] == nil || team.MCPServers["gh"] == nil || team.MCPServers["jenkins"].URL != "https://jenkins.example.com/mcp-server/mcp" {
		t.Fatalf("team servers: %v", team.MCPServers)
	}
	// The team's settings page shows them, and which it goes without; its
	// own servers stay its own.
	ti, err := readTeam(path)
	if err != nil || ti.Global == nil || len(ti.Global.Servers) != 3 || !strings.Contains(ti.Global.Unused["jenkins"], "its own jenkins") || ti.Team.MCPServers["gh"] != nil {
		t.Fatalf("team page: %+v %v", ti.Global, err)
	}
	os.WriteFile(path, []byte(globalTeam+"skip_global_mcp_servers: [gh]\n"), 0o600)
	if team, _ = loadTeam(path, nil); team.MCPServers["gh"] != nil || team.MCPServers["proxmox-exec"] == nil {
		t.Errorf("skipping gh: %v", team.MCPServers)
	}

	// A broken file for every project stops runs with a clear reason,
	// rather than running without the servers.
	os.WriteFile(info.Path, []byte("mcp_servers:\n  Bad: {command: x}\n"), 0o600)
	if _, err := loadTeam(path, nil); err == nil || !strings.Contains(err.Error(), "MCP servers for every project") || !strings.Contains(err.Error(), "mcp_servers.Bad") {
		t.Errorf("a broken global.yaml: %v", err)
	}
	if info, err := call("global_tools", nil); err != nil || info.Valid || len(info.Problems) == 0 {
		t.Errorf("the settings page of a broken file: %+v %v", info, err)
	}
}
