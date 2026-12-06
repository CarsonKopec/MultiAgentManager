package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"crew/internal/model"
)

var (
	colAccent = lipgloss.AdaptiveColor{Light: "#5A4FCF", Dark: "#9D8CFF"}
	colDim    = lipgloss.AdaptiveColor{Light: "#6B6B6B", Dark: "#8A8A8A"}
	colGood   = lipgloss.AdaptiveColor{Light: "#1F7A3A", Dark: "#5FD787"}
	colWarn   = lipgloss.AdaptiveColor{Light: "#9A6700", Dark: "#F2C94C"}
	colBad    = lipgloss.AdaptiveColor{Light: "#B42318", Dark: "#FF6B6B"}
	colInfo   = lipgloss.AdaptiveColor{Light: "#175CD3", Dark: "#6CB6FF"}
	colBorder = lipgloss.AdaptiveColor{Light: "#C8C8C8", Dark: "#444444"}

	sTitle  = lipgloss.NewStyle().Bold(true).Foreground(colAccent)
	sBold   = lipgloss.NewStyle().Bold(true)
	sDim    = lipgloss.NewStyle().Foreground(colDim)
	sGood   = lipgloss.NewStyle().Foreground(colGood)
	sWarn   = lipgloss.NewStyle().Foreground(colWarn).Bold(true)
	sBad    = lipgloss.NewStyle().Foreground(colBad).Bold(true)
	sInfo   = lipgloss.NewStyle().Foreground(colInfo)
	sSel    = lipgloss.NewStyle().Reverse(true)
	sTabOn  = lipgloss.NewStyle().Bold(true).Foreground(colAccent).Underline(true)
	sTabOff = lipgloss.NewStyle().Foreground(colDim)
	sAdd    = lipgloss.NewStyle().Foreground(colGood)
	sDel    = lipgloss.NewStyle().Foreground(colBad)
	sHunk   = lipgloss.NewStyle().Foreground(colInfo)

	modal = lipgloss.NewStyle().Border(lipgloss.DoubleBorder()).BorderForeground(colAccent).Padding(0, 1)

	// Box borders; the focused pane's border uses the accent.
	sBorder      = lipgloss.NewStyle().Foreground(colBorder)
	sBorderFocus = lipgloss.NewStyle().Foreground(colAccent)
	sBorderWarn  = lipgloss.NewStyle().Foreground(colWarn)
	sBoxTitle    = lipgloss.NewStyle().Bold(true)
	sKey         = lipgloss.NewStyle().Bold(true)
	sMeterOn     = lipgloss.NewStyle().Foreground(colAccent)
	sMeterOff    = lipgloss.NewStyle().Foreground(colBorder)

	// Agent names are colored by role so a conversation is easy to follow.
	colOrange = lipgloss.AdaptiveColor{Light: "#B54708", Dark: "#F2994A"}
	colTeal   = lipgloss.AdaptiveColor{Light: "#0E7C86", Dark: "#4FD1C5"}
	colPink   = lipgloss.AdaptiveColor{Light: "#C11574", Dark: "#F78FB3"}
	colLime   = lipgloss.AdaptiveColor{Light: "#4D7C0F", Dark: "#A3D977"}
)

// roleStyle colors an agent's name by its role (or its name when the role
// says nothing): planners purple, developers blue, reviewers orange,
// researchers teal; other agents get a stable color of their own.
func roleStyle(name, role string) lipgloss.Style {
	st := lipgloss.NewStyle().Bold(true)
	key := strings.ToLower(role + " " + name)
	switch {
	case name == model.HumanName || name == "you":
		return st
	case strings.Contains(key, "plan"), strings.Contains(key, "architect"):
		return st.Foreground(colAccent)
	case strings.Contains(key, "review"), strings.Contains(key, "qa"):
		return st.Foreground(colOrange)
	case strings.Contains(key, "research"):
		return st.Foreground(colTeal)
	case strings.Contains(key, "dev"), strings.Contains(key, "implement"), strings.Contains(key, "build"), strings.Contains(key, "cod"), strings.Contains(key, "engineer"):
		return st.Foreground(colInfo)
	case name == "crew" || name == "system" || name == "coordinator" || name == "":
		return sDim
	}
	palette := []lipgloss.AdaptiveColor{colTeal, colPink, colLime, colWarn}
	h := 0
	for _, r := range name {
		h = h*31 + int(r)
	}
	if h < 0 {
		h = -h
	}
	return st.Foreground(palette[h%len(palette)])
}

// taskMark is a task state's symbol and short word; the word carries the
// meaning, the symbol and color help scanning.
func taskMark(s model.TaskState) (string, string) {
	switch s {
	case model.TaskQueued:
		return "○", "queued"
	case model.TaskRunning:
		return "●", "running"
	case model.TaskWaiting:
		return "◐", "waiting"
	case model.TaskReadyForReview:
		return "◐", "to review"
	case model.TaskReviewing:
		return "●", "reviewing"
	case model.TaskChangesRequested:
		return "↺", "changes"
	case model.TaskBlocked:
		return "!", "blocked"
	case model.TaskCompleted:
		return "✓", "done"
	case model.TaskFailed:
		return "✗", "failed"
	case model.TaskCancelled:
		return "✗", "cancelled"
	}
	return "·", strings.ReplaceAll(string(s), "_", " ")
}

// runMark is a run status's symbol and word.
func runMark(s model.RunStatus) (string, string) {
	switch s {
	case model.RunCreated:
		return "○", "starting"
	case model.RunRunning:
		return "●", "running"
	case model.RunPaused:
		return "‖", "paused"
	case model.RunBlocked:
		return "!", "blocked"
	case model.RunCancelling:
		return "◌", "cancelling"
	case model.RunCancelled:
		return "✗", "cancelled"
	case model.RunCompleted:
		return "✓", "completed"
	case model.RunFailed:
		return "✗", "failed"
	}
	return "·", string(s)
}

// agentMark is what an agent is doing, for the Team list: "▶ #2" while it
// works on task 2, "idle", "? waiting" for a reply.
func agentMark(a *model.Agent, taskSeq int) string {
	st := agentStyle(a.State)
	switch a.State {
	case model.AgentRunning:
		if taskSeq > 0 {
			return st.Render(fmt.Sprintf("▶ #%d", taskSeq))
		}
		return st.Render("▶ running")
	case model.AgentIdle, "":
		return sDim.Render("idle")
	case model.AgentWaitingReply:
		return st.Render("? waiting")
	case model.AgentWaitingApproval:
		return st.Render("! approval")
	case model.AgentWaitingLimit:
		return st.Render("◷ usage limit")
	}
	return st.Render(agentIcon(a.State) + " " + strings.ReplaceAll(string(a.State), "_", " "))
}

// taskStyle colors a task state; the text label always carries the meaning.
func taskStyle(s model.TaskState) lipgloss.Style {
	switch s {
	case model.TaskRunning:
		return sGood.Bold(true)
	case model.TaskWaiting, model.TaskChangesRequested:
		return sWarn
	case model.TaskBlocked, model.TaskFailed:
		return sBad
	case model.TaskReadyForReview, model.TaskReviewing:
		return sInfo.Bold(true)
	case model.TaskCompleted:
		return sGood
	case model.TaskCancelled:
		return sDim
	}
	return lipgloss.NewStyle()
}

func agentStyle(s model.AgentState) lipgloss.Style {
	switch s {
	case model.AgentRunning:
		return sGood.Bold(true)
	case model.AgentWaitingReply, model.AgentWaitingApproval, model.AgentWaitingLimit:
		return sWarn
	case model.AgentBlocked:
		return sBad
	case model.AgentStopped:
		return sDim
	}
	return sDim
}

func runStyle(s model.RunStatus) lipgloss.Style {
	switch s {
	case model.RunRunning:
		return sGood.Bold(true)
	case model.RunPaused, model.RunCancelling:
		return sWarn
	case model.RunBlocked, model.RunFailed:
		return sBad
	case model.RunCompleted:
		return sGood
	}
	return sDim
}

// agentIcon is a text glyph per state so status is readable without color.
func agentIcon(s model.AgentState) string {
	switch s {
	case model.AgentRunning:
		return "▶"
	case model.AgentWaitingReply:
		return "?"
	case model.AgentWaitingApproval:
		return "!"
	case model.AgentWaitingLimit:
		return "◷"
	case model.AgentBlocked:
		return "✗"
	case model.AgentStopped:
		return "■"
	}
	return "·"
}
