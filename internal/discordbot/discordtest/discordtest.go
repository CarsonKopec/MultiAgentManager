// Package discordtest is an in-memory Discord server for the bot's tests.
package discordtest

import (
	"fmt"
	"sync"

	"github.com/bwmarrin/discordgo"
)

// Post is a message the fake received.
type Post struct {
	Channel  string
	As       string // webhook user name; "" for the bot
	Content  string
	Embeds   []*discordgo.MessageEmbed
	Buttons  []string // custom ids
	Mentions *discordgo.MessageAllowedMentions
	ID       string
}

// Discord is an in-memory Discord server for tests.
type Discord struct {
	mu          sync.Mutex
	n           int
	Chans       map[string]*discordgo.Channel
	RoleList    []*discordgo.Role
	Posts       []*Post
	Edits       map[string]string // message id → new content
	Reactions   []string
	TypingCalls int
	Commands    []*discordgo.ApplicationCommand
	Responses   []*discordgo.InteractionResponse
	Edited      []string // interaction response edits
	hooks       map[string]string
}

// New makes an empty server.
func New() *Discord {
	return &Discord{Chans: map[string]*discordgo.Channel{}, Edits: map[string]string{}, hooks: map[string]string{}}
}

func (f *Discord) id(prefix string) string {
	f.n++
	return fmt.Sprintf("%s%d", prefix, f.n)
}

func (f *Discord) Guild(id string) (*discordgo.Guild, error) {
	return &discordgo.Guild{ID: id, Name: "home", OwnerID: "owner"}, nil
}
func (f *Discord) Channels(string) ([]*discordgo.Channel, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*discordgo.Channel
	for _, c := range f.Chans {
		out = append(out, c)
	}
	return out, nil
}
func (f *Discord) Roles(string) ([]*discordgo.Role, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*discordgo.Role(nil), f.RoleList...), nil
}
func (f *Discord) CreateRole(_ string, p *discordgo.RoleParams) (*discordgo.Role, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := &discordgo.Role{ID: f.id("role"), Name: p.Name, Mentionable: p.Mentionable != nil && *p.Mentionable}
	f.RoleList = append(f.RoleList, r)
	return r, nil
}
func (f *Discord) CreateChannel(_ string, d discordgo.GuildChannelCreateData) (*discordgo.Channel, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := &discordgo.Channel{ID: f.id("chan"), Name: d.Name, Type: d.Type, ParentID: d.ParentID, Topic: d.Topic, PermissionOverwrites: d.PermissionOverwrites}
	f.Chans[c.ID] = c
	return c, nil
}
func (f *Discord) EditChannel(id string, e *discordgo.ChannelEdit) (*discordgo.Channel, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.Chans[id]
	if c == nil {
		return nil, fmt.Errorf("no channel %s", id)
	}
	if e.ParentID != "" {
		c.ParentID = e.ParentID
	}
	if e.PermissionOverwrites != nil {
		c.PermissionOverwrites = e.PermissionOverwrites
	}
	return c, nil
}
func (f *Discord) CreateWebhook(channelID, name string) (*discordgo.Webhook, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w := &discordgo.Webhook{ID: f.id("hook"), Token: "tok", ChannelID: channelID}
	f.hooks[w.ID] = channelID
	return w, nil
}
func buttons(cs []discordgo.MessageComponent) []string {
	var out []string
	for _, c := range cs {
		if row, ok := c.(discordgo.ActionsRow); ok {
			for _, x := range row.Components {
				if b, ok := x.(discordgo.Button); ok {
					out = append(out, b.CustomID)
				}
			}
		}
	}
	return out
}
func (f *Discord) ExecuteWebhook(id, _ string, p *discordgo.WebhookParams) (*discordgo.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := &Post{Channel: f.hooks[id], As: p.Username, Content: p.Content, Mentions: p.AllowedMentions, ID: f.id("msg")}
	f.Posts = append(f.Posts, m)
	return &discordgo.Message{ID: m.ID}, nil
}
func (f *Discord) Send(channelID string, s *discordgo.MessageSend) (*discordgo.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := &Post{Channel: channelID, Content: s.Content, Embeds: s.Embeds, Buttons: buttons(s.Components), Mentions: s.AllowedMentions, ID: f.id("msg")}
	f.Posts = append(f.Posts, m)
	return &discordgo.Message{ID: m.ID}, nil
}
func (f *Discord) Edit(e *discordgo.MessageEdit) (*discordgo.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if e.Content != nil {
		f.Edits[e.ID] = *e.Content
	}
	return &discordgo.Message{ID: e.ID}, nil
}
func (f *Discord) React(_, messageID, emoji string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Reactions = append(f.Reactions, messageID+" "+emoji)
	return nil
}
func (f *Discord) Typing(string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.TypingCalls++
	return nil
}
func (f *Discord) StartThread(channelID string, t *discordgo.ThreadStart) (*discordgo.Channel, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := &discordgo.Channel{ID: f.id("thread"), Name: t.Name, ParentID: channelID}
	f.Chans[c.ID] = c
	return c, nil
}
func (f *Discord) SetCommands(_ string, cmds []*discordgo.ApplicationCommand) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Commands = cmds
	return nil
}
func (f *Discord) Respond(_ *discordgo.Interaction, r *discordgo.InteractionResponse) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Responses = append(f.Responses, r)
	return nil
}
func (f *Discord) EditResponse(_ *discordgo.Interaction, e *discordgo.WebhookEdit) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if e.Content != nil {
		f.Edited = append(f.Edited, *e.Content)
	}
	return nil
}

// In returns the posts in a channel.
func (f *Discord) In(channel string) []*Post {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*Post
	for _, p := range f.Posts {
		if p.Channel == channel {
			out = append(out, p)
		}
	}
	return out
}

// Named returns the channel with the name.
func (f *Discord) Named(name string) *discordgo.Channel {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.Chans {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// Find returns the first post that matches.
func (f *Discord) Find(match func(*Post) bool) *Post {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.Posts {
		if match(p) {
			return p
		}
	}
	return nil
}

// Channel returns a copy of a channel.
func (f *Discord) Channel(id string) *discordgo.Channel {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c := f.Chans[id]; c != nil {
		cp := *c
		return &cp
	}
	return nil
}
