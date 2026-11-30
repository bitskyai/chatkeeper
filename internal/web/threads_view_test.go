package web

import (
	"bytes"
	"context"
	"flag"
	"image"
	"image/color"
	"image/png"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack"
	"github.com/bitskyai/chatkeeper/internal/storage"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// The plugin's Show has exactly the shape the viewer asks for.
var _ messageShower = slack.Hooks{}

var updateGolden = flag.Bool("update-threads-golden", false, "rewrite testdata/threads_*.golden.html")

// picture is a small, real PNG of one colour.
func picture(c color.RGBA, w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := 0; x < w; x++ {
		for y := 0; y < h; y++ {
			img.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}

// deployThread saves a thread that uses every part of the page: an app's post
// with formatting, replies by people with and without a saved picture,
// reactions, an edit, an image and another file, a missing file and a reply
// deleted from the platform.
func deployThread(t *testing.T) (*storage.Folder, pluginapi.Key) {
	t.Helper()
	store, e := storage.Open(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { store.Close() })
	k := pluginapi.Key{Channel: "CFIXTURE", RootTS: "1600791180.000100"}
	bot := storage.BytesBlob(picture(color.RGBA{0x2e, 0xb6, 0x7d, 0xff}, 72, 72))
	shot := storage.BytesBlob(picture(color.RGBA{0x36, 0xc5, 0xf0, 0xff}, 320, 180))
	pdf := storage.BytesBlob([]byte("%PDF-1.4 synthetic"))
	avatar := storage.BytesBlob(picture(color.RGBA{0xe0, 0x1e, 0x5a, 0xff}, 72, 72))
	users := map[string]pluginapi.Message{
		"UANA": {"id": "UANA", "profile": map[string]any{"display_name": "Ana"}},
		"UBEN": {"id": "UBEN", "profile": map[string]any{"real_name": "Ben Ortiz"}},
	}
	messages := []pluginapi.Message{
		{"ts": k.RootTS, "bot_id": "BDEPLOY", "subtype": "bot_message", "username": "Deploy Bot", "reply_count": 3, "text": "*Deploy checklist* for Friday: run `make release`, read <https://example.com/runbook|the runbook> and ping <@UANA> in <#CFIXTURE|general>\n&gt; Do not skip staging :rocket:\n```go test ./...```",
			"reactions": []any{map[string]any{"name": "file_cabinet", "users": []any{"UANA"}, "count": 1}, map[string]any{"name": "inbox_tray", "users": []any{"UBOT"}, "count": 1}}},
		{"ts": "1600791300.000200", "thread_ts": k.RootTS, "user": "UANA", "text": "Done on _staging_.", "edited": map[string]any{"user": "UANA", "ts": "1600791310.000000"},
			"files":     []any{map[string]any{"id": "FSHOT", "name": "staging.png", "mimetype": "image/png", "size": shot.Size}, map[string]any{"id": "FPLAN", "name": "checklist.pdf", "mimetype": "application/pdf", "size": pdf.Size}},
			"reactions": []any{map[string]any{"name": "white_check_mark", "users": []any{"UANA", "UBEN"}, "count": 2}}},
		{"ts": "1600791400.000300", "thread_ts": k.RootTS, "user": "UBEN", "text": "Shipped ~tomorrow~ today", "files": []any{map[string]any{"id": "FGONE", "name": "logs.txt", "mimetype": "text/plain", "size": 10}},
			"reactions": []any{map[string]any{"name": "tada", "users": []any{"UANA"}, "count": 1}}},
		{"ts": "1600791500.000400", "thread_ts": k.RootTS, "user": "UBEN", "text": "Removed later", "source_deleted_at": "2020-09-23T08:00:00Z"},
	}
	v := pluginapi.Snapshot{
		Manifest: pluginapi.ArchiveManifest{Schema: 2, TeamID: "TFIXTURE", Channel: k.Channel, RootTS: k.RootTS, Permalink: "https://fixture.slack.com/archives/CFIXTURE/p1600791180000100", MessageCount: len(messages),
			Files: []pluginapi.Attachment{
				{ID: "FPLAN", Path: "files/FPLAN.bin", Name: "checklist.pdf", Size: pdf.Size, SHA256: pdf.SHA256, URL: "https://files.slack.com/files-pri/TFIXTURE-FPLAN/checklist.pdf"},
				{ID: "FSHOT", Path: "files/FSHOT.bin", Name: "staging.png", Size: shot.Size, SHA256: shot.SHA256, URL: "https://files.slack.com/files-pri/TFIXTURE-FSHOT/staging.png"},
			},
			Gaps:    []pluginapi.Gap{{Kind: "file", ID: "FGONE", Message: "1600791400.000300", Reason: "download failed: HTTP 404"}},
			Avatars: []pluginapi.Avatar{{User: "BDEPLOY", Path: "avatars/" + bot.SHA256 + ".img", SHA256: bot.SHA256}, {User: "UANA", Path: "avatars/" + avatar.SHA256 + ".img", SHA256: avatar.SHA256}}},
		Messages: messages, Users: users,
		Blobs: map[string]pluginapi.Blob{"files/FPLAN.bin": pdf, "files/FSHOT.bin": shot, "avatars/" + bot.SHA256 + ".img": bot, "avatars/" + avatar.SHA256 + ".img": avatar},
	}
	if e = (slack.Hooks{}).Validate(context.Background(), v); e != nil {
		t.Fatal(e)
	}
	if _, e = store.Save(context.Background(), k, v); e != nil {
		t.Fatal(e)
	}
	// A second, older thread in another channel, saved before pictures were.
	other := pluginapi.Key{Channel: "CPRS", RootTS: "1600700000.000100"}
	if _, e = store.Save(context.Background(), other, pluginapi.Snapshot{Manifest: pluginapi.ArchiveManifest{Schema: 2, TeamID: "TFIXTURE", Channel: other.Channel, RootTS: other.RootTS, Permalink: "https://fixture.slack.com/archives/CPRS/p1600700000000100", MessageCount: 1, Files: []pluginapi.Attachment{}},
		Messages: []pluginapi.Message{{"ts": other.RootTS, "user": "UBEN", "text": "Lunch order: who wants what?", "reply_count": 0, "source_deleted_at": "2020-09-21T13:00:00Z"}}, Users: users}); e != nil {
		t.Fatal(e)
	}
	return store, k
}

func savedViewer(store *storage.Folder) *Viewer {
	return New(map[string]Source{"fixture": {Store: store, Content: slack.Hooks{}, Platform: "Slack", Triggers: []string{"file_cabinet"}}}, "")
}

func get(t *testing.T, v *Viewer, path string, x viewExtra) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	v.serve(w, httptest.NewRequest("GET", path, nil), v.sources, x)
	return w
}

var names = viewExtra{names: func(workspace, channel string) string {
	return map[string]string{"CFIXTURE": "general", "CPRS": "prs"}[channel]
}}

// timeText hides what depends on the moment a test runs.
var timeText = regexp.MustCompile(`<time datetime="[^"]*" title="[^"]*">[^<]*</time>`)

func golden(t *testing.T, name, got string) {
	t.Helper()
	got = timeText.ReplaceAllString(got, "<time>")
	// Platform names stay inside the plugin's folder, so the stored copy
	// names the platform with a placeholder.
	got = regexp.MustCompile(`(?i)slack`).ReplaceAllString(got, "PLATFORM")
	path := "testdata/threads_" + name + ".golden.html"
	if *updateGolden {
		if e := os.WriteFile(path, []byte(got), 0o644); e != nil {
			t.Fatal(e)
		}
	}
	want, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	if string(want) != got {
		t.Fatalf("%s differs from %s (run with -update-threads-golden to accept):\n%s", name, path, got)
	}
}

func TestSavedThreadLooksLikeTheChat(t *testing.T) {
	local := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = local })
	store, k := deployThread(t)
	v := savedViewer(store)
	base := "/view/fixture/" + k.Channel + "/" + k.RootTS
	w := get(t, v, base, names)
	page := w.Body.String()
	if w.Code != 200 {
		t.Fatal(w.Code, page)
	}
	for _, want := range []string{
		`<strong class="author">Deploy Bot</strong> <span class="app-badge">APP</span>`,
		`<strong>Deploy checklist</strong>`, `<code>make release</code>`,
		`<a href="https://example.com/runbook" rel="noreferrer noopener" target="_blank">the runbook</a>`,
		`<span class="mention">@Ana</span>`, `<span class="mention">#general</span>`,
		`<blockquote>Do not skip staging <span class="emoji-inline">🚀</span></blockquote>`, `<pre class="code">go test ./...</pre>`,
		`<em>staging</em>`, `<s>tomorrow</s>`, `<span class="edited">(edited)</span>`,
		`title="Ana and Ben Ortiz reacted with :white_check_mark:"`, `<span class="reaction trigger" title="Ana reacted with :file_cabinet: (saves the thread)">`,
		`<img class="avatar" src="` + base + `/avatars/`, `<span class="avatar initials`, `data-initials="BO"`,
		`<img src="` + base + `/images/FSHOT.bin" alt="staging.png"`, `href="` + base + `/files/FPLAN.bin" download>📎 checklist.pdf`,
		`📎 logs.txt <span class="muted">could not be saved</span>`, "1 file could not be saved.",
		"3 replies", "‹ #general", " · Deleted from Slack <time", "Not saved",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("thread page lacks %s", want)
		}
	}
	if strings.Count(page, " · Deleted from Slack <time") != 1 {
		t.Error("only the deleted reply is marked")
	}
	// Nothing on the page is loaded from anywhere but this server.
	if regexp.MustCompile(`src="(https?:)?//`).MatchString(page) || !strings.Contains(w.Header().Get("Content-Security-Policy"), "img-src 'self'") || strings.Contains(w.Header().Get("Content-Security-Policy"), "img-src *") {
		t.Fatal("a picture may load from elsewhere")
	}
	visible, _, _ := strings.Cut(page, `<details class="technical">`)
	for _, id := range []string{"CFIXTURE<", "UANA", "BDEPLOY", "1600791180.000100<"} {
		if strings.Contains(visible, id) {
			t.Errorf("id %s shown outside Technical details", id)
		}
	}
	golden(t, "thread", page)

	// Pictures are served from the saved copy, inline only when they are images.
	for _, tc := range []struct{ path, kind, disposition string }{
		{base + "/images/FSHOT.bin", "image/png", "inline"},
		{base + "/files/FSHOT.bin", "application/octet-stream", "attachment"},
		{base + "/files/FPLAN.bin", "application/octet-stream", "attachment"},
	} {
		w := get(t, v, tc.path, names)
		if w.Code != 200 || w.Header().Get("Content-Type") != tc.kind || w.Header().Get("Content-Disposition") != tc.disposition {
			t.Errorf("%s: %d %s %s", tc.path, w.Code, w.Header().Get("Content-Type"), w.Header().Get("Content-Disposition"))
		}
	}
	avatar := regexp.MustCompile(`src="(` + regexp.QuoteMeta(base) + `/avatars/[0-9a-f]{64}\.img)"`).FindStringSubmatch(page)
	if avatar == nil {
		t.Fatal("no avatar link")
	}
	if w := get(t, v, avatar[1], names); w.Code != 200 || w.Header().Get("Content-Type") != "image/png" {
		t.Errorf("avatar: %d %s", w.Code, w.Header().Get("Content-Type"))
	}
	for _, path := range []string{base + "/images/FPLAN.bin", base + "/avatars/" + strings.Repeat("0", 64) + ".img", base + "/images/../manifest.json"} {
		if w := get(t, v, path, names); w.Code != 404 {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}

func TestSavedThreadsListLikeAChannel(t *testing.T) {
	local := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = local })
	store, k := deployThread(t)
	v := savedViewer(store)
	w := get(t, v, "/view/fixture/", names)
	page := w.Body.String()
	for _, want := range []string{
		`<span class="ch-name">All channels</span> <span class="ch-count">2</span>`, `<span class="ch-name">#general</span> <span class="ch-count">1</span>`, `<span class="ch-name">#prs</span> <span class="ch-count">1</span>`,
		"Tuesday, September 22nd, 2020", "Monday, September 21st, 2020", "💬 3 replies", "Deleted from Slack ✓", "Still in Slack",
		`href="/view/fixture/CFIXTURE/1600791180.000100"`, `<span class="avatar initials`, `<strong>Deploy checklist</strong>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("list lacks %s", want)
		}
	}
	deploy, lunch := strings.Index(page, "Deploy checklist"), strings.Index(page, "Lunch order")
	if deploy > lunch || !strings.Contains(page[deploy:lunch], "Still in Slack") || !strings.Contains(page[lunch:], "Deleted from Slack ✓") {
		t.Error("newest thread first, each with its own status")
	}
	golden(t, "list", page)
	// One channel.
	page = get(t, v, "/view/fixture/?channel=CPRS", names).Body.String()
	if strings.Contains(page, "Deploy checklist") || !strings.Contains(page, "Lunch order") || !strings.Contains(page, `<h2>#prs</h2>`) || !strings.Contains(page, `name="channel" value="CPRS"`) {
		t.Error("channel filter", page)
	}
	// Search marks the matching line and lists only matching threads.
	page = get(t, v, "/view/fixture/?q=STAGING", names).Body.String()
	if !strings.Contains(page, "<mark>staging</mark>") || strings.Contains(page, "Lunch order") || !strings.Contains(page, "1 match") {
		t.Error("search", page)
	}
	page = get(t, v, "/view/fixture/?q=nowhere+found", names).Body.String()
	if !strings.Contains(page, "No saved threads match “nowhere found”.") {
		t.Error("no match", page)
	}
	page = get(t, v, "/view/fixture/?q=%3Cscript%3E", names).Body.String()
	if strings.Contains(page, "<script>") {
		t.Fatal("query not escaped")
	}
	// Long lists come a page at a time.
	page = get(t, v, "/view/fixture/?limit=1", names).Body.String()
	if !strings.Contains(page, "Deploy checklist") || strings.Contains(page, "Lunch order") || !strings.Contains(page, `<a href="/view/fixture/?limit=1&amp;page=2">Next page</a>`) {
		t.Error("first page", page)
	}
	page = get(t, v, "/view/fixture/?limit=1&page=2", names).Body.String()
	if strings.Contains(page, "Deploy checklist") || !strings.Contains(page, "Lunch order") || !strings.Contains(page, "Previous page") || strings.Contains(page, "Next page") {
		t.Error("second page", page)
	}
	_ = k
}

func TestHighlightEscapes(t *testing.T) {
	if got := string(highlight(`a <b> & B`, []string{"b"})); got != `a &lt;<mark>b</mark>&gt; &amp; <mark>B</mark>` {
		t.Fatal(got)
	}
}

func TestHighlightUnicode(t *testing.T) {
	for _, tc := range []struct{ line, word, want string }{
		{"Ⱥ abc", "abc", "Ⱥ <mark>abc</mark>"},
		{"İ ABC", "abc", "İ <mark>ABC</mark>"},
		{"Ⱥ Ⱥ", "ⱥ", "<mark>Ⱥ</mark> <mark>Ⱥ</mark>"},
		{"ß emoji 😀 ABC", "abc", "ß emoji 😀 <mark>ABC</mark>"},
		{"😀 & ß", "😀", "<mark>😀</mark> &amp; ß"},
	} {
		t.Run(tc.line+tc.word, func(t *testing.T) {
			if got := string(highlight(tc.line, []string{tc.word})); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
