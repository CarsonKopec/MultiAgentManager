package config

import (
	"path/filepath"
	"strings"
	"testing"
)

const pluginTeam = `schema_version: 1
agents:
  lead: {backend: mock, role: supervisor}
  dev: {backend: mock, role: worker}
  check: {backend: mock, role: reviewer}
plugins:
  kds-studio:
    settings: {workspace: ../studio, api_key: KDS_KEY}
    servers:
      studio-dev:
        agents: [dev]
        approve: [studio_submit_*]
        deny: [studio_cancel_job]
        read_only: true
  bare:
  off:
    enabled: false
    settings: {workspace: x}
`

// The plugins section says which plugins a team uses, with their settings
// and any tightening; an entry with nothing under it counts as on.
func TestPluginsSection(t *testing.T) {
	tm, err := Parse([]byte(pluginTeam), "team.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(tm.PluginIDs(), ","); got != "bare,kds-studio,off" {
		t.Errorf("ids %s", got)
	}
	for id, on := range map[string]bool{"kds-studio": true, "bare": true, "off": false, "missing": false} {
		if tm.PluginOn(id) != on {
			t.Errorf("%s on = %v", id, !on)
		}
	}
	u := tm.Plugins["kds-studio"]
	if u.Settings["workspace"] != "../studio" || !u.Servers["studio-dev"].ReadOnly || u.Servers["studio-dev"].Deny[0] != "studio_cancel_job" {
		t.Errorf("kds-studio: %+v", u)
	}

	// Servers from a plugin are marked, and the effective configuration says so.
	tm.MCPServers = map[string]*MCPServer{"studio-dev": {Command: "kds-studio", TimeoutSeconds: 60}}
	tm.Sources["mcp_servers.studio-dev"] = PluginSource + "kds-studio"
	tm.Skills = []*Skill{{Name: "kds-studio/skills/video/SKILL.md", Plugin: "kds-studio", Agents: []string{"supervisor", "worker"}}}
	if tm.PluginOf("studio-dev") != "kds-studio" || tm.PluginOf("other") != "" {
		t.Error("PluginOf")
	}
	eff := tm.Effective()
	for _, want := range []string{
		"mcp_servers.studio-dev.stdio",
		"(plugin kds-studio)",
		"plugins.kds-studio.enabled",
		"plugins.kds-studio.settings.workspace",
		"plugins.kds-studio.mcp_servers",
		"plugins.off.enabled",
		"skills.kds-studio/skills/video/SKILL.md              supervisor, worker           (plugin kds-studio)",
		"plugins.kds-studio.mcp_servers                       studio-dev                   (plugin kds-studio)",
	} {
		if !strings.Contains(eff, want) {
			t.Errorf("effective configuration lacks %q:\n%s", want, eff)
		}
	}
	// A plugin's server keeps a global one of the same name out, and says why.
	g := &Global{MCPServers: map[string]*MCPServer{"studio-dev": {URL: "https://example.com/mcp"}}}
	if why := tm.GlobalUse(g)["studio-dev"]; why != "the kds-studio plugin this team enables has its own studio-dev server" {
		t.Errorf("global use: %q", why)
	}
}

func TestPluginsSectionProblems(t *testing.T) {
	bad := `schema_version: 1
agents:
  lead: {backend: mock, role: supervisor}
  dev: {backend: mock, role: worker}
  check: {backend: mock, role: reviewer}
plugins:
  Bad_Id: {}
  kds-studio:
    colour: blue
`
	if _, err := Parse([]byte(bad), "team.yaml"); err == nil || !strings.Contains(err.Error(), "colour") {
		t.Errorf("unknown field: %v", err)
	}
	bad = `schema_version: 1
agents:
  lead: {backend: mock, role: supervisor}
  dev: {backend: mock, role: worker}
  check: {backend: mock, role: reviewer}
plugins:
  Bad_Id: {}
  kds-studio:
    settings: {Workspace: x}
    servers:
      Studio_Dev: {}
      studio-dev:
        approve: ["[oops"]
        agents: [nobody]
`
	_, err := Parse([]byte(bad), "team.yaml")
	if err == nil {
		t.Fatal("want problems")
	}
	for _, want := range []string{
		"plugins.Bad_Id: plugin ids are",
		`plugins.kds-studio.settings: "Workspace" is not a setting name`,
		`plugins.kds-studio.servers: "Studio_Dev" is not an MCP server name`,
		`plugins.kds-studio.servers.studio-dev.approve: "[oops" is not a valid tool-name glob`,
		`plugins.kds-studio.servers.studio-dev.agents: "nobody" is neither an agent name nor a role`,
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("want %q in:\n%v", want, err)
		}
	}
}

// global.yaml lists the installed plugin folders: absolute, each once.
func TestGlobalPlugins(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "kds")
	g, err := ParseGlobal([]byte("plugins:\n  - "+dir+"\n"), "global.yaml")
	if err != nil || len(g.Plugins) != 1 || g.Plugins[0] != dir {
		t.Fatalf("%+v %v", g, err)
	}
	if _, err := ParseGlobal([]byte("plugins: [relative/kds]\n"), "global.yaml"); err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Errorf("relative: %v", err)
	}
	if _, err := ParseGlobal([]byte("plugins:\n  - "+dir+"\n  - "+dir+"\n"), "global.yaml"); err == nil {
		t.Error("a folder listed twice must be refused")
	}
}
