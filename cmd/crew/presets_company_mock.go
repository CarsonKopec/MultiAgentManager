package main

import "strings"

func init() { presets["company-mock"] = companyMock(presets["company"]) }

// companyMock is the company preset on scripted agents, to try the company
// workflow without credentials: the marketing planner writes a launch brief
// and the developer adds release notes. Same agents, jobs and policies.
func companyMock(company string) string {
	s := strings.ReplaceAll(company, "backend: claude-code", "backend: mock")
	s = strings.Replace(s, "  marketing-planner:\n    role: planner\n    backend: mock\n", "  marketing-planner:\n    role: planner\n    backend: mock\n    script: brief\n", 1)
	s = strings.Replace(s, "  developer:\n    backend: mock\n", "  developer:\n    backend: mock\n    script: release\n", 1)
	return "# The company preset on scripted (mock) agents: no credentials needed.\n" + s
}
