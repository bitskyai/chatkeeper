//go:build !noslack && !windows

package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// heldDelete is a thread of two messages whose deletion stops
// inside the second chat.delete until released: one message is gone, the
// other is not.
type heldDelete struct {
	calls   atomic.Int32
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (h *heldDelete) free() { h.once.Do(func() { close(h.release) }) }

func (h *heldDelete) configure(f *workflowFixture) {
	h.entered, h.release = make(chan struct{}), make(chan struct{})
	root := pluginapi.Message{"ts": "1000000000.000001", "thread_ts": "1000000000.000001", "user": "UBOT", "text": "Deploy notes", "reply_count": 1, "reactions": []any{map[string]any{"name": "wastebasket", "users": []string{"UOWNER"}, "count": 1}}}
	reply := pluginapi.Message{"ts": "1000000000.000002", "thread_ts": "1000000000.000001", "user": "UBOT", "text": "Deploy reply"}
	var mu sync.Mutex
	gone := map[string]bool{}
	f.fake.Overrides["conversations.replies"] = func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		msgs := []any{}
		if gone["1000000000.000002"] {
			root["reply_count"] = 0
		}
		for _, m := range []pluginapi.Message{root, reply} {
			if !gone[m["ts"].(string)] {
				msgs = append(msgs, m)
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "messages": msgs})
	}
	f.fake.Overrides["reactions.get"] = func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "type": "message", "channel": "CFIXTURE", "message": root})
	}
	f.fake.Overrides["chat.delete"] = func(w http.ResponseWriter, r *http.Request) {
		ts := r.FormValue("ts")
		if h.calls.Add(1) == 2 {
			close(h.entered)
			<-h.release
		}
		mu.Lock()
		gone[ts] = true
		mu.Unlock()
		fmt.Fprintf(w, `{"ok":true,"channel":"CFIXTURE","ts":%q}`, ts)
	}
}

// revocableMembers lets a test take UOWNER out of the channel.
func revocableMembers(revoked *atomic.Bool) func(*workflowFixture) {
	return func(f *workflowFixture) {
		f.fake.Overrides["conversations.members"] = func(w http.ResponseWriter, r *http.Request) {
			if revoked.Load() {
				fmt.Fprint(w, `{"ok":true,"members":["UBOT"]}`)
				return
			}
			fmt.Fprint(w, `{"ok":true,"members":["UOWNER","UBOT"]}`)
		}
	}
}

// edit replaces one setting in the configuration file and loads it.
func (f *workflowFixture) edit(old, new string) {
	f.t.Helper()
	path := filepath.Join(f.home, "config.yaml")
	b, e := os.ReadFile(path)
	if e != nil || !strings.Contains(string(b), old) {
		f.t.Fatal("no such setting", old, e)
	}
	if e := os.WriteFile(path, []byte(strings.Replace(string(b), old, new, 1)), 0600); e != nil {
		f.t.Fatal(e)
	}
	if e := f.a.Manager.Reload(); e != nil {
		f.t.Fatal(e)
	}
}

func setPatience(t *testing.T, d time.Duration) {
	old := stepPatience
	stepPatience = d
	t.Cleanup(func() { stepPatience = old }) // registered before the fixture: runs after its Close
}

const notMember = "not a member of this conversation"

// What can change while a step waits, and the sentence that then refuses it.
var waitChanges = []struct{ name, want string }{
	{"nothing", ""},
	{"membership revoked", notMember},
	{"steps switched off", "workflow steps were turned off"},
	{"channel no longer captured", "does not save this channel"},
	{"archive owners only", "Only people allowed to save threads"},
}

func (f *workflowFixture) change(name string, revoked *atomic.Bool) {
	f.t.Helper()
	switch name {
	case "membership revoked":
		revoked.Store(true)
	case "steps switched off":
		f.edit("workflow_steps: true", "workflow_steps: false")
	case "channel no longer captured":
		f.edit("channels: [CFIXTURE]", "channels: [COTHER]")
	case "archive owners only":
		f.edit("storage:", "trigger: {who: owner, owners: [UOTHER], reactions: [wastebasket]}\n   storage:")
	}
}

// A step that waited is admitted again before anything is returned, whether
// the wait ended with capture back (a fresh read) or ran out (the saved copy
// of a thread whose deletion is under way).
func TestWorkflowStepReauthorizedAfterWait(t *testing.T) {
	for _, tc := range waitChanges {
		t.Run("capture back/"+tc.name, func(t *testing.T) {
			var revoked atomic.Bool
			hook := &cutRead{}
			f := newWorkflowFixture(t, true, newCutRead(hook), revocableMembers(&revoked))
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
			f.change(tc.name, &revoked)
			resume()
			c := f.wait(id)
			if tc.want == "" {
				wantSaved(t, c)
				return
			}
			wantError(t, c, tc.want)
			if strings.Contains(fmt.Sprint(c.Body), "Deploy") {
				t.Fatal("content leaked", c.Body)
			}
			if tc.want == notMember && f.fake.Calls("reactions.get") != reads {
				t.Fatal("read the thread for someone no longer admitted")
			}
		})
		t.Run("wait ran out/"+tc.name, func(t *testing.T) {
			setPatience(t, 3*time.Second)
			var revoked atomic.Bool
			h := &heldDelete{}
			f := newWorkflowFixture(t, true, h.configure, revocableMembers(&revoked))
			t.Cleanup(h.free) // before the fixture's Close
			f.a.opts.HTTP = &http.Client{Transport: f.fake.Client().Transport}
			if c := f.runAs("UOWNER", pluginapi.ActionArchiveThread, map[string]any{"message_link": raceLink}); c.Method != "functions.completeSuccess" {
				t.Fatal(c.Body)
			}
			// Like a real step, it remembers its first membership answer.
			access := f.stepAccess()
			own := make(chan error, 1)
			go func() { _, e := f.deleteNow(); own <- e }()
			wait15(t, h.entered, "the second delete")
			done := make(chan struct{})
			var res pluginapi.ActionResult
			var err error
			started := time.Now()
			go func() {
				defer close(done)
				res, err = f.a.runAction(f.a.ctx, "fixture", pluginapi.ActionRequest{Action: pluginapi.ActionExportThread, Thread: raceKey, Actor: "UOWNER", VerifiedActor: "UOWNER", Access: access})
			}()
			<-access.asked
			f.change(tc.name, &revoked)
			wait15(t, done, "the step's end")
			if time.Since(started) < stepPatience {
				t.Fatal("the step did not wait")
			}
			if tc.want == "" {
				if err != nil || !strings.Contains(fmt.Sprint(res.Outputs["thread_markdown"]), "Deploy reply") {
					t.Fatal("fallback", res.Outputs, err)
				}
			} else if err == nil || !strings.Contains(plainStepError(err).Error(), tc.want) || len(res.Outputs) != 0 {
				t.Fatalf("want %q, got %v %v", tc.want, err, res.Outputs)
			}
			h.free()
			<-own
		})
	}
}

// A waiting Delete step is refused for a person who lost access meanwhile,
// and when steps or deleting were turned off.
func TestWorkflowDeleteStepReauthorizedAfterWait(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"membership revoked", notMember},
		{"steps switched off", "settings changed"},
		{"deleting switched off", "settings changed"},
	} {
		for _, gone := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/already deleted %v", tc.name, gone), func(t *testing.T) {
				var revoked atomic.Bool
				f := newWorkflowFixture(t, true, revocableMembers(&revoked))
				wantSaved(t, f.runAs("UOWNER", pluginapi.ActionArchiveThread, map[string]any{"message_link": raceLink}))
				if gone {
					if out, e := f.deleteNow(); e != nil || out["status"] != "deleted" {
						t.Fatal(out, e)
					}
				}
				access := f.stepAccess()
				run, e := f.a.claimCleanupRun("fixture", "another deletion")
				if e != nil || run == 0 {
					t.Fatal(e)
				}
				done := make(chan struct{})
				var err error
				go func() {
					defer close(done)
					_, err = f.a.runAction(f.a.ctx, "fixture", pluginapi.ActionRequest{Action: pluginapi.ActionDeleteThread, Thread: raceKey, Actor: "UOWNER", VerifiedActor: "UOWNER", Access: access})
				}()
				<-access.asked
				time.Sleep(2 * stepPoll)
				if tc.name == "deleting switched off" {
					f.edit("cleanup: {enabled: true", "cleanup: {enabled: false")
				} else {
					f.change(tc.name, &revoked)
				}
				if _, e := f.a.db.Exec("UPDATE cleanup_runs SET status='complete' WHERE id=?", run); e != nil {
					t.Fatal(e)
				}
				wait15(t, done, "the step's end")
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatal(err)
				}
				want := 0
				if gone {
					want = 1
				}
				if n := f.fake.Calls("chat.delete"); n != want {
					t.Fatal("deleted", n)
				}
			})
		}
	}
}

// rememberingAccess remembers Member's first answer, as a platform's access
// does, and asks the fake platform for MemberNow.
type rememberingAccess struct {
	f     *workflowFixture
	once  sync.Once
	first bool
	asked chan struct{}
}

func (f *workflowFixture) stepAccess() *rememberingAccess {
	return &rememberingAccess{f: f, asked: make(chan struct{})}
}

func (a *rememberingAccess) Member(ctx context.Context, user, channel string) (bool, error) {
	var e error
	a.once.Do(func() {
		a.first, e = a.MemberNow(ctx, user, channel)
		close(a.asked)
	})
	return a.first, e
}

func (a *rememberingAccess) MemberNow(_ context.Context, user, _ string) (bool, error) {
	w := httptest.NewRecorder()
	a.f.fake.Overrides["conversations.members"](w, httptest.NewRequest("GET", "/", nil))
	return strings.Contains(w.Body.String(), fmt.Sprintf("%q", user)), nil
}
