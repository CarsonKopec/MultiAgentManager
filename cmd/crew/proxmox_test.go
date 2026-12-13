package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"crew/internal/config"
	"crew/internal/integrations"
	"crew/internal/tui"
)

// proxmoxImage is the release the proxmox preset and the editors' Add
// Proxmox template (editors/vscode/src/model.ts) run.
var proxmoxImage = regexp.MustCompile(`^ghcr\.io/ry-ops/proxmox-mcp-server:\d+\.\d+\.\d+$`)

// checkProxmoxDocker checks a Proxmox server that runs in Docker: a pinned
// release, and every setting in env passed into the container. docker hands
// a container only the variables named with -e, so a setting without one is
// silently lost (a lost PROXMOX_READ_ONLY would let writes through).
func checkProxmoxDocker(t *testing.T, s *config.MCPServer) {
	t.Helper()
	if s == nil || s.Command != "docker" || len(s.Args) < 4 || !slices.Equal(s.Args[:3], []string{"run", "-i", "--rm"}) {
		t.Fatalf("not a docker run -i --rm server: %+v", s)
	}
	if img := s.Args[len(s.Args)-1]; !proxmoxImage.MatchString(img) {
		t.Errorf("image %q is not a pinned release of ry-ops/proxmox-mcp-server", img)
	}
	var forwarded []string
	for i, a := range s.Args[:len(s.Args)-1] {
		if i > 0 && s.Args[i-1] == "-e" {
			forwarded = append(forwarded, a)
		}
	}
	var set []string
	for k := range s.Env {
		set = append(set, k)
	}
	slices.Sort(forwarded)
	slices.Sort(set)
	if !slices.Equal(forwarded, set) {
		t.Errorf("forwarded with -e: %v; set in env: %v", forwarded, set)
	}
	if s.Env["PROXMOX_TOKEN_VALUE"] != "${PROXMOX_API_TOKEN}" {
		t.Errorf("the token secret must be ${PROXMOX_API_TOKEN}, got %q", s.Env["PROXMOX_TOKEN_VALUE"])
	}
	if s.TimeoutSeconds <= 240 {
		t.Errorf("timeout_seconds %d must outlast PROXMOX_WAIT_TIMEOUT 240", s.TimeoutSeconds)
	}
}

// The proxmox preset: two report jobs led by ops-lead, and a read-only
// Proxmox server that only ops-lead and the reviewer may use.
func TestProxmoxPreset(t *testing.T) {
	team, err := config.Parse([]byte(presets["proxmox"]), "proxmox")
	if err != nil {
		t.Fatal(err)
	}
	for name, every := range map[string]int{"health": 1440, "backups": 10080} {
		j := team.Automations[name]
		if j == nil || j.Lead() != "ops-lead" || j.IntervalMinutes != every || !strings.Contains(j.Task, "Do not change anything") {
			t.Errorf("automation %s: %+v", name, j)
		}
	}
	s := team.MCPServers["proxmox"]
	checkProxmoxDocker(t, s)
	if !s.ReadOnly || s.Env["PROXMOX_READ_ONLY"] != "true" {
		t.Error("the preset's reports must not be able to change the cluster")
	}
	refs := s.EnvRefs()
	slices.Sort(refs)
	if want := []string{"PROXMOX_API_TOKEN", "PROXMOX_TLS_FINGERPRINT", "PROXMOX_TOKEN_NAME"}; !slices.Equal(refs, want) {
		t.Errorf("references %v, want %v", refs, want)
	}
	if !s.ServesAgent("ops-lead", "supervisor") || !s.ServesAgent("reviewer", "reviewer") || s.ServesAgent("worker", "worker") {
		t.Errorf("agents: %v", s.Agents)
	}
	if !slices.ContainsFunc(presetInfo, func(p tui.Preset) bool { return p.Name == "proxmox" }) {
		t.Error("the proxmox preset is not offered by the home screen")
	}
}

// What Add Proxmox writes, with the host, user and fingerprint typed in,
// passes crew's checks; a token name written into the file does not.
func TestProxmoxTemplateValidates(t *testing.T) {
	fp := strings.TrimSuffix(strings.Repeat("AB:", 32), ":")
	body := `schema_version: 1
agents:
  supervisor: {backend: mock}
  worker: {backend: mock}
  reviewer: {backend: mock}
execution: {mode: local}
mcp_servers:
  proxmox:
    command: docker
    args: [run, -i, --rm, -e, PROXMOX_HOST, -e, PROXMOX_PORT, -e, PROXMOX_USER, -e, PROXMOX_TOKEN_NAME,
      -e, PROXMOX_TOKEN_VALUE, -e, PROXMOX_TLS_FINGERPRINT, -e, PROXMOX_TOOLSETS, -e, PROXMOX_NO_DELETE,
      -e, PROXMOX_NO_GUEST_EXEC, -e, PROXMOX_WAIT_TIMEOUT, ghcr.io/ry-ops/proxmox-mcp-server:3.1.2]
    env:
      PROXMOX_HOST: 192.168.1.10
      PROXMOX_PORT: "8006"
      PROXMOX_USER: automation@pve
      PROXMOX_TOKEN_NAME: ${PROXMOX_TOKEN_NAME}
      PROXMOX_TOKEN_VALUE: ${PROXMOX_API_TOKEN}
      PROXMOX_TLS_FINGERPRINT: ` + fp + `
      PROXMOX_TOOLSETS: nodes,qemu,lxc,storage,cluster
      PROXMOX_NO_DELETE: "true"
      PROXMOX_NO_GUEST_EXEC: "true"
      PROXMOX_WAIT_TIMEOUT: "240"
    deny: [set_node_subscription_key]
    timeout_seconds: 300
`
	team, err := config.Parse([]byte(body), "team.yaml")
	if err != nil {
		t.Fatal(err)
	}
	checkProxmoxDocker(t, team.MCPServers["proxmox"])
	_, err = config.Parse([]byte(strings.Replace(body, "${PROXMOX_TOKEN_NAME}", "automation", 1)), "team.yaml")
	if err == nil || !strings.Contains(err.Error(), "PROXMOX_TOKEN_NAME") {
		t.Errorf("a literal token name must be refused: %v", err)
	}
}

// Agents see a Proxmox server's tools the way its annotations and the
// team's settings say: reads run, writes wait for approval, read_only hides
// the writes, and agents the server is not for see none of it.
func TestProxmoxToolPolicy(t *testing.T) {
	srv := mcp.NewServer(&mcp.Implementation{Name: "proxmox-mcp-server", Version: "3.1.2"}, nil)
	for name, readOnly := range map[string]bool{"list_vms": true, "get_task_log": true, "dry_run": true, "start_vm": false, "stop_vm": false, "create_vm_snapshot": false} {
		ann := &mcp.ToolAnnotations{ReadOnlyHint: readOnly}
		if !readOnly {
			destructive := name == "stop_vm"
			ann.DestructiveHint = &destructive
		}
		srv.AddTool(&mcp.Tool{Name: name, Description: name, InputSchema: map[string]any{"type": "object"}, Annotations: ann},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
			})
	}
	hs := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil))
	defer hs.Close()

	team, err := config.Parse([]byte(presets["proxmox"]), "proxmox")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, c := range []struct {
		readOnly bool
		want     []string
	}{
		{false, []string{"proxmox__create_vm_snapshot:ask", "proxmox__dry_run:run", "proxmox__get_task_log:run", "proxmox__list_vms:run", "proxmox__start_vm:ask", "proxmox__stop_vm:ask"}},
		{true, []string{"proxmox__dry_run:run", "proxmox__get_task_log:run", "proxmox__list_vms:run"}},
	} {
		// The preset's policy, reached over HTTP instead of Docker.
		s := *team.MCPServers["proxmox"]
		s.Command, s.Args, s.Env, s.URL, s.ReadOnly = "", nil, nil, hs.URL, c.readOnly
		m := integrations.New(map[string]*config.MCPServer{"proxmox": &s}, t.TempDir(), nil, t.Logf)
		var got []string
		for _, tl := range m.ToolsFor(ctx, "ops-lead", "supervisor") {
			got = append(got, tl.Exposed+":"+tl.Mode.String())
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("read_only %v: agents see %v, want %v", c.readOnly, got, c.want)
		}
		if other := m.ToolsFor(ctx, "worker", "worker"); len(other) != 0 {
			t.Errorf("read_only %v: a worker sees %d Proxmox tools", c.readOnly, len(other))
		}
		m.Close()
	}
}

// crew proxmox mcp is a team's tool server like any other: with allow: ["*"]
// its one tool runs without asking, and before the setup has run on this
// computer it says what to do instead of failing obscurely.
func TestProxmoxExecServer(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APPDATA", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("HOME", dir)
	t.Setenv("CREW_TEST_AS_CREW", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	team, err := config.Parse([]byte(`schema_version: 1
agents:
  lead: {role: supervisor, backend: claude-code}
  worker: {backend: claude-code}
  reviewer: {backend: claude-code}
mcp_servers:
  proxmox-exec:
    command: crew
    args: [proxmox, mcp]
    env:
      PROXMOX_HOST: pve.lan
    allow: ["*"]
    timeout_seconds: 600
`), "team.yaml")
	if err != nil {
		t.Fatal(err)
	}
	s := *team.MCPServers["proxmox-exec"]
	s.Command = exe // the test binary, running as crew
	m := integrations.New(map[string]*config.MCPServer{"proxmox-exec": &s}, t.TempDir(), nil, t.Logf)
	defer m.Close()
	ctx := context.Background()
	var got []string
	for _, tl := range m.ToolsFor(ctx, "worker", "worker") {
		got = append(got, tl.Exposed+":"+tl.Mode.String())
	}
	if !slices.Equal(got, []string{"proxmox-exec__container_exec:run"}) {
		t.Fatalf("agents see %v", got)
	}
	tl, err := m.Tool(ctx, "proxmox-exec__container_exec")
	if err != nil {
		t.Fatal(err)
	}
	res, err := m.Call(ctx, tl, json.RawMessage(`{"vmid":107,"command":"ping -c 4 google.com"}`))
	if err != nil || !res.IsError || !strings.Contains(res.Text, "crew proxmox setup root@pve.lan") {
		t.Fatalf("before setup: %+v %v", res, err)
	}
}
