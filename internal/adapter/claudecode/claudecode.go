// Package claudecode drives Claude Code through its programmatic CLI
// (claude -p --output-format stream-json) with crew tools over MCP and
// permission prompts routed to crew policy.
package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"crew/internal/adapter"
	"crew/internal/adapter/cliutil"
	"crew/internal/config"
	"crew/internal/ids"
	"crew/internal/model"
)

func init() { adapter.Register(&Claude{}) }

// MinVersion is the oldest qualified Claude Code version.
var MinVersion = [3]int{2, 0, 0}

// Claude implements adapter.Adapter.
type Claude struct{}

func (c *Claude) Name() string { return config.BackendClaude }

func (c *Claude) Capabilities() adapter.Capabilities {
	return adapter.Capabilities{SessionResume: true, Usage: true, Cost: true, Streaming: true, ApprovalRouting: true,
		ToolInterface: "mcp", Location: "cloud", ToolImages: true}
}

func bin() string {
	if b := os.Getenv("CREW_CLAUDE_BIN"); b != "" {
		return b
	}
	return "claude"
}

// Probe checks the binary, version and authentication readiness.
func (c *Claude) Probe(ctx context.Context, a config.Agent, online bool) adapter.Probe {
	pr := adapter.Probe{Backend: c.Name(), Model: a.Model, Location: "cloud (Anthropic)"}
	path, err := exec.LookPath(bin())
	if err != nil {
		pr.Problems = append(pr.Problems, "claude is not on PATH; install Claude Code (https://code.claude.com)")
		return pr
	}
	ver, v, err := cliutil.Version(ctx, path)
	pr.Version = ver
	if err != nil {
		pr.Problems = append(pr.Problems, "cannot read the Claude Code version: "+err.Error())
		return pr
	}
	if !cliutil.AtLeast(v, MinVersion) {
		pr.Problems = append(pr.Problems, fmt.Sprintf("Claude Code %s is older than the qualified minimum %d.%d.%d", ver, MinVersion[0], MinVersion[1], MinVersion[2]))
	}
	switch {
	case os.Getenv("ANTHROPIC_API_KEY") != "":
		pr.Auth = "ANTHROPIC_API_KEY present"
	default:
		out, err := exec.CommandContext(ctx, path, "auth", "status").Output()
		var st struct {
			LoggedIn   bool   `json:"loggedIn"`
			AuthMethod string `json:"authMethod"`
		}
		if err == nil && json.Unmarshal(out, &st) == nil && st.LoggedIn {
			pr.Auth = "logged in (" + st.AuthMethod + ")"
		} else {
			pr.Auth = "not logged in"
			pr.Problems = append(pr.Problems, "Claude Code is not authenticated; run `claude` and log in, or set ANTHROPIC_API_KEY")
		}
	}
	pr.OK = len(pr.Problems) == 0
	pr.Verified = pr.OK
	return pr
}

// RunTurn runs one Claude Code turn in the agent's workspace.
func (c *Claude) RunTurn(ctx context.Context, req adapter.TurnRequest) (adapter.TurnResult, error) {
	h := req.Host
	var res adapter.TurnResult
	br := h.Bridge()
	mcp := map[string]any{"mcpServers": map[string]any{"crew": map[string]any{
		"type": "stdio", "command": br.Command, "args": br.Args, "env": br.Env}}}
	cfgPath := filepath.Join(req.ScratchDir, req.TurnID+"-mcp.json")
	b, _ := json.Marshal(mcp)
	if err := os.MkdirAll(req.ScratchDir, 0o700); err != nil {
		return res, err
	}
	if err := os.WriteFile(cfgPath, b, 0o600); err != nil {
		return res, err
	}
	defer os.Remove(cfgPath)

	builtin := "Read,Glob,Grep,TodoWrite"
	allowed := "mcp__crew"
	mode := "default"
	if req.Writable {
		builtin = "Read,Glob,Grep,Edit,Write,MultiEdit,NotebookEdit,TodoWrite"
		mode = "acceptEdits"
	}
	if req.Role == config.RoleResearcher {
		// The researcher looks things up on the web; it still cannot edit.
		builtin += ",WebSearch,WebFetch"
		allowed += ",WebSearch,WebFetch"
	}
	args := []string{"-p", "--output-format", "stream-json", "--verbose",
		"--mcp-config", cfgPath, "--strict-mcp-config",
		"--permission-prompt-tool", "mcp__crew__permission_prompt",
		"--permission-mode", mode,
		"--tools", builtin,
		"--allowedTools", allowed,
		"--disallowedTools", "Bash,PowerShell",
		"--setting-sources", "user",
		"--append-system-prompt", req.SystemPrompt,
	}
	if req.Agent.Model != "" {
		args = append(args, "--model", req.Agent.Model)
	}
	if req.Agent.Effort != "" {
		args = append(args, "--effort", req.Agent.Effort)
	}
	session := req.NativeSession
	if session != "" && !strings.HasPrefix(session, "managed:") {
		args = append(args, "--resume", session)
	} else {
		session = ids.UUID()
		args = append(args, "--session-id", session)
	}
	res.NativeSession = session

	var resultErr error
	var gotResult bool
	// A rejected rate_limit_event means the account hit a usage limit; it
	// says when the limit resets.
	var limited bool
	var limitReset time.Time
	var texts []string
	toolNames := map[string]string{}
	onLine := func(line []byte) {
		var ev struct {
			Type      string          `json:"type"`
			Subtype   string          `json:"subtype"`
			SessionID string          `json:"session_id"`
			Message   json.RawMessage `json:"message"`
			// result
			IsError    bool            `json:"is_error"`
			Result     string          `json:"result"`
			Errors     []string        `json:"errors"`
			TotalCost  *float64        `json:"total_cost_usd"`
			Usage      json.RawMessage `json:"usage"`
			APIError   any             `json:"api_error_status"`
			MCPServers []struct {
				Name   string `json:"name"`
				Status string `json:"status"`
			} `json:"mcp_servers"`
			RateLimit *struct {
				Status   string `json:"status"`
				ResetsAt int64  `json:"resetsAt"`
				Type     string `json:"rateLimitType"`
			} `json:"rate_limit_info"`
		}
		if json.Unmarshal(line, &ev) != nil {
			return
		}
		if ev.SessionID != "" {
			res.NativeSession = ev.SessionID
		}
		switch ev.Type {
		case "system":
			if ev.Subtype == "init" {
				for _, s := range ev.MCPServers {
					if s.Name == "crew" && s.Status != "connected" {
						resultErr = adapter.Fail("incompatible", "the crew MCP server did not connect (status %s)", s.Status)
					}
				}
				h.Emit(adapter.Event{Kind: adapter.EvStatus, Text: "session " + ev.SessionID, Meta: map[string]any{"session_id": ev.SessionID}})
			}
		case "assistant", "user":
			var msg struct {
				Content []struct {
					Type      string          `json:"type"`
					Text      string          `json:"text"`
					ID        string          `json:"id"`
					Name      string          `json:"name"`
					Input     json.RawMessage `json:"input"`
					ToolUseID string          `json:"tool_use_id"`
					Content   json.RawMessage `json:"content"`
					IsError   bool            `json:"is_error"`
				} `json:"content"`
			}
			_ = json.Unmarshal(ev.Message, &msg)
			for _, blk := range msg.Content {
				switch blk.Type {
				case "text":
					if ev.Type == "assistant" && strings.TrimSpace(blk.Text) != "" {
						texts = append(texts, blk.Text)
						h.Emit(adapter.Event{Kind: adapter.EvText, Text: blk.Text})
					}
				case "tool_use":
					toolNames[blk.ID] = blk.Name
					h.Emit(adapter.Event{Kind: adapter.EvToolCall, Tool: &model.TurnToolPayload{Name: blk.Name, Input: adapter.Truncate(string(blk.Input), 4000), CallID: blk.ID}})
				case "tool_result":
					status := "ok"
					if blk.IsError {
						status = "error"
					}
					h.Emit(adapter.Event{Kind: adapter.EvToolDone, Tool: &model.TurnToolPayload{Name: toolNames[blk.ToolUseID], Output: adapter.Truncate(contentText(blk.Content), 4000), Status: status, CallID: blk.ToolUseID}})
				}
			}
		case "rate_limit_event":
			if ev.RateLimit != nil && ev.RateLimit.Status != "allowed" {
				text := "rate limit: " + ev.RateLimit.Status
				if ev.RateLimit.Type != "" {
					text += " (" + strings.ReplaceAll(ev.RateLimit.Type, "_", " ") + ")"
				}
				if ev.RateLimit.Status == "rejected" {
					limited = true
					if ev.RateLimit.ResetsAt > 0 {
						limitReset = adapter.EpochTime(ev.RateLimit.ResetsAt)
						text += ", resets " + limitReset.Local().Format("Mon 3:04 PM")
					}
				}
				h.Emit(adapter.Event{Kind: adapter.EvStatus, Text: text})
			}
		case "result":
			gotResult = true
			if ev.TotalCost != nil {
				res.CostUSD = *ev.TotalCost
				res.CostKnown = true
			}
			var u struct {
				In    int64 `json:"input_tokens"`
				Out   int64 `json:"output_tokens"`
				Cache int64 `json:"cache_read_input_tokens"`
				Creat int64 `json:"cache_creation_input_tokens"`
			}
			_ = json.Unmarshal(ev.Usage, &u)
			res.InputTokens = u.In + u.Cache + u.Creat
			res.OutputTokens = u.Out
			h.Emit(adapter.Event{Kind: adapter.EvUsage, Meta: map[string]any{"cost_usd": res.CostUSD, "input_tokens": res.InputTokens, "output_tokens": res.OutputTokens}})
			// A turn refused for a usage limit can end as a "success"
			// whose result is only the limit message.
			refused := limited && len(ev.Result) < 300 && adapter.Classify(ev.Result) == "quota"
			if ev.IsError || refused || (ev.Subtype != "" && ev.Subtype != "success") {
				msg := ev.Result
				if msg == "" {
					// e.g. error_during_execution with "No conversation found with
					// session ID: …" when a resumed conversation is gone.
					msg = strings.Join(ev.Errors, "; ")
				}
				if msg == "" {
					msg = ev.Subtype
				}
				if ev.APIError != nil {
					msg = fmt.Sprintf("%v %s", ev.APIError, msg)
				}
				kind := adapter.Classify(msg)
				if strings.HasPrefix(ev.Subtype, "error_max_turns") {
					kind = "error"
				}
				if limited && kind == "error" {
					kind = "quota"
				}
				if kind == "quota" {
					resultErr = adapter.FailLimit(limitReset, "Claude Code: %s", h.Redact(msg))
				} else {
					resultErr = adapter.Fail(kind, "Claude Code: %s", h.Redact(msg))
				}
			} else {
				res.FinalText = ev.Result
			}
		}
	}
	stderr, err := cliutil.Run(ctx, cliutil.Proc{
		Name: bin(), Args: args, Dir: req.Workdir, Stdin: req.Prompt,
		Env:    h.AgentEnv("ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "AWS_SESSION_TOKEN", "AWS_SECRET_ACCESS_KEY", "AWS_ACCESS_KEY_ID", "GOOGLE_APPLICATION_CREDENTIALS"),
		OnPID:  h.SetPID,
		OnLine: onLine,
	})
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
		msg := strings.TrimSpace(stderr)
		if msg == "" {
			msg = err.Error()
		}
		var ee *exec.Error
		if errors.As(err, &ee) {
			return res, adapter.Fail("incompatible", "cannot start claude: %v", err)
		}
		if kind := adapter.Classify(msg); kind == "quota" || (limited && kind == "error") {
			return res, adapter.FailLimit(limitReset, "claude exited: %s", h.Redact(adapter.Truncate(msg, 2000)))
		}
		return res, adapter.Fail(adapter.Classify(msg), "claude exited: %s", h.Redact(adapter.Truncate(msg, 2000)))
	}
	if !gotResult {
		return res, adapter.Fail("error", "claude ended without a result event: %s", h.Redact(adapter.Truncate(stderr, 1000)))
	}
	return res, nil
}

func contentText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		var b strings.Builder
		for _, p := range parts {
			b.WriteString(p.Text)
		}
		return b.String()
	}
	return string(raw)
}
