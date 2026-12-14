package discordbot

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"crew/internal/model"
)

// OperatorRole is the role whose members the bot obeys.
const OperatorRole = "crew operator"

// coordinator is the sender of crew's own notes in a session.
const coordinator = "coordinator"

// Options configure a Bot.
type Options struct {
	Guild     string // the server's id
	BotID     string // the bot's user id
	StatePath string // where the state is saved; empty: not saved
	Logf      func(format string, args ...any)
	Now       func() time.Time
}

// Bot mirrors crew sessions into a Discord server.
type Bot struct {
	dc   Discord
	crew Crew
	opt  Options

	// Set by Setup; read without the lock.
	owner    string
	operator string
	control  string
	pics     map[string]string // picture name → its address on Discord

	mu      sync.Mutex
	st      *State
	roles   []*discordgo.Role
	polled  map[string]time.Time
	hot     map[string]bool
	working map[string]bool // the session's supervisor is in a turn
	typed   map[string]time.Time
	failed  map[string]int // run → posting failures at its cursor
}

// New makes a bot; call Setup before Sync.
func New(dc Discord, crew Crew, st *State, opt Options) *Bot {
	if st == nil {
		st = newState()
	}
	if opt.Logf == nil {
		opt.Logf = func(string, ...any) {}
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	return &Bot{dc: dc, crew: crew, opt: opt, st: st, polled: map[string]time.Time{}, hot: map[string]bool{},
		working: map[string]bool{}, typed: map[string]time.Time{}, failed: map[string]int{}}
}

// Setup makes the operator role and the control channel if they are
// missing, forgets channels deleted by hand, and registers the commands.
func (b *Bot) Setup() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.st.Guild != b.opt.Guild {
		*b.st = *newState()
		b.st.Guild = b.opt.Guild
	}
	g, err := b.dc.Guild(b.opt.Guild)
	if err != nil {
		return fmt.Errorf("reading the server: %w", err)
	}
	b.owner = g.OwnerID
	if b.roles, err = b.dc.Roles(b.opt.Guild); err != nil {
		return fmt.Errorf("reading the server's roles: %w", err)
	}
	if err := b.forgetMissing(); err != nil {
		return err
	}
	if b.operator, err = b.role(OperatorRole, 0x5865F2); err != nil {
		return err
	}
	if b.st.ControlGroup == "" {
		ch, err := b.dc.CreateChannel(b.opt.Guild, discordgo.GuildChannelCreateData{Name: "crew", Type: discordgo.ChannelTypeGuildCategory,
			PermissionOverwrites: b.overwrites(false)})
		if err != nil {
			return fmt.Errorf("making the crew category: %w", err)
		}
		b.st.ControlGroup = ch.ID
	}
	if b.st.Control == "" {
		ch, err := b.dc.CreateChannel(b.opt.Guild, discordgo.GuildChannelCreateData{Name: "control", Type: discordgo.ChannelTypeGuildText,
			ParentID: b.st.ControlGroup, Topic: "Start and manage crew sessions: /crew start, /crew sessions, /crew projects",
			PermissionOverwrites: b.overwrites(false)})
		if err != nil {
			return fmt.Errorf("making the control channel: %w", err)
		}
		b.st.Control = ch.ID
		b.note(ch.ID, controlHelp)
	}
	b.st.Operator = b.operator
	b.control = b.st.Control
	b.pics = b.portraits()
	b.ownPicture()
	if err := b.dc.SetCommands(b.opt.Guild, Commands()); err != nil {
		return fmt.Errorf("registering the slash commands: %w", err)
	}
	return b.save()
}

const controlHelp = "**crew is connected.** Every project gets a category, and every session a channel in it: talk there and the session's supervisor answers; mention an agent's role (like @worker-1) to talk to that agent.\n\n" +
	"• `/crew start` — start a session in a project\n• `/crew sessions` — the open sessions\n• `/crew projects` — the projects crew knows\n" +
	"• `/crew status`, `/crew pr`, `/crew apply`, `/crew pause`, `/crew resume`, `/crew cancel`, `/crew end` — in a session's channel, or name the session\n\n" +
	"Only members with the **" + OperatorRole + "** role (and the server owner) can use crew here."

// forgetMissing drops channels that no longer exist, so they are made again.
func (b *Bot) forgetMissing() error {
	chans, err := b.dc.Channels(b.opt.Guild)
	if err != nil {
		return fmt.Errorf("reading the server's channels: %w", err)
	}
	have := map[string]bool{}
	for _, c := range chans {
		have[c.ID] = true
	}
	if !have[b.st.ControlGroup] {
		b.st.ControlGroup = ""
	}
	if !have[b.st.Control] {
		b.st.Control = ""
	}
	for _, p := range b.st.Projects {
		if !have[p.Category] {
			p.Category = ""
		}
		var ended []string
		for _, id := range p.Ended {
			if have[id] {
				ended = append(ended, id)
			}
		}
		p.Ended = ended
	}
	for id, s := range b.st.Sessions {
		if !have[s.Channel] {
			delete(b.st.Sessions, id)
		}
	}
	return nil
}

// role returns the id of the role with the name, making it if needed.
func (b *Bot) role(name string, color int) (string, error) {
	if id := b.st.Roles[name]; id != "" {
		for _, r := range b.roles {
			if r.ID == id {
				return id, nil
			}
		}
	}
	for _, r := range b.roles {
		if r.Name == name {
			b.st.Roles[name] = r.ID
			return r.ID, nil
		}
	}
	yes := true
	r, err := b.dc.CreateRole(b.opt.Guild, &discordgo.RoleParams{Name: name, Color: &color, Mentionable: &yes})
	if err != nil {
		return "", fmt.Errorf("making the role %s: %w", name, err)
	}
	b.roles = append(b.roles, r)
	b.st.Roles[name] = r.ID
	return r.ID, nil
}

// roleName is the agent a role stands for.
func (b *Bot) roleName(id string) string {
	for name, rid := range b.st.Roles {
		if rid == id && name != OperatorRole {
			return name
		}
	}
	return ""
}

const (
	viewPerms = discordgo.PermissionViewChannel | discordgo.PermissionReadMessageHistory
	talkPerms = discordgo.PermissionSendMessages | discordgo.PermissionSendMessagesInThreads |
		discordgo.PermissionAddReactions | discordgo.PermissionUseSlashCommands |
		discordgo.PermissionAttachFiles | discordgo.PermissionEmbedLinks
	botPerms = viewPerms | talkPerms | discordgo.PermissionManageChannels | discordgo.PermissionManageWebhooks |
		discordgo.PermissionManageThreads | discordgo.PermissionCreatePublicThreads
)

// overwrites hide a crew channel from everyone but operators and the bot;
// readOnly ones let operators read but not write.
func (b *Bot) overwrites(readOnly bool) []*discordgo.PermissionOverwrite {
	ops := &discordgo.PermissionOverwrite{ID: b.operator, Type: discordgo.PermissionOverwriteTypeRole, Allow: viewPerms | talkPerms}
	if readOnly {
		ops.Allow, ops.Deny = viewPerms, talkPerms
	}
	out := []*discordgo.PermissionOverwrite{
		{ID: b.opt.Guild, Type: discordgo.PermissionOverwriteTypeRole, Deny: discordgo.PermissionViewChannel},
	}
	if b.operator != "" {
		out = append(out, ops)
	}
	if b.opt.BotID != "" {
		out = append(out, &discordgo.PermissionOverwrite{ID: b.opt.BotID, Type: discordgo.PermissionOverwriteTypeMember, Allow: botPerms})
	}
	return out
}

func (b *Bot) save() error {
	if b.opt.StatePath == "" {
		return nil
	}
	return b.st.Save(b.opt.StatePath)
}

// ---- syncing ---------------------------------------------------------------

// Sync opens channels for new sessions, posts what happened in each since
// the last pass, and archives sessions that ended. Call it every couple of
// seconds.
func (b *Bot) Sync() error {
	list, err := b.crew.Sessions()
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, s := range list {
		ss := b.st.Sessions[s.ID]
		if ss == nil {
			if s.Status.Terminal() {
				continue // ended before the bot saw it
			}
			if ss, err = b.open(s); err != nil {
				b.opt.Logf("discord: session %s: %v", s.ID, err)
				continue
			}
		}
		if ss.Archived {
			continue
		}
		if b.due(s) {
			if ss.Kinds == nil {
				b.learnKinds(s.ID, ss)
			}
			if err := b.pump(s, ss); err != nil {
				b.opt.Logf("discord: session %s: %v", s.ID, err)
				continue
			}
		}
		if s.Status.Terminal() {
			if err := b.archive(s, ss); err != nil {
				b.opt.Logf("discord: archiving session %s: %v", s.ID, err)
			}
			continue
		}
		b.typing(s, ss)
	}
	if q, ok := b.crew.(Queue); ok {
		for _, s := range q.Settled() {
			b.report(s)
		}
	}
	return b.save()
}

// report says how queued work went once its machine ran it. A session that
// was started opens its channel like any other, so only a failure is told.
func (b *Bot) report(s Settled) {
	if s.Kind == "start" {
		if s.Err != "" && b.st.Control != "" {
			b.note(b.st.Control, "❌ The queued "+s.Label+" did not start: "+s.Err)
		}
		return
	}
	ss := b.st.Sessions[s.Run]
	if ss == nil || ss.Archived {
		return
	}
	b.hot[s.Run] = true
	mark := "✅"
	if s.Err != "" {
		mark = "❌"
	}
	if s.Kind == "message" && strings.HasPrefix(s.Key, keyPrefix) {
		if err := b.dc.React(ss.Channel, strings.TrimPrefix(s.Key, keyPrefix), mark); err == nil && s.Err == "" {
			return
		}
	}
	text := mark + " Delivered: " + s.Label
	if s.Err != "" {
		text = mark + " " + s.Label + " failed: " + s.Err
	}
	b.note(ss.Channel, text)
}

// due says whether to read a session's events now: every pass while a
// runner serves it, every 20 seconds otherwise.
func (b *Bot) due(s Session) bool {
	now := b.opt.Now()
	every := 20 * time.Second
	if s.Live {
		every = 0
	}
	if b.hot[s.ID] || s.Status.Terminal() || now.Sub(b.polled[s.ID]) >= every {
		b.polled[s.ID] = now
		delete(b.hot, s.ID)
		return true
	}
	return false
}

// typing shows "is typing" while the session's supervisor is in a turn.
func (b *Bot) typing(s Session, ss *SessionState) {
	if !b.working[s.ID] || !s.Live {
		return
	}
	now := b.opt.Now()
	if now.Sub(b.typed[s.ID]) < 8*time.Second {
		return
	}
	b.typed[s.ID] = now
	_ = b.dc.Typing(ss.Channel)
}

// repoKey compares repository paths.
func repoKey(p string) string {
	p = filepath.Clean(p)
	if runtime.GOOS == "windows" {
		p = strings.ToLower(p)
	}
	return p
}

// project returns the state of a repository's categories.
func (b *Bot) project(repo string) *ProjectState {
	key := repoKey(repo)
	if p := b.st.Projects[key]; p != nil {
		return p
	}
	name := filepath.Base(repo)
	if list, err := b.crew.Projects(); err == nil {
		for _, p := range list {
			if repoKey(p.Repo) == key {
				name = p.Name
			}
		}
	}
	p := &ProjectState{Name: name, Repo: repo}
	b.st.Projects[key] = p
	return p
}

// category returns a project's category for open sessions.
func (b *Bot) category(repo string) (string, error) {
	p := b.project(repo)
	if p.Category == "" {
		ch, err := b.dc.CreateChannel(b.opt.Guild, discordgo.GuildChannelCreateData{Name: p.Name, Type: discordgo.ChannelTypeGuildCategory,
			PermissionOverwrites: b.overwrites(false)})
		if err != nil {
			return "", fmt.Errorf("making the %s category: %w", p.Name, err)
		}
		p.Category = ch.ID
	}
	return p.Category, nil
}

// endedCategory returns a project's category for ended sessions, starting
// another when the last is full (Discord allows 50 channels in one).
func (b *Bot) endedCategory(repo string) (string, error) {
	p := b.project(repo)
	if n := len(p.Ended); n > 0 {
		chans, err := b.dc.Channels(b.opt.Guild)
		if err != nil {
			return "", err
		}
		in := 0
		for _, c := range chans {
			if c.ParentID == p.Ended[n-1] {
				in++
			}
		}
		if in < 50 {
			return p.Ended[n-1], nil
		}
	}
	name := p.Name + " · ended"
	if n := len(p.Ended); n > 0 {
		name = fmt.Sprintf("%s %d", name, n+1)
	}
	ch, err := b.dc.CreateChannel(b.opt.Guild, discordgo.GuildChannelCreateData{Name: name, Type: discordgo.ChannelTypeGuildCategory,
		PermissionOverwrites: b.overwrites(true)})
	if err != nil {
		return "", fmt.Errorf("making the %s category: %w", name, err)
	}
	p.Ended = append(p.Ended, ch.ID)
	return ch.ID, nil
}

// open makes a session's channel and webhook, posts the conversation so far
// and what waits for the operator, and announces it in #control.
func (b *Bot) open(s Session) (*SessionState, error) {
	snap, err := b.crew.Snapshot(s.ID)
	if err != nil {
		return nil, err
	}
	cat, err := b.category(s.Repo)
	if err != nil {
		return nil, err
	}
	var agents []string
	for _, a := range snap.Agents {
		agents = append(agents, a.Name)
		if _, err := b.role(a.Name, roleColor(a.Name)); err != nil {
			return nil, err
		}
	}
	topic := fmt.Sprintf("Session with %s · %s · your messages go to %s; mention an agent's role to talk to it", s.Lead, s.ID, s.Lead)
	ch, err := b.dc.CreateChannel(b.opt.Guild, discordgo.GuildChannelCreateData{Name: channelName(s), Type: discordgo.ChannelTypeGuildText,
		ParentID: cat, Topic: topic, PermissionOverwrites: b.overwrites(false)})
	if err != nil {
		return nil, fmt.Errorf("making the channel: %w", err)
	}
	hook, err := b.dc.CreateWebhook(ch.ID, "crew", "")
	if err != nil {
		return nil, fmt.Errorf("making the channel's webhook: %w", err)
	}
	ss := &SessionState{Repo: s.Repo, Lead: s.Lead, Agents: agents, Kinds: kinds(snap.Agents), Channel: ch.ID, Webhook: hook.ID, Token: hook.Token,
		Cursor: snap.LastSeq, Cards: map[string]string{}, Asks: map[string]string{}}
	b.st.Sessions[s.ID] = ss

	var others []string
	for _, a := range agents {
		if a != s.Lead {
			others = append(others, "<@&"+b.st.Roles[a]+">")
		}
	}
	intro := fmt.Sprintf("**%s** — a session with **%s** in **%s**.\nWhat you write here goes to %s.", clip(s.Title, 200), s.Lead, b.project(s.Repo).Name, s.Lead)
	if len(others) > 0 {
		intro += " Mention " + strings.Join(others, ", ") + " to talk to another agent."
	}
	if snap.Run != nil && snap.Run.Branch != "" {
		intro += fmt.Sprintf("\nThe work builds on `%s`. `/crew pr` opens a draft pull request; `/crew end` ends the session.", snap.Run.Branch)
	}
	b.note(ch.ID, intro)
	conv := snap.Conversation
	if len(conv) > 25 {
		b.note(ch.ID, fmt.Sprintf("_%d earlier messages are in crew._", len(conv)-25))
		conv = conv[len(conv)-25:]
	}
	for _, m := range conv {
		if err := b.message(ss, m, true); err != nil {
			return ss, err
		}
	}
	for _, p := range snap.Plans {
		if p.Status == "proposed" {
			_ = b.hook(ss, p.Author, planText(p))
		}
	}
	for _, q := range snap.Questions {
		if q.Addressee == model.HumanName && q.Status == model.QuestionOpen {
			_ = b.question(s.ID, ss, q.ID, q.Asker, q.Text)
		}
	}
	for _, ap := range snap.Approvals {
		if ap.Status == model.ApprovalPending {
			_ = b.approval(s.ID, ss, ap)
		}
	}
	if b.st.Control != "" {
		b.note(b.st.Control, fmt.Sprintf("🆕 **%s** — %s in **%s**: <#%s>", clip(s.Title, 200), s.Lead, b.project(s.Repo).Name, ch.ID))
	}
	return ss, nil
}

// archive moves an ended session's channel to the project's ended
// category, where operators can read it but not write.
func (b *Bot) archive(s Session, ss *SessionState) error {
	cat, err := b.endedCategory(ss.Repo)
	if err != nil {
		return err
	}
	if _, err := b.dc.EditChannel(ss.Channel, &discordgo.ChannelEdit{ParentID: cat, PermissionOverwrites: b.overwrites(true)}); err != nil {
		return err
	}
	how := "ended"
	switch s.Status {
	case model.RunFailed:
		how = "stopped with a failure"
	case model.RunCancelled:
		how = "was cancelled"
	}
	b.note(ss.Channel, "This session "+how+". The channel stays here, read-only; start another with `/crew start` in <#"+b.st.Control+">.")
	if b.st.Control != "" {
		b.note(b.st.Control, fmt.Sprintf("Session **%s** %s: <#%s>", clip(s.Title, 200), how, ss.Channel))
	}
	ss.Archived = true
	ss.Asks = nil
	delete(b.working, s.ID)
	return nil
}

// pump posts a session's events since its cursor.
func (b *Bot) pump(s Session, ss *SessionState) error {
	for round := 0; round < 4; round++ {
		evs, err := b.crew.Events(s.ID, ss.Cursor)
		if err != nil {
			return err
		}
		var lines []string
		for _, ev := range evs {
			if err := b.event(s, ss, ev, &lines); err != nil {
				// Try again next pass; after three tries, skip the event.
				if b.failed[s.ID]++; b.failed[s.ID] < 3 {
					b.activity(ss, lines)
					return err
				}
				b.opt.Logf("discord: session %s: skipping event %d: %v", s.ID, ev.Seq, err)
			}
			b.failed[s.ID] = 0
			ss.Cursor = ev.Seq
		}
		b.activity(ss, lines)
		if len(evs) < 500 {
			return nil
		}
	}
	return nil
}

// event posts one event.
func (b *Bot) event(s Session, ss *SessionState, ev *model.Event, lines *[]string) error {
	switch ev.Type {
	case model.EvMessage:
		var m model.Message
		if json.Unmarshal(ev.Payload, &m) != nil {
			return nil
		}
		return b.message(ss, &m, false)
	case model.EvPlanProposed:
		var p model.Plan
		if json.Unmarshal(ev.Payload, &p) != nil {
			return nil
		}
		return b.hook(ss, p.Author, planText(&p))
	case model.EvQuestion:
		var q model.Question
		if json.Unmarshal(ev.Payload, &q) != nil || q.Addressee != model.HumanName || q.Status != model.QuestionOpen {
			return nil
		}
		return b.question(s.ID, ss, q.ID, q.Asker, q.Text)
	case model.EvQuestionAnswered:
		var p struct {
			ID     string `json:"question_id"`
			Answer string `json:"answer"`
		}
		_ = json.Unmarshal(ev.Payload, &p)
		return b.closeCard(ss, "q:"+p.ID, fmt.Sprintf("✅ Answered by %s: %s", who(ev.Actor), clip(p.Answer, 300)))
	case model.EvApprovalRequest:
		var ap model.Approval
		if json.Unmarshal(ev.Payload, &ap) != nil || ap.Status != model.ApprovalPending {
			return nil
		}
		return b.approval(s.ID, ss, &ap)
	case model.EvApprovalDecided:
		var p struct {
			ID     string `json:"approval_id"`
			Status string `json:"status"`
			Note   string `json:"note"`
		}
		_ = json.Unmarshal(ev.Payload, &p)
		text := fmt.Sprintf("✅ Approved by %s", who(ev.Actor))
		if p.Status != string(model.ApprovalApproved) {
			text = fmt.Sprintf("❌ %s by %s", titleCase(p.Status), who(ev.Actor))
		}
		if strings.TrimSpace(p.Note) != "" {
			text += ": " + clip(p.Note, 300)
		}
		return b.closeCard(ss, "a:"+p.ID, text)
	case model.EvTurnStarted, model.EvTurnEnded:
		if ev.Actor == ss.Lead {
			b.working[s.ID] = ev.Type == model.EvTurnStarted
		}
	case model.EvRunStatus:
		b.note(ss.Channel, "ℹ️ "+ev.Summary)
	default:
		if activity(ev.Type) && ev.Summary != "" {
			*lines = append(*lines, ev.Summary)
		}
	}
	return nil
}

// who names an actor for the operator.
func who(actor string) string {
	if actor == model.HumanName || actor == "" {
		return "you"
	}
	return actor
}

func titleCase(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// message posts a crew message under its sender's name. Messages the bot
// wrote into crew are already in the channel.
func (b *Bot) message(ss *SessionState, m *model.Message, history bool) error {
	if !history && strings.HasPrefix(m.IdempotencyKey, keyPrefix) {
		return nil
	}
	if m.Type == model.MsgDecision {
		return nil // the approval card shows it
	}
	if !history && m.Type == model.MsgQuestion && m.Recipient == model.HumanName {
		return nil // the question card shows it
	}
	name, text := m.Sender, m.Body
	switch {
	case m.Sender == model.HumanName:
		name = "you (crew app)"
		if m.Recipient != ss.Lead {
			text = "→ **" + m.Recipient + "**\n" + text
		}
	case m.Sender == coordinator || m.Type == model.MsgSystem:
		name = "crew"
	case m.Recipient != model.HumanName:
		text = "→ **" + m.Recipient + "**\n" + text
	}
	return b.hook(ss, name, text)
}

// hook posts text through the session's webhook under a name, with the
// picture the crew app shows for it.
func (b *Bot) hook(ss *SessionState, name, text string) error {
	for _, part := range split(text, maxContent) {
		p := &discordgo.WebhookParams{Content: part, Username: hookName(name), AvatarURL: b.avatar(ss, name),
			AllowedMentions: &discordgo.MessageAllowedMentions{}}
		_, err := b.dc.ExecuteWebhook(ss.Webhook, ss.Token, p)
		if unknownWebhook(err) {
			// Deleted by hand: make another.
			hook, herr := b.dc.CreateWebhook(ss.Channel, "crew", "")
			if herr != nil {
				return herr
			}
			ss.Webhook, ss.Token = hook.ID, hook.Token
			_, err = b.dc.ExecuteWebhook(ss.Webhook, ss.Token, p)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func unknownWebhook(err error) bool {
	var re *discordgo.RESTError
	return errors.As(err, &re) && re.Message != nil && re.Message.Code == discordgo.ErrCodeUnknownWebhook
}

// note posts the bot's own text, mentioning no one.
func (b *Bot) note(channel, text string) {
	for _, part := range split(text, maxContent) {
		if _, err := b.dc.Send(channel, &discordgo.MessageSend{Content: part, AllowedMentions: &discordgo.MessageAllowedMentions{}}); err != nil {
			b.opt.Logf("discord: posting in %s: %v", channel, err)
			return
		}
	}
}

// activity posts lines in the session's activity thread.
func (b *Bot) activity(ss *SessionState, lines []string) {
	if len(lines) == 0 {
		return
	}
	for _, part := range split(strings.Join(lines, "\n"), maxContent) {
		if ss.Thread == "" {
			t, err := b.dc.StartThread(ss.Channel, &discordgo.ThreadStart{Name: "activity", AutoArchiveDuration: 10080, Type: discordgo.ChannelTypeGuildPublicThread})
			if err != nil {
				b.opt.Logf("discord: making the activity thread: %v", err)
				return
			}
			ss.Thread = t.ID
		}
		if _, err := b.dc.Send(ss.Thread, &discordgo.MessageSend{Content: part, AllowedMentions: &discordgo.MessageAllowedMentions{}}); err != nil {
			ss.Thread = "" // gone: the next batch starts another
			b.opt.Logf("discord: posting activity: %v", err)
			return
		}
	}
}

// question posts a question for the operator with an Answer button.
func (b *Bot) question(run string, ss *SessionState, id, asker, text string) error {
	key := "q:" + id
	if ss.Cards[key] != "" {
		return nil
	}
	msg, err := b.dc.Send(ss.Channel, &discordgo.MessageSend{
		Content: fmt.Sprintf("<@&%s> **%s** asks:", b.operator, asker),
		Embeds: []*discordgo.MessageEmbed{{Description: clip(text, 4000), Color: roleColor(asker),
			Footer: &discordgo.MessageEmbedFooter{Text: "Reply to this message, or press Answer"}}},
		Components:      []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.Button{Label: "Answer", Style: discordgo.PrimaryButton, CustomID: "ans|" + run + "|" + id}}}},
		AllowedMentions: &discordgo.MessageAllowedMentions{Roles: []string{b.operator}},
	})
	if err != nil {
		return err
	}
	if ss.Cards == nil {
		ss.Cards = map[string]string{}
	}
	if ss.Asks == nil {
		ss.Asks = map[string]string{}
	}
	ss.Cards[key] = msg.ID
	ss.Asks[msg.ID] = id
	return nil
}

// approval posts an approval request with Approve and Reject buttons.
func (b *Bot) approval(run string, ss *SessionState, ap *model.Approval) error {
	key := "a:" + ap.ID
	if ss.Cards[key] != "" {
		return nil
	}
	desc := ""
	switch ap.Kind {
	case model.ApprovePlan:
		desc = "The plan is above. Approve it and the team starts; reject it with what should change."
	default:
		desc = clip(ap.Action+" "+ap.Target, 1000)
		if len(ap.Args) > 0 && string(ap.Args) != "null" {
			desc += "\n```json\n" + clip(string(ap.Args), 1500) + "\n```"
		}
	}
	msg, err := b.dc.Send(ss.Channel, &discordgo.MessageSend{
		Content: fmt.Sprintf("<@&%s> **%s** needs your approval:", b.operator, ap.Requester),
		Embeds:  []*discordgo.MessageEmbed{{Title: approvalTitle(ap), Description: desc, Color: 0xFAA61A}},
		Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "Approve", Style: discordgo.SuccessButton, CustomID: "ok|" + run + "|" + ap.ID},
			discordgo.Button{Label: "Reject…", Style: discordgo.DangerButton, CustomID: "no|" + run + "|" + ap.ID},
		}}},
		AllowedMentions: &discordgo.MessageAllowedMentions{Roles: []string{b.operator}},
	})
	if err != nil {
		return err
	}
	if ss.Cards == nil {
		ss.Cards = map[string]string{}
	}
	ss.Cards[key] = msg.ID
	return nil
}

// closeCard says how a question or approval card was settled and removes
// its buttons; the card's text stays.
func (b *Bot) closeCard(ss *SessionState, key, text string) error {
	id := ss.Cards[key]
	if id == "" {
		return nil
	}
	none := []discordgo.MessageComponent{}
	_, err := b.dc.Edit(&discordgo.MessageEdit{Channel: ss.Channel, ID: id, Content: &text, Components: &none,
		AllowedMentions: &discordgo.MessageAllowedMentions{}})
	delete(ss.Cards, key)
	for m, q := range ss.Asks {
		if m == id || "q:"+q == key {
			delete(ss.Asks, m)
		}
	}
	return err
}
