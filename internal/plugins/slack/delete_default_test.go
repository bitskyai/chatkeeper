package slack

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// With approval anywhere in the thread, the live check accepts an owner's
// reaction on a reply, or on a reply this cleanup already deleted; without
// it only the root counts.
func TestCleanupLiveApprovalInThread(t *testing.T) {
	approved := []any{map[string]any{"name": "save", "users": []any{"UOWNER"}, "count": 1}}
	for _, tc := range []string{"reply", "deleted-reply", "root-only"} {
		t.Run(tc, func(t *testing.T) {
			root := pluginapi.Message{"ts": "1000000000.000001", "user": "UBOT", "text": "root", "reply_count": 1}
			reply := pluginapi.Message{"ts": "1000000001.000001", "user": "UBOT", "text": "reply", "thread_ts": "1000000000.000001", "reactions": approved}
			archived := []pluginapi.Message{root, reply}
			d, m := cleanupFixture(t, false, "xoxb-synthetic", func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "auth.test") {
					io.WriteString(w, `{"ok":true,"team_id":"TFAKE","user_id":"UBOT"}`)
					return
				}
				live := []pluginapi.Message{root, reply}
				if tc == "deleted-reply" {
					r := pluginapi.Message{}
					for k, v := range root {
						r[k] = v
					}
					r["reply_count"] = 0
					live = []pluginapi.Message{r}
				}
				json.NewEncoder(w).Encode(map[string]any{"ok": true, "messages": live})
			})
			driver := d.(*cleanupDriver)
			if tc != "root-only" {
				driver.ws.Workflow.Delete.Enabled, driver.ws.Workflow.Delete.InThread = true, true
			}
			if e := d.Verify(context.Background(), m); e != nil {
				t.Fatal(e)
			}
			done := []string{}
			if tc == "deleted-reply" {
				done = []string{"1000000001.000001"}
			}
			e := d.Check(context.Background(), m, archived, done)
			if tc == "root-only" {
				if e == nil || e.Error() != "live owner trigger missing" {
					t.Fatal("reply approval counted without in_thread", e)
				}
				return
			}
			if e != nil {
				t.Fatal(e)
			}
		})
	}
}

// The delete marker is removed with reactions.remove; a reaction or message
// that is already gone is success.
func TestNotifyRemovesMarker(t *testing.T) {
	calls := []string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		calls = append(calls, r.URL.Path+":"+body["name"].(string))
		io.WriteString(w, `{"ok":false,"error":"no_reaction"}`)
	}))
	defer srv.Close()
	client := srv.Client()
	client.Transport = cleanupTransport{srv.URL, client.Transport}
	ws := pluginapi.Workspace{Platform: "slack"}
	env := pluginapi.Env{Credentials: pluginapi.Credentials{"bot_token": "xoxb-synthetic"}, HTTP: client}
	k := pluginapi.Key{Channel: "CFAKE", RootTS: "1000000000.000001"}
	if e := (Plugin{}).Notify(context.Background(), ws, env, k, pluginapi.Notice{Reaction: "hourglass_flowing_sand", Remove: true}); e != nil {
		t.Fatal(e)
	}
	if len(calls) != 1 || calls[0] != "/api/reactions.remove:hourglass_flowing_sand" {
		t.Fatal(calls)
	}
	if e := (Plugin{}).Notify(context.Background(), ws, env, k, pluginapi.Notice{Reaction: "x", Text: "t", Remove: true}); e == nil {
		t.Fatal("remove with text accepted")
	}
}

// Polling sees only the first message; the plugin says so, and new installs
// get one deliberate reaction plus notify and marker reactions that differ.
func TestTriggerScopeAndInstallDefaults(t *testing.T) {
	if anywhere, note := (Plugin{}).TriggerScope(true); !anywhere || note != "" {
		t.Fatal("socket mode", anywhere, note)
	}
	if anywhere, note := (Plugin{}).TriggerScope(false); anywhere || !strings.Contains(note, "first message") {
		t.Fatal("polling", anywhere, note)
	}
	d := (Plugin{}).Manifest().Defaults
	if d.Trigger != "file_cabinet" || d.Notify != "inbox_tray" || d.Marker != "hourglass_flowing_sand" {
		t.Fatal(d)
	}
	if got := (Plugin{}).Manifest().DefaultReactions; len(got) != 1 || got[0] != "white_check_mark" {
		t.Fatal("the parser default changed", got)
	}
}
