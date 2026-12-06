// Operator commands that act on a run (also available in the TUI): pause,
// resume, cancel, inbox, reply, approve, message, task, retry, reassign,
// extend and apply.

package main

import (
	"context"
	"flag"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"crew/internal/config"
	"crew/internal/coord"
	"crew/internal/docref"
	"crew/internal/model"
	"crew/internal/runner"
	"crew/internal/sanitize"
)

func cmdControl(cmd string, args []string) error {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	headless := fs.Bool("headless", false, "")
	asJSON := fs.Bool("json", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageErr("usage: crew %s <run-id>", cmd)
	}
	run, err := withRun(pos[0], func(call func(string, any, any) error) error {
		return call(cmd, nil, nil)
	}, func(c *coord.Coordinator) error {
		switch cmd {
		case "pause":
			return c.Pause("human")
		case "resume":
			return c.Resume("human")
		default:
			if err := c.RequestCancel("human"); err != nil {
				return err
			}
			// No runner: nothing is executing, so cancellation completes now.
			return c.FinalizeCancel(nil)
		}
	})
	if err != nil {
		return err
	}
	switch cmd {
	case "resume":
		// resume reconciles interrupted work and continues scheduling.
		if *headless || !isTTY() {
			if _, ok := runner.Alive(runHome(run.ID), run.ID); ok {
				eprintf("run %s resumed in its running runner; follow with: crew logs %s --follow\n", run.ID, run.ID)
				return nil
			}
			return headlessRun(run.ID, *asJSON)
		}
		if err := runner.Spawn(runHome(run.ID), run.ID); err != nil {
			return err
		}
		eprintf("run %s resumed\n", run.ID)
	case "pause":
		eprintf("run %s paused: no new turns will start; active turns finish at their boundary\n", run.ID)
	case "cancel":
		eprintf("cancellation requested for %s; active processes are being stopped (crew status %s)\n", run.ID, run.ID)
	}
	return nil
}

// cancelRun cancels a run through its runner, or directly when none serves
// it (nothing is executing, so cancellation completes at once).
func cancelRun(ref string) error {
	_, err := withRun(ref, func(call func(string, any, any) error) error {
		return call("cancel", nil, nil)
	}, func(c *coord.Coordinator) error {
		if err := c.RequestCancel("human"); err != nil {
			return err
		}
		return c.FinalizeCancel(nil)
	})
	return err
}

// extendFlag is an extension: an amount to add, or unlimited to switch the
// limit off.
type extendFlag struct {
	n    float64
	cost bool
}

func (f *extendFlag) String() string { return strconv.FormatFloat(f.n, 'f', -1, 64) }

func (f *extendFlag) Set(s string) error {
	if config.IsNoLimit(s) {
		f.n = float64(config.NoLimit)
		return nil
	}
	n, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	switch {
	case err != nil || n < 0:
		return fmt.Errorf("%q: give an amount to add, or unlimited for no limit", s)
	case !f.cost && n != math.Trunc(n):
		return fmt.Errorf("%q: give a whole number, or unlimited for no limit", s)
	}
	f.n = n
	return nil
}

func cmdExtend(args []string) error {
	fs := flag.NewFlagSet("extend", flag.ContinueOnError)
	var turnsF, minutesF, revisionsF extendFlag
	costF := extendFlag{cost: true}
	fs.Var(&turnsF, "turns", "")
	fs.Var(&minutesF, "minutes", "")
	fs.Var(&revisionsF, "revisions", "")
	fs.Var(&costF, "cost", "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	turns, minutes, revisions, cost := int(turnsF.n), int(minutesF.n), int(revisionsF.n), costF.n
	if len(pos) != 1 || (turns == 0 && minutes == 0 && revisions == 0 && cost == 0) {
		return usageErr("usage: crew extend <run-id> [--turns N] [--minutes M] [--revisions R] [--cost USD]  (unlimited for N, M, R or USD removes that limit)")
	}
	_, err = withRun(pos[0], func(call func(string, any, any) error) error {
		return call("extend", map[string]any{"turns": turns, "minutes": minutes, "revisions": revisions, "cost_usd": cost}, nil)
	}, func(c *coord.Coordinator) error {
		return c.ExtendLimits(turns, minutes, revisions, cost, "human")
	})
	if err == nil {
		eprintf("limits extended\n")
	}
	return err
}

// ---- human input --------------------------------------------------------

func cmdInbox(args []string) error {
	fs := flag.NewFlagSet("inbox", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageErr("usage: crew inbox <run-id>")
	}
	st, run, err := openRun(pos[0])
	if err != nil {
		return err
	}
	defer st.Close()
	qs, _ := st.ListQuestions(run.ID, true)
	aps, _ := st.ListApprovals(run.ID, true)
	var human []*model.Question
	for _, q := range qs {
		if q.Addressee == model.HumanName {
			human = append(human, q)
		}
	}
	if *asJSON {
		printJSON(map[string]any{"questions": human, "approvals": aps})
		return nil
	}
	if len(human)+len(aps) == 0 {
		fmt.Println("nothing needs your input")
		return nil
	}
	for _, q := range human {
		fmt.Printf("QUESTION %s from %s (task %s)\n  %s\n  answer: crew reply %s %s \"...\"\n\n", q.ID, q.Asker, q.TaskID,
			sanitize.Terminal(strings.ReplaceAll(q.Text, "\n", "\n  ")), run.ID, q.ID)
	}
	plans, _ := st.ListPlans(run.ID)
	for _, a := range aps {
		fmt.Printf("APPROVAL %s [%s] requested by %s\n  action:   %s\n  target:   %s\n  revision: %s\n", a.ID, a.Kind, a.Requester,
			sanitize.OneLine(a.Action, 200), sanitize.OneLine(a.Target, 200), a.Revision)
		if a.Kind == model.ApprovePlan {
			for _, p := range plans {
				if p.Status == "proposed" {
					fmt.Printf("\n  Plan v%d by %s: %s\n\n%s\n\n  Acceptance criteria:\n", p.Version, p.Author, sanitize.Terminal(p.Summary), sanitize.Terminal(p.Body))
					for i, c := range p.Criteria {
						fmt.Printf("   %d. %s\n", i+1, sanitize.Terminal(c))
					}
				}
			}
		} else if len(a.Args) > 2 {
			fmt.Printf("  args:     %s\n", sanitize.OneLine(string(a.Args), 300))
		}
		fmt.Printf("\n  decide: crew approve %s %s [--reject] [--note \"...\"] [--edit-file plan.md]\n\n", run.ID, a.ID)
	}
	return nil
}

func cmdReply(args []string) error {
	fs := flag.NewFlagSet("reply", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 3 {
		return usageErr("usage: crew reply <run-id> <question-id> <text>")
	}
	text := strings.Join(pos[2:], " ")
	key := "cli-" + pos[1] + "-" + fmt.Sprint(time.Now().UnixNano())
	_, err = withRun(pos[0], func(call func(string, any, any) error) error {
		return call("reply", map[string]any{"question_id": pos[1], "text": text, "key": key}, nil)
	}, func(c *coord.Coordinator) error {
		_, err := c.Reply(model.HumanName, pos[1], text, key)
		return err
	})
	if err == nil {
		eprintf("reply recorded\n")
	}
	return err
}

func cmdApprove(args []string) error {
	fs := flag.NewFlagSet("approve", flag.ContinueOnError)
	reject := fs.Bool("reject", false, "")
	note := fs.String("note", "", "")
	editFile := fs.String("edit-file", "", "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return usageErr("usage: crew approve <run-id> <approval-id> [--reject] [--note text] [--edit-file plan.md]")
	}
	edited := ""
	if *editFile != "" {
		b, err := os.ReadFile(*editFile)
		if err != nil {
			return err
		}
		edited = string(b)
	}
	run, err := withRun(pos[0], func(call func(string, any, any) error) error {
		return call("decide", map[string]any{"approval_id": pos[1], "approve": !*reject, "note": *note, "edited": edited}, nil)
	}, func(c *coord.Coordinator) error {
		return c.DecideApproval(pos[1], !*reject, *note, edited, model.HumanName)
	})
	if err != nil {
		return err
	}
	verb := "approved"
	if *reject {
		verb = "rejected"
	}
	eprintf("%s %s; continue with: crew resume %s\n", verb, pos[1], run.ID)
	return nil
}

func cmdMessage(args []string) error {
	fs := flag.NewFlagSet("message", flag.ContinueOnError)
	taskRef := fs.String("task", "", "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 3 {
		return usageErr("usage: crew message <run-id> <agent> <text>")
	}
	text := strings.Join(pos[2:], " ")
	key := "cli-msg-" + fmt.Sprint(time.Now().UnixNano())
	docs, err := runDocs(pos[0], text)
	if err != nil {
		return err
	}
	_, err = withRun(pos[0], func(call func(string, any, any) error) error {
		return call("message", map[string]any{"to": pos[1], "task_id": *taskRef, "text": text, "key": key, "documents": docs}, nil)
	}, func(c *coord.Coordinator) error {
		_, err := c.HumanMessage(pos[1], *taskRef, text, key, docs...)
		return err
	})
	if err == nil {
		eprintf("message queued for %s\n", pos[1])
	}
	return err
}

func cmdTask(args []string) error {
	fs := flag.NewFlagSet("task", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 2 {
		return usageErr("usage: crew task <run-id> <description>")
	}
	desc := strings.Join(pos[1:], " ")
	docs, err := runDocs(pos[0], desc)
	if err != nil {
		return err
	}
	_, err = withRun(pos[0], func(call func(string, any, any) error) error {
		return call("create_task", map[string]any{"text": desc, "documents": docs}, nil)
	}, func(c *coord.Coordinator) error {
		_, err := c.CreateTask(desc, model.HumanName, docs...)
		return err
	})
	if err == nil {
		eprintf("task created\n")
	}
	return err
}

// runDocs resolves @path references for a message or task in a run.
func runDocs(ref, text string) ([]docref.Doc, error) {
	run, err := findRun(ref)
	if err != nil {
		return nil, err
	}
	docs, err := resolveDocs(text, run.RepoPath)
	if err != nil {
		return nil, usageErr("%v", err)
	}
	return docs, nil
}

func cmdTaskOp(cmd string, args []string) error {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if (cmd == "retry" && len(pos) != 2) || (cmd == "reassign" && len(pos) != 3) {
		return usageErr("usage: crew retry <run-id> <task> | crew reassign <run-id> <task> <agent>")
	}
	agent := ""
	if len(pos) == 3 {
		agent = pos[2]
	}
	_, err = withRun(pos[0], func(call func(string, any, any) error) error {
		return call(cmd, map[string]any{"task_id": pos[1], "agent": agent}, nil)
	}, func(c *coord.Coordinator) error {
		if cmd == "retry" {
			return c.RetryTask(pos[1], model.HumanName)
		}
		return c.Reassign(pos[1], agent, model.HumanName)
	})
	if err == nil {
		eprintf("%s recorded\n", cmd)
	}
	return err
}

// cmdApply merges a run's approved work into the branch checked out in its
// repository.
func cmdApply(args []string) error {
	fs := flag.NewFlagSet("apply", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageErr("usage: crew apply <run-id> [--json]")
	}
	var st *coord.ApplyState
	_, err = withRun(pos[0], func(call func(string, any, any) error) error {
		return call("apply", nil, &st)
	}, func(c *coord.Coordinator) error {
		var err error
		st, err = c.ApplyToRepo(context.Background(), model.HumanName)
		return err
	})
	if *asJSON && err == nil {
		printJSON(st)
		return nil
	}
	if err != nil {
		return &exitErr{code: exitFailure, msg: coord.ApplyMessage(st, err)}
	}
	fmt.Println(coord.ApplyMessage(st, nil))
	return nil
}
