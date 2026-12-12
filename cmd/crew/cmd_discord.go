// crew discord: a Discord bot for crew sessions (see internal/discordbot).
// Every project gets a category and every open session a channel, where the
// session's agents post and the operator talks back; #control has the
// /crew commands that start and manage sessions.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/bwmarrin/discordgo"

	"crew/internal/coord"
	"crew/internal/discordbot"
	"crew/internal/model"
	"crew/internal/rpc"
)

// discordTokenVar holds the bot's token, in the environment or saved with
// crew keys set.
const discordTokenVar = "DISCORD_BOT_TOKEN"

const discordSetup = `crew discord needs a Discord bot token in ` + discordTokenVar + `.
  1. Make an application at https://discord.com/developers/applications and give it a bot.
     Under Bot, turn on Message Content Intent (Privileged Gateway Intents).
  2. Save the bot's token: crew keys set ` + discordTokenVar + ` (or the crew app's Keys page).
  3. Add the bot to your server with the link from: crew discord invite
  4. Run crew discord, and give yourself the "` + discordbot.OperatorRole + `" role it makes.`

func cmdDiscord(args []string) error {
	sub := "run"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("discord", flag.ContinueOnError)
	guild := fs.String("guild", "", "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	token := strings.TrimSpace(os.Getenv(discordTokenVar))
	if token == "" {
		return usageErr("%s", discordSetup)
	}
	dg, err := discordgo.New("Bot " + token)
	if err != nil {
		return err
	}
	switch sub {
	case "invite":
		me, err := dg.User("@me")
		if err != nil {
			return fmt.Errorf("reading the bot from Discord (is the token right?): %w", err)
		}
		fmt.Printf("Open this link to add %s to a server you manage:\n\nhttps://discord.com/oauth2/authorize?client_id=%s&scope=bot+applications.commands&permissions=%d\n",
			me.Username, me.ID, discordbot.Permissions)
		return nil
	case "run":
		return runDiscord(dg, *guild)
	}
	return usageErr("usage: crew discord [--guild ID] | crew discord invite")
}

func runDiscord(dg *discordgo.Session, guild string) error {
	dg.Identify.Intents = discordbot.Intents
	ready := make(chan *discordgo.Ready, 1)
	dg.AddHandlerOnce(func(_ *discordgo.Session, r *discordgo.Ready) { ready <- r })
	if err := dg.Open(); err != nil {
		return fmt.Errorf("connecting to Discord: %w", err)
	}
	defer dg.Close()
	var r *discordgo.Ready
	select {
	case r = <-ready:
	case <-time.After(30 * time.Second):
		return errors.New("Discord did not let the bot in within 30 seconds. Check the token, and that Message Content Intent is on (Developer Portal → Bot → Privileged Gateway Intents)")
	}
	path, err := discordStatePath()
	if err != nil {
		return err
	}
	st, err := discordbot.LoadState(path)
	if err != nil {
		return fmt.Errorf("reading %s: %w", path, err)
	}
	if guild, err = pickGuild(dg, r, guild, st.Guild); err != nil {
		return err
	}
	bot := discordbot.New(discordbot.Live(dg, r.User.ID), newCrewBackend(), st, discordbot.Options{
		Guild: guild, BotID: r.User.ID, StatePath: path,
		Logf: func(format string, args ...any) { eprintf(format+"\n", args...) },
	})
	if err := bot.Setup(); err != nil {
		return err
	}
	dg.AddHandler(func(_ *discordgo.Session, m *discordgo.MessageCreate) { bot.OnMessage(m.Message) })
	dg.AddHandler(func(_ *discordgo.Session, i *discordgo.InteractionCreate) { bot.OnInteraction(i.Interaction) })
	name := guild
	if g, err := dg.Guild(guild); err == nil {
		name = g.Name
	}
	fmt.Printf("crew is connected to %s as %s. Ctrl+C stops the bot.\n", name, r.User.Username)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		if err := bot.Sync(); err != nil {
			eprintf("discord: %v\n", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

// pickGuild chooses the server: the flag, the one used last, or the only
// one the bot is in.
func pickGuild(dg *discordgo.Session, r *discordgo.Ready, flagged, last string) (string, error) {
	in := map[string]bool{}
	for _, g := range r.Guilds {
		in[g.ID] = true
	}
	switch {
	case flagged != "":
		if !in[flagged] {
			return "", fmt.Errorf("the bot is not in the server %s; add it with the link from crew discord invite", flagged)
		}
		return flagged, nil
	case last != "" && in[last]:
		return last, nil
	case len(r.Guilds) == 1:
		return r.Guilds[0].ID, nil
	case len(r.Guilds) == 0:
		return "", errors.New("the bot is in no server yet; add it with the link from crew discord invite")
	}
	var names []string
	for _, g := range r.Guilds {
		name := g.ID
		if full, err := dg.Guild(g.ID); err == nil {
			name = fmt.Sprintf("%s (%s)", full.Name, g.ID)
		}
		names = append(names, name)
	}
	return "", fmt.Errorf("the bot is in several servers; choose one with --guild: %s", strings.Join(names, ", "))
}

// discordStatePath is where the bot remembers its channels.
func discordStatePath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "crew", "discord.json"), nil
}

// ---- crew for the bot ------------------------------------------------------

// crewBackend answers the bot through the editor API's handlers.
type crewBackend struct{ api *apiServer }

func newCrewBackend() *crewBackend {
	return &crewBackend{api: &apiServer{enc: json.NewEncoder(io.Discard), clients: map[string]*rpc.Client{}, watching: map[string]bool{}}}
}

func (c *crewBackend) call(method string, params map[string]any, out any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	res, err := c.api.handle(method, raw)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	b, err := json.Marshal(res)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func (c *crewBackend) Sessions() ([]discordbot.Session, error) {
	list, err := listStatuses(300, func(r *model.Run) bool { return r.IsSession() })
	if err != nil {
		return nil, err
	}
	out := make([]discordbot.Session, 0, len(list))
	for _, s := range list {
		r := s.Run
		out = append(out, discordbot.Session{ID: r.ID, Title: r.Goal, Repo: r.RepoPath, Lead: r.SessionLead(), Status: r.Status,
			Live: s.Runner == "running", CreatedAt: r.CreatedAt})
	}
	return out, nil
}

// Projects are the crew app's projects and the repositories with runs, as
// the app's sidebar lists them.
func (c *crewBackend) Projects() ([]discordbot.Project, error) {
	var settings struct {
		Projects []string `json:"projects"`
		Hidden   []string `json:"hidden"`
	}
	if dir, err := os.UserConfigDir(); err == nil {
		if b, err := os.ReadFile(filepath.Join(dir, "crew", "desktop.json")); err == nil {
			_ = json.Unmarshal(b, &settings)
		}
	}
	hidden, seen := map[string]bool{}, map[string]bool{}
	for _, p := range settings.Hidden {
		hidden[sameRepoKey(p)] = true
	}
	var repos []string
	add := func(p string, hide bool) {
		k := sameRepoKey(p)
		if p == "" || seen[k] || (hide && hidden[k]) {
			return
		}
		seen[k] = true
		repos = append(repos, p)
	}
	for _, p := range settings.Projects {
		add(p, false)
	}
	if list, err := listStatuses(300, nil); err == nil {
		for _, s := range list {
			add(s.Run.RepoPath, true)
		}
	}
	count := map[string]int{}
	for _, p := range repos {
		count[strings.ToLower(filepath.Base(p))]++
	}
	out := make([]discordbot.Project, 0, len(repos))
	for _, p := range repos {
		name := filepath.Base(p)
		if count[strings.ToLower(name)] > 1 {
			name += " (" + filepath.Base(filepath.Dir(p)) + ")"
		}
		out = append(out, discordbot.Project{Name: name, Repo: p})
	}
	return out, nil
}

func (c *crewBackend) Supervisors(repo string) ([]string, error) {
	root := gitRoot(repo)
	if root == "" {
		return nil, fmt.Errorf("%s is not inside a git repository", repo)
	}
	file := teamFileIn(repo, root)
	if file == "" {
		return nil, fmt.Errorf("no team.yaml in %s", root)
	}
	team, err := loadTeam(file, nil)
	if err != nil {
		return nil, err
	}
	return supervisorNames(team), nil
}

func (c *crewBackend) Snapshot(run string) (*coord.Snapshot, error) {
	var s coord.Snapshot
	if err := c.call("snapshot", map[string]any{"run": run}, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

func (c *crewBackend) Events(run string, after int64) ([]*model.Event, error) {
	var evs []*model.Event
	err := c.call("events", map[string]any{"run": run, "cursor": after, "limit": 500}, &evs)
	return evs, err
}

func (c *crewBackend) Say(run, to, text, key string) error {
	return c.call("message", map[string]any{"run": run, "to": to, "text": text, "key": key}, nil)
}

func (c *crewBackend) Reply(run, questionID, text, key string) error {
	return c.call("reply", map[string]any{"run": run, "question_id": questionID, "text": text, "key": key}, nil)
}

func (c *crewBackend) Decide(run, approvalID string, approve bool, note string) error {
	return c.call("decide", map[string]any{"run": run, "approval_id": approvalID, "approve": approve, "note": note}, nil)
}

func (c *crewBackend) Start(repo, supervisor, message string) (string, []string, error) {
	var out struct {
		RunID        string   `json:"run_id"`
		Warnings     []string `json:"warnings"`
		MessageError string   `json:"message_error"`
	}
	if err := c.call("start_session", map[string]any{"repo": repo, "supervisor": supervisor, "message": message}, &out); err != nil {
		return "", nil, err
	}
	if out.MessageError != "" {
		out.Warnings = append(out.Warnings, "The first message did not reach the supervisor: "+out.MessageError)
	}
	return out.RunID, out.Warnings, nil
}

func (c *crewBackend) Act(run, action string) (string, error) {
	switch action {
	case "publish":
		var out struct {
			Message string `json:"message"`
		}
		err := c.call("publish", map[string]any{"run": run}, &out)
		return out.Message, err
	case "apply":
		var st coord.ApplyState
		if err := c.call("apply", map[string]any{"run": run}, &st); err != nil {
			return "", err
		}
		return coord.ApplyMessage(&st, nil), nil
	}
	return "", c.call(action, map[string]any{"run": run}, nil)
}
