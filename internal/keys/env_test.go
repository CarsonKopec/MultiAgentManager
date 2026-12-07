package keys_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"

	"crew/internal/adapter"
	"crew/internal/keys"
	"crew/internal/redact"
)

// A saved key reaches only the backends that ask for it, and is redacted,
// even when its name does not look secret.
func TestSavedKeysStaySecret(t *testing.T) {
	keyring.MockInit()
	t.Cleanup(keys.UseIndex(filepath.Join(t.TempDir(), "keys.json")))
	t.Setenv(keys.EnvSwitch, "")
	t.Setenv("JENKINS_USER", "")
	if _, err := keys.Save("JENKINS_USER", "build-robot-7f3a9c"); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(adapter.FilterEnv(), "JENKINS_USER=build-robot-7f3a9c") {
		t.Error("a backend that did not ask got the saved key")
	}
	if !slices.Contains(adapter.FilterEnv("JENKINS_USER"), "JENKINS_USER=build-robot-7f3a9c") {
		t.Error("a backend that asked did not get the saved key")
	}
	if out := redact.New().String("user build-robot-7f3a9c logged in"); strings.Contains(out, "build-robot") {
		t.Errorf("not redacted: %s", out)
	}
}
