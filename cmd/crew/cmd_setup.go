// Commands that set crew up: init, doctor and config.

package main

import (
	"context"
	"crew/internal/config"
	"crew/internal/doctor"
	"crew/internal/execm"
	"crew/internal/teambuild"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ---- init ---------------------------------------------------------------

func cmdInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	preset := fs.String("preset", "claude", "")
	file := fs.String("file", "team.yaml", "")
	force := fs.Bool("force", false, "")
	var agents multiFlag
	fs.Var(&agents, "agent", "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	var body string
	if _, built := teambuild.Find(*preset); built {
		spec, err := agentSpec(*preset, agents)
		if err != nil {
			return err
		}
		if _, err := os.Stat(*file); err == nil && !*force {
			return usageErr("%s already exists (use --force to overwrite)", *file)
		}
		out, err := buildTeamFile(context.Background(), spec, false)
		if err != nil {
			if strings.Contains(err.Error(), teambuild.ErrNeedsModel) {
				return fmt.Errorf("%v; name one with --agent KIND=AI/MODEL (crew models lists them)", err)
			}
			return err
		}
		body = string(out)
	} else {
		var ok bool
		body, ok = presets[*preset]
		if !ok {
			var names []string
			for k := range presets {
				names = append(names, k)
			}
			sort.Strings(names)
			return usageErr("unknown preset %q (team builder: %s; ready-made: %s)", *preset, strings.Join(teambuild.IDs(), ", "), strings.Join(names, ", "))
		}
		if len(agents) > 0 {
			return usageErr("--agent works with the team builder's presets (%s), not %s", strings.Join(teambuild.IDs(), ", "), *preset)
		}
		if _, err := os.Stat(*file); err == nil && !*force {
			return usageErr("%s already exists (use --force to overwrite)", *file)
		}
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

// switchToContainers sets a team file's execution to container mode with an
// image, keeping its comments and layout, and says how to get the image.
func switchToContainers(ctx context.Context, path, image string) error {
	if err := execm.ContainerAvailable(ctx); err != nil {
		return fmt.Errorf("%v: start Docker first, then run this again", err)
	}
	why := "--image"
	if image == "" {
		root := filepath.Dir(path)
		if abs, err := filepath.Abs(path); err == nil {
			if r := gitRoot(filepath.Dir(abs)); r != "" {
				root = r
			}
		}
		image, why = doctor.SuggestImage(root)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	out, err := containerTeam(data, path, image)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		return err
	}
	fmt.Printf("%s now runs agent commands in containers (execution.mode: container, image %s from %s).\n", path, image, why)
	fmt.Println("The image must contain your build tools; change execution.image if it does not. Runs already started keep their settings.")
	if !execm.ImagePresent(ctx, image) {
		fmt.Printf("crew never pulls images itself. Pull this one first: docker pull %s\n", image)
	}
	fmt.Println()
	return nil
}

// containerTeam returns a team file's text set to container mode with an
// image, refusing a result that would not validate.
func containerTeam(data []byte, path, image string) ([]byte, error) {
	if strings.TrimSpace(image) == "" {
		return nil, usageErr("--image needs an image name, such as golang:1.24")
	}
	out, err := config.Edit(data, []config.Change{{Path: []string{"execution", "mode"}, Value: "container"}, {Path: []string{"execution", "image"}, Value: image}})
	if err != nil {
		return nil, err
	}
	if _, err := config.Parse(out, path); err != nil {
		return nil, fmt.Errorf("the changed team file would not be valid: %w", err)
	}
	return out, nil
}

func cmdDoctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	team := fs.String("team", "", "")
	online := fs.Bool("online", false, "")
	asJSON := fs.Bool("json", false, "")
	useContainers := fs.Bool("use-containers", false, "")
	image := fs.String("image", "", "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	var t *config.Team
	var pluginProblems error
	path := *team
	if path == "" {
		if _, err := os.Stat(defaultTeamFile()); err == nil {
			path = defaultTeamFile()
		}
	}
	if *useContainers {
		if path == "" {
			return usageErr("--use-containers changes a team file; none found here (pass --team)")
		}
		if err := switchToContainers(context.Background(), path, *image); err != nil {
			return err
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
		// A plugin with a problem shows as a failed check below; the rest
		// of the team is still checked.
		pluginErr := addPlugins(loaded, path)
		if err := addGlobal(loaded); err != nil {
			if !*asJSON {
				fmt.Printf("✗ configuration\n%v\n\n", err)
			}
			return &exitErr{code: exitUsage}
		}
		t = loaded
		pluginProblems = pluginErr
	}
	state, done := doctorState()
	rep := doctor.Run(context.Background(), state, t, *online)
	done()
	checkPlugins(context.Background(), rep, t, path, pluginProblems)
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
