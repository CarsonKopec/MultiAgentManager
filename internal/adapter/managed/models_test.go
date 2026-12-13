package managed

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"crew/internal/adapter"
	"crew/internal/config"
)

func TestOllamaListModels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			_, _ = w.Write([]byte(`{"models":[
				{"name":"qwen3:32b","size":20000000000,"details":{"family":"qwen3","parameter_size":"32.8B","quantization_level":"Q4_K_M"}},
				{"name":"llama3:latest","size":4700000000,"details":{"family":"llama","parameter_size":"8.0B","quantization_level":"Q4_0"}}]}`))
		case "/api/show":
			var req struct {
				Model string `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Model == "qwen3:32b" {
				_, _ = w.Write([]byte(`{"capabilities":["completion","tools"],"model_info":{"qwen3.context_length":40960}}`))
			} else {
				_, _ = w.Write([]byte(`{"capabilities":["completion"],"model_info":{"llama.context_length":8192}}`))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	models, source, err := (&Ollama{}).ListModels(context.Background(), config.Agent{Endpoint: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(source, srv.URL) {
		t.Errorf("source = %q", source)
	}
	if len(models) != 2 {
		t.Fatalf("got %d models: %+v", len(models), models)
	}
	// Sorted by name; ":latest" is dropped.
	llama, qwen := models[0], models[1]
	if llama.ID != "llama3" || qwen.ID != "qwen3:32b" {
		t.Fatalf("ids = %q, %q", llama.ID, qwen.ID)
	}
	if qwen.Params != "32.8B" || qwen.Quant != "Q4_K_M" || qwen.Disk != "20.0 GB" || qwen.Context != 40960 {
		t.Errorf("qwen = %+v", qwen)
	}
	if qwen.Tools == nil || !*qwen.Tools || !slices.Equal(qwen.Fit, []string{adapter.FitSupervisor, adapter.FitWorker, adapter.FitReviewer}) {
		t.Errorf("qwen tools/fit = %v %v", qwen.Tools, qwen.Fit)
	}
	// A model that cannot call tools suits no crew role.
	if llama.Tools == nil || *llama.Tools || llama.Fit != nil || !strings.Contains(llama.Note, "cannot call tools") {
		t.Errorf("llama = %+v", llama)
	}
}

func TestOllamaListModelsUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	_, _, err := (&Ollama{}).ListModels(context.Background(), config.Agent{Endpoint: url})
	if err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("err = %v", err)
	}
}

func TestGrokListModels(t *testing.T) {
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		if r.URL.Path != "/language-models" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"models":[
			{"id":"grok-5","aliases":["grok-latest"],"output_modalities":["text"]},
			{"id":"grok-5-mini","output_modalities":["text"]},
			{"id":"grok-imagine","output_modalities":["image"]}]}`))
	}))
	defer srv.Close()

	a := config.Agent{Endpoint: srv.URL, APIKeyEnv: "CREW_TEST_XAI_KEY"}
	if _, _, err := (&Grok{}).ListModels(context.Background(), a); err == nil || !strings.Contains(err.Error(), "CREW_TEST_XAI_KEY") {
		t.Errorf("without a key: err = %v", err)
	}
	t.Setenv("CREW_TEST_XAI_KEY", "test-key")
	models, _, err := (&Grok{}).ListModels(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer test-key" {
		t.Errorf("authorization = %q", auth)
	}
	if len(models) != 2 || models[0].ID != "grok-5" || models[1].ID != "grok-5-mini" {
		t.Fatalf("models = %+v", models)
	}
	if !strings.Contains(models[0].Note, "grok-latest") {
		t.Errorf("aliases not noted: %q", models[0].Note)
	}
	if !slices.Equal(models[1].Fit, []string{adapter.FitSmall}) {
		t.Errorf("mini fit = %v", models[1].Fit)
	}
}

func TestGrokListModelsFallsBackToModels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"grok-5"},{"id":"grok-2-image"}]}`))
	}))
	defer srv.Close()
	t.Setenv("CREW_TEST_XAI_KEY", "test-key")
	models, source, err := (&Grok{}).ListModels(context.Background(), config.Agent{Endpoint: srv.URL, APIKeyEnv: "CREW_TEST_XAI_KEY"})
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0].ID != "grok-5" || !strings.Contains(source, "models") {
		t.Errorf("models = %+v, source %q", models, source)
	}
}

func TestGrokListModelsRejectedKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	t.Setenv("CREW_TEST_XAI_KEY", "bad")
	_, _, err := (&Grok{}).ListModels(context.Background(), config.Agent{Endpoint: srv.URL, APIKeyEnv: "CREW_TEST_XAI_KEY"})
	if err == nil || !strings.Contains(err.Error(), "rejected") {
		t.Errorf("err = %v", err)
	}
}
