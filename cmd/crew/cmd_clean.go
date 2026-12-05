// Commands that remove runs: delete and prune.

package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mattn/go-isatty"

	"crew/internal/model"
	"crew/internal/runner"
	"crew/internal/sanitize"
)

// cleanFlags are the options delete and prune share.
type cleanFlags struct {
	force, deleteBranches, noReports, dryRun, asJSON bool
	export                                           string
}

func (c *cleanFlags) register(fs *flag.FlagSet) {
	fs.BoolVar(&c.deleteBranches, "delete-branches", false, "")
	fs.BoolVar(&c.deleteBranches, "delete-branch", false, "")
	fs.BoolVar(&c.noReports, "no-reports", false, "")
	fs.BoolVar(&c.dryRun, "dry-run", false, "")
	fs.BoolVar(&c.asJSON, "json", false, "")
	fs.StringVar(&c.export, "export", "", "")
}

// cmdDelete removes the named runs.
func cmdDelete(args []string) error {
	fs := flag.NewFlagSet("delete", flag.ContinueOnError)
	var c cleanFlags
	c.register(fs)
	fs.BoolVar(&c.force, "force", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return usageErr("usage: crew delete <run>... [--force] [--delete-branch] [--no-reports] [--export DIR] [--dry-run]")
	}
	var done []*runner.Removed
	var failed []string
	for _, ref := range pos {
		run, dir, err := locateRun(ref)
		if err != nil {
			return err
		}
		r, err := removeOne(dir, run, c)
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", run.ID, err))
			continue
		}
		done = append(done, r)
	}
	reportRemoved(done, c)
	if len(failed) > 0 {
		return errors.New("not removed:\n  " + strings.Join(failed, "\n  "))
	}
	return nil
}

// cmdPrune removes finished runs of this repository (or of every
// repository with --all), optionally only those finished before a cutoff.
func cmdPrune(args []string) error {
	fs := flag.NewFlagSet("prune", flag.ContinueOnError)
	var c cleanFlags
	c.register(fs)
	older := fs.String("older-than", "", "")
	all := fs.Bool("all", false, "")
	yes := fs.Bool("yes", false, "")
	fs.BoolVar(yes, "y", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usageErr("usage: crew prune [--older-than 7d] [--all] [--delete-branches] [--no-reports] [--export DIR] [--dry-run] [--yes]")
	}
	var age time.Duration
	if *older != "" {
		if age, err = parseAge(*older); err != nil {
			return usageErr("--older-than: %v", err)
		}
	}
	root := ""
	if wd, err := os.Getwd(); err == nil {
		root = gitRoot(wd)
	}
	var dirs []string
	switch {
	case *all:
		dirs = runner.StateDirs(cwdState())
	case root == "":
		return usageErr("crew prune works on the repository in this directory; run it inside one, or pass --all")
	default:
		dirs = []string{cwdState()}
	}
	type cand struct {
		run *model.Run
		dir string
	}
	var cands []cand
	for _, dir := range dirs {
		if !runner.HasRuns(dir) {
			continue
		}
		st, err := runner.OpenStore(dir)
		if err != nil {
			return err
		}
		runs, err := st.ListRuns(100000)
		st.Close()
		if err != nil {
			return err
		}
		for _, r := range runs {
			if !r.Status.Terminal() || (!*all && root != "" && !sameDir(r.RepoPath, root)) {
				continue
			}
			finished := r.CreatedAt
			if r.FinishedAt != nil {
				finished = *r.FinishedAt
			}
			if age > 0 && time.Since(finished) < age {
				continue
			}
			cands = append(cands, cand{r, dir})
		}
	}
	if len(cands) == 0 {
		if !c.asJSON {
			fmt.Println("no finished runs to remove")
		} else {
			printJSON([]any{})
		}
		return nil
	}
	if !c.dryRun && !*yes && !c.asJSON {
		if !isatty.IsTerminal(os.Stdin.Fd()) && !isatty.IsCygwinTerminal(os.Stdin.Fd()) {
			return usageErr("crew prune would remove %d run(s); pass --yes to confirm, or --dry-run to list them", len(cands))
		}
		for _, x := range cands {
			fmt.Printf("  %s  %-9s %s\n", x.run.ID, x.run.Status, sanitize.OneLine(x.run.Goal, 60))
		}
		fmt.Printf("Remove these %d run(s)? Their worktrees, checkouts, logs and records are deleted; reviewed reports are kept. [y/N] ", len(cands))
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			fmt.Println("nothing removed")
			return nil
		}
	}
	var done []*runner.Removed
	var failed []string
	for _, x := range cands {
		r, err := removeOne(x.dir, x.run, c)
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", x.run.ID, err))
			continue
		}
		done = append(done, r)
	}
	reportRemoved(done, c)
	if len(failed) > 0 {
		return errors.New("not removed:\n  " + strings.Join(failed, "\n  "))
	}
	return nil
}

// removeOne exports (if asked) and removes one run held in state dir dir.
func removeOne(dir string, run *model.Run, c cleanFlags) (*runner.Removed, error) {
	st, err := runner.OpenStore(dir)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	if c.export != "" && !c.dryRun {
		b, err := exportRun(st, run)
		if err != nil {
			return nil, fmt.Errorf("export: %w", err)
		}
		if err := os.MkdirAll(c.export, 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(c.export, run.ID+".json"), b, 0o600); err != nil {
			return nil, err
		}
	}
	opt := runner.RemoveOptions{Unfinished: c.force, DeleteBranch: c.deleteBranches, DryRun: c.dryRun}
	if !c.noReports {
		opt.ReportsDir = runner.ReportsDir(dir)
	}
	return runner.RemoveRun(context.Background(), st, dir, run, opt)
}

func reportRemoved(done []*runner.Removed, c cleanFlags) {
	if c.asJSON {
		if done == nil {
			done = []*runner.Removed{}
		}
		printJSON(done)
		return
	}
	verb, keep := "removed", "kept"
	if c.dryRun {
		verb, keep = "would remove", "would keep"
	}
	var total int64
	var kept []string
	for _, r := range done {
		total += r.Bytes
		line := fmt.Sprintf("%s %s (%s, %s)", verb, r.Run.ID, r.Run.Status, humanSize(r.Bytes))
		for _, p := range r.Reports {
			line += "\n  " + keep + " " + p
		}
		if c.export != "" && !c.dryRun {
			line += "\n  exported " + filepath.Join(c.export, r.Run.ID+".json")
		}
		fmt.Println(line)
		if r.KeptBranch != "" {
			kept = append(kept, r.KeptBranch)
		}
	}
	if len(done) > 1 {
		fmt.Printf("%s %d runs, %s\n", verb, len(done), humanSize(total))
	}
	for _, k := range kept {
		fmt.Printf("%s branch: %s (remove it with --delete-branches)\n", keep, k)
	}
}

// parseAge reads a duration that may use days ("7d", "36h", "90m").
func parseAge(s string) (time.Duration, error) {
	if d, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.ParseFloat(d, 64)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("invalid age %q", s)
		}
		return time.Duration(n * float64(24*time.Hour)), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("invalid age %q (for example 7d, 36h)", s)
	}
	return d, nil
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// sameDir compares two directory paths, ignoring case on Windows.
func sameDir(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if filepath.Separator == '\\' {
		return strings.EqualFold(a, b)
	}
	return a == b
}
