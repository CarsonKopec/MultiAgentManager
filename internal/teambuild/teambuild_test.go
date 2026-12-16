package teambuild

import (
	"strings"
	"testing"

	"crew/internal/adapter"
	"crew/internal/config"
)

func yes() *bool { t := true; return &t }
func no() *bool  { f := false; return &f }

// catalog is a machine with Claude Code's built-in list, Gemini CLI's list
// without prices, and three local models, one of which cannot call tools.
var catalog = Catalog{
	config.BackendClaude: {
		{ID: "fable", PriceIn: 8, PriceOut: 40, Fit: []string{"supervisor", "reviewer"}},
		{ID: "opus", PriceIn: 4, PriceOut: 20, Default: true, Fit: []string{"supervisor", "reviewer", "worker"}},
		{ID: "sonnet", PriceIn: 2, PriceOut: 10, Fit: []string{"worker", "researcher"}},
		{ID: "haiku", PriceIn: 0.1, PriceOut: 0.5, Fit: []string{"small"}},
	},
	config.BackendGemini: {
		{ID: "auto", Default: true},
		{ID: "gemini-2.5-pro", Fit: []string{"supervisor", "reviewer", "worker"}},
		{ID: "gemini-3.5-flash", Fit: []string{"worker", "researcher"}},
		{ID: "gemini-3.1-flash-lite", Fit: []string{"small"}},
	},
	config.BackendOllama: {
		{ID: "llama3.3:70b", Fit: adapter.FitByParams("70.6B"), Tools: yes()},
		{ID: "qwen3:8b", Fit: adapter.FitByParams("8.2B"), Tools: yes()},
		{ID: "gemma:2b", Fit: adapter.FitByParams("2B"), Tools: no()},
	},
}

func TestPresetModels(t *testing.T) {
	cases := []struct{ preset, backend, kind, want string }{
		// Lowest token usage: the cheapest model, whatever the part.
		{"lowest-tokens", config.BackendClaude, KindSupervisor, "haiku"},
		{"lowest-tokens", config.BackendClaude, KindReviewer, "haiku"},
		// Balanced: the cheapest model that suits the part.
		{"balanced", config.BackendClaude, KindSupervisor, "opus"},
		{"balanced", config.BackendClaude, KindWorker, "sonnet"},
		{"balanced", config.BackendClaude, KindSmall, "haiku"},
		{"balanced", config.BackendClaude, KindReviewer, "opus"},
		{"balanced", config.BackendClaude, KindResearcher, "sonnet"},
		// Best quality: the default where it suits, else the strongest that does.
		{"best-quality", config.BackendClaude, KindSupervisor, "opus"},
		{"best-quality", config.BackendClaude, KindWorker, "opus"},
		{"best-quality", config.BackendClaude, KindSmall, "haiku"},
		{"best-quality", config.BackendClaude, KindResearcher, "sonnet"},
		// A list without prices: Balanced takes a model no stronger than the
		// part needs, Best quality the strongest that suits it (lists name
		// those first), Lowest token usage the one for small work.
		{"balanced", config.BackendGemini, KindSupervisor, "gemini-2.5-pro"},
		{"balanced", config.BackendGemini, KindWorker, "gemini-3.5-flash"},
		{"balanced", config.BackendGemini, KindResearcher, "gemini-3.5-flash"},
		{"balanced", config.BackendGemini, KindSmall, "gemini-3.1-flash-lite"},
		{"best-quality", config.BackendGemini, KindWorker, "gemini-2.5-pro"},
		{"best-quality", config.BackendGemini, KindSmall, "gemini-3.1-flash-lite"},
		{"lowest-tokens", config.BackendGemini, KindSupervisor, "gemini-3.1-flash-lite"},
		// Local models have no prices: they go by what suits the part, and
		// one that cannot call tools is never chosen.
		{"local-only", config.BackendOllama, KindSupervisor, "llama3.3:70b"},
		{"local-only", config.BackendOllama, KindWorker, "llama3.3:70b"},
		{"local-only", config.BackendOllama, KindSmall, "qwen3:8b"},
		{"lowest-tokens", config.BackendOllama, KindSupervisor, "qwen3:8b"},
		// Nothing listed: the backend's own default (Codex), or the user's
		// choice where a model is required (Grok).
		{"balanced", config.BackendCodex, KindWorker, ""},
		{"balanced", config.BackendGrok, KindWorker, ""},
		{"balanced", config.BackendCodeRabbit, KindReviewer, ""},
	}
	for _, c := range cases {
		p, _ := Find(c.preset)
		if got := p.Model(c.backend, c.kind, catalog); got != c.want {
			t.Errorf("%s %s %s: got %q, want %q", c.preset, c.backend, c.kind, got, c.want)
		}
	}
}

// Every preset, as it comes, builds a team crew accepts, whose agents have
// the preset's models and effort.
func TestEveryPresetBuilds(t *testing.T) {
	t.Setenv("CREW_ALLOW_LOCAL_EXEC", "")
	for _, p := range Presets {
		s, err := Fill(Spec{Preset: p.ID}, catalog)
		if err != nil {
			t.Fatal(err)
		}
		out, err := Build(s)
		if err != nil {
			t.Fatalf("%s: %v\n%s", p.ID, err, out)
		}
		team, err := config.Parse(out, "team.yaml")
		if err != nil {
			t.Fatalf("%s: %v", p.ID, err)
		}
		want := 0
		for _, n := range p.Counts {
			want += n
		}
		if len(team.AgentOrder) != want {
			t.Errorf("%s: %d agents, want %d: %v", p.ID, len(team.AgentOrder), want, team.AgentOrder)
		}
		for _, name := range team.AgentOrder {
			a := team.Agents[name]
			if a.Backend != p.Backend {
				t.Errorf("%s: %s runs on %s, want %s", p.ID, name, a.Backend, p.Backend)
			}
			if a.Model == "" {
				t.Errorf("%s: %s has no model", p.ID, name)
			}
			if e := p.Effort(a.Backend); a.Effort != e {
				t.Errorf("%s: %s effort %q, want %q", p.ID, name, a.Effort, e)
			}
		}
	}
}

func TestBuildNamesAndShape(t *testing.T) {
	s := Spec{Preset: "balanced", Agents: []Agent{
		{Kind: KindReviewer, Backend: config.BackendCodeRabbit},
		{Kind: KindWorker, Backend: config.BackendCodex},
		{Kind: KindSupervisor},
		{Kind: KindWorker, Backend: config.BackendClaude, Model: "opus"},
		{Kind: KindSmall},
		{Kind: KindSmall, Name: "docs"},
		{Kind: KindReviewer, Backend: config.BackendGemini, Model: "pro"},
	}}
	s, err := Fill(s, catalog)
	if err != nil {
		t.Fatal(err)
	}
	out, err := Build(s)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	team, err := config.Parse(out, "team.yaml")
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(team.AgentOrder, " ")
	if want := "supervisor worker-1 worker-2 helper-1 docs reviewer-1 reviewer-2"; got != want {
		t.Errorf("agents %q, want %q", got, want)
	}
	check := func(name, backend, model, size string) {
		t.Helper()
		a := team.Agents[name]
		if a == nil {
			t.Fatalf("no agent %s in\n%s", name, out)
		}
		if a.Backend != backend || a.Model != model || (size != "" && a.Size != size) {
			t.Errorf("%s: %s/%s/%s, want %s/%s/%s", name, a.Backend, a.Model, a.Size, backend, model, size)
		}
	}
	check("supervisor", config.BackendClaude, "opus", "")
	check("worker-1", config.BackendCodex, "", "large")
	check("worker-2", config.BackendClaude, "opus", "large")
	check("helper-1", config.BackendClaude, "haiku", "small")
	check("docs", config.BackendClaude, "haiku", "small")
	check("reviewer-1", config.BackendCodeRabbit, "", "")
	check("reviewer-2", config.BackendGemini, "pro", "")
	if !strings.Contains(string(out), "# crew team configuration") || !strings.Contains(string(out), "Preset: Balanced.") {
		t.Errorf("the file has no header:\n%s", out)
	}
}

func TestBuildRefuses(t *testing.T) {
	cases := []struct {
		name string
		spec Spec
		want string
	}{
		{"unknown preset", Spec{Preset: "cheap"}, "unknown preset"},
		{"no reviewer", Spec{Preset: "balanced", Agents: []Agent{{Kind: KindSupervisor}, {Kind: KindWorker}}}, "0 reviewer agents"},
		{"too many supervisors", Spec{Preset: "balanced", Agents: []Agent{{Kind: KindSupervisor}, {Kind: KindSupervisor}, {Kind: KindSupervisor}, {Kind: KindSupervisor}, {Kind: KindWorker}, {Kind: KindReviewer}}}, "4 supervisor agents"},
		{"coderabbit worker", Spec{Preset: "balanced", Agents: []Agent{{Kind: KindSupervisor}, {Kind: KindWorker, Backend: config.BackendCodeRabbit}, {Kind: KindReviewer}}}, "only reviews code"},
		{"cloud AI in local only", Spec{Preset: "local-only", Agents: []Agent{{Kind: KindSupervisor}, {Kind: KindWorker, Backend: config.BackendClaude}, {Kind: KindReviewer}}}, "uses only ollama"},
		{"grok with no model", Spec{Preset: "balanced", Agents: []Agent{{Kind: KindSupervisor, Backend: config.BackendGrok}, {Kind: KindWorker}, {Kind: KindReviewer}}}, "grok needs a model"},
		{"same name twice", Spec{Preset: "balanced", Agents: []Agent{{Kind: KindSupervisor}, {Kind: KindWorker, Name: "a"}, {Kind: KindReviewer, Name: "a"}}}, "two agents are named a"},
		{"bad name", Spec{Preset: "balanced", Agents: []Agent{{Kind: KindSupervisor}, {Kind: KindWorker, Name: "my worker"}, {Kind: KindReviewer}}}, "not a valid name"},
		{"bad model", Spec{Preset: "balanced", Agents: []Agent{{Kind: KindSupervisor, Model: "gpt-9"}, {Kind: KindWorker}, {Kind: KindReviewer}}}, "would not be valid"},
	}
	for _, c := range cases {
		s, err := Fill(c.spec, catalog)
		if err == nil {
			_, err = Build(s)
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error with %q", c.name, err, c.want)
		}
	}
}

func TestScalar(t *testing.T) {
	for in, want := range map[string]string{"haiku": "haiku", "qwen3:8b": `"qwen3:8b"`, "gpt-5.1-codex": "gpt-5.1-codex", "no": `"no"`, "7b": `"7b"`} {
		if got := scalar(in); got != want {
			t.Errorf("scalar(%q) = %s, want %s", in, got, want)
		}
	}
}
