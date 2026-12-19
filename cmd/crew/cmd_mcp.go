package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"crew/internal/config"
	"crew/internal/doctor"
	"crew/internal/integrations"
	"crew/internal/redact"
	"crew/internal/sanitize"
)

// cmdMCP connects to the team's external MCP servers and lists the tools
// agents would see, with the policy that applies to each, so allow, approve
// and deny globs can be written against real tool names.
func cmdMCP(args []string) error {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	team := fs.String("team", "", "")
	global := fs.Bool("global", false, "")
	asJSON := fs.Bool("json", false, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	path := *team
	var t *config.Team
	if *global {
		// The servers for every project, as a team would get them.
		if path != "" {
			return usageErr("crew mcp takes --team or --global, not both")
		}
		g, err := loadGlobal()
		if err != nil {
			return err
		}
		path = g.Path
		t = &config.Team{MCPServers: g.MCPServers}
	} else {
		if path == "" {
			path = defaultTeamFile()
		}
		// The team's own servers and those for every project it uses.
		if t, err = loadTeam(path, nil); err != nil {
			return err
		}
	}
	selected := map[string]*config.MCPServer{}
	for name, s := range t.MCPServers {
		if len(rest) == 0 || slices.Contains(rest, name) {
			selected[name] = s
		}
	}
	for _, n := range rest {
		if t.MCPServers[n] == nil {
			return usageErr("%s lists no MCP server named %q", path, n)
		}
	}
	if len(selected) == 0 {
		fmt.Printf("%s lists no mcp_servers. See \"External tools\" in the README to add GitHub or Jenkins.\n", path)
		return nil
	}
	dir, _ := os.Getwd()
	if root := gitRoot(dir); root != "" {
		dir = root
	}
	m := integrations.New(selected, dir, redact.New(), nil)
	defer m.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	statuses := m.Status(ctx)
	failed := false
	if *asJSON {
		type tool struct {
			Name     string `json:"name"`
			Exposed  string `json:"exposed"`
			Policy   string `json:"policy"`
			ReadOnly bool   `json:"read_only"`
		}
		type server struct {
			Name   string   `json:"name"`
			Server string   `json:"server,omitempty"`
			Error  string   `json:"error,omitempty"`
			Agents []string `json:"agents,omitempty"`
			// Plugin names the plugin the server came from.
			Plugin   string   `json:"plugin,omitempty"`
			Allow    []string `json:"allow,omitempty"`
			Approve  []string `json:"approve,omitempty"`
			Deny     []string `json:"deny,omitempty"`
			ReadOnly bool     `json:"read_only,omitempty"`
			Tools    []tool   `json:"tools"`
			Hidden   []string `json:"hidden,omitempty"`
			Skipped  []string `json:"skipped,omitempty"`
		}
		var out []server
		for _, st := range statuses {
			cfg := selected[st.Name]
			s := server{Name: st.Name, Server: st.Server, Error: st.Err, Agents: cfg.Agents, Plugin: t.PluginOf(st.Name),
				Allow: cfg.Allow, Approve: cfg.Approve, Deny: cfg.Deny, ReadOnly: cfg.ReadOnly, Hidden: st.Hidden, Skipped: st.Skipped, Tools: []tool{}}
			for _, x := range st.Tools {
				s.Tools = append(s.Tools, tool{Name: x.Name, Exposed: x.Exposed, Policy: x.Mode.String(), ReadOnly: x.ReadOnly})
			}
			failed = failed || st.Err != ""
			out = append(out, s)
		}
		printJSON(out)
	} else {
		for i, st := range statuses {
			if i > 0 {
				fmt.Println()
			}
			agents := "all agents"
			if a := selected[st.Name].Agents; len(a) > 0 {
				agents = strings.Join(a, ", ")
			}
			if id := t.PluginOf(st.Name); id != "" {
				agents += "; from the " + id + " plugin"
			}
			fmt.Printf("%s  %s %s  (%s)\n", sBoldText(st.Name), st.Transport, st.Target, agents)
			if st.Err != "" {
				failed = true
				fmt.Printf("  ✗ %s\n", st.Err)
				// The policy still says what agents would get once it connects.
				cfg := selected[st.Name]
				for _, g := range []struct {
					what  string
					globs []string
				}{{"run", cfg.Allow}, {"ask", cfg.Approve}, {"hide", cfg.Deny}} {
					if len(g.globs) > 0 {
						fmt.Printf("  %-4s %s\n", g.what, strings.Join(g.globs, ", "))
					}
				}
				if len(cfg.Allow)+len(cfg.Approve)+len(cfg.Deny) > 0 {
					fmt.Printf("  %s\n", otherTools(cfg))
				}
				continue
			}
			fmt.Printf("  %s\n", doctor.Summary(st))
			for _, x := range st.Tools {
				fmt.Printf("  %-4s %-44s %s\n", x.Mode, x.Exposed, sanitize.OneLine(x.Description, 70))
			}
			if len(st.Hidden) > 0 {
				fmt.Printf("  hidden: %s\n", strings.Join(st.Hidden, ", "))
			}
			if len(st.Skipped) > 0 {
				fmt.Printf("  not offered (name too long or duplicate): %s\n", strings.Join(st.Skipped, ", "))
			}
		}
		fmt.Println("\nrun = runs without asking · ask = each call waits for your approval · hidden = denied, or read_only")
	}
	if failed {
		return &exitErr{code: exitFailure}
	}
	return nil
}

func sBoldText(s string) string {
	if !isTTY() {
		return s
	}
	return "\x1b[1m" + s + "\x1b[0m"
}
