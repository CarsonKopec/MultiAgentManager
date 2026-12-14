// Package discordbot mirrors crew sessions into a Discord server and lets
// operators talk to them there (see crew discord).
//
// The layout: a "crew" category holds the #control channel, where slash
// commands start and manage sessions; every project gets a category named
// after it, holding one text channel per open session. The session's agents
// post through the channel's webhook under their own names, and each agent
// has a role of the same name: mentioning @worker-1 in a session channel
// talks to that agent, anything else goes to the session's supervisor. A
// session that ends moves to the "<project> · ended" category, read-only.
//
// Only members with the "crew operator" role (and the server owner) are
// obeyed; the crew categories are hidden from everyone else.
package discordbot

import (
	"github.com/bwmarrin/discordgo"
)

// Discord is the part of the Discord API the bot uses. Live wraps a
// discordgo session; tests use a fake.
type Discord interface {
	Guild(guildID string) (*discordgo.Guild, error)
	Channels(guildID string) ([]*discordgo.Channel, error)
	Roles(guildID string) ([]*discordgo.Role, error)
	CreateRole(guildID string, p *discordgo.RoleParams) (*discordgo.Role, error)
	CreateChannel(guildID string, d discordgo.GuildChannelCreateData) (*discordgo.Channel, error)
	EditChannel(channelID string, e *discordgo.ChannelEdit) (*discordgo.Channel, error)
	// CreateWebhook and EditWebhook take the avatar as a data URI; "" for
	// none (EditWebhook: unchanged).
	CreateWebhook(channelID, name, avatar string) (*discordgo.Webhook, error)
	EditWebhook(id, name, avatar string) (*discordgo.Webhook, error)
	Webhooks(channelID string) ([]*discordgo.Webhook, error)
	ExecuteWebhook(id, token string, p *discordgo.WebhookParams) (*discordgo.Message, error)
	// Me is the bot's own user; SetAvatar gives it a picture (a data URI).
	Me() (*discordgo.User, error)
	SetAvatar(avatar string) error
	Send(channelID string, m *discordgo.MessageSend) (*discordgo.Message, error)
	Edit(e *discordgo.MessageEdit) (*discordgo.Message, error)
	React(channelID, messageID, emoji string) error
	Typing(channelID string) error
	StartThread(channelID string, t *discordgo.ThreadStart) (*discordgo.Channel, error)
	SetCommands(guildID string, cmds []*discordgo.ApplicationCommand) error
	Respond(i *discordgo.Interaction, r *discordgo.InteractionResponse) error
	EditResponse(i *discordgo.Interaction, e *discordgo.WebhookEdit) error
}

// Live is the Discord API through a connected discordgo session. AppID is
// the bot's application (its user id).
func Live(s *discordgo.Session, appID string) Discord { return &live{s: s, appID: appID} }

type live struct {
	s     *discordgo.Session
	appID string
}

func (l *live) Guild(id string) (*discordgo.Guild, error) { return l.s.Guild(id) }
func (l *live) Channels(id string) ([]*discordgo.Channel, error) {
	return l.s.GuildChannels(id)
}
func (l *live) Roles(id string) ([]*discordgo.Role, error) { return l.s.GuildRoles(id) }
func (l *live) CreateRole(id string, p *discordgo.RoleParams) (*discordgo.Role, error) {
	return l.s.GuildRoleCreate(id, p)
}
func (l *live) CreateChannel(id string, d discordgo.GuildChannelCreateData) (*discordgo.Channel, error) {
	return l.s.GuildChannelCreateComplex(id, d)
}
func (l *live) EditChannel(id string, e *discordgo.ChannelEdit) (*discordgo.Channel, error) {
	return l.s.ChannelEdit(id, e)
}
func (l *live) CreateWebhook(channelID, name, avatar string) (*discordgo.Webhook, error) {
	return l.s.WebhookCreate(channelID, name, avatar)
}
func (l *live) EditWebhook(id, name, avatar string) (*discordgo.Webhook, error) {
	return l.s.WebhookEdit(id, name, avatar, "")
}
func (l *live) Webhooks(channelID string) ([]*discordgo.Webhook, error) {
	return l.s.ChannelWebhooks(channelID)
}
func (l *live) ExecuteWebhook(id, token string, p *discordgo.WebhookParams) (*discordgo.Message, error) {
	return l.s.WebhookExecute(id, token, true, p)
}
func (l *live) Send(channelID string, m *discordgo.MessageSend) (*discordgo.Message, error) {
	return l.s.ChannelMessageSendComplex(channelID, m)
}
func (l *live) Edit(e *discordgo.MessageEdit) (*discordgo.Message, error) {
	return l.s.ChannelMessageEditComplex(e)
}
func (l *live) React(channelID, messageID, emoji string) error {
	return l.s.MessageReactionAdd(channelID, messageID, emoji)
}
func (l *live) Typing(channelID string) error { return l.s.ChannelTyping(channelID) }
func (l *live) Me() (*discordgo.User, error)  { return l.s.User("@me") }
func (l *live) SetAvatar(avatar string) error {
	_, err := l.s.UserUpdate("", avatar, "")
	return err
}
func (l *live) StartThread(channelID string, t *discordgo.ThreadStart) (*discordgo.Channel, error) {
	return l.s.ThreadStartComplex(channelID, t)
}
func (l *live) SetCommands(guildID string, cmds []*discordgo.ApplicationCommand) error {
	_, err := l.s.ApplicationCommandBulkOverwrite(l.appID, guildID, cmds)
	return err
}
func (l *live) Respond(i *discordgo.Interaction, r *discordgo.InteractionResponse) error {
	return l.s.InteractionRespond(i, r)
}
func (l *live) EditResponse(i *discordgo.Interaction, e *discordgo.WebhookEdit) error {
	_, err := l.s.InteractionResponseEdit(i, e)
	return err
}

// Permissions the bot needs in the server; InviteURL asks for them.
const Permissions = discordgo.PermissionManageRoles | discordgo.PermissionManageChannels |
	discordgo.PermissionManageWebhooks | discordgo.PermissionViewChannel |
	discordgo.PermissionSendMessages | discordgo.PermissionSendMessagesInThreads |
	discordgo.PermissionCreatePublicThreads | discordgo.PermissionManageThreads |
	discordgo.PermissionEmbedLinks | discordgo.PermissionAttachFiles |
	discordgo.PermissionReadMessageHistory | discordgo.PermissionAddReactions

// Intents the bot connects with. Message content is a privileged intent:
// turn it on in the Developer Portal (Bot → Privileged Gateway Intents).
const Intents = discordgo.IntentsGuilds | discordgo.IntentsGuildMessages | discordgo.IntentMessageContent
