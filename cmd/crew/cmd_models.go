// The models each backend offers, for the settings editors' model lists and
// `crew models`. Each backend lists its own (Codex's app-server, `gemini
// models`, `agy models`, Ollama's installed models, the xAI API); Claude
// Code has no such command, so crew lists its aliases. Lists are cached in
// the crew home so the settings page opens at once.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"crew/internal/adapter"
	"crew/internal/config"
	"crew/internal/runner"
)

// backendModels is one backend's model list.
type backendModels struct {
	Models    []adapter.Model `json:"models"`
	Source    string          `json:"source,omitempty"`
	FetchedAt time.Time       `json:"fetched_at"`
	// Problem says why the list could not be read (not installed, signed
	// out, unreachable); the editor then takes any model name.
	Problem string `json:"problem,omitempty"`
	// Endpoint is the address listed, for backends that have one.
	Endpoint string `json:"endpoint,omitempty"`
}

const (
	modelsFresh       = 6 * time.Hour
	modelsProblemKeep = 10 * time.Minute
)

var modelsMu sync.Mutex

func modelsCachePath() string { return filepath.Join(runner.Home(), "cache", "models.json") }

func readModelsCache() map[string]*backendModels {
	out := map[string]*backendModels{}
	if b, err := os.ReadFile(modelsCachePath()); err == nil {
		_ = json.Unmarshal(b, &out)
	}
	return out
}

func writeModelsCache(c map[string]*backendModels) {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return
	}
	p := modelsCachePath()
	if os.MkdirAll(filepath.Dir(p), 0o755) == nil {
		tmp := p + ".tmp"
		if os.WriteFile(tmp, b, 0o644) == nil {
			_ = os.Rename(tmp, p)
		}
	}
}

// listedBackends are the backends that have models to pick from.
func listedBackends() []string {
	return slices.DeleteFunc(slices.Clone(config.Backends), func(b string) bool {
		return b == config.BackendMock || b == config.BackendCodeRabbit
	})
}

// agentFor is the agent whose settings (endpoint, key variable) a backend's
// list is read with: the team's first agent on it, or the defaults.
func agentFor(team *config.Team, backend string) config.Agent {
	if team != nil {
		for _, n := range team.AgentOrder {
			if a := team.Agents[n]; a != nil && a.Backend == backend {
				return *a
			}
		}
	}
	a := config.Agent{Backend: backend}
	switch backend {
	case config.BackendOllama:
		a.Endpoint = config.DefaultOllamaEndpoint
	case config.BackendGrok:
		a.Endpoint, a.APIKeyEnv = config.DefaultGrokEndpoint, "XAI_API_KEY"
	}
	return a
}

// modelCatalog returns each backend's models. cachedOnly answers from the
// cache (and from lists that need no command) without running anything;
// refresh lists every backend again.
func modelCatalog(ctx context.Context, team *config.Team, refresh, cachedOnly bool) map[string]*backendModels {
	return modelCatalogOf(ctx, team, refresh, cachedOnly, nil)
}

// modelCatalogOf is modelCatalog for some backends only (nil: all of them).
func modelCatalogOf(ctx context.Context, team *config.Team, refresh, cachedOnly bool, only []string) map[string]*backendModels {
	modelsMu.Lock()
	cache := readModelsCache()
	modelsMu.Unlock()
	out := map[string]*backendModels{}
	fetched := map[string]*backendModels{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, b := range listedBackends() {
		if only != nil && !slices.Contains(only, b) {
			continue
		}
		ad, err := adapter.Get(b)
		lister, ok := ad.(adapter.ModelLister)
		if err != nil || !ok {
			continue
		}
		a := agentFor(team, b)
		c := cache[b]
		// Claude Code's list is built in: nothing to run.
		instant := b == config.BackendClaude
		usable := c != nil && c.Endpoint == a.Endpoint
		keep := modelsFresh
		if usable && c.Problem != "" {
			keep = modelsProblemKeep
		}
		fresh := usable && time.Since(c.FetchedAt) < keep
		switch {
		case instant:
		case usable && (cachedOnly || (fresh && !refresh)):
			out[b] = c
			continue
		case cachedOnly:
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			models, source, err := lister.ListModels(ctx, a)
			bm := &backendModels{Models: models, Source: source, FetchedAt: time.Now().UTC(), Endpoint: a.Endpoint}
			if err != nil {
				bm.Problem = err.Error()
				// A list that worked before stays useful while the backend is
				// unreachable.
				if usable && c.Problem == "" {
					bm.Models, bm.Source = c.Models, c.Source+" (from "+c.FetchedAt.Local().Format("Jan 2 15:04")+")"
				}
			}
			mu.Lock()
			out[b] = bm
			if !instant {
				fetched[b] = bm
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	if len(fetched) > 0 {
		modelsMu.Lock()
		cur := readModelsCache()
		for b, bm := range fetched {
			cur[b] = bm
		}
		writeModelsCache(cur)
		modelsMu.Unlock()
	}
	return out
}

// teamForModels reads a repository's team for its endpoints and key
// variables; nil when there is none or it does not parse.
func teamForModels(p teamParams) *config.Team {
	path, err := teamPath(p)
	if err != nil {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	team, _ := config.Parse(data, path)
	return team
}

// models answers the API's models method: {repo?, path?, refresh?}.
func (s *apiServer) models(params json.RawMessage) (any, error) {
	var p struct {
		teamParams
		Refresh bool `json:"refresh"`
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, fmt.Errorf("invalid params: %w", err)
		}
	}
	var team *config.Team
	if p.Repo != "" || p.Path != "" {
		team = teamForModels(p.teamParams)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	return modelCatalog(ctx, team, p.Refresh, false), nil
}

// cmdModels prints the models each backend offers.
func cmdModels(args []string) error {
	fs := flag.NewFlagSet("models", flag.ContinueOnError)
	refresh := fs.Bool("refresh", false, "")
	asJSON := fs.Bool("json", false, "")
	file := fs.String("team", "", "")
	// Backends and flags in any order.
	var only []string
	for {
		if err := fs.Parse(args); err != nil {
			return usageErr("%v", err)
		}
		if fs.NArg() == 0 {
			break
		}
		only = append(only, fs.Arg(0))
		args = fs.Args()[1:]
	}
	for _, b := range only {
		if !slices.Contains(listedBackends(), b) {
			return usageErr("unknown backend %q (%s)", b, strings.Join(listedBackends(), ", "))
		}
	}
	wd, _ := os.Getwd()
	team := teamForModels(teamParams{Repo: wd, Path: *file})
	cat := modelCatalog(context.Background(), team, *refresh, false)
	if len(only) > 0 {
		for b := range cat {
			if !slices.Contains(only, b) {
				delete(cat, b)
			}
		}
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(cat)
	}
	for _, b := range listedBackends() {
		bm := cat[b]
		if bm == nil {
			continue
		}
		fmt.Printf("%s", b)
		if bm.Source != "" {
			fmt.Printf("  (%s)", bm.Source)
		}
		fmt.Println()
		if bm.Problem != "" {
			fmt.Printf("  %s\n", bm.Problem)
		}
		for _, m := range bm.Models {
			fmt.Printf("  %-28s %s\n", m.ID, modelSummary(m))
		}
		fmt.Println()
	}
	if len(cat) == 0 {
		return errors.New("no backend listed any models")
	}
	return nil
}

// modelSummary is a model's one-line description for the terminal.
func modelSummary(m adapter.Model) string {
	var parts []string
	if m.Name != "" && m.Name != m.ID {
		parts = append(parts, m.Name)
	}
	if m.Default {
		parts = append(parts, "default")
	}
	if m.Context > 0 {
		parts = append(parts, tokens(m.Context)+" context")
	}
	if m.PriceIn > 0 || m.PriceOut > 0 {
		parts = append(parts, fmt.Sprintf("$%s / $%s per M tokens", price(m.PriceIn), price(m.PriceOut)))
	}
	if m.Params != "" {
		parts = append(parts, strings.TrimSpace(m.Params+" "+m.Quant))
	}
	if m.Tools != nil && !*m.Tools {
		parts = append(parts, "no tool calling")
	}
	if len(m.Fit) > 0 {
		parts = append(parts, "suits "+strings.Join(fitWords(m.Fit), ", "))
	}
	return strings.Join(parts, " · ")
}

func fitWords(fit []string) []string {
	words := map[string]string{adapter.FitSupervisor: "supervisors", adapter.FitWorker: "large workers", adapter.FitSmall: "small workers",
		adapter.FitReviewer: "reviewers", adapter.FitResearcher: "researchers"}
	var out []string
	for _, f := range fit {
		if w := words[f]; w != "" {
			out = append(out, w)
		}
	}
	return out
}

// tokens writes a token count the way providers do: 1M, 128K, 64K.
func tokens(n int) string {
	switch {
	case n >= 1<<20 && n%(1<<20) == 0:
		return fmt.Sprintf("%dM", n>>20)
	case n >= 1_000_000:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(n)/1_000_000), ".0") + "M"
	case n >= 1000 && n%1000 == 0:
		return fmt.Sprintf("%dK", n/1000)
	case n >= 1024 && n%1024 == 0:
		return fmt.Sprintf("%dK", n/1024)
	case n >= 1000:
		return fmt.Sprintf("%dK", n/1000)
	}
	return fmt.Sprint(n)
}

// price writes dollars: 4, 0.10, 2.50.
func price(p float64) string {
	if p == float64(int(p)) {
		return fmt.Sprint(int(p))
	}
	return fmt.Sprintf("%.2f", p)
}
