// crew migrate: move runs that earlier versions kept in ~/.crew into their
// repositories' own .crew folders.

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"crew/internal/model"
	"crew/internal/runner"
	"crew/internal/store"
)

func cmdMigrate(args []string) error {
	fset := flag.NewFlagSet("migrate", flag.ContinueOnError)
	dry := fset.Bool("dry-run", false, "")
	if _, err := parse(fset, args); err != nil {
		return err
	}
	if runner.SharedHome() != "" {
		return usageErr("CREW_HOME is set, so every repository's runs stay in %s; unset it to keep runs in each repository", runner.SharedHome())
	}
	legacy := runner.LegacyState()
	if legacy == "" {
		fmt.Println("nothing to move: every run is already kept in its repository")
		return nil
	}
	res, err := migrateRuns(legacy, *dry, os.Stdout)
	if err != nil {
		return err
	}
	switch {
	case *dry:
		fmt.Printf("\n%d run(s) would move, %d would stay. Run crew migrate to move them.\n", res.moved, res.kept)
	case res.kept == 0:
		fmt.Printf("\nmoved %d run(s). A copy of the old database is at %s\n", res.moved, res.backup)
	default:
		fmt.Printf("\nmoved %d run(s); %d stay in %s. A copy of the old database is at %s\n", res.moved, res.kept, legacy, res.backup)
	}
	return nil
}

type migrateResult struct {
	moved, kept int
	backup      string
}

// migrateRuns moves each run in the shared state directory legacy into its
// repository's state directory: its records, then its run directory (logs,
// working copies), whose Git worktrees are then repaired. Runs whose runner
// is still going, or whose repository is gone, stay.
func migrateRuns(legacy string, dry bool, out io.Writer) (*migrateResult, error) {
	say := func(format string, a ...any) { fmt.Fprintf(out, format+"\n", a...) }
	src, err := runner.OpenStore(legacy)
	if err != nil {
		return nil, err
	}
	runs, err := src.ListRuns(1 << 20)
	if err != nil {
		src.Close()
		return nil, err
	}
	res := &migrateResult{}
	if !dry && len(runs) > 0 {
		res.backup = filepath.Join(legacy, "crew.db.bak-"+time.Now().Format("20060102-150405"))
		for i := 2; ; i++ {
			if _, err := os.Stat(res.backup); os.IsNotExist(err) {
				break
			}
			res.backup = filepath.Join(legacy, fmt.Sprintf("crew.db.bak-%s-%d", time.Now().Format("20060102-150405"), i))
		}
		if err := src.Backup(res.backup); err != nil {
			src.Close()
			return nil, fmt.Errorf("back up %s: %w", src.Path, err)
		}
	}
	for i := len(runs) - 1; i >= 0; i-- { // oldest first
		r := runs[i]
		root, why := migrateTarget(legacy, r)
		if why != "" {
			say("keep %s  %s", r.ID, why)
			res.kept++
			continue
		}
		dest := runner.StateDir(root)
		if dry {
			say("move %s  %-9s → %s", r.ID, r.Status, dest)
			res.moved++
			continue
		}
		if err := migrateRun(src, legacy, r, root); err != nil {
			say("keep %s  %v", r.ID, err)
			res.kept++
			continue
		}
		say("moved %s → %s", r.ID, dest)
		res.moved++
	}
	left, _ := src.CountRuns()
	src.Close()
	if !dry && left == 0 {
		// Nothing is left in the old database: remove it (the backup stays)
		// so commands stop looking there.
		for _, f := range []string{"crew.db", "crew.db-wal", "crew.db-shm"} {
			_ = os.Remove(filepath.Join(legacy, f))
		}
		_ = os.Remove(filepath.Join(legacy, "runs")) // only if empty
	}
	return res, nil
}

// migrateTarget returns the repository a run moves to, or why it stays.
func migrateTarget(legacy string, r *model.Run) (string, string) {
	if _, ok := runner.Alive(legacy, r.ID); ok {
		return "", "its runner is still going (an older crew); move it once the runner stops"
	}
	if _, err := os.Stat(r.RepoPath); err != nil {
		return "", "its repository " + r.RepoPath + " is gone"
	}
	root := gitRoot(r.RepoPath)
	if root == "" {
		return "", r.RepoPath + " is no longer a git repository"
	}
	return root, ""
}

// migrateRun moves one run. If the run directory cannot move, the copied
// records are removed again and the run stays where it was.
func migrateRun(src *store.Store, legacy string, r *model.Run, root string) error {
	dest, err := runner.PrepareProject(root)
	if err != nil {
		return err
	}
	dst, err := runner.OpenStore(dest)
	if err != nil {
		return err
	}
	defer dst.Close()
	had, err := dst.HasRun(r.ID)
	if err != nil {
		return err
	}
	if !had { // a run already copied by an interrupted migrate is not copied twice
		if err := dst.ImportRun(src.Path, r.ID); err != nil {
			return err
		}
	}
	undo := func(err error) error {
		if !had {
			_ = dst.DeleteRun(r.ID)
		}
		return err
	}
	oldDir, newDir := runner.RunDir(legacy, r.ID), runner.RunDir(dest, r.ID)
	if _, err := os.Stat(oldDir); err == nil {
		if _, err := os.Stat(newDir); err == nil {
			return undo(fmt.Errorf("%s already exists", newDir))
		}
		if err := os.MkdirAll(filepath.Dir(newDir), 0o700); err != nil {
			return undo(err)
		}
		if err := os.Rename(oldDir, newDir); err != nil {
			var le *os.LinkError
			if errors.As(err, &le) {
				err = le.Err
			}
			return undo(fmt.Errorf("cannot move %s (%v); is a program still using it?", oldDir, err))
		}
		if err := repairWorktrees(r.RepoPath, newDir); err != nil {
			fmt.Fprintf(os.Stderr, "crew: %s: %v\n", r.ID, err)
		}
	}
	if err := dst.RewriteRunPaths(r.ID, oldDir, newDir); err != nil {
		return err
	}
	return src.DeleteRun(r.ID)
}

// repairWorktrees tells Git where the run's worktrees (its working copy,
// review and check checkouts) now are.
func repairWorktrees(repo, runDir string) error {
	var paths []string
	base := strings.Count(filepath.Clean(runDir), string(filepath.Separator))
	_ = filepath.WalkDir(runDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		if fi, err := os.Lstat(filepath.Join(p, ".git")); err == nil && !fi.IsDir() {
			paths = append(paths, p) // a worktree: its .git is a file
			return filepath.SkipDir
		}
		if strings.Count(filepath.Clean(p), string(filepath.Separator))-base >= 2 {
			return filepath.SkipDir
		}
		return nil
	})
	if len(paths) == 0 {
		return nil
	}
	out, err := exec.Command("git", append([]string{"-C", repo, "worktree", "repair"}, paths...)...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("git worktree repair: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// legacyNotice tells the home screen about runs of this repository that an
// earlier version kept in ~/.crew.
func legacyNotice(root string) string {
	legacy := runner.LegacyState()
	if legacy == "" {
		return ""
	}
	st, err := runner.OpenStore(legacy)
	if err != nil {
		return ""
	}
	defer st.Close()
	runs, _ := st.ListRuns(1 << 20)
	n := 0
	for _, r := range runs {
		if runner.SamePath(r.RepoPath, root) {
			n++
		}
	}
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("crew migrate moves this repository's %d earlier run(s) here from ~/.crew", n)
}

// doctorState is where crew doctor checks that runs can be kept: the
// current repository's state directory, or a scratch directory outside a
// repository. done removes the scratch directory.
func doctorState() (string, func()) {
	if h := runner.SharedHome(); h != "" {
		return h, func() {}
	}
	if dir, err := os.Getwd(); err == nil && gitRoot(dir) != "" {
		if s, err := repoState(dir); err == nil {
			return s, func() {}
		}
	}
	tmp, err := os.MkdirTemp("", "crew-doctor-")
	if err != nil {
		return runner.UserDir(), func() {}
	}
	return tmp, func() { os.RemoveAll(tmp) }
}
