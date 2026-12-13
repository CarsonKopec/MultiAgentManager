package discordbot

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/bwmarrin/discordgo"

	"crew/internal/model"
)

// Commands are the bot's slash commands: /crew and its subcommands.
func Commands() []*discordgo.ApplicationCommand {
	session := func() *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: "session",
			Description: "The session; this channel's when left out", Autocomplete: true}
	}
	sub := func(name, desc string, opts ...*discordgo.ApplicationCommandOption) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionSubCommand, Name: name, Description: desc, Options: opts}
	}
	return []*discordgo.ApplicationCommand{{
		Name:        "crew",
		Description: "Talk to and manage crew sessions",
		Options: []*discordgo.ApplicationCommandOption{
			sub("start", "Start a session with a project's supervisor",
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: "project", Description: "The project", Required: true, Autocomplete: true},
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: "message", Description: "What to say first"},
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: "supervisor", Description: "Which supervisor; the team's first when left out", Autocomplete: true}),
			sub("sessions", "List the open sessions"),
			sub("projects", "List the projects crew knows"),
			sub("status", "Show where a session is", session()),
			sub("pr", "Open or update the session's draft pull request", session()),
			sub("apply", "Apply the session's reviewed work to your checkout", session()),
			sub("pause", "Pause a session: no new turns start", session()),
			sub("resume", "Resume a paused or stuck session", session()),
			sub("cancel", "Stop the request the team is working on", session()),
			sub("end", "End a session", session()),
		},
	}}
}

// actions maps commands to the crew API methods they run.
var actions = map[string]string{"pr": "publish", "apply": "apply", "pause": "pause", "resume": "resume", "cancel": "cancel", "end": "end_session"}

// allowed says whether a member may use crew: the server owner and members
// with the operator role.
func (b *Bot) allowed(m *discordgo.Member, userID string) bool {
	if userID != "" && userID == b.owner {
		return true
	}
	if m == nil || b.operator == "" {
		return false
	}
	for _, r := range m.Roles {
		if r == b.operator {
			return true
		}
	}
	return false
}

// byChannel finds the session a channel (or its activity thread) shows.
func (b *Bot) byChannel(id string) (string, *SessionState) {
	for run, s := range b.st.Sessions {
		if s.Channel == id || (s.Thread != "" && s.Thread == id) {
			return run, s
		}
	}
	return "", nil
}

var roleMention = regexp.MustCompile(`<@&(\w+)>`)

// OnMessage delivers an operator's message in a session channel to the
// session: to the agent whose role it mentions, else to the supervisor. A
// reply to a question card answers the question.
func (b *Bot) OnMessage(m *discordgo.Message) {
	if m.Author == nil || m.Author.Bot || m.WebhookID != "" || m.GuildID != b.opt.Guild {
		return
	}
	b.mu.Lock()
	run, ss := b.byChannel(m.ChannelID)
	var lead, qid string
	var agents []string
	var archived bool
	mentioned := map[string]string{} // role id → agent
	if ss != nil {
		lead, agents, archived = ss.Lead, ss.Agents, ss.Archived
		if m.MessageReference != nil {
			qid = ss.Asks[m.MessageReference.MessageID]
		}
		for _, id := range m.MentionRoles {
			mentioned[id] = b.roleName(id)
		}
	}
	b.mu.Unlock()
	switch {
	case ss == nil:
		return
	case !b.allowed(m.Member, m.Author.ID):
		_ = b.dc.React(m.ChannelID, m.ID, "🔒")
		return
	case archived:
		b.reply(m, "This session has ended. Start another with `/crew start`.")
		return
	}
	to := lead
	for _, id := range m.MentionRoles {
		name := mentioned[id]
		if name == "" {
			continue
		}
		if !contains(agents, name) {
			b.reply(m, fmt.Sprintf("**%s** is not on this session's team (%s).", name, strings.Join(agents, ", ")))
			return
		}
		to = name
		break
	}
	text := strings.TrimSpace(roleMention.ReplaceAllStringFunc(m.Content, func(s string) string {
		if name := mentioned[roleMention.FindStringSubmatch(s)[1]]; name != "" {
			return ""
		}
		return s
	}))
	for _, a := range m.Attachments {
		text += fmt.Sprintf("\n[attached: %s](%s)", a.Filename, a.URL)
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	key := keyPrefix + m.ID
	var err error
	if qid != "" {
		err = b.crew.Reply(run, qid, text, key)
	} else {
		err = b.crew.Say(run, to, text, key)
	}
	var q *Queued
	if errors.As(err, &q) {
		_ = b.dc.React(m.ChannelID, m.ID, "⏳")
		b.reply(m, "⏳ "+q.Error()+".")
		return
	}
	if err != nil {
		b.reply(m, "That did not reach crew: "+err.Error())
		return
	}
	_ = b.dc.React(m.ChannelID, m.ID, "✅")
	b.mu.Lock()
	b.hot[run] = true
	b.mu.Unlock()
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// reply answers a message in its channel.
func (b *Bot) reply(m *discordgo.Message, text string) {
	_, _ = b.dc.Send(m.ChannelID, &discordgo.MessageSend{Content: text, Reference: m.Reference(),
		AllowedMentions: &discordgo.MessageAllowedMentions{}})
}

// OnInteraction handles slash commands, their autocompletion, and the
// buttons and forms on question and approval cards.
func (b *Bot) OnInteraction(i *discordgo.Interaction) {
	if i.GuildID != b.opt.Guild {
		return
	}
	userID := ""
	if i.Member != nil && i.Member.User != nil {
		userID = i.Member.User.ID
	}
	if !b.allowed(i.Member, userID) {
		if i.Type == discordgo.InteractionApplicationCommandAutocomplete {
			_ = b.dc.Respond(i, &discordgo.InteractionResponse{Type: discordgo.InteractionApplicationCommandAutocompleteResult,
				Data: &discordgo.InteractionResponseData{Choices: []*discordgo.ApplicationCommandOptionChoice{}}})
			return
		}
		b.respond(i, "You need the **"+OperatorRole+"** role to use crew here.", true)
		return
	}
	switch i.Type {
	case discordgo.InteractionApplicationCommandAutocomplete:
		b.autocomplete(i)
	case discordgo.InteractionApplicationCommand:
		b.command(i, userID)
	case discordgo.InteractionMessageComponent:
		b.component(i)
	case discordgo.InteractionModalSubmit:
		b.modal(i)
	}
}

func (b *Bot) respond(i *discordgo.Interaction, text string, private bool) {
	d := &discordgo.InteractionResponseData{Content: text, AllowedMentions: &discordgo.MessageAllowedMentions{}}
	if private {
		d.Flags = discordgo.MessageFlagsEphemeral
	}
	_ = b.dc.Respond(i, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseChannelMessageWithSource, Data: d})
}

// later acknowledges an interaction whose answer takes a while; finish
// sends the answer.
func (b *Bot) later(i *discordgo.Interaction, private bool) {
	d := &discordgo.InteractionResponseData{}
	if private {
		d.Flags = discordgo.MessageFlagsEphemeral
	}
	_ = b.dc.Respond(i, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseDeferredChannelMessageWithSource, Data: d})
}

func (b *Bot) finish(i *discordgo.Interaction, text string) {
	text = clip(text, maxContent)
	_ = b.dc.EditResponse(i, &discordgo.WebhookEdit{Content: &text, AllowedMentions: &discordgo.MessageAllowedMentions{}})
}

// options returns a subcommand's name and its options by name.
func options(i *discordgo.Interaction) (string, map[string]*discordgo.ApplicationCommandInteractionDataOption) {
	data := i.ApplicationCommandData()
	opts := map[string]*discordgo.ApplicationCommandInteractionDataOption{}
	if data.Name != "crew" || len(data.Options) == 0 {
		return "", opts
	}
	sub := data.Options[0]
	for _, o := range sub.Options {
		opts[o.Name] = o
	}
	return sub.Name, opts
}

func str(opts map[string]*discordgo.ApplicationCommandInteractionDataOption, name string) string {
	if o := opts[name]; o != nil {
		if s, ok := o.Value.(string); ok {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

// findProject matches a project by name or path.
func (b *Bot) findProject(v string) (*Project, error) {
	list, err := b.crew.Projects()
	if err != nil {
		return nil, err
	}
	for _, p := range list {
		if strings.EqualFold(p.Name, v) || repoKey(p.Repo) == repoKey(v) {
			return &p, nil
		}
	}
	var names []string
	for _, p := range list {
		names = append(names, p.Name)
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("crew knows no project yet; add one in the crew app or run crew in a repository first")
	}
	return nil, fmt.Errorf("no project named %q (%s)", v, strings.Join(names, ", "))
}

func (b *Bot) autocomplete(i *discordgo.Interaction) {
	_, opts := options(i)
	var focused *discordgo.ApplicationCommandInteractionDataOption
	for _, o := range opts {
		if o.Focused {
			focused = o
		}
	}
	var choices []*discordgo.ApplicationCommandOptionChoice
	add := func(name, value string) {
		if len(choices) < 25 {
			choices = append(choices, &discordgo.ApplicationCommandOptionChoice{Name: clip(name, 100), Value: value})
		}
	}
	typed := ""
	if focused != nil {
		typed, _ = focused.Value.(string)
		typed = strings.ToLower(strings.TrimSpace(typed))
	}
	match := func(s string) bool { return typed == "" || strings.Contains(strings.ToLower(s), typed) }
	if focused != nil {
		switch focused.Name {
		case "project":
			if list, err := b.crew.Projects(); err == nil {
				for _, p := range list {
					if match(p.Name) {
						add(p.Name, p.Name)
					}
				}
			}
		case "supervisor":
			if p, err := b.findProject(str(opts, "project")); err == nil {
				if list, err := b.crew.Supervisors(p.Repo); err == nil {
					for _, s := range list {
						if match(s) {
							add(s, s)
						}
					}
				}
			}
		case "session":
			if list, err := b.crew.Sessions(); err == nil {
				for _, s := range list {
					if !s.Status.Terminal() && match(s.Title+" "+s.ID) {
						add(s.Title+" · "+s.Lead, s.ID)
					}
				}
			}
		}
	}
	if choices == nil {
		choices = []*discordgo.ApplicationCommandOptionChoice{}
	}
	_ = b.dc.Respond(i, &discordgo.InteractionResponse{Type: discordgo.InteractionApplicationCommandAutocompleteResult,
		Data: &discordgo.InteractionResponseData{Choices: choices}})
}

// target is the session a command names, or the channel's.
func (b *Bot) target(i *discordgo.Interaction, opts map[string]*discordgo.ApplicationCommandInteractionDataOption) (string, error) {
	if v := str(opts, "session"); v != "" {
		return v, nil
	}
	b.mu.Lock()
	run, _ := b.byChannel(i.ChannelID)
	b.mu.Unlock()
	if run == "" {
		return "", fmt.Errorf("name the session, or use the command in its channel")
	}
	return run, nil
}

func (b *Bot) command(i *discordgo.Interaction, userID string) {
	name, opts := options(i)
	switch name {
	case "start":
		b.start(i, opts)
	case "sessions":
		b.respond(i, b.sessionList(), true)
	case "projects":
		b.respond(i, b.projectList(), true)
	case "status":
		run, err := b.target(i, opts)
		if err != nil {
			b.respond(i, err.Error(), true)
			return
		}
		b.later(i, true)
		b.finish(i, b.status(run))
	default:
		method := actions[name]
		if method == "" {
			b.respond(i, "Unknown command.", true)
			return
		}
		run, err := b.target(i, opts)
		if err != nil {
			b.respond(i, err.Error(), true)
			return
		}
		b.later(i, false)
		said, err := b.crew.Act(run, method)
		var q *Queued
		if errors.As(err, &q) {
			b.finish(i, "⏳ /crew "+name+": "+q.Error()+".")
			return
		}
		if err != nil {
			b.finish(i, "That did not work: "+err.Error())
			return
		}
		b.mu.Lock()
		b.hot[run] = true
		b.mu.Unlock()
		b.finish(i, done(name, said, userID))
	}
}

// done says what a command did.
func done(name, said, userID string) string {
	by := " by <@" + userID + ">"
	if userID == "" {
		by = ""
	}
	if strings.TrimSpace(said) != "" {
		return said
	}
	switch name {
	case "pause":
		return "⏸️ Paused" + by + "; no new turns start until `/crew resume`."
	case "resume":
		return "▶️ Resumed" + by + "."
	case "cancel":
		return "⏹️ Cancelling the current request" + by + "."
	case "end":
		return "Session ended" + by + "."
	case "apply":
		return "Applied the reviewed work to your checkout."
	case "pr":
		return "Opening the draft pull request…"
	}
	return "Done."
}

func (b *Bot) start(i *discordgo.Interaction, opts map[string]*discordgo.ApplicationCommandInteractionDataOption) {
	p, err := b.findProject(str(opts, "project"))
	if err != nil {
		b.respond(i, err.Error(), true)
		return
	}
	b.later(i, false)
	run, warnings, err := b.crew.Start(p.Repo, str(opts, "supervisor"), str(opts, "message"))
	var q *Queued
	if errors.As(err, &q) {
		b.finish(i, "⏳ A session in **"+p.Name+"**: "+q.Error()+". Its channel appears when it starts.")
		return
	}
	if err != nil {
		b.finish(i, "Could not start a session in **"+p.Name+"**: "+err.Error())
		return
	}
	if err := b.Sync(); err != nil {
		b.opt.Logf("discord: %v", err)
	}
	b.mu.Lock()
	ch := ""
	if ss := b.st.Sessions[run]; ss != nil {
		ch = ss.Channel
	}
	b.mu.Unlock()
	text := "Started a session in **" + p.Name + "**"
	if ch != "" {
		text += ": <#" + ch + ">"
	} else {
		text += " (" + run + "); its channel appears shortly."
	}
	for _, w := range warnings {
		text += "\n⚠️ " + w
	}
	b.finish(i, text)
}

func (b *Bot) sessionList() string {
	list, err := b.crew.Sessions()
	if err != nil {
		return "Could not list the sessions: " + err.Error()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	groups := map[string][]string{}
	for _, s := range list {
		if s.Status.Terminal() {
			continue
		}
		where := s.ID
		if ss := b.st.Sessions[s.ID]; ss != nil {
			where = "<#" + ss.Channel + ">"
		}
		state := string(s.Status)
		if !s.Live && s.Status == model.RunRunning {
			state = "idle"
		}
		name := b.project(s.Repo).Name
		groups[name] = append(groups[name], fmt.Sprintf("• **%s** — %s · %s · %s", clip(s.Title, 80), s.Lead, state, where))
	}
	if len(groups) == 0 {
		return "No open sessions. Start one with `/crew start`."
	}
	var names []string
	for n := range groups {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []string
	for _, n := range names {
		out = append(out, "**"+n+"**\n"+strings.Join(groups[n], "\n"))
	}
	return clip(strings.Join(out, "\n\n"), maxContent)
}

func (b *Bot) projectList() string {
	list, err := b.crew.Projects()
	if err != nil {
		return "Could not list the projects: " + err.Error()
	}
	if len(list) == 0 {
		return "crew knows no project yet; add one in the crew app or run crew in a repository."
	}
	var out []string
	for _, p := range list {
		out = append(out, fmt.Sprintf("• **%s** — `%s`", p.Name, p.Repo))
	}
	return clip(strings.Join(out, "\n"), maxContent)
}

// status summarizes a session.
func (b *Bot) status(run string) string {
	snap, err := b.crew.Snapshot(run)
	if err != nil {
		return "Could not read the session: " + err.Error()
	}
	r := snap.Run
	if r == nil {
		return "No such session."
	}
	var cur *model.Task
	done, total := 0, 0
	for _, t := range snap.Tasks {
		if t.Kind == model.KindPlan && t.ParentID == "" {
			cur = t
		}
	}
	for _, t := range snap.Tasks {
		if cur != nil && t.Seq >= cur.Seq && t.Kind != model.KindPlan {
			total++
			if t.State == model.TaskCompleted {
				done++
			}
		}
	}
	lines := []string{fmt.Sprintf("**%s** — %s with **%s**", clip(r.Goal, 120), r.Status, r.SessionLead())}
	if cur != nil {
		lines = append(lines, fmt.Sprintf("Request: %s (%s), %d of %d parts done", clip(strings.TrimPrefix(cur.Title, "Plan: "), 120), cur.State, done, total))
	}
	waiting := 0
	for _, a := range snap.Approvals {
		if a.Status == model.ApprovalPending {
			waiting++
		}
	}
	for _, q := range snap.Questions {
		if q.Addressee == model.HumanName && q.Status == model.QuestionOpen {
			waiting++
		}
	}
	if waiting > 0 {
		lines = append(lines, fmt.Sprintf("Waiting for you: %d", waiting))
	}
	var busy []string
	for _, a := range snap.Agents {
		if a.State == model.AgentRunning {
			busy = append(busy, a.Name)
		}
	}
	if len(busy) > 0 {
		lines = append(lines, "Working now: "+strings.Join(busy, ", "))
	}
	cost := fmt.Sprintf("%d turns", r.TotalTurns)
	if r.CostKnown {
		cost += fmt.Sprintf(" · $%.2f", r.CostUSD)
	}
	lines = append(lines, cost, "Branch `"+r.Branch+"`")
	if r.PRURL != "" {
		lines = append(lines, "Pull request: "+r.PRURL)
	}
	return strings.Join(lines, "\n")
}

// component handles a card's buttons.
func (b *Bot) component(i *discordgo.Interaction) {
	parts := strings.SplitN(i.MessageComponentData().CustomID, "|", 3)
	if len(parts) != 3 {
		return
	}
	kind, run, id := parts[0], parts[1], parts[2]
	switch kind {
	case "ok":
		_ = b.dc.Respond(i, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseDeferredMessageUpdate})
		b.decide(i, run, id, true, "")
	case "no":
		b.form(i, kind, run, id, "Reject", "What should change? (optional)", false)
	case "ans":
		b.form(i, kind, run, id, "Answer", "Your answer", true)
	}
}

// form asks for text in a pop-up.
func (b *Bot) form(i *discordgo.Interaction, kind, run, id, title, label string, required bool) {
	_ = b.dc.Respond(i, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseModal, Data: &discordgo.InteractionResponseData{
		CustomID: kind + "|" + run + "|" + id, Title: title,
		Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.TextInput{CustomID: "text", Label: label, Style: discordgo.TextInputParagraph, Required: required, MaxLength: 4000},
		}}},
	}})
}

// modal handles a submitted pop-up.
func (b *Bot) modal(i *discordgo.Interaction) {
	data := i.ModalSubmitData()
	parts := strings.SplitN(data.CustomID, "|", 3)
	if len(parts) != 3 {
		return
	}
	text := ""
	for _, row := range data.Components {
		if r, ok := row.(*discordgo.ActionsRow); ok {
			for _, c := range r.Components {
				if in, ok := c.(*discordgo.TextInput); ok && in.CustomID == "text" {
					text = strings.TrimSpace(in.Value)
				}
			}
		}
	}
	_ = b.dc.Respond(i, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseDeferredMessageUpdate})
	kind, run, id := parts[0], parts[1], parts[2]
	switch kind {
	case "no":
		b.decide(i, run, id, false, text)
	case "ans":
		err := b.crew.Reply(run, id, text, keyPrefix+i.ID)
		var q *Queued
		if errors.As(err, &q) {
			b.settled(i, run, "q:"+id, "⏳ You answered: "+clip(text, 300)+"\n"+q.Error()+".")
			return
		}
		if err != nil {
			b.failNote(i, "That answer did not reach crew: "+err.Error())
			return
		}
		b.settled(i, run, "q:"+id, "✅ You answered: "+clip(text, 300))
	}
}

// decide approves or rejects, then settles the card.
func (b *Bot) decide(i *discordgo.Interaction, run, id string, approve bool, note string) {
	err := b.crew.Decide(run, id, approve, note)
	var q *Queued
	if err != nil && !errors.As(err, &q) {
		b.failNote(i, "That decision did not reach crew: "+err.Error())
		return
	}
	text := "✅ Approved"
	if !approve {
		text = "❌ Rejected"
		if note != "" {
			text += ": " + clip(note, 300)
		}
	}
	if q != nil {
		text = "⏳ " + strings.TrimSpace(strings.TrimLeft(text, "✅❌")) + "\n" + q.Error() + "."
	}
	b.settled(i, run, "a:"+id, text)
}

// settled updates a card right away; the event that follows finds it
// settled already.
func (b *Bot) settled(i *discordgo.Interaction, run, key, text string) {
	none := []discordgo.MessageComponent{}
	_ = b.dc.EditResponse(i, &discordgo.WebhookEdit{Content: &text, Components: &none, AllowedMentions: &discordgo.MessageAllowedMentions{}})
	b.mu.Lock()
	if ss := b.st.Sessions[run]; ss != nil {
		if id := ss.Cards[key]; id != "" {
			delete(ss.Asks, id)
		}
		delete(ss.Cards, key)
	}
	b.hot[run] = true
	b.mu.Unlock()
}

// failNote says in the channel that an action failed.
func (b *Bot) failNote(i *discordgo.Interaction, text string) {
	b.note(i.ChannelID, "⚠️ "+text)
}
