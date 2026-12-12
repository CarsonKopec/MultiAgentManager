// Package tui is the operator's terminal interface: team and tasks on the
// left, the selected task's Conversation, Plan, Diff and Checks on the
// right, with pending human input always visible.
package tui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"

	"crew/internal/coord"
	"crew/internal/docref"
	"crew/internal/ids"
	"crew/internal/model"
	"crew/internal/rpc"
	"crew/internal/store"
)

const maxTimeline = 1500

// Options configure the TUI.
type Options struct {
	Home  string
	RunID string
	Store *store.Store
	// Back is set when the TUI was opened from the home screen: q returns
	// there instead of exiting.
	Back bool
}

// ErrInterrupted is returned when the operator leaves with Ctrl+C.
var ErrInterrupted = errors.New("interrupted")

type viewKind int

const (
	viewConversation viewKind = iota
	viewPlan
	viewDiff
	viewChecks
)

var viewNames = []string{"Conversation", "Plan", "Diff", "Checks"}

type modalKind int

const (
	modalNone modalKind = iota
	modalNewTask
	modalMessage
	modalInput
	modalReply
	modalApproval
	modalNote
	modalEditPlan
	modalPalette
	modalHelp
	modalConfirmCancel
	modalReassign
	modalText
)

// Model is the Bubble Tea model.
type Model struct {
	opts      Options
	client    *rpc.Client
	connected bool
	snap      *coord.Snapshot
	lastSeq   int64
	dirty     bool
	lastFetch time.Time

	width, height int
	focusRight    bool
	sel           int // selected task index
	view          viewKind
	vp            viewport.Model
	follow        bool // keep the conversation scrolled to the bottom
	expand        bool // show tool details

	timeline map[string][]*model.Event
	diffs    map[string]*coord.DiffView
	diffErr  string

	checkSel    int
	checkOut    string
	checkOutID  string
	checkOffset int
	checkSize   int64

	modal      modalKind
	ta         textarea.Model
	recipient  int
	inputSel   int
	approval   *model.Approval
	questionID string
	noteReject bool
	palette    []paletteItem
	paletteSel int
	filter     string
	textTitle  string
	textBody   string

	flash    string
	flashBad bool
	flashAt  time.Time
	quitting bool
	// interrupted is set by Ctrl+C, which leaves crew entirely.
	interrupted bool

	ac *atComplete // @file completion in the task and message boxes
}

type paletteItem struct {
	label string
	run   func(m *Model) tea.Cmd
}

// Run starts the TUI and blocks until the operator detaches.
func Run(opts Options) error {
	m := newModel(opts)
	p := tea.NewProgram(m, tea.WithAltScreen(), tea.WithMouseCellMotion())
	_, err := p.Run()
	if m.client != nil {
		m.client.Close()
	}
	if err == nil && m.interrupted {
		return ErrInterrupted
	}
	return err
}

func newModel(opts Options) *Model {
	ta := textarea.New()
	ta.ShowLineNumbers = false
	ta.CharLimit = 32000
	ta.Prompt = "│ "
	return &Model{opts: opts, timeline: map[string][]*model.Event{}, diffs: map[string]*coord.DiffView{},
		vp: viewport.New(80, 20), follow: true, ta: ta}
}

func (m *Model) Init() tea.Cmd {
	return tea.Batch(m.connect(0), tick(), tea.SetWindowTitle("crew "+m.opts.RunID))
}

func (m *Model) selectedTask() *model.Task {
	if m.snap == nil || len(m.snap.Tasks) == 0 {
		return nil
	}
	if m.sel >= len(m.snap.Tasks) {
		m.sel = len(m.snap.Tasks) - 1
	}
	if m.sel < 0 {
		m.sel = 0
	}
	return m.snap.Tasks[m.sel]
}

func (m *Model) agentName(id string) string {
	if m.snap == nil {
		return ""
	}
	for _, a := range m.snap.Agents {
		if a.ID == id {
			return a.Name
		}
	}
	return ""
}

func (m *Model) agent(id string) *model.Agent {
	if m.snap == nil {
		return nil
	}
	for _, a := range m.snap.Agents {
		if a.ID == id {
			return a
		}
	}
	return nil
}

func (m *Model) pendingInput() (qs []*model.Question, aps []*model.Approval) {
	if m.snap == nil {
		return
	}
	for _, q := range m.snap.Questions {
		if q.Addressee == model.HumanName {
			qs = append(qs, q)
		}
	}
	return qs, m.snap.Approvals
}

func (m *Model) setFlash(text string, bad bool) {
	m.flash, m.flashBad, m.flashAt = text, bad, time.Now()
}

// Update handles messages.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.layout()
		m.refreshViewport()
	case connectedMsg:
		if m.client != nil {
			m.client.Close()
		}
		m.client, m.connected = msg.client, true
		m.applySnapshot(msg.snap)
		m.setFlash("attached to runner", false)
		cmds = append(cmds, waitEvent(m.client), m.loadSelected())
	case offlineMsg:
		m.connected = false
		if msg.snap != nil {
			m.applySnapshot(msg.snap)
			cmds = append(cmds, m.loadSelected())
		}
		if msg.snap == nil || !msg.snap.Run.Status.Terminal() {
			cmds = append(cmds, tea.Tick(3*time.Second, func(time.Time) tea.Msg { return retryMsg{} }))
			if msg.err != nil && msg.snap != nil {
				m.setFlash("runner not reachable; showing stored state and retrying (crew resume "+m.opts.RunID+")", true)
			}
		} else if msg.snap != nil {
			m.setFlash("run is "+string(msg.snap.Run.Status)+"; showing the recorded state", false)
		}
	case retryMsg:
		if !m.connected {
			cmds = append(cmds, m.connect(m.lastSeq))
		}
	case lostMsg:
		m.connected = false
		m.client = nil
		m.setFlash("connection to the runner closed; reconnecting…", true)
		cmds = append(cmds, tea.Tick(time.Second, func(time.Time) tea.Msg { return retryMsg{} }))
	case resetMsg:
		m.timeline = map[string][]*model.Event{}
		cmds = append(cmds, m.fetchSnapshot(), m.loadSelected())
		if m.client != nil {
			cmds = append(cmds, waitEvent(m.client))
		}
	case eventMsg:
		m.onEvent(msg.ev)
		if m.client != nil {
			cmds = append(cmds, waitEvent(m.client))
		}
	case snapshotMsg:
		m.applySnapshot(msg.snap)
	case timelineMsg:
		m.timeline[msg.taskID] = msg.events
		m.refreshViewport()
	case diffMsg:
		if msg.err != nil {
			m.diffErr = msg.err.Error()
		} else {
			m.diffs[msg.taskID] = msg.view
			m.diffErr = ""
		}
		m.refreshViewport()
	case outputMsg:
		m.checkOut, m.checkOutID, m.checkOffset, m.checkSize = msg.text, msg.checkID, msg.offset, msg.size
		m.refreshViewport()
	case activeMsg:
		var parts []string
		for _, t := range msg.info.Turns {
			parts = append(parts, fmt.Sprintf("%v (%v)", t["agent"], t["backend"]))
		}
		desc := "no active turns"
		if len(parts) > 0 {
			desc = "active turns finishing: " + strings.Join(parts, ", ")
		}
		m.setFlash(fmt.Sprintf("paused — %s; %d command(s) running", desc, msg.info.Operations), false)
	case configMsg:
		m.modal, m.textTitle, m.textBody = modalText, "Effective configuration", msg.text
	case issueMsg:
		m.ta.SetValue(msg.text)
	case flashMsg:
		m.setFlash(msg.text, msg.bad)
		cmds = append(cmds, m.fetchSnapshot())
	case tickMsg:
		cmds = append(cmds, tick())
		if m.dirty && time.Since(m.lastFetch) > 300*time.Millisecond {
			m.dirty = false
			m.lastFetch = time.Now()
			cmds = append(cmds, m.fetchSnapshot())
		}
		if m.flash != "" && time.Since(m.flashAt) > 8*time.Second {
			m.flash = ""
		}
	case tea.MouseMsg:
		if m.modal == modalNone {
			var c tea.Cmd
			m.vp, c = m.vp.Update(msg)
			m.follow = m.vp.AtBottom()
			cmds = append(cmds, c)
		}
	case tea.KeyMsg:
		cmds = append(cmds, m.onKey(msg))
	}
	if m.quitting {
		return m, tea.Quit
	}
	return m, tea.Batch(cmds...)
}

func (m *Model) applySnapshot(s *coord.Snapshot) {
	if s == nil {
		return
	}
	var prevID string
	if t := m.selectedTask(); t != nil {
		prevID = t.ID
	}
	sortTasks(s.Tasks)
	m.snap = s
	if s.LastSeq > m.lastSeq {
		m.lastSeq = s.LastSeq
	}
	// Keep the same task selected across refreshes; start on the newest.
	newest := -1
	for i, t := range s.Tasks {
		if t.ID == prevID {
			m.sel = i
		}
		if newest < 0 || t.Seq > s.Tasks[newest].Seq {
			newest = i
		}
	}
	if prevID == "" && newest >= 0 {
		m.sel = newest
	}
	m.refreshViewport()
}

func (m *Model) onEvent(e *model.Event) {
	if e.Seq <= m.lastSeq && e.Seq != 0 && m.lastSeq != 0 && e.Seq < m.lastSeq-maxTimeline {
		return
	}
	if e.Seq > m.lastSeq {
		m.lastSeq = e.Seq
	}
	if e.TaskID != "" {
		if tl, ok := m.timeline[e.TaskID]; ok {
			if len(tl) == 0 || tl[len(tl)-1].Seq < e.Seq {
				tl = append(tl, e)
				if len(tl) > maxTimeline {
					tl = tl[len(tl)-maxTimeline:]
				}
				m.timeline[e.TaskID] = tl
			}
		}
		if e.Type == model.EvCommit || e.Type == model.EvTaskTransition {
			delete(m.diffs, e.TaskID)
		}
	}
	switch e.Type {
	case model.EvTurnText, model.EvTurnTool, model.EvLog:
		// Display-only; no structural change.
	default:
		m.dirty = true
	}
	if t := m.selectedTask(); t != nil && t.ID == e.TaskID {
		m.refreshViewport()
	}
}

// loadSelected fetches data for the selected task and current view.
func (m *Model) loadSelected() tea.Cmd {
	t := m.selectedTask()
	if t == nil {
		return nil
	}
	var cmds []tea.Cmd
	if _, ok := m.timeline[t.ID]; !ok {
		cmds = append(cmds, m.fetchTimeline(t.ID))
	}
	if m.view == viewDiff {
		if _, ok := m.diffs[t.ID]; !ok {
			cmds = append(cmds, m.fetchDiff(t.ID))
		}
	}
	if m.view == viewChecks {
		if chs := m.taskChecks(); len(chs) > 0 {
			if m.checkSel >= len(chs) {
				m.checkSel = len(chs) - 1
			}
			if chs[m.checkSel].ID != m.checkOutID {
				cmds = append(cmds, m.fetchOutput(chs[m.checkSel], 0))
			}
		}
	}
	return tea.Batch(cmds...)
}

func (m *Model) switchView(v viewKind) tea.Cmd {
	m.view = v
	m.follow = v == viewConversation
	m.vp.GotoTop()
	m.refreshViewport()
	return m.loadSelected()
}

func (m *Model) moveTask(delta int) tea.Cmd {
	if m.snap == nil || len(m.snap.Tasks) == 0 {
		return nil
	}
	m.sel = (m.sel + delta + len(m.snap.Tasks)) % len(m.snap.Tasks)
	m.checkSel = 0
	m.follow = m.view == viewConversation
	m.refreshViewport()
	return m.loadSelected()
}

// ---- keys ----------------------------------------------------------------

func (m *Model) onKey(k tea.KeyMsg) tea.Cmd {
	if m.modal != modalNone {
		return m.onModalKey(k)
	}
	switch k.String() {
	case "ctrl+c", "q":
		m.quitting = true
		m.interrupted = k.String() == "ctrl+c"
		return nil
	case "?":
		m.modal = modalHelp
	case "tab":
		m.focusRight = !m.focusRight
	case "c":
		return m.switchView(viewConversation)
	case "d":
		return m.switchView(viewDiff)
	case "t":
		return m.switchView(viewChecks)
	case "P":
		return m.switchView(viewPlan)
	case "1", "2", "3", "4":
		return m.switchView(viewKind(k.String()[0] - '1'))
	case "x":
		m.expand = !m.expand
		m.refreshViewport()
	case "n":
		m.openCompose(modalNewTask, "Describe the task (reference files with @path), or enter an issue number like #142. Ctrl+S to create.")
	case "m":
		if m.snap != nil && len(m.snap.Agents) > 0 {
			m.recipient = 0
			if t := m.selectedTask(); t != nil {
				for i, a := range m.snap.Agents {
					if a.ID == t.OwnerAgentID {
						m.recipient = i
					}
				}
			}
			m.openCompose(modalMessage, "Message (Tab changes recipient, @path attaches a file, Ctrl+S sends)")
		}
	case "i":
		m.modal, m.inputSel = modalInput, 0
	case "p":
		if m.snap == nil {
			return nil
		}
		if m.snap.Run.Status == model.RunPaused {
			return m.call("resume", nil, "resumed: scheduling continues")
		}
		return tea.Sequence(m.call("pause", nil, "paused"), m.fetchActive())
	case ":", "ctrl+p":
		m.openPalette()
	case "r":
		if m.view == viewDiff {
			if t := m.selectedTask(); t != nil {
				delete(m.diffs, t.ID)
				return m.loadSelected()
			}
		}
		return m.fetchSnapshot()
	case "R":
		return m.fetchSnapshot()
	case "enter":
		if m.view == viewChecks {
			if chs := m.taskChecks(); len(chs) > 0 {
				return m.fetchOutput(chs[m.checkSel], 0)
			}
		}
	case "]":
		if m.view == viewChecks && m.checkOutID != "" && int64(m.checkOffset+outputPage) < m.checkSize {
			for _, ch := range m.taskChecks() {
				if ch.ID == m.checkOutID {
					return m.fetchOutput(ch, m.checkOffset+outputPage)
				}
			}
		}
	case "[":
		if m.view == viewChecks && m.checkOutID != "" && m.checkOffset > 0 {
			for _, ch := range m.taskChecks() {
				if ch.ID == m.checkOutID {
					return m.fetchOutput(ch, max(0, m.checkOffset-outputPage))
				}
			}
		}
	case "up", "k":
		if !m.focusRight {
			return m.moveTask(-1)
		}
		if m.view == viewChecks {
			if m.checkSel > 0 {
				m.checkSel--
				return m.loadSelected()
			}
			return nil
		}
		m.vp.LineUp(1)
		m.follow = false
	case "down", "j":
		if !m.focusRight {
			return m.moveTask(1)
		}
		if m.view == viewChecks {
			if m.checkSel < len(m.taskChecks())-1 {
				m.checkSel++
				return m.loadSelected()
			}
			return nil
		}
		m.vp.LineDown(1)
		m.follow = m.vp.AtBottom()
	case "pgup", "ctrl+u":
		m.vp.HalfViewUp()
		m.follow = false
	case "pgdown", "ctrl+d", " ":
		m.vp.HalfViewDown()
		m.follow = m.vp.AtBottom()
	case "g", "home":
		m.vp.GotoTop()
		m.follow = false
	case "G", "end":
		m.vp.GotoBottom()
		m.follow = true
	}
	return nil
}

func (m *Model) openCompose(kind modalKind, placeholder string) {
	m.modal = kind
	m.ensureComplete()
	m.ac.reset()
	m.ta.Reset()
	m.ta.Placeholder = placeholder
	m.ta.SetWidth(max(20, min(100, m.width-10)))
	m.ta.SetHeight(max(3, min(12, m.height/3)))
	m.ta.Focus()
}

var issueRef = regexp.MustCompile(`^#?\d+$`)

// ensureComplete prepares @file completion. Paths resolve against the
// current directory when it is inside the run's repository, otherwise
// against the repository root.
func (m *Model) ensureComplete() {
	if m.ac != nil {
		return
	}
	if m.snap == nil {
		m.ac = newAtComplete(".", "")
		return
	}
	root := m.snap.Run.RepoPath
	base := root
	if cwd, err := os.Getwd(); err == nil {
		if rel, err := filepath.Rel(root, cwd); err == nil && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel) {
			base = cwd
		}
	}
	m.ac = newAtComplete(base, root)
}

func (m *Model) composesDocs() bool { return m.modal == modalNewTask || m.modal == modalMessage }

func (m *Model) onModalKey(k tea.KeyMsg) tea.Cmd {
	key := k.String()
	if m.composesDocs() && m.ac.handleKey(k, &m.ta) {
		return nil
	}
	if key == "esc" {
		if m.modal == modalNote || m.modal == modalEditPlan {
			m.modal = modalApproval
			return nil
		}
		if m.modal == modalReply || m.modal == modalApproval {
			m.modal = modalInput
			return nil
		}
		m.modal = modalNone
		m.ta.Blur()
		return nil
	}
	switch m.modal {
	case modalHelp, modalText:
		m.modal = modalNone
		return nil
	case modalConfirmCancel:
		if key == "y" || key == "Y" {
			m.modal = modalNone
			return m.call("cancel", nil, "cancellation requested: stopping agents and commands")
		}
		m.modal = modalNone
		return nil
	case modalNewTask, modalMessage, modalReply, modalNote, modalEditPlan:
		switch key {
		case "ctrl+s":
			return m.submitCompose()
		case "tab":
			if m.modal == modalMessage && m.snap != nil && len(m.snap.Agents) > 0 {
				m.recipient = (m.recipient + 1) % len(m.snap.Agents)
				return nil
			}
		case "shift+tab":
			if m.modal == modalMessage && m.snap != nil && len(m.snap.Agents) > 0 {
				m.recipient = (m.recipient - 1 + len(m.snap.Agents)) % len(m.snap.Agents)
				return nil
			}
		}
		var c tea.Cmd
		m.ta, c = m.ta.Update(k)
		if m.composesDocs() {
			m.ac.refresh(&m.ta)
		}
		return c
	case modalInput:
		qs, aps := m.pendingInput()
		n := len(qs) + len(aps)
		switch key {
		case "up", "k":
			if m.inputSel > 0 {
				m.inputSel--
			}
		case "down", "j":
			if m.inputSel < n-1 {
				m.inputSel++
			}
		case "enter":
			if m.inputSel < len(qs) {
				m.questionID = qs[m.inputSel].ID
				m.openCompose(modalReply, "Answer (Ctrl+S sends)")
			} else if m.inputSel-len(qs) < len(aps) {
				m.approval = aps[m.inputSel-len(qs)]
				m.modal = modalApproval
			}
		case "i", "q":
			m.modal = modalNone
		}
		return nil
	case modalApproval:
		ap := m.approval
		if ap == nil {
			m.modal = modalNone
			return nil
		}
		switch key {
		case "a", "y":
			m.modal = modalNone
			return m.call("decide", map[string]any{"approval_id": ap.ID, "approve": true}, "approved: "+ap.Action)
		case "r", "n":
			m.noteReject = true
			m.openCompose(modalNote, "Why reject? The note is sent to the requester. Ctrl+S to reject.")
		case "e":
			if ap.Kind == model.ApprovePlan {
				m.openCompose(modalEditPlan, "")
				if p := m.proposedPlan(); p != nil {
					m.ta.SetValue(p.Body)
				}
			}
		}
		return nil
	case modalPalette:
		items := m.filteredPalette()
		switch key {
		case "up", "ctrl+k":
			if m.paletteSel > 0 {
				m.paletteSel--
			}
		case "down", "ctrl+j":
			if m.paletteSel < len(items)-1 {
				m.paletteSel++
			}
		case "enter":
			if m.paletteSel < len(items) {
				m.modal = modalNone
				return items[m.paletteSel].run(m)
			}
		case "backspace":
			if len(m.filter) > 0 {
				m.filter = m.filter[:len(m.filter)-1]
				m.paletteSel = 0
			}
		default:
			if len(k.Runes) > 0 {
				m.filter += string(k.Runes)
				m.paletteSel = 0
			}
		}
		return nil
	case modalReassign:
		if m.snap == nil {
			return nil
		}
		switch key {
		case "up", "k":
			if m.recipient > 0 {
				m.recipient--
			}
		case "down", "j":
			if m.recipient < len(m.snap.Agents)-1 {
				m.recipient++
			}
		case "enter":
			m.modal = modalNone
			t := m.selectedTask()
			if t != nil {
				a := m.snap.Agents[m.recipient]
				return m.call("reassign", map[string]any{"task_id": t.ID, "agent": a.Name}, fmt.Sprintf("task #%d reassigned to %s", t.Seq, a.Name))
			}
		}
		return nil
	}
	return nil
}

func (m *Model) proposedPlan() *model.Plan {
	if m.snap == nil {
		return nil
	}
	for i := len(m.snap.Plans) - 1; i >= 0; i-- {
		if m.snap.Plans[i].Status == "proposed" {
			return m.snap.Plans[i]
		}
	}
	return nil
}

func (m *Model) submitCompose() tea.Cmd {
	text := strings.TrimSpace(m.ta.Value())
	kind := m.modal
	if text == "" && kind != modalNote {
		m.setFlash("nothing to send", true)
		return nil
	}
	var docs []docref.Doc
	if m.composesDocs() && !(kind == modalNewTask && issueRef.MatchString(text)) {
		var err error
		if docs, err = docref.Resolve(text, m.ac.baseDir, m.ac.repoRoot); err != nil {
			m.setFlash(err.Error(), true)
			return nil // keep the box open so the reference can be fixed
		}
	}
	m.ta.Blur()
	m.modal = modalNone
	key := ids.New("tui")
	attached := ""
	if len(docs) > 0 {
		attached = fmt.Sprintf(" with %d document(s)", len(docs))
	}
	switch kind {
	case modalNewTask:
		if issueRef.MatchString(text) && m.snap != nil {
			m.openCompose(modalNewTask, "")
			return fetchIssue(m.snap.Run.RepoPath, text)
		}
		return m.call("create_task", map[string]any{"text": text, "documents": docs}, "task created"+attached+"; a supervisor will pick it up")
	case modalMessage:
		if m.snap == nil {
			return nil
		}
		to := m.snap.Agents[m.recipient].Name
		taskID := ""
		if t := m.selectedTask(); t != nil {
			taskID = t.ID
		}
		return m.call("message", map[string]any{"to": to, "task_id": taskID, "text": text, "key": key, "documents": docs}, "message queued for "+to+attached)
	case modalReply:
		return m.call("reply", map[string]any{"question_id": m.questionID, "text": text, "key": key}, "reply sent")
	case modalNote:
		ap := m.approval
		return m.call("decide", map[string]any{"approval_id": ap.ID, "approve": false, "note": text}, "rejected: "+ap.Action)
	case modalEditPlan:
		ap := m.approval
		return m.call("decide", map[string]any{"approval_id": ap.ID, "approve": true, "edited": m.ta.Value()}, "edited plan approved")
	}
	return nil
}

func (m *Model) openPalette() {
	m.modal, m.filter, m.paletteSel = modalPalette, "", 0
	m.palette = []paletteItem{
		{"Cancel run (stop all agents and commands)", func(m *Model) tea.Cmd { m.modal = modalConfirmCancel; return nil }},
		{"Pause run", func(m *Model) tea.Cmd { return tea.Sequence(m.call("pause", nil, "paused"), m.fetchActive()) }},
		{"Resume run", func(m *Model) tea.Cmd { return m.call("resume", nil, "resumed") }},
		{"Retry selected task", func(m *Model) tea.Cmd {
			if t := m.selectedTask(); t != nil {
				return m.call("retry", map[string]any{"task_id": t.ID}, fmt.Sprintf("task #%d re-queued", t.Seq))
			}
			return nil
		}},
		{"Reassign selected task…", func(m *Model) tea.Cmd { m.modal, m.recipient = modalReassign, 0; return nil }},
		{"Extend limits (+20 turns, +30 minutes, +1 review revision)", func(m *Model) tea.Cmd {
			return m.call("extend", map[string]any{"turns": 20, "minutes": 30, "revisions": 1}, "limits extended")
		}},
		{"Extend the cost limit (+$5)", func(m *Model) tea.Cmd {
			return m.call("extend", map[string]any{"cost_usd": 5}, "cost limit raised by $5")
		}},
		{"Remove the turn, time and review limits (no limit)", func(m *Model) tea.Cmd {
			return m.call("extend", map[string]any{"turns": -1, "minutes": -1, "revisions": -1}, "the run has no turn, time or review limit now")
		}},
		{"Remove the cost limit (no limit)", func(m *Model) tea.Cmd {
			return m.call("extend", map[string]any{"cost_usd": -1}, "the run has no cost limit now")
		}},
		{"Apply the approved work to the repository (merge into the checked-out branch)", func(m *Model) tea.Cmd {
			return tea.Sequence(m.applyWork(), m.fetchSnapshot())
		}},
		{"Export run to JSON", func(m *Model) tea.Cmd {
			p := filepath.Join(m.opts.Home, "runs", m.opts.RunID, "export-"+time.Now().Format("150405")+".json")
			return m.exportRun(p)
		}},
		{"Show effective configuration", func(m *Model) tea.Cmd { return m.fetchConfig() }},
		{"New task", func(m *Model) tea.Cmd {
			m.openCompose(modalNewTask, "Describe the task, or enter an issue number like #142. Ctrl+S to create.")
			return nil
		}},
		{"Toggle tool details", func(m *Model) tea.Cmd { m.expand = !m.expand; m.refreshViewport(); return nil }},
		{"Help", func(m *Model) tea.Cmd { m.modal = modalHelp; return nil }},
		{"Detach (the runner keeps going)", func(m *Model) tea.Cmd { m.quitting = true; return tea.Quit }},
	}
}

func (m *Model) filteredPalette() []paletteItem {
	if m.filter == "" {
		return m.palette
	}
	var out []paletteItem
	f := strings.ToLower(m.filter)
	for _, p := range m.palette {
		if strings.Contains(strings.ToLower(p.label), f) {
			out = append(out, p)
		}
	}
	return out
}

// taskChecks returns checks relevant to the selected task, newest first.
func (m *Model) taskChecks() []*model.Check {
	if m.snap == nil {
		return nil
	}
	t := m.selectedTask()
	var out []*model.Check
	for _, ch := range m.snap.Checks {
		if t == nil || ch.TaskID == t.ID || ch.TaskID == t.ParentID || (t.CandidateCommit != "" && ch.Revision == t.CandidateCommit) {
			out = append(out, ch)
		}
	}
	if len(out) == 0 {
		out = append(out, m.snap.Checks...)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].StartedAt.After(out[j].StartedAt) })
	return out
}

func writeFile(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

func readAt(path string, offset, limit int) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	buf := make([]byte, limit)
	n, _ := f.ReadAt(buf, int64(offset))
	return string(buf[:n]), nil
}
