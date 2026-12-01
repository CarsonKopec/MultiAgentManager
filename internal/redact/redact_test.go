package redact

import (
	"strings"
	"testing"
)

func TestRedaction(t *testing.T) {
	t.Setenv("CREW_TEST_API_KEY", "supersecretvalue123")
	r := New("explicit-secret-xyz")
	in := strings.Join([]string{
		"env: supersecretvalue123",
		"explicit: explicit-secret-xyz",
		"anthropic: sk-ant-api03-abcdefghijklmnop",
		"github: ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZ012345",
		"aws: AKIAABCDEFGHIJKLMNOP",
		"header: Authorization: Bearer abcdefghijklmnopqrstuvwxyz123456",
		"assign: DB_PASSWORD=hunter2hunter2",
		"-----BEGIN RSA PRIVATE KEY-----\nMIIabc\n-----END RSA PRIVATE KEY-----",
		"ordinary text stays",
	}, "\n")
	out := r.String(in)
	for _, secret := range []string{"supersecretvalue123", "explicit-secret-xyz", "sk-ant-api03", "ghp_ABCD", "AKIAABCD", "abcdefghijklmnopqrstuvwxyz123456", "hunter2hunter2", "MIIabc"} {
		if strings.Contains(out, secret) {
			t.Errorf("secret %q survived:\n%s", secret, out)
		}
	}
	if !strings.Contains(out, "ordinary text stays") || !strings.Contains(out, "DB_PASSWORD=") {
		t.Errorf("non-secret text damaged:\n%s", out)
	}
}

func TestShortValuesIgnored(t *testing.T) {
	r := &Redactor{}
	r.Add("abc")
	if r.String("abc abc") != "abc abc" {
		t.Fatal("short values must not be masked")
	}
}
