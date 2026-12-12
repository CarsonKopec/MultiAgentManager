package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"crew/internal/adapter"
	"crew/internal/config"
)

// freshCache stands in for every backend that would run a command or call
// an API, so a test lists nothing live unless it says so.
func freshCache(t *testing.T, override map[string]*backendModels) {
	t.Helper()
	c := map[string]*backendModels{}
	for _, b := range listedBackends() {
		if b == config.BackendClaude {
			continue
		}
		c[b] = &backendModels{Models: []adapter.Model{{ID: b + "-cached"}}, Source: "cached " + b, FetchedAt: time.Now().UTC(),
			Endpoint: agentFor(nil, b).Endpoint}
	}
	for b, bm := range override {
		c[b] = bm
	}
	writeModelsCache(c)
}

func TestModelCatalogUsesTheCache(t *testing.T) {
	t.Setenv("CREW_HOME", t.TempDir())
	freshCache(t, nil)
	cat := modelCatalog(context.Background(), nil, false, false)
	for _, b := range listedBackends() {
		bm := cat[b]
		if bm == nil {
			t.Fatalf("%s missing from %v", b, cat)
		}
		if b == config.BackendClaude {
			if len(bm.Models) == 0 || bm.Models[0].PriceIn == 0 {
				t.Errorf("claude-code list = %+v", bm.Models)
			}
			continue
		}
		if bm.Source != "cached "+b || len(bm.Models) != 1 || bm.Models[0].ID != b+"-cached" {
			t.Errorf("%s was listed again instead of read from the cache: %+v", b, bm)
		}
	}
}

func TestModelCatalogCachedOnly(t *testing.T) {
	t.Setenv("CREW_HOME", t.TempDir())
	// Nothing cached: only the built-in list, and nothing runs.
	cat := modelCatalog(context.Background(), nil, false, true)
	if len(cat) != 1 || cat[config.BackendClaude] == nil {
		t.Errorf("cached only with no cache = %v", cat)
	}
	// A list read for another endpoint is not this team's.
	freshCache(t, map[string]*backendModels{config.BackendOllama: {Models: []adapter.Model{{ID: "x"}}, FetchedAt: time.Now().UTC(), Endpoint: "http://elsewhere:11434"}})
	cat = modelCatalog(context.Background(), nil, false, true)
	if cat[config.BackendOllama] != nil {
		t.Errorf("another endpoint's list was used: %+v", cat[config.BackendOllama])
	}
	if cat[config.BackendGrok] == nil {
		t.Error("a cached list was left out")
	}
}

func TestModelCatalogListsAgainAfterAProblem(t *testing.T) {
	t.Setenv("CREW_HOME", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			_, _ = w.Write([]byte(`{"models":[{"name":"qwen3:32b","details":{"parameter_size":"32B"}}]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	team := &config.Team{Agents: map[string]*config.Agent{"local": {Backend: config.BackendOllama, Endpoint: srv.URL}}, AgentOrder: []string{"local"}}
	// Ollama was down ten minutes ago: a problem is kept only briefly.
	freshCache(t, map[string]*backendModels{config.BackendOllama: {Problem: "Ollama is not running", FetchedAt: time.Now().Add(-20 * time.Minute).UTC(), Endpoint: srv.URL}})
	cat := modelCatalog(context.Background(), team, false, false)
	bm := cat[config.BackendOllama]
	if bm == nil || bm.Problem != "" || len(bm.Models) != 1 || bm.Models[0].ID != "qwen3:32b" {
		t.Fatalf("ollama = %+v", bm)
	}
	// The new list is cached for the next page.
	if c := readModelsCache()[config.BackendOllama]; c == nil || len(c.Models) != 1 {
		t.Errorf("cache = %+v", c)
	}
}

func TestModelCatalogKeepsTheLastListWhenUnreachable(t *testing.T) {
	t.Setenv("CREW_HOME", t.TempDir())
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	team := &config.Team{Agents: map[string]*config.Agent{"local": {Backend: config.BackendOllama, Endpoint: url}}, AgentOrder: []string{"local"}}
	freshCache(t, map[string]*backendModels{config.BackendOllama: {Models: []adapter.Model{{ID: "llama3"}}, Source: "installed at " + url,
		FetchedAt: time.Now().Add(-7 * time.Hour).UTC(), Endpoint: url}})
	bm := modelCatalog(context.Background(), team, false, false)[config.BackendOllama]
	if bm == nil || bm.Problem == "" {
		t.Fatalf("ollama = %+v", bm)
	}
	if len(bm.Models) != 1 || bm.Models[0].ID != "llama3" || !strings.Contains(bm.Source, "(from ") {
		t.Errorf("the last list was not kept: %+v", bm)
	}
}

func TestModelNumbers(t *testing.T) {
	for n, want := range map[int]string{1_000_000: "1M", 1 << 20: "1M", 2_000_000: "2M", 1_500_000: "1.5M", 128_000: "128K", 65536: "64K", 40960: "40K", 8192: "8K", 512: "512"} {
		if got := tokens(n); got != want {
			t.Errorf("tokens(%d) = %q, want %q", n, got, want)
		}
	}
	for p, want := range map[float64]string{4: "4", 40: "40", 0.1: "0.10", 2.5: "2.50"} {
		if got := price(p); got != want {
			t.Errorf("price(%v) = %q, want %q", p, got, want)
		}
	}
	no := false
	s := modelSummary(adapter.Model{ID: "opus", Name: "Claude Opus 5.5", Default: true, Context: 1_000_000, PriceIn: 4, PriceOut: 20,
		Tools: &no, Fit: []string{adapter.FitSupervisor, adapter.FitSmall}})
	for _, part := range []string{"Claude Opus 5.5", "default", "1M context", "$4 / $20 per M tokens", "no tool calling", "suits supervisors, small workers"} {
		if !strings.Contains(s, part) {
			t.Errorf("summary %q lacks %q", s, part)
		}
	}
}
