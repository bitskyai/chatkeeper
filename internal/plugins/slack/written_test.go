package slack

import "testing"

// The written form of rich text is exact: style marks, tokens, lists, quotes
// and preformatted text as the message text carries them, and nothing at all
// for content it does not know how to write.
func TestWritten(t *testing.T) {
	block := func(elements string) string {
		return `{"blocks":[{"type":"rich_text","elements":[` + elements + `]}]}`
	}
	section := func(runs string) string {
		return block(`{"type":"rich_text_section","elements":[` + runs + `]}`)
	}
	for _, tc := range []struct {
		name, raw, want string
		ok              bool
	}{
		{"plain", section(`{"type":"text","text":"a  b &<>"}`), "a  b &amp;&lt;&gt;", true},
		{"marks", section(`{"type":"text","text":"bold","style":{"bold":true}},{"type":"text","text":" and "},{"type":"text","text":"it","style":{"italic":true}},{"type":"text","text":" and "},{"type":"text","text":"gone","style":{"strike":true}},{"type":"text","text":" and "},{"type":"text","text":"code","style":{"code":true}}`), "*bold* and _it_ and ~gone~ and `code`", true},
		{"marks nest", section(`{"type":"text","text":"x","style":{"bold":true,"italic":true,"strike":true,"code":true}}`), "*_~`x`~_*", true},
		{"marks leave end spacing out", section(`{"type":"text","text":" very ","style":{"bold":true}},{"type":"text","text":"good"}`), " *very* good", true},
		{"marks keep inner spacing", section(`{"type":"text","text":"a  b","style":{"code":true}}`), "`a  b`", true},
		{"marks in code stay", section(`{"type":"text","text":"_secret_","style":{"code":true}}`), "`_secret_`", true},
		{"literal marks stay", section(`{"type":"text","text":"snake_case_name 2*3*4 a~b~c *not closed /a_b"}`), "snake_case_name 2*3*4 a~b~c *not closed /a_b", true},
		{"spacing alone takes no marks", section(`{"type":"text","text":"  ","style":{"bold":true}}`), "  ", true},
		{"style off", section(`{"type":"text","text":"x","style":{"bold":false}}`), "x", true},
		{"link", section(`{"type":"link","url":"https://x.test/a_b?c=1&d=2","text":"the doc"},{"type":"text","text":" "},{"type":"link","url":"https://x.test/a_b"},{"type":"text","text":" "},{"type":"link","url":"https://x.test/","text":"bold","style":{"bold":true}}`), "<https://x.test/a_b?c=1&amp;d=2|the doc> <https://x.test/a_b> *<https://x.test/|bold>*", true},
		{"tokens", section(`{"type":"user","user_id":"UFIXTURE"},{"type":"channel","channel_id":"CFIXTURE"},{"type":"usergroup","usergroup_id":"SFIXTURE"},{"type":"broadcast","range":"here"},{"type":"emoji","name":"wave","skin_tone":4},{"type":"emoji","name":"tada","unicode":"1f389"}`), "<@UFIXTURE><#CFIXTURE><!subteam^SFIXTURE><!here>:wave::skin-tone-4::tada:", true},
		{"date", section(`{"type":"date","timestamp":1700000000,"format":"{date_num}","fallback":"Nov 14"},{"type":"date","timestamp":1700000000,"format":"{date}","url":"https://x.test/","fallback":"then"}`), "<!date^1700000000^{date_num}|Nov 14><!date^1700000000^{date}^https://x.test/|then>", true},
		{"lines", block(`{"type":"rich_text_section","elements":[{"type":"text","text":"intro & more"}]},{"type":"rich_text_quote","elements":[{"type":"text","text":"said\nagain"}]},{"type":"rich_text_preformatted","elements":[{"type":"text","text":"x := 1\n  y","style":{"bold":true}}]}`), "intro &amp; more\n&gt; said\n&gt; again\n```x := 1\n  y```", true},
		{"lists", block(`{"type":"rich_text_list","style":"bullet","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"a"}]}]},{"type":"rich_text_list","style":"bullet","indent":1,"elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"b"}]}]},{"type":"rich_text_list","style":"ordered","offset":2,"elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"c"}]},{"type":"rich_text_section","elements":[{"type":"text","text":"d"}]}]}`), "• a\n    ◦ b\n3. c\n4. d", true},
		{"two blocks", `{"blocks":[{"type":"rich_text","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"a"}]}]},{"type":"rich_text","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"b"}]}]}]}`, "a\nb", true},

		{"no blocks", `{"text":"x"}`, "", false},
		{"another block", `{"blocks":[{"type":"rich_text","elements":[]},{"type":"section","text":{"type":"mrkdwn","text":"x"}}]}`, "", false},
		{"unknown line", block(`{"type":"rich_text_future","elements":[]}`), "", false},
		{"unknown run", section(`{"type":"text","text":"a"},{"type":"color","value":"#ff0000"}`), "", false},
		{"run that is not an object", section(`"a"`), "", false},
		{"text that is not a string", section(`{"type":"text","text":7}`), "", false},
		{"link without address", section(`{"type":"link","text":"x"}`), "", false},
		{"style that is not an object", section(`{"type":"text","text":"x","style":"bold"}`), "", false},
		{"mark that is not a flag", section(`{"type":"text","text":"x","style":{"bold":"yes"}}`), "", false},
		{"malformed user", section(`{"type":"user","user_id":"nobody"}`), "", false},
		{"unknown broadcast", section(`{"type":"broadcast","range":"all"}`), "", false},
		{"date without fallback", section(`{"type":"date","timestamp":1700000000,"format":"{date}"}`), "", false},
		{"block with another field", `{"blocks":[{"type":"rich_text","text":"more","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"a"}]}]}]}`, "", false},
		{"line with another field", block(`{"type":"rich_text_section","title":"more","elements":[{"type":"text","text":"a"}]}`), "", false},
		{"run with another field", section(`{"type":"text","text":"a","fallback":"more"}`), "", false},
		{"nested numbering", block(`{"type":"rich_text_list","style":"ordered","indent":1,"elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"a"}]}]}`), "", false},
		{"unknown list style", block(`{"type":"rich_text_list","style":"future","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"a"}]}]}`), "", false},
		{"list item that is not a line", block(`{"type":"rich_text_list","style":"bullet","elements":[{"type":"text","text":"a"}]}`), "", false},
	} {
		got, ok := written(msg(tc.raw))
		if ok != tc.ok || got != tc.want {
			t.Errorf("%s: got %q %v want %q %v", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}

// A copy repeats what is shown only character for character; spacing counts
// everywhere but at its two ends, and marks and entities always count.
func TestRepeats(t *testing.T) {
	for _, tc := range []struct {
		plain  string
		pieces []string
		want   bool
	}{
		{"very very good", []string{"very very good"}, true},
		{" very very good\n", []string{"very very good "}, true},
		{"a\nb", []string{"a", "b"}, true},
		{"b", []string{"a", "b"}, true},
		{"very good", []string{"very very good"}, false},
		{"a  b", []string{"a b"}, false},
		{"a b", []string{"a", "b"}, false},
		{"_secret_", []string{"secret"}, false},
		{"`_secret_`", []string{"_secret_"}, false},
		{"*bold* and _it_", []string{"bold and it"}, false},
		{"docs at https://x.test/a_b", []string{"docs at https://x.test/ab"}, false},
		{"snake_case_name", []string{"snakecasename"}, false},
		{"a < b", []string{"a &lt; b"}, false},
		{"<@UFIXTURE|stale>", []string{"<@UFIXTURE>"}, false},
		{"art", []string{"restart the cart"}, false},
		{"x", nil, false},
	} {
		if got := repeats(tc.plain, tc.pieces); got != tc.want {
			t.Errorf("repeats(%q, %q) = %v", tc.plain, tc.pieces, got)
		}
	}
}
