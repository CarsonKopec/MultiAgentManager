package tui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
	xansi "github.com/charmbracelet/x/ansi"
)

// boxPart is one section of a box: its title sits in the border above it
// (the top edge for the first part, a divider for the others).
type boxPart struct {
	title string
	right string // optional, at the right end of the same border line
	lines []string
}

// box draws parts inside a rounded border exactly w columns wide and h rows
// high. Lines are clipped or padded to fit; parts that do not fit are cut
// from the end. focus colors the border with the accent.
func box(w, h int, focus bool, parts ...boxPart) string {
	bc := sBorder
	if focus {
		bc = sBorderFocus
	}
	return boxStyled(w, h, bc, sBoxTitle, parts...)
}

// boxStyled is box with explicit border and title styles.
func boxStyled(w, h int, bc, tc lipgloss.Style, parts ...boxPart) string {
	if w < 6 {
		w = 6
	}
	inner := w - 4
	edge := func(l, r string, p boxPart) string {
		room := w - 2 // between the corners
		right := ""
		if p.right != "" {
			right = " " + truncate(p.right, max(0, room/2)) + " "
		}
		title := ""
		if p.title != "" {
			title = " " + truncate(p.title, max(0, room-lipgloss.Width(right)-4)) + " "
		}
		fill := room - 1 - lipgloss.Width(title) - lipgloss.Width(right) - 1
		if title == "" {
			fill++
		}
		if right == "" {
			fill++
		}
		lead := bc.Render(l + "─")
		if title == "" {
			lead = bc.Render(l)
		}
		tail := bc.Render("─" + r)
		if right == "" {
			tail = bc.Render(r)
		}
		return lead + tc.Render(title) + bc.Render(strings.Repeat("─", max(0, fill))) + right + tail
	}
	side := bc.Render("│")
	row := func(s string) string {
		return side + " " + fit(s, inner) + " " + side
	}
	out := make([]string, 0, h)
	for i, p := range parts {
		if len(out) >= h-1 {
			break
		}
		if i == 0 {
			out = append(out, edge("╭", "╮", p))
		} else {
			out = append(out, edge("├", "┤", p))
		}
		for _, l := range p.lines {
			if len(out) >= h-1 {
				break
			}
			out = append(out, row(l))
		}
	}
	for len(out) < h-1 {
		out = append(out, row(""))
	}
	out = append(out, bc.Render("╰"+strings.Repeat("─", w-2)+"╯"))
	return strings.Join(out, "\n")
}

// fit pads or truncates one line to exactly w columns.
func fit(s string, w int) string {
	if n := lipgloss.Width(s); n <= w {
		return s + strings.Repeat(" ", w-n)
	}
	return truncate(s, w)
}

// truncate shortens s to w columns, ending in "…" when cut.
func truncate(s string, w int) string {
	if lipgloss.Width(s) <= w {
		return s
	}
	if w <= 1 {
		return xansi.Truncate(s, w, "")
	}
	return xansi.Truncate(s, w, "…")
}

// spread puts left and right on one line w columns wide, truncating left
// when they do not both fit.
func spread(left, right string, w int) string {
	rw := lipgloss.Width(right)
	if rw >= w {
		return truncate(right, w)
	}
	left = truncate(left, max(0, w-rw-1))
	gap := w - lipgloss.Width(left) - rw
	return left + strings.Repeat(" ", max(1, gap)) + right
}

// lines splits rendered text into lines, dropping one trailing newline.
func lines(s string) []string {
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}
