package runner

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"crew/internal/config"
	"crew/internal/model"
)

// scriptedModel decides the next tool call from the conversation, the way a
// tool-capable model would, so the real managed loop can be exercised.
type scriptedModel struct {
	mu        sync.Mutex
	requests  int
	malformed bool
}

type call struct {
	name string
	args map[string]any
}

func (s *scriptedModel) next(system string, msgs []map[string]any) (string, *call) {
	s.mu.Lock()
	s.requests++
	s.mu.Unlock()
	lastUser := 0
	for i, m := range msgs {
		if m["role"] == "user" {
			lastUser = i
		}
	}
	prompt, _ := msgs[lastUser]["content"].(string)
	steps := 0
	for _, m := range msgs[lastUser+1:] {
		if m["role"] == "tool" {
			steps++
		}
	}
	if strings.Contains(prompt, "process new messages") {
		return "Inbox processed.", nil
	}
	if s.malformed {
		return "", &call{name: "write_file", args: nil}
	}
	switch {
	case strings.Contains(system, ", the supervisor on a crew") && strings.Contains(prompt, "] Check: "):
		if steps == 0 {
			return "", &call{"accept_work", map[string]any{"summary": "NOTES.md is there."}}
		}
	case strings.Contains(system, ", the supervisor on a crew"):
		switch steps {
		case 0:
			return "Looking at the repository.", &call{"list_files", map[string]any{"max": 20}}
		case 1:
			return "", &call{"submit_plan", map[string]any{"summary": "Add NOTES.md", "plan": "Create NOTES.md with the goal.", "acceptance_criteria": []string{"NOTES.md exists"}}}
		}
	case strings.Contains(system, ", the worker on a crew"):
		switch steps {
		case 0:
			return "", &call{"write_file", map[string]any{"path": "NOTES.md", "content": "notes from a local model\n"}}
		case 1:
			return "", &call{"run_check", map[string]any{"command": "test -f NOTES.md"}}
		case 2:
			return "", &call{"submit_for_review", map[string]any{"summary": "NOTES.md added"}}
		}
	case strings.Contains(system, ", the reviewer on a crew"):
		switch steps {
		case 0:
			return "", &call{"run_check", map[string]any{"command": "test -f NOTES.md"}}
		case 1:
			return "", &call{"submit_review", map[string]any{"verdict": "approve", "summary": "Criteria met."}}
		}
	}
	return "Done.", nil
}

func decodeChat(r *http.Request) (string, []map[string]any) {
	var body struct {
		Messages []map[string]any `json:"messages"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	system := ""
	if len(body.Messages) > 0 && body.Messages[0]["role"] == "system" {
		system, _ = body.Messages[0]["content"].(string)
		body.Messages = body.Messages[1:]
	}
	return system, body.Messages
}

// fakeOllama speaks the Ollama /api/chat streaming protocol.
func fakeOllama(t *testing.T, s *scriptedModel) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/version":
			fmt.Fprint(w, `{"version":"0.9.0-test"}`)
		case "/api/tags":
			fmt.Fprint(w, `{"models":[{"name":"qwen-test:latest","model":"qwen-test:latest","digest":"sha256abcdef0123456789"}]}`)
		case "/api/show":
			fmt.Fprint(w, `{"capabilities":["completion","tools"],"model_info":{"qwen.context_length":32768}}`)
		case "/api/chat":
			system, msgs := decodeChat(r)
			text, c := s.next(system, msgs)
			enc := json.NewEncoder(w)
			if text != "" {
				enc.Encode(map[string]any{"message": map[string]any{"role": "assistant", "content": text}, "done": false})
			}
			if c != nil {
				args := any(c.args)
				if c.args == nil {
					args = "{not json"
				}
				enc.Encode(map[string]any{"message": map[string]any{"role": "assistant", "content": "", "tool_calls": []any{
					map[string]any{"function": map[string]any{"name": c.name, "arguments": args}}}}, "done": false})
			}
			enc.Encode(map[string]any{"message": map[string]any{"role": "assistant", "content": ""}, "done": true, "done_reason": "stop",
				"prompt_eval_count": 100, "eval_count": 20, "load_duration": 1000000, "total_duration": 5000000})
		default:
			http.NotFound(w, r)
		}
	}))
}

// fakeXAI speaks the OpenAI-compatible SSE protocol with tool arguments
// split across chunks.
func fakeXAI(t *testing.T, s *scriptedModel) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer xai-test-key-0123456789abcdef" {
			w.WriteHeader(401)
			fmt.Fprint(w, `{"error":"bad key"}`)
			return
		}
		if r.URL.Path == "/models" {
			fmt.Fprint(w, `{"data":[{"id":"grok-test"}]}`)
			return
		}
		system, msgs := decodeChat(r)
		text, c := s.next(system, msgs)
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(v any) {
			b, _ := json.Marshal(v)
			fmt.Fprintf(w, "data: %s\n\n", b)
		}
		if text != "" {
			send(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": text}}}})
		}
		finish := "stop"
		if c != nil {
			finish = "tool_calls"
			b, _ := json.Marshal(c.args)
			args := string(b)
			half := len(args) / 2
			send(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": []any{
				map[string]any{"index": 0, "id": "call_x", "type": "function", "function": map[string]any{"name": c.name, "arguments": args[:half]}}}}}}})
			send(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": []any{
				map[string]any{"index": 0, "function": map[string]any{"arguments": args[half:]}}}}}}})
		}
		send(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{}, "finish_reason": finish}}})
		send(map[string]any{"choices": []any{}, "usage": map[string]any{"prompt_tokens": 120, "completion_tokens": 30}})
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
}

func TestFullyLocalOllamaRun(t *testing.T) {
	s := &scriptedModel{}
	srv := fakeOllama(t, s)
	defer srv.Close()
	t.Setenv("CREW_ALLOW_LOCAL_EXEC", "1")
	y := fmt.Sprintf(`schema_version: 1
data_policy: local_only
agents:
  planner: {backend: ollama, model: qwen-test, endpoint: %q}
  developer: {backend: ollama, model: qwen-test, endpoint: %q}
  reviewer: {backend: ollama, model: qwen-test, endpoint: %q}
workflow: {approve_plan: false}
execution: {mode: local, network: none}
`, srv.URL, srv.URL, srv.URL)
	team, err := config.Parse([]byte(y), "local")
	if err != nil {
		t.Fatal(err)
	}
	h := start(t, team, "Add NOTES.md")
	h.waitFor("local run completion", 60*time.Second, func() bool { return h.status() == model.RunCompleted })
	run, _ := h.st.GetRun(h.run.ID)
	if b, err := os.ReadFile(filepath.Join(run.WorktreePath, "NOTES.md")); err != nil || !strings.Contains(string(b), "local model") {
		t.Fatalf("NOTES.md: %v %q", err, b)
	}
	if run.CostKnown || run.InputTokens == 0 {
		t.Fatalf("Ollama reports tokens but no cost: %+v", run)
	}
}

func TestGrokPlannerOllamaDeveloper(t *testing.T) {
	s := &scriptedModel{}
	ol := fakeOllama(t, s)
	defer ol.Close()
	xa := fakeXAI(t, s)
	defer xa.Close()
	t.Setenv("XAI_TEST_KEY", "xai-test-key-0123456789abcdef")
	y := fmt.Sprintf(`schema_version: 1
data_policy: mixed
agents:
  planner: {backend: grok, model: grok-test, endpoint: %q, api_key_env: XAI_TEST_KEY}
  developer: {backend: ollama, model: qwen-test, endpoint: %q}
  reviewer: {backend: ollama, model: qwen-test, endpoint: %q}
workflow: {approve_plan: false}
execution: {mode: local}
`, xa.URL, ol.URL, ol.URL)
	team, err := config.Parse([]byte(y), "mixed")
	if err != nil {
		t.Fatal(err)
	}
	h := start(t, team, "Add NOTES.md")
	h.waitFor("mixed run completion", 60*time.Second, func() bool { return h.status() == model.RunCompleted })
	// The same recorded protocol: plan, handoff message, candidate, review.
	msgs, _ := h.st.ListRunMessages(h.run.ID)
	handoff := false
	for _, m := range msgs {
		if m.Type == model.MsgHandoff && m.Sender == "planner" && m.Recipient == "developer" {
			handoff = true
		}
	}
	if !handoff {
		t.Fatal("cross-provider handoff was not recorded")
	}
	// The API key never reaches persisted records.
	evs, _ := h.st.EventsAfter(h.run.ID, 0, "", 5000)
	for _, e := range evs {
		if strings.Contains(string(e.Payload)+e.Summary, "xai-test-key") {
			t.Fatal("API key leaked into the event log")
		}
	}
}

func TestMalformedToolCallsBlockTask(t *testing.T) {
	s := &scriptedModel{malformed: true}
	srv := fakeOllama(t, s)
	defer srv.Close()
	y := fmt.Sprintf(`schema_version: 1
agents:
  planner: {backend: ollama, model: qwen-test, endpoint: %q}
  developer: {backend: mock}
  reviewer: {backend: mock}
execution: {mode: local}
`, srv.URL)
	team, err := config.Parse([]byte(y), "bad")
	if err != nil {
		t.Fatal(err)
	}
	h := start(t, team, "anything")
	h.waitFor("blocked task", 30*time.Second, func() bool {
		tasks, _ := h.st.ListTasks(h.run.ID)
		return tasks[0].State == model.TaskBlocked && strings.Contains(tasks[0].StateReason, "malformed_tool_calls")
	})
	if s.requests > 10 {
		t.Fatalf("repair attempts must be bounded, got %d requests", s.requests)
	}
}

func TestMissingModelIsActionable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
		fmt.Fprint(w, `{"error":"model 'nope' not found, try pulling it first"}`)
	}))
	defer srv.Close()
	y := fmt.Sprintf("schema_version: 1\nagents:\n  planner: {backend: ollama, model: nope, endpoint: %q}\n  developer: {backend: mock}\n  reviewer: {backend: mock}\nexecution: {mode: local}\n", srv.URL)
	team, _ := config.Parse([]byte(y), "x")
	h := start(t, team, "anything")
	h.waitFor("blocked on missing model", 30*time.Second, func() bool {
		tasks, _ := h.st.ListTasks(h.run.ID)
		return tasks[0].State == model.TaskBlocked && strings.HasPrefix(tasks[0].StateReason, "model_unavailable")
	})
	// The task is preserved and recoverable by retry.
	if err := h.r.C.RetryTask("1", "human"); err != nil {
		t.Fatal(err)
	}
}
