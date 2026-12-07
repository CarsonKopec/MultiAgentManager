// Package redact removes known secrets from text before it is persisted,
// displayed, or exported.
package redact

import (
	"os"

	"crew/internal/keys"
	"regexp"
	"sort"
	"strings"
	"sync"
)

const Mask = "[REDACTED]"

var secretEnvName = regexp.MustCompile(`(?i)(KEY|TOKEN|SECRET|PASSWORD|PASSWD|CREDENTIAL|AUTH)`)

// Values that look like secrets even when we were not told about them.
var patterns = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`),
	regexp.MustCompile(`sk-ant-[A-Za-z0-9_\-]{10,}`),
	regexp.MustCompile(`sk-(?:proj-)?[A-Za-z0-9_\-]{16,}`),
	regexp.MustCompile(`xai-[A-Za-z0-9]{16,}`),
	regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{20,}`),
	regexp.MustCompile(`github_pat_[A-Za-z0-9_]{20,}`),
	regexp.MustCompile(`glpat-[A-Za-z0-9_\-]{20,}`),
	regexp.MustCompile(`AKIA[0-9A-Z]{16}`),
	regexp.MustCompile(`AIza[0-9A-Za-z_\-]{30,}`),
	regexp.MustCompile(`xox[baprs]-[A-Za-z0-9\-]{10,}`),
	regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/\-]{16,}=*`),
}

// keyValue matches assignments such as `password=hunter22` and keeps the key.
var keyValue = regexp.MustCompile(`(?i)\b([A-Z0-9_]*(?:password|passwd|secret|api[_-]?key|access[_-]?token|auth[_-]?token|token))(\s*[:=]\s*["']?)([^\s"',;]{8,})`)

// Redactor masks configured secret values and well-known secret formats.
type Redactor struct {
	mu      sync.RWMutex
	secrets []string
}

// New returns a redactor seeded with secret-looking environment variables and
// any explicit values.
func New(explicit ...string) *Redactor {
	r := &Redactor{}
	for _, kv := range os.Environ() {
		i := strings.IndexByte(kv, '=')
		if i <= 0 {
			continue
		}
		if secretEnvName.MatchString(kv[:i]) {
			r.Add(kv[i+1:])
		}
	}
	// Keys saved in crew are secret whatever their names.
	for _, name := range keys.Names() {
		r.Add(os.Getenv(name))
	}
	for _, s := range explicit {
		r.Add(s)
	}
	return r
}

// Add registers a secret value. Short values are ignored to avoid masking
// ordinary words.
func (r *Redactor) Add(secret string) {
	secret = strings.TrimSpace(secret)
	if len(secret) < 8 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.secrets {
		if s == secret {
			return
		}
	}
	r.secrets = append(r.secrets, secret)
	// Longest first so overlapping secrets are fully masked.
	sort.Slice(r.secrets, func(i, j int) bool { return len(r.secrets[i]) > len(r.secrets[j]) })
}

// AddEnv registers the value of the named environment variable, if set.
func (r *Redactor) AddEnv(name string) {
	if v := os.Getenv(name); v != "" {
		r.Add(v)
	}
}

// String masks secrets in s.
func (r *Redactor) String(s string) string {
	if s == "" || r == nil {
		return s
	}
	r.mu.RLock()
	for _, sec := range r.secrets {
		if strings.Contains(s, sec) {
			s = strings.ReplaceAll(s, sec, Mask)
		}
	}
	r.mu.RUnlock()
	for _, p := range patterns {
		s = p.ReplaceAllString(s, Mask)
	}
	s = keyValue.ReplaceAllStringFunc(s, func(m string) string {
		sub := keyValue.FindStringSubmatch(m)
		if len(sub) < 4 || sub[3] == Mask || strings.HasPrefix(sub[3], "[REDACTED") {
			return m
		}
		return sub[1] + sub[2] + Mask
	})
	return s
}

// IsSecretName reports whether an environment variable name suggests that it
// holds a secret.
func IsSecretName(name string) bool { return secretEnvName.MatchString(name) }

// LooksSecret reports whether s contains a value in a well-known secret
// format or a password-style assignment.
func LooksSecret(s string) bool {
	for _, p := range patterns {
		if p.MatchString(s) {
			return true
		}
	}
	return keyValue.MatchString(s)
}

// Bytes masks secrets in b.
func (r *Redactor) Bytes(b []byte) []byte { return []byte(r.String(string(b))) }
