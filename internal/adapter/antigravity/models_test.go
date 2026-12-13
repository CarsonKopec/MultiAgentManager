package antigravity

import (
	"slices"
	"testing"

	"crew/internal/adapter"
)

func TestParseModels(t *testing.T) {
	lines := []string{
		"Fetching available models...",
		"",
		"gemini-4-hydrogen-high\tGemini 4 Hydrogen (High)",
		"gemini-4-hydrogen-low\tGemini 4 Hydrogen (Low)",
		"gemini-5-nano  Gemini 5 Nano",
		"Done",
	}
	models := parseModels(lines)
	if len(models) != 3 {
		t.Fatalf("got %d models, want 3: %+v", len(models), models)
	}
	if m := models[0]; m.ID != "gemini-4-hydrogen-high" || m.Name != "Gemini 4 Hydrogen (High)" ||
		!slices.Equal(m.Fit, []string{adapter.FitSupervisor, adapter.FitReviewer, adapter.FitWorker}) {
		t.Errorf("high = %+v", m)
	}
	if m := models[1]; !slices.Equal(m.Fit, []string{adapter.FitSmall}) {
		t.Errorf("low fit = %v", m.Fit)
	}
	// No effort in the name: the words decide.
	if m := models[2]; m.ID != "gemini-5-nano" || !slices.Equal(m.Fit, []string{adapter.FitSmall}) {
		t.Errorf("nano = %+v", m)
	}
}
