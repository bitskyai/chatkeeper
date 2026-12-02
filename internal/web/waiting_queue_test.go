//go:build !noslack && !windows

package web

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// The threads waiting for a person's OK form one queue that is never limited
// to Activity's recent runs: a first install may ask about many at once.

// seedWaiting stores n threads whose delete waits for a person, oldest
// first, and returns their roots.
func seedWaiting(t *testing.T, f *builtinFixture, n int) map[string]bool {
	t.Helper()
	ep, on, e := f.a.syncEpoch(f.workspace())
	if e != nil || !on {
		t.Fatal("no delete epoch", on, e)
	}
	roots := map[string]bool{}
	start := time.Now().Add(-time.Duration(n) * time.Minute)
	for i := range n {
		root := fmt.Sprintf("1000000100.%06d", i)
		run := &runState{Steps: map[string]*stepState{stepDelete: {Status: statusConfirm, Error: askReason, Epoch: ep.id, At: start.Unix()}}}
		if e := f.a.saveRun("fixture", pluginapi.Key{Channel: "CFIXTURE", RootTS: root}, run, start.Add(time.Duration(i)*time.Minute)); e != nil {
			t.Fatal(e)
		}
		roots[root] = true
	}
	return roots
}

func (f *builtinFixture) deleteSteps(roots map[string]bool) map[string]*stepState {
	f.t.Helper()
	out := map[string]*stepState{}
	for root := range roots {
		run, e := f.a.loadRun("fixture", pluginapi.Key{Channel: "CFIXTURE", RootTS: root})
		if e != nil || run == nil || run.Steps[stepDelete] == nil {
			f.t.Fatal("run lost", root, e)
		}
		out[root] = run.Steps[stepDelete]
	}
	return out
}

var (
	deleteNowRoot = regexp.MustCompile(`name="root" value="([^"]+)"><button class="small" name="action" value="delete_now">`)
	nextPage      = regexp.MustCompile(`<a href="([^"]+)">Next</a>`)
)

// 150 threads waiting at once: Home says how many and links to the queue,
// and every one of them can be reached, page by page, with Keep and Delete
// now, although Activity's recent runs hold only 100.
func TestWaitingQueueReachesEveryThread(t *testing.T) {
	f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 0}}`)
	roots := seedWaiting(t, f, 150)
	send := f.session()
	home := send("GET", "/", nil).Body.String()
	if !strings.Contains(home, "150 threads are waiting for your OK.") || !strings.Contains(home, `href="/activity?show=waiting&amp;workspace=fixture#workspace-fixture"`) {
		t.Fatal("Home lacks the waiting line and its Review link")
	}
	seen := map[string]bool{}
	path, pages := "/activity?show=waiting", 0
	for path != "" {
		pages++
		if pages > 10 {
			t.Fatal("the pages never end")
		}
		page := send("GET", path, nil).Body.String()
		feed := feedOf(page)
		if !strings.Contains(feed, "Waiting for your OK (150)") || !strings.Contains(feed, "Keep all 150 in Slack") || !strings.Contains(feed, "Delete all 150") {
			t.Fatal(path, ": the queue lacks its count or Keep all:", feed)
		}
		got := deleteNowRoot.FindAllStringSubmatch(page, -1)
		if len(got) == 0 || len(got) > waitingPageSize || strings.Count(page, keepButton) < len(got) {
			t.Fatalf("%s: %d rows, %d Keep buttons", path, len(got), strings.Count(page, keepButton))
		}
		for _, m := range got {
			if seen[m[1]] {
				t.Fatal("listed twice:", m[1])
			}
			seen[m[1]] = true
		}
		path = ""
		if m := nextPage.FindStringSubmatch(page); m != nil {
			// A browser never sends the fragment.
			path, _, _ = strings.Cut(strings.ReplaceAll(m[1], "&amp;", "&"), "#")
		}
	}
	for root := range roots {
		if !seen[root] {
			t.Fatal("never listed:", root)
		}
	}
	if len(seen) != 150 || pages != 6 {
		t.Fatal("listed", len(seen), "on", pages, "pages")
	}
	// The newest first; the queue has no date or search filters.
	first := send("GET", "/activity?show=waiting", nil).Body.String()
	if m := deleteNowRoot.FindStringSubmatch(first); m == nil || m[1] != "1000000100.000149" {
		t.Fatal("not newest first", m)
	}
	if strings.Contains(first, `placeholder="Thread or channel"`) {
		t.Fatal("the queue offers a search it does not apply")
	}
}

// Keep all keeps every waiting thread, however many, in one click.
func TestWaitingQueueKeepAll(t *testing.T) {
	f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 0}}`)
	roots := seedWaiting(t, f, 150)
	send := f.session()
	page := send("GET", "/activity?show=waiting&page=3", nil).Body.String()
	res := send("POST", "/workflow/waiting", url.Values{"csrf": {csrfOf(t, page)}, "workspace": {"fixture"}, "action": {waitingKeep}})
	if res.Code != http.StatusSeeOther {
		t.Fatal(res.Code, res.Body.String())
	}
	for root, s := range f.deleteSteps(roots) {
		if s.Status != statusSkipped || s.Error != keptAll {
			t.Fatal("not kept:", root, s)
		}
	}
	if n := f.a.waitingCount("fixture"); n != 0 {
		t.Fatal("still waiting:", n)
	}
	if strings.Contains(send("GET", "/", nil).Body.String(), "waiting for your OK") {
		t.Fatal("Home still asks")
	}
	if got := feedOf(send("GET", "/activity?show=waiting", nil).Body.String()); !strings.Contains(got, "Nothing is waiting for your OK.") {
		t.Fatal(got)
	}
	if f.fake.Calls("chat.delete") != 0 {
		t.Fatal("Keep all deleted")
	}
}

// Delete all answers for every waiting thread, but more than the brake
// allows at once only pauses them: nothing is deleted until the person
// chooses Delete them on the brake. Within the limit they are scheduled,
// still counted by the brake.
func TestWaitingQueueDeleteAllHitsBrake(t *testing.T) {
	for _, n := range []int{deleteBrakeLimit + 1, 150, 5} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 0}}`)
			roots := seedWaiting(t, f, n)
			send := f.session()
			page := send("GET", "/activity?show=waiting", nil).Body.String()
			res := send("POST", "/workflow/waiting", url.Values{"csrf": {csrfOf(t, page)}, "workspace": {"fixture"}, "action": {waitingDelete}})
			if res.Code != http.StatusSeeOther {
				t.Fatal(res.Code, res.Body.String())
			}
			tripped, queued := f.a.brake("fixture")
			over := n > deleteBrakeLimit
			if tripped != over || over && queued != n {
				t.Fatal("brake", tripped, queued)
			}
			for root, s := range f.deleteSteps(roots) {
				want := statusScheduled
				if over {
					want = statusHeld
				}
				if s.Status != want || !s.Confirmed || s.Released {
					t.Fatal(root, s)
				}
			}
			if over {
				if home := send("GET", "/", nil).Body.String(); !strings.Contains(home, fmt.Sprintf("%d threads are queued for deletion.", n)) {
					t.Fatal("Home lacks the brake:", home)
				}
				time.Sleep(300 * time.Millisecond)
				if f.fake.Calls("chat.delete") != 0 {
					t.Fatal("deleted past the brake")
				}
			} else if q, e := f.a.queuedDeletes("fixture", pluginapi.Key{}); e != nil || q != n {
				t.Fatal("not counted by the brake", q, e)
			}
		})
	}
}
