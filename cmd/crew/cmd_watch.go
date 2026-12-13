// Commands that inspect runs: status, logs and export.

package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"time"

	"crew/internal/config"
	"crew/internal/coord"
	"crew/internal/model"
	"crew/internal/redact"
	"crew/internal/runner"
	"crew/internal/sanitize"
	"crew/internal/store"
)

// ---- status / logs ------------------------------------------------------

func cmdStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "")
	limit := fs.Int("limit", 20, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 1 {
		st, run, err := openRun(pos[0])
		if err != nil {
			return err
		}
		defer st.Close()
		s := runner.LoadStatus(st, runHome(run.ID), run, true)
		if *asJSON {
			printJSON(s)
			return nil
		}
		printRunDetail(st, s)
		return nil
	}
	out, err := listStatuses(*limit, nil)
	if err != nil {
		return err
	}
	if *asJSON {
		printJSON(out)
		return nil
	}
	if len(out) == 0 {
		fmt.Println("no runs yet — start one with: crew run --task \"...\"")
		return nil
	}
	fmt.Printf("%-20s %-11s %-8s %-6s %-8s %-6s %s\n", "RUN", "STATUS", "RUNNER", "TURNS", "ELAPSED", "INPUT", "GOAL")
	for _, s := range out {
		input := ""
		if n := s.Questions + s.Approvals; n > 0 {
			input = fmt.Sprintf("%d", n)
		}
		status := string(s.Run.Status)
		if s.Interrupted {
			status = "interrupted"
		}
		fmt.Printf("%-20s %-11s %-8s %-6d %-8s %-6s %s\n", s.Run.ID, status, s.Runner, s.Run.TotalTurns,
			s.Run.Elapsed(time.Now()).Round(time.Second), input, sanitize.OneLine(s.Run.Goal, 60))
	}
	return nil
}

func printRunDetail(st *store.Store, s *runner.Status) {
	r := s.Run
	fmt.Printf("run      %s\nstatus   %s %s\nrunner   %s\nrepo     %s\nbranch   %s (base %s)\nturns    %d\nelapsed  %s\n",
		r.ID, r.Status, r.StatusReason, s.Runner, r.RepoPath, r.Branch, short(r.BaseCommit), r.TotalTurns, r.Elapsed(time.Now()).Round(time.Second))
	if r.CostKnown {
		fmt.Printf("cost     $%.4f (%d in / %d out tokens)\n", r.CostUSD, r.InputTokens, r.OutputTokens)
	} else {
		fmt.Printf("usage    %d in / %d out tokens (cost unavailable)\n", r.InputTokens, r.OutputTokens)
	}
	if r.PRURL != "" {
		fmt.Printf("pr       %s\n", r.PRURL)
	}
	fmt.Printf("goal     %s\n\n", sanitize.OneLine(r.Goal, 200))
	if s.Interrupted {
		fmt.Printf("INTERRUPTED: the run is %s but %s.\n  resume: crew resume %s    cancel: crew cancel %s\n\n", r.Status, stoppedSince(r), r.ID, r.ID)
	}
	agents, _ := st.ListAgents(r.ID)
	fmt.Println("AGENTS")
	for _, a := range agents {
		fmt.Printf("  %-12s %-9s %-12s %-6s %-16s %s\n", a.Name, a.Role, a.Backend, a.Location, a.State, sanitize.OneLine(a.StateReason, 60))
	}
	fmt.Println("TASKS")
	for _, t := range s.Tasks {
		fmt.Printf("  #%-3d %-10s %-18s %-12s %s\n", t.Seq, t.Kind, t.State.Label(), nameOf(agents, t.OwnerAgentID), sanitize.OneLine(t.Title+" "+t.StateReason, 70))
	}
	for _, a := range approvedReports(st, r.ID) {
		fmt.Printf("\n%-8s %s (%d bytes, %s)\n", a.Kind, a.Path, a.Size, a.Label)
	}
	if s.Questions+s.Approvals > 0 {
		fmt.Printf("\n%d question(s) and %d approval(s) need you: crew inbox %s\n", s.Questions, s.Approvals, r.ID)
	}
}

// stoppedSince says when an interrupted run's runner stopped.
func stoppedSince(r *model.Run) string {
	if r.RunnerBeat != nil {
		d := time.Since(*r.RunnerBeat)
		when := fmt.Sprintf("%d minutes", int(d.Minutes()))
		switch {
		case d >= 48*time.Hour:
			when = fmt.Sprintf("%d days", int(d.Hours()/24))
		case d >= 2*time.Hour:
			when = fmt.Sprintf("%d hours", int(d.Hours()))
		}
		return "its runner stopped " + when + " ago"
	}
	return "no runner is serving it"
}

// approvedReports returns the reports and answers accepted by review.
func approvedReports(st *store.Store, runID string) []runner.Deliverable {
	return runner.Deliverables(st, runID)
}

func cmdLogs(args []string) error {
	fs := flag.NewFlagSet("logs", flag.ContinueOnError)
	follow := fs.Bool("follow", false, "")
	fs.BoolVar(follow, "f", false, "")
	asJSON := fs.Bool("json", false, "")
	taskRef := fs.String("task", "", "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageErr("usage: crew logs <run-id> [--follow]")
	}
	st, run, err := openRun(pos[0])
	if err != nil {
		return err
	}
	defer st.Close()
	taskID := ""
	if *taskRef != "" {
		t, err := st.FindTask(run.ID, *taskRef)
		if err != nil {
			return err
		}
		taskID = t.ID
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	var cursor int64
	for {
		evs, err := st.EventsAfter(run.ID, cursor, taskID, 1000)
		if err != nil {
			return err
		}
		for _, e := range evs {
			printEvent(e, *asJSON)
			cursor = e.Seq
		}
		if len(evs) == 1000 {
			continue
		}
		if !*follow {
			return nil
		}
		cur, err := st.GetRun(run.ID)
		if err == nil && cur.Status.Terminal() && len(evs) == 0 {
			return nil
		}
		select {
		case <-sig:
			return nil
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// ---- export -------------------------------------------------------------

// exportRun renders a run's full record as JSON, redacted like persisted
// logs.
func exportRun(st *store.Store, run *model.Run) ([]byte, error) {
	e, err := coord.BuildExport(&st.Q, run.ID)
	if err != nil {
		return nil, err
	}
	red := redact.New()
	if cfg, err := config.FromSnapshot(run.ConfigJSON); err == nil {
		for _, a := range cfg.Agents {
			if a.APIKeyEnv != "" {
				red.AddEnv(a.APIKeyEnv)
			}
		}
		if cfg.Publish.TokenEnv != "" {
			red.AddEnv(cfg.Publish.TokenEnv)
		}
	}
	b, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return nil, err
	}
	return red.Bytes(b), nil
}

func cmdExport(args []string) error {
	fs := flag.NewFlagSet("export", flag.ContinueOnError)
	format := fs.String("format", "json", "")
	out := fs.String("o", "", "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageErr("usage: crew export <run-id> --format json [-o file]")
	}
	if *format != "json" {
		return usageErr("unsupported format %q (json)", *format)
	}
	st, run, err := openRun(pos[0])
	if err != nil {
		return err
	}
	defer st.Close()
	b, err := exportRun(st, run)
	if err != nil {
		return err
	}
	if *out == "" {
		os.Stdout.Write(b)
		fmt.Println()
		return nil
	}
	if err := os.WriteFile(*out, b, 0o600); err != nil {
		return err
	}
	eprintf("exported %s to %s (%s)\n", run.ID, *out, humanSize(int64(len(b))))
	return nil
}
