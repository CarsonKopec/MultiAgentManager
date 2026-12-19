// crew keys: API keys saved in the system keychain (see internal/keys), and
// the editor API's keys, set_key and delete_key. Values go in and never come
// out: listings show names, where a key comes from and who needs it.

package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/charmbracelet/x/term"

	"crew/internal/config"
	"crew/internal/keys"
)

func cmdKeys(args []string) error {
	sub := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	switch sub {
	case "list", "ls":
		fs := flag.NewFlagSet("keys list", flag.ContinueOnError)
		repo := fs.String("repo", ".", "")
		team := fs.String("team", "", "")
		asJSON := fs.Bool("json", false, "")
		if _, err := parse(fs, args); err != nil {
			return err
		}
		res, err := keyList(*repo, *team)
		if err != nil {
			return err
		}
		if *asJSON {
			printJSON(res)
			return nil
		}
		printKeys(res)
		return nil
	case "set", "add":
		if len(args) != 1 {
			return usageErr("usage: crew keys set NAME (the key is read from the terminal or stdin, never from the command line)")
		}
		name := args[0]
		if err := keys.CheckName(name); err != nil {
			return usageErr("%v", err)
		}
		value, err := readSecret(name)
		if err != nil {
			return err
		}
		warn, err := keys.Save(name, value)
		if err != nil {
			return err
		}
		fmt.Printf("Saved %s in the %s. Runs started from now on use it.\n", name, keys.Keychain())
		if warn != "" {
			eprintf("crew: warning: %s\n", warn)
		}
		return nil
	case "remove", "rm", "delete":
		if len(args) != 1 {
			return usageErr("usage: crew keys remove NAME")
		}
		if err := keys.Remove(args[0]); err != nil {
			return err
		}
		fmt.Printf("Removed the saved %s.\n", args[0])
		return nil
	default:
		return usageErr("unknown keys command %q (list, set, remove)", sub)
	}
}

// readSecret reads a key from the terminal without echoing it, or the first
// line of stdin when it is not a terminal.
func readSecret(name string) (string, error) {
	fd := os.Stdin.Fd()
	if term.IsTerminal(fd) {
		fmt.Fprintf(os.Stderr, "Paste the value of %s (it is not shown) and press Enter: ", name)
		b, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
	line, err := bufio.NewReaderSize(os.Stdin, keys.MaxValue+16).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	if strings.TrimSpace(line) == "" {
		return "", usageErr("no key on stdin")
	}
	return line, nil
}

// keyListResult is what crew keys --json and the API's keys return.
type keyListResult struct {
	Keychain string        `json:"keychain"`
	Keys     []keys.Status `json:"keys"`
	// Team is the team file the "team" reasons come from ("" without one).
	Team string `json:"team,omitempty"`
	// Problem says why the list may be incomplete (a damaged list of names,
	// an invalid team file).
	Problem string `json:"problem,omitempty"`
}

func keyList(repo, team string) (*keyListResult, error) {
	res := &keyListResult{Keychain: keys.Keychain()}
	var why map[string]string
	if repo != "" || team != "" {
		path, err := teamPath(teamParams{Repo: repo, Path: team})
		if err == nil {
			if data, rerr := os.ReadFile(path); rerr == nil {
				res.Team = path
				// An invalid team still names what it reads; Parse returns
				// the team it could read alongside the problems.
				t, perr := config.Parse(data, path)
				if t != nil {
					// The plugins it enables read keys too (secret settings).
					_ = addPlugins(t, path)
					return teamEnv(t, path), nil
				}
				if perr != nil {
					res.Problem = perr.Error()
				}
			}
		}
	}
	list, err := keys.List(why)
	if err != nil {
		res.Problem = err.Error()
	}
	res.Keys = list
	return res, nil
}

// teamEnv lists the variables a team reads and the saved keys.
func teamEnv(t *config.Team, path string) *keyListResult {
	res := &keyListResult{Keychain: keys.Keychain(), Team: path}
	list, err := keys.List(teamKeyRefs(t))
	if err != nil {
		res.Problem = err.Error()
	}
	res.Keys = list
	return res
}

// teamKeyRefs names the environment variables a team reads credentials from,
// with the reason: api_key_env, MCP server references, the publishing token,
// and the known keys its backends can use.
func teamKeyRefs(t *config.Team) map[string]string {
	why := map[string]string{}
	note := func(name, reason string) {
		if name == "" {
			return
		}
		if _, ok := why[name]; !ok {
			why[name] = reason
		}
	}
	agents := append([]string(nil), t.AgentOrder...)
	if len(agents) == 0 {
		for n := range t.Agents {
			agents = append(agents, n)
		}
		sort.Strings(agents)
	}
	for _, n := range agents {
		if a := t.Agents[n]; a != nil && a.APIKeyEnv != "" {
			note(a.APIKeyEnv, fmt.Sprintf("needed by %s (agents.%s.api_key_env)", n, n))
		}
	}
	servers := make([]string, 0, len(t.MCPServers))
	for n := range t.MCPServers {
		servers = append(servers, n)
	}
	sort.Strings(servers)
	for _, n := range servers {
		if s := t.MCPServers[n]; s != nil {
			for _, ref := range s.EnvRefs() {
				note(ref, fmt.Sprintf("needed by the %s MCP server", n))
			}
		}
	}
	note(t.Publish.TokenEnv, "needed for publishing pull requests (publish.token_env)")
	byKey := map[string][]string{}
	for _, n := range agents {
		if a := t.Agents[n]; a != nil {
			for _, k := range keys.BackendKeys(a.Backend) {
				byKey[k] = append(byKey[k], n)
			}
		}
	}
	for k, names := range byKey {
		note(k, "this team's "+strings.Join(names, ", ")+" can use it")
	}
	return why
}

func printKeys(res *keyListResult) {
	if res.Problem != "" {
		eprintf("crew: %s\n", res.Problem)
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tSTATE\tFOR")
	for _, k := range res.Keys {
		state := "not set"
		switch {
		case k.Saved && k.Env:
			state = "saved (used instead of the environment's)"
		case k.Saved:
			state = "saved " + k.SavedAt.Local().Format(time.DateOnly)
		case k.Env:
			state = "environment"
		}
		what := k.Team
		if what == "" {
			what = k.UsedBy
		}
		fmt.Fprintf(w, "%s\t%s\t%s\n", k.Name, state, what)
	}
	_ = w.Flush()
	fmt.Printf("\nSaved keys live in the %s. Save one with: crew keys set NAME\n", res.Keychain)
}

// ---- editor API -----------------------------------------------------------

func (s *apiServer) keys(params json.RawMessage) (any, error) {
	var p struct {
		Repo string `json:"repo"`
		Team string `json:"team"`
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, errors.New("invalid params")
		}
	}
	return keyList(p.Repo, p.Team)
}

func (s *apiServer) setKey(params json.RawMessage) (any, error) {
	var p struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	}
	// The error never repeats the params: they hold the key.
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, errors.New("invalid params")
	}
	warn, err := keys.Save(p.Name, p.Value)
	if err != nil {
		return nil, err
	}
	return map[string]any{"name": p.Name, "keychain": keys.Keychain(), "warning": warn}, nil
}

func (s *apiServer) deleteKey(params json.RawMessage) (any, error) {
	var p struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, errors.New("invalid params")
	}
	if err := keys.Remove(p.Name); err != nil {
		return nil, err
	}
	return map[string]any{"name": p.Name}, nil
}
