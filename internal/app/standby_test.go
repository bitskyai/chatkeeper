//go:build !noslack

package app_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/storage"

	"github.com/bitskyai/chatkeeper/internal/app"
	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

var standbyRuns atomic.Int64

// dispatched records the actions handed to the host and completes each.
type dispatched chan pluginapi.ActionRequest

func (d dispatched) Dispatch(req pluginapi.ActionRequest, complete pluginapi.ActionComplete) {
	d <- req
	go complete(context.Background(), pluginapi.ActionResult{Outputs: map[string]any{"result": "synthetic"}}, nil)
}

// standbyManager runs one workspace with a live connection; steps says
// whether it takes workflow steps. timeout, when given, bounds each Slack
// request instead of the fake's default.
func standbyManager(t *testing.T, steps bool, timeout ...time.Duration) (*app.Manager, *slacktest.Server, dispatched) {
	t.Helper()
	home := t.TempDir()
	p := filepath.Join(home, "config.yaml")
	// A token of its own: the plugin paces reads per token for the whole
	// process, and these tests must not wait for other tests' reads.
	t.Setenv("SYNTHETIC_BOT", fmt.Sprintf("xoxb-synthetic-standby-%d", standbyRuns.Add(1)))
	t.Setenv("SYNTHETIC_APP", "xapp-synthetic")
	data := fmt.Sprintf("workspaces:\n- id: fixture\n  platform: slack\n  team_id: TFIXTURE\n  channels: [CFIXTURE]\n  bot_token_env: SYNTHETIC_BOT\n  app_token_env: SYNTHETIC_APP\n  workflow_steps: %t\n  storage: {path: %q}\n", steps, filepath.Join(home, "archive"))
	if e := os.WriteFile(p, []byte(data), 0600); e != nil {
		t.Fatal(e)
	}
	fake := slacktest.New(t)
	client := fake.Client()
	if len(timeout) > 0 {
		client = fake.ClientTimeout(timeout[0])
	}
	m := app.New(context.Background(), p, nil, client)
	got := make(dispatched, 16)
	m.Actions = func(string) pluginapi.ActionDispatcher { return got }
	t.Cleanup(m.Close)
	if e := m.Reload(); e != nil {
		t.Fatal(e)
	}
	captureConnected(t, m, fake)
	return m, fake, got
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("never happened: " + what)
		}
	}
}

// captureConnected waits until capture's own connection is the only one.
func captureConnected(t *testing.T, m *app.Manager, fake *slacktest.Server) {
	t.Helper()
	eventually(t, "capture's live connection alone", func() bool {
		return m.List()[0].Runtime.Health().RealtimeConnected && fake.Live() == 1
	})
}

func step(fake *slacktest.Server, id string) {
	fake.Emit("TFIXTURE", map[string]any{"type": "function_executed", "function": map[string]any{"callback_id": pluginapi.ActionSearchArchive}, "inputs": map[string]any{"query": "synthetic"}, "function_execution_id": id, "bot_access_token": "xwfp-synthetic"})
}

func wantStep(t *testing.T, got dispatched) {
	t.Helper()
	select {
	case req := <-got:
		if req.Action != pluginapi.ActionSearchArchive || req.Query != "synthetic" {
			t.Fatal("step", req.Action, req.Query)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a step sent while capture was suspended never reached the host")
	}
}

// While capture is suspended a workspace that takes steps keeps exactly one
// live connection, shared by nested suspensions; a step sent then reaches the
// host; and capture's own connection replaces it afterwards (#138).
func TestSuspendedCaptureStillReceivesSteps(t *testing.T) {
	m, fake, got := standbyManager(t, true)
	before := fake.Sockets()
	resume1, e := m.SuspendCapture("fixture")
	if e != nil {
		t.Fatal(e)
	}
	eventually(t, "a live connection during the suspension", func() bool { return fake.Sockets() == before+1 && fake.Live() == 1 })
	step(fake, "Fx1")
	wantStep(t, got)

	resume2, e := m.SuspendCapture("fixture")
	if e != nil {
		t.Fatal(e)
	}
	resume1()
	time.Sleep(300 * time.Millisecond)
	if !m.IsSuspended("fixture") || fake.Sockets() != before+1 || fake.Live() != 1 {
		t.Fatal("nested suspensions do not share one connection", fake.Sockets()-before, fake.Live())
	}
	step(fake, "Fx2")
	wantStep(t, got)

	resume2()
	captureConnected(t, m, fake)
	if n := fake.Sockets(); n != before+2 {
		t.Fatal("connections opened for one suspension and one restart:", n-before)
	}
	step(fake, "Fx3")
	wantStep(t, got)
	if e := m.Reload(); e != nil || fake.Live() != 1 {
		t.Fatal("after the handover", e, fake.Live())
	}
}

// A workspace that takes no steps opens nothing while suspended.
func TestSuspendedCaptureWithoutStepsOpensNoConnection(t *testing.T) {
	m, fake, _ := standbyManager(t, false)
	before := fake.Sockets()
	resume, e := m.SuspendCapture("fixture")
	if e != nil {
		t.Fatal(e)
	}
	eventually(t, "capture's connection closing", func() bool { return fake.Live() == 0 })
	time.Sleep(300 * time.Millisecond)
	if fake.Sockets() != before || fake.Live() != 0 {
		t.Fatal("a connection was opened for a workspace without steps")
	}
	resume()
	captureConnected(t, m, fake)
}

// Closing the application closes the stand-in connection too.
func TestCloseDuringSuspensionClosesStepConnection(t *testing.T) {
	m, fake, _ := standbyManager(t, true)
	before := fake.Sockets()
	resume, e := m.SuspendCapture("fixture")
	if e != nil {
		t.Fatal(e)
	}
	eventually(t, "a live connection during the suspension", func() bool { return fake.Sockets() == before+1 && fake.Live() == 1 })
	m.Close()
	eventually(t, "every connection closing", func() bool { return fake.Live() == 0 })
	resume()
	time.Sleep(300 * time.Millisecond)
	if fake.Live() != 0 || fake.Sockets() != before+1 {
		t.Fatal("a connection was opened after closing")
	}
}

// stepAcked sends a step and wants Slack's envelope acknowledged within 3 s,
// as Slack requires, and the step handed to the host.
func stepAcked(t *testing.T, fake *slacktest.Server, got dispatched, id string) {
	t.Helper()
	acks := fake.Acknowledgements()
	sent := time.Now()
	step(fake, id)
	for fake.Acknowledgements() == acks {
		if time.Since(sent) > 3*time.Second {
			t.Fatal("step not acknowledged within 3 s:", id)
		}
		time.Sleep(5 * time.Millisecond)
	}
	wantStep(t, got)
}

// Make before break (#138): with apps.connections.open held, the suspension
// waits and capture's connection stays open; once the step connection is
// open capture closes; on resume the step connection stays until capture's
// own is open again. A step sent at any point is acknowledged within 3 s and
// completed exactly once.
func TestStepsArriveThroughoutSuspension(t *testing.T) {
	m, fake, got := standbyManager(t, true)
	before := fake.Sockets()
	opens := fake.Calls("apps.connections.open")
	release := fake.Hold("apps.connections.open")
	defer release()
	type suspended struct {
		resume func()
		err    error
	}
	done := make(chan suspended, 1)
	go func() { r, e := m.SuspendCapture("fixture"); done <- suspended{r, e} }()
	eventually(t, "the step connection being asked for", func() bool { return fake.Calls("apps.connections.open") > opens })
	time.Sleep(300 * time.Millisecond)
	select {
	case <-done:
		t.Fatal("capture was suspended before the step connection was open")
	default:
	}
	if !m.List()[0].Runtime.Health().RealtimeConnected || fake.Live() != 1 {
		t.Fatal("capture's connection closed before the step connection opened", fake.Live())
	}
	stepAcked(t, fake, got, "FxBefore")

	release()
	s := <-done
	if s.err != nil {
		t.Fatal(s.err)
	}
	eventually(t, "the step connection alone", func() bool { return fake.Live() == 1 && fake.Sockets() == before+1 })
	stepAcked(t, fake, got, "FxDuring")

	release = fake.Hold("apps.connections.open")
	opens = fake.Calls("apps.connections.open")
	s.resume()
	eventually(t, "the restarted capture asking for its connection", func() bool { return fake.Calls("apps.connections.open") > opens })
	time.Sleep(300 * time.Millisecond)
	if m.IsSuspended("fixture") || m.List()[0].Runtime.Health().RealtimeConnected || fake.Live() != 1 || fake.Sockets() != before+1 {
		t.Fatal("the step connection closed before capture's own opened", fake.Live(), fake.Sockets()-before)
	}
	stepAcked(t, fake, got, "FxRestart")

	release()
	captureConnected(t, m, fake)
	stepAcked(t, fake, got, "FxAfter")

	want := map[string]bool{"FxBefore": true, "FxDuring": true, "FxRestart": true, "FxAfter": true}
	eventually(t, "every step completed", func() bool { return len(fake.Completions()) >= len(want) })
	time.Sleep(300 * time.Millisecond)
	seen := map[string]int{}
	for _, c := range fake.Completions() {
		seen[fmt.Sprint(c.Body["function_execution_id"])]++
	}
	for id := range want {
		if seen[id] != 1 || len(seen) != len(want) {
			t.Fatal("steps not completed exactly once:", seen)
		}
	}
	if len(got) != 0 {
		t.Fatal("a step reached the host twice")
	}
}

// saved reports whether the fixture thread is in the archive.
func saved(m *app.Manager) bool {
	r := m.List()[0]
	store, e := storage.Open(r.Entry.Workspace.Storage)
	if e != nil {
		return false
	}
	defer store.Close()
	snap, e := store.Read(context.Background(), pluginapi.Key{Channel: "CFIXTURE", RootTS: "100.000001"})
	return e == nil && snap != nil
}

// promptly fails unless ok holds within a few seconds.
func promptly(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(4 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("not within seconds: " + what)
		}
	}
}

// checkedOnce waits for capture's first check to have read its channels.
func checkedOnce(t *testing.T, fake *slacktest.Server) {
	t.Helper()
	eventually(t, "capture's first check", func() bool { return fake.Calls("conversations.history") > 0 })
}

func reaction(fake *slacktest.Server) {
	fake.Emit("TFIXTURE", map[string]any{"type": "reaction_added", "reaction": "white_check_mark", "user": "UOWNER", "item": map[string]any{"type": "message", "channel": "CFIXTURE", "ts": "100.000001"}})
}

// A trigger reaction Slack sends to the step connection while capture is
// suspended is kept, not dropped, and saved within seconds of the resume:
// before the first check of the restarted capture, which here never ends
// (#148).
func TestReactionDuringSuspensionIsSavedAfterResume(t *testing.T) {
	m, fake, _ := standbyManager(t, true)
	checkedOnce(t, fake)
	resume, e := m.SuspendCapture("fixture")
	if e != nil {
		t.Fatal(e)
	}
	eventually(t, "the step connection alone", func() bool { return fake.Live() == 1 })
	fake.Mark(true)
	reaction(fake)
	eventually(t, "the reaction acknowledged", func() bool { return fake.Acknowledgements() > 0 })
	time.Sleep(100 * time.Millisecond)
	if saved(m) {
		t.Fatal("saved while capture was suspended")
	}
	release := fake.Hold("conversations.history")
	defer release()
	resume()
	promptly(t, "the thread marked during the suspension saved", func() bool { return saved(m) })
}

// The check after a delete that missed nothing reads only what is new: it
// does not read every saved thread again (#148).
func TestCheckAfterSuspensionSkipsSavedThreads(t *testing.T) {
	m, fake, _ := standbyManager(t, true)
	checkedOnce(t, fake)
	fake.Mark(true)
	reaction(fake)
	eventually(t, "the thread saved", func() bool { return saved(m) })
	resume, e := m.SuspendCapture("fixture")
	if e != nil {
		t.Fatal(e)
	}
	eventually(t, "the step connection alone", func() bool { return fake.Live() == 1 })
	// Removed meanwhile: only a read of the saved thread would see it.
	fake.Mark(false)
	history, replies := fake.Calls("conversations.history"), fake.Calls("conversations.replies")
	resume()
	captureConnected(t, m, fake)
	eventually(t, "the check after the resume", func() bool { return fake.Calls("conversations.history") > history })
	time.Sleep(300 * time.Millisecond)
	if n := fake.Calls("conversations.replies") - replies; n != 0 {
		t.Fatal("the check after a delete read saved threads again:", n, "reads")
	}
}

// A reaction made while the restarted capture's first check waits on a
// slow read is saved within seconds, not when the check ends (#148).
func TestReactionDuringCheckAfterResumeSavedPromptly(t *testing.T) {
	m, fake, _ := standbyManager(t, true)
	checkedOnce(t, fake)
	resume, e := m.SuspendCapture("fixture")
	if e != nil {
		t.Fatal(e)
	}
	eventually(t, "the step connection alone", func() bool { return fake.Live() == 1 })
	release := fake.Hold("conversations.history")
	defer release()
	history := fake.Calls("conversations.history")
	resume()
	captureConnected(t, m, fake)
	eventually(t, "the check waiting on its read", func() bool { return fake.Calls("conversations.history") > history })
	fake.Mark(true)
	reaction(fake)
	promptly(t, "the thread marked during the check saved", func() bool { return saved(m) })
}

// A reaction made while the check after a delete waits 30 s on a read of
// the very thread (Slack asks to wait) is saved within seconds, by the
// reaction, and the check's late read does not save it again (#148).
func TestReactionDuringSlowThreadReadSavedPromptly(t *testing.T) {
	m, fake, _ := standbyManager(t, true, time.Minute)
	checkedOnce(t, fake)
	resume, e := m.SuspendCapture("fixture")
	if e != nil {
		t.Fatal(e)
	}
	eventually(t, "the step connection alone", func() bool { return fake.Live() == 1 })
	// Marked with no event: only the check after the resume sees it, and
	// its read of the thread is slow.
	fake.Mark(true)
	fake.Slow("conversations.replies", 1, 30*time.Second)
	replies := fake.Calls("conversations.replies")
	resume()
	captureConnected(t, m, fake)
	eventually(t, "the check reading the thread", func() bool { return fake.Calls("conversations.replies") > replies })
	sent := time.Now()
	reaction(fake)
	eventually(t, "the thread saved", func() bool { return saved(m) })
	if d := time.Since(sent); d > 3*time.Second {
		t.Fatal("saved after", d)
	}
}

// Slack may send one event to both connections open around a delete; it is
// handled once.
func TestEventOnBothConnectionsHandledOnce(t *testing.T) {
	m, fake, _ := standbyManager(t, true)
	checkedOnce(t, fake)
	resume, e := m.SuspendCapture("fixture")
	if e != nil {
		t.Fatal(e)
	}
	eventually(t, "the step connection alone", func() bool { return fake.Live() == 1 })
	release := fake.Hold("apps.connections.open")
	opens := fake.Calls("apps.connections.open")
	resume()
	eventually(t, "the restarted capture asking for its connection", func() bool { return fake.Calls("apps.connections.open") > opens })
	release()
	eventually(t, "both connections open", func() bool { return fake.Live() == 2 })
	fake.Mark(true)
	// Each connection looks up the thread of a reaction it hands on.
	roots := fake.Calls("conversations.replies/root")
	fake.EmitEverywhere("TFIXTURE", "Ev-synthetic-standby", map[string]any{"type": "reaction_added", "reaction": "white_check_mark", "user": "UOWNER", "item": map[string]any{"type": "message", "channel": "CFIXTURE", "ts": "101.000001"}})
	promptly(t, "the thread saved", func() bool { return saved(m) })
	time.Sleep(300 * time.Millisecond)
	if n := fake.Calls("conversations.replies/root") - roots; n != 1 {
		t.Fatal("one event handed on", n, "times")
	}
}

// If no step connection says hello while capture's is open, capture is not
// suspended: the delete fails with ErrStandby (the caller shows plain words
// and the person runs it again) rather than fail steps. Waiting is bounded
// by standbyReady; the stand-in that never said hello is closed.
func TestNoSuspensionWithoutStepConnection(t *testing.T) {
	for _, tc := range []struct {
		name  string
		block func(*slacktest.Server) (unblock func())
	}{
		{"apps.connections.open never answers", func(fake *slacktest.Server) func() { return fake.Hold("apps.connections.open") }},
		{"the socket opens but hello never arrives", func(fake *slacktest.Server) func() {
			fake.SilentSocket(true)
			return func() { fake.SilentSocket(false) }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer app.SetStandbyReady(500 * time.Millisecond)()
			m, fake, got := standbyManager(t, true)
			unblock := tc.block(fake)
			resume, e := m.SuspendCapture("fixture")
			unblock()
			if e == nil {
				resume()
				t.Fatal("capture was suspended without a connection for steps")
			}
			if !errors.Is(e, app.ErrStandby) {
				t.Fatal("not ErrStandby:", e)
			}
			if m.IsSuspended("fixture") || !m.List()[0].Runtime.Health().RealtimeConnected {
				t.Fatal("capture's connection was touched")
			}
			captureConnected(t, m, fake)
			time.Sleep(300 * time.Millisecond)
			if fake.Live() != 1 {
				t.Fatal("the stand-in that never said hello is still open", fake.Live())
			}
			stepAcked(t, fake, got, "FxRefused")
		})
	}
}

// The stand-in stays however long the restarted runtime takes to connect:
// nothing closes the only open connection because time passed (#140).
func TestSlowCaptureReconnectKeepsStepConnection(t *testing.T) {
	var skew atomic.Int64
	defer app.SetStandbyClock(func() time.Time { return time.Now().Add(time.Duration(skew.Load())) })()
	m, fake, got := standbyManager(t, true)
	before := fake.Sockets()
	resume, e := m.SuspendCapture("fixture")
	if e != nil {
		t.Fatal(e)
	}
	eventually(t, "the step connection alone", func() bool { return fake.Live() == 1 && fake.Sockets() == before+1 })
	release := fake.Hold("apps.connections.open")
	defer release()
	opens := fake.Calls("apps.connections.open")
	resume()
	eventually(t, "the restarted capture asking for its connection", func() bool { return fake.Calls("apps.connections.open") > opens })
	skew.Store(int64(3 * time.Minute))
	time.Sleep(500 * time.Millisecond)
	if fake.Live() != 1 || m.List()[0].Runtime.Health().RealtimeConnected {
		t.Fatal("the only open connection closed while capture was still reconnecting", fake.Live())
	}
	stepAcked(t, fake, got, "FxSlow")
	release()
	captureConnected(t, m, fake)
	stepAcked(t, fake, got, "FxBack")
}

// A second suspension while the kept stand-in is reconnecting (capture's
// restarted connection is the only open one) checks the stand-in again:
// capture stops only once the stand-in said hello again, and otherwise
// keeps running and the suspension fails with ErrStandby (#140).
func TestSecondSuspensionChecksReconnectingStepConnection(t *testing.T) {
	for _, reconnects := range []bool{false, true} {
		t.Run(fmt.Sprint("reconnects=", reconnects), func(t *testing.T) {
			defer app.SetStandbyReady(time.Second)()
			// The handover looks once, then not again during the test, so
			// the moment between capture's hello and the handover holds.
			defer app.SetStandbyPoll(time.Hour)()
			m, fake, got := standbyManager(t, true)
			resume1, e := m.SuspendCapture("fixture")
			if e != nil {
				t.Fatal(e)
			}
			eventually(t, "the step connection alone", func() bool {
				return fake.Live() == 1 && !m.List()[0].Runtime.Health().RealtimeConnected
			})
			release := fake.Hold("apps.connections.open")
			opens := fake.Calls("apps.connections.open")
			resume1()
			eventually(t, "the restarted capture asking for its connection", func() bool { return fake.Calls("apps.connections.open") > opens })
			time.Sleep(100 * time.Millisecond)
			release()
			eventually(t, "capture's and the step connection both open", func() bool {
				return fake.Live() == 2 && m.List()[0].Runtime.Health().RealtimeConnected
			})

			release = fake.Hold("apps.connections.open")
			defer release()
			opens = fake.Calls("apps.connections.open")
			fake.DisconnectOldest()
			eventually(t, "the step connection reconnecting", func() bool {
				return fake.Live() == 1 && fake.Calls("apps.connections.open") > opens
			})
			if reconnects {
				go func() { time.Sleep(200 * time.Millisecond); release() }()
			}
			resume2, e := m.SuspendCapture("fixture")
			if !reconnects {
				if !errors.Is(e, app.ErrStandby) {
					t.Fatal("capture suspended while the step connection was reconnecting:", e)
				}
				if m.IsSuspended("fixture") || !m.List()[0].Runtime.Health().RealtimeConnected || fake.Live() != 1 {
					t.Fatal("capture's connection, the only open one, was closed", fake.Live())
				}
				stepAcked(t, fake, got, "FxKept")
				return
			}
			if e != nil {
				t.Fatal(e)
			}
			defer resume2()
			eventually(t, "the reconnected step connection alone", func() bool {
				return fake.Live() == 1 && !m.List()[0].Runtime.Health().RealtimeConnected
			})
			stepAcked(t, fake, got, "FxReconnected")
		})
	}
}
