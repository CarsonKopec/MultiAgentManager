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

// ciHeading titles the CI part of the left column: "CI · PR #7 · try 2".
func ciHeading(ci *model.CIStatus) string {
	title := "CI"
	if ci.PR > 0 {
		title += fmt.Sprintf(" · PR #%d", ci.PR)
	}
	if ci.Attempt > 1 {
		title += fmt.Sprintf(" · try %d", ci.Attempt)
	}
	return title
}

// ciLines summarizes the pull request's CI and lists its checks, at most
// eight lines.
func (m *Model) ciLines(w int) []string {
	ci := m.snap.CI
	if ci == nil {
		return nil
	}
	sym, word := ciMark(ci)
	out := []string{sym + " " + word}
	var checks []string
	if len(ci.Checks) == 0 && ci.CodeRabbit == "" {
		checks = append(checks, sDim.Render("no checks reported yet"))
	}
	for _, ch := range ci.Checks {
		name := ch.Name
		if ch.Workflow != "" {
			name = ch.Workflow + " / " + ch.Name
		}
		line := checkIcon(ch.Status) + " " + sanitize.OneLine(name, max(8, w-14))
		if !ch.Required && ch.Status != model.CICheckSkipped {
			line += sDim.Render(" (advisory)")
		}
		if ch.Status == model.CICheckFailed {
			line += " " + sBad.Render(strings.ToLower(ch.Conclusion))
		}
		checks = append(checks, line)
	}
	switch ci.CodeRabbit {
	case "waiting", "requested":
		checks = append(checks, sWarn.Render("◐")+" CodeRabbit "+sDim.Render("reviewing"))
	case "reviewed":
		if n := len(ci.Comments); n > 0 {
			checks = append(checks, sBad.Render("✗")+" CodeRabbit "+sBad.Render(fmt.Sprintf("%d comment(s)", n)))
		} else {
			checks = append(checks, sGood.Render("✓")+" CodeRabbit "+sDim.Render("no comments"))
		}
	}
	const most = 6
	if len(checks) > most {
		checks = append(checks[:most-1], sDim.Render(fmt.Sprintf("… %d more", len(checks)-most+1)))
	}
	out = append(out, checks...)
	if ci.Error != "" {
		out = append(out, sWarn.Render(sanitize.OneLine(ci.Error, w)))
	}
	return out
}
