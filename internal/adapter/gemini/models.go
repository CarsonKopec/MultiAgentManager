package gemini

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"crew/internal/adapter"
	"crew/internal/adapter/cliutil"
	"crew/internal/config"
)

// ListModels runs `gemini models -o json`, which lists the models open to
// this sign-in with their context limits; it runs no turn.
func (g *Gemini) ListModels(ctx context.Context, a config.Agent) ([]adapter.Model, string, error) {
	if _, err := exec.LookPath(bin()); err != nil {
		return nil, "", errors.New("gemini (Gemini CLI) is not installed")
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	var lines []string
	stderr, err := cliutil.Run(ctx, cliutil.Proc{Name: bin(), Args: []string{"models", "-o", "json"},
		Env:    adapter.FilterEnv("GEMINI_API_KEY", "GOOGLE_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS"),
		OnLine: func(l []byte) { lines = append(lines, string(l)) }})
	if err != nil {
		return nil, "", fmt.Errorf("gemini models: %v %s", err, adapter.Truncate(strings.TrimSpace(stderr), 300))
	}
	models, err := parseModels(strings.Join(lines, "\n"))
	return models, "gemini models", err
}

// parseModels reads `gemini models -o json`, skipping any lines the CLI
// prints before the JSON.
func parseModels(out string) ([]adapter.Model, error) {
	// The JSON starts on the first line that opens an array of objects; a
	// line such as "[warn] …" before it is not JSON.
	lines := strings.SplitAfter(out, "\n")
	for i, l := range lines {
		if t := strings.TrimSpace(l); t == "[" || t == "[]" || strings.HasPrefix(t, "[{") {
			out = strings.Join(lines[i:], "")
			break
		}
	}
	var list []struct {
		ID          string `json:"id"`
		ModelID     string `json:"modelId"`
		DisplayName string `json:"displayName"`
		Description string `json:"description"`
		Limits      struct {
			In  int `json:"inputTokens"`
			Out int `json:"outputTokens"`
		} `json:"contextLimits"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return nil, fmt.Errorf("gemini models: %w", err)
	}
	var models []adapter.Model
	for _, d := range list {
		id := d.ModelID
		if id == "" {
			id = d.ID
		}
		if id == "" {
			continue
		}
		m := adapter.Model{ID: id, About: d.Description, Context: d.Limits.In, Output: d.Limits.Out}
		if d.DisplayName != id {
			m.Name = d.DisplayName
		}
		if id == "auto" {
			m.Default = true
			if m.About == "" {
				m.About = "Gemini CLI picks the model for each task."
			}
		} else {
			m.Fit = adapter.FitByWords(id, d.Description)
		}
		models = append(models, m)
	}
	return models, nil
}
