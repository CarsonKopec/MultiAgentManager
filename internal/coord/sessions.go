package coord

import (
	"encoding/json"
	"fmt"
	"strings"

	"crew/internal/model"
)

// A backend can lose an agent's conversation: Claude Code, Gemini CLI and
// Antigravity keep conversations per working directory, which changes when
// a run moves (crew migrate) and for every new review checkout; any backend
// can also have deleted it. The runner then continues the turn in a new
// conversation that starts with a recap.

// SessionLost records that an agent's conversation could not be resumed.
// The agent's next turn starts a new conversation.
func (c *Coordinator) SessionLost(ts *TurnStart, session string, cause error) {
	_ = c.Update(func(t *Txn) error {
		reason := firstLine(c.Red.String(cause.Error()), 240)
		_ = t.SetSessionStatus(c.RunID, ts.Agent.ID, session, "lost", reason)
		if err := t.SetAgentSession(ts.Agent.ID, ""); err != nil {
			return err
		}
		t.Emit(model.EvLog, ts.Turn.TaskID, ts.Agent.ID, "coordinator",
			fmt.Sprintf("%s's earlier conversation could not be resumed (%s); continuing in a new conversation with a recap", ts.Agent.Name, reason),
			map[string]any{"turn_id": ts.Turn.ID, "session": session})
		return nil
	})
}

// Recap tells an agent starting over in a new conversation what it saw
// and said earlier in the run. The rest of the turn prompt (the goal, the
// task with its plan and reviews, new messages) gives the current state.
func (c *Coordinator) Recap(a *model.Agent) string {
	const budget = 12000
	var b strings.Builder
	b.WriteString("## Recap\nYour earlier conversation in this run could not be resumed, so this turn starts a new one. ")
	b.WriteString("Below is what you sent and received earlier and what you wrote at the end of your last turns; the sections after it show the current state. ")
	b.WriteString("Check the workspace before relying on anything recalled here.\n")

	msgs, _ := c.St.ListRunMessages(c.RunID)
	var lines []string
	for _, m := range msgs {
		if m.Sender != a.Name && m.Recipient != a.Name && m.Recipient != "*" && m.Recipient != "" {
			continue
		}
		to := m.Recipient
		if to == "" || to == "*" {
			to = "everyone"
		}
		lines = append(lines, fmt.Sprintf("- %s %s → %s (%s): %s", m.CreatedAt.UTC().Format("01-02 15:04"), m.Sender, to, m.Type, limit(oneLine(m.Body), 600)))
	}
	if len(lines) > 0 {
		b.WriteString("\n### Messages (oldest first)\n")
		b.WriteString(strings.Join(keepNewest(lines, budget*2/3), "\n"))
		b.WriteString("\n")
	}

	texts, _ := c.St.AgentTexts(c.RunID, a.ID, 3)
	if len(texts) > 0 {
		b.WriteString("\n### What you wrote at the end of earlier turns (oldest first)\n")
		for i := len(texts) - 1; i >= 0; i-- {
			var p struct {
				Text string `json:"text"`
			}
			if json.Unmarshal(texts[i], &p) != nil || strings.TrimSpace(p.Text) == "" {
				continue
			}
			fmt.Fprintf(&b, "\n%s\n", limit(strings.TrimSpace(p.Text), budget/9))
		}
	}
	if len(lines) == 0 && len(texts) == 0 {
		b.WriteString("\nNothing was recorded for you earlier in this run.\n")
	}
	return b.String() + "\n"
}

// keepNewest drops the oldest lines until the rest fit in n bytes.
func keepNewest(lines []string, n int) []string {
	total := 0
	for i := len(lines) - 1; i >= 0; i-- {
		total += len(lines[i]) + 1
		if total > n {
			return append([]string{fmt.Sprintf("- (%d earlier message(s) left out)", i+1)}, lines[i+1:]...)
		}
	}
	return lines
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
