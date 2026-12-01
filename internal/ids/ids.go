// Package ids generates stable, human-readable identifiers.
package ids

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"strings"
	"time"
)

var enc = base32.NewEncoding("abcdefghijkmnpqrstuvwxyz23456789").WithPadding(base32.NoPadding)

// New returns prefix-xxxxxxxxxx using 50 bits of randomness.
func New(prefix string) string {
	var b [7]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + enc.EncodeToString(b[:])[:10]
}

// Run returns a time-ordered run identifier such as r-20261130-k3n8q2.
func Run() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "r-" + time.Now().UTC().Format("20060102") + "-" + enc.EncodeToString(b[:])[:6]
}

// Token returns a 256-bit random secret encoded as hex.
func Token() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// UUID returns a random RFC 4122 version 4 UUID string.
func UUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// Hash returns a short deterministic digest of the given parts, used for
// idempotency keys derived from request content.
func Hash(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// Short trims an identifier or commit hash for display.
func Short(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 10 {
		return s[:10]
	}
	return s
}
