package doctor

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"crew/internal/config"
	"crew/internal/integrations"
	"crew/internal/redact"
)

// checkMCP checks the team's external MCP servers: credentials referenced
// as ${NAME} must be set and stdio commands must be on PATH. With online,
// it connects to each server and reports what agents would see.
func checkMCP(ctx context.Context, r *Report, team *config.Team, online bool) {
	if len(team.MCPServers) == 0 {
		return
	}
	names := make([]string, 0, len(team.MCPServers))
	for n := range team.MCPServers {
		names = append(names, n)
	}
	sort.Strings(names)
	ready := map[string]*config.MCPServer{}
	var remote []string
	for _, n := range names {
		s := team.MCPServers[n]
		if s == nil {
			continue
		}
		if !s.Local {
			remote = append(remote, n)
		}
		var missing []string
		for _, ref := range s.EnvRefs() {
			if os.Getenv(ref) == "" {
				missing = append(missing, ref)
			}
		}
		if len(missing) > 0 {
			r.add("mcp", n, "fail", "set %s in the environment that starts crew", strings.Join(missing, ", "))
			continue
		}
		if s.Command != "" {
			cmd, _ := config.ExpandEnv(s.Command)
			if _, err := exec.LookPath(cmd); err != nil {
				r.add("mcp", n, "fail", "%s is not on PATH", cmd)
				continue
			}
		}
		if !online {
			r.add("mcp", n, "ok", "%s %s (use --online to connect and list its tools)", s.Transport(), s.Target())
			continue
		}
		ready[n] = s
	}
	if online && len(ready) > 0 {
		m := integrations.New(ready, ".", redact.New(), nil)
		defer m.Close()
		cctx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		for _, st := range m.Status(cctx) {
			if st.Err != "" {
				r.add("mcp", st.Name, "fail", "%s", st.Err)
				continue
			}
			r.add("mcp", st.Name, "ok", "%s", Summary(st))
			if len(st.Skipped) > 0 {
				r.add("mcp", st.Name, "warn", "not offered (names too long for model APIs, or duplicates): %s", strings.Join(st.Skipped, ", "))
			}
		}
	}
	if team.DataPolicy != config.PolicyLocalOnly && len(remote) > 0 {
		r.add("policy", "mcp_servers", "warn", "tool calls to %s carry run data (arguments agents choose) to those services", strings.Join(remote, ", "))
	}
}

// Summary describes a connected server in one line.
func Summary(st integrations.Status) string {
	run, ask := 0, 0
	for _, t := range st.Tools {
		if t.Mode == integrations.Ask {
			ask++
		} else {
			run++
		}
	}
	server := st.Server
	if server == "" {
		server = st.Target
	}
	s := fmt.Sprintf("%s: %d tools (%d run freely, %d ask the human", server, len(st.Tools), run, ask)
	if len(st.Hidden) > 0 {
		s += fmt.Sprintf(", %d hidden by policy", len(st.Hidden))
	}
	return s + ")"
}
