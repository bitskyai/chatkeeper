//go:build !noslack && !windows

package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// pageClock moves the clock of the plugin's snapshot and of what the pages
// keep, together.
type pageClock struct {
	mu sync.Mutex
	t  time.Time
}

func newPageClock(t *testing.T) *pageClock {
	c := &pageClock{t: time.Now()}
	t.Cleanup(slack.SetClock(c.Now))
	old := hostNow
	hostNow = c.Now
	t.Cleanup(func() { hostNow = old })
	return c
}
func (c *pageClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *pageClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// homeFake is what a Home test changes about the fake while the app runs.
// The answers are installed before the app starts and read these switches,
// so no test replaces a handler under a running app.
type homeFake struct {
	// plan is what team.billing.info answers with.
	plan atomic.Value
	// admin: the owner of the user token is an admin.
	admin atomic.Bool
	// slow, when not zero, makes the member list answer "slow down" with
	// that many seconds to wait.
	slow atomic.Int32
}

// newHomeFixture is newRulesFixture with a fake the test can change.
func newHomeFixture(t *testing.T) (*builtinFixture, func(method, path string, v url.Values) *http.Response, *homeFake) {
	fake := &homeFake{}
	fake.plan.Store(`{"ok":true}`)
	f := newBuiltinFixtureWith(t, simpleWorkflow, func(f *builtinFixture) {
		f.trigger, f.cleanup = simpleTrigger, simpleCleanup
		ownerToken(t, f)
		f.fake.Overrides["team.billing.info"] = func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, fake.plan.Load().(string)) }
		f.fake.Overrides["users.info"] = func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"ok":true,"user":{"id":%q,"name":"owner","is_admin":%t}}`, r.URL.Query().Get("user"), fake.admin.Load())
		}
		f.fake.Overrides["users.list"] = func(w http.ResponseWriter, r *http.Request) {
			if wait := fake.slow.Load(); wait > 0 {
				w.Header().Set("Retry-After", fmt.Sprint(wait))
				w.WriteHeader(429)
				return
			}
			fmt.Fprint(w, `{"ok":true,"members":[{"id":"UOWNER","profile":{"display_name":"Fixture owner"}}]}`)
		}
	})
	send := f.session()
	w := send("GET", "/workflow?workspace=fixture", nil)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	csrf := csrfOf(t, w.Body.String())
	return f, func(method, path string, v url.Values) *http.Response {
		if v == nil {
			v = url.Values{}
		}
		if method == "POST" {
			v.Set("csrf", csrf)
		}
		return send(method, path, v).Result()
	}, fake
}

// largeWorkspace is the acceptance workspace on the fake: 450 members on 3
// pages, 250 channels on 2 pages of each channel method, custom emoji.
func largeWorkspace(f *builtinFixture) {
	page := func(r *http.Request, total int) (from, to int, next string) {
		fmt.Sscanf(r.URL.Query().Get("cursor"), "page-%d", &from)
		to = min(from+200, total)
		if to < total {
			next = fmt.Sprintf("page-%d", to)
		}
		return from, to, next
	}
	f.fake.Overrides["users.list"] = func(w http.ResponseWriter, r *http.Request) {
		from, to, next := page(r, 450)
		members := []any{map[string]any{"id": "UOWNER", "name": "owner", "profile": map[string]any{"display_name": "Owner"}}}
		for i := from + 1; i < to; i++ {
			members = append(members, map[string]any{"id": fmt.Sprintf("UFIXTURE%04d", i), "name": fmt.Sprintf("person%04d", i)})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "members": members, "response_metadata": map[string]any{"next_cursor": next}})
	}
	channels := func(w http.ResponseWriter, r *http.Request) {
		from, to, next := page(r, 250)
		list := []any{}
		for i := from; i < to; i++ {
			c := map[string]any{"id": fmt.Sprintf("CFIXTURE%04d", i), "name": fmt.Sprintf("channel-%04d", i), "is_member": i < 40}
			if i == 0 {
				c["id"], c["name"] = "CFIXTURE", "fixture"
			}
			list = append(list, c)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "channels": list, "response_metadata": map[string]any{"next_cursor": next}})
	}
	f.fake.Overrides["users.conversations"], f.fake.Overrides["conversations.list"] = channels, channels
}

// pageMethods are the methods a page's data comes from. None of them is
// called by capture in this fixture, so their totals are the pages' alone.
var pageMethods = []string{"users.list", "emoji.list", "users.conversations", "conversations.list", "team.billing.info", "bots.info"}

// settle waits until the background checks behind the pages are done.
func (f *builtinFixture) settle(t *testing.T) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(time.Millisecond) {
		f.a.probeMu.Lock()
		p := f.a.probes["fixture"]
		busy := p != nil && p.running
		f.a.probeMu.Unlock()
		if !busy {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the check behind Home never finished")
		}
	}
	slack.SettleFacts()
}

// Stage A, end to end: Home and Workflow open in several tabs for ten
// minutes, each polling every five seconds, cause no call of their own.
// What the fake sees is the refresher's schedule, the same for 1 tab and
// for 10: members and emoji once, channels at most three times.
func TestOpenPagesNeverCallThePlatform(t *testing.T) {
	old := probeEvery
	probeEvery = 0
	t.Cleanup(func() { probeEvery = old })
	totals := map[int]map[string]int{}
	clock := newPageClock(t)
	for _, tabs := range []int{1, 2, 10} {
		f := newBuiltinFixtureWith(t, simpleWorkflow, func(f *builtinFixture) {
			f.trigger, f.cleanup = simpleTrigger, simpleCleanup
			ownerToken(t, f)
			largeWorkspace(f)
		})
		send := f.session()
		start := map[string]int{}
		for _, m := range pageMethods {
			start[m] = f.fake.Calls(m)
		}
		var home, workflow, people string
		for elapsed := time.Duration(0); elapsed <= 10*time.Minute; elapsed += 5 * time.Second {
			for range tabs {
				home = send("GET", "/", nil).Body.String()
				w := send("GET", "/workflow?workspace=fixture", nil)
				if w.Code != 200 {
					t.Fatal(w.Code)
				}
				workflow = w.Body.String()
				// The Workflow page's people picker asks for its list.
				people = send("GET", "/api/people?workspace=fixture", nil).Body.String()
			}
			f.settle(t)
			clock.Advance(5 * time.Second)
		}
		got := map[string]int{}
		for _, m := range pageMethods {
			got[m] = f.fake.Calls(m) - start[m]
		}
		totals[tabs] = got
		if !strings.Contains(home, "</strong> react with <strong>") || !strings.Contains(people, "person0449") || !strings.Contains(workflow, "channel-0249") {
			t.Fatalf("%d tabs: the pages lack the workspace's people and channels: %s", tabs, visible(home))
		}
		if got["users.list"] != 3 || got["emoji.list"] != 1 {
			t.Errorf("%d tabs: members were read with %d calls (one read is 3) and emoji with %d", tabs, got["users.list"], got["emoji.list"])
		}
		for _, m := range []string{"users.conversations", "conversations.list"} {
			if got[m] < 2 || got[m] > 6 || got[m]%2 != 0 {
				t.Errorf("%d tabs: %s was called %d times (at most 3 reads of 2 calls)", tabs, m, got[m])
			}
		}
		if got["team.billing.info"] > 2 || got["bots.info"] > 2 {
			t.Errorf("%d tabs: plan %d, app %d", tabs, got["team.billing.info"], got["bots.info"])
		}
	}
	for _, tabs := range []int{2, 10} {
		for _, m := range pageMethods {
			if totals[tabs][m] != totals[1][m] {
				t.Errorf("%s: %d calls with %d tabs, %d with one", m, totals[tabs][m], tabs, totals[1][m])
			}
		}
	}
	t.Logf("calls in ten minutes with Home and Workflow open, any number of tabs: %v", totals[1])
}

// A forced 429 shows on Home as one calm line with the time it continues
// and how long that is, changes the status word, and goes away by itself.
func TestHomeShowsTheSlowDownAndClearsIt(t *testing.T) {
	clock := newPageClock(t)
	f, do, fake := newHomeFixture(t)
	f.settle(t)
	if page := body(t, do("GET", "/", nil)); strings.Contains(page, "slow down") || !strings.Contains(page, "Working · instant") {
		t.Fatalf("slowed down before anything happened: %s", visible(page))
	}
	fake.slow.Store(40)
	started := time.Now()
	r := do("POST", "/api/facts/refresh", url.Values{"workspace": {"fixture"}, "kind": {"people"}})
	if r.StatusCode != 502 || time.Since(started) > 5*time.Second {
		t.Fatalf("a refresh during a slow-down: %d after %v", r.StatusCode, time.Since(started))
	}
	if answer := body(t, r); !strings.Contains(answer, "asked ChatKeeper to slow down") {
		t.Fatalf("the refresh did not say why: %s", answer)
	}
	page := visible(body(t, do("GET", "/", nil)))
	until := clock.Now().Add(40 * time.Second).Local().Format("3:04 PM")
	for _, want := range []string{
		"⏸ Slack asked ChatKeeper to slow down. It will continue at",
		until,
		"(in 40 seconds). Nothing is lost; marked threads are saved as soon as it resumes.",
		"Slowed down by Slack · continues",
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("Home lacks %q: %s", want, page)
		}
	}
	if strings.Contains(page, "Make it instant") || strings.Contains(page, "429") || strings.Contains(page, "users.list") {
		t.Fatalf("one slow-down shows more than the calm line: %s", page)
	}
	// The people it already had are still there.
	if dir := f.a.directory(t.Context(), "fixture"); len(dir.People) == 0 || dir.Problems[pluginapi.FactPeople] == "" || dir.Rate.Method != "users.list" {
		t.Fatalf("people %d, problem %q, rate %+v", len(dir.People), dir.Problems[pluginapi.FactPeople], dir.Rate)
	}
	clock.Advance(25 * time.Second)
	if page = visible(body(t, do("GET", "/", nil))); !strings.Contains(page, "(in 15 seconds)") || !strings.Contains(page, until) {
		t.Fatalf("the line did not count down: %s", page)
	}
	clock.Advance(16 * time.Second)
	if page = visible(body(t, do("GET", "/", nil))); strings.Contains(page, "slow down") || strings.Contains(page, "Slowed down") || !strings.Contains(page, "Working · instant") {
		t.Fatalf("the line did not clear itself: %s", page)
	}
}

// The slow-down line itself: the wait in words, the hint only when it
// keeps happening, and the stretched pace the plugin reports.
func TestSlowDownLine(t *testing.T) {
	now := time.Date(2026, 11, 30, 15, 41, 20, 0, time.Local)
	hint := pluginapi.Capability{Key: "slow_down", State: pluginapi.CapabilityLimited, Why: "This usually means ChatKeeper watches many channels without the App-Level Token.", FixLabel: "Make it instant", FixURL: "/settings/connect?step=app_token&workspace=fixture"}
	render := func(facts pluginapi.WorkspaceFacts) string {
		var b strings.Builder
		if e := pages.ExecuteTemplate(&b, "slowdown", slowdown(facts, "Slack", now)); e != nil {
			t.Fatal(e)
		}
		return b.String()
	}
	if got := render(pluginapi.WorkspaceFacts{}); got != "" {
		t.Fatalf("nothing waiting: %q", got)
	}
	if got := render(pluginapi.WorkspaceFacts{Rate: pluginapi.RateState{Until: now.Add(-time.Second)}}); got != "" {
		t.Fatalf("a slow-down that is over: %q", got)
	}
	waiting := pluginapi.WorkspaceFacts{Rate: pluginapi.RateState{Until: now.Add(40 * time.Second), Method: "conversations.history"}}
	got := visible(render(waiting))
	if !strings.Contains(got, "⏸ Slack asked ChatKeeper to slow down. It will continue at") || !strings.Contains(got, "3:42 PM") || !strings.Contains(got, "(in 40 seconds). Nothing is lost; marked threads are saved as soon as it resumes.") {
		t.Fatal(got)
	}
	if strings.Contains(got, "conversations.history") || strings.Contains(got, "Make it instant") {
		t.Fatalf("the line shows the method or a hint: %s", got)
	}
	waiting.Capabilities = []pluginapi.Capability{hint}
	if got = render(waiting); !strings.Contains(got, hint.Why) || !strings.Contains(got, `<a href="/settings/connect?step=app_token&amp;workspace=fixture"><strong>Make it instant</strong></a>`) {
		t.Fatalf("no hint after repeated slow-downs: %s", got)
	}
	for wait, words := range map[time.Duration]string{time.Second: "1 second", 59 * time.Second: "59 seconds", 61 * time.Second: "1 minute", 10 * time.Minute: "10 minutes"} {
		if got := waitWords(wait); got != words {
			t.Errorf("%v reads %q, want %q", wait, got, words)
		}
	}
	// A stretched pace is said with its reason, slow-down or not.
	paced := pluginapi.WorkspaceFacts{Rate: pluginapi.RateState{CaptureEvery: 5 * time.Minute, CaptureWhy: "Checking 40 channels takes longer than the usual two minutes."}}
	if got = visible(render(paced)); !strings.Contains(got, "ChatKeeper now checks every 5 minutes. Checking 40 channels takes longer than the usual two minutes.") || strings.Contains(got, "slow down") {
		t.Fatal(got)
	}

	// The shared partial takes the bare state, as its contract says.
	var b strings.Builder
	if e := pages.ExecuteTemplate(&b, "notice", waiting.Rate); e != nil || !strings.Contains(b.String(), "was asked to slow down. It will continue at") || !strings.Contains(b.String(), "3:42 PM") {
		t.Fatal(e, b.String())
	}
	b.Reset()
	if e := pages.ExecuteTemplate(&b, "notice", pluginapi.RateState{}); e != nil || b.Len() != 0 {
		t.Fatal(e, b.String())
	}
}

// The capability partials: one line per thing, the sentence and the fix
// from the plugin, nothing for what the list does not name.
func TestCapabilityPartials(t *testing.T) {
	list := []pluginapi.Capability{
		{Key: "save", State: pluginapi.CapabilityOK},
		{Key: "delete_all", State: pluginapi.CapabilityLimited, Why: "Only your own messages.", FixLabel: "Ask an admin"},
		{Key: "instant", State: pluginapi.CapabilityLimited, Why: "Checks every 2 minutes.", FixLabel: "Add it", FixURL: "/settings/connect?workspace=fixture"},
		{Key: "builder_steps", State: pluginapi.CapabilityUnavailable, Why: "Needs a paid plan.", FixLabel: "Open the editor", FixURL: "/workflow"},
		{Key: "plan", State: pluginapi.CapabilityOK, Why: "Your plan: Free"},
		{Key: "slow_down", State: pluginapi.CapabilityLimited, Why: "Not a line of the report."},
		{Key: "something_new", State: pluginapi.CapabilityOK, Why: "Not known here."},
	}
	var b strings.Builder
	if e := pages.ExecuteTemplate(&b, "capabilities", list); e != nil {
		t.Fatal(e)
	}
	got := b.String()
	for _, want := range []string{
		`<span class="mark">✓</span> <strong>Save threads</strong></li>`,
		`<strong>Delete threads</strong> <span class="badge">Limited</span> Only your own messages.</li>`,
		`<strong>Instant</strong> <span class="badge">Limited</span> Checks every 2 minutes. <a class="small-link" href="/settings/connect?workspace=fixture">Add it</a>`,
		`<strong>Workflow Builder steps</strong> <span class="badge">Not available</span> Needs a paid plan. <a class="small-link" href="/workflow">Open the editor</a>`,
		`<span class="mark">✓</span> Your plan: Free</li>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the report lacks %q: %s", want, got)
		}
	}
	if strings.Contains(got, "Not a line") || strings.Contains(got, "Not known here") || strings.Count(got, "<li") != 5 {
		t.Errorf("the report shows a line it does not know: %s", got)
	}
	b.Reset()
	if e := pages.ExecuteTemplate(&b, "capabilities", []pluginapi.Capability(nil)); e != nil || b.Len() != 0 {
		t.Fatal(e, b.String())
	}
	b.Reset()
	if e := pages.ExecuteTemplate(&b, "unavailable", list[3]); e != nil {
		t.Fatal(e)
	}
	if got = b.String(); !strings.Contains(got, `<strong>Workflow Builder steps</strong> <span class="badge">Not available</span>`) || !strings.Contains(got, `Needs a paid plan. <a class="button secondary small" href="/workflow">Open the editor</a>`) {
		t.Fatal(got)
	}
	for _, none := range []pluginapi.Capability{{}, list[0]} {
		b.Reset()
		if e := pages.ExecuteTemplate(&b, "unavailable", none); e != nil || b.Len() != 0 {
			t.Fatalf("%+v: %v %q", none, e, b.String())
		}
	}
}

// On a Free workspace Home answers "why can't I use the automation steps?"
// under "What works": the sentence from the plugin and where to go instead.
func TestHomeSaysWhatWorksOnAFreePlan(t *testing.T) {
	f, do, fake := newHomeFixture(t)
	// Finish the initial reads before changing the fake and forgetting records;
	// an in-flight read could otherwise restore the previous admin answer.
	f.settle(t)
	fake.plan.Store(`{"ok":true,"plan":"free"}`)
	fake.admin.Store(true)
	f.a.forgetDirectory("fixture")
	body(t, do("GET", "/workflow?workspace=fixture", nil))
	f.settle(t)
	// Workflow may have cached its lists before the background identity,
	// admin and plan reads finished. Home must read the completed snapshot,
	// even while that earlier page answer is still within factsAge.
	factsCache.Store(factsKey{f.a, "fixture"}, factsAt{
		at: hostNow(), facts: pluginapi.WorkspaceFacts{},
	})
	page := body(t, do("GET", "/", nil))
	for _, want := range []string{
		`<details class="works" id="works-fixture" hx-preserve><summary>What works here</summary><div id="works-list-fixture" hx-get="/" hx-trigger="every 5s" hx-select="#works-list-fixture" hx-swap="outerHTML">`,
		`<strong>Workflow Builder steps</strong> <span class="badge">Not available</span> Workflow Builder steps need a paid Slack plan. Your workspace is on Free. The built-in workflow does the same job. <a class="small-link" href="/workflow?workspace=fixture">Open Workflow</a>`,
		`<strong>Older messages</strong> <span class="badge">Limited</span> Slack&#39;s Free plan hides messages older than 90 days. ChatKeeper can only save what Slack still shows.`,
		`<span class="mark">✓</span> <strong>Save threads</strong>`,
		`<span class="mark">✓</span> <strong>Delete threads</strong>`,
		`<span class="mark">✓</span> <strong>Instant</strong>`,
		"Your Slack plan: Free",
		"+ Add another workspace",
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("Home lacks %q: %s", want, page)
		}
	}
	// What works sits in the card, above Recent. Home's five-second swap
	// keeps it as it is (so an opened list stays open); the list refreshes
	// itself. TestBrowserHome checks both in a browser.
	if works, recent := strings.Index(page, `<details class="works"`), strings.Index(page, "<h3>Recent</h3>"); works < 0 || recent < works {
		t.Fatal("What works is not above Recent")
	}
	if strings.Contains(page, "can't see your Slack plan") {
		t.Fatalf("a known plan is called unknown: %s", visible(page))
	}
}

// Home's problems use the plugin's sentences, with the same one fix.
func TestHomeProblemsUseTheCapabilitySentences(t *testing.T) {
	f, do, _ := newHomeFixture(t)
	ws := f.a.running("fixture").Entry.Workspace
	if !deleteOn(ws) {
		t.Fatal("the fixture does not delete")
	}
	f.a.forgetDirectory("fixture")
	f.a.forgetProbe("fixture")
	var page string
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		page = body(t, do("GET", "/", nil))
		f.settle(t)
		if strings.Contains(page, "<strong>Delete threads</strong>") {
			break
		}
	}
	if !strings.Contains(page, `<strong>Delete threads</strong> <span class="badge">Limited</span> You&#39;re not a Slack admin, so Slack only lets ChatKeeper delete your own messages. Threads with other people&#39;s messages are saved and stay in Slack.`) {
		t.Fatalf("Home does not say the member limit: %s", visible(page))
	}
}
