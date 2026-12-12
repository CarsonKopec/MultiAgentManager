package tui

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"crew/internal/coord"
	"crew/internal/model"
	"crew/internal/sanitize"
)

const minWidth, minHeight = 60, 16

func (m *Model) leftWidth() int {
	return min(46, max(26, m.width*30/100))
}

// layout sizes the viewport for the right pane. renderRight sets its
// height, which depends on how tall the header is.
func (m *Model) layout() {
	m.vp.Width = max(10, m.width-m.leftWidth()-4)
	m.vp.Height = max(1, m.height-12)
}

func wrap(s string, w int) string {
	if w <= 0 {
		return s
	}
	return lipgloss.NewStyle().Width(w).Render(s)
}

// refreshViewport renders the selected view into the scrollable viewport.
func (m *Model) refreshViewport() {
	if m.width == 0 {
		return
	}
	w := m.vp.Width
	var content string
	switch m.view {
	case viewConversation:
		content = m.renderConversation(w)
	case viewPlan:
		content = m.renderPlan(w)
	case viewDiff:
		content = m.renderDiff(w)
	case viewChecks:
		content = m.renderChecks(w)
	}
	m.vp.SetContent(content)
	if m.follow {
		m.vp.GotoBottom()
	}
}

// View renders the whole screen: the run's header, what waits for the
// operator (only while something does), the team and tasks on the left,
// the selected task on the right, and the keys that matter now.
func (m *Model) View() string {
	if m.quitting {
		return ""
	}
	if m.width < minWidth || m.height < minHeight {
		return fmt.Sprintf("crew needs at least %dx%d (now %dx%d). Resize the terminal, or press q to detach.", minWidth, minHeight, m.width, m.height)
	}
	if m.snap == nil {
		return "\n  connecting to run " + m.opts.RunID + "…\n"
	}
	top := m.renderHeader()
	if needs := m.renderNeeds(); needs != "" {
		top += "\n" + needs
	}
	bodyH := max(5, m.height-lipgloss.Height(top)-1)
	lw := m.leftWidth()
	body := lipgloss.JoinHorizontal(lipgloss.Top, m.renderLeft(lw, bodyH), m.renderRight(m.width-lw, bodyH))
	screen := top + "\n" + body + "\n" + m.renderFooter()
	if m.modal != modalNone {
		return m.overlay(screen)
	}
	return screen
}

// renderHeader is where the run is and how it is doing, its goal, and its
// progress through the stages with turns and cost; a blocked, paused or
// finished run adds the reason.
func (m *Model) renderHeader() string {
	r := m.snap.Run
	w := m.width - 2
	repo := r.RepoPath
	if i := strings.LastIndexAny(repo, `/\`); i >= 0 {
		repo = repo[i+1:]
	}
	where := sTitle.Render("crew") + "  " + sBold.Render(sanitize.OneLine(repo, 40)) + "  " + sDim.Render(sanitize.OneLine(r.Branch, 60))
	icon, word := runMark(r.Status)
	status := runStyle(r.Status).Render(icon+" "+word) + "  " + sDim.Render(fmtElapsed(r.Elapsed(m.snap.Now.Add(time.Since(m.snap.Now)))))
	if !m.connected {
		status = sWarn.Render("offline") + sDim.Render(" · ") + status
	}
	out := []string{spread(where, status, w)}
	if goal := sanitize.OneLine(r.Goal, w); goal != "" {
		out = append(out, goal)
	}
	// The pipeline comes first; turns and cost shrink, then give way.
	pipe, use := m.pipeline(), m.usage(true)
	if lipgloss.Width(pipe)+lipgloss.Width(use)+2 > w {
		use = m.usage(false)
	}
	if lipgloss.Width(pipe)+lipgloss.Width(use)+2 > w {
		use = ""
	}
	out = append(out, spread(pipe, use, w))
	if r.StatusReason != "" && (r.Status == model.RunPaused || r.Status.Terminal()) {
		out = append(out, runStyle(r.Status).Render(sanitize.OneLine(r.StatusReason, w)))
	}
	if line := applyLine(m.snap.Apply); line != "" {
		out = append(out, line)
	}
	return " " + strings.Join(out, "\n ")
}

// applyLine says whether a finished run's approved work is in the
// operator's folder.
func applyLine(a *coord.ApplyState) string {
	if a == nil {
		return ""
	}
	into := a.Branch
	if into == "" {
		into = "your folder"
	}
	switch a.State {
	case coord.ApplyApplied:
		return sGood.Render("⇣ work applied to " + into)
	case coord.ApplyFailed:
		return sBad.Render("! not applied: "+sanitize.OneLine(a.Message, 100)) + sDim.Render("  (Ctrl+P › Apply to try again)")
	}
	return sInfo.Render("○ approved work ready to apply to "+into) + sDim.Render("  (Ctrl+P › Apply)")
}

// usage is the run's turns against its limit and what it has cost.
func (m *Model) usage(bar bool) string {
	r := m.snap.Run
	var parts []string
	if lim := limitInt(m.snap.Limits["max_total_turns"]); lim > 0 {
		s := sDim.Render("turns ") + fmt.Sprintf("%d/%d", r.TotalTurns, lim)
		if bar {
			s += " " + meter(r.TotalTurns, lim, 8)
		}
		parts = append(parts, s)
	} else {
		parts = append(parts, sDim.Render("turns ")+fmt.Sprint(r.TotalTurns))
	}
	switch {
	case r.CostKnown:
		parts = append(parts, fmt.Sprintf("$%.2f", r.CostUSD))
	case r.InputTokens+r.OutputTokens > 0:
		parts = append(parts, humanInt(r.InputTokens+r.OutputTokens)+sDim.Render(" tokens"))
	}
	return strings.Join(parts, "   ")
}

// limitInt reads a numeric limit, which arrives as a JSON number.
func limitInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	}
	return 0
}

// meter draws n of lim as a bar, warning as it fills up.
func meter(n, lim, cells int) string {
	on := 0
	if n > 0 {
		on = min(cells, (n*cells+lim-1)/lim)
	}
	st := sMeterOn
	switch {
	case n*10 >= lim*9:
		st = sBad
	case n*10 >= lim*7:
		st = sWarn
	}
	return st.Render(strings.Repeat("▰", on)) + sMeterOff.Render(strings.Repeat("▱", cells-on))
}

// renderNeeds names the first question or approval waiting for the
// operator, in a box that is only there while something waits.
func (m *Model) renderNeeds() string {
	qs, aps := m.pendingInput()
	n := len(qs) + len(aps)
	if n == 0 {
		return m.renderStopped()
	}
	var what string
	if len(qs) > 0 {
		q := qs[0]
		what = sWarn.Render("?") + " " + m.nameStyle(q.Asker).Render(sanitize.OneLine(q.Asker, 20)) + " asks: " + sanitize.OneLine(q.Text, m.width)
	} else {
		a := aps[0]
		what = sWarn.Render("!") + " " + sanitize.OneLine(a.Action, m.width) + sDim.Render(" · from ") + m.nameStyle(a.Requester).Render(sanitize.OneLine(a.Requester, 20))
	}
	hint := sDim.Render("press ") + sWarn.Render("i") + sDim.Render(" to review")
	if n > 1 {
		hint = sDim.Render(fmt.Sprintf("%d more · ", n-1)) + hint
	}
	return boxStyled(m.width, 3, sBorderWarn, sWarn, boxPart{title: "Needs you", lines: []string{spread(what, hint, m.width-4)}})
}

// renderStopped is the "Needs you" box for work that a limit or a failure
// stopped: the run is blocked, or a task is. Extending limits (or retrying
// the task) from the command palette carries on.
func (m *Model) renderStopped() string {
	var what string
	if r := m.snap.Run; r.Status == model.RunBlocked {
		what = sBad.Render("!") + " Run stopped: " + sanitize.OneLine(r.StatusReason, m.width)
	} else {
		for _, t := range m.snap.Tasks {
			if t.State == model.TaskBlocked {
				what = sBad.Render("!") + fmt.Sprintf(" #%d is blocked: ", t.Seq) + sanitize.OneLine(t.StateReason, m.width)
				break
			}
		}
	}
	if what == "" {
		return ""
	}
	hint := sDim.Render("press ") + sWarn.Render(":") + sDim.Render(" to extend limits or retry")
	return boxStyled(m.width, 3, sBorderWarn, sWarn, boxPart{title: "Needs you", lines: []string{spread(what, hint, m.width-4)}})
}

// renderFooter shows the keys that matter now and, on the right, the
// result of the last action.
func (m *Model) renderFooter() string {
	w := m.width - 2
	right := ""
	if m.flash != "" {
		st := sGood
		if m.flashBad {
			st = sBad
		}
		right = st.Render(sanitize.OneLine(m.flash, max(20, w*3/5)))
	}
	type hint struct {
		key, label string
		keep       int // hints with a higher number give way first
	}
	var hs []hint
	if qs, aps := m.pendingInput(); len(qs)+len(aps) > 0 {
		hs = append(hs, hint{"i", "review", 0})
	}
	hs = append(hs, hint{"n", "task", 2}, hint{"m", "message", 2})
	switch r := m.snap.Run; {
	case r.Status == model.RunPaused:
		hs = append(hs, hint{"p", "resume", 1})
	case !r.Status.Terminal():
		hs = append(hs, hint{"p", "pause", 3})
	}
	hs = append(hs, hint{"tab", "focus", 4}, hint{":", "commands", 1}, hint{"?", "keys", 0})
	if m.opts.Back {
		hs = append(hs, hint{"q", "home", 0})
	} else {
		hs = append(hs, hint{"q", "detach", 0})
	}
	render := func(hs []hint) string {
		parts := make([]string, 0, len(hs))
		for _, h := range hs {
			k := sKey.Render(h.key)
			if h.key == "i" {
				k = sWarn.Render(h.key)
			}
			parts = append(parts, k+" "+sDim.Render(h.label))
		}
		return strings.Join(parts, "   ")
	}
	room := w - lipgloss.Width(right) - 2
	for keep := 4; keep > 0 && lipgloss.Width(render(hs)) > room; keep-- {
		var kept []hint
		for _, h := range hs {
			if h.keep < keep {
				kept = append(kept, h)
			}
		}
		hs = kept
	}
	return " " + spread(render(hs), right, w)
}

// renderLeft is one box: the team, the tasks grouped by stage and, once a
// pull request is open, its CI.
func (m *Model) renderLeft(w, h int) string {
	iw := w - 4
	team := m.teamLines(iw)
	var ci []string
	if m.snap.CI != nil {
		ci = m.ciLines(iw)
	}
	dividers := 1
	if ci != nil {
		dividers++
	}
	// Tasks get what the team and CI leave, and at least a few rows.
	const minTasks = 3
	avail := h - 2 - dividers - len(team) - len(ci)
	if avail < minTasks && len(ci) > 1 {
		cut := min(len(ci)-1, minTasks-avail)
		ci, avail = ci[:len(ci)-cut], avail+cut
	}
	if avail < minTasks && len(team) > 1 {
		cut := min(len(team)-1, minTasks-avail)
		team, avail = team[:len(team)-cut], avail+cut
	}
	done := 0
	for _, t := range m.snap.Tasks {
		if t.State == model.TaskCompleted {
			done++
		}
	}
	count := ""
	if n := len(m.snap.Tasks); n > 0 {
		count = sDim.Render(fmt.Sprintf("%d/%d done", done, n))
	}
	parts := []boxPart{
		{title: "Team", lines: team},
		{title: "Tasks", right: count, lines: m.taskLines(iw, max(1, avail))},
	}
	if ci != nil {
		parts = append(parts, boxPart{title: ciHeading(m.snap.CI), lines: ci})
	}
	return box(w, h, !m.focusRight, parts...)
}

// teamLines is one line per agent: name, model and what it is doing, with
// the reason underneath when it is stuck or waiting.
func (m *Model) teamLines(w int) []string {
	if len(m.snap.Agents) == 0 {
		return []string{sDim.Render("no agents")}
	}
	nameW, modelW := 0, 0
	for _, a := range m.snap.Agents {
		nameW = max(nameW, lipgloss.Width(sanitize.OneLine(a.Name, 16)))
		modelW = max(modelW, lipgloss.Width(sanitize.OneLine(agentModel(a), 24)))
	}
	var out []string
	for _, a := range m.snap.Agents {
		seq := 0
		for _, t := range m.snap.Tasks {
			if a.CurrentTask != "" && t.ID == a.CurrentTask {
				seq = t.Seq
			}
		}
		state := agentMark(a, seq)
		line := roleStyle(a.Name, a.Role).Render(fit(sanitize.OneLine(a.Name, nameW), nameW)) + "  "
		if mw := min(modelW, w-nameW-lipgloss.Width(state)-4); mw >= 3 {
			line += sDim.Render(fit(sanitize.OneLine(agentModel(a), mw), mw)) + "  "
		}
		out = append(out, line+state)
		switch a.State {
		case model.AgentBlocked, model.AgentWaitingReply, model.AgentWaitingApproval, model.AgentWaitingLimit:
			if a.StateReason == "" {
				break
			}
			out = append(out, "  "+sDim.Render(sanitize.OneLine(a.StateReason, w-2)))
		}
	}
	return out
}

// agentModel is the model an agent runs, or its backend when the backend
// picks the model.
func agentModel(a *model.Agent) string {
	if a.Model != "" {
		return a.Model
	}
	return a.Backend
}

// taskLines lists the tasks under their stage, the selected one marked,
// scrolled to keep it in view and padded to h rows.
func (m *Model) taskLines(w, h int) []string {
	if len(m.snap.Tasks) == 0 {
		return []string{sDim.Render("No tasks yet. Press n to add one.")}
	}
	var out []string
	at := 0
	prev := stage(-1)
	by := map[stage][]*model.Task{}
	for _, t := range m.snap.Tasks {
		by[stageOf(t.Kind)] = append(by[stageOf(t.Kind)], t)
	}
	for i, t := range m.snap.Tasks {
		if s := stageOf(t.Kind); s != prev {
			out = append(out, sDim.Render(stageName(s, by[s])))
			prev = s
		}
		icon, word := taskMark(t.State)
		st := taskStyle(t.State)
		wordSt := sDim
		switch t.State {
		case model.TaskBlocked, model.TaskFailed, model.TaskWaiting, model.TaskChangesRequested:
			wordSt = st
		}
		mark, num, title := "  ", sDim.Render(fmt.Sprintf("#%d", t.Seq)), sanitize.OneLine(taskTitle(t), w)
		if i == m.sel {
			at = len(out)
			mark, num, title = sTitle.Render("›")+" ", sBold.Render(fmt.Sprintf("#%d", t.Seq)), sBold.Render(title)
		}
		out = append(out, spread(mark+st.Render(icon)+" "+num+" "+title, wordSt.Render(word), w))
	}
	if len(out) > h {
		start := min(max(0, at-h/2), len(out)-h)
		out = out[start : start+h]
	}
	for len(out) < h {
		out = append(out, "")
	}
	return out
}

// taskTitle drops a "Plan: ", "Implement: " or "Answer: " prefix that
// repeats the kind.
func taskTitle(t *model.Task) string {
	if isAnswer(t) {
		return strings.TrimPrefix(t.Title, answerPrefix)
	}
	if k, rest, ok := strings.Cut(t.Title, ": "); ok && strings.EqualFold(k, string(t.Kind)) {
		return rest
	}
	return t.Title
}

// kindLabel names a task's kind the way the pipeline names its stage.
func kindLabel(t *model.Task) string {
	k := t.Kind
	if isAnswer(t) {
		return "Answer"
	}
	if s := stageOf(k); s != stageOther {
		return s.label()
	}
	if k == "" {
		return "Task"
	}
	return strings.ToUpper(string(k[:1])) + string(k[1:])
}

func clip(s string, h int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > h {
		lines = lines[:h]
	}
	return strings.Join(lines, "\n")
}

// nameStyle colors an agent's name by its role.
func (m *Model) nameStyle(name string) lipgloss.Style {
	role := ""
	if m.snap != nil {
		for _, a := range m.snap.Agents {
			if a.Name == name {
				role = a.Role
			}
		}
	}
	return roleStyle(name, role)
}

// who names a participant, calling the operator "you".
func (m *Model) who(name string) string {
	shown := sanitize.OneLine(name, 20)
	if name == model.HumanName {
		shown = "you"
	}
	return m.nameStyle(name).Render(shown)
}

// renderRight is the selected task: its title and state in the border, who
// works on it, the view tabs and the view.
func (m *Model) renderRight(w, h int) string {
	iw := w - 4
	t := m.selectedTask()
	if t == nil {
		return box(w, h, m.focusRight, boxPart{title: "Task", lines: []string{sDim.Render("No tasks yet. Press n to create one.")}})
	}
	icon, word := taskMark(t.State)
	title := fmt.Sprintf("#%d %s · %s", t.Seq, kindLabel(t), sanitize.OneLine(taskTitle(t), w))
	meta := sDim.Render("unassigned")
	if a := m.agent(t.OwnerAgentID); a != nil {
		meta = roleStyle(a.Name, a.Role).Render(sanitize.OneLine(a.Name, 20)) + sDim.Render(" · "+a.Backend)
		if a.Model != "" {
			meta += sDim.Render("/" + a.Model)
		}
		meta += sDim.Render(" · " + a.Location)
	}
	if t.CandidateCommit != "" {
		meta += sDim.Render(fmt.Sprintf(" · rev %d · %s", t.Revision, short(t.CandidateCommit)))
	}
	head := []string{meta}
	if t.StateReason != "" {
		st := sDim
		if t.State == model.TaskBlocked || t.State == model.TaskFailed {
			st = sBad
		}
		head = append(head, st.Render(sanitize.OneLine(t.StateReason, iw)))
	}
	var tabs []string
	for i, n := range viewNames {
		if viewKind(i) == m.view {
			tabs = append(tabs, sTabOn.Render(n))
		} else {
			tabs = append(tabs, sTabOff.Render(n))
		}
	}
	var notes []string
	if !m.vp.AtBottom() {
		notes = append(notes, fmt.Sprintf("%d%%", int(m.vp.ScrollPercent()*100)))
	}
	switch m.view {
	case viewConversation:
		if m.expand {
			notes = append(notes, "x hide tool details")
		} else {
			notes = append(notes, "x tool details")
		}
	case viewDiff:
		notes = append(notes, "r refresh")
	case viewChecks:
		notes = append(notes, "enter output")
	}
	tabLine, note := strings.Join(tabs, sBorder.Render(" │ ")), sDim.Render(strings.Join(notes, " · "))
	if lipgloss.Width(tabLine)+lipgloss.Width(note)+2 > iw {
		note = "" // the tabs matter more
	}
	head = append(head, spread(tabLine, note, iw), sBorder.Render(strings.Repeat("─", iw)))
	if vh := max(1, h-2-len(head)); vh != m.vp.Height {
		m.vp.Height = vh
		if m.follow {
			m.vp.GotoBottom()
		}
	}
	return box(w, h, m.focusRight, boxPart{title: title, right: taskStyle(t.State).Render(icon + " " + word), lines: append(head, lines(m.vp.View())...)})
}

// ---- views -----------------------------------------------------------------

// gutter is the width of the time column in the conversation.
const gutter = 7

func (m *Model) renderConversation(w int) string {
	t := m.selectedTask()
	if t == nil {
		return sDim.Render("No tasks yet. Press n to create one.")
	}
	evs, ok := m.timeline[t.ID]
	if !ok {
		return sDim.Render("loading…")
	}
	bw := max(10, w-gutter)
	pad := strings.Repeat(" ", gutter)
	// The time shows when the minute changes, so a burst of activity reads
	// as one block.
	last := ""
	stamp := func(e *model.Event) string {
		hm := e.CreatedAt.Local().Format("15:04")
		if hm == last {
			return pad
		}
		last = hm
		return sDim.Render(hm) + strings.Repeat(" ", gutter-5)
	}
	under := func(s string) string { // a body, wrapped and indented under the gutter
		return pad + strings.ReplaceAll(wrap(strings.TrimRight(s, "\n"), bw), "\n", "\n"+pad)
	}
	var blocks []string
	out := func(s string) { blocks = append(blocks, s) }
	// Without details, an agent's consecutive tool calls collapse into one
	// summary line at the first call. Coordinator events that happen while
	// the calls run (checks, commits) do not split it; the agent's own text,
	// messages and turn boundaries do.
	var tools *toolRun
	toolAt := -1
	for _, e := range evs {
		if e.Type == model.EvUsage || e.Type == model.EvAgentState {
			continue // summarized in the header and the team list
		}
		if e.Type == model.EvTurnTool && !m.expand {
			var p model.TurnToolPayload
			_ = json.Unmarshal(e.Payload, &p)
			if tools != nil && tools.actor != e.Actor {
				tools = nil
			}
			if tools == nil {
				tools = &toolRun{actor: e.Actor, ts: stamp(e), who: m.who(e.Actor)}
				out("")
				toolAt = len(blocks) - 1
			}
			tools.add(p)
			blocks[toolAt] = tools.line(bw) + "\n"
			continue
		}
		switch e.Type {
		case model.EvMessage, model.EvTurnText, model.EvReport, model.EvTurnStarted, model.EvTurnEnded:
			tools = nil
		}
		ts := stamp(e)
		switch e.Type {
		case model.EvMessage:
			var msg model.Message
			_ = json.Unmarshal(e.Payload, &msg)
			hdr := ts + m.who(msg.Sender) + sDim.Render(" → ") + m.who(msg.Recipient)
			if kind := msgKind(msg.Type); kind != "" {
				hdr += sDim.Render(" · ") + msgStyle(msg.Type).Render(kind)
			}
			if msg.QuestionID != "" {
				hdr += sDim.Render(" " + msg.QuestionID)
			}
			out(hdr + "\n" + under(sanitize.Terminal(msg.Body)) + "\n\n")
		case model.EvTurnText:
			var p struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(e.Payload, &p)
			out(ts + m.who(e.Actor) + "\n" + under(sanitize.Terminal(p.Text)) + "\n\n")
		case model.EvTurnTool:
			var p model.TurnToolPayload
			_ = json.Unmarshal(e.Payload, &p)
			if p.Output == "" && p.Status == "" {
				out(ts + sDim.Render("▸ ") + sInfo.Render(sanitize.OneLine(p.Name, 40)) + "\n")
				if p.Input != "" {
					out(sDim.Render(under(prettyJSON(sanitize.Terminal(p.Input)))) + "\n")
				}
			} else {
				st := sDim
				if failed(p.Status) {
					st = sBad
				}
				out(ts + sDim.Render("◂ ") + sInfo.Render(sanitize.OneLine(p.Name, 40)) + " " + st.Render(p.Status) + "\n")
				if p.Output != "" {
					out(sDim.Render(under(clipLines(sanitize.Terminal(p.Output), 40))) + "\n")
				}
			}
		case model.EvReport:
			var p struct {
				Text     string `json:"text"`
				Revision int    `json:"revision"`
				Answer   bool   `json:"answer"`
				Notes    bool   `json:"notes"`
			}
			_ = json.Unmarshal(e.Payload, &p)
			what := fmt.Sprintf("report, revision %d", p.Revision)
			switch {
			case p.Notes:
				what = "reviewer notes on the answer"
			case p.Answer:
				what = "answer"
			}
			hdr := ts + m.who(e.Actor) + sDim.Render(" · ") + sGood.Render(what)
			out(hdr + "\n" + under(sanitize.Terminal(p.Text)) + "\n\n")
		case model.EvTurnStarted, model.EvTurnEnded:
			out(ts + sDim.Render("◦ "+sanitize.OneLine(e.Summary, bw-2)) + "\n")
		default:
			icon, quiet := eventMark(e)
			text := sanitize.OneLine(e.Summary, bw-2)
			if quiet {
				text = sDim.Render(text)
			}
			if e.Type == model.EvTaskTransition {
				icon, text = transition(e, bw-2)
			}
			out(ts + icon + " " + text + "\n")
		}
	}
	if len(blocks) == 0 {
		return sDim.Render("No conversation yet.")
	}
	return strings.TrimRight(strings.Join(blocks, ""), "\n")
}

// transition describes a task's state change with the new state's symbol:
// "◐ now waiting · awaiting plan approval".
func transition(e *model.Event, w int) (string, string) {
	var p struct {
		To     model.TaskState `json:"to"`
		Reason string          `json:"reason"`
	}
	if json.Unmarshal(e.Payload, &p) != nil || p.To == "" {
		return sDim.Render("→"), sDim.Render(sanitize.OneLine(e.Summary, w))
	}
	icon, _ := taskMark(p.To)
	s := sDim.Render("now ") + taskStyle(p.To).Render(strings.ReplaceAll(string(p.To), "_", " "))
	if p.Reason != "" {
		s += sDim.Render(" · " + sanitize.OneLine(p.Reason, max(10, w-lipgloss.Width(s)-3)))
	}
	return taskStyle(p.To).Render(icon), s
}

// msgKind names a message's type in its header; plain messages need none.
func msgKind(t model.MessageType) string {
	switch t {
	case model.MsgQuestion, model.MsgReply, model.MsgHandoff, model.MsgDecision:
		return string(t)
	}
	return ""
}

// eventMark is a coordinator event's symbol, and whether its text is
// routine enough to dim.
func eventMark(e *model.Event) (string, bool) {
	switch e.Type {
	case model.EvPolicyDenied, model.EvQuestionExpired:
		return sBad.Render("✗"), false
	case model.EvLimit, model.EvApplyFailed:
		return sBad.Render("!"), false
	case model.EvApplied:
		return sGood.Render("⇣"), false
	case model.EvAgentLimited:
		return sWarn.Render("◷"), false
	case model.EvQuestion:
		return sWarn.Render("?"), false
	case model.EvApprovalRequest:
		return sWarn.Render("!"), false
	case model.EvQuestionAnswered, model.EvApprovalDecided:
		return sGood.Render("↩"), false
	case model.EvPlanProposed:
		return sInfo.Render("◇"), false
	case model.EvPlanApproved:
		return sGood.Render("✓"), false
	case model.EvCommit:
		return sGood.Render("◆"), false
	case model.EvReview:
		return sInfo.Render("◆"), false
	case model.EvDocument:
		return sInfo.Render("+"), false
	case model.EvCheckStarted:
		return sDim.Render("◐"), true
	case model.EvCheckDone:
		if s := strings.ToLower(e.Summary); strings.Contains(s, "fail") || strings.Contains(s, "error") {
			return sBad.Render("✗"), false
		}
		return sGood.Render("✓"), false
	case model.EvTaskCreated:
		return sDim.Render("+"), true
	case model.EvTaskTransition, model.EvTaskAssigned:
		return sDim.Render("→"), true
	}
	return sDim.Render("·"), true
}

func clipLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		return strings.Join(lines[:n], "\n") + fmt.Sprintf("\n… %d more lines", len(lines)-n)
	}
	return s
}

func prettyJSON(s string) string {
	var v any
	if json.Unmarshal([]byte(s), &v) != nil {
		return s
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return s
	}
	return string(b)
}

func msgStyle(t model.MessageType) lipgloss.Style {
	switch t {
	case model.MsgQuestion:
		return sWarn
	case model.MsgReply:
		return sGood
	case model.MsgHandoff:
		return sInfo.Bold(true)
	case model.MsgDecision:
		return sTitle
	}
	return sDim
}

func (m *Model) renderPlan(w int) string {
	if len(m.snap.Plans) == 0 {
		return sDim.Render("No plan yet. The supervisor proposes one; it appears here and in the input queue (i) for approval.")
	}
	var b strings.Builder
	latest := m.snap.Plans[len(m.snap.Plans)-1]
	for i := len(m.snap.Plans) - 1; i >= 0; i-- {
		if p := m.snap.Plans[i]; p.Status == "approved" {
			latest = p
			break
		}
	}
	st := sWarn
	if latest.Status == "approved" {
		st = sGood
	}
	b.WriteString(sBold.Render(fmt.Sprintf("Plan v%d", latest.Version)) + sDim.Render(" · ") + st.Render(latest.Status) + sDim.Render(" · by ") + m.who(latest.Author))
	if latest.EditedBy != "" {
		b.WriteString(sDim.Render(" · edited by " + latest.EditedBy))
	}
	b.WriteString("\n\n" + wrap(sanitize.Terminal(latest.Summary), w) + "\n\n")
	b.WriteString(wrap(sanitize.Terminal(latest.Body), w) + "\n\n")
	b.WriteString(sTitle.Render("Acceptance criteria") + "\n")
	for i, c := range latest.Criteria {
		b.WriteString(wrap(fmt.Sprintf("%d. %s", i+1, sanitize.Terminal(c)), w) + "\n")
	}
	if len(m.snap.Plans) > 1 {
		b.WriteString("\n" + sTitle.Render("History") + "\n")
		for _, p := range m.snap.Plans {
			b.WriteString(fmt.Sprintf("  v%d %-10s %s %s\n", p.Version, p.Status, p.Author, sDim.Render(sanitize.OneLine(p.Summary, w-30))))
		}
	}
	if p := m.proposedPlan(); p != nil {
		b.WriteString("\n" + sWarn.Render("Plan v"+fmt.Sprint(p.Version)+" awaits your approval: press i, select it, then a (approve), e (edit and approve) or r (reject)."))
	}
	return b.String()
}

func (m *Model) renderDiff(w int) string {
	t := m.selectedTask()
	if t == nil {
		return ""
	}
	if m.diffErr != "" {
		return sBad.Render(m.diffErr)
	}
	dv, ok := m.diffs[t.ID]
	if !ok {
		return sDim.Render("loading diff…")
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("%s %s  %s\n\n", sBold.Render("Revision:"), dv.Revision, sDim.Render(dv.Label+" · r refreshes")))
	if strings.TrimSpace(dv.Diff) == "" {
		b.WriteString(sDim.Render("(no changes)"))
		return b.String()
	}
	lines := strings.Split(sanitize.Terminal(dv.Diff), "\n")
	if len(lines) > 6000 {
		lines = append(lines[:6000], fmt.Sprintf("… %d more lines", len(lines)-6000))
	}
	for _, l := range lines {
		switch {
		case strings.HasPrefix(l, "+++"), strings.HasPrefix(l, "---"), strings.HasPrefix(l, "diff --git"):
			b.WriteString(sBold.Render(l))
		case strings.HasPrefix(l, "+"):
			b.WriteString(sAdd.Render(l))
		case strings.HasPrefix(l, "-"):
			b.WriteString(sDel.Render(l))
		case strings.HasPrefix(l, "@@"):
			b.WriteString(sHunk.Render(l))
		default:
			b.WriteString(l)
		}
		b.WriteString("\n")
	}
	return b.String()
}

func (m *Model) renderChecks(w int) string {
	chs := m.taskChecks()
	if len(chs) == 0 {
		return sDim.Render("No checks yet. Agents record checks with run_check; workflow.checks run automatically on every candidate.")
	}
	var b strings.Builder
	b.WriteString(sDim.Render("j/k select (tab to focus this pane) · enter loads output · [ ] page output\n\n"))
	for i, ch := range chs {
		exit := "…"
		if ch.ExitCode != nil {
			exit = fmt.Sprintf("exit %d", *ch.ExitCode)
		}
		st, icon := sDim, "○"
		switch ch.Status {
		case model.CheckPassed:
			st, icon = sGood, "✓"
		case model.CheckFailed:
			st, icon = sBad, "✗"
		case model.CheckError:
			st, icon = sBad, "!"
		case model.CheckRunning:
			st, icon = sWarn, "◐"
		}
		req := ""
		if ch.Required {
			req = " required"
		}
		line := fit(st.Render(icon+" "+string(ch.Status)), 9) + " " + fit(exit, 8) + " " + fit(fmtDur(time.Duration(ch.DurationMS)*time.Millisecond), 7) + " " +
			sDim.Render(short(ch.Revision)) + "  " + sanitize.OneLine(ch.Command, w/2) + sDim.Render(req) + "  " + m.who(ch.RequestedBy)
		if i == m.checkSel {
			line = sSel.Render("›") + " " + line
		} else {
			line = "  " + line
		}
		b.WriteString(line + "\n")
	}
	if ch := chs[min(m.checkSel, len(chs)-1)]; ch != nil {
		b.WriteString(fmt.Sprintf("\n%s %s\n%s %s · %s %s\n", sBold.Render("Command:"), sanitize.Terminal(ch.Command), sBold.Render("Revision:"), ch.Revision, sBold.Render("Environment:"), ch.Environment))
		if m.checkOutID == ch.ID {
			end := int64(m.checkOffset) + int64(len(m.checkOut))
			b.WriteString(sDim.Render(fmt.Sprintf("output bytes %d–%d of %d\n", m.checkOffset, end, m.checkSize)))
			b.WriteString(sanitize.Terminal(m.checkOut))
		}
	}
	return b.String()
}

// ---- modals ----------------------------------------------------------------

func (m *Model) overlay(screen string) string {
	box := m.renderModal()
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, box,
		lipgloss.WithWhitespaceChars(" "), lipgloss.WithWhitespaceForeground(colBorder))
}

func (m *Model) renderModal() string {
	w := min(110, m.width-6)
	var b strings.Builder
	switch m.modal {
	case modalHelp:
		b.WriteString(sTitle.Render("Keys") + "\n\n")
		rows := [][2]string{
			{"n", "create a task (description or #issue)"}, {"m", "message an agent (Tab picks the recipient)"},
			{"c / P / d / t", "conversation, plan, diff, checks (also 1–4)"}, {"i", "questions and approvals waiting for you (the Needs you box)"},
			{"p", "pause scheduling (again to resume); shows active operations"}, {": or ctrl+p", "command palette: cancel, retry, reassign, extend limits, export"},
			{"tab", "switch focus between the task list and the detail pane"}, {"j/k ↑/↓", "select a task (left) or scroll / select a check (right)"},
			{"pgup/pgdn g/G", "scroll the detail pane"}, {"x", "expand tool inputs and outputs"}, {"r", "refresh"},
			{"q", "detach: close the TUI; the runner keeps working (crew attach to return)"},
		}
		for _, r := range rows {
			b.WriteString(fmt.Sprintf("  %-16s %s\n", sBold.Render(r[0]), r[1]))
		}
		b.WriteString("\n" + sDim.Render("Bindings apply outside text entry. Esc closes dialogs."))
		if m.snap != nil {
			b.WriteString("\n" + sDim.Render(fmt.Sprintf("This run: data policy %s · execution %s · run %s", m.snap.DataPolicy, m.snap.ExecMode, m.snap.Run.ID)))
		}
	case modalNewTask:
		b.WriteString(sTitle.Render("New task") + "\n\n" + m.ta.View() + "\n" + m.composeExtras(w) + "\n" + sDim.Render("Ctrl+S create · Esc cancel · @path attaches a file · #123 loads a GitHub issue"))
	case modalMessage:
		var rs []string
		for i, a := range m.snap.Agents {
			label := fmt.Sprintf("%s (%s, %s)", a.Name, a.Backend, a.Location)
			if i == m.recipient {
				rs = append(rs, sSel.Render(" "+label+" "))
			} else {
				rs = append(rs, sDim.Render(label))
			}
		}
		task := ""
		if t := m.selectedTask(); t != nil {
			task = fmt.Sprintf(" about task #%d", t.Seq)
		}
		b.WriteString(sTitle.Render("Message"+task) + "\n\nTo: " + strings.Join(rs, "  ") + "\n\n" + m.ta.View() + "\n" + m.composeExtras(w) + "\n" + sDim.Render("Tab recipient · Ctrl+S send · Esc cancel · @path attaches a file"))
	case modalInput:
		qs, aps := m.pendingInput()
		b.WriteString(sTitle.Render("Waiting for you") + "\n\n")
		if len(qs)+len(aps) == 0 {
			b.WriteString(sDim.Render("Nothing needs your input."))
		}
		i := 0
		for _, q := range qs {
			line := fmt.Sprintf("%s %s asks: %s", sWarn.Render("QUESTION"), sBold.Render(q.Asker), sanitize.OneLine(q.Text, w-30))
			b.WriteString(selLine(line, i == m.inputSel) + "\n")
			i++
		}
		for _, a := range aps {
			line := fmt.Sprintf("%s [%s] %s %s", sWarn.Render("APPROVAL"), a.Kind, sanitize.OneLine(a.Action, w-40), sDim.Render("by "+a.Requester))
			b.WriteString(selLine(line, i == m.inputSel) + "\n")
			i++
		}
		b.WriteString("\n" + sDim.Render("Enter open · Esc close"))
	case modalReply:
		var q *model.Question
		for _, x := range m.snap.Questions {
			if x.ID == m.questionID {
				q = x
			}
		}
		if q != nil {
			b.WriteString(sTitle.Render("Question "+q.ID+" from "+q.Asker) + "\n\n" + wrap(sanitize.Terminal(q.Text), w-4) + "\n\n")
		}
		b.WriteString(m.ta.View() + "\n\n" + sDim.Render("Ctrl+S send · Esc back"))
	case modalApproval:
		a := m.approval
		b.WriteString(sTitle.Render("Approval "+a.ID) + "\n\n")
		b.WriteString(fmt.Sprintf("%s %s\n%s %s\n%s %s\n%s %s\n", sBold.Render("Action:   "), sanitize.Terminal(a.Action), sBold.Render("Target:   "), sanitize.Terminal(a.Target),
			sBold.Render("Requested:"), a.Requester, sBold.Render("Revision: "), a.Revision))
		if len(a.Args) > 2 {
			b.WriteString(sBold.Render("Arguments:") + " " + sanitize.OneLine(string(a.Args), w-14) + "\n")
		}
		if a.ExpiresAt != nil {
			b.WriteString(sDim.Render("Expires "+a.ExpiresAt.Local().Format("Jan 2 15:04")) + "\n")
		}
		if a.Kind == model.ApprovePlan {
			if p := m.proposedPlan(); p != nil {
				body := fmt.Sprintf("\n%s\n%s\n\n%s\n", sBold.Render(fmt.Sprintf("Plan v%d by %s", p.Version, p.Author)), sanitize.Terminal(p.Summary), sanitize.Terminal(p.Body))
				body += "\n" + sBold.Render("Acceptance criteria") + "\n"
				for i, c := range p.Criteria {
					body += fmt.Sprintf("%d. %s\n", i+1, sanitize.Terminal(c))
				}
				b.WriteString(clip(wrap(body, w-4), max(5, m.height-22)) + "\n")
			}
			b.WriteString("\n" + sDim.Render("a approve · e edit then approve · r reject with note · Esc back"))
		} else {
			b.WriteString("\n" + sDim.Render("a approve · r reject with note · Esc back"))
		}
	case modalNote:
		b.WriteString(sTitle.Render("Reject "+m.approval.ID) + "\n\n" + m.ta.View() + "\n\n" + sDim.Render("Ctrl+S reject · Esc back"))
	case modalEditPlan:
		m.ta.SetHeight(max(6, m.height-12))
		b.WriteString(sTitle.Render("Edit plan, then approve") + "\n\n" + m.ta.View() + "\n\n" + sDim.Render("Ctrl+S approve the edited plan · Esc back"))
	case modalPalette:
		b.WriteString(sTitle.Render("Command") + " " + sBold.Render("> "+m.filter+"▏") + "\n\n")
		for i, p := range m.filteredPalette() {
			b.WriteString(selLine(p.label, i == m.paletteSel) + "\n")
		}
		b.WriteString("\n" + sDim.Render("type to filter · ↑/↓ · Enter run · Esc close"))
	case modalConfirmCancel:
		b.WriteString(sBad.Render("Cancel this run?") + "\n\nAll agent turns and running commands are stopped (whole process trees).\nTasks that are not finished become CANCELLED. This cannot be undone.\n\n" + sBold.Render("y") + " cancel the run   " + sBold.Render("any other key") + " keep it running")
	case modalReassign:
		t := m.selectedTask()
		if t != nil {
			b.WriteString(sTitle.Render(fmt.Sprintf("Reassign task #%d (%s)", t.Seq, t.Kind)) + "\n\n")
		}
		for i, a := range m.snap.Agents {
			b.WriteString(selLine(fmt.Sprintf("%s  %s · %s · profile %s", a.Name, a.Backend, a.Location, a.Permissions), i == m.recipient) + "\n")
		}
		b.WriteString("\n" + sDim.Render("The new owner starts from the durable context bundle; native session history does not move."))
	case modalText:
		b.WriteString(sTitle.Render(m.textTitle) + "\n\n" + clip(sanitize.Terminal(m.textBody), m.height-8) + "\n" + sDim.Render("any key closes"))
	}
	return modal.Width(w).Render(b.String())
}

// composeExtras renders the @file popup and the attachment preview under a
// text box.
func (m *Model) composeExtras(w int) string {
	var b strings.Builder
	if pop := m.ac.view(w - 4); pop != "" {
		b.WriteString(pop + "\n")
	}
	b.WriteString(m.ac.previewLine(m.ta.Value(), w-4) + "\n")
	return b.String()
}

func selLine(s string, sel bool) string {
	if sel {
		return sSel.Render("›") + " " + s
	}
	return "  " + s
}

func fmtDur(d time.Duration) string {
	d = d.Round(time.Second)
	h := int(d.Hours())
	mnt := int(d.Minutes()) % 60
	s := int(d.Seconds()) % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, mnt, s)
	}
	return fmt.Sprintf("%02d:%02d", mnt, s)
}

// fmtElapsed is how long a run has been going: "45s", "12m 40s", "2h 05m".
func fmtElapsed(d time.Duration) string {
	d = d.Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm %02ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%dh %02dm", int(d.Hours()), int(d.Minutes())%60)
}

func humanInt(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1e3)
	}
	return fmt.Sprint(n)
}

// short abbreviates a commit hash, keeping a "+wip-…" workspace suffix.
func short(s string) string {
	base, suffix := s, ""
	if i := strings.Index(s, "+"); i >= 0 {
		base, suffix = s[:i], s[i:]
	}
	if len(base) > 10 {
		base = base[:10]
	}
	return base + suffix
}
