package adapter

import (
	"slices"
	"testing"
)

func TestFitByParams(t *testing.T) {
	for _, c := range []struct {
		params string
		want   []string
	}{
		{"70.6B", []string{FitSupervisor, FitWorker, FitReviewer}},
		{"32B", []string{FitSupervisor, FitWorker, FitReviewer}},
		{"14.8B", []string{FitWorker, FitResearcher}},
		{"8.0B", []string{FitSmall}},
		{"500M", []string{FitSmall}},
		{"", nil},
		{"unknown", nil},
	} {
		if got := FitByParams(c.params); !slices.Equal(got, c.want) {
			t.Errorf("FitByParams(%q) = %v, want %v", c.params, got, c.want)
		}
	}
}

func TestFitByWords(t *testing.T) {
	for _, c := range []struct {
		id, about string
		want      []string
	}{
		// Whole words: "gemini" holds "mini" but is not a small model.
		{"gemini-2.5-pro", "", []string{FitSupervisor, FitReviewer, FitWorker}},
		{"gemini-3.5-flash", "", []string{FitWorker, FitResearcher}},
		{"gemini-3.1-flash-lite", "", []string{FitSmall}},
		{"gpt-6.2-sol", "Fast, go-to model for coding and everyday work.", []string{FitWorker, FitResearcher}},
		{"gpt-6.1-terra", "Efficient model with visual understanding.", []string{FitSmall}},
		{"o-mini", "", []string{FitSmall}},
		{"frontier-x", "Our most capable model for complex work.", []string{FitSupervisor, FitReviewer, FitWorker}},
		{"grok-4", "", nil},
	} {
		if got := FitByWords(c.id, c.about); !slices.Equal(got, c.want) {
			t.Errorf("FitByWords(%q, %q) = %v, want %v", c.id, c.about, got, c.want)
		}
	}
}

func TestFitByEffort(t *testing.T) {
	for _, c := range []struct {
		id   string
		want []string
	}{
		{"gemini-4-hydrogen-xhigh", []string{FitSupervisor, FitReviewer, FitWorker}},
		{"gemini-4-hydrogen-high", []string{FitSupervisor, FitReviewer, FitWorker}},
		{"gemini-4-hydrogen-medium", []string{FitWorker, FitResearcher}},
		{"gemini-4-hydrogen-low", []string{FitSmall}},
		{"gemini-4-hydrogen", nil},
	} {
		if got := FitByEffort(c.id); !slices.Equal(got, c.want) {
			t.Errorf("FitByEffort(%q) = %v, want %v", c.id, got, c.want)
		}
	}
}
