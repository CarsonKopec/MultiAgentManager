package gemini

import (
	"slices"
	"testing"

	"crew/internal/adapter"
)

func TestParseModels(t *testing.T) {
	out := `Loaded cached credentials.
[warn] a notice in brackets before the list
[
  {"modelId":"auto","id":"auto","name":"auto","displayName":"Auto","description":"","contextLimits":{"inputTokens":1048576,"outputTokens":65536}},
  {"modelId":"gemini-2.5-pro","displayName":"gemini-2.5-pro","description":"","contextLimits":{"inputTokens":1048576,"outputTokens":65536}},
  {"modelId":"gemini-3.1-flash-lite","displayName":"Gemini 3.1 Flash Lite","contextLimits":{"inputTokens":1048576,"outputTokens":65536}}
]
`
	models, err := parseModels(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 3 {
		t.Fatalf("got %d models, want 3: %+v", len(models), models)
	}
	auto := models[0]
	if auto.ID != "auto" || !auto.Default || auto.Name != "Auto" || auto.About == "" || auto.Fit != nil {
		t.Errorf("auto = %+v", auto)
	}
	pro := models[1]
	if pro.Name != "" {
		t.Errorf("a display name equal to the id is kept: %q", pro.Name)
	}
	if pro.Context != 1048576 || pro.Output != 65536 {
		t.Errorf("limits = %d / %d", pro.Context, pro.Output)
	}
	if !slices.Equal(pro.Fit, []string{adapter.FitSupervisor, adapter.FitReviewer, adapter.FitWorker}) {
		t.Errorf("pro fit = %v", pro.Fit)
	}
	if lite := models[2]; lite.Name != "Gemini 3.1 Flash Lite" || !slices.Equal(lite.Fit, []string{adapter.FitSmall}) {
		t.Errorf("lite = %+v", lite)
	}
	if _, err := parseModels("Loaded cached credentials.\nnot json\n"); err == nil {
		t.Error("output without a list was accepted")
	}
}
