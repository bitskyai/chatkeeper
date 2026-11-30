//go:build !noslack && !windows

package web

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
)

// AFTER triggers fail after each real write has changed its rows. They run
// inside the application's transaction; no production fault hooks are needed.
// Removing Begin/Commit, ignoring an Exec error, or deleting evidence before
// reading it must fail this test, on both first and successive carries.
func TestDeleteCarryAtomicR18R33(t *testing.T) {
	for _, phase := range []string{"first", "second", "kept"} {
		t.Run(phase, func(t *testing.T) {
			f, _ := scheduleCarry(t, "", []string{"UOWNER"})
			if phase != "first" {
				f.change("channels: [CFIXTURE]", "channels: [CFIXTURE, COTHER]")
			}
			f.arm()
			f.sqlCarry("INSERT INTO delete_carried VALUES('fixture','CSTALE','old','stale','old','{}','[]',1)")
			f.sqlCarry("CREATE TABLE carry_fault(n INTEGER NOT NULL, fail INTEGER NOT NULL)")
			f.sqlCarry("INSERT INTO carry_fault VALUES(0,0)")
			var triggers []string
			for _, table := range []string{"delete_carried", "builtin_workflow_runs", "delete_armed", "delete_epochs"} {
				for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
					name := fmt.Sprintf("fault_%s_%s", table, op)
					triggers = append(triggers, name)
					f.sqlCarry(fmt.Sprintf(`CREATE TRIGGER %s AFTER %s ON %s BEGIN
     UPDATE carry_fault SET n=n+1;
     SELECT CASE WHEN (SELECT n=fail FROM carry_fault) THEN RAISE(ABORT,'injected carry fault') END;
    END`, name, op, table))
				}
			}
			ws := f.workspace()
			ws.Channels = append(ws.Channels, "CNEXT")
			if phase == "kept" {
				ws.Channels = []string{"COTHER"}
			}
			before := carryDatabase(t, f.a.db)
			failures := 0
			for n := 1; n < 20; n++ {
				f.sqlCarry(fmt.Sprintf("UPDATE carry_fault SET n=0, fail=%d", n))
				f.a.epochMu.Lock()
				_, err := f.a.startEpochLocked(ws, epochSignature(ws), "threads")
				f.a.epochMu.Unlock()
				if err == nil {
					var writes int
					if err := f.a.db.QueryRow("SELECT n FROM carry_fault").Scan(&writes); err != nil {
						t.Fatal(err)
					}
					if writes != failures {
						t.Fatalf("visited %d fault points but successful transition wrote %d rows", failures, writes)
					}
					break
				}
				failures++
				if got := carryDatabase(t, f.a.db); !reflect.DeepEqual(got, before) {
					t.Fatalf("fault %d left mixed state\nbefore %s\nafter %s", n, before, got)
				}
				// Reopen the actual database after every failed transaction, as a restart
				// would, and check that the durable state is still the old state.
				db, err := sql.Open("sqlite", filepath.Join(f.home, "state", "app.db"))
				if err != nil {
					t.Fatal(err)
				}
				got := carryDatabase(t, db)
				_ = db.Close()
				if !reflect.DeepEqual(got, before) {
					t.Fatalf("fault %d persisted partial state", n)
				}
			}
			if failures < 5 {
				t.Fatalf("too few fault points: %d", failures)
			}
			for _, name := range triggers {
				f.sqlCarry("DROP TRIGGER " + name)
			}
			id, _, _, armed := f.epochNow()
			if armed != 0 {
				t.Fatal("carry armed a channel")
			}
			s := f.deleteState()
			rec := f.carried()
			if phase == "kept" {
				if s.Status != statusSkipped || s.Error != keptChannel || rec != nil {
					t.Fatalf("incomplete keep: %+v %+v", s, rec)
				}
			} else if rec == nil || rec.epoch != id || s.Epoch != id {
				t.Fatalf("incomplete carry: %+v %+v", s, rec)
			}
			var stale int
			if err := f.a.db.QueryRow("SELECT count(*) FROM delete_carried WHERE channel='CSTALE'").Scan(&stale); err != nil || stale != 0 {
				t.Fatal("stale evidence survived", err)
			}
		})
	}
}

func carryDatabase(t *testing.T, db *sql.DB) string {
	t.Helper()
	state := map[string][][]any{}
	for _, table := range []string{"delete_epochs", "delete_armed", "delete_carried", "builtin_workflow_runs", "delete_baseline", "delete_brake"} {
		rows, err := db.Query("SELECT * FROM " + table + " ORDER BY 1,2")
		if err != nil {
			t.Fatal(err)
		}
		cols, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			values := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range values {
				ptrs[i] = &values[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			state[table] = append(state[table], values)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		_ = rows.Close()
	}
	b, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
