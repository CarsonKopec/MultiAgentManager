package managed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"crew/internal/adapter"
	"crew/internal/config"
	"crew/internal/model"
	"crew/internal/tools"
)

type fakeHost struct {
	mu       sync.Mutex
	calls    []string
	conv     []byte
	records  map[string]*model.ToolCall
	executed int
}

func newHost() *fakeHost { return &fakeHost{records: map[string]*model.ToolCall{}} }

func (h *fakeHost) CallTool(ctx context.Context, name string, args json.RawMessage) tools.Result {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.executed++
	h.calls = append(h.calls, name)
	return tools.OK("ok")
}
func (h *fakeHost) Bridge() adapter.BridgeInfo { return adapter.BridgeInfo{} }
func (h *fakeHost) DecideNative(context.Context, string, []string, string, json.RawMessage) (bool, string) {
	return false, ""
}
func (h *fakeHost) LoadConversation() ([]byte, error) { return h.conv, nil }
func (h *fakeHost) SaveConversation(b []byte) error   { h.conv = b; return nil }
func (h *fakeHost) BeginToolCall(id, name string, args json.RawMessage) (*model.ToolCall, error) {
	if r, ok := h.records[id]; ok {
		return r, nil
	}
	h.records[id] = &model.ToolCall{ID: id, Name: name, Args: args, Status: "started"}
	return nil, nil
}
func (h *fakeHost) EndToolCall(id, status, result string) {
	if r, ok := h.records[id]; ok {
		r.Status, r.Result = status, result
	}
}
func (h *fakeHost) UnfinishedToolCalls() []*model.ToolCall {
	var out []*model.ToolCall
	for _, r := range h.records {
		if r.Status == "started" {
			out = append(out, r)
		}
	}
	return out
}
func (h *fakeHost) Emit(adapter.Event)               {}
func (h *fakeHost) SetPID(int)                       {}
func (h *fakeHost) BridgeUsed() bool                 { return false }
func (h *fakeHost) Redact(s string) string           { return s }
func (h *fakeHost) AgentEnv(keep ...string) []string { return nil }

// Restart between a managed tool execution and recording its result: the
// mutation already happened, so it must be reconciled, not repeated.
func TestReconcileInterruptedMutation(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := newHost()
	args := `{"content":"hello","path":"a.txt"}`
	conv := Conversation{Version: 1, Messages: []Message{
		{Role: "user", Content: "write a.txt"},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "c1", Name: "write_file", Arguments: args}, {ID: "c2", Name: "write_file", Arguments: `{"content":"other","path":"b.txt"}`}}},
	}}
	h.conv, _ = json.Marshal(conv)
	h.records["op-1"] = &model.ToolCall{ID: "op-1", Name: "write_file", Args: json.RawMessage(args), Status: "started"}
	h.records["op-2"] = &model.ToolCall{ID: "op-2", Name: "write_file", Args: json.RawMessage(`{"content":"other","path":"b.txt"}`), Status: "started"}

	var c Conversation
	_ = json.Unmarshal(h.conv, &c)
	reconcile(context.Background(), adapter.TurnRequest{Workdir: dir, Host: h}, &c)
	if h.executed != 0 {
		t.Fatal("reconciliation must not execute tools")
	}
	if h.records["op-1"].Status != "completed" || h.records["op-2"].Status != "uncertain" {
		t.Fatalf("statuses: %s %s", h.records["op-1"].Status, h.records["op-2"].Status)
	}
	// Each tool call now has exactly one result, directly after its call.
	if len(c.Messages) != 4 || c.Messages[2].ToolCallID != "c1" || c.Messages[3].ToolCallID != "c2" {
		t.Fatalf("conversation not repaired: %+v", c.Messages)
	}
	if !strings.Contains(c.Messages[2].Content, "already taken effect") || !strings.Contains(c.Messages[3].Content, "unknown") {
		t.Fatalf("results: %q / %q", c.Messages[2].Content, c.Messages[3].Content)
	}
}

func TestContextBudget(t *testing.T) {
	defs := tools.For("develop", true)
	big := strings.Repeat("x", 40000)
	msgs := []Message{{Role: "user", Content: "old"}, {Role: "assistant", ToolCalls: []ToolCall{{ID: "1", Name: "read_file", Arguments: "{}"}}},
		{Role: "tool", ToolCallID: "1", Content: big}, {Role: "user", Content: "now"}}
	out, err := fitContext("sys", msgs, defs, 16000)
	if err != nil {
		t.Fatal(err)
	}
	if out[len(out)-1].Content != "now" {
		t.Fatal("the current prompt must be kept")
	}
	_, err = fitContext("sys", []Message{{Role: "user", Content: big + big + big}}, defs, 16000)
	var f *adapter.Failure
	if !errors.As(err, &f) || f.Kind != "context_exhausted" {
		t.Fatalf("expected context_exhausted, got %v", err)
	}
}

// Two agents sharing an endpoint obey the per-endpoint limit, keep separate
// conversations, and a queued request can be cancelled.
func TestOllamaEndpointConcurrency(t *testing.T) {
	var inflight, peak int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&inflight, 1)
		defer atomic.AddInt32(&inflight, -1)
		for {
			p := atomic.LoadInt32(&peak)
			if n <= p || atomic.CompareAndSwapInt32(&peak, p, n) {
				break
			}
		}
		time.Sleep(300 * time.Millisecond)
		fmt.Fprintln(w, `{"message":{"role":"assistant","content":"hi"},"done":true,"done_reason":"stop","prompt_eval_count":5,"eval_count":1}`)
	}))
	defer srv.Close()
	p := &ollamaProvider{endpoint: srv.URL, limit: 1}
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := p.Chat(context.Background(), ChatRequest{Model: "m", ContextTokens: 4096}, nil); err != nil {
				t.Error(err)
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	// A third request queues behind them and is cancelled while waiting.
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		_, err := p.Chat(ctx, ChatRequest{Model: "m", ContextTokens: 4096}, nil)
		errc <- err
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-errc:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("queued request: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("queued request was not cancellable")
	}
	wg.Wait()
	if peak != 1 {
		t.Fatalf("endpoint concurrency peaked at %d, limit is 1", peak)
	}
}

func TestOllamaProbe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/version":
			fmt.Fprint(w, `{"version":"0.9.0"}`)
		case "/api/tags":
			fmt.Fprint(w, `{"models":[{"name":"textonly:latest","digest":"abc123456789xyz"}]}`)
		case "/api/show":
			fmt.Fprint(w, `{"capabilities":["completion"]}`)
		}
	}))
	defer srv.Close()
	o := &Ollama{}
	pr := o.Probe(context.Background(), config.Agent{Backend: "ollama", Endpoint: srv.URL, Model: "textonly"}, false)
	if pr.OK || !strings.Contains(strings.Join(pr.Problems, " "), "tool-calling") {
		t.Fatalf("a model without tool capability must be unavailable: %+v", pr)
	}
	pr = o.Probe(context.Background(), config.Agent{Backend: "ollama", Endpoint: srv.URL, Model: "missing"}, false)
	if pr.OK || !strings.Contains(strings.Join(pr.Problems, " "), "ollama pull missing") {
		t.Fatalf("missing model must give an actionable status: %+v", pr)
	}
}
