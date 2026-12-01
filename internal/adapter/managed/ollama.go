package managed

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"crew/internal/adapter"
	"crew/internal/config"
	"crew/internal/tools"
)

func init() { adapter.Register(&Ollama{}) }

// Ollama runs local agents through the Ollama chat API with the managed loop.
type Ollama struct{}

func (o *Ollama) Name() string { return config.BackendOllama }

func (o *Ollama) Capabilities() adapter.Capabilities {
	return adapter.Capabilities{SessionResume: true, Usage: true, Cost: false, Streaming: true, ToolInterface: "function-calling", Location: "endpoint"}
}

var httpClient = &http.Client{Timeout: 0}

// endpoint concurrency limits, separate from agent concurrency.
var (
	semMu sync.Mutex
	sems  = map[string]chan struct{}{}
)

func endpointSem(endpoint string, n int) chan struct{} {
	semMu.Lock()
	defer semMu.Unlock()
	key := strings.TrimRight(endpoint, "/")
	s, ok := sems[key]
	if !ok || cap(s) != n {
		if n < 1 {
			n = 1
		}
		s = make(chan struct{}, n)
		sems[key] = s
	}
	return s
}

type ollamaProvider struct {
	endpoint string
	limit    int
	host     adapter.Host
}

func (p *ollamaProvider) DefaultContext() int { return 32768 }

type ollamaMsg struct {
	Role      string           `json:"role"`
	Content   string           `json:"content"`
	ToolCalls []ollamaToolCall `json:"tool_calls,omitempty"`
	ToolName  string           `json:"tool_name,omitempty"`
}

type ollamaToolCall struct {
	ID       string `json:"id,omitempty"`
	Function struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

func toolSchemas(defs []tools.Def) []map[string]any {
	var out []map[string]any
	for _, d := range defs {
		out = append(out, map[string]any{"type": "function", "function": map[string]any{"name": d.Name, "description": d.Description, "parameters": d.Schema}})
	}
	return out
}

func (p *ollamaProvider) Chat(ctx context.Context, req ChatRequest, onText func(string)) (ChatResponse, error) {
	var resp ChatResponse
	sem := endpointSem(p.endpoint, p.limit)
	queued := time.Now()
	select {
	case sem <- struct{}{}:
	default:
		if p.host != nil {
			p.host.Emit(adapter.Event{Kind: adapter.EvStatus, Text: "queued: waiting for the Ollama endpoint (concurrency limit)"})
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			return resp, ctx.Err()
		}
	}
	defer func() { <-sem }()
	wait := time.Since(queued)

	msgs := []ollamaMsg{{Role: "system", Content: req.System}}
	for _, m := range req.Messages {
		om := ollamaMsg{Role: m.Role, Content: m.Content}
		if m.Role == "tool" {
			om.ToolName = m.Name
		}
		for _, c := range m.ToolCalls {
			var tc ollamaToolCall
			tc.Function.Name = c.Name
			args := strings.TrimSpace(c.Arguments)
			if !json.Valid([]byte(args)) {
				args = "{}"
			}
			tc.Function.Arguments = json.RawMessage(args)
			om.ToolCalls = append(om.ToolCalls, tc)
		}
		msgs = append(msgs, om)
	}
	opts := map[string]any{"num_ctx": req.ContextTokens}
	for k, v := range req.Options {
		opts[k] = v
	}
	body, _ := json.Marshal(map[string]any{"model": req.Model, "messages": msgs, "tools": toolSchemas(req.Tools), "stream": true, "options": opts})
	hreq, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(p.endpoint, "/")+"/api/chat", bytes.NewReader(body))
	if err != nil {
		return resp, err
	}
	hreq.Header.Set("Content-Type", "application/json")
	start := time.Now()
	hr, err := httpClient.Do(hreq)
	if err != nil {
		if ctx.Err() != nil {
			return resp, ctx.Err()
		}
		return resp, adapter.Fail("network", "ollama endpoint %s: %v", p.endpoint, err)
	}
	defer hr.Body.Close()
	if hr.StatusCode != 200 {
		b, _ := io.ReadAll(io.LimitReader(hr.Body, 4096))
		msg := fmt.Sprintf("ollama %d: %s", hr.StatusCode, strings.TrimSpace(string(b)))
		kind := adapter.Classify(msg)
		if hr.StatusCode == 404 {
			kind = "model_unavailable"
		}
		return resp, adapter.Fail(kind, "%s", msg)
	}
	var text strings.Builder
	var first time.Duration
	sc := bufio.NewScanner(hr.Body)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	n := 0
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var chunk struct {
			Message         ollamaMsg `json:"message"`
			Done            bool      `json:"done"`
			DoneReason      string    `json:"done_reason"`
			Error           string    `json:"error"`
			PromptEvalCount int64     `json:"prompt_eval_count"`
			EvalCount       int64     `json:"eval_count"`
			LoadDuration    int64     `json:"load_duration"`
			TotalDuration   int64     `json:"total_duration"`
		}
		if err := json.Unmarshal(line, &chunk); err != nil {
			continue
		}
		if chunk.Error != "" {
			return resp, adapter.Fail(adapter.Classify(chunk.Error), "ollama: %s", chunk.Error)
		}
		if chunk.Message.Content != "" {
			if first == 0 {
				first = time.Since(start)
			}
			text.WriteString(chunk.Message.Content)
		}
		for _, tc := range chunk.Message.ToolCalls {
			n++
			id := tc.ID
			if id == "" {
				id = fmt.Sprintf("call_%d_%d", time.Now().UnixNano()%1e6, n)
			}
			args := string(tc.Function.Arguments)
			// Some models return arguments as a JSON string.
			var s string
			if json.Unmarshal(tc.Function.Arguments, &s) == nil {
				args = s
			}
			resp.ToolCalls = append(resp.ToolCalls, ToolCall{ID: id, Name: tc.Function.Name, Arguments: args})
		}
		if chunk.Done {
			resp.FinishReason = chunk.DoneReason
			resp.InputTokens = chunk.PromptEvalCount
			resp.OutputTokens = chunk.EvalCount
			resp.Meta = map[string]any{"load_ms": chunk.LoadDuration / 1e6, "total_ms": chunk.TotalDuration / 1e6,
				"first_response_ms": first.Milliseconds(), "queue_wait_ms": wait.Milliseconds()}
			if chunk.DoneReason == "length" && len(resp.ToolCalls) == 0 && text.Len() == 0 {
				return resp, adapter.Fail("context_exhausted", "the model hit its context or output limit before responding")
			}
		}
	}
	if err := sc.Err(); err != nil {
		if ctx.Err() != nil {
			return resp, ctx.Err()
		}
		return resp, adapter.Fail("network", "ollama stream interrupted: %v", err)
	}
	resp.Text = text.String()
	return resp, nil
}

// RunTurn runs one managed-loop turn against an Ollama endpoint.
func (o *Ollama) RunTurn(ctx context.Context, req adapter.TurnRequest) (adapter.TurnResult, error) {
	limit := req.Inference.MaxConcurrentPerOllama
	p := &ollamaProvider{endpoint: req.Agent.Endpoint, limit: limit, host: req.Host}
	res, err := RunLoop(ctx, req, p)
	res.NativeSession = "managed:" + req.AgentName
	return res, err
}

// Probe checks endpoint health, the installed model identity and digest,
// reported tool capability, context settings and (online) a tool-call probe.
func (o *Ollama) Probe(ctx context.Context, a config.Agent, online bool) adapter.Probe {
	pr := adapter.Probe{Backend: o.Name(), Model: a.Model, Location: a.Endpoint}
	if config.IsLoopback(a.Endpoint) {
		pr.Location = "local " + a.Endpoint
	} else {
		pr.Location = "remote " + a.Endpoint
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	get := func(path string, v any) error {
		r, err := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(a.Endpoint, "/")+path, nil)
		if err != nil {
			return err
		}
		hr, err := httpClient.Do(r)
		if err != nil {
			return err
		}
		defer hr.Body.Close()
		if hr.StatusCode != 200 {
			return fmt.Errorf("HTTP %d", hr.StatusCode)
		}
		return json.NewDecoder(hr.Body).Decode(v)
	}
	var ver struct {
		Version string `json:"version"`
	}
	if err := get("/api/version", &ver); err != nil {
		pr.Problems = append(pr.Problems, fmt.Sprintf("endpoint %s unreachable: %v (start Ollama or set agents.<name>.endpoint)", a.Endpoint, err))
		return pr
	}
	pr.Version = ver.Version
	pr.Auth = "not required (local endpoint)"
	var tags struct {
		Models []struct {
			Name   string `json:"name"`
			Model  string `json:"model"`
			Digest string `json:"digest"`
		} `json:"models"`
	}
	if err := get("/api/tags", &tags); err != nil {
		pr.Problems = append(pr.Problems, "cannot list models: "+err.Error())
		return pr
	}
	found := false
	for _, m := range tags.Models {
		if m.Name == a.Model || m.Model == a.Model || m.Name == a.Model+":latest" {
			found = true
			pr.Digest = m.Digest
		}
	}
	if !found {
		pr.Problems = append(pr.Problems, fmt.Sprintf("model %q is not installed at %s; install it explicitly with: ollama pull %s", a.Model, a.Endpoint, a.Model))
		return pr
	}
	body, _ := json.Marshal(map[string]any{"model": a.Model})
	r, _ := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(a.Endpoint, "/")+"/api/show", bytes.NewReader(body))
	if hr, err := httpClient.Do(r); err == nil {
		var show struct {
			Capabilities []string       `json:"capabilities"`
			ModelInfo    map[string]any `json:"model_info"`
		}
		_ = json.NewDecoder(hr.Body).Decode(&show)
		hr.Body.Close()
		if len(show.Capabilities) > 0 {
			hasTools := false
			for _, c := range show.Capabilities {
				if c == "tools" {
					hasTools = true
				}
			}
			if !hasTools {
				pr.Problems = append(pr.Problems, fmt.Sprintf("model %q does not report tool-calling capability; it cannot fill a crew role", a.Model))
			}
		}
		for k, v := range show.ModelInfo {
			if strings.HasSuffix(k, ".context_length") {
				pr.Detail = fmt.Sprintf("context_length=%v", v)
			}
		}
	}
	if online && len(pr.Problems) == 0 {
		if err := toolProbe(ctx, a); err != nil {
			pr.Problems = append(pr.Problems, "tool-call probe failed: "+err.Error())
		} else {
			pr.Detail = strings.TrimSpace(pr.Detail + " tool-call probe passed")
			pr.Verified = true
		}
	}
	pr.OK = len(pr.Problems) == 0
	return pr
}

func toolProbe(ctx context.Context, a config.Agent) error {
	body, _ := json.Marshal(map[string]any{
		"model":    a.Model,
		"stream":   false,
		"messages": []map[string]any{{"role": "user", "content": "Call the probe_ping tool with value 42. Do not reply with text."}},
		"tools": []map[string]any{{"type": "function", "function": map[string]any{"name": "probe_ping", "description": "Connectivity probe",
			"parameters": map[string]any{"type": "object", "properties": map[string]any{"value": map[string]any{"type": "integer"}}, "required": []string{"value"}}}}},
	})
	r, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(a.Endpoint, "/")+"/api/chat", bytes.NewReader(body))
	if err != nil {
		return err
	}
	hr, err := httpClient.Do(r)
	if err != nil {
		return err
	}
	defer hr.Body.Close()
	var out struct {
		Message ollamaMsg `json:"message"`
		Error   string    `json:"error"`
	}
	if err := json.NewDecoder(hr.Body).Decode(&out); err != nil {
		return err
	}
	if out.Error != "" {
		return fmt.Errorf("%s", out.Error)
	}
	for _, tc := range out.Message.ToolCalls {
		if tc.Function.Name == "probe_ping" {
			return nil
		}
	}
	return fmt.Errorf("model answered without calling the tool")
}
