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
}

// TeamInfo describes the team file the home screen would start a run with.
type TeamInfo struct {
	File    string
	Summary string // one line: agents with backends and models
	Problem string // why a run cannot start, if anything
	Missing bool   // no team file: offer the presets
}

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
	runSel        int
	presetSel     int
	busy          string
	flash         string
	flashBad      bool
	flashAt       time.Time
	result        HomeResult
	quitting      bool
}

type homeRunsMsg []*model.Run
type homeTickMsg struct{}
type homeStartedMsg struct {
	runID string
	err   error
}

// Home shows the home screen until the operator opens a run or quits.
func Home(opts HomeOptions) (HomeResult, error) {
	ta := textarea.New()
	ta.ShowLineNumbers = false
	ta.CharLimit = 32000
	ta.Prompt = "│ "
	ta.Placeholder = "What should the team do? Reference specs and notes with @path, e.g. Build the API described in @docs/spec.md"
	ta.Focus()
	m := &homeModel{opts: opts, ta: ta, ac: newAtComplete(opts.Dir, opts.RepoRoot)}
	m.team = opts.Team()
	if m.team.Missing {
		m.focus = focusPresets
	}
	m.runs = m.loadRuns()
	p := tea.NewProgram(m, tea.WithAltScreen())
	_, err := p.Run()
	return m.result, err
}

func (m *homeModel) Init() tea.Cmd {
	return tea.Batch(textarea.Blink, tea.SetWindowTitle("crew · "+filepath.Base(m.opts.RepoRoot)), homeTick())
}

func homeTick() tea.Cmd {
	return tea.Tick(2*time.Second, func(time.Time) tea.Msg { return homeTickMsg{} })
}

func (m *homeModel) loadRuns() []*model.Run {
	all, err := m.opts.Store.ListRuns(200)
	if err != nil {
		return m.runs
	}
	var out []*model.Run
	for _, r := range all {
		if samePath(r.RepoPath, m.opts.RepoRoot) {
			out = append(out, r)
		}
	}
	return out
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
		return m, tea.Batch(homeTick(), func() tea.Msg { return homeRunsMsg(m.loadRuns()) })
	case homeRunsMsg:
		m.runs = msg
		if m.runSel >= len(m.runs) {
			m.runSel = max(0, len(m.runs)-1)
		}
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
		switch key {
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
	fit := lipgloss.NewStyle().MaxWidth(w)
	where := sBold.Render(filepath.Base(m.opts.RepoRoot))
	if m.opts.Branch != "" {
		where += sDim.Render(" (" + m.opts.Branch + ")")
	}
	if rel, err := filepath.Rel(m.opts.RepoRoot, m.opts.Dir); err == nil && rel != "." {
		where += sDim.Render(" · in " + filepath.ToSlash(rel))
	}
	header := fit.Render(sTitle.Render("crew") + sDim.Render(" · ") + where)
	var teamLine string
	switch {
	case m.team.Problem != "":
		teamLine = sBad.Render(sanitize.OneLine(m.team.Problem, w-2))
	default:
		teamLine = sDim.Render(sanitize.OneLine(m.team.File+" · "+m.team.Summary, w-2))
	}

	var sections []string
	sections = append(sections, header, teamLine, "")

	if m.focus == focusPresets {
		var b strings.Builder
		b.WriteString(sTitle.Render("No team file in this repository yet") + "\n")
		b.WriteString(sDim.Render("Pick a starting team; crew writes team.yaml at the repository root and you can edit it later.") + "\n\n")
		for i, p := range m.opts.Presets {
			b.WriteString(selLine(fmt.Sprintf("%-12s %s", sBold.Render(p.Name), sDim.Render(p.Description)), i == m.presetSel) + "\n")
		}
		sections = append(sections, paneFocus.Width(w-2).Render(strings.TrimRight(b.String(), "\n")))
	} else {
		var b strings.Builder
		b.WriteString(sTitle.Render("New run") + sDim.Render("  the planner proposes a plan for your approval first") + "\n")
		b.WriteString(m.ta.View() + "\n")
		if pop := m.ac.view(w - 6); pop != "" {
			b.WriteString(pop + "\n")
		}
		b.WriteString(m.ac.previewLine(m.ta.Value(), w-6))
		st := pane
		if m.focus == focusCompose {
			st = paneFocus
		}
		sections = append(sections, st.Width(w-2).Render(b.String()))
	}

	// Runs list fills the remaining height.
	used := 0
	for _, s := range sections {
		used += lipgloss.Height(s)
	}
	footer := m.footer()
	rows := m.height - used - lipgloss.Height(footer) - 3
	sections = append(sections, m.renderRuns(w, max(1, rows)), footer)
	return lipgloss.JoinVertical(lipgloss.Left, sections...)
}

func (m *homeModel) renderRuns(w, rows int) string {
	var b strings.Builder
	b.WriteString(sTitle.Render(fmt.Sprintf("Runs in this repository (%d)", len(m.runs))) + "\n")
	if len(m.runs) == 0 {
		b.WriteString(sDim.Render("None yet."))
	}
	start := 0
	if m.runSel >= rows {
		start = m.runSel - rows + 1
	}
	for i := start; i < len(m.runs) && i < start+rows; i++ {
		r := m.runs[i]
		status := runStyle(r.Status).Render(fmt.Sprintf("%-10s", strings.ToUpper(string(r.Status))))
		goal := sanitize.OneLine(firstGoalLine(r.Goal), max(10, w-48))
		line := fmt.Sprintf("%s  %s %s  %s", sDim.Render(fmt.Sprintf("%-22s", r.ID)), status, sDim.Render(fmt.Sprintf("%8s", ago(r.CreatedAt))), goal)
		b.WriteString(selLine(line, m.focus == focusRuns && i == m.runSel) + "\n")
	}
	st := pane
	if m.focus == focusRuns {
		st = paneFocus
	}
	return st.Width(w - 2).Render(strings.TrimRight(b.String(), "\n"))
}

func (m *homeModel) footer() string {
	if m.busy != "" {
		return sWarn.Render(m.busy)
	}
	if m.flash != "" {
		st := sGood
		if m.flashBad {
			st = sBad
		}
		return st.Render(sanitize.OneLine(m.flash, m.width))
	}
	var hints string
	switch m.focus {
	case focusCompose:
		hints = "ctrl+s start run · @ attach a file · tab runs · ctrl+r reload team · ctrl+c quit"
	case focusRuns:
		hints = "↑/↓ select · enter open run · tab new run · q quit"
	case focusPresets:
		hints = "↑/↓ select · enter create team.yaml · q quit"
	}
	return sDim.Render(sanitize.OneLine(hints, m.width))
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
