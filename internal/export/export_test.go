package export

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

var update = flag.Bool("update", false, "rewrite golden files")

type hooks struct{}

func (hooks) Validate(context.Context, pluginapi.Snapshot) error { return nil }
func (hooks) Text(_ context.Context, m pluginapi.Message, _ map[string]pluginapi.Message) (string, error) {
	s, _ := m["text"].(string)
	return s, nil
}
func (hooks) Author(_ context.Context, u pluginapi.Message) (string, error) {
	if n, _ := u["name"].(string); n != "" {
		return n, nil
	}
	s, _ := u["id"].(string)
	return s, nil
}
func (hooks) Reactions(_ context.Context, m pluginapi.Message) ([]pluginapi.ReactionView, error) {
	if m["ts"] == "1000000000.000001" {
		return []pluginapi.ReactionView{{Name: "tv", Count: 2}}, nil
	}
	return nil, nil
}

func fixture(replies int, text string) *pluginapi.Snapshot {
	s := &pluginapi.Snapshot{
		Manifest: pluginapi.ArchiveManifest{Schema: 1, Platform: "chat", TeamID: "TFIXTURE", Channel: "CFIXTURE", RootTS: "1000000000.000001", Permalink: "https://chat.example/archives/CFIXTURE/p1000000000000001",
			Files: []pluginapi.Attachment{{ID: "FFIXTURE", Name: "notes.txt", Size: 5, SHA256: "abc", Path: "files/FFIXTURE"}}},
		Users:    map[string]pluginapi.Message{"UAFIXTURE": {"id": "UAFIXTURE", "name": "Ada"}, "UBFIXTURE": {"id": "UBFIXTURE", "name": "Bo"}},
		Messages: []pluginapi.Message{{"ts": "1000000000.000001", "user": "UAFIXTURE", "text": text}},
	}
	for i := 0; i < replies; i++ {
		u := "UBFIXTURE"
		if i%2 == 1 {
			u = "UAFIXTURE"
		}
		s.Messages = append(s.Messages, pluginapi.Message{"ts": "1000000060.00000" + string(rune('2'+i%8)), "user": u, "text": "reply " + strings.Repeat("x", 40)})
	}
	return s
}

func build(t *testing.T, s *pluginapi.Snapshot) Thread {
	t.Helper()
	th, e := Build(context.Background(), "fixture", s, hooks{}, "http://127.0.0.1:8787/view/fixture/CFIXTURE/1000000000.000001", time.Unix(1700000000, 0))
	if e != nil {
		t.Fatal(e)
	}
	return th
}

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if e := os.WriteFile(path, []byte(got), 0o644); e != nil {
			t.Fatal(e)
		}
	}
	want, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	if string(want) != got {
		t.Fatalf("%s differs from golden (run go test ./internal/export -update):\n%s", name, got)
	}
}

func TestGoldenRenderings(t *testing.T) {
	th := build(t, fixture(2, "Deploy notes\nsecond line"))
	golden(t, "thread.json", th.JSON())
	golden(t, "thread.md", th.Markdown())
	golden(t, "thread.txt", th.Text())
	if th.Title != "Deploy notes" || th.MessageCount != 3 || strings.Join(th.ParticipantIDs(), ",") != "UAFIXTURE,UBFIXTURE" {
		t.Fatal(th.Title, th.MessageCount, th.ParticipantIDs())
	}
}

// The JSON schema documented for other tools lists every field we emit.
func TestJSONMatchesPublishedSchema(t *testing.T) {
	raw, e := os.ReadFile("../../docs/schemas/thread-export-v1.json")
	if e != nil {
		t.Fatal(e)
	}
	var schema struct {
		Properties map[string]struct {
			Items struct {
				Properties map[string]any `json:"properties"`
			} `json:"items"`
		} `json:"properties"`
		Required []string `json:"required"`
	}
	if e := json.Unmarshal(raw, &schema); e != nil {
		t.Fatal(e)
	}
	th := build(t, fixture(1, "root"))
	th.Gaps, th.Truncated, th.OmittedMessages = []string{"file F: unreadable"}, true, 1
	th.Messages[0].SourceDeletedAt = "2026-01-01T00:00:00Z"
	var doc map[string]any
	_ = json.Unmarshal([]byte(th.JSON()), &doc)
	for k := range doc {
		if _, ok := schema.Properties[k]; !ok {
			t.Errorf("field %s missing from schema", k)
		}
	}
	for _, k := range schema.Required {
		if _, ok := doc[k]; !ok {
			t.Errorf("required field %s not emitted", k)
		}
	}
	for _, list := range []string{"messages", "participants", "files"} {
		for _, item := range doc[list].([]any) {
			for k := range item.(map[string]any) {
				if _, ok := schema.Properties[list].Items.Properties[k]; !ok {
					t.Errorf("%s.%s missing from schema", list, k)
				}
			}
		}
	}
	if doc["schema"] != Schema {
		t.Fatal(doc["schema"])
	}
}

func TestFitTruncatesAtMessageBoundaries(t *testing.T) {
	th := build(t, fixture(200, "root"))
	full := th.JSON()
	for _, limit := range []int{len(full), 20000, 4000, 1500} {
		for name, render := range map[string]func(Thread) string{"json": Thread.JSON, "markdown": Thread.Markdown, "text": Thread.Text} {
			out, truncated := Fit(th, limit, render)
			if len(out) > limit {
				t.Fatalf("%s: %d > %d", name, len(out), limit)
			}
			if truncated != (len(render(th)) > limit) {
				t.Fatalf("%s: truncated=%v at %d", name, truncated, limit)
			}
			if name == "json" {
				var doc Thread
				if e := json.Unmarshal([]byte(out), &doc); e != nil {
					t.Fatalf("truncated JSON invalid at %d: %v", limit, e)
				}
				if doc.Truncated != truncated || doc.OmittedMessages+len(doc.Messages) != 201 || doc.MessageCount != 201 || !doc.Messages[0].Root {
					t.Fatalf("json fit at %d: truncated=%v omitted=%d kept=%d", limit, doc.Truncated, doc.OmittedMessages, len(doc.Messages))
				}
			} else if truncated && !strings.Contains(out, "more messages were left out") {
				t.Fatalf("%s: no truncation note", name)
			}
		}
	}
}

func TestFitShortensAHugeRoot(t *testing.T) {
	th := build(t, fixture(0, strings.Repeat("é", 50000)))
	out, truncated := Fit(th, 8000, Thread.JSON)
	var doc Thread
	if !truncated || len(out) > 8000 || json.Unmarshal([]byte(out), &doc) != nil || !doc.Truncated || !strings.HasSuffix(doc.Messages[0].Text, "…") {
		t.Fatal(truncated, len(out))
	}
}

// Property: whatever the thread holds (huge participant, file, gap and
// reaction lists, long texts and names), a fitted JSON rendering is valid
// JSON with the schema's required fields and never exceeds the limit; text
// renderings never exceed it either.
func TestFitAlwaysValidAndBounded(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	word := func(n int) string { return strings.Repeat(string(rune('a'+rng.IntN(26)))+"é\"\\<", 1+rng.IntN(n)) }
	for iter := 0; iter < 300; iter++ {
		th := build(t, fixture(rng.IntN(30), word(4000)))
		for i := 0; i < rng.IntN(5000); i++ {
			th.Participants = append(th.Participants, Person{ID: fmt.Sprintf("U%07d", i), Name: word(40)})
		}
		for i := 0; i < rng.IntN(5000); i++ {
			th.Files = append(th.Files, File{ID: fmt.Sprintf("F%07d", i), Name: word(60), Size: int64(i), SHA256: strings.Repeat("a", 64), Path: "files/" + word(20)})
		}
		for i := 0; i < rng.IntN(500); i++ {
			th.Gaps = append(th.Gaps, "file F: "+word(30))
		}
		for i := range th.Messages {
			for j := 0; j < rng.IntN(300); j++ {
				th.Messages[i].Reactions = append(th.Messages[i].Reactions, Reaction{Name: word(10), Count: j})
			}
			th.Messages[i].Author = word(200)
		}
		limit := 1024 + rng.IntN(60000)
		out, truncated := Fit(th, limit, Thread.JSON)
		if len(out) > limit || out == "" {
			t.Fatalf("iter %d: len %d limit %d", iter, len(out), limit)
		}
		if !json.Valid([]byte(out)) {
			t.Fatalf("iter %d: invalid JSON at limit %d", iter, limit)
		}
		var doc map[string]any
		_ = json.Unmarshal([]byte(out), &doc)
		for _, k := range []string{"schema", "workspace", "channel", "root_ts", "title", "exported_at", "message_count", "participants", "messages", "files", "truncated"} {
			if _, ok := doc[k]; !ok {
				t.Fatalf("iter %d: required %s missing", iter, k)
			}
		}
		if truncated != (len(th.JSON()) > limit) || doc["truncated"] != truncated {
			t.Fatalf("iter %d: truncated=%v", iter, truncated)
		}
		var back Thread
		_ = json.Unmarshal([]byte(out), &back)
		if back.OmittedParticipants+len(back.Participants) != len(th.Participants) || back.OmittedFiles+len(back.Files) != len(th.Files) || back.OmittedMessages+len(back.Messages) != len(th.Messages) {
			t.Fatalf("iter %d: participant count lost", iter)
		}
		for _, render := range []func(Thread) string{Thread.Markdown, Thread.Text} {
			if s, _ := Fit(th, limit, render); len(s) > limit {
				t.Fatalf("iter %d: text rendering %d > %d", iter, len(s), limit)
			}
		}
	}
	// Below the smallest valid document, JSON is left empty, never cut.
	if s, cut := Fit(build(t, fixture(0, "root")), 20, Thread.JSON); s != "" || !cut {
		t.Fatal("tiny limit", s)
	}
}
