package plugin

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"crew/internal/config"
	"crew/internal/redact"
)

// Values are a plugin's settings for one team, worked out: defaults filled
// in, paths absolute, and each secret as a ${NAME} reference to the
// environment variable that holds it, which crew resolves only when it
// starts the plugin's servers or its doctor.
type Values map[string]string

// Resolve works out the plugin's settings for a team from the values its
// team file gives (nil for none). Relative paths in given values are
// relative to teamDir; relative paths in defaults to the plugin folder.
// Problems name the team file's keys (plugins.<id>.settings.<key>).
func (m *Manifest) Resolve(given map[string]string, teamDir string) (Values, []string) {
	var p []string
	where := "plugins." + m.ID + ".settings."
	for _, k := range sortedKeys(given) {
		if m.Settings[k] == nil {
			p = append(p, fmt.Sprintf("%s%s: %s has no setting %q%s", where, k, m.ID, k, m.settingList()))
		}
	}
	out := Values{}
	for _, k := range m.SettingOrder {
		s := m.Settings[k]
		if s == nil {
			continue
		}
		v, base := strings.TrimSpace(given[k]), teamDir
		if v == "" {
			v, base = s.Default, m.Dir
		} else if strings.Contains(v, "${settings.") {
			p = append(p, fmt.Sprintf("%s%s: a setting cannot use another setting", where, k))
			continue
		}
		v = m.expandDir(v)
		switch s.Type {
		case TypeSecret:
			if v == "" {
				break
			}
			name := strings.TrimSuffix(strings.TrimPrefix(v, "${"), "}")
			// Never repeat the value in the message: it may be the secret.
			if !secretEnv.MatchString(name) || redact.LooksSecret(name) {
				p = append(p, fmt.Sprintf("%s%s is a secret setting: give the name of the environment variable that holds the secret, in capitals (such as %s), not the secret itself; save the secret with crew keys set NAME", where, k, exampleEnv(m.ID, k)))
				continue
			}
			v = "${" + name + "}"
		case TypePath:
			v = absolute(v, base, true)
		case TypeCommand:
			v = absolute(v, base, false)
		}
		if v == "" && s.Required {
			p = append(p, fmt.Sprintf("%s%s (%s) is required: set it on the Plugins page or with crew plugins enable %s --set %s=VALUE", where, k, s.Label, m.ID, k))
			continue
		}
		out[k] = v
	}
	return out, p
}

// exampleEnv suggests an environment variable name for a secret setting.
func exampleEnv(id, key string) string {
	return strings.ToUpper(strings.ReplaceAll(id, "-", "_") + "_" + key)
}

// expandDir replaces ${plugin_dir} with the plugin folder.
func (m *Manifest) expandDir(v string) string {
	return strings.ReplaceAll(v, "${plugin_dir}", m.Dir)
}

// absolute resolves ~ and a relative path against base. A command with no
// path separator is a name to look up on PATH and stays as it is; so does a
// value that starts with an environment reference.
func absolute(v, base string, isPath bool) string {
	if v == "" || strings.HasPrefix(v, "${") {
		return v
	}
	if v == "~" || strings.HasPrefix(v, "~/") || strings.HasPrefix(v, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			v = filepath.Join(home, v[1:])
		}
	}
	if !isPath && !strings.ContainsAny(v, `/\`) {
		return v
	}
	if !filepath.IsAbs(v) && base != "" {
		v = filepath.Join(base, v)
	}
	return filepath.Clean(v)
}

// Substitute replaces ${plugin_dir} and ${settings.<key>} in a value. Other
// ${NAME} references are environment variables, which crew expands when it
// starts the program.
func (m *Manifest) Substitute(v string, vals Values) string {
	return placeholder.ReplaceAllStringFunc(v, func(ref string) string {
		inner := ref[2 : len(ref)-1]
		if inner == "plugin_dir" {
			return m.Dir
		}
		if key, ok := strings.CutPrefix(inner, "settings."); ok {
			return vals[key]
		}
		return ref
	})
}

// substituteServer copies a server with the placeholders replaced.
func (m *Manifest) substituteServer(s *config.MCPServer, vals Values) *config.MCPServer {
	c := s.Clone()
	sub := func(v string) string { return m.Substitute(v, vals) }
	c.Command, c.URL = sub(c.Command), sub(c.URL)
	for i := range c.Args {
		c.Args[i] = sub(c.Args[i])
	}
	for k, v := range c.Env {
		c.Env[k] = sub(v)
	}
	for k, v := range c.Headers {
		c.Headers[k] = sub(v)
	}
	if c.BasicAuth != nil {
		c.BasicAuth.User, c.BasicAuth.Password = sub(c.BasicAuth.User), sub(c.BasicAuth.Password)
	}
	if c.TimeoutSeconds == 0 {
		c.TimeoutSeconds = config.DefaultMCPTimeout
	}
	return c
}

// Servers returns the plugin's MCP servers with a team's settings filled in,
// under the manifest's policy.
func (m *Manifest) Servers(vals Values) map[string]*config.MCPServer {
	out := map[string]*config.MCPServer{}
	for _, name := range sortedKeys(m.MCPServers) {
		if s := m.MCPServers[name]; s != nil {
			out[name] = m.substituteServer(s, vals)
		}
	}
	return out
}

func slicesContains(xs []string, s string) bool { return slices.Contains(xs, s) }

func validUTF8(b []byte) bool { return utf8.Valid(b) }
