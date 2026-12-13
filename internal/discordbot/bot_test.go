package discordbot

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"crew/internal/coord"
	"crew/internal/discordbot/discordtest"
	"crew/internal/model"
)

// ---- a fake crew ---------------------------------------------------------------

type said struct{ Run, To, Text, Key string }

type fakeCrew struct {
	mu        sync.Mutex
	sessions  []Session
	snaps     map[string]*coord.Snapshot
	events    map[string][]*model.Event
	said      []said
	replies   []said
	decisions []string
	acts      []string
	started   []string
	offline   bool // the sessions' machine is off: work is queued
	settled   []Settled
}

func (c *fakeCrew) Settled() []Settled {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.settled
	c.settled = nil
	return out
}

func (c *fakeCrew) queued() error {
	if c.offline {
		return &Queued{Machine: "pc"}
	}
	return nil
}

func newFakeCrew() *fakeCrew {
	return &fakeCrew{snaps: map[string]*coord.Snapshot{}, events: map[string][]*model.Event{}}
}

func (c *fakeCrew) Sessions() ([]Session, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]Session(nil), c.sessions...), nil
}
func (c *fakeCrew) Projects() ([]Project, error) {
	return []Project{{Name: "shop", Repo: "/src/shop"}, {Name: "blog", Repo: "/src/blog"}}, nil
}
func (c *fakeCrew) Supervisors(string) ([]string, error) {
	return []string{"supervisor", "architect"}, nil
}
func (c *fakeCrew) Snapshot(run string) (*coord.Snapshot, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if s := c.snaps[run]; s != nil {
		return s, nil
	}
	return nil, fmt.Errorf("no run %s", run)
}
func (c *fakeCrew) Events(run string, after int64) ([]*model.Event, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []*model.Event
	for _, e := range c.events[run] {
		if e.Seq > after {
			out = append(out, e)
		}
	}
	return out, nil
}
func (c *fakeCrew) Say(run, to, text, key string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.said = append(c.said, said{run, to, text, key})
	return c.queued()
}
func (c *fakeCrew) Reply(run, q, text, key string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.replies = append(c.replies, said{run, q, text, key})
	return nil
}
func (c *fakeCrew) Decide(run, id string, approve bool, note string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.decisions = append(c.decisions, fmt.Sprintf("%s %s %v %s", run, id, approve, note))
	return nil
}
func (c *fakeCrew) Start(repo, sup, msg string) (string, []string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.started = append(c.started, repo+"|"+sup+"|"+msg)
	if c.offline {
		return "", nil, c.queued()
	}
	id := "r-20261212-new001"
	c.sessions = append([]Session{{ID: id, Title: msg, Repo: repo, Lead: "supervisor", Status: model.RunRunning, Live: true}}, c.sessions...)
	c.snaps[id] = &coord.Snapshot{Run: &model.Run{ID: id, Goal: msg, Branch: "crew/" + id}, Agents: []*model.Agent{{Name: "supervisor"}, {Name: "worker-1"}}}
	return id, []string{"no CI configured"}, nil
}
func (c *fakeCrew) Act(run, action string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.acts = append(c.acts, run+" "+action)
	if c.offline {
		return "", c.queued()
	}
	if action == "publish" {
		return "Opened a draft pull request: https://example.test/pr/1", nil
	}
	return "", nil
}

func (c *fakeCrew) emit(run, typ, actor string, payload any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	b, _ := json.Marshal(payload)
	seq := int64(len(c.events[run]) + 100)
	c.events[run] = append(c.events[run], &model.Event{Seq: seq, RunID: run, Type: typ, Actor: actor, Summary: fmt.Sprintf("%s by %s", typ, actor), Payload: b})
}

// ---- the tests -----------------------------------------------------------------

const run = "r-20261212-abc123"

func setup(t *testing.T) (*Bot, *discordtest.Discord, *fakeCrew) {
	t.Helper()
	dc, cr := discordtest.New(), newFakeCrew()
	cr.sessions = []Session{{ID: run, Title: "Make status faster", Repo: "/src/shop", Lead: "supervisor", Status: model.RunRunning, Live: true}}
	cr.snaps[run] = &coord.Snapshot{
		Run:    &model.Run{ID: run, Goal: "Make status faster", Branch: "crew/" + run},
		Agents: []*model.Agent{{Name: "supervisor"}, {Name: "worker-1"}},
		Conversation: []*model.Message{
			{ID: "m1", Sender: model.HumanName, Recipient: "supervisor", Body: "Why is status slow?"},
			{ID: "m2", Sender: "supervisor", Recipient: model.HumanName, Body: "It opens every run's database."},
		},
		LastSeq: 99,
	}
	b := New(dc, cr, nil, Options{Guild: "g1", BotID: "bot", StatePath: filepath.Join(t.TempDir(), "discord.json"), Now: time.Now})
	if err := b.Setup(); err != nil {
		t.Fatal(err)
	}
	return b, dc, cr
}

func TestSetupMakesTheControlChannelOnce(t *testing.T) {
	b, dc, _ := setup(t)
	if b.operator == "" || dc.Named("crew") == nil || dc.Named("control") == nil {
		t.Fatalf("setup made: %+v / roles %+v", dc.Chans, dc.RoleList)
	}
	if len(dc.Commands) != 1 || dc.Commands[0].Name != "crew" {
		t.Fatalf("commands: %+v", dc.Commands)
	}
	if got := dc.In(b.st.Control); len(got) != 1 || !strings.Contains(got[0].Content, "/crew start") {
		t.Fatalf("control help: %+v", got)
	}
	// Hidden from @everyone, open to operators.
	ow := dc.Named("control").PermissionOverwrites
	if ow[0].ID != "g1" || ow[0].Deny&discordgo.PermissionViewChannel == 0 || ow[1].ID != b.operator || ow[1].Allow&discordgo.PermissionSendMessages == 0 {
		t.Fatalf("overwrites: %+v %+v", ow[0], ow[1])
	}
	// A second start reuses everything, from the saved state.
	st, err := LoadState(b.opt.StatePath)
	if err != nil {
		t.Fatal(err)
	}
	n, roles := len(dc.Chans), len(dc.RoleList)
	b2 := New(dc, b.crew, st, b.opt)
	if err := b2.Setup(); err != nil {
		t.Fatal(err)
	}
	if len(dc.Chans) != n || len(dc.RoleList) != roles || b2.operator != b.operator {
		t.Fatalf("second setup made more: %d→%d channels, %d→%d roles", n, len(dc.Chans), roles, len(dc.RoleList))
	}
	// A channel deleted by hand is made again.
	delete(dc.Chans, st.Control)
	if err := New(dc, b.crew, st, b.opt).Setup(); err != nil {
		t.Fatal(err)
	}
	if dc.Named("control") == nil || st.Control == "" {
		t.Fatal("the deleted control channel was not made again")
	}
}

func TestSessionGetsAChannelUnderItsProject(t *testing.T) {
	b, dc, _ := setup(t)
	if err := b.Sync(); err != nil {
		t.Fatal(err)
	}
	cat := dc.Named("shop")
	ch := dc.Named("make-status-faster-abc123")
	if cat == nil || cat.Type != discordgo.ChannelTypeGuildCategory || ch == nil || ch.ParentID != cat.ID {
		t.Fatalf("channels: %+v", dc.Chans)
	}
	if b.st.Roles["supervisor"] == "" || b.st.Roles["worker-1"] == "" {
		t.Fatalf("agent roles: %v", b.st.Roles)
	}
	posts := dc.In(ch.ID)
	if len(posts) != 3 || !strings.Contains(posts[0].Content, "a session with **supervisor** in **shop**") ||
		!strings.Contains(posts[0].Content, "<@&"+b.st.Roles["worker-1"]+">") {
		t.Fatalf("intro: %+v", posts)
	}
	if posts[1].As != "you (crew app)" || posts[1].Content != "Why is status slow?" || posts[2].As != "supervisor" {
		t.Fatalf("history: %+v %+v", posts[1], posts[2])
	}
	if posts[2].Mentions == nil || len(posts[2].Mentions.Parse) != 0 {
		t.Fatal("agent posts must not ping anyone")
	}
	if c := dc.In(b.st.Control); !strings.Contains(c[len(c)-1].Content, "<#"+ch.ID+">") {
		t.Fatalf("no announcement in #control: %+v", c)
	}
	// Syncing again posts nothing new.
	n := len(dc.Posts)
	if err := b.Sync(); err != nil {
		t.Fatal(err)
	}
	if len(dc.Posts) != n {
		t.Fatalf("second sync posted %d more", len(dc.Posts)-n)
	}
}

func TestEventsArePostedEverything(t *testing.T) {
	b, dc, cr := setup(t)
	_ = b.Sync()
	ch := b.st.Sessions[run].Channel
	start := len(dc.In(ch))
	cr.emit(run, model.EvMessage, "supervisor", model.Message{ID: "m3", Sender: "supervisor", Recipient: "worker-1", Body: "Cache the run list."})
	cr.emit(run, model.EvMessage, "worker-1", model.Message{ID: "m4", Sender: "worker-1", Recipient: model.HumanName, Body: "Done with the cache."})
	cr.emit(run, model.EvMessage, model.HumanName, model.Message{ID: "m5", Sender: model.HumanName, Recipient: "supervisor", Body: "typed in discord", IdempotencyKey: "discord-123"})
	cr.emit(run, model.EvMessage, coordinator, model.Message{ID: "m6", Sender: coordinator, Recipient: model.HumanName, Type: model.MsgSystem, Body: "Done: make status faster."})
	cr.emit(run, model.EvPlanProposed, "supervisor", model.Plan{Version: 2, Author: "supervisor", Summary: "two parts", Body: "1. cache\n2. lazy", Criteria: []string{"status under 1s"}})
	cr.emit(run, model.EvApprovalRequest, "supervisor", model.Approval{ID: "ap-1", Kind: model.ApprovePlan, Requester: "supervisor", Status: model.ApprovalPending})
	cr.emit(run, model.EvQuestion, "worker-1", model.Question{ID: "q-1", Asker: "worker-1", Addressee: model.HumanName, Text: "Keep the old flag?", Status: model.QuestionOpen})
	cr.emit(run, model.EvTaskTransition, "worker-1", map[string]any{})
	cr.emit(run, model.EvTurnStarted, "supervisor", map[string]any{})
	if err := b.Sync(); err != nil {
		t.Fatal(err)
	}
	posts := dc.In(ch)[start:]
	var got []string
	for _, p := range posts {
		got = append(got, p.As+": "+p.Content)
	}
	want := []string{
		"supervisor: → **worker-1**\nCache the run list.",
		"worker-1: Done with the cache.",
		"crew: Done: make status faster.",
		"supervisor: 📋 **Plan v2** — two parts\n\n1. cache\n2. lazy\n\n**Done when**\n- status under 1s",
		": <@&" + b.operator + "> **supervisor** needs your approval:",
		": <@&" + b.operator + "> **worker-1** asks:",
	}
	if strings.Join(got, "\n---\n") != strings.Join(want, "\n---\n") {
		t.Fatalf("posts:\n%s", strings.Join(got, "\n---\n"))
	}
	if fmt.Sprint(posts[4].Buttons) != "[ok|"+run+"|ap-1 no|"+run+"|ap-1]" || fmt.Sprint(posts[5].Buttons) != "[ans|"+run+"|q-1]" {
		t.Fatalf("buttons: %v %v", posts[4].Buttons, posts[5].Buttons)
	}
	if len(posts[4].Mentions.Roles) != 1 || posts[4].Mentions.Roles[0] != b.operator {
		t.Fatal("approval cards ping operators")
	}
	// Activity goes to the thread.
	ss := b.st.Sessions[run]
	if th := dc.In(ss.Thread); ss.Thread == "" || len(th) != 1 || !strings.Contains(th[0].Content, "task.transition") {
		t.Fatalf("activity thread: %q %+v", ss.Thread, th)
	}
	if !b.working[run] || dc.TypingCalls != 1 {
		t.Fatalf("typing: working %v, %d calls", b.working[run], dc.TypingCalls)
	}
	// Decisions settle the cards.
	cr.emit(run, model.EvApprovalDecided, model.HumanName, map[string]any{"approval_id": "ap-1", "status": "rejected", "note": "split it"})
	cr.emit(run, model.EvQuestionAnswered, "supervisor", map[string]any{"question_id": "q-1", "answer": "Yes, keep it."})
	_ = b.Sync()
	if dc.Edits[posts[4].ID] != "❌ Rejected by you: split it" || dc.Edits[posts[5].ID] != "✅ Answered by supervisor: Yes, keep it." {
		t.Fatalf("edits: %v", dc.Edits)
	}
}

func TestOperatorMessagesReachTheRightAgent(t *testing.T) {
	b, dc, cr := setup(t)
	_ = b.Sync()
	ss := b.st.Sessions[run]
	op := &discordgo.Member{Roles: []string{b.operator}}
	msg := func(id, text string, roles ...string) *discordgo.Message {
		return &discordgo.Message{ID: id, GuildID: "g1", ChannelID: ss.Channel, Content: text, Author: &discordgo.User{ID: "u1"}, Member: op, MentionRoles: roles}
	}
	b.OnMessage(msg("d1", "Please also update the docs."))
	worker := b.st.Roles["worker-1"]
	b.OnMessage(msg("d2", "<@&"+worker+"> how is the cache going?", worker))
	// Not an operator: ignored.
	stranger := msg("d3", "hello")
	stranger.Member = &discordgo.Member{}
	stranger.Author = &discordgo.User{ID: "u9"}
	b.OnMessage(stranger)
	// The server owner may.
	owner := msg("d4", "owner here")
	owner.Member, owner.Author = &discordgo.Member{}, &discordgo.User{ID: "owner"}
	b.OnMessage(owner)
	// Bots and webhooks are not listened to.
	b.OnMessage(&discordgo.Message{ID: "d5", GuildID: "g1", ChannelID: ss.Channel, Content: "x", Author: &discordgo.User{ID: "hook"}, WebhookID: "h"})
	want := []said{
		{run, "supervisor", "Please also update the docs.", "discord-d1"},
		{run, "worker-1", "how is the cache going?", "discord-d2"},
		{run, "supervisor", "owner here", "discord-d4"},
	}
	if fmt.Sprint(cr.said) != fmt.Sprint(want) {
		t.Fatalf("said: %+v", cr.said)
	}
	if fmt.Sprint(dc.Reactions) != "[d1 ✅ d2 ✅ d3 🔒 d4 ✅]" {
		t.Fatalf("reactions: %v", dc.Reactions)
	}
	// A role of another team's agent is refused.
	b.mu.Lock()
	other, _ := b.role("reviewer", 0)
	b.mu.Unlock()
	b.OnMessage(msg("d6", "<@&"+other+"> hi", other))
	if len(cr.said) != 3 || !strings.Contains(dc.Posts[len(dc.Posts)-1].Content, "not on this session's team") {
		t.Fatalf("other team's agent: %+v / %q", cr.said, dc.Posts[len(dc.Posts)-1].Content)
	}
	// A reply to a question card answers it.
	cr.emit(run, model.EvQuestion, "worker-1", model.Question{ID: "q-7", Asker: "worker-1", Addressee: model.HumanName, Text: "Which port?", Status: model.QuestionOpen})
	_ = b.Sync()
	card := dc.Posts[len(dc.Posts)-1]
	m := msg("d7", "8080")
	m.MessageReference = &discordgo.MessageReference{MessageID: card.ID}
	b.OnMessage(m)
	if len(cr.replies) != 1 || cr.replies[0] != (said{run, "q-7", "8080", "discord-d7"}) {
		t.Fatalf("replies: %+v", cr.replies)
	}
}

func interaction(b *Bot, channel string, typ discordgo.InteractionType, data discordgo.InteractionData) *discordgo.Interaction {
	return &discordgo.Interaction{ID: "i1", GuildID: "g1", ChannelID: channel, Type: typ, Data: data,
		Member: &discordgo.Member{User: &discordgo.User{ID: "u1"}, Roles: []string{b.operator}}}
}

func sub(name string, opts ...*discordgo.ApplicationCommandInteractionDataOption) discordgo.ApplicationCommandInteractionData {
	return discordgo.ApplicationCommandInteractionData{Name: "crew", Options: []*discordgo.ApplicationCommandInteractionDataOption{
		{Name: name, Type: discordgo.ApplicationCommandOptionSubCommand, Options: opts}}}
}

func opt(name, value string) *discordgo.ApplicationCommandInteractionDataOption {
	return &discordgo.ApplicationCommandInteractionDataOption{Name: name, Type: discordgo.ApplicationCommandOptionString, Value: value}
}

func TestStartCommandOpensASessionChannel(t *testing.T) {
	b, dc, cr := setup(t)
	b.OnInteraction(interaction(b, b.st.Control, discordgo.InteractionApplicationCommand,
		sub("start", opt("project", "blog"), opt("message", "Add an RSS feed"), opt("supervisor", "architect"))))
	if fmt.Sprint(cr.started) != "[/src/blog|architect|Add an RSS feed]" {
		t.Fatalf("started: %v", cr.started)
	}
	ch := dc.Named("add-an-rss-feed-new001")
	if ch == nil || ch.ParentID != dc.Named("blog").ID {
		t.Fatalf("channel: %+v", dc.Chans)
	}
	if len(dc.Edited) != 1 || !strings.Contains(dc.Edited[0], "<#"+ch.ID+">") || !strings.Contains(dc.Edited[0], "⚠️ no CI configured") {
		t.Fatalf("answer: %v", dc.Edited)
	}
	// An unknown project is refused with the known ones.
	b.OnInteraction(interaction(b, b.st.Control, discordgo.InteractionApplicationCommand, sub("start", opt("project", "nope"))))
	last := dc.Responses[len(dc.Responses)-1]
	if last.Data.Flags != discordgo.MessageFlagsEphemeral || !strings.Contains(last.Data.Content, "shop, blog") {
		t.Fatalf("unknown project: %+v", last.Data)
	}
	// Autocomplete offers projects.
	ac := interaction(b, b.st.Control, discordgo.InteractionApplicationCommandAutocomplete, sub("start", &discordgo.ApplicationCommandInteractionDataOption{
		Name: "project", Type: discordgo.ApplicationCommandOptionString, Value: "sh", Focused: true}))
	b.OnInteraction(ac)
	if r := dc.Responses[len(dc.Responses)-1]; len(r.Data.Choices) != 1 || r.Data.Choices[0].Value != "shop" {
		t.Fatalf("autocomplete: %+v", r.Data.Choices)
	}
}

func TestCommandsActOnTheChannelsSession(t *testing.T) {
	b, dc, cr := setup(t)
	_ = b.Sync()
	ch := b.st.Sessions[run].Channel
	b.OnInteraction(interaction(b, ch, discordgo.InteractionApplicationCommand, sub("pr")))
	b.OnInteraction(interaction(b, b.st.Control, discordgo.InteractionApplicationCommand, sub("pause", opt("session", run))))
	if fmt.Sprint(cr.acts) != "["+run+" publish "+run+" pause]" {
		t.Fatalf("acts: %v", cr.acts)
	}
	if !strings.Contains(dc.Edited[0], "https://example.test/pr/1") || !strings.Contains(dc.Edited[1], "Paused by <@u1>") {
		t.Fatalf("answers: %v", dc.Edited)
	}
	// Without a session in #control, the command asks for one.
	b.OnInteraction(interaction(b, b.st.Control, discordgo.InteractionApplicationCommand, sub("end")))
	if r := dc.Responses[len(dc.Responses)-1]; !strings.Contains(r.Data.Content, "name the session") {
		t.Fatalf("no session: %+v", r.Data)
	}
	// Someone without the role is turned away.
	i := interaction(b, ch, discordgo.InteractionApplicationCommand, sub("end"))
	i.Member = &discordgo.Member{User: &discordgo.User{ID: "u9"}}
	b.OnInteraction(i)
	if r := dc.Responses[len(dc.Responses)-1]; !strings.Contains(r.Data.Content, OperatorRole) || len(cr.acts) != 2 {
		t.Fatalf("stranger: %+v %v", r.Data, cr.acts)
	}
	// Lists.
	b.OnInteraction(interaction(b, b.st.Control, discordgo.InteractionApplicationCommand, sub("sessions")))
	if r := dc.Responses[len(dc.Responses)-1]; !strings.Contains(r.Data.Content, "**shop**") || !strings.Contains(r.Data.Content, "<#"+ch+">") {
		t.Fatalf("sessions: %q", r.Data.Content)
	}
}

func TestButtonsDecideAndAnswer(t *testing.T) {
	b, dc, cr := setup(t)
	_ = b.Sync()
	ch := b.st.Sessions[run].Channel
	cr.emit(run, model.EvApprovalRequest, "supervisor", model.Approval{ID: "ap-2", Kind: model.ApprovePlan, Requester: "supervisor", Status: model.ApprovalPending})
	_ = b.Sync()
	b.OnInteraction(interaction(b, ch, discordgo.InteractionMessageComponent, discordgo.MessageComponentInteractionData{CustomID: "ok|" + run + "|ap-2"}))
	if fmt.Sprint(cr.decisions) != "["+run+" ap-2 true ]" || dc.Edited[0] != "✅ Approved" {
		t.Fatalf("approve: %v %v", cr.decisions, dc.Edited)
	}
	// Reject opens a form; its note goes with the decision.
	b.OnInteraction(interaction(b, ch, discordgo.InteractionMessageComponent, discordgo.MessageComponentInteractionData{CustomID: "no|" + run + "|ap-3"}))
	if r := dc.Responses[len(dc.Responses)-1]; r.Type != discordgo.InteractionResponseModal || r.Data.CustomID != "no|"+run+"|ap-3" {
		t.Fatalf("reject form: %+v", r)
	}
	form := discordgo.ModalSubmitInteractionData{CustomID: "no|" + run + "|ap-3", Components: []discordgo.MessageComponent{
		&discordgo.ActionsRow{Components: []discordgo.MessageComponent{&discordgo.TextInput{CustomID: "text", Value: " smaller steps "}}}}}
	b.OnInteraction(interaction(b, ch, discordgo.InteractionModalSubmit, form))
	if cr.decisions[1] != run+" ap-3 false smaller steps" || dc.Edited[1] != "❌ Rejected: smaller steps" {
		t.Fatalf("reject: %v %v", cr.decisions, dc.Edited)
	}
	answer := discordgo.ModalSubmitInteractionData{CustomID: "ans|" + run + "|q-9", Components: []discordgo.MessageComponent{
		&discordgo.ActionsRow{Components: []discordgo.MessageComponent{&discordgo.TextInput{CustomID: "text", Value: "Use 8080"}}}}}
	b.OnInteraction(interaction(b, ch, discordgo.InteractionModalSubmit, answer))
	if len(cr.replies) != 1 || cr.replies[0] != (said{run, "q-9", "Use 8080", "discord-i1"}) {
		t.Fatalf("answer: %+v", cr.replies)
	}
}

func TestEndedSessionIsArchivedReadOnly(t *testing.T) {
	b, dc, cr := setup(t)
	_ = b.Sync()
	ss := b.st.Sessions[run]
	cr.emit(run, model.EvMessage, coordinator, model.Message{ID: "m9", Sender: coordinator, Recipient: model.HumanName, Type: model.MsgSystem, Body: "Session ended."})
	cr.sessions[0].Status, cr.sessions[0].Live = model.RunCompleted, false
	if err := b.Sync(); err != nil {
		t.Fatal(err)
	}
	ch := dc.Chans[ss.Channel]
	ended := dc.Named("shop · ended")
	if ended == nil || ch.ParentID != ended.ID || !ss.Archived {
		t.Fatalf("archive: %+v / %+v", ch, ended)
	}
	ops := ch.PermissionOverwrites[1]
	if ops.ID != b.operator || ops.Deny&discordgo.PermissionSendMessages == 0 || ops.Allow&discordgo.PermissionViewChannel == 0 {
		t.Fatalf("read-only: %+v", ops)
	}
	posts := dc.In(ss.Channel)
	if posts[len(posts)-2].Content != "Session ended." || !strings.Contains(posts[len(posts)-1].Content, "read-only") {
		t.Fatalf("last posts: %q / %q", posts[len(posts)-2].Content, posts[len(posts)-1].Content)
	}
	// Talking in an archived channel says so.
	b.OnMessage(&discordgo.Message{ID: "d1", GuildID: "g1", ChannelID: ss.Channel, Content: "more?", Author: &discordgo.User{ID: "owner"}})
	if len(cr.said) != 0 || !strings.Contains(dc.Posts[len(dc.Posts)-1].Content, "has ended") {
		t.Fatal("archived sessions take no messages")
	}
	// A session that ended before the bot saw it gets no channel.
	cr.sessions = append(cr.sessions, Session{ID: "r-old", Title: "old", Repo: "/src/shop", Status: model.RunCompleted})
	n := len(dc.Chans)
	_ = b.Sync()
	if len(dc.Chans) != n {
		t.Fatal("an old ended session got a channel")
	}
}

func TestSplitKeepsCodeBlocksWhole(t *testing.T) {
	if got := split("short", 2000); len(got) != 1 || got[0] != "short" {
		t.Fatalf("short: %q", got)
	}
	var b strings.Builder
	b.WriteString("Here is the change:\n```go\n")
	for i := 0; i < 300; i++ {
		fmt.Fprintf(&b, "line %03d of the code\n", i)
	}
	b.WriteString("```\nThat is all.")
	parts := split(b.String(), 2000)
	if len(parts) < 3 {
		t.Fatalf("parts: %d", len(parts))
	}
	for i, p := range parts {
		if n := len([]rune(p)); n > 2000 {
			t.Fatalf("part %d has %d characters", i, n)
		}
		if strings.Count(p, "```")%2 != 0 {
			t.Fatalf("part %d leaves a code block open:\n%s", i, p)
		}
	}
	if !strings.HasPrefix(parts[1], "```go\n") || !strings.HasSuffix(parts[len(parts)-1], "```\nThat is all.") {
		t.Fatalf("fences: %q … %q", parts[1][:20], parts[len(parts)-1])
	}
	long := strings.Repeat("x", 4500)
	for _, p := range split(long, 2000) {
		if len(p) > 2000 {
			t.Fatal("a long line is cut")
		}
	}
	if strings.Join(split(long, 2000), "") != long {
		t.Fatal("cutting loses text")
	}
}

func TestChannelNames(t *testing.T) {
	cases := map[string]string{
		"Make the status command faster!": "make-the-status-command-faster-abc123",
		"":                                "session-abc123",
		"Ünïcode & spaces   here":         "n-code-spaces-here-abc123",
	}
	for title, want := range cases {
		if got := channelName(Session{ID: run, Title: title}); got != want {
			t.Errorf("%q: got %q, want %q", title, got, want)
		}
	}
	if hookName("discord-bot") != "d1scord-bot" {
		t.Error("webhook names may not contain discord")
	}
}

// While the session's machine is off, what the operator does waits on the
// server; the bot says so, and says how it went once the machine ran it.
func TestQueuedWhileTheMachineIsOff(t *testing.T) {
	b, dc, cr := setup(t)
	_ = b.Sync()
	ch := b.st.Sessions[run].Channel
	cr.mu.Lock()
	cr.offline = true
	cr.mu.Unlock()
	op := &discordgo.Member{Roles: []string{b.operator}}
	b.OnMessage(&discordgo.Message{ID: "d1", GuildID: "g1", ChannelID: ch, Content: "update the deps", Author: &discordgo.User{ID: "u1"}, Member: op})
	if fmt.Sprint(dc.Reactions) != "[d1 ⏳]" {
		t.Fatalf("reactions: %v", dc.Reactions)
	}
	if got := dc.In(ch); !strings.Contains(got[len(got)-1].Content, "**pc** is off") {
		t.Fatalf("reply: %+v", got[len(got)-1])
	}
	b.OnInteraction(interaction(b, ch, discordgo.InteractionApplicationCommand, sub("pause")))
	b.OnInteraction(interaction(b, b.st.Control, discordgo.InteractionApplicationCommand, sub("start", opt("project", "blog"), opt("message", "Add an RSS feed"))))
	if len(dc.Edited) != 2 || !strings.HasPrefix(dc.Edited[0], "⏳ /crew pause: **pc** is off") || !strings.HasPrefix(dc.Edited[1], "⏳ A session in **blog**") {
		t.Fatalf("answers: %q", dc.Edited)
	}
	if dc.Named("add-an-rss-feed-new001") != nil {
		t.Fatal("a queued session got a channel")
	}

	// The machine is back: the queue ran.
	cr.mu.Lock()
	cr.offline = false
	cr.settled = []Settled{
		{Run: run, Key: "discord-d1", Kind: "message", Label: "your message"},
		{Kind: "start", Label: "session in blog", Err: "no team.yaml"},
		{Run: run, Kind: "act", Label: "/crew pause"},
	}
	cr.mu.Unlock()
	if err := b.Sync(); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(dc.Reactions) != "[d1 ⏳ d1 ✅]" {
		t.Fatalf("reactions: %v", dc.Reactions)
	}
	if got := dc.In(b.st.Control); !strings.Contains(got[len(got)-1].Content, "❌ The queued session in blog did not start: no team.yaml") {
		t.Fatalf("control: %+v", got[len(got)-1])
	}
	if got := dc.In(ch); !strings.Contains(got[len(got)-1].Content, "✅ Delivered: /crew pause") {
		t.Fatalf("channel: %+v", got[len(got)-1])
	}
}
