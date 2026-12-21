// Package integrations connects agents to the external MCP servers that a
// team file lists under mcp_servers (GitHub, Jenkins, ...). The runner is the
// MCP client: agents see each server's tools as <server>__<tool> next to
// crew's own tools, and every call goes through the coordinator, which
// applies the server's policy and asks the human where required.
package integrations

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"crew/internal/config"
	"crew/internal/execm"
	"crew/internal/redact"
	"crew/internal/tools"
)

const (
	connectTimeout = 45 * time.Second
	retryAfter     = 30 * time.Second
	// MaxResultBytes caps the text an agent receives from one call.
	MaxResultBytes = 64 << 10
	// MaxImageBytes caps one image an agent receives (5 MiB is also the
	// Claude API's limit), and MaxImagesBytes all images of one call.
	MaxImageBytes  = 5 << 20
	MaxImagesBytes = 10 << 20
	maxDescription = 2000
	// maxExposedName keeps <server>__<tool> within the 64-character tool
	// name limit of model APIs after a "mcp__crew__" prefix.
	maxExposedName = 53
)

// Mode says whether a call needs the human's approval.
type Mode int

const (
	Run Mode = iota // runs without asking
	Ask             // every call waits for the human's approval
)

func (m Mode) String() string {
	if m == Ask {
		return "ask"
	}
	return "run"
}

// Tool is one external tool as agents see it.
type Tool struct {
	Server      string
	Name        string // the server's own name for the tool
	Exposed     string // <server>__<name>, the name agents call
	Description string
	Schema      json.RawMessage
	ReadOnly    bool // the server marks the tool read-only
	Mode        Mode
}

// Def returns the tool as an entry of an agent's tool list.
func (t Tool) Def() tools.Def {
	desc := "[" + t.Server + "] " + t.Description
	if t.Mode == Ask {
		desc += " (Each call waits for the human's approval.)"
	}
	return tools.Def{Name: t.Exposed, Description: desc, Schema: t.Schema, Mutating: !t.ReadOnly}
}

// Status describes one server for `crew doctor`.
type Status struct {
	Name, Transport, Target string
	Server                  string // name and version the server reported
	Err                     string
	Tools                   []Tool
	Hidden                  []string // denied, or needing approval under read_only
	Skipped                 []string // names agents could not call
}

// ClientVersion is the version crew reports to MCP servers.
var ClientVersion = "dev"

// Manager owns the connections to a run's external MCP servers.
type Manager struct {
	dir     string
	red     *redact.Redactor
	logf    func(format string, args ...any)
	order   []string
	servers map[string]*server
}

// New prepares connections; nothing starts until a tool list or call needs
// the server. dir is the working directory for stdio servers.
func New(cfg map[string]*config.MCPServer, dir string, red *redact.Redactor, logf func(string, ...any)) *Manager {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	if red == nil {
		red = redact.New()
	}
	m := &Manager{dir: dir, red: red, logf: logf, servers: map[string]*server{}}
	for name, c := range cfg {
		if c == nil {
			continue
		}
		m.order = append(m.order, name)
		m.servers[name] = &server{m: m, name: name, cfg: c}
	}
	sort.Strings(m.order)
	return m
}

// Empty reports whether no servers are configured.
func (m *Manager) Empty() bool { return m == nil || len(m.order) == 0 }

// ServersFor lists the servers an agent may use, from configuration only.
func (m *Manager) ServersFor(agent, role string) []string {
	if m == nil {
		return nil
	}
	var out []string
	for _, n := range m.order {
		if m.servers[n].cfg.ServesAgent(agent, role) {
			out = append(out, n)
		}
	}
	return out
}

// ToolsFor connects to the agent's servers (in parallel, on first use) and
// returns their visible tools. Servers that fail are skipped and logged.
func (m *Manager) ToolsFor(ctx context.Context, agent, role string) []Tool {
	names := m.ServersFor(agent, role)
	lists := make([][]Tool, len(names))
	var wg sync.WaitGroup
	for i, n := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := m.servers[n]
			if _, err := s.ensure(ctx); err != nil {
				return
			}
			s.mu.Lock()
			lists[i] = s.tools
			s.mu.Unlock()
		}()
	}
	wg.Wait()
	var out []Tool
	for _, l := range lists {
		out = append(out, l...)
	}
	return out
}

// Owns reports whether a tool name belongs to a configured server.
func (m *Manager) Owns(name string) bool {
	if m == nil {
		return false
	}
	srv, _, ok := strings.Cut(name, "__")
	return ok && m.servers[srv] != nil
}

// Tool resolves an exposed tool name, connecting to its server if needed.
func (m *Manager) Tool(ctx context.Context, name string) (Tool, error) {
	srv, _, _ := strings.Cut(name, "__")
	s := m.servers[srv]
	if s == nil {
		return Tool{}, fmt.Errorf("no MCP server named %q", srv)
	}
	if _, err := s.ensure(ctx); err != nil {
		return Tool{}, fmt.Errorf("the %s MCP server is unavailable: %v", srv, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.tools {
		if t.Exposed == name {
			return t, nil
		}
	}
	return Tool{}, fmt.Errorf("%s offers no tool %q (it may be denied by the team's policy)", srv, strings.TrimPrefix(name, srv+"__"))
}

// ServesAgent reports whether the agent may use the tool's server.
func (m *Manager) ServesAgent(t Tool, agent, role string) bool {
	s := m.servers[t.Server]
	return s != nil && s.cfg.ServesAgent(agent, role)
}

// Result is a completed call.
type Result struct {
	Text    string
	IsError bool          // the server reported a tool error
	Images  []tools.Image // only when the call asked for images
}

// notSent marks failures that happened before the request reached the server.
type notSent struct{ error }

func (e notSent) Unwrap() error { return e.error }

// Uncertain reports whether a failed call may still have taken effect: the
// request may have reached the server but no answer came back.
func Uncertain(err error) bool {
	var ns notSent
	var wire *jsonrpc.Error
	return err != nil && !errors.As(err, &ns) && !errors.As(err, &wire)
}

// Call runs a tool with the server's timeout. With images set, the result
// carries the images the tool returned (see render); without, each image
// is a text placeholder.
func (m *Manager) Call(ctx context.Context, t Tool, args json.RawMessage, images bool) (Result, error) {
	s := m.servers[t.Server]
	if s == nil {
		return Result{}, notSent{fmt.Errorf("no MCP server named %q", t.Server)}
	}
	sess, err := s.ensure(ctx)
	if err != nil {
		return Result{}, notSent{err}
	}
	cctx, cancel := context.WithTimeout(ctx, time.Duration(s.cfg.TimeoutSeconds)*time.Second)
	defer cancel()
	if len(args) == 0 || string(args) == "null" {
		args = json.RawMessage(`{}`)
	}
	res, err := sess.CallTool(cctx, &mcp.CallToolParams{Name: t.Name, Arguments: args})
	if err != nil {
		var wire *jsonrpc.Error
		switch {
		case errors.As(err, &wire):
		case errors.Is(cctx.Err(), context.DeadlineExceeded):
			err = fmt.Errorf("no answer within %ds", s.cfg.TimeoutSeconds)
		case ctx.Err() == nil:
			// The connection broke; reconnect on the next use.
			s.drop(sess)
		}
		return Result{}, errors.New(m.red.String(s.describe(err)))
	}
	if res.NeedsInput() {
		return Result{Text: "the server asked for interactive input, which crew does not support", IsError: true}, nil
	}
	text, imgs := render(res, images)
	return Result{Text: m.red.String(text), IsError: res.IsError, Images: imgs}, nil
}

// Status connects to every server and reports what agents would see.
func (m *Manager) Status(ctx context.Context) []Status {
	if m == nil {
		return nil
	}
	out := make([]Status, len(m.order))
	var wg sync.WaitGroup
	for i, n := range m.order {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := m.servers[n]
			st := Status{Name: n, Transport: s.cfg.Transport(), Target: s.cfg.Target()}
			if _, err := s.ensure(ctx); err != nil {
				st.Err = err.Error()
			}
			s.mu.Lock()
			st.Tools, st.Hidden, st.Skipped, st.Server = s.tools, s.hidden, s.skipped, s.info
			s.mu.Unlock()
			out[i] = st
		}()
	}
	wg.Wait()
	return out
}

// Close ends every connection and stops stdio servers.
func (m *Manager) Close() {
	if m == nil {
		return
	}
	for _, n := range m.order {
		s := m.servers[n]
		s.mu.Lock()
		if s.sess != nil {
			s.closeLocked()
		}
		s.mu.Unlock()
	}
}

// ---- one server ---------------------------------------------------------

type server struct {
	m    *Manager
	name string
	cfg  *config.MCPServer

	mu       sync.Mutex
	sess     *mcp.ClientSession
	cmd      *exec.Cmd
	stderr   *tail
	ht       *headerTransport // HTTP servers
	tools    []Tool
	hidden   []string
	skipped  []string
	info     string
	err      error
	failedAt time.Time
}

// ensure returns a live session, connecting if needed. A failed connection
// is retried after a pause so a broken server does not slow every turn.
func (s *server) ensure(ctx context.Context) (*mcp.ClientSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sess != nil {
		return s.sess, nil
	}
	if s.err != nil && time.Since(s.failedAt) < retryAfter {
		return nil, s.err
	}
	if err := s.connectLocked(ctx); err != nil {
		if why := s.ht.offsiteSeen(); why != "" {
			err = errors.New(why) // the SDK's wrapping only names the request
		}
		s.err, s.failedAt = errors.New(s.m.red.String(err.Error())), time.Now()
		s.m.logf("mcp server %s: %v", s.name, s.err)
		return nil, s.err
	}
	s.err = nil
	s.m.logf("mcp server %s: connected (%s), %d tools", s.name, s.info, len(s.tools))
	return s.sess, nil
}

func (s *server) connectLocked(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	tr, err := s.transport()
	if err != nil {
		return err
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "crew", Version: ClientVersion},
		&mcp.ClientOptions{Capabilities: &mcp.ClientCapabilities{}})
	sess, err := client.Connect(ctx, tr, nil)
	if err != nil {
		s.killProcess()
		return errors.New(s.describe(err))
	}
	s.sess = sess
	var list []Tool
	var hidden []string
	var skipped []string
	seen := map[string]bool{}
	for t, err := range sess.Tools(ctx, nil) {
		if err != nil {
			s.closeLocked()
			return fmt.Errorf("listing tools: %s", s.describe(err))
		}
		readOnly := t.Annotations != nil && t.Annotations.ReadOnlyHint
		mode, visible := Policy(s.cfg, t.Name, readOnly)
		if !visible {
			hidden = append(hidden, t.Name)
			continue
		}
		exposed := s.name + "__" + toolName.ReplaceAllString(t.Name, "_")
		if len(exposed) > maxExposedName || seen[exposed] {
			skipped = append(skipped, t.Name)
			continue
		}
		seen[exposed] = true
		list = append(list, Tool{Server: s.name, Name: t.Name, Exposed: exposed,
			Description: describeTool(t), Schema: schemaOf(t.InputSchema), ReadOnly: readOnly, Mode: mode})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Exposed < list[j].Exposed })
	s.tools, s.hidden, s.skipped = list, hidden, skipped
	if ir := sess.InitializeResult(); ir != nil && ir.ServerInfo != nil {
		s.info = strings.TrimSpace(ir.ServerInfo.Name + " " + ir.ServerInfo.Version)
	}
	return nil
}

// transport builds the stdio or HTTP transport, resolving ${NAME}
// references from crew's environment.
func (s *server) transport() (mcp.Transport, error) {
	var missing []string
	expand := func(v string) string {
		out, miss := config.ExpandEnv(v)
		missing = append(missing, miss...)
		return out
	}
	missingErr := func() error {
		return fmt.Errorf("set %s in the environment that starts crew", strings.Join(dedupe(missing), ", "))
	}
	s.ht = nil
	if s.cfg.URL != "" {
		endpoint := expand(s.cfg.URL)
		headers := map[string]string{}
		for k, v := range s.cfg.Headers {
			headers[k] = expand(v)
			if config.IsSensitiveHeader(k) {
				// Mask the referenced values even when their variable names
				// do not look secret (e.g. ${JENKINS_PASS}).
				for _, ref := range config.EnvRefsIn(v) {
					s.m.red.Add(os.Getenv(ref))
				}
				s.m.red.Add(headers[k])
			}
		}
		if b := s.cfg.BasicAuth; b != nil {
			user, pw := expand(b.User), expand(b.Password)
			s.m.red.Add(pw)
			cred := base64.StdEncoding.EncodeToString([]byte(user + ":" + pw))
			s.m.red.Add(cred)
			headers["Authorization"] = "Basic " + cred
		}
		if len(missing) > 0 {
			return nil, missingErr()
		}
		s.ht = &headerTransport{base: http.DefaultTransport, headers: headers}
		hc := &http.Client{Transport: s.ht}
		return &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: hc, DisableStandaloneSSE: true, MaxRetries: 2}, nil
	}
	command := expand(s.cfg.Command)
	if command == "crew" {
		// crew's own servers (crew proxmox mcp) run on this very binary,
		// which need not be on PATH (the desktop app bundles it).
		if self, err := os.Executable(); err == nil {
			command = self
		}
	}
	args := make([]string, len(s.cfg.Args))
	for i, a := range s.cfg.Args {
		args[i] = expand(a)
	}
	// Secret-looking variables are not inherited: a server sees only the
	// credentials its env section hands it.
	var env []string
	for _, kv := range os.Environ() {
		if k, _, ok := strings.Cut(kv, "="); ok && k != "" && !redact.IsSecretName(k) {
			env = append(env, kv)
		}
	}
	for _, k := range sortedKeys(s.cfg.Env) {
		v := expand(s.cfg.Env[k])
		if redact.IsSecretName(k) {
			s.m.red.Add(v)
		}
		env = append(env, k+"="+v)
	}
	if len(missing) > 0 {
		return nil, missingErr()
	}
	cmd := exec.Command(command, args...)
	cmd.Dir = s.m.dir
	cmd.Env = env
	s.stderr = &tail{max: 8 << 10}
	cmd.Stderr = s.stderr
	execm.Configure(cmd)
	s.cmd = cmd
	return &mcp.CommandTransport{Command: cmd, TerminateDuration: 3 * time.Second}, nil
}

// describe adds the end of a stdio server's stderr to an error.
func (s *server) describe(err error) string {
	msg := err.Error()
	if s.stderr != nil {
		if t := s.stderr.lastLines(4); t != "" {
			msg += " (server said: " + t + ")"
		}
	}
	return s.m.red.String(msg)
}

// drop forgets a broken session so the next use reconnects.
func (s *server) drop(sess *mcp.ClientSession) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sess == sess {
		s.closeLocked()
	}
}

func (s *server) closeLocked() {
	if s.sess != nil {
		_ = s.sess.Close()
		s.sess = nil
	}
	s.killProcess()
}

// killProcess stops a stdio server and anything it started (npx, docker).
func (s *server) killProcess() {
	if s.cmd != nil && s.cmd.Process != nil && execm.Alive(s.cmd.Process.Pid) {
		execm.KillTree(s.cmd.Process.Pid)
	}
	s.cmd = nil
}

// ---- policy and rendering ----------------------------------------------

// Policy decides how agents may use a tool: hidden (deny, or needing
// approval under read_only), run without asking, or ask the human.
func Policy(cfg *config.MCPServer, name string, readOnly bool) (Mode, bool) {
	if matchAny(cfg.Deny, name) {
		return Run, false
	}
	mode := Ask
	switch {
	case matchAny(cfg.Approve, name):
		mode = Ask
	case matchAny(cfg.Allow, name), readOnly:
		mode = Run
	}
	if cfg.ReadOnly && mode == Ask {
		return Run, false
	}
	return mode, true
}

func matchAny(globs []string, name string) bool {
	for _, g := range globs {
		if ok, _ := path.Match(g, name); ok {
			return true
		}
	}
	return false
}

var toolName = regexp.MustCompile(`[^A-Za-z0-9_-]`)

func describeTool(t *mcp.Tool) string {
	d := strings.TrimSpace(t.Description)
	title := t.Title
	if title == "" && t.Annotations != nil {
		title = t.Annotations.Title
	}
	if d == "" {
		d = title
	}
	if len(d) > maxDescription {
		d = d[:maxDescription] + "…"
	}
	return d
}

// schemaOf returns the tool's input schema, dropping "$schema" (some model
// APIs reject it).
func schemaOf(v any) json.RawMessage {
	m, ok := v.(map[string]any)
	if !ok || len(m) == 0 {
		return json.RawMessage(`{"type":"object","properties":{}}`)
	}
	delete(m, "$schema")
	if _, ok := m["type"]; !ok {
		m["type"] = "object"
	}
	b, err := json.Marshal(m)
	if err != nil {
		return json.RawMessage(`{"type":"object","properties":{}}`)
	}
	return b
}

// imageTypes are the formats passed on as images: Claude, OpenAI and Gemini
// models all read them.
var imageTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/webp": true}

// render turns a tool result into text for the agent. With images set, the
// PNG, JPEG and WebP images within the size limits come back beside the
// text, which marks where each one was; other images, and every image
// without images set, become a placeholder. Audio is always a placeholder.
func render(res *mcp.CallToolResult, images bool) (string, []tools.Image) {
	var parts []string
	var imgs []tools.Image
	total := 0
	for _, c := range res.Content {
		switch v := c.(type) {
		case *mcp.TextContent:
			parts = append(parts, v.Text)
		case *mcp.ImageContent:
			// The bytes decide the type: a server's label can be wrong, and a
			// model API that cannot read an image fails the whole request.
			kind := http.DetectContentType(v.Data)
			switch {
			case !images:
				parts = append(parts, fmt.Sprintf("[image %s, %d bytes, not shown]", v.MIMEType, len(v.Data)))
			case !imageTypes[kind]:
				parts = append(parts, fmt.Sprintf("[image %s, %d bytes, not shown: only PNG, JPEG and WebP images are passed on]", v.MIMEType, len(v.Data)))
			case len(v.Data) > MaxImageBytes || total+len(v.Data) > MaxImagesBytes:
				parts = append(parts, fmt.Sprintf("[image %s, %d bytes, not shown: over the size limit of %d MiB an image and %d MiB a call; ask for a smaller image]",
					v.MIMEType, len(v.Data), MaxImageBytes>>20, MaxImagesBytes>>20))
			default:
				total += len(v.Data)
				imgs = append(imgs, tools.Image{MIMEType: kind, Data: base64.StdEncoding.EncodeToString(v.Data)})
				parts = append(parts, fmt.Sprintf("[image %d: %s, %d bytes, attached after this text]", len(imgs), kind, len(v.Data)))
			}
		case *mcp.AudioContent:
			parts = append(parts, fmt.Sprintf("[audio %s, %d bytes, not shown]", v.MIMEType, len(v.Data)))
		case *mcp.ResourceLink:
			parts = append(parts, fmt.Sprintf("[resource %s %s]", v.Name, v.URI))
		case *mcp.EmbeddedResource:
			if r := v.Resource; r != nil {
				if r.Text != "" {
					parts = append(parts, r.Text)
				} else {
					parts = append(parts, fmt.Sprintf("[resource %s, %s, %d bytes, not shown]", r.URI, r.MIMEType, len(r.Blob)))
				}
			}
		default:
			if b, err := json.Marshal(c); err == nil {
				parts = append(parts, string(b))
			}
		}
	}
	if len(parts) == 0 && res.StructuredContent != nil {
		if b, err := json.Marshal(res.StructuredContent); err == nil {
			parts = append(parts, string(b))
		}
	}
	text := strings.Join(parts, "\n")
	if text == "" {
		text = "(no output)"
	}
	if len(text) > MaxResultBytes {
		cut := len(text) - MaxResultBytes
		text = text[:MaxResultBytes] + fmt.Sprintf("\n… [%d more bytes cut; ask for less, e.g. with filters or paging]", cut)
	}
	return text, imgs
}

// headerTransport adds fixed headers to every request, and explains a
// redirect that leaves the server's origin (an access gateway's sign-in page)
// instead of letting it fail later with the gateway's long URL.
type headerTransport struct {
	base    http.RoundTripper
	headers map[string]string
	seen    atomic.Pointer[string]
}

func (h *headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for k, v := range h.headers {
		r.Header.Set(k, v)
	}
	res, err := h.base.RoundTrip(r)
	if err != nil {
		return res, err
	}
	if msg := h.offsite(r, res); msg != "" {
		_ = res.Body.Close()
		h.seen.Store(&msg)
		return nil, errors.New(msg)
	}
	return res, nil
}

// offsiteSeen returns the explanation of the last redirect crew refused.
func (h *headerTransport) offsiteSeen() string {
	if h == nil {
		return ""
	}
	if p := h.seen.Load(); p != nil {
		return *p
	}
	return ""
}

// offsite explains a redirect to another origin, which crew does not follow.
// The target is named without its query, which gateways fill with tokens.
func (h *headerTransport) offsite(r *http.Request, res *http.Response) string {
	if res.StatusCode < 300 || res.StatusCode > 399 {
		return ""
	}
	loc, err := res.Location()
	if err != nil || (loc.Scheme == r.URL.Scheme && strings.EqualFold(loc.Host, r.URL.Host)) {
		return ""
	}
	host := r.URL.Host
	switch {
	case strings.EqualFold(loc.Host, host):
		return fmt.Sprintf("%s redirected crew from %s to %s; use %s://%s in the server's URL", host, r.URL.Scheme, loc.Scheme, loc.Scheme, host)
	case strings.HasSuffix(strings.ToLower(loc.Hostname()), ".cloudflareaccess.com"):
		if h.has("CF-Access-Client-Id") {
			return fmt.Sprintf("%s is behind Cloudflare Access, which did not accept the service token in the CF-Access-Client-Id and CF-Access-Client-Secret headers: check both values, and that the Access application for %s has a policy with the Service Auth action that includes this token", host, host)
		}
		return fmt.Sprintf("%s is behind Cloudflare Access, which sent crew to its sign-in page. Give crew a service token: create one in Cloudflare Zero Trust (Access, Service credentials, Service Tokens), add a policy with the Service Auth action that includes it to the Access application for %s, then give this server the header CF-Access-Client-Id with the value ${CF_ACCESS_CLIENT_ID} and the header CF-Access-Client-Secret with the value ${CF_ACCESS_CLIENT_SECRET}, and set both variables", host, host)
	}
	return fmt.Sprintf("%s redirected crew to %s://%s%s, another site (a sign-in page or gateway?); crew does not follow redirects off the server's origin: use the server's own MCP endpoint, or add the headers its gateway accepts", host, loc.Scheme, loc.Host, loc.EscapedPath())
}

// has reports whether a header is sent, ignoring case.
func (h *headerTransport) has(name string) bool {
	for k := range h.headers {
		if strings.EqualFold(k, name) {
			return true
		}
	}
	return false
}

// tail keeps the end of a stream.
type tail struct {
	mu  sync.Mutex
	b   []byte
	max int
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = append([]byte(nil), t.b[len(t.b)-t.max:]...)
	}
	return len(p), nil
}

func (t *tail) lastLines(n int) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	lines := strings.Split(strings.TrimSpace(string(t.b)), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	return strings.TrimSpace(strings.Join(lines, " | "))
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func dedupe(xs []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}
