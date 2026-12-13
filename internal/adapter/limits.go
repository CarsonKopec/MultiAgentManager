package adapter

// Usage and rate limits: when a backend refuses a turn because the account hit
// a limit, the runner waits until the limit resets and the agent continues.
// Adapters report the reset time when the backend gives one in structured
// form; otherwise it is read from the error text.

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// FailLimit builds a quota failure for a limit that resets at resetAt (zero
// when the backend did not say).
func FailLimit(resetAt time.Time, format string, args ...any) error {
	return &Failure{Kind: "quota", Err: fmt.Errorf(format, args...), ResetAt: resetAt}
}

// ResetAt returns when the limit behind a quota failure resets: the time the
// backend reported, else one read from the error text, else zero.
func ResetAt(err error, now time.Time) time.Time {
	if err == nil {
		return time.Time{}
	}
	var f *Failure
	if errors.As(err, &f) && !f.ResetAt.IsZero() {
		return f.ResetAt
	}
	return ParseReset(err.Error(), now)
}

// NeedsPayment reports whether quota error text is about an exhausted balance
// or billing, which does not clear by waiting.
func NeedsPayment(s string) bool {
	l := strings.ToLower(s)
	for _, w := range []string{"credit balance", "insufficient_quota", "insufficient credits", "out of credits", "billing", "payment required"} {
		if strings.Contains(l, w) {
			return true
		}
	}
	return false
}

// RetryAfter reads an HTTP Retry-After header: seconds or a date.
func RetryAfter(h http.Header, now time.Time) time.Time {
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return time.Time{}
	}
	if s, err := strconv.ParseFloat(v, 64); err == nil && s >= 0 {
		return now.Add(time.Duration(s * float64(time.Second)))
	}
	if t, err := http.ParseTime(v); err == nil {
		return t
	}
	return time.Time{}
}

// EpochTime converts a Unix timestamp in seconds or milliseconds.
func EpochTime(v int64) time.Time {
	if v > 1e12 {
		return time.UnixMilli(v)
	}
	return time.Unix(v, 0)
}

var (
	// "Claude AI usage limit reached|1764950400"
	reResetEpoch = regexp.MustCompile(`(?i)limit reached\|(\d{10,13})`)
	// Google APIs: "retryDelay": "37s"
	reRetryDelay = regexp.MustCompile(`"retryDelay"\s*:\s*"(\d+(?:\.\d+)?)s"`)
	// "resets at 2026-12-05T21:00:00Z"
	reResetISO = regexp.MustCompile(`(?i)\b(?:resets?|try again|retry|available)(?:\s+(?:at|on|after))?\s+(\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}(?::\d{2}(?:\.\d+)?)?(?:Z|[+-]\d{2}:?\d{2})?)`)
	// "try again in 2 hours 13 minutes", "Please retry in 37.5s", "resets in 5h"
	reResetIn = regexp.MustCompile(`(?i)\b(?:try again|retry|resets?|available again)\s+(?:in|after)\s+((?:\d+(?:\.\d+)?\s*(?:days?|d|hours?|hrs?|hr|h|minutes?|mins?|min|m|seconds?|secs?|sec|s)\b[\s,]*(?:and\s+)?)+)`)
	reDurPart = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)\s*(days?|d|hours?|hrs?|hr|h|minutes?|mins?|min|m|seconds?|secs?|sec|s)\b`)
	// "resets 3pm (America/New_York)", "resets Mon 9am", "resets Dec 8, 9:30am",
	// "try again at Dec 5th, 2026 3:04 PM"
	reResetClock = regexp.MustCompile(`(?i)\b(?:resets?|try again|retry|available again)(?:\s+(?:at|on))?\s+` +
		`(?:(mon|tue|wed|thu|fri|sat|sun)[a-z]*\.?,?\s+)?` +
		`(?:(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*\.?\s+(\d{1,2})(?:st|nd|rd|th)?,?\s+(?:(\d{4}),?\s+)?(?:at\s+)?)?` +
		`(\d{1,2})(?::(\d{2}))?\s*([ap]\.?m\b\.?)?` +
		`(?:\s*\(?\s*([A-Za-z]+/[A-Za-z_]+(?:/[A-Za-z_]+)?|UTC|GMT)\b\)?)?`)
)

// ParseReset reads when a limit resets from provider error text, or returns
// zero. Clock times without a zone are in now's location, the zone the
// backend shows them in.
func ParseReset(s string, now time.Time) time.Time {
	if m := reResetEpoch.FindStringSubmatch(s); m != nil {
		if v, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			return EpochTime(v)
		}
	}
	if m := reRetryDelay.FindStringSubmatch(s); m != nil {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil {
			return now.Add(time.Duration(v * float64(time.Second)))
		}
	}
	if m := reResetISO.FindStringSubmatch(s); m != nil {
		v := strings.Replace(m[1], " ", "T", 1)
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05Z0700", "2006-01-02T15:04Z07:00", "2006-01-02T15:04:05", "2006-01-02T15:04"} {
			if t, err := time.ParseInLocation(layout, v, now.Location()); err == nil {
				return t
			}
		}
	}
	if m := reResetIn.FindStringSubmatch(s); m != nil {
		var d time.Duration
		for _, p := range reDurPart.FindAllStringSubmatch(m[1], -1) {
			v, _ := strconv.ParseFloat(p[1], 64)
			unit := time.Second
			switch u := strings.ToLower(p[2]); {
			case strings.HasPrefix(u, "d"):
				unit = 24 * time.Hour
			case strings.HasPrefix(u, "h"):
				unit = time.Hour
			case strings.HasPrefix(u, "m"):
				unit = time.Minute
			}
			d += time.Duration(v * float64(unit))
		}
		if d > 0 {
			return now.Add(d)
		}
	}
	for _, m := range reResetClock.FindAllStringSubmatch(s, -1) {
		if t, ok := clockReset(m, now); ok {
			return t
		}
	}
	return time.Time{}
}

// clockReset resolves a reReset clock match to the next such time after now.
func clockReset(m []string, now time.Time) (time.Time, bool) {
	hour, _ := strconv.Atoi(m[5])
	minute := 0
	if m[6] != "" {
		minute, _ = strconv.Atoi(m[6])
	}
	ampm := strings.ToLower(strings.ReplaceAll(m[7], ".", ""))
	if m[6] == "" && ampm == "" {
		return time.Time{}, false // a bare number, as in "retry 3 times"
	}
	switch {
	case ampm == "pm" && hour < 12:
		hour += 12
	case ampm == "am" && hour == 12:
		hour = 0
	}
	if hour > 23 || minute > 59 {
		return time.Time{}, false
	}
	loc := now.Location()
	switch zone := m[8]; {
	case strings.EqualFold(zone, "UTC"), strings.EqualFold(zone, "GMT"):
		loc = time.UTC
	case zone != "":
		if l, err := time.LoadLocation(zone); err == nil {
			loc = l
		}
	}
	n := now.In(loc)
	if m[2] != "" {
		month := time.Month(strings.Index("janfebmaraprmayjunjulaugsepoctnovdec", strings.ToLower(m[2][:3]))/3 + 1)
		day, _ := strconv.Atoi(m[3])
		year := n.Year()
		if m[4] != "" {
			year, _ = strconv.Atoi(m[4])
		}
		t := time.Date(year, month, day, hour, minute, 0, 0, loc)
		if m[4] == "" && t.Before(n.Add(-24*time.Hour)) {
			t = t.AddDate(1, 0, 0) // "Jan 2" seen in late December
		}
		return t, true
	}
	t := time.Date(n.Year(), n.Month(), n.Day(), hour, minute, 0, 0, loc)
	if m[1] != "" {
		want := time.Weekday(strings.Index("sunmontuewedthufrisat", strings.ToLower(m[1][:3])) / 3)
		t = t.AddDate(0, 0, (int(want)-int(n.Weekday())+7)%7)
		if !t.After(n) {
			t = t.AddDate(0, 0, 7)
		}
		return t, true
	}
	if !t.After(n) {
		t = t.AddDate(0, 0, 1)
	}
	return t, true
}
