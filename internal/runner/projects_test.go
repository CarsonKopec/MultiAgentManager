package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// isolateUser points the user's home directory at a scratch directory, so
// ~/.crew is the test's own.
func isolateUser(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	t.Setenv("CREW_HOME", "")
	return home
}

func TestPrepareProjectKeepsStateInTheRepository(t *testing.T) {
	user := isolateUser(t)
	repo := t.TempDir()
	dir, err := PrepareProject(repo)
	if err != nil {
		t.Fatal(err)
	}
	if !SamePath(dir, filepath.Join(repo, ".crew")) {
		t.Fatalf("state dir %s", dir)
	}
	ignore, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if err != nil || !strings.Contains(string(ignore), "crew.db") || strings.Contains(string(ignore), "team.yaml") {
		t.Fatalf(".gitignore: %v\n%s", err, ignore)
	}
	// A .gitignore the operator edited is left alone, and the repository is
	// recorded once.
	os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("mine\n"), 0o644)
	if _, err := PrepareProject(repo); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, ".gitignore")); string(b) != "mine\n" {
		t.Fatalf(".gitignore rewritten: %q", b)
	}
	list, _ := os.ReadFile(filepath.Join(user, ".crew", "projects"))
	if n := strings.Count(string(list), "\n"); n != 1 {
		t.Fatalf("projects file lists %d entries:\n%s", n, list)
	}
	// Only repositories that hold runs are searched.
	if p := Projects(); len(p) != 0 {
		t.Fatalf("projects without runs: %v", p)
	}
	st, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	if p := Projects(); len(p) != 1 || !SamePath(p[0], repo) {
		t.Fatalf("projects: %v", p)
	}
	if d := StateDirs(); len(d) != 1 || !SamePath(d[0], dir) {
		t.Fatalf("state dirs: %v", d)
	}
	// ~/.crew from before per-repository state is searched last.
	if LegacyState() != "" {
		t.Fatal("legacy state without a database")
	}
	legacy := filepath.Join(user, ".crew")
	st, err = OpenStore(legacy)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	other := filepath.Join(t.TempDir(), ".crew")
	os.MkdirAll(other, 0o700)
	os.WriteFile(filepath.Join(other, "crew.db"), nil, 0o600)
	d := StateDirs(other)
	if len(d) != 3 || !SamePath(d[0], other) || !SamePath(d[1], dir) || !SamePath(d[2], legacy) {
		t.Fatalf("state dirs: %v", d)
	}
}

func TestCrewHomeIsOneSharedStateDirectory(t *testing.T) {
	isolateUser(t)
	shared := t.TempDir()
	t.Setenv("CREW_HOME", shared)
	repo := t.TempDir()
	dir, err := PrepareProject(repo)
	if err != nil {
		t.Fatal(err)
	}
	if dir != shared {
		t.Fatalf("state dir %s, want %s", dir, shared)
	}
	if _, err := os.Stat(filepath.Join(repo, ".crew")); !os.IsNotExist(err) {
		t.Fatal("created .crew in the repository although CREW_HOME is set")
	}
	if d := StateDirs(); len(d) != 1 || d[0] != shared {
		t.Fatalf("state dirs: %v", d)
	}
}
