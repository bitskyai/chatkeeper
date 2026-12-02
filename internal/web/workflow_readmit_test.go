//go:build !noslack && !windows

package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// twoMessages is a thread of two messages whose chat.delete calls go
// through answer first: when it returns true, it has answered the call
// itself and nothing was deleted.
func twoMessages(answer func(call int32, w http.ResponseWriter) bool) func(*workflowFixture) {
	return func(f *workflowFixture) {
		root := pluginapi.Message{"ts": "1000000000.000001", "thread_ts": "1000000000.000001", "user": "UBOT", "text": "Deploy notes", "reply_count": 1, "reactions": []any{map[string]any{"name": "wastebasket", "users": []string{"UOWNER"}, "count": 1}}}
		reply := pluginapi.Message{"ts": "1000000000.000002", "thread_ts": "1000000000.000001", "user": "UBOT", "text": "Deploy reply"}
		var mu sync.Mutex
		var calls atomic.Int32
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
			if answer(calls.Add(1), w) {
				return
			}
			mu.Lock()
			gone[ts] = true
			mu.Unlock()
			fmt.Fprintf(w, `{"ok":true,"channel":"CFIXTURE","ts":%q}`, ts)
		}
	}
}

// A Delete step is admitted again before every chat.delete, so access
// revoked or Delete switched off while a rate limit holds the step back
// deletes nothing more.
func TestWorkflowDeleteStepReadmittedBeforeEveryDelete(t *testing.T) {
	for _, tc := range []struct {
		name    string
		limited int32 // the chat.delete call answered with a rate limit
		want    string
	}{
		{"membership revoked on the first delete", 1, notMember},
		{"membership revoked on the second delete", 2, notMember},
		{"deleting switched off on the first delete", 1, "settings changed"},
		{"deleting switched off on the second delete", 2, "settings changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var revoked, limited atomic.Bool
			var f *workflowFixture
			f = newWorkflowFixture(t, true, revocableMembers(&revoked), twoMessages(func(call int32, w http.ResponseWriter) bool {
				if call != tc.limited || limited.Swap(true) {
					return false
				}
				if strings.HasPrefix(tc.name, "deleting") {
					f.edit("cleanup: {enabled: true", "cleanup: {enabled: false")
				} else {
					revoked.Store(true)
				}
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusTooManyRequests)
				fmt.Fprint(w, `{"ok":false,"error":"ratelimited"}`)
				return true
			}))
			f.a.opts.HTTP = &http.Client{Transport: f.fake.Client().Transport}
			if c := f.runAs("UOWNER", pluginapi.ActionArchiveThread, map[string]any{"message_link": raceLink}); c.Method != "functions.completeSuccess" {
				t.Fatal(c.Body)
			}
			_, err := f.a.runAction(f.a.ctx, "fixture", pluginapi.ActionRequest{Action: pluginapi.ActionDeleteThread, Thread: raceKey, Actor: "UOWNER", VerifiedActor: "UOWNER", Access: f.stepAccess()})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatal(err)
			}
			if n := f.fake.Calls("chat.delete"); n != int(tc.limited) {
				t.Fatal("delete requests after the change:", n-int(tc.limited))
			}
			if tc.limited == 2 && !strings.Contains(err.Error(), "1 message(s) were already deleted and the rest stay") {
				t.Fatal("the answer does not say how far it got:", err)
			}
			if tc.limited == 1 && strings.Contains(err.Error(), "already deleted") {
				t.Fatal(err)
			}
		})
	}
}

// revokeAfterFirstCheck answers its first fresh membership question with
// yes, then takes the person out of the channel: the access is revoked
// while the export step writes its file.
type revokeAfterFirstCheck struct {
	*rememberingAccess
	revoked *atomic.Bool
	checks  atomic.Int32
}

func (a *revokeAfterFirstCheck) MemberNow(ctx context.Context, user, channel string) (bool, error) {
	ok, e := a.rememberingAccess.MemberNow(ctx, user, channel)
	if a.checks.Add(1) == 1 {
		a.revoked.Store(true)
	}
	return ok, e
}

// An export step is admitted again after writing its file, right before the
// thread's content is returned.
func TestWorkflowExportReadmittedAfterWritingFile(t *testing.T) {
	var revoked atomic.Bool
	f := newWorkflowFixture(t, true, revocableMembers(&revoked))
	access := &revokeAfterFirstCheck{rememberingAccess: f.stepAccess(), revoked: &revoked}
	res, err := f.a.runAction(f.a.ctx, "fixture", pluginapi.ActionRequest{Action: pluginapi.ActionExportThread, Thread: raceKey, Actor: "UOWNER", VerifiedActor: "UOWNER", Access: access})
	if err == nil || !strings.Contains(err.Error(), notMember) || len(res.Outputs) != 0 {
		t.Fatal(err, res.Outputs)
	}
	if access.checks.Load() != 2 {
		t.Fatal("fresh membership checks:", access.checks.Load())
	}
}

// Save file and Archive write a file before they answer with the thread's
// title: like Export, each is admitted again after writing, so access revoked
// meanwhile returns nothing.
func TestWorkflowFileStepsReadmittedAfterWritingFile(t *testing.T) {
	for _, action := range []string{pluginapi.ActionSaveFile, pluginapi.ActionArchiveThread} {
		t.Run(action, func(t *testing.T) {
			var revoked atomic.Bool
			f := newWorkflowFixture(t, true, revocableMembers(&revoked))
			access := &revokeAfterFirstCheck{rememberingAccess: f.stepAccess(), revoked: &revoked}
			res, err := f.a.runAction(f.a.ctx, "fixture", pluginapi.ActionRequest{Action: action, Thread: raceKey, Actor: "UOWNER", VerifiedActor: "UOWNER", Access: access})
			if err == nil || !strings.Contains(err.Error(), notMember) || len(res.Outputs) != 0 {
				t.Fatal(err, res.Outputs)
			}
			if access.checks.Load() != 2 {
				t.Fatal("fresh membership checks:", access.checks.Load())
			}
		})
	}
}

// staleAccess remembers a yes from before the search (Member) while the
// platform's answer now (MemberNow) is decided by now, which may also change
// ChatKeeper's settings while it is asked.
type staleAccess struct {
	now func() bool
}

func (staleAccess) Member(context.Context, string, string) (bool, error) { return true, nil }
func (a staleAccess) MemberNow(context.Context, string, string) (bool, error) {
	return a.now(), nil
}

// Search returns snippets only for channels the person is a member of after
// the search ran, and only while steps still run and those channels are
// still captured once membership has been asked.
func TestWorkflowSearchReadmittedAfterSearching(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"nothing", ""},
		{"membership revoked", ""},
		{"steps switched off", "workflow steps were turned off"},
		{"channel no longer captured", "settings changed while it searched"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWorkflowFixture(t, true)
			wantSaved(t, f.runAs("UOWNER", pluginapi.ActionArchiveThread, map[string]any{"message_link": raceLink}))
			var once sync.Once
			access := staleAccess{now: func() bool {
				once.Do(func() { f.change(tc.name, nil) })
				return tc.name != "membership revoked"
			}}
			if tc.name == "membership revoked" {
				access.now = func() bool { return false }
			}
			res, err := f.a.runAction(f.a.ctx, "fixture", pluginapi.ActionRequest{Action: pluginapi.ActionSearchArchive, Query: "Deploy", Actor: "UOWNER", VerifiedActor: "UOWNER", Access: access})
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) || len(res.Outputs) != 0 {
					t.Fatal(err, res.Outputs)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := 1
			if tc.name == "membership revoked" {
				want = 0
			}
			if res.Outputs["result_count"] != want || (want == 0 && strings.Contains(fmt.Sprint(res.Outputs["results_json"]), "Deploy")) {
				t.Fatal(res.Outputs)
			}
		})
	}
}

// Punctuation and search operators are words; text with no letter or digit
// gets a plain sentence, not a search error.
func TestWorkflowSearchPlainWords(t *testing.T) {
	f := newWorkflowFixture(t, true)
	wantSaved(t, f.runAs("UOWNER", pluginapi.ActionArchiveThread, map[string]any{"message_link": raceLink}))
	run := func(q string) (pluginapi.ActionResult, error) {
		return f.a.runAction(f.a.ctx, "fixture", pluginapi.ActionRequest{Action: pluginapi.ActionSearchArchive, Query: q, Actor: "UOWNER", VerifiedActor: "UOWNER", Access: staleAccess{now: func() bool { return true }}})
	}
	for _, q := range []string{"Deploy OR", "NEAR(Deploy", "^Deploy", "text:Deploy", `"Deploy`, "Deploy*"} {
		if _, err := run(q); err != nil {
			t.Fatalf("%q: %v", q, err)
		}
	}
	for _, q := range []string{`"`, "* ( )", "^"} {
		if _, err := run(q); err == nil || !strings.Contains(err.Error(), "nothing to search for") {
			t.Fatalf("%q: %v", q, err)
		}
	}
}
