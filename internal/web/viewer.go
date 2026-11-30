// Package web renders read-only pages from verified archives. Archived text never
// becomes trusted HTML and attachments are always downloads of octet streams;
// only pictures checked to be PNG, JPEG, GIF or WebP are shown inline.
package web

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/internal/export"
	"github.com/bitskyai/chatkeeper/internal/storage"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

type Source struct {
	Store   storage.Store
	Content pluginapi.ContentHooks
	// Triggers names the workspace's archive reactions so the viewer can mark them.
	Triggers []string
	// Platform names the chat platform in the saved copy's words.
	Platform string
	path     string
}
type Viewer struct {
	sources  map[string]Source
	token    [32]byte
	auth     bool
	mu       sync.Mutex
	mentions map[string]mentionCache
}

func New(sources map[string]Source, token string) *Viewer {
	copy := map[string]Source{}
	for k, v := range sources {
		copy[k] = v
	}
	return &Viewer{sources: copy, token: sha256.Sum256([]byte(token)), auth: token != "", mentions: map[string]mentionCache{}}
}

type row struct{ URL, Label string }

// The plugin describes each message with these shapes (an optional Show
// method on its content hooks). They are aliases of unnamed structs, so a
// plugin declares the same shapes without importing this package; a plugin
// without Show is shown from Text, Author and Reactions.
type (
	textSpan = struct {
		Kind, Text, URL             string
		Bold, Italic, Strike, Quote bool
	}
	shownFile = struct {
		ID, Name string
		Image    bool
		Size     int64
	}
	shownReaction = struct {
		Name, Glyph string
		Match, Who  []string
		Count       int
	}
	shownMessage = struct {
		Author, Person string
		App, Edited    bool
		Spans          []textSpan
		Files          []shownFile
		Reactions      []shownReaction
	}
	messageShower interface {
		Show(context.Context, pluginapi.Message, map[string]pluginapi.Message) (shownMessage, error)
	}
)

// avatarView is a saved picture or, without one, coloured initials.
type avatarView struct {
	URL, Initials string
	Color         int
}
type fileView struct{ Name, URL, Image, Size string }
type reactionView struct {
	Name, Glyph, Who string
	Count            int
	Trigger          bool
}
type message struct {
	TS, Author, SourceDeletedAt, Platform string
	App, Edited                           bool
	Avatar                                avatarView
	// Text is the message, formatted; every piece of it escaped.
	Text template.HTML
	// Plain is the message as words, for titles and search.
	Plain string
	// Time is the clock time; When and Deleted are the post and delete times
	// in words, with the exact times as tooltips.
	Time          string
	When, Deleted when
	Reactions     []reactionView
	Files         []fileView
	// Missing counts files the save could not keep.
	Missing int
}
type threadPage struct {
	Platform, Workspace, Channel string
	// Deleted: the thread was deleted from the platform; this copy stays.
	Deleted bool
	// Removed counts messages deleted from the platform while the thread
	// stays there.
	Removed                               int
	RemovedLabel                          string
	Title, Back, Permalink, CleanupStatus string
	Saved                                 when
	SavedOn                               string
	Root                                  message
	Replies                               []message
	// Files are stored files no message names (older saves).
	Files []row
	// Gaps lists referenced items the capture could not store.
	Gaps                []string
	Export, Text, Raw   string
	Technical           []row
	ReplyLabel, Replied string
}
type listPage struct {
	Platform, Workspace, Channel, ChannelID, Query, Action, Heading string
	Workspaces                                                      []savedTab
	Channels                                                        []savedTab
	Days                                                            []savedDay
	Count                                                           int
	Empty, Next, Previous                                           string
}
type savedTab struct {
	Label, URL string
	Count      int
	Current    bool
}
type savedDay struct {
	Label   string
	Threads []threadRow
}
type threadRow struct {
	URL, Replies, Status, Channel string
	Gone                          bool
	Root                          message
	Match                         template.HTML
}

// viewExtra is what the signed-in app adds to a page: channel names.
type viewExtra struct {
	names func(workspace, channel string) string
}

func (v *Viewer) ServeHTTP(w http.ResponseWriter, r *http.Request) { v.serveHTTP(w, r, v.sources) }
func (v *Viewer) serveHTTP(w http.ResponseWriter, r *http.Request, sources map[string]Source) {
	v.serve(w, r, sources, viewExtra{})
}

func (v *Viewer) serve(w http.ResponseWriter, r *http.Request, sources map[string]Source, x viewExtra) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if r.URL.Path == "/healthz" && (r.Method == "GET" || r.Method == "HEAD") {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "ok\n")
		return
	}
	// Pictures come only from this server (the saved copy); nothing is
	// loaded from the platform, and no script runs.
	w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src 'self'; script-src 'none'; style-src 'self' 'unsafe-inline'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'; sandbox allow-downloads allow-forms allow-same-origin")
	if v.auth {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		sum := sha256.Sum256([]byte(token))
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") || subtle.ConstantTimeCompare(sum[:], v.token[:]) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="viewer"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
	}
	if r.Method != "GET" && r.Method != "HEAD" {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ids := make([]string, 0, len(sources))
	for id := range sources {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	if r.URL.Path == "/" || r.URL.Path == "/view/" || r.URL.Path == "/threads" {
		id := r.URL.Query().Get("workspace")
		if _, ok := sources[id]; !ok {
			id = ""
			if len(ids) > 0 {
				id = ids[0]
			}
		}
		v.list(w, r, sources, ids, id, x)
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) < 2 || parts[0] != "view" {
		http.NotFound(w, r)
		return
	}
	source, ok := sources[parts[1]]
	if !ok {
		http.NotFound(w, r)
		return
	}
	if len(parts) == 2 {
		v.list(w, r, sources, ids, parts[1], x)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if len(parts) < 4 || len(parts) > 6 {
		http.NotFound(w, r)
		return
	}
	k := pluginapi.Key{Channel: parts[2], RootTS: parts[3]}
	snapshot, e := source.Store.Read(ctx, k)
	if e != nil {
		http.Error(w, "archive integrity failure", http.StatusServiceUnavailable)
		return
	}
	if snapshot == nil {
		http.NotFound(w, r)
		return
	}
	if e = core.Guard(ctx, 10*time.Second, func(c context.Context) error { return source.Content.Validate(c, *snapshot) }); e != nil {
		http.Error(w, "archive content failure", http.StatusServiceUnavailable)
		return
	}
	if len(parts) == 5 {
		v.serveExport(ctx, w, r, parts[1], source, snapshot, parts[4])
		return
	}
	if len(parts) == 6 {
		v.serveBlob(w, r, snapshot, parts[4], parts[5])
		return
	}
	// Newest archived metadata supplies missing mentions; this thread's own users win.
	users := v.mentionUsers(ctx, parts[1], source)
	for id, u := range snapshot.Users {
		users[id] = u
	}
	platform := firstNonEmpty(source.Platform, "the chat")
	base := "/view/" + url.PathEscape(parts[1]) + "/" + url.PathEscape(k.Channel) + "/" + url.PathEscape(k.RootTS)
	page := threadPage{Back: "/view/" + url.PathEscape(parts[1]) + "/?channel=" + url.QueryEscape(k.Channel), Permalink: snapshot.Manifest.Permalink, CleanupStatus: snapshot.CleanupStatus, Platform: platform, Workspace: parts[1], Channel: channelLabel2(x, parts[1], k.Channel), Export: base + "/export.md", Text: base + "/export.txt", Raw: base + "/export.json"}
	if m, ok := source.Store.(interface {
		Modified(pluginapi.Key) (time.Time, error)
	}); ok {
		if t, e := m.Modified(k); e == nil {
			page.Saved, page.SavedOn = at(t, time.Now()), t.Local().Format("Jan 2 at 3:04 PM")
		}
	}
	messages, e := v.messages(ctx, source, snapshot, users, base, x, parts[1])
	if e != nil {
		http.Error(w, "archive content failure", http.StatusServiceUnavailable)
		return
	}
	page.Deleted = gone(snapshot)
	for i, msg := range messages {
		if !msg.Deleted.IsZero() && !page.Deleted {
			page.Removed++
		}
		if i == 0 {
			page.Root = msg
			page.Title = shortTitle(export.Title(msg.Plain), 80)
			continue
		}
		page.Replies = append(page.Replies, msg)
	}
	page.ReplyLabel = core.Plural(len(page.Replies), "reply", "replies")
	if page.Removed > 0 {
		page.RemovedLabel = core.Plural(page.Removed, "message", "messages")
	}
	shownFiles := map[string]bool{}
	for _, msg := range messages {
		for _, f := range msg.Files {
			shownFiles[f.URL] = true
		}
	}
	for _, f := range snapshot.Manifest.Files {
		u := base + "/" + f.Path
		if !shownFiles[u] {
			page.Files = append(page.Files, row{URL: u, Label: f.Name})
		}
	}
	for _, g := range snapshot.Manifest.Gaps {
		// Ids stay out of the copy; the kind and reason say what is missing.
		page.Gaps = append(page.Gaps, g.Kind+": "+g.Reason)
	}
	m := snapshot.Manifest
	page.Technical = []row{{"Channel id", m.Channel}, {"Thread id", m.RootTS}, {"Team id", m.TeamID}, {"Messages", strconv.Itoa(m.MessageCount)}}
	for _, f := range m.Files {
		page.Technical = append(page.Technical, row{"File " + f.ID, f.SHA256})
	}
	v.render(w, "thread", page)
}

// messages describes every message of a saved thread for display.
func (v *Viewer) messages(ctx context.Context, source Source, snapshot *pluginapi.Snapshot, users map[string]pluginapi.Message, base string, x viewExtra, workspace string) ([]message, error) {
	avatars := map[string]string{}
	for _, a := range snapshot.Manifest.Avatars {
		if _, ok := snapshot.Blobs[a.Path]; ok {
			avatars[a.User] = base + "/" + a.Path
		}
	}
	stored := map[string]pluginapi.Attachment{}
	for _, f := range snapshot.Manifest.Files {
		stored[f.ID] = f
	}
	missing := map[string]int{}
	for _, g := range snapshot.Manifest.Gaps {
		if g.Kind == "file" && g.Message != "" {
			missing[g.Message]++
		}
	}
	now := time.Now()
	out := make([]message, 0, len(snapshot.Messages))
	for _, m := range snapshot.Messages {
		msg, e := v.message(ctx, source, m, users, now, x, workspace)
		if e != nil {
			return nil, e
		}
		msg.Missing = missing[msg.TS]
		if u := avatars[msg.Avatar.URL]; u != "" {
			msg.Avatar.URL = u
		} else {
			msg.Avatar.URL = ""
		}
		for i := range msg.Files {
			f := &msg.Files[i]
			if a, ok := stored[f.URL]; ok {
				f.URL = base + "/" + a.Path
				if f.Image != "" {
					f.Image = base + "/images/" + strings.TrimPrefix(a.Path, "files/")
				}
				if f.Name == "" {
					f.Name = a.Name
				}
				f.Size = fileSize(a.Size)
			} else {
				f.URL, f.Image = "", ""
			}
		}
		out = append(out, msg)
	}
	return out, nil
}

// message describes one message. Avatar.URL holds the author's picture key
// and each file's URL its id until messages resolves them.
func (v *Viewer) message(ctx context.Context, source Source, m pluginapi.Message, users map[string]pluginapi.Message, now time.Time, x viewExtra, workspace string) (message, error) {
	ts, _ := m["ts"].(string)
	deletedAt, _ := m["source_deleted_at"].(string)
	msg := message{TS: ts, SourceDeletedAt: deletedAt, When: at(postedAt(ts), now), Platform: firstNonEmpty(source.Platform, "the chat")}
	if t := postedAt(ts); !t.IsZero() {
		msg.Time = t.Local().Format("3:04 PM")
	}
	if t, e := time.Parse(time.RFC3339Nano, deletedAt); e == nil {
		msg.Deleted = at(t, now)
	} else if deletedAt != "" {
		msg.Deleted = when{Ago: "earlier", Local: deletedAt, ISO: deletedAt}
	}
	trigger := func(names ...string) bool {
		for _, name := range source.Triggers {
			for _, n := range names {
				if name == n {
					return true
				}
			}
		}
		return false
	}
	if s, ok := source.Content.(messageShower); ok {
		d, e := core.Call(ctx, 10*time.Second, func(c context.Context) (shownMessage, error) { return s.Show(c, m, users) })
		if e != nil {
			return msg, e
		}
		msg.Author, msg.App, msg.Edited = d.Author, d.App, d.Edited
		msg.Avatar = avatarView{URL: d.Person, Initials: initials(d.Author), Color: colour(firstNonEmpty(d.Person, d.Author))}
		msg.Text, msg.Plain = spansHTML(d.Spans, x, workspace), spansPlain(d.Spans, x, workspace)
		for _, f := range d.Files {
			fv := fileView{Name: f.Name, URL: f.ID, Size: fileSize(f.Size)}
			if f.Image {
				fv.Image = "yes"
			}
			msg.Files = append(msg.Files, fv)
		}
		for _, rv := range d.Reactions {
			msg.Reactions = append(msg.Reactions, reactionView{Name: rv.Name, Glyph: rv.Glyph, Count: rv.Count, Trigger: trigger(append([]string{rv.Name}, rv.Match...)...), Who: reactedBy(rv.Who, rv.Count, rv.Name)})
		}
		return msg, nil
	}
	text, e := core.Call(ctx, 10*time.Second, func(c context.Context) (string, error) { return source.Content.Text(c, m, users) })
	if e != nil {
		return msg, e
	}
	uid, _ := m["user"].(string)
	authorRecord := users[uid]
	if uid == "" {
		// Posts without an author reference describe their own sender.
		authorRecord = m
	}
	author, e := core.Call(ctx, 10*time.Second, func(c context.Context) (string, error) { return source.Content.Author(c, authorRecord) })
	if e != nil {
		return msg, e
	}
	msg.Author, msg.Plain = author, text
	msg.Avatar = avatarView{Initials: initials(author), Color: colour(author)}
	var spans []textSpan
	for i, line := range strings.Split(text, "\n") {
		if i > 0 {
			spans = append(spans, textSpan{Kind: "break"})
		}
		spans = append(spans, textSpan{Kind: "text", Text: line})
	}
	msg.Text = spansHTML(spans, x, workspace)
	if renderer, ok := source.Content.(pluginapi.ReactionRenderer); ok {
		views, e := core.Call(ctx, 10*time.Second, func(c context.Context) ([]pluginapi.ReactionView, error) { return renderer.Reactions(c, m) })
		if e == nil {
			for _, rv := range views {
				msg.Reactions = append(msg.Reactions, reactionView{Name: rv.Name, Glyph: rv.Glyph, Count: rv.Count, Trigger: trigger(append([]string{rv.Name}, rv.MatchNames...)...), Who: reactedBy(nil, rv.Count, rv.Name)})
			}
		}
	}
	return msg, nil
}

// serveBlob serves a saved file as a download, or a saved picture (an image
// file or an author's picture) inline once its bytes are a safe image type.
func (v *Viewer) serveBlob(w http.ResponseWriter, r *http.Request, snapshot *pluginapi.Snapshot, kind, name string) {
	var b pluginapi.Blob
	ok := false
	switch kind {
	case "files", "images":
		b, ok = snapshot.Blobs["files/"+name]
	case "avatars":
		for _, a := range snapshot.Manifest.Avatars {
			if a.Path == "avatars/"+name {
				b, ok = snapshot.Blobs[a.Path]
			}
		}
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	file, e := b.Open()
	if e != nil {
		http.Error(w, "archive integrity failure", http.StatusServiceUnavailable)
		return
	}
	defer file.Close()
	if kind == "files" {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", "attachment")
		if r.Method != "HEAD" {
			_, _ = io.Copy(w, file)
		}
		return
	}
	head := make([]byte, 512)
	n, _ := io.ReadFull(file, head)
	kindOf := http.DetectContentType(head[:n])
	switch kindOf {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
	default:
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", kindOf)
	w.Header().Set("Content-Disposition", "inline")
	if r.Method != "HEAD" {
		_, _ = w.Write(head[:n])
		_, _ = io.Copy(w, file)
	}
}

// list is Saved threads: the workspace's channels on the left and its saved
// threads, newest first and grouped by day, like a channel in the platform.
// With a query it lists the threads that match, the matching line marked.
func (v *Viewer) list(w http.ResponseWriter, r *http.Request, sources map[string]Source, ids []string, id string, x viewExtra) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	q := r.URL.Query()
	channel, query := q.Get("channel"), strings.TrimSpace(q.Get("q"))
	if len(query) > 4096 {
		query = query[:4096]
	}
	action := "/view/" + url.PathEscape(id) + "/"
	if r.URL.Path == "/threads" {
		action = "/threads"
	}
	link := func(ws, ch string) string {
		values := url.Values{}
		if r.URL.Path == "/threads" && ws != "" {
			values.Set("workspace", ws)
		}
		if ch != "" {
			values.Set("channel", ch)
		}
		target := action
		if r.URL.Path != "/threads" {
			target = "/view/" + url.PathEscape(ws) + "/"
		}
		if len(values) > 0 {
			return target + "?" + values.Encode()
		}
		return target
	}
	page := listPage{Workspace: id, Query: query, Action: action}
	for _, ws := range ids {
		page.Workspaces = append(page.Workspaces, savedTab{Label: ws, URL: link(ws, ""), Current: ws == id})
	}
	source, ok := sources[id]
	if !ok {
		page.Empty = "No saved threads yet."
		page.Heading = "Saved threads"
		v.render(w, "index", page)
		return
	}
	page.Platform = firstNonEmpty(source.Platform, "the chat")
	keys, e := source.Store.Keys(ctx)
	if e != nil {
		http.Error(w, "archive unavailable", http.StatusServiceUnavailable)
		return
	}
	sort.Slice(keys, func(i, j int) bool { return timestampLess(keys[j].RootTS, keys[i].RootTS) })
	counts := map[string]int{}
	words := strings.Fields(strings.ToLower(query))
	users := v.mentionUsers(ctx, id, source)
	now := time.Now()
	var rows []threadRow
	for _, k := range keys {
		snapshot, e := source.Store.Read(ctx, k)
		if e != nil || snapshot == nil {
			continue
		}
		if e = core.Guard(ctx, 10*time.Second, func(c context.Context) error { return source.Content.Validate(c, *snapshot) }); e != nil {
			continue
		}
		counts[k.Channel]++
		if channel != "" && k.Channel != channel {
			continue
		}
		all := map[string]pluginapi.Message{}
		for uid, u := range users {
			all[uid] = u
		}
		for uid, u := range snapshot.Users {
			all[uid] = u
		}
		base := "/view/" + url.PathEscape(id) + "/" + url.PathEscape(k.Channel) + "/" + url.PathEscape(k.RootTS)
		tr := threadRow{URL: base, Channel: channelLabel2(x, id, k.Channel)}
		if len(words) > 0 {
			match, found := v.search(ctx, source, snapshot, all, words, x, id)
			if !found {
				continue
			}
			tr.Match = match
		}
		root, e := v.message(ctx, source, snapshot.Messages[0], all, now, x, id)
		if e != nil {
			continue
		}
		for _, a := range snapshot.Manifest.Avatars {
			if a.User == root.Avatar.URL {
				root.Avatar.URL = base + "/" + a.Path
			}
		}
		if !strings.HasPrefix(root.Avatar.URL, "/view/") {
			root.Avatar.URL = ""
		}
		root.Files = nil
		tr.Root = root
		if n := len(snapshot.Messages) - 1; n > 0 {
			tr.Replies = core.Plural(n, "reply", "replies")
		}
		if gone(snapshot) {
			tr.Status, tr.Gone = "Deleted from "+page.Platform+" ✓", true
		} else {
			tr.Status = "Still in " + page.Platform
		}
		rows = append(rows, tr)
	}
	chans := make([]string, 0, len(counts))
	for ch := range counts {
		chans = append(chans, ch)
	}
	sort.Slice(chans, func(i, j int) bool {
		a, b := channelLabel2(x, id, chans[i]), channelLabel2(x, id, chans[j])
		if a != b {
			return a < b
		}
		return chans[i] < chans[j]
	})
	page.Channels = append(page.Channels, savedTab{Label: "All channels", URL: link(id, ""), Current: channel == ""})
	total := 0
	for _, ch := range chans {
		total += counts[ch]
		page.Channels = append(page.Channels, savedTab{Label: channelLabel2(x, id, ch), URL: link(id, ch), Count: counts[ch], Current: ch == channel})
	}
	page.Channels[0].Count = total
	page.Heading = "All channels"
	if channel != "" {
		page.Channel, page.ChannelID, page.Heading = channelLabel2(x, id, channel), channel, channelLabel2(x, id, channel)
	}
	page.Count = len(rows)
	// Long lists come a page at a time.
	limit, number := 50, 1
	if n, e := strconv.Atoi(q.Get("limit")); e == nil && n >= 1 && n <= 100 {
		limit = n
	}
	if n, e := strconv.Atoi(q.Get("page")); e == nil && n > 1 {
		number = n
	}
	start := min((number-1)*limit, len(rows))
	end := min(start+limit, len(rows))
	if end < len(rows) {
		next := r.URL.Query()
		next.Set("page", strconv.Itoa(number+1))
		page.Next = r.URL.Path + "?" + next.Encode()
	}
	if number > 1 {
		prev := r.URL.Query()
		prev.Set("page", strconv.Itoa(number-1))
		page.Previous = r.URL.Path + "?" + prev.Encode()
	}
	rows = rows[start:end]
	for _, tr := range rows {
		label := "Earlier"
		if t := postedAt(tr.Root.TS); !t.IsZero() {
			label = viewerDayLabel(t.Local())
		}
		if len(page.Days) == 0 || page.Days[len(page.Days)-1].Label != label {
			page.Days = append(page.Days, savedDay{Label: label})
		}
		page.Days[len(page.Days)-1].Threads = append(page.Days[len(page.Days)-1].Threads, tr)
	}
	switch {
	case len(rows) > 0:
	case query != "":
		page.Empty = "No saved threads match “" + query + "”."
	case total == 0:
		page.Empty = "No saved threads yet. React to a thread and it shows up here."
	default:
		page.Empty = "No saved threads in this channel."
	}
	v.render(w, "index", page)
}

// gone reports whether the thread itself was deleted from the platform:
// ChatKeeper deleted it, or its first message is gone.
func gone(s *pluginapi.Snapshot) bool {
	return s.CleanupStatus != "" || len(s.Messages) > 0 && s.Messages[0]["source_deleted_at"] != nil
}

// search reports whether every word occurs in the thread, and marks the
// first line that holds the first of them.
func (v *Viewer) search(ctx context.Context, source Source, s *pluginapi.Snapshot, users map[string]pluginapi.Message, words []string, x viewExtra, workspace string) (template.HTML, bool) {
	var lines []string
	for _, m := range s.Messages {
		text := ""
		if sh, ok := source.Content.(messageShower); ok {
			if d, e := core.Call(ctx, 10*time.Second, func(c context.Context) (shownMessage, error) { return sh.Show(c, m, users) }); e == nil {
				text = d.Author + ": " + spansPlain(d.Spans, x, workspace)
			}
		} else if t, e := core.Call(ctx, 10*time.Second, func(c context.Context) (string, error) { return source.Content.Text(c, m, users) }); e == nil {
			text = t
		}
		lines = append(lines, strings.Split(text, "\n")...)
	}
	all := strings.ToLower(strings.Join(lines, "\n"))
	for _, w := range words {
		if !strings.Contains(all, w) {
			return "", false
		}
	}
	for _, line := range lines {
		if strings.Contains(strings.ToLower(line), words[0]) {
			return highlight(shortTitle(line, 200), words), true
		}
	}
	return "", true
}

// highlight escapes a line and marks every occurrence of the words.
func highlight(line string, words []string) template.HTML {
	runes := []rune(line)
	lower := []rune(strings.ToLower(line))
	marked := make([]bool, len(runes))
	for _, w := range words {
		word := []rune(strings.ToLower(w))
		for i := 0; len(word) > 0 && i+len(word) <= len(lower); {
			match := true
			for j := range word {
				if lower[i+j] != word[j] {
					match = false
					break
				}
			}
			if !match {
				i++
				continue
			}
			for j := range word {
				marked[i+j] = true
			}
			i += len(word)
		}
	}
	var b strings.Builder
	for i := 0; i < len(runes); {
		j := i
		for j < len(runes) && marked[j] == marked[i] {
			j++
		}
		if marked[i] {
			b.WriteString("<mark>" + template.HTMLEscapeString(string(runes[i:j])) + "</mark>")
		} else {
			b.WriteString(template.HTMLEscapeString(string(runes[i:j])))
		}
		i = j
	}
	return template.HTML(b.String())
}

// spansHTML writes formatted text. Every text is escaped and the markup is
// this function's own: no archived text ever becomes HTML.
func spansHTML(spans []textSpan, x viewExtra, workspace string) template.HTML {
	var b strings.Builder
	esc := template.HTMLEscapeString
	inQuote, open := false, false
	line := func() {
		if open {
			if inQuote {
				b.WriteString("</blockquote>")
			} else {
				b.WriteString("</p>")
			}
			open = false
		}
	}
	start := func(quote bool) {
		if !open {
			if quote {
				b.WriteString("<blockquote>")
			} else {
				b.WriteString("<p>")
			}
			open, inQuote = true, quote
		}
	}
	for _, s := range spans {
		switch s.Kind {
		case "break":
			line()
			continue
		case "pre":
			line()
			b.WriteString("<pre class=\"code\">" + esc(s.Text) + "</pre>")
			continue
		}
		if open && inQuote != s.Quote {
			line()
		}
		start(s.Quote)
		var inner string
		switch s.Kind {
		case "link":
			if safeLink(s.URL) {
				inner = `<a href="` + esc(s.URL) + `" rel="noreferrer noopener" target="_blank">` + esc(s.Text) + `</a>`
			} else {
				inner = esc(s.Text)
			}
		case "mention":
			inner = `<span class="mention">` + esc(s.Text) + `</span>`
		case "channel":
			name := s.Text
			if name == "" {
				name = channelLabel2(x, workspace, s.URL)
			}
			inner = `<span class="mention">` + esc(name) + `</span>`
		case "emoji":
			inner = `<span class="emoji-inline">` + esc(s.Text) + `</span>`
		case "code":
			inner = "<code>" + esc(s.Text) + "</code>"
		default:
			inner = esc(s.Text)
		}
		if s.Strike {
			inner = "<s>" + inner + "</s>"
		}
		if s.Italic {
			inner = "<em>" + inner + "</em>"
		}
		if s.Bold {
			inner = "<strong>" + inner + "</strong>"
		}
		b.WriteString(inner)
	}
	line()
	return template.HTML(b.String())
}

// spansPlain is formatted text as words.
func spansPlain(spans []textSpan, x viewExtra, workspace string) string {
	var b strings.Builder
	for _, s := range spans {
		switch s.Kind {
		case "break":
			b.WriteString("\n")
		case "pre":
			b.WriteString("\n" + s.Text + "\n")
		case "channel":
			if s.Text == "" {
				b.WriteString(channelLabel2(x, workspace, s.URL))
			} else {
				b.WriteString(s.Text)
			}
		default:
			b.WriteString(s.Text)
		}
	}
	return strings.Trim(b.String(), "\n")
}

func safeLink(raw string) bool {
	u, e := url.Parse(raw)
	return e == nil && (u.Scheme == "https" || u.Scheme == "http" || u.Scheme == "mailto") && u.User == nil
}

// channelLabel2 names a channel for the page: "#name", or words when its
// name is not known yet. Its id is never shown outside Technical details.
func channelLabel2(x viewExtra, workspace, channel string) string {
	if x.names != nil {
		if n := x.names(workspace, channel); n != "" {
			return "#" + n
		}
	}
	return "#unnamed channel"
}

// initials are what an avatar without a picture shows: the first letters of
// the first two words of a name.
func initials(name string) string {
	var out []rune
	for _, word := range strings.FieldsFunc(name, func(r rune) bool { return unicode.IsSpace(r) || r == '.' || r == '_' || r == '-' }) {
		for _, r := range word {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				out = append(out, unicode.ToUpper(r))
				break
			}
		}
		if len(out) == 2 {
			break
		}
	}
	if len(out) == 0 {
		return "?"
	}
	return string(out)
}

// colour picks one of eight avatar colours from a stable key.
func colour(key string) int {
	h := sha256.Sum256([]byte(key))
	return int(h[0] % 8)
}

// reactedBy names who reacted, for a reaction's tooltip.
func reactedBy(who []string, count int, name string) string {
	others := count - len(who)
	switch {
	case len(who) == 0 && count == 1:
		return "1 person reacted with :" + name + ":"
	case len(who) == 0:
		return strconv.Itoa(count) + " people reacted with :" + name + ":"
	}
	names := strings.Join(who, ", ")
	if others > 0 {
		names += " and " + core.Plural(others, "other", "others")
	} else if len(who) > 1 {
		names = strings.Join(who[:len(who)-1], ", ") + " and " + who[len(who)-1]
	}
	return names + " reacted with :" + name + ":"
}

// fileSize is a file size in words.
func fileSize(n int64) string {
	switch {
	case n <= 0:
		return ""
	case n < 1000:
		return strconv.FormatInt(n, 10) + " B"
	case n < 1000*1000:
		return strconv.FormatInt((n+500)/1000, 10) + " KB"
	default:
		return strconv.FormatFloat(float64(n)/1e6, 'f', 1, 64) + " MB"
	}
}

// viewerDayLabel is a day the way the platform's divider names it: "Today",
// "Yesterday", or "Tuesday, September 22nd" (with the year when it is not
// this year).
func viewerDayLabel(t time.Time) string {
	now := time.Now().Local()
	y, m, d := now.Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, now.Location())
	switch {
	case !t.Before(today):
		return "Today"
	case !t.Before(today.AddDate(0, 0, -1)):
		return "Yesterday"
	}
	suffix := "th"
	switch t.Day() {
	case 1, 21, 31:
		suffix = "st"
	case 2, 22:
		suffix = "nd"
	case 3, 23:
		suffix = "rd"
	}
	s := t.Format("Monday, January 2") + suffix
	if t.Year() != now.Year() {
		s += ", " + strconv.Itoa(t.Year())
	}
	return s
}

// serveExport downloads the whole thread as export.json, export.md or export.txt.
func (v *Viewer) serveExport(ctx context.Context, w http.ResponseWriter, r *http.Request, id string, source Source, snapshot *pluginapi.Snapshot, name string) {
	render := map[string]func(export.Thread) string{"export.json": export.Thread.JSON, "export.md": export.Thread.Markdown, "export.txt": export.Thread.Text}[name]
	kind := map[string]string{"export.json": "application/json", "export.md": "text/markdown; charset=utf-8", "export.txt": "text/plain; charset=utf-8"}[name]
	if render == nil {
		http.NotFound(w, r)
		return
	}
	users := v.mentionUsers(ctx, id, source)
	for uid, u := range snapshot.Users {
		users[uid] = u
	}
	withUsers := *snapshot
	withUsers.Users = users
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	link := scheme + "://" + r.Host + strings.TrimSuffix(r.URL.EscapedPath(), "/"+name)
	t, e := export.Build(ctx, id, &withUsers, source.Content, link, time.Now())
	if e != nil {
		http.Error(w, "archive content failure", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", kind)
	w.Header().Set("Content-Disposition", "attachment; filename=\"thread-"+fileSafe(snapshot.Manifest.RootTS)+strings.TrimPrefix(name, "export")+"\"")
	if r.Method != "HEAD" {
		_, _ = io.WriteString(w, render(t))
	}
}

func (v *Viewer) render(w http.ResponseWriter, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = pages.ExecuteTemplate(w, name, data)
}
func timestampLess(a, b string) bool {
	aa := strings.SplitN(a, ".", 2)
	bb := strings.SplitN(b, ".", 2)
	if len(aa[0]) != len(bb[0]) {
		return len(aa[0]) < len(bb[0])
	}
	return a < b
}

// NewForBind is the startup boundary for network listeners. New remains useful
// for embedded handlers whose access control is supplied by their caller.
func NewForBind(sources map[string]Source, token, host string) (*Viewer, error) {
	ip := net.ParseIP(host)
	if token == "" && (ip == nil || !ip.IsLoopback()) {
		return nil, errors.New("public viewer bind requires bearer token")
	}
	return New(sources, token), nil
}

type mentionCache struct {
	until time.Time
	users map[string]pluginapi.Message
}

func (v *Viewer) mentionUsers(ctx context.Context, id string, source Source) map[string]pluginapi.Message {
	v.mu.Lock()
	cached := v.mentions[id]
	v.mu.Unlock()
	if time.Now().After(cached.until) {
		cached.users = map[string]pluginapi.Message{}
		keys, e := source.Store.Keys(ctx)
		if e == nil {
			sort.Slice(keys, func(i, j int) bool { return timestampLess(keys[i].RootTS, keys[j].RootTS) })
			for _, key := range keys {
				other, e := source.Store.Read(ctx, key)
				if e != nil || other == nil {
					continue
				}
				for uid, user := range other.Users {
					cached.users[uid] = user
				}
			}
			cached.until = time.Now().Add(30 * time.Second)
			v.mu.Lock()
			if prior := v.mentions[id]; prior.until.After(cached.until) {
				cached = prior
			} else {
				v.mentions[id] = cached
			}
			v.mu.Unlock()
		}
	}
	users := map[string]pluginapi.Message{}
	for uid, user := range cached.users {
		users[uid] = user
	}
	return users
}

// threads is Saved threads (/threads): the browsing page of viewer.list.
func (a *App) threads(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/threads" {
		http.NotFound(w, r)
		return
	}
	a.savedThread(w, r)
}

// savedThread serves Saved threads and the saved threads under it (/view/...),
// to the signed-in administrator or to the holder of the API token.
func (a *App) savedThread(w http.ResponseWriter, r *http.Request) {
	a.Manager.Read(func() {
		id, _ := a.session(r)
		if id != "" {
			a.refreshCookie(w, r)
			a.serveSaved(w, r, "")
			return
		}
		token := a.Manager.BearerToken()
		if token == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		a.serveSaved(w, r, token)
	})
}

// serveSaved is serveViewer with channel names: each response opens its own
// reader for the workspace it shows, so a reload never closes it mid-page.
func (a *App) serveSaved(w http.ResponseWriter, r *http.Request, token string) {
	v := a.viewer(token)
	workspace := r.URL.Query().Get("workspace")
	if parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/"); len(parts) >= 2 && parts[0] == "view" {
		workspace = parts[1]
	} else if _, ok := v.sources[workspace]; !ok {
		workspace = ""
		for id := range v.sources {
			if workspace == "" || id < workspace {
				workspace = id
			}
		}
	}
	sources := make(map[string]Source, len(v.sources))
	for id, source := range v.sources {
		if id == workspace && source.path != "" {
			store, err := storage.OpenReader(source.path)
			if err != nil {
				http.Error(w, "archive unavailable", http.StatusServiceUnavailable)
				return
			}
			defer store.Close()
			source.Store = store
		}
		sources[id] = source
	}
	names := map[string]func(string) string{}
	for _, running := range a.Manager.List() {
		if running.Runtime != nil {
			names[running.Entry.Workspace.ID] = running.Runtime.ChannelName
		}
	}
	v.serve(w, r, sources, viewExtra{names: func(workspace, channel string) string {
		if f := names[workspace]; f != nil {
			return f(channel)
		}
		return ""
	}})
}
