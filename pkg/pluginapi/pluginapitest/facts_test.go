package pluginapitest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// The fakes satisfy the frozen interfaces.
var (
	_ pluginapi.FactReader = (*FakeFacts)(nil)
	_ pluginapi.FactStore  = (*MemFacts)(nil)
)

// Snapshot contract: what a page reads is what was set, and the log shows
// whether it only read or also asked for a refresh.
func TestFakeFactsAnswersAndLogsCalls(t *testing.T) {
	fake := NewFakeFacts(Fixture(pluginapi.PlanFree))
	fake.Set("other", Waiting(Fixture(pluginapi.PlanPaid)))
	ws := pluginapi.Workspace{ID: "team"}
	got := fake.Facts(context.Background(), ws, pluginapi.Env{})
	bots := 0
	for _, p := range got.People {
		if p.Kind == pluginapi.KindBot {
			bots++
		}
	}
	custom := 0
	for _, e := range got.Emoji {
		if e.Image != "" {
			custom++
		}
	}
	if len(got.People) != FixturePeople || bots != FixtureBots || len(got.Channels) != FixtureChannels || custom != FixtureCustomEmoji || got.Plan.State != pluginapi.PlanFree {
		t.Fatalf("people %d bots %d channels %d custom emoji %d plan %q", len(got.People), bots, len(got.Channels), custom, got.Plan.State)
	}
	if !got.Rate.Until.IsZero() {
		t.Fatal("the plain fixture is not waiting")
	}
	other := fake.Facts(context.Background(), pluginapi.Workspace{ID: "other"}, pluginapi.Env{})
	if other.Plan.State != pluginapi.PlanPaid || other.Rate.Until.IsZero() || other.Rate.CaptureEvery != 5*time.Minute || other.Rate.CaptureWhy == "" {
		t.Fatalf("%+v %+v", other.Plan, other.Rate)
	}
	if Fixture("").Plan.State != pluginapi.PlanUnknown {
		t.Fatal("no plan given means unknown")
	}
	if fake.Count("Refresh") != 0 || fake.Count("Facts") != 2 {
		t.Fatalf("%+v", fake.Calls())
	}
	fake.RefreshError = errors.New("refused")
	if e := fake.Refresh(context.Background(), ws, pluginapi.Env{}, pluginapi.FactPeople); e == nil {
		t.Fatal("want the set error")
	}
	calls := fake.Calls()
	if last := calls[len(calls)-1]; last != (Call{Method: "Refresh", Workspace: "team", Kind: pluginapi.FactPeople}) {
		t.Fatalf("%+v", last)
	}
	fake.Reset()
	if len(fake.Calls()) != 0 {
		t.Fatal("Reset keeps calls")
	}
}

// Store contract: one record per (workspace, kind); Forget drops a workspace.
func TestMemFactsKeepsOneRecordPerWorkspaceAndKind(t *testing.T) {
	var store MemFacts
	if _, ok := store.Get("team", pluginapi.FactPeople); ok {
		t.Fatal("empty store answered")
	}
	if store.Put(pluginapi.FactRecord{Kind: pluginapi.FactPeople}) == nil {
		t.Fatal("a record without a workspace was stored")
	}
	data := []byte(`{"members":[]}`)
	for _, r := range []pluginapi.FactRecord{
		{Workspace: "team", Kind: pluginapi.FactPeople, Version: 1, Data: data, FetchedAt: FixtureTime},
		{Workspace: "team", Kind: pluginapi.FactPeople, Version: 2, Data: data, FetchedAt: FixtureTime, Problem: "Slack did not answer."},
		{Workspace: "team", Kind: pluginapi.FactEmoji, Version: 1},
		{Workspace: "other", Kind: pluginapi.FactPeople, Version: 1},
	} {
		if e := store.Put(r); e != nil {
			t.Fatal(e)
		}
	}
	data[0] = 'x' // the store keeps its own copy
	got, ok := store.Get("team", pluginapi.FactPeople)
	if !ok || got.Version != 2 || got.Problem == "" || string(got.Data) != `{"members":[]}` || !got.FetchedAt.Equal(FixtureTime) || store.Len() != 3 {
		t.Fatalf("%+v %d", got, store.Len())
	}
	if e := store.Forget("team"); e != nil {
		t.Fatal(e)
	}
	if _, ok := store.Get("team", pluginapi.FactEmoji); ok || store.Len() != 1 {
		t.Fatal("Forget left records of the workspace")
	}
	if _, ok := store.Get("other", pluginapi.FactPeople); !ok {
		t.Fatal("Forget dropped another workspace")
	}
}
