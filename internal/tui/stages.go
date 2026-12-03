package tui

import (
	"fmt"
	"sort"
	"strings"

	"crew/internal/model"
	"crew/internal/sanitize"
)

// stage groups tasks by workflow step so the task list reads top-down as
// the work flows: plan, build, review.
type stage int

const (
	stagePlan stage = iota
	stageBuild
	stageReview
	stageOther
)

func stageOf(k model.TaskKind) stage {
	switch k {
	case model.KindPlan:
		return stagePlan
	case model.KindImplement:
		return stageBuild
	case model.KindReview:
		return stageReview
	}
	return stageOther
}

func (s stage) label() string {
	return [...]string{"Plan", "Build", "Review", "Other"}[s]
}

// sortTasks orders tasks by stage, then by sequence number.
func sortTasks(ts []*model.Task) {
	sort.SliceStable(ts, func(i, j int) bool {
		si, sj := stageOf(ts[i].Kind), stageOf(ts[j].Kind)
		if si != sj {
			return si < sj
		}
		return ts[i].Seq < ts[j].Seq
	})
}

// stageMark summarizes the tasks of one stage as a symbol and a word; the
// word carries the meaning, the symbol and color only help scanning.
func stageMark(ts []*model.Task) (string, string) {
	if len(ts) == 0 {
		return sDim.Render("○"), "pending"
	}
	var blocked, running, waiting, done, cancelled int
	for _, t := range ts {
		switch t.State {
		case model.TaskBlocked, model.TaskFailed:
			blocked++
		case model.TaskRunning, model.TaskReviewing:
			running++
		case model.TaskWaiting, model.TaskChangesRequested, model.TaskReadyForReview:
			waiting++
		case model.TaskCompleted:
			done++
		case model.TaskCancelled:
			cancelled++
		}
	}
	switch {
	case blocked > 0:
		return sBad.Render("!"), "blocked"
	case running > 0:
		return sGood.Bold(true).Render("●"), "active"
	case waiting > 0:
		return sWarn.Render("◐"), "waiting"
	case done > 0 && done+cancelled == len(ts):
		return sGood.Render("✓"), "done"
	case cancelled == len(ts):
		return sDim.Render("✗"), "cancelled"
	}
	return sDim.Render("○"), "queued"
}

// pipeline renders the run's progress through its stages, for example
// "Plan ✓ done › Build ● active rev 2 › Review ○ pending › Result ○". Once
// the pull request is published, a CI stage follows Review.
func (m *Model) pipeline() string {
	by := map[stage][]*model.Task{}
	for _, t := range m.snap.Tasks {
		by[stageOf(t.Kind)] = append(by[stageOf(t.Kind)], t)
	}
	var parts []string
	for _, s := range []stage{stagePlan, stageBuild, stageReview} {
		sym, word := stageMark(by[s])
		part := sBold.Render(s.label()) + " " + sym + " " + sDim.Render(word)
		if s == stageBuild {
			rev := 0
			for _, t := range by[s] {
				rev = max(rev, t.Revision)
			}
			if rev > 0 {
				part += sDim.Render(fmt.Sprintf(" rev %d", rev))
			}
		}
		if s == stageReview && len(by[s]) > 1 {
			part += sDim.Render(fmt.Sprintf(" ×%d", len(by[s])))
		}
		parts = append(parts, part)
	}
	result := sDim.Render("○ pending")
	switch r := m.snap.Run; r.Status {
	case model.RunCompleted:
		result = sGood.Render("✓ completed")
	case model.RunFailed:
		result = sBad.Render("✗ failed")
	case model.RunCancelled:
		result = sDim.Render("✗ cancelled")
	}
	if n := len(by[stageOther]); n > 0 {
		sym, word := stageMark(by[stageOther])
		parts = append(parts, sBold.Render("Other")+" "+sym+" "+sDim.Render(fmt.Sprintf("%s ×%d", word, n)))
	}
	if ci := m.snap.CI; ci != nil {
		sym, word := ciMark(ci)
		part := sBold.Render("CI") + " " + sym + " " + sDim.Render(word)
		if ci.Attempt > 1 {
			part += sDim.Render(fmt.Sprintf(" try %d", ci.Attempt))
		}
		parts = append(parts, part)
	}
	parts = append(parts, sBold.Render("Result")+" "+result)
	return strings.Join(parts, sDim.Render("  ›  "))
}

// ---- collapsed tool calls ------------------------------------------------

// toolRun collects consecutive tool events of one agent so the
// conversation shows them as a single line unless details are expanded.
type toolRun struct {
	actor, ts string
	calls     []*toolCall
}

type toolCall struct {
	name, id, status string // status "" while running
}

func (r *toolRun) add(p model.TurnToolPayload) {
	if p.Output == "" && p.Status == "" {
		r.calls = append(r.calls, &toolCall{name: p.Name, id: p.CallID})
		return
	}
	for _, c := range r.calls {
		if c.status == "" && ((p.CallID != "" && c.id == p.CallID) || (p.CallID == "" && c.name == p.Name)) {
			c.status = p.Status
			if c.status == "" {
				c.status = "ok"
			}
			return
		}
	}
	st := p.Status
	if st == "" {
		st = "ok"
	}
	r.calls = append(r.calls, &toolCall{name: p.Name, id: p.CallID, status: st})
}

func failed(status string) bool {
	return status == "error" || status == "failed" || status == "rejected" || status == "denied"
}

// line renders the run, e.g. "▸ developer made 5 tool calls: read_file ×3,
// run_check (1 failed), submit_for_review (running)".
func (r *toolRun) line(w int) string {
	type agg struct {
		name                  string
		n, failed, inProgress int
	}
	var order []*agg
	idx := map[string]*agg{}
	for _, c := range r.calls {
		a := idx[c.name]
		if a == nil {
			a = &agg{name: c.name}
			idx[c.name] = a
			order = append(order, a)
		}
		a.n++
		switch {
		case c.status == "":
			a.inProgress++
		case failed(c.status):
			a.failed++
		}
	}
	var items []string
	for _, a := range order {
		s := sanitize.OneLine(a.name, 48)
		if a.n > 1 {
			s += fmt.Sprintf(" ×%d", a.n)
		}
		item := sInfo.Render(s)
		if a.failed > 0 {
			item += " " + sBad.Render(fmt.Sprintf("(%d failed)", a.failed))
		}
		if a.inProgress > 0 {
			item += " " + sWarn.Render("(running)")
		}
		items = append(items, item)
	}
	noun := "tool calls"
	if len(r.calls) == 1 {
		noun = "tool call"
	}
	head := fmt.Sprintf("%s   ▸ %s made %d %s: ", r.ts, sBold.Render(sanitize.OneLine(r.actor, 20)), len(r.calls), noun)
	return wrap(head+strings.Join(items, sDim.Render(", ")), w)
}
