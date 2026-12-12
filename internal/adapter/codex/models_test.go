package codex

import (
	"encoding/json"
	"slices"
	"testing"

	"crew/internal/adapter"
)

func TestParseModelList(t *testing.T) {
	raw := json.RawMessage(`{"data":[
		{"id":"gpt-6.2-sol","model":"gpt-6.2-sol","displayName":"GPT-6.2-Sol","description":"Fast, go-to model for coding and everyday work.","hidden":false,"isDefault":true,
		 "supportedReasoningEfforts":[{"reasoningEffort":"low"},{"reasoningEffort":"medium"},{"reasoningEffort":"high"}]},
		{"id":"internal-x","model":"internal-x","displayName":"Internal","hidden":true},
		{"id":"gpt-6.1-terra","displayName":"GPT-6.1 Terra","description":"Efficient model for visual understanding and computer use."}
	],"nextCursor":null}`)
	models, err := parseModelList(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 {
		t.Fatalf("got %d models, want 2 (hidden ones skipped): %+v", len(models), models)
	}
	sol := models[0]
	if sol.ID != "gpt-6.2-sol" || sol.Name != "GPT-6.2-Sol" || !sol.Default || sol.About == "" {
		t.Errorf("first model = %+v", sol)
	}
	if !slices.Equal(sol.Efforts, []string{"low", "medium", "high"}) {
		t.Errorf("efforts = %v", sol.Efforts)
	}
	if !slices.Equal(sol.Fit, []string{adapter.FitWorker, adapter.FitResearcher}) {
		t.Errorf("fit = %v", sol.Fit)
	}
	// The id stands in when model is missing.
	if terra := models[1]; terra.ID != "gpt-6.1-terra" || terra.Default || !slices.Equal(terra.Fit, []string{adapter.FitSmall}) {
		t.Errorf("second model = %+v", terra)
	}
	if _, err := parseModelList(json.RawMessage(`"nope"`)); err == nil {
		t.Error("a malformed result was accepted")
	}
}
