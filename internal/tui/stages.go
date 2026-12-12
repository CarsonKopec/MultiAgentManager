package tui

import (
	"fmt"
	"sort"
	"strings"

	"crew/internal/model"
	"crew/internal/sanitize"
)

// stage groups tasks by workflow step so the task list reads top-down as
// the work flows: plan, build, review, and the supervisor's check.
type stage int

const (
	stagePlan stage = iota
	stageBuild
	stageReview
	stageCheck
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
	case model.KindCheck:
		return stageCheck
	}
	return stageOther
}

func (s stage) label() string {
	return [...]string{"Plan", "Build", "Review", "Check", "Other"}[s]
}

// answerPrefix titles the task that carries the planner's own answer to a
// question (see coord.SubmitAnswer); it takes the place of Build.
const answerPrefix = "Answer: "

func isAnswer(t *model.Task) bool {
	return t.Kind == model.KindImplement && strings.HasPrefix(t.Title, answerPrefix)
}

// stageName names a stage for its tasks: a build stage that holds only the
// planner's answer to a question reads "Answer".
func stageName(s stage, ts []*model.Task) string {
	if s != stageBuild || len(ts) == 0 {
		return s.label()
	}
	for _, t := range ts {
		if !isAnswer(t) {
			return s.label()
		}
	}
	return "Answer"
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
// "✓ Plan ── ● Build rev 2 ── ○ Review ── ○ Result". Once the pull
// request is published, a CI stage follows Review. The symbols differ in
// shape, not only color: ✓ done, ● active, ◐ waiting, ! blocked, ○ not
// started.
func (m *Model) pipeline() string {
	by := map[stage][]*model.Task{}
	for _, t := range m.snap.Tasks {
		by[stageOf(t.Kind)] = append(by[stageOf(t.Kind)], t)
	}
	step := func(sym, name string, notes ...string) string {
		n := sBold.Render(name)
		if strings.Contains(sym, "○") {
			n = sDim.Render(name)
		}
		s := sym + " " + n
		for _, x := range notes {
			if x != "" {
				s += " " + sDim.Render(x)
			}
		}
		return s
	}
	// Only states the symbol does not already say get a word.
	note := func(word string) string {
		if word == "blocked" || word == "cancelled" {
			return word
		}
		return ""
	}
	var parts []string
	for _, s := range []stage{stagePlan, stageBuild, stageReview} {
		sym, word := stageMark(by[s])
		extra := ""
		if s == stageBuild && stageName(s, by[s]) == s.label() {
			rev := 0
			for _, t := range by[s] {
				rev = max(rev, t.Revision)
			}
			if rev > 0 {
				extra = fmt.Sprintf("rev %d", rev)
			}
		}
		if s == stageReview && len(by[s]) > 1 {
			extra = fmt.Sprintf("×%d", len(by[s]))
		}
		parts = append(parts, step(sym, stageName(s, by[s]), note(word), extra))
	}
	if n := len(by[stageOther]); n > 0 {
		sym, word := stageMark(by[stageOther])
		parts = append(parts, step(sym, "Other", note(word), fmt.Sprintf("×%d", n)))
	}
	if ci := m.snap.CI; ci != nil {
		sym, word := ciMark(ci)
		try := ""
		if ci.Attempt > 1 {
			try = fmt.Sprintf("try %d", ci.Attempt)
		}
		parts = append(parts, step(sym, "CI", word, try))
	}
	switch m.snap.Run.Status {
	case model.RunCompleted:
		parts = append(parts, step(sGood.Render("✓"), "Result"))
	case model.RunFailed:
		parts = append(parts, step(sBad.Render("✗"), "Result", "failed"))
	case model.RunCancelled:
		parts = append(parts, step(sDim.Render("✗"), "Result", "cancelled"))
	default:
		parts = append(parts, step(sDim.Render("○"), "Result"))
	}
	return strings.Join(parts, sDim.Render(" ── "))
}

// ---- collapsed tool calls ------------------------------------------------

// toolRun collects consecutive tool events of one agent so the
// conversation shows them as a single line unless details are expanded.
type toolRun struct {
	actor string
	ts    string // the time gutter
	who   string // the actor's name, styled
	calls []*toolCall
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

// line renders the run under the time gutter, wrapped to w columns, e.g.
// "▸ developer made 5 tool calls: read_file ×3, run_check (1 failed),
// submit_for_review (running)".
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
	who := r.who
	if who == "" {
		who = sBold.Render(sanitize.OneLine(r.actor, 20))
	}
	text := wrap(sDim.Render("▸ ")+who+fmt.Sprintf(" made %d %s: ", len(r.calls), noun)+strings.Join(items, sDim.Render(", ")), w)
	return r.ts + strings.ReplaceAll(text, "\n", "\n"+strings.Repeat(" ", gutter))
}
