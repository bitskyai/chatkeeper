package slack

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// A step whose link has no thread_ts reads the message to find its thread.
// Only a refusal to read means the app is not in the channel; a busy or slow
// Slack must not send the person off to invite an app that is already there.
func TestStepMessageReadFailureWords(t *testing.T) {
	const invite = "ChatKeeper: ChatKeeper could not read that message. Invite the app to the channel with /invite @ChatKeeper."
	const busy = "ChatKeeper: Slack is busy right now, so ChatKeeper could not read that message. Run the workflow again in a minute."
	old := threadRootTimeout
	threadRootTimeout = 200 * time.Millisecond
	t.Cleanup(func() { threadRootTimeout = old })
	for i, tc := range []struct {
		name    string
		replies func(http.ResponseWriter, *http.Request)
		want    string // "" means the step was dispatched
	}{
		{"ratelimited", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(http.StatusTooManyRequests)
		}, busy},
		{"timeout", func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, busy},
		{"server error", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }, busy},
		{"slack internal error", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"ok":false,"error":"internal_error"}`) }, busy},
		{"not in channel", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"ok":false,"error":"not_in_channel"}`) }, invite},
		{"channel not found", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"ok":false,"error":"channel_not_found"}`) }, invite},
		{"thread gone", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"ok":false,"error":"thread_not_found"}`) }, ""},
		{"message gone", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"ok":false,"error":"message_not_found"}`) }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := slacktest.New(t)
			fake.Override("conversations.replies", tc.replies)
			dispatched := make(chan pluginapi.ActionRequest, 1)
			// A token per case: Retry-After cooldowns are kept per token.
			token := fmt.Sprintf("xoxb-synthetic-read-%d", i)
			s := &Session{client: NewClient(token, fake.Client()), team: "TFIXTURE", actions: dispatcher(func(r pluginapi.ActionRequest, _ pluginapi.ActionComplete) { dispatched <- r })}
			ev := exportStep(fmt.Sprintf("FxRead%d", i))
			ev["function"] = map[string]any{"callback_id": pluginapi.ActionArchiveThread}
			ev["inputs"] = map[string]any{"message_link": "https://team.slack.com/archives/CFIXTURE/p1000000000000001", "user_id": "UOWNER"}
			s.functionExecuted(context.Background(), ev)
			said := ""
			for _, c := range fake.Completions() {
				if c.Method == "functions.completeError" {
					said, _ = c.Body["error"].(string)
				}
			}
			if tc.want == "" {
				select {
				case r := <-dispatched:
					if r.Thread.RootTS != "1000000000.000001" {
						t.Fatalf("thread %+v", r.Thread)
					}
				default:
					t.Fatalf("step not dispatched; Slack was told %q", said)
				}
				return
			}
			if said != tc.want {
				t.Fatalf("Slack was told %q, want %q", said, tc.want)
			}
			if tc.want == busy && strings.Contains(said, "Invite") {
				t.Fatal("a busy Slack is not a membership problem")
			}
		})
	}
}
