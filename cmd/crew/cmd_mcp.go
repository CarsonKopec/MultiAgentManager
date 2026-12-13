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
			Name    string   `json:"name"`
			Server  string   `json:"server,omitempty"`
			Error   string   `json:"error,omitempty"`
			Agents  []string `json:"agents,omitempty"`
			Tools   []tool   `json:"tools"`
			Hidden  []string `json:"hidden,omitempty"`
			Skipped []string `json:"skipped,omitempty"`
		}
		var out []server
		for _, st := range statuses {
			s := server{Name: st.Name, Server: st.Server, Error: st.Err, Agents: selected[st.Name].Agents, Hidden: st.Hidden, Skipped: st.Skipped, Tools: []tool{}}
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
			fmt.Printf("%s  %s %s  (%s)\n", sBoldText(st.Name), st.Transport, st.Target, agents)
			if st.Err != "" {
				failed = true
				fmt.Printf("  ✗ %s\n", st.Err)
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
