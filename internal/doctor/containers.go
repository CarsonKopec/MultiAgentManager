package doctor

import (
	"os"
	"path/filepath"
	"regexp"

	"crew/internal/config"
)

var reGoVersion = regexp.MustCompile(`(?m)^go\s+(\d+\.\d+)`)

// SuggestImage picks a container image with the toolchain the repository at
// root seems to need, and names the file that suggested it. crew never pulls
// images itself; the operator pulls the one they choose.
func SuggestImage(root string) (image, why string) {
	has := func(name string) bool {
		_, err := os.Stat(filepath.Join(root, name))
		return err == nil
	}
	if b, err := os.ReadFile(filepath.Join(root, "go.mod")); err == nil {
		if m := reGoVersion.FindSubmatch(b); m != nil {
			return "golang:" + string(m[1]), "go.mod"
		}
		return "golang:1", "go.mod"
	}
	for _, c := range []struct{ file, image string }{
		{"package.json", "node:22"},
		{"pyproject.toml", "python:3.12"},
		{"requirements.txt", "python:3.12"},
		{"setup.py", "python:3.12"},
		{"Cargo.toml", "rust:1"},
		{"pom.xml", "eclipse-temurin:21"},
		{"build.gradle", "eclipse-temurin:21"},
		{"build.gradle.kts", "eclipse-temurin:21"},
		{"global.json", "mcr.microsoft.com/dotnet/sdk:8.0"},
		{"Gemfile", "ruby:3.3"},
		{"composer.json", "php:8.3-cli"},
	} {
		if has(c.file) {
			return c.image, c.file
		}
	}
	return config.DefaultImage, "no toolchain file found; pick an image with your build tools"
}
