// Plugins for editors: the desktop app's Plugins page lists the installed
// plugins, adds and removes them, turns them on or off for a project's team
// and edits their settings through these methods (see plugins.go).

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"crew/internal/config"
	"crew/internal/integrations"
	"crew/internal/plugin"
	"crew/internal/redact"
	"crew/internal/sanitize"
)

type pluginParams struct {
	Repo     string            `json:"repo"`
	Path     string            `json:"path"`
	ID       string            `json:"id"`
	Dir      string            `json:"dir"`
	IfHash   string            `json:"if_hash"`
	Settings map[string]string `json:"settings"`
}

func readPluginParams(params json.RawMessage) (pluginParams, error) {
	var p pluginParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return p, fmt.Errorf("invalid params: %w", err)
		}
	}
	return p, nil
}

// pluginTeam is the team file a request is about ("" without a repo).
func pluginTeam(p pluginParams) (string, error) {
	if p.Repo == "" && p.Path == "" {
		return "", nil
	}
	return teamPath(teamParams{Repo: p.Repo, Path: p.Path})
}

func (s *apiServer) plugins(params json.RawMessage) (any, error) {
	p, err := readPluginParams(params)
	if err != nil {
		return nil, err
	}
	file, err := pluginTeam(p)
	if err != nil {
		return nil, err
	}
	return listPlugins(file)
}

func (s *apiServer) addPlugin(params json.RawMessage) (any, error) {
	p, err := readPluginParams(params)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(p.Dir) == "" {
		return nil, errors.New("add_plugin needs dir, the folder that holds " + plugin.ManifestFile)
	}
	m, err := installPlugin(p.Dir)
	if err != nil {
		return nil, err
	}
	return describePlugin(m, nil, "", nil), nil
}

func (s *apiServer) removePlugin(params json.RawMessage) (any, error) {
	p, err := readPluginParams(params)
	if err != nil {
		return nil, err
	}
	if p.ID == "" {
		return nil, errors.New("remove_plugin needs id")
	}
	dir, err := uninstallPlugin(p.ID)
	if err != nil {
		return nil, err
	}
	teams := teamsEnabling(p.ID)
	if teams == nil {
		teams = []string{}
	}
	return map[string]any{"dir": dir, "teams": teams}, nil
}

// setPlugin turns a plugin on or off for a team, or (enable nil) changes
// only its settings. Settings replace the team's settings for the plugin;
// an empty value leaves a setting at its default. Refused, with nothing
// written, when the result would not load.
func (s *apiServer) setPlugin(params json.RawMessage, enable *bool) (any, error) {
	p, err := readPluginParams(params)
	if err != nil {
		return nil, err
	}
	if p.ID == "" {
		return nil, errors.New("the request needs a plugin id")
	}
	file, err := pluginTeam(p)
	if err != nil {
		return nil, err
	}
	if file == "" {
		return nil, errors.New("the request needs the project (repo)")
	}
	_, in, err := installedPlugins()
	if err != nil {
		return nil, err
	}
	m := in.Find(p.ID)
	if m == nil && (enable == nil || *enable) {
		return nil, fmt.Errorf("no plugin %s is installed", p.ID)
	}
	var changes []config.Change
	if enable != nil {
		changes = append(changes, config.Change{Path: []string{"plugins", p.ID, "enabled"}, Value: *enable})
	} else if t, _, _, _ := readTeamForPlugins(file); t != nil && !hasKey(t.Plugins, p.ID) {
		// Settings alone never turn a plugin on: an entry would, so it says off.
		changes = append(changes, config.Change{Path: []string{"plugins", p.ID, "enabled"}, Value: false})
	}
	if p.Settings != nil {
		vals := map[string]any{}
		for k, v := range p.Settings {
			if m != nil && m.Settings[k] == nil {
				return nil, fmt.Errorf("%s has no setting %q", p.ID, k)
			}
			if strings.TrimSpace(v) != "" {
				vals[k] = strings.TrimSpace(v)
			}
		}
		changes = append(changes, config.Change{Path: []string{"plugins", p.ID, "settings"}, Value: vals})
	}
	if len(changes) == 0 {
		return nil, errors.New("nothing to change")
	}
	if _, err := changeTeamPlugins(file, p.IfHash, changes, false); err != nil {
		return nil, err
	}
	return listPlugins(file)
}

func (s *apiServer) pluginDoctor(params json.RawMessage) (any, error) {
	p, err := readPluginParams(params)
	if err != nil {
		return nil, err
	}
	_, in, err := installedPlugins()
	if err != nil {
		return nil, err
	}
	m := in.Find(p.ID)
	if m == nil {
		return nil, fmt.Errorf("no plugin %s is installed", p.ID)
	}
	file, err := pluginTeam(p)
	if err != nil {
		return nil, err
	}
	return doctorFor(context.Background(), m, file), nil
}

// pluginTool is one tool of a plugin's server as agents would see it.
type pluginTool struct {
	Name        string `json:"name"`
	Exposed     string `json:"exposed"`
	Policy      string `json:"policy"` // run, ask or hidden
	ReadOnly    bool   `json:"read_only"`
	Description string `json:"description,omitempty"`
}

type pluginServerTools struct {
	Name   string       `json:"name"`
	Server string       `json:"server,omitempty"`
	Error  string       `json:"error,omitempty"`
	Tools  []pluginTool `json:"tools"`
}

// pluginTools starts a plugin's servers with the team's settings (the
// defaults without a team) and lists the tools each offers, under the
// policy agents would get. Nothing is called.
func (s *apiServer) pluginTools(params json.RawMessage) (any, error) {
	p, err := readPluginParams(params)
	if err != nil {
		return nil, err
	}
	_, in, err := installedPlugins()
	if err != nil {
		return nil, err
	}
	m := in.Find(p.ID)
	if m == nil {
		return nil, fmt.Errorf("no plugin %s is installed", p.ID)
	}
	file, err := pluginTeam(p)
	if err != nil {
		return nil, err
	}
	team, dir := &config.Team{}, m.Dir
	var use *config.PluginUse
	if file != "" {
		if t, _, _, _ := readTeamForPlugins(file); t != nil {
			team, use = t, t.Plugins[p.ID]
			dir = teamDirOf(file)
		}
	}
	c, problems := m.Build(team, use, dir)
	if len(problems) > 0 {
		return nil, &config.Error{Problems: problems}
	}
	work := m.Dir
	if p.Repo != "" {
		work = firstNonEmpty(gitRoot(p.Repo), p.Repo)
	}
	mgr := integrations.New(c.Servers, work, redact.New(), nil)
	defer mgr.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	out := []pluginServerTools{}
	for _, st := range mgr.Status(ctx) {
		row := pluginServerTools{Name: st.Name, Server: st.Server, Error: st.Err, Tools: []pluginTool{}}
		for _, x := range st.Tools {
			row.Tools = append(row.Tools, pluginTool{Name: x.Name, Exposed: x.Exposed, Policy: x.Mode.String(), ReadOnly: x.ReadOnly, Description: sanitize.OneLine(x.Description, 200)})
		}
		for _, h := range st.Hidden {
			row.Tools = append(row.Tools, pluginTool{Name: h, Policy: "hidden"})
		}
		out = append(out, row)
	}
	return out, nil
}
