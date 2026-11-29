package core

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/storage"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// churnSession returns the same thread on every read, but the verbatim
// transport response differs byte-for-byte each time (as a source API does when
// it reorders reaction users, regenerates block ids or rewrites cache metadata). The plugin keys raw
// responses by their digest, so each read carries a new raw document.
type churnSession struct {
	*fixtureSession
	reads int
}

func (s *churnSession) Snapshot(ctx context.Context, ch string, root pluginapi.Root, prev *pluginapi.Snapshot) (pluginapi.Snapshot, error) {
	v, e := s.fixtureSession.Snapshot(ctx, ch, root, prev)
	if e != nil {
		return v, e
	}
	s.reads++
	v.Documents = nil
	v.RawNormalization = pluginapi.RawNormalization{Ignore: []pluginapi.RawIgnorePath{{Path: []string{"response_metadata"}}, {Path: []string{"messages", "*", "blocks", "*", "block_id"}, MatchKey: "type", MatchValue: "rich_text"}}, Unordered: [][]string{{"messages", "*", "reactions", "*", "users"}}}
	users := `"UOWNER","UOTHER"`
	if s.reads%2 == 0 {
		users = `"UOTHER","UOWNER"`
	}
	raw := []byte(fmt.Sprintf("{\"ok\":true,\"messages\":[{\"ts\":\"100.000001\",\"blocks\":[{\"type\":\"rich_text\",\"block_id\":\"b%d\"}],\"reactions\":[{\"name\":\"white_check_mark\",\"users\":[%s]}]}],\"response_metadata\":{\"cache\":%d}}\n", s.reads, users, s.reads))
	v.RawDocuments = map[string][]byte{fmt.Sprintf("raw/replies-%064d.json", s.reads): raw}
	return v, nil
}

// Regression for rc.7: the same threads were logged "Archived thread ..." on
// every poll. An unchanged thread must not be rewritten nor shown as archived.
func TestUnchangedThreadOnPollIsNotRewrittenOrListedArchived(t *testing.T) {
	s := &churnSession{fixtureSession: &fixtureSession{mode: "poll"}}
	r := makeRuntime(t, s.fixtureSession, fixtureHooks{})
	now := time.Unix(1800000000, 0)
	r.Env.Now = func() time.Time { return now }
	base := t.TempDir()
	store, e := storage.Open(base)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { store.Close() })
	r.Store = store
	if n, e := r.Backfill(context.Background(), s); e != nil || n != 1 {
		t.Fatal("first poll", n, e)
	}
	dir := filepath.Join(base, "archive", "CFIXTURE", "100.000001")
	before, e := os.Stat(filepath.Join(dir, "manifest.json"))
	if e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 3; i++ {
		now = now.Add(2 * time.Minute)
		if n, e := r.Backfill(context.Background(), s); e != nil || n != 0 {
			t.Fatalf("poll %d re-archived an unchanged thread: %d %v", i, n, e)
		}
	}
	after, e := os.Stat(filepath.Join(dir, "manifest.json"))
	if e != nil || !after.ModTime().Equal(before.ModTime()) || !os.SameFile(before, after) {
		t.Fatal("unchanged thread was rewritten")
	}
	raws, _ := filepath.Glob(filepath.Join(dir, "raw", "*"))
	if len(raws) != 1 {
		t.Fatalf("raw responses accumulated: %d", len(raws))
	}
	archived := 0
	for _, a := range r.Activity() {
		if a.Kind == "archive" {
			archived++
		}
		if a.Kind == "poll" && a.Text != "Checked 1 channel · 1 thread scanned · 0 new reactions · 0 archived · 1 unchanged" && !strings.Contains(a.Text, "1 new reaction · 1 archived") {
			t.Fatal("poll wording", a.Text)
		}
	}
	if archived != 1 {
		t.Fatalf("want exactly one Archived row, got %d: %+v", archived, r.Activity())
	}
}
