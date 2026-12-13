package adapter

import (
	"fmt"
	"net/http"
	"testing"
	"time"
)

// Limit messages as each backend words them classify as quota.
func TestClassifyLimits(t *testing.T) {
	for _, s := range []string{
		"You've hit your limit · resets 3pm (America/New_York)",
		"5-hour limit reached ∙ resets 3am",
		"Weekly limit reached ∙ resets Mon 9am",
		"Claude AI usage limit reached|1764950400",
		"You've hit your usage limit. Upgrade to Pro or try again in 2 hours 13 minutes.",
		"Quota exceeded for quota metric 'Generate Content API requests per minute'. Please retry in 37.5s.",
	} {
		if got := Classify(s); got != "quota" {
			t.Errorf("Classify(%q) = %s, want quota", s, got)
		}
	}
}

func TestParseReset(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("no time zone database")
	}
	// Friday 2026-12-04, 10:30 in New York.
	now := time.Date(2026, 12, 4, 10, 30, 0, 0, ny)
	at := func(month time.Month, day, hour, min int) time.Time {
		return time.Date(2026, month, day, hour, min, 0, 0, ny)
	}
	cases := []struct {
		in   string
		want time.Time
	}{
		{"Claude AI usage limit reached|1764950400", time.Unix(1764950400, 0)},
		{"usage limit reached|1764950400000", time.Unix(1764950400, 0)},
		{"You've hit your limit · resets 3pm (America/New_York)", at(12, 4, 15, 0)},
		{"You've hit your limit · resets 6pm (UTC)", time.Date(2026, 12, 4, 18, 0, 0, 0, time.UTC)},
		{"5-hour limit reached ∙ resets 9am", at(12, 5, 9, 0)}, // already past today
		{"Weekly limit reached ∙ resets Mon 9am", at(12, 7, 9, 0)},
		{"Weekly limit reached ∙ resets Dec 8, 9:30am", at(12, 8, 9, 30)},
		{"You've hit your usage limit. Try again at Dec 5th, 2026 3:04 PM.", at(12, 5, 15, 4)},
		{"You've hit your usage limit. Upgrade to Pro or try again in 2 hours 13 minutes.", now.Add(2*time.Hour + 13*time.Minute)},
		{"You've hit your usage limit, try again in 1 day, 3 hours and 4 minutes", now.Add(27*time.Hour + 4*time.Minute)},
		{"Quota exceeded. Please retry in 37.5s.", now.Add(37500 * time.Millisecond)},
		{`{"error":{"code":429,"details":[{"retryDelay": "41s"}]}}`, now.Add(41 * time.Second)},
		{"rate limited; resets at 2026-12-04T18:00:00Z", time.Date(2026, 12, 4, 18, 0, 0, 0, time.UTC)},
		{"429 Too Many Requests", time.Time{}},
		{"retry 3 times before giving up", time.Time{}},
		{"Please try again later.", time.Time{}},
	}
	for _, c := range cases {
		if got := ParseReset(c.in, now); !got.Equal(c.want) {
			t.Errorf("ParseReset(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestResetAtPrefersTheBackendTime(t *testing.T) {
	now := time.Now()
	reported := now.Add(3 * time.Hour)
	err := FailLimit(reported, "Claude Code: try again in 5 minutes")
	if got := ResetAt(err, now); !got.Equal(reported) {
		t.Fatalf("ResetAt = %v, want the reported %v", got, reported)
	}
	if KindOf(err) != "quota" {
		t.Fatalf("FailLimit kind %s", KindOf(err))
	}
	wrapped := fmt.Errorf("turn: %w", Fail("quota", "try again in 5 minutes"))
	if got := ResetAt(wrapped, now); !got.Equal(now.Add(5 * time.Minute)) {
		t.Fatalf("ResetAt from text = %v", got)
	}
}

func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	h := http.Header{}
	h.Set("Retry-After", "120")
	if got := RetryAfter(h, now); !got.Equal(now.Add(2 * time.Minute)) {
		t.Errorf("seconds: %v", got)
	}
	h.Set("Retry-After", "Fri, 04 Dec 2026 13:00:00 GMT")
	if got := RetryAfter(h, now); !got.Equal(now.Add(time.Hour)) {
		t.Errorf("date: %v", got)
	}
}

func TestNeedsPayment(t *testing.T) {
	if !NeedsPayment("Your credit balance is too low to access the Anthropic API") || !NeedsPayment("insufficient_quota: check your plan and billing details") {
		t.Error("billing errors must need a payment")
	}
	if NeedsPayment("You've hit your limit · resets 3pm") {
		t.Error("a usage limit resets by itself")
	}
}
