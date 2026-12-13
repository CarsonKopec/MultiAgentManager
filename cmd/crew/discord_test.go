package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"crew/internal/discordbot"
	"crew/internal/discordbot/discordtest"
	"crew/internal/runner"
)

// The Discord bot drives a real session through crew's API: a message in
// the channel reaches the supervisor and its answer comes back, the plan is
// approved from its card, the finished request is reported, and /crew end
// archives the channel.
func TestDiscordBotDrivesARealSession(t *testing.T) {
	repo := gitInit(t, "start")
	t.Setenv("CREW_HOME", t.TempDir())
	cfgDir := t.TempDir() // the crew app's settings are not read from the real profile
	t.Setenv("APPDATA", cfgDir)
	t.Setenv("XDG_CONFIG_HOME", cfgDir)
	teamFile := filepath.Join(t.TempDir(), "team.yaml")
	if err := os.WriteFile(teamFile, []byte("schema_version: 1\nagents:\n"+
		"  lead:\n    role: supervisor\n    backend: mock\n"+
		"  builder:\n    role: worker\n    backend: mock\n"+
		"  reviewer:\n    backend: mock\n"+
		"workflow:\n  approve_plan: true\n"+
		"execution:\n  mode: local\n  command_timeout_seconds: 60\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	team, err := loadTeam(teamFile, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := repoState(repo)
	if err != nil {
		t.Fatal(err)
	}
	st, err := runner.OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	created, err := runner.CreateRun(context.Background(), st, dir, runner.CreateOptions{Repo: repo, Goal: "Chat with the lead", Team: team, Session: true})
	st.Close()
	if err != nil {
		t.Fatal(err)
	}
	id := created.Run.ID
	rememberRun(id, dir)
	r, err := runner.Open(runner.Options{Home: dir, RunID: id})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer r.St.Close()
		_ = r.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	dc := discordtest.New()
	backend := newCrewBackend()
	t.Cleanup(backend.api.closeAll)
	bot := discordbot.New(dc, backend, nil, discordbot.Options{Guild: "g1", BotID: "bot"})
	if err := bot.Setup(); err != nil {
		t.Fatal(err)
	}
	wait := func(what string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(120 * time.Second)
		for !ok() {
			if time.Now().After(deadline) {
				for _, p := range dc.Posts {
					t.Logf("%s %s: %s", p.Channel, p.As, p.Content)
				}
				if evs, err := backend.Events(id, 0); err == nil {
					for _, e := range evs {
						if e.Type == "check.completed" {
							t.Logf("check: %s", e.Payload) // a failing check stalls the request
						}
					}
				}
				t.Fatalf("timed out waiting for %s", what)
			}
			if err := bot.Sync(); err != nil {
				t.Logf("sync: %v", err)
			}
			time.Sleep(150 * time.Millisecond)
		}
	}
	posted := func(match func(*discordtest.Post) bool) *discordtest.Post { return dc.Find(match) }

	var intro *discordtest.Post
	wait("the session's channel", func() bool {
		intro = posted(func(p *discordtest.Post) bool { return strings.Contains(p.Content, "a session with **lead**") })
		return intro != nil
	})
	ch := intro.Channel
	if c := dc.Channel(ch); c == nil || c.Name != "chat-with-the-lead-"+id[strings.LastIndexByte(id, '-')+1:] {
		t.Fatalf("channel: %+v", c)
	}
	owner := &discordgo.User{ID: "owner"} // the fake server's owner may use crew
	say := func(msgID, text string) {
		bot.OnMessage(&discordgo.Message{ID: msgID, GuildID: "g1", ChannelID: ch, Content: text, Author: owner})
	}

	say("d1", "hello there")
	wait("the lead's answer", func() bool {
		return posted(func(p *discordtest.Post) bool {
			return p.As == "lead" && strings.Contains(p.Content, `You said: "hello there"`)
		}) != nil
	})
	if p := posted(func(p *discordtest.Post) bool { return p.As == "you (crew app)" }); p != nil {
		t.Fatalf("the operator's own message was posted back: %q", p.Content)
	}

	say("d2", "please build a greeting file")
	var card *discordtest.Post
	wait("the plan's approval card", func() bool {
		card = posted(func(p *discordtest.Post) bool { return strings.Contains(p.Content, "needs your approval") })
		return card != nil
	})
	if posted(func(p *discordtest.Post) bool { return strings.HasPrefix(p.Content, "📋 **Plan v1**") }) == nil {
		t.Fatal("the plan was not posted before its approval")
	}
	bot.OnInteraction(&discordgo.Interaction{ID: "i1", GuildID: "g1", ChannelID: ch, Type: discordgo.InteractionMessageComponent,
		Data: discordgo.MessageComponentInteractionData{CustomID: card.Buttons[0]}, Member: &discordgo.Member{User: owner}})
	wait("the finished request", func() bool {
		return posted(func(p *discordtest.Post) bool { return p.As == "crew" && strings.HasPrefix(p.Content, "Done:") }) != nil
	})
	if posted(func(p *discordtest.Post) bool {
		return p.Channel != ch && p.Channel != "" && strings.Contains(p.Content, "builder")
	}) == nil {
		t.Error("the activity thread shows nothing from the builder")
	}

	bot.OnInteraction(&discordgo.Interaction{ID: "i2", GuildID: "g1", ChannelID: ch, Type: discordgo.InteractionApplicationCommand,
		Data: discordgo.ApplicationCommandInteractionData{Name: "crew", Options: []*discordgo.ApplicationCommandInteractionDataOption{
			{Name: "end", Type: discordgo.ApplicationCommandOptionSubCommand}}},
		Member: &discordgo.Member{User: owner}})
	if len(dc.Edited) == 0 || !strings.Contains(dc.Edited[len(dc.Edited)-1], "Session ended") {
		t.Fatalf("/crew end answered %v", dc.Edited)
	}
	ended := filepath.Base(repo) + " · ended"
	wait("the archived channel", func() bool {
		cat := dc.Named(ended)
		return cat != nil && dc.Channel(ch).ParentID == cat.ID
	})
}
