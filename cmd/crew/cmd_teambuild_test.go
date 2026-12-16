package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"crew/internal/config"
	"crew/internal/teambuild"
)

func TestAgentSpec(t *testing.T) {
	spec, err := agentSpec("balanced", []string{"worker*3=codex", "reviewer=gemini-cli/pro", "small*0"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, a := range spec.Agents {
		got = append(got, a.Kind+"="+a.Backend+"/"+a.Model)
	}
	// The supervisor is the preset's; the kinds named are as given.
	want := "supervisor=/ worker=codex/ worker=codex/ worker=codex/ reviewer=gemini-cli/pro"
	if strings.Join(got, " ") != want {
		t.Errorf("got %q, want %q", strings.Join(got, " "), want)
	}
	for _, bad := range []string{"boss=claude-code", "worker*x=codex", "worker*-1"} {
		if _, err := agentSpec("balanced", []string{bad}); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
}

func TestInitWithBuilderPreset(t *testing.T) {
	t.Setenv("CREW_HOME", t.TempDir())
	file := filepath.Join(t.TempDir(), "team.yaml")
	if err := cmdInit([]string{"--preset", "lowest-tokens", "--file", file, "--agent", "worker*2=claude-code/sonnet"}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(file)
	team, err := config.Parse(data, file)
	if err != nil {
		t.Fatalf("%v\n%s", err, data)
	}
	if got := strings.Join(team.AgentOrder, " "); got != "supervisor worker-1 worker-2 reviewer" {
		t.Errorf("agents %q", got)
	}
	if a := team.Agents["supervisor"]; a.Model != "haiku" || a.Effort != "low" {
		t.Errorf("supervisor %s/%s, want the preset's haiku/low", a.Model, a.Effort)
	}
	if a := team.Agents["worker-2"]; a.Model != "sonnet" {
		t.Errorf("worker-2 model %s, want the one asked for", a.Model)
	}
	if err := cmdInit([]string{"--preset", "balanced", "--file", file}); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("overwrote the team file without --force: %v", err)
	}
	if err := cmdInit([]string{"--preset", "claude", "--file", file + "2", "--agent", "worker=codex"}); err == nil {
		t.Error("--agent with a ready-made preset made no error")
	}
}

// The builder page's methods: what it is made from, and building.
func TestTeamBuilderAPI(t *testing.T) {
	t.Setenv("CREW_HOME", t.TempDir())
	repo := t.TempDir()
	api := newAPIServer(nil)
	res, err := api.handle("team_builder", json.RawMessage(`{"repo":`+jsonString(repo)+`,"cached":true}`))
	if err != nil {
		t.Fatal(err)
	}
	info := res.(*builderInfo)
	if info.Exists || filepath.Base(info.Path) != "team.yaml" || len(info.Presets) != len(teambuild.Presets) {
		t.Fatalf("builder info: %+v", info)
	}
	var balanced builderPreset
	for _, p := range info.Presets {
		if p.ID == "balanced" {
			balanced = p
		}
	}
	// Claude Code's list is built in, so its defaults are there at once.
	if d := balanced.Defaults[config.BackendClaude]; d[teambuild.KindWorker] != "sonnet" || d[teambuild.KindSmall] != "haiku" {
		t.Errorf("balanced defaults on Claude: %v", d)
	}
	if _, ok := balanced.Defaults[config.BackendCodeRabbit][teambuild.KindWorker]; ok {
		t.Error("CodeRabbit is offered for a worker")
	}

	build := func(spec string, replace bool) (*teamInfo, error) {
		res, err := api.handle("build_team", json.RawMessage(`{"repo":`+jsonString(repo)+`,"replace":`+map[bool]string{true: "true", false: "false"}[replace]+`,"spec":`+spec+`}`))
		if err != nil {
			return nil, err
		}
		return res.(*teamInfo), nil
	}
	spec := `{"preset":"balanced","agents":[{"kind":"supervisor","backend":"claude-code","model":"opus"},{"kind":"worker","backend":"claude-code","model":"sonnet"},{"kind":"reviewer","backend":"claude-code","model":"fable"}]}`
	ti, err := build(spec, false)
	if err != nil {
		t.Fatal(err)
	}
	if !ti.Exists || !ti.Valid || ti.Team.Agents["reviewer"].Model != "fable" {
		t.Fatalf("built team: %+v", ti)
	}
	if _, err := build(spec, false); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("replaced the team file without replace: %v", err)
	}
	if _, err := build(`{"preset":"balanced","agents":[{"kind":"worker"}]}`, true); err == nil {
		t.Error("built a team with no supervisor or reviewer")
	}
	if ti, err = build(`{"preset":"lowest-tokens"}`, true); err != nil || ti.Team.Agents["worker"].Model != "haiku" {
		t.Errorf("replacing with the preset's own team: %v", err)
	}
	// The page sends exact models: an empty one is Claude Code's own default.
	ti, err = build(`{"preset":"lowest-tokens","exact":true,"agents":[{"kind":"supervisor","backend":"claude-code"},{"kind":"worker","backend":"claude-code","model":""},{"kind":"reviewer","backend":"claude-code","model":"haiku"}]}`, true)
	if err != nil || ti.Team.Agents["worker"].Model != "" || ti.Team.Agents["reviewer"].Model != "haiku" {
		t.Errorf("exact models: %v %+v", err, ti)
	}
}
