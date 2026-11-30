package slack

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// The platform fills in a message's text from its blocks when the sender
// gives blocks alone, as its own apps do. This file writes that same text.
// Every rule in it was read off real messages, kept under
// testdata/slack/captured; what those messages do not show is not guessed:
// written then reports false and the message text stays beside the blocks.

// writes reports whether text is what the platform writes for the message's
// blocks. A message sent as text keeps a link whose label only repeats its
// address without the label, so that form is tried as well. A text sent as
// text also keeps the line breaks typed around a code fence, where the blocks
// parsed from it start the code right at the fence, so the two are compared
// as laid out; see laid.
func writes(m pluginapi.Message, text string) bool {
	for _, bare := range []bool{false, true} {
		if form, ok := written(m, bare); ok && laid(form) == laid(text) {
			return true
		}
	}
	return false
}

var fence = regexp.MustCompile("\\s*```\\s*")

// laid sets aside the spacing beside a code fence and at either end of a
// text. All other spacing stands: two texts that are laid alike are the same
// character for character but for where a fence breaks the line.
func laid(s string) string {
	return fence.ReplaceAllString(strings.TrimSpace(s), "```")
}

// written returns the text written for a message's blocks: each block's text,
// joined by single spaces. It reports false for any block, element, field or
// shape it does not know exactly. It passes over nothing, so a text equal to
// it says nothing the blocks do not say.
func written(m pluginapi.Message, bare bool) (string, bool) {
	blocks, ok := m["blocks"].([]any)
	if !ok || len(blocks) == 0 || len(blocks) > maxList {
		return "", false
	}
	var parts []string
	for _, v := range blocks {
		block, _ := v.(map[string]any)
		var s string
		ok := false
		switch str(block["type"]) {
		case "rich_text":
			s, ok = writtenRich(block, bare)
		case "divider":
			if !only(block, "type", "block_id") {
				return "", false
			}
			continue
		case "header":
			if only(block, "type", "block_id", "text") {
				s, ok = writtenObject(block["text"])
			}
		case "section":
			if !only(block, "type", "block_id", "text", "fields") {
				return "", false
			}
			var texts []string
			if v, has := block["text"]; has {
				if s, ok = writtenObject(v); !ok {
					return "", false
				}
				texts = append(texts, s)
			}
			if v, has := block["fields"]; has {
				fields, isList := v.([]any)
				if !isList || len(fields) > maxList {
					return "", false
				}
				for _, f := range fields {
					if s, ok = writtenObject(f); !ok {
						return "", false
					}
					texts = append(texts, s)
				}
			}
			s, ok = strings.Join(texts, " "), len(texts) > 0
		case "context":
			elements, isList := block["elements"].([]any)
			if !isList || len(elements) == 0 || len(elements) > maxList || !only(block, "type", "block_id", "elements") {
				return "", false
			}
			var texts []string
			for _, v := range elements {
				if s, ok = writtenObject(v); !ok {
					return "", false
				}
				texts = append(texts, s)
			}
			s = strings.Join(texts, " ")
		}
		if !ok {
			return "", false
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, " "), len(parts) > 0
}

// writtenObject returns the text of a text object, which is stored as it is
// written.
func writtenObject(v any) (string, bool) {
	m, _ := v.(map[string]any)
	text, _ := m["text"].(string)
	if kind := str(m["type"]); kind != "mrkdwn" && kind != "plain_text" || text == "" || !only(m, "type", "text", "verbatim", "emoji") {
		return "", false
	}
	for _, k := range []string{"verbatim", "emoji"} {
		if v, has := m[k]; has {
			if _, isBool := v.(bool); !isBool {
				return "", false
			}
		}
	}
	return text, true
}

// writtenRich writes one rich text block: its lines one below the other. A
// line break is added between two elements unless the text so far already
// ends with one.
func writtenRich(block map[string]any, bare bool) (string, bool) {
	elements, ok := block["elements"].([]any)
	if !ok || len(elements) > maxList || !only(block, "type", "block_id", "elements") {
		return "", false
	}
	out, afterList := "", false
	for i, v := range elements {
		n, _ := v.(map[string]any)
		var s string
		isList := false
		switch str(n["type"]) {
		case "rich_text_section":
			if !only(n, "type", "elements") {
				return "", false
			}
			if s, ok = writtenRuns(n, true, bare); !ok {
				return "", false
			}
		case "rich_text_preformatted":
			if !only(n, "type", "elements", "border", "language") {
				return "", false
			}
			if v, has := n["language"]; has {
				if _, isString := v.(string); !isString {
					return "", false
				}
			}
			if s, ok = writtenRuns(n, false, bare); !ok {
				return "", false
			}
			quoted, ok := bordered(n)
			if !ok {
				return "", false
			}
			s = "```" + s + "```"
			if quoted {
				s = "&gt; " + strings.ReplaceAll(s, "\n", "\n&gt; ")
			}
		case "rich_text_quote":
			if !only(n, "type", "elements", "contains_padding") {
				return "", false
			}
			if s, ok = writtenRuns(n, true, bare); !ok {
				return "", false
			}
			// A quote parsed from typed text says whether its lines still
			// carry the space after the mark.
			first, next := "&gt; ", "\n&gt; "
			if v, has := n["contains_padding"]; has {
				padded, isBool := v.(bool)
				if !isBool {
					return "", false
				}
				next = "\n&gt;"
				if !padded {
					first = "&gt;"
				}
			}
			s = first + strings.ReplaceAll(s, "\n", next)
		case "rich_text_list":
			if s, ok = writtenList(n, bare); !ok {
				return "", false
			}
			isList = true
		default:
			return "", false
		}
		if i > 0 && !strings.HasSuffix(out, "\n") {
			out += "\n"
		} else if i > 0 && afterList {
			// What follows a list that ends in a line break is not known.
			return "", false
		}
		out += s
		afterList = isList
	}
	return out, true
}

// bordered reports whether an element sits inside a quote.
func bordered(n map[string]any) (bool, bool) {
	v, has := n["border"]
	if !has {
		return false, true
	}
	border, ok := integer(v)
	return border == 1, ok && (border == 0 || border == 1)
}

// writtenList writes the items of one list, each on its line behind its mark.
func writtenList(n map[string]any, bare bool) (string, bool) {
	items, ok := n["elements"].([]any)
	if !ok || len(items) == 0 || len(items) > maxList || !only(n, "type", "elements", "style", "indent", "offset", "border") {
		return "", false
	}
	indent, offset := int64(0), int64(0)
	if v, has := n["indent"]; has {
		if indent, ok = integer(v); !ok || indent < 0 || indent > maxContentDepth {
			return "", false
		}
	}
	if v, has := n["offset"]; has {
		if offset, ok = integer(v); !ok || offset < 0 || offset > 1<<30 {
			return "", false
		}
	}
	quoted, ok := bordered(n)
	if !ok {
		return "", false
	}
	style, _ := n["style"].(string)
	lines := make([]string, 0, len(items))
	for i, item := range items {
		m, _ := item.(map[string]any)
		if str(m["type"]) != "rich_text_section" || !only(m, "type", "elements") {
			return "", false
		}
		line, ok := writtenRuns(m, true, bare)
		if !ok {
			return "", false
		}
		mark, ok := listMark(style, indent, offset+int64(i)+1)
		if !ok {
			return "", false
		}
		line = strings.Repeat("    ", int(indent)) + mark + line
		if quoted {
			line = "&gt; " + line
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n"), true
}

// listMark returns the mark before a list item. Bullets take three shapes in
// turn as they nest; numbers are digits, then letters, then roman numerals.
// It reports false where the mark is not known.
func listMark(style string, indent, number int64) (string, bool) {
	if indent < 0 || number < 1 {
		return "", false
	}
	switch style {
	case "bullet":
		return []string{"•", "◦", "▪︎"}[indent%3] + " ", true
	case "ordered":
		switch indent % 3 {
		case 0:
			return strconv.FormatInt(number, 10) + ". ", true
		case 1:
			// Past z the letters run on through the characters that follow
			// it; past those the mark is not text any more.
			if number > 30 {
				return "", false
			}
			return string(rune('a'-1+number)) + ". ", true
		default:
			if number > 3999 {
				return "", false
			}
			var b strings.Builder
			for _, r := range []struct {
				n int64
				s string
			}{{1000, "m"}, {900, "cm"}, {500, "d"}, {400, "cd"}, {100, "c"}, {90, "xc"}, {50, "l"}, {40, "xl"}, {10, "x"}, {9, "ix"}, {5, "v"}, {4, "iv"}, {1, "i"}} {
				for number >= r.n {
					b.WriteString(r.s)
					number -= r.n
				}
			}
			return b.String() + ". ", true
		}
	}
	return "", false
}

// entities escapes the three characters the message text keeps for its own
// tokens. An ampersand that already starts one of those escapes is left.
func entities(s string) string {
	if !strings.ContainsAny(s, "&<>") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '&':
			if rest := s[i+1:]; strings.HasPrefix(rest, "amp") || strings.HasPrefix(rest, "lt;") || strings.HasPrefix(rest, "gt;") {
				b.WriteByte(c)
			} else {
				b.WriteString("&amp;")
			}
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

var unescape = strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">")

// writtenRuns writes the runs of one rich text line. With styled unset, as in
// preformatted text, only plain words and bare links are known.
func writtenRuns(n map[string]any, styled, bare bool) (string, bool) {
	runs, ok := n["elements"].([]any)
	if !ok || len(runs) > maxList {
		return "", false
	}
	var line strings.Builder
	for _, run := range runs {
		m, _ := run.(map[string]any)
		kind := str(m["type"])
		fields := map[string][]string{"text": {"text", "style"}, "link": {"url", "text", "style"}, "emoji": {"name", "unicode", "skin_tone", "style"}, "user": {"user_id", "style"}, "channel": {"channel_id", "style"}, "usergroup": {"usergroup_id"}, "broadcast": {"range"}, "date": {"timestamp", "format", "url", "fallback"}}
		if fields[kind] == nil || !only(m, append([]string{"type"}, fields[kind]...)...) {
			return "", false
		}
		text, isText := m["text"].(string)
		if _, has := m["text"]; has && !isText {
			return "", false
		}
		marks, ok := styleMarks(m)
		if !ok || !styled && (marks != nil || kind != "text" && kind != "link") {
			return "", false
		}
		var s string
		switch kind {
		case "text":
			if text == "" {
				return "", false
			}
			s = entities(text)
		case "link":
			address, _ := m["url"].(string)
			if address == "" || strings.ContainsAny(address, "<>| \t\n") || strings.ContainsAny(text, "<>\n") || !styled && text != "" {
				// A label with angle brackets is not written back whole.
				return "", false
			}
			s = "<" + entities(address) + ">"
			if text != "" && !(bare && (text == address || text == unescape.Replace(address))) {
				s = "<" + entities(address) + "|" + entities(text) + ">"
			}
		case "emoji":
			name := str(m["name"])
			if name == "" || strings.ContainsAny(name, ": \t\n&<>") {
				return "", false
			}
			if v, has := m["unicode"]; has {
				if _, isString := v.(string); !isString {
					return "", false
				}
			}
			s = ":" + name + ":"
			if v, has := m["skin_tone"]; has {
				tone, ok := integer(v)
				if !ok || tone < 2 || tone > 6 {
					return "", false
				}
				s += ":skin-tone-" + strconv.FormatInt(tone, 10) + ":"
			}
			// An emoji takes no style marks.
			marks = nil
		case "user":
			if !id(m["user_id"], "user") {
				return "", false
			}
			s = "<@" + str(m["user_id"]) + ">"
		case "channel":
			if !id(m["channel_id"], "channel") {
				return "", false
			}
			s = "<#" + str(m["channel_id"]) + ">"
		case "usergroup":
			if !usergroupPattern.MatchString(str(m["usergroup_id"])) {
				return "", false
			}
			s = "<!subteam^" + str(m["usergroup_id"]) + ">"
		case "broadcast":
			scope := str(m["range"])
			if scope != "here" && scope != "channel" && scope != "everyone" {
				return "", false
			}
			s = "<!" + scope + ">"
		case "date":
			stamp, ok := integer(m["timestamp"])
			format, _ := m["format"].(string)
			fallback, _ := m["fallback"].(string)
			if !ok || stamp < 0 || format == "" || fallback == "" || strings.ContainsAny(format+fallback, "^|&<>\n") {
				return "", false
			}
			s = "<!date^" + strconv.FormatInt(stamp, 10) + "^" + format
			if v, has := m["url"]; has {
				address, _ := v.(string)
				if address == "" || strings.ContainsAny(address, "^|&<> \t\n") {
					return "", false
				}
				s += "^" + address
			}
			s += "|" + fallback + ">"
		}
		if len(marks) > 0 {
			// Marks enclose the words; spacing at the ends of a run stays
			// outside them, and a run of spacing alone takes none.
			core := strings.TrimSpace(s)
			if core != "" {
				at := strings.Index(s, core)
				s = s[:at] + strings.Join(marks, "") + core + reversed(marks) + s[at+len(core):]
			}
		}
		line.WriteString(s)
	}
	return line.String(), true
}

// styleMarks returns the marks of a run's style, outermost first: strike,
// italic, bold, code. It reports false for a style it does not know.
func styleMarks(m map[string]any) ([]string, bool) {
	v, has := m["style"]
	if !has {
		return nil, true
	}
	style, ok := v.(map[string]any)
	if !ok || !only(style, "bold", "italic", "strike", "code") {
		return nil, false
	}
	var marks []string
	for _, mark := range [][2]string{{"strike", "~"}, {"italic", "_"}, {"bold", "*"}, {"code", "`"}} {
		on, isBool := style[mark[0]].(bool)
		if _, has := style[mark[0]]; has && !isBool {
			return nil, false
		}
		if on {
			marks = append(marks, mark[1])
		}
	}
	return marks, true
}

func reversed(marks []string) string {
	var b strings.Builder
	for i := len(marks) - 1; i >= 0; i-- {
		b.WriteString(marks[i])
	}
	return b.String()
}
