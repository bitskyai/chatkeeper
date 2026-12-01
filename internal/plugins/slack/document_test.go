package slack

import (
	"context"
	"encoding/json"
	"html"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/bitskyai/chatkeeper/internal/export"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

const fence = "```"

// threadFileFixture is a thread as the API returns it for messages typed in
// the app: the text holds the sender's markup and escapes, and the blocks
// parsed from it hold the same writing without them.
func threadFileFixture(t *testing.T) *pluginapi.Snapshot {
	t.Helper()
	raw := `[
{"ts":"1700000000.000100","user":"UFIXTURE1","type":"message",
 "text":"rc12 acceptance T1: deploy checklist\n` + fence + `\nfunc main() {\n\tfmt.Println(\"a &lt; b &amp;&amp; c &gt; d\")\n}\n` + fence + `\nDocs: <https://example.com/search?q=chat&amp;lang=en&amp;page=2>\ncol1\tcol2\ttabbed",
 "blocks":[{"type":"rich_text","block_id":"b1","elements":[
  {"type":"rich_text_section","elements":[{"type":"text","text":"rc12 acceptance T1: deploy checklist"}]},
  {"type":"rich_text_preformatted","elements":[{"type":"text","text":"func main() {\n    fmt.Println(\"a < b && c > d\")\n}\n"}]},
  {"type":"rich_text_section","elements":[{"type":"text","text":"Docs: "},{"type":"link","url":"https://example.com/search?q=chat&amp;lang=en&amp;page=2","text":"https://example.com/search?q=chat&lang=en&page=2"},{"type":"text","text":"\ncol1    col2    tabbed"}]}]}]},
{"ts":"1700000001.000100","user":"UFIXTURE1","type":"message",
 "text":"reply one with *bold*, _italic_ and ` + "`inline code`" + `",
 "blocks":[{"type":"rich_text","block_id":"b2","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"reply one with "},{"type":"text","text":"bold","style":{"bold":true}},{"type":"text","text":", "},{"type":"text","text":"italic","style":{"italic":true}},{"type":"text","text":" and "},{"type":"text","text":"inline code","style":{"code":true}}]}]}]},
{"ts":"1700000002.000100","bot_id":"BFIXTURE1","username":"fixture bot","subtype":"bot_message","type":"message",
 "text":"reply two from a bot: <https://example.com/a?x=1&amp;y=2|a link with &amp;>"}
]`
	var messages []pluginapi.Message
	if e := json.Unmarshal([]byte(raw), &messages); e != nil {
		t.Fatal(e)
	}
	return &pluginapi.Snapshot{
		Manifest: pluginapi.ArchiveManifest{Schema: 2, Platform: "slack", TeamID: "TFIXTURE", Channel: "CFIXTURE", RootTS: "1700000000.000100", MessageCount: len(messages)},
		Messages: messages,
		Users:    map[string]pluginapi.Message{"UFIXTURE1": {"id": "UFIXTURE1", "name": "fixture person"}},
	}
}

// The thread file is built the way the built-in workflow builds it: the
// snapshot goes through the plugin's content hooks into export.Build, and
// the Markdown and text renderings are what gets written (#123).
func TestThreadFileReadsLikeTheOriginal(t *testing.T) {
	snap := threadFileFixture(t)
	th, e := export.Build(context.Background(), "fixture", snap, Plugin{}.Content(), "", time.Unix(1700000100, 0))
	if e != nil {
		t.Fatal(e)
	}

	md := th.Markdown()
	for _, want := range []string{
		"# rc12 acceptance T1: deploy checklist\n",
		"\n\nrc12 acceptance T1: deploy checklist\n\n" + fence + "\nfunc main() {\n\tfmt.Println(\"a < b && c > d\")\n}\n" + fence + "\n\nDocs: https://example.com/search?q=chat&lang=en&page=2\ncol1\tcol2\ttabbed\n",
		"\n\nreply one with **bold**, _italic_ and `inline code`\n",
		"\n\nreply two from a bot: [a link with &](https://example.com/a?x=1&y=2)\n",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("Markdown lacks %q:\n%s", want, md)
		}
	}

	txt := th.Text()
	for _, want := range []string{
		"rc12 acceptance T1: deploy checklist\n3 messages\n",
		"]\nrc12 acceptance T1: deploy checklist\nfunc main() {\n\tfmt.Println(\"a < b && c > d\")\n}\nDocs: https://example.com/search?q=chat&lang=en&page=2\ncol1\tcol2\ttabbed\n",
		"]\nreply one with bold, italic and inline code\n",
		"]\nreply two from a bot: a link with & (https://example.com/a?x=1&y=2)\n",
	} {
		if !strings.Contains(txt, want) {
			t.Errorf("text lacks %q:\n%s", want, txt)
		}
	}

	for name, doc := range map[string]string{"Markdown": md, "text": txt} {
		for _, bad := range []string{"&amp;", "&lt;", "&gt;", "<https://", "|a link", fence + "func"} {
			if strings.Contains(doc, bad) {
				t.Errorf("%s still holds %q:\n%s", name, bad, doc)
			}
		}
	}
	if strings.Contains(txt, fence) || strings.Contains(txt, "*bold*") || strings.Contains(txt, "_italic_") {
		t.Errorf("text holds markup:\n%s", txt)
	}

	// The JSON document keeps the text as the hooks give it.
	for i, m := range th.Messages {
		want, e := (Hooks{}).Text(context.Background(), snap.Messages[i], snap.Users)
		if e != nil || m.Text != want {
			t.Errorf("message %d: JSON text %q, want %q (%v)", i, m.Text, want, e)
		}
	}
	if js := th.JSON(); !strings.Contains(js, `a link with \u0026amp;`) || strings.Contains(js, "**bold**") {
		t.Errorf("JSON text changed:\n%s", js)
	}
}

// What a message's own characters mean in Markdown is escaped, so they show
// as typed; quotes, strike, mentions and lists are written the Markdown way.
func TestDocumentTextMarkdown(t *testing.T) {
	users := map[string]pluginapi.Message{"UFIXTURE1": {"id": "UFIXTURE1", "name": "fixture person"}}
	for _, c := range []struct{ name, text, md, plain string }{
		{"literal marks", "2*3*4 and a_b_c and [x] &lt;tag&gt; `", "2\\*3\\*4 and a_b_c and \\[x\\] \\<tag> \\`", "2*3*4 and a_b_c and [x] <tag> `"},
		{"typed entity", "write &amp;amp; for an ampersand", "write \\&amp; for an ampersand", "write &amp; for an ampersand"},
		{"heading mark", "# not a heading", "\\# not a heading", "# not a heading"},
		{"quote", "said:\n&gt; first\n&gt; second\nend", "said:\n\n> first\n> second\n\nend", "said:\n> first\n> second\nend"},
		{"strike and mention", "~old~ <@UFIXTURE1> <!here>", "~~old~~ @fixture person @here", "old @fixture person @here"},
		{"styled link", "*see <https://example.com/doc|the doc>*", "**see [the doc](https://example.com/doc)**", "see the doc (https://example.com/doc)"},
		{"link address with brackets", "<https://example.com/a_(b)|page>", "[page](<https://example.com/a_(b)>)", "page (https://example.com/a_(b))"},
		{"mail", "<mailto:someone@example.com|someone@example.com>", "someone@example.com", "someone@example.com"},
		{"code keeps marks", "`a*b*c &lt; d`", "`a*b*c < d`", "a*b*c < d"},
		{"fence inside a line", "run " + fence + "x := 1" + fence + " now", "run\n\n" + fence + "\nx := 1\n" + fence + "\n\nnow", "run\nx := 1\nnow"},
		{"only code", fence + "a\n\tb" + fence, fence + "\na\n\tb\n" + fence, "a\n\tb"},
		{"list", "• one\n• two", "• one\n• two", "• one\n• two"},
	} {
		md, plain, e := (Hooks{}).DocumentText(context.Background(), pluginapi.Message{"ts": "1700000000.000100", "text": c.text}, users)
		if e != nil {
			t.Fatal(c.name, e)
		}
		if md != c.md {
			t.Errorf("%s: Markdown %q, want %q", c.name, md, c.md)
		}
		if plain != c.plain {
			t.Errorf("%s: plain %q, want %q", c.name, plain, c.plain)
		}
	}
}

// Every captured message renders, never shows a piece twice, and never
// leaks an escape the platform wrote or a placeholder.
func TestDocumentTextOnCapturedMessages(t *testing.T) {
	users := map[string]pluginapi.Message{}
	for _, c := range capturedMessages(t) {
		md, plain, e := (Hooks{}).DocumentText(context.Background(), c.Message, users)
		if e != nil {
			t.Fatal(c.Case, e)
		}
		v, e := (Hooks{}).Show(context.Background(), c.Message, users)
		if e != nil {
			t.Fatal(c.Case, e)
		}
		if want := documentPlain(v.Spans); plain != want {
			t.Fatalf("%s: plain %q is not what the saved-thread page shows %q", c.Case, plain, want)
		}
		if (md == "") != (plain == "") {
			t.Fatalf("%s: Markdown %q, plain %q", c.Case, md, plain)
		}
		for _, doc := range []string{md, plain} {
			if strings.ContainsRune(doc, atomBase) {
				t.Fatalf("%s: placeholder leaked: %q", c.Case, doc)
			}
		}
		if n := strings.Count("\n"+md+"\n", "\n"+fence+"\n"); n%2 != 0 {
			t.Fatalf("%s: unbalanced code fences: %q", c.Case, md)
		}
	}
}

// A message sent as text is shown from that text, which alone holds its
// style marks and tabs; the blocks parsed from it are not shown again.
func TestShownKeepsStylesAndTabs(t *testing.T) {
	snap := threadFileFixture(t)
	v, e := (Hooks{}).Show(context.Background(), snap.Messages[1], snap.Users)
	if e != nil {
		t.Fatal(e)
	}
	var bold, italic, code bool
	for _, s := range v.Spans {
		bold = bold || s.Bold && s.Text == "bold"
		italic = italic || s.Italic && s.Text == "italic"
		code = code || s.Kind == "code" && s.Text == "inline code"
	}
	if !bold || !italic || !code || plain(v.Spans) != "reply one with bold, italic and inline code" {
		t.Fatalf("%+v", v.Spans)
	}
	v, e = (Hooks{}).Show(context.Background(), snap.Messages[0], snap.Users)
	if e != nil {
		t.Fatal(e)
	}
	if got := plain(v.Spans); strings.Count(got, "deploy checklist") != 1 || !strings.Contains(got, "[func main() {\n\tfmt.Println(\"a < b && c > d\")\n}]") {
		t.Fatalf("%q", got)
	}
}

// readMarkdown reads Markdown inline text, or a link address, the way a
// Markdown renderer does: a backslash before ASCII punctuation is that
// character, and a character reference is the character it names.
func readMarkdown(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		switch {
		case s[i] == '\\' && i+1 < len(s) && strings.IndexByte("!\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~", s[i+1]) >= 0:
			b.WriteByte(s[i+1])
			i += 2
		case s[i] == '&' && markdownEntity.MatchString(s[i:]):
			ref := markdownEntity.FindString(s[i:])
			b.WriteString(html.UnescapeString(ref))
			i += len(ref)
		default:
			b.WriteByte(s[i])
			i++
		}
	}
	return b.String()
}

// readLink splits a Markdown line that is one inline link into the text a
// reader sees and the address it opens.
func readLink(t *testing.T, md string) (text, address string) {
	t.Helper()
	if !strings.HasPrefix(md, "[") || !strings.HasSuffix(md, ")") {
		t.Fatalf("not one link: %q", md)
	}
	cut := -1
	for i := 1; i+1 < len(md); i++ {
		if md[i] == '\\' {
			i++
			continue
		}
		if md[i] == ']' && md[i+1] == '(' {
			cut = i
			break
		}
	}
	if cut < 0 {
		t.Fatalf("no link address: %q", md)
	}
	dest := md[cut+2 : len(md)-1]
	if strings.HasPrefix(dest, "<") && strings.HasSuffix(dest, ">") {
		dest = dest[1 : len(dest)-1]
	} else if strings.ContainsFunc(dest, unicode.IsSpace) {
		t.Fatalf("bare address with spacing: %q", md)
	}
	if strings.ContainsAny(strings.ReplaceAll(dest, "\\<", ""), "<") {
		t.Fatalf("unescaped bracket in address: %q", md)
	}
	return readMarkdown(md[1:cut]), readMarkdown(dest)
}

// A link's address and words read back from the Markdown exactly as the
// sender wrote them: the platform's escapes are decoded once, and what
// Markdown would decode again is escaped (#124 review).
func TestDocumentLinkRoundTrip(t *testing.T) {
	for _, c := range []struct{ name, text, label, url string }{
		{"typed entity in address", "<https://example.com/?q=&amp;amp;|link>", "link", "https://example.com/?q=&amp;"},
		{"bare address with typed entity", "<https://example.com/?q=&amp;amp;>", "https://example.com/?q=&amp;", "https://example.com/?q=&amp;"},
		{"typed entity in both", "<https://example.com/?a=&amp;lt;x&amp;gt;|x &amp;amp; &amp;lt;y&amp;gt;>", "x &amp; &lt;y&gt;", "https://example.com/?a=&lt;x&gt;"},
		{"backslash and brackets", "<https://example.com/a\\b_(c)?q=&amp;amp;|page>", "page", "https://example.com/a\\b_(c)?q=&amp;"},
		{"plain query", "<https://example.com/a?x=1&amp;y=2|a>", "a", "https://example.com/a?x=1&y=2"},
		{"angle brackets", "<https://example.com/?q=&lt;b&gt;|b>", "b", "https://example.com/?q=<b>"},
	} {
		md, plain, e := (Hooks{}).DocumentText(context.Background(), pluginapi.Message{"ts": "1700000000.000100", "text": c.text}, nil)
		if e != nil {
			t.Fatal(c.name, e)
		}
		label, url := readLink(t, md)
		if label != c.label || url != c.url {
			t.Errorf("%s: %q reads as [%q](%q), want [%q](%q)", c.name, md, label, url, c.label, c.url)
		}
		want := c.label + " (" + c.url + ")"
		if c.label == c.url {
			want = c.url
		}
		if plain != want {
			t.Errorf("%s: plain %q, want %q", c.name, plain, want)
		}
	}

	// An address Markdown reads back as written stays bare.
	md, _, _ := (Hooks{}).DocumentText(context.Background(), pluginapi.Message{"ts": "1700000000.000100", "text": "<https://example.com/a?x=1&amp;y=2>"}, nil)
	if md != "https://example.com/a?x=1&y=2" {
		t.Errorf("bare address %q", md)
	}
}

// The thread file's title is decoded once and escaped for Markdown: the
// heading reads as the words the sender typed, never as HTML or as a
// character reference decoded a second time (#124 review).
func TestThreadFileTitleRoundTrip(t *testing.T) {
	const typed = "&lt;img src=x&gt; write &amp;amp; for an [ampersand] #1"
	const original = "<img src=x> write &amp; for an [ampersand] #1"
	snap := threadFileFixture(t)
	snap.Messages[0] = pluginapi.Message{"ts": "1700000000.000100", "user": "UFIXTURE1", "type": "message", "text": typed}
	th, e := export.Build(context.Background(), "fixture", snap, Plugin{}.Content(), "", time.Unix(1700000100, 0))
	if e != nil {
		t.Fatal(e)
	}
	md := th.Markdown()
	heading, _, _ := strings.Cut(strings.TrimPrefix(md, "# "), "\n")
	if got := readMarkdown(heading); got != original {
		t.Errorf("Markdown heading %q reads as %q, want %q", heading, got, original)
	}
	if strings.Contains(strings.ReplaceAll(heading, "\\<", ""), "<") || strings.Contains(strings.ReplaceAll(heading, "\\&", ""), "&") {
		t.Errorf("Markdown heading %q holds markup", heading)
	}
	if txt := th.Text(); !strings.HasPrefix(txt, original+"\n") {
		t.Errorf("text title:\n%s", txt)
	}
	if th.Title != "&lt;img src=x&gt; write &amp;amp; for an [ampersand] #1" {
		t.Errorf("JSON title changed: %q", th.Title)
	}
}
