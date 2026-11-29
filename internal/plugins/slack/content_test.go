package slack

import (
	"context"
	"encoding/json"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"reflect"
	"strings"
	"testing"
)

func msg(raw string) pluginapi.Message {
	var m pluginapi.Message
	if e := json.Unmarshal([]byte(raw), &m); e != nil {
		panic(e)
	}
	return m
}
func TestContent(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		want      []string
		bad       bool
	}{
		{"canvas", `{"blocks":[{"type":"canvas","file_id":"FCANVAS"}]}`, []string{"canvas FCANVAS"}, false},
		{"extra canvas fields", `{"blocks":[{"type":"canvas","file_id":"F1","url":"https://example.invalid"}]}`, []string{"canvas F1"}, false},
		{"file block", `{"blocks":[{"type":"file","external_id":"x"}]}`, []string{"file x"}, false},
		{"preview", `{"attachments":[{"title":"Title","text":"Preview","image_url":"https://example.invalid","video_html":"<iframe>"}]}`, []string{"Title", "Preview"}, false},
		{"future", `{"blocks":[{"type":"future_widget","text":"<script>widget</script>","metadata":{"label":"A label"}}]}`, []string{"&lt;script&gt;widget&lt;/script&gt;", "A label"}, false},
		{"style", `{"blocks":[{"type":"text","text":"Keep","style":{"image_url":"https://example.invalid","label":"ignored","nested":{"flag":true}}}]}`, []string{"Keep"}, false},
		{"odd style", `{"blocks":[{"type":"text","text":"x","style":[]}]}`, []string{"x"}, false},
		{"list style string", `{"blocks":[{"type":"rich_text","elements":[{"type":"rich_text_list","style":"bullet","indent":0,"border":0,"elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"first"}]},{"type":"rich_text_section","elements":[{"type":"text","text":"second","style":{"bold":true}}]}]}]}]}`, []string{"• first", "• second"}, false},
		{"button style string", `{"blocks":[{"type":"actions","elements":[{"type":"button","style":"primary","text":{"type":"plain_text","text":"Review"},"url":"https://example.invalid/pr/1"}]}]}`, []string{"Review", "https://example.invalid/pr/1"}, false},
		{"bad type", `{"blocks":[{"type":[]}]}`, nil, false},
		{"bad text", `{"blocks":[{"type":"text","text":[]}]}`, nil, false},
		{"accessory", `{"blocks":[{"type":"section","accessory":{}}]}`, nil, false},
		{"bad files", `{"files":[null]}`, nil, false},
		{"bad attachments", `{"attachments":[null]}`, nil, false},
		{"null attachment fields", `{"attachments":[{"title":null,"text":"PR opened","fields":[{"title":"Repo","value":null},null]}]}`, []string{"PR opened", "Repo"}, false},
		{"too deep", `{"blocks":[{"type":"x","a":` + strings.Repeat(`{"a":`, 40) + `{}` + strings.Repeat(`}`, 40) + `}]}`, nil, true},
		{"too many", `{"blocks":[{"type":"x","a":[` + strings.TrimSuffix(strings.Repeat(`[],`, 60000), ",") + `]}]}`, nil, true},
		{"mention", `{"blocks":[{"type":"message_mention","message_ts":"100.000001","channel_id":"COTHER","url":"https://fixture.slack.com/archives/COTHER/p100000001","text":"<script> & label"}]}`, []string{"<https://fixture.slack.com/archives/COTHER/p100000001|&lt;script&gt; &amp; label>"}, false},
		{"unsafe mention", `{"blocks":[{"type":"message_mention","message_ts":"100.000001","channel_id":"COTHER","url":"javascript:alert(1)","text":"label <bait>"}]}`, []string{"label &lt;bait&gt;"}, false},
		{"bad mention", `{"blocks":[{"type":"message_mention","message_ts":"bad","channel_id":"COTHER"}]}`, []string{"Slack message"}, false},
		{"usergroup", `{"blocks":[{"type":"usergroup","usergroup_id":"SFIXTURE"}]}`, []string{"@SFIXTURE"}, false},
		{"date", `{"blocks":[{"type":"date","timestamp":1700000000,"fallback":"Fixture date"}]}`, []string{"Fixture date"}, false},
		{"user", `{"blocks":[{"type":"user","user_id":"URICH"}]}`, []string{"<@URICH>"}, false},
		{"image", `{"blocks":[{"type":"image","image_url":"https://example.invalid","alt_text":"An image"}]}`, []string{"An image"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, got, e := Content(msg(tc.raw))
			if (e != nil) != tc.bad {
				t.Fatal(e)
			}
			if !tc.bad && len(got)+len(tc.want) > 0 && !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("%#v want %#v", got, tc.want)
			}
		})
	}
}
func TestURLSafety(t *testing.T) {
	for _, u := range []string{"http://files.slack.com/a", "https://files.slack.com.evil.invalid/a", "https://user@files.slack.com/a", "https://files.slack.com:444/a", "https://files.slack.com/a#x", "https://files.slack.com/a\\b", "https://example.invalid/a"} {
		if FileURL(u) == nil {
			t.Fatal(u)
		}
	}
	if e := FileURL("https://files.slack.com/files-pri/T/FFILE"); e != nil {
		t.Fatal(e)
	}
	for _, suffix := range []string{"?", "?cid=CWRONG", "?cid=CFIXTURE&cid=CFIXTURE", "?bad=1", "?thread_ts=2.000001", "#x"} {
		if Permalink("https://fixture.slack.com/archives/CFIXTURE/p100000001"+suffix, "CFIXTURE", true) == nil {
			t.Fatal(suffix)
		}
	}
}
func TestEventNormalization(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want pluginapi.Event
	}{
		{`{"type":"reaction_added","item":{"type":"message","channel":"CFIXTURE","ts":"100.000001"}}`, pluginapi.Event{Channel: "CFIXTURE", RootTS: "100.000001", Kind: "reaction"}},
		{`{"type":"message","subtype":"message_changed","channel":"CFIXTURE","message":{"ts":"101.000001","thread_ts":"100.000001"}}`, pluginapi.Event{Channel: "CFIXTURE", RootTS: "100.000001", Kind: "message"}},
		{`{"type":"message","subtype":"message_deleted","channel":"CFIXTURE","previous_message":{"ts":"101.000001","thread_ts":"100.000001"}}`, pluginapi.Event{Channel: "CFIXTURE", RootTS: "100.000001", Kind: "message"}},
		{`{"type":"reaction_added","item":{"type":"file","channel":"CFIXTURE","ts":"100.000001"}}`, pluginapi.Event{}},
		{`{"type":"message","channel":"../escape","ts":"bad"}`, pluginapi.Event{}},
	} {
		got := Event(msg(tc.raw))
		if got != tc.want {
			t.Fatal(got, tc.want)
		}
	}
}
func TestNamesAndMentions(t *testing.T) {
	users := map[string]pluginapi.Message{"U1": msg(`{"id":"U1","name":"handle","real_name":"Top","profile":{"display_name":"Display","real_name":"Profile"}}`), "U2": msg(`{"id":"U2","name":"handle","real_name":"Top","profile":{"real_name":"Profile"}}`), "U3": msg(`{"id":"U3","name":"handle","real_name":"Top"}`), "U4": msg(`{"id":"U4","name":"handle"}`), "U5": msg(`{"id":"U5"}`), "UBAD": msg(`{"id":"UBAD","profile":{"display_name":7},"real_name":"Fallback"}`)}
	for id, want := range map[string]string{"U1": "Display", "U2": "Profile", "U3": "Top", "U4": "handle", "U5": "U5", "UBAD": "Fallback"} {
		if Name(users[id]) != want {
			t.Fatal(id, Name(users[id]))
		}
	}
	s, e := (Hooks{}).Text(context.Background(), msg(`{"text":"ask <@U1|stale> <@UNKNOWN>","attachments":[{"text":"<@U2>"}]}`), users)
	if e != nil || !strings.Contains(s, "@Display") || strings.Contains(s, "stale") || !strings.Contains(s, "@Profile") {
		t.Fatal(s, e)
	}
}

func TestRenderingNotesIncludeUnknownAndTruncatedContent(t *testing.T) {
	for _, m := range []pluginapi.Message{
		{"blocks": []any{map[string]any{"type": "future_unknown", "text": "keep me"}}},
		{"blocks": func() []any {
			out := []any{}
			for range 101 {
				out = append(out, map[string]any{"type": "section", "text": "keep"})
			}
			return out
		}()},
		{"attachments": nil},
	} {
		if renderingNote(m) == "" {
			t.Fatal("missing unrendered note")
		}
	}
}

// Live acceptance: a typed message carries its words twice, as rich text
// blocks and as a plain text copy of them, and the saved thread file showed
// every line twice. The text is left out only when the blocks are established
// to say the same; a text that says anything else is shown with the blocks.
func TestTextRendersAMessageOnce(t *testing.T) {
	users := map[string]pluginapi.Message{"UFIXTURE": msg(`{"id":"UFIXTURE","name":"fixture"}`)}
	rich := func(runs string) string {
		return `"blocks":[{"type":"rich_text","elements":[{"type":"rich_text_section","elements":[` + runs + `]}]}]`
	}
	for _, tc := range []struct{ name, raw, want string }{
		{"text only", `{"text":"very very good"}`, "very very good"},
		{"text only, escaped", `{"text":"a &lt; b &amp; c <https://example.invalid|doc>"}`, "a &lt; b &amp; c <https://example.invalid|doc>"},
		{"block only", `{` + rich(`{"type":"text","text":"only here"}`) + `}`, "only here"},
		{"block only, repeated words", `{"text":"",` + rich(`{"type":"text","text":"very "},{"type":"text","text":"very ","style":{"bold":true}},{"type":"text","text":"good"}`) + `}`, "very very good"},
		{"block only, repeated runs", `{` + rich(`{"type":"text","text":"no"},{"type":"text","text":"no"},{"type":"text","text":"no"}`) + `}`, "nonono"},
		{"repeated lines", `{"text":"ok\nok","blocks":[{"type":"rich_text","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"ok"}]},{"type":"rich_text_section","elements":[{"type":"text","text":"ok"}]}]}]}`, "ok\nok"},
		{"exact fallback", `{"text":"[ck-live8] Neo reply","blocks":[{"block_id":"K/O","elements":[{"elements":[{"text":"[ck-live8] Neo reply","type":"text"}],"type":"rich_text_section"}],"type":"rich_text"}]}`, "[ck-live8] Neo reply"},
		{"exact fallback, repeated words", `{"text":"very very good",` + rich(`{"type":"text","text":"very very good"}`) + `}`, "very very good"},
		{"fallback joins runs", `{"text":"foobar",` + rich(`{"type":"text","text":"foo"},{"type":"text","text":"bar","style":{"bold":true}}`) + `}`, "foobar"},
		{"fallback formats styles", `{"text":"*very* _very_ good",` + rich(`{"type":"text","text":"very","style":{"bold":true}},{"type":"text","text":" "},{"type":"text","text":"very","style":{"italic":true}},{"type":"text","text":" good"}`) + `}`, "*very* _very_ good"},
		{"fallback names a mention", `{"text":"ask <@UFIXTURE> now",` + rich(`{"type":"text","text":"ask "},{"type":"user","user_id":"UFIXTURE"},{"type":"text","text":" now"}`) + `}`, "ask @fixture now"},
		{"fallback labels a mention", `{"text":"ask <@UFIXTURE|stale> now",` + rich(`{"type":"text","text":"ask "},{"type":"user","user_id":"UFIXTURE"},{"type":"text","text":" now"}`) + `}`, "ask @fixture now\nask @fixture now"},
		{"code holding marks", `{"text":"run \u0060_secret_\u0060",` + rich(`{"type":"text","text":"run "},{"type":"text","text":"_secret_","style":{"code":true}}`) + `}`, "run `_secret_`"},
		{"code differs by marks", `{"text":"run \u0060_secret_\u0060",` + rich(`{"type":"text","text":"run "},{"type":"text","text":"secret","style":{"code":true}}`) + `}`, "run `_secret_`\nrun secret"},
		{"marks in text, none in blocks", `{"text":"run _secret_",` + rich(`{"type":"text","text":"run secret"}`) + `}`, "run _secret_\nrun secret"},
		{"code differs by spacing inside", `{"text":"\u0060a  b\u0060",` + rich(`{"type":"text","text":"a b","style":{"code":true}}`) + `}`, "`a  b`\na b"},
		{"text differs by spacing inside", `{"text":"a  b",` + rich(`{"type":"text","text":"a b"}`) + `}`, "a  b\na b"},
		{"text differs by spacing at the ends", `{"text":" a b \n",` + rich(`{"type":"text","text":"a b"}`) + `}`, "a b"},
		{"address differs by a mark", `{"text":"see https://x.test/a_b",` + rich(`{"type":"text","text":"see https://x.test/ab"}`) + `}`, "see https://x.test/a_b\nsee https://x.test/ab"},
		{"link differs by a mark", `{"text":"<https://x.test/a_b>",` + rich(`{"type":"link","url":"https://x.test/ab"}`) + `}`, "<https://x.test/a_b>\n<https://x.test/ab>"},
		{"styled words repeated", `{"text":"*very* *very* good",` + rich(`{"type":"text","text":"very","style":{"bold":true}},{"type":"text","text":" "},{"type":"text","text":"very","style":{"bold":true}},{"type":"text","text":" good"}`) + `}`, "*very* *very* good"},
		{"styled word missing", `{"text":"*very* good",` + rich(`{"type":"text","text":"very","style":{"bold":true}},{"type":"text","text":" "},{"type":"text","text":"very","style":{"bold":true}},{"type":"text","text":" good"}`) + `}`, "*very* good\nvery very good"},
		{"block says more than its runs", `{"text":"look","blocks":[{"type":"rich_text","title":"and more","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"look","style":{"bold":true}}]}]}]}`, "and more\nlook"},
		{"styled block says more than its runs", `{"text":"*look*","blocks":[{"type":"rich_text","title":"and more","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"look","style":{"bold":true}}]}]}]}`, "*look*\nand more\nlook"},
		{"entity differs", `{"text":"a &amp;lt; b",` + rich(`{"type":"text","text":"a < b"}`) + `}`, "a &amp;lt; b\na &lt; b"},
		{"text differs from rich text", `{"text":"New build",` + rich(`{"type":"text","text":"Build 7 passed"}`) + `}`, "New build\nBuild 7 passed"},
		{"text says more than rich text", `{"text":"Build 7 passed on main",` + rich(`{"type":"text","text":"Build 7 passed"}`) + `}`, "Build 7 passed on main\nBuild 7 passed"},
		{"text says less than rich text", `{"text":"Build 7",` + rich(`{"type":"text","text":"Build 7 passed"}`) + `}`, "Build 7\nBuild 7 passed"},
		{"text differs by a word", `{"text":"very good",` + rich(`{"type":"text","text":"very very good"}`) + `}`, "very good\nvery very good"},
		{"text differs by a link label", `{"text":"see <https://example.invalid|the plan>",` + rich(`{"type":"text","text":"see "},{"type":"link","url":"https://example.invalid","text":"the doc"}`) + `}`, "see <https://example.invalid|the plan>\nsee <https://example.invalid|the doc>"},
		{"text differs from section", `{"text":"Deploy finished: 3 services, 1 warning","blocks":[{"type":"section","text":{"type":"mrkdwn","text":"Deploy finished"}}]}`, "Deploy finished: 3 services, 1 warning\nDeploy finished"},
		{"text equals section", `{"text":"Deploy finished","blocks":[{"type":"section","text":{"type":"mrkdwn","text":"Deploy finished"}},{"type":"actions","elements":[{"type":"button","text":{"type":"plain_text","text":"Open"}}]}]}`, "Deploy finished\nOpen"},
		{"text differs from section by spacing", `{"text":"Deploy  finished","blocks":[{"type":"section","text":{"type":"mrkdwn","text":"Deploy finished"}}]}`, "Deploy  finished\nDeploy finished"},
		{"section marks are content", `{"text":"*Deploy* finished","blocks":[{"type":"section","text":{"type":"mrkdwn","text":"Deploy finished"}}]}`, "*Deploy* finished\nDeploy finished"},
		{"header, context, fields and accessory", `{"text":"Release notes for 1.2","blocks":[{"type":"header","text":{"type":"plain_text","text":"Release"}},{"type":"section","fields":[{"type":"mrkdwn","text":"Version"},{"type":"mrkdwn","text":"1.2"}],"accessory":{"type":"button","text":{"type":"plain_text","text":"Notes"}}},{"type":"context","elements":[{"type":"mrkdwn","text":"by ci"}]}]}`, "Release notes for 1.2\nRelease\nNotes\nVersion\n1.2\nby ci"},
		{"rich text with an unknown run", `{"text":"due tomorrow",` + rich(`{"type":"text","text":"due "},{"type":"date","timestamp":1700000000,"fallback":"*tomorrow*"}`) + `}`, "due tomorrow\ndue \n*tomorrow*"},
		{"rich text beside another block", `{"text":"*look*",` + strings.TrimSuffix(rich(`{"type":"text","text":"look","style":{"bold":true}}`), "]") + `,{"type":"future_widget","label":"more"}]}`, "*look*\nlook\nmore"},
		{"unknown block", `{"text":"status: green","blocks":[{"type":"future_widget","label":"status"}]}`, "status: green\nstatus"},
		{"link, emoji, channel, broadcast", `{"text":"see <https://example.invalid/a?b=1&amp;c=2|the doc> :tada: <#CFIXTURE> <!here>",` + rich(`{"type":"text","text":"see "},{"type":"link","url":"https://example.invalid/a?b=1&c=2","text":"the doc"},{"type":"text","text":" "},{"type":"emoji","name":"tada"},{"type":"text","text":" "},{"type":"channel","channel_id":"CFIXTURE"},{"type":"text","text":" "},{"type":"broadcast","range":"here"}`) + `}`, "see <https://example.invalid/a?b=1&amp;c=2|the doc> :tada: <#CFIXTURE> <!here>"},
		{"emoji skin tone", `{"text":"hi :wave::skin-tone-4:",` + rich(`{"type":"text","text":"hi "},{"type":"emoji","name":"wave","skin_tone":4}`) + `}`, "hi :wave::skin-tone-4:"},
		{"bare link", `{` + rich(`{"type":"link","url":"https://example.invalid/x"}`) + `}`, "<https://example.invalid/x>"},
		{"escaped text", `{"text":"a &lt; b &amp; c",` + rich(`{"type":"text","text":"a < b & c"}`) + `}`, "a &lt; b &amp; c"},
		{"lists", `{"text":"• first\n• first\n1. one","blocks":[{"type":"rich_text","elements":[{"type":"rich_text_list","style":"bullet","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"first"}]},{"type":"rich_text_section","elements":[{"type":"text","text":"first"}]}]},{"type":"rich_text_list","style":"ordered","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"one"}]}]}]}]}`, "• first\n• first\n1. one"},
		{"styled list", `{"text":"• *first*\n    ◦ second","blocks":[{"type":"rich_text","elements":[{"type":"rich_text_list","style":"bullet","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"first","style":{"bold":true}}]}]},{"type":"rich_text_list","style":"bullet","indent":1,"elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"second"}]}]}]}]}`, "• *first*\n    ◦ second"},
		{"nested numbering is not guessed", `{"text":"a. one","blocks":[{"type":"rich_text","elements":[{"type":"rich_text_list","style":"ordered","indent":1,"elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"one"}]}]}]}]}`, "a. one\n    1. one"},
		{"quote and code", `{"text":"&gt; said\n\u0060\u0060\u0060x := 1\u0060\u0060\u0060","blocks":[{"type":"rich_text","elements":[{"type":"rich_text_quote","elements":[{"type":"text","text":"said"}]},{"type":"rich_text_preformatted","elements":[{"type":"text","text":"x := 1"}]}]}]}`, "&gt; said\n" + "```x := 1```"},
		{"section blocks", `{"text":"summary","blocks":[{"type":"section","text":{"type":"mrkdwn","text":"summary"}},{"type":"section","text":{"type":"mrkdwn","text":"summary"}},{"type":"section","text":{"type":"mrkdwn","text":"details"}}]}`, "summary\nsummary\ndetails"},
		{"blocks that render nothing", `{"text":"kept","blocks":[{"type":"divider"},{"type":"rich_text","elements":[]}]}`, "kept"},
		{"files", `{"text":"the report","files":[{"id":"FFIXTURE","name":"report.pdf","title":"the report"}]}`, "the report"},
		{"files and blocks", `{"text":"the report","files":[{"id":"FFIXTURE","name":"report.pdf"}],` + rich(`{"type":"text","text":"the report"}`) + `}`, "the report"},
		{"attachment", `{"text":"deploy done","attachments":[{"title":"Build 7","text":"deploy done","fallback":"Build 7: deploy done","footer":"ci"}]}`, "deploy done\nBuild 7\ndeploy done\nBuild 7: deploy done\nci"},
		{"attachment fallback says more than the title", `{"attachments":[{"title":"Build 7","fallback":"Build 7 failed on main: 3 tests"}]}`, "Build 7\nBuild 7 failed on main: 3 tests"},
		{"attachment fallback equals the title", `{"attachments":[{"title":"Build 7","text":"deploy done","fallback":" Build 7\n"}]}`, "Build 7\ndeploy done"},
		{"attachment fallback differs by spacing inside", `{"attachments":[{"title":"Build 7","text":"deploy done","fallback":"Build  7"}]}`, "Build 7\ndeploy done\nBuild  7"},
		{"attachment fallback differs by a mark", `{"attachments":[{"title":"Build 7","text":"see /ab","fallback":"see /a_b"}]}`, "Build 7\nsee /ab\nsee /a_b"},
		{"attachment fallback equals all of it", `{"attachments":[{"title":"Build 7","text":"deploy done","fallback":"Build 7\ndeploy done"}]}`, "Build 7\ndeploy done"},
		{"attachment fallback inside the title", `{"attachments":[{"title":"Build 7 passed","fallback":"Build 7"}]}`, "Build 7 passed\nBuild 7"},
		{"attachment fallback only", `{"text":"","attachments":[{"fallback":"same"},{"fallback":"same"}]}`, "same\nsame"},
		{"attachment with blocks", `{"text":"look",` + rich(`{"type":"text","text":"look"}`) + `,"attachments":[{"fallback":"[no preview available]","blocks":[{"type":"section","text":{"type":"mrkdwn","text":"look"}}]}]}`, "look\nlook\n[no preview available]"},
		{"inside a word", `{"text":"restart the cart","attachments":[{"title":"art"}]}`, "restart the cart\nart"},
		{"edited", `{"text":"very very good (fixed)","edited":{"user":"UFIXTURE","ts":"100.000002"},` + rich(`{"type":"text","text":"very very good (fixed)"}`) + `}`, "very very good (fixed)"},
		{"unreadable blocks", `{"text":"whole text","blocks":[{"type":"section","text":{"type":"mrkdwn","text":"part"}},{"type":"x","a":` + strings.Repeat(`{"a":`, 40) + `{}` + strings.Repeat(`}`, 40) + `}]}`, "whole text\npart\n[unrendered: invalid content: message content is nested deeper than 32 levels]"},
	} {
		got, e := (Hooks{}).Text(context.Background(), msg(tc.raw), users)
		if e != nil || got != tc.want {
			t.Errorf("%s: got %q want %q (%v)", tc.name, got, tc.want, e)
		}
	}
}
