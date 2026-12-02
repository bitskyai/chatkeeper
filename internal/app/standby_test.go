//go:build !noslack

package app_test

import (
	"context"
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
// whether it takes workflow steps.
func standbyManager(t *testing.T, steps bool) (*app.Manager, *slacktest.Server, dispatched) {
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
	m := app.New(context.Background(), p, nil, fake.Client())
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

// A trigger reaction sent while capture is suspended reaches the step
// connection, which leaves it alone; capture's own connection reads it on
// its return, so the thread is still saved.
func TestReactionDuringSuspensionIsSavedAfterResume(t *testing.T) {
	m, fake, _ := standbyManager(t, true)
	resume, e := m.SuspendCapture("fixture")
	if e != nil {
		t.Fatal(e)
	}
	fake.Mark(true)
	fake.Emit("TFIXTURE", map[string]any{"type": "reaction_added", "reaction": "white_check_mark", "user": "UOWNER", "item": map[string]any{"type": "message", "channel": "CFIXTURE", "ts": "100.000001"}})
	resume()
	captureConnected(t, m, fake)
	key := pluginapi.Key{Channel: "CFIXTURE", RootTS: "100.000001"}
	eventually(t, "the thread marked during the suspension being saved", func() bool {
		r := m.List()[0]
		store, e := storage.Open(r.Entry.Workspace.Storage)
		if e != nil {
			return false
		}
		defer store.Close()
		snap, e := store.Read(context.Background(), key)
		return e == nil && snap != nil
	})
}

// If the step connection cannot open while capture's is open, capture is not
// suspended: the delete waits for a later try rather than fail steps.
func TestNoSuspensionWithoutStepConnection(t *testing.T) {
	defer app.SetStandbyReady(500 * time.Millisecond)()
	m, fake, got := standbyManager(t, true)
	release := fake.Hold("apps.connections.open")
	resume, e := m.SuspendCapture("fixture")
	release()
	if e == nil {
		resume()
		t.Fatal("capture was suspended without a connection for steps")
	}
	if m.IsSuspended("fixture") {
		t.Fatal("left suspended")
	}
	captureConnected(t, m, fake)
	stepAcked(t, fake, got, "FxRefused")
}
