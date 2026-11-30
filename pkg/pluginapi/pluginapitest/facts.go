// Package pluginapitest holds the fakes every page and picker is tested
// against: a FactReader with settable facts and a call log, and the
// in-memory FactStore. Nothing here talks to a platform.
package pluginapitest

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// MemFacts is the in-memory pluginapi.FactStore. The zero value is ready.
type MemFacts struct {
	mu      sync.Mutex
	records map[string]pluginapi.FactRecord
}

// NewMemFacts returns an empty store.
func NewMemFacts() *MemFacts { return &MemFacts{} }

func factKey(workspace string, kind pluginapi.FactKind) string {
	return workspace + "\x00" + string(kind)
}

func (m *MemFacts) Get(workspace string, kind pluginapi.FactKind) (pluginapi.FactRecord, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.records[factKey(workspace, kind)]
	if ok {
		r.Data = append([]byte(nil), r.Data...)
	}
	return r, ok
}

func (m *MemFacts) Put(r pluginapi.FactRecord) error {
	if r.Workspace == "" || r.Kind == "" {
		return fmt.Errorf("fact record needs a workspace and a kind")
	}
	r.Data = append([]byte(nil), r.Data...)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.records == nil {
		m.records = map[string]pluginapi.FactRecord{}
	}
	m.records[factKey(r.Workspace, r.Kind)] = r
	return nil
}

func (m *MemFacts) Forget(workspace string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, r := range m.records {
		if r.Workspace == workspace {
			delete(m.records, k)
		}
	}
	return nil
}

// Len is the number of stored records.
func (m *MemFacts) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.records)
}

// Call is one use of a FakeFacts. Method is "Facts" or "Refresh"; Kind is
// set for Refresh.
type Call struct {
	Method, Workspace string
	Kind              pluginapi.FactKind
}

// FakeFacts is a pluginapi.FactReader that answers with whatever was set
// and remembers every call. The zero value answers with empty facts.
type FakeFacts struct {
	mu    sync.Mutex
	facts map[string]pluginapi.WorkspaceFacts
	all   *pluginapi.WorkspaceFacts
	calls []Call
	// RefreshError, when set, is what Refresh returns.
	RefreshError error
	// OnRefresh, when set, runs inside Refresh (for example to change the facts).
	OnRefresh func(workspace string, kind pluginapi.FactKind)
}

// NewFakeFacts answers every workspace with facts.
func NewFakeFacts(facts pluginapi.WorkspaceFacts) *FakeFacts {
	return &FakeFacts{all: &facts}
}

// Set makes workspace answer with facts.
func (f *FakeFacts) Set(workspace string, facts pluginapi.WorkspaceFacts) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.facts == nil {
		f.facts = map[string]pluginapi.WorkspaceFacts{}
	}
	f.facts[workspace] = facts
}

func (f *FakeFacts) Facts(_ context.Context, ws pluginapi.Workspace, _ pluginapi.Env) pluginapi.WorkspaceFacts {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, Call{Method: "Facts", Workspace: ws.ID})
	if v, ok := f.facts[ws.ID]; ok {
		return v
	}
	if f.all != nil {
		return *f.all
	}
	return pluginapi.WorkspaceFacts{}
}

func (f *FakeFacts) Refresh(ctx context.Context, ws pluginapi.Workspace, _ pluginapi.Env, kind pluginapi.FactKind) error {
	f.mu.Lock()
	f.calls = append(f.calls, Call{Method: "Refresh", Workspace: ws.ID, Kind: kind})
	hook, e := f.OnRefresh, f.RefreshError
	f.mu.Unlock()
	if hook != nil {
		hook(ws.ID, kind)
	}
	if e != nil {
		return e
	}
	return ctx.Err()
}

// Calls returns every call so far, oldest first.
func (f *FakeFacts) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Call(nil), f.calls...)
}

// Count is the number of calls of one method ("Facts" or "Refresh").
func (f *FakeFacts) Count(method string) int {
	n := 0
	for _, c := range f.Calls() {
		if c.Method == method {
			n++
		}
	}
	return n
}

// Reset forgets the call log.
func (f *FakeFacts) Reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = nil
}

// Fixture sizes: a workspace large enough to need paging everywhere.
const (
	FixturePeople      = 450
	FixtureBots        = 3
	FixtureChannels    = 250
	FixtureCustomEmoji = 2000
)

// FixtureTime is when the fixture facts were read.
var FixtureTime = time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)

// FixtureBotNames are the fixture's bots; the first is the one tasks name.
var FixtureBotNames = []string{"Deploy Bot", "Standup Bot", "Alerts"}

// Fixture is a workspace of 450 members of which 3 are bots, 250 channels
// (the first 40 joined) and 2,000 custom emoji after a few standard ones,
// on the given plan (pluginapi.PlanFree, PlanPaid or PlanUnknown).
func Fixture(plan string) pluginapi.WorkspaceFacts {
	out := pluginapi.WorkspaceFacts{FetchedAt: map[pluginapi.FactKind]time.Time{}, Problems: map[pluginapi.FactKind]string{}}
	switch plan {
	case pluginapi.PlanFree:
		out.Plan = pluginapi.Plan{State: pluginapi.PlanFree, Name: "Free"}
	case pluginapi.PlanPaid:
		out.Plan = pluginapi.Plan{State: pluginapi.PlanPaid, Name: "Pro"}
	default:
		out.Plan = pluginapi.Plan{State: pluginapi.PlanUnknown}
	}
	for i := 0; i < FixturePeople-FixtureBots; i++ {
		out.People = append(out.People, pluginapi.Person{ID: fmt.Sprintf("UFIXTURE%04d", i), Label: fmt.Sprintf("Person %04d (@person%04d)", i, i), Kind: pluginapi.KindPerson})
	}
	for i, name := range FixtureBotNames[:FixtureBots] {
		out.People = append(out.People, pluginapi.Person{ID: fmt.Sprintf("UFIXTUREBOT%d", i), Label: name, Kind: pluginapi.KindBot, Badge: "APP"})
	}
	for i := 0; i < FixtureChannels; i++ {
		c := pluginapi.Choice{ID: fmt.Sprintf("CFIXTURE%04d", i), Label: fmt.Sprintf("#channel-%04d", i), Keywords: fmt.Sprintf("channel-%04d", i)}
		if i < 40 {
			c.Group = "member"
		}
		out.Channels = append(out.Channels, c)
	}
	out.Emoji = []pluginapi.Emoji{
		{Name: "file_cabinet", Glyph: "🗄️", Group: "Objects", Keywords: []string{"file", "cabinet", "archive"}},
		{Name: "inbox_tray", Glyph: "📥", Group: "Objects", Keywords: []string{"inbox", "tray"}},
		{Name: "hourglass_flowing_sand", Glyph: "⏳", Group: "Objects", Keywords: []string{"hourglass", "wait"}},
		{Name: "eyes", Glyph: "👀", Group: "Smileys & People", Keywords: []string{"eyes", "look"}},
		{Name: "recycle", Glyph: "♻️", Group: "Symbols", Keywords: []string{"recycle", "recycling"}},
	}
	for i := 0; i < FixtureCustomEmoji; i++ {
		out.Emoji = append(out.Emoji, pluginapi.Emoji{Name: fmt.Sprintf("custom-%04d", i), Image: fmt.Sprintf("https://emoji.example/custom-%04d.png", i), Group: "Custom", Keywords: []string{fmt.Sprintf("custom-%04d", i)}})
	}
	for _, k := range pluginapi.FactKinds {
		out.FetchedAt[k] = FixtureTime
	}
	return out
}

// Waiting returns facts with a slow-down in effect: the platform asked us
// to wait two minutes, and capture was stretched to five.
func Waiting(facts pluginapi.WorkspaceFacts) pluginapi.WorkspaceFacts {
	facts.Rate = FixtureRate()
	return facts
}

// FixtureRate is a waiting pluginapi.RateState.
func FixtureRate() pluginapi.RateState {
	return pluginapi.RateState{Until: FixtureTime.Add(2 * time.Minute), Method: "conversations.history", CaptureEvery: 5 * time.Minute, CaptureWhy: "Checking 40 channels takes longer than the usual two minutes."}
}
