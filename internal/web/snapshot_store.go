package web

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// The cache has its own format version; app.db and its rollback guard never
// see it. A process that cannot read this disposable file simply refetches.
const snapshotCacheVersion = 1

type snapshotFile struct {
	Version int                    `json:"version"`
	Records []pluginapi.FactRecord `json:"records"`
}

type snapshotStore struct {
	mu      sync.Mutex
	path    string
	closed  bool
	records map[string]pluginapi.FactRecord
}

func factKey(workspace string, kind pluginapi.FactKind) string {
	return workspace + "\x00" + string(kind)
}

// newFactStore discovers the state directory from the already-open main DB.
// Memory-only databases (and nil in embedded callers) keep memory-only facts.
// No cache file is created until a record is written.
func newFactStore(db *sql.DB) pluginapi.FactStore {
	s := &snapshotStore{records: map[string]pluginapi.FactRecord{}}
	if db == nil {
		return s
	}
	rows, err := db.Query("PRAGMA database_list")
	if err != nil {
		return s
	}
	defer rows.Close()
	for rows.Next() {
		var seq int
		var name, path string
		if rows.Scan(&seq, &name, &path) == nil && name == "main" && path != "" {
			s.path = filepath.Join(filepath.Dir(path), "snapshots.json")
		}
	}
	if s.path == "" {
		return s
	}
	b, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return s
	}
	var file snapshotFile
	valid := err == nil && json.Unmarshal(b, &file) == nil && file.Version == snapshotCacheVersion
	if valid {
		for _, r := range file.Records {
			if !validFact(r) {
				valid = false
				break
			}
			s.records[factKey(r.Workspace, r.Kind)] = r
		}
	}
	if !valid {
		s.records = map[string]pluginapi.FactRecord{}
		_ = os.Remove(s.path)
	}
	return s
}

func validFact(r pluginapi.FactRecord) bool {
	return r.Workspace != "" && r.Kind != "" && (len(r.Data) == 0 || json.Valid(r.Data))
}

func (s *snapshotStore) Get(workspace string, kind pluginapi.FactKind) (pluginapi.FactRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.records[factKey(workspace, kind)]
	r.Data = append([]byte(nil), r.Data...)
	return r, ok
}

func (s *snapshotStore) Put(r pluginapi.FactRecord) error {
	if !validFact(r) {
		return fmt.Errorf("invalid fact record")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errSnapshotClosed
	}
	r.Data = append([]byte(nil), r.Data...)
	s.records[factKey(r.Workspace, r.Kind)] = r
	return s.save()
}

func (s *snapshotStore) Forget(workspace string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errSnapshotClosed
	}
	for key, r := range s.records {
		if r.Workspace == workspace {
			delete(s.records, key)
		}
	}
	return s.save()
}

// Rename publishes a complete generation; a crash leaves either generation
// readable. Private temp files also prevent partially written cache reads.
func (s *snapshotStore) save() error {
	if s.path == "" {
		return nil
	}
	file := snapshotFile{Version: snapshotCacheVersion}
	for _, r := range s.records {
		file.Records = append(file.Records, r)
	}
	b, err := json.Marshal(file)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(s.path), ".snapshots-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), s.path)
}

var errSnapshotClosed = errors.New("snapshot cache is closed")

// Close waits for an atomic write already in progress and prevents detached
// refreshes from touching the state directory after host teardown starts.
// Reads may continue to serve the last in-memory generation.
func (s *snapshotStore) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}
