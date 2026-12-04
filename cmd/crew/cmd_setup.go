// Commands that set crew up: init, doctor and config.

package main

import (
	"context"
	"crew/internal/config"
	"crew/internal/doctor"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
)

// ---- init ---------------------------------------------------------------

func cmdInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	preset := fs.String("preset", "claude", "")
	file := fs.String("file", "team.yaml", "")
	force := fs.Bool("force", false, "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	body, ok := presets[*preset]
	if !ok {
		var names []string
		for k := range presets {
			names = append(names, k)
		}
		sort.Strings(names)
		return usageErr("unknown preset %q (%s)", *preset, strings.Join(names, ", "))
	}
	if _, err := os.Stat(*file); err == nil && !*force {
		return usageErr("%s already exists (use --force to overwrite)", *file)
	}
	if err := os.WriteFile(*file, []byte(body), 0o644); err != nil {
		return err
	}
	fmt.Printf("wrote %s (preset %s)\n", *file, *preset)
	if _, err := config.Parse([]byte(body), *file); err != nil {
		fmt.Printf("\nEdit it before running:\n%v\n", err)
	}
	fmt.Println("next: crew doctor --team " + *file)
	return nil
}

func cmdConfig(args []string) error {
	fs := flag.NewFlagSet("config", flag.ContinueOnError)
	team := fs.String("team", "", "")
	asJSON := fs.Bool("json", false, "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	t, err := loadTeam(*team, nil)
	if err != nil {
		return err
	}
	if *asJSON {
		printJSON(t)
		return nil
	}
	fmt.Print(t.Effective())
	return nil
}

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
	state, done := doctorState()
	rep := doctor.Run(context.Background(), state, t, *online)
	done()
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
