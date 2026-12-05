package managed

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"crew/internal/adapter"
	"crew/internal/config"
)

func init() { adapter.Register(&Grok{}) }

// Grok runs agents powered by the xAI API (OpenAI-compatible chat
// completions with function calling) through the managed loop.
type Grok struct{}

func (g *Grok) Name() string { return config.BackendGrok }

func (g *Grok) Capabilities() adapter.Capabilities {
	return adapter.Capabilities{SessionResume: true, Usage: true, Cost: false, Streaming: true, ToolInterface: "function-calling", Location: "cloud"}
}

type grokProvider struct {
	endpoint string
	key      string
}

func (p *grokProvider) DefaultContext() int { return 131072 }

type oaMsg struct {
	Role       string       `json:"role"`
	Content    string       `json:"content"`
	ToolCalls  []oaToolCall `json:"tool_calls,omitempty"`
	ToolCallID string       `json:"tool_call_id,omitempty"`
}

type oaToolCall struct {
	Index    int    `json:"index"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

func (p *grokProvider) Chat(ctx context.Context, req ChatRequest, onText func(string)) (ChatResponse, error) {
	var resp ChatResponse
	msgs := []oaMsg{{Role: "system", Content: req.System}}
	for _, m := range req.Messages {
		om := oaMsg{Role: m.Role, Content: m.Content, ToolCallID: m.ToolCallID}
		for _, c := range m.ToolCalls {
			var tc oaToolCall
			tc.ID, tc.Type = c.ID, "function"
			tc.Function.Name, tc.Function.Arguments = c.Name, c.Arguments
			om.ToolCalls = append(om.ToolCalls, tc)
		}
		msgs = append(msgs, om)
	}
	payload := map[string]any{"model": req.Model, "messages": msgs, "tools": toolSchemas(req.Tools), "tool_choice": "auto",
		"stream": true, "stream_options": map[string]any{"include_usage": true}}
	for k, v := range req.Options {
		payload[k] = v
	}
	body, _ := json.Marshal(payload)
	hreq, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(p.endpoint, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return resp, err
	}
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Authorization", "Bearer "+p.key)
	hreq.Header.Set("Accept", "text/event-stream")
	hr, err := httpClient.Do(hreq)
	if err != nil {
		if ctx.Err() != nil {
			return resp, ctx.Err()
		}
		return resp, adapter.Fail("network", "xAI API: %v", err)
	}
	defer hr.Body.Close()
	if hr.StatusCode != 200 {
		b, _ := io.ReadAll(io.LimitReader(hr.Body, 4096))
		msg := fmt.Sprintf("xAI API %d: %s", hr.StatusCode, strings.TrimSpace(string(b)))
		kind := adapter.Classify(msg)
		switch hr.StatusCode {
		case 401, 403:
			kind = "auth"
		case 429:
			kind = "quota"
		case 404:
			kind = "model_unavailable"
		}
		if kind == "quota" {
			return resp, adapter.FailLimit(adapter.RetryAfter(hr.Header, time.Now()), "%s", msg)
		}
		return resp, adapter.Fail(kind, "%s", msg)
	}
	type partial struct {
		id, name string
		args     strings.Builder
	}
	calls := map[int]*partial{}
	var text strings.Builder
	sc := bufio.NewScanner(hr.Body)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content   string       `json:"content"`
					ToolCalls []oaToolCall `json:"tool_calls"`
				} `json:"delta"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
			Usage *struct {
				PromptTokens     int64 `json:"prompt_tokens"`
				CompletionTokens int64 `json:"completion_tokens"`
			} `json:"usage"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}
		if chunk.Error != nil {
			return resp, adapter.Fail(adapter.Classify(chunk.Error.Message), "xAI API: %s", chunk.Error.Message)
		}
		if chunk.Usage != nil {
			resp.InputTokens = chunk.Usage.PromptTokens
			resp.OutputTokens = chunk.Usage.CompletionTokens
		}
		for _, ch := range chunk.Choices {
			if ch.Delta.Content != "" {
				text.WriteString(ch.Delta.Content)
			}
			// Streamed tool arguments are assembled; nothing executes until
			// the response is complete.
			for _, tc := range ch.Delta.ToolCalls {
				pc := calls[tc.Index]
				if pc == nil {
					pc = &partial{}
					calls[tc.Index] = pc
				}
				if tc.ID != "" {
					pc.id = tc.ID
				}
				if tc.Function.Name != "" {
					pc.name = tc.Function.Name
				}
				pc.args.WriteString(tc.Function.Arguments)
			}
			if ch.FinishReason != "" {
				resp.FinishReason = ch.FinishReason
			}
		}
	}
	if err := sc.Err(); err != nil {
		if ctx.Err() != nil {
			return resp, ctx.Err()
		}
		return resp, adapter.Fail("network", "xAI stream interrupted: %v", err)
	}
	if resp.FinishReason == "" && len(calls) > 0 {
		return resp, adapter.Fail("network", "stream ended before the tool calls completed; partial calls were discarded")
	}
	idx := make([]int, 0, len(calls))
	for i := range calls {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	for _, i := range idx {
		pc := calls[i]
		id := pc.id
		if id == "" {
			id = fmt.Sprintf("call_%d_%d", time.Now().UnixNano()%1e6, i)
		}
		resp.ToolCalls = append(resp.ToolCalls, ToolCall{ID: id, Name: pc.name, Arguments: pc.args.String()})
	}
	resp.Text = text.String()
	if resp.FinishReason == "length" && len(resp.ToolCalls) == 0 && resp.Text == "" {
		return resp, adapter.Fail("context_exhausted", "the model hit its context or output limit")
	}
	return resp, nil
}

// RunTurn runs one managed-loop turn against the xAI API.
func (g *Grok) RunTurn(ctx context.Context, req adapter.TurnRequest) (adapter.TurnResult, error) {
	key := os.Getenv(req.Agent.APIKeyEnv)
	if key == "" {
		return adapter.TurnResult{}, adapter.Fail("auth", "environment variable %s (api_key_env) is not set", req.Agent.APIKeyEnv)
	}
	res, err := RunLoop(ctx, req, &grokProvider{endpoint: req.Agent.Endpoint, key: key})
	res.NativeSession = "managed:" + req.AgentName
	return res, err
}

// Probe checks the key reference and, online, that the model is listed.
func (g *Grok) Probe(ctx context.Context, a config.Agent, online bool) adapter.Probe {
	pr := adapter.Probe{Backend: g.Name(), Model: a.Model, Location: "cloud " + a.Endpoint}
	key := os.Getenv(a.APIKeyEnv)
	if key == "" {
		pr.Auth = "missing"
		pr.Problems = append(pr.Problems, fmt.Sprintf("%s is not set (the key is read from the environment variable named by api_key_env)", a.APIKeyEnv))
		return pr
	}
	pr.Auth = "key present in " + a.APIKeyEnv
	if !online {
		pr.OK = true
		pr.Detail = "run doctor --online to verify the model with the API"
		return pr
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	r, _ := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(a.Endpoint, "/")+"/models", nil)
	r.Header.Set("Authorization", "Bearer "+key)
	hr, err := httpClient.Do(r)
	if err != nil {
		pr.Problems = append(pr.Problems, "xAI API unreachable: "+err.Error())
		return pr
	}
	defer hr.Body.Close()
	if hr.StatusCode == 401 || hr.StatusCode == 403 {
		pr.Auth = "rejected"
		pr.Problems = append(pr.Problems, "the xAI API rejected the key")
		return pr
	}
	var models struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.NewDecoder(hr.Body).Decode(&models)
	found := false
	for _, m := range models.Data {
		if m.ID == a.Model {
			found = true
		}
	}
	if !found && len(models.Data) > 0 {
		pr.Problems = append(pr.Problems, fmt.Sprintf("model %q is not available to this key", a.Model))
	}
	pr.Verified = found
	pr.OK = len(pr.Problems) == 0
	return pr
}
