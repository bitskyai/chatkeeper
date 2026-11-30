//go:build !noslack && !windows

package web

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

func TestDeleteCarryReplyRowsR6R7R21(t *testing.T) {
	for _, restart := range []bool{false, true} {
		for _, view := range []bool{false, true} {
			for _, reply := range []bool{false, true} {
				t.Run(fmt.Sprintf("restart=%t/view=%t/reply=%t", restart, view, reply), func(t *testing.T) {
					workflow := `{delete: {enabled: true, in_thread: true, undo_minutes: 60, marker: hourglass_flowing_sand}}`
					f := newBuiltinFixtureWith(t, workflow, func(f *builtinFixture) {
						if reply {
							f.replies = []pluginapi.Message{{"ts": builtinReply, "thread_ts": builtinRoot, "user": "UBOT", "text": "reply", "reactions": ownerReaction("wastebasket")}}
						}
					})
					f.waitArmed()
					f.react("white_check_mark", "UOWNER", true)
					if !reply {
						f.react("wastebasket", "UOWNER", true)
					}
					before := *f.waitRun("scheduled", stepIs(stepDelete, statusScheduled)).Steps[stepDelete]
					if view {
						f.sqlCarry("UPDATE delete_epochs SET view='roots' WHERE workspace='fixture'")
						f.a.deleteView(f.workspace(), core.ViewThreads)
					} else {
						f.change("in_thread: true,", "in_thread: false,")
					}
					if restart {
						f.restartCarry()
					}
					f.makeDue()
					f.process()
					f.process()
					s := f.deleteState()
					want := 1
					if reply {
						want = 0
						if s.Status != statusSkipped || s.Error != keptReply {
							t.Fatalf("want reply kept: %+v", s)
						}
					} else if s.Status != statusDone || s.Deleted != 1 {
						t.Fatalf("not deleted %+v (original %+v)", s, before)
					}
					// The reply case has two messages; a first-message approval has one.
					if got := f.fake.Calls("chat.delete"); got != want {
						t.Fatalf("delete calls %d want %d", got, want)
					}
				})
			}
		}
	}
}

func TestDeleteCarryHeldAndFinalRowsR13R16(t *testing.T) {
	for _, restart := range []bool{false, true} {
		for _, decision := range []string{brakeDelete, brakeKeep, "final"} {
			t.Run(fmt.Sprintf("restart=%t/%s", restart, decision), func(t *testing.T) {
				f, before := scheduleCarry(t, "", []string{"UOWNER"})
				f.changeDelete(func(s *stepState) {
					if decision == "final" {
						s.Status = statusFailed
						s.Final = true
						s.Attempts = 3
						s.Error = "permanent failure"
					} else {
						s.Status = statusHeld
						s.Error = heldReason
					}
				})
				if decision != "final" {
					f.a.tripBrake("fixture", 21)
				}
				old := f.deleteState()
				f.change("channels: [CFIXTURE]", "channels: [CFIXTURE, COTHER]")
				if restart {
					f.restartCarry()
				}
				f.process()
				s := f.deleteState()
				if decision == "final" {
					old.Marked = false
					if s != old || f.carried() != nil {
						t.Fatalf("final failure changed: got %+v want %+v", s, old)
					}
				} else {
					if on, n := f.a.brake("fixture"); !on || n != 21 {
						t.Fatal("carry changed brake", on, n)
					}
					if s.Status != statusHeld || s.Due != before.Due {
						t.Fatal("held state changed", s)
					}
					if _, err := f.a.decideBrake(f.a.ctx, "fixture", decision); err != nil {
						t.Fatal(err)
					}
					f.makeDue()
					f.process()
					f.process()
					s = f.deleteState()
					if decision == brakeKeep && (s.Status != statusSkipped || s.Error != keptAll) {
						t.Fatal("not kept", s)
					}
					if decision == brakeDelete && s.Status != statusDone {
						t.Fatal("not deleted", s)
					}
				}
				want := 0
				if decision == brakeDelete {
					want = 1
				}
				if f.fake.Calls("chat.delete") != want {
					t.Fatal("wrong delete count")
				}
			})
		}
	}
}

// R1/R8/R12/R31: arming baselines unrelated old approvals; the carried
// thread's evidence is never borrowed by a different thread in its channel.
func TestDeleteCarryIsolationR31(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprint(restart), func(t *testing.T) {
			f, _ := scheduleCarry(t, "", []string{"UOWNER"})
			f.change("channels: [CFIXTURE]", "channels: [CFIXTURE, COTHER]")
			if restart {
				f.restartCarry()
			}
			ws := f.workspace()
			other := pluginapi.Key{Channel: "CFIXTURE", RootTS: "1000000000.000099"}
			// The same path a completed capture scan calls, with both approvals.
			f.unarm()
			f.a.deleteScanned(ws, "CFIXTURE", core.ViewThreads, core.Scan{Approved: []pluginapi.Key{builtinKey, other}, RepliesRead: true})
			base, err := f.a.hasBaseline("fixture", other)
			if err != nil || !base || f.baselined() {
				t.Fatal("carry leaked into unrelated baseline", base, err)
			}
			f.change("reactions: [wastebasket]}", "reactions: [wastebasket, inbox_tray]}")
			if err := f.a.deleteAllowedNow(f.workspace(), other, f.deleteState().Epoch); err == nil {
				t.Fatal("unrelated old approval allowed")
			}
			f.makeDue()
			f.process()
			f.process()
			if s := f.deleteState(); s.Status != statusDone || f.fake.Calls("chat.delete") != 1 {
				t.Fatal("carried thread did not delete once", s)
			}
		})
	}
}

func TestDeleteCarryMigration012(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "state"), 0700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(home, "state", "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	names, err := migrations.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names[:11] {
		b, err := migrations.ReadFile("migrations/" + name.Name())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(b)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec("PRAGMA user_version=11; INSERT INTO delete_epochs(workspace,signature,since,all_armed,id,view) VALUES('old','signature',1,1,'origin','threads')"); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	db, err = openState(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var rule, id string
	var armed bool
	if err := db.QueryRow("SELECT rule,id,all_armed FROM delete_epochs WHERE workspace='old'").Scan(&rule, &id, &armed); err != nil || rule != "" || id != "origin" || !armed {
		t.Fatal("old epoch not preserved", err, rule, id, armed)
	}
	if _, err := db.Exec("INSERT INTO delete_carried VALUES('old','CFIXTURE','root','next','origin','{}','[]',1)"); err != nil {
		t.Fatal(err)
	}
}

// R24: a forged form cannot grant ChatKeeper's own bot delete authority.
// The picker/save wording is owned by PR 3; this guards the safety boundary.
func TestDeleteCarryOwnBotR24(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprint(restart), func(t *testing.T) {
			f, do, _ := newRulesFixture(t)
			before := f.workspace().CleanupApproval()
			page := body(t, do("POST", "/workflow?workspace=fixture", url.Values{"who_changed": {"1"}, "who": {"people"}, "owners": {"UBOT"}, "owners_consent": {"1"}, "delete": {"on"}}))
			if page == "" {
				t.Fatal("no response explaining saved workflow")
			}
			if restart {
				f.restartCarry()
			}
			if got := f.workspace().CleanupApproval(); !slices.Equal(got.Owners, before.Owners) {
				t.Fatal("own bot gained authority", got)
			}
			if f.fake.Calls("chat.delete") != 0 {
				t.Fatal("own bot submission deleted a thread")
			}
		})
	}
}

// R34/R40: an older, newly allowed approval becomes a baseline after the
// original authorization goes away. Only removing and re-adding it can delete.
func TestDeleteCarryLostThenFreshReaction(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprint(restart), func(t *testing.T) {
			f := newBuiltinFixtureWith(t, ruleChangeWorkflow, func(f *builtinFixture) { f.trigger = "{reactions: [wastebasket], match: any, who: any}" })
			f.waitArmed()
			f.react("wastebasket", "UDEPLOY", true)
			f.react("wastebasket", "UOWNER", true)
			f.waitRun("scheduled", stepIs(stepDelete, statusScheduled))
			f.change(addBotFrom, addBotTo)
			if restart {
				f.restartCarry()
			}
			f.dropReaction("wastebasket", "UOWNER")
			f.makeDue()
			f.process()
			if s := f.deleteState(); s.Status != statusSkipped || s.Error != keptCarryOther || !f.baselined() || f.carried() != nil {
				t.Fatal("lost authorization not kept and baselined", s)
			}
			if f.fake.Calls("chat.delete") != 0 {
				t.Fatal("old reaction deleted")
			}
			f.react("wastebasket", "UDEPLOY", false)
			f.waitRun("old approval removed", func(r *runState) bool { return r.TriggerGone && !f.baselined() })
			f.react("wastebasket", "UDEPLOY", true)
			// A kept step resets when the approval is observed absent and returns.
			f.waitRun("new approval scheduled", stepIs(stepDelete, statusScheduled))
			f.makeDue()
			f.process()
			f.process()
			if s := f.deleteState(); s.Status != statusDone || f.fake.Calls("chat.delete") != 1 {
				t.Fatal("fresh reaction did not delete once", s)
			}
		})
	}
}

func TestStaleSavePreservesRenewedCarry(t *testing.T) {
	old := stepState{Status: statusSkipped, Error: keptCarryOther, Epoch: "current"}
	renewed := stepState{Status: statusWaiting, Error: keptCarryOther, Epoch: "current"}
	mine := old
	if got := mergeDelete(&mine, &old, &renewed); *got != renewed {
		t.Fatalf("stale worker undid renewed wait: %+v", got)
	}
}
