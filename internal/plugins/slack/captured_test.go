package slack

import (
	"context"
	"encoding/json"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// apart lists the captured messages whose text is shown beside their blocks,
// and why. In all but the first group the text is the sender's own writing,
// which the platform keeps as sent while it parses the blocks from it.
var apart = map[string]string{
	// The sender gave a text of its own; it says something else.
	"both-different":     "the text is a different sentence",
	"both-section-block": "the text has no style marks, the block has",
	"mrk-channel-name":   "the text names the person, the blocks do not",

	// Written by the platform in a form that is not text any more.
	"link-label-specials": "a label with angle brackets is written back broken",
	"link-label-angle":    "a label with angle brackets is written back broken",
	"list-alpha-beyond":   "letters past the 30th are written as control characters",
	"section-button":      "a button is written as a word of its own",
	"mention-in-code":     "typed angle brackets around a token are written back as the token",

	// Sent as text in a spelling the blocks do not keep.
	"mrk-nested":          "bold inside italic and italic inside bold parse alike",
	"mrk-pre-inline":      "a code block typed mid-line parses onto its own line",
	"mrk-code-specials":   "a code block typed mid-line parses onto its own line",
	"mrk-pre-newlines":    "line breaks typed inside the fence are not kept",
	"mrk-quote-multi":     "a quote opened with three marks parses like any quote",
	"mrk-link-label-same": "a label that repeats the address is dropped from the blocks",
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

// Every captured message is real: posted to a workspace by a person's token
// and by an app's, then read back. For each one the written form of its
// blocks is the text the platform returned, character for character, and the
// thread file shows the message once: its blocks, without the text again. The
// few listed in apart show both, and lose nothing.
func TestCapturedMessagesShowOnce(t *testing.T) {
	once, both := 0, 0
	seen := map[string]bool{}
	for _, c := range capturedMessages(t) {
		m, text := c.Message, str(c.Message["text"])
		where := c.Case + " posted as " + c.PostedAs
		if text == "" || m["blocks"] == nil {
			t.Fatalf("%s: captured without text or blocks", where)
		}
		_, pieces, own, err := extract(m)
		if err != nil || own == 0 {
			t.Fatalf("%s: blocks render %q %v", where, pieces, err)
		}
		shown := mentionPattern.ReplaceAllString(strings.Join(pieces, "\n"), "@$1")
		got, err := (Hooks{}).Text(context.Background(), m, nil)
		if err != nil {
			t.Fatal(err)
		}
		form, ok := written(m, false)
		if alt, altOK := written(m, true); altOK && (!ok || form != text) {
			form, ok = alt, altOK
		}
		seen[c.Case] = true
		if why, listed := apart[c.Case]; listed {
			both++
			if ok && strings.TrimSpace(form) == strings.TrimSpace(text) {
				t.Errorf("%s: listed as shown apart (%s) but its blocks write its text", where, why)
			}
			if want := mentionPattern.ReplaceAllString(text, "@$1") + "\n" + shown; got != want {
				t.Errorf("%s: rendered %q, want text and blocks %q", where, got, want)
			}
			continue
		}
		once++
		// Spacing at the very end of a text sent as text is not in its blocks.
		// An escape typed as text parses to its character, so that text is
		// not what the blocks write; it is, though, exactly the piece shown.
		exact := form == text || c.Case == "mrk-trailing" && form == strings.TrimSpace(text)
		if c.Case == "mrk-amp-forms" {
			ok, exact = form != text && repeats(text, pieces[:own]), true
		}
		if !ok || !exact {
			t.Errorf("%s: blocks write\n  %q (%v), the text is\n  %q", where, form, ok, text)
			continue
		}
		if got != shown {
			t.Errorf("%s: rendered %q, want the blocks alone %q", where, got, shown)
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
	}
	var missing []string
	for _, kind := range strings.Split("rich_text_section,rich_text_preformatted,rich_text_quote,rich_text_list bullet,rich_text_list ordered,rich_text_list bullet nested,rich_text_list ordered nested,text,link,link labelled,link bare,user,channel,emoji,date,style bold,style italic,style strike,style code,section,context,header,divider", ",") {
		if kinds[kind] == 0 {
			missing = append(missing, kind)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("captured messages lack %q", missing)
	}
}
