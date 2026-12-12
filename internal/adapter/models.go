package adapter

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"crew/internal/config"
)

// Model is one model a backend offers, as the settings editor lists it.
// Numbers that are not known are zero.
type Model struct {
	// ID is the value written to an agent's model field.
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	// About is what the model is for: the provider's own description when
	// it gives one, otherwise crew's.
	About string `json:"about,omitempty"`
	// Context and Output are token limits.
	Context int `json:"context,omitempty"`
	Output  int `json:"output,omitempty"`
	// PriceIn and PriceOut are API prices in USD per million tokens.
	PriceIn  float64 `json:"price_in,omitempty"`
	PriceOut float64 `json:"price_out,omitempty"`
	// Efforts are the reasoning efforts the model takes.
	Efforts []string `json:"efforts,omitempty"`
	// Local models: parameter count, quantization and size on disk.
	Params string `json:"params,omitempty"`
	Quant  string `json:"quant,omitempty"`
	Disk   string `json:"disk,omitempty"`
	// Tools is false when the model cannot call tools (and so cannot fill
	// a crew role); nil when unknown.
	Tools *bool `json:"tools,omitempty"`
	// Fit names the parts of a team the model suits: supervisor, worker
	// (a large worker), small (a small worker), reviewer, researcher.
	Fit []string `json:"fit,omitempty"`
	// Default marks the model the backend uses when none is set.
	Default bool   `json:"default,omitempty"`
	Note    string `json:"note,omitempty"`
}

// ModelLister is implemented by adapters that can list the models open to
// this machine's install or account. Listing never runs a model turn.
type ModelLister interface {
	// ListModels returns the models and where the list came from (a
	// command, an endpoint, or crew's built-in list).
	ListModels(ctx context.Context, agent config.Agent) ([]Model, string, error)
}

// Team parts a model may suit.
const (
	FitSupervisor = "supervisor"
	FitWorker     = "worker"
	FitSmall      = "small"
	FitReviewer   = "reviewer"
	FitResearcher = "researcher"
)

var paramsRe = regexp.MustCompile(`(?i)^\s*([0-9]+(?:\.[0-9]+)?)\s*([BM])`)

// FitByParams suggests team parts for a local model from its parameter
// count ("8.0B", "70B", "500M").
func FitByParams(params string) []string {
	m := paramsRe.FindStringSubmatch(params)
	if m == nil {
		return nil
	}
	n, _ := strconv.ParseFloat(m[1], 64)
	if strings.EqualFold(m[2], "M") {
		n /= 1000
	}
	switch {
	case n >= 30:
		return []string{FitSupervisor, FitWorker, FitReviewer}
	case n >= 12:
		return []string{FitWorker, FitResearcher}
	default:
		return []string{FitSmall}
	}
}

// FitByWords suggests team parts from a model's name and description, for
// lists that give no guidance of their own. It returns nil when nothing in
// them says.
func FitByWords(id, about string) []string {
	s := strings.ToLower(id + " " + about)
	words := map[string]bool{}
	for _, w := range strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		words[w] = true
	}
	// Whole words, so that "gemini" is not "mini"; phrases as written.
	has := func(ws ...string) bool {
		for _, w := range ws {
			if words[w] || (strings.ContainsAny(w, " -") && strings.Contains(s, w)) {
				return true
			}
		}
		return false
	}
	switch {
	case has("lite", "mini", "nano", "efficient", "small", "haiku"):
		return []string{FitSmall}
	case has("complex", "frontier", "most capable", "hardest", "pro", "opus", "flagship"):
		return []string{FitSupervisor, FitReviewer, FitWorker}
	case has("go-to", "everyday", "coding", "flash", "fast", "sonnet"):
		return []string{FitWorker, FitResearcher}
	}
	return nil
}

// FitByEffort suggests team parts from an effort baked into a model's name
// (Antigravity's gemini-…-high and the like).
func FitByEffort(id string) []string {
	switch {
	case strings.HasSuffix(id, "-xhigh"), strings.HasSuffix(id, "-high"), strings.HasSuffix(id, "-max"):
		return []string{FitSupervisor, FitReviewer, FitWorker}
	case strings.HasSuffix(id, "-medium"):
		return []string{FitWorker, FitResearcher}
	case strings.HasSuffix(id, "-low"), strings.HasSuffix(id, "-minimal"):
		return []string{FitSmall}
	}
	return nil
}
