package tui

import (
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textarea"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"crew/internal/docref"
	"crew/internal/model"
	"crew/internal/sanitize"
	"crew/internal/store"
)

// HomeOptions configure the home screen that a bare `crew` opens in a
// repository: describe a new run (with @file references) or open an
// existing one.
type HomeOptions struct {
	// Dir is where crew was started; @paths resolve against it.
	Dir      string
	RepoRoot string
	Branch   string
	Store    *store.Store
	// Team reports the team file this repository uses.
	Team func() TeamInfo
	// Presets are offered when the repository has no team file.
	Presets  []Preset
	InitTeam func(preset string) (string, error)
	// Start creates a run, starts its runner and returns the run id.
	Start func(goal string, docs []docref.Doc) (string, error)
	// Notice, if set, is shown for a while when the screen opens.
	Notice string
	// Cancel cancels a run (with or without a runner serving it).
	Cancel func(runID string) error
}

// TeamInfo describes the team file the home screen would start a run with.
type TeamInfo struct {
	File    string
	Summary string      // one line: agents with backends and models
	Agents  []TeamAgent // the same, for the team table
	Problem string      // why a run cannot start, if anything
	Warning string      // a risk worth seeing before starting, such as no sandbox
	Missing bool        // no team file: offer the presets
}

// TeamAgent is one agent of the team file.
type TeamAgent struct{ Name, Role, Backend, Model string }

// Preset is a starter team configuration.
type Preset struct{ Name, Description string }

// HomeResult is what the operator chose: a run to open, or nothing (quit).
type HomeResult struct{ RunID string }

type homeFocus int

const (
	focusCompose homeFocus = iota
	focusRuns
	focusPresets
)

type homeModel struct {
	opts          HomeOptions
	width, height int
	ta            textarea.Model
	ac            *atComplete
	focus         homeFocus
	team          TeamInfo
	runs          []*model.Run
	stuck         map[string]bool // interrupted runs: no runner, but work to do
	confirm       string          // the run x was pressed on once
	runSel        int
	presetSel     int
	busy          string
	flash         string
	flashBad      bool
	flashAt       time.Time
	result        HomeResult
	quitting      bool
}

type homeRunsMsg struct {
	runs  []*model.Run
	stuck map[string]bool
}
type homeTickMsg struct{}
type homeCancelledMsg struct {
	runID string
	err   error
}
type homeStartedMsg struct {
	runID string
	err   error
}

// Home shows the home screen until the operator opens a run or quits.
func Home(opts HomeOptions) (HomeResult, error) {
	m := &homeModel{opts: opts, ta: newGoalInput(), ac: newAtComplete(opts.Dir, opts.RepoRoot)}
	m.team = opts.Team()
	if m.team.Missing {
		m.focus = focusPresets
	}
	m.runs, m.stuck = m.loadRuns()
	if opts.Notice != "" {
		m.setFlash(opts.Notice, false)
		m.flashAt = m.flashAt.Add(30 * time.Second) // longer than a flash
	}
	p := tea.NewProgram(m, tea.WithAltScreen())
	_, err := p.Run()
	return m.result, err
}

// newGoalInput is the box the operator types a run's goal in.
func newGoalInput() textarea.Model {
	ta := textarea.New()
	ta.ShowLineNumbers = false
	ta.CharLimit = 32000
	ta.SetPromptFunc(2, func(line int) string {
		if line == 0 {
			return "› "
		}
		return "  "
	})
	ta.FocusedStyle.CursorLine = lipgloss.NewStyle()
	ta.FocusedStyle.Prompt = sTitle
	ta.BlurredStyle.Prompt = sDim
	ta.Placeholder = "What should the team do? Reference specs and notes with @path, e.g. Build the API described in @docs/spec.md"
	ta.Focus()
	return ta
}

func (m *homeModel) Init() tea.Cmd {
	return tea.Batch(textarea.Blink, tea.SetWindowTitle("crew · "+filepath.Base(m.opts.RepoRoot)), homeTick())
}

func homeTick() tea.Cmd {
	return tea.Tick(2*time.Second, func(time.Time) tea.Msg { return homeTickMsg{} })
}

// loadRuns lists this repository's runs and which of them are interrupted.
func (m *homeModel) loadRuns() ([]*model.Run, map[string]bool) {
	all, err := m.opts.Store.ListRuns(200)
	if err != nil {
		return m.runs, m.stuck
	}
	var out []*model.Run
	stuck := map[string]bool{}
	now := time.Now()
	for _, r := range all {
		if !samePath(r.RepoPath, m.opts.RepoRoot) {
			continue
		}
		out = append(out, r)
		if r.Status.Terminal() {
			continue
		}
		needsHuman := false
		if qs, err := m.opts.Store.ListQuestions(r.ID, true); err == nil {
			for _, q := range qs {
				needsHuman = needsHuman || q.Addressee == model.HumanName
			}
		}
		if aps, err := m.opts.Store.ListApprovals(r.ID, true); err == nil && len(aps) > 0 {
			needsHuman = true
		}
		needsHuman = needsHuman || m.opts.Store.SessionWaiting(r)
		if r.Interrupted(now, needsHuman) {
			stuck[r.ID] = true
		}
	}
	return out, stuck
}

// selected returns the run under the cursor, or nil.
func (m *homeModel) selected() *model.Run {
	if m.runSel < len(m.runs) {
		return m.runs[m.runSel]
	}
	return nil
}

func samePath(a, b string) bool {
	a, b = filepath.Clean(filepath.FromSlash(a)), filepath.Clean(filepath.FromSlash(b))
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func (m *homeModel) setFlash(s string, bad bool) { m.flash, m.flashBad, m.flashAt = s, bad, time.Now() }

func (m *homeModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.ta.SetWidth(max(20, m.width-6))
		m.ta.SetHeight(max(3, min(8, m.height/4)))
		return m, nil
	case homeTickMsg:
		if m.flash != "" && time.Since(m.flashAt) > 8*time.Second {
			m.flash = ""
		}
		return m, tea.Batch(homeTick(), func() tea.Msg {
			runs, stuck := m.loadRuns()
			return homeRunsMsg{runs, stuck}
		})
	case homeRunsMsg:
		m.runs, m.stuck = msg.runs, msg.stuck
		if m.runSel >= len(m.runs) {
			m.runSel = max(0, len(m.runs)-1)
		}
		return m, nil
	case homeCancelledMsg:
		m.busy = ""
		if msg.err != nil {
			m.setFlash("could not cancel "+msg.runID+": "+msg.err.Error(), true)
		} else {
			m.setFlash("cancelled "+msg.runID+"; its branch and commits stay", false)
		}
		m.runs, m.stuck = m.loadRuns()
		return m, nil
	case homeStartedMsg:
		m.busy = ""
		if msg.err != nil {
			m.setFlash("could not start the run: "+msg.err.Error(), true)
			return m, nil
		}
		m.result = HomeResult{RunID: msg.runID}
		m.quitting = true
		return m, tea.Quit
	case tea.KeyMsg:
		return m, m.onKey(msg)
	}
	var c tea.Cmd
	m.ta, c = m.ta.Update(msg)
	return m, c
}

func (m *homeModel) onKey(k tea.KeyMsg) tea.Cmd {
	key := k.String()
	if key == "ctrl+c" {
		m.quitting = true
		return tea.Quit
	}
	if m.busy != "" {
		return nil
	}
	switch m.focus {
	case focusPresets:
		switch key {
		case "up", "k":
			if m.presetSel > 0 {
				m.presetSel--
			}
		case "down", "j":
			if m.presetSel < len(m.opts.Presets)-1 {
				m.presetSel++
			}
		case "enter":
			if m.presetSel < len(m.opts.Presets) {
				file, err := m.opts.InitTeam(m.opts.Presets[m.presetSel].Name)
				if err != nil {
					m.setFlash(err.Error(), true)
					return nil
				}
				m.team = m.opts.Team()
				m.focus = focusCompose
				m.setFlash("wrote "+file+"; edit it any time, then describe the run below", false)
			}
		case "q", "esc":
			m.quitting = true
			return tea.Quit
		}
		return nil
	case focusRuns:
		if key != "x" {
			m.confirm = ""
		}
		switch key {
		case "x":
			r := m.selected()
			if r == nil || r.Status.Terminal() || m.opts.Cancel == nil {
				return nil
			}
			if m.confirm != r.ID {
				m.confirm = r.ID
				m.setFlash("press x again to cancel "+r.ID+" (its branch and commits stay); any other key keeps it", true)
				return nil
			}
			m.confirm = ""
			m.busy = "cancelling " + r.ID + "…"
			cancel, id := m.opts.Cancel, r.ID
			return func() tea.Msg { return homeCancelledMsg{id, cancel(id)} }
		case "up", "k":
			if m.runSel > 0 {
				m.runSel--
			}
		case "down", "j":
			if m.runSel < len(m.runs)-1 {
				m.runSel++
			}
		case "enter", "o":
			if m.runSel < len(m.runs) {
				m.result = HomeResult{RunID: m.runs[m.runSel].ID}
				m.quitting = true
				return tea.Quit
			}
		case "tab", "n", "i", "shift+tab":
			m.focus = focusCompose
			return m.ta.Focus()
		case "q", "esc":
			m.quitting = true
			return tea.Quit
		}
		return nil
	}
	// Compose.
	if m.ac.handleKey(k, &m.ta) {
		return nil
	}
	switch key {
	case "ctrl+s":
		return m.start()
	case "tab", "esc":
		if len(m.runs) > 0 {
			m.focus = focusRuns
			m.ta.Blur()
		}
		return nil
	case "ctrl+r":
		m.team = m.opts.Team()
		m.setFlash("reloaded "+m.team.File, false)
		return nil
	}
	var c tea.Cmd
	m.ta, c = m.ta.Update(k)
	m.ac.refresh(&m.ta)
	return c
}

func (m *homeModel) start() tea.Cmd {
	text := strings.TrimSpace(m.ta.Value())
	if text == "" {
		m.setFlash("describe what the team should do first", true)
		return nil
	}
	m.team = m.opts.Team()
	if m.team.Problem != "" {
		m.setFlash(m.team.Problem, true)
		return nil
	}
	docs, err := docref.Resolve(text, m.opts.Dir, m.opts.RepoRoot)
	if err != nil {
		m.setFlash(err.Error(), true)
		return nil
	}
	m.busy = "creating the run worktree and starting the runner…"
	start := m.opts.Start
	return func() tea.Msg {
		id, err := start(text, docs)
		return homeStartedMsg{runID: id, err: err}
	}
}

func (m *homeModel) View() string {
	if m.quitting {
		return ""
	}
	if m.width < minWidth || m.height < minHeight {
		return fmt.Sprintf("crew needs at least %dx%d (now %dx%d). Resize the terminal, or press Ctrl+C to quit.", minWidth, minHeight, m.width, m.height)
	}
	w := m.width
	top := m.renderTop(w)
	var main string
	if m.focus == focusPresets {
		main = m.renderPresets(w)
	} else {
		main = m.renderCompose(w)
	}
	footer := m.footer()
	rows := m.height - lipgloss.Height(top) - lipgloss.Height(main) - lipgloss.Height(footer)
	return top + "\n" + main + "\n" + m.renderRuns(w, max(3, rows)) + "\n" + footer
}

// renderTop names the repository and branch, and how many runs it has.
func (m *homeModel) renderTop(w int) string {
	where := sTitle.Render("crew") + "  " + sBold.Render(filepath.Base(m.opts.RepoRoot))
	if m.opts.Branch != "" {
		where += "  " + sDim.Render(m.opts.Branch)
	}
	if rel, err := filepath.Rel(m.opts.RepoRoot, m.opts.Dir); err == nil && rel != "." {
		where += sDim.Render(" · in " + filepath.ToSlash(rel))
	}
	active, stuck := 0, 0
	for _, r := range m.runs {
		switch {
		case m.stuck[r.ID]:
			stuck++
		case !r.Status.Terminal():
			active++
		}
	}
	count := ""
	switch n := len(m.runs); {
	case n == 1:
		count = "1 run"
	case n > 1:
		count = fmt.Sprintf("%d runs", n)
	}
	if active > 0 {
		count += sDim.Render(" · ") + sGood.Render(fmt.Sprintf("%d active", active))
	}
	if stuck > 0 {
		count += sDim.Render(" · ") + sWarn.Render(fmt.Sprintf("%d interrupted", stuck))
	}
	return " " + spread(where, sDim.Render(count), w-2)
}

// renderCompose is the new-run box: the goal being typed, then the team
// that will work on it.
func (m *homeModel) renderCompose(w int) string {
	iw := w - 4
	var goal []string
	goal = append(goal, lines(m.ta.View())...)
	if pop := m.ac.view(iw); pop != "" {
		goal = append(goal, lines(pop)...)
	}
	goal = append(goal, lines(m.ac.previewLine(m.ta.Value(), iw))...)
	team := m.teamRows(iw)
	h := 2 + len(goal) + 1 + len(team)
	return box(w, h, m.focus == focusCompose,
		boxPart{title: "New run", right: sDim.Render("you approve the plan before work starts"), lines: goal},
		boxPart{title: "Team · " + m.team.File, right: sDim.Render("ctrl+r reloads"), lines: team})
}

// teamRows lists the agents in columns: name, backend and model, then any
// warning about the team.
func (m *homeModel) teamRows(w int) []string {
	if m.team.Problem != "" {
		return []string{sBad.Render(sanitize.OneLine(m.team.Problem, w))}
	}
	out := m.agentRows(w)
	if m.team.Warning != "" {
		out = append(out, sWarn.Render(sanitize.OneLine("! "+m.team.Warning, w)))
	}
	return out
}

// agentRows lists the team's agents, or its summary when it has none listed.
func (m *homeModel) agentRows(w int) []string {
	if len(m.team.Agents) == 0 {
		return []string{sDim.Render(sanitize.OneLine(m.team.Summary, w))}
	}
	nameW, backW := 0, 0
	for _, a := range m.team.Agents {
		nameW = max(nameW, lipgloss.Width(sanitize.OneLine(a.Name, 20)))
		backW = max(backW, lipgloss.Width(sanitize.OneLine(a.Backend, 20)))
	}
	var out []string
	for _, a := range m.team.Agents {
		line := roleStyle(a.Name, a.Role).Render(fit(sanitize.OneLine(a.Name, nameW), nameW)) + "  " + fit(sanitize.OneLine(a.Backend, backW), backW)
		if a.Model != "" {
			line += "  " + sDim.Render(sanitize.OneLine(a.Model, 40))
		}
		out = append(out, line)
	}
	return out
}

// renderPresets offers starter teams when the repository has no team file.
func (m *homeModel) renderPresets(w int) string {
	out := []string{sDim.Render("crew writes team.yaml at the repository root; you can edit it later."), ""}
	nameW := 0
	for _, p := range m.opts.Presets {
		nameW = max(nameW, lipgloss.Width(p.Name))
	}
	for i, p := range m.opts.Presets {
		out = append(out, selLine(sBold.Render(fit(p.Name, nameW))+"  "+sDim.Render(p.Description), i == m.presetSel))
	}
	return box(w, 2+len(out), true, boxPart{title: "No team file yet · pick a starting team", lines: out})
}

// renderRuns lists the repository's runs, newest first, in rows high.
func (m *homeModel) renderRuns(w, rows int) string {
	iw := w - 4
	var out []string
	if len(m.runs) == 0 {
		out = append(out, sDim.Render("None yet. Describe a goal above and press ctrl+s to start one."))
	}
	inner := rows - 2
	start := 0
	if m.runSel >= inner {
		start = m.runSel - inner + 1
	}
	for i := start; i < len(m.runs) && i < start+inner; i++ {
		r := m.runs[i]
		icon, word := runMark(r.Status)
		status := runStyle(r.Status).Render(fit(icon+" "+word, 12))
		if m.stuck[r.ID] {
			status = sWarn.Render(fit("! interrupted", 12))
		}
		sel := m.focus == focusRuns && i == m.runSel
		mark, goal := "  ", sanitize.OneLine(firstGoalLine(r.Goal), iw)
		if sel {
			mark, goal = sTitle.Render("›")+" ", sBold.Render(goal)
		}
		left := mark + status + " " + sDim.Render(fit(ago(r.CreatedAt), 9)) + " " + goal
		out = append(out, spread(left, sDim.Render(r.ID), iw))
	}
	right := ""
	if len(m.runs) > inner {
		right = sDim.Render(fmt.Sprintf("%d–%d of %d", start+1, min(len(m.runs), start+inner), len(m.runs)))
	}
	return box(w, rows, m.focus == focusRuns, boxPart{title: "Runs in this repository", right: right, lines: out})
}

// footer shows the keys for the focused box and, on the right, what just
// happened.
func (m *homeModel) footer() string {
	w := m.width - 2
	right := ""
	switch {
	case m.busy != "":
		right = sWarn.Render(sanitize.OneLine(m.busy, w/2))
	case m.flash != "":
		st := sGood
		if m.flashBad {
			st = sBad
		}
		right = st.Render(sanitize.OneLine(m.flash, max(20, w*3/5)))
	}
	var keys [][2]string
	switch m.focus {
	case focusCompose:
		keys = [][2]string{{"ctrl+s", "start run"}, {"@", "attach a file"}, {"tab", "runs"}, {"ctrl+r", "reload team"}, {"ctrl+c", "quit"}}
	case focusRuns:
		keys = [][2]string{{"↑/↓", "select"}, {"enter", "open run"}}
		if r := m.selected(); r != nil && !r.Status.Terminal() {
			if m.stuck[r.ID] {
				keys[1] = [2]string{"enter", "resume"}
			}
			keys = append(keys, [2]string{"x", "cancel run"})
		}
		keys = append(keys, [2]string{"tab", "new run"}, [2]string{"q", "quit"})
	case focusPresets:
		keys = [][2]string{{"↑/↓", "select"}, {"enter", "create team.yaml"}, {"q", "quit"}}
	}
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, sKey.Render(k[0])+" "+sDim.Render(k[1]))
	}
	return " " + spread(strings.Join(parts, "   "), right, w)
}

func firstGoalLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func ago(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}
