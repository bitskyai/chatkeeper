//go:build !noslack

package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
)

func TestIndependentObservationFailsClosed(t *testing.T) {
	f := slacktest.New(t)
	h := &harness{ctx: context.Background(), client: f.Client(), channel: "CFIXTURE", independent: "xoxp-observer-synthetic"}
	f.Overrides["conversations.replies"] = func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer xoxp-observer-synthetic" {
			t.Error("wrong observer credential")
		}
		_, _ = w.Write([]byte(`{"ok":false,"error":"missing_scope"}`))
	}
	if h.present([]message{{TS: "100.000001"}}, false) == nil {
		t.Fatal("API refusal cannot prove deletion")
	}
	f.Overrides["conversations.replies"] = func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":false,"error":"thread_not_found"}`))
	}
	f.Overrides["conversations.history"] = func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true,"messages":[{"ts":"100.000001"}]}`))
	}
	if h.present([]message{{TS: "100.000001"}}, false) == nil {
		t.Fatal("history still contains root")
	}
}
func TestIndependentPagination(t *testing.T) {
	calls := 0
	f := slacktest.New(t)
	h := &harness{ctx: context.Background(), client: f.Client(), independent: "xoxp-observer-synthetic"}
	f.Overrides["conversations.history"] = func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Query().Get("cursor") == "" {
			_, _ = w.Write([]byte(`{"ok":true,"messages":[],"response_metadata":{"next_cursor":"next"}}`))
		} else {
			_, _ = w.Write([]byte(`{"ok":true,"messages":[{"ts":"100.000001"}]}`))
		}
	}
	ms, e := h.messages("conversations.history", "")
	if e != nil || len(ms) != 1 || calls != 2 {
		t.Fatal("did not read all evidence pages")
	}
}
func TestMutableFixtureUsesSeparateObserver(t *testing.T) {
	h := &harness{ctx: context.Background(), fake: slacktest.New(t), bot: "xoxb-synthetic", user: "xoxp-owner-synthetic", second: "xoxp-second-synthetic", independent: "xoxp-observer-synthetic", channel: "CFIXTURE"}
	h.client = h.fake.Client()
	h.configureFake()
	ref, e := h.thread()
	if e != nil {
		t.Fatal(e)
	}
	if e = h.present(ref, true); e != nil {
		t.Fatal(e)
	}
	for _, m := range ref {
		if _, e = h.api(h.user, "chat.delete", map[string]string{"channel": h.channel, "ts": m.TS}); e != nil {
			t.Fatal(e)
		}
	}
	if e = h.present(ref, false); e != nil {
		t.Fatal(e)
	}
}
func TestReportNeverContainsToken(t *testing.T) {
	d := t.TempDir()
	r := report{Mode: "fake", Results: []result{{Detail: "xoxb-synthetic-secret"}}}
	if e := r.write(d); e != nil {
		t.Fatal(e)
	}
	// Artifacts are checked by the report writer, not only stdout.
	for _, name := range []string{"report.md", "report.json"} {
		b, e := os.ReadFile(filepath.Join(d, name))
		if e != nil || strings.Contains(string(b), "xoxb-synthetic-secret") {
			t.Fatal("artifact leaked token")
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestProxyPreservesUpstreamHost(t *testing.T) {
	h := &harness{client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Host != "slack.com" || r.URL.Host != "slack.com" {
			t.Errorf("wrong upstream host")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"ok":true}`))}, nil
	})}}
	req := httptest.NewRequest("GET", "http://127.0.0.1:12345/api/auth.test", nil)
	req.Header.Set("X-CK-Upstream-Host", "slack.com")
	w := httptest.NewRecorder()
	h.proxyHandler(w, req)
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
}
func TestFakeMemberRemainsNonAdminWhenInstallerChanges(t *testing.T) {
	h := &harness{ctx: context.Background(), fake: slacktest.New(t), bot: "xoxb-synthetic", user: "xoxp-owner-synthetic", second: "xoxp-second-synthetic", independent: "xoxp-observer-synthetic"}
	h.client = h.fake.Client()
	h.configureFake()
	h.user, h.second = h.second, h.user
	r, e := h.api(h.user, "auth.test", nil)
	if e != nil {
		t.Fatal(e)
	}
	if r.UserID != "UMEMBER" {
		t.Fatal("member became installer admin")
	}
	info, e := h.api(h.bot, "users.info", map[string]string{"user": r.UserID})
	if e != nil {
		t.Fatal(e)
	}
	if strings.Contains(string(info.User), `"is_admin":true`) {
		t.Fatal("member granted admin")
	}
}
func TestDeleteWindowEvidence(t *testing.T) {
	h := &harness{deleteAt: map[string]time.Time{"one": time.Unix(100, 0)}}
	if h.deletedAfter([]message{{TS: "one"}}, time.Unix(101, 0)) == nil {
		t.Fatal("early deletion accepted")
	}
	if h.deletedAfter([]message{{TS: "missing"}}, time.Unix(101, 0)) == nil {
		t.Fatal("unobserved deletion accepted")
	}
	if e := h.deletedAfter([]message{{TS: "one"}}, time.Unix(100, 0)); e != nil {
		t.Fatal(e)
	}
}

func TestProxyRecordsFormDeletes(t *testing.T) {
	h := &harness{client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"ok":true}`))}, nil
	})}}
	req := httptest.NewRequest("POST", "http://127.0.0.1:12345/api/chat.delete", strings.NewReader("channel=CFIXTURE&ts=100.000001"))
	req.Header.Set("X-CK-Upstream-Host", "slack.com")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	h.proxyHandler(httptest.NewRecorder(), req)
	if h.deleteCalls["100.000001"] != 1 {
		t.Fatal("form-encoded delete was not attributed to its timestamp")
	}
}
