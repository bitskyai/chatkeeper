package web

import (
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/core"
)

// waitCheck waits for the background Check now of ws and returns its report.
func waitCheck(t *testing.T, a *App, ws string) *core.CheckReport {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		a.reportMu.Lock()
		c := a.checks[ws]
		var report *core.CheckReport
		done := c != nil && !c.running
		if done {
			report = c.report
		}
		a.reportMu.Unlock()
		if done {
			return report
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("check now did not finish")
	return nil
}

func TestAgo(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		d    time.Duration
		want string
	}{{10 * time.Second, "just now"}, {time.Minute, "1 min ago"}, {2 * time.Minute, "2 min ago"}, {59 * time.Minute, "59 min ago"}, {time.Hour, "1 hour ago"}, {3 * time.Hour, "3 hours ago"}, {30 * time.Hour, "yesterday"}, {5 * 24 * time.Hour, "5 days ago"}} {
		if got := ago(now.Add(-tc.d), now); got != tc.want {
			t.Errorf("%v: %q, want %q", tc.d, got, tc.want)
		}
	}
	if w := at(time.Time{}, now); !w.IsZero() {
		t.Fatal("zero time rendered", w)
	}
}

func TestPollSummaryAndEvery(t *testing.T) {
	if got := core.PollSummary(1, 3, 0, 0, 3); got != "Checked 1 channel · 3 threads scanned · 0 new reactions · 0 archived · 3 unchanged" {
		t.Fatal(got)
	}
	if got := core.PollSummary(2, 1, 1, 1, 0); got != "Checked 2 channels · 1 thread scanned · 1 new reaction · 1 archived" {
		t.Fatal(got)
	}
	for d, want := range map[time.Duration]string{2 * time.Minute: "2 minutes", time.Minute: "1 minute", 30 * time.Second: "30 seconds", time.Hour: "1 hour"} {
		if got := core.Every(d); got != want {
			t.Errorf("%v: %q", d, got)
		}
	}
}

func TestChipNeverShowsBareState(t *testing.T) {
	now := time.Now()
	if c := chip("Save", false, nil, now); c.Status != statusSkipped || c.Reason == "" {
		t.Fatal(c)
	}
	if c := chip("Delete", true, &stepState{Status: statusScheduled, Due: now.Add(time.Minute).Unix()}, now); c.Status != statusWaiting || c.Reason == "" {
		t.Fatal(c)
	}
	if c := chip("Notify", true, &stepState{Status: statusFailed, Error: "not_in_channel"}, now); c.Status != statusFailed || c.Reason != "not_in_channel" {
		t.Fatal(c)
	}
}

// Unknown channels and members never show their raw ids as text; the id is
// only a tooltip.
func TestUnknownNamesUseFriendlyFallback(t *testing.T) {
	if got := channelLabel(nil, "CFIXTURE"); got != "a channel" {
		t.Fatal("channel fallback", got)
	}
	for _, label := range []string{"", "(@)", "UFIXTURE"} {
		if got := personLabel(label, "UFIXTURE"); got != "a member" {
			t.Fatalf("member fallback for %q: %q", label, got)
		}
	}
	if got := personLabel("Fixture Person (@)", "UFIXTURE"); got != "Fixture Person" {
		t.Fatal(got)
	}
	a := &App{}
	report := &core.CheckReport{
		Started: time.Unix(1800000000, 0), Finished: time.Unix(1800000001, 0),
		Channels: []core.ChannelCheck{{ID: "CFIXTURE", Roots: []core.RootCheck{{RootTS: "zz", Result: "not archived"}}}},
		Findings: []core.Finding{{Kind: "problem", Text: "Something in a channel", Channel: "CFIXTURE"}},
	}
	v := a.newCheckView(t.Context(), nil, report, false, time.Time{})
	if len(v.Channels) != 1 || v.Channels[0].Label != "a channel" || v.Channels[0].Title != "Channel id CFIXTURE" {
		t.Fatalf("channel view %+v", v.Channels)
	}
	if r := v.Channels[0].Roots[0]; r.Label != "a thread" || r.Title == "" {
		t.Fatalf("root view %+v", r)
	}
	if len(v.Findings) != 1 || v.Findings[0].Tip != "Channel id CFIXTURE" {
		t.Fatalf("finding tooltip %+v", v.Findings)
	}
}
