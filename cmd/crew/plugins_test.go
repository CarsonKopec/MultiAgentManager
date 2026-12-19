package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"crew/internal/config"
	"crew/internal/doctor"
)

const pluginTestTeam = `schema_version: 1
agents:
  lead: {backend: mock, role: supervisor}
  developer: {backend: mock, role: worker}
  reviewer: {backend: mock, role: reviewer}
`

// kdsPlugin is the copy of KDS Studio's manifest the plugin package tests use.
func kdsPlugin(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("..", "..", "internal", "plugin", "testdata", "kds-studio"))
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// secretPlugin is a plugin with a secret setting.
func secretPlugin(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	m := `schema_version: 1
id: vault
name: Vault tools
version: 1.0.0
settings:
  token: {label: API token, type: secret, default: VAULT_TOKEN}
mcp_servers:
  vault:
    url: https://vault.example.com/mcp
    headers: {Authorization: "Bearer ${settings.token}"}
    approve: ["*"]
`
	if err := os.WriteFile(filepath.Join(dir, "crew-plugin.yaml"), []byte(m), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// pluginProject is a folder with a team file; it returns the file.
func pluginProject(t *testing.T, team string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "team.yaml")
	if err := os.WriteFile(path, []byte(team), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// crewOut runs a crew plugins command and returns what it printed.
func crewOut(t *testing.T, args ...string) (string, error) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	done := make(chan string)
	go func() {
		var b bytes.Buffer
		io.Copy(&b, r)
		done <- b.String()
	}()
	err = cmdPlugins(args)
	w.Close()
	os.Stdout = old
	return <-done, err
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Installing a plugin lists it on this computer and changes no team;
// enabling it for a team shows its servers and their policy first and
// needs --yes when crew cannot ask; then the team gets its servers.
func TestPluginsCLI(t *testing.T) {
	serverEnv(t)
	stdinTTY = func() bool { return false }
	t.Cleanup(func() { stdinTTY = func() bool { return false } })
	kds := kdsPlugin(t)
	team := pluginProject(t, pluginTestTeam)

	out, err := crewOut(t, "list")
	if err != nil || !strings.Contains(out, "No plugins are installed") {
		t.Fatalf("empty list: %v\n%s", err, out)
	}
	out, err = crewOut(t, "add", kds)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"KDS Studio", "studio-dev", "studio_submit_job", "Installed kds-studio"} {
		if !strings.Contains(out, want) {
			t.Errorf("add output lacks %q:\n%s", want, out)
		}
	}
	gpath, _ := config.GlobalPath()
	if g := readFile(t, gpath); !strings.Contains(g, kds) {
		t.Errorf("global.yaml:\n%s", g)
	}
	if readFile(t, team) != pluginTestTeam {
		t.Error("adding a plugin must not change a team")
	}
	if _, err := crewOut(t, "add", kds); err != nil {
		t.Errorf("adding it again is fine: %v", err)
	}

	// Without --yes (and no terminal to ask on) nothing changes.
	out, err = crewOut(t, "enable", "kds-studio", "--team", team, "--set", "workspace=studio")
	if err == nil || !strings.Contains(err.Error(), "--yes") || !strings.Contains(out, "studio-plan") || !strings.Contains(out, "studio_request_approval") {
		t.Fatalf("enable without --yes: %v\n%s", err, out)
	}
	if readFile(t, team) != pluginTestTeam {
		t.Fatal("enable without --yes changed the team file")
	}
	if _, err := crewOut(t, "enable", "kds-studio", "--team", team, "--set", "colour=blue", "--yes"); err == nil || !strings.Contains(err.Error(), `no setting "colour"`) {
		t.Errorf("unknown setting: %v", err)
	}
	if _, err := crewOut(t, "enable", "nope", "--team", team, "--yes"); err == nil || !strings.Contains(err.Error(), "no plugin nope is installed") {
		t.Errorf("unknown plugin: %v", err)
	}

	if _, err := crewOut(t, "enable", "kds-studio", "--team", team, "--set", "workspace=studio", "--yes"); err != nil {
		t.Fatal(err)
	}
	text := readFile(t, team)
	if !strings.HasPrefix(text, pluginTestTeam) || !strings.Contains(text, "plugins:\n  kds-studio:\n    enabled: true\n    settings:\n      workspace: studio\n") {
		t.Fatalf("team file after enabling:\n%s", text)
	}
	loaded, err := loadTeam(team, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.MCPServers) != 3 || loaded.PluginOf("studio-review") != "kds-studio" || loaded.MCPServers["studio-dev"].Env["KDS_WORKSPACE"] != filepath.Join(filepath.Dir(team), "studio") || len(loaded.Skills) != 3 {
		t.Fatalf("loaded: %+v %+v", loaded.MCPServers, loaded.Skills)
	}
	out, err = crewOut(t, "list", "--team", team)
	if err != nil || !strings.Contains(out, "enabled") {
		t.Errorf("list: %v\n%s", err, out)
	}

	// Off keeps the settings; the team goes without the servers.
	if _, err := crewOut(t, "disable", "kds-studio", "--team", team); err != nil {
		t.Fatal(err)
	}
	if text := readFile(t, team); !strings.Contains(text, "enabled: false") || !strings.Contains(text, "workspace: studio") {
		t.Fatalf("after disabling:\n%s", text)
	}
	if loaded, err := loadTeam(team, nil); err != nil || len(loaded.MCPServers) != 0 {
		t.Fatalf("disabled: %v %v", err, loaded.MCPServers)
	}
	if _, err := crewOut(t, "enable", "kds-studio", "--team", team, "--yes"); err != nil {
		t.Fatal(err)
	}
	if text := readFile(t, team); !strings.Contains(text, "enabled: true") || !strings.Contains(text, "workspace: studio") {
		t.Fatalf("enabling again keeps the settings:\n%s", text)
	}

	// Removing it from this computer leaves a team that enables it unable to load.
	if _, err := crewOut(t, "remove", "kds-studio"); err != nil {
		t.Fatal(err)
	}
	if _, err := loadTeam(team, nil); err == nil || !strings.Contains(err.Error(), "no plugin with id kds-studio is installed") {
		t.Fatalf("after removing: %v", err)
	}
	if _, err := crewOut(t, "remove", "kds-studio"); err == nil {
		t.Error("removing it twice")
	}
}

// A plugin server named like one of the team's own is refused, and the
// team file stays as it was.
func TestPluginsEnableClash(t *testing.T) {
	serverEnv(t)
	stdinTTY = func() bool { return false }
	own := pluginTestTeam + "mcp_servers:\n  studio-dev: {url: https://example.com/mcp}\n"
	team := pluginProject(t, own)
	if _, err := crewOut(t, "add", kdsPlugin(t)); err != nil {
		t.Fatal(err)
	}
	_, err := crewOut(t, "enable", "kds-studio", "--team", team, "--yes")
	if err == nil || !strings.Contains(err.Error(), "so does this team file (mcp_servers.studio-dev)") {
		t.Fatalf("%v", err)
	}
	if readFile(t, team) != own {
		t.Fatal("the team file changed")
	}
}

// A secret setting takes the name of an environment variable; a pasted
// secret is refused without being written or repeated.
func TestPluginsEnableSecret(t *testing.T) {
	serverEnv(t)
	stdinTTY = func() bool { return false }
	team := pluginProject(t, pluginTestTeam)
	if _, err := crewOut(t, "add", secretPlugin(t)); err != nil {
		t.Fatal(err)
	}
	const secret = "sk-ant-api03-Zx8Qm2Lr7Tn4Vb6Wc1Yd3Ue5Kf9Hg0Jp"
	out, err := crewOut(t, "enable", "vault", "--team", team, "--set", "token="+secret, "--yes")
	if err == nil || !strings.Contains(err.Error(), "is a secret setting") {
		t.Fatalf("%v", err)
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(out, secret) || strings.Contains(readFile(t, team), secret) {
		t.Fatal("the secret was repeated or written")
	}
	out, err = crewOut(t, "enable", "vault", "--team", team, "--set", "token=MY_VAULT_TOKEN", "--yes")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readFile(t, team), "token: MY_VAULT_TOKEN") || !strings.Contains(out, "crew keys set MY_VAULT_TOKEN") {
		t.Errorf("team:\n%s\noutput:\n%s", readFile(t, team), out)
	}
	loaded, err := loadTeam(team, nil)
	if err != nil {
		t.Fatal(err)
	}
	if h := loaded.MCPServers["vault"].Headers["Authorization"]; h != "Bearer ${MY_VAULT_TOKEN}" {
		t.Errorf("header %q", h)
	}
	if why := teamKeyRefs(loaded)["MY_VAULT_TOKEN"]; !strings.Contains(why, "vault") {
		t.Errorf("crew keys should list the variable as needed: %q", why)
	}
}

// The Plugins page's methods: list, add, enable with settings, settings,
// disable, remove.
func TestPluginsAPI(t *testing.T) {
	serverEnv(t)
	api := newAPIServer(nil)
	call := func(method string, params any) (any, error) {
		b, _ := json.Marshal(params)
		return api.handle(method, b)
	}
	team := pluginProject(t, pluginTestTeam)
	res, err := call("plugins", map[string]any{"path": team})
	if err != nil {
		t.Fatal(err)
	}
	list := res.(*pluginsResult)
	if len(list.Plugins) != 0 || !list.TeamExists || list.TeamHash == "" {
		t.Fatalf("before: %+v", list)
	}
	if _, err := call("add_plugin", map[string]any{"dir": t.TempDir()}); err == nil || !strings.Contains(err.Error(), "crew-plugin.yaml") {
		t.Errorf("a folder without a manifest: %v", err)
	}
	res, err = call("add_plugin", map[string]any{"dir": kdsPlugin(t)})
	if err != nil {
		t.Fatal(err)
	}
	if p := res.(*pluginInfo); p.ID != "kds-studio" || len(p.Servers) != 3 || p.Enabled {
		t.Fatalf("added: %+v", p)
	}

	res, err = call("plugins", map[string]any{"path": team})
	if err != nil {
		t.Fatal(err)
	}
	list = res.(*pluginsResult)
	if len(list.Plugins) != 1 || list.Plugins[0].Enabled || list.Plugins[0].Listed {
		t.Fatalf("listed: %+v", list.Plugins)
	}
	var dev *serverInfo
	for _, s := range list.Plugins[0].Servers {
		if s.Name == "studio-dev" {
			dev = s
		}
	}
	if dev == nil || !strings.Contains(strings.Join(dev.Allow, ","), "studio_submit_job") || !dev.Local || strings.Join(dev.Agents, ",") != "worker" {
		t.Fatalf("studio-dev: %+v", dev)
	}

	// Settings for a plugin the team does not use leave it off.
	res, err = call("set_plugin_settings", map[string]any{"path": team, "id": "kds-studio", "if_hash": list.TeamHash, "settings": map[string]string{"workspace": "studio"}})
	if err != nil {
		t.Fatal(err)
	}
	list = res.(*pluginsResult)
	if p := list.Plugins[0]; p.Enabled || !p.Listed || !strings.Contains(readFile(t, team), "enabled: false") {
		t.Fatalf("settings alone turned it on: %+v\n%s", p, readFile(t, team))
	}

	// The team file changed since it was read: refused.
	if _, err := call("enable_plugin", map[string]any{"path": team, "id": "kds-studio", "if_hash": "stale"}); err == nil {
		t.Error("a stale hash must be refused")
	}
	res, err = call("enable_plugin", map[string]any{"path": team, "id": "kds-studio", "if_hash": list.TeamHash, "settings": map[string]string{"workspace": "studio"}})
	if err != nil {
		t.Fatal(err)
	}
	list = res.(*pluginsResult)
	if p := list.Plugins[0]; !p.Enabled || len(p.Problems) > 0 {
		t.Fatalf("enabled: %+v", p)
	}
	if text := readFile(t, team); !strings.Contains(text, "workspace: studio") {
		t.Fatalf("team:\n%s", text)
	}

	res, err = call("set_plugin_settings", map[string]any{"path": team, "id": "kds-studio", "if_hash": list.TeamHash, "settings": map[string]string{"workspace": "other", "command": "C:/tools/kds-studio.exe"}})
	if err != nil {
		t.Fatal(err)
	}
	list = res.(*pluginsResult)
	if text := readFile(t, team); !strings.Contains(text, "workspace: other") || !strings.Contains(text, "command: C:/tools/kds-studio.exe") {
		t.Fatalf("team:\n%s", text)
	}

	res, err = call("disable_plugin", map[string]any{"path": team, "id": "kds-studio", "if_hash": list.TeamHash})
	if err != nil {
		t.Fatal(err)
	}
	if p := res.(*pluginsResult).Plugins[0]; p.Enabled || !p.Listed {
		t.Fatalf("disabled: %+v", p)
	}

	res, err = call("remove_plugin", map[string]any{"id": "kds-studio"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	if !strings.Contains(string(b), "kds-studio") {
		t.Errorf("removed: %s", b)
	}
	res, _ = call("plugins", map[string]any{"path": team})
	if list := res.(*pluginsResult); len(list.Plugins) != 0 || len(list.Missing) != 0 {
		t.Errorf("after removing a plugin the team turned off: %+v", list)
	}
}

// crew doctor runs the health check of each plugin the team enables and
// names its servers and skills; a plugin whose check fails fails the setup.
func TestPluginsDoctorChecks(t *testing.T) {
	serverEnv(t)
	stdinTTY = func() bool { return false }
	team := pluginProject(t, pluginTestTeam)
	if _, err := crewOut(t, "add", kdsPlugin(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := crewOut(t, "enable", "kds-studio", "--team", team, "--set", "command=crew-no-such-program", "--yes"); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(team)
	if err != nil {
		t.Fatal(err)
	}
	applyErr := addPlugins(loaded, team)
	if applyErr != nil {
		t.Fatal(applyErr)
	}
	rep := &doctor.Report{OK: true}
	checkPlugins(context.Background(), rep, loaded, team, applyErr)
	if rep.OK || len(rep.Checks) != 1 {
		t.Fatalf("checks: %+v", rep.Checks)
	}
	c := rep.Checks[0]
	for _, want := range []string{"crew-no-such-program is not on PATH", "servers studio-dev, studio-plan, studio-review", "skills kds-studio/skills/kds-video-production/SKILL.md", "crew plugins doctor kds-studio"} {
		if !strings.Contains(c.Detail, want) {
			t.Errorf("detail lacks %q: %s", want, c.Detail)
		}
	}
	if c.Area != "plugins" || c.Name != "kds-studio 0.3.0" || c.Status != "fail" {
		t.Errorf("check %+v", c)
	}

	// A team that enables a plugin this computer lacks fails too.
	missing := pluginProject(t, pluginTestTeam+"plugins:\n  other-tool:\n")
	m, _ := config.Load(missing)
	err = addPlugins(m, missing)
	rep = &doctor.Report{OK: true}
	checkPlugins(context.Background(), rep, m, missing, err)
	var found bool
	for _, c := range rep.Checks {
		if c.Name == "other-tool" && c.Status == "fail" && strings.Contains(c.Detail, "no plugin with id other-tool is installed") {
			found = true
		}
	}
	if rep.OK || !found {
		t.Errorf("missing plugin: %+v", rep.Checks)
	}
}
