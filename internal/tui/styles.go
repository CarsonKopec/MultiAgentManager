package tui

import (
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

	sTitle   = lipgloss.NewStyle().Bold(true).Foreground(colAccent)
	sBold    = lipgloss.NewStyle().Bold(true)
	sDim     = lipgloss.NewStyle().Foreground(colDim)
	sGood    = lipgloss.NewStyle().Foreground(colGood)
	sWarn    = lipgloss.NewStyle().Foreground(colWarn).Bold(true)
	sBad     = lipgloss.NewStyle().Foreground(colBad).Bold(true)
	sInfo    = lipgloss.NewStyle().Foreground(colInfo)
	sSel     = lipgloss.NewStyle().Reverse(true)
	sTabOn   = lipgloss.NewStyle().Bold(true).Foreground(colAccent).Underline(true)
	sTabOff  = lipgloss.NewStyle().Foreground(colDim)
	sAdd     = lipgloss.NewStyle().Foreground(colGood)
	sDel     = lipgloss.NewStyle().Foreground(colBad)
	sHunk    = lipgloss.NewStyle().Foreground(colInfo)
	sBadge   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#000000")).Background(colWarn).Padding(0, 1)
	sBadgeOK = lipgloss.NewStyle().Foreground(colDim)

	pane = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(colBorder)
	// paneFocus marks the focused pane with an accent border.
	paneFocus = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(colAccent)
	modal     = lipgloss.NewStyle().Border(lipgloss.DoubleBorder()).BorderForeground(colAccent).Padding(0, 1)
)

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
	case model.AgentWaitingReply, model.AgentWaitingApproval:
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
	case model.AgentBlocked:
		return "✗"
	case model.AgentStopped:
		return "■"
	}
	return "·"
}
