// crew projects: the repositories crew works on here. A server has no crew
// app to remember them, so it keeps them in projects.json; on a computer
// with the app, its sidebar's projects count too.

package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"crew/internal/hub"
)

var projectsMu sync.Mutex

func projectsPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "crew", "projects.json"), nil
}

type projectsFile struct {
	Projects []string `json:"projects"`
}

func readProjects() (projectsFile, error) {
	var f projectsFile
	p, err := projectsPath()
	if err != nil {
		return f, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return f, err
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return f, fmt.Errorf("%s is damaged: %w", p, err)
	}
	return f, nil
}

func writeProjects(f projectsFile) error {
	p, err := projectsPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(f, "", "  ")
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// knownProjects lists the repositories crew knows here: crew projects add's,
// the crew app's sidebar (less the ones hidden there), and repositories with
// runs. Names are folder names, with the parent folder when two clash.
func knownProjects() []hub.Project {
	var app struct {
		Projects []string `json:"projects"`
		Hidden   []string `json:"hidden"`
	}
	if dir, err := os.UserConfigDir(); err == nil {
		if b, err := os.ReadFile(filepath.Join(dir, "crew", "desktop.json")); err == nil {
			_ = json.Unmarshal(b, &app)
		}
	}
	projectsMu.Lock()
	own, _ := readProjects()
	projectsMu.Unlock()
	hidden, seen := map[string]bool{}, map[string]bool{}
	for _, p := range app.Hidden {
		hidden[sameRepoKey(p)] = true
	}
	var repos []string
	add := func(p string, hide bool) {
		k := sameRepoKey(p)
		if p == "" || seen[k] || (hide && hidden[k]) {
			return
		}
		seen[k] = true
		repos = append(repos, p)
	}
	for _, p := range own.Projects {
		add(p, false)
	}
	for _, p := range app.Projects {
		add(p, false)
	}
	if list, err := listStatuses(300, nil); err == nil {
		for _, s := range list {
			add(s.Run.RepoPath, true)
		}
	}
	count := map[string]int{}
	for _, p := range repos {
		count[strings.ToLower(filepath.Base(p))]++
	}
	out := make([]hub.Project, 0, len(repos))
	for _, p := range repos {
		name := filepath.Base(p)
		if count[strings.ToLower(name)] > 1 {
			name += " (" + filepath.Base(filepath.Dir(p)) + ")"
		}
		out = append(out, hub.Project{Name: name, Repo: p})
	}
	return out
}

var gitURL = regexp.MustCompile(`^(https?://|ssh://|file://|git@[^:]+:)`)

// addProject adds a repository: a folder in one, or a git URL to clone into
// dir (by default ~/projects/<name>). It returns the repository's root.
func addProject(target, dir string) (string, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return "", errors.New("give a repository folder or a git URL")
	}
	if gitURL.MatchString(target) {
		if dir == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", err
			}
			name := strings.TrimSuffix(filepath.Base(strings.TrimRight(strings.ReplaceAll(target, ":", "/"), "/")), ".git")
			dir = filepath.Join(home, "projects", name)
		}
		if _, err := os.Stat(dir); err == nil {
			return "", fmt.Errorf("%s exists already; add it by its folder, or choose another with --dir", dir)
		}
		if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
			return "", err
		}
		cmd := exec.Command("git", "clone", "--", target, dir)
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", fmt.Errorf("git clone failed (does this machine have access to it?): %s", strings.TrimSpace(string(out)))
		}
		target = dir
	}
	abs, err := filepath.Abs(target)
	if err != nil {
		return "", err
	}
	root := gitRoot(abs)
	if root == "" {
		return "", fmt.Errorf("%s is not inside a git repository", abs)
	}
	projectsMu.Lock()
	defer projectsMu.Unlock()
	f, err := readProjects()
	if err != nil {
		return "", err
	}
	for _, p := range f.Projects {
		if sameRepoKey(p) == sameRepoKey(root) {
			return root, nil
		}
	}
	f.Projects = append(f.Projects, root)
	return root, writeProjects(f)
}

// removeProject forgets a repository; its files and runs stay.
func removeProject(target string) error {
	projectsMu.Lock()
	defer projectsMu.Unlock()
	f, err := readProjects()
	if err != nil {
		return err
	}
	kept := f.Projects[:0]
	found := false
	for _, p := range f.Projects {
		if sameRepoKey(p) == sameRepoKey(target) || strings.EqualFold(filepath.Base(p), target) {
			found = true
			continue
		}
		kept = append(kept, p)
	}
	if !found {
		return fmt.Errorf("%s is not in crew's project list", target)
	}
	f.Projects = kept
	return writeProjects(f)
}

func cmdProjects(args []string) error {
	sub := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("projects "+sub, flag.ContinueOnError)
	dir := fs.String("dir", "", "")
	asJSON := fs.Bool("json", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	switch sub {
	case "list":
		list := knownProjects()
		if *asJSON {
			return json.NewEncoder(os.Stdout).Encode(list)
		}
		if len(list) == 0 {
			fmt.Println("No projects yet. Add one with: crew projects add <folder or git URL>")
		}
		for _, p := range list {
			fmt.Printf("%-24s %s\n", p.Name, p.Repo)
		}
		return nil
	case "add":
		if len(pos) != 1 {
			return usageErr("usage: crew projects add <folder or git URL> [--dir DIR]")
		}
		root, err := addProject(pos[0], *dir)
		if err != nil {
			return err
		}
		fmt.Printf("crew works on %s now.\n", root)
		if teamFileIn(root) == "" {
			fmt.Printf("It has no team.yaml yet; make one with: crew init --preset company --file %s\n", filepath.Join(root, "team.yaml"))
		}
		return nil
	case "remove":
		if len(pos) != 1 {
			return usageErr("usage: crew projects remove <folder>")
		}
		return removeProject(pos[0])
	}
	return usageErr("usage: crew projects [list] | add <folder or git URL> [--dir DIR] | remove <folder>")
}
