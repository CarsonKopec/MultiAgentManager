// The team builder: crew init --preset with a builder preset, and the API's
// team_builder and build_team methods behind the editors' Build a team page.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"crew/internal/teambuild"
)

// kindAliases are the kinds --agent takes, as they are written there.
var kindAliases = map[string]string{
	"supervisor":   teambuild.KindSupervisor,
	"worker":       teambuild.KindWorker,
	"small":        teambuild.KindSmall,
	"helper":       teambuild.KindSmall,
	"worker:small": teambuild.KindSmall,
	"reviewer":     teambuild.KindReviewer,
	"researcher":   teambuild.KindResearcher,
}

// agentSpec reads crew init's --agent flags, KIND[*N][=AI[/MODEL]]. A kind
// the flags name has the agents they give; the others keep the preset's.
func agentSpec(preset string, flags []string) (teambuild.Spec, error) {
	p, _ := teambuild.Find(preset)
	spec := teambuild.Spec{Preset: preset}
	if len(flags) == 0 {
		return spec, nil
	}
	byKind := map[string][]teambuild.Agent{}
	for _, f := range flags {
		kindPart, choice, _ := strings.Cut(f, "=")
		n := 1
		if k, num, ok := strings.Cut(kindPart, "*"); ok {
			v, err := strconv.Atoi(num)
			if err != nil || v < 0 {
				return spec, usageErr("--agent %s: %q is not a number of agents", f, num)
			}
			kindPart, n = k, v
		}
		kind, ok := kindAliases[strings.ToLower(strings.TrimSpace(kindPart))]
		if !ok {
			return spec, usageErr("--agent %s: unknown kind %q (supervisor, worker, small, reviewer, researcher)", f, kindPart)
		}
		backend, model, _ := strings.Cut(choice, "/")
		if _, seen := byKind[kind]; !seen {
			byKind[kind] = []teambuild.Agent{}
		}
		for range n {
			byKind[kind] = append(byKind[kind], teambuild.Agent{Kind: kind, Backend: strings.TrimSpace(backend), Model: strings.TrimSpace(model)})
		}
	}
	for _, k := range teambuild.Kinds {
		if as, ok := byKind[k.ID]; ok {
			spec.Agents = append(spec.Agents, as...)
			continue
		}
		for range p.Counts[k.ID] {
			spec.Agents = append(spec.Agents, teambuild.Agent{Kind: k.ID})
		}
	}
	return spec, nil
}

// builderCatalog is the model lists the builder picks from, for some
// backends (nil: every one).
func builderCatalog(ctx context.Context, backends []string, refresh, cachedOnly bool) (teambuild.Catalog, map[string]*backendModels) {
	lists := modelCatalogOf(ctx, nil, refresh, cachedOnly, backends)
	cat := teambuild.Catalog{}
	for b, bm := range lists {
		if bm != nil {
			cat[b] = bm.Models
		}
	}
	return cat, lists
}

// buildTeamFile fills a spec from its preset, with the models of the
// backends it uses, and writes the team file's text.
func buildTeamFile(ctx context.Context, spec teambuild.Spec, cachedOnly bool) ([]byte, error) {
	p, ok := teambuild.Find(spec.Preset)
	if !ok {
		return nil, fmt.Errorf("unknown preset %q (%s)", spec.Preset, strings.Join(teambuild.IDs(), ", "))
	}
	backends := []string{p.Backend}
	for _, a := range spec.Agents {
		if a.Backend != "" && !slices.Contains(backends, a.Backend) {
			backends = append(backends, a.Backend)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cat, _ := builderCatalog(ctx, backends, false, cachedOnly)
	filled, err := teambuild.Fill(spec, cat)
	if err != nil {
		return nil, err
	}
	return teambuild.Build(filled)
}

// builderPreset is a preset as the builder page shows it, with the model it
// gives each kind of agent on each AI and the effort it sets.
type builderPreset struct {
	teambuild.Preset
	Defaults map[string]map[string]string `json:"defaults"`
	Efforts  map[string]string            `json:"efforts,omitempty"`
}

// builderInfo is what the builder page is made from.
type builderInfo struct {
	Presets  []builderPreset           `json:"presets"`
	Kinds    []teambuild.Kind          `json:"kinds"`
	Backends []string                  `json:"backends"`
	Models   map[string]*backendModels `json:"models"`
	// Path is the team file the builder writes; Exists says it is there
	// already, so building replaces it.
	Path   string `json:"path"`
	Exists bool   `json:"exists"`
}

// teamBuilder answers the API's team_builder method: {repo, path?, refresh?,
// cached?}. cached answers at once from the model lists already known;
// otherwise stale lists are read again (refresh: every list).
func (s *apiServer) teamBuilder(params json.RawMessage) (any, error) {
	var p struct {
		teamParams
		Refresh bool `json:"refresh"`
		Cached  bool `json:"cached"`
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, fmt.Errorf("invalid params: %w", err)
		}
	}
	path, err := teamPath(p.teamParams)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cat, lists := builderCatalog(ctx, nil, p.Refresh, p.Cached)
	info := &builderInfo{Kinds: teambuild.Kinds, Backends: teambuild.Backends, Models: lists, Path: path}
	if _, err := os.Stat(path); err == nil {
		info.Exists = true
	}
	for _, pr := range teambuild.Presets {
		bp := builderPreset{Preset: pr, Defaults: pr.Defaults(cat), Efforts: map[string]string{}}
		for _, b := range teambuild.Backends {
			if e := pr.Effort(b); e != "" && pr.Allows(b) {
				bp.Efforts[b] = e
			}
		}
		info.Presets = append(info.Presets, bp)
	}
	return info, nil
}

// buildTeam answers the API's build_team method: {repo, path?, spec,
// replace?}. It writes the team file the spec makes and returns it as the
// team method does; an existing file is replaced only with replace.
func (s *apiServer) buildTeam(params json.RawMessage) (any, error) {
	var p struct {
		teamParams
		Spec    teambuild.Spec `json:"spec"`
		Replace bool           `json:"replace"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("invalid params: %w", err)
	}
	path, err := teamPath(p.teamParams)
	if err != nil {
		return nil, err
	}
	// The page has the model lists already: no command runs here.
	out, err := buildTeamFile(context.Background(), p.Spec, true)
	if err != nil {
		if strings.Contains(err.Error(), teambuild.ErrNeedsModel) {
			return nil, fmt.Errorf("%v; type a model's name under Other…", err)
		}
		return nil, err
	}
	teamWrite.Lock()
	defer teamWrite.Unlock()
	if _, err := os.Stat(path); err == nil && !p.Replace {
		return nil, fmt.Errorf("%s already exists", path)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		return nil, err
	}
	return readTeam(path)
}
