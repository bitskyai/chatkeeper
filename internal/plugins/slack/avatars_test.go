package slack

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

var syntheticPNG = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR synthetic")

// pictureServer answers picture requests without the network and records them.
type pictureServer struct {
	mu   sync.Mutex
	seen []string
}

func (p *pictureServer) RoundTrip(r *http.Request) (*http.Response, error) {
	p.mu.Lock()
	p.seen = append(p.seen, r.URL.String())
	p.mu.Unlock()
	if r.Header.Get("Authorization") != "" {
		panic("a token was sent with a picture request")
	}
	res := &http.Response{StatusCode: 200, Header: http.Header{}, Request: r}
	switch r.URL.Path {
	case "/ana_72.png", "/bot_72.png":
		res.Body = io.NopCloser(bytes.NewReader(append(append([]byte{}, syntheticPNG...), r.URL.Path...)))
	case "/page_72.png":
		res.Body = io.NopCloser(strings.NewReader("<!doctype html><html>sign in</html>"))
	case "/huge_72.png":
		res.Body = io.NopCloser(bytes.NewReader(append(append([]byte{}, syntheticPNG...), make([]byte, maxAvatar)...)))
	case "/moved_72.png":
		res.StatusCode = 302
		res.Header.Set("Location", "https://elsewhere.example/ana_72.png")
		res.Body = io.NopCloser(strings.NewReader(""))
	default:
		res.StatusCode = 404
		res.Body = io.NopCloser(strings.NewReader(""))
	}
	return res, nil
}

func TestSaveAvatarsKeepsOnlySafePictures(t *testing.T) {
	avatarCache.Lock()
	avatarCache.m = map[string][]byte{}
	avatarCache.Unlock()
	server := &pictureServer{}
	s := &Session{client: NewClient("xoxb-synthetic", &http.Client{Transport: server})}
	user := func(id, picture string) pluginapi.Message {
		return pluginapi.Message{"id": id, "profile": map[string]any{"display_name": id, "image_72": picture}}
	}
	v := pluginapi.Snapshot{
		Manifest: pluginapi.ArchiveManifest{Schema: 1, TeamID: "TFIXTURE", Channel: "CFIXTURE", RootTS: "100.000001", Permalink: "https://fixture.slack.com/archives/CFIXTURE/p100000001", MessageCount: 6, Files: []pluginapi.Attachment{}},
		Messages: []pluginapi.Message{
			{"ts": "100.000001", "user": "UANA", "text": "root", "reply_count": 5},
			{"ts": "101.000001", "thread_ts": "100.000001", "bot_id": "BHOOK", "subtype": "bot_message", "text": "hook", "icons": map[string]any{"image_72": "https://avatars.slack-edge.com/bot_72.png"}},
			{"ts": "102.000001", "thread_ts": "100.000001", "user": "UPAGE", "text": "page"},
			{"ts": "103.000001", "thread_ts": "100.000001", "user": "UHUGE", "text": "huge"},
			{"ts": "104.000001", "thread_ts": "100.000001", "user": "UEVIL", "text": "evil"},
			{"ts": "105.000001", "thread_ts": "100.000001", "user": "UMOVE", "text": "moved"},
		},
		Users: map[string]pluginapi.Message{
			"UANA": user("UANA", "https://avatars.slack-edge.com/ana_72.png"), "UPAGE": user("UPAGE", "https://avatars.slack-edge.com/page_72.png"),
			"UHUGE": user("UHUGE", "https://avatars.slack-edge.com/huge_72.png"), "UEVIL": user("UEVIL", "https://evil.example/ana_72.png"),
			"UMOVE": user("UMOVE", "https://avatars.slack-edge.com/moved_72.png"),
		},
		Blobs: map[string]pluginapi.Blob{},
	}
	saveAvatars(context.Background(), s, &v)
	got := map[string]bool{}
	for _, a := range v.Manifest.Avatars {
		got[a.User] = true
	}
	if len(got) != 2 || !got["UANA"] || !got["BHOOK"] || len(v.Blobs) != 2 {
		t.Fatalf("saved %v", v.Manifest.Avatars)
	}
	if e := (Hooks{}).Validate(context.Background(), v); e != nil {
		t.Fatal(e)
	}
	for _, u := range server.seen {
		if strings.Contains(u, "evil.example") || strings.Contains(u, "elsewhere.example") {
			t.Fatalf("fetched %s", u)
		}
	}
	// The same pictures are not fetched again for the next thread.
	before := len(server.seen)
	again := v
	again.Manifest.Avatars, again.Blobs = nil, map[string]pluginapi.Blob{}
	saveAvatars(context.Background(), s, &again)
	if len(again.Manifest.Avatars) != 2 {
		t.Fatal(again.Manifest.Avatars)
	}
	for _, u := range server.seen[before:] {
		if strings.HasSuffix(u, "/ana_72.png") || strings.HasSuffix(u, "/bot_72.png") {
			t.Fatalf("fetched %s twice", u)
		}
	}
	// A picture that does not match its blob is refused.
	broken := v
	broken.Manifest.Avatars = []pluginapi.Avatar{{User: "UANA", Path: v.Manifest.Avatars[0].Path, SHA256: strings.Repeat("0", 64)}}
	if (Hooks{}).Validate(context.Background(), broken) == nil {
		t.Fatal("mismatched picture accepted")
	}
}
