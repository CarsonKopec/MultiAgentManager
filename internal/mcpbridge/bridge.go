// Package mcpbridge is the stdio MCP server launched by CLI backends. It
// exposes the agent's authorized crew tools and forwards calls to the runner
// over the local socket. The agent's identity comes from the scoped token in
// its environment, never from tool arguments.
package mcpbridge

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"crew/internal/rpc"
)

// Version of the bridge reported to MCP clients.
const Version = "0.2.0"

var supportedProtocols = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

type message struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      *json.RawMessage `json:"id,omitempty"`
	Method  string           `json:"method,omitempty"`
	Params  json.RawMessage  `json:"params,omitempty"`
	Result  any              `json:"result,omitempty"`
	Error   *rpcError        `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Run serves MCP on stdin/stdout until EOF.
func Run(in io.Reader, out io.Writer) error {
	ep := &rpc.Endpoint{Network: os.Getenv("CREW_BRIDGE_NET"), Address: os.Getenv("CREW_BRIDGE_ADDR")}
	token := os.Getenv("CREW_BRIDGE_TOKEN")
	if ep.Address == "" || token == "" {
		return fmt.Errorf("mcp-bridge must be launched by the crew runner (CREW_BRIDGE_ADDR and CREW_BRIDGE_TOKEN are not set)")
	}
	var client *rpc.Client
	var err error
	for i := 0; i < 20; i++ {
		client, err = rpc.Dial(ep, token)
		if err == nil {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if err != nil {
		return fmt.Errorf("cannot reach the crew runner: %w", err)
	}
	defer client.Close()

	var wmu sync.Mutex
	write := func(m *message) {
		m.JSONRPC = "2.0"
		b, _ := json.Marshal(m)
		wmu.Lock()
		out.Write(append(b, '\n'))
		wmu.Unlock()
	}
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64<<10), 32<<20)
	var wg sync.WaitGroup
	for sc.Scan() {
		var m message
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			write(&message{Error: &rpcError{Code: -32700, Message: "parse error"}})
			continue
		}
		if m.ID == nil {
			continue // notification
		}
		wg.Add(1)
		go func(m message) {
			defer wg.Done()
			res, rerr := handle(client, m)
			if rerr != nil {
				write(&message{ID: m.ID, Error: rerr})
			} else {
				write(&message{ID: m.ID, Result: res})
			}
		}(m)
	}
	wg.Wait()
	return sc.Err()
}

func handle(client *rpc.Client, m message) (any, *rpcError) {
	switch m.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(m.Params, &p)
		version := supportedProtocols[0]
		for _, v := range supportedProtocols {
			if v == p.ProtocolVersion {
				version = v
			}
		}
		return map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "crew", "version": Version},
			"instructions":    "Crew coordination tools. Use them to message teammates, ask questions, hand off work, submit plans, candidates and reviews, and run checks.",
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		var defs []map[string]any
		if err := client.Call("tools/list", nil, &defs); err != nil {
			return nil, &rpcError{Code: -32603, Message: err.Error()}
		}
		return map[string]any{"tools": defs}, nil
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return nil, &rpcError{Code: -32602, Message: "invalid params"}
		}
		var res struct {
			Text    string `json:"text"`
			IsError bool   `json:"is_error"`
			Images  []struct {
				MIMEType string `json:"mime_type"`
				Data     string `json:"data"`
			} `json:"images"`
		}
		if err := client.Call("tools/call", map[string]any{"name": p.Name, "arguments": p.Arguments}, &res); err != nil {
			return map[string]any{"content": []map[string]any{{"type": "text", "text": "crew runner error: " + err.Error()}}, "isError": true}, nil
		}
		content := []map[string]any{{"type": "text", "text": res.Text}}
		for _, im := range res.Images {
			content = append(content, map[string]any{"type": "image", "data": im.Data, "mimeType": im.MIMEType})
		}
		return map[string]any{"content": content, "isError": res.IsError}, nil
	case "resources/list":
		return map[string]any{"resources": []any{}}, nil
	case "prompts/list":
		return map[string]any{"prompts": []any{}}, nil
	}
	return nil, &rpcError{Code: -32601, Message: "method not found: " + m.Method}
}
