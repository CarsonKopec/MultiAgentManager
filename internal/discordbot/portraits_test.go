package discordbot

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"crew/internal/model"
)

// The bot shows the app's pictures: every portrait the app has is rendered
// here, and each role gets the portrait the app's theme gives it.
func TestPicturesMatchTheApp(t *testing.T) {
	app := filepath.Join("..", "..", "desktop", "frontend", "public")
	svgs, _ := filepath.Glob(filepath.Join(app, "portraits", "*.svg"))
	if len(svgs) == 0 {
		t.Skip("the crew app's portraits are not in this checkout")
	}
	for _, s := range svgs {
		name := strings.TrimSuffix(filepath.Base(s), ".svg")
		if _, _, err := picture(name); err != nil {
			t.Errorf("the app's %s portrait has no picture here (portraits/%s.png): %v", name, name, err)
		}
	}
	if _, _, err := picture(iconPicture); err != nil {
		t.Errorf("the app's icon: %v", err)
	}
	theme, err := os.ReadFile(filepath.Join(app, "theme.css"))
	if err != nil {
		t.Fatal(err)
	}
	rule := regexp.MustCompile(`--portrait: url\("portraits/([a-z]+)\.svg"\)`)
	role := regexp.MustCompile(`\.role-([a-z]+)`)
	seen := 0
	for _, line := range strings.Split(string(theme), "\n") {
		m := rule.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		for _, r := range role.FindAllStringSubmatch(line, -1) {
			if r[1] == "avatar" {
				continue // the .role-avatar class, not a role
			}
			seen++
			if got := portraitOf(r[1]); got != m[1] {
				t.Errorf("role %s: the app shows the %s portrait, the bot %q", r[1], m[1], got)
			}
		}
	}
	if seen == 0 {
		t.Fatal("found no portrait rules in theme.css")
	}
	if got := portraitOf("designer"); got != "" {
		t.Errorf("a role without a portrait got %q", got)
	}
}

func TestSetupPutsThePicturesOnDiscordOnce(t *testing.T) {
	b, dc, _ := setup(t)
	hooks, _ := dc.Webhooks(b.st.Control)
	if len(hooks) != len(pictureNames) || len(b.pics) != len(pictureNames) {
		t.Fatalf("picture webhooks %d, addresses %v", len(hooks), b.pics)
	}
	for _, w := range hooks {
		if !strings.HasPrefix(w.Name, pictureHook) || w.Avatar == "" {
			t.Fatalf("webhook %+v", w)
		}
	}
	if !strings.HasPrefix(b.pics["planner"], "https://cdn.discordapp.com/avatars/") {
		t.Fatalf("planner picture at %q", b.pics["planner"])
	}
	if dc.AvatarSets != 1 || dc.BotAvatar == "" {
		t.Fatalf("the bot's picture was set %d times", dc.AvatarSets)
	}

	// Starting again makes nothing new and keeps the bot's picture.
	b2 := New(dc, b.crew, b.st, b.opt)
	if err := b2.Setup(); err != nil {
		t.Fatal(err)
	}
	again, _ := dc.Webhooks(b.st.Control)
	if len(again) != len(hooks) || dc.HookEdits != 0 || dc.AvatarSets != 1 || b2.pics["planner"] != b.pics["planner"] {
		t.Fatalf("second setup: %d webhooks, %d edits, %d bot pictures", len(again), dc.HookEdits, dc.AvatarSets)
	}

	// A picture that changed is uploaded again, into the same webhook.
	var planner string
	for _, w := range again {
		if strings.HasPrefix(w.Name, pictureHook+"planner · ") {
			planner = w.ID
		}
	}
	if _, err := dc.EditWebhook(planner, pictureHook+"planner · 00000000", ""); err != nil {
		t.Fatal(err)
	}
	b3 := New(dc, b.crew, b.st, b.opt)
	if err := b3.Setup(); err != nil {
		t.Fatal(err)
	}
	last, _ := dc.Webhooks(b.st.Control)
	if len(last) != len(hooks) || dc.HookEdits != 2 || b3.pics["planner"] == b.pics["planner"] || b3.pics["developer"] != b.pics["developer"] {
		t.Fatalf("changed picture: %d webhooks, %d edits, planner %q → %q", len(last), dc.HookEdits, b.pics["planner"], b3.pics["planner"])
	}
}

func TestAgentsPostWithTheirPictures(t *testing.T) {
	b, dc, cr := setup(t)
	cr.snaps[run].Agents = []*model.Agent{{Name: "supervisor", Role: "supervisor"}, {Name: "worker-1", Role: "worker"}, {Name: "ux", Role: "designer"}}
	if err := b.Sync(); err != nil {
		t.Fatal(err)
	}
	ss := b.st.Sessions[run]
	cr.emit(run, model.EvMessage, "worker-1", model.Message{ID: "m3", Sender: "worker-1", Recipient: model.HumanName, Body: "Done with the cache."})
	cr.emit(run, model.EvMessage, "ux", model.Message{ID: "m4", Sender: "ux", Recipient: model.HumanName, Body: "Mockups are ready."})
	cr.emit(run, model.EvMessage, coordinator, model.Message{ID: "m5", Sender: coordinator, Recipient: model.HumanName, Type: model.MsgSystem, Body: "Done."})
	if err := b.Sync(); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"you (crew app)": "",
		"supervisor":     b.pics["planner"],
		"worker-1":       b.pics["developer"],
		"ux":             "",
		"crew":           b.pics[iconPicture],
	}
	got := map[string]string{}
	for _, p := range dc.In(ss.Channel) {
		if p.As != "" {
			got[p.As] = p.Avatar
		}
	}
	for who, pic := range want {
		if a, ok := got[who]; !ok || a != pic {
			t.Errorf("%s posted with picture %q, want %q (posted: %v)", who, a, pic, ok)
		}
	}

	// A channel made before the bot kept the roles learns them.
	ss.Kinds = nil
	cr.emit(run, model.EvMessage, "worker-1", model.Message{ID: "m6", Sender: "worker-1", Recipient: model.HumanName, Body: "One more thing."})
	b.polled = map[string]time.Time{}
	if err := b.Sync(); err != nil {
		t.Fatal(err)
	}
	posts := dc.In(ss.Channel)
	if last := posts[len(posts)-1]; last.As != "worker-1" || last.Avatar != b.pics["developer"] {
		t.Fatalf("after learning the roles: %+v", last)
	}
}
