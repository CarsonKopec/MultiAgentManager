package keys

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"
)

// isolate gives the test an in-memory keychain and its own list of names,
// and forgets what earlier tests loaded.
func isolate(t *testing.T) string {
	t.Helper()
	keyring.MockInit()
	p := filepath.Join(t.TempDir(), "keys.json")
	old := indexPath
	indexPath = func() (string, error) { return p, nil }
	t.Cleanup(func() {
		indexPath = old
		envMu.Lock()
		loaded, original = map[string]string{}, map[string]*string{}
		envMu.Unlock()
	})
	t.Setenv(EnvSwitch, "")
	return p
}

func status(t *testing.T, list []Status, name string) Status {
	t.Helper()
	for _, s := range list {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("%s not listed in %+v", name, list)
	return Status{}
}

func TestSaveLoadRemove(t *testing.T) {
	p := isolate(t)
	t.Setenv("CREW_TEST_SAVED_KEY", "from-the-environment")
	warn, err := Save("CREW_TEST_SAVED_KEY", "x")
	if err == nil || !strings.Contains(err.Error(), "CREW_") {
		t.Fatalf("crew's own variables cannot be saved: %v %q", err, warn)
	}

	t.Setenv("XAI_API_KEY", "env-value")
	if warn, err = Save("XAI_API_KEY", "  xai-0123456789abcdef\r\n"); err != nil || warn != "" {
		t.Fatalf("save: %q %v", warn, err)
	}
	// The process uses the saved key at once, trimmed.
	if got := os.Getenv("XAI_API_KEY"); got != "xai-0123456789abcdef" {
		t.Fatalf("env after save = %q", got)
	}
	if !IsSaved("xai_api_key") {
		t.Fatal("IsSaved ignores case")
	}
	// The list of names never holds a value.
	b, _ := os.ReadFile(p)
	if strings.Contains(string(b), "0123456789") || !strings.Contains(string(b), "XAI_API_KEY") {
		t.Fatalf("index: %s", b)
	}
	list, err := List(map[string]string{"JENKINS_API_TOKEN": "mcp_servers.jenkins"})
	if err != nil {
		t.Fatal(err)
	}
	x := status(t, list, "XAI_API_KEY")
	if !x.Saved || x.SavedAt == nil || !x.Env || x.Label == "" {
		t.Fatalf("xai status: %+v", x)
	}
	if j := status(t, list, "JENKINS_API_TOKEN"); j.Saved || j.Team != "mcp_servers.jenkins" {
		t.Fatalf("team key: %+v", j)
	}
	if list[0].Name != "ANTHROPIC_API_KEY" {
		t.Fatalf("known keys come first: %+v", list[0])
	}

	// Removing it brings the environment's own value back.
	if err := Remove("XAI_API_KEY"); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("XAI_API_KEY"); got != "env-value" || IsSaved("XAI_API_KEY") {
		t.Fatalf("env after remove = %q", got)
	}
	if err := Remove("XAI_API_KEY"); err == nil {
		t.Fatal("removing an unsaved key is an error")
	}
	if _, err := keyring.Get(service, "XAI_API_KEY"); err != keyring.ErrNotFound {
		t.Fatalf("keychain entry left: %v", err)
	}
}

func TestLoadReplacesTheEnvironment(t *testing.T) {
	isolate(t)
	if _, err := Save("JENKINS_API_TOKEN", "saved-token-value"); err != nil {
		t.Fatal(err)
	}
	// A new process: nothing loaded yet, and the environment has another value.
	envMu.Lock()
	loaded, original = map[string]string{}, map[string]*string{}
	envMu.Unlock()
	t.Setenv("JENKINS_API_TOKEN", "stale")
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("JENKINS_API_TOKEN"); got != "saved-token-value" {
		t.Fatalf("saved key wins: %q", got)
	}
	if n := Names(); len(n) != 1 || n[0] != "JENKINS_API_TOKEN" {
		t.Fatalf("names: %v", n)
	}
	list, _ := List(nil)
	if s := status(t, list, "JENKINS_API_TOKEN"); !s.Saved || !s.Env {
		t.Fatalf("status: %+v", s)
	}

	// CREW_KEYS=off leaves the environment alone.
	envMu.Lock()
	loaded, original = map[string]string{}, map[string]*string{}
	envMu.Unlock()
	t.Setenv("JENKINS_API_TOKEN", "stale")
	t.Setenv(EnvSwitch, "off")
	if err := Load(); err != nil || os.Getenv("JENKINS_API_TOKEN") != "stale" {
		t.Fatalf("switched off: %v %q", err, os.Getenv("JENKINS_API_TOKEN"))
	}
}

func TestLoadWithNothingSavedSkipsTheKeychain(t *testing.T) {
	isolate(t)
	keyring.MockInitWithError(os.ErrPermission)
	if err := Load(); err != nil {
		t.Fatalf("no saved key, no keychain access: %v", err)
	}
	if _, err := Save("OPENAI_API_KEY", "sk-test-value-123456"); err == nil || !strings.Contains(err.Error(), Keychain()) {
		t.Fatalf("keychain failure is explained: %v", err)
	}
	if list, _ := List(nil); status(t, list, "OPENAI_API_KEY").Saved {
		t.Fatal("a failed save is not listed")
	}
}

func TestCaseVariantReplacesTheSavedName(t *testing.T) {
	isolate(t)
	if _, err := Save("my_service_token", "first-value"); err != nil {
		t.Fatal(err)
	}
	if _, err := Save("MY_SERVICE_TOKEN", "second-value"); err != nil {
		t.Fatal(err)
	}
	ix, _ := readIndex()
	if len(ix.Keys) != 1 {
		t.Fatalf("one entry per name: %v", ix.Keys)
	}
	if v, _ := keyring.Get(service, "MY_SERVICE_TOKEN"); v != "second-value" {
		t.Fatalf("keychain: %q", v)
	}
	if _, err := keyring.Get(service, "my_service_token"); err != keyring.ErrNotFound {
		t.Fatalf("old entry left: %v", err)
	}
}

func TestChecksAndHints(t *testing.T) {
	isolate(t)
	for _, bad := range []string{"", "1ABC", "A-B", "PATH", "path", "GIT_DIR", "XDG_CONFIG_HOME", "LD_PRELOAD"} {
		if CheckName(bad) == nil {
			t.Errorf("CheckName(%q) accepted", bad)
		}
	}
	for _, ok := range []string{"ANTHROPIC_API_KEY", "GITHUB_PERSONAL_ACCESS_TOKEN", "_X", "jenkins_user"} {
		if err := CheckName(ok); err != nil {
			t.Errorf("CheckName(%q): %v", ok, err)
		}
	}
	for _, v := range []string{"", "   ", "two\nlines", strings.Repeat("k", MaxValue+1)} {
		if _, err := Save("SOME_TOKEN", v); err == nil {
			t.Errorf("value %.20q accepted", v)
		}
	}
	if h := Hint("GEMINI_API_KEY", "4/0Aabc"); !strings.Contains(h, "authorization code") {
		t.Errorf("gemini auth code: %q", h)
	}
	if h := Hint("ANTHROPIC_API_KEY", "sk-proj-abc"); !strings.Contains(h, "sk-ant-") {
		t.Errorf("anthropic prefix: %q", h)
	}
	if h := Hint("ANTHROPIC_API_KEY", "sk-ant-api03-abc"); h != "" {
		t.Errorf("good key warned: %q", h)
	}
	if h := Hint("JENKINS_API_TOKEN", "anything"); h != "" {
		t.Errorf("unknown names are not checked: %q", h)
	}
	if got := strings.Join(BackendKeys("antigravity"), ","); got != "GEMINI_API_KEY" {
		t.Errorf("BackendKeys: %s", got)
	}
}

// A server keeps keys in its key file once crew server install made it; the
// keychain is not used.
func TestKeyFileOnAServer(t *testing.T) {
	p := isolate(t)
	keyring.MockInitWithError(os.ErrPermission) // no keychain on this machine
	file, err := UseFile()
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(file) != filepath.Dir(p) || !strings.Contains(Keychain(), "secrets.json") {
		t.Fatalf("file %s, store %q", file, Keychain())
	}
	if _, err := Save("DISCORD_BOT_TOKEN", "tok-123"); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("DISCORD_BOT_TOKEN") != "tok-123" || !IsSaved("DISCORD_BOT_TOKEN") {
		t.Fatal("a saved key is in the environment")
	}
	b, _ := os.ReadFile(file)
	if !strings.Contains(string(b), `"DISCORD_BOT_TOKEN": "tok-123"`) {
		t.Fatalf("key file: %s", b)
	}
	if info, err := os.Stat(file); err != nil || (info.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/') {
		t.Fatalf("key file is readable by others: %v %v", info.Mode(), err)
	}
	// Another process loads it.
	_ = os.Unsetenv("DISCORD_BOT_TOKEN")
	envMu.Lock()
	loaded, original = map[string]string{}, map[string]*string{}
	envMu.Unlock()
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("DISCORD_BOT_TOKEN") != "tok-123" {
		t.Fatal("Load did not read the key file")
	}
	if err := Remove("DISCORD_BOT_TOKEN"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(file); strings.Contains(string(b), "tok-123") {
		t.Fatalf("removed key still in the file: %s", b)
	}
	// CREW_KEYS=keychain goes back to the keychain, which refuses here.
	t.Setenv(EnvSwitch, "keychain")
	if _, err := Save("DISCORD_BOT_TOKEN", "x"); err == nil {
		t.Fatal("the keychain was used")
	}
}
