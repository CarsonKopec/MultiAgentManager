package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"crew/internal/adapter"
	"crew/internal/model"
	"crew/internal/tools"
)

// host implements adapter.Host for one active turn.
type host struct {
	r  *Runner
	at *activeTurn
}

func (h *host) CallTool(ctx context.Context, name string, args json.RawMessage) tools.Result {
	return h.r.C.CallTool(ctx, h.at.caller, name, args)
}

func (h *host) Bridge() adapter.BridgeInfo {
	ep := h.r.srv.Endpoint
	return adapter.BridgeInfo{Command: h.r.Exe, Args: []string{"mcp-bridge"}, Env: map[string]string{
		"CREW_BRIDGE_NET": ep.Network, "CREW_BRIDGE_ADDR": ep.Address, "CREW_BRIDGE_TOKEN": h.at.token}}
}

func (h *host) DecideNative(ctx context.Context, tool string, paths []string, detail string, raw json.RawMessage) (bool, string) {
	d := h.r.C.DecideNative(ctx, h.at.caller, tool, paths, detail, raw)
	return d.Allow, d.Reason
}

func (h *host) LoadConversation() ([]byte, error) {
	return h.r.St.LoadConversation(h.r.RunID, h.at.ts.Agent.ID)
}

func (h *host) SaveConversation(data []byte) error {
	return h.r.St.SaveConversation(h.r.RunID, h.at.ts.Agent.ID, h.r.Red.Bytes(data))
}

func (h *host) BeginToolCall(id, name string, args json.RawMessage) (*model.ToolCall, error) {
	if prev, err := h.r.St.GetToolCall(id); err == nil {
		return prev, nil
	}
	tc := &model.ToolCall{ID: id, RunID: h.r.RunID, TurnID: h.at.ts.Turn.ID, AgentID: h.at.ts.Agent.ID, Name: name,
		Args: json.RawMessage(h.r.Red.Bytes(args)), Status: "started"}
	return nil, h.r.St.InsertToolCall(tc)
}

func (h *host) EndToolCall(id, status, result string) {
	_ = h.r.St.FinishToolCall(id, status, h.r.Red.String(result))
}

func (h *host) UnfinishedToolCalls() []*model.ToolCall {
	calls, _ := h.r.St.UnfinishedToolCalls(h.r.RunID, h.at.ts.Agent.ID)
	return calls
}

// Emit maps common adapter events into durable run events.
func (h *host) Emit(ev adapter.Event) {
	at := h.at
	switch ev.Kind {
	case adapter.EvText:
		if d, _ := ev.Meta["delta"].(bool); d {
			return // streamed fragments; the assembled text follows
		}
		if strings.TrimSpace(ev.Text) != "" {
			h.r.emitTurnText(at, ev.Text, false)
		}
	case adapter.EvToolCall, adapter.EvToolDone:
		if ev.Tool == nil {
			return
		}
		p := *ev.Tool
		p.Input = h.r.Red.String(p.Input)
		p.Output = h.r.Red.String(p.Output)
		verb := "→"
		summary := fmt.Sprintf("%s %s %s", at.ts.Agent.Name, verb, p.Name)
		if ev.Kind == adapter.EvToolDone {
			summary = fmt.Sprintf("%s ← %s (%s)", at.ts.Agent.Name, p.Name, p.Status)
		} else if p.Input != "" {
			summary += " " + firstLine(p.Input, 100)
		}
		h.r.C.LogEvent(model.EvTurnTool, at.ts.Turn.TaskID, at.ts.Agent.ID, at.ts.Agent.Name, summary, p)
	case adapter.EvStatus:
		if ev.Text != "" {
			h.r.C.LogEvent(model.EvLog, at.ts.Turn.TaskID, at.ts.Agent.ID, at.ts.Agent.Name, at.ts.Agent.Name+": "+ev.Text, ev.Meta)
		}
	}
}

func (h *host) SetPID(pid int) {
	h.r.mu.Lock()
	h.at.pid = pid
	h.r.mu.Unlock()
	_ = h.r.St.SetTurnPID(h.at.ts.Turn.ID, pid)
}

func (h *host) Redact(s string) string { return h.r.Red.String(s) }

func (h *host) BridgeUsed() bool { return h.at.bridged.Load() }

func (h *host) AgentEnv(keep ...string) []string {
	env := adapter.FilterEnv(keep...)
	// Long-running crew tools (checks, approvals) must not time out in the
	// MCP client.
	env = append(env, "MCP_TOOL_TIMEOUT=3600000", "MCP_TIMEOUT=60000", "CREW_RUN="+h.r.RunID, "CREW_AGENT="+h.at.ts.Agent.Name)
	return env
}
