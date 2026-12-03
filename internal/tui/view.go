package tui

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"crew/internal/model"
	"crew/internal/sanitize"
)

const minWidth, minHeight = 60, 16

func (m *Model) leftWidth() int {
	w := m.width * 34 / 100
	if w < 30 {
		w = 30
	}
	if w > 52 {
		w = 52
	}
	return w
}

// layout sizes the viewport for the right pane.
func (m *Model) layout() {
	rightW := m.width - m.leftWidth() - 4
	bodyH := m.height - 4 // header, footer, borders
	m.vp.Width = max(10, rightW-2)
	m.vp.Height = max(3, bodyH-4) // task header + tabs inside the pane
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

// View renders the whole screen.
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
	header := m.renderHeader()
	footer := m.renderFooter()
	bodyH := m.height - lipgloss.Height(header) - lipgloss.Height(footer)
	lw := m.leftWidth()
	left := m.renderLeft(lw-2, bodyH-2)
	right := m.renderRight(m.width-lw-2, bodyH-2)
	lp, rp := pane, paneFocus
	if !m.focusRight {
		lp, rp = paneFocus, pane
	}
	body := lipgloss.JoinHorizontal(lipgloss.Top,
		lp.Width(lw-2).Height(bodyH-2).Render(left),
		rp.Width(m.width-lw-2).Height(bodyH-2).Render(right))
	screen := lipgloss.JoinVertical(lipgloss.Left, header, body, footer)
	if m.modal != modalNone {
		return m.overlay(screen)
	}
	return screen
}

func (m *Model) renderHeader() string {
	r := m.snap.Run
	repo := r.RepoPath
	if i := strings.LastIndexAny(repo, `/\`); i >= 0 {
		repo = repo[i+1:]
	}
	parts := []string{
		sTitle.Render("crew"),
		sBold.Render(repo),
		r.Branch,
		runStyle(r.Status).Render(strings.ToUpper(string(r.Status))),
		fmtDur(r.Elapsed(m.snap.Now.Add(time.Since(m.snap.Now)))),
	}
	if lim, ok := m.snap.Limits["max_total_turns"]; ok {
		parts = append(parts, fmt.Sprintf("turns %d/%v", r.TotalTurns, lim))
	}
	switch {
	case r.CostKnown:
		parts = append(parts, fmt.Sprintf("$%.2f", r.CostUSD))
	case r.InputTokens+r.OutputTokens > 0:
		parts = append(parts, fmt.Sprintf("%s tok (cost n/a)", humanInt(r.InputTokens+r.OutputTokens)))
	default:
		parts = append(parts, sDim.Render("usage n/a"))
	}
	parts = append(parts, sDim.Render("policy "+m.snap.DataPolicy), sDim.Render("exec "+m.snap.ExecMode))
	if !m.connected {
		parts = append(parts, sWarn.Render("[OFFLINE]"))
	}
	left := strings.Join(parts, sDim.Render(" · "))
	qs, aps := m.pendingInput()
	var badge string
	if len(qs)+len(aps) > 0 {
		badge = sBadge.Render(fmt.Sprintf("INPUT NEEDED: %d question(s), %d approval(s) — press i", len(qs), len(aps)))
	} else {
		badge = sBadgeOK.Render("no pending input")
	}
	// Never let the header wrap: truncate the run summary, and move the
	// input badge to its own line when both do not fit.
	fit := lipgloss.NewStyle().MaxWidth(m.width)
	var line string
	if gap := m.width - lipgloss.Width(left) - lipgloss.Width(badge) - 1; gap > 0 {
		line = left + strings.Repeat(" ", gap) + badge
	} else {
		line = fit.Render(left) + "\n" + fit.Render(badge)
	}
	line += "\n" + fit.Render(m.pipeline())
	if r.StatusReason != "" && (r.Status == model.RunBlocked || r.Status == model.RunPaused || r.Status.Terminal()) {
		line += "\n" + runStyle(r.Status).Render(sanitize.OneLine(r.StatusReason, m.width-2))
	}
	return line
}

func (m *Model) renderFooter() string {
	if m.flash != "" {
		st := sGood
		if m.flashBad {
			st = sBad
		}
		return st.Render(sanitize.OneLine(m.flash, m.width))
	}
	hints := "n task · m message · c conv · P plan · d diff · t checks · i input · p pause · x details · tab focus · : palette · ? help · q detach"
	if m.opts.Back {
		hints = strings.TrimSuffix(hints, "q detach") + "q home (the run keeps going)"
	}
	return sDim.Render(sanitize.OneLine(hints, m.width))
}

func (m *Model) renderLeft(w, h int) string {
	var b strings.Builder
	b.WriteString(sTitle.Render("TEAM") + "\n")
	for _, a := range m.snap.Agents {
		backend := a.Backend
		if a.Model != "" {
			backend += "/" + a.Model
		}
		b.WriteString(fmt.Sprintf("%s %s %s\n", agentStyle(a.State).Render(agentIcon(a.State)), sBold.Render(a.Name), sDim.Render(sanitize.OneLine(backend+" · "+a.Location, w-len(a.Name)-4))))
		state := strings.ToUpper(strings.ReplaceAll(string(a.State), "_", " "))
		detail := ""
		if a.CurrentTask != "" {
			for _, t := range m.snap.Tasks {
				if t.ID == a.CurrentTask {
					detail = fmt.Sprintf(" #%d", t.Seq)
				}
			}
		}
		if a.StateReason != "" && a.State != model.AgentRunning {
			detail += " " + a.StateReason
		}
		if detail = sanitize.OneLine(detail, w-len(state)-4); detail != "" {
			detail = " " + detail
		}
		b.WriteString("  " + agentStyle(a.State).Render(state) + sDim.Render(detail) + "\n")
	}
	b.WriteString("\n" + sTitle.Render("TASKS") + "\n")
	prev := stage(-1)
	for i, t := range m.snap.Tasks {
		// Tasks are sorted by stage; name the stage on its first task.
		group := ""
		if s := stageOf(t.Kind); s != prev {
			group, prev = s.label(), s
		}
		label := sDim.Render(fmt.Sprintf("%-6s", group)) + fmt.Sprintf(" #%-2d", t.Seq)
		st := taskStyle(t.State).Render(t.State.Label())
		line := fmt.Sprintf("%s %s %s", label, st, sDim.Render(m.agentName(t.OwnerAgentID)))
		if i == m.sel {
			line = sSel.Render("›") + " " + line
		} else {
			line = "  " + line
		}
		b.WriteString(line + "\n")
		if i == m.sel {
			b.WriteString("    " + sDim.Render(sanitize.OneLine(taskTitle(t), w-5)) + "\n")
		}
	}
	if ci := m.renderCI(w); ci != "" {
		b.WriteString("\n" + ci)
	}
	return clip(b.String(), h)
}

// taskTitle drops a "Plan: " or "Implement: " prefix that repeats the kind.
func taskTitle(t *model.Task) string {
	if k, rest, ok := strings.Cut(t.Title, ": "); ok && strings.EqualFold(k, string(t.Kind)) {
		return rest
	}
	return t.Title
}

func clip(s string, h int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > h {
		lines = lines[:h]
	}
	return strings.Join(lines, "\n")
}

func (m *Model) renderRight(w, h int) string {
	var tabs []string
	for i, n := range viewNames {
		if viewKind(i) == m.view {
			tabs = append(tabs, sTabOn.Render(n))
		} else {
			tabs = append(tabs, sTabOff.Render(n))
		}
	}
	t := m.selectedTask()
	head := sDim.Render("no tasks yet")
	if t != nil {
		owner := m.agentName(t.OwnerAgentID)
		if a := m.agent(t.OwnerAgentID); a != nil {
			owner += " (" + a.Backend + ", " + a.Location + ")"
		}
		head = fmt.Sprintf("%s %s · %s · owner %s", sBold.Render(fmt.Sprintf("#%d %s", t.Seq, t.Kind)),
			sanitize.OneLine(taskTitle(t), w/2), taskStyle(t.State).Render(t.State.Label()), owner)
		if t.CandidateCommit != "" {
			head += sDim.Render(fmt.Sprintf(" · rev %d %s", t.Revision, short(t.CandidateCommit)))
		}
		if t.StateReason != "" {
			head += "\n" + sDim.Render(sanitize.OneLine(t.StateReason, w))
		}
	}
	scroll := ""
	if !m.vp.AtBottom() {
		scroll = sDim.Render(fmt.Sprintf("  %d%%", int(m.vp.ScrollPercent()*100)))
	}
	top := lipgloss.NewStyle().Width(w).Render(head) + "\n" + strings.Join(tabs, "  ") + scroll
	m.vp.Height = max(3, h-lipgloss.Height(top))
	return top + "\n" + m.vp.View()
}

// ---- views -----------------------------------------------------------------

func (m *Model) renderConversation(w int) string {
	t := m.selectedTask()
	if t == nil {
		return sDim.Render("No tasks yet. Press n to create one.")
	}
	evs, ok := m.timeline[t.ID]
	if !ok {
		return sDim.Render("loading…")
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
		ts := sDim.Render(e.CreatedAt.Local().Format("15:04:05"))
		if e.Type == model.EvTurnTool && !m.expand {
			var p model.TurnToolPayload
			_ = json.Unmarshal(e.Payload, &p)
			if tools != nil && tools.actor != e.Actor {
				tools = nil
			}
			if tools == nil {
				tools = &toolRun{actor: e.Actor, ts: ts}
				out("")
				toolAt = len(blocks) - 1
			}
			tools.add(p)
			blocks[toolAt] = tools.line(w) + "\n"
			continue
		}
		switch e.Type {
		case model.EvMessage, model.EvTurnText, model.EvReport, model.EvTurnStarted, model.EvTurnEnded:
			tools = nil
		}
		switch e.Type {
		case model.EvMessage:
			var msg model.Message
			_ = json.Unmarshal(e.Payload, &msg)
			kind := strings.ToUpper(string(msg.Type))
			extra := ""
			if msg.QuestionID != "" {
				extra = " " + msg.QuestionID
			}
			hdr := fmt.Sprintf("%s %s → %s  %s%s", ts, sBold.Render(sanitize.OneLine(msg.Sender, 20)), sBold.Render(sanitize.OneLine(msg.Recipient, 20)), msgStyle(msg.Type).Render(kind), sDim.Render(extra))
			out(hdr + "\n" + wrap(indentBlock(sanitize.Terminal(msg.Body)), w) + "\n\n")
		case model.EvTurnText:
			var p struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(e.Payload, &p)
			out(fmt.Sprintf("%s %s %s\n%s\n\n", ts, sBold.Render(sanitize.OneLine(e.Actor, 20)), sDim.Render("›"), wrap(indentBlock(sanitize.Terminal(p.Text)), w)))
		case model.EvTurnTool:
			var p model.TurnToolPayload
			_ = json.Unmarshal(e.Payload, &p)
			if p.Output == "" && p.Status == "" {
				line := fmt.Sprintf("%s   ▸ %s %s", ts, sInfo.Render(sanitize.OneLine(p.Name, 40)), sDim.Render(sanitize.OneLine(p.Input, w-30)))
				out(line + "\n")
				if m.expand && p.Input != "" {
					out(sDim.Render(wrap(indentBlock(prettyJSON(sanitize.Terminal(p.Input))), w)) + "\n")
				}
			} else {
				status := p.Status
				st := sDim
				if status == "error" || status == "failed" || status == "rejected" {
					st = sBad
				}
				line := fmt.Sprintf("%s   ◂ %s %s", ts, sInfo.Render(sanitize.OneLine(p.Name, 40)), st.Render(status))
				if !m.expand {
					line += " " + sDim.Render(sanitize.OneLine(p.Output, w-40))
				}
				out(line + "\n")
				if m.expand && p.Output != "" {
					out(sDim.Render(wrap(indentBlock(clipLines(sanitize.Terminal(p.Output), 40)), w)) + "\n")
				}
			}
		case model.EvReport:
			var p struct {
				Text     string `json:"text"`
				Revision int    `json:"revision"`
			}
			_ = json.Unmarshal(e.Payload, &p)
			hdr := fmt.Sprintf("%s %s %s", ts, sBold.Render(sanitize.OneLine(e.Actor, 20)), sGood.Render(fmt.Sprintf("REPORT revision %d", p.Revision)))
			out(hdr + "\n" + wrap(indentBlock(sanitize.Terminal(p.Text)), w) + "\n\n")
		case model.EvTurnStarted, model.EvTurnEnded:
			out(fmt.Sprintf("%s %s\n", ts, sDim.Render("— "+sanitize.OneLine(e.Summary, w-12)+" —")))
		case model.EvUsage, model.EvAgentState:
			// summarized in the header and team pane
		default:
			out(fmt.Sprintf("%s %s %s\n", ts, eventBadge(e.Type), sanitize.OneLine(e.Summary, w-24)))
		}
	}
	if len(blocks) == 0 {
		return sDim.Render("No conversation yet.")
	}
	if !m.expand {
		out(sDim.Render("\n(x shows each tool call with its input and output)"))
	}
	return strings.Join(blocks, "")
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

func indentBlock(s string) string {
	s = strings.TrimRight(s, "\n")
	return "  " + strings.ReplaceAll(s, "\n", "\n  ")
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

func eventBadge(t string) string {
	label := map[string]string{
		model.EvTaskTransition: "STATE   ", model.EvTaskCreated: "TASK    ", model.EvTaskAssigned: "ASSIGN  ",
		model.EvQuestion: "QUESTION", model.EvQuestionAnswered: "ANSWERED", model.EvQuestionExpired: "EXPIRED ",
		model.EvApprovalRequest: "APPROVAL", model.EvApprovalDecided: "DECISION", model.EvPlanProposed: "PLAN    ",
		model.EvPlanApproved: "PLAN OK ", model.EvCommit: "COMMIT  ", model.EvCheckStarted: "CHECK   ", model.EvCheckDone: "CHECK   ",
		model.EvReview: "REVIEW  ", model.EvPolicyDenied: "DENIED  ", model.EvLimit: "LIMIT   ", model.EvWorkspace: "WORKSPACE",
		model.EvExternal: "EXTERNAL", model.EvLog: "INFO    ", model.EvRunStatus: "RUN     ", model.EvDocument: "DOCUMENT",
	}[t]
	if label == "" {
		label = strings.ToUpper(t)
	}
	switch t {
	case model.EvPolicyDenied, model.EvLimit, model.EvQuestionExpired:
		return sBad.Render(label)
	case model.EvQuestion, model.EvApprovalRequest:
		return sWarn.Render(label)
	case model.EvCommit, model.EvReview, model.EvCheckDone, model.EvPlanApproved, model.EvDocument:
		return sGood.Render(label)
	}
	return sDim.Render(label)
}

func (m *Model) renderPlan(w int) string {
	if len(m.snap.Plans) == 0 {
		return sDim.Render("No plan yet. The planner proposes one; it appears here and in the input queue (i) for approval.")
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
	b.WriteString(fmt.Sprintf("%s  %s  by %s", sBold.Render(fmt.Sprintf("Plan v%d", latest.Version)), st.Render(strings.ToUpper(latest.Status)), latest.Author))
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
		st := sDim
		switch ch.Status {
		case model.CheckPassed:
			st = sGood
		case model.CheckFailed, model.CheckError:
			st = sBad
		case model.CheckRunning:
			st = sWarn
		}
		req := ""
		if ch.Required {
			req = " required"
		}
		line := fmt.Sprintf("%-8s %-8s %-7s %s  %s%s  %s", st.Render(strings.ToUpper(string(ch.Status))), exit, fmtDur(time.Duration(ch.DurationMS)*time.Millisecond),
			short(ch.Revision), sanitize.OneLine(ch.Command, w/2), sDim.Render(req), sDim.Render(ch.RequestedBy))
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
			{"c / P / d / t", "conversation, plan, diff, checks (also 1–4)"}, {"i", "questions and approvals waiting for you"},
			{"p", "pause scheduling (again to resume); shows active operations"}, {": or ctrl+p", "command palette: cancel, retry, reassign, extend limits, export"},
			{"tab", "switch focus between the task list and the detail pane"}, {"j/k ↑/↓", "select a task (left) or scroll / select a check (right)"},
			{"pgup/pgdn g/G", "scroll the detail pane"}, {"x", "expand tool inputs and outputs"}, {"r", "refresh"},
			{"q", "detach: close the TUI; the runner keeps working (crew attach to return)"},
		}
		for _, r := range rows {
			b.WriteString(fmt.Sprintf("  %-16s %s\n", sBold.Render(r[0]), r[1]))
		}
		b.WriteString("\n" + sDim.Render("Bindings apply outside text entry. Esc closes dialogs."))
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
