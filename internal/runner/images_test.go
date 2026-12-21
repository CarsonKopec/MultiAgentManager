package runner

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"testing"
	"time"

	"crew/internal/adapter"
	"crew/internal/config"
	"crew/internal/coord"
	"crew/internal/integrations/mcptest"
	"crew/internal/mcpbridge"
	"crew/internal/model"
)

// An image an external MCP server returns reaches, through the crew MCP
// bridge, agents on the CLI backends, whose models see images in tool
// results. Agents on the managed and in-process backends, which carry only
// text, get a placeholder.
func TestExternalImagesReachAgents(t *testing.T) {
	cli := []string{config.BackendClaude, config.BackendCodex, config.BackendGemini, config.BackendAntigravity}
	textOnly := []string{config.BackendGrok, config.BackendOllama, config.BackendCodeRabbit, config.BackendMock}
	images := func(backend string) bool {
		ad, err := adapter.Get(backend)
		if err != nil {
			t.Fatal(err)
		}
		return toolImages(ad)
	}

	srv := mcptest.ServeHTTP(nil, nil)
	defer srv.Close()
	h := start(t, mockTeam(t, "mcp_servers:\n  studio:\n    url: "+srv.URL+"\n    agents: [reviewer]\n", nil), "anything")
	h.waitFor("runner socket", 10*time.Second, func() bool { return h.r.srv != nil })
	agent, _ := h.st.GetAgentByName(h.run.ID, "reviewer")
	tasks, _ := h.st.ListTasks(h.run.ID)
	frame := base64.StdEncoding.EncodeToString(mcptest.PNG)
	audio := "[audio audio/wav, 12 bytes, not shown]"

	for i, backend := range cli {
		if !images(backend) {
			t.Errorf("%s should get images", backend)
		}
		ts := &coord.TurnStart{Turn: &model.Turn{ID: "turn-img", TaskID: tasks[0].ID}, Agent: agent, Task: tasks[0], Purpose: "review"}
		at := &activeTurn{ts: ts, caller: coord.Caller{Agent: agent, TurnID: ts.Turn.ID, TaskID: tasks[0].ID, Workdir: h.repo, Native: true, Images: images(backend)},
			token: fmt.Sprintf("image-test-token-%d-0123456789", i), backend: backend, done: make(chan struct{}), textSeen: map[string]bool{}}
		content := bridgeCall(t, h, at, "studio__snapshot")
		text, _ := content[0]["text"].(string)
		want := fmt.Sprintf("frame at 1.0s\n[image 1: image/png, %d bytes, attached after this text]\n%s", len(mcptest.PNG), audio)
		if text != want || len(content) != 2 || content[1]["type"] != "image" || content[1]["mimeType"] != "image/png" || content[1]["data"] != frame {
			t.Fatalf("%s: want the text and the image, got %v", backend, content)
		}
	}

	// The managed loop and in-process adapters use the coordinator's result.
	for _, backend := range textOnly {
		if images(backend) {
			t.Errorf("%s should not get images", backend)
		}
		res := h.r.C.CallTool(context.Background(), coord.Caller{Agent: agent, TurnID: "turn-img-" + backend, Workdir: h.repo, Images: images(backend)}, "studio__snapshot", []byte(`{}`))
		want := fmt.Sprintf("frame at 1.0s\n[image image/png, %d bytes, not shown]\n%s", len(mcptest.PNG), audio)
		if res.IsError || res.Text != want || res.Images != nil {
			t.Fatalf("%s: want only the placeholder, got %+v", backend, res)
		}
	}
}

// bridgeCall runs one tools/call through a fresh bridge for the turn and
// returns the content blocks the backend would receive.
func bridgeCall(t *testing.T, h *harness, at *activeTurn, tool string) []map[string]any {
	t.Helper()
	h.r.mu.Lock()
	h.r.tokens[at.token] = at
	h.r.mu.Unlock()
	defer func() {
		h.r.mu.Lock()
		delete(h.r.tokens, at.token)
		h.r.mu.Unlock()
	}()
	ep := h.r.srv.Endpoint
	t.Setenv("CREW_BRIDGE_NET", ep.Network)
	t.Setenv("CREW_BRIDGE_ADDR", ep.Address)
	t.Setenv("CREW_BRIDGE_TOKEN", at.token)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go mcpbridge.Run(inR, outW)
	defer inW.Close()
	sc := bufio.NewScanner(outR)
	sc.Buffer(make([]byte, 1<<20), 8<<20)
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": map[string]any{}}})
	inW.Write(append(b, '\n'))
	if !sc.Scan() {
		t.Fatal("bridge closed")
	}
	var resp struct {
		Result struct {
			Content []map[string]any `json:"content"`
			IsError bool             `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(sc.Bytes(), &resp); err != nil || resp.Result.IsError || len(resp.Result.Content) == 0 {
		t.Fatalf("%s via %s: %s", tool, at.backend, sc.Bytes())
	}
	return resp.Result.Content
}
