// Package docref finds @path file references in operator text (for example
// "Build this from @docs/spec.md") and reads the referenced files so they can
// be attached to a run, task or message as documents.
//
// Documents are snapshots: the content is captured when the operator sends
// the text, so agents see exactly what the operator referenced even when the
// file is untracked, modified, or outside the run's worktree.
package docref

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits on what can be attached in one request.
const (
	MaxFileBytes  = 512 << 10
	MaxTotalBytes = 2 << 20
	MaxFiles      = 20
)

// Doc is one referenced document.
type Doc struct {
	// Name is the path relative to the repository root (slash-separated), or
	// the absolute path for files outside the repository.
	Name string `json:"name"`
	// Ref is the reference as written after @.
	Ref     string `json:"ref,omitempty"`
	Content string `json:"content"`
}

// Ref is one @reference found in text.
type Ref struct {
	Path       string // the path as written, without @ and quotes
	Start, End int    // byte offsets of the whole token in the text
	// Explicit references (quoted, or containing a path separator or a file
	// extension) must resolve to a file. Others, such as "@developer", are
	// attached only if such a file exists.
	Explicit bool
}

// Find returns the @references in text. An @ starts a reference only at the
// start of the text or after whitespace or an opening bracket, so e-mail
// addresses are not references. Use @"path with spaces.md" for paths with
// spaces.
func Find(text string) []Ref {
	var out []Ref
	for i := 0; i < len(text); i++ {
		if text[i] != '@' {
			continue
		}
		if i > 0 {
			prev, _ := utf8.DecodeLastRuneInString(text[:i])
			if !unicode.IsSpace(prev) && !strings.ContainsRune("([{<", prev) {
				continue
			}
		}
		start := i
		j := i + 1
		if j < len(text) && text[j] == '"' {
			end := strings.IndexByte(text[j+1:], '"')
			if end < 0 {
				continue
			}
			p := text[j+1 : j+1+end]
			i = j + 1 + end
			if strings.TrimSpace(p) != "" {
				out = append(out, Ref{Path: p, Start: start, End: i + 1, Explicit: true})
			}
			continue
		}
		for j < len(text) {
			r, size := utf8.DecodeRuneInString(text[j:])
			if unicode.IsSpace(r) || strings.ContainsRune("\"'<>|,;()[]{}`", r) {
				break
			}
			j += size
		}
		p := strings.TrimRight(text[i+1:j], ".:!?")
		i = j - 1
		if p == "" || p == "@" {
			continue
		}
		out = append(out, Ref{Path: p, Start: start, End: start + 1 + len(p), Explicit: pathLike(p)})
	}
	return out
}

// pathLike reports whether a token clearly names a file: it has a path
// separator or an extension containing a letter (".md", not ".2").
func pathLike(p string) bool {
	if strings.ContainsAny(p, `/\`) || strings.HasPrefix(p, "~") {
		return true
	}
	ext := filepath.Ext(p)
	if len(ext) < 2 || len(ext) > 10 || ext == p {
		return false
	}
	return strings.IndexFunc(ext[1:], unicode.IsLetter) >= 0
}

// Resolve reads every file referenced in text. Relative paths resolve against
// baseDir; names are made relative to repoRoot when the file is inside it.
func Resolve(text, baseDir, repoRoot string) ([]Doc, error) {
	var docs []Doc
	seen := map[string]bool{}
	total := 0
	for _, r := range Find(text) {
		abs := absPath(r.Path, baseDir)
		info, err := os.Stat(abs)
		if err != nil {
			if !r.Explicit {
				continue
			}
			return nil, fmt.Errorf("@%s: no such file (paths are relative to %s)", r.Path, baseDir)
		}
		if info.IsDir() {
			if !r.Explicit {
				continue
			}
			return nil, fmt.Errorf("@%s is a directory; reference individual files", r.Path)
		}
		name := Name(abs, repoRoot)
		if seen[name] {
			continue
		}
		seen[name] = true
		if len(docs) >= MaxFiles {
			return nil, fmt.Errorf("too many referenced files (limit %d)", MaxFiles)
		}
		if info.Size() > MaxFileBytes {
			return nil, fmt.Errorf("@%s is %s; the limit is %s per file", r.Path, Size(int(info.Size())), Size(MaxFileBytes))
		}
		b, err := os.ReadFile(abs)
		if err != nil {
			return nil, fmt.Errorf("@%s: %v", r.Path, err)
		}
		if !isText(b) {
			return nil, fmt.Errorf("@%s is not a text file", r.Path)
		}
		total += len(b)
		if total > MaxTotalBytes {
			return nil, fmt.Errorf("referenced files exceed %s in total", Size(MaxTotalBytes))
		}
		docs = append(docs, Doc{Name: name, Ref: r.Path, Content: strings.ReplaceAll(string(b), "\r\n", "\n")})
	}
	return docs, nil
}

// Preview describes the references in text without reading the files, for a
// live display while the operator types. Problems are reported per reference.
type Preview struct {
	Name    string
	Size    int64
	Problem string
}

// Check stats every reference in text.
func Check(text, baseDir, repoRoot string) []Preview {
	var out []Preview
	seen := map[string]bool{}
	for _, r := range Find(text) {
		abs := absPath(r.Path, baseDir)
		info, err := os.Stat(abs)
		switch {
		case err != nil:
			if r.Explicit {
				out = append(out, Preview{Name: r.Path, Problem: "not found"})
			}
			continue
		case info.IsDir():
			if r.Explicit {
				out = append(out, Preview{Name: r.Path, Problem: "is a directory"})
			}
			continue
		}
		name := Name(abs, repoRoot)
		if seen[name] {
			continue
		}
		seen[name] = true
		p := Preview{Name: name, Size: info.Size()}
		if info.Size() > MaxFileBytes {
			p.Problem = "larger than " + Size(MaxFileBytes)
		}
		out = append(out, p)
	}
	return out
}

func absPath(p, baseDir string) string {
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, p[2:])
		}
	}
	p = filepath.FromSlash(p)
	if !filepath.IsAbs(p) {
		p = filepath.Join(baseDir, p)
	}
	return filepath.Clean(p)
}

// Name returns the display name for a file: relative to the repository root
// when inside it, otherwise the absolute path.
func Name(abs, repoRoot string) string {
	if repoRoot != "" {
		if rel, err := filepath.Rel(repoRoot, abs); err == nil && rel != "." && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel) {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(abs)
}

func isText(b []byte) bool {
	head := b
	if len(head) > 8192 {
		head = head[:8192]
	}
	return !bytes.ContainsRune(head, 0) && utf8.Valid(b)
}

// Size formats a byte count for people.
func Size(n int) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
}
