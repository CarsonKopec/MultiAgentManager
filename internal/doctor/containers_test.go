package doctor

import (
	"os"
	"path/filepath"
	"testing"

	"crew/internal/config"
)

// The suggested image follows the repository's toolchain file, and falls
// back to the default image when there is none.
func TestSuggestImage(t *testing.T) {
	cases := []struct {
		files map[string]string
		image string
		why   string
	}{
		{map[string]string{"go.mod": "module x\n\ngo 1.24.0\n"}, "golang:1.24", "go.mod"},
		{map[string]string{"go.mod": "module x\n"}, "golang:1", "go.mod"},
		{map[string]string{"package.json": "{}"}, "node:22", "package.json"},
		{map[string]string{"pyproject.toml": ""}, "python:3.12", "pyproject.toml"},
		{map[string]string{"Cargo.toml": "", "package.json": "{}"}, "node:22", "package.json"},
		{map[string]string{"go.mod": "go 1.22\n", "package.json": "{}"}, "golang:1.22", "go.mod"},
		{nil, config.DefaultImage, "no toolchain file found; pick an image with your build tools"},
	}
	for _, c := range cases {
		root := t.TempDir()
		for name, body := range c.files {
			if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		image, why := SuggestImage(root)
		if image != c.image || why != c.why {
			t.Errorf("%v: got %q (%s), want %q (%s)", c.files, image, why, c.image, c.why)
		}
	}
}
