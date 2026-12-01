package slack

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// plain joins spans into what a reader sees, one line per break.
func plain(spans []Span) string {
	var b strings.Builder
	for _, s := range spans {
		switch s.Kind {
		case "break":
			b.WriteString("\n")
		case "pre":
			b.WriteString("[" + s.Text + "]")
		default:
			b.WriteString(s.Text)
		}
	}
	return b.String()
}

// squeezed is what a reader sees without its spacing, which is all that may
// differ between a text and the blocks parsed from it (a tab, a line break
// at a code fence). A person is shown by the name the text holds beside the
// mention when the saved thread does not know them; that name is set aside.
func squeezed(spans []Span) string {
	var words []Span
	for _, s := range spans {
		if s.Kind == "mention" {
			s.Text = "@"
		}
		words = append(words, s)
	}
	return strings.Join(strings.Fields(strings.NewReplacer("[", " ", "]", " ").Replace(plain(words))), "")
}

// Show starts from the text Text shows, so every captured message keeps the
// exact-once rule of the thread file (#71, #77, #79) on the page. Where the
// message text is what the platform writes for the blocks, Show reads the
// text (see shown) and Text the blocks: the same words, once.
func TestShowUsesTheTextShownOnce(t *testing.T) {
	users := map[string]pluginapi.Message{}
	for _, c := range capturedMessages(t) {
		m := c.Message
		text, e := (Hooks{}).Text(context.Background(), m, users)
		if e != nil {
			t.Fatal(c.Case, e)
		}
		if said := mentionPattern.ReplaceAllStringFunc(said(m), func(token string) string {
			return "@" + mentionPattern.FindStringSubmatch(token)[1]
		}); said != text {
			t.Fatalf("%s: Text is not said(m): %q vs %q", c.Case, text, said)
		}
		v, e := (Hooks{}).Show(context.Background(), m, users)
		if e != nil {
			t.Fatal(c.Case, e)
		}
		if want := formatted(shown(m), users); !reflect.DeepEqual(v.Spans, want) {
			t.Fatalf("%s: Show does not render shown(m)", c.Case)
		}
		if got, want := squeezed(v.Spans), squeezed(formatted(said(m), users)); got != want {
			t.Errorf("%s: Show reads %q, Text reads %q", c.Case, got, want)
		}
		for _, s := range v.Spans {
			if s.Kind == "link" && !strings.HasPrefix(s.URL, "http") && !strings.HasPrefix(s.URL, "mailto:") {
				t.Fatalf("%s: unsafe link %q", c.Case, s.URL)
			}
			if strings.ContainsRune(s.Text, atomBase) {
				t.Fatalf("%s: placeholder leaked", c.Case)
			}
		}
	}
}

func TestFormattedReadsSlackMarkup(t *testing.T) {
	users := map[string]pluginapi.Message{"UANA": {"id": "UANA", "profile": map[string]any{"display_name": "Ana"}}}
	for _, tc := range []struct {
		in   string
		want []Span
	}{
		{"*bold* _it_ ~gone~ `x&lt;y`", []Span{{Kind: "text", Text: "bold", Bold: true}, {Kind: "text", Text: " "}, {Kind: "text", Text: "it", Italic: true}, {Kind: "text", Text: " "}, {Kind: "text", Text: "gone", Strike: true}, {Kind: "text", Text: " "}, {Kind: "code", Text: "x<y"}}},
		{"snake_case_name 2*3*4", []Span{{Kind: "text", Text: "snake_case_name 2*3*4"}}},
		{"*_both_*", []Span{{Kind: "text", Text: "both", Bold: true, Italic: true}}},
		{"hi <@UANA> and <@UOTHER> in <#CGENERAL|general> or <#CRANDOM>", []Span{{Kind: "text", Text: "hi "}, {Kind: "mention", Text: "@Ana"}, {Kind: "text", Text: " and "}, {Kind: "mention", Text: "@someone"}, {Kind: "text", Text: " in "}, {Kind: "channel", Text: "#general"}, {Kind: "text", Text: " or "}, {Kind: "channel", URL: "CRANDOM"}}},
		{"<!here> <https://example.com/a?b=1&amp;c=2|the docs> <mailto:a@example.com> <javascript:alert(1)|x>", []Span{{Kind: "mention", Text: "@here"}, {Kind: "text", Text: " "}, {Kind: "link", Text: "the docs", URL: "https://example.com/a?b=1&c=2"}, {Kind: "text", Text: " "}, {Kind: "link", Text: "a@example.com", URL: "mailto:a@example.com"}, {Kind: "text", Text: " "}, {Kind: "text", Text: "x"}}},
		{"&gt; quoted\nplain", []Span{{Kind: "text", Text: "quoted", Quote: true}, {Kind: "break"}, {Kind: "text", Text: "plain"}}},
		{"&gt;&gt;&gt; all\nof this", []Span{{Kind: "text", Text: "all", Quote: true}, {Kind: "break"}, {Kind: "text", Text: "of this", Quote: true}}},
		{"before ```a &lt; b\n*c*``` after", []Span{{Kind: "text", Text: "before "}, {Kind: "pre", Text: "a < b\n*c*"}, {Kind: "text", Text: " after"}}},
		{":thumbsup::skin-tone-3: :shipit: 10:30:45", []Span{{Kind: "emoji", Text: "👍🏼"}, {Kind: "text", Text: " "}, {Kind: "emoji", Text: ":shipit:"}, {Kind: "text", Text: " 10:30:45"}}},
		{"*unclosed and _open", []Span{{Kind: "text", Text: "*unclosed and _open"}}},
		{"*<https://example.com|bold link>*", []Span{{Kind: "link", Text: "bold link", URL: "https://example.com", Bold: true}}},
		{"own \uE001 marker", []Span{{Kind: "text", Text: "own \uFFFD marker"}}},
	} {
		if got := formatted(tc.in, users); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q:\n got %+v\nwant %+v", tc.in, got, tc.want)
		}
	}
}

func TestShowDescribesTheMessage(t *testing.T) {
	users := map[string]pluginapi.Message{
		"UANA": {"id": "UANA", "profile": map[string]any{"display_name": "Ana"}},
		"UBEN": {"id": "UBEN", "profile": map[string]any{"real_name": "Ben"}},
		"UBOT": {"id": "UBOT", "is_bot": true, "profile": map[string]any{"display_name": "Deploy Bot"}},
	}
	m := pluginapi.Message{"ts": "1.000001", "user": "UANA", "text": "see file", "edited": map[string]any{"ts": "2.000000"},
		"files":     []any{map[string]any{"id": "FPIC", "name": "shot.png", "mimetype": "image/png", "size": 2048}, map[string]any{"id": "FDOC", "name": "plan.pdf", "mimetype": "application/pdf", "size": 120000}},
		"reactions": []any{map[string]any{"name": "white_check_mark", "users": []any{"UANA", "UBEN", "UGONE"}, "count": 3}}}
	v, e := (Hooks{}).Show(context.Background(), m, users)
	if e != nil {
		t.Fatal(e)
	}
	if v.Author != "Ana" || v.Person != "UANA" || v.App || !v.Edited || plain(v.Spans) != "see file" {
		t.Fatalf("%+v", v)
	}
	if len(v.Files) != 2 || !v.Files[0].Image || v.Files[1].Image || v.Files[1].Name != "plan.pdf" || v.Files[0].Size != 2048 {
		t.Fatalf("files %+v", v.Files)
	}
	if len(v.Reactions) != 1 || v.Reactions[0].Glyph != "✅" || v.Reactions[0].Count != 3 || !reflect.DeepEqual(v.Reactions[0].Who, []string{"Ana", "Ben"}) {
		t.Fatalf("reactions %+v", v.Reactions)
	}
	bot, _ := (Hooks{}).Show(context.Background(), pluginapi.Message{"ts": "1.000002", "user": "UBOT", "text": "deployed"}, users)
	app, _ := (Hooks{}).Show(context.Background(), pluginapi.Message{"ts": "1.000003", "bot_id": "BHOOK", "subtype": "bot_message", "username": "CI", "text": "green"}, users)
	if !bot.App || bot.Author != "Deploy Bot" || !app.App || app.Author != "CI" || app.Person != "BHOOK" {
		t.Fatalf("bot %+v app %+v", bot, app)
	}
}

func TestShowFileNameIsPlainText(t *testing.T) {
	m := pluginapi.Message{"files": []any{map[string]any{"id": "FFILE", "name": "a&b.txt"}, map[string]any{"id": "FOTHER", "title": "<report>.txt"}}}
	v, err := (Hooks{}).Show(context.Background(), m, nil)
	if err != nil || len(v.Files) != 2 || v.Files[0].Name != "a&b.txt" || v.Files[1].Name != "<report>.txt" {
		t.Fatalf("files %+v, error %v", v.Files, err)
	}
}
