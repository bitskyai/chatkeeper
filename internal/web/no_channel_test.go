//go:build !noslack && !windows

package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// noChannelFixture is a workspace that watches every channel ChatKeeper is
// in, as browser setup leaves it. While in is false ChatKeeper is in no
// channel, like an app that was only just installed.
func noChannelFixture(t *testing.T, member bool) (*builtinFixture, *atomic.Bool) {
	t.Helper()
	in := &atomic.Bool{}
	in.Store(member)
	f := newBuiltinFixtureWith(t, `{delete: {enabled: true, undo_minutes: 10}}`, func(f *builtinFixture) {
		f.fake.Overrides["conversations.list"] = func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"ok":true,"channels":[{"id":"CFIXTURE","name":"fixture","context_team_id":"TFIXTURE","is_member":%t}]}`, in.Load())
		}
		f.fake.Overrides["users.conversations"] = func(w http.ResponseWriter, r *http.Request) {
			if in.Load() {
				fmt.Fprint(w, `{"ok":true,"channels":[{"id":"CFIXTURE","name":"fixture","context_team_id":"TFIXTURE"}]}`)
				return
			}
			fmt.Fprint(w, `{"ok":true,"channels":[]}`)
		}
	})
	path := filepath.Join(f.home, "config.yaml")
	cfg, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(path, []byte(strings.Replace(string(cfg), "channels: [CFIXTURE]", "channels: auto", 1)), 0600); e != nil {
		t.Fatal(e)
	}
	if e = f.a.Manager.Reload(); e != nil {
		t.Fatal(e)
	}
	f.waitConnected()
	return f, in
}

// tryIt drives the Try it screen of a workspace that setup just saved.
func tryIt(t *testing.T, f *builtinFixture) (get, post func() string) {
	t.Helper()
	entry, _ := f.a.Manager.Entry("fixture")
	z := &wizard{Simple: true, Platform: entry.Plugin.Manifest().ID, Step: 2, Workspace: "fixture", Data: pluginapi.SetupState{}, Credentials: entry.Credentials, TestStarted: time.Now()}
	do := func(r *http.Request) string {
		w := httptest.NewRecorder()
		f.a.simpleTry(w, r, "csrf", z, entry.Plugin)
		return visible(w.Body.String())
	}
	get = func() string { return do(httptest.NewRequest("GET", "/setup/step", nil)) }
	post = func() string { return do(httptest.NewRequest("POST", "/setup/post-test", nil)) }
	// The first view may wait for the first read of the lists.
	get()
	slack.SettleFacts()
	return get, post
}

const (
	noChannelLine = "ChatKeeper isn&#39;t in any channel yet, so it can&#39;t see reactions there. In Slack, open a channel and type /invite @ChatKeeper."
	deadEnd       = "Pick a channel"
)

// A newly installed app is in no channel. Try it says so and how to add
// ChatKeeper, instead of offering a test thread that can only fail; once the
// person has added it, the same button posts the thread.
func TestTryItSaysHowToAddChatKeeperToAChannel(t *testing.T) {
	f, in := noChannelFixture(t, false)
	get, post := tryIt(t, f)
	page := get()
	for _, want := range []string{noChannelLine, "Then react with", "Post a test thread", "Waiting for ChatKeeper to be added to a channel…", "pick channels on the Workflow page"} {
		if !strings.Contains(page, want) {
			t.Fatalf("Try it lacks %q: %s", want, strings.Join(strings.Fields(page), " "))
		}
	}
	for _, not := range []string{deadEnd, "Waiting for your reaction", "in a channel ChatKeeper is in"} {
		if strings.Contains(page, not) {
			t.Fatalf("Try it shows %q", not)
		}
	}
	if m := rebuiltBanned.FindString(page); m != "" {
		t.Fatalf("Try it shows %q", m)
	}
	// The screen polls: the notice costs the platform nothing.
	listed := f.fake.Calls("conversations.list")
	for range 20 {
		if !strings.Contains(get(), noChannelLine) {
			t.Fatal("a poll lost the notice")
		}
	}
	slack.SettleFacts()
	if got := f.fake.Calls("conversations.list"); got != listed {
		t.Fatalf("20 polls of Try it listed channels %d times", got-listed)
	}

	page = post()
	if strings.Contains(page, deadEnd) || !strings.Contains(page, "ChatKeeper still isn&#39;t in any channel. Add it to one, then try again.") || !strings.Contains(page, noChannelLine) {
		t.Fatalf("a test thread with no channel: %s", strings.Join(strings.Fields(page), " "))
	}
	if n := f.fake.Calls("chat.postMessage"); n != 0 {
		t.Fatalf("posted %d messages with no channel", n)
	}

	in.Store(true)
	page = post()
	if !strings.Contains(page, "Test thread posted.") || strings.Contains(page, "isn&#39;t in any channel") || strings.Contains(page, "Waiting for ChatKeeper") {
		t.Fatalf("after ChatKeeper was added: %s", strings.Join(strings.Fields(page), " "))
	}
	if n := f.fake.Calls("chat.postMessage"); n != 2 {
		t.Fatalf("the test thread took %d posts", n)
	}
}

// With a channel, Try it is as it was.
func TestTryItWithAChannelIsUnchanged(t *testing.T) {
	f, _ := noChannelFixture(t, true)
	get, post := tryIt(t, f)
	page := get()
	if !strings.Contains(page, "on a thread in #fixture — or let ChatKeeper post a test thread for you.") || !strings.Contains(page, "Waiting for your reaction…") || strings.Contains(page, "/invite") || strings.Contains(page, "any channel") {
		t.Fatalf("Try it with a channel: %s", strings.Join(strings.Fields(page), " "))
	}
	if page = post(); !strings.Contains(page, "Test thread posted.") || f.fake.Calls("chat.postMessage") != 2 {
		t.Fatalf("no test thread: %s", strings.Join(strings.Fields(page), " "))
	}
}

// Home says once, calmly, that the workflow cannot start, with one button
// to where it is fixed. It reads stored facts: showing it asks the platform
// nothing.
func TestHomeSaysWhenChatKeeperIsInNoChannel(t *testing.T) {
	old := probeEvery
	probeEvery = 0
	t.Cleanup(func() { probeEvery = old })
	home := func(f *builtinFixture) string {
		send := f.session()
		send("GET", "/", nil)
		f.settle(t)
		return send("GET", "/", nil).Body.String()
	}
	f, in := noChannelFixture(t, false)
	// Setup's last screen has read the channel list, so the very first view
	// of Home has the notice: it does not wait for the check behind Home.
	tryIt(t, f)
	first := f.session()("GET", "/", nil).Body.String()
	if !strings.Contains(visible(first), noChannelLine) || strings.Contains(first, "Working · instant") {
		t.Fatalf("the first view of Home: %s", strings.Join(strings.Fields(visible(first)), " "))
	}
	page := home(f)
	if n := strings.Count(visible(page), noChannelLine); n != 1 {
		t.Fatalf("Home shows the notice %d times: %s", n, strings.Join(strings.Fields(visible(page)), " "))
	}
	if !strings.Contains(page, `<a class="button small" href="/workflow?open=channels&amp;workspace=fixture">Pick channels</a>`) {
		t.Fatal("the notice has no button to Workflow")
	}
	if strings.Contains(page, "Working · instant") {
		t.Fatal("Home says Working while the workflow cannot start")
	}
	calls := func() int { return f.fake.Calls("conversations.list") + f.fake.Calls("users.conversations") }
	send, before := f.session(), calls()
	for range 20 {
		send("GET", "/", nil)
	}
	f.settle(t)
	if got := calls(); got != before {
		t.Fatalf("20 views of Home asked the platform %d times", got-before)
	}

	// Added to a channel: the notice goes once the list is read again.
	in.Store(true)
	entry, _ := f.a.Manager.Entry("fixture")
	if e := factReaderOf(entry).Refresh(t.Context(), entry.Workspace, f.a.factEnv(entry), pluginapi.FactChannels); e != nil {
		t.Fatal(e)
	}
	if e := factReaderOf(entry).Refresh(t.Context(), entry.Workspace, f.a.factEnv(entry), pluginapi.FactHealth); e != nil {
		t.Fatal(e)
	}
	f.a.forgetProbe("fixture")
	if page = home(f); strings.Contains(page, "any channel") {
		t.Fatalf("in a channel: %s", strings.Join(strings.Fields(visible(page)), " "))
	}

	// Chosen channels never get it.
	chosen := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 10}}`)
	if page = home(chosen); strings.Contains(page, "any channel") {
		t.Fatalf("chosen channels: %s", strings.Join(strings.Fields(visible(page)), " "))
	}
}
