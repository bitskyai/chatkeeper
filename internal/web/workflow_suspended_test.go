//go:build !noslack && !windows

package web

import (
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// liveWhileSuspended waits for a live connection opened after `before`
// connections, while capture is still suspended. Without one the platform has
// nowhere to deliver a step, and fails it in its own words (#138).
func (f *workflowFixture) liveWhileSuspended(before int) {
	f.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if !f.a.Manager.IsSuspended("fixture") {
			f.t.Fatal("capture is no longer suspended")
		}
		if f.fake.Sockets() > before && f.fake.Connected() {
			return
		}
	}
	f.t.Fatal("no live connection while capture is suspended: a workflow step sent now is never answered")
}

// confirmed reports whether a confirmation click was taken.
func (f *workflowFixture) confirmed() bool {
	for _, p := range f.fake.Posts() {
		if p.Method == "chat.update" {
			return true
		}
	}
	return false
}

// A step the platform sends while a delete has capture suspended is received,
// confirmed, held back without reading anything, and run once capture is
// back (#138). It used to be lost: the only live connection was closed.
func TestWorkflowStepSentWhileCaptureSuspendedRuns(t *testing.T) {
	f := newWorkflowFixture(t, true)
	before := f.fake.Sockets()
	resume, e := f.a.Manager.SuspendCapture("fixture")
	if e != nil {
		t.Fatal(e)
	}
	defer resume()
	f.liveWhileSuspended(before)
	reads := f.fake.Calls("reactions.get")

	id := f.start(pluginapi.ActionArchiveThread, map[string]any{"message_link": raceLink, "user_id": "UOWNER"})
	nonce, ts := f.confirmNext("UOWNER")
	f.confirm("UOWNER", nonce, ts, f.confirmed)
	time.Sleep(3 * stepPoll)
	if c, done := f.completed(id); done {
		t.Fatal("the step ended while capture was off", c.Method, c.Body)
	}
	if n := f.fake.Calls("reactions.get"); n != reads {
		t.Fatal("the step read the thread while capture was off", n-reads)
	}
	if !f.a.Manager.IsSuspended("fixture") {
		t.Fatal("a step resumed capture")
	}
	resume()
	wantSaved(t, f.wait(id))

	// Capture's own connection takes over; the stand-in closes.
	f.waitConnected()
	for deadline := time.Now().Add(10 * time.Second); f.fake.Live() != 1; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("live connections after capture resumed:", f.fake.Live())
		}
	}
	wantSaved(t, f.runAs("UOWNER", pluginapi.ActionArchiveThread, map[string]any{"message_link": raceLink}))
}

// The same during ChatKeeper's own delete, held inside chat.delete: the step
// arrives, the delete is neither delayed nor repeated, and the step then
// completes from the saved copy of the thread that was deleted.
func TestWorkflowStepSentDuringDeleteIsAnswered(t *testing.T) {
	entered, held := make(chan struct{}), make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(held) }) }
	wrapped := false
	f := newWorkflowFixture(t, true, func(f *workflowFixture) {
		if wrapped {
			return
		}
		wrapped = true
		plain := f.fake.Overrides["chat.delete"]
		f.fake.Overrides["chat.delete"] = func(w http.ResponseWriter, r *http.Request) {
			close(entered)
			<-held
			plain(w, r)
		}
	})
	// A failing test must not leave the delete waiting for ever.
	t.Cleanup(release)
	// No client timeout: the test holds the delete's answer.
	f.a.opts.HTTP = &http.Client{Transport: f.fake.Client().Transport}
	wantSaved(t, f.runAs("UOWNER", pluginapi.ActionArchiveThread, map[string]any{"message_link": raceLink}))

	before := f.fake.Sockets()
	type deleted struct {
		out map[string]any
		err error
	}
	own := make(chan deleted, 1)
	go func() {
		out, e := f.deleteNow()
		own <- deleted{out, e}
	}()
	wait15(t, entered, "ChatKeeper's own delete")
	f.liveWhileSuspended(before)

	updates := len(f.fake.Posts())
	id := f.start(pluginapi.ActionSaveFile, map[string]any{"message_link": raceLink, "user_id": "UOWNER"})
	nonce, ts := f.confirmNext("UOWNER")
	f.confirm("UOWNER", nonce, ts, func() bool {
		for _, p := range f.fake.Posts()[updates:] {
			if p.Method == "chat.update" {
				return true
			}
		}
		return false
	})
	time.Sleep(3 * stepPoll)
	if c, done := f.completed(id); done {
		t.Fatal("the step ended before the delete did", c.Method, c.Body)
	}
	if len(own) != 0 {
		t.Fatal("the delete ended while its request was held")
	}
	release()
	got := <-own
	if got.err != nil || got.out["status"] != "deleted" || f.fake.Calls("chat.delete") != 1 {
		t.Fatal("the step disturbed the delete", got.out, got.err, f.fake.Calls("chat.delete"))
	}
	wantSaved(t, f.wait(id))
}
