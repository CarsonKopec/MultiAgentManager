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

func TestElapsedStopsAtADeadRunnersLastHeartbeat(t *testing.T) {
	start := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	at := func(min int) *time.Time { v := start.Add(time.Duration(min) * time.Minute); return &v }
	now := start.Add(60 * time.Minute)
	r := &Run{StartedAt: at(0), RunnerBeat: at(20)} // the runner died at minute 20
	if got := r.Elapsed(now); got != 20*time.Minute {
		t.Fatalf("dead runner: %v", got)
	}
	r.RunnerBeat = &now // a live runner
	if got := r.Elapsed(now); got != 60*time.Minute {
		t.Fatalf("live runner: %v", got)
	}
}

func TestInterrupted(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) *time.Time { v := now.Add(-d); return &v }
	old := now.Add(-48 * time.Hour)
	cases := []struct {
		name       string
		r          Run
		needsHuman bool
		want       bool
	}{
		{"runner died two days ago", Run{Status: RunRunning, CreatedAt: old, RunnerBeat: ago(47 * time.Hour)}, false, true},
		{"runner released the run", Run{Status: RunRunning, CreatedAt: old}, false, true},
		{"live runner", Run{Status: RunRunning, CreatedAt: old, RunnerBeat: ago(5 * time.Second)}, false, false},
		{"just created", Run{Status: RunCreated, CreatedAt: now.Add(-10 * time.Second)}, false, false},
		{"never started", Run{Status: RunCreated, CreatedAt: old}, false, true},
		{"waits for the human", Run{Status: RunRunning, CreatedAt: old}, true, false},
		{"cancel never finished", Run{Status: RunCancelling, CreatedAt: old}, true, true},
		{"paused", Run{Status: RunPaused, CreatedAt: old}, false, false},
		{"blocked", Run{Status: RunBlocked, CreatedAt: old}, false, false},
		{"completed", Run{Status: RunCompleted, CreatedAt: old}, false, false},
	}
	for _, c := range cases {
		if got := c.r.Interrupted(now, c.needsHuman); got != c.want {
			t.Errorf("%s: interrupted %v, want %v", c.name, got, c.want)
		}
	}
}
