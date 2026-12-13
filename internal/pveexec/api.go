package pveexec

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"crew/internal/execm"
)

// crew's Proxmox server is one server for everything agents do on a
// cluster: the Proxmox API's tools (nodes, guests, storage, tasks) and
// container_exec beside them. crew does not implement the API tools itself;
// it runs the Proxmox VE MCP server in Docker and passes its tools through,
// each call as it came.

// APIImage is the Proxmox VE MCP server behind the API tools
// (https://github.com/ry-ops/proxmox-mcp-server), pinned to a release. Its
// images are signed; check one with
// gh attestation verify oci://<image> --repo ry-ops/proxmox-mcp-server.
const APIImage = "ghcr.io/ry-ops/proxmox-mcp-server:3.1.2"

// crewOnly are crew's own settings, which the API server does not get.
var crewOnly = map[string]bool{"PROXMOX_POOL": true, "PROXMOX_SSH_PORT": true}

// WantsAPI reports whether the settings name an API token, which turns the
// API tools on. Without one, the server offers container_exec alone.
func WantsAPI(getenv func(string) string) bool {
	for _, k := range []string{"PROXMOX_USER", "PROXMOX_TOKEN_NAME", "PROXMOX_TOKEN_VALUE"} {
		if getenv(k) != "" {
			return true
		}
	}
	return false
}

// ReadOnly reports whether PROXMOX_READ_ONLY asks the server to change
// nothing. The API server then refuses every write, and crew leaves
// container_exec out.
func ReadOnly(getenv func(string) string) bool {
	v := strings.TrimSpace(getenv("PROXMOX_READ_ONLY"))
	if b, err := strconv.ParseBool(v); err == nil {
		return b
	}
	return strings.EqualFold(v, "yes") || strings.EqualFold(v, "on")
}

// APIArgs is the docker command line that runs the API server. It hands the
// container every PROXMOX_ setting in env (os.Environ's form) by name only:
// docker reads the values from its own environment, so none of them, the
// token least of all, appears on a command line.
func APIArgs(env []string) []string {
	var names []string
	for _, kv := range env {
		if k, _, ok := strings.Cut(kv, "="); ok && strings.HasPrefix(k, "PROXMOX_") && !crewOnly[k] {
			names = append(names, k)
		}
	}
	slices.Sort(names)
	args := []string{"run", "-i", "--rm"}
	for _, k := range slices.Compact(names) {
		args = append(args, "-e", k)
	}
	return append(args, APIImage)
}

// StartAPI runs the API server in Docker and connects to it. Its stderr
// goes to this process's, where crew shows the end of it when something
// fails.
func StartAPI(ctx context.Context, version string) (*mcp.ClientSession, error) {
	cmd := exec.Command("docker", APIArgs(os.Environ())...)
	cmd.Stderr = os.Stderr
	execm.Configure(cmd) // no console window of its own on Windows
	client := mcp.NewClient(&mcp.Implementation{Name: "crew-proxmox", Version: version}, nil)
	sess, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd, TerminateDuration: 3 * time.Second}, nil)
	if errors.Is(err, exec.ErrNotFound) {
		return nil, errors.New("the Proxmox API tools run in Docker, which is not installed on this computer (or not on PATH); " +
			"install it, or leave PROXMOX_USER and the PROXMOX_TOKEN_ settings out for container_exec alone")
	}
	if err != nil {
		return nil, fmt.Errorf("starting the Proxmox API server (%s in Docker): %w", APIImage, err)
	}
	return sess, nil
}

// AddAPI offers the API server's tools on s, with their names, schemas and
// annotations unchanged, so a team's allow, deny and read-only settings
// treat them as they would the API server's own. A tool s already has
// (container_exec) stays crew's. It returns how many tools it added, and
// says on stderr which ones it could not.
func AddAPI(ctx context.Context, s *mcp.Server, api *mcp.ClientSession, own []string) (int, error) {
	n := 0
	for t, err := range api.Tools(ctx, nil) {
		if err != nil {
			return n, fmt.Errorf("listing the Proxmox API tools: %w", err)
		}
		if slices.Contains(own, t.Name) {
			continue
		}
		if err := addTool(s, t, forward(api, t.Name)); err != nil {
			fmt.Fprintf(os.Stderr, "crew proxmox mcp: leaving out the API tool %s: %v\n", t.Name, err)
			continue
		}
		n++
	}
	return n, nil
}

// addTool adds a tool, turning the SDK's panic on a malformed one into an
// error.
func addTool(s *mcp.Server, t *mcp.Tool, h mcp.ToolHandler) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%v", r)
		}
	}()
	s.AddTool(t, h)
	return nil
}

// forward sends a call on to the API server and returns its answer as is.
func forward(api *mcp.ClientSession, name string) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args any = map[string]any{}
		if a := req.Params.Arguments; len(a) > 0 && string(a) != "null" {
			args = a
		}
		res, err := api.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			var wire *jsonrpc.Error
			if errors.As(err, &wire) {
				return nil, err // the API server's own answer, such as invalid arguments
			}
			return toolText(true, "the Proxmox API server did not answer: "+err.Error()), nil
		}
		return res, nil
	}
}
