//go:build !noslack && !windows

package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

const raceLink = "https://fixture.slack.com/archives/CFIXTURE/p1000000000000001"

var raceKey = pluginapi.Key{Channel: "CFIXTURE", RootTS: "1000000000.000001"}

// cutRead makes the next thread read, once armed, wait until whoever asked
// hangs up: a read only a cancelled context can end.
type cutRead struct {
	armed   atomic.Bool
	entered chan struct{}
}

// reading reports whether the armed read is under way.
func (h *cutRead) reading() bool {
	select {
	case <-h.entered:
		return true
	default:
		return false
	}
}

// newCutRead hooks reactions.get, the first call of every thread capture.
func newCutRead(hook *cutRead) func(*workflowFixture) {
	hook.entered = make(chan struct{})
	wrapped := false
	return func(f *workflowFixture) {
		if wrapped { // newWorkflowFixture configures twice
			return
		}
		wrapped = true
		plain := f.fake.Overrides["reactions.get"]
		f.fake.Overrides["reactions.get"] = func(w http.ResponseWriter, r *http.Request) {
			if hook.armed.CompareAndSwap(true, false) {
				close(hook.entered)
				<-r.Context().Done()
				return
			}
			plain(w, r)
		}
	}
}

// deleteNow runs ChatKeeper's own deletion of the saved thread.
func (f *workflowFixture) deleteNow() (map[string]any, error) {
	entry, ok := f.a.Manager.Entry("fixture")
	if !ok {
		return nil, errors.New("no workspace")
	}
	return f.a.deleteArchivedThread(context.Background(), entry, raceKey, "Built-in workflow", nil, nil)
}

// wait15 waits for ch or fails.
func wait15(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(15 * time.Second):
		t.Fatal("never happened: " + what)
	}
}

func wantSaved(t *testing.T, c slacktest.Completion) map[string]any {
	t.Helper()
	if c.Method != "functions.completeSuccess" {
		t.Fatal("step failed:", c.Body["error"])
	}
	out, _ := c.Body["outputs"].(map[string]any)
	if out["message_count"] != float64(1) {
		t.Fatal("outputs", out)
	}
	return out
}

// A step reading the thread when ChatKeeper's own delete of it starts ends
// from the saved copy (#131).
func TestWorkflowStepSurvivesDeleteOfItsThread(t *testing.T) {
	for _, action := range []string{pluginapi.ActionExportThread, pluginapi.ActionArchiveThread, pluginapi.ActionSaveFile} {
		t.Run(action, func(t *testing.T) {
			hook := &cutRead{}
			f := newWorkflowFixture(t, true, newCutRead(hook))
			wantSaved(t, f.runAs("UOWNER", pluginapi.ActionArchiveThread, map[string]any{"message_link": raceLink}))

			id := f.start(action, map[string]any{"message_link": raceLink, "user_id": "UOWNER"})
			nonce, ts := f.confirmNext("UOWNER")
			hook.armed.Store(true)
			f.confirm("UOWNER", nonce, ts, hook.reading)
			wait15(t, hook.entered, "the step's read")
			out, e := f.deleteNow()
			if e != nil || out["status"] != "deleted" || f.fake.Calls("chat.delete") != 1 {
				t.Fatal("the step held back the delete", out, e)
			}
			res := wantSaved(t, f.wait(id))
			switch action {
			case pluginapi.ActionExportThread:
				if !strings.Contains(fmt.Sprint(res["thread_markdown"]), "Deploy notes") {
					t.Fatal("export", res)
				}
			case pluginapi.ActionSaveFile:
				if b, e := os.ReadFile(fmt.Sprint(res["file_path"])); e != nil || !strings.Contains(string(b), "Deploy notes") {
					t.Fatal("file", e)
				}
			}
			// Later steps of the run: the message is gone, the link carries
			// no thread, and the new session remembers nothing.
			f.waitConnected()
			wantSaved(t, f.runAs("UOWNER", action, map[string]any{"message_link": raceLink}))
			c := f.runAs("UOWNER", pluginapi.ActionSearchArchive, map[string]any{"query": "Deploy"})
			if out, _ := c.Body["outputs"].(map[string]any); out["result_count"] != float64(1) {
				t.Fatal("search after delete", c.Method, c.Body)
			}
			c = f.runAs("UOWNER", pluginapi.ActionDeleteThread, map[string]any{"message_link": raceLink})
			if out, _ := c.Body["outputs"].(map[string]any); out["status"] != "cleaned" || f.fake.Calls("chat.delete") != 1 {
				t.Fatal("delete after delete", c.Method, c.Body)
			}
			if entry, ok := f.a.Manager.Entry("fixture"); !ok || deletedCopy(context.Background(), entry.Workspace, raceKey, true) == nil {
				t.Fatal("a step brought the deleted thread back")
			}
		})
	}
}

// A step cut off, or started, while ChatKeeper deletes something else waits
// and then reads the thread live; meanwhile it reads nothing.
func TestWorkflowStepWaitsForOtherDelete(t *testing.T) {
	hook := &cutRead{}
	f := newWorkflowFixture(t, true, newCutRead(hook))
	id := f.start(pluginapi.ActionExportThread, map[string]any{"message_link": raceLink, "user_id": "UOWNER"})
	nonce, ts := f.confirmNext("UOWNER")
	hook.armed.Store(true)
	f.confirm("UOWNER", nonce, ts, hook.reading)
	wait15(t, hook.entered, "the step's read")
	resume, e := f.a.Manager.SuspendCapture("fixture")
	if e != nil {
		t.Fatal(e)
	}
	reads := f.fake.Calls("reactions.get")
	// A second step, dispatched while capture is off.
	second := make(chan error, 1)
	actionHost{a: f.a, id: "fixture"}.Dispatch(pluginapi.ActionRequest{Action: pluginapi.ActionArchiveThread, Thread: raceKey, Actor: "UOWNER", VerifiedActor: "UOWNER", Access: memberAll{}}, func(_ context.Context, _ pluginapi.ActionResult, e error) { second <- e })
	time.Sleep(3 * stepPoll)
	if c, done := f.completed(id); done || len(second) != 0 {
		t.Fatal("a step ended while capture was off", c.Body)
	}
	if n := f.fake.Calls("reactions.get"); n != reads {
		t.Fatal("a step read Slack while capture was off", n-reads)
	}
	resume()
	wantSaved(t, f.wait(id))
	if e := <-second; e != nil {
		t.Fatal(e)
	}
	if f.fake.Calls("reactions.get") == reads {
		t.Fatal("the thread was not read again")
	}
}

type memberAll struct{}

func (memberAll) Member(context.Context, string, string) (bool, error)    { return true, nil }
func (memberAll) MemberNow(context.Context, string, string) (bool, error) { return true, nil }

// A step never waits for ever: past its patience it says so plainly.
func TestWorkflowStepPatienceEnds(t *testing.T) {
	old := stepPatience
	stepPatience = 2 * stepPoll
	f := newWorkflowFixture(t, true)
	// Runs before the fixture's own cleanup would; no step is left by then.
	defer func() { stepPatience = old }()
	resume, e := f.a.Manager.SuspendCapture("fixture")
	if e != nil {
		t.Fatal(e)
	}
	defer resume()
	entry, _ := f.a.Manager.Entry("fixture")
	_, e = f.a.archiveAction(context.Background(), entry, pluginapi.ActionRequest{Action: pluginapi.ActionArchiveThread, Thread: raceKey, Actor: "UOWNER", VerifiedActor: "UOWNER", Access: memberAll{}})
	if !errors.Is(e, errStepWaited) {
		t.Fatal(e)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, e = f.a.archiveAction(ctx, entry, pluginapi.ActionRequest{Action: pluginapi.ActionArchiveThread, Thread: raceKey, Actor: "UOWNER", VerifiedActor: "UOWNER", Access: memberAll{}})
	if e = plainStepError(e); e == nil || strings.Contains(e.Error(), "context") {
		t.Fatal(e)
	}
}

// A confirmed Delete step that meets another deletion of the same thread
// waits for it and reports the thread as already cleaned, deleting once.
func TestWorkflowDeleteStepWaitsForRunningDelete(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	wrapped := false
	f := newWorkflowFixture(t, true, func(f *workflowFixture) {
		if wrapped {
			return
		}
		wrapped = true
		plain := f.fake.Overrides["chat.delete"]
		f.fake.Overrides["chat.delete"] = func(w http.ResponseWriter, r *http.Request) {
			close(entered)
			<-release
			plain(w, r)
		}
	})
	// No client timeout: the test holds Slack's answer.
	f.a.opts.HTTP = &http.Client{Transport: f.fake.Client().Transport}
	wantSaved(t, f.runAs("UOWNER", pluginapi.ActionArchiveThread, map[string]any{"message_link": raceLink}))
	own := make(chan error, 1)
	go func() {
		_, e := f.deleteNow()
		own <- e
	}()
	wait15(t, entered, "ChatKeeper's own delete")
	type answer struct {
		out map[string]any
		err error
	}
	step := make(chan answer, 1)
	actionHost{a: f.a, id: "fixture"}.Dispatch(pluginapi.ActionRequest{Action: pluginapi.ActionDeleteThread, Thread: raceKey, Actor: "UOWNER", VerifiedActor: "UOWNER", Access: memberAll{}}, func(_ context.Context, r pluginapi.ActionResult, e error) { step <- answer{r.Outputs, e} })
	time.Sleep(3 * stepPoll)
	if len(step) != 0 {
		t.Fatal("the delete step did not wait", (<-step).err)
	}
	close(release)
	if e := <-own; e != nil {
		t.Fatal(e)
	}
	got := <-step
	if got.err != nil || got.out["status"] != "cleaned" || f.fake.Calls("chat.delete") != 1 {
		t.Fatal("delete step", got.out, got.err, f.fake.Calls("chat.delete"))
	}
}

func TestPlainStepError(t *testing.T) {
	for _, e := range []error{context.Canceled, context.DeadlineExceeded, errors.New("Slack API: context canceled"), fmt.Errorf("x: %w", context.DeadlineExceeded)} {
		if m := plainStepError(e).Error(); strings.Contains(m, "context") {
			t.Fatal(m)
		}
	}
	if plainStepError(nil) != nil || plainStepError(errStepWaited) != errStepWaited {
		t.Fatal("changed a plain error")
	}
}
