//go:build !noslack && !windows

package web

import (
	"fmt"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// restartCarry closes SQLite and the runtime and opens the same home again.
// Reconciliation deliberately happens before capture resumes, as at startup.
func (f *builtinFixture) restartCarry() {
	f.t.Helper()
	f.a.Close()
	a, err := NewApp(Options{Home: f.home, Host: "127.0.0.1", Mode: "desktop", LaunchToken: "synthetic-launch", HTTP: f.fake.Client()})
	if err != nil {
		f.t.Fatal(err)
	}
	f.a = a
	f.t.Cleanup(a.Close)
	a.reconcileBuiltin()
	if err := a.Manager.Reload(); err != nil {
		f.t.Fatal(err)
	}
	f.waitConnected()
}

// Changing carryDecision to accept a newly allowed actor, lose a pending
// deadline/state, or arm unrelated channels must fail these cases. Expectations
// are literal outcomes from section 3, independent of the matching helpers.
func TestDeleteCarryRows(t *testing.T) {
	type edit struct{ from, to string }
	channel := edit{"channels: [CFIXTURE]", "channels: [CFIXTURE, COTHER]"}
	bot := edit{addBotFrom, addBotTo}
	emoji := edit{"reactions: [wastebasket]}", "reactions: [wastebasket, inbox_tray]}"}
	two := "{enabled: true, token_env: WORKFLOW_DELETE_TOKEN, approval: {who: owner, owners: [UOWNER, UBEN], reactions: [wastebasket]}}"
	for _, tc := range []struct {
		row      string
		cleanup  string
		actors   []string
		edits    []edit
		prepare  func(*builtinFixture)
		after    func(*builtinFixture)
		reason   string
		noWorker bool
	}{
		{row: "R1", actors: []string{"UOWNER"}, edits: []edit{bot}},
		{row: "R2", cleanup: "{enabled: true, token_env: WORKFLOW_DELETE_TOKEN, approval: {who: owner, owners: [UOWNER, UDEPLOY], reactions: [wastebasket]}}", actors: []string{"UDEPLOY"}, edits: []edit{{addBotTo, addBotFrom}}, reason: keptApprovalGone},
		{row: "R3", actors: []string{"UOWNER"}, edits: []edit{{addBotFrom, "owners: [UDEPLOY],"}}, reason: "kept: this reaction was made before its author was allowed to delete; a new reaction is needed"},
		{row: "R4", cleanup: two, actors: []string{"UOWNER", "UBEN"}, edits: []edit{{"owners: [UOWNER, UBEN],", "owners: [UBEN],"}}},
		{row: "R5", actors: []string{"UOWNER"}, prepare: func(f *builtinFixture) { f.change("match: any, who: any", "match: any, who: owner, owners: [UOWNER]") }, edits: []edit{{"match: any, who: owner, owners: [UOWNER]", "match: any, who: any"}}},
		{row: "R7", actors: []string{"UOWNER"}, prepare: func(f *builtinFixture) { f.change("undo_minutes: 60,", "in_thread: true, undo_minutes: 60,") }, edits: []edit{{"in_thread: true,", "in_thread: false,"}}},
		{row: "R8", actors: []string{"UOWNER"}, edits: []edit{{"undo_minutes: 60,", "in_thread: true, undo_minutes: 60,"}}},
		{row: "R9", actors: []string{"UOWNER"}, edits: []edit{{"reactions: [wastebasket]}", "reactions: [inbox_tray]}"}}, reason: keptDeleteEmoji},
		{row: "R10", actors: []string{"UOWNER"}, edits: []edit{emoji}},
		{row: "R11", actors: []string{"UOWNER"}, edits: []edit{{"channels: [CFIXTURE]", "channels: [COTHER]"}}, reason: keptChannel},
		{row: "R12", actors: []string{"UOWNER"}, edits: []edit{channel}},
		{row: "R14", actors: []string{"UOWNER"}, prepare: func(f *builtinFixture) { f.changeDelete(func(s *stepState) { s.Released = true }) }, edits: []edit{channel}},
		{row: "R15", actors: []string{"UOWNER"}, prepare: func(f *builtinFixture) {
			f.changeDelete(func(s *stepState) { s.Status = statusFailed; s.Attempts = 2 })
		}, edits: []edit{channel}},
		{row: "R17/no-worker", noWorker: true, actors: []string{"UOWNER"}, edits: []edit{channel, emoji}},
		{row: "R17", actors: []string{"UOWNER"}, edits: []edit{channel, emoji}},
		{row: "R19", actors: []string{"UOWNER"}, edits: []edit{channel}, after: func(f *builtinFixture) {
			f.mu.Lock()
			f.replies = []pluginapi.Message{{"ts": builtinReply, "thread_ts": builtinRoot, "user": "UBOT", "text": "new reply after carry"}}
			f.mu.Unlock()
			f.react("white_check_mark", "UOWNER", true)
			deadline := time.Now().Add(15 * time.Second)
			for {
				snap, err := readSnapshot(f.a.ctx, f.workspace(), builtinKey)
				if err != nil {
					f.t.Fatal(err)
				}
				if snap != nil && len(snap.Messages) == 2 {
					break
				}
				if time.Now().After(deadline) {
					f.t.Fatal("new reply was not archived")
				}
				time.Sleep(20 * time.Millisecond)
			}
			f.a.deleteArchived("fixture", builtinKey)
			if f.baselined() {
				f.t.Fatal("re-archive baselined carried thread")
			}
		}},
		{row: "R20", actors: []string{"UOWNER"}, edits: []edit{channel}, after: func(f *builtinFixture) {
			f.dropReaction("wastebasket", "UOWNER")
			f.dropReaction("wastebasket", "UDEPLOY")
		}, reason: keptCarryGone},
		{row: "R22", actors: []string{"UOWNER"}, edits: []edit{{"delete: {enabled: true,", "delete: {enabled: false,"}, {"delete: {enabled: false,", "delete: {enabled: true,"}}, reason: keptOff},
		{row: "R23", actors: []string{"UOWNER"}, prepare: func(f *builtinFixture) { f.sqlCarry("UPDATE delete_epochs SET rule='' ") }, edits: []edit{channel}, reason: keptRule},
		{row: "R25", actors: []string{"UOWNER"}, prepare: func(f *builtinFixture) {
			f.sqlCarry("INSERT INTO delete_baseline(workspace,channel,root,at) VALUES('fixture','CFIXTURE','" + builtinRoot + "',1)")
		}, edits: []edit{channel}, reason: keptBefore},
		{row: "R26", actors: []string{"UOWNER"}, edits: []edit{channel}},
		{row: "R27", actors: []string{"UOWNER"}, edits: []edit{channel, emoji}},
		{row: "R28/no-worker", noWorker: true, actors: []string{"UOWNER"}, edits: []edit{channel, emoji, bot}},
		{row: "R28", actors: []string{"UOWNER"}, edits: []edit{channel, emoji, bot}},
		{row: "R29", actors: []string{"UOWNER"}, edits: []edit{bot, {addBotTo, "owners: [UDEPLOY],"}}, reason: keptApprovalEarly},
		{row: "R30", cleanup: two, actors: []string{"UOWNER", "UBEN"}, edits: []edit{{"owners: [UOWNER, UBEN],", "owners: [UBEN],"}, {"owners: [UBEN],", "owners: [UBEN, UOWNER],"}}, after: func(f *builtinFixture) { f.dropReaction("wastebasket", "UBEN") }, reason: keptCarryOther},
		{row: "R32", actors: []string{"UOWNER"}, edits: []edit{channel, {"delete: {enabled: true,", "delete: {enabled: false,"}, {"delete: {enabled: false,", "delete: {enabled: true,"}}, reason: keptOff},
		{row: "R34", actors: []string{"UOWNER"}, edits: []edit{bot}, after: func(f *builtinFixture) { f.dropReaction("wastebasket", "UOWNER") }, reason: keptCarryOther},
		{row: "R35", actors: []string{"UOWNER"}, prepare: func(f *builtinFixture) { f.change("match: any, who: any", "match: any, who: owner, owners: [UOWNER]") }, edits: []edit{bot, {"match: any, who: owner, owners: [UOWNER]", "match: any, who: any"}}, after: func(f *builtinFixture) { f.dropReaction("wastebasket", "UOWNER") }, reason: keptCarryOther},
		{row: "R36", actors: []string{"UOWNER"}, edits: []edit{bot}, after: func(f *builtinFixture) { f.arm(); f.dropReaction("wastebasket", "UOWNER") }, reason: keptCarryOther},
		{row: "R37", actors: []string{"UOWNER"}, edits: []edit{bot}},
		{row: "R38", cleanup: two, actors: []string{"UOWNER", "UBEN"}, edits: []edit{channel}, after: func(f *builtinFixture) { f.dropReaction("wastebasket", "UOWNER") }},
		{row: "R39", actors: []string{"UOWNER"}, edits: []edit{channel, bot}, after: func(f *builtinFixture) { f.dropReaction("wastebasket", "UOWNER") }, reason: keptCarryOther},
		{row: "R40", actors: []string{"UOWNER"}, edits: []edit{emoji}, after: func(f *builtinFixture) {
			f.dropReaction("wastebasket", "UOWNER")
			f.mu.Lock()
			f.reactions["inbox_tray"] = []string{"UOWNER"}
			f.mu.Unlock()
		}, reason: keptCarryOther},
		{row: "R41/unreadable_origin", actors: []string{"UOWNER"}, edits: []edit{channel}, after: func(f *builtinFixture) { f.sqlCarry("UPDATE delete_carried SET origin_rule='{' ") }, reason: keptRule},
		{row: "R41/empty_authorizers", actors: []string{"UOWNER"}, edits: []edit{channel}, after: func(f *builtinFixture) { f.sqlCarry("UPDATE delete_carried SET authorizers='[]' ") }, reason: keptRule},
	} {
		for _, restart := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/restart=%t", tc.row, restart), func(t *testing.T) {
				f, before := scheduleCarry(t, tc.cleanup, tc.actors, "UDEPLOY")
				if tc.prepare != nil {
					tc.prepare(f)
				}
				expected := f.deleteState()
				for hop, e := range tc.edits {
					f.change(e.from, e.to)
					// Off must be reconciled before the next on transition.
					if !tc.noWorker {
						f.process()
					}
					rec := f.carried()
					if tc.noWorker && (rec == nil || rec.hops != hop+1) {
						t.Fatalf("edit %d: required carry missing or wrong hops: %+v", hop+1, rec)
					}
					if rec != nil {
						if rec.originEpoch != before.Epoch {
							t.Fatal("origin changed", rec)
						}
						s := f.deleteState()
						want := expected
						want.Epoch = s.Epoch
						if s != want {
							t.Fatalf("carry changed state: got %+v want %+v", s, want)
						}
					}
					if restart {
						f.restartCarry()
					}
				}
				if tc.after != nil {
					tc.after(f)
				}
				f.makeDue()
				f.process()
				s := f.deleteState()
				if tc.reason != "" {
					if s.Status != statusSkipped || s.Error != tc.reason {
						t.Fatalf("got %+v, want kept: %s", s, tc.reason)
					}
				} else if s.Status != statusDone {
					t.Fatalf("not deleted: %+v", s)
				}
				f.process()
				want := 0
				if tc.reason == "" {
					want = 1
					if tc.row == "R19" {
						want = 2
					}
				}
				if got := f.fake.Calls("chat.delete"); got != want {
					t.Fatalf("delete calls %d want %d", got, want)
				}
				if f.carried() != nil {
					t.Fatal("terminal carry record left")
				}
			})
		}
	}
}

func (f *builtinFixture) sqlCarry(q string) {
	f.t.Helper()
	if _, err := f.a.db.Exec(q); err != nil {
		f.t.Fatal(err)
	}
}
func (f *builtinFixture) changeDelete(edit func(*stepState)) {
	f.t.Helper()
	f.a.builtin.mu.Lock()
	defer f.a.builtin.mu.Unlock()
	r, err := f.a.loadRun("fixture", builtinKey)
	if err != nil {
		f.t.Fatal(err)
	}
	edit(r.Steps[stepDelete])
	if err := f.a.saveRun("fixture", builtinKey, r, time.Now()); err != nil {
		f.t.Fatal(err)
	}
}
