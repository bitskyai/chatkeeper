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

	"github.com/bitskyai/chatkeeper/internal/app"
	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

var standbyRuns atomic.Int64

// dispatched records the actions handed to the host.
type dispatched chan pluginapi.ActionRequest

func (d dispatched) Dispatch(req pluginapi.ActionRequest, _ pluginapi.ActionComplete) { d <- req }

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
	got := make(dispatched, 8)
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

// The stand-in stays until capture's own connection is open, however long
// the restart takes to open it: steps keep arriving meanwhile.
func TestStepConnectionOutlivesSlowRestart(t *testing.T) {
	m, fake, got := standbyManager(t, true)
	before := fake.Sockets()
	resume, e := m.SuspendCapture("fixture")
	if e != nil {
		t.Fatal(e)
	}
	eventually(t, "a live connection during the suspension", func() bool { return fake.Sockets() == before+1 && fake.Live() == 1 })
	open := fake.Hold("apps.connections.open")
	defer open()
	opens := fake.Calls("apps.connections.open")
	resume()
	eventually(t, "the restarted capture asking for its connection", func() bool { return fake.Calls("apps.connections.open") > opens })
	time.Sleep(300 * time.Millisecond)
	if m.IsSuspended("fixture") || m.List()[0].Runtime.Health().RealtimeConnected || fake.Live() != 1 || fake.Sockets() != before+1 {
		t.Fatal("the stand-in connection closed before capture's own opened", fake.Live(), fake.Sockets()-before)
	}
	step(fake, "FxSlow")
	wantStep(t, got)
	open()
	captureConnected(t, m, fake)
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
