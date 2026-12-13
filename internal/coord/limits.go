package coord

// Usage limits: when an agent's backend refuses a turn because the account
// hit a usage or rate limit, the agent waits until the limit resets and then
// continues on its own, instead of its task being blocked. While it waits,
// none of its turns are scheduled, the run's clock is stopped (nothing else
// can start), and the refused turn does not count toward
// limits.max_total_turns.

import (
	"encoding/json"
	"math"
	"time"

	"crew/internal/model"
)

// LimitPolls are the waits between tries when a backend did not say when its
// limit resets, by how many turns in a row it refused.
var LimitPolls = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute, time.Hour}

const (
	// maxLimitWait bounds a reported reset time; the longest limits are weekly.
	maxLimitWait = 8 * 24 * time.Hour
	// maxLimitTries bounds the tries at a limit that never says when it
	// resets: about a day of LimitPolls, after which the task blocks for the
	// operator as other failures do.
	maxLimitTries = 28
)

// limitWait decides whether a refused turn waits out a usage limit, and until
// when; known says whether the backend gave the reset time.
func (t *Txn) limitWait(a *model.Agent, turnID string, out TurnOutcome, now time.Time) (until time.Time, known, ok bool) {
	if out.FailureKind != FailQuota {
		return time.Time{}, false, false
	}
	if reset := out.ResetAt; reset.After(now) {
		if reset.Sub(now) > maxLimitWait {
			reset = now.Add(maxLimitWait)
		}
		// Try a little after the reset, not just before it.
		grace := 30 * time.Second
		if reset.Sub(now) < 5*time.Minute {
			grace = 2 * time.Second
		}
		return reset.Add(grace), true, true
	}
	// An exhausted balance does not clear by waiting.
	if out.PaymentNeeded {
		return time.Time{}, false, false
	}
	tries := t.limitStreak(a.ID, turnID)
	if tries >= maxLimitTries {
		return time.Time{}, false, false
	}
	return now.Add(LimitPolls[min(tries, len(LimitPolls)-1)]), false, true
}

// limitStreak counts the agent's turns refused for a limit in a row before
// turnID.
func (t *Txn) limitStreak(agentID, turnID string) int {
	turns, err := t.ListTurns(t.c.RunID, "")
	if err != nil {
		return 0
	}
	n := 0
	for i := len(turns) - 1; i >= 0; i-- {
		tu := turns[i]
		if tu.AgentID != agentID || tu.ID == turnID {
			continue
		}
		if tu.FailureKind != FailQuota {
			break
		}
		n++
	}
	return n
}

// limitUntil is when an agent waiting out a usage limit may run again: the
// time its newest agent.limited event set, or zero.
func limitUntil(q interface {
	LatestAgentEvent(runID, agentID, typ string) (*model.Event, error)
}, runID, agentID string) time.Time {
	e, err := q.LatestAgentEvent(runID, agentID, model.EvAgentLimited)
	if err != nil {
		return time.Time{}
	}
	var p struct {
		Until time.Time `json:"until"`
	}
	_ = json.Unmarshal(e.Payload, &p)
	return p.Until
}

// LimitPending reports whether an agent is waiting out a usage limit: the run
// may have nothing to do now, but it continues on its own.
func (c *Coordinator) LimitPending() bool {
	agents, err := c.St.ListAgents(c.RunID)
	if err != nil {
		return false
	}
	for _, a := range agents {
		if a.State == model.AgentWaitingLimit {
			return true
		}
	}
	return false
}

// resumeAt says when a wait ends, in the runner's local time.
func resumeAt(until, now time.Time) string {
	u, n := until.Local(), now.Local()
	clock := u.Format("3:04 PM")
	day := func(t time.Time) time.Time { return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location()) }
	switch days := int(math.Round(day(u).Sub(day(n)).Hours() / 24)); {
	case days <= 0:
		return "at " + clock
	case days == 1:
		return "tomorrow at " + clock
	case days < 7:
		return u.Format("Monday") + " at " + clock
	default:
		return u.Format("Jan 2") + " at " + clock
	}
}
