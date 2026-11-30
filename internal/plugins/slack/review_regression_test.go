package slack

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

func TestConfiguredTokensDoNotProveReadiness(t *testing.T) {
	resetSnapshot(t)
	fake := slacktest.New(t)
	bigWorkspace(fake)
	planOf(fake, `{"ok":true,"plan":"std"}`)
	ws, env := bigEnv(fake)
	ws.WorkflowSteps = true
	env.Credentials["app_token"] = "xapp-synthetic-review"
	view(ws, env)
	refreshing.settle()
	for _, key := range []string{capInstant, capSteps} {
		got, ok := capability(capabilities(context.Background(), ws, env), key)
		if !ok || got.State == pluginapi.CapabilityOK || got.Why == "" {
			t.Errorf("unproven %s: %+v", key, got)
		}
	}
}

func TestCleanupCooldownPublished(t *testing.T) {
	resetSnapshot(t)
	fake := slacktest.New(t)
	bigWorkspace(fake)
	ws, env := bigEnv(fake)
	view(ws, env)
	refreshing.settle()
	fake.Overrides["chat.delete"] = func(w http.ResponseWriter, r *http.Request) { w.Header().Set("Retry-After", "120"); w.WriteHeader(429) }
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	d := &cleanupDriver{ws: ws, client: NewClient(env.Credentials["cleanup_token"], env.HTTP), team: "TFIXTURE", user: "UOWNER", verified: true, guard: func() error { return nil }, sleep: waitCleanup}
	_ = d.Delete(ctx, pluginapi.ArchiveManifest{TeamID: "TFIXTURE", Channel: "CFIXTURE"}, pluginapi.Message{"ts": "1000000000.000001", "user": "UOWNER", "text": "synthetic"})
	got := facts(ctx, ws, env).Rate
	if got.Method != "chat.delete" || !got.Until.After(time.Now().Add(time.Minute)) {
		t.Fatalf("missing cleanup cooldown: %+v", got)
	}
}

func TestTransientOwnerLookupKeepsAdminFacts(t *testing.T) {
	for _, failure := range []string{"network", "server", "rate", "internal_error"} {
		t.Run(failure, func(t *testing.T) {
			resetSnapshot(t)
			fake := slacktest.New(t)
			bigWorkspace(fake)
			ws, env := bigEnv(fake)
			s := snapshotOf(ws, env)
			if err := s.refresh(context.Background(), pluginapi.FactAdmin); err != nil {
				t.Fatal(err)
			}
			fake.Overrides["users.info"] = func(w http.ResponseWriter, r *http.Request) {
				switch failure {
				case "network":
					h := w.(http.Hijacker)
					conn, _, _ := h.Hijack()
					conn.Close()
				case "server":
					w.WriteHeader(503)
				case "rate":
					w.Header().Set("Retry-After", "120")
					w.WriteHeader(429)
				default:
					fmt.Fprint(w, `{"ok":false,"error":"internal_error"}`)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			if err := s.refresh(ctx, pluginapi.FactAdmin); err == nil {
				t.Error("transient lookup cached as a credential failure")
			}
			var got adminFact
			s.load(pluginapi.FactAdmin, &got)
			if got.Level != "all" {
				t.Errorf("lost confirmed admin facts: %+v", got)
			}
			rec, _, _ := s.record(pluginapi.FactAdmin)
			if rec.Problem == "" {
				t.Error("uncertainty not reported")
			}
		})
	}
}

func TestReadinessFollowsLiveEvidence(t *testing.T) {
	resetSnapshot(t)
	fake := slacktest.New(t)
	bigWorkspace(fake)
	planOf(fake, `{"ok":true,"plan":"std"}`)
	ws, env := bigEnv(fake)
	ws.WorkflowSteps = true
	env.Credentials["app_token"] = "xapp-synthetic-review-live"
	view(ws, env)
	refreshing.settle()
	s := &Session{client: NewClient(env.Credentials["bot_token"], env.HTTP), team: "TFIXTURE", appToken: env.Credentials["app_token"]}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	barrier := make(chan struct{}, 1)
	go func() {
		done <- s.Start(ctx, func(ev pluginapi.Event) bool {
			if ev.Kind == "message" {
				barrier <- struct{}{}
			}
			return false
		})
	}()
	t.Cleanup(func() { cancel(); <-done })
	await := func(key, state string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for {
			got, _ := capability(capabilities(context.Background(), ws, env), key)
			if got.State == state {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: %+v; want %s", key, got, state)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	await(capInstant, pluginapi.CapabilityOK)
	await(capSteps, pluginapi.CapabilityLimited)
	fake.Emit("TOTHER", exportStep("FxForeign"))
	// A following same-team event provides an ordering barrier on the socket.
	fake.Emit("TFIXTURE", map[string]any{"type": "message", "channel": "CFIXTURE", "ts": "1000000000.000001"})
	select {
	case <-barrier:
	case <-time.After(3 * time.Second):
		t.Fatal("socket ordering barrier not received")
	}
	await(capSteps, pluginapi.CapabilityLimited)
	fake.Emit("TFIXTURE", exportStep("FxConfirmed"))
	await(capSteps, pluginapi.CapabilityOK)
	env.Credentials["app_token"] = "xapp-synthetic-rotated"
	await(capInstant, pluginapi.CapabilityUnknown)
	await(capSteps, pluginapi.CapabilityLimited)
	env.Credentials["app_token"] = s.appToken
	cancel()
	await(capInstant, pluginapi.CapabilityUnknown)
}
