package web

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

func TestSnapshotStoreRestartAndRollback(t *testing.T) {
	home := t.TempDir()
	db, err := openState(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var before int
	if err := db.QueryRow("PRAGMA user_version").Scan(&before); err != nil {
		t.Fatal(err)
	}
	store := newFactStore(db)
	path := filepath.Join(home, "state", "snapshots.json")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("cache must be created on demand", err)
	}
	r := pluginapi.FactRecord{Workspace: "TFIXTURE", Kind: pluginapi.FactPeople, Version: 1, Data: []byte(`{"people":[]}`), FetchedAt: time.Now().UTC().Add(-time.Minute), Problem: "last refresh failed"}
	if err := store.Put(r); err != nil {
		t.Fatal(err)
	}
	r.Data[0] = '!'
	reopened := newFactStore(db)
	got, ok := reopened.Get("TFIXTURE", pluginapi.FactPeople)
	if !ok || string(got.Data) != `{"people":[]}` || !got.FetchedAt.Equal(r.FetchedAt) || got.Problem != r.Problem {
		t.Fatalf("lost record: %+v %v", got, ok)
	}
	got.Data[0] = '!'
	got, _ = reopened.Get("TFIXTURE", pluginapi.FactPeople)
	if got.Data[0] != '{' {
		t.Fatal("aliased record")
	}
	if err := reopened.Forget("TFIXTURE"); err != nil {
		t.Fatal(err)
	}
	if _, ok := newFactStore(db).Get("TFIXTURE", pluginapi.FactPeople); ok {
		t.Fatal("forget did not survive restart")
	}
	var after int
	db.QueryRow("PRAGMA user_version").Scan(&after)
	if before != after {
		t.Fatal("changed app schema", before, after)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("cache permissions", info, err)
	}
}

func TestSnapshotStoreRebuildsUnusableCache(t *testing.T) {
	for _, raw := range []string{`not JSON`, `{"version":999,"records":[]}`, `{"version":1,"records":[{"Workspace":"","Kind":"people","Data":null}]}`} {
		t.Run(raw, func(t *testing.T) {
			home := t.TempDir()
			db, err := openState(home)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			path := filepath.Join(home, "state", "snapshots.json")
			if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			s := newFactStore(db)
			if _, ok := s.Get("TFIXTURE", pluginapi.FactPeople); ok {
				t.Fatal("unusable cache accepted")
			}
			if err := s.Put(pluginapi.FactRecord{Workspace: "TFIXTURE", Kind: pluginapi.FactEmoji, Version: 1, Data: []byte(`[]`)}); err != nil {
				t.Fatal(err)
			}
			if _, ok := newFactStore(db).Get("TFIXTURE", pluginapi.FactEmoji); !ok {
				t.Fatal("cache was not rebuilt")
			}
		})
	}
}

func TestSnapshotStoreConcurrentWorkspaceIsolation(t *testing.T) {
	db, err := openState(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := newFactStore(db)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			workspace := fmt.Sprintf("TFIXTURE%d", i)
			r := pluginapi.FactRecord{Workspace: workspace, Kind: pluginapi.FactPlan, Version: 42, Data: []byte(`{"plan":"free"}`)}
			if err := s.Put(r); err != nil {
				t.Error(err)
			}
			if _, ok := s.Get(workspace, pluginapi.FactPlan); !ok {
				t.Error("missing workspace", workspace)
			}
		}()
	}
	wg.Wait()
	if err := s.Forget("TFIXTURE0"); err != nil {
		t.Fatal(err)
	}
	reopened := newFactStore(db)
	for i := range 20 {
		r, ok := reopened.Get(fmt.Sprintf("TFIXTURE%d", i), pluginapi.FactPlan)
		if ok != (i != 0) || (ok && r.Version != 42) {
			t.Fatal("workspace or plugin encoding version lost", i, r, ok)
		}
	}
}

// PR 1's refreshes outlive page requests. Closing the host must quiesce
// persistence before its state directory can be removed or moved.
func TestSnapshotStoreCloseStopsDetachedWrites(t *testing.T) {
	db, err := openState(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := newFactStore(db)
	closer, ok := store.(interface{ Close() error })
	if !ok {
		t.Fatal("persistent snapshot store has no shutdown barrier")
	}
	rec := pluginapi.FactRecord{Workspace: "TFIXTURE", Kind: pluginapi.FactPeople, Data: []byte(`[]`)}
	if err := store.Put(rec); err != nil {
		t.Fatal(err)
	}
	path := store.(*snapshotStore).path
	if err := closer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(rec); err == nil {
		t.Fatal("detached refresh accepted after shutdown")
	}
	if err := store.Forget("TFIXTURE"); err == nil {
		t.Fatal("forget accepted after shutdown")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("shutdown recreated cache", err)
	}
	if err := closer.Close(); err != nil {
		t.Fatal("close is not idempotent", err)
	}
}
