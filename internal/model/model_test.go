package model

import (
	"testing"
	"time"
)

func TestElapsedLeavesOutPausedAndWaitingTime(t *testing.T) {
	start := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	at := func(min int) *time.Time { v := start.Add(time.Duration(min) * time.Minute); return &v }
	now := start.Add(60 * time.Minute)
	r := &Run{StartedAt: at(0), PausedMillis: (5 * time.Minute).Milliseconds(), WaitingMillis: (10 * time.Minute).Milliseconds()}
	if got := r.Elapsed(now); got != 45*time.Minute {
		t.Fatalf("closed intervals: %v", got)
	}
	r.WaitingAt = at(50) // still waiting
	if got := r.Elapsed(now); got != 35*time.Minute {
		t.Fatalf("open waiting interval: %v", got)
	}
	r.FinishedAt = at(55) // finished while waiting: the wait counts up to the end, not to now
	if got := r.Elapsed(now); got != 35*time.Minute {
		t.Fatalf("finished while waiting: %v", got)
	}
}
