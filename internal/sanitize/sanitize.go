// Package sanitize makes untrusted text safe to render in a terminal.
package sanitize

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	csi = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)
	osc = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)?`)
	dcs = regexp.MustCompile(`\x1b[PX^_][^\x1b]*(?:\x1b\\)?`)
	esc = regexp.MustCompile(`\x1b[@-Z\\-_]?`)
)

// Terminal strips escape sequences and control characters other than newline
// and tab, so model or tool output cannot move the cursor, change titles,
// write to the clipboard, or hide text.
func Terminal(s string) string {
	if s == "" {
		return s
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "�")
	}
	s = osc.ReplaceAllString(s, "")
	s = dcs.ReplaceAllString(s, "")
	s = csi.ReplaceAllString(s, "")
	s = esc.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\n':
			b.WriteRune(r)
		case r == '\t':
			b.WriteString("    ")
		case r == '\r':
			// drop bare carriage returns (progress bars overwrite lines)
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
			// drop control characters
		case r == '‮' || r == '‭' || r == '⁦' || r == '⁧' || r == '⁨' || r == '⁩':
			// drop bidi overrides that can disguise text
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// OneLine collapses whitespace and truncates to max runes for list rows.
func OneLine(s string, max int) string {
	s = Terminal(s)
	s = strings.Join(strings.Fields(s), " ")
	if max > 0 && utf8.RuneCountInString(s) > max {
		r := []rune(s)
		if max > 1 {
			return string(r[:max-1]) + "…"
		}
		return string(r[:max])
	}
	return s
}
