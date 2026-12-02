package tui

import (
	"fmt"
	"io/fs"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"github.com/charmbracelet/bubbles/textarea"
	tea "github.com/charmbracelet/bubbletea"

	"crew/internal/docref"
	"crew/internal/sanitize"
)

const (
	maxListedFiles = 20000
	popupRows      = 8
)

// atComplete offers file names after "@" in a text box, and previews which
// files the text references. Relative paths resolve against baseDir.
type atComplete struct {
	baseDir, repoRoot string

	files  []string
	loaded bool

	active    bool
	query     string
	matches   []string
	sel       int
	dismissed string // query the operator closed with Esc

	previewFor string
	preview    []docref.Preview
}

func newAtComplete(baseDir, repoRoot string) *atComplete {
	return &atComplete{baseDir: baseDir, repoRoot: repoRoot}
}

func (a *atComplete) reset() {
	a.active, a.query, a.matches, a.sel, a.dismissed = false, "", nil, 0, ""
}

// handleKey lets the open popup consume navigation keys. It reports whether
// the key was used.
func (a *atComplete) handleKey(k tea.KeyMsg, ta *textarea.Model) bool {
	if a == nil || !a.active {
		return false
	}
	switch k.String() {
	case "up", "ctrl+p":
		if a.sel > 0 {
			a.sel--
		}
		return true
	case "down", "ctrl+n":
		if a.sel < len(a.matches)-1 {
			a.sel++
		}
		return true
	case "tab", "enter":
		a.accept(ta)
		return true
	case "esc":
		a.active = false
		a.dismissed = a.query
		return true
	}
	return false
}

// refresh recomputes the popup after the text changed.
func (a *atComplete) refresh(ta *textarea.Model) {
	if a == nil {
		return
	}
	q, ok := atQuery(ta)
	if !ok {
		a.active, a.dismissed = false, ""
		return
	}
	if a.dismissed != "" && q == a.dismissed {
		return
	}
	a.dismissed = ""
	if !a.loaded {
		a.files = listFiles(a.baseDir)
		a.loaded = true
	}
	if q != a.query {
		a.sel = 0
	}
	a.query = q
	a.matches = rankFiles(a.files, q, popupRows)
	a.active = len(a.matches) > 0
	if a.sel >= len(a.matches) {
		a.sel = 0
	}
}

// accept replaces the partial path before the cursor with the selection.
func (a *atComplete) accept(ta *textarea.Model) {
	if len(a.matches) == 0 {
		return
	}
	choice := a.matches[a.sel]
	for range []rune(a.query) {
		*ta, _ = ta.Update(tea.KeyMsg{Type: tea.KeyBackspace})
	}
	if strings.ContainsAny(choice, " \t") {
		choice = `"` + choice + `"`
	}
	ta.InsertString(choice + " ")
	a.active = false
	a.query = ""
}

// view renders the popup, or "" when it is closed.
func (a *atComplete) view(w int) string {
	if a == nil || !a.active {
		return ""
	}
	var b strings.Builder
	b.WriteString(sDim.Render(fmt.Sprintf("files matching @%s  (↑/↓ choose · Tab/Enter insert · Esc close)", sanitize.OneLine(a.query, 40))) + "\n")
	for i, f := range a.matches {
		b.WriteString(selLine(sanitize.OneLine(f, w-4), i == a.sel) + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// previewLine lists the files the text references, flagging problems.
func (a *atComplete) previewLine(text string, w int) string {
	if a == nil {
		return ""
	}
	if text != a.previewFor {
		a.previewFor = text
		a.preview = docref.Check(text, a.baseDir, a.repoRoot)
	}
	if len(a.preview) == 0 {
		return sDim.Render("Reference files with @path, e.g. @docs/spec.md; they are attached for every agent to read.")
	}
	var parts []string
	for _, p := range a.preview {
		if p.Problem != "" {
			parts = append(parts, sBad.Render("@"+p.Name+": "+p.Problem))
		} else {
			parts = append(parts, sGood.Render(p.Name)+sDim.Render(" "+docref.Size(int(p.Size))))
		}
	}
	return sanitize.OneLine(sBold.Render("Attached: ")+strings.Join(parts, sDim.Render(" · ")), w)
}

// atQuery returns the partial path after an "@" that ends at the cursor.
func atQuery(ta *textarea.Model) (string, bool) {
	lines := strings.Split(ta.Value(), "\n")
	row := ta.Line()
	if row < 0 || row >= len(lines) {
		return "", false
	}
	li := ta.LineInfo()
	col := li.StartColumn + li.ColumnOffset
	r := []rune(lines[row])
	if col > len(r) {
		col = len(r)
	}
	before := r[:col]
	i := len(before) - 1
	for ; i >= 0; i-- {
		if before[i] == '@' {
			break
		}
		if unicode.IsSpace(before[i]) || before[i] == '"' {
			return "", false
		}
	}
	if i < 0 {
		return "", false
	}
	if i > 0 && !unicode.IsSpace(before[i-1]) && !strings.ContainsRune("([{<", before[i-1]) {
		return "", false
	}
	return string(before[i+1:]), true
}

// listFiles returns files under dir that git does not ignore, relative to
// dir, with forward slashes.
func listFiles(dir string) []string {
	out, err := exec.Command("git", "-C", dir, "-c", "core.quotepath=off", "ls-files", "-co", "--exclude-standard").Output()
	if err == nil {
		var files []string
		for _, l := range strings.Split(string(out), "\n") {
			l = strings.TrimSpace(l)
			if l != "" {
				files = append(files, l)
			}
			if len(files) >= maxListedFiles {
				break
			}
		}
		return files
	}
	var files []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if p != dir && (strings.HasPrefix(name, ".") || name == "node_modules" || name == "vendor") {
				return filepath.SkipDir
			}
			return nil
		}
		if rel, err := filepath.Rel(dir, p); err == nil {
			files = append(files, filepath.ToSlash(rel))
		}
		if len(files) >= maxListedFiles {
			return filepath.SkipAll
		}
		return nil
	})
	return files
}

var docExts = map[string]bool{".md": true, ".markdown": true, ".txt": true, ".rst": true, ".adoc": true, ".org": true}

// rankFiles orders files by how well they match q, preferring documents and
// matches on the file name.
func rankFiles(files []string, q string, n int) []string {
	q = strings.ToLower(strings.ReplaceAll(q, `\`, "/"))
	type cand struct {
		p     string
		score int
	}
	var cs []cand
	for _, f := range files {
		lf := strings.ToLower(f)
		base := path.Base(lf)
		score := 0
		switch {
		case q == "":
		case strings.HasPrefix(lf, q), strings.HasPrefix(base, q):
			score = 300
		case strings.Contains(base, q):
			score = 200
		case strings.Contains(lf, q):
			score = 100
		case subsequence(lf, q):
			score = 10
		default:
			continue
		}
		// Specs and notes are what operators reference most.
		if docExts[path.Ext(lf)] {
			score += 120
		}
		score -= strings.Count(lf, "/")*4 + len(lf)/16
		cs = append(cs, cand{f, score})
	}
	sort.SliceStable(cs, func(i, j int) bool {
		if cs[i].score != cs[j].score {
			return cs[i].score > cs[j].score
		}
		return cs[i].p < cs[j].p
	})
	var out []string
	for i := 0; i < len(cs) && i < n; i++ {
		out = append(out, cs[i].p)
	}
	return out
}

func subsequence(s, q string) bool {
	i := 0
	for _, r := range s {
		if i < len(q) && byte(r) == q[i] {
			i++
		}
	}
	return i == len(q)
}
