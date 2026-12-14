package discordbot

import (
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"strings"

	"github.com/bwmarrin/discordgo"

	"crew/internal/model"
)

// The pictures the crew app shows: each role's portrait, and the app's icon
// (crew.png) for the bot and crew's own notes. The portraits are the app's
// (desktop/frontend/public/portraits) rendered at 256 pixels, with room
// around them for Discord's round crop; crew.png is desktop/build/appicon.png
// cut to its square. Render them again when those change: the bot uploads a
// changed picture by itself.
//
//go:embed portraits/*.png
var pictureFiles embed.FS

// iconPicture is the app's icon.
const iconPicture = "crew"

// pictureNames are the pictures the bot puts on Discord.
var pictureNames = []string{iconPicture, "planner", "developer", "reviewer", "researcher"}

// portraitOf names the portrait of an agent with a crew role, as the app's
// theme picks it; "" for a role without one.
func portraitOf(role string) string {
	switch role {
	case "supervisor", "planner":
		return "planner"
	case "worker", "developer":
		return "developer"
	case "reviewer", "researcher":
		return role
	}
	return ""
}

// picture is a picture as a data URI, and a short tag of its bytes.
func picture(name string) (uri, tag string, err error) {
	b, err := pictureFiles.ReadFile("portraits/" + name + ".png")
	if err != nil {
		return "", "", err
	}
	sum := sha256.Sum256(b)
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(b), hex.EncodeToString(sum[:4]), nil
}

// pictureHook starts the name of a webhook that holds a picture.
const pictureHook = "crew picture · "

// portraits puts each picture on Discord, as the avatar of a webhook of its
// own in #control, and returns their addresses. A webhook post can show any
// picture by address, and these addresses last as long as the webhooks do.
// Webhooks made before are used again; one whose picture changed gets the
// new one. A picture that could not be put there is left out: its posts
// show Discord's default.
func (b *Bot) portraits() map[string]string {
	out := map[string]string{}
	hooks, err := b.dc.Webhooks(b.st.Control)
	if err != nil {
		b.opt.Logf("discord: reading the webhooks of #control: %v", err)
		return out
	}
	type held struct {
		hook *discordgo.Webhook
		tag  string
	}
	have := map[string]held{}
	for _, w := range hooks {
		if rest, ok := strings.CutPrefix(w.Name, pictureHook); ok {
			name, tag, _ := strings.Cut(rest, " · ")
			have[name] = held{w, tag}
		}
	}
	for _, name := range pictureNames {
		uri, tag, err := picture(name)
		if err != nil {
			b.opt.Logf("discord: the %s picture: %v", name, err)
			continue
		}
		hookName := pictureHook + name + " · " + tag
		w := have[name].hook
		switch {
		case w != nil && have[name].tag == tag && w.Avatar != "":
		case w != nil:
			w, err = b.dc.EditWebhook(w.ID, hookName, uri)
		default:
			w, err = b.dc.CreateWebhook(b.st.Control, hookName, uri)
		}
		if err != nil {
			b.opt.Logf("discord: putting the %s picture on Discord: %v", name, err)
			continue
		}
		if w.Avatar != "" {
			out[name] = discordgo.EndpointUserAvatar(w.ID, w.Avatar)
		}
	}
	return out
}

// ownPicture gives the bot the app's icon, unless it has a picture.
func (b *Bot) ownPicture() {
	me, err := b.dc.Me()
	if err != nil {
		b.opt.Logf("discord: reading the bot's user: %v", err)
		return
	}
	if me.Avatar != "" {
		return
	}
	uri, _, err := picture(iconPicture)
	if err == nil {
		err = b.dc.SetAvatar(uri)
	}
	if err != nil {
		b.opt.Logf("discord: giving the bot the app's icon: %v", err)
	}
}

// avatar is the address of the picture a post under name shows: an agent's
// portrait, the app's icon for crew's notes, or "" for Discord's default.
func (b *Bot) avatar(ss *SessionState, name string) string {
	if name == "crew" {
		return b.pics[iconPicture]
	}
	return b.pics[portraitOf(ss.Kinds[name])]
}

// kinds maps the agents' names to their crew roles.
func kinds(agents []*model.Agent) map[string]string {
	m := map[string]string{}
	for _, a := range agents {
		m[a.Name] = a.Role
	}
	return m
}

// learnKinds reads the agents' roles of a session whose channel was made
// before the bot kept them.
func (b *Bot) learnKinds(id string, ss *SessionState) {
	if snap, err := b.crew.Snapshot(id); err == nil {
		ss.Kinds = kinds(snap.Agents)
	}
}
