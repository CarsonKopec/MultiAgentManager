package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"crew/internal/config"
	"crew/internal/doctor"
	"crew/internal/runner"
)

func cmdDoctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	team := fs.String("team", "", "")
	online := fs.Bool("online", false, "")
	asJSON := fs.Bool("json", false, "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	var t *config.Team
	path := *team
	if path == "" {
		if _, err := os.Stat(defaultTeamFile()); err == nil {
			path = defaultTeamFile()
		}
	}
	if path != "" {
		loaded, err := config.Load(path)
		if err != nil {
			if loaded == nil {
				return err
			}
			if !*asJSON {
				fmt.Printf("✗ configuration %s\n%v\n\n", path, err)
			}
			return &exitErr{code: exitUsage}
		}
		t = loaded
	}
	rep := doctor.Run(context.Background(), home(), t, *online)
	if *asJSON {
		printJSON(rep)
	} else {
		if t != nil {
			fmt.Printf("team %s: valid (schema v%d, data_policy %s)\n\n", path, t.SchemaVersion, t.DataPolicy)
		} else {
			fmt.Print("no team file: surveying every backend (use --team to check a configuration)\n\n")
		}
		area := ""
		for _, c := range rep.Checks {
			if c.Area != area {
				area = c.Area
				fmt.Printf("%s\n", strings.ToUpper(area))
			}
			mark := map[string]string{"ok": "✓", "warn": "!", "fail": "✗"}[c.Status]
			fmt.Printf("  %s %-26s %s\n", mark, c.Name, c.Detail)
		}
		if !*online {
			fmt.Println("\nUse --online to run live probes (tool-call probe for Ollama, model listing for xAI, connections to MCP servers).")
		}
	}
	if !rep.OK {
		return &exitErr{code: exitFailure}
	}
	return nil
}

const demoGo = `package main

import "fmt"

// Greeting returns the greeting printed by the status command.
func Greeting(name string) string {
	return "hello, " + name
}

func main() {
	fmt.Println(Greeting("crew"))
}
`

// cmdDemo creates a sample repository and runs the scripted mock team, so
// the whole workflow can be explored without credentials.
func cmdDemo(args []string) error {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	headless := fs.Bool("headless", false, "")
	backend := fs.String("backend", "mock", "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	dir := filepath.Join(home(), "demo", time.Now().Format("20060102-150405"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	git := func(a ...string) error {
		cmd := exec.Command("git", a...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=crew demo", "GIT_AUTHOR_EMAIL=demo@localhost", "GIT_COMMITTER_NAME=crew demo", "GIT_COMMITTER_EMAIL=demo@localhost")
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git %v: %v: %s", a, err, out)
		}
		return nil
	}
	if err := git("init", "-q"); err != nil {
		return err
	}
	_ = os.WriteFile(filepath.Join(dir, "main.go"), []byte(demoGo), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("# demo\n\nA tiny program used by `crew demo`.\n"), 0o644)
	if err := git("add", "."); err != nil {
		return err
	}
	if err := git("commit", "-q", "-m", "initial demo project"); err != nil {
		return err
	}
	var body string
	switch *backend {
	case "mock":
		body = presets["mock"]
	case "claude":
		body = presets["claude"]
	default:
		return usageErr("demo supports --backend mock or claude")
	}
	teamPath := filepath.Join(dir, "team.yaml")
	if err := os.WriteFile(teamPath, []byte(body), 0o644); err != nil {
		return err
	}
	_ = git("add", "team.yaml")
	_ = git("commit", "-q", "-m", "add crew team")
	eprintf("demo repository: %s\n", dir)
	runArgs := []string{"--repo", dir, "--team", teamPath, "--task", "Add a --json flag to the status output so scripts can parse it"}
	if *headless {
		runArgs = append(runArgs, "--headless")
	}
	return cmdRun(runArgs)
}

var _ = runner.Home
