package discordbot

import (
	"fmt"
	"hash/fnv"
	"regexp"
	"strings"
	"unicode/utf8"

	"crew/internal/model"
)

// maxContent is Discord's limit on a message's text.
const maxContent = 2000

// split cuts text into messages of at most max characters, at line breaks
// where it can. A code block cut in two is closed and opened again.
func split(text string, max int) []string {
	text = strings.TrimRight(text, "\n")
	if strings.TrimSpace(text) == "" {
		return nil
	}
	if utf8.RuneCountInString(text) <= max {
		return []string{text}
	}
	size := utf8.RuneCountInString
	budget := max - 4 // room to close a code block: "\n```"
	var out, cur []string
	used := 0
	fence := "" // the line that opened the code block we are in
	emit := func() {
		s := strings.Join(cur, "\n")
		if fence != "" {
			s += "\n```"
		}
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
		cur, used = nil, 0
		if fence != "" {
			cur, used = []string{fence}, size(fence)
		}
	}
	add := func(line string) {
		need := size(line)
		if len(cur) > 0 {
			need++
		}
		if used+need > budget && len(cur) > 0 {
			emit()
			need = size(line) + len(cur)
		}
		cur = append(cur, line)
		used += need
	}
	for _, line := range strings.Split(text, "\n") {
		for room := budget - size(fence) - 1; size(line) > room; {
			r := []rune(line)
			add(string(r[:room]))
			line = string(r[room:])
		}
		add(line)
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			if fence == "" {
				fence = strings.TrimSpace(line)
			} else {
				fence = ""
			}
		}
	}
	if s := strings.Join(cur, "\n"); strings.TrimSpace(s) != "" && s != fence {
		out = append(out, s)
	}
	return out
}

// clip shortens text to n characters.
func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// channelName names a session's channel: its title and the end of its id,
// which keeps two sessions with the same title apart.
func channelName(s Session) string {
	slug := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(s.Title), "-"), "-")
	if r := []rune(slug); len(r) > 60 {
		slug = strings.TrimRight(string(r[:60]), "-")
	}
	id := s.ID
	if i := strings.LastIndexByte(id, '-'); i >= 0 {
		id = id[i+1:]
	}
	if slug == "" {
		slug = "session"
	}
	return slug + "-" + strings.ToLower(id)
}

// hookName makes an agent name acceptable as a webhook's user name: Discord
// refuses names containing "discord" or "clyde".
func hookName(name string) string {
	low := strings.ToLower(name)
	if strings.Contains(low, "discord") || strings.Contains(low, "clyde") {
		name = strings.NewReplacer("discord", "d1scord", "Discord", "D1scord", "clyde", "c1yde", "Clyde", "C1yde").Replace(name)
	}
	if name == "" {
		name = "crew"
	}
	return clip(name, 80)
}

// roleColor gives each agent name its own colour.
func roleColor(name string) int {
	palette := []int{0x5865F2, 0x57F287, 0xFEE75C, 0xEB459E, 0xED4245, 0x3BA55C, 0xFAA61A, 0x9B59B6, 0x1ABC9C, 0xE67E22}
	h := fnv.New32a()
	_, _ = h.Write([]byte(name))
	return palette[h.Sum32()%uint32(len(palette))]
}

// approvalTitle names what an approval asks for.
func approvalTitle(ap *model.Approval) string {
	switch ap.Kind {
	case model.ApprovePlan:
		return "Approve the plan?"
	case model.ApprovePublish:
		return "Publish the work?"
	case model.ApproveCIFix:
		return "Let the team fix CI?"
	case model.ApproveTool:
		return "Allow " + clip(ap.Action, 80) + "?"
	}
	return "Approve " + clip(ap.Action, 80) + "?"
}

// planText renders a proposed plan.
func planText(p *model.Plan) string {
	var b strings.Builder
	fmt.Fprintf(&b, "📋 **Plan v%d**", p.Version)
	if s := strings.TrimSpace(p.Summary); s != "" {
		b.WriteString(" — " + s)
	}
	if body := strings.TrimSpace(p.Body); body != "" {
		b.WriteString("\n\n" + clip(body, 3500))
	}
	if len(p.Criteria) > 0 {
		b.WriteString("\n\n**Done when**")
		for _, c := range p.Criteria {
			b.WriteString("\n- " + c)
		}
	}
	return b.String()
}

// activity reports whether an event belongs in a session's activity thread.
func activity(t string) bool {
	switch t {
	case model.EvTaskCreated, model.EvTaskTransition, model.EvTaskAssigned, model.EvCommit, model.EvReport,
		model.EvCheckDone, model.EvReview, model.EvCI, model.EvLimit, model.EvApplied, model.EvApplyFailed,
		model.EvIntegrated, model.EvPolicyDenied, model.EvExternal, model.EvAgentLimited, model.EvDocument,
		model.EvSession:
		return true
	}
	return false
}
