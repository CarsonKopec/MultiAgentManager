package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"crew/internal/coord"
	"crew/internal/docref"
	"crew/internal/model"
	"crew/internal/rpc"
	"crew/internal/tools"
)

const replayLimit = 5000

var subsMu sync.Mutex
var subs = map[*rpc.Session]func(){}

// Authenticate maps a token to a session kind. Agent tokens are scoped to
// one run, one agent and one turn.
func (r *Runner) Authenticate(token string) (string, error) {
	if rpc.TokenEqual(token, r.clientToken) {
		return "client", nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if at, ok := r.tokens[token]; ok {
		at.bridged.Store(true)
		return "agent", nil
	}
	return "", errors.New("unauthorized")
}

// Closed releases a session's subscriptions.
func (r *Runner) Closed(s *rpc.Session) {
	subsMu.Lock()
	stop := subs[s]
	delete(subs, s)
	subsMu.Unlock()
	if stop != nil {
		stop()
	}
}

func (r *Runner) agentTurn(token string) (*activeTurn, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	at, ok := r.tokens[token]
	if !ok {
		return nil, errors.New("the agent's turn has ended; its credential is no longer valid")
	}
	return at, nil
}

// Serve dispatches an authenticated request.
func (r *Runner) Serve(ctx context.Context, s *rpc.Session, method string, params json.RawMessage) (any, error) {
	if s.Kind == "agent" {
		return r.serveAgent(ctx, s, method, params)
	}
	var p struct {
		Cursor     int64   `json:"cursor"`
		TaskID     string  `json:"task_id"`
		Limit      int     `json:"limit"`
		ID         string  `json:"id"`
		Offset     int     `json:"offset"`
		To         string  `json:"to"`
		Text       string  `json:"text"`
		Key        string  `json:"key"`
		QuestionID string  `json:"question_id"`
		ApprovalID string  `json:"approval_id"`
		Approve    bool    `json:"approve"`
		Note       string  `json:"note"`
		Edited     string  `json:"edited"`
		Agent      string  `json:"agent"`
		Turns      int     `json:"turns"`
		Minutes    int     `json:"minutes"`
		Revisions  int     `json:"revisions"`
		CostUSD    float64 `json:"cost_usd"`
		// Documents are files the operator referenced with @path.
		Documents []docref.Doc `json:"documents"`
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, fmt.Errorf("invalid params: %w", err)
		}
	}
	const actor = model.HumanName
	switch method {
	case "snapshot":
		return r.C.Snapshot()
	case "subscribe":
		return nil, r.subscribe(s, p.Cursor)
	case "timeline":
		if p.Limit <= 0 || p.Limit > 2000 {
			p.Limit = 600
		}
		return r.St.TaskTimeline(r.RunID, p.TaskID, p.Limit)
	case "events":
		if p.Limit <= 0 || p.Limit > 2000 {
			p.Limit = 500
		}
		return r.St.EventsAfter(r.RunID, p.Cursor, p.TaskID, p.Limit)
	case "diff":
		return r.C.Diff(ctx, p.TaskID)
	case "artifact":
		text, size, err := r.C.ReadArtifact(p.ID, p.Offset, p.Limit)
		if err != nil {
			return nil, err
		}
		return map[string]any{"text": r.Red.String(text), "size": size, "offset": p.Offset}, nil
	case "create_task":
		return r.C.CreateTask(p.Text, actor, p.Documents...)
	case "message":
		return r.C.HumanMessage(p.To, p.TaskID, p.Text, p.Key, p.Documents...)
	case "reply":
		return r.C.Reply(actor, p.QuestionID, p.Text, p.Key)
	case "decide":
		return nil, r.C.DecideApproval(p.ApprovalID, p.Approve, p.Note, p.Edited, actor)
	case "pause":
		return nil, r.C.Pause(actor)
	case "resume":
		return nil, r.C.Resume(actor)
	case "cancel":
		err := r.C.RequestCancel(actor)
		r.wake()
		return nil, err
	case "retry":
		return nil, r.C.RetryTask(p.TaskID, actor)
	case "reassign":
		return nil, r.C.Reassign(p.TaskID, p.Agent, actor)
	case "extend":
		err := r.C.ExtendLimits(p.Turns, p.Minutes, p.Revisions, p.CostUSD, actor)
		r.wake()
		return nil, err
	case "apply":
		st, err := r.C.ApplyToRepo(ctx, actor)
		if err != nil {
			return nil, errors.New(coord.ApplyMessage(st, err))
		}
		return st, nil
	case "end_session":
		err := r.C.EndSession(actor)
		r.wake()
		return nil, err
	case "publish":
		msg, err := r.C.PublishSession(actor)
		r.wake()
		if err != nil {
			return nil, err
		}
		return map[string]any{"message": msg}, nil
	case "active":
		return r.activeInfo(), nil
	case "config":
		return r.Cfg.Effective(), nil
	case "export":
		e, err := coord.BuildExport(&r.St.Q, r.RunID)
		if err != nil {
			return nil, err
		}
		b, _ := json.Marshal(e)
		return json.RawMessage(r.Red.Bytes(b)), nil
	}
	return nil, fmt.Errorf("unknown method %q", method)
}

func (r *Runner) serveAgent(ctx context.Context, s *rpc.Session, method string, params json.RawMessage) (any, error) {
	at, err := r.agentTurn(s.Token)
	if err != nil {
		return nil, err
	}
	switch method {
	case "tools/list":
		defs := r.C.ToolsFor(ctx, at.ts.Agent, !at.caller.Native)
		out := make([]map[string]any, 0, len(defs))
		for _, d := range defs {
			out = append(out, map[string]any{"name": d.Name, "description": d.Description, "inputSchema": d.Schema})
		}
		if at.backend == "claude-code" {
			d := tools.PermissionPromptTool
			out = append(out, map[string]any{"name": d.Name, "description": d.Description, "inputSchema": d.Schema})
		}
		return out, nil
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		tctx, cancel := context.WithCancel(ctx)
		defer cancel()
		go func() {
			// Tie the call to the turn's lifetime.
			select {
			case <-tctx.Done():
			case <-at.done:
				cancel()
			}
		}()
		res := r.C.CallTool(tctx, at.caller, p.Name, p.Arguments)
		return res, nil
	case "policy/decide":
		// Native tool decisions requested by a backend hook (Antigravity PreToolUse).
		var p struct {
			Tool string          `json:"tool"`
			Args json.RawMessage `json:"args"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		d := r.C.DecideAntigravity(ctx, at.caller, p.Tool, p.Args)
		return map[string]any{"allow": d.Allow, "reason": d.Reason}, nil
	}
	return nil, fmt.Errorf("agents may only call tools/list, tools/call and policy/decide")
}

// subscribe replays events after the cursor and then streams live events.
// A cursor too far behind receives a reset so the client fetches a fresh
// snapshot.
func (r *Runner) subscribe(s *rpc.Session, cursor int64) error {
	sub := r.Bus.Subscribe(4096)
	last, _ := r.St.LastEventSeq(r.RunID)
	if cursor < 0 || last-cursor > replayLimit {
		_ = s.Send(&rpc.Response{Reset: true})
		cursor = last
	}
	sent := cursor
	for sent < last {
		evs, err := r.St.EventsAfter(r.RunID, sent, "", 1000)
		if err != nil || len(evs) == 0 {
			break
		}
		for _, e := range evs {
			if err := s.Send(&rpc.Response{Event: e}); err != nil {
				sub.Close()
				return err
			}
			sent = e.Seq
		}
	}
	done := make(chan struct{})
	subsMu.Lock()
	if prev := subs[s]; prev != nil {
		prev()
	}
	var once sync.Once
	subs[s] = func() { once.Do(func() { close(done); sub.Close() }) }
	subsMu.Unlock()
	go func() {
		for {
			select {
			case <-done:
				return
			case e, ok := <-sub.C:
				if !ok {
					// Dropped for being slow: tell the client to resync.
					_ = s.Send(&rpc.Response{Reset: true})
					return
				}
				if e.Seq <= sent {
					continue
				}
				if err := s.Send(&rpc.Response{Event: e}); err != nil {
					return
				}
				sent = e.Seq
			}
		}
	}()
	return nil
}

// ActiveInfo describes running turns and operations for the pause view.
type ActiveInfo struct {
	Turns      []map[string]any `json:"turns"`
	Operations int              `json:"operations"`
}

func (r *Runner) activeInfo() ActiveInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	var info ActiveInfo
	for _, at := range r.active {
		info.Turns = append(info.Turns, map[string]any{"turn_id": at.ts.Turn.ID, "agent": at.ts.Agent.Name, "backend": at.backend,
			"task_id": at.ts.Turn.TaskID, "purpose": at.ts.Purpose, "pid": at.pid, "started": at.started})
	}
	info.Operations = r.C.ActiveOperations()
	return info
}
