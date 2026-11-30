package slack

import (
	"context"
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// apart lists the captured messages whose text is shown beside their blocks,
// and why. In all but the first group the text is the sender's own writing,
// which the platform keeps as sent while it parses the blocks from it.
var apart = map[string]string{
	// The sender gave a text of its own; it says something else.
	"both-different":     "the text is a different sentence",
	"both-section-block": "the text has no style marks, the block has",

	// Written by the platform in a form that is not text any more.
	"link-label-specials": "a label with angle brackets is written back broken",
	"link-label-angle":    "a label with angle brackets is written back broken",
	"list-alpha-beyond":   "letters past the 30th are written as control characters",
	"section-button":      "a button is written as a word of its own",
	"mention-in-code":     "typed angle brackets around a token are written back as the token",

	// Sent as text in a spelling the blocks do not keep.
	"mrk-nested":          "bold inside italic and italic inside bold parse alike",
	"mrk-quote-multi":     "a quote opened with three marks parses like any quote",
	"mrk-link-label-same": "a label that repeats the address is dropped from the blocks",
}

// retabbed lists the captured messages sent as text with tabs, whose blocks
// hold four spaces for each. They are shown once, from their blocks.
var retabbed = map[string]bool{
	"mrk-fence-indent": true,
	"mrk-tab-code":     true,
	"mrk-tab-plain":    true,
}

// respaced lists the captured messages sent as text whose blocks hold the
// same writing with another line break right at a code fence, typed on a
// line of its own or in the middle of one. They are shown once, from their
// blocks.
var respaced = map[string]bool{
	"mrk-pre-inline":    true,
	"mrk-code-specials": true,
	"mrk-pre-newlines":  true,
	"mrk-fence-lines":   true,
	"mrk-fence-blank":   true,
	"mrk-fence-first":   true,
	"mrk-fence-two":     true,
}

type capturedMessage struct {
	Case     string            `json:"case"`
	PostedAs string            `json:"posted_as"`
	Message  pluginapi.Message `json:"message"`
}

func capturedMessages(t *testing.T) []capturedMessage {
	t.Helper()
	raw, err := os.ReadFile("../../../testdata/slack/captured/messages.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Messages []capturedMessage `json:"messages"`
	}
	if err = json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Messages) < 300 {
		t.Fatalf("captured messages: %d", len(file.Messages))
	}
	return file.Messages
}

// What follows reads a message on its own, without any of the code under
// test: it lists the words, addresses and mentions a reader is shown. The
// thread file is then held to those lists.
//
// A word is listed letter by letter. Style marks fall inside words
// ("un*bold*ed" is three runs in the blocks and one word to a reader), so
// only letters compare alike however a word is cut up. An address and a
// mention are each listed whole.

var (
	oracleToken   = regexp.MustCompile(`<([^<>]*)>`)
	oracleNamed   = regexp.MustCompile(`(^|[^<A-Za-z0-9])@([UW][A-Z0-9]+)`)
	oracleMention = regexp.MustCompile(`^@([UW][A-Z0-9]+)(?:\|.*)?$`)
	oracleEntity  = strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">")
)

// oraclePlain undoes the escaping of the three reserved characters, however
// many times over a text carries it: a block keeps an address as it was sent
// and the text escapes it again, and to a reader both are the one address.
func oraclePlain(s string) string {
	for {
		next := oracleEntity.Replace(s)
		if next == s {
			return s
		}
		s = next
	}
}

// oracleWords lists the letters, digits and pictographs of plain writing,
// list bullets among them. Punctuation, style marks and spacing are not
// listed.
func oracleWords(s string) []string {
	var out []string
	for _, r := range oraclePlain(s) {
		if unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) || unicode.Is(unicode.So, r) {
			out = append(out, string(r))
		}
	}
	return out
}

// oracleText lists what a text in the platform's own writing shows: its
// words, and for each token in angle brackets the address it links to and
// the words it is shown by. Of a date that is its link and its words (not
// the moment and format it is computed from); of a mention the person (not
// the name written beside it, which is shown from the person's record).
func oracleText(s string) []string {
	var out []string
	plain := func(s string) { out = append(out, oracleWords(s)...) }
	// A thread file entry shows a mention as an at sign and the person.
	s = oracleNamed.ReplaceAllString(s, "${1}<@${2}>")
	at := 0
	for _, hit := range oracleToken.FindAllStringSubmatchIndex(s, -1) {
		plain(s[at:hit[0]])
		at = hit[1]
		body := s[hit[2]:hit[3]]
		target, shown, labelled := strings.Cut(body, "|")
		switch {
		case oracleMention.MatchString(body):
			out = append(out, oracleMention.FindStringSubmatch(body)[1])
		case strings.HasPrefix(target, "!date^"):
			if parts := strings.Split(target, "^"); len(parts) > 3 {
				out = append(out, oraclePlain(parts[3]))
			}
			plain(shown)
		case strings.HasPrefix(target, "#"), strings.HasPrefix(target, "!"):
			plain(strings.TrimPrefix(target, "!subteam^"))
			plain(shown)
		case strings.Contains(target, ":") && !strings.ContainsAny(target, " \n"):
			// A label that only repeats its address says nothing more.
			out = append(out, oraclePlain(target))
			if labelled && oraclePlain(shown) != oraclePlain(target) {
				plain(shown)
			}
		default:
			// Angle brackets around anything else are just writing.
			plain(body)
		}
	}
	plain(s[at:])
	return out
}

// oracleBlocks lists what the raw blocks hold, in reading order: of every
// element its address, then its words. The text of a text object is in the
// platform's writing; every other text field is plain.
func oracleBlocks(v any) []string {
	var out []string
	switch n := v.(type) {
	case []any:
		for _, v := range n {
			out = append(out, oracleBlocks(v)...)
		}
	case map[string]any:
		address, linked := n["url"].(string)
		if linked {
			out = append(out, oraclePlain(address))
		}
		for _, k := range []string{"text", "name", "user_id", "channel_id", "usergroup_id", "range", "fallback", "alt_text", "title", "label", "description"} {
			s, ok := n[k].(string)
			if !ok || k == "text" && linked && oraclePlain(s) == oraclePlain(address) {
				continue
			}
			if kind := n["type"]; k == "user_id" {
				out = append(out, s)
			} else if k == "text" && (kind == "mrkdwn" || kind == "plain_text") {
				out = append(out, oracleText(s)...)
			} else {
				// Plain writing, as an entry shows it: reserved characters
				// escaped, so that typed angle brackets stay writing.
				out = append(out, oracleText(strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s))...)
			}
		}
		first := []string{"text", "elements", "fields", "accessory"}
		keys := []string{}
		for k := range n {
			if k != "style" && !slices.Contains(first, k) {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range append(first, keys...) {
			switch n[k].(type) {
			case map[string]any, []any:
				out = append(out, oracleBlocks(n[k])...)
			}
		}
	}
	return out
}

// oracleAttachments lists the words of the attachments: their parts, and
// apart from those their plain copies.
func oracleAttachments(m pluginapi.Message) (parts, copies []string) {
	list, _ := m["attachments"].([]any)
	for _, v := range list {
		a, _ := v.(map[string]any)
		for _, k := range []string{"pretext", "author_name", "title", "text"} {
			parts = append(parts, oracleText(str(a[k]))...)
		}
		fields, _ := a["fields"].([]any)
		for _, f := range fields {
			fm, _ := f.(map[string]any)
			parts = append(parts, oracleText(str(fm["title"]))...)
			parts = append(parts, oracleText(str(fm["value"]))...)
		}
		copies = append(copies, oracleText(str(a["fallback"]))...)
		parts = append(parts, oracleBlocks(a["blocks"])...)
		parts = append(parts, oracleText(str(a["footer"]))...)
	}
	return parts, copies
}

// within reports the first of want that is not found, in order, in got.
func within(want, got []string) (string, bool) {
	at := 0
	for _, w := range want {
		for at < len(got) && got[at] != w {
			at++
		}
		if at == len(got) {
			return w, false
		}
		at++
	}
	return "", true
}

func sorted(s []string) []string {
	out := slices.Clone(s)
	sort.Strings(out)
	return out
}

// Every captured message is real: posted to a workspace by a person's token
// and by an app's, then read back. Its thread file entry is checked against
// the message itself, read by the oracle above and not by the renderer:
//
//   - every word, address and mention of the message text is in the entry,
//     in the order of the text;
//   - every word, address and mention held in the raw blocks is in it, in
//     reading order, followed by those of the attachments;
//   - the text is not in it twice;
//   - the entry holds exactly what the message says, each letter, address
//     and mention as often as the message has it: shown once. Only the few
//     listed in apart hold the text and the blocks both.
func TestCapturedMessagesLoseNothingAndShowOnce(t *testing.T) {
	once, both := 0, 0
	seen := map[string]bool{}
	for _, c := range capturedMessages(t) {
		m, text := c.Message, str(c.Message["text"])
		where := c.Case + " posted as " + c.PostedAs
		if text == "" || m["blocks"] == nil {
			t.Fatalf("%s: captured without text or blocks", where)
		}
		got, err := (Hooks{}).Text(context.Background(), m, nil)
		if err != nil {
			t.Fatal(err)
		}
		entry := oracleText(got)
		said := oracleText(text)
		held := oracleBlocks(m["blocks"])
		parts, copies := oracleAttachments(m)
		if len(said) == 0 || len(held) == 0 {
			t.Fatalf("%s: the oracle reads nothing from %q", where, text)
		}
		if lost, ok := within(said, entry); !ok {
			t.Errorf("%s: %q of the text is lost from\n  %q", where, lost, got)
		}
		if lost, ok := within(append(slices.Clone(held), parts...), entry); !ok {
			t.Errorf("%s: %q of the blocks and attachments is lost from\n  %q", where, lost, got)
		}
		if lost, ok := within(sorted(copies), sorted(entry)); !ok {
			t.Errorf("%s: %q of an attachment's plain copy is lost from\n  %q", where, lost, got)
		}
		// The text as an entry shows it: a mention by the person alone.
		shown := strings.TrimSpace(mentionPattern.ReplaceAllString(text, "@$1"))
		if n := strings.Count(got, shown); n > 1 && !(n == 2 && apart[c.Case] != "") {
			t.Errorf("%s: the text is in the entry %d times:\n  %q", where, n, got)
		}
		seen[c.Case] = true
		all := append(slices.Clone(said), append(parts, copies...)...)
		single := slices.Equal(sorted(entry), sorted(all))
		_, double := within(sorted(append(slices.Clone(all), held...)), sorted(entry))
		if why, listed := apart[c.Case]; listed {
			both++
			if single || !double {
				t.Errorf("%s: listed as shown apart (%s) but shown as\n  %q", where, why, got)
			}
			continue
		}
		once++
		if !single {
			t.Errorf("%s: not shown once: the message says\n  %q, the entry\n  %q", where, strings.Join(all, ""), strings.Join(entry, ""))
		}
	}
	for name := range apart {
		if !seen[name] {
			t.Errorf("apart lists %s, which is not captured", name)
		}
	}
	t.Logf("captured: %d of %d messages shown once (%.1f%%), %d shown with their text", once, once+both, 100*float64(once)/float64(once+both), both)
	if once < 270 {
		t.Fatalf("only %d captured messages shown once", once)
	}
}

// The text of each captured message is the written form of its blocks,
// character for character: the rule the renderer leaves a text out by is
// read off the platform's own output, not assumed.
func TestCapturedTextIsWrittenFromBlocks(t *testing.T) {
	for _, c := range capturedMessages(t) {
		m, text := c.Message, str(c.Message["text"])
		where := c.Case + " posted as " + c.PostedAs
		form, ok := written(m, false)
		if alt, altOK := written(m, true); altOK && (!ok || form != text) {
			form, ok = alt, altOK
		}
		if why, listed := apart[c.Case]; listed {
			if ok && strings.TrimSpace(form) == strings.TrimSpace(text) {
				t.Errorf("%s: listed as shown apart (%s) but its blocks write its text", where, why)
			}
			continue
		}
		switch c.Case {
		case "mrk-trailing":
			// Spacing at the very end of a text sent as text is not in its blocks.
			text = strings.TrimSpace(text)
		case "mrk-amp-forms":
			// An escape typed as text parses to its character, so the text is
			// not what the blocks write; it is, though, a piece they show.
			continue
		case "mrk-channel-name":
			// A name typed beside a mention is kept in the text alone.
			text = mentionPattern.ReplaceAllString(text, "<@$1>")
		}
		if respaced[c.Case] || retabbed[c.Case] {
			// Sent as text with spacing the blocks lay out anew: the same
			// writing, and not character for character the same.
			if !ok || form == text || !writes(m, text) {
				t.Errorf("%s: listed as respaced, but blocks write\n  %q (%v), the text is\n  %q", where, form, ok, text)
			}
			continue
		}
		if !ok || form != text {
			t.Errorf("%s: blocks write\n  %q (%v), the text is\n  %q", where, form, ok, text)
		}
	}
}

// Thread file entries written out by hand for one captured message of each
// kind, as a reader should see them. Both postings of a case, by a person
// and by an app, read the same.
func TestCapturedMessagesReadAsExpected(t *testing.T) {
	users := map[string]pluginapi.Message{"UFIXTURE2": {"id": "UFIXTURE2", "name": "ada"}}
	want := map[string]string{
		"styles-each":            "bold and italic and strike and code",
		"link-label":             "read <https://example.com/doc|the doc> now",
		"date":                   "at Nov 14 2023 and <https://example.com/d|then>",
		"mrk-date":               "Nov 14 2023",
		"mention-user":           "hi @UFIXTURE1 and @ada",
		"mrk-channel-name":       "<#CFIXTURE1> and @ada",
		"list-nested-ordered":    "1. a\n2. b\n    a. c\n    b. d\n        i. e\n        ii. f\n            1. g\n3. h",
		"quote-multiline":        "&gt; line one\n&gt; line two\n&gt; \n&gt; line four",
		"pre-multiline":          "```func f() {\n\treturn 1\n}\n\n// end```",
		"mixed-all":              "Plan for today:\n1. ship v1\n2. tell @ada\n&gt; no rush\n```make test```\ndone :tada:",
		"section-fields":         "Deploy\n*Env*\nprod\nStatus ok",
		"header-section-divider": "Release notes\nline one\nline two",
		"attachment-legacy":      "with attachment\nTitle\nattachment *body*\nfallback words",
		// Sent as text; the blocks parsed from it are shown, and only they.
		"mrk-pre-newlines": "intro\n```x := 1```\noutro",
		"mrk-pre-inline":   "before \n```code```\n after",
		"mrk-fence-lines":  "code block\n```func main() {\n    fmt.Println(\"a &lt; b &amp;&amp; c &gt; d\")\n}```\n&gt; quoted line\nrepeat repeat\nrepeat repeat",
		"mrk-fence-two":    "first:\n```a := 1```\nsecond:\n```b := 2```",
		// A tab typed in a text is shown as the blocks hold it: four spaces.
		"mrk-fence-indent": "steps\n```  indented\n    by tab```\nend",
		"mrk-tab-code":     "tabs\n```    one tab\n        two tabs\na    mid tab\nabc    mid three```\nend",
		"mrk-tab-plain":    "tab outside code a    b",
		// An address keeps its one escaping, in a label and bare.
		"mrk-link-query": "see <https://example.com/spec?a=1&amp;b=2|the spec> and <https://example.com/q?x=1&amp;y=2> now",
		// Shown with its text: the word "button" is in the text alone.
		"section-button": "Approve? Yes button\nApprove?\nYes",
	}
	found := map[string]int{}
	for _, c := range capturedMessages(t) {
		expected, ok := want[c.Case]
		if !ok {
			continue
		}
		found[c.Case]++
		got, err := (Hooks{}).Text(context.Background(), c.Message, users)
		if err != nil || got != expected {
			t.Errorf("%s posted as %s: rendered\n  %q, want\n  %q (%v)", c.Case, c.PostedAs, got, expected, err)
		}
	}
	for name := range want {
		if found[name] != 2 {
			t.Errorf("%s: captured %d times, want 2", name, found[name])
		}
	}
}

// A text repeats its blocks when it differs from what they write by one line
// break right at a code fence the blocks hold, or by spacing at its ends.
// Any other difference keeps the text beside the blocks: both are shown.
func TestTextBesideCodeFenceIsKeptUnlessOnlyTheFenceLineBreakDiffers(t *testing.T) {
	section := func(s string) string {
		return `{"type":"rich_text_section","elements":[{"type":"text","text":` + strconv.Quote(s) + `}]}`
	}
	pre := func(s string) string {
		return `{"type":"rich_text_preformatted","elements":[{"type":"text","text":` + strconv.Quote(s) + `}]}`
	}
	quotedPre := func(s string) string {
		return `{"type":"rich_text_preformatted","border":1,"elements":[{"type":"text","text":` + strconv.Quote(s) + `}]}`
	}
	for _, tc := range []struct {
		name     string
		text     string
		elements []string
		once     bool
	}{
		{"as written", "intro\n```x := 1```\noutro", []string{section("intro"), pre("x := 1"), section("outro")}, true},
		{"fence on its own lines", "intro\n```\nx := 1\n```\noutro", []string{section("intro"), pre("x := 1\n"), section("outro")}, true},
		{"fence within a line", "before ```code``` after", []string{section("before "), pre("code"), section(" after")}, true},
		{"fence against the words", "before```code```after", []string{section("before"), pre("code"), section("after")}, true},
		{"blank lines around", "a\n\n```\nx\n```\n\nb", []string{section("a\n\n"), pre("x\n"), section("\n\nb")}, true},
		{"spacing at the ends", "  ```\nx\n```\n", []string{pre("x\n")}, true},
		{"two fences", "```\na\n``` ```b```", []string{pre("a\n"), section(" "), pre("b")}, true},

		{"tab in the code", "```\n\tx\n\t\ty\na\tb\n```", []string{pre("    x\n        y\na    b\n")}, true},
		{"tab outside the code", "a\tb\n```x```", []string{section("a    b"), pre("x")}, true},
		{"tab kept by the blocks", "a\tb", []string{section("a\tb")}, true},
		{"tab as three spaces", "```\tx```", []string{pre("   x")}, false},
		{"tab as five spaces", "```\tx```", []string{pre("     x")}, false},
		{"four spaces where the blocks hold a tab", "```    x```", []string{pre("\tx")}, false},
		{"some tabs kept by the blocks", "```\tx\n\ty```", []string{pre("\tx\n    y")}, false},

		{"first line indented", "```  x```", []string{pre("x")}, false},
		{"first line indented below the fence", "```\n  x\n```", []string{pre("x\n")}, false},
		{"first line indented in the blocks", "```x```", []string{pre("  x")}, false},
		{"spacing inside the code", "```\na  b\n```", []string{pre("a b\n")}, false},
		{"line break inside the code", "```a\n\nb```", []string{pre("a\nb")}, false},
		{"spacing before the closing fence", "```x ```", []string{pre("x")}, false},
		{"line break before the closing fence", "```x\n```", []string{pre("x")}, false},
		{"two line breaks past the opening fence", "```\n\nx```", []string{pre("x")}, false},
		{"space past the opening fence", "``` \nx```", []string{pre("x")}, false},
		{"space before a fence", "a ```x```", []string{section("a"), pre("x")}, false},
		{"two line breaks before a fence", "a\n\n```x```", []string{section("a"), pre("x")}, false},
		{"space after a fence", "```x``` b", []string{pre("x"), section("b")}, false},
		{"two line breaks after a fence", "```x```\n\nb", []string{pre("x"), section("b")}, false},
		{"backticks in plain text", "use ``` here", []string{section("use\n```\nhere")}, false},
		{"backticks in plain text, spaced", "use  ```  here", []string{section("use ``` here")}, false},
		{"backticks in plain text, closed up", "use```here", []string{section("use ``` here")}, false},
		{"backticks in plain text beside a fence", "a ```\n```x```", []string{section("a ```"), pre("x")}, true},
		{"backticks in plain text beside a fence, respaced", "a```\n```x```", []string{section("a ```"), pre("x")}, false},
		{"backticks inside the code", "```a\n```\nb```", []string{pre("a ``` b")}, false},
		{"quoted fence", "&gt; ```\n&gt; x```", []string{quotedPre("x")}, false},
		{"other words", "```x```\nb", []string{pre("x"), section("c")}, false},
	} {
		m := msg(`{"text":` + strconv.Quote(tc.text) + `,"blocks":[{"type":"rich_text","elements":[` + strings.Join(tc.elements, ",") + `]}]}`)
		form, ok := written(m, false)
		if !ok {
			t.Fatalf("%s: the blocks are not written", tc.name)
		}
		if got := writes(m, tc.text); got != tc.once {
			t.Errorf("%s: writes(%q) against %q: %v, want %v", tc.name, tc.text, form, got, tc.once)
		}
		got, err := (Hooks{}).Text(context.Background(), m, nil)
		if err != nil {
			t.Fatal(err)
		}
		alone, err := (Hooks{}).Text(context.Background(), msg(`{"blocks":[{"type":"rich_text","elements":[`+strings.Join(tc.elements, ",")+`]}]}`), nil)
		if err != nil {
			t.Fatal(err)
		}
		if both := got != alone && strings.Contains(got, strings.TrimSpace(tc.text)); both == tc.once || tc.once && got != alone {
			t.Errorf("%s: shown as\n  %q, the blocks alone as\n  %q; text kept beside them: %v, want %v", tc.name, got, alone, both, !tc.once)
		}
	}
}

// A gap in a second block lies past the first block and the space between.
func TestFenceGapsAcrossBlocks(t *testing.T) {
	m := msg(`{"blocks":[{"type":"header","text":{"type":"plain_text","text":"Title"}},{"type":"divider"},{"type":"rich_text","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"a"}]},{"type":"rich_text_preformatted","elements":[{"type":"text","text":"x\n"}]}]}]}`)
	if form, _ := written(m, false); form != "Title a\n```x\n```" {
		t.Fatalf("written %q", form)
	}
	for text, want := range map[string]bool{"Title a\n```\nx\n```": true, "Title a ```x\n```": false, "Title a```\nx\n```": true, "Title\na\n```x\n```": false} {
		if got := writes(m, text); got != want {
			t.Errorf("writes(%q): %v, want %v", text, got, want)
		}
	}
}

// The oracle is itself held to hand-written readings, so that a fault in it
// cannot pass for a faithful thread file.
func TestCapturedOracleReads(t *testing.T) {
	for _, tc := range []struct{ text, want string }{
		{"un*bold*ed and _it_ `c`", "u n b o l d e d a n d i t c"},
		{"a &lt;b&gt; &amp; &amp;amp; c", "a b c"},
		{"go <https://example.com/a?b=1&amp;c=2|doc> on", "g o https://example.com/a?b=1&c=2 d o c o n"},
		{"<https://example.com/x> <https://example.com/y|https://example.com/y>", "https://example.com/x https://example.com/y"},
		{"<mailto:a@example.com|me>", "mailto:a@example.com m e"},
		{"hi <@UFIXTURE1> <@UFIXTURE2|stale> @UFIXTURE1", "h i UFIXTURE1 UFIXTURE2 UFIXTURE1"},
		{"<#CFIXTURE1|gen> <!here> <!subteam^SF1>", "C F I X T U R E 1 g e n h e r e S F 1"},
		{"at <!date^1700000000^{date_num} {time}|Nov 14> or <!date^1700000000^{date_short}^https://example.com/d|then>", "a t N o v 1 4 o r https://example.com/d t h e n"},
		{"1. one\n    ◦ :+1: ✅ 你好", "1 o n e ◦ 1 ✅ 你 好"},
	} {
		if got := strings.Join(oracleText(tc.text), " "); got != tc.want {
			t.Errorf("oracleText(%q) = %q, want %q", tc.text, got, tc.want)
		}
	}
	var blocks any
	raw := `[{"type":"rich_text","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"a <b> ","style":{"bold":true}},{"type":"link","url":"https://example.com/l","text":"label"},{"type":"date","timestamp":1,"format":"{date}","url":"https://example.com/d","fallback":"then"},{"type":"user","user_id":"UFIXTURE1"},{"type":"emoji","name":"tada","unicode":"1f389"}]}]},{"type":"section","text":{"type":"mrkdwn","text":"*s* <https://example.com/s|t>"},"fields":[{"type":"plain_text","text":"f"}],"accessory":{"type":"button","text":{"type":"plain_text","text":"Yes"},"value":"v1"}}]`
	if err := json.Unmarshal([]byte(raw), &blocks); err != nil {
		t.Fatal(err)
	}
	want := "a b https://example.com/l l a b e l https://example.com/d t h e n UFIXTURE1 t a d a s https://example.com/s t f Y e s"
	if got := strings.Join(oracleBlocks(blocks), " "); got != want {
		t.Errorf("oracleBlocks = %q, want %q", got, want)
	}
	if lost, ok := within([]string{"a", "b", "b"}, []string{"a", "x", "b"}); ok || lost != "b" {
		t.Errorf("within finds a word that is there once twice")
	}
}

// The kinds of formatting the captured messages cover, so that the set is
// not thinned out unnoticed.
func TestCapturedMessagesCover(t *testing.T) {
	kinds := map[string]int{}
	var walk func(any)
	walk = func(v any) {
		switch n := v.(type) {
		case []any:
			for _, v := range n {
				walk(v)
			}
		case map[string]any:
			kind := str(n["type"])
			if kind == "rich_text_list" {
				kind += " " + str(n["style"])
				if indent, _ := integer(n["indent"]); indent > 0 {
					kind += " nested"
				}
			}
			kinds[kind]++
			if style, ok := n["style"].(map[string]any); ok {
				for k, on := range style {
					if on == true {
						kinds["style "+k]++
					}
				}
			}
			if kind == "link" {
				if _, labelled := n["text"]; labelled {
					kinds["link labelled"]++
				} else {
					kinds["link bare"]++
				}
			}
			for _, v := range n {
				walk(v)
			}
		}
	}
	for _, c := range capturedMessages(t) {
		walk(c.Message["blocks"])
		if c.Message["attachments"] != nil {
			kinds["attachment"]++
		}
	}
	var missing []string
	for _, kind := range strings.Split("rich_text_section,rich_text_preformatted,rich_text_quote,rich_text_list bullet,rich_text_list ordered,rich_text_list bullet nested,rich_text_list ordered nested,text,link,link labelled,link bare,user,channel,emoji,date,style bold,style italic,style strike,style code,section,context,header,divider,attachment", ",") {
		if kinds[kind] == 0 {
			missing = append(missing, kind)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("captured messages lack %q", missing)
	}
}
