// The editor API: a JSON-lines protocol on stdin/stdout that editor
// integrations (the VS Code extension) use to list, watch and operate runs.

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"crew/internal/coord"
	"crew/internal/hub"
	"crew/internal/docref"
	"crew/internal/model"
	"crew/internal/redact"
	"crew/internal/rpc"
	"crew/internal/runner"
)

// apiVersion changes when the protocol changes incompatibly.
const apiVersion = 1

// cmdAPI serves the editor API until stdin closes.
//
// Requests are {"id":1,"method":"…","params":{…}}; answers are
// {"id":1,"result":…} or {"id":1,"error":"…"}. Watched runs push
// {"run":"r-…","event":{…}}, {"run":"r-…","reset":true} (refetch the
// snapshot) and {"run":"r-…","lost":true} (the runner stopped).
//
//	version                   {version, api, home}
//	runs {repo?, limit?}      run summaries, newest first, optionally for one repository
//	start {repo, task, team?, base?}
//	                          create a run (the task may attach files with @path) and
//	                          start its runner: {run_id, branch, base, warnings, documents}
//	watch {run, start?}       {snapshot, live}; then streams the run's events. A run
//	                          without a runner is read from the store unless start
//	                          asks to start one (unfinished runs only).
//	unwatch {run}
//	artifacts {run}           recorded artifacts (reports, check output, CI logs)
//	team {repo, path?}        the repository's team file: {path, exists, hash, valid,
//	                          problems, team (effective values), choices}
//	set_team {repo, path?, changes: [{path: [keys…], value}], if_hash?}
//	                          change values in place (a null value removes the key);
//	                          comments and formatting stay. Refused when the result
//	                          is invalid or the file changed since if_hash.
//	keys {repo?, team?}       API keys saved in the system keychain and the ones the
//	                          repository's team reads: {keychain, keys: [{name, saved,
//	                          saved_at, env, team, …}], team, problem}. Never values.
//	set_key {name, value}     save a key in the keychain: {name, keychain, warning};
//	                          runners started afterwards get it
//	delete_key {name}         remove a saved key
//	models {repo?, path?, refresh?}
//	                          the models each backend offers: {<backend>: {models:
//	                          [{id, name, about, context, output, price_in, price_out,
//	                          efforts, params, quant, disk, tools, fit, default, note}],
//	                          source, fetched_at, problem}}. Lists are cached for 6
//	                          hours; refresh lists every backend again.
//	plugins {repo?, path?}    the plugins installed on this computer and, for the
//	                          repository's team file, which it enables: {global, team,
//	                          team_exists, team_hash, plugins: [{id, name, version,
//	                          description, dir, docs, settings, servers (with their
//	                          tool policy), skills, has_doctor, listed, enabled,
//	                          problems}], broken, missing}
//	add_plugin {dir}          install the plugin in a folder (grants nothing)
//	remove_plugin {id}        uninstall it: {dir, teams (team files that enable it)}
//	enable_plugin {repo, id, settings?, if_hash?}
//	disable_plugin {repo, id, if_hash?}
//	set_plugin_settings {repo, id, settings, if_hash?}
//	                          change the team file's plugins section; settings replace the
//	                          plugin's settings ("" leaves one at its default). Refused when
//	                          the result would not load. Answers like plugins.
//	plugin_doctor {repo?, id} run the plugin's health check with the team's settings:
//	                          {plugin, status (ok, fail, none), summary, problems, command,
//	                          exit_code, output, report, seconds}
//	plugin_tools {repo?, id}  start its MCP servers and list their tools with the policy
//	                          agents would get: [{name, server, error, tools: [{name,
//	                          exposed, policy (run, ask, hidden), read_only, description}]}]
//	<method> {run, …}         forwarded to the run's runner: snapshot, timeline, events,
//	                          diff, artifact, create_task, message, reply, decide, pause,
//	                          resume, cancel, retry, reassign, extend, config, export.
//	                          Reads also work for finished runs without a runner.
//	                          @path references in create_task and message text are
//	                          attached, relative to the run's repository.
func cmdAPI(args []string) error {
	if len(args) > 0 {
		return usageErr("crew api takes no arguments; it reads JSON requests on stdin")
	}
	s := &apiServer{enc: json.NewEncoder(os.Stdout), clients: map[string]*rpc.Client{}, watching: map[string]bool{}}
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 64<<10), 32<<20)
	var wg sync.WaitGroup
	for sc.Scan() {
		var req struct {
			ID     int64           `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			s.send(map[string]any{"error": "invalid request: " + err.Error()})
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := s.handle(req.Method, req.Params)
			out := map[string]any{"id": req.ID}
			if err != nil {
				out["error"] = err.Error()
			} else {
				out["result"] = res
			}
			s.send(out)
		}()
	}
	wg.Wait()
	s.closeAll()
	return sc.Err()
}

type apiServer struct {
	wmu sync.Mutex
	enc *json.Encoder

	mu       sync.Mutex
	clients  map[string]*rpc.Client // live runner connections by run id
	watching map[string]bool
}

func (s *apiServer) send(v any) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_ = s.enc.Encode(v)
}

// readMethods work on finished runs without a runner.
var readMethods = map[string]bool{"snapshot": true, "timeline": true, "events": true, "diff": true, "artifact": true, "export": true, "config": true}

func (s *apiServer) handle(method string, params json.RawMessage) (any, error) {
	var p struct {
		Run    string `json:"run"`
		Repo   string `json:"repo"`
		Limit  int    `json:"limit"`
		TaskID string `json:"task_id"`
		Cursor int64  `json:"cursor"`
		ID     string `json:"id"`
		Offset int    `json:"offset"`
		Start  bool   `json:"start"`
		// runs: sessions only
		Sessions bool `json:"sessions"`
		// add_project: a git URL to clone, and where
		URL string `json:"url"`
		Dir string `json:"dir"`
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, fmt.Errorf("invalid params: %w", err)
		}
	}
	switch method {
	case "version":
		return map[string]any{"version": version, "api": apiVersion, "home": stateSummary()}, nil
	case "runs":
		return s.runs(p.Repo, p.Limit, p.Sessions)
	case "projects":
		return knownProjects(), nil
	case "add_project":
		root, err := addProject(firstNonEmpty(p.URL, p.Repo), p.Dir)
		if err != nil {
			return nil, err
		}
		return map[string]any{"repo": root, "has_team": teamFileIn(root) != ""}, nil
	case "remove_project":
		return nil, removeProject(p.Repo)
	case "supervisors":
		return repoSupervisors(p.Repo)
	case "machines", "queue":
		var out json.RawMessage
		err := hub.Ask(hubDir(), method, nil, &out)
		return out, err
	case "cancel_queued":
		return nil, hub.Ask(hubDir(), "cancel", map[string]string{"id": p.ID}, nil)
	case "start":
		return s.start(params)
	case "start_session":
		return s.startSession(params)
	case "team":
		return s.team(params)
	case "team_builder":
		return s.teamBuilder(params)
	case "build_team":
		return s.buildTeam(params)
	case "set_team":
		return s.setTeam(params)
	case "global_tools":
		return s.globalTools(params)
	case "set_global_tools":
		return s.setGlobalTools(params)
	case "plugins":
		return s.plugins(params)
	case "add_plugin":
		return s.addPlugin(params)
	case "remove_plugin":
		return s.removePlugin(params)
	case "enable_plugin":
		on := true
		return s.setPlugin(params, &on)
	case "disable_plugin":
		off := false
		return s.setPlugin(params, &off)
	case "set_plugin_settings":
		return s.setPlugin(params, nil)
	case "plugin_doctor":
		return s.pluginDoctor(params)
	case "plugin_tools":
		return s.pluginTools(params)
	case "keys":
		return s.keys(params)
	case "models":
		return s.models(params)
	case "set_key":
		return s.setKey(params)
	case "delete_key":
		return s.deleteKey(params)
	case "artifacts":
		return s.artifacts(p.Run)
	case "watch":
		return s.watch(p.Run, p.Start)
	case "unwatch":
		s.mu.Lock()
		delete(s.watching, p.Run)
		if cl := s.clients[p.Run]; cl != nil {
			cl.Close()
			delete(s.clients, p.Run)
		}
		s.mu.Unlock()
		return nil, nil
	case "delete_run":
		return s.deleteRun(params)
	case "apply":
		return s.apply(p.Run, params)
	case "subscribe", "tools/list", "tools/call", "policy/decide":
		return nil, fmt.Errorf("%s is not available through crew api", method)
	}
	if p.Run == "" {
		return nil, fmt.Errorf("%s needs a run", method)
	}
	runID, err := s.resolve(p.Run)
	if err != nil {
		return nil, err
	}
	if method == "create_task" || method == "message" {
		if params, err = withDocuments(runID, params); err != nil {
			return nil, err
		}
	}
	if cl, err := s.client(runID, !readMethods[method]); err == nil {
		var raw json.RawMessage
		if err := cl.Call(method, params, &raw); err != nil {
			return nil, err
		}
		return raw, nil
	} else if !readMethods[method] {
		return nil, err
	}
	// A finished run has no runner; answer reads from the store.
	var out any
	err = runner.ReadOnly(runHome(runID), runID, func(c *coord.Coordinator) error {
		var err error
		switch method {
		case "snapshot":
			out, err = c.Snapshot()
		case "timeline":
			if p.Limit <= 0 || p.Limit > 2000 {
				p.Limit = 600
			}
			out, err = c.St.TaskTimeline(runID, p.TaskID, p.Limit)
		case "events":
			if p.Limit <= 0 || p.Limit > 2000 {
				p.Limit = 500
			}
			out, err = c.St.EventsAfter(runID, p.Cursor, p.TaskID, p.Limit)
		case "diff":
			out, err = c.Diff(context.Background(), p.TaskID)
		case "artifact":
			text, size, rerr := c.ReadArtifact(p.ID, p.Offset, p.Limit)
			out, err = map[string]any{"text": redact.New().String(text), "size": size, "offset": p.Offset}, rerr
		case "export":
			e, eerr := coord.BuildExport(&c.St.Q, runID)
			if eerr != nil {
				return eerr
			}
			b, _ := json.Marshal(e)
			out = json.RawMessage(redact.New().Bytes(b))
		case "config":
			out = c.Cfg.Effective()
		}
		return err
	})
	return out, err
}

// deleteRun removes a finished run, keeping its reviewed reports (see
// crew delete).
func (s *apiServer) deleteRun(params json.RawMessage) (any, error) {
	var p struct {
		Run          string `json:"run"`
		DeleteBranch bool   `json:"delete_branch"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("invalid params: %w", err)
	}
	run, dir, err := locateRun(p.Run)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	delete(s.watching, run.ID)
	if cl := s.clients[run.ID]; cl != nil {
		cl.Close()
		delete(s.clients, run.ID)
	}
	s.mu.Unlock()
	return removeOne(dir, run, cleanFlags{deleteBranches: p.DeleteBranch})
}

// apply merges a run's approved work into its repository: through the
// runner when one serves the run, otherwise here (a finished run has none).
func (s *apiServer) apply(ref string, params json.RawMessage) (any, error) {
	runID, err := s.resolve(ref)
	if err != nil {
		return nil, err
	}
	if cl, err := s.client(runID, false); err == nil {
		var raw json.RawMessage
		if err := cl.Call("apply", params, &raw); err != nil {
			return nil, err
		}
		return raw, nil
	}
	var out *coord.ApplyState
	err = runner.Offline(runHome(runID), runID, func(c *coord.Coordinator) error {
		var err error
		out, err = c.ApplyToRepo(context.Background(), model.HumanName)
		return err
	})
	if err != nil {
		return nil, errors.New(coord.ApplyMessage(out, err))
	}
	return out, nil
}

// resolve accepts a full run id or a unique prefix.
func (s *apiServer) resolve(ref string) (string, error) {
	run, err := findRun(ref)
	if err != nil {
		return "", err
	}
	return run.ID, nil
}

// client returns a live connection to the run's runner. With start, a
// runner is started for an unfinished run that has none.
func (s *apiServer) client(runID string, start bool) (*rpc.Client, error) {
	s.mu.Lock()
	if cl := s.clients[runID]; cl != nil {
		select {
		case <-cl.Done():
			delete(s.clients, runID)
		default:
			s.mu.Unlock()
			return cl, nil
		}
	}
	s.mu.Unlock()
	dir := runHome(runID)
	if _, ok := runner.Alive(dir, runID); !ok {
		if !start {
			return nil, errors.New("no runner")
		}
		run, err := findRun(runID)
		if err != nil {
			return nil, err
		}
		if run.Status.Terminal() {
			return nil, fmt.Errorf("run %s is %s", runID, run.Status)
		}
		if err := runner.EnsureRunner(dir, run); err != nil {
			return nil, err
		}
	}
	cl, err := runner.Connect(dir, runID)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if old := s.clients[runID]; old != nil {
		cl.Close()
		return old, nil
	}
	s.clients[runID] = cl
	return cl, nil
}

// watch returns the run's snapshot and streams its events. With start, an
// unfinished run gets a runner if it has none; otherwise a run without a
// runner is read from the store.
func (s *apiServer) watch(ref string, start bool) (any, error) {
	runID, err := s.resolve(ref)
	if err != nil {
		return nil, err
	}
	cl, err := s.client(runID, start)
	if err != nil {
		var snap *coord.Snapshot
		rerr := runner.ReadOnly(runHome(runID), runID, func(c *coord.Coordinator) error {
			var err error
			snap, err = c.Snapshot()
			return err
		})
		if rerr != nil {
			return nil, rerr
		}
		return map[string]any{"snapshot": snap, "live": false}, nil
	}
	var snap coord.Snapshot
	if err := cl.CallTimeout("snapshot", nil, &snap, 15*time.Second); err != nil {
		return nil, err
	}
	s.mu.Lock()
	already := s.watching[runID]
	s.watching[runID] = true
	s.mu.Unlock()
	if !already {
		if err := cl.Call("subscribe", map[string]any{"cursor": snap.LastSeq}, nil); err != nil {
			return nil, err
		}
		go s.pump(runID, cl)
	}
	return map[string]any{"snapshot": snap, "live": true}, nil
}

// pump forwards a watched run's events until its connection ends.
func (s *apiServer) pump(runID string, cl *rpc.Client) {
	for r := range cl.Events {
		switch {
		case r.Reset:
			s.send(map[string]any{"run": runID, "reset": true})
		case r.Event != nil:
			s.send(map[string]any{"run": runID, "event": r.Event})
		}
	}
	s.mu.Lock()
	watched := s.watching[runID]
	delete(s.watching, runID)
	if s.clients[runID] == cl {
		delete(s.clients, runID)
	}
	s.mu.Unlock()
	if watched {
		s.send(map[string]any{"run": runID, "lost": true})
	}
}

// runs lists run summaries, newest first, optionally for one repository.
func (s *apiServer) runs(repo string, limit int, sessions bool) (any, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	want := ""
	if repo != "" {
		want = sameRepoKey(firstNonEmpty(gitRoot(repo), repo))
	}
	keep := func(r *model.Run) bool {
		return (want == "" || sameRepoKey(r.RepoPath) == want) && (!sessions || r.IsSession())
	}
	out, err := listStatuses(limit, keep)
	if out == nil {
		out = []*runner.Status{}
	}
	return out, err
}

// sameRepoKey normalizes a repository path for comparison.
func sameRepoKey(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	p = filepath.Clean(p)
	if runtime.GOOS == "windows" {
		p = strings.ToLower(p)
	}
	return p
}

func (s *apiServer) closeAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, cl := range s.clients {
		cl.Close()
		delete(s.clients, id)
	}
}

// start creates a run in a repository and starts its runner. The task may
// attach files with @path, relative to repo.
func (s *apiServer) start(params json.RawMessage) (any, error) {
	var p struct {
		Repo string `json:"repo"`
		Task string `json:"task"`
		Team string `json:"team"`
		Base string `json:"base"`
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, fmt.Errorf("invalid params: %w", err)
		}
	}
	if strings.TrimSpace(p.Task) == "" {
		return nil, errors.New("start needs a task")
	}
	if p.Repo == "" {
		return nil, errors.New("start needs a repo")
	}
	root := gitRoot(p.Repo)
	if root == "" {
		return nil, fmt.Errorf("%s is not inside a git repository", p.Repo)
	}
	teamFile := p.Team
	switch {
	case teamFile == "":
		teamFile = teamFileIn(p.Repo, root)
		if teamFile == "" {
			return nil, fmt.Errorf("no team.yaml in %s; create one with: crew init", root)
		}
	case !filepath.IsAbs(teamFile):
		teamFile = filepath.Join(p.Repo, teamFile)
	}
	team, err := loadTeam(teamFile, nil)
	if err != nil {
		return nil, err
	}
	docs, err := docref.Resolve(p.Task, p.Repo, root)
	if err != nil {
		return nil, err
	}
	dir, err := repoState(root)
	if err != nil {
		return nil, err
	}
	st, err := runner.OpenStore(dir)
	if err != nil {
		return nil, err
	}
	created, err := runner.CreateRun(context.Background(), st, dir, runner.CreateOptions{Repo: p.Repo, Goal: p.Task, BaseRef: p.Base, Team: team, Documents: docs})
	st.Close()
	if err != nil {
		return nil, err
	}
	rememberRun(created.Run.ID, dir)
	if err := runner.Spawn(dir, created.Run.ID); err != nil {
		return nil, err
	}
	names := []string{}
	for _, d := range docs {
		names = append(names, d.Name)
	}
	warnings := created.Warnings
	if warnings == nil {
		warnings = []string{}
	}
	return map[string]any{"run_id": created.Run.ID, "branch": created.Run.Branch, "base": created.Run.BaseCommit, "warnings": warnings, "documents": names}, nil
}

// teamFileIn finds the team file in the first directory that has one.
func teamFileIn(dirs ...string) string {
	for _, d := range dirs {
		for _, f := range []string{"team.yaml", "team.yml", filepath.Join(".crew", "team.yaml")} {
			p := filepath.Join(d, f)
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	}
	return ""
}

// withDocuments attaches the files referenced with @path in a create_task or
// message request, unless the request already carries documents.
func withDocuments(runID string, params json.RawMessage) (json.RawMessage, error) {
	m := map[string]json.RawMessage{}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &m); err != nil {
			return nil, fmt.Errorf("invalid params: %w", err)
		}
	}
	var text string
	_ = json.Unmarshal(m["text"], &text)
	if _, ok := m["documents"]; ok || text == "" {
		return params, nil
	}
	run, err := findRun(runID)
	if err != nil {
		return nil, err
	}
	docs, err := docref.Resolve(text, run.RepoPath, run.RepoPath)
	if err != nil || len(docs) == 0 {
		return params, err
	}
	m["documents"], _ = json.Marshal(docs)
	return json.Marshal(m)
}

// artifacts lists a run's recorded artifacts (reports, check output). Read
// their text with the artifact method.
func (s *apiServer) artifacts(ref string) (any, error) {
	st, run, err := openRun(ref)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	arts, err := st.ListArtifacts(run.ID)
	if arts == nil {
		arts = []*model.Artifact{}
	}
	return arts, err
}
