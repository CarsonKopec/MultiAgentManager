// Package antigravity drives Google Antigravity CLI (agy) in headless
// stream-json mode. Each agent runs from a crew-owned scratch workspace that
// holds the crew MCP server and a PreToolUse policy hook; the repository
// worktree is attached with --add-dir, so nothing is written into the repo.
package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"crew/internal/adapter"
	"crew/internal/adapter/cliutil"
	"crew/internal/config"
	"crew/internal/model"
)

func init() { adapter.Register(&Antigravity{}) }

// MinVersion is the oldest agy release with documented stream-json I/O.
var MinVersion = [3]int{1, 2, 0}

// TermsWarning is shown wherever a consumer Google sign-in is in use.
const TermsWarning = "Google's Antigravity FAQ says wrapping agy in third-party applications is not supported under consumer plans; use a Gemini API key (modelProvider: gemini) or Google Cloud ADC (AGY_ADC_AUTH=true) for crew runs"

// Antigravity implements adapter.Adapter.
type Antigravity struct{}

func (a *Antigravity) Name() string { return config.BackendAntigravity }

func (a *Antigravity) Capabilities() adapter.Capabilities {
	return adapter.Capabilities{SessionResume: true, Usage: true, Cost: false, Streaming: true, ApprovalRouting: true,
		// agy shows MCP images to its model; its stream reports them as
		// "Resource offloaded to file", but the model does not read that file.
		ToolInterface: "mcp", Location: "cloud", ToolImages: true}
}

// Bin locates the agy binary: $CREW_AGY_BIN, PATH, then the default
// Windows install location.
func Bin() string {
	if b := os.Getenv("CREW_AGY_BIN"); b != "" {
		return b
	}
	if p, err := exec.LookPath("agy"); err == nil {
		return p
	}
	if la := os.Getenv("LOCALAPPDATA"); la != "" {
		p := filepath.Join(la, "agy", "bin", "agy.exe")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		for _, p := range []string{filepath.Join(home, ".local", "bin", "agy"), filepath.Join(home, ".agy", "bin", "agy")} {
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	}
	return "agy"
}

type agySettings struct {
	ModelProvider string `json:"modelProvider"`
}

// AuthMode describes how agy will authenticate, without reading secrets.
func AuthMode() (mode string, consumer bool) {
	home, _ := os.UserHomeDir()
	var s agySettings
	if b, err := os.ReadFile(filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")); err == nil {
		_ = json.Unmarshal(b, &s)
	}
	switch {
	case strings.EqualFold(os.Getenv("AGY_ADC_AUTH"), "true"):
		return "Google Cloud application default credentials (AGY_ADC_AUTH)", false
	case os.Getenv("GEMINI_API_KEY") != "":
		return "Gemini API key from GEMINI_API_KEY (crew sets modelProvider: gemini for its sessions)", false
	case s.ModelProvider == "gemini":
		return "modelProvider is gemini but GEMINI_API_KEY is not set", false
	}
	return "Google sign-in (no GEMINI_API_KEY or AGY_ADC_AUTH configured)", true
}

// keyProblem recognizes a common mix-up: storing agy's one-time Google
// sign-in authorization code (it starts with "4/") instead of an API key.
func keyProblem() string {
	if k := os.Getenv("GEMINI_API_KEY"); strings.HasPrefix(k, "4/") {
		return "GEMINI_API_KEY holds a Google sign-in authorization code (it starts with 4/), not an API key; create a Gemini API key at https://aistudio.google.com/apikey (it starts with AIza), or remove GEMINI_API_KEY to use agy's own Google sign-in"
	}
	return ""
}

// useAPIKey reports whether crew should select the Gemini API key provider
// for its sessions.
func useAPIKey() bool {
	return os.Getenv("GEMINI_API_KEY") != "" && !strings.EqualFold(os.Getenv("AGY_ADC_AUTH"), "true")
}

// sessionSettings are passed with --settings: they apply to crew's session
// only and are never saved to the operator's agy settings. They select the
// API-key provider when a key is configured, allow the crew MCP tools, and
// deny agy's native shell (crew's run_command replaces it). The PreToolUse
// hook enforces the rest of crew policy.
func sessionSettings() map[string]any {
	s := map[string]any{
		"permissions": map[string]any{
			"allow": []string{"mcp(crew/*)"},
			"deny":  []string{"command(*)"},
		},
	}
	if useAPIKey() {
		s["modelProvider"] = "gemini"
	}
	return s
}

// signInPrompt matches agy asking for an interactive Google sign-in, which
// a headless crew turn can never complete.
func signInPrompt(stderr string) bool {
	l := strings.ToLower(stderr)
	return strings.Contains(l, "authentication required") || strings.Contains(l, "paste the authorization code")
}

// Probe checks the binary, version and authentication mode.
func (a *Antigravity) Probe(ctx context.Context, ag config.Agent, online bool) adapter.Probe {
	pr := adapter.Probe{Backend: a.Name(), Model: ag.Model, Location: "cloud (Google)"}
	bin := Bin()
	if _, err := exec.LookPath(bin); err != nil {
		if _, serr := os.Stat(bin); serr != nil {
			pr.Problems = append(pr.Problems, "agy is not installed; install the Antigravity CLI: irm https://antigravity.google/cli/install.ps1 | iex")
			return pr
		}
	}
	ver, v, err := cliutil.Version(ctx, bin)
	pr.Version = ver
	if err != nil {
		pr.Problems = append(pr.Problems, "cannot read the agy version: "+err.Error())
		return pr
	}
	if !cliutil.AtLeast(v, MinVersion) {
		pr.Problems = append(pr.Problems, fmt.Sprintf("agy %s is older than %d.%d.%d (stream-json headless mode); run: agy update", ver, MinVersion[0], MinVersion[1], MinVersion[2]))
	}
	mode, consumer := AuthMode()
	pr.Auth = mode
	if strings.HasPrefix(mode, "modelProvider is gemini but") {
		pr.Problems = append(pr.Problems, "agy is configured for a Gemini API key but GEMINI_API_KEY is not set")
	}
	if p := keyProblem(); p != "" {
		pr.Problems = append(pr.Problems, p)
	}
	if consumer {
		pr.Warnings = append(pr.Warnings, TermsWarning)
	}
	pr.Detail = "policy enforced by a PreToolUse hook; crew tools over MCP; workspace attached with --add-dir"
	pr.OK = len(pr.Problems) == 0
	return pr
}

func quoteCmd(p string) string {
	if strings.ContainsAny(p, " \t&()") {
		return `"` + p + `"`
	}
	return p
}

// prepareWorkspace writes the crew MCP server and policy hook into the
// agent's scratch workspace. It returns a cleanup function.
func prepareWorkspace(dir string, br adapter.BridgeInfo) (func(), error) {
	agents := filepath.Join(dir, ".agents")
	if err := os.MkdirAll(agents, 0o700); err != nil {
		return nil, err
	}
	mcp := map[string]any{"mcpServers": map[string]any{"crew": map[string]any{
		"command": br.Command, "args": br.Args, "env": br.Env,
		// Checks and human approvals can take long; disable agy's timeouts.
		"timeoutSeconds": -1,
	}}}
	hooks := map[string]any{"crew-policy": map[string]any{
		"PreToolUse": []any{map[string]any{"matcher": "*", "hooks": []any{map[string]any{
			"type": "command", "command": quoteCmd(br.Command) + " agy-hook", "timeout": 960}}}},
	}}
	files := map[string]any{"mcp_config.json": mcp, "hooks.json": hooks}
	var written []string
	for name, v := range files {
		b, _ := json.MarshalIndent(v, "", "  ")
		p := filepath.Join(agents, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			return nil, err
		}
		written = append(written, p)
	}
	// The token in mcp_config.json is scoped to this turn; remove it after.
	return func() {
		for _, p := range written {
			_ = os.Remove(p)
		}
	}, nil
}

type stepUpdate struct {
	ConversationID string `json:"conversation_id"`
	StepIndex      int    `json:"step_index"`
	State          string `json:"state"`
	StepType       string `json:"step_type"`
	ToolName       string `json:"tool_name"`
	TextDelta      string `json:"text_delta"`
	ToolInfo       *struct {
		Name       string          `json:"name"`
		Parameters json.RawMessage `json:"parameters"`
		Output     json.RawMessage `json:"output"`
		Error      *struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	} `json:"tool_info"`
}

type usage struct {
	Input     int64 `json:"input_tokens"`
	Output    int64 `json:"output_tokens"`
	Thinking  int64 `json:"thinking_tokens"`
	CacheRead int64 `json:"cache_read_tokens"`
	Total     int64 `json:"total_tokens"`
}

type event struct {
	Event          string `json:"event"`
	ConversationID string `json:"conversation_id"`
	Init           *struct {
		Cwd            string   `json:"cwd"`
		Tools          []string `json:"tools"`
		PermissionMode string   `json:"permission_mode"`
		Model          string   `json:"model"`
	} `json:"init"`
	Step   *stepUpdate `json:"step_update"`
	Result *struct {
		ConversationID string `json:"conversation_id"`
		Status         string `json:"status"`
		Response       string `json:"response"`
		Error          string `json:"error"`
		Usage          usage  `json:"usage"`
	} `json:"result"`
}

func rawText(r json.RawMessage) string {
	if len(r) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(r, &s) == nil {
		return s
	}
	return string(r)
}

// RunTurn runs one headless agy turn.
func (a *Antigravity) RunTurn(ctx context.Context, req adapter.TurnRequest) (adapter.TurnResult, error) {
	h := req.Host
	var res adapter.TurnResult
	if req.DataPolicy == "local_only" {
		return res, adapter.Fail("policy", "antigravity is a cloud backend and cannot run under local_only")
	}
	if p := keyProblem(); p != "" {
		return res, adapter.Fail("auth", "%s", p)
	}
	// A stable scratch workspace per agent: agy scopes conversations to the
	// working directory, so resuming by conversation id keeps working.
	scratch := filepath.Join(req.ScratchDir, "agy", req.AgentName)
	br := h.Bridge()
	cleanup, err := prepareWorkspace(scratch, br)
	if err != nil {
		return res, err
	}
	defer cleanup()

	settingsPath := filepath.Join(scratch, "crew-session-settings.json")
	sb, _ := json.MarshalIndent(sessionSettings(), "", "  ")
	if err := os.WriteFile(settingsPath, sb, 0o600); err != nil {
		return res, err
	}
	args := []string{"--input-format", "stream-json", "--output-format", "stream-json", "--add-dir", req.Workdir,
		"--disable-slash-commands", "--settings", settingsPath}
	if req.Writable {
		args = append(args, "--mode", "accept-edits")
	}
	if req.Agent.Model != "" {
		args = append(args, "--model", req.Agent.Model)
	}
	if req.Agent.Effort != "" {
		args = append(args, "--effort", req.Agent.Effort)
	}
	if s := req.NativeSession; s != "" && !strings.HasPrefix(s, "managed:") {
		args = append(args, "--conversation", s)
	}
	access := "read-only"
	if req.Writable {
		access = "read-write"
	}
	prompt := "<crew-role-instructions>\n" + req.SystemPrompt + "\n</crew-role-instructions>\n\n" +
		fmt.Sprintf("Your project files are in %s (%s), which is attached to your workspace. Your current directory is a crew scratch directory: never create project files there; use absolute paths under the project directory. Native shell commands are disabled: use the crew run_command MCP tool.\n\n", req.Workdir, access) +
		req.Prompt
	line, _ := json.Marshal(map[string]any{"event": "user", "message": map[string]any{"content": prompt}})

	env := h.AgentEnv("GEMINI_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS", "AGY_ADC_AUTH", "GOOGLE_CLOUD_QUOTA_PROJECT", "GOOGLE_CLOUD_LOCATION", "GOOGLE_GEMINI_BASE_URL")
	for k, v := range br.Env {
		env = append(env, k+"="+v)
	}

	var (
		texts     []string
		buf       = map[int]*strings.Builder{}
		toolSeen  = map[int]bool{}
		gotResult bool
		resultErr error
	)
	flush := func(idx int) {
		if b := buf[idx]; b != nil {
			if s := strings.TrimSpace(b.String()); s != "" {
				texts = append(texts, s)
				h.Emit(adapter.Event{Kind: adapter.EvText, Text: s})
			}
			delete(buf, idx)
		}
	}
	onLine := func(raw []byte) {
		var ev event
		if json.Unmarshal(raw, &ev) != nil {
			return
		}
		switch ev.Event {
		case "init":
			if ev.ConversationID != "" {
				res.NativeSession = ev.ConversationID
			}
			if ev.Init != nil {
				h.Emit(adapter.Event{Kind: adapter.EvStatus, Text: fmt.Sprintf("agy conversation %s (permission mode %s)", ev.ConversationID, ev.Init.PermissionMode),
					Meta: map[string]any{"tools": ev.Init.Tools, "model": ev.Init.Model}})
			}
		case "step_update":
			s := ev.Step
			if s == nil {
				return
			}
			if s.ConversationID != "" && res.NativeSession == "" {
				res.NativeSession = s.ConversationID
			}
			switch s.StepType {
			case "agent_response":
				if s.TextDelta != "" {
					if buf[s.StepIndex] == nil {
						buf[s.StepIndex] = &strings.Builder{}
					}
					buf[s.StepIndex].WriteString(s.TextDelta)
				}
				if s.State == "DONE" {
					flush(s.StepIndex)
				}
			case "tool":
				name := s.ToolName
				var params json.RawMessage
				if s.ToolInfo != nil {
					if s.ToolInfo.Name != "" {
						name = s.ToolInfo.Name
					}
					params = s.ToolInfo.Parameters
				}
				if !toolSeen[s.StepIndex] {
					toolSeen[s.StepIndex] = true
					h.Emit(adapter.Event{Kind: adapter.EvToolCall, Tool: &model.TurnToolPayload{Name: name, Input: adapter.Truncate(string(params), 4000), CallID: fmt.Sprint(s.StepIndex)}})
				}
				if s.State == "DONE" {
					status, out := "ok", ""
					if s.ToolInfo != nil {
						out = rawText(s.ToolInfo.Output)
						if s.ToolInfo.Error != nil {
							status, out = "error", s.ToolInfo.Error.Type+": "+s.ToolInfo.Error.Message
						}
					}
					h.Emit(adapter.Event{Kind: adapter.EvToolDone, Tool: &model.TurnToolPayload{Name: name, Output: adapter.Truncate(h.Redact(out), 4000), Status: status, CallID: fmt.Sprint(s.StepIndex)}})
				}
			}
		case "result":
			r := ev.Result
			if r == nil {
				return
			}
			for idx := range buf {
				flush(idx)
			}
			gotResult = true
			if r.ConversationID != "" {
				res.NativeSession = r.ConversationID
			}
			res.InputTokens = r.Usage.Input + r.Usage.CacheRead
			res.OutputTokens = r.Usage.Output + r.Usage.Thinking
			h.Emit(adapter.Event{Kind: adapter.EvUsage, Meta: map[string]any{"input_tokens": res.InputTokens, "output_tokens": res.OutputTokens, "total_tokens": r.Usage.Total}})
			if r.Response != "" {
				res.FinalText = r.Response
			}
			switch r.Status {
			case "SUCCESS":
			case "CANCELED", "INTERRUPTED":
				resultErr = adapter.Fail("cancelled", "agy turn %s", strings.ToLower(r.Status))
			default:
				msg := r.Error
				if msg == "" {
					msg = "status " + r.Status
				}
				kind := adapter.Classify(msg)
				if strings.Contains(strings.ToLower(msg), "authentication required") {
					kind = "auth"
				}
				if strings.Contains(strings.ToLower(msg), "invalid model") {
					kind = "incompatible"
				}
				resultErr = adapter.Fail(kind, "agy: %s", h.Redact(msg))
			}
		}
	}
	// agy waits for an interactive sign-in when it has no credentials; stop
	// at once instead of hanging the turn.
	pctx, stop := context.WithCancel(ctx)
	defer stop()
	var (
		errMu     sync.Mutex
		errSoFar  strings.Builder
		needLogin bool
	)
	onStderr := func(chunk []byte) {
		errMu.Lock()
		defer errMu.Unlock()
		if errSoFar.Len() < 8192 {
			errSoFar.Write(chunk)
		}
		if !needLogin && signInPrompt(errSoFar.String()) {
			needLogin = true
			stop()
		}
	}
	stderr, err := cliutil.Run(pctx, cliutil.Proc{Name: Bin(), Args: args, Dir: scratch, Env: env, Stdin: string(line) + "\n",
		OnPID: h.SetPID, OnLine: onLine, OnStderr: onStderr})
	errMu.Lock()
	login := needLogin
	errMu.Unlock()
	if login && ctx.Err() == nil {
		return res, adapter.Fail("auth", "agy is not authenticated and asked for an interactive Google sign-in; set GEMINI_API_KEY (crew then uses the Gemini API key provider) or AGY_ADC_AUTH=true with Google Cloud credentials")
	}
	// Headless agy soft-denies actions it cannot get approved and still
	// exits 0; surface those notices to the operator.
	for _, l := range strings.Split(stderr, "\n") {
		ll := strings.ToLower(l)
		if strings.Contains(ll, "denied") || strings.Contains(ll, "permission") {
			h.Emit(adapter.Event{Kind: adapter.EvStatus, Text: "agy: " + h.Redact(strings.TrimSpace(l))})
		}
	}
	if res.FinalText == "" {
		res.FinalText = strings.Join(texts, "\n")
	}
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	if resultErr != nil {
		return res, resultErr
	}
	if err != nil {
		var ee *exec.Error
		if errors.As(err, &ee) {
			return res, adapter.Fail("incompatible", "cannot start agy: %v", err)
		}
		msg := strings.TrimSpace(stderr)
		if msg == "" {
			msg = err.Error()
		}
		kind := adapter.Classify(msg)
		if strings.Contains(strings.ToLower(msg), "authentication required") {
			kind = "auth"
		}
		return res, adapter.Fail(kind, "agy exited: %s", h.Redact(adapter.Truncate(msg, 2000)))
	}
	if !gotResult {
		return res, adapter.Fail("incompatible", "agy produced no stream-json result event; check the version (agy update)")
	}
	if req.Purpose == "owner" && !h.BridgeUsed() {
		return res, adapter.Fail("incompatible", "agy never started the crew MCP server from %s; the workspace MCP configuration was not loaded (is the scratch workspace trusted?)", filepath.Join(scratch, ".agents", "mcp_config.json"))
	}
	return res, nil
}
