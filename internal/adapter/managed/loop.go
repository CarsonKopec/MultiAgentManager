// Package managed implements the runner-managed agent loop used by
// function-calling backends (Grok through the xAI API, and Ollama).
package managed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"crew/internal/adapter"
	"crew/internal/model"
	"crew/internal/tools"
	"crew/internal/workspace"
)

// Message is a provider-neutral chat message.
type Message struct {
	Role       string     `json:"role"` // system | user | assistant | tool
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Name       string     `json:"name,omitempty"`
}

// ToolCall is a complete (fully assembled) function call.
type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"` // raw JSON text
}

// Conversation is the persisted checkpoint of an agent's managed session.
type Conversation struct {
	Version  int       `json:"version"`
	Messages []Message `json:"messages"`
}

// ChatRequest is one model request.
type ChatRequest struct {
	Model         string
	System        string
	Messages      []Message
	Tools         []tools.Def
	Options       map[string]any
	ContextTokens int
}

// ChatResponse is the assembled model response.
type ChatResponse struct {
	Text         string
	ToolCalls    []ToolCall
	FinishReason string
	InputTokens  int64
	OutputTokens int64
	Meta         map[string]any
}

// Provider sends chat requests to a model endpoint.
type Provider interface {
	Chat(ctx context.Context, req ChatRequest, onText func(string)) (ChatResponse, error)
	DefaultContext() int
}

const maxMalformed = 3

// RunLoop executes one turn of the managed agent loop: build context and
// authorized tool schemas, request the model, assemble streamed tool calls,
// validate, execute permitted operations through the coordinator, and return
// results until the agent stops or a limit is reached. Partial streamed
// arguments never execute: providers return only complete calls.
func RunLoop(ctx context.Context, req adapter.TurnRequest, p Provider) (adapter.TurnResult, error) {
	h := req.Host
	var res adapter.TurnResult
	conv := &Conversation{Version: 1}
	if data, err := h.LoadConversation(); err == nil && len(data) > 0 {
		if err := json.Unmarshal(data, conv); err != nil {
			conv = &Conversation{Version: 1}
		}
	}
	reconcile(ctx, req, conv)
	conv.Messages = append(conv.Messages, Message{Role: "user", Content: req.Prompt})
	save := func() {
		b, _ := json.Marshal(conv)
		_ = h.SaveConversation(b)
	}
	save()

	allowed := map[string]tools.Def{}
	for _, d := range req.Tools {
		allowed[d.Name] = d
	}
	ctxTokens := req.Agent.ContextSize
	if ctxTokens <= 0 {
		ctxTokens = p.DefaultContext()
	}
	// A negative MaxSteps (limits.max_steps_per_turn: unlimited) lets the
	// model call tools until it is done or the turn's time runs out.
	maxSteps := req.MaxSteps
	if maxSteps == 0 {
		maxSteps = 40
	}
	malformed := 0
	var final []string
	for step := 0; maxSteps < 0 || step < maxSteps; step++ {
		if err := ctx.Err(); err != nil {
			save()
			return res, err
		}
		msgs, err := fitContext(req.SystemPrompt, conv.Messages, req.Tools, ctxTokens)
		if err != nil {
			save()
			return res, err
		}
		resp, err := p.Chat(ctx, ChatRequest{Model: req.Agent.Model, System: req.SystemPrompt, Messages: msgs, Tools: req.Tools,
			Options: req.Agent.Options, ContextTokens: ctxTokens}, func(s string) {
			h.Emit(adapter.Event{Kind: adapter.EvText, Text: s, Meta: map[string]any{"delta": true}})
		})
		if err != nil {
			save()
			return res, err
		}
		res.InputTokens += resp.InputTokens
		res.OutputTokens += resp.OutputTokens
		if resp.InputTokens+resp.OutputTokens > 0 {
			h.Emit(adapter.Event{Kind: adapter.EvUsage, Meta: map[string]any{"input_tokens": resp.InputTokens, "output_tokens": resp.OutputTokens, "provider": resp.Meta}})
		}
		if strings.TrimSpace(resp.Text) != "" {
			final = append(final, resp.Text)
			h.Emit(adapter.Event{Kind: adapter.EvText, Text: resp.Text})
		}
		conv.Messages = append(conv.Messages, Message{Role: "assistant", Content: resp.Text, ToolCalls: resp.ToolCalls})
		save()
		if len(resp.ToolCalls) == 0 {
			res.FinalText = strings.Join(final, "\n")
			return res, nil
		}
		hadMalformed := false
		// Calls execute sequentially; mutating calls are never parallel.
		for _, call := range resp.ToolCalls {
			result, bad := execute(ctx, req, allowed, call)
			if bad {
				hadMalformed = true
			}
			conv.Messages = append(conv.Messages, Message{Role: "tool", ToolCallID: call.ID, Name: call.Name, Content: result})
			save()
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
		}
		if hadMalformed {
			malformed++
			if malformed >= maxMalformed {
				return res, adapter.Fail("malformed_tool_calls", "model produced invalid tool calls %d times in a row", malformed)
			}
		} else {
			malformed = 0
		}
	}
	res.FinalText = strings.Join(final, "\n") + fmt.Sprintf("\n[crew] step limit (%d) reached for this turn", maxSteps)
	h.Emit(adapter.Event{Kind: adapter.EvStatus, Text: fmt.Sprintf("step limit (%d) reached", maxSteps)})
	return res, nil
}

// execute validates and runs one complete tool call. It returns the
// model-facing result and whether the call was malformed.
func execute(ctx context.Context, req adapter.TurnRequest, allowed map[string]tools.Def, call ToolCall) (string, bool) {
	h := req.Host
	def, ok := allowed[call.Name]
	if !ok {
		msg := fmt.Sprintf("error: unknown or unauthorized tool %q. Available tools: %s", call.Name, names(allowed))
		h.Emit(adapter.Event{Kind: adapter.EvToolDone, Tool: &model.TurnToolPayload{Name: call.Name, Input: call.Arguments, Output: msg, Status: "rejected", CallID: call.ID}})
		return msg, true
	}
	raw := json.RawMessage(strings.TrimSpace(call.Arguments))
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	if !json.Valid(raw) {
		msg := "error: arguments are not valid JSON; resend the call with a JSON object matching the schema"
		h.Emit(adapter.Event{Kind: adapter.EvToolDone, Tool: &model.TurnToolPayload{Name: call.Name, Input: call.Arguments, Output: msg, Status: "rejected", CallID: call.ID}})
		return msg, true
	}
	if _, err := tools.Validate(def, raw); err != nil {
		msg := "error: " + err.Error() + "; fix the arguments and call again"
		h.Emit(adapter.Event{Kind: adapter.EvToolDone, Tool: &model.TurnToolPayload{Name: call.Name, Input: string(raw), Output: msg, Status: "rejected", CallID: call.ID}})
		return msg, true
	}
	opID := opID(req.TurnID, call)
	prev, err := h.BeginToolCall(opID, call.Name, raw)
	if err == nil && prev != nil && prev.Status != "started" {
		// Already executed (e.g. replayed after restart): never repeat.
		return prev.Result, false
	}
	h.Emit(adapter.Event{Kind: adapter.EvToolCall, Tool: &model.TurnToolPayload{Name: call.Name, Input: adapter.Truncate(string(raw), 4000), CallID: call.ID}})
	r := h.CallTool(ctx, call.Name, raw)
	status := "completed"
	if r.IsError {
		status = "failed"
	}
	text := h.Redact(r.Text)
	h.EndToolCall(opID, status, text)
	h.Emit(adapter.Event{Kind: adapter.EvToolDone, Tool: &model.TurnToolPayload{Name: call.Name, Output: adapter.Truncate(text, 4000), Status: status, CallID: call.ID}})
	if r.IsError {
		return "error: " + text, false
	}
	return text, false
}

func opID(turnID string, call ToolCall) string {
	h := sha256.Sum256([]byte(turnID + "\x00" + call.ID + "\x00" + call.Name + "\x00" + call.Arguments))
	return "op-" + hex.EncodeToString(h[:])[:24]
}

func names(m map[string]tools.Def) string {
	var n []string
	for k := range m {
		n = append(n, k)
	}
	return strings.Join(n, ", ")
}

// reconcile repairs a conversation whose previous turn stopped between a
// tool execution and recording its result. Completed mutations are detected
// from their effects and never repeated.
func reconcile(ctx context.Context, req adapter.TurnRequest, conv *Conversation) {
	h := req.Host
	unfinished := map[string]*model.ToolCall{}
	for _, tc := range h.UnfinishedToolCalls() {
		unfinished[tc.ID] = tc
	}
	answered := map[string]bool{}
	for _, m := range conv.Messages {
		if m.Role == "tool" {
			answered[m.ToolCallID] = true
		}
	}
	var fixed []Message
	for _, m := range conv.Messages {
		fixed = append(fixed, m)
		if m.Role != "assistant" || len(m.ToolCalls) == 0 {
			continue
		}
		for _, call := range m.ToolCalls {
			if answered[call.ID] {
				continue
			}
			var rec *model.ToolCall
			for id, tc := range unfinished {
				if tc.Name == call.Name && string(tc.Args) == strings.TrimSpace(call.Arguments) {
					rec = tc
					delete(unfinished, id)
					break
				}
			}
			text := "[crew] This call was interrupted by a runner restart before its result was recorded. Its effect is unknown: inspect the workspace before repeating it."
			if rec != nil {
				done, detail := effectPresent(ctx, req.Workdir, rec)
				if done {
					text = "[crew] Recovered after restart: this call had already taken effect (" + detail + "). It was not repeated."
					h.EndToolCall(rec.ID, "completed", text)
				} else {
					text += " " + detail
					h.EndToolCall(rec.ID, "uncertain", text)
				}
			}
			fixed = append(fixed, Message{Role: "tool", ToolCallID: call.ID, Name: call.Name, Content: text})
			answered[call.ID] = true
		}
	}
	// Tool results must directly follow their assistant message; orphan
	// results are dropped.
	conv.Messages = orderToolResults(fixed)
	for _, tc := range unfinished {
		h.EndToolCall(tc.ID, "uncertain", "interrupted; no matching conversation entry")
	}
}

// orderToolResults keeps each assistant message's tool results immediately
// after it, as chat APIs require.
func orderToolResults(msgs []Message) []Message {
	results := map[string]Message{}
	for _, m := range msgs {
		if m.Role == "tool" {
			if _, ok := results[m.ToolCallID]; !ok {
				results[m.ToolCallID] = m
			}
		}
	}
	var out []Message
	used := map[string]bool{}
	for _, m := range msgs {
		if m.Role == "tool" {
			continue
		}
		out = append(out, m)
		if m.Role == "assistant" {
			for _, c := range m.ToolCalls {
				if r, ok := results[c.ID]; ok && !used[c.ID] {
					out = append(out, r)
					used[c.ID] = true
				}
			}
		}
	}
	return out
}

// effectPresent inspects the workspace to decide whether an interrupted
// mutating call already took effect.
func effectPresent(ctx context.Context, workdir string, tc *model.ToolCall) (bool, string) {
	var args map[string]any
	_ = json.Unmarshal(tc.Args, &args)
	str := func(k string) string { s, _ := args[k].(string); return s }
	switch tc.Name {
	case "write_file":
		p, err := workspace.SafePath(workdir, str("path"))
		if err != nil {
			return false, err.Error()
		}
		b, err := os.ReadFile(p)
		if err == nil && string(b) == str("content") {
			return true, "file content matches"
		}
		return false, "file content does not match the requested content"
	case "edit_file":
		p, err := workspace.SafePath(workdir, str("path"))
		if err != nil {
			return false, err.Error()
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return false, err.Error()
		}
		s := string(b)
		if strings.Contains(s, str("new_string")) && !strings.Contains(s, str("old_string")) {
			return true, "replacement present"
		}
		return false, "replacement not present"
	case "apply_patch":
		f, err := os.CreateTemp("", "crew-reconcile-*.diff")
		if err != nil {
			return false, err.Error()
		}
		f.WriteString(str("patch"))
		f.Close()
		defer os.Remove(f.Name())
		cmd := exec.CommandContext(ctx, "git", "apply", "--check", "--reverse", f.Name())
		cmd.Dir = workdir
		if cmd.Run() == nil {
			return true, "patch already applied"
		}
		return false, "patch not applied"
	case "read_file", "list_files", "search_files", "git_status", "git_diff", "get_task", "get_inbox", "read_document":
		return false, "read-only call; safe to repeat"
	}
	return false, "the coordinator recorded no result"
}

// estimateTokens approximates token use (about 3.5 characters per token).
func estimateTokens(s string) int { return len(s)*2/7 + 4 }

// fitContext trims the conversation so the request, tool schemas and the
// expected output fit the model's context. Old tool results are truncated
// first, then the oldest exchanges are dropped. The current prompt is never
// dropped.
func fitContext(system string, msgs []Message, defs []tools.Def, ctxTokens int) ([]Message, error) {
	toolTokens := 0
	for _, d := range defs {
		toolTokens += estimateTokens(d.Name + d.Description + string(d.Schema))
	}
	reserve := 4096
	if ctxTokens < 16384 {
		reserve = ctxTokens / 4
	}
	budget := ctxTokens - toolTokens - reserve - estimateTokens(system)
	if budget < 512 {
		return nil, adapter.Fail("context_exhausted", "context of %d tokens cannot hold the tool definitions (%d) and output reserve (%d)", ctxTokens, toolTokens, reserve)
	}
	total := func(ms []Message) int {
		n := 0
		for _, m := range ms {
			n += estimateTokens(m.Content) + 8
			for _, c := range m.ToolCalls {
				n += estimateTokens(c.Name + c.Arguments)
			}
		}
		return n
	}
	out := append([]Message(nil), msgs...)
	if total(out) <= budget {
		return out, nil
	}
	// 1. Truncate older tool results (keep the most recent 4 intact).
	toolIdx := []int{}
	for i, m := range out {
		if m.Role == "tool" {
			toolIdx = append(toolIdx, i)
		}
	}
	for k := 0; k < len(toolIdx)-4 && total(out) > budget; k++ {
		i := toolIdx[k]
		if len(out[i].Content) > 300 {
			out[i].Content = out[i].Content[:300] + "\n[crew] older tool output truncated to fit the context"
		}
	}
	// 2. Drop the oldest complete exchanges, keeping the latest user prompt.
	lastUser := 0
	for i, m := range out {
		if m.Role == "user" {
			lastUser = i
		}
	}
	for total(out) > budget && lastUser > 0 {
		// Remove the first message and any tool results orphaned by it.
		drop := 1
		if out[0].Role == "assistant" {
			for drop < len(out) && out[drop].Role == "tool" {
				drop++
			}
		}
		out = out[drop:]
		lastUser -= drop
		for len(out) > 0 && out[0].Role == "tool" {
			out = out[1:]
			lastUser--
		}
	}
	if total(out) > budget {
		return nil, adapter.Fail("context_exhausted", "the current turn needs about %d tokens but only %d fit in the %d-token context", total(out), budget, ctxTokens)
	}
	return out, nil
}

// ErrNoTools is returned when a model cannot call tools.
var ErrNoTools = errors.New("model does not support tool calling")
