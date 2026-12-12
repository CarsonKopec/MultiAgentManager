package antigravity

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"crew/internal/adapter"
	"crew/internal/adapter/cliutil"
	"crew/internal/config"
)

// ListModels runs `agy models`, which lists the models open to this plan
// as "<id>\t<name>" lines; most ids carry their reasoning effort. It runs
// no turn.
func (g *Antigravity) ListModels(ctx context.Context, a config.Agent) ([]adapter.Model, string, error) {
	if _, err := exec.LookPath(Bin()); err != nil {
		return nil, "", errors.New("agy (Antigravity CLI) is not installed")
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	var lines []string
	stderr, err := cliutil.Run(ctx, cliutil.Proc{Name: Bin(), Args: []string{"models"},
		Env:    adapter.FilterEnv("GEMINI_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS", "AGY_ADC_AUTH", "GOOGLE_CLOUD_QUOTA_PROJECT", "GOOGLE_CLOUD_LOCATION", "GOOGLE_GEMINI_BASE_URL"),
		OnLine: func(l []byte) { lines = append(lines, string(l)) }})
	if err != nil {
		return nil, "", fmt.Errorf("agy models: %v %s", err, adapter.Truncate(strings.TrimSpace(stderr), 300))
	}
	return parseModels(lines), "agy models", nil
}

var modelLine = regexp.MustCompile(`^([a-z0-9][a-z0-9.\-_]*)\s+(.+)$`)

// parseModels reads `agy models` output; other lines ("Fetching…") are skipped.
func parseModels(lines []string) []adapter.Model {
	var out []adapter.Model
	for _, l := range lines {
		m := modelLine.FindStringSubmatch(strings.TrimSpace(l))
		if m == nil || !strings.ContainsAny(m[1], "-.") {
			continue
		}
		md := adapter.Model{ID: m[1], Name: strings.TrimSpace(m[2]), Fit: adapter.FitByEffort(m[1])}
		if md.Fit == nil {
			md.Fit = adapter.FitByWords(m[1], m[2])
		}
		out = append(out, md)
	}
	return out
}
