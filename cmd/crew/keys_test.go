package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"

	"crew/internal/keys"
)

// The package's tests never read the operator's saved keys; the tests below
// switch them back on with an in-memory keychain.
func TestMain(m *testing.M) {
	os.Setenv(keys.EnvSwitch, "off")
	// Tests that need a crew process run this binary as crew.
	if os.Getenv("CREW_TEST_AS_CREW") == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func memoryKeychain(t *testing.T) {
	t.Helper()
	keyring.MockInit()
	t.Cleanup(keys.UseIndex(filepath.Join(t.TempDir(), "keys.json")))
	t.Setenv(keys.EnvSwitch, "")
}

const keysTeam = `schema_version: 1
data_policy: mixed
agents:
  planner: {backend: grok, model: grok-test, api_key_env: XAI_TEST_KEY}
  developer: {backend: claude-code}
  reviewer: {backend: codex}
execution: {mode: local}
publish: {token_env: GH_PUBLISH_TOKEN}
mcp_servers:
  jenkins:
    url: https://jenkins.example.com/mcp-server/mcp
    basic_auth:
      user: ${JENKINS_USER}
      password: ${JENKINS_API_TOKEN}
`

func TestKeysAPI(t *testing.T) {
	memoryKeychain(t)
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "team.yaml"), []byte(keysTeam), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JENKINS_API_TOKEN", "")
	s := &apiServer{}
	secret := "jenkins-secret-0123456789"
	res, err := s.handle("set_key", json.RawMessage(`{"name":"JENKINS_API_TOKEN","value":"`+secret+`\n"}`))
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(res); strings.Contains(string(b), secret) {
		t.Fatalf("set_key echoed the value: %s", b)
	}
	if os.Getenv("JENKINS_API_TOKEN") != secret {
		t.Fatal("runners crew api starts from now on get the key")
	}

	res, err = s.handle("keys", json.RawMessage(`{"repo":`+jsonString(repo)+`}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	if strings.Contains(string(b), secret) {
		t.Fatalf("keys listed a value: %s", b)
	}
	var list keyListResult
	if err := json.Unmarshal(b, &list); err != nil {
		t.Fatal(err)
	}
	got := map[string]keysStatus{}
	for _, k := range list.Keys {
		got[k.Name] = keysStatus{k.Saved, k.Team}
	}
	want := map[string]keysStatus{
		"JENKINS_API_TOKEN": {true, "needed by the jenkins MCP server"},
		"JENKINS_USER":      {false, "needed by the jenkins MCP server"},
		"XAI_TEST_KEY":      {false, "needed by planner (agents.planner.api_key_env)"},
		"GH_PUBLISH_TOKEN":  {false, "needed for publishing pull requests (publish.token_env)"},
		"ANTHROPIC_API_KEY": {false, "this team's developer can use it"},
		"OPENAI_API_KEY":    {false, "this team's reviewer can use it"},
		"GEMINI_API_KEY":    {false, ""},
	}
	for name, w := range want {
		if got[name] != w {
			t.Errorf("%s: got %+v, want %+v", name, got[name], w)
		}
	}
	if list.Team == "" || list.Keychain == "" {
		t.Errorf("result: %+v", list)
	}

	// The team settings page gets the same list with the team file.
	tres, err := s.handle("team", json.RawMessage(`{"repo":`+jsonString(repo)+`}`))
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(tres); strings.Contains(string(b), secret) {
		t.Fatalf("team listed a value: %s", b)
	}
	ti := tres.(*teamInfo)
	if ti.Env == nil || ti.Env.Team != ti.Path {
		t.Fatalf("team env: %+v", ti.Env)
	}
	found := false
	for _, k := range ti.Env.Keys {
		if k.Name == "JENKINS_API_TOKEN" {
			found = k.Saved && k.Team == "needed by the jenkins MCP server"
		}
	}
	if !found {
		t.Fatalf("team env lacks the saved JENKINS_API_TOKEN: %+v", ti.Env.Keys)
	}

	if _, err := s.handle("set_key", json.RawMessage(`{"name":"PATH","value":"x"}`)); err == nil {
		t.Error("PATH cannot be saved")
	}
	if _, err := s.handle("delete_key", json.RawMessage(`{"name":"JENKINS_API_TOKEN"}`)); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("JENKINS_API_TOKEN") != "" {
		t.Error("the removed key is gone from crew api's environment")
	}
}

type keysStatus struct {
	saved bool
	team  string
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestKeysCommand(t *testing.T) {
	memoryKeychain(t)
	stdin := filepath.Join(t.TempDir(), "stdin")
	if err := os.WriteFile(stdin, []byte("AIzaSyTestKeyValue0123456789abcdefghij\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(stdin)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	old := os.Stdin
	os.Stdin = f
	defer func() { os.Stdin = old }()
	t.Setenv("GEMINI_API_KEY", "")
	if code := run([]string{"keys", "set", "GEMINI_API_KEY"}); code != exitOK {
		t.Fatalf("keys set: exit %d", code)
	}
	if v, _ := keyring.Get("crew", "GEMINI_API_KEY"); v != "AIzaSyTestKeyValue0123456789abcdefghij" {
		t.Fatalf("keychain has %q", v)
	}
	if code := run([]string{"keys", "set", "GEMINI_API_KEY", "inline-value"}); code != exitUsage {
		t.Fatalf("a value on the command line is refused: exit %d", code)
	}
	if code := run([]string{"keys", "remove", "GEMINI_API_KEY"}); code != exitOK {
		t.Fatalf("keys remove: exit %d", code)
	}
	if code := run([]string{"keys", "remove", "GEMINI_API_KEY"}); code != exitFailure {
		t.Fatalf("removing it twice fails: exit %d", code)
	}
}
