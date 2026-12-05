package runner

import (
	"strings"
	"testing"
	"time"

	"crew/internal/model"
)

// When a backend no longer has an agent's conversation (as when the run's
// folder moved, or a reviewer's checkout changed), the turn continues in a
// new conversation that starts with a recap instead of failing and
// blocking the task.
func TestLostConversationContinuesWithARecap(t *testing.T) {
	team := mockTeam(t, "workflow:\n  approve_plan: false\n", map[string]string{"developer": "lose-session", "reviewer": "changes-once"})
	h := start(t, team, "Write the mock file")
	h.waitFor("run completion", 90*time.Second, func() bool { return h.status() == model.RunCompleted })

	evs, _ := h.st.EventsAfter(h.run.ID, 0, "", 2000)
	var lost, recapped bool
	for _, e := range evs {
		switch {
		case e.Type == model.EvLog && strings.Contains(e.Summary, "developer's earlier conversation could not be resumed"):
			lost = true
		case e.Type == model.EvTurnText && strings.Contains(e.Summary, "Picking up from the recap"):
			recapped = true
		case e.Type == model.EvTurnEnded && strings.Contains(e.Summary, "session_lost"):
			h.dumpEvents()
			t.Fatalf("a turn failed instead of continuing: %s", e.Summary)
		}
	}
	if !lost || !recapped {
		h.dumpEvents()
		t.Fatalf("lost conversation recorded: %v, recap received: %v", lost, recapped)
	}

	agents, _ := h.st.ListAgents(h.run.ID)
	for _, a := range agents {
		if a.Name != "developer" {
			continue
		}
		recap := h.r.C.Recap(a)
		t.Logf("recap:\n%s", recap)
		if !strings.Contains(recap, "## Recap") || !strings.Contains(recap, "What you wrote at the end of earlier turns") {
			t.Fatalf("recap:\n%s", recap)
		}
	}
}
