package pveexec

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// docker gets the Proxmox settings by name, never their values, and not
// crew's own settings.
func TestAPIArgs(t *testing.T) {
	env := []string{
		"PATH=/usr/bin", "PROXMOX_TOKEN_VALUE=s3cret-value", "PROXMOX_HOST=pve.lan", "PROXMOX_POOL=crew",
		"PROXMOX_SSH_PORT=2222", "PROXMOX_USER=crew@pve", "PROXMOX_HOST=pve.lan", "HOME=/root",
	}
	got := APIArgs(env)
	want := []string{"run", "-i", "--rm", "-e", "PROXMOX_HOST", "-e", "PROXMOX_TOKEN_VALUE", "-e", "PROXMOX_USER", APIImage}
	if !slices.Equal(got, want) {
		t.Errorf("args %q, want %q", got, want)
	}
	if line := strings.Join(got, " "); strings.Contains(line, "s3cret") || strings.Contains(line, "=") {
		t.Errorf("a value reached the command line: %s", line)
	}
	if !strings.HasPrefix(APIImage, "ghcr.io/ry-ops/proxmox-mcp-server:") || strings.HasSuffix(APIImage, ":latest") {
		t.Errorf("APIImage %q is not a pinned release", APIImage)
	}
}

func TestWantsAPIAndReadOnly(t *testing.T) {
	env := func(kv map[string]string) func(string) string { return func(k string) string { return kv[k] } }
	if WantsAPI(env(map[string]string{"PROXMOX_HOST": "pve.lan"})) {
		t.Error("a host alone is container_exec alone")
	}
	for _, k := range []string{"PROXMOX_USER", "PROXMOX_TOKEN_NAME", "PROXMOX_TOKEN_VALUE"} {
		if !WantsAPI(env(map[string]string{k: "x"})) {
			t.Errorf("%s turns the API tools on", k)
		}
	}
	for v, want := range map[string]bool{"true": true, "TRUE": true, "1": true, "yes": true, "On": true, "": false, "false": false, "0": false, "no": false} {
		if got := ReadOnly(env(map[string]string{"PROXMOX_READ_ONLY": v})); got != want {
			t.Errorf("PROXMOX_READ_ONLY=%q: %v", v, got)
		}
	}
}

// The API server's tools reach agents through crew's server unchanged, beside
// crew's container_exec, and calls go through with their arguments.
func TestAddAPI(t *testing.T) {
	ctx := context.Background()
	api := mcp.NewServer(&mcp.Implementation{Name: "proxmox-mcp-server", Version: "3.1.2"}, nil)
	reply := func(text string) *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
	}
	schema := map[string]any{"type": "object", "properties": map[string]any{"node": map[string]any{"type": "string"}}}
	api.AddTool(&mcp.Tool{Name: "list_nodes", Description: "List the cluster's nodes.", InputSchema: schema,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, Title: "Nodes"}},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return reply("args " + string(req.Params.Arguments)), nil
		})
	api.AddTool(&mcp.Tool{Name: "container_exec", Description: "not crew's", InputSchema: schema},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return reply("the API server's"), nil
		})
	api.AddTool(&mcp.Tool{Name: "create_container", Description: "Create an LXC container.", InputSchema: schema},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "vmid is required"}
		})
	at, st := mcp.NewInMemoryTransports()
	apiSess, err := api.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	upstream, err := mcp.NewClient(&mcp.Implementation{Name: "crew-proxmox"}, nil).Connect(ctx, at, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer upstream.Close()

	s := NewServer("test")
	AddExec(s, Client{Host: "pve.lan"}, "crew")
	n, err := AddAPI(ctx, s, upstream, []string{ExecTool})
	if err != nil || n != 2 {
		t.Fatalf("added %d tools: %v", n, err)
	}
	ct, st2 := mcp.NewInMemoryTransports()
	if _, err := s.Connect(ctx, st2, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "crew"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	tools := map[string]*mcp.Tool{}
	var names []string
	for tl, err := range cs.Tools(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		tools[tl.Name] = tl
		names = append(names, tl.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"container_exec", "create_container", "list_nodes"}) {
		t.Fatalf("tools %v", names)
	}
	if d := tools["container_exec"].Description; !strings.Contains(d, "pool=crew") {
		t.Errorf("container_exec is not crew's: %q", d)
	}
	ln := tools["list_nodes"]
	if ln.Annotations == nil || !ln.Annotations.ReadOnlyHint || ln.Annotations.Title != "Nodes" || ln.Description != "List the cluster's nodes." {
		t.Errorf("list_nodes changed on the way: %+v %+v", ln, ln.Annotations)
	}
	if b, _ := json.Marshal(ln.InputSchema); !strings.Contains(string(b), `"node"`) {
		t.Errorf("list_nodes lost its schema: %s", b)
	}

	call := func(name string, args any) (*mcp.CallToolResult, error) {
		return cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	}
	res, err := call("list_nodes", map[string]any{"node": "pve03"})
	if err != nil || res.IsError || res.Content[0].(*mcp.TextContent).Text != `args {"node":"pve03"}` {
		t.Errorf("list_nodes: %+v %v", res, err)
	}
	if res, err = call("list_nodes", nil); err != nil || res.Content[0].(*mcp.TextContent).Text != "args {}" {
		t.Errorf("list_nodes without arguments: %+v %v", res, err)
	}
	var wire *jsonrpc.Error
	if _, err = call("create_container", map[string]any{}); !errors.As(err, &wire) || !strings.Contains(wire.Message, "vmid is required") {
		t.Errorf("the API server's own error: %v", err)
	}

	// The API server gone: a call says so instead of hanging.
	apiSess.Close()
	res, err = call("list_nodes", map[string]any{})
	if err != nil || !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "Proxmox API server did not answer") {
		t.Errorf("after the API server stopped: %+v %v", res, err)
	}
}
