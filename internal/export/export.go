// Package export turns one archived thread into documents other tools can
// store: a schema-versioned JSON document, Markdown and plain text. Exports
// are built from the verified archive, never from live source data, and each
// rendering can be fitted to a size limit without producing invalid output.
package export

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// Schema identifies the JSON layout; docs/schemas/thread-export-v1.json
// describes it. Additive changes keep the version, breaking changes bump it.
const Schema = "chatkeeper.thread.v1"

// Reaction is one reaction and how many people used it.
type Reaction struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// Message is one archived message. Root is true for the thread's first message.
type Message struct {
	TS              string     `json:"ts"`
	Time            string     `json:"time,omitempty"`
	Root            bool       `json:"root"`
	AuthorID        string     `json:"author_id,omitempty"`
	Author          string     `json:"author"`
	Text            string     `json:"text"`
	Reactions       []Reaction `json:"reactions"`
	SourceDeletedAt string     `json:"source_deleted_at,omitempty"`
	// OmittedReactions counts reactions left out to fit a size limit.
	OmittedReactions int `json:"omitted_reactions,omitempty"`
	// Markdown and Plain are the text as the Markdown and plain text
	// renderings write it, when the platform provides them (see
	// pluginapi.DocumentText); empty means Text is used. The JSON document
	// keeps Text alone.
	Markdown string `json:"-"`
	Plain    string `json:"-"`
}

// markdown is the message's text in a Markdown document.
func (m Message) markdown() string {
	if m.Markdown != "" {
		return m.Markdown
	}
	return m.Text
}

// plain is the message's text in a plain text document.
func (m Message) plain() string {
	if m.Plain != "" {
		return m.Plain
	}
	return m.Text
}

// Person is a participant: everyone who wrote a message, in order of first message.
type Person struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// File is attachment metadata; the bytes stay in the archive.
type File struct {
	ID     string `json:"id,omitempty"`
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256,omitempty"`
	Path   string `json:"archive_path"`
}

// Thread is the export document.
type Thread struct {
	Schema       string    `json:"schema"`
	Platform     string    `json:"platform,omitempty"`
	Workspace    string    `json:"workspace"`
	TeamID       string    `json:"team_id,omitempty"`
	Channel      string    `json:"channel"`
	RootTS       string    `json:"root_ts"`
	Title        string    `json:"title"`
	Permalink    string    `json:"permalink,omitempty"`
	ArchiveLink  string    `json:"archive_link,omitempty"`
	ExportedAt   string    `json:"exported_at"`
	MessageCount int       `json:"message_count"`
	Participants []Person  `json:"participants"`
	Messages     []Message `json:"messages"`
	Files        []File    `json:"files"`
	Gaps         []string  `json:"gaps,omitempty"`
	// Truncated is set when messages were left out to fit a size limit;
	// OmittedMessages counts them and ArchiveLink leads to the full thread.
	Truncated       bool `json:"truncated"`
	OmittedMessages int  `json:"omitted_messages,omitempty"`
	// Metadata lists left out to fit a size limit (counts only).
	OmittedParticipants int `json:"omitted_participants,omitempty"`
	OmittedFiles        int `json:"omitted_files,omitempty"`
	OmittedGaps         int `json:"omitted_gaps,omitempty"`
	// PlainTitle is the title in plain words, for the Markdown and plain
	// text renderings; empty means Title is used.
	PlainTitle string `json:"-"`
}

// heading is the title the plain text rendering shows.
func (t Thread) heading() string {
	if t.PlainTitle != "" {
		return t.PlainTitle
	}
	return t.Title
}

// markdownHeading is the title the Markdown rendering shows. PlainTitle is
// already decoded, so it is escaped once for Markdown: every character
// Markdown or HTML would read as markup (a tag, a character reference, a
// style mark) shows as typed instead. Title, the platform's own writing, is
// kept as written, like message text without a document rendering.
func (t Thread) markdownHeading() string {
	if t.PlainTitle != "" {
		return markdownText(t.PlainTitle)
	}
	return t.Title
}

// markdownText escapes plain words on one line of Markdown: a backslash stands
// before each character that could start markup there. Markdown reads a backslash before
// any ASCII punctuation as that character, so the rendering shows the words
// exactly, and no raw "<" or "&" reaches HTML.
func markdownText(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '<':
			// A Markdown that links bare addresses would take a backslash
			// here for the end of the address before it.
			b.WriteString("&lt;")
			continue
		case r == '\n' || r == '\r':
			r = ' '
		case strings.ContainsRune("\\`*_[]>&#~|!", r):
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Build reads a verified snapshot through the platform's content hooks.
func Build(ctx context.Context, workspace string, snap *pluginapi.Snapshot, content pluginapi.ContentHooks, archiveLink string, now time.Time) (Thread, error) {
	m := snap.Manifest
	t := Thread{Schema: Schema, Platform: m.Platform, Workspace: workspace, TeamID: m.TeamID, Channel: m.Channel, RootTS: m.RootTS, Permalink: m.Permalink, ArchiveLink: archiveLink, ExportedAt: now.UTC().Format(time.RFC3339), Participants: []Person{}, Messages: []Message{}, Files: []File{}}
	seen := map[string]bool{}
	renderer, _ := content.(pluginapi.ReactionRenderer)
	document, _ := content.(pluginapi.DocumentText)
	for i, raw := range snap.Messages {
		text, e := content.Text(ctx, raw, snap.Users)
		if e != nil {
			return Thread{}, e
		}
		uid, _ := raw["user"].(string)
		record := snap.Users[uid]
		if uid == "" || record == nil {
			// Posts without an author record describe their own sender.
			record = raw
		}
		author, e := content.Author(ctx, record)
		if e != nil {
			return Thread{}, e
		}
		ts, _ := raw["ts"].(string)
		deleted, _ := raw["source_deleted_at"].(string)
		msg := Message{TS: ts, Time: tsTime(ts), Root: i == 0, AuthorID: uid, Author: author, Text: text, Reactions: []Reaction{}, SourceDeletedAt: deleted}
		if document != nil {
			// A rendering that fails leaves the text as the platform wrote it.
			if md, plain, e := document.DocumentText(ctx, raw, snap.Users); e == nil {
				msg.Markdown, msg.Plain = md, plain
			}
		}
		if renderer != nil {
			if views, e := renderer.Reactions(ctx, raw); e == nil {
				for _, v := range views {
					msg.Reactions = append(msg.Reactions, Reaction{Name: v.Name, Count: v.Count})
				}
			}
		}
		t.Messages = append(t.Messages, msg)
		key := uid
		if key == "" {
			key = "name:" + author
		}
		if !seen[key] {
			seen[key] = true
			t.Participants = append(t.Participants, Person{ID: uid, Name: author})
		}
		if t.Title == "" {
			if t.Title = Title(text); t.Title != "" && msg.Plain != "" {
				t.PlainTitle = Title(msg.Plain)
			}
		}
	}
	t.MessageCount = len(t.Messages)
	for _, f := range m.Files {
		t.Files = append(t.Files, File{ID: f.ID, Name: f.Name, Size: f.Size, SHA256: f.SHA256, Path: f.Path})
	}
	for _, g := range m.Gaps {
		item := g.Kind
		if g.ID != "" {
			item += " " + g.ID
		}
		t.Gaps = append(t.Gaps, item+": "+g.Reason)
	}
	return t, nil
}

// ParticipantIDs lists the participants that have an identifier.
func (t Thread) ParticipantIDs() []string {
	ids := []string{}
	for _, p := range t.Participants {
		if p.ID != "" {
			ids = append(ids, p.ID)
		}
	}
	return ids
}

// tsTime reads a "seconds.fraction" timestamp; other formats stay unset.
func tsTime(ts string) string {
	sec, _, _ := strings.Cut(ts, ".")
	n, e := strconv.ParseInt(sec, 10, 64)
	if e != nil || n <= 0 {
		return ""
	}
	return time.Unix(n, 0).UTC().Format(time.RFC3339)
}

// Title is the first non-empty line, shortened to 120 characters.
func Title(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			if r := []rune(line); len(r) > 120 {
				line = string(r[:119]) + "…"
			}
			return line
		}
	}
	return ""
}

// JSON renders the document as indented JSON.
func (t Thread) JSON() string {
	b, _ := json.MarshalIndent(t, "", "  ")
	return string(b)
}

func (m Message) heading() string {
	when := m.Time
	if when == "" {
		when = m.TS
	}
	return m.Author + " · " + when
}

func reactionLine(rs []Reaction) string {
	parts := []string{}
	for _, r := range rs {
		parts = append(parts, fmt.Sprintf(":%s: %d", r.Name, r.Count))
	}
	return strings.Join(parts, "  ")
}

// Markdown renders a readable document. Message text is written as Markdown
// when the platform provides it and kept as the platform wrote it otherwise.
func (t Thread) Markdown() string {
	var b strings.Builder
	title := t.markdownHeading()
	if title == "" {
		title = "Thread " + t.RootTS
	}
	fmt.Fprintf(&b, "# %s\n\n", title)
	fmt.Fprintf(&b, "- Messages: %d\n", t.MessageCount)
	if names := t.names(); names != "" {
		fmt.Fprintf(&b, "- Participants: %s\n", markdownText(names))
	}
	if t.Permalink != "" {
		fmt.Fprintf(&b, "- Original: %s\n", t.Permalink)
	}
	if t.ArchiveLink != "" {
		fmt.Fprintf(&b, "- Archive: %s\n", t.ArchiveLink)
	}
	fmt.Fprintf(&b, "- Exported: %s\n", t.ExportedAt)
	for _, m := range t.Messages {
		fmt.Fprintf(&b, "\n### %s\n\n%s\n", markdownText(m.heading()), m.markdown())
		if len(m.Reactions) > 0 {
			fmt.Fprintf(&b, "\n%s\n", reactionLine(m.Reactions))
		}
		if m.SourceDeletedAt != "" {
			fmt.Fprintf(&b, "\n_Deleted from the source at %s; kept in the archive._\n", m.SourceDeletedAt)
		}
	}
	if len(t.Files) > 0 {
		b.WriteString("\n## Files\n\n")
		for _, f := range t.Files {
			fmt.Fprintf(&b, "- %s (%d bytes)\n", markdownText(f.Name), f.Size)
		}
	}
	if t.OmittedFiles > 0 {
		fmt.Fprintf(&b, "- %d more files\n", t.OmittedFiles)
	}
	t.omittedNote(&b, "\n_")
	return b.String()
}

// Text renders plain text with one block per message.
func (t Thread) Text() string {
	var b strings.Builder
	if title := t.heading(); title != "" {
		fmt.Fprintf(&b, "%s\n", title)
	}
	fmt.Fprintf(&b, "%d messages", t.MessageCount)
	if t.Permalink != "" {
		fmt.Fprintf(&b, " · %s", t.Permalink)
	}
	b.WriteString("\n")
	for _, m := range t.Messages {
		fmt.Fprintf(&b, "\n[%s]\n%s\n", m.heading(), m.plain())
		if len(m.Reactions) > 0 {
			fmt.Fprintf(&b, "%s\n", reactionLine(m.Reactions))
		}
	}
	if len(t.Files) > 0 {
		b.WriteString("\nFiles: ")
		for i, f := range t.Files {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(f.Name)
		}
		if t.OmittedFiles > 0 {
			fmt.Fprintf(&b, " and %d more", t.OmittedFiles)
		}
		b.WriteString("\n")
	}
	t.omittedNote(&b, "\n")
	return b.String()
}

func (t Thread) omittedNote(b *strings.Builder, prefix string) {
	if !t.Truncated {
		return
	}
	end := ""
	if strings.HasSuffix(prefix, "_") {
		end = "_"
	}
	fmt.Fprintf(b, "%s%d more messages were left out to fit the size limit.", prefix, t.OmittedMessages)
	if t.ArchiveLink != "" {
		fmt.Fprintf(b, " Full thread: %s", t.ArchiveLink)
	}
	b.WriteString(end + "\n")
}

func (t Thread) names() string {
	names := []string{}
	for _, p := range t.Participants {
		names = append(names, p.Name)
	}
	if t.OmittedParticipants > 0 {
		names = append(names, fmt.Sprintf("%d more", t.OmittedParticipants))
	}
	return strings.Join(names, ", ")
}

// Fit returns the longest rendering of t, made by render, that is at most
// limit bytes. Messages are dropped from the end (the root is always kept)
// and the result says how many were left out. When the root alone is too
// long, metadata lists (participants, files, gaps, reactions) are shortened
// with counts of what was left out, then texts are shortened. A JSON
// rendering is never cut mid-document: if no valid document fits, Fit
// returns "". truncated reports whether anything was left out.
func Fit(t Thread, limit int, render func(Thread) string) (out string, truncated bool) {
	full := render(t)
	if len(full) <= limit {
		return full, false
	}
	isJSON := json.Valid([]byte(full))
	total := len(t.Messages)
	// Binary search the number of kept messages.
	if s, ok := search(1, total-1, func(n int) string { return render(cut(t, n, total)) }, limit); ok {
		return s, true
	}
	c := cut(t, min(1, total), total)
	// Then the number of kept metadata items, with the root text intact.
	most := max(len(c.Participants), len(c.Files), len(c.Gaps))
	for _, m := range c.Messages {
		most = max(most, len(m.Reactions))
	}
	if s, ok := search(0, most, func(n int) string { return render(bound(c, n)) }, limit); ok {
		return s, true
	}
	c = bound(c, 0)
	for budget := limit / 2; budget > 0; budget /= 2 {
		d := c
		d.Messages = append([]Message{}, c.Messages...)
		for i := range d.Messages {
			d.Messages[i].Text = shorten(c.Messages[i].Text, budget)
			d.Messages[i].Markdown = closeFence(shorten(c.Messages[i].Markdown, budget))
			d.Messages[i].Plain = shorten(c.Messages[i].Plain, budget)
			d.Messages[i].Author = shorten(c.Messages[i].Author, budget)
		}
		d.Title, d.Permalink = shorten(c.Title, budget), shorten(c.Permalink, budget)
		d.PlainTitle = shorten(c.PlainTitle, budget)
		if s := render(d); len(s) <= limit {
			return s, true
		}
	}
	// Smallest document: identifiers and counts only.
	d := c
	d.Messages = append([]Message{}, c.Messages...)
	for i := range d.Messages {
		d.Messages[i].Text, d.Messages[i].Author = "", ""
		d.Messages[i].Markdown, d.Messages[i].Plain = "", ""
	}
	d.Title, d.PlainTitle, d.Permalink, d.ArchiveLink = "", "", "", shorten(c.ArchiveLink, 200)
	if s := render(d); len(s) <= limit {
		return s, true
	} else if !isJSON {
		return shorten(s, limit), true
	}
	return "", true
}

// search finds the largest n in [lo, hi] whose rendering fits, assuming
// renderings grow with n.
func search(lo, hi int, render func(int) string, limit int) (string, bool) {
	best, found := "", false
	for lo <= hi {
		mid := (lo + hi) / 2
		if s := render(mid); len(s) <= limit {
			best, found, lo = s, true, mid+1
		} else {
			hi = mid - 1
		}
	}
	return best, found
}

// bound keeps at most n participants, files, gaps and reactions per message,
// counting the rest.
func bound(t Thread, n int) Thread {
	c := t
	c.Truncated = true
	if len(c.Participants) > n {
		c.OmittedParticipants += len(c.Participants) - n
		c.Participants = append([]Person{}, c.Participants[:n]...)
	}
	if len(c.Files) > n {
		c.OmittedFiles += len(c.Files) - n
		c.Files = append([]File{}, c.Files[:n]...)
	}
	if len(c.Gaps) > n {
		c.OmittedGaps += len(c.Gaps) - n
		c.Gaps = append([]string{}, c.Gaps[:n]...)
	}
	c.Messages = append([]Message{}, t.Messages...)
	for i := range c.Messages {
		if m := &c.Messages[i]; len(m.Reactions) > n {
			m.OmittedReactions += len(m.Reactions) - n
			m.Reactions = append([]Reaction{}, m.Reactions[:n]...)
		}
	}
	return c
}

func cut(t Thread, keep, total int) Thread {
	c := t
	c.Messages = append([]Message{}, t.Messages[:keep]...)
	c.Truncated = true
	c.OmittedMessages = total - keep
	return c
}

// closeFence closes a code fence, or the inline code of the last line, that
// shortening left open, so the rest of a Markdown document is not read as
// code, nor the cut code as Markdown.
func closeFence(s string) string {
	fence, line := "", ""
	for _, line = range strings.Split(s, "\n") {
		ticks := len(line) - len(strings.TrimLeft(line, "`"))
		switch {
		case fence == "" && ticks >= 3:
			fence = line[:ticks]
		case fence != "" && ticks >= len(fence) && strings.TrimSpace(line[ticks:]) == "":
			fence = ""
		}
	}
	if fence != "" {
		return s + "\n" + fence
	}
	return s + openCode(line)
}

// openCode is the run of backticks that opens inline code a line never
// closes, or nothing.
func openCode(line string) string {
	open := ""
	for i := 0; i < len(line); {
		switch {
		case line[i] == '`':
			n := len(line[i:]) - len(strings.TrimLeft(line[i:], "`"))
			if run := line[i : i+n]; open == "" {
				open = run
			} else if open == run {
				open = ""
			}
			i += n
		case line[i] == '\\' && open == "":
			i += 2
		default:
			i++
		}
	}
	return open
}

// shorten cuts s to at most n bytes on a rune boundary, marking the cut.
func shorten(s string, n int) string {
	if len(s) <= n {
		return s
	}
	const mark = "…"
	if n <= len(mark) {
		return ""
	}
	s = s[:n-len(mark)]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s + mark
}
