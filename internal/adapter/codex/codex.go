// Package codex drives OpenAI Codex through the Codex App Server
// (JSON-RPC over stdio) with session control, streamed events and approval
// requests routed to crew policy.
package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"crew/internal/adapter"
	"crew/internal/adapter/cliutil"
	"crew/internal/config"
	"crew/internal/execm"
	"crew/internal/model"
)

func init() { adapter.Register(&Codex{}) }

// MinVersion is the oldest Codex CLI version with the app-server API used here.
var MinVersion = [3]int{0, 50, 0}

// Codex implements adapter.Adapter.
type Codex struct{}

func (c *Codex) Name() string { return config.BackendCodex }

func (c *Codex) Capabilities() adapter.Capabilities {
	return adapter.Capabilities{SessionResume: true, Usage: true, Cost: false, Streaming: true, ApprovalRouting: true,
		Steering: false, ToolInterface: "mcp", Location: "cloud",
		// Codex puts MCP images in the function output for models that take
		// image input and says "image content omitted" to the others.
		ToolImages: true}
}

// Resolve locates the Codex binary. npm installs a .cmd/.ps1 shim on
// Windows that routes arguments through cmd.exe, so crew runs the native
// binary behind it, with the environment the npm launcher would set.
func Resolve() (string, []string) {
	if b := os.Getenv("CREW_CODEX_BIN"); b != "" {
		return b, nil
	}
	p, err := exec.LookPath("codex")
	if err != nil {
		return "codex", nil
	}
	pkg := filepath.Join(filepath.Dir(p), "node_modules", "@openai", "codex")
	exe := "codex"
	if runtime.GOOS == "windows" {
		exe = "codex.exe"
	}
	if m, _ := filepath.Glob(filepath.Join(pkg, "node_modules", "@openai", "codex-*", "vendor", "*", "bin", exe)); len(m) > 0 {
		return m[0], []string{"CODEX_MANAGED_PACKAGE_ROOT=" + pkg, "CODEX_MANAGED_BY_NPM=1"}
	}
	return p, nil
}

// Probe checks the binary, version and login status.
func (c *Codex) Probe(ctx context.Context, a config.Agent, online bool) adapter.Probe {
	pr := adapter.Probe{Backend: c.Name(), Model: a.Model, Location: "cloud (OpenAI)"}
	bin, _ := Resolve()
	path, err := exec.LookPath(bin)
	if err != nil {
		pr.Problems = append(pr.Problems, "codex is not on PATH; install the Codex CLI (npm i -g @openai/codex)")
		return pr
	}
	ver, v, err := cliutil.Version(ctx, path)
	pr.Version = ver
	if err != nil {
		pr.Problems = append(pr.Problems, "cannot read the Codex version: "+err.Error())
		return pr
	}
	if !cliutil.AtLeast(v, MinVersion) {
		pr.Problems = append(pr.Problems, fmt.Sprintf("Codex %s is older than the minimum %d.%d.%d with app-server support", ver, MinVersion[0], MinVersion[1], MinVersion[2]))
	}
	if os.Getenv("OPENAI_API_KEY") != "" || os.Getenv("CODEX_API_KEY") != "" {
		pr.Auth = "API key present"
	} else {
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		out, err := exec.CommandContext(cctx, path, "login", "status").CombinedOutput()
		cancel()
		if err == nil && strings.Contains(strings.ToLower(string(out)), "logged in") {
			pr.Auth = "logged in"
		} else {
			pr.Auth = "not logged in"
			pr.Problems = append(pr.Problems, "Codex is not authenticated; run `codex login` or set OPENAI_API_KEY")
		}
	}
	pr.Detail = "Codex runs shell commands in its own sandbox; approvals are routed to crew policy"
	pr.OK = len(pr.Problems) == 0
	return pr
}

type rpcMsg struct {
	ID     *json.RawMessage `json:"id,omitempty"`
	Method string           `json:"method,omitempty"`
	Params json.RawMessage  `json:"params,omitempty"`
	Result json.RawMessage  `json:"result,omitempty"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

type conn struct {
	w       io.Writer
	wmu     sync.Mutex
	next    int64
	pending sync.Map // id -> chan rpcMsg
}

func (c *conn) send(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, err = c.w.Write(append(b, '\n'))
	return err
}

func (c *conn) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := atomic.AddInt64(&c.next, 1)
	ch := make(chan rpcMsg, 1)
	c.pending.Store(id, ch)
	defer c.pending.Delete(id)
	if err := c.send(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	select {
	case m := <-ch:
		if m.Error != nil {
			return nil, fmt.Errorf("%s: %s", method, m.Error.Message)
		}
		return m.Result, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(5 * time.Minute):
		return nil, fmt.Errorf("%s: no response", method)
	}
}

func toml(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// RunTurn starts an app-server process, resumes or starts a thread, runs one
// turn and maps its notifications into common events.
func (c *Codex) RunTurn(ctx context.Context, req adapter.TurnRequest) (adapter.TurnResult, error) {
	h := req.Host
	var res adapter.TurnResult
	br := h.Bridge()
	var envParts []string
	for k, v := range br.Env {
		envParts = append(envParts, fmt.Sprintf("%s=%s", k, toml(v)))
	}
	argList := make([]string, 0, len(br.Args))
	for _, a := range br.Args {
		argList = append(argList, toml(a))
	}
	args := []string{"app-server",
		"-c", "mcp_servers.crew.command=" + toml(br.Command),
		"-c", "mcp_servers.crew.args=[" + strings.Join(argList, ",") + "]",
		"-c", "mcp_servers.crew.env={" + strings.Join(envParts, ",") + "}",
		// crew's tools enforce crew policy themselves, so Codex should not
		// ask before each call (it would surface as an MCP elicitation).
		"-c", `mcp_servers.crew.default_tools_approval_mode="approve"`,
		// Checks and human approvals can take far longer than Codex's
		// default MCP tool timeout.
		"-c", "mcp_servers.crew.tool_timeout_sec=3600",
		"-c", "mcp_servers.crew.startup_timeout_sec=60",
	}
	if req.DataPolicy == "local_only" {
		return res, adapter.Fail("policy", "codex is a cloud backend and cannot run under local_only")
	}
	bin, binEnv := Resolve()
	cmd := exec.Command(bin, args...)
	cmd.Dir = req.Workdir
	cmd.Env = append(h.AgentEnv("OPENAI_API_KEY", "CODEX_API_KEY"), binEnv...)
	execm.Configure(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return res, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return res, err
	}
	var stderr strings.Builder
	cmd.Stderr = &limitWriter{w: &stderr, n: 32 << 10}
	if err := cmd.Start(); err != nil {
		var ee *exec.Error
		if errors.As(err, &ee) {
			return res, adapter.Fail("incompatible", "cannot start codex: %v", err)
		}
		return res, err
	}
	h.SetPID(cmd.Process.Pid)
	defer func() {
		_ = stdin.Close()
		execm.KillTree(cmd.Process.Pid)
		_ = cmd.Wait()
	}()

	cn := &conn{w: stdin}
	turnDone := make(chan error, 1)
	var turnID atomic.Value
	var texts []string
	var textMu sync.Mutex
	var limits rateLimits

	sandbox := "read-only"
	if req.Writable {
		sandbox = "workspace-write"
	}

	go func() {
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 1<<20), 64<<20)
		for sc.Scan() {
			var m rpcMsg
			if json.Unmarshal(sc.Bytes(), &m) != nil {
				continue
			}
			switch {
			case m.ID != nil && m.Method == "":
				var id int64
				_ = json.Unmarshal(*m.ID, &id)
				if ch, ok := cn.pending.Load(id); ok {
					ch.(chan rpcMsg) <- m
				}
			case m.ID != nil && m.Method != "":
				// Server-initiated request (approvals).
				go c.handleRequest(ctx, req, cn, m)
			default:
				c.handleNotification(req, m, turnDone, &texts, &textMu, &res, &limits)
			}
		}
		select {
		case turnDone <- fmt.Errorf("codex app-server exited: %s", adapter.Truncate(stderr.String(), 1000)):
		default:
		}
	}()

	if _, err := cn.call(ctx, "initialize", map[string]any{"clientInfo": map[string]any{"name": "crew", "title": "crew multi-agent runner", "version": "0.2"}}); err != nil {
		return res, adapter.Fail(adapter.Classify(err.Error()+stderr.String()), "codex initialize: %v", err)
	}
	_ = cn.send(map[string]any{"method": "initialized"})

	// Every turn states its own sandbox, model and instructions: a resumed
	// developer thread must be read-only during an inbox turn, and the
	// operator's Codex defaults (model, effort) must not leak into crew runs.
	threadParams := map[string]any{"cwd": req.Workdir, "approvalPolicy": "on-request", "sandbox": sandbox,
		"developerInstructions": req.SystemPrompt}
	if req.Agent.Model != "" {
		threadParams["model"] = req.Agent.Model
	}
	var threadID string
	if req.NativeSession != "" && !strings.HasPrefix(req.NativeSession, "managed:") {
		resume := map[string]any{"threadId": req.NativeSession, "excludeTurns": true}
		for k, v := range threadParams {
			resume[k] = v
		}
		if _, err := cn.call(ctx, "thread/resume", resume); err != nil {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			// crew starts a new thread with a recap of the old one.
			return res, adapter.Fail("session_lost", "codex could not resume thread %s: %v", req.NativeSession, err)
		}
		threadID = req.NativeSession
	}
	if threadID == "" {
		r, err := cn.call(ctx, "thread/start", threadParams)
		if err != nil {
			return res, adapter.Fail(adapter.Classify(err.Error()), "codex thread/start: %v", err)
		}
		var tr struct {
			Thread struct {
				ID string `json:"id"`
			} `json:"thread"`
		}
		_ = json.Unmarshal(r, &tr)
		threadID = tr.Thread.ID
	}
	res.NativeSession = threadID
	turnParams := map[string]any{"threadId": threadID, "input": []map[string]any{{"type": "text", "text": req.Prompt}},
		"cwd": req.Workdir, "approvalPolicy": "on-request"}
	if req.Agent.Model != "" {
		turnParams["model"] = req.Agent.Model
	}
	if req.Agent.Effort != "" {
		turnParams["effort"] = req.Agent.Effort
	}
	r, err := cn.call(ctx, "turn/start", turnParams)
	if err != nil {
		return res, adapter.Fail(adapter.Classify(err.Error()), "codex turn/start: %v", err)
	}
	var ts struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	_ = json.Unmarshal(r, &ts)
	turnID.Store(ts.Turn.ID)

	select {
	case err := <-turnDone:
		textMu.Lock()
		res.FinalText = strings.Join(texts, "\n")
		textMu.Unlock()
		if err == nil && req.Purpose == "owner" && !h.BridgeUsed() {
			err = adapter.Fail("incompatible", "codex never started the crew MCP server, so the agent had no crew tools")
		}
		return res, err
	case <-ctx.Done():
		if id, ok := turnID.Load().(string); ok && id != "" {
			ictx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_, _ = cn.call(ictx, "turn/interrupt", map[string]any{"threadId": threadID, "turnId": id})
			cancel()
		}
		return res, ctx.Err()
	}
}

// rateLimits keeps when the account's exhausted rate-limit window resets,
// from Codex's newest rate-limit report.
type rateLimits struct{ reset time.Time }

type rateWindow struct {
	UsedPercent float64 `json:"usedPercent"`
	ResetsAt    int64   `json:"resetsAt"`
}

func (c *Codex) handleNotification(req adapter.TurnRequest, m rpcMsg, done chan error, texts *[]string, mu *sync.Mutex, res *adapter.TurnResult, lim *rateLimits) {
	h := req.Host
	switch m.Method {
	case "account/rateLimits/updated":
		var p struct {
			RateLimits struct {
				Primary   *rateWindow `json:"primary"`
				Secondary *rateWindow `json:"secondary"`
			} `json:"rateLimits"`
		}
		_ = json.Unmarshal(m.Params, &p)
		lim.reset = time.Time{}
		for _, w := range []*rateWindow{p.RateLimits.Primary, p.RateLimits.Secondary} {
			if w != nil && w.UsedPercent >= 100 && w.ResetsAt > 0 {
				if t := adapter.EpochTime(w.ResetsAt); t.After(lim.reset) {
					lim.reset = t
				}
			}
		}
	case "item/started", "item/completed":
		var p struct {
			Item map[string]any `json:"item"`
		}
		_ = json.Unmarshal(m.Params, &p)
		typ, _ := p.Item["type"].(string)
		id, _ := p.Item["id"].(string)
		switch typ {
		case "agentMessage":
			if m.Method == "item/completed" {
				if t, _ := p.Item["text"].(string); strings.TrimSpace(t) != "" {
					mu.Lock()
					*texts = append(*texts, t)
					mu.Unlock()
					h.Emit(adapter.Event{Kind: adapter.EvText, Text: t})
				}
			}
		case "commandExecution", "fileChange", "mcpToolCall", "webSearch":
			name := typ
			input := ""
			if cmd, ok := p.Item["command"]; ok {
				input = fmt.Sprint(cmd)
			}
			if tool, ok := p.Item["tool"].(string); ok {
				name = "mcp:" + tool
				b, _ := json.Marshal(p.Item["arguments"])
				input = string(b)
			}
			if ch, ok := p.Item["changes"]; ok {
				b, _ := json.Marshal(ch)
				input = string(b)
			}
			if m.Method == "item/started" {
				h.Emit(adapter.Event{Kind: adapter.EvToolCall, Tool: &model.TurnToolPayload{Name: name, Input: adapter.Truncate(input, 4000), CallID: id}})
			} else {
				out := ""
				if o, ok := p.Item["aggregatedOutput"].(string); ok {
					out = o
				}
				status, _ := p.Item["status"].(string)
				h.Emit(adapter.Event{Kind: adapter.EvToolDone, Tool: &model.TurnToolPayload{Name: name, Output: adapter.Truncate(h.Redact(out), 4000), Status: status, CallID: id}})
			}
		}
	case "thread/tokenUsage/updated":
		var p struct {
			TokenUsage struct {
				Total struct {
					Input  int64 `json:"inputTokens"`
					Output int64 `json:"outputTokens"`
				} `json:"total"`
				Last struct {
					Input  int64 `json:"inputTokens"`
					Output int64 `json:"outputTokens"`
				} `json:"last"`
			} `json:"tokenUsage"`
		}
		_ = json.Unmarshal(m.Params, &p)
		res.InputTokens += p.TokenUsage.Last.Input
		res.OutputTokens += p.TokenUsage.Last.Output
		h.Emit(adapter.Event{Kind: adapter.EvUsage, Meta: map[string]any{"input_tokens": p.TokenUsage.Total.Input, "output_tokens": p.TokenUsage.Total.Output}})
	case "turn/completed":
		var p struct {
			Turn struct {
				Status string `json:"status"`
				Error  *struct {
					Message string          `json:"message"`
					Info    json.RawMessage `json:"codexErrorInfo"`
				} `json:"error"`
			} `json:"turn"`
		}
		_ = json.Unmarshal(m.Params, &p)
		var err error
		switch p.Turn.Status {
		case "completed", "":
		case "interrupted":
			err = adapter.Fail("cancelled", "codex turn interrupted")
		default:
			msg := p.Turn.Status
			kind := adapter.Classify(msg)
			if e := p.Turn.Error; e != nil {
				msg = e.Message
				kind = adapter.Classify(msg)
				if strings.Contains(strings.ToLower(string(e.Info)), "usagelimit") {
					kind = "quota"
				}
			}
			if kind == "quota" {
				err = adapter.FailLimit(lim.reset, "codex turn %s: %s", p.Turn.Status, h.Redact(msg))
			} else {
				err = adapter.Fail(kind, "codex turn %s: %s", p.Turn.Status, h.Redact(msg))
			}
		}
		select {
		case done <- err:
		default:
		}
	case "mcpServer/startupStatus/updated":
		var p struct {
			Name   string `json:"name"`
			Status string `json:"status"`
			Error  string `json:"error"`
		}
		_ = json.Unmarshal(m.Params, &p)
		if p.Name == "crew" && (p.Status == "failed" || p.Status == "cancelled") {
			select {
			case done <- adapter.Fail("incompatible", "the crew MCP server failed to start inside codex: %s", h.Redact(p.Error)):
			default:
			}
		}
	case "error":
		var p struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
			WillRetry bool `json:"willRetry"`
		}
		_ = json.Unmarshal(m.Params, &p)
		if !p.WillRetry && p.Error.Message != "" {
			h.Emit(adapter.Event{Kind: adapter.EvStatus, Text: "codex error: " + h.Redact(p.Error.Message)})
		}
	}
}

// handleRequest answers approval requests from the app server using crew
// policy (and the human, when policy requires a decision).
func (c *Codex) handleRequest(ctx context.Context, req adapter.TurnRequest, cn *conn, m rpcMsg) {
	var p map[string]any
	_ = json.Unmarshal(m.Params, &p)
	decision := "decline"
	switch m.Method {
	case "item/commandExecution/requestApproval", "execCommandApproval":
		detail := fmt.Sprint(p["command"])
		if r, ok := p["reason"].(string); ok && r != "" {
			detail += " — " + r
		}
		// Commands inside the Codex sandbox never reach here; this is an
		// escalation request, which needs a human decision.
		ok, _ := req.Host.DecideNative(ctx, "CodexSandboxEscalation", nil, detail, m.Params)
		if ok {
			decision = "accept"
		}
	case "item/fileChange/requestApproval", "applyPatchApproval":
		// v2 requests carry the extra root to make writable; legacy ones
		// list the changed files.
		var paths []string
		if g, ok := p["grantRoot"].(string); ok && g != "" {
			paths = append(paths, g)
		}
		for _, key := range []string{"fileChanges", "changes"} {
			if ch, ok := p[key].(map[string]any); ok {
				for k := range ch {
					paths = append(paths, k)
				}
			}
		}
		detail := "file change outside the sandbox"
		if r, ok := p["reason"].(string); ok && r != "" {
			detail += " — " + r
		}
		ok, _ := req.Host.DecideNative(ctx, "Edit", paths, detail, m.Params)
		if ok {
			decision = "accept"
		}
	case "item/permissions/requestApproval":
		// Requests for extra filesystem or network access go to the human;
		// nothing is granted unless approved, and then only for this turn.
		perms, _ := json.Marshal(p["permissions"])
		detail := "additional permissions: " + string(perms)
		if r, ok := p["reason"].(string); ok && r != "" {
			detail += " — " + r
		}
		granted := map[string]any{}
		if ok, _ := req.Host.DecideNative(ctx, "CodexPermissionEscalation", nil, detail, m.Params); ok {
			if g, ok := p["permissions"].(map[string]any); ok {
				granted = g
			}
		}
		_ = cn.send(map[string]any{"id": m.ID, "result": map[string]any{"permissions": granted, "scope": "turn"}})
		return
	case "mcpServer/elicitation/request":
		// Codex asks before MCP tool calls as an elicitation. crew's own
		// server is pre-approved via default_tools_approval_mode; accept any
		// remaining request from it, and decline every other server.
		action := "decline"
		if name, _ := p["serverName"].(string); name == "crew" {
			action = "accept"
		}
		_ = cn.send(map[string]any{"id": m.ID, "result": map[string]any{"action": action, "content": map[string]any{}}})
		return
	default:
		_ = cn.send(map[string]any{"id": m.ID, "error": map[string]any{"code": -32601, "message": "unsupported request " + m.Method}})
		return
	}
	if m.Method == "execCommandApproval" || m.Method == "applyPatchApproval" {
		// Legacy v1 requests use ReviewDecision values.
		legacy := "denied"
		if decision == "accept" {
			legacy = "approved"
		}
		_ = cn.send(map[string]any{"id": m.ID, "result": map[string]any{"decision": legacy}})
		return
	}
	_ = cn.send(map[string]any{"id": m.ID, "result": map[string]any{"decision": decision}})
}

type limitWriter struct {
	w *strings.Builder
	n int
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if room := l.n - l.w.Len(); room > 0 {
		if len(p) > room {
			l.w.Write(p[:room])
		} else {
			l.w.Write(p)
		}
	}
	return len(p), nil
}
