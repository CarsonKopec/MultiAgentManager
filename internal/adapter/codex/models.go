package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"crew/internal/adapter"
	"crew/internal/config"
	"crew/internal/execm"
)

// ListModels asks Codex's app-server for the models open to this account
// (model/list); it runs no turn.
func (c *Codex) ListModels(ctx context.Context, a config.Agent) ([]adapter.Model, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	bin, binEnv := Resolve()
	if _, err := exec.LookPath(bin); err != nil {
		return nil, "", errors.New("codex is not installed")
	}
	cmd := exec.Command(bin, "app-server")
	cmd.Env = append(adapter.FilterEnv("OPENAI_API_KEY", "CODEX_API_KEY"), binEnv...)
	execm.Configure(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, "", err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, "", err
	}
	if err := cmd.Start(); err != nil {
		return nil, "", fmt.Errorf("cannot start codex: %w", err)
	}
	defer func() {
		_ = stdin.Close()
		execm.KillTree(cmd.Process.Pid)
		_ = cmd.Wait()
	}()
	for _, m := range []string{
		`{"id":1,"method":"initialize","params":{"clientInfo":{"name":"crew","title":"crew multi-agent runner","version":"0.2"}}}`,
		`{"method":"initialized"}`,
		`{"id":2,"method":"model/list","params":{}}`,
	} {
		if _, err := stdin.Write([]byte(m + "\n")); err != nil {
			return nil, "", err
		}
	}
	got := make(chan json.RawMessage, 1)
	failed := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 1<<20), 16<<20)
		for sc.Scan() {
			var m rpcMsg
			if json.Unmarshal(sc.Bytes(), &m) != nil || m.ID == nil || string(*m.ID) != "2" {
				continue
			}
			if m.Error != nil {
				failed <- fmt.Errorf("model/list: %s", m.Error.Message)
			} else {
				got <- m.Result
			}
			return
		}
		failed <- errors.New("codex app-server exited before listing models")
	}()
	select {
	case res := <-got:
		models, err := parseModelList(res)
		return models, "codex app-server (model/list)", err
	case err := <-failed:
		return nil, "", err
	case <-ctx.Done():
		return nil, "", fmt.Errorf("codex did not list its models in time")
	}
}

// parseModelList reads a model/list result.
func parseModelList(raw json.RawMessage) ([]adapter.Model, error) {
	var res struct {
		Data []struct {
			ID          string `json:"id"`
			Model       string `json:"model"`
			DisplayName string `json:"displayName"`
			Description string `json:"description"`
			Hidden      bool   `json:"hidden"`
			IsDefault   bool   `json:"isDefault"`
			Efforts     []struct {
				Effort string `json:"reasoningEffort"`
			} `json:"supportedReasoningEfforts"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("model/list: %w", err)
	}
	var out []adapter.Model
	for _, d := range res.Data {
		id := d.Model
		if id == "" {
			id = d.ID
		}
		if d.Hidden || id == "" {
			continue
		}
		m := adapter.Model{ID: id, Name: d.DisplayName, About: strings.TrimSpace(d.Description), Default: d.IsDefault,
			Fit: adapter.FitByWords(id, d.Description)}
		for _, e := range d.Efforts {
			m.Efforts = append(m.Efforts, e.Effort)
		}
		out = append(out, m)
	}
	return out, nil
}
