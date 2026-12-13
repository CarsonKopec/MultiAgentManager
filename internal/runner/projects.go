package runner

import (
	"bufio"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Where crew keeps state. Each repository keeps its runs in its own .crew
// directory: the run database (chats, tasks, events) and every run's
// directory (logs, worktrees, socket). ~/.crew only lists those
// repositories, so a command run elsewhere (crew status, crew attach <run>)
// finds their runs. $CREW_HOME, when set, is one state directory shared by
// every repository instead; the runner process is told its run's state
// directory that way.

const stateDirName = ".crew"

// SharedHome returns $CREW_HOME: when set, the one state directory for
// every repository.
func SharedHome() string { return os.Getenv("CREW_HOME") }

// UserDir returns ~/.crew, which lists the repositories that have runs.
func UserDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return stateDirName
	}
	return filepath.Join(home, stateDirName)
}

// StateDir returns the state directory for the repository at root.
func StateDir(root string) string {
	if h := SharedHome(); h != "" {
		return h
	}
	return filepath.Join(root, stateDirName)
}

// stateIgnore keeps crew's state out of version control. A team file kept
// in .crew stays visible to git.
const stateIgnore = `# crew's state for this repository: the run database (chats, tasks,
# events) and each run's logs and working copies. Not for version control.
crew.db
crew.db-*
runs/
reports/
.gitignore
`

// PrepareProject creates the repository's state directory, keeps it out of
// version control and records the repository so commands run elsewhere
// find its runs. It returns the state directory.
func PrepareProject(root string) (string, error) {
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	dir := StateDir(root)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if SharedHome() != "" {
		return dir, nil
	}
	ignore := filepath.Join(dir, ".gitignore")
	if _, err := os.Stat(ignore); os.IsNotExist(err) {
		if err := os.WriteFile(ignore, []byte(stateIgnore), 0o644); err != nil {
			return "", err
		}
	}
	return dir, addProject(root)
}

// HasRuns reports whether dir holds a run database.
func HasRuns(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "crew.db"))
	return err == nil
}

func projectsFile() string { return filepath.Join(UserDir(), "projects") }

// addProject records a repository in ~/.crew/projects, one path per line.
func addProject(root string) error {
	for _, p := range readProjects() {
		if SamePath(p, root) {
			return nil
		}
	}
	if err := os.MkdirAll(UserDir(), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(projectsFile(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(root + "\n")
	return err
}

func readProjects() []string {
	f, err := os.Open(projectsFile())
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if p := strings.TrimSpace(sc.Text()); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Projects returns the recorded repositories that still have runs.
func Projects() []string {
	var out []string
	for _, p := range readProjects() {
		if HasRuns(StateDir(p)) && !containsPath(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// LegacyState returns ~/.crew while it still holds runs from before each
// repository kept its own (crew migrate moves them), else "".
func LegacyState() string {
	if SharedHome() != "" {
		return ""
	}
	if d := UserDir(); HasRuns(d) {
		return d
	}
	return ""
}

// StateDirs lists the state directories that may hold runs, the given ones
// first: with $CREW_HOME only that one; otherwise the recorded
// repositories' and ~/.crew from before per-repository state. Only
// directories with a run database are listed.
func StateDirs(first ...string) []string {
	if h := SharedHome(); h != "" {
		return []string{h}
	}
	var out []string
	add := func(d string) {
		if d != "" && HasRuns(d) && !containsPath(out, d) {
			out = append(out, d)
		}
	}
	for _, d := range first {
		add(d)
	}
	for _, p := range Projects() {
		add(StateDir(p))
	}
	add(LegacyState())
	return out
}

// SamePath compares two paths, ignoring case on Windows.
func SamePath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func containsPath(list []string, p string) bool {
	for _, x := range list {
		if SamePath(x, p) {
			return true
		}
	}
	return false
}
