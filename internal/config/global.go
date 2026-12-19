package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Global holds the MCP servers every project's team can use, kept once in
// crew's settings folder (GlobalPath) instead of in each team file. A team
// gets them when it is loaded for a run, under the same policy as its own
// servers; its own server of the same name wins, and skip_global_mcp_servers
// leaves some or all out.
type Global struct {
	MCPServers map[string]*MCPServer `yaml:"mcp_servers,omitempty" json:"mcp_servers,omitempty"`
	// Plugins are the folders of the add-ons installed on this computer,
	// each holding a crew-plugin.yaml. Installing one grants nothing: a
	// team uses a plugin only once its team file enables it.
	Plugins []string `yaml:"plugins,omitempty" json:"plugins,omitempty"`

	// Path is the file the servers came from.
	Path string `yaml:"-" json:"path"`
}

// GlobalSource marks the values a team got from the file for every project
// in Team.Sources.
const GlobalSource = "global:"

// GlobalPath is the file of servers for every project on this computer.
func GlobalPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "crew", "global.yaml"), nil
}

// LoadGlobal reads the servers for every project; a missing file has none.
func LoadGlobal(path string) (*Global, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &Global{Path: path}, nil
	}
	if err != nil {
		return nil, err
	}
	return ParseGlobal(data, path)
}

// ParseGlobal decodes, defaults and checks the servers for every project.
// They are checked as a team's servers are, except that agents may name
// agents of any team, and the data policy is each team's to apply.
func ParseGlobal(data []byte, path string) (*Global, error) {
	g := &Global{Path: path}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(g); err != nil && !errors.Is(err, io.EOF) {
		return g, &Error{Problems: []string{fmt.Sprintf("%s: %s", path, cleanYAMLError(err))}}
	}
	if g.MCPServers == nil {
		g.MCPServers = map[string]*MCPServer{}
	}
	t := &Team{MCPServers: g.MCPServers, DataPolicy: PolicyMixed, Sources: map[string]string{}, global: true}
	t.defaultMCP()
	var p []string
	t.validateMCP(func(format string, args ...any) { p = append(p, fmt.Sprintf(format, args...)) })
	seen := map[string]bool{}
	for i, dir := range g.Plugins {
		switch key := PathKey(dir); {
		case strings.TrimSpace(dir) == "":
			p = append(p, fmt.Sprintf("plugins[%d]: empty folder", i))
		case !filepath.IsAbs(dir):
			p = append(p, fmt.Sprintf("plugins[%d]: %q is not an absolute path to a plugin folder", i, dir))
		case seen[key]:
			p = append(p, fmt.Sprintf("plugins[%d]: %s is listed twice", i, dir))
		default:
			seen[key] = true
		}
	}
	if len(p) > 0 {
		return g, &Error{Problems: p}
	}
	return g, nil
}

// PathKey normalizes a folder path for comparison: cleaned, and on Windows
// in one case with one kind of slash.
func PathKey(dir string) string {
	dir = filepath.Clean(dir)
	if filepath.Separator == '\\' {
		dir = strings.ToLower(strings.ReplaceAll(dir, "/", `\`))
	}
	return dir
}

// GlobalUse says, for each server for every project, why the team does not
// use it ("" when it does).
func (t *Team) GlobalUse(g *Global) map[string]string {
	out := map[string]string{}
	if g == nil {
		return out
	}
	for _, name := range sortedKeys(g.MCPServers) {
		s := g.MCPServers[name]
		own := t.MCPServers[name]
		switch {
		case s == nil:
			continue
		case own != nil && t.PluginOf(name) != "":
			out[name] = "the " + t.PluginOf(name) + " plugin this team enables has its own " + name + " server"
		case own != nil && !strings.HasPrefix(t.Sources["mcp_servers."+name], GlobalSource):
			out[name] = "this team has its own " + name + " server"
		case contains(t.SkipGlobalMCP, name) || contains(t.SkipGlobalMCP, "*"):
			out[name] = "skipped in this team (skip_global_mcp_servers)"
		case t.DataPolicy == PolicyLocalOnly && !s.Local:
			out[name] = "not marked local, which this team's data_policy local_only requires"
		case t.DataPolicy == PolicyLocalOnly && s.URL != "" && !t.IsApprovedLocalEndpoint(s.URL):
			out[name] = "its URL is not a loopback address or an approved local endpoint, which local_only requires"
		default:
			out[name] = ""
		}
	}
	return out
}

// globalSource labels a key of a server the team got from the servers for
// every project ("" for any other key).
func (t *Team) globalSource(key string) string {
	rest, ok := strings.CutPrefix(key, "mcp_servers.")
	if !ok {
		return ""
	}
	name, _, _ := strings.Cut(rest, ".")
	if strings.HasPrefix(t.Sources["mcp_servers."+name], GlobalSource) {
		return "global.yaml"
	}
	return ""
}

// pluginSource labels a key of a server the team got from a plugin ("" for
// any other key).
func (t *Team) pluginSource(key string) string {
	if rest, ok := strings.CutPrefix(key, "skills."); ok {
		id, _, _ := strings.Cut(rest, "/")
		return "plugin " + id
	}
	if rest, ok := strings.CutPrefix(key, "plugins."); ok {
		if id, ok := strings.CutSuffix(rest, ".mcp_servers"); ok {
			return "plugin " + id
		}
		return ""
	}
	rest, ok := strings.CutPrefix(key, "mcp_servers.")
	if !ok {
		return ""
	}
	name, _, _ := strings.Cut(rest, ".")
	if id := t.PluginOf(name); id != "" {
		return "plugin " + id
	}
	return ""
}

// Clone copies a server, its lists and maps included.
func (s *MCPServer) Clone() *MCPServer { return s.clone() }

// clone copies a server, its lists and maps included.
func (s *MCPServer) clone() *MCPServer {
	c := *s
	c.Args = slices.Clone(s.Args)
	c.Agents = slices.Clone(s.Agents)
	c.Allow = slices.Clone(s.Allow)
	c.Approve = slices.Clone(s.Approve)
	c.Deny = slices.Clone(s.Deny)
	c.Env = maps.Clone(s.Env)
	c.Headers = maps.Clone(s.Headers)
	if s.BasicAuth != nil {
		b := *s.BasicAuth
		c.BasicAuth = &b
	}
	return &c
}

// AddGlobal gives the team the servers for every project that it uses (see
// GlobalUse), marked in Sources as coming from the global file, and returns
// their names.
func (t *Team) AddGlobal(g *Global) []string {
	var added []string
	use := t.GlobalUse(g)
	for _, name := range sortedKeys(use) {
		if use[name] != "" {
			continue
		}
		if t.MCPServers == nil {
			t.MCPServers = map[string]*MCPServer{}
		}
		t.MCPServers[name] = g.MCPServers[name].clone()
		if t.Sources == nil {
			t.Sources = map[string]string{}
		}
		t.Sources["mcp_servers."+name] = GlobalSource + g.Path
		added = append(added, name)
	}
	return added
}
