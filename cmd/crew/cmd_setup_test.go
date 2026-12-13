package main

import (
	"strings"
	"testing"
)

// Switching to containers changes only the execution settings, keeps the
// file's comments, and adds the execution block when the file has none.
func TestContainerTeam(t *testing.T) {
	agents := "agents:\n  planner: { backend: mock, permissions: plan }\n  developer: { backend: mock, permissions: develop }\n  reviewer: { backend: mock, permissions: review }\n"
	in := "schema_version: 1\n# my team\n" + agents + "execution:\n  mode: local # host shell\n"
	out, err := containerTeam([]byte(in), "team.yaml", "golang:1.24")
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{"# my team", "mode: container", "image: golang:1.24", "backend: mock, permissions: develop"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	if strings.Contains(s, "mode: local") {
		t.Errorf("still local:\n%s", s)
	}
	out, err = containerTeam([]byte("schema_version: 1\n"+agents), "team.yaml", "node:22")
	if err != nil {
		t.Fatal(err)
	}
	if s := string(out); !strings.Contains(s, "mode: container") || !strings.Contains(s, "image: node:22") {
		t.Errorf("no execution block added:\n%s", s)
	}
	if _, err := containerTeam([]byte("schema_version: 1\n"+agents), "team.yaml", ""); err == nil {
		t.Error("an empty image was accepted")
	}
}
