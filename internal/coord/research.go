package coord

// Research: a researcher agent investigates on request (the code, its
// dependencies, documentation, the web) and never edits anything. A request
// is a question addressed to the least busy researcher, so the asker's task
// waits for it like any question. The findings are saved as a run document
// (research/<n>-<topic>.md) that every agent sees, and the reply that
// carries them resumes the asker.

import (
	"fmt"
	"strings"
	"unicode"

	"crew/internal/config"
	"crew/internal/docref"
	"crew/internal/model"
	"crew/internal/tools"
)

const (
	researchPrefix = "Research request: "
	researchDir    = "research/"
)

// researchers lists the team's researcher agents.
func (c *Coordinator) researchers() []string { return c.Cfg.AgentsByRole(config.RoleResearcher) }

// canRequestResearch reports whether the team has a researcher other than
// name to ask.
func (c *Coordinator) canRequestResearch(name string) bool {
	for _, n := range c.researchers() {
		if n != name {
			return true
		}
	}
	return false
}

// researchFor picks who answers a request from asker: the researcher with
// the fewest open questions, skipping stopped ones and asker itself.
func (c *Coordinator) researchFor(asker string) (string, error) {
	open := map[string]int{}
	if qs, err := c.St.ListQuestions(c.RunID, true); err == nil {
		for _, q := range qs {
			open[q.Addressee]++
		}
	}
	best := ""
	for _, n := range c.researchers() {
		if n == asker {
			continue
		}
		if a, err := c.St.GetAgentByName(c.RunID, n); err != nil || a.State == model.AgentStopped {
			continue
		}
		if best == "" || open[n] < open[best] {
			best = n
		}
	}
	if best != "" {
		return best, nil
	}
	switch {
	case len(c.researchers()) == 0:
		return "", fmt.Errorf("this team has no researcher; investigate it yourself, or ask a teammate with ask")
	case len(c.researchers()) == 1 && c.researchers()[0] == asker:
		return "", fmt.Errorf("you are the team's researcher; investigate it yourself")
	}
	return "", fmt.Errorf("the team's researchers are stopped; investigate it yourself, or ask the human")
}

// RequestResearch addresses a research request to a researcher.
func (c *Coordinator) RequestResearch(caller Caller, taskRef, topic, question, key string) tools.Result {
	topic, question = strings.TrimSpace(topic), strings.TrimSpace(question)
	if topic == "" || question == "" {
		return tools.Errorf("a research request needs a topic and a question")
	}
	me := caller.Agent.Name
	to, err := c.researchFor(me)
	if err != nil {
		return tools.Errorf("%v", err)
	}
	q, dup, err := c.Ask(me, to, taskRef, caller.TaskID, caller.TurnID, researchPrefix+firstLine(topic, 200)+"\n\n"+question, key)
	if err != nil {
		return tools.Errorf("%v", err)
	}
	note := ""
	if dup {
		note = " (duplicate request; returning the existing one)"
	}
	return tools.OK(`{"question_id":%q,"researcher":%q,"status":"open"}%s
%s is researching it. If you need the findings to continue, end your turn now: you will be resumed with them. They are also saved as a document the whole team can read.`, q.ID, q.Addressee, note, q.Addressee)
}

// SubmitFindings answers a research request: the findings become a run
// document and the reply points the asker to it.
func (c *Coordinator) SubmitFindings(caller Caller, questionID, summary, findings, key string) tools.Result {
	summary, findings = strings.TrimSpace(summary), strings.TrimSpace(findings)
	if summary == "" || findings == "" {
		return tools.Errorf("findings need a summary and the findings themselves")
	}
	me := caller.Agent.Name
	var name, asker string
	var again bool
	err := c.Update(func(t *Txn) error {
		q, prev, err := t.openQuestion(me, questionID, key)
		if err != nil {
			return err
		}
		if prev != nil {
			again, asker = true, q.Asker
			return nil
		}
		n := 1
		if arts, err := t.ListArtifacts(c.RunID); err == nil {
			for _, a := range arts {
				if a.Kind == DocumentKind && strings.HasPrefix(a.Name, researchDir) {
					n++
				}
			}
		}
		request := strings.TrimPrefix(q.Text, researchPrefix)
		topic := firstLine(request, 80)
		name = fmt.Sprintf("%s%d-%s.md", researchDir, n, slugify(topic))
		doc := fmt.Sprintf("# %s\n\nResearched by %s for %s (%s).\n\n## Request\n\n%s\n\n## Summary\n\n%s\n\n## Findings\n\n%s\n",
			topic, me, q.Asker, q.ID, request, summary, findings)
		arts, err := t.AttachDocuments("", []docref.Doc{{Name: name, Content: doc}}, me)
		if err != nil {
			return err
		}
		text := fmt.Sprintf("%s\n\nThe full findings are saved for the whole team as %s (shown in your next turn; read_document(name=%q) to see them again).", summary, name, name)
		_, err = t.reply(me, q, text, key, []string{arts[0].ID})
		asker = q.Asker
		return err
	})
	if err != nil {
		return tools.Errorf("%v", err)
	}
	if again {
		return tools.OK("findings for %s were already sent to %s", questionID, asker)
	}
	return tools.OK("findings saved as %s and sent to %s", name, asker)
}

// slugify makes a short file-name part from a title.
func slugify(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		switch {
		case r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)):
			b.WriteRune(r)
			dash = false
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
		if b.Len() >= 48 {
			break
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "findings"
	}
	return out
}

// researchNote tells non-researchers how to use the team's researcher.
func (c *Coordinator) researchNote(a *model.Agent) string {
	names := c.researchers()
	if len(names) == 0 || a.Role == config.RoleResearcher {
		return ""
	}
	who := "The team's researcher, " + names[0] + ", investigates"
	if len(names) > 1 {
		who = "The team's researchers (" + strings.Join(names, ", ") + ") investigate"
	}
	return fmt.Sprintf(`- %s on request: the code, its dependencies, documentation and the web. When you need facts you cannot quickly establish yourself (how a library or API behaves, what an error means, how something is done elsewhere in the code), call request_research(topic, question), then end your turn if you need the findings to continue; you will be resumed with them. Findings are saved under research/ for the whole team: read them before asking again.
`, who)
}
