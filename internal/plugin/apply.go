package plugin

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"crew/internal/config"
)

// Installed are the plugins installed on this computer: those that load,
// and the folders whose manifest does not.
type Installed struct {
	Plugins []*Manifest
	Broken  []Broken
}

// Broken is an installed folder whose manifest cannot be used.
type Broken struct {
	Dir string `json:"dir"`
	Err string `json:"error"`
}

// LoadInstalled reads the manifest in each folder. Two folders with the same
// id leave the second one broken.
func LoadInstalled(dirs []string) *Installed {
	in := &Installed{}
	for _, d := range dirs {
		m, err := Load(d)
		switch {
		case err != nil:
			in.Broken = append(in.Broken, Broken{Dir: d, Err: err.Error()})
		case in.Find(m.ID) != nil:
			in.Broken = append(in.Broken, Broken{Dir: d, Err: fmt.Sprintf("its id %s is already taken by the plugin in %s", m.ID, in.Find(m.ID).Dir)})
		default:
			in.Plugins = append(in.Plugins, m)
		}
	}
	return in
}

// Find returns the installed plugin with an id, or nil.
func (in *Installed) Find(id string) *Manifest {
	if in == nil {
		return nil
	}
	for _, m := range in.Plugins {
		if m.ID == id {
			return m
		}
	}
	return nil
}

// FindDir returns the installed plugin in a folder, or nil.
func (in *Installed) FindDir(dir string) *Manifest {
	if in == nil {
		return nil
	}
	for _, m := range in.Plugins {
		if config.PathKey(m.Dir) == config.PathKey(dir) {
			return m
		}
	}
	return nil
}

// Contribution is what one plugin adds to a team.
type Contribution struct {
	Plugin  *Manifest
	Values  Values
	Servers map[string]*config.MCPServer
	Skills  []*config.Skill
}

// Build works out what the plugin adds to a team that uses it as u says:
// its settings, its servers with any tightening the team file adds, and its
// skills. teamDir resolves relative paths in the team's settings. Problems
// name the team file's keys.
func (m *Manifest) Build(t *config.Team, u *config.PluginUse, teamDir string) (*Contribution, []string) {
	if u == nil {
		u = &config.PluginUse{}
	}
	vals, p := m.Resolve(u.Settings, teamDir)
	c := &Contribution{Plugin: m, Values: vals, Servers: m.Servers(vals)}
	where := "plugins." + m.ID + ".servers."
	for _, name := range sortedKeys(u.Servers) {
		o, s := u.Servers[name], c.Servers[name]
		if s == nil {
			p = append(p, fmt.Sprintf("%s%s: %s has no MCP server named %s (it has %s)", where, name, m.ID, name, strings.Join(sortedKeys(m.MCPServers), ", ")))
			continue
		}
		if o == nil {
			continue
		}
		// A team file can only take away.
		s.Approve = append(s.Approve, o.Approve...)
		s.Deny = append(s.Deny, o.Deny...)
		s.ReadOnly = s.ReadOnly || o.ReadOnly
		if len(o.Agents) > 0 {
			ok := true
			for _, a := range o.Agents {
				role := config.CanonicalRole(a)
				if ag := t.Agents[a]; ag != nil {
					role = ag.Role
				}
				if len(s.Agents) > 0 && !slices.Contains(s.Agents, role) {
					ok = false
					p = append(p, fmt.Sprintf("%s%s.agents: %s is not among the agents the plugin gives this server (%s); a team file can only narrow them", where, name, a, strings.Join(s.Agents, ", ")))
				}
			}
			if ok {
				s.Agents = slices.Clone(o.Agents)
			}
		}
	}
	for _, sk := range m.Skills {
		text, err := m.skillText(sk.Path)
		if err != nil {
			p = append(p, fmt.Sprintf("plugins.%s: skill %v", m.ID, err))
			continue
		}
		c.Skills = append(c.Skills, &config.Skill{Name: m.ID + "/" + filepath.ToSlash(filepath.Clean(sk.Path)), Plugin: m.ID, Agents: slices.Clone(sk.Agents), Content: text})
	}
	// The files that come with each skill, unless the manifest lists them
	// as skills of their own.
	have := map[string]bool{}
	for _, s := range c.Skills {
		have[s.Name] = true
	}
	for _, sk := range m.Skills {
		for _, rel := range m.SkillFiles(sk.Path) {
			name := m.ID + "/" + rel
			if have[name] {
				continue
			}
			text, err := m.skillText(rel)
			if err != nil {
				continue
			}
			have[name] = true
			c.Skills = append(c.Skills, &config.Skill{Name: name, Plugin: m.ID, Agents: slices.Clone(sk.Agents), Resource: true, Content: text})
		}
	}
	return c, p
}

// Apply gives a team the servers and skills of every plugin it enables,
// after checking them as the team's own servers are checked. A server name
// that one of the team's own servers already has, or that two plugins
// share, is an error: crew never replaces a server silently. A plugin's
// server replaces a global one of the same name (GlobalUse says so). Apply
// may run again on the same team: it starts from the team's own servers.
func Apply(t *config.Team, teamDir string, in *Installed) error {
	for name := range t.MCPServers {
		if t.PluginOf(name) != "" {
			delete(t.MCPServers, name)
			delete(t.Sources, "mcp_servers."+name)
		}
	}
	t.Skills = nil
	var p []string
	for _, id := range t.PluginIDs() {
		u := t.Plugins[id]
		if !t.PluginOn(id) {
			continue
		}
		m := in.Find(id)
		if m == nil {
			p = append(p, notInstalled(id, in))
			continue
		}
		c, probs := m.Build(t, u, teamDir)
		for _, name := range sortedKeys(c.Servers) {
			own := t.MCPServers[name]
			switch {
			case own == nil, strings.HasPrefix(t.Sources["mcp_servers."+name], config.GlobalSource):
			case t.PluginOf(name) != "":
				probs = append(probs, fmt.Sprintf("plugins.%s: the %s and %s plugins both have an MCP server named %s; enable only one of them", id, t.PluginOf(name), id, name))
			default:
				probs = append(probs, fmt.Sprintf("plugins.%s: the plugin has an MCP server named %s, and so does this team file (mcp_servers.%s); rename the team's server or turn the plugin off (crew never replaces a server silently)", id, name, name))
			}
		}
		for _, q := range t.CheckMCPServers(c.Servers) {
			probs = append(probs, fmt.Sprintf("plugins.%s (%s): %s", id, filepath.Join(m.Dir, ManifestFile), q))
		}
		if len(probs) > 0 {
			p = append(p, probs...)
			continue
		}
		if t.MCPServers == nil {
			t.MCPServers = map[string]*config.MCPServer{}
		}
		if t.Sources == nil {
			t.Sources = map[string]string{}
		}
		for name, s := range c.Servers {
			t.MCPServers[name] = s
			t.Sources["mcp_servers."+name] = config.PluginSource + id
		}
		t.Skills = append(t.Skills, c.Skills...)
	}
	if len(p) > 0 {
		return &config.Error{Problems: p}
	}
	return nil
}

func notInstalled(id string, in *Installed) string {
	msg := fmt.Sprintf("plugins.%s: no plugin with id %s is installed on this computer; add its folder with crew plugins add FOLDER (or on the Plugins page), or turn it off with crew plugins disable %s", id, id, id)
	if in != nil && len(in.Broken) > 0 {
		var dirs []string
		for _, b := range in.Broken {
			dirs = append(dirs, b.Dir)
		}
		msg += fmt.Sprintf(". These installed folders could not be read: %s (crew plugins list says why)", strings.Join(dirs, ", "))
	}
	return msg
}
