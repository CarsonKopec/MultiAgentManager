// Where runs are kept. Each repository keeps its runs in its own .crew
// directory (see runner.StateDir); commands find a run by searching the
// current repository first, then the other recorded repositories, then
// ~/.crew from before per-repository state.

package main

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"sync"

	"crew/internal/model"
	"crew/internal/runner"
	"crew/internal/store"
)

var (
	runHomesMu sync.Mutex
	// runHomes remembers which state directory holds each run found or
	// created by this process.
	runHomes = map[string]string{}
)

func rememberRun(runID, dir string) {
	runHomesMu.Lock()
	runHomes[runID] = dir
	runHomesMu.Unlock()
}

// runHome returns the state directory holding a run: its database row,
// socket, logs and working copies.
func runHome(runID string) string {
	if h := runner.SharedHome(); h != "" {
		return h
	}
	runHomesMu.Lock()
	h, ok := runHomes[runID]
	runHomesMu.Unlock()
	if ok {
		return h
	}
	if _, h, err := locateRun(runID); err == nil {
		return h
	}
	return runner.UserDir()
}

// cwdState returns the state directory of the repository containing the
// current directory without creating it, or "" outside a repository.
func cwdState() string {
	if h := runner.SharedHome(); h != "" {
		return h
	}
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}
	if root := gitRoot(dir); root != "" {
		return runner.StateDir(root)
	}
	return ""
}

// repoState returns the state directory for the repository containing dir,
// creating it (kept out of version control) if needed.
func repoState(dir string) (string, error) {
	if h := runner.SharedHome(); h != "" {
		return h, nil
	}
	root := gitRoot(dir)
	if root == "" {
		return "", usageErr("%s is not inside a git repository", dir)
	}
	return runner.PrepareProject(root)
}

// locateRun finds a run by full id or unique prefix in every state
// directory, the current repository's first.
func locateRun(ref string) (*model.Run, string, error) {
	if ref == "" {
		return nil, "", usageErr("a run id is required (see crew status)")
	}
	dirs := runner.StateDirs(cwdState())
	type hit struct {
		run *model.Run
		dir string
	}
	var hits []hit
	for _, dir := range dirs {
		st, err := runner.OpenStore(dir)
		if err != nil {
			return nil, "", err
		}
		run, err := st.GetRun(ref)
		if err == nil {
			st.Close()
			rememberRun(run.ID, dir)
			return run, dir, nil
		}
		run, err = st.FindRun(ref)
		st.Close()
		switch {
		case err == nil:
			hits = append(hits, hit{run, dir})
		case !errors.Is(err, store.ErrNotFound):
			return nil, "", err
		}
	}
	switch len(hits) {
	case 0:
		return nil, "", fmt.Errorf("run %q: %w", ref, store.ErrNotFound)
	case 1:
		rememberRun(hits[0].run.ID, hits[0].dir)
		return hits[0].run, hits[0].dir, nil
	}
	return nil, "", fmt.Errorf("run id %q is ambiguous", ref)
}

// openRun opens the database holding a run. The caller closes the store.
func openRun(ref string) (*store.Store, *model.Run, error) {
	run, dir, err := locateRun(ref)
	if err != nil {
		return nil, nil, err
	}
	st, err := runner.OpenStore(dir)
	if err != nil {
		return nil, nil, err
	}
	return st, run, nil
}

// findRun resolves a run reference to its row.
func findRun(ref string) (*model.Run, error) {
	run, _, err := locateRun(ref)
	return run, err
}

// listStatuses summarizes the newest runs across every state directory,
// newest first. keep, when set, filters them.
func listStatuses(limit int, keep func(*model.Run) bool) ([]*runner.Status, error) {
	var out []*runner.Status
	for _, dir := range runner.StateDirs(cwdState()) {
		st, err := runner.OpenStore(dir)
		if err != nil {
			return nil, err
		}
		runs, err := st.ListRuns(500)
		if err != nil {
			st.Close()
			return nil, err
		}
		n := 0
		for _, r := range runs {
			if keep != nil && !keep(r) {
				continue
			}
			rememberRun(r.ID, dir)
			out = append(out, runner.LoadStatus(st, dir, r, false))
			if n++; n >= limit {
				break
			}
		}
		st.Close()
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Run.CreatedAt.After(out[j].Run.CreatedAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// stateSummary says where runs are kept, for crew version and the API.
func stateSummary() string {
	if h := runner.SharedHome(); h != "" {
		return h
	}
	if d := cwdState(); d != "" {
		return d
	}
	return runner.UserDir()
}
