// Plugins: add-ons installed on this computer (crew's global.yaml lists
// their folders) that a team enables in its team file to get their MCP
// servers and Agent Skills (see package plugin). crew plugins manages them
// from a terminal; the desktop app's Plugins page uses the same functions
// through crew api.

package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mattn/go-isatty"

	"crew/internal/config"
	"crew/internal/doctor"
	"crew/internal/plugin"
)

// installedPlugins reads the plugins installed on this computer.
func installedPlugins() (*config.Global, *plugin.Installed, error) {
	g, err := loadGlobal()
	if err != nil {
		return nil, nil, err
	}
	return g, plugin.LoadInstalled(g.Plugins), nil
}

// addPlugins gives a team the servers and skills of the plugins its file
// enables. teamPath is the team file: relative paths in the plugins'
// settings are relative to its folder.
func addPlugins(t *config.Team, teamPath string) error {
	if len(t.Plugins) == 0 {
		return nil
	}
	_, in, err := installedPlugins()
	if err != nil {
		return err
	}
	return plugin.Apply(t, teamDirOf(teamPath), in)
}

func teamDirOf(teamPath string) string {
	if abs, err := filepath.Abs(teamPath); err == nil {
		teamPath = abs
	}
	return filepath.Dir(teamPath)
}

// ---- what the list and the Plugins page show --------------------------------

// pluginInfo describes an installed plugin, and how a team uses it.
type pluginInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description,omitempty"`
	Dir         string `json:"dir"`
	// Docs is the plugin's documentation file, absolute ("" without one).
	Docs      string         `json:"docs,omitempty"`
	Settings  []*settingInfo `json:"settings"`
	Servers   []*serverInfo  `json:"servers"`
	Skills    []*skillInfo   `json:"skills"`
	HasDoctor bool           `json:"has_doctor"`
	Doctor    string         `json:"doctor,omitempty"` // the doctor command line
	// Listed: the team file has an entry for the plugin; Enabled: it is on.
	Listed  bool `json:"listed"`
	Enabled bool `json:"enabled"`
	// Problems keep the plugin from working with the team (a required
	// setting missing, a server name the team already uses, ...).
	Problems []string `json:"problems,omitempty"`
}

type settingInfo struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Type        string `json:"type"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required"`
	// Default is the manifest's default, worked out (${plugin_dir} filled in).
	Default string `json:"default,omitempty"`
	// Value is what the team file says ("" when it says nothing).
	Value string `json:"value"`
	// Effective is what the plugin gets.
	Effective string `json:"effective"`
	// EnvSet, for a secret, says whether its environment variable is set.
	EnvSet *bool `json:"env_set,omitempty"`
}

type serverInfo struct {
	Name      string   `json:"name"`
	Transport string   `json:"transport"`
	Target    string   `json:"target"`
	Agents    []string `json:"agents"`
	Allow     []string `json:"allow"`
	Approve   []string `json:"approve"`
	Deny      []string `json:"deny"`
	ReadOnly  bool     `json:"read_only"`
	Local     bool     `json:"local"`
	Timeout   int      `json:"timeout_seconds"`
	// Tightened says what the team file adds to the manifest's policy.
	Tightened string `json:"tightened,omitempty"`
	// Policy says in words what happens to the tools no glob names.
	Policy string `json:"policy"`
	// Broad lists allow globs with wildcards, which let agents run tools
	// nobody named without asking.
	Broad []string `json:"broad,omitempty"`
	// EnvRefs are the environment variables the server reads.
	EnvRefs []string `json:"env_refs,omitempty"`
}

type skillInfo struct {
	Name   string   `json:"name"`
	Path   string   `json:"path"`
	Agents []string `json:"agents"`
	// Files come with the skill (its folder's references, examples, ...).
	Files []string `json:"files"`
}

// pluginsResult is what crew plugins list --json and the Plugins page get.
type pluginsResult struct {
	Global string `json:"global"`
	// Team is the team file the enabled states belong to ("" without one).
	Team       string `json:"team,omitempty"`
	TeamExists bool   `json:"team_exists"`
	TeamHash   string `json:"team_hash,omitempty"`
	// TeamProblem says why the team file could not be read for plugins.
	TeamProblem string          `json:"team_problem,omitempty"`
	Plugins     []*pluginInfo   `json:"plugins"`
	Broken      []plugin.Broken `json:"broken,omitempty"`
	// Missing are plugins the team enables that are not installed here.
	Missing []string `json:"missing,omitempty"`
}

// readTeamForPlugins reads a team file for the plugin views: the team even
// when it has problems, and its hash.
func readTeamForPlugins(path string) (*config.Team, string, bool, string) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, "", false, ""
		}
		return nil, "", false, err.Error()
	}
	sum := sha256.Sum256(data)
	t, perr := config.Parse(data, path)
	problem := ""
	if perr != nil {
		problem = perr.Error()
	}
	if t == nil {
		return nil, hex.EncodeToString(sum[:]), true, problem
	}
	return t, hex.EncodeToString(sum[:]), true, problem
}

// listPlugins describes the installed plugins for a team file ("" for none).
func listPlugins(teamFile string) (*pluginsResult, error) {
	g, in, err := installedPlugins()
	if err != nil {
		return nil, err
	}
	res := &pluginsResult{Global: g.Path, Team: teamFile, Plugins: []*pluginInfo{}, Broken: in.Broken}
	var team *config.Team
	if teamFile != "" {
		team, res.TeamHash, res.TeamExists, res.TeamProblem = readTeamForPlugins(teamFile)
	}
	applied := map[string][]string{}
	if team != nil {
		// Apply finds the clashes between plugins and the team's servers.
		if err := plugin.Apply(team, teamDirOf(teamFile), in); err != nil {
			var ce *config.Error
			if errors.As(err, &ce) {
				for _, p := range ce.Problems {
					id := problemPlugin(p)
					applied[id] = append(applied[id], p)
				}
			}
		}
		for _, id := range team.PluginIDs() {
			if in.Find(id) == nil && team.PluginOn(id) {
				res.Missing = append(res.Missing, id)
			}
		}
	}
	for _, m := range in.Plugins {
		res.Plugins = append(res.Plugins, describePlugin(m, team, teamFile, applied[m.ID]))
	}
	return res, nil
}

// problemPlugin names the plugin a problem from plugin.Apply is about.
func problemPlugin(p string) string {
	rest, ok := strings.CutPrefix(p, "plugins.")
	if !ok {
		return ""
	}
	end := strings.IndexAny(rest, ".: ")
	if end < 0 {
		return rest
	}
	return rest[:end]
}

// describePlugin describes a plugin for a team (nil for none). problems are
// those plugin.Apply found for it.
func describePlugin(m *plugin.Manifest, team *config.Team, teamFile string, problems []string) *pluginInfo {
	info := &pluginInfo{ID: m.ID, Name: m.Name, Version: m.Version, Description: m.Description, Dir: m.Dir, Docs: m.DocsPath(),
		HasDoctor: m.Doctor != nil, Settings: []*settingInfo{}, Servers: []*serverInfo{}, Skills: []*skillInfo{}}
	var use *config.PluginUse
	if team != nil {
		use = team.Plugins[m.ID]
		info.Listed = hasKey(team.Plugins, m.ID)
		info.Enabled = team.PluginOn(m.ID)
	}
	t := team
	if t == nil {
		t = &config.Team{}
	}
	c, own := m.Build(t, use, teamDirOf(firstNonEmpty(teamFile, filepath.Join(m.Dir, "team.yaml"))))
	defaults, _ := m.Resolve(nil, m.Dir)
	for _, k := range m.SettingOrder {
		s := m.Settings[k]
		si := &settingInfo{Key: k, Label: s.Label, Type: s.Type, Description: s.Description, Required: s.Required, Default: defaults[k], Effective: c.Values[k]}
		if use != nil {
			si.Value = use.Settings[k]
		}
		if s.Type == plugin.TypeSecret && si.Effective != "" {
			name := strings.TrimSuffix(strings.TrimPrefix(si.Effective, "${"), "}")
			set := os.Getenv(name) != ""
			si.EnvSet = &set
		}
		info.Settings = append(info.Settings, si)
	}
	for _, name := range slices.Sorted(mapsKeys(c.Servers)) {
		s := c.Servers[name]
		orig := m.MCPServers[name]
		si := &serverInfo{Name: name, Transport: s.Transport(), Target: s.Target(), Agents: nonNil(s.Agents), Allow: nonNil(s.Allow),
			Approve: nonNil(s.Approve), Deny: nonNil(s.Deny), ReadOnly: s.ReadOnly, Local: s.Local, Timeout: s.TimeoutSeconds,
			Policy: otherTools(s), EnvRefs: s.EnvRefs()}
		for _, g := range s.Allow {
			if strings.ContainsAny(g, "*?[") {
				si.Broad = append(si.Broad, g)
			}
		}
		var more []string
		if n := len(s.Approve) - len(orig.Approve); n > 0 {
			more = append(more, "asks for "+strings.Join(s.Approve[len(orig.Approve):], ", "))
		}
		if n := len(s.Deny) - len(orig.Deny); n > 0 {
			more = append(more, "hides "+strings.Join(s.Deny[len(orig.Deny):], ", "))
		}
		if s.ReadOnly && !orig.ReadOnly {
			more = append(more, "read-only tools only")
		}
		if !slices.Equal(s.Agents, orig.Agents) {
			more = append(more, "only for "+strings.Join(s.Agents, ", "))
		}
		si.Tightened = strings.Join(more, "; ")
		info.Servers = append(info.Servers, si)
	}
	for _, sk := range m.Skills {
		info.Skills = append(info.Skills, &skillInfo{Name: m.ID + "/" + filepath.ToSlash(filepath.Clean(sk.Path)), Path: sk.Path, Agents: nonNil(sk.Agents), Files: nonNil(m.SkillFiles(sk.Path))})
	}
	if d := m.Doctor; d != nil {
		info.Doctor = strings.TrimSpace(m.Substitute(d.Command, c.Values) + " " + m.Substitute(strings.Join(d.Args, " "), c.Values))
	}
	if info.Enabled {
		info.Problems = problems
	} else {
		info.Problems = own
	}
	return info
}

func hasKey[V any](m map[string]V, k string) bool {
	_, ok := m[k]
	return ok
}

func mapsKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// otherTools says what happens to a server's tools that no glob names.
func otherTools(s *config.MCPServer) string {
	if s.ReadOnly {
		return "other tools: read-only ones run; the rest are hidden"
	}
	return "other tools: read-only ones run; the rest ask you each time"
}

// printPlugin writes what a plugin adds, its servers and their tool policy
// first: what enabling it gives the team.
func printPlugin(p *pluginInfo, team string) {
	state := "installed"
	switch {
	case p.Enabled:
		state = "enabled for " + team
	case p.Listed:
		state = "turned off in " + team
	case team != "":
		state = "not enabled for " + team
	}
	fmt.Printf("%s (%s) %s  —  %s\n", sBoldText(p.Name), p.ID, p.Version, state)
	if p.Description != "" {
		fmt.Printf("  %s\n", p.Description)
	}
	fmt.Printf("  folder    %s\n", p.Dir)
	for i, s := range p.Servers {
		label := "servers"
		if i > 0 {
			label = ""
		}
		agents := "all agents"
		if len(s.Agents) > 0 {
			agents = strings.Join(s.Agents, ", ")
		}
		local := ""
		if s.Local {
			local = ", local"
		}
		fmt.Printf("  %-9s %s  (%s%s)  %s\n", label, s.Name, agents, local, s.Target)
		if len(s.Allow) > 0 {
			fmt.Printf("              run without asking: %s\n", strings.Join(s.Allow, ", "))
		}
		if len(s.Approve) > 0 {
			fmt.Printf("              ask you each time:  %s\n", strings.Join(s.Approve, ", "))
		}
		if len(s.Deny) > 0 {
			fmt.Printf("              hidden:             %s\n", strings.Join(s.Deny, ", "))
		}
		fmt.Printf("              %s\n", s.Policy)
		if s.Tightened != "" {
			fmt.Printf("              this team file: %s\n", s.Tightened)
		}
		if len(s.Broad) > 0 {
			fmt.Printf("              ! %s lets agents run tools nobody named without asking\n", strings.Join(s.Broad, ", "))
		}
	}
	for i, s := range p.Skills {
		label := "skills"
		if i > 0 {
			label = ""
		}
		who := "all agents"
		if len(s.Agents) > 0 {
			who = strings.Join(s.Agents, ", ")
		}
		files := ""
		if len(s.Files) > 0 {
			files = fmt.Sprintf("; with %d files it refers to, read on demand", len(s.Files))
		}
		fmt.Printf("  %-9s %s  (%s%s)\n", label, s.Path, who, files)
	}
	for i, s := range p.Settings {
		label := "settings"
		if i > 0 {
			label = ""
		}
		v := s.Effective
		if v == "" {
			v = "(not set)"
		}
		from := "default"
		if s.Value != "" {
			from = "team file"
		}
		extra := ""
		if s.EnvSet != nil && !*s.EnvSet {
			extra = ", not set in this environment"
		}
		fmt.Printf("  %-9s %s = %s  (%s; %s%s)\n", label, s.Key, v, s.Label, from, extra)
	}
	if p.Doctor != "" {
		fmt.Printf("  doctor    %s\n", p.Doctor)
	}
	if p.Docs != "" {
		fmt.Printf("  docs      %s\n", p.Docs)
	}
	for _, q := range p.Problems {
		fmt.Printf("  ✗ %s\n", q)
	}
}

// ---- crew plugins ---------------------------------------------------------------

func cmdPlugins(args []string) error {
	sub := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	switch sub {
	case "list", "ls":
		return pluginsList(args)
	case "add", "install":
		return pluginsAdd(args)
	case "remove", "rm", "uninstall":
		return pluginsRemove(args)
	case "enable":
		return pluginsEnable(args)
	case "disable":
		return pluginsDisable(args)
	case "doctor", "check":
		return pluginsDoctor(args)
	}
	return usageErr("crew plugins takes list, add, remove, enable, disable or doctor (got %q)", sub)
}

// pluginTeamFile is the team file a plugins command works on: --team, or
// the one in this directory ("" when there is none and none was named).
func pluginTeamFile(flagValue string) string {
	if flagValue != "" {
		return flagValue
	}
	if _, err := os.Stat(defaultTeamFile()); err == nil {
		return defaultTeamFile()
	}
	return ""
}

func pluginsList(args []string) error {
	fs := flag.NewFlagSet("plugins list", flag.ContinueOnError)
	team := fs.String("team", "", "")
	asJSON := fs.Bool("json", false, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return usageErr("crew plugins list takes no arguments")
	}
	res, err := listPlugins(pluginTeamFile(*team))
	if err != nil {
		return err
	}
	if *asJSON {
		printJSON(res)
		return nil
	}
	if len(res.Plugins) == 0 && len(res.Broken) == 0 {
		fmt.Printf("No plugins are installed. Add one with: crew plugins add FOLDER (a folder with a %s)\n", plugin.ManifestFile)
	}
	for i, p := range res.Plugins {
		if i > 0 {
			fmt.Println()
		}
		printPlugin(p, res.Team)
	}
	for _, b := range res.Broken {
		fmt.Printf("\n✗ %s\n  %s\n  (crew plugins remove %s takes it off the list)\n", b.Dir, indent(b.Err), b.Dir)
	}
	for _, id := range res.Missing {
		fmt.Printf("\n✗ %s enables %s, which is not installed here: crew plugins add FOLDER, or crew plugins disable %s\n", res.Team, id, id)
	}
	if res.TeamProblem != "" {
		fmt.Printf("\n! %s\n", res.TeamProblem)
	}
	return nil
}

// installPlugin adds a plugin folder to global.yaml and returns its
// manifest. Adding grants nothing: teams enable it themselves.
func installPlugin(dir string) (*plugin.Manifest, error) {
	m, err := plugin.Load(dir)
	if err != nil {
		return nil, err
	}
	g, in, err := installedPlugins()
	if err != nil {
		return nil, err
	}
	if have := in.FindDir(m.Dir); have != nil {
		return m, nil
	}
	if other := in.Find(m.ID); other != nil {
		return nil, fmt.Errorf("a plugin with id %s is already installed from %s; remove it first (crew plugins remove %s)", m.ID, other.Dir, m.ID)
	}
	for _, d := range g.Plugins {
		if config.PathKey(d) == config.PathKey(m.Dir) {
			return m, nil // listed, though it did not load before
		}
	}
	dirs := append(slices.Clone(g.Plugins), m.Dir)
	if err := editGlobal([]config.Change{{Path: []string{"plugins"}, Value: dirs}}); err != nil {
		return nil, err
	}
	return m, nil
}

// uninstallPlugin takes a plugin (by id or folder) off global.yaml and
// returns the folder.
func uninstallPlugin(ref string) (string, error) {
	g, in, err := installedPlugins()
	if err != nil {
		return "", err
	}
	dir := ""
	if m := in.Find(ref); m != nil {
		dir = m.Dir
	} else {
		abs, _ := filepath.Abs(ref)
		for _, d := range g.Plugins {
			if config.PathKey(d) == config.PathKey(abs) || config.PathKey(d) == config.PathKey(ref) {
				dir = d
			}
		}
	}
	if dir == "" {
		var ids []string
		for _, m := range in.Plugins {
			ids = append(ids, m.ID)
		}
		if len(ids) == 0 {
			return "", usageErr("no plugin %s is installed (none are)", ref)
		}
		return "", usageErr("no plugin %s is installed (installed: %s)", ref, strings.Join(ids, ", "))
	}
	var keep []any
	for _, d := range g.Plugins {
		if config.PathKey(d) != config.PathKey(dir) {
			keep = append(keep, d)
		}
	}
	var value any = keep
	if len(keep) == 0 {
		value = nil
	}
	if err := editGlobal([]config.Change{{Path: []string{"plugins"}, Value: value}}); err != nil {
		return "", err
	}
	return dir, nil
}

// teamsEnabling lists the known projects whose team file enables a plugin.
func teamsEnabling(id string) []string {
	var out []string
	for _, p := range knownProjects() {
		f := teamFileIn(p.Repo)
		if f == "" {
			continue
		}
		if t, _, _, _ := readTeamForPlugins(f); t != nil && t.PluginOn(id) {
			out = append(out, f)
		}
	}
	return out
}

func pluginsAdd(args []string) error {
	fs := flag.NewFlagSet("plugins add", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return usageErr("crew plugins add FOLDER (the folder that holds %s)", plugin.ManifestFile)
	}
	m, err := installPlugin(rest[0])
	if err != nil {
		return err
	}
	info := describePlugin(m, nil, "", nil)
	if *asJSON {
		printJSON(info)
		return nil
	}
	printPlugin(info, "")
	fmt.Printf("\nInstalled %s. It does nothing until a team enables it: crew plugins enable %s (in the project)\n", m.ID, m.ID)
	return nil
}

func pluginsRemove(args []string) error {
	fs := flag.NewFlagSet("plugins remove", flag.ContinueOnError)
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return usageErr("crew plugins remove ID (or the plugin's folder)")
	}
	_, in, err := installedPlugins()
	if err != nil {
		return err
	}
	id := rest[0]
	if m := in.Find(id); m == nil {
		if m := in.FindDir(id); m != nil {
			id = m.ID
		}
	}
	dir, err := uninstallPlugin(rest[0])
	if err != nil {
		return err
	}
	fmt.Printf("Removed %s from the installed plugins; its folder %s is left as it is.\n", id, dir)
	if teams := teamsEnabling(id); len(teams) > 0 {
		fmt.Printf("These team files still enable it and will not load until you add it again or disable it there:\n  %s\n", strings.Join(teams, "\n  "))
	}
	return nil
}

// stdinTTY reports whether crew can ask questions on the terminal (a
// variable so tests can say it cannot).
var stdinTTY = func() bool {
	return isatty.IsTerminal(os.Stdin.Fd()) || isatty.IsCygwinTerminal(os.Stdin.Fd())
}

var stdinLines = bufio.NewReader(os.Stdin)

func askLine(q string) string {
	fmt.Print(q)
	line, _ := stdinLines.ReadString('\n')
	return strings.TrimSpace(line)
}

func pluginsEnable(args []string) error {
	fs := flag.NewFlagSet("plugins enable", flag.ContinueOnError)
	team := fs.String("team", "", "")
	yes := fs.Bool("yes", false, "")
	var sets multiFlag
	fs.Var(&sets, "set", "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return usageErr("crew plugins enable ID [--set KEY=VALUE]... [--team team.yaml] [--yes]")
	}
	id := rest[0]
	file := pluginTeamFile(*team)
	if file == "" {
		return usageErr("no team file here; create one with crew init, or pass --team")
	}
	_, in, err := installedPlugins()
	if err != nil {
		return err
	}
	m := in.Find(id)
	if m == nil {
		return usageErr("no plugin %s is installed; add its folder first: crew plugins add FOLDER", id)
	}
	t, hash, exists, problem := readTeamForPlugins(file)
	if !exists {
		return usageErr("team file %s not found; create one with crew init", file)
	}
	if t == nil {
		return errors.New(problem)
	}
	settings := map[string]string{}
	if u := t.Plugins[id]; u != nil {
		for k, v := range u.Settings {
			settings[k] = v
		}
	}
	for _, s := range sets {
		k, v, ok := strings.Cut(s, "=")
		if !ok {
			return usageErr("--set expects KEY=VALUE")
		}
		if m.Settings[k] == nil {
			return usageErr("%s has no setting %q (its settings: %s)", id, k, strings.Join(m.SettingOrder, ", "))
		}
		settings[k] = v
	}
	// What enabling gives the team comes first: its servers and their policy.
	info := describePlugin(m, t, file, nil)
	printPlugin(info, file)
	interactive := stdinTTY() && !*yes
	if interactive {
		fmt.Println()
		given := map[string]bool{}
		for _, s := range sets {
			k, _, _ := strings.Cut(s, "=")
			given[k] = true
		}
		for _, k := range m.SettingOrder {
			s := m.Settings[k]
			if given[k] {
				continue
			}
			cur := settings[k]
			shown := cur
			if shown == "" {
				shown = describeSetting(info, k).Default
			}
			hint := ""
			if s.Type == plugin.TypeSecret {
				hint = " (the name of the environment variable that holds it, never the secret)"
			}
			a := askLine(fmt.Sprintf("%s%s [%s]: ", s.Label, hint, shown))
			if a != "" {
				settings[k] = a
			}
		}
	}
	vals := map[string]any{}
	for k, v := range settings {
		if strings.TrimSpace(v) != "" {
			vals[k] = v
		}
	}
	changes := []config.Change{{Path: []string{"plugins", id, "enabled"}, Value: true}, {Path: []string{"plugins", id, "settings"}, Value: vals}}
	// Check before asking, so the question is about a change that works.
	if _, err := changeTeamPlugins(file, hash, changes, true); err != nil {
		return err
	}
	if interactive {
		if a := strings.ToLower(askLine(fmt.Sprintf("\nEnable %s for %s? Its servers and skills reach the agents above under that policy. [y/N] ", id, file))); a != "y" && a != "yes" {
			fmt.Println("nothing changed")
			return nil
		}
	} else if !*yes {
		return usageErr("crew plugins enable changes %s; check the servers and tool policy above, then run it again with --yes", file)
	}
	if _, err := changeTeamPlugins(file, hash, changes, false); err != nil {
		return err
	}
	fmt.Printf("\nEnabled %s for %s. Runs started from now on get its servers; crew mcp lists their tools, and crew plugins doctor %s checks it.\n", id, file, id)
	for _, s := range info.Settings {
		if s.Type == plugin.TypeSecret && settings[s.Key] != "" {
			name := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(settings[s.Key]), "${"), "}")
			if os.Getenv(name) == "" {
				fmt.Printf("%s is not set here: save it with crew keys set %s\n", name, name)
			}
		}
	}
	return nil
}

func describeSetting(p *pluginInfo, key string) *settingInfo {
	for _, s := range p.Settings {
		if s.Key == key {
			return s
		}
	}
	return &settingInfo{}
}

func pluginsDisable(args []string) error {
	fs := flag.NewFlagSet("plugins disable", flag.ContinueOnError)
	team := fs.String("team", "", "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return usageErr("crew plugins disable ID [--team team.yaml]")
	}
	id := rest[0]
	file := pluginTeamFile(*team)
	if file == "" {
		return usageErr("no team file here; pass --team")
	}
	t, hash, exists, problem := readTeamForPlugins(file)
	switch {
	case !exists:
		return usageErr("team file %s not found", file)
	case t == nil:
		return errors.New(problem)
	case !hasKey(t.Plugins, id):
		return usageErr("%s does not enable %s", file, id)
	}
	if _, err := changeTeamPlugins(file, hash, []config.Change{{Path: []string{"plugins", id, "enabled"}, Value: false}}, false); err != nil {
		return err
	}
	fmt.Printf("Turned %s off for %s. Its settings stay in the file (delete plugins.%s to forget them); runs started from now on go without it.\n", id, file, id)
	return nil
}

func pluginsDoctor(args []string) error {
	fs := flag.NewFlagSet("plugins doctor", flag.ContinueOnError)
	team := fs.String("team", "", "")
	asJSON := fs.Bool("json", false, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	_, in, err := installedPlugins()
	if err != nil {
		return err
	}
	file := pluginTeamFile(*team)
	var results []*plugin.Health
	failed := false
	for _, m := range in.Plugins {
		if len(rest) > 0 && !slices.Contains(rest, m.ID) {
			continue
		}
		h := doctorFor(context.Background(), m, file)
		failed = failed || h.Status == "fail"
		results = append(results, h)
	}
	for _, id := range rest {
		if in.Find(id) == nil {
			return usageErr("no plugin %s is installed", id)
		}
	}
	if *asJSON {
		if results == nil {
			results = []*plugin.Health{}
		}
		printJSON(results)
	} else {
		if len(results) == 0 {
			fmt.Println("No plugins are installed.")
		}
		for _, h := range results {
			mark := map[string]string{"ok": "✓", "fail": "✗", "none": "-"}[h.Status]
			fmt.Printf("%s %s: %s\n", mark, h.Plugin, h.Summary)
			if h.Command != "" {
				fmt.Printf("  ran %s (%.1fs)\n", h.Command, h.Seconds)
			}
			if h.Status == "fail" && h.Output != "" && len(h.Problems) == 0 {
				fmt.Printf("  %s\n", indent(limitText(h.Output, 2000)))
			}
		}
	}
	if failed {
		return &exitErr{code: exitFailure}
	}
	return nil
}

// doctorFor runs a plugin's doctor with a team's settings (the defaults
// without a team, or when the team does not list the plugin).
func doctorFor(ctx context.Context, m *plugin.Manifest, teamFile string) *plugin.Health {
	var use *config.PluginUse
	dir := m.Dir
	if teamFile != "" {
		if t, _, _, _ := readTeamForPlugins(teamFile); t != nil {
			use = t.Plugins[m.ID]
			dir = teamDirOf(teamFile)
		}
	}
	given := map[string]string(nil)
	if use != nil {
		given = use.Settings
	}
	vals, problems := m.Resolve(given, dir)
	if len(problems) > 0 {
		return &plugin.Health{Plugin: m.ID, Status: "fail", Summary: strings.Join(problems, "; ")}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	return m.RunDoctor(ctx, vals)
}

func limitText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// ---- writing ------------------------------------------------------------------

// editGlobal applies changes to global.yaml, making it if need be. The
// result must check out; otherwise nothing is written.
func editGlobal(changes []config.Change) error {
	path, err := config.GlobalPath()
	if err != nil {
		return err
	}
	teamWrite.Lock()
	defer teamWrite.Unlock()
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		data = []byte(globalHeader)
	case err != nil:
		return err
	}
	out, err := config.Edit(data, changes)
	if err != nil {
		return err
	}
	if _, err := config.ParseGlobal(out, path); err != nil {
		return globalErr(path, err)
	}
	return writeAtomic(path, out, 0o600)
}

// changeTeamPlugins applies changes to a team file's plugins section. The
// result must be a valid team file, and must bring no new problems with the
// installed plugins (a missing setting, a server name the team already
// uses); otherwise nothing is written. With dryRun it only checks.
func changeTeamPlugins(path, ifHash string, changes []config.Change, dryRun bool) (*config.Team, error) {
	teamWrite.Lock()
	defer teamWrite.Unlock()
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%s does not exist; create it with crew init", path)
		}
		return nil, err
	}
	if ifHash != "" {
		if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != ifHash {
			return nil, fmt.Errorf("%s changed on disk since it was read; reload and try again", filepath.Base(path))
		}
	}
	out, err := config.Edit(data, changes)
	if err != nil {
		return nil, err
	}
	after, err := config.Parse(out, path)
	if err != nil {
		return nil, err
	}
	_, in, err := installedPlugins()
	if err != nil {
		return nil, err
	}
	dir := teamDirOf(path)
	var was []string
	if before, _ := config.Parse(data, path); before != nil {
		was = applyProblems(before, dir, in)
	}
	var fresh []string
	for _, p := range applyProblems(after, dir, in) {
		if !slices.Contains(was, p) {
			fresh = append(fresh, p)
		}
	}
	if len(fresh) > 0 {
		return nil, &config.Error{Problems: fresh}
	}
	if dryRun {
		return after, nil
	}
	st, _ := os.Stat(path)
	mode := os.FileMode(0o644)
	if st != nil {
		mode = st.Mode().Perm()
	}
	if err := writeAtomic(path, out, mode); err != nil {
		return nil, err
	}
	return after, nil
}

func applyProblems(t *config.Team, dir string, in *plugin.Installed) []string {
	err := plugin.Apply(t, dir, in)
	var ce *config.Error
	if errors.As(err, &ce) {
		return ce.Problems
	}
	if err != nil {
		return []string{err.Error()}
	}
	return nil
}

func writeAtomic(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".crew-tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// ---- crew doctor --------------------------------------------------------------

// checkPlugins adds the plugins area to a doctor report: for a team, the
// health of each plugin it enables (its doctor command run with the team's
// settings) and what keeps one from loading (applyErr); without a team, each
// installed plugin's health with its default settings.
func checkPlugins(ctx context.Context, r *doctor.Report, t *config.Team, teamFile string, applyErr error) {
	add := func(name, status, format string, args ...any) {
		r.Checks = append(r.Checks, doctor.Check{Area: "plugins", Name: name, Status: status, Detail: fmt.Sprintf(format, args...)})
		if status == "fail" {
			r.OK = false
		}
	}
	g, in, err := installedPlugins()
	if err != nil {
		add("installed", "fail", "%v", err)
		return
	}
	if len(g.Plugins) == 0 && (t == nil || len(t.Plugins) == 0) {
		return
	}
	byPlugin := map[string][]string{}
	var ce *config.Error
	if errors.As(applyErr, &ce) {
		for _, p := range ce.Problems {
			id := problemPlugin(p)
			byPlugin[id] = append(byPlugin[id], p)
		}
	} else if applyErr != nil {
		byPlugin[""] = append(byPlugin[""], applyErr.Error())
	}
	for _, p := range byPlugin[""] {
		add("team", "fail", "%s", p)
	}
	for _, b := range in.Broken {
		add(filepath.Base(b.Dir), "warn", "installed folder %s cannot be used: %s", b.Dir, b.Err)
	}
	servers := map[string][]string{}
	if t != nil {
		servers = t.PluginServers()
		for _, id := range t.PluginIDs() {
			if in.Find(id) == nil && t.PluginOn(id) {
				add(id, "fail", "%s", strings.Join(byPlugin[id], "; "))
			}
		}
	}
	for _, m := range in.Plugins {
		name := m.ID + " " + m.Version
		switch {
		case t != nil && t.PluginOn(m.ID):
			if probs := byPlugin[m.ID]; len(probs) > 0 {
				add(name, "fail", "%s", strings.Join(probs, "; "))
				continue
			}
			h := doctorFor(ctx, m, teamFile)
			detail := h.Summary
			if s := servers[m.ID]; len(s) > 0 {
				detail += "; servers " + strings.Join(s, ", ")
			}
			if len(t.Skills) > 0 {
				var mine []string
				for _, s := range t.Skills {
					if s.Plugin == m.ID && !s.Resource {
						mine = append(mine, s.Name)
					}
				}
				if len(mine) > 0 {
					detail += "; skills " + strings.Join(mine, ", ")
				}
			}
			switch h.Status {
			case "fail":
				add(name, "fail", "%s (crew plugins doctor %s shows the output)", detail, m.ID)
			default:
				add(name, "ok", "%s", detail)
			}
		case t != nil:
			add(name, "ok", "installed; not enabled for this team (crew plugins enable %s)", m.ID)
		default:
			h := doctorFor(ctx, m, "")
			status := "ok"
			if h.Status == "fail" {
				status = "warn" // survey: nothing depends on it yet
			}
			add(name, status, "%s (default settings)", h.Summary)
		}
	}
}
