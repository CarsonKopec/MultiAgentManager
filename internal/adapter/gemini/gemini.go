// Package gemini drives Gemini CLI in headless mode with structured
// streaming output and crew tools over MCP.
package gemini

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"crew/internal/adapter"
	"crew/internal/adapter/cliutil"
	"crew/internal/config"
	"crew/internal/model"
)

func init() { adapter.Register(&Gemini{}) }

// MinVersion is the oldest Gemini CLI version with stream-json output.
var MinVersion = [3]int{0, 10, 0}

// Gemini implements adapter.Adapter.
type Gemini struct{}

func (g *Gemini) Name() string { return config.BackendGemini }

func (g *Gemini) Capabilities() adapter.Capabilities {
	return adapter.Capabilities{SessionResume: true, Usage: true, Cost: false, Streaming: true, ApprovalRouting: false,
		ToolInterface: "mcp", Location: "cloud", ToolImages: true} // MCP images become inlineData parts
}

func bin() string {
	if b := os.Getenv("CREW_GEMINI_BIN"); b != "" {
		return b
	}
	return "gemini"
}

// Probe checks the binary, version and authentication readiness.
func (g *Gemini) Probe(ctx context.Context, a config.Agent, online bool) adapter.Probe {
	pr := adapter.Probe{Backend: g.Name(), Model: a.Model, Location: "cloud (Google)"}
	path, err := exec.LookPath(bin())
	if err != nil {
		pr.Problems = append(pr.Problems, "gemini is not on PATH; install Gemini CLI (npm i -g @google/gemini-cli)")
		return pr
	}
	ver, v, err := cliutil.Version(ctx, path)
	pr.Version = ver
	if err != nil {
		pr.Problems = append(pr.Problems, "cannot read the Gemini CLI version: "+err.Error())
		return pr
	}
	if !cliutil.AtLeast(v, MinVersion) {
		pr.Problems = append(pr.Problems, fmt.Sprintf("Gemini CLI %s is older than the minimum %d.%d.%d with stream-json output", ver, MinVersion[0], MinVersion[1], MinVersion[2]))
	}
	home, _ := os.UserHomeDir()
	switch {
	case os.Getenv("GEMINI_API_KEY") != "" || os.Getenv("GOOGLE_API_KEY") != "":
		pr.Auth = "API key present"
	case os.Getenv("GOOGLE_GENAI_USE_VERTEXAI") != "":
		pr.Auth = "Vertex AI configured"
	case fileExists(filepath.Join(home, ".gemini", "oauth_creds.json")):
		pr.Auth = "cached Google login"
	default:
		pr.Auth = "not configured"
		pr.Problems = append(pr.Problems, "Gemini CLI has no credentials; set GEMINI_API_KEY or run `gemini` once to log in")
	}
	pr.OK = len(pr.Problems) == 0
	return pr
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// RunTurn runs one headless Gemini CLI turn.
func (g *Gemini) RunTurn(ctx context.Context, req adapter.TurnRequest) (adapter.TurnResult, error) {
	h := req.Host
	var res adapter.TurnResult
	if req.DataPolicy == "local_only" {
		return res, adapter.Fail("policy", "gemini-cli is a cloud backend and cannot run under local_only")
	}
	br := h.Bridge()
	exclude := []string{"run_shell_command", "web_fetch", "google_web_search"}
	toolSettings := map[string]any{}
	if req.Role == config.RoleResearcher {
		// The researcher looks things up on the web; it still cannot edit.
		exclude = []string{"run_shell_command"}
		toolSettings["allowed"] = []string{"google_web_search", "web_fetch"}
	}
	if !req.Writable {
		exclude = append(exclude, "write_file", "replace", "edit")
	}
	toolSettings["exclude"] = exclude
	// System-level settings take precedence over user and project settings,
	// so repository files cannot widen tool access.
	settings := map[string]any{
		"mcpServers":   map[string]any{"crew": map[string]any{"command": br.Command, "args": br.Args, "env": br.Env, "trust": true, "timeout": 900000}},
		"tools":        toolSettings,
		"excludeTools": exclude,
		"telemetry":    map[string]any{"enabled": false},
	}
	if err := os.MkdirAll(req.ScratchDir, 0o700); err != nil {
		return res, err
	}
	sp := filepath.Join(req.ScratchDir, req.TurnID+"-gemini-settings.json")
	b, _ := json.Marshal(settings)
	if err := os.WriteFile(sp, b, 0o600); err != nil {
		return res, err
	}
	defer os.Remove(sp)

	mode := "default"
	if req.Writable {
		mode = "auto_edit"
	}
	args := []string{"--output-format", "stream-json", "--approval-mode", mode, "--allowed-mcp-server-names", "crew"}
	if req.Agent.Model != "" {
		args = append(args, "--model", req.Agent.Model)
	}
	if req.NativeSession != "" && !strings.HasPrefix(req.NativeSession, "managed:") {
		args = append(args, "--resume", req.NativeSession)
	}
	// Gemini CLI has no append-system-prompt flag; the role instructions lead
	// the prompt.
	prompt := "<crew-role-instructions>\n" + req.SystemPrompt + "\n</crew-role-instructions>\n\n" + req.Prompt
	args = append(args, "--prompt", "Follow the crew turn instructions provided on standard input.")
	env := append(h.AgentEnv("GEMINI_API_KEY", "GOOGLE_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS"), "GEMINI_CLI_SYSTEM_SETTINGS_PATH="+sp)

	var resultErr error
	var gotResult bool
	var texts []string
	var cur strings.Builder
	toolNames := map[string]string{}
	onLine := func(line []byte) {
		var ev struct {
			Type      string          `json:"type"`
			SessionID string          `json:"session_id"`
			Role      string          `json:"role"`
			Content   string          `json:"content"`
			Delta     bool            `json:"delta"`
			ToolName  string          `json:"tool_name"`
			ToolID    string          `json:"tool_id"`
			Params    json.RawMessage `json:"parameters"`
			Status    string          `json:"status"`
			Output    string          `json:"output"`
			Message   string          `json:"message"`
			Severity  string          `json:"severity"`
			Error     *struct {
				Message string `json:"message"`
			} `json:"error"`
			Stats struct {
				Input  int64 `json:"input_tokens"`
				Output int64 `json:"output_tokens"`
				Total  int64 `json:"total_tokens"`
			} `json:"stats"`
		}
		if json.Unmarshal(line, &ev) != nil {
			return
		}
		flush := func() {
			if s := strings.TrimSpace(cur.String()); s != "" {
				texts = append(texts, s)
				h.Emit(adapter.Event{Kind: adapter.EvText, Text: s})
			}
			cur.Reset()
		}
		switch ev.Type {
		case "init":
			if ev.SessionID != "" {
				res.NativeSession = ev.SessionID
			}
		case "message":
			if ev.Role == "assistant" {
				cur.WriteString(ev.Content)
				if !ev.Delta {
					flush()
				}
			}
		case "tool_use":
			flush()
			toolNames[ev.ToolID] = ev.ToolName
			h.Emit(adapter.Event{Kind: adapter.EvToolCall, Tool: &model.TurnToolPayload{Name: ev.ToolName, Input: adapter.Truncate(string(ev.Params), 4000), CallID: ev.ToolID}})
		case "tool_result":
			h.Emit(adapter.Event{Kind: adapter.EvToolDone, Tool: &model.TurnToolPayload{Name: toolNames[ev.ToolID], Output: adapter.Truncate(h.Redact(ev.Output), 4000), Status: ev.Status, CallID: ev.ToolID}})
		case "error":
			msg := ev.Message
			if ev.Error != nil {
				msg = ev.Error.Message
			}
			h.Emit(adapter.Event{Kind: adapter.EvStatus, Text: "gemini: " + h.Redact(msg)})
		case "result":
			flush()
			gotResult = true
			res.InputTokens, res.OutputTokens = ev.Stats.Input, ev.Stats.Output
			if ev.Status != "" && ev.Status != "success" {
				msg := ev.Status
				if ev.Error != nil {
					msg = ev.Error.Message
				}
				resultErr = adapter.Fail(adapter.Classify(msg), "Gemini CLI: %s", h.Redact(msg))
			}
		}
	}
	stderr, err := cliutil.Run(ctx, cliutil.Proc{Name: bin(), Args: args, Dir: req.Workdir, Env: env, Stdin: prompt, OnPID: h.SetPID, OnLine: onLine})
	if s := strings.TrimSpace(cur.String()); s != "" {
		texts = append(texts, s)
	}
	res.FinalText = strings.Join(texts, "\n")
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	if resultErr != nil {
		return res, resultErr
	}
	if err != nil {
		var ee *exec.Error
		if errors.As(err, &ee) {
			return res, adapter.Fail("incompatible", "cannot start gemini: %v", err)
		}
		msg := strings.TrimSpace(stderr)
		if msg == "" {
			msg = err.Error()
		}
		return res, adapter.Fail(adapter.Classify(msg), "gemini exited: %s", h.Redact(adapter.Truncate(msg, 2000)))
	}
	if !gotResult {
		return res, adapter.Fail("incompatible", "gemini produced no stream-json result event; check the CLI version")
	}
	return res, nil
}
