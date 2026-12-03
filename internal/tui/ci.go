package tui

import (
	"fmt"
	"strings"

	"crew/internal/model"
	"crew/internal/sanitize"
)

// ciMark summarizes the pull request's CI as a symbol and a word, for the
// pipeline: "CI ◐ 3/5", "CI ✓ passed", "CI ✗ failed".
func ciMark(ci *model.CIStatus) (string, string) {
	passed, failed, pending, total := ci.Counts()
	word := ""
	switch ci.State {
	case model.CIWaiting:
		return sWarn.Render("◐"), "waiting"
	case model.CIRunning:
		word = fmt.Sprintf("%d/%d", passed, total)
		if failed > 0 {
			word += fmt.Sprintf(" (%d failed)", failed)
		}
		if pending == 0 && ci.CodeRabbit != "" && ci.CodeRabbit != "reviewed" {
			word += " CodeRabbit…"
		}
		return sGood.Bold(true).Render("●"), word
	case model.CIPassed:
		return sGood.Render("✓"), fmt.Sprintf("passed %d/%d", passed, total)
	case model.CIFailed:
		return sBad.Render("✗"), "failed"
	case model.CITimedOut:
		return sWarn.Render("!"), "timed out"
	case model.CINoChecks:
		return sDim.Render("○"), "no checks"
	case model.CIMerged:
		return sGood.Render("✓"), "merged"
	case model.CIClosed:
		return sDim.Render("✗"), "closed"
	case model.CISuperseded:
		return sDim.Render("○"), "branch moved"
	case model.CIError:
		return sBad.Render("!"), "unknown"
	case model.CICancelled:
		return sDim.Render("✗"), "cancelled"
	}
	return sDim.Render("○"), ci.State
}

// checkIcon marks one CI check.
func checkIcon(status string) string {
	switch status {
	case model.CICheckPassed:
		return sGood.Render("✓")
	case model.CICheckFailed:
		return sBad.Render("✗")
	case model.CICheckCancelled:
		return sDim.Render("✗")
	case model.CICheckSkipped:
		return sDim.Render("–")
	case model.CICheckRunning:
		return sWarn.Render("◐")
	}
	return sDim.Render("○")
}

// renderCI lists the pull request's checks under the task list.
func (m *Model) renderCI(w int) string {
	ci := m.snap.CI
	if ci == nil {
		return ""
	}
	var b strings.Builder
	title := "CI"
	if ci.PR > 0 {
		title += fmt.Sprintf(" · PR #%d", ci.PR)
	}
	if ci.Attempt > 1 {
		title += fmt.Sprintf(" · try %d", ci.Attempt)
	}
	sym, word := ciMark(ci)
	b.WriteString(sTitle.Render(title) + " " + sym + " " + sDim.Render(word) + "\n")
	if len(ci.Checks) == 0 && ci.CodeRabbit == "" {
		b.WriteString("  " + sDim.Render("no checks reported yet") + "\n")
	}
	for _, ch := range ci.Checks {
		name := ch.Name
		if ch.Workflow != "" {
			name = ch.Workflow + " / " + ch.Name
		}
		line := "  " + checkIcon(ch.Status) + " " + sanitize.OneLine(name, w-14)
		if !ch.Required && ch.Status != model.CICheckSkipped {
			line += sDim.Render(" (advisory)")
		}
		if ch.Status == model.CICheckFailed {
			line += " " + sBad.Render(strings.ToLower(ch.Conclusion))
		}
		b.WriteString(line + "\n")
	}
	switch ci.CodeRabbit {
	case "waiting", "requested":
		b.WriteString("  " + sWarn.Render("◐") + " CodeRabbit " + sDim.Render("reviewing") + "\n")
	case "reviewed":
		if n := len(ci.Comments); n > 0 {
			b.WriteString("  " + sBad.Render("✗") + " CodeRabbit " + sBad.Render(fmt.Sprintf("%d comment(s)", n)) + "\n")
		} else {
			b.WriteString("  " + sGood.Render("✓") + " CodeRabbit " + sDim.Render("no comments") + "\n")
		}
	}
	if ci.Error != "" {
		b.WriteString("  " + sWarn.Render(sanitize.OneLine(ci.Error, w-4)) + "\n")
	}
	return b.String()
}
