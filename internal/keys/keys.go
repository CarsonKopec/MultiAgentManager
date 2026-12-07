// Package keys keeps the API keys and other secrets the operator saves
// through crew (the desktop app's Setup page, or crew keys) in the system
// keychain: Credential Manager on Windows, the login keychain on macOS and
// the Secret Service (GNOME Keyring, KWallet) on Linux.
//
// Load puts the saved keys in crew's environment, so backends, MCP servers
// and publishing read them like any other environment variable. A saved key
// takes the place of the variable's value from the environment: the operator
// saved it in crew on purpose. Backends still receive only the variables
// they ask for (adapter.FilterEnv).
//
// Values never leave this package except into the process environment:
// nothing here returns, prints or logs one. A list of the saved names (not
// values) is kept beside the app's settings, because keychains cannot list
// one program's entries everywhere.
package keys

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zalando/go-keyring"
)

// service names crew's entries in the keychain.
const service = "crew"

// MaxValue is the longest value every platform's keychain accepts.
const MaxValue = 2500

// EnvSwitch set to "off" stops crew from reading saved keys (tests use it).
const EnvSwitch = "CREW_KEYS"

// Info describes a key crew knows by name.
type Info struct {
	Name   string
	Label  string
	UsedBy string
	Help   string   // where to create one
	Prefix []string // how its values start
	// Backends are the team backends that read it.
	Backends []string
}

// Known are the keys the backends read, in the order the app lists them.
var Known = []Info{
	{Name: "ANTHROPIC_API_KEY", Label: "Anthropic API key", UsedBy: "Claude Code agents (optional when you are signed in to Claude Code)",
		Help: "https://console.anthropic.com/settings/keys", Prefix: []string{"sk-ant-"}, Backends: []string{"claude-code"}},
	{Name: "OPENAI_API_KEY", Label: "OpenAI API key", UsedBy: "Codex agents (optional when you are signed in with codex login)",
		Help: "https://platform.openai.com/api-keys", Prefix: []string{"sk-"}, Backends: []string{"codex"}},
	{Name: "GEMINI_API_KEY", Label: "Gemini API key", UsedBy: "Gemini CLI and Antigravity agents (optional with Google sign-in)",
		Help: "https://aistudio.google.com/apikey", Prefix: []string{"AIza"}, Backends: []string{"gemini", "antigravity"}},
	{Name: "XAI_API_KEY", Label: "xAI API key", UsedBy: "Grok agents",
		Help: "https://console.x.ai", Prefix: []string{"xai-"}, Backends: []string{"grok"}},
}

// Status is what crew knows about one key: never its value.
type Status struct {
	Name    string     `json:"name"`
	Label   string     `json:"label,omitempty"`
	UsedBy  string     `json:"used_by,omitempty"`
	Help    string     `json:"help,omitempty"`
	Saved   bool       `json:"saved"`
	SavedAt *time.Time `json:"saved_at,omitempty"`
	// Env: the environment crew started in sets it too. A saved key is used
	// in its place.
	Env bool `json:"env"`
	// Team says why the team asks for it ("" when it does not).
	Team string `json:"team,omitempty"`
	// EnvOnly: crew cannot save this name (a CREW_ or system variable); it
	// must come from the environment.
	EnvOnly bool `json:"env_only,omitempty"`
}

// Keychain names the system keychain on this platform, for messages.
func Keychain() string {
	switch runtime.GOOS {
	case "windows":
		return "Windows Credential Manager"
	case "darwin":
		return "macOS Keychain"
	default:
		return "Secret Service keyring"
	}
}

// ---- the saved names ------------------------------------------------------

type index struct {
	Keys map[string]time.Time `json:"keys"` // saved names, and when
}

// indexPath is where the saved names are kept; tests replace it.
var indexPath = func() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "crew", "keys.json"), nil
}

var fileMu sync.Mutex

// UseIndex keeps the list of saved names at path until restore is called,
// and forgets which keys this process loaded. Tests use it with
// keyring.MockInit, so they never touch the operator's keys.
func UseIndex(path string) (restore func()) {
	fileMu.Lock()
	old := indexPath
	indexPath = func() (string, error) { return path, nil }
	fileMu.Unlock()
	forget := func() {
		envMu.Lock()
		loaded, original = map[string]string{}, map[string]*string{}
		envMu.Unlock()
	}
	forget()
	return func() {
		fileMu.Lock()
		indexPath = old
		fileMu.Unlock()
		forget()
	}
}

func readIndex() (index, error) {
	ix := index{Keys: map[string]time.Time{}}
	p, err := indexPath()
	if err != nil {
		return ix, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return ix, nil
	}
	if err != nil {
		return ix, err
	}
	if err := json.Unmarshal(b, &ix); err != nil {
		return index{Keys: map[string]time.Time{}}, fmt.Errorf("the list of saved keys (%s) is damaged: %w", p, err)
	}
	if ix.Keys == nil {
		ix.Keys = map[string]time.Time{}
	}
	return ix, nil
}

func writeIndex(ix index) error {
	p, err := indexPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(ix, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// ---- this process's environment -------------------------------------------

var (
	envMu sync.Mutex
	// loaded holds the names whose value came from the keychain, upper-cased.
	loaded = map[string]string{}
	// original holds the environment's own value of a name Load replaced
	// (nil when it had none), to put back when the key is removed.
	original = map[string]*string{}
)

func disabled() bool { return strings.EqualFold(os.Getenv(EnvSwitch), "off") }

func setEnv(name, value string) {
	envMu.Lock()
	defer envMu.Unlock()
	if _, done := original[name]; !done {
		if old, ok := os.LookupEnv(name); ok {
			original[name] = &old
		} else {
			original[name] = nil
		}
	}
	_ = os.Setenv(name, value)
	loaded[strings.ToUpper(name)] = name
}

func restoreEnv(name string) {
	envMu.Lock()
	defer envMu.Unlock()
	if _, ok := loaded[strings.ToUpper(name)]; !ok {
		return
	}
	if o := original[name]; o != nil {
		_ = os.Setenv(name, *o)
	} else {
		_ = os.Unsetenv(name)
	}
	delete(loaded, strings.ToUpper(name))
	delete(original, name)
}

// envHas reports whether the environment crew started in sets name.
func envHas(name string) bool {
	envMu.Lock()
	defer envMu.Unlock()
	if _, ok := loaded[strings.ToUpper(name)]; ok {
		return original[name] != nil && *original[name] != ""
	}
	return os.Getenv(name) != ""
}

// IsSaved reports whether name's value in this process came from a saved key.
// The comparison ignores case, as Windows does.
func IsSaved(name string) bool {
	envMu.Lock()
	defer envMu.Unlock()
	_, ok := loaded[strings.ToUpper(name)]
	return ok
}

// Names lists the variables whose values came from saved keys.
func Names() []string {
	envMu.Lock()
	defer envMu.Unlock()
	out := make([]string, 0, len(loaded))
	for _, n := range loaded {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Load puts the saved keys in the environment. With no saved key it does not
// touch the keychain. A key it cannot read is skipped and named in the error;
// the others still load.
func Load() error {
	if disabled() {
		return nil
	}
	fileMu.Lock()
	ix, err := readIndex()
	fileMu.Unlock()
	if err != nil || len(ix.Keys) == 0 {
		return err
	}
	var failed []string
	var cause error
	for _, name := range sortedNames(ix) {
		v, err := keyring.Get(service, name)
		switch {
		case errors.Is(err, keyring.ErrNotFound):
			// Removed from the keychain outside crew: not saved any more.
		case err != nil:
			failed, cause = append(failed, name), err
		default:
			setEnv(name, v)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("could not read the saved key%s %s from the %s: %w", plural(len(failed)), strings.Join(failed, ", "), Keychain(), keychainErr(cause))
	}
	return nil
}

// ---- saving and removing --------------------------------------------------

var nameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// reserved are variables crew and the system depend on; a saved key must not
// replace them.
var reserved = map[string]bool{
	"PATH": true, "PATHEXT": true, "HOME": true, "USERPROFILE": true, "SYSTEMROOT": true, "SYSTEMDRIVE": true, "WINDIR": true,
	"COMSPEC": true, "SHELL": true, "TMP": true, "TEMP": true, "TMPDIR": true, "APPDATA": true, "LOCALAPPDATA": true,
	"PROGRAMDATA": true, "PROGRAMFILES": true, "USER": true, "USERNAME": true, "LOGNAME": true, "LANG": true, "TERM": true, "PWD": true,
}

var reservedPrefix = []string{"CREW_", "GIT_", "LD_", "DYLD_", "XDG_"}

// CheckName says why name cannot hold a saved key, or returns nil.
func CheckName(name string) error {
	if !nameRe.MatchString(name) {
		return fmt.Errorf("%q is not an environment variable name: use letters, digits and _, starting with a letter or _", name)
	}
	u := strings.ToUpper(name)
	if reserved[u] {
		return fmt.Errorf("%s is a system variable, not a key", name)
	}
	for _, p := range reservedPrefix {
		if strings.HasPrefix(u, p) {
			return fmt.Errorf("variables starting with %s configure crew, git or the system; they cannot be saved as keys", p)
		}
	}
	return nil
}

func checkValue(v string) error {
	if v == "" {
		return errors.New("the key is empty")
	}
	if len(v) > MaxValue {
		return fmt.Errorf("the key is longer than the %d bytes the system keychain holds", MaxValue)
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			return errors.New("the key contains a line break or another control character; paste only the key")
		}
	}
	return nil
}

// Save stores value as name's key in the keychain, and from now on this
// process (and the runners it starts) uses it. Surrounding spaces and line
// breaks are dropped. The string returned, when not empty, warns that the
// value does not look like the key the name is for; it is saved anyway.
func Save(name, value string) (string, error) {
	if err := CheckName(name); err != nil {
		return "", err
	}
	value = strings.TrimSpace(value)
	if err := checkValue(value); err != nil {
		return "", err
	}
	fileMu.Lock()
	defer fileMu.Unlock()
	ix, err := readIndex()
	if err != nil {
		return "", err
	}
	// A name saved earlier in other letter case is replaced, not doubled.
	for old := range ix.Keys {
		if old != name && strings.EqualFold(old, name) {
			if err := keyring.Delete(service, old); err != nil && !errors.Is(err, keyring.ErrNotFound) {
				return "", keychainErr(err)
			}
			delete(ix.Keys, old)
			restoreEnv(old)
		}
	}
	if err := keyring.Set(service, name, value); err != nil {
		return "", keychainErr(err)
	}
	ix.Keys[name] = time.Now().UTC().Truncate(time.Second)
	if err := writeIndex(ix); err != nil {
		return "", fmt.Errorf("saved the key in the %s but could not record its name: %w", Keychain(), err)
	}
	if !disabled() {
		setEnv(name, value)
	}
	return Hint(name, value), nil
}

// Remove deletes name's saved key. The environment's own value, if it had
// one, applies again in this process.
func Remove(name string) error {
	if !nameRe.MatchString(name) {
		return fmt.Errorf("%q is not an environment variable name", name)
	}
	fileMu.Lock()
	defer fileMu.Unlock()
	ix, err := readIndex()
	if err != nil {
		return err
	}
	found := false
	for saved := range ix.Keys {
		if strings.EqualFold(saved, name) {
			found = true
			if err := keyring.Delete(service, saved); err != nil && !errors.Is(err, keyring.ErrNotFound) {
				return keychainErr(err)
			}
			delete(ix.Keys, saved)
			restoreEnv(saved)
		}
	}
	if !found {
		return fmt.Errorf("no key is saved for %s", name)
	}
	return writeIndex(ix)
}

// List describes the known keys, the ones the team asks for (team: name →
// why) and every other saved key, in that order. It reads no values.
func List(team map[string]string) ([]Status, error) {
	fileMu.Lock()
	ix, err := readIndex()
	fileMu.Unlock()
	var out []Status
	seen := map[string]bool{}
	add := func(s Status) {
		u := strings.ToUpper(s.Name)
		if seen[u] {
			return
		}
		seen[u] = true
		for saved, at := range ix.Keys {
			if strings.EqualFold(saved, s.Name) {
				at := at
				s.Name, s.Saved, s.SavedAt = saved, true, &at
			}
		}
		s.Env = envHas(s.Name)
		s.EnvOnly = CheckName(s.Name) != nil
		for n, why := range team {
			if strings.EqualFold(n, s.Name) {
				s.Team = why
			}
		}
		out = append(out, s)
	}
	for _, k := range Known {
		add(Status{Name: k.Name, Label: k.Label, UsedBy: k.UsedBy, Help: k.Help})
	}
	teamNames := make([]string, 0, len(team))
	for n := range team {
		teamNames = append(teamNames, n)
	}
	sort.Strings(teamNames)
	for _, n := range teamNames {
		add(Status{Name: n})
	}
	for _, n := range sortedNames(ix) {
		add(Status{Name: n})
	}
	return out, err
}

// Hint warns when value does not look like the key name is for.
func Hint(name, value string) string {
	u := strings.ToUpper(name)
	if (u == "GEMINI_API_KEY" || u == "GOOGLE_API_KEY") && strings.HasPrefix(value, "4/") {
		return "This looks like a Google sign-in authorization code, not an API key. Gemini API keys start with AIza; create one at https://aistudio.google.com/apikey."
	}
	for _, k := range Known {
		if k.Name != u || len(k.Prefix) == 0 {
			continue
		}
		for _, p := range k.Prefix {
			if strings.HasPrefix(value, p) {
				return ""
			}
		}
		return fmt.Sprintf("%s values start with %s; check that you pasted the whole key.", k.Label, strings.Join(k.Prefix, " or "))
	}
	return ""
}

// BackendKeys returns the known keys a backend reads.
func BackendKeys(backend string) []string {
	var out []string
	for _, k := range Known {
		for _, b := range k.Backends {
			if b == backend {
				out = append(out, k.Name)
			}
		}
	}
	return out
}

// keychainErr explains a keychain failure without the value involved.
func keychainErr(err error) error {
	if errors.Is(err, keyring.ErrSetDataTooBig) {
		return fmt.Errorf("the key is too long for the %s", Keychain())
	}
	if runtime.GOOS != "windows" && runtime.GOOS != "darwin" {
		return fmt.Errorf("the %s is not available (%v); start GNOME Keyring or KWallet, or set the variable in your environment instead", Keychain(), err)
	}
	return fmt.Errorf("the %s refused: %v", Keychain(), err)
}

func sortedNames(ix index) []string {
	out := make([]string, 0, len(ix.Keys))
	for n := range ix.Keys {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
