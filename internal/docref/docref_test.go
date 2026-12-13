package docref

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFind(t *testing.T) {
	text := `Build @docs/spec.md, see @"my notes.md" and @README.md. Ask @developer; mail a@b.com; (@x/y.txt) v@1.2 @v1.2`
	var got []string
	for _, r := range Find(text) {
		got = append(got, r.Path)
		if text[r.Start] != '@' {
			t.Errorf("ref %q does not start at @", r.Path)
		}
	}
	want := "docs/spec.md|my notes.md|README.md|developer|x/y.txt|v1.2"
	if strings.Join(got, "|") != want {
		t.Fatalf("got %q, want %q", strings.Join(got, "|"), want)
	}
	explicit := map[string]bool{}
	for _, r := range Find(text) {
		explicit[r.Path] = r.Explicit
	}
	if !explicit["docs/spec.md"] || !explicit["my notes.md"] || explicit["developer"] || explicit["v1.2"] {
		t.Fatalf("explicit flags wrong: %v", explicit)
	}
}

func TestResolve(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "docs"), 0o755)
	os.WriteFile(filepath.Join(root, "docs", "spec.md"), []byte("# Spec\r\nDo the thing.\r\n"), 0o644)
	os.WriteFile(filepath.Join(root, "logo.png"), []byte{0x89, 'P', 'N', 'G', 0, 0, 1}, 0o644)

	docs, err := Resolve("Implement @spec.md for @developer, twice: @./spec.md", filepath.Join(root, "docs"), root)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 1 || docs[0].Name != "docs/spec.md" || docs[0].Content != "# Spec\nDo the thing.\n" {
		t.Fatalf("docs: %+v", docs)
	}
	if _, err := Resolve("see @missing.md", root, root); err == nil || !strings.Contains(err.Error(), "no such file") {
		t.Fatalf("missing explicit reference: %v", err)
	}
	if _, err := Resolve("see @logo.png", root, root); err == nil || !strings.Contains(err.Error(), "not a text file") {
		t.Fatalf("binary file: %v", err)
	}
	if _, err := Resolve("see @docs", root, root); err != nil {
		t.Fatalf("a bare word naming a directory is not a reference: %v", err)
	}
	if _, err := Resolve("see @docs/", root, root); err == nil || !strings.Contains(err.Error(), "directory") {
		t.Fatalf("directory: %v", err)
	}
	outside := filepath.Join(t.TempDir(), "brief.txt")
	os.WriteFile(outside, []byte("outside"), 0o644)
	docs, err = Resolve(`use @"`+outside+`"`, root, root)
	if err != nil || len(docs) != 1 || docs[0].Name != filepath.ToSlash(outside) {
		t.Fatalf("outside file: %+v %v", docs, err)
	}
	if p := Check("@docs/spec.md @nope.md", root, root); len(p) != 2 || p[0].Problem != "" || p[1].Problem != "not found" {
		t.Fatalf("check: %+v", p)
	}
}
