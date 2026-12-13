package managed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"crew/internal/adapter"
	"crew/internal/config"
)

// ListModels lists the models installed at the agent's Ollama endpoint,
// with their size, quantization, context length and whether they can call
// tools. It loads no model.
func (o *Ollama) ListModels(ctx context.Context, a config.Agent) ([]adapter.Model, string, error) {
	endpoint := strings.TrimRight(a.Endpoint, "/")
	if endpoint == "" {
		endpoint = config.DefaultOllamaEndpoint
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var tags struct {
		Models []struct {
			Name    string `json:"name"`
			Size    int64  `json:"size"`
			Details struct {
				Family string `json:"family"`
				Params string `json:"parameter_size"`
				Quant  string `json:"quantization_level"`
			} `json:"details"`
		} `json:"models"`
	}
	if err := ollamaJSON(ctx, "GET", endpoint+"/api/tags", nil, &tags); err != nil {
		return nil, "", fmt.Errorf("Ollama is not running at %s; start it to list the models installed there", endpoint)
	}
	var out []adapter.Model
	for i, t := range tags.Models {
		m := adapter.Model{ID: strings.TrimSuffix(t.Name, ":latest"), Params: t.Details.Params, Quant: t.Details.Quant, Disk: diskSize(t.Size),
			Fit: adapter.FitByParams(t.Details.Params)}
		if t.Details.Family != "" {
			m.About = "Family: " + t.Details.Family + "."
		}
		if i < 40 {
			var show struct {
				Capabilities []string       `json:"capabilities"`
				ModelInfo    map[string]any `json:"model_info"`
			}
			if ollamaJSON(ctx, "POST", endpoint+"/api/show", map[string]any{"model": t.Name}, &show) == nil {
				if len(show.Capabilities) > 0 {
					tools := false
					for _, c := range show.Capabilities {
						tools = tools || c == "tools"
					}
					m.Tools = &tools
					if !tools {
						m.Fit = nil
						m.Note = "It cannot call tools, so it cannot fill a crew role."
					}
				}
				for k, v := range show.ModelInfo {
					if n, ok := v.(float64); ok && strings.HasSuffix(k, ".context_length") {
						m.Context = int(n)
					}
				}
			}
		}
		out = append(out, m)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, "installed at " + endpoint, nil
}

func ollamaJSON(ctx context.Context, method, url string, body, v any) error {
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	r, err := http.NewRequestWithContext(ctx, method, url, rd)
	if err != nil {
		return err
	}
	hr, err := httpClient.Do(r)
	if err != nil {
		return err
	}
	defer hr.Body.Close()
	if hr.StatusCode != 200 {
		return fmt.Errorf("HTTP %d", hr.StatusCode)
	}
	return json.NewDecoder(hr.Body).Decode(v)
}

func diskSize(n int64) string {
	if n <= 0 {
		return ""
	}
	return fmt.Sprintf("%.1f GB", float64(n)/1e9)
}

// ListModels lists the language models the xAI key can use. It needs the
// key in the variable the agent's api_key_env names; it runs no model.
func (g *Grok) ListModels(ctx context.Context, a config.Agent) ([]adapter.Model, string, error) {
	env := a.APIKeyEnv
	if env == "" {
		env = "XAI_API_KEY"
	}
	key := os.Getenv(env)
	if key == "" {
		return nil, "", fmt.Errorf("%s is not set; set it under Environment to list the models your key can use", env)
	}
	endpoint := strings.TrimRight(a.Endpoint, "/")
	if endpoint == "" {
		endpoint = config.DefaultGrokEndpoint
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	get := func(path string, v any) (int, error) {
		r, err := http.NewRequestWithContext(ctx, "GET", endpoint+path, nil)
		if err != nil {
			return 0, err
		}
		r.Header.Set("Authorization", "Bearer "+key)
		hr, err := httpClient.Do(r)
		if err != nil {
			return 0, err
		}
		defer hr.Body.Close()
		if hr.StatusCode != 200 {
			return hr.StatusCode, fmt.Errorf("HTTP %d", hr.StatusCode)
		}
		return 200, json.NewDecoder(hr.Body).Decode(v)
	}
	// language-models lists only text models, with their aliases; older
	// endpoints have only models.
	var lang struct {
		Models []struct {
			ID      string   `json:"id"`
			Aliases []string `json:"aliases"`
			Out     []string `json:"output_modalities"`
		} `json:"models"`
	}
	status, err := get("/language-models", &lang)
	if status == 401 || status == 403 {
		return nil, "", errors.New("the xAI API rejected the key")
	}
	var out []adapter.Model
	if err == nil && len(lang.Models) > 0 {
		for _, m := range lang.Models {
			if len(m.Out) > 0 && !contains(m.Out, "text") {
				continue
			}
			md := adapter.Model{ID: m.ID, Fit: adapter.FitByWords(m.ID, "")}
			if len(m.Aliases) > 0 {
				md.Note = "Also known as " + strings.Join(m.Aliases, ", ") + "."
			}
			out = append(out, md)
		}
		return out, "xAI API (language-models)", nil
	}
	var all struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if status, err := get("/models", &all); err != nil {
		if status == 401 || status == 403 {
			return nil, "", errors.New("the xAI API rejected the key")
		}
		return nil, "", fmt.Errorf("xAI API: %v", err)
	}
	for _, m := range all.Data {
		if strings.Contains(m.ID, "image") || strings.Contains(m.ID, "imagine") || strings.Contains(m.ID, "video") {
			continue
		}
		out = append(out, adapter.Model{ID: m.ID, Fit: adapter.FitByWords(m.ID, "")})
	}
	return out, "xAI API (models)", nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
