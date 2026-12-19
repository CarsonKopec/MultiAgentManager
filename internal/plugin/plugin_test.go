package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"crew/internal/config"
	"crew/internal/integrations"
)

// kdsDir is a copy of the manifest KDS Studio ships.
func kdsDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("testdata", "kds-studio"))
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

const demoManifest = `schema_version: 1
id: demo
name: Demo
version: 1.0.0
description: A test plugin.
settings:
  workspace: {label: Workspace, type: path, required: true}
  command: {label: Command, type: command, default: demo-tool}
  token: {label: API token, type: secret, default: DEMO_TOKEN}
skills:
  - path: skills/demo/SKILL.md
    agents: [planner, worker]
mcp_servers:
  demo:
    command: "${settings.command}"
    args: [serve, --dir, "${settings.workspace}"]
    env: {DEMO_TOKEN: "${settings.token}", DEMO_HOME: "${plugin_dir}"}
    local: true
    allow: [demo_read_*]
    approve: [demo_write]
`

// writePlugin makes a plugin folder with the manifest and a skill file.
func writePlugin(t *testing.T, manifest string) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		ManifestFile:           manifest,
		"skills/demo/SKILL.md": "---\nname: demo\n---\n# Using demo\n\nCall demo_read_status first.\n",
	}
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func team(t *testing.T, y string) *config.Team {
	t.Helper()
	tm, err := config.Parse([]byte("schema_version: 1\nagents:\n  lead: {backend: mock, role: supervisor}\n  dev: {backend: mock, role: worker}\n  check: {backend: mock, role: reviewer}\n"+y), "team.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return tm
}

func installed(t *testing.T, dirs ...string) *Installed {
	t.Helper()
	in := LoadInstalled(dirs)
	for _, b := range in.Broken {
		t.Fatalf("%s: %s", b.Dir, b.Err)
	}
	return in
}

// The manifest KDS Studio ships loads, and with its defaults gives the three
// studio servers, each for one kind of agent.
func TestLoadKDSManifest(t *testing.T) {
	dir := kdsDir(t)
	m, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if m.ID != "kds-studio" || m.Name != "KDS Studio" || m.Version != "0.3.0" || m.Dir != dir {
		t.Fatalf("manifest: %+v", m)
	}
	if !slices.Equal(m.SettingOrder, []string{"workspace", "command"}) {
		t.Errorf("setting order %v", m.SettingOrder)
	}
	if m.DocsPath() != filepath.Join(dir, "README.md") {
		t.Errorf("docs %q", m.DocsPath())
	}
	if len(m.Skills) != 1 || !slices.Equal(m.Skills[0].Agents, []string{"supervisor", "worker", "reviewer"}) {
		t.Errorf("skills %+v", m.Skills[0])
	}
	// The files in the skill's folder come with it.
	if got := m.SkillFiles(m.Skills[0].Path); !slices.Equal(got, []string{"skills/kds-video-production/examples/demo.yaml", "skills/kds-video-production/references/review-checklist.md"}) {
		t.Errorf("skill files %v", got)
	}
	vals, p := m.Resolve(nil, t.TempDir())
	if len(p) > 0 || vals["workspace"] != dir || vals["command"] != "kds-studio" {
		t.Fatalf("defaults: %v %v", vals, p)
	}
	servers := m.Servers(vals)
	want := map[string]string{"studio-plan": "supervisor", "studio-dev": "worker", "studio-review": "reviewer"}
	if len(servers) != len(want) {
		t.Fatalf("servers: %v", servers)
	}
	for name, role := range want {
		s := servers[name]
		if s == nil || s.Command != "kds-studio" || !slices.Equal(s.Agents, []string{role}) || !s.Local || s.TimeoutSeconds != 120 || s.Env["KDS_WORKSPACE"] != dir {
			t.Errorf("%s: %+v", name, s)
		}
	}
	if args := servers["studio-dev"].Args; !slices.Equal(args, []string{"mcp", "--transport", "stdio", "--role", "developer"}) {
		t.Errorf("studio-dev args %v", args)
	}
	// Substituting leaves the manifest as it was.
	if m.MCPServers["studio-dev"].Command != "${settings.command}" {
		t.Error("Servers changed the manifest")
	}
}

// Every problem with a manifest is reported at once, naming its field.
func TestManifestProblems(t *testing.T) {
	cases := []struct{ name, from, to, want string }{
		{"unknown field", "description: A test plugin.\n", "description: A test plugin.\ncolour: blue\n", "colour"},
		{"schema version", "schema_version: 1", "schema_version: 2", "schema_version must be 1"},
		{"id", "id: demo", "id: Demo", `id: "Demo" is not a plugin id`},
		{"crew id", "id: demo", "id: crew", "is not a plugin id"},
		{"version", "version: 1.0.0", "version: one", `"one" is not a version`},
		{"setting type", "type: path, required: true", "type: folder, required: true", `settings.workspace.type: "folder" is not a setting type`},
		{"setting label", "{label: Command, type: command", "{type: command", "settings.command.label: required"},
		{"unknown setting", `command: "${settings.command}"`, `command: "${settings.cmd}"`, "${settings.cmd} names no setting of this plugin (it has workspace, command, token)"},
		{"unknown placeholder", `DEMO_HOME: "${plugin_dir}"`, `DEMO_HOME: "${plugin.dir}"`, "${plugin.dir} is not a placeholder crew knows"},
		{"default uses a setting", "default: demo-tool", `default: "${settings.workspace}"`, "a setting's default cannot use another setting"},
		{"agent name", "agents: [planner, worker]", "agents: [lead]", `skills[0].agents: "lead" is not a role`},
		{"missing skill", "skills/demo/SKILL.md", "skills/missing/SKILL.md", "skills/missing/SKILL.md does not exist"},
		{"skill outside", "skills/demo/SKILL.md", "../outside.md", "leaves the plugin folder"},
		{"skill absolute", "path: skills/demo/SKILL.md", "path: /etc/passwd", "must be a path inside the plugin folder"},
		{"secret default", "default: DEMO_TOKEN", "default: sk-live-abc", "never a secret"},
		{"docs", "description: A test plugin.\n", "description: A test plugin.\ndocs: MISSING.md\n", "docs: MISSING.md does not exist"},
		{"server agents", "    local: true\n", "    local: true\n    agents: [dev]\n", `mcp_servers.demo.agents: "dev" is not a role`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if !strings.Contains(demoManifest, c.from) {
				t.Fatalf("the test manifest has no %q", c.from)
			}
			dir := writePlugin(t, strings.Replace(demoManifest, c.from, c.to, 1))
			_, err := Load(dir)
			var me *Error
			if !errors.As(err, &me) {
				t.Fatalf("want a manifest error, got %v", err)
			}
			if !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), filepath.Join(dir, ManifestFile)) {
				t.Fatalf("want %q in:\n%v", c.want, err)
			}
		})
	}

	// Several problems: all of them.
	bad := strings.NewReplacer("id: demo", "id: Demo", "version: 1.0.0", "version: x").Replace(demoManifest)
	_, err := Load(writePlugin(t, bad))
	var me *Error
	if !errors.As(err, &me) || len(me.Problems) != 2 {
		t.Fatalf("want two problems: %v", err)
	}

	none := "schema_version: 1\nid: empty\nname: Empty\nversion: 0.1.0\n"
	if _, err := Load(writePlugin(t, none)); err == nil || !strings.Contains(err.Error(), "offers nothing") {
		t.Errorf("a plugin that offers nothing: %v", err)
	}
	if _, err := Load(t.TempDir()); err == nil || !strings.Contains(err.Error(), ManifestFile) {
		t.Errorf("a folder without a manifest: %v", err)
	}
	if _, err := Load(filepath.Join(t.TempDir(), "nope")); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("a missing folder: %v", err)
	}
}

// An Agent Skill is a folder: the text files beside its SKILL.md come with
// it, but not hidden ones, binaries, oversized ones, or a SKILL.md at the
// top of the plugin (which would take the whole folder).
func TestSkillFiles(t *testing.T) {
	dir := writePlugin(t, demoManifest)
	files := map[string][]byte{
		"skills/demo/references/api.md": []byte("# API\n"),
		"skills/demo/examples/one.yaml": []byte("a: 1\n"),
		"skills/demo/.secret/notes.md":  []byte("hidden\n"),
		"skills/demo/.env":              []byte("X=1\n"),
		"skills/demo/logo.png":          {0x89, 'P', 'N', 'G', 0, 0, 1},
		"skills/demo/huge.md":           []byte(strings.Repeat("x", MaxSkillBytes+1)),
		"skills/other.md":               []byte("outside the folder\n"),
	}
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.SkillFiles("skills/demo/SKILL.md"); !slices.Equal(got, []string{"skills/demo/examples/one.yaml", "skills/demo/references/api.md"}) {
		t.Errorf("skill files %v", got)
	}
	if got := m.SkillFiles("skills/other.md"); got != nil {
		t.Errorf("a skill file not named SKILL.md comes alone: %v", got)
	}
	os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# top\n"), 0o644)
	if got := m.SkillFiles("SKILL.md"); got != nil {
		t.Errorf("a SKILL.md at the top comes alone: %v", got)
	}
	// A file the manifest lists as a skill of its own is not sent twice.
	two := strings.Replace(demoManifest, "skills:\n", "skills:\n  - path: skills/demo/references/api.md\n    agents: [reviewer]\n", 1)
	if err := os.WriteFile(filepath.Join(dir, ManifestFile), []byte(two), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err = Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	tm := team(t, "plugins:\n  demo:\n    settings: {workspace: .}\n")
	if err := Apply(tm, t.TempDir(), installed(t, dir)); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range tm.Skills {
		names = append(names, fmt.Sprintf("%s %v %v", s.Name, s.Resource, s.Agents))
	}
	want := []string{
		"demo/skills/demo/references/api.md false [reviewer]",
		"demo/skills/demo/SKILL.md false [supervisor worker]",
		"demo/skills/demo/examples/one.yaml true [supervisor worker]",
	}
	if !slices.Equal(names, want) {
		t.Errorf("skills:\n%s", strings.Join(names, "\n"))
	}
}

// Old role names in a manifest read as the current ones.
func TestManifestRoles(t *testing.T) {
	m, err := Load(writePlugin(t, demoManifest))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(m.Skills[0].Agents, []string{"supervisor", "worker"}) {
		t.Errorf("skill agents %v", m.Skills[0].Agents)
	}
}

func TestResolveSettings(t *testing.T) {
	m, err := Load(writePlugin(t, demoManifest))
	if err != nil {
		t.Fatal(err)
	}
	teamDir := t.TempDir()

	vals, p := m.Resolve(map[string]string{"workspace": "work"}, teamDir)
	if len(p) > 0 {
		t.Fatal(p)
	}
	if vals["workspace"] != filepath.Join(teamDir, "work") || vals["command"] != "demo-tool" || vals["token"] != "${DEMO_TOKEN}" {
		t.Errorf("values: %v", vals)
	}
	vals, _ = m.Resolve(map[string]string{"workspace": "w", "command": "bin/demo"}, teamDir)
	if vals["command"] != filepath.Join(teamDir, "bin", "demo") {
		t.Errorf("a command with a path is resolved against the team folder: %q", vals["command"])
	}

	_, p = m.Resolve(nil, teamDir)
	if len(p) != 1 || !strings.Contains(p[0], "plugins.demo.settings.workspace (Workspace) is required") || !strings.Contains(p[0], "crew plugins enable demo --set workspace=") {
		t.Errorf("required: %v", p)
	}
	_, p = m.Resolve(map[string]string{"workspace": "w", "colour": "blue"}, teamDir)
	if len(p) != 1 || !strings.Contains(p[0], `has no setting "colour"`) {
		t.Errorf("unknown: %v", p)
	}
	_, p = m.Resolve(map[string]string{"workspace": "${settings.command}"}, teamDir)
	if len(p) != 1 || !strings.Contains(p[0], "cannot use another setting") {
		t.Errorf("setting in a setting: %v", p)
	}

	// A secret setting holds the name of a variable, stored as a reference.
	for _, given := range []string{"MY_TOKEN", "${MY_TOKEN}", " MY_TOKEN "} {
		vals, p := m.Resolve(map[string]string{"workspace": "w", "token": given}, teamDir)
		if len(p) > 0 || vals["token"] != "${MY_TOKEN}" {
			t.Errorf("%q: %v %v", given, vals, p)
		}
	}
	// A pasted secret is refused, and the message does not repeat it.
	for _, secret := range []string{"sk-ant-api03-Zx8Qm2Lr7Tn4Vb6Wc1Yd3Ue5Kf9Hg0Jp", "ghp_1234567890abcdefghijklmnopqrstuvwxyz", "my_token", "hunter2 with spaces"} {
		_, p := m.Resolve(map[string]string{"workspace": "w", "token": secret}, teamDir)
		if len(p) != 1 || !strings.Contains(p[0], "plugins.demo.settings.token is a secret setting") || !strings.Contains(p[0], "DEMO_TOKEN") {
			t.Errorf("%q: %v", secret, p)
			continue
		}
		if strings.Contains(p[0], strings.TrimSpace(secret)) {
			t.Errorf("the message repeats the value: %s", p[0])
		}
	}
}

// An enabled plugin's servers join the team, marked as the plugin's, and its
// skills go to the kinds of agent it names. Applying again changes nothing.
func TestApply(t *testing.T) {
	dir := kdsDir(t)
	tm := team(t, "plugins:\n  kds-studio:\n    settings: {workspace: studio}\n")
	teamDir := t.TempDir()
	in := installed(t, dir)
	for range 2 {
		if err := Apply(tm, teamDir, in); err != nil {
			t.Fatal(err)
		}
		if len(tm.MCPServers) != 3 || len(tm.Skills) != 3 {
			t.Fatalf("servers %v, skills %v", tm.MCPServers, tm.Skills)
		}
	}
	for _, s := range tm.Skills[1:] {
		if !s.Resource || !slices.Equal(s.Agents, tm.Skills[0].Agents) || s.Content == "" {
			t.Errorf("a file that comes with the skill: %+v", s)
		}
	}
	if tm.Skills[2].Name != "kds-studio/skills/kds-video-production/references/review-checklist.md" {
		t.Errorf("skill file name %q", tm.Skills[2].Name)
	}
	dev := tm.MCPServers["studio-dev"]
	if tm.PluginOf("studio-dev") != "kds-studio" || dev.Env["KDS_WORKSPACE"] != filepath.Join(teamDir, "studio") || dev.Command != "kds-studio" {
		t.Errorf("studio-dev: %+v (from %q)", dev, tm.Sources["mcp_servers.studio-dev"])
	}
	if got := tm.PluginServers()["kds-studio"]; !slices.Equal(got, []string{"studio-dev", "studio-plan", "studio-review"}) {
		t.Errorf("plugin servers %v", got)
	}
	sk := tm.Skills[0]
	if sk.Name != "kds-studio/skills/kds-video-production/SKILL.md" || sk.Plugin != "kds-studio" || sk.Resource || !strings.Contains(sk.Content, "kds") {
		t.Errorf("skill %+v", sk)
	}
	if !sk.ServesAgent("dev", "worker") || !sk.ServesAgent("planner", "planner") || sk.ServesAgent("scout", "researcher") {
		t.Error("the skill goes to the supervisor, workers and reviewers only")
	}
	// The team's own policy rules apply: the plugin's tools run as listed.
	if mode, ok := integrations.Policy(dev, "studio_submit_job", false); !ok || mode != integrations.Run {
		t.Errorf("an allowed tool: %v %v", mode, ok)
	}
	if mode, ok := integrations.Policy(dev, "studio_publish", false); !ok || mode != integrations.Ask {
		t.Errorf("a tool the plugin does not allow asks: %v %v", mode, ok)
	}

	// Turned off: nothing.
	off := team(t, "plugins:\n  kds-studio:\n    enabled: false\n    settings: {workspace: studio}\n")
	if err := Apply(off, teamDir, in); err != nil || len(off.MCPServers) != 0 || len(off.Skills) != 0 {
		t.Errorf("off: %v %v %v", err, off.MCPServers, off.Skills)
	}
	// An entry with nothing under it is on, with the defaults.
	bare := team(t, "plugins:\n  kds-studio:\n")
	if err := Apply(bare, teamDir, in); err != nil || len(bare.MCPServers) != 3 {
		t.Errorf("bare: %v %v", err, bare.MCPServers)
	}
	// No plugins section: nothing to do, whatever is installed.
	plain := team(t, "")
	if err := Apply(plain, teamDir, in); err != nil || len(plain.MCPServers) != 0 {
		t.Errorf("plain: %v", err)
	}
}

// crew never replaces a server silently: a plugin server named like one of
// the team's own is an error, and so is one two plugins share. A server for
// every project (global.yaml) gives way to the plugin's.
func TestApplyNameClashes(t *testing.T) {
	in := installed(t, kdsDir(t))
	tm := team(t, "mcp_servers:\n  studio-dev: {url: https://example.com/mcp}\nplugins:\n  kds-studio:\n")
	err := Apply(tm, t.TempDir(), in)
	if err == nil || !strings.Contains(err.Error(), "plugins.kds-studio: the plugin has an MCP server named studio-dev, and so does this team file (mcp_servers.studio-dev)") {
		t.Fatalf("own server: %v", err)
	}
	if tm.MCPServers["studio-dev"].URL != "https://example.com/mcp" || len(tm.MCPServers) != 1 {
		t.Errorf("the team's own server must stay as it was: %+v", tm.MCPServers)
	}

	other := strings.NewReplacer("id: demo", "id: other", "  demo:\n", "  studio-dev:\n").Replace(demoManifest)
	in2 := installed(t, kdsDir(t), writePlugin(t, other))
	both := team(t, "plugins:\n  kds-studio:\n  other:\n    settings: {workspace: .}\n")
	err = Apply(both, t.TempDir(), in2)
	if err == nil || !strings.Contains(err.Error(), "the kds-studio and other plugins both have an MCP server named studio-dev") {
		t.Fatalf("two plugins: %v", err)
	}

	global := team(t, "plugins:\n  kds-studio:\n")
	global.MCPServers = map[string]*config.MCPServer{"studio-dev": {URL: "https://global.example.com/mcp"}}
	global.Sources["mcp_servers.studio-dev"] = config.GlobalSource + "global.yaml"
	if err := Apply(global, t.TempDir(), in); err != nil {
		t.Fatal(err)
	}
	if global.MCPServers["studio-dev"].Command != "kds-studio" || global.PluginOf("studio-dev") != "kds-studio" {
		t.Errorf("the plugin's server replaces the global one: %+v", global.MCPServers["studio-dev"])
	}
}

func TestApplyNotInstalled(t *testing.T) {
	tm := team(t, "plugins:\n  kds-studio:\n")
	err := Apply(tm, t.TempDir(), installed(t))
	if err == nil || !strings.Contains(err.Error(), "no plugin with id kds-studio is installed") || !strings.Contains(err.Error(), "crew plugins disable kds-studio") {
		t.Fatalf("%v", err)
	}
	// A broken folder is named, since it may be the one.
	broken := writePlugin(t, "schema_version: 1\nid: kds-studio\n")
	in := LoadInstalled([]string{broken})
	if len(in.Broken) != 1 {
		t.Fatalf("broken: %+v", in)
	}
	if err := Apply(tm, t.TempDir(), in); err == nil || !strings.Contains(err.Error(), broken) {
		t.Errorf("%v", err)
	}
	// Two folders with one id: the second is broken.
	dup := LoadInstalled([]string{kdsDir(t), kdsDir(t)})
	if len(dup.Plugins) != 1 || len(dup.Broken) != 1 {
		t.Errorf("duplicate id: %+v", dup)
	}
}

// A team file can tighten a plugin server's policy, never loosen it.
func TestApplyTightening(t *testing.T) {
	in := installed(t, kdsDir(t))
	tm := team(t, `plugins:
  kds-studio:
    servers:
      studio-dev:
        approve: [studio_submit_job]
        deny: [studio_cancel_job]
      studio-review:
        read_only: true
      studio-plan:
        agents: [lead]
`)
	if err := Apply(tm, t.TempDir(), in); err != nil {
		t.Fatal(err)
	}
	dev := tm.MCPServers["studio-dev"]
	if mode, ok := integrations.Policy(dev, "studio_submit_job", false); !ok || mode != integrations.Ask {
		t.Errorf("approve beats the plugin's allow: %v %v", mode, ok)
	}
	if _, ok := integrations.Policy(dev, "studio_cancel_job", false); ok {
		t.Error("deny hides the tool")
	}
	if mode, ok := integrations.Policy(dev, "studio_save_storyboard", false); !ok || mode != integrations.Run {
		t.Errorf("other allowed tools still run: %v %v", mode, ok)
	}
	if !tm.MCPServers["studio-review"].ReadOnly {
		t.Error("read_only")
	}
	if got := tm.MCPServers["studio-plan"].Agents; !slices.Equal(got, []string{"lead"}) {
		t.Errorf("narrowed agents %v", got)
	}
	// The manifest is untouched for the next team.
	m := in.Find("kds-studio")
	if len(m.MCPServers["studio-dev"].Deny) != 0 || len(m.MCPServers["studio-plan"].Agents) != 1 || m.MCPServers["studio-plan"].Agents[0] != "supervisor" {
		t.Errorf("manifest changed: %+v", m.MCPServers["studio-dev"])
	}

	wider := team(t, "plugins:\n  kds-studio:\n    servers:\n      studio-plan:\n        agents: [dev]\n      studio-x:\n        read_only: true\n")
	err := Apply(wider, t.TempDir(), in)
	if err == nil || !strings.Contains(err.Error(), "plugins.kds-studio.servers.studio-plan.agents: dev is not among the agents the plugin gives this server (supervisor); a team file can only narrow them") {
		t.Errorf("widening: %v", err)
	}
	if err == nil || !strings.Contains(err.Error(), "plugins.kds-studio.servers.studio-x: kds-studio has no MCP server named studio-x") {
		t.Errorf("unknown server: %v", err)
	}
	if len(wider.MCPServers) != 0 {
		t.Error("a plugin with problems adds nothing")
	}
}

// Plugin servers are checked like the team's own: under local_only every
// one must be local.
func TestApplyDataPolicy(t *testing.T) {
	dir := writePlugin(t, strings.Replace(demoManifest, "    local: true\n", "", 1))
	in := installed(t, dir, kdsDir(t))
	local := team(t, "data_policy: local_only\nplugins:\n  demo:\n    settings: {workspace: .}\n")
	err := Apply(local, t.TempDir(), in)
	if err == nil || !strings.Contains(err.Error(), "plugins.demo ("+filepath.Join(dir, ManifestFile)+")") || !strings.Contains(err.Error(), "local") {
		t.Fatalf("local_only: %v", err)
	}
	kds := team(t, "data_policy: local_only\nplugins:\n  kds-studio:\n")
	if err := Apply(kds, t.TempDir(), in); err != nil {
		t.Errorf("KDS Studio's servers are local: %v", err)
	}
}

// A secret setting reaches the server as a reference to its variable; the
// value is never in the team, its JSON (pinned with each run) or its file.
func TestApplySecret(t *testing.T) {
	const value = "s3cr3t-Zx8Qm2Lr7Tn4Vb6Wc1Yd"
	t.Setenv("DEMO_KEY", value)
	in := installed(t, writePlugin(t, demoManifest))
	tm := team(t, "plugins:\n  demo:\n    settings: {workspace: ., token: DEMO_KEY}\n")
	if err := Apply(tm, t.TempDir(), in); err != nil {
		t.Fatal(err)
	}
	s := tm.MCPServers["demo"]
	if s.Env["DEMO_TOKEN"] != "${DEMO_KEY}" {
		t.Fatalf("env %v", s.Env)
	}
	b, _ := json.Marshal(tm)
	if strings.Contains(string(b), value) {
		t.Fatal("the secret is in the team's JSON")
	}
	if !strings.Contains(string(b), "${DEMO_KEY}") {
		t.Errorf("JSON: %s", b)
	}
	// crew expands the reference only when it starts the server.
	if got, missing := config.ExpandEnv(s.Env["DEMO_TOKEN"]); got != value || len(missing) > 0 {
		t.Errorf("expanded %q %v", got, missing)
	}
}

// The doctor passes on exit 0, unless the JSON it prints says otherwise; it
// runs in the plugin folder without crew's secret-looking variables.
func TestRunDoctor(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	manifest := strings.Replace(demoManifest, "skills:\n", `doctor:
  command: "${settings.command}"
  args: [-test.run=^TestDoctorHelper$]
  env: {CREW_DOCTOR_MODE: "${settings.mode}", CREW_DOCTOR_DIR: "${plugin_dir}"}
  timeout_seconds: 60
skills:
`, 1)
	manifest = strings.Replace(manifest, "  token: {", "  mode: {label: Mode, type: string}\n  token: {", 1)
	m, err := Load(writePlugin(t, manifest))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CREW_TEST_API_KEY", "should-not-be-seen")
	run := func(mode string) *Health {
		t.Helper()
		vals, p := m.Resolve(map[string]string{"workspace": ".", "command": exe, "mode": mode}, t.TempDir())
		if len(p) > 0 {
			t.Fatal(p)
		}
		return m.RunDoctor(context.Background(), vals)
	}
	if h := run("ok"); h.Status != "ok" || h.Summary != "healthy" || h.ExitCode != 0 || h.Report == nil {
		t.Errorf("ok: %+v", h)
	}
	if h := run("problems"); h.Status != "fail" || h.Summary != "the workspace has no profiles; ffmpeg is missing" || len(h.Problems) != 2 {
		t.Errorf("problems: %+v", h)
	}
	if h := run("exit3"); h.Status != "fail" || h.ExitCode != 3 || h.Summary != "exited with code 3: no config found" {
		t.Errorf("exit 3: %+v", h)
	}
	if h := run("text"); h.Status != "ok" || h.Summary != "all 4 checks passed" {
		t.Errorf("text: %+v", h)
	}
	if h := run("env"); h.Status != "ok" {
		t.Errorf("the doctor must run in the plugin folder without secret-looking variables: %+v", h)
	}
	if h := run("${CREW_DOCTOR_UNSET_VAR}"); h.Status != "fail" || !strings.Contains(h.Summary, "set CREW_DOCTOR_UNSET_VAR in the environment") {
		t.Errorf("missing variable: %+v", h)
	}
	vals, _ := m.Resolve(map[string]string{"workspace": ".", "command": "crew-no-such-program"}, t.TempDir())
	if h := m.RunDoctor(context.Background(), vals); h.Status != "fail" || !strings.Contains(h.Summary, "crew-no-such-program is not on PATH") {
		t.Errorf("missing program: %+v", h)
	}
	none, _ := Load(kdsDir(t))
	none.Doctor = nil
	if h := none.RunDoctor(context.Background(), nil); h.Status != "none" {
		t.Errorf("no doctor: %+v", h)
	}
}

// TestDoctorHelper is the doctor command TestRunDoctor starts.
func TestDoctorHelper(t *testing.T) {
	mode := os.Getenv("CREW_DOCTOR_MODE")
	if mode == "" {
		return
	}
	switch mode {
	case "ok":
		fmt.Println(`{"ok": true, "checks": 4}`)
	case "problems":
		fmt.Println(`{"ok": false, "problems": ["the workspace has no profiles", "ffmpeg is missing"]}`)
	case "exit3":
		fmt.Fprintln(os.Stderr, "no config found")
		os.Exit(3)
	case "text":
		fmt.Println("╭──────────╮\nchecking…\nall 4 checks passed\n╰──────────╯")
	case "env":
		wd, _ := os.Getwd()
		if os.Getenv("CREW_TEST_API_KEY") != "" || wd != os.Getenv("CREW_DOCTOR_DIR") {
			fmt.Printf("{\"ok\": false, \"problems\": [\"saw the key or ran in %s\"]}\n", wd)
		} else {
			fmt.Println(`{"ok": true}`)
		}
	}
	os.Exit(0)
}
