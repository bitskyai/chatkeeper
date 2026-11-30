//go:build !noslack

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"html/template"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/cleanup"
	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi/pluginapitest"
)

// slackMethods are every list method a picker could be tempted to call.
var slackMethods = []string{"users.list", "users.info", "emoji.list", "conversations.list", "users.conversations", "auth.test", "bots.info", "team.info"}

func slackCalls(f *builtinFixture) map[string]int {
	out := map[string]int{}
	for _, m := range slackMethods {
		out[m] = f.fake.Calls(m)
	}
	return out
}

// Picker contract (design §4.2): both endpoints answer from the snapshot
// (directory), here the fake reader's large fixture, and never reach Slack.
func TestPickerAPIsAnswerFromTheSnapshotOnly(t *testing.T) {
	f, _, _ := newRulesFixture(t)
	send := f.session()
	fake := pluginapitest.NewFakeFacts(pluginapitest.Fixture(pluginapi.PlanFree))
	ws := f.a.running("fixture").Entry.Workspace
	factsCache.Store(factsKey{f.a, "fixture"}, factsAt{time.Now(), fake.Facts(context.Background(), ws, pluginapi.Env{}), 0})
	t.Cleanup(func() { f.a.forgetFacts("fixture") })
	before := slackCalls(f)

	var emoji []emojiItem
	for range 5 {
		w := send("GET", "/api/emoji?workspace=fixture", nil)
		if w.Code != 200 || w.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("emoji: %d %s", w.Code, w.Body.String())
		}
		emoji = nil
		if e := json.Unmarshal(w.Body.Bytes(), &emoji); e != nil {
			t.Fatal(e)
		}
	}
	if len(emoji) != 5+pluginapitest.FixtureCustomEmoji || emoji[0].Name != "file_cabinet" || emoji[0].Glyph != "🗄️" || emoji[0].Group != "Objects" || len(emoji[0].Keywords) == 0 {
		t.Fatalf("%d emoji, first %+v", len(emoji), emoji[0])
	}
	last := emoji[len(emoji)-1]
	if last.Group != "Custom" || last.Image == "" || last.Glyph != "" {
		t.Fatalf("custom emoji: %+v", last)
	}

	people := func(query string) (int, []personItem) {
		w := send("GET", "/api/people?"+query, nil)
		var out []personItem
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	code, bots := people("workspace=fixture&kind=bot")
	if code != 200 || len(bots) != pluginapitest.FixtureBots || bots[0].Label != "Deploy Bot" || bots[0].Kind != pluginapi.KindBot || bots[0].Badge != "APP" {
		t.Fatalf("bots: %d %+v", code, bots)
	}
	code, persons := people("workspace=fixture&kind=person")
	if code != 200 || len(persons) != pluginapitest.FixturePeople-pluginapitest.FixtureBots || persons[0].Kind != pluginapi.KindPerson || persons[0].Badge != "" {
		t.Fatalf("people: %d %d", code, len(persons))
	}
	if code, all := people("workspace=fixture"); code != 200 || len(all) != pluginapitest.FixturePeople {
		t.Fatalf("everyone: %d %d", code, len(all))
	}
	if code, _ := people("workspace=fixture&kind=weather"); code != 400 {
		t.Fatalf("unknown kind: %d", code)
	}
	for _, path := range []string{"/api/emoji?workspace=nobody", "/api/people?workspace=nobody"} {
		if w := send("GET", path, nil); w.Code != 200 || strings.TrimSpace(w.Body.String()) != "[]" {
			t.Errorf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
	for _, path := range []string{"/api/emoji", "/api/people"} {
		if w := send("POST", path, url.Values{"csrf": {csrfOf(t, send("GET", "/workflow?workspace=fixture", nil).Body.String())}, "workspace": {"fixture"}}); w.Code != 405 {
			t.Errorf("POST %s: %d", path, w.Code)
		}
	}

	if n := fake.Count("Facts"); n != 1 || fake.Count("Refresh") != 0 {
		t.Fatalf("facts read %d times, refreshed %d times", n, fake.Count("Refresh"))
	}
	if after := slackCalls(f); !mapsEqual(before, after) {
		t.Fatalf("a picker reached Slack: %v, then %v", before, after)
	}
}

func mapsEqual(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// Ids are never shown: a member known only by id is "a member", and the
// fixture's people come back with their own names.
func TestPeopleAPIHidesIds(t *testing.T) {
	f, _, _ := newRulesFixture(t)
	send := f.session()
	factsCache.Store(factsKey{f.a, "fixture"}, factsAt{time.Now(), pluginapi.WorkspaceFacts{People: []pluginapi.Person{
		{ID: "UFIXTURE1", Label: "UFIXTURE1", Kind: pluginapi.KindPerson},
		{ID: "UFIXTURE2", Label: "Alerts", Kind: pluginapi.KindBot},
		{ID: "", Label: "Nobody"},
	}}, 0})
	t.Cleanup(func() { f.a.forgetFacts("fixture") })
	var out []personItem
	_ = json.Unmarshal(send("GET", "/api/people?workspace=fixture", nil).Body.Bytes(), &out)
	if len(out) != 2 || out[0].Label != "a member" || out[1].Badge != "APP" {
		t.Fatalf("%+v", out)
	}
}

// The partials take the frozen arguments and render the contract: a button
// and one hidden input for the emoji, hidden inputs per chosen id for the
// people, and no id or short name shown as text where a person reads it.
func TestPickerPartialsRenderTheirContract(t *testing.T) {
	render := func(name string, pairs ...any) string {
		t.Helper()
		arg, e := dict(pairs...)
		if e != nil {
			t.Fatal(e)
		}
		var out bytes.Buffer
		if e := pages.ExecuteTemplate(&out, name, arg); e != nil {
			t.Fatal(e)
		}
		return out.String()
	}
	html := render("emoji-picker", "Name", "trigger", "Value", "file_cabinet", "Exclude", []string{"inbox_tray", "hourglass_flowing_sand"}, "Workspace", "fixture")
	for _, want := range []string{
		`<input type="hidden" name="trigger" value="file_cabinet" data-ep-value>`,
		`data-workspace="fixture"`,
		`data-exclude="inbox_tray hourglass_flowing_sand"`,
		`data-exclude-why="Choose a different emoji; this one starts the workflow."`,
		`<button type="button" class="ep-button"`,
		`>🗄️</span>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("emoji picker lacks %s:\n%s", want, html)
		}
	}
	if n := strings.Count(html, `name="trigger"`); n != 1 {
		t.Errorf("%d inputs named trigger", n)
	}
	html = render("emoji-picker", "Name", "notify", "Value", "", "Exclude", nil, "Workspace", "~setup", "Label", "When saved", "ExcludeWhy", "Pick another one.")
	for _, want := range []string{`value="" data-ep-value`, "Choose an emoji", `aria-label="When saved: choose an emoji"`, `data-exclude-why="Pick another one."`, `data-workspace="~setup"`} {
		if !strings.Contains(html, want) {
			t.Errorf("empty emoji picker lacks %s:\n%s", want, html)
		}
	}

	html = render("people-picker", "Name", "owners", "Values", []string{"UFIXTURE1", "UFIXTUREBOT0"}, "Workspace", "fixture")
	for _, want := range []string{`data-name="owners"`, `<input type="hidden" name="owners" value="UFIXTURE1">`, `<input type="hidden" name="owners" value="UFIXTUREBOT0">`, "Choose people or apps…"} {
		if !strings.Contains(html, want) {
			t.Errorf("people picker lacks %s:\n%s", want, html)
		}
	}
	if text := visibleText(html); strings.Contains(text, "UFIXTURE") {
		t.Errorf("an id is shown: %q", text)
	}
	if html := render("people-picker", "Name", "owners", "Values", []string(nil), "Workspace", "fixture"); strings.Contains(html, `type="hidden"`) {
		t.Errorf("hidden input without a choice: %s", html)
	}
}

var tagPattern = regexp.MustCompile(`<[^>]*>`)

func visibleText(html string) string {
	return template.HTMLEscapeString(tagPattern.ReplaceAllString(html, " "))
}

// A bot is a member like any other once chosen (design §2.3, owner decision
// 3): its reaction saves a thread under "Anyone", and deletes it only when
// the bot is one of the chosen; with "You" it does neither.
func TestABotsReactionSavesAndDeletesOnlyWhenChosen(t *testing.T) {
	const bot = "UFIXTUREBOT0"
	root := pluginapi.Root{TS: "100.000001", Reactions: []pluginapi.Reaction{{Name: "file_cabinet", Users: []string{bot}, Count: 1}}}
	msgs := []pluginapi.Message{{"ts": "100.000001", "reactions": []any{map[string]any{"name": "file_cabinet", "users": []any{bot}, "count": 1}}}}
	ws := func(who string, owners ...string) pluginapi.Workspace {
		approval := pluginapi.Trigger{Who: "owner", Owners: owners, Reactions: []string{"file_cabinet"}}
		return pluginapi.Workspace{Trigger: pluginapi.Trigger{Who: who, Owners: owners, Reactions: []string{"file_cabinet"}}, Cleanup: pluginapi.CleanupPolicy{Approval: &approval}}
	}
	for _, c := range []struct {
		name          string
		ws            pluginapi.Workspace
		save, deletes bool
	}{
		{"anyone, bot not chosen", ws("any", "UOWNER"), true, false},
		{"anyone, bot chosen", ws("any", "UOWNER", bot), true, true},
		{"you and the bot", ws("owner", "UOWNER", bot), true, true},
		{"you only", ws("owner", "UOWNER"), false, false},
	} {
		save, e := core.Matches(c.ws.Trigger, root)
		if e != nil || save != c.save {
			t.Errorf("%s: saves %v (%v), want %v", c.name, save, e, c.save)
		}
		if deletes := cleanup.ThreadApproved(c.ws, msgs); deletes != c.deletes {
			t.Errorf("%s: deletes %v, want %v", c.name, deletes, c.deletes)
		}
	}
}
