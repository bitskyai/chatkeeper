package core

import (
	"testing"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// A live event that names an added reaction is reported to the host before
// the thread is read; the queued hint carries no reaction, so it coalesces
// with any other hint for the thread. Events without one report nothing.
func TestEnqueueReportsMarkedThread(t *testing.T) {
	r := makeRuntime(t, &fixtureSession{mode: "poll"}, fixtureHooks{})
	type mark struct {
		k        pluginapi.Key
		reaction string
	}
	var got []mark
	r.OnMarked = func(k pluginapi.Key, reaction string) { got = append(got, mark{k, reaction}) }
	k := pluginapi.Key{Channel: "CFIXTURE", RootTS: "100.000001"}
	for _, e := range []pluginapi.Event{
		{Channel: k.Channel, RootTS: k.RootTS, Kind: "reaction", Reaction: "file_cabinet"},
		{Channel: k.Channel, RootTS: k.RootTS, Kind: "reaction"},
		{Channel: k.Channel, RootTS: k.RootTS, Kind: "message"},
	} {
		if !r.enqueue(e) {
			t.Fatal("event refused", e)
		}
	}
	if len(got) != 1 || got[0] != (mark{k, "file_cabinet"}) {
		t.Fatal("marks reported:", got)
	}
	if r.Queue.Len() != 1 {
		t.Fatal("hints for one thread did not coalesce:", r.Queue.Len())
	}
	if e, ok := r.Queue.PopThread(); !ok || e.Reaction != "" || e.Kind != "reaction" {
		t.Fatal("queued hint:", e, ok)
	}
}
