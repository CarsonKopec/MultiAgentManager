package config

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
)

// PluginUse is a team's use of an add-on installed on this computer (see
// package plugin): whether it is on, its settings, and any tightening of the
// tool policy its manifest sets. A plugin is on when the team lists it and
// enabled is not false; turning it off keeps its settings.
type PluginUse struct {
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// Settings are the values of the manifest's settings, by key. A secret
	// setting's value names the environment variable that holds the secret,
	// never the secret itself.
	Settings map[string]string `yaml:"settings,omitempty" json:"settings,omitempty"`
	// Servers tightens the policy of the plugin's MCP servers, by name.
	Servers map[string]*PluginServer `yaml:"servers,omitempty" json:"servers,omitempty"`
}

// PluginOn reports whether the team uses a plugin: its file lists it (an
// entry with nothing under it counts) and does not turn it off.
func (t *Team) PluginOn(id string) bool {
	u, ok := t.Plugins[id]
	return ok && (u == nil || u.Enabled == nil || *u.Enabled)
}

// PluginServer narrows one of a plugin's MCP servers for this team. It can
// only take away: fewer agents, more tools that ask, more tools hidden.
type PluginServer struct {
	// Agents limits the server to some of the agents the manifest gives it
	// (agent names or roles).
	Agents []string `yaml:"agents,omitempty" json:"agents,omitempty"`
	// Approve and Deny add to the manifest's globs: approve beats allow, and
	// deny hides a tool whatever else matches it.
	Approve []string `yaml:"approve,omitempty" json:"approve,omitempty"`
	Deny    []string `yaml:"deny,omitempty" json:"deny,omitempty"`
	// ReadOnly hides every tool that would need the human's approval.
	ReadOnly bool `yaml:"read_only,omitempty" json:"read_only,omitempty"`
}

// Skill is an Agent Skill file from a plugin the team enables. Runs attach
// it as a document that only the agents it names see (coord.SkillKind).
type Skill struct {
	// Name is how agents refer to it with read_document:
	// <plugin id>/<path in the plugin>.
	Name   string `json:"name"`
	Plugin string `json:"plugin"`
	// Agents are agent names or roles; empty means every agent.
	Agents []string `json:"agents,omitempty"`
	// Resource marks a file that comes with a skill (one in the folder of
	// its SKILL.md, such as references/api.md): agents see it listed and
	// read it when the skill refers to it, instead of getting it in full.
	Resource bool `json:"resource,omitempty"`
	// Content is read when the team is loaded and saved with each run.
	Content string `json:"-"`
}

// ServesAgent reports whether an agent gets the skill.
func (s *Skill) ServesAgent(name, role string) bool {
	if len(s.Agents) == 0 {
		return true
	}
	return contains(s.Agents, name) || contains(s.Agents, CanonicalRole(role))
}

// PluginSource marks, in Team.Sources, the MCP servers a team got from a
// plugin it enables: "plugin:<id>".
const PluginSource = "plugin:"

var (
	pluginID    = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	settingName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
)

// ValidPluginID reports whether id can name a plugin.
func ValidPluginID(id string) bool { return pluginID.MatchString(id) && id != "crew" }

// ValidSettingName reports whether key can name a plugin setting.
func ValidSettingName(key string) bool { return settingName.MatchString(key) }

// ValidServerName reports whether name can name an MCP server.
func ValidServerName(name string) bool { return mcpServerName.MatchString(name) && name != "crew" }

// IsEnvName reports whether s is a valid environment variable name.
func IsEnvName(s string) bool { return envName.MatchString(s) }

// PluginIDs returns the ids the team lists, sorted.
func (t *Team) PluginIDs() []string { return sortedKeys(t.Plugins) }

// PluginOf names the plugin a server came from ("" for the team's own and
// global servers).
func (t *Team) PluginOf(server string) string {
	id, ok := strings.CutPrefix(t.Sources["mcp_servers."+server], PluginSource)
	if !ok {
		return ""
	}
	return id
}

// validatePlugins checks the shape of the plugins section. Whether the
// plugins are installed, and their settings, are checked when the team is
// loaded with them (plugin.Apply).
func (t *Team) validatePlugins(add func(format string, args ...any)) {
	for _, id := range sortedKeys(t.Plugins) {
		u := t.Plugins[id]
		where := "plugins." + id
		if !ValidPluginID(id) {
			add("%s: plugin ids are 1-32 lowercase letters, digits or hyphens, starting with a letter", where)
		}
		if u == nil {
			continue
		}
		for _, k := range sortedKeys(u.Settings) {
			if !ValidSettingName(k) {
				add("%s.settings: %q is not a setting name (lowercase letters, digits and _, starting with a letter)", where, k)
			}
		}
		for _, name := range sortedKeys(u.Servers) {
			s := u.Servers[name]
			if !ValidServerName(name) {
				add("%s.servers: %q is not an MCP server name", where, name)
			}
			if s == nil {
				continue
			}
			for field, globs := range map[string][]string{"approve": s.Approve, "deny": s.Deny} {
				for _, g := range globs {
					if _, err := path.Match(g, "x"); err != nil || g == "" {
						add("%s.servers.%s.%s: %q is not a valid tool-name glob", where, name, field, g)
					}
				}
			}
			for _, a := range s.Agents {
				if t.Agents[a] == nil && !contains(Roles, CanonicalRole(a)) {
					add("%s.servers.%s.agents: %q is neither an agent name nor a role", where, name, a)
				}
			}
		}
	}
}

// CheckMCPServers checks servers a plugin adds as the team's own servers are
// checked, under the team's data policy, and returns the problems.
func (t *Team) CheckMCPServers(servers map[string]*MCPServer) []string {
	c := &Team{MCPServers: servers, DataPolicy: t.DataPolicy, Agents: t.Agents, Inference: t.Inference, Sources: map[string]string{}}
	if c.DataPolicy == "" {
		c.DataPolicy = PolicyMixed
	}
	var p []string
	c.validateMCP(func(format string, args ...any) { p = append(p, fmt.Sprintf(format, args...)) })
	return p
}

// CheckManifestServers checks a plugin manifest's servers, which may name
// only roles in agents, under no particular team.
func CheckManifestServers(servers map[string]*MCPServer) []string {
	c := &Team{MCPServers: servers, DataPolicy: PolicyMixed, Sources: map[string]string{}, global: true}
	c.defaultMCP()
	var p []string
	c.validateMCP(func(format string, args ...any) { p = append(p, fmt.Sprintf(format, args...)) })
	return p
}

// DefaultMCPTimeout is the tool-call bound of a server that sets none.
const DefaultMCPTimeout = 60

// PluginServers lists the team's servers that came from plugins, by plugin.
func (t *Team) PluginServers() map[string][]string {
	out := map[string][]string{}
	for _, name := range sortedKeys(t.MCPServers) {
		if id := t.PluginOf(name); id != "" {
			out[id] = append(out[id], name)
		}
	}
	for id := range out {
		sort.Strings(out[id])
	}
	return out
}

// effectivePlugins renders the plugin lines of the effective configuration.
func (t *Team) effectivePlugins(line func(key string, val any)) {
	servers := t.PluginServers()
	for _, id := range sortedKeys(t.Plugins) {
		u := t.Plugins[id]
		p := "plugins." + id
		if !t.PluginOn(id) {
			line(p+".enabled", false)
			continue
		}
		line(p+".enabled", true)
		if u != nil {
			for _, k := range sortedKeys(u.Settings) {
				line(p+".settings."+k, u.Settings[k])
			}
		}
		if s := servers[id]; len(s) > 0 {
			line(p+".mcp_servers", strings.Join(s, ", "))
		}
	}
	for _, s := range t.Skills {
		if s.Resource {
			continue
		}
		who := "all agents"
		if len(s.Agents) > 0 {
			who = strings.Join(s.Agents, ", ")
		}
		line("skills."+s.Name, who)
	}
}
