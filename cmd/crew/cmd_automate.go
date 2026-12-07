// crew automate: start the team file's recurring jobs.

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"crew/internal/runner"
)

func cmdAutomate(args []string) error {
	if len(args) == 0 {
		return usageErr("usage: crew automate list|once|watch [--repo DIR] [--team team.yaml]")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "list", "once", "watch":
	default:
		return usageErr("unknown automate command %q (list, once, watch)", sub)
	}
	fs := flag.NewFlagSet("automate "+sub, flag.ContinueOnError)
	repo := fs.String("repo", ".", "")
	team := fs.String("team", "", "")
	poll := fs.Duration("poll", 30*time.Second, "")
	if _, err := parse(fs, rest); err != nil {
		return err
	}
	root := gitRoot(*repo)
	if root == "" {
		return usageErr("%s is not inside a git repository", *repo)
	}
	teamPath := *team
	if teamPath == "" {
		for _, f := range []string{"team.yaml", "team.yml", filepath.Join(".crew", "team.yaml")} {
			if _, err := os.Stat(filepath.Join(root, f)); err == nil {
				teamPath = filepath.Join(root, f)
				break
			}
		}
		if teamPath == "" {
			return usageErr("no team file in %s; create one with: crew init --preset company", root)
		}
	}
	teamPath, _ = filepath.Abs(teamPath)
	load := func() (*runner.Scheduler, error) {
		t, err := loadTeam(teamPath, nil)
		if err != nil {
			return nil, err
		}
		return &runner.Scheduler{Repo: root, TeamPath: teamPath, Team: t, Logf: func(f string, a ...any) { eprintf(f+"\n", a...) }}, nil
	}
	sched, err := load()
	if err != nil {
		return err
	}
	if err := sched.Check(); err != nil {
		return usageErr("%v", err)
	}
	home, err := repoState(root)
	if err != nil {
		return err
	}
	st, err := runner.OpenStore(home)
	if err != nil {
		return err
	}
	defer st.Close()
	bind := func(s *runner.Scheduler) *runner.Scheduler {
		s.St, s.Home = st, home
		return s
	}
	bind(sched)

	// Ctrl+C stops scheduling: nothing more is recorded or launched, and
	// runners that already started keep going.
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	switch sub {
	case "list":
		return automateList(sched)
	case "once":
		return automateOnce(ctx, sched)
	}
	eprintf("watching %s every %s (ctrl+c stops scheduling; runs already started keep going)\n", filepath.Base(teamPath), *poll)
	last := ""
	for {
		err := watchPass(ctx, func() (*runner.Scheduler, error) {
			s, err := load()
			if err != nil {
				return nil, err
			}
			return bind(s), nil
		}, automateOnce)
		if msg := fmt.Sprint(err); err != nil && ctx.Err() == nil && msg != last {
			eprintf("crew: %v\n", err)
			last = msg
		} else if err == nil {
			last = ""
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(*poll):
		}
	}
}

// watchPass rereads the team file and dispatches what is due. A file that no
// longer loads or validates, or that now defines no jobs, schedules nothing:
// the previous schedule is not kept.
func watchPass(ctx context.Context, load func() (*runner.Scheduler, error), dispatch func(context.Context, *runner.Scheduler) error) error {
	s, err := load()
	if err != nil {
		return fmt.Errorf("%v (nothing is scheduled until the team file loads)", err)
	}
	if len(s.Team.Automations) == 0 {
		return errors.New("the team file defines no automations; nothing is scheduled")
	}
	if err := s.Check(); err != nil {
		return fmt.Errorf("%v (nothing is scheduled until it is fixed)", err)
	}
	return dispatch(ctx, s)
}

func automateList(s *runner.Scheduler) error {
	jobs, err := s.Status()
	if err != nil {
		return err
	}
	fmt.Printf("%-16s %-9s %-26s %-24s %s\n", "JOB", "EVERY", "NEXT DUE", "LATEST RUN", "STATUS")
	for _, j := range jobs {
		due := "on the next dispatch"
		if !j.NextDue.IsZero() {
			due = j.NextDue.Local().Format("2006-01-02 15:04:05")
		}
		run, status := "-", "-"
		if j.RunID != "" {
			run, status = j.RunID, j.RunStatus
		}
		fmt.Printf("%-16s %-9s %-26s %-24s %s\n", j.Job, fmt.Sprintf("%dm", j.Interval), due, run, status)
	}
	return nil
}

func automateOnce(ctx context.Context, s *runner.Scheduler) error {
	outs, err := s.Dispatch(ctx)
	if err != nil {
		return err
	}
	failed := false
	for _, o := range outs {
		switch o.Action {
		case "started":
			fmt.Printf("%s: started run %s\n", o.Job, o.RunID)
		case "recovered":
			fmt.Printf("%s: %s (run %s)\n", o.Job, o.Detail, o.RunID)
		case "failed":
			failed = true
			eprintf("%s: %v\n", o.Job, o.Err)
		default:
			fmt.Printf("%s: %s", o.Job, o.Action)
			if o.Detail != "" {
				fmt.Printf(" (%s)", o.Detail)
			}
			fmt.Println()
		}
	}
	if failed {
		return &exitErr{code: exitFailure}
	}
	return nil
}
