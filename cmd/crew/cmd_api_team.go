// Team settings for editors: read the team file with its effective values,
// and change values in place.

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"crew/internal/config"
)

// teamWrite serializes team file edits: each one reads, checks and writes.
var teamWrite sync.Mutex

// teamInfo describes a repository's team file for a settings editor.
type teamInfo struct {
	Path   string `json:"path"`
	Exists bool   `json:"exists"`
	// Hash identifies the file contents; set_team refuses to write over a
	// file that changed since it was read.
	Hash     string       `json:"hash,omitempty"`
	Valid    bool         `json:"valid"`
	Problems []string     `json:"problems,omitempty"`
	Team     *config.Team `json:"team,omitempty"` // effective values, defaults included
	// Choices lists the values the editor offers.
	Choices map[string]any `json:"choices"`
	// Env describes the environment variables the team reads credentials
	// from and the keys saved in crew: names and where each value comes
	// from, never a value.
	Env *keyListResult `json:"env,omitempty"`
	// Global lists the MCP servers for every project, and which of them the
	// team goes without.
	Global *globalUse `json:"global,omitempty"`
}

type teamParams struct {
	Repo    string          `json:"repo"`
	Path    string          `json:"path"`
	IfHash  string          `json:"if_hash"`
	Changes []config.Change `json:"changes"`
}

// teamPath finds the team file of a repository; when there is none it names
// the file to create.
func teamPath(p teamParams) (string, error) {
	if p.Path != "" {
		if !filepath.IsAbs(p.Path) {
			return filepath.Join(p.Repo, p.Path), nil
		}
		return p.Path, nil
	}
	if p.Repo == "" {
		return "", errors.New("team needs a repo")
	}
	dirs := []string{p.Repo}
	if root := gitRoot(p.Repo); root != "" {
		dirs = append(dirs, root)
	}
	if f := teamFileIn(dirs...); f != "" {
		return f, nil
	}
	return filepath.Join(dirs[len(dirs)-1], "team.yaml"), nil
}

func readTeam(path string) (*teamInfo, error) {
	info := &teamInfo{Path: path, Choices: teamChoices()}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return info, nil
	}
	if err != nil {
		return nil, err
	}
	info.Exists = true
	sum := sha256.Sum256(data)
	info.Hash = hex.EncodeToString(sum[:])
	team, err := config.Parse(data, path)
	info.Team = team
	info.Valid = err == nil
	var ce *config.Error
	if errors.As(err, &ce) {
		info.Problems = ce.Problems
	} else if err != nil {
		info.Problems = []string{err.Error()}
	}
	if team != nil {
		info.Env = teamEnv(team, path)
		info.Global = globalFor(team)
	}
	// The model lists already known, so the page opens at once; the editor
	// asks for fresh ones with the models method.
	info.Choices["models"] = modelCatalog(context.Background(), team, false, true)
	return info, nil
}

func (s *apiServer) team(params json.RawMessage) (any, error) {
	var p teamParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, fmt.Errorf("invalid params: %w", err)
		}
	}
	path, err := teamPath(p)
	if err != nil {
		return nil, err
	}
	return readTeam(path)
}

// setTeam applies changes to the team file. The result must be a valid team
// configuration; otherwise nothing is written and the problems are returned.
func (s *apiServer) setTeam(params json.RawMessage) (any, error) {
	var p teamParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("invalid params: %w", err)
	}
	if len(p.Changes) == 0 {
		return nil, errors.New("set_team needs changes")
	}
	path, err := teamPath(p)
	if err != nil {
		return nil, err
	}
	teamWrite.Lock()
	defer teamWrite.Unlock()
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%s does not exist; create it with crew init", path)
		}
		return nil, err
	}
	if p.IfHash != "" {
		if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != p.IfHash {
			return nil, fmt.Errorf("%s changed on disk since it was read; reload the settings", filepath.Base(path))
		}
	}
	out, err := config.Edit(data, p.Changes)
	if err != nil {
		return nil, err
	}
	if _, err := config.Parse(out, path); err != nil {
		return nil, err
	}
	tmp := path + ".crew-tmp"
	st, _ := os.Stat(path)
	mode := os.FileMode(0o644)
	if st != nil {
		mode = st.Mode().Perm()
	}
	if err := os.WriteFile(tmp, out, mode); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return nil, err
	}
	return readTeam(path)
}

// teamChoices are the values the settings editor offers in lists.
func teamChoices() map[string]any {
	return map[string]any{
		"backends":      config.Backends,
		"roles":         config.Roles,
		"sizes":         config.Sizes,
		"data_policy":   []string{config.PolicyMixed, config.PolicyLocalOnly},
		"review_quorum": []string{"all", "majority", "any"},
		"on_failure":    []string{"ask", "auto", "off"},
		"apply":         []string{config.ApplyAuto, config.ApplyOff},
		"coderabbit":    []string{"off", "wait", "request"},
		"gate":          []string{"critical", "major", "minor", "trivial", "info"},
		"mode":          []string{"container", "local"},
		"network":       []string{"none", "bridge"},
		"effort": map[string][]string{
			config.BackendClaude:      {"low", "medium", "high", "xhigh", "max"},
			config.BackendAntigravity: {"low", "medium", "high", "xhigh", "max"},
			config.BackendCodex:       {"low", "medium", "high", "xhigh", "max", "ultra"},
		},
	}
}
