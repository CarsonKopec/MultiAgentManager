package config

import (
	"fmt"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"

	"crew/internal/redact"
)

// MCPServer connects agents to an external MCP server, such as GitHub's or
// Jenkins'. The runner is the MCP client; agents see the server's tools as
// <server>__<tool> next to crew's own tools. Credentials are referenced as
// ${ENV_VAR} and resolved when the runner connects, so team files never hold
// secrets.
type MCPServer struct {
	// Command and Args start a stdio server.
	Command string   `yaml:"command,omitempty" json:"command,omitempty"`
	Args    []string `yaml:"args,omitempty" json:"args,omitempty"`
	// Env adds environment variables for a stdio server. Secret-looking
	// variables (names containing KEY, TOKEN, SECRET, PASSWORD, ...) are not
	// inherited from crew's environment; pass the ones a server needs here,
	// as ${NAME}.
	Env map[string]string `yaml:"env,omitempty" json:"env,omitempty"`

	// URL is a streamable HTTP endpoint.
	URL       string            `yaml:"url,omitempty" json:"url,omitempty"`
	Headers   map[string]string `yaml:"headers,omitempty" json:"headers,omitempty"`
	BasicAuth *BasicAuth        `yaml:"basic_auth,omitempty" json:"basic_auth,omitempty"`

	// Agents limits the server to these agent names or roles (default: all).
	Agents []string `yaml:"agents,omitempty" json:"agents,omitempty"`
	// Allow, Approve and Deny are tool-name globs such as "get_*". Denied
	// tools are hidden, approve always asks the human, allow runs without
	// asking. Any other tool runs when the server marks it read-only and
	// asks the human otherwise.
	Allow   []string `yaml:"allow,omitempty" json:"allow,omitempty"`
	Approve []string `yaml:"approve,omitempty" json:"approve,omitempty"`
	Deny    []string `yaml:"deny,omitempty" json:"deny,omitempty"`
	// ReadOnly hides every tool that would need the human's approval.
	ReadOnly bool `yaml:"read_only,omitempty" json:"read_only,omitempty"`
	// TimeoutSeconds bounds each tool call (default 60).
	TimeoutSeconds int `yaml:"timeout_seconds,omitempty" json:"timeout_seconds,omitempty"`
	// Local declares that the server and everything it talks to stay on this
	// machine. data_policy local_only requires it.
	Local bool `yaml:"local,omitempty" json:"local,omitempty"`
}

// BasicAuth sends an HTTP Basic Authorization header (Jenkins API tokens).
type BasicAuth struct {
	User     string `yaml:"user" json:"user"`
	Password string `yaml:"password" json:"password"`
}

// Transport names the way crew talks to the server.
func (s *MCPServer) Transport() string {
	if s.URL != "" {
		return "http"
	}
	return "stdio"
}

// Target is a one-line, secret-free description of the server.
func (s *MCPServer) Target() string {
	if s.URL != "" {
		return s.URL
	}
	return strings.TrimSpace(s.Command + " " + strings.Join(s.Args, " "))
}

// ServesAgent reports whether an agent may use the server.
func (s *MCPServer) ServesAgent(name, role string) bool {
	if len(s.Agents) == 0 {
		return true
	}
	return contains(s.Agents, name) || contains(s.Agents, role)
}

// EnvRefs lists every ${NAME} the server's settings reference.
func (s *MCPServer) EnvRefs() []string {
	var vals []string
	vals = append(vals, s.Command, s.URL)
	vals = append(vals, s.Args...)
	for _, k := range sortedKeys(s.Env) {
		vals = append(vals, s.Env[k])
	}
	for _, k := range sortedKeys(s.Headers) {
		vals = append(vals, s.Headers[k])
	}
	if s.BasicAuth != nil {
		vals = append(vals, s.BasicAuth.User, s.BasicAuth.Password)
	}
	var out []string
	seen := map[string]bool{}
	for _, v := range vals {
		for _, m := range envRef.FindAllStringSubmatch(v, -1) {
			if !seen[m[1]] {
				seen[m[1]] = true
				out = append(out, m[1])
			}
		}
	}
	return out
}

var (
	envRef        = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)
	envName       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	mcpServerName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,15}$`)
	secretHeader  = regexp.MustCompile(`(?i)^(authorization|proxy-authorization|cookie)$|token|key|secret|password|auth`)
)

// IsSensitiveHeader reports whether an HTTP header carries credentials.
func IsSensitiveHeader(name string) bool { return secretHeader.MatchString(name) }

// EnvRefsIn lists the ${NAME} references in s.
func EnvRefsIn(s string) []string {
	var out []string
	for _, m := range envRef.FindAllStringSubmatch(s, -1) {
		out = append(out, m[1])
	}
	return out
}

// ExpandEnv replaces ${NAME} with the value of the environment variable and
// reports the names that are unset or empty.
func ExpandEnv(s string) (string, []string) {
	var missing []string
	out := envRef.ReplaceAllStringFunc(s, func(m string) string {
		name := envRef.FindStringSubmatch(m)[1]
		v := os.Getenv(name)
		if v == "" {
			missing = append(missing, name)
		}
		return v
	})
	return out, missing
}

func (t *Team) defaultMCP() {
	for _, name := range sortedKeys(t.MCPServers) {
		if s := t.MCPServers[name]; s != nil && s.TimeoutSeconds == 0 {
			s.TimeoutSeconds = 60
			t.setDefault("mcp_servers." + name + ".timeout_seconds")
		}
	}
}

// validateMCP checks external MCP server definitions.
func (t *Team) validateMCP(add func(format string, args ...any)) {
	for _, name := range sortedKeys(t.MCPServers) {
		s := t.MCPServers[name]
		where := "mcp_servers." + name
		if s == nil {
			add("%s: empty server definition", where)
			continue
		}
		if !mcpServerName.MatchString(name) || name == "crew" {
			add("%s: server names are 1-16 lowercase letters, digits or hyphens, starting with a letter, and not \"crew\"", where)
		}
		switch {
		case s.Command == "" && s.URL == "":
			add("%s: set command (a stdio server) or url (a streamable HTTP endpoint)", where)
		case s.Command != "" && s.URL != "":
			add("%s: set either command or url, not both", where)
		}
		if s.URL != "" {
			u, err := url.Parse(s.URL)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				add("%s.url: %q is not an http(s) URL", where, s.URL)
			} else if u.User != nil {
				add("%s.url: do not put credentials in the URL; use basic_auth or headers with ${ENV_VAR}", where)
			}
			if len(s.Args) > 0 || len(s.Env) > 0 {
				add("%s: args and env only apply to command servers", where)
			}
		}
		if s.Command != "" && (len(s.Headers) > 0 || s.BasicAuth != nil) {
			add("%s: headers and basic_auth only apply to url servers", where)
		}
		literalSecret := func(field, v string) {
			if redact.LooksSecret(envRef.ReplaceAllString(v, "")) {
				add("%s: looks like a literal secret; reference an environment variable instead, e.g. ${MY_TOKEN}", field)
			}
		}
		literalSecret(where+".url", s.URL)
		literalSecret(where+".command", s.Command)
		for i, a := range s.Args {
			literalSecret(fmt.Sprintf("%s.args[%d]", where, i), a)
		}
		for _, k := range sortedKeys(s.Env) {
			v := s.Env[k]
			if !envName.MatchString(k) {
				add("%s.env: %q is not a valid environment variable name", where, k)
			}
			if redact.IsSecretName(k) && strings.TrimSpace(v) != "" && !envRef.MatchString(v) {
				add("%s.env.%s: secrets must be referenced as ${NAME}, not written into the team file", where, k)
			} else {
				literalSecret(where+".env."+k, v)
			}
		}
		for _, k := range sortedKeys(s.Headers) {
			v := s.Headers[k]
			if secretHeader.MatchString(k) && !envRef.MatchString(v) {
				add("%s.headers.%s: credentials must be referenced as ${NAME}, e.g. \"Bearer ${GITHUB_TOKEN}\"", where, k)
			} else {
				literalSecret(where+".headers."+k, v)
			}
		}
		if b := s.BasicAuth; b != nil {
			if b.User == "" || b.Password == "" {
				add("%s.basic_auth: user and password are both required", where)
			}
			if b.Password != "" && !envRef.MatchString(b.Password) {
				add("%s.basic_auth.password: reference the token as ${NAME}, e.g. ${JENKINS_API_TOKEN}", where)
			}
			if _, ok := s.Headers["Authorization"]; ok {
				add("%s: set basic_auth or an Authorization header, not both", where)
			}
		}
		// A server for every project may name agents of any team.
		fromGlobal := t.global || strings.HasPrefix(t.Sources[where], GlobalSource)
		for _, a := range s.Agents {
			if !fromGlobal && t.Agents[a] == nil && !contains(Roles, a) {
				add("%s.agents: %q is neither an agent name nor a role", where, a)
			}
		}
		for field, globs := range map[string][]string{"allow": s.Allow, "approve": s.Approve, "deny": s.Deny} {
			for _, g := range globs {
				if _, err := path.Match(g, "x"); err != nil || g == "" {
					add("%s.%s: %q is not a valid tool-name glob", where, field, g)
				}
			}
		}
		if s.TimeoutSeconds < 1 || s.TimeoutSeconds > 600 {
			add("%s.timeout_seconds must be between 1 and 600", where)
		}
		if t.DataPolicy == PolicyLocalOnly {
			switch {
			case !s.Local:
				add("%s: data_policy local_only only allows MCP servers marked local: true (servers that stay on this machine)", where)
			case s.URL != "" && !t.IsApprovedLocalEndpoint(s.URL):
				add("%s.url: %s is not a loopback address or an approved local endpoint, which local_only requires", where, s.URL)
			}
		}
	}
}

// validateSkipGlobal checks skip_global_mcp_servers.
func (t *Team) validateSkipGlobal(add func(format string, args ...any)) {
	for _, n := range t.SkipGlobalMCP {
		if n != "*" && !mcpServerName.MatchString(n) {
			add("skip_global_mcp_servers: %q is not a server name (or * for all of them)", n)
		}
	}
}

// effectiveMCP renders the server lines of the effective configuration.
func (t *Team) effectiveMCP(line func(key string, val any)) {
	for _, name := range sortedKeys(t.MCPServers) {
		s := t.MCPServers[name]
		if s == nil {
			continue
		}
		p := "mcp_servers." + name
		line(p+"."+s.Transport(), s.Target())
		if len(s.Agents) > 0 {
			line(p+".agents", strings.Join(s.Agents, ", "))
		}
		if refs := s.EnvRefs(); len(refs) > 0 {
			line(p+".env_refs", strings.Join(refs, ", ")+" (references only)")
		}
		policy := "read-only tools run; others ask"
		if s.ReadOnly {
			policy = "read-only tools only"
		}
		if len(s.Allow)+len(s.Approve)+len(s.Deny) > 0 {
			policy += fmt.Sprintf(" (allow %d, approve %d, deny %d globs)", len(s.Allow), len(s.Approve), len(s.Deny))
		}
		line(p+".policy", policy)
	}
}
