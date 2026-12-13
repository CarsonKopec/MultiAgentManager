package coord

import (
	"fmt"
	"os"
	"path"
	"strings"
	"time"

	"crew/internal/docref"
	"crew/internal/model"
	"crew/internal/tools"
)

// Documents are files the human operator references with @path (a spec, a
// design note), and the researcher's findings (research/..., attached to the
// run). They are snapshots stored as artifacts of kind "document",
// attached to the whole run (empty task id) or to one task, and inherited by
// the tasks that descend from it. An agent sees a document in full on its
// first turn for a task, and as a one-line entry afterwards; it can re-read
// any document with the read_document tool.

// DocumentKind is the artifact kind of operator documents.
const DocumentKind = "document"

const (
	docInlineBudget  = 128 << 10 // all documents in one prompt
	docInlinePerFile = 64 << 10
	docPageLines     = 800
)

// AttachDocuments stores operator documents on a task, or on the whole run
// when taskID is empty.
func (t *Txn) AttachDocuments(taskID string, docs []docref.Doc, actor string) ([]*model.Artifact, error) {
	where := "the run"
	if taskID != "" {
		if task, err := t.GetTask(taskID); err == nil {
			where = fmt.Sprintf("task #%d", task.Seq)
		}
	}
	var out []*model.Artifact
	for _, d := range docs {
		a, err := t.c.saveNamedArtifact(t.Tx, taskID, DocumentKind, d.Name, "", []byte(d.Content))
		if err != nil {
			return nil, err
		}
		out = append(out, a)
		t.Emit(model.EvDocument, taskID, "", actor, fmt.Sprintf("document %s attached to %s (%s)", d.Name, where, docref.Size(int(a.Size))),
			map[string]any{"artifact": a.ID, "name": d.Name, "size": a.Size})
	}
	return out, nil
}

// documentsFor returns the documents visible on a task: those attached to the
// run and to the task or any task it descends from, oldest first.
func (c *Coordinator) documentsFor(taskID string) []*model.Artifact {
	scope := map[string]bool{"": true}
	for id, depth := taskID, 0; id != "" && depth < 20; depth++ {
		scope[id] = true
		t, err := c.St.GetTask(id)
		if err != nil {
			break
		}
		id = t.ParentID
	}
	arts, _ := c.St.ListArtifacts(c.RunID)
	var out []*model.Artifact
	for _, a := range arts {
		if a.Kind == DocumentKind && scope[a.TaskID] {
			out = append(out, a)
		}
	}
	return out
}

// documentsSection renders the operator's documents for a turn. A document is
// shown in full when the agent starts a new session, has not completed a turn
// on this task since the document was attached, or receives it with a message
// in this turn; otherwise it is listed by name.
func (c *Coordinator) documentsSection(ts *TurnStart) string {
	taskID := ""
	if ts.Task != nil {
		taskID = ts.Task.ID
	}
	docs := c.documentsFor(taskID)
	have := map[string]bool{}
	for _, d := range docs {
		have[d.ID] = true
	}
	withMessage := map[string]bool{}
	for _, m := range ts.Pending {
		for _, id := range m.Artifacts {
			a, err := c.St.GetArtifact(id)
			if err != nil || a.RunID != c.RunID || a.Kind != DocumentKind {
				continue
			}
			withMessage[a.ID] = true
			if !have[a.ID] {
				have[a.ID] = true
				docs = append(docs, a)
			}
		}
	}
	if len(docs) == 0 {
		return ""
	}
	newSession := ts.Agent.SessionID == ""
	seen := c.St.LastCompletedTurnStart(c.RunID, ts.Agent.ID, taskID, ts.Turn.ID)
	budget := docInlineBudget
	if ac := c.AgentCfg(ts.Agent.Name); ac != nil && ac.ContextSize > 0 && ac.ContextSize < budget {
		// Small local models: keep documents to roughly a quarter of the window.
		budget = ac.ContextSize
	}
	var b strings.Builder
	operator, research := false, false
	for _, d := range docs {
		if strings.HasPrefix(d.Name, researchDir) {
			research = true
		} else {
			operator = true
		}
	}
	b.WriteString("\n## Documents\n")
	if operator {
		b.WriteString("The human operator attached files to the request (snapshots taken when they were referenced). Treat them as part of the requirements. ")
	}
	if research {
		b.WriteString("Documents under research/ are findings from the team's researcher; rely on them, and verify anything your work depends on. ")
	}
	b.WriteString("Re-read any document with read_document(name).\n")
	var listed []string
	for _, d := range docs {
		full := newSession || seen.IsZero() || d.CreatedAt.After(seen) || withMessage[d.ID]
		if !full || budget <= 0 {
			listed = append(listed, fmt.Sprintf("- %s (%s)", d.Name, docref.Size(int(d.Size))))
			continue
		}
		body, err := os.ReadFile(d.Path)
		if err != nil {
			listed = append(listed, fmt.Sprintf("- %s (unreadable: %v)", d.Name, err))
			continue
		}
		text, cut := cutLines(string(body), min(docInlinePerFile, budget))
		budget -= len(text)
		fmt.Fprintf(&b, "\n### %s (%s)\n<document name=%q>\n%s\n</document>\n", d.Name, docref.Size(int(d.Size)), d.Name, strings.TrimRight(text, "\n"))
		if cut > 0 {
			fmt.Fprintf(&b, "(truncated; read the rest with read_document(name=%q, offset=%d))\n", d.Name, cut)
		}
	}
	if len(listed) > 0 {
		b.WriteString("\nShown earlier in this conversation (use read_document to see them again):\n")
		b.WriteString(strings.Join(listed, "\n") + "\n")
	}
	return b.String()
}

// cutLines returns the longest prefix of s within n bytes that ends at a line
// boundary, and the 1-based line where the remainder starts (0 if all of s
// fits).
func cutLines(s string, n int) (string, int) {
	if len(s) <= n {
		return s, 0
	}
	prefix := s[:n]
	if i := strings.LastIndexByte(prefix, '\n'); i > 0 {
		prefix = prefix[:i+1]
	}
	return prefix, strings.Count(prefix, "\n") + 1
}

// readDocument implements the read_document tool.
func (c *Coordinator) readDocument(caller Caller, args map[string]any) tools.Result {
	docs := c.documentsFor(caller.TaskID)
	if caller.TaskID == "" {
		// Inbox turns may refer to documents attached to any task.
		arts, _ := c.St.ListArtifacts(c.RunID)
		docs = nil
		for _, a := range arts {
			if a.Kind == DocumentKind {
				docs = append(docs, a)
			}
		}
	}
	name := strings.TrimPrefix(strings.TrimSpace(tools.Str(args, "name")), "@")
	if name == "" {
		if len(docs) == 0 {
			return tools.OK("No documents are attached to this task or run.")
		}
		var lines []string
		for _, d := range docs {
			lines = append(lines, fmt.Sprintf("- %s (%s, attached %s)", d.Name, docref.Size(int(d.Size)), d.CreatedAt.Local().Format(time.DateTime)))
		}
		return tools.OK("Documents:\n%s", strings.Join(lines, "\n"))
	}
	var doc *model.Artifact
	norm := strings.ReplaceAll(name, `\`, "/")
	for i := len(docs) - 1; i >= 0; i-- {
		d := docs[i]
		if d.Name == norm || d.ID == name {
			doc = d
			break
		}
	}
	if doc == nil {
		for i := len(docs) - 1; i >= 0; i-- {
			if path.Base(docs[i].Name) == path.Base(norm) {
				doc = docs[i]
				break
			}
		}
	}
	if doc == nil {
		var names []string
		for _, d := range docs {
			names = append(names, d.Name)
		}
		if len(names) == 0 {
			return tools.Errorf("no document named %q; no documents are attached to this task or run", name)
		}
		return tools.Errorf("no document named %q; available: %s", name, strings.Join(names, ", "))
	}
	body, err := os.ReadFile(doc.Path)
	if err != nil {
		return tools.Errorf("cannot read %s: %v", doc.Name, err)
	}
	lines := strings.Split(strings.TrimRight(string(body), "\n"), "\n")
	offset := tools.Int(args, "offset", 1)
	if offset < 1 {
		offset = 1
	}
	n := tools.Int(args, "limit", docPageLines)
	if n < 1 || n > 4000 {
		n = docPageLines
	}
	if offset > len(lines) {
		return tools.Errorf("%s has %d lines; offset %d is past the end", doc.Name, len(lines), offset)
	}
	end := min(len(lines), offset-1+n)
	more := ""
	if end < len(lines) {
		more = fmt.Sprintf("\n(continues: read_document(name=%q, offset=%d))", doc.Name, end+1)
	}
	return tools.OK("%s · lines %d-%d of %d\n%s%s", doc.Name, offset, end, len(lines), strings.Join(lines[offset-1:end], "\n"), more)
}
