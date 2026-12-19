package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
	"unicode"

	"crew/internal/config"
	"crew/internal/execm"
	"crew/internal/redact"
)

// Health is the result of a plugin's doctor command.
type Health struct {
	Plugin string `json:"plugin"`
	// Status is ok, fail, or none when the plugin has no doctor command.
	Status  string `json:"status"`
	Summary string `json:"summary"`
	// Problems are the ones the command reported (its JSON's problems).
	Problems []string `json:"problems,omitempty"`
	// Command is the command line, with secrets as ${NAME} references.
	Command  string `json:"command,omitempty"`
	ExitCode int    `json:"exit_code"`
	// Output is what the command printed, with secrets masked.
	Output string `json:"output,omitempty"`
	// Report is the JSON object the command printed, if it printed one.
	Report  json.RawMessage `json:"report,omitempty"`
	Seconds float64         `json:"seconds"`
}

// maxDoctorOutput bounds what is kept of the command's output.
const maxDoctorOutput = 16 << 10

// RunDoctor runs the plugin's doctor command with a team's settings. The
// command passes when it exits with 0 and, if it prints a JSON object with
// an "ok" field, that field is true; the object's "problems" (a list of
// strings) are shown as the reasons. Like the plugin's servers, the command
// runs in the plugin folder and does not inherit secret-looking variables
// from crew's environment; its env passes the ones it needs.
func (m *Manifest) RunDoctor(ctx context.Context, vals Values) *Health {
	h := &Health{Plugin: m.ID}
	d := m.Doctor
	if d == nil {
		h.Status, h.Summary = "none", "the plugin has no doctor command"
		return h
	}
	red := redact.New()
	var missing []string
	expand := func(v string) string {
		v = m.Substitute(v, vals)
		for _, ref := range config.EnvRefsIn(v) {
			if redact.IsSecretName(ref) {
				red.Add(os.Getenv(ref))
			}
		}
		out, miss := config.ExpandEnv(v)
		missing = append(missing, miss...)
		return out
	}
	command := expand(d.Command)
	args := make([]string, len(d.Args))
	shown := []string{m.Substitute(d.Command, vals)}
	for i, a := range d.Args {
		args[i] = expand(a)
		shown = append(shown, m.Substitute(a, vals))
	}
	h.Command = strings.Join(shown, " ")
	var env []string
	for _, kv := range os.Environ() {
		if k, _, ok := strings.Cut(kv, "="); ok && k != "" && !redact.IsSecretName(k) {
			env = append(env, kv)
		}
	}
	for _, k := range sortedKeys(d.Env) {
		v := expand(d.Env[k])
		if redact.IsSecretName(k) {
			red.Add(v)
		}
		env = append(env, k+"="+v)
	}
	if len(missing) > 0 {
		h.Status = "fail"
		h.Summary = fmt.Sprintf("set %s in the environment that starts crew (crew keys set NAME saves it)", strings.Join(dedupe(missing), ", "))
		return h
	}
	if command == "crew" {
		if self, err := os.Executable(); err == nil {
			command = self
		}
	}
	if _, err := exec.LookPath(command); err != nil {
		h.Status = "fail"
		h.Summary = fmt.Sprintf("%s was not found: install it, or set the plugin's command setting to its full path", command)
		if !strings.ContainsAny(command, `/\`) {
			h.Summary = fmt.Sprintf("%s is not on PATH: install it, or set the plugin's command setting to its full path", command)
		}
		return h
	}
	timeout := time.Duration(d.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = DefaultDoctorTimeout * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, command, args...)
	cmd.Dir = m.Dir
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &limited{b: &stdout}, &limited{b: &stderr}
	execm.Background(cmd)
	start := time.Now()
	err := cmd.Run()
	h.Seconds = time.Since(start).Seconds()
	out := strings.TrimSpace(red.String(stdout.String()))
	errText := strings.TrimSpace(red.String(stderr.String()))
	h.Output = strings.TrimSpace(out + "\n" + errText)
	var exitErr *exec.ExitError
	switch {
	case cctx.Err() == context.DeadlineExceeded:
		h.Status, h.ExitCode = "fail", -1
		h.Summary = fmt.Sprintf("did not finish within %s", timeout)
		return h
	case errors.As(err, &exitErr):
		h.ExitCode = exitErr.ExitCode()
	case err != nil:
		h.Status, h.ExitCode = "fail", -1
		h.Summary = red.String(err.Error())
		return h
	}
	ok := h.ExitCode == 0
	if strings.HasPrefix(out, "{") && json.Valid([]byte(out)) {
		h.Report = json.RawMessage(out)
		var rep struct {
			OK       *bool    `json:"ok"`
			Problems []string `json:"problems"`
		}
		if json.Unmarshal([]byte(out), &rep) == nil {
			if rep.OK != nil {
				ok = ok && *rep.OK
			}
			h.Problems = rep.Problems
		}
	}
	switch {
	case ok:
		h.Status, h.Summary = "ok", "healthy"
		if h.Report == nil && out != "" {
			h.Summary = lastLine(out)
		}
	case len(h.Problems) > 0:
		h.Status, h.Summary = "fail", strings.Join(h.Problems, "; ")
	default:
		h.Status = "fail"
		h.Summary = fmt.Sprintf("exited with code %d", h.ExitCode)
		if l := lastLine(firstNonEmpty(errText, out)); l != "" && h.Report == nil {
			h.Summary += ": " + l
		}
	}
	return h
}

// limited keeps the first maxDoctorOutput bytes written to it.
type limited struct{ b *bytes.Buffer }

func (l *limited) Write(p []byte) (int, error) {
	if room := maxDoctorOutput - l.b.Len(); room > 0 {
		l.b.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// lastLine is the last line of s that says something: frames that some
// command-line libraries draw around errors are left out.
func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(strings.Trim(lines[i], "│┃┌┐└┘─━╭╮╰╯|+- \t\r"))
		if strings.IndexFunc(l, unicode.IsLetter) < 0 {
			continue
		}
		if len(l) > 300 {
			l = l[:300] + "…"
		}
		return l
	}
	return ""
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if strings.TrimSpace(x) != "" {
			return x
		}
	}
	return ""
}

func dedupe(xs []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}
