package slack

import (
	"context"
	"encoding/json"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"reflect"
	"strconv"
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
		{"fallback formats styles", `{"text":"*very* _very_ good",` + rich(`{"type":"text","text":"very","style":{"bold":true}},{"type":"text","text":" "},{"type":"text","text":"very","style":{"italic":true}},{"type":"text","text":" good"}`) + `}`, "very very good"},
		{"fallback names a mention", `{"text":"ask <@UFIXTURE> now",` + rich(`{"type":"text","text":"ask "},{"type":"user","user_id":"UFIXTURE"},{"type":"text","text":" now"}`) + `}`, "ask @fixture now"},
		{"fallback labels a mention", `{"text":"ask <@UFIXTURE|stale> now",` + rich(`{"type":"text","text":"ask "},{"type":"user","user_id":"UFIXTURE"},{"type":"text","text":" now"}`) + `}`, "ask @fixture now"},
		{"code holding marks", `{"text":"run \u0060_secret_\u0060",` + rich(`{"type":"text","text":"run "},{"type":"text","text":"_secret_","style":{"code":true}}`) + `}`, "run _secret_"},
		{"code differs by marks", `{"text":"run \u0060_secret_\u0060",` + rich(`{"type":"text","text":"run "},{"type":"text","text":"secret","style":{"code":true}}`) + `}`, "run `_secret_`\nrun secret"},
		{"marks in text, none in blocks", `{"text":"run _secret_",` + rich(`{"type":"text","text":"run secret"}`) + `}`, "run _secret_\nrun secret"},
		{"code differs by spacing inside", `{"text":"\u0060a  b\u0060",` + rich(`{"type":"text","text":"a b","style":{"code":true}}`) + `}`, "`a  b`\na b"},
		{"text differs by spacing inside", `{"text":"a  b",` + rich(`{"type":"text","text":"a b"}`) + `}`, "a  b\na b"},
		{"text differs by spacing at the ends", `{"text":" a b \n",` + rich(`{"type":"text","text":"a b"}`) + `}`, "a b"},
		{"address differs by a mark", `{"text":"see https://x.test/a_b",` + rich(`{"type":"text","text":"see https://x.test/ab"}`) + `}`, "see https://x.test/a_b\nsee https://x.test/ab"},
		{"link differs by a mark", `{"text":"<https://x.test/a_b>",` + rich(`{"type":"link","url":"https://x.test/ab"}`) + `}`, "<https://x.test/a_b>\n<https://x.test/ab>"},
		{"styled words repeated", `{"text":"*very* *very* good",` + rich(`{"type":"text","text":"very","style":{"bold":true}},{"type":"text","text":" "},{"type":"text","text":"very","style":{"bold":true}},{"type":"text","text":" good"}`) + `}`, "very very good"},
		{"styled word missing", `{"text":"*very* good",` + rich(`{"type":"text","text":"very","style":{"bold":true}},{"type":"text","text":" "},{"type":"text","text":"very","style":{"bold":true}},{"type":"text","text":" good"}`) + `}`, "*very* good\nvery very good"},
		{"block says more than its runs", `{"text":"look","blocks":[{"type":"rich_text","title":"and more","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"look","style":{"bold":true}}]}]}]}`, "look\nand more\nlook"},
		{"styled block says more than its runs", `{"text":"*look*","blocks":[{"type":"rich_text","title":"and more","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"look","style":{"bold":true}}]}]}]}`, "*look*\nand more\nlook"},
		{"entity differs", `{"text":"a &amp;lt; b",` + rich(`{"type":"text","text":"a < b"}`) + `}`, "a &amp;lt; b\na &lt; b"},
		{"text differs from rich text", `{"text":"New build",` + rich(`{"type":"text","text":"Build 7 passed"}`) + `}`, "New build\nBuild 7 passed"},
		{"text says more than rich text", `{"text":"Build 7 passed on main",` + rich(`{"type":"text","text":"Build 7 passed"}`) + `}`, "Build 7 passed on main\nBuild 7 passed"},
		{"text says less than rich text", `{"text":"Build 7",` + rich(`{"type":"text","text":"Build 7 passed"}`) + `}`, "Build 7\nBuild 7 passed"},
		{"text differs by a word", `{"text":"very good",` + rich(`{"type":"text","text":"very very good"}`) + `}`, "very good\nvery very good"},
		{"text differs by a link label", `{"text":"see <https://example.invalid|the plan>",` + rich(`{"type":"text","text":"see "},{"type":"link","url":"https://example.invalid","text":"the doc"}`) + `}`, "see <https://example.invalid|the plan>\nsee <https://example.invalid|the doc>"},
		{"text differs from section", `{"text":"Deploy finished: 3 services, 1 warning","blocks":[{"type":"section","text":{"type":"mrkdwn","text":"Deploy finished"}}]}`, "Deploy finished: 3 services, 1 warning\nDeploy finished"},
		{"text equals section", `{"text":"Deploy finished","blocks":[{"type":"section","text":{"type":"mrkdwn","text":"Deploy finished"}},{"type":"actions","elements":[{"type":"button","text":{"type":"plain_text","text":"Open"}}]}]}`, "Deploy finished\nDeploy finished\nOpen"},
		{"text differs from section by spacing", `{"text":"Deploy  finished","blocks":[{"type":"section","text":{"type":"mrkdwn","text":"Deploy finished"}}]}`, "Deploy  finished\nDeploy finished"},
		{"section marks are content", `{"text":"*Deploy* finished","blocks":[{"type":"section","text":{"type":"mrkdwn","text":"Deploy finished"}}]}`, "*Deploy* finished\nDeploy finished"},
		{"header, context, fields and accessory", `{"text":"Release notes for 1.2","blocks":[{"type":"header","text":{"type":"plain_text","text":"Release"}},{"type":"section","fields":[{"type":"mrkdwn","text":"Version"},{"type":"mrkdwn","text":"1.2"}],"accessory":{"type":"button","text":{"type":"plain_text","text":"Notes"}}},{"type":"context","elements":[{"type":"mrkdwn","text":"by ci"}]}]}`, "Release notes for 1.2\nRelease\nNotes\nVersion\n1.2\nby ci"},
		{"rich text with an unknown run", `{"text":"due tomorrow",` + rich(`{"type":"text","text":"due "},{"type":"date","timestamp":1700000000,"fallback":"*tomorrow*"}`) + `}`, "due tomorrow\ndue *tomorrow*"},
		{"rich text beside another block", `{"text":"*look*",` + strings.TrimSuffix(rich(`{"type":"text","text":"look","style":{"bold":true}}`), "]") + `,{"type":"future_widget","label":"more"}]}`, "*look*\nlook\nmore"},
		{"unknown block", `{"text":"status: green","blocks":[{"type":"future_widget","label":"status"}]}`, "status: green\nstatus"},
		{"date in place, with its link", `{"text":"at <!date^1700000000^{date_num}|Nov 14 2023> and <!date^1700000000^{date_short}^https://example.invalid/d|then> ok",` + rich(`{"type":"text","text":"at "},{"type":"date","timestamp":1700000000,"format":"{date_num}","fallback":"Nov 14 2023"},{"type":"text","text":" and "},{"type":"date","timestamp":1700000000,"format":"{date_short}","url":"https://example.invalid/d","fallback":"then"},{"type":"text","text":" ok"}`) + `}`, "at Nov 14 2023 and <https://example.invalid/d|then> ok"},
		{"date without words", `{` + rich(`{"type":"text","text":"at "},{"type":"date","timestamp":1700000000,"url":"https://example.invalid/d"},{"type":"text","text":" sharp"}`) + `}`, "at <https://example.invalid/d|date 1700000000> sharp"},
		{"date with another field", `{` + rich(`{"type":"text","text":"at "},{"type":"date","timestamp":1700000000,"fallback":"noon","label":"said only here"},{"type":"text","text":" sharp"}`) + `}`, "at noon sharp\nsaid only here"},
		{"date block with a link", `{"blocks":[{"type":"date","timestamp":1700000000,"url":"https://example.invalid/d","fallback":"Fixture  date"}]}`, "<https://example.invalid/d|Fixture date>"},
		{"user group in place", `{` + rich(`{"type":"text","text":"cc "},{"type":"usergroup","usergroup_id":"SFIXTURE"},{"type":"text","text":" please"}`) + `}`, "cc @SFIXTURE please"},
		{"text is a piece beside an unknown block", `{"text":"look","blocks":[{"type":"section","text":{"type":"mrkdwn","text":"look"}},{"type":"future_widget"}]}`, "look\nlook"},
		{"text is a piece of a block with an unknown field", `{"text":"look","blocks":[{"type":"section","text":{"type":"mrkdwn","text":"look"},"future":1}]}`, "look\nlook"},
		{"text is a piece of a line with an unknown element", `{"text":"look",` + rich(`{"type":"text","text":"look"},{"type":"future_run"}`) + `}`, "look\nlook"},
		{"attachment fields", `{"attachments":[{"title":"Build 7","fields":[{"title":"Branch","value":"main","short":true}],"fallback":"Build 7","footer":"ci"}]}`, "Build 7\nBranch\nmain\nci"},
		{"attachment fields that are not a list", `{"attachments":[{"title":"Build 7","fields":"Branch main","fallback":"Build 7","footer":"ci"}]}`, "Build 7\nBranch main\nBuild 7\nci"},
		{"attachment fields of other shapes", `{"attachments":[{"title":"Build 7","fields":["loose words",7,null,{"title":"Tests","value":3},{"title":"Branch","value":{"type":"mrkdwn","text":"main"},"label":"said only here"}],"fallback":"Build 7","footer":"ci"}]}`, "Build 7\nloose words\n7\nTests\n3\nBranch\nmain\nsaid only here\nBuild 7\nci"},
		{"attachment with an unknown field", `{"attachments":[{"title":"Build 7","future":"x","fallback":"Build 7"}]}`, "Build 7\nBuild 7"},
		{"attachment with a title of another shape", `{"attachments":[{"title":{"type":"plain_text","text":"Build 7"},"fallback":"Build 7","footer":"ci"}]}`, "Build 7\nBuild 7\nci"},
		{"attachment that is not an object", `{"attachments":["loose words",{"title":"Build 7"}]}`, "loose words\nBuild 7"},
		{"attachment whose blocks hold something unknown", `{"attachments":[{"fallback":"look","blocks":[{"type":"section","text":{"type":"mrkdwn","text":"look"}},{"type":"future_widget"}]}]}`, "look\nlook"},
		{"attachment whose blocks are known", `{"attachments":[{"fallback":"look","blocks":[{"type":"section","text":{"type":"mrkdwn","text":"look"}}]}]}`, "look"},
		{"link, emoji, channel, broadcast", `{"text":"see <https://example.invalid/a?b=1&amp;c=2|the doc> :tada: <#CFIXTURE> <!here>",` + rich(`{"type":"text","text":"see "},{"type":"link","url":"https://example.invalid/a?b=1&c=2","text":"the doc"},{"type":"text","text":" "},{"type":"emoji","name":"tada"},{"type":"text","text":" "},{"type":"channel","channel_id":"CFIXTURE"},{"type":"text","text":" "},{"type":"broadcast","range":"here"}`) + `}`, "see <https://example.invalid/a?b=1&amp;c=2|the doc> :tada: <#CFIXTURE> <!here>"},
		{"emoji skin tone", `{"text":"hi :wave::skin-tone-4:",` + rich(`{"type":"text","text":"hi "},{"type":"emoji","name":"wave","skin_tone":4}`) + `}`, "hi :wave::skin-tone-4:"},
		{"bare link", `{` + rich(`{"type":"link","url":"https://example.invalid/x"}`) + `}`, "<https://example.invalid/x>"},
		{"escaped text", `{"text":"a &lt; b &amp; c",` + rich(`{"type":"text","text":"a < b & c"}`) + `}`, "a &lt; b &amp; c"},
		{"lists", `{"text":"• first\n• first\n1. one","blocks":[{"type":"rich_text","elements":[{"type":"rich_text_list","style":"bullet","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"first"}]},{"type":"rich_text_section","elements":[{"type":"text","text":"first"}]}]},{"type":"rich_text_list","style":"ordered","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"one"}]}]}]}]}`, "• first\n• first\n1. one"},
		{"styled list", `{"text":"• *first*\n    ◦ second","blocks":[{"type":"rich_text","elements":[{"type":"rich_text_list","style":"bullet","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"first","style":{"bold":true}}]}]},{"type":"rich_text_list","style":"bullet","indent":1,"elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"second"}]}]}]}]}`, "• first\n    ◦ second"},
		{"nested numbering is lettered", `{"text":"    a. one","blocks":[{"type":"rich_text","elements":[{"type":"rich_text_list","style":"ordered","indent":1,"elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"one"}]}]}]}]}`, "    a. one"},
		{"nested numbering differs", `{"text":"    1. one","blocks":[{"type":"rich_text","elements":[{"type":"rich_text_list","style":"ordered","indent":1,"elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"one"}]}]}]}]}`, "    1. one\n    a. one"},
		{"run with another field", `{"text":"look",` + rich(`{"type":"text","text":"look","fallback":"said only here"}`) + `}`, "look\nlook\nsaid only here"},
		{"run with another field, text differs", `{"text":"*look*",` + rich(`{"type":"text","text":"look","style":{"bold":true},"fallback":"said only here"}`) + `}`, "*look*\nlook\nsaid only here"},
		{"run with another field, no text", `{` + rich(`{"type":"text","text":"look","fallback":"said only here"},{"type":"text","text":" again"}`) + `}`, "look again\nsaid only here"},
		{"run with nested content", `{"text":"<https://x.test/>",` + rich(`{"type":"link","url":"https://x.test/","text":{"type":"plain_text","text":"said only here"}}`) + `}`, "<https://x.test/>\n<https://x.test/>\nsaid only here"},
		{"emoji with another field", `{"text":":tada:",` + rich(`{"type":"emoji","name":"tada","alt_text":"said only here"}`) + `}`, ":tada:\n:tada:\nsaid only here"},
		{"line with another field", `{"text":"look","blocks":[{"type":"rich_text","elements":[{"type":"rich_text_section","title":"said only here","elements":[{"type":"text","text":"look"}]}]}]}`, "look\nlook\nsaid only here"},
		{"styled line with another field", `{"text":"*look*","blocks":[{"type":"rich_text","elements":[{"type":"rich_text_section","title":"said only here","elements":[{"type":"text","text":"look","style":{"bold":true}}]}]}]}`, "*look*\nlook\nsaid only here"},
		{"list and item with other fields", `{"text":"• look","blocks":[{"type":"rich_text","elements":[{"type":"rich_text_list","style":"bullet","label":"on the list","elements":[{"type":"rich_text_section","description":"on the item","elements":[{"type":"text","text":"look"}]}]}]}]}`, "• look\n• look\non the item\non the list"},
		{"unknown style", `{"text":"*look*",` + rich(`{"type":"text","text":"look","style":{"bold":true,"future":true}}`) + `}`, "*look*\nlook"},
		{"several blocks are joined by a space", `{"text":"one *two*","blocks":[{"type":"rich_text","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"one"}]}]},{"type":"rich_text","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"two","style":{"bold":true}}]}]}]}`, "one\ntwo"},
		{"section and context written out", `{"text":"*Build* passed by ci","blocks":[{"type":"section","text":{"type":"mrkdwn","text":"*Build* passed"}},{"type":"divider"},{"type":"context","elements":[{"type":"mrkdwn","text":"by ci"}]}]}`, "*Build* passed\nby ci"},
		{"section with an accessory", `{"text":"Approve?","blocks":[{"type":"section","text":{"type":"mrkdwn","text":"Approve"},"accessory":{"type":"button","text":{"type":"plain_text","text":"Yes"}}}]}`, "Approve?\nApprove\nYes"},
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

// An extraction error part-way through a line keeps what the line had said
// up to there, what its runs said beside it, and the message text.
func TestTextKeepsALineCutShortByAnError(t *testing.T) {
	deep := `{"type":"future","label":"too deep"}`
	for i := 0; i < maxContentDepth+2; i++ {
		deep = `{"type":"future","label":"level ` + strconv.Itoa(i) + `","inner":` + deep + `}`
	}
	runs := `{"type":"text","text":"kept words "},{"type":"text","text":"more","fallback":"said beside"},` + deep + `,{"type":"text","text":" never reached"}`
	for _, tc := range []struct{ name, raw string }{
		{"line", `{"text":"the text","blocks":[{"type":"rich_text","elements":[{"type":"rich_text_section","elements":[` + runs + `]}]}]}`},
		{"quote", `{"text":"the text","blocks":[{"type":"rich_text","elements":[{"type":"rich_text_quote","elements":[` + runs + `]}]}]}`},
		{"list item", `{"text":"the text","blocks":[{"type":"rich_text","elements":[{"type":"rich_text_list","style":"bullet","elements":[{"type":"rich_text_section","elements":[` + runs + `]}]}]}]}`},
		{"no text", `{"blocks":[{"type":"rich_text","elements":[{"type":"rich_text_section","elements":[` + runs + `]}]}]}`},
	} {
		m := msg(tc.raw)
		if _, _, e := Content(m); e == nil {
			t.Fatalf("%s: expected an extraction error", tc.name)
		}
		got, e := (Hooks{}).Text(context.Background(), m, nil)
		if e != nil {
			t.Fatal(e)
		}
		for _, want := range []string{"kept words more", "said beside", "level 33", "[unrendered: "} {
			if !strings.Contains(got, want) {
				t.Errorf("%s: %q is lost from %q", tc.name, want, got)
			}
		}
		if (tc.name != "no text") != strings.HasPrefix(got, "the text\n") {
			t.Errorf("%s: message text not kept first: %q", tc.name, got)
		}
	}
}

// An attachment that cannot be read whole still keeps everything read from
// it, its plain copy and its footer, and so does every attachment after it.
func TestTextKeepsAnAttachmentCutShortByAnError(t *testing.T) {
	deep := `{"type":"future","label":"too deep"}`
	for i := 0; i < maxContentDepth+2; i++ {
		deep = `{"type":"future","label":"level ` + strconv.Itoa(i) + `","inner":` + deep + `}`
	}
	files := strings.TrimSuffix(strings.Repeat(`{"id":"FFIXTURE"},`, maxList+1), ",")
	for name, part := range map[string]string{
		"field":          `"fields":[{"title":"Branch","value":"main"},{"title":"Deep","value":` + deep + `},{"title":"After","value":"kept too"}]`,
		"blocks":         `"fields":[{"title":"Branch","value":"main"}],"blocks":[` + deep + `]`,
		"too many files": `"fields":[{"title":"Branch","value":"main"}],"files":[` + files + `]`,
	} {
		m := msg(`{"text":"the text","attachments":[{"title":"Build 7","text":"deploy done",` + part + `,"fallback":"Build 7","footer":"ci"},{"title":"Second","fallback":"second copy","footer":"later"}]}`)
		if _, _, e := Content(m); e == nil {
			t.Fatalf("%s: expected an extraction error", name)
		}
		got, e := (Hooks{}).Text(context.Background(), m, nil)
		if e != nil {
			t.Fatal(e)
		}
		at := 0
		for _, want := range []string{"the text\n", "Build 7\n", "deploy done\n", "Branch\n", "main\n", "\nBuild 7\n", "ci\n", "Second\n", "second copy\n", "later\n", "[unrendered: "} {
			i := strings.Index(got[at:], want)
			if i < 0 {
				t.Fatalf("%s: %q is lost, or out of place, in %q", name, want, got)
			}
			at += i + len(want) - 1
		}
		if name == "field" && !strings.Contains(got, "After\nkept too\n") {
			t.Errorf("%s: the field after the unreadable one is lost from %q", name, got)
		}
	}
}

// What written does not know it refuses, so the message text stays.
func TestWrittenRefusesWhatItDoesNotKnow(t *testing.T) {
	block := func(elements string) string {
		return `{"blocks":[{"type":"rich_text","elements":[` + elements + `]}]}`
	}
	section := func(runs string) string {
		return block(`{"type":"rich_text_section","elements":[` + runs + `]}`)
	}
	for name, raw := range map[string]string{
		"no blocks":                     `{"text":"x"}`,
		"unknown block":                 `{"blocks":[{"type":"rich_text","elements":[]},{"type":"future","text":"x"}]}`,
		"actions block":                 `{"blocks":[{"type":"actions","elements":[{"type":"button","text":{"type":"plain_text","text":"Open"}}]}]}`,
		"section with an accessory":     `{"blocks":[{"type":"section","text":{"type":"mrkdwn","text":"x"},"accessory":{"type":"button"}}]}`,
		"section text of another kind":  `{"blocks":[{"type":"section","text":{"type":"future","text":"x"}}]}`,
		"context with an image":         `{"blocks":[{"type":"context","elements":[{"type":"image","image_url":"https://x.test/i.png","alt_text":"x"}]}]}`,
		"unknown line":                  block(`{"type":"rich_text_future","elements":[]}`),
		"unknown run":                   section(`{"type":"text","text":"a"},{"type":"color","value":"#ff0000"}`),
		"run that is not an object":     section(`"a"`),
		"text that is not a string":     section(`{"type":"text","text":7}`),
		"link without address":          section(`{"type":"link","text":"x"}`),
		"link label with brackets":      section(`{"type":"link","url":"https://x.test/","text":"<tag>"}`),
		"style that is not an object":   section(`{"type":"text","text":"x","style":"bold"}`),
		"mark that is not a flag":       section(`{"type":"text","text":"x","style":{"bold":"yes"}}`),
		"unknown mark":                  section(`{"type":"text","text":"x","style":{"underline":true}}`),
		"malformed user":                section(`{"type":"user","user_id":"nobody"}`),
		"unknown broadcast":             section(`{"type":"broadcast","range":"all"}`),
		"date without fallback":         section(`{"type":"date","timestamp":1700000000,"format":"{date}"}`),
		"block with another field":      `{"blocks":[{"type":"rich_text","text":"more","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"a"}]}]}]}`,
		"line with another field":       block(`{"type":"rich_text_section","title":"more","elements":[{"type":"text","text":"a"}]}`),
		"run with another field":        section(`{"type":"text","text":"a","fallback":"more"}`),
		"styled preformatted text":      block(`{"type":"rich_text_preformatted","elements":[{"type":"text","text":"a","style":{"bold":true}}]}`),
		"emoji in preformatted text":    block(`{"type":"rich_text_preformatted","elements":[{"type":"emoji","name":"tada"}]}`),
		"quote with an unknown padding": block(`{"type":"rich_text_quote","contains_padding":"yes","elements":[{"type":"text","text":"a"}]}`),
		"unknown border":                block(`{"type":"rich_text_list","style":"bullet","border":2,"elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"a"}]}]}`),
		"unknown list style":            block(`{"type":"rich_text_list","style":"future","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"a"}]}]}`),
		"list item that is not a line":  block(`{"type":"rich_text_list","style":"bullet","elements":[{"type":"text","text":"a"}]}`),
		"letters run out":               block(`{"type":"rich_text_list","style":"ordered","indent":1,"offset":30,"elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"a"}]}]}`),
		"list ending in a line break":   block(`{"type":"rich_text_list","style":"bullet","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"a\n"}]}]},{"type":"rich_text_section","elements":[{"type":"text","text":"b"}]}`),
	} {
		for _, bare := range []bool{false, true} {
			if got, ok := written(msg(raw), bare); ok {
				t.Errorf("%s: written as %q", name, got)
			}
		}
	}
}
