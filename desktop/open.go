package main

import (
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// openWithSystem hands a web link or folder to the system's default handler.
// Callers check what they pass: a file given to it could be run.
func openWithSystem(target string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		if isDir(target) {
			cmd = exec.Command("explorer.exe", target)
		} else {
			cmd = exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", target)
		}
	case "darwin":
		cmd = exec.Command("open", target)
	default:
		cmd = exec.Command("xdg-open", target)
	}
	hideWindow(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// webLink accepts only http and https links with a host.
func webLink(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("not a web link: %.200s", raw)
	}
	return u.String(), nil
}

// revealFile shows a file in the system's file manager without opening it.
func revealFile(path string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("explorer.exe", "/select,"+path)
	case "darwin":
		cmd = exec.Command("open", "-R", path)
	default:
		return openWithSystem(filepath.Dir(path))
	}
	hideWindow(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// editorLink is a vscode:// link that opens a file at a line, used when VS
// Code is installed.
func editorLink(path string, line int) string {
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	u := url.URL{Scheme: "vscode", Host: "file", Path: p}
	if line > 0 {
		return fmt.Sprintf("%s:%d", u.String(), line)
	}
	return u.String()
}

// haveVSCode reports whether the code command is installed.
func haveVSCode() bool {
	_, err := exec.LookPath("code")
	return err == nil
}

var runID = regexp.MustCompile(`^r-[0-9]{8}-[a-z0-9]{1,16}$`)

// openTerminal opens a terminal window running `crew attach <run>` in dir.
func openTerminal(crew, run, dir string) error {
	if !runID.MatchString(run) {
		return fmt.Errorf("not a run id: %.40s", run)
	}
	if !isDir(dir) {
		return fmt.Errorf("%s is not a folder", dir)
	}
	return runInTerminal([]string{crew, "attach", run}, dir)
}

// runInTerminal opens a terminal window running argv in dir.
func runInTerminal(argv []string, dir string) error {
	switch runtime.GOOS {
	case "windows":
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Dir = dir
		newConsole(cmd)
		if err := cmd.Start(); err != nil {
			return err
		}
		go func() { _ = cmd.Wait() }()
		return nil
	case "darwin":
		quoted := make([]string, len(argv))
		for i, a := range argv {
			quoted[i] = shellQuote(a)
		}
		line := "cd " + shellQuote(dir) + " && " + strings.Join(quoted, " ")
		script := fmt.Sprintf("tell application \"Terminal\"\nactivate\ndo script %s\nend tell", appleString(line))
		return exec.Command("osascript", "-e", script).Start()
	default:
		for _, t := range [][]string{
			{"x-terminal-emulator", "-e"},
			{"gnome-terminal", "--"},
			{"konsole", "-e"},
			{"xfce4-terminal", "-x"},
			{"kitty"},
			{"alacritty", "-e"},
			{"wezterm", "start", "--"},
			{"xterm", "-e"},
		} {
			if _, err := exec.LookPath(t[0]); err != nil {
				continue
			}
			args := append(append([]string{}, t[1:]...), argv...)
			cmd := exec.Command(t[0], args...)
			cmd.Dir = dir
			if err := cmd.Start(); err != nil {
				continue
			}
			go func() { _ = cmd.Wait() }()
			return nil
		}
		return errors.New("no terminal program found (tried x-terminal-emulator, gnome-terminal, konsole, xfce4-terminal, kitty, alacritty, wezterm and xterm)")
	}
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func appleString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}
