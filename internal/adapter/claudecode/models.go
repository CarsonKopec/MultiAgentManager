package claudecode

import (
	"context"

	"crew/internal/adapter"
	"crew/internal/config"
)

// ClaudeModelsAsOf dates the built-in list: Claude Code has no command
// that lists models, so crew lists its aliases, which follow the newest
// model of each family, with Anthropic's published API prices.
const ClaudeModelsAsOf = "December 2026"

// ListModels lists Claude Code's model aliases.
func (c *Claude) ListModels(ctx context.Context, a config.Agent) ([]adapter.Model, string, error) {
	return []adapter.Model{
		{ID: "fable", Name: "Claude Fable 5.2", Context: 1_000_000, Output: 128_000, PriceIn: 8, PriceOut: 40,
			About: "Anthropic's most capable model, for the hardest and longest-running work.",
			Fit:   []string{adapter.FitSupervisor, adapter.FitReviewer},
			Note:  "Not every plan includes it; on some it uses usage credits."},
		{ID: "opus", Name: "Claude Opus 5.5", Context: 1_000_000, Output: 128_000, PriceIn: 4, PriceOut: 20, Default: true,
			About: "The recommended starting point for complex, multi-step coding work.",
			Fit:   []string{adapter.FitSupervisor, adapter.FitReviewer, adapter.FitWorker}},
		{ID: "sonnet", Name: "Claude Sonnet 5.5", Context: 1_000_000, Output: 128_000, PriceIn: 2, PriceOut: 10,
			About: "Fast and capable, for everyday, well-scoped coding.",
			Fit:   []string{adapter.FitWorker, adapter.FitResearcher}},
		{ID: "haiku", Name: "Claude Haiku 5.5", Context: 1_000_000, Output: 128_000, PriceIn: 0.10, PriceOut: 0.50,
			About: "Fast and inexpensive, for simple, contained tasks.",
			Fit:   []string{adapter.FitSmall},
			Note:  "The price is for prompts up to 100K tokens; $0.50 / $2.50 beyond."},
	}, "Claude Code's model aliases (as of " + ClaudeModelsAsOf + ")", nil
}
