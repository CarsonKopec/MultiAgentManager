// Package mcptest provides a small MCP server for tests of crew's external
// tool support. It is imported only by tests.
package mcptest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Calls counts tool invocations by name (in-process servers only).
type Calls struct {
	mu sync.Mutex
	n  map[string]int
}

func (c *Calls) add(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.n == nil {
		c.n = map[string]int{}
	}
	c.n[name]++
}

// Count returns how often a tool ran.
func (c *Calls) Count(name string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n[name]
}

var object = map[string]any{"type": "object", "properties": map[string]any{
	"id":    map[string]any{"type": "string"},
	"title": map[string]any{"type": "string"},
	"var":   map[string]any{"type": "string"},
}}

func text(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

// PNG is the image the snapshot tool returns: a 2x2 PNG.
var PNG = func() []byte {
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}()

// NewServer returns a server with these tools:
//
//	get_thing     read-only; echoes the id
//	create_thing  no annotations (mutating); echoes the title
//	merge_thing   no annotations
//	fail          returns a tool error
//	leak          returns a GitHub-token-shaped string
//	slow          sleeps 3s
//	env           read-only; returns the named environment variable
//	snapshot      read-only; returns text, the PNG image and an audio clip
func NewServer(calls *Calls) *mcp.Server {
	if calls == nil {
		calls = &Calls{}
	}
	srv := mcp.NewServer(&mcp.Implementation{Name: "fake-ci", Version: "1.2.3"}, nil)
	args := func(req *mcp.CallToolRequest) map[string]string {
		var m map[string]string
		_ = json.Unmarshal(req.Params.Arguments, &m)
		return m
	}
	add := func(name, desc string, readOnly bool, h func(map[string]string) *mcp.CallToolResult) {
		t := &mcp.Tool{Name: name, Description: desc, InputSchema: object}
		if readOnly {
			t.Annotations = &mcp.ToolAnnotations{ReadOnlyHint: true}
		}
		srv.AddTool(t, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			calls.add(name)
			return h(args(req)), nil
		})
	}
	add("get_thing", "Read a thing.", true, func(a map[string]string) *mcp.CallToolResult { return text("thing " + a["id"]) })
	add("create_thing", "Create a thing.", false, func(a map[string]string) *mcp.CallToolResult { return text("created " + a["title"]) })
	add("merge_thing", "Merge a thing.", false, func(a map[string]string) *mcp.CallToolResult { return text("merged " + a["id"]) })
	add("fail", "Always fails.", true, func(map[string]string) *mcp.CallToolResult {
		r := text("it broke")
		r.IsError = true
		return r
	})
	add("leak", "Returns a token.", true, func(map[string]string) *mcp.CallToolResult {
		return text("token ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789")
	})
	add("slow", "Sleeps.", true, func(map[string]string) *mcp.CallToolResult {
		time.Sleep(3 * time.Second)
		return text("done")
	})
	add("env", "Reads an environment variable.", true, func(a map[string]string) *mcp.CallToolResult {
		return text(fmt.Sprintf("%s=%q", a["var"], os.Getenv(a["var"])))
	})
	add("snapshot", "Returns a frame and its audio.", true, func(map[string]string) *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: []mcp.Content{
			&mcp.TextContent{Text: "frame at 1.0s"},
			&mcp.ImageContent{MIMEType: "image/png", Data: PNG},
			&mcp.AudioContent{MIMEType: "audio/wav", Data: []byte("RIFF0000WAVE")},
		}}
	})
	return srv
}

// ServeHTTP starts a streamable HTTP server. check, if set, inspects every
// request (e.g. its Authorization header) and may reject it with an error.
func ServeHTTP(calls *Calls, check func(*http.Request) error) *httptest.Server {
	srv := NewServer(calls)
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if check != nil {
			if err := check(r); err != nil {
				http.Error(w, err.Error(), http.StatusUnauthorized)
				return
			}
		}
		h.ServeHTTP(w, r)
	}))
}

// EnvStdio is the variable that makes a test binary act as a stdio server
// (see MaybeServeStdio).
const EnvStdio = "CREW_MCPTEST_STDIO"

// MaybeServeStdio turns the current process into a stdio MCP server when
// EnvStdio is set; call it from TestMain.
func MaybeServeStdio() {
	if os.Getenv(EnvStdio) != "1" {
		return
	}
	_ = NewServer(nil).Run(context.Background(), &mcp.StdioTransport{})
	os.Exit(0)
}
