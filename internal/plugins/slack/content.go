package slack

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

var patterns = map[string]*regexp.Regexp{"team": regexp.MustCompile(`^T[A-Z0-9]+$`), "channel": regexp.MustCompile(`^[CG][A-Z0-9]+$`), "user": regexp.MustCompile(`^[UW][A-Z0-9]+$`), "file": regexp.MustCompile(`^F[A-Z0-9]+$`), "ts": regexp.MustCompile(`^[0-9]+\.[0-9]{6}$`)}

func id(v any, kind string) bool { s, ok := v.(string); return ok && patterns[kind].MatchString(s) }
func str(v any) string           { s, _ := v.(string); return s }
func integer(v any) (int64, bool) {
	switch n := v.(type) {
	case json.Number:
		i, e := n.Int64()
		return i, e == nil
	case int:
		return int64(n), true
	case int64:
		return n, true
	case float64:
		return int64(n), n == float64(int64(n))
	}
	return 0, false
}
func cleanURL(raw string) (*url.URL, error) {
	if strings.ContainsAny(raw, "\\ \t\n\r") || strings.IndexFunc(raw, func(r rune) bool { return r < 32 }) >= 0 {
		return nil, pluginapi.ErrInvalid
	}
	u, e := url.Parse(raw)
	if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || strings.Contains(raw, "#") || u.Port() != "" && u.Port() != "443" {
		return nil, pluginapi.ErrInvalid
	}
	return u, nil
}
func FileURL(raw string) error {
	u, e := cleanURL(raw)
	if e != nil || u.Hostname() != "files.slack.com" {
		return pluginapi.ErrInvalid
	}
	return nil
}
func Permalink(raw, channel string, root bool) error {
	u, e := cleanURL(raw)
	if e != nil {
		return e
	}
	if !regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+slack\.com$`).MatchString(u.Hostname()) || !regexp.MustCompile(`^/archives/`+regexp.QuoteMeta(channel)+`/p[0-9]+$`).MatchString(u.Path) || u.RawQuery == "" && strings.Contains(raw, "?") {
		return pluginapi.ErrInvalid
	}
	seen := map[string]bool{}
	if u.RawQuery != "" {
		for _, field := range strings.Split(u.RawQuery, "&") {
			k, v, ok := strings.Cut(field, "=")
			if !ok || seen[k] || v == "" {
				return pluginapi.ErrInvalid
			}
			seen[k] = true
			switch k {
			case "cid":
				if v != channel || !id(v, "channel") {
					return pluginapi.ErrInvalid
				}
			case "thread_ts":
				if !id(v, "ts") || root && pathLast(u.Path) != "p"+strings.ReplaceAll(v, ".", "") {
					return pluginapi.ErrInvalid
				}
			default:
				return pluginapi.ErrInvalid
			}
		}
	}
	return nil
}
func pathLast(p string) string { i := strings.LastIndex(p, "/"); return p[i+1:] }
func label(s string) string {
	return strings.Join(strings.Fields(strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)), " ")
}

// list returns a bounded container list. Unexpected shapes are ignored rather
// than failing the whole thread; only an oversized file list is an error.
func list(m map[string]any, k string) ([]any, error) {
	v, ok := m[k]
	if !ok {
		return nil, nil
	}
	a, ok := v.([]any)
	if !ok {
		return nil, nil
	}
	if len(a) > maxList {
		if k == "files" {
			return nil, invalid("a message lists %d files (limit %d)", len(a), maxList)
		}
		a = a[:maxList]
	}
	return a, nil
}

const maxList = 100

// Content parsing bounds. They only guard against pathological payloads; real
// messages with long rich text stay far below them.
const maxContentNodes = 50000
const maxContentDepth = 32

// invalid wraps ErrInvalid with a short description of what was rejected.
func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{pluginapi.ErrInvalid}, args...)...)
}

// Content extracts bounded text and explicit files. Preview media is retained raw,
// but never interpreted as a resource to fetch or embed.
func Content(message pluginapi.Message) ([]map[string]any, []string, error) {
	files, texts, _, e := extract(message)
	return files, texts, e
}

// escape writes rich text the way the message text writes it, so a message
// reads the same whether it is rendered from its blocks or from its text.
var escape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// repeats reports whether a plain copy is, character for character, a piece
// already shown or all of the pieces together. Only spacing at its two ends
// is disregarded; a copy that differs in any other way is not a repeat.
func repeats(plain string, pieces []string) bool {
	plain = strings.TrimSpace(plain)
	if plain == strings.TrimSpace(strings.Join(pieces, "\n")) {
		return true
	}
	for _, piece := range pieces {
		if plain == strings.TrimSpace(piece) {
			return true
		}
	}
	return false
}

// only reports whether a map has no fields beyond the named ones.
func only(m map[string]any, names ...string) bool {
	for k := range m {
		if !slices.Contains(names, k) {
			return false
		}
	}
	return true
}

// dateText renders a date element: the words it is shown by, or its moment
// when it has none, as a link when it carries an address. It also names the
// fields it has rendered; none when the element holds neither.
func dateText(n map[string]any) (string, []string) {
	var s string
	var used []string
	if fallback, ok := n["fallback"].(string); ok && strings.TrimSpace(fallback) != "" {
		s, used = escape.Replace(fallback), []string{"fallback"}
		if _, ok := integer(n["timestamp"]); ok {
			used = append(used, "timestamp")
		}
	} else if stamp, ok := integer(n["timestamp"]); ok && stamp >= 0 {
		s, used = "date "+strconv.FormatInt(stamp, 10), []string{"timestamp"}
	} else {
		return "", nil
	}
	if _, ok := n["format"].(string); ok {
		used = append(used, "format")
	}
	if address, ok := n["url"].(string); ok && address != "" {
		s, used = "<"+escape.Replace(address)+"|"+s+">", append(used, "url")
	}
	return s, used
}

var usergroupPattern = regexp.MustCompile(`^S[A-Z0-9]+$`)

// extract is Content that also reports how many of the texts came from the
// message's own blocks (the rest come from its attachments).
func extract(message pluginapi.Message) ([]map[string]any, []string, int, error) {
	files := []map[string]any{}
	var texts []string
	budget := maxContentNodes
	spend := func(depth int) error {
		budget--
		if budget < 0 {
			return invalid("message content has more than %d elements", maxContentNodes)
		}
		if depth > maxContentDepth {
			return invalid("message content is nested deeper than %d levels", maxContentDepth)
		}
		return nil
	}
	fileList := func(c map[string]any) error {
		a, e := list(c, "files")
		if e != nil {
			return e
		}
		for _, v := range a {
			if m, ok := v.(map[string]any); ok {
				files = append(files, m)
			}
		}
		if len(files) > maxList {
			return invalid("a message lists more than %d files", maxList)
		}
		return nil
	}
	var cosmetic func(any, int) error
	cosmetic = func(v any, d int) error {
		if e := spend(d); e != nil {
			return e
		}
		switch n := v.(type) {
		case map[string]any:
			for _, v := range n {
				if e := cosmetic(v, d+1); e != nil {
					return e
				}
			}
		case []any:
			for _, v := range n {
				if e := cosmetic(v, d+1); e != nil {
					return e
				}
			}
		}
		return nil
	}
	known := map[string]bool{}
	for _, s := range strings.Fields("section context header divider plain_text mrkdwn rich_text rich_text_section rich_text_list rich_text_quote rich_text_preformatted text link user channel emoji broadcast image button") {
		known[s] = true
	}
	labels := []string{"text", "url", "name", "user_id", "channel_id", "alt_text", "title", "label", "description", "fallback", "accessibility_label"}
	media := map[string]bool{"image_url": true, "thumb_url": true, "video_url": true, "audio_url": true, "video_html": true, "slack_file": true, "files": true}
	var visit func(any, int) error
	// leftover reads whatever a rich text element carries beyond the fields
	// already rendered, so an unexpected field or nested content still shows.
	leftover := func(n map[string]any, used []string, depth int) ([]string, error) {
		var more map[string]any
		for k, v := range n {
			if k == "type" || slices.Contains(used, k) {
				continue
			}
			if more == nil {
				more = map[string]any{}
			}
			more[k] = v
		}
		if more == nil {
			return nil, nil
		}
		outer := texts
		texts = nil
		e := visit(more, depth+1)
		found := texts
		texts = outer
		return found, e
	}
	// inline renders the runs of one rich text line as a single text. Runs
	// continue each other mid-sentence, so they are joined as they stand. On
	// an error it still returns the line and the texts read so far.
	inline := func(n map[string]any, depth int) (string, []string, error) {
		runs, e := list(n, "elements")
		if e != nil {
			return "", nil, e
		}
		var line strings.Builder
		var rest []string
		for _, run := range runs {
			m, _ := run.(map[string]any)
			text, isText := m["text"].(string)
			var s string
			var used []string
			switch str(m["type"]) {
			case "text":
				if isText {
					s, used = escape.Replace(text), []string{"text"}
				}
			case "link":
				if address, has := m["url"].(string); has && address != "" {
					// A block keeps an address as it was sent, with its
					// ampersands already escaped; those are not escaped again.
					s, used = "<"+entities(address)+">", []string{"url"}
					if isText {
						used = append(used, "text")
						if text != "" && text != address && text != unescape.Replace(address) {
							s = "<" + entities(address) + "|" + escape.Replace(text) + ">"
						}
					}
				}
			case "emoji":
				if name := str(m["name"]); name != "" {
					s, used = ":"+escape.Replace(name)+":", []string{"name"}
					if tone, has := integer(m["skin_tone"]); has && tone >= 2 && tone <= 6 {
						s += ":skin-tone-" + strconv.FormatInt(tone, 10) + ":"
					}
				}
			case "user":
				if id(m["user_id"], "user") {
					s, used = "<@"+str(m["user_id"])+">", []string{"user_id"}
				}
			case "channel":
				if id(m["channel_id"], "channel") {
					s, used = "<#"+str(m["channel_id"])+">", []string{"channel_id"}
				}
			case "broadcast":
				if scope := str(m["range"]); scope != "" {
					s, used = "<!"+escape.Replace(scope)+">", []string{"range"}
				}
			case "usergroup":
				if usergroupPattern.MatchString(str(m["usergroup_id"])) {
					s, used = "@"+str(m["usergroup_id"]), []string{"usergroup_id"}
				}
			case "date":
				// A date stands where it was written, among the words around
				// it, as the words it is shown by and the link it carries.
				s, used = dateText(m)
			}
			if used == nil {
				// Any other run, or one with an unexpected shape, is read like
				// every other element and its texts follow the line.
				outer := texts
				texts = nil
				e = visit(run, depth+1)
				rest = append(rest, texts...)
				texts = outer
				if e != nil {
					break
				}
				continue
			}
			if e = spend(depth + 1); e != nil {
				break
			}
			line.WriteString(s)
			// A run may carry more than the fields written into the line; that
			// is read too, and follows the line.
			more, e2 := leftover(m, used, depth+1)
			rest = append(rest, more...)
			if e = e2; e != nil {
				break
			}
		}
		return strings.TrimSuffix(line.String(), "\n"), rest, e
	}
	visit = func(v any, depth int) error {
		if e := spend(depth); e != nil {
			return e
		}
		if a, ok := v.([]any); ok {
			for _, v := range a {
				if e := visit(v, depth+1); e != nil {
					return e
				}
			}
			return nil
		}
		n, ok := v.(map[string]any)
		if !ok {
			// Scalars inside element lists carry no renderable structure.
			return nil
		}
		kind, _ := n["type"].(string)
		switch kind {
		case "rich_text_section", "rich_text_preformatted", "rich_text_quote":
			line, rest, e := inline(n, depth)
			if line != "" {
				switch kind {
				case "rich_text_preformatted":
					line = "```" + line + "```"
				case "rich_text_quote":
					line = "&gt; " + strings.ReplaceAll(line, "\n", "\n&gt; ")
				}
				texts = append(texts, line)
			}
			texts = append(texts, rest...)
			if e != nil {
				return e
			}
			more, e := leftover(n, []string{"elements"}, depth)
			texts = append(texts, more...)
			return e
		case "rich_text_list":
			items, e := list(n, "elements")
			if e != nil {
				return e
			}
			indent, _ := integer(n["indent"])
			if indent < 0 || indent > maxContentDepth {
				indent = 0
			}
			offset, _ := integer(n["offset"])
			for i, item := range items {
				m, _ := item.(map[string]any)
				if str(m["type"]) != "rich_text_section" {
					if e = visit(item, depth+1); e != nil {
						return e
					}
					continue
				}
				if e = spend(depth + 1); e != nil {
					return e
				}
				line, rest, e := inline(m, depth+1)
				mark, known := listMark(str(n["style"]), indent, offset+int64(i)+1)
				if !known {
					mark = "• "
					if n["style"] == "ordered" {
						mark = strconv.FormatInt(offset+int64(i)+1, 10) + ". "
					}
				}
				if line != "" {
					texts = append(texts, strings.Repeat("    ", int(indent))+mark+line)
				}
				texts = append(texts, rest...)
				if e != nil {
					return e
				}
				more, e := leftover(m, []string{"elements"}, depth+1)
				texts = append(texts, more...)
				if e != nil {
					return e
				}
			}
			more, e := leftover(n, []string{"elements"}, depth)
			texts = append(texts, more...)
			return e
		case "file":
			// A file block references a remote or shared file; it is shown by
			// name only and never fetched from the block.
			name := str(n["external_id"])
			if name == "" {
				name = str(n["file_id"])
			}
			texts = append(texts, strings.TrimSpace("file "+label(name)))
			return nil
		case "canvas":
			if id(n["file_id"], "file") {
				texts = append(texts, "canvas "+str(n["file_id"]))
			}
			return nil
		case "usergroup":
			if usergroupPattern.MatchString(str(n["usergroup_id"])) {
				texts = append(texts, "@"+str(n["usergroup_id"]))
			}
			return nil
		case "date":
			s, used := dateText(n)
			if used == nil {
				return nil
			}
			texts = append(texts, strings.Join(strings.Fields(s), " "))
			more, e := leftover(n, used, depth)
			texts = append(texts, more...)
			return e
		case "message_mention":
			text, _ := n["text"].(string)
			link, _ := n["url"].(string)
			text = label(text)
			if text == "" {
				text = "Slack message"
			}
			if id(n["message_ts"], "ts") && id(n["channel_id"], "channel") && Permalink(link, str(n["channel_id"]), false) == nil {
				text = "<" + link + "|" + text + ">"
			}
			texts = append(texts, text)
			return nil
		}
		if e := fileList(n); e != nil {
			return e
		}
		done := map[string]bool{}
		for _, k := range labels {
			v, has := n[k]
			if !has {
				continue
			}
			s, ok := v.(string)
			if !ok {
				if _, isMap := v.(map[string]any); isMap {
					if e := visit(v, depth+1); e != nil {
						return e
					}
				}
				// Other shapes (null, numbers, lists) under a label key are ignored.
				done[k] = true
				continue
			}
			done[k] = true
			if k == "user_id" && kind == "user" && id(s, "user") {
				texts = append(texts, "<@"+s+">")
			} else if s != "" {
				if !known[kind] {
					s = label(s)
				}
				texts = append(texts, s)
			}
		}
		keys := make([]string, 0, len(n))
		for k := range n {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			v := n[k]
			if done[k] || media[k] {
				continue
			}
			if k == "style" {
				// Text styles are maps ({"bold":true}); list and button styles
				// are strings ("bullet", "primary"). Neither carries content.
				if e := cosmetic(v, depth+1); e != nil {
					return e
				}
				continue
			}
			switch v.(type) {
			case map[string]any, []any:
				if e := visit(v, depth+1); e != nil {
					return e
				}
			}
		}
		return nil
	}
	blocks := func(c map[string]any, depth int) error {
		a, e := list(c, "blocks")
		if e != nil {
			return e
		}
		for _, v := range a {
			if m, ok := v.(map[string]any); !ok || str(m["type"]) == "" {
				continue
			}
			if e = visit(v, depth); e != nil {
				return e
			}
		}
		return nil
	}
	// collect reads a value into pieces of its own, apart from the texts.
	collect := func(v any, depth int) ([]string, error) {
		outer := texts
		texts = nil
		e := visit(v, depth)
		found := texts
		texts = outer
		return found, e
	}
	// loose keeps a value found where a text was expected: a number or a
	// truth value as it is written, anything nested as whatever it says. It
	// reports false when there was nothing to keep.
	loose := func(v any, depth int) (bool, error) {
		switch n := v.(type) {
		case nil:
			return false, nil
		case string:
			if n != "" {
				texts = append(texts, n)
			}
			return n != "", nil
		case map[string]any, []any:
			found, e := collect(n, depth)
			texts = append(texts, found...)
			return true, e
		}
		texts = append(texts, fmt.Sprint(v))
		return true, nil
	}
	var attachments func(map[string]any, int) error
	// attachments never stops at a part it cannot read: it keeps what it has
	// read, reads on, and reports the first error once every attachment's
	// plain copy and footer are kept.
	attachments = func(c map[string]any, depth int) error {
		a, first := list(c, "attachments")
		note := func(e error) {
			if e != nil && first == nil {
				first = e
			}
		}
		for _, v := range a {
			if e := spend(depth); e != nil {
				note(e)
			}
			m, ok := v.(map[string]any)
			if !ok {
				_, e := loose(v, depth+1)
				note(e)
				continue
			}
			before := len(texts)
			// sure holds while every part of the attachment is one known
			// exactly and read whole.
			sure := first == nil && only(m, "id", "color", "fallback", "pretext", "author_name", "title", "text", "fields", "footer", "mrkdwn_in", "ts", "blocks", "files", "attachments")
			if _, has := m["blocks"]; has && sure {
				_, sure = written(m, false)
			}
			for _, k := range []string{"pretext", "author_name", "title", "text"} {
				if s, isText := m[k].(string); isText {
					if s != "" {
						texts = append(texts, s)
					}
				} else if kept, e := loose(m[k], depth+1); kept || e != nil {
					sure = false
					note(e)
				}
			}
			if raw, has := m["fields"]; has {
				fields, isList := raw.([]any)
				if !isList {
					sure = false
					_, e := loose(raw, depth+1)
					note(e)
				}
				for _, f := range fields {
					if e := spend(depth + 1); e != nil {
						// Nothing more can be read; what was read stays.
						note(e)
						break
					}
					fm, isMap := f.(map[string]any)
					if !isMap {
						sure = false
						_, e := loose(f, depth+2)
						note(e)
						continue
					}
					if !only(fm, "title", "value", "short") {
						sure = false
					}
					for _, k := range []string{"title", "value"} {
						if s, isText := fm[k].(string); isText {
							if s != "" {
								texts = append(texts, s)
							}
						} else if kept, e := loose(fm[k], depth+2); kept || e != nil {
							sure = false
							note(e)
						}
					}
					// What a field carries beyond its title and value is read too.
					more, e := leftover(fm, []string{"title", "value", "short"}, depth+2)
					texts = append(texts, more...)
					note(e)
				}
			}
			note(fileList(m))
			note(blocks(m, depth+1))
			// The fallback is a plain copy of the attachment for clients that
			// cannot show it. It is left out only when it is exactly a piece
			// already shown, or exactly all of them, and then only when the
			// attachment was read whole and holds nothing that is not known.
			if s, isText := m["fallback"].(string); isText {
				if s != "" && (!sure || first != nil || !repeats(s, texts[before:])) {
					texts = append(texts, s)
				}
			} else {
				_, e := loose(m["fallback"], depth+1)
				note(e)
			}
			if s, isText := m["footer"].(string); isText {
				if s != "" {
					texts = append(texts, s)
				}
			} else {
				_, e := loose(m["footer"], depth+1)
				note(e)
			}
			note(attachments(m, depth+1))
		}
		return first
	}
	if e := fileList(message); e != nil {
		return files, texts, 0, e
	}
	if e := blocks(message, 0); e != nil {
		return files, texts, len(texts), e
	}
	own := len(texts)
	if e := attachments(message, 0); e != nil {
		return files, texts, own, e
	}
	return files, texts, own, nil
}

var mentionPattern = regexp.MustCompile(`<@([UW][A-Z0-9]+)(?:\|[^<>]*)?>`)

func Mentioned(m pluginapi.Message) []string {
	_, texts, e := Content(m)
	if e != nil {
		return nil
	}
	texts = append(texts, str(m["text"]))
	set := map[string]bool{}
	for _, s := range texts {
		for _, hit := range mentionPattern.FindAllStringSubmatch(s, -1) {
			set[hit[1]] = true
		}
	}
	out := []string{}
	for id := range set {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// Name picks a display name from a user record or, for messages posted by an
// app or integration without a user, from the message's own bot fields.
func Name(user pluginapi.Message) string {
	p, _ := user["profile"].(map[string]any)
	if p == nil {
		p, _ = user["user_profile"].(map[string]any)
	}
	bot, _ := user["bot_profile"].(map[string]any)
	for _, v := range []any{p["display_name"], p["real_name"], user["real_name"], user["name"], user["username"], bot["name"], user["id"], user["bot_id"]} {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return "unknown"
}

type Hooks struct{}

func (Hooks) Author(_ context.Context, user pluginapi.Message) (string, error) {
	return Name(user), nil
}

// Text renders everything a message says and never drops any of it. The
// blocks are always rendered. The message text is shown before them, with one
// exception: when it only repeats them. It repeats them when it is, character
// for character, a piece they already show, or the very text the platform
// writes for those blocks (see written). Only spacing at the two ends of a
// text is disregarded, and against the written text one line break right at
// the fence of a code block (see matches), never any other inside it. A
// block, element or field that is not
// known, an unexpected shape and an extraction error all keep the text, on
// either of those two grounds; a repeat is better than a loss.
func (Hooks) Text(_ context.Context, m pluginapi.Message, users map[string]pluginapi.Message) (string, error) {
	out := said(m)
	out = mentionPattern.ReplaceAllStringFunc(out, func(token string) string {
		id := mentionPattern.FindStringSubmatch(token)[1]
		if user := users[id]; user != nil {
			return "@" + Name(user)
		}
		return "@" + id
	})
	return out, nil
}

// said is everything a message says, as Text decides it, still written the
// way the platform writes text (mentions as references).
func said(m pluginapi.Message) string { return say(m, false) }

// shown is what said says, for a reader: the saved-thread page (Show) and
// the thread file's Markdown and plain text (DocumentText) start from it, so
// they show each piece exactly once, like Text does. It differs from said in
// one case. When the message text is the very text the platform writes for
// the blocks, said keeps the blocks and leaves the text out; but the blocks
// are read without their styles, hold four spaces for each tab typed and
// stand right at their code fences, while the text holds all of that as it
// was sent. So shown keeps the text there and leaves those blocks out,
// provided the text reads as the very words the blocks read as (see
// sameWords): the platform writes some blocks in a form that does not read
// back (a style inside a word, an escape typed out), and those stay as said
// has them.
func shown(m pluginapi.Message) string { return say(m, true) }

// sameWords reports whether two texts show a reader the same words, spacing
// and styles aside.
func sameWords(a, b string) bool {
	words := func(text string) string {
		var out strings.Builder
		for _, s := range formatted(text, nil) {
			out.WriteString(strings.Join(strings.Fields(s.Text), ""))
		}
		return out.String()
	}
	return words(a) == words(b)
}

func say(m pluginapi.Message, reader bool) string {
	_, texts, own, e := extract(m)
	if text := str(m["text"]); text != "" {
		// A text that is a piece of the blocks is left out only when every
		// block, element and field is known as well: the same rule as for
		// the text the platform writes.
		// A name written beside a mention is not shown (the person's
		// current name is), so it is not compared either.
		_, known := written(m, false)
		said := mentionPattern.ReplaceAllString(text, "<@$1>")
		switch {
		case e != nil || own == 0 || !known:
			texts = append([]string{text}, texts...)
		case reader && writes(m, said) && sameWords(said, strings.Join(texts[:own], "\n")):
			texts = append([]string{text}, texts[own:]...)
		case repeats(said, texts[:own]) || writes(m, said):
		default:
			texts = append([]string{text}, texts...)
		}
	}
	if e != nil {
		// Extraction limits affect only this item; preserve any text already found.
		texts = append(texts, "[unrendered: "+pluginapi.Redact(e.Error())+"]")
	}
	return strings.Join(texts, "\n")
}
func (Hooks) Validate(ctx context.Context, v pluginapi.Snapshot) error {
	m := v.Manifest
	if (m.Schema != 1 && m.Schema != 2) || m.Platform != "" && m.Platform != "slack" || !id(m.TeamID, "team") || !id(m.Channel, "channel") || !id(m.RootTS, "ts") || Permalink(m.Permalink, m.Channel, true) != nil || len(v.Messages) == 0 || len(v.Messages) != m.MessageCount {
		return pluginapi.ErrInvalid
	}
	files := map[string]bool{}
	seen := map[string]bool{}
	for i, msg := range v.Messages {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !id(msg["ts"], "ts") || seen[str(msg["ts"])] || i == 0 && msg["ts"] != m.RootTS {
			return invalid("message %d has a missing or duplicate timestamp", i)
		}
		// App and integration posts may have no user; when present it must resolve.
		uid, hasUser := msg["user"]
		if hasUser && !id(uid, "user") {
			return invalid("message %s has a malformed author", str(msg["ts"]))
		}
		seen[str(msg["ts"])] = true
		thread, has := msg["thread_ts"]
		if has && thread != m.RootTS || i > 0 && !has {
			return pluginapi.ErrInvalid
		}
		if text, has := msg["text"]; has {
			if _, ok := text.(string); !ok {
				return pluginapi.ErrInvalid
			}
		}
		if hasUser {
			user := v.Users[str(uid)]
			if user == nil || user["id"] != uid {
				return invalid("message %s author %s has no user record", str(msg["ts"]), str(uid))
			}
			if profile, has := user["profile"]; has {
				if _, ok := profile.(map[string]any); !ok {
					return invalid("user %s has a malformed profile", str(uid))
				}
			}
		}
		entries, _, e := Content(msg)
		if e != nil {
			noted := false
			for _, g := range m.Gaps {
				if g.Kind == "unrendered" && g.Message == str(msg["ts"]) {
					noted = true
				}
			}
			if !noted {
				return e
			}
		}
		for _, f := range entries {
			if id(f["id"], "file") {
				files[str(f["id"])] = true
			}
		}
	}
	stored := map[string]bool{}
	for _, f := range m.Files {
		stored[f.ID] = true
	}
	missing := map[string]bool{}
	for _, g := range m.Gaps {
		if g.Kind == "file" {
			missing[g.ID] = true
		}
	}
	// Every referenced file is either stored or recorded as a gap.
	for fid := range files {
		if !stored[fid] && !missing[fid] {
			return invalid("file %s is neither stored nor recorded as missing", fid)
		}
	}
	count := int64(0)
	if v, has := v.Messages[0]["reply_count"]; has {
		var ok bool
		count, ok = integer(v)
		if !ok {
			return pluginapi.ErrInvalid
		}
	}
	// Saved pictures (see avatars.go) are blobs as well; people with the same
	// picture share one.
	pictures := map[string]bool{}
	for _, a := range m.Avatars {
		b, ok := v.Blobs[a.Path]
		if !avatarAuthor.MatchString(a.User) || a.Path != "avatars/"+a.SHA256+".img" || !ok || b.SHA256 != a.SHA256 {
			return invalid("a saved picture is malformed")
		}
		pictures[a.Path] = true
	}
	if count < 0 || m.Schema == 1 && count != int64(len(v.Messages)-1) || m.Schema == 2 && count > int64(len(v.Messages)-1) || len(v.Blobs) != len(m.Files)+len(pictures) {
		return invalid("reply count %d does not match %d stored messages", count, len(v.Messages))
	}
	seen = map[string]bool{}
	for _, f := range m.Files {
		b, ok := v.Blobs[f.Path]
		if m.Schema == 1 && !files[f.ID] || seen[f.ID] || !ok || f.Path != "files/"+f.ID+".bin" || FileURL(f.URL) != nil || b.Size != f.Size || b.SHA256 != f.SHA256 {
			return pluginapi.ErrInvalid
		}
		seen[f.ID] = true
	}
	return nil
}
func Event(raw pluginapi.Message) pluginapi.Event {
	kind := str(raw["type"])
	var channel, ts, typ, added string
	switch kind {
	case "channel_rename", "group_rename":
		ch, _ := raw["channel"].(map[string]any)
		if c := str(ch["id"]); id(c, "channel") {
			return pluginapi.Event{Channel: c, Kind: pluginapi.EventChannel}
		}
		return pluginapi.Event{}
	case "reaction_added", "reaction_removed":
		item, ok := raw["item"].(map[string]any)
		if !ok || item["type"] != "message" {
			return pluginapi.Event{}
		}
		channel, ts, typ = str(item["channel"]), str(item["ts"]), "reaction"
		if kind == "reaction_added" {
			added = baseReaction(str(raw["reaction"]))
		}
	case "message":
		message := map[string]any(raw)
		if raw["subtype"] == "message_changed" {
			message, _ = raw["message"].(map[string]any)
		} else if raw["subtype"] == "message_deleted" {
			message, _ = raw["previous_message"].(map[string]any)
		}
		channel, ts, typ = str(raw["channel"]), str(message["thread_ts"]), "message"
		if ts == "" {
			ts = str(message["ts"])
		}
	default:
		return pluginapi.Event{}
	}
	if !id(channel, "channel") || !id(ts, "ts") {
		return pluginapi.Event{}
	}
	return pluginapi.Event{Channel: channel, RootTS: ts, Kind: typ, Reaction: added}
}

// The saved-thread page shows a message the way Slack does. Show hands it the
// message in plain pieces; the page decides how each piece looks. These types
// are aliases of unnamed structs so the host can declare the very same shape
// without importing this package.

// Span is one run of formatted text. Kind is "text", "link" (URL holds an
// http, https or mailto address), "mention", "channel" (URL holds the
// channel's id when Text is empty, so the host can name it), "emoji", "code"
// (inline), "pre" (a code block) or "break" (a new line). Quote marks a line
// of a quote.
type Span = struct {
	Kind, Text, URL             string
	Bold, Italic, Strike, Quote bool
}

// ShownFile is a file a message carries. Image marks a picture the page may
// show inline once it has checked the saved bytes.
type ShownFile = struct {
	ID, Name string
	Image    bool
	Size     int64
}

// ShownReaction is one reaction pill. Match lists the names a workflow's
// trigger may use for it; Who names the people known to the saved thread.
type ShownReaction = struct {
	Name, Glyph string
	Match, Who  []string
	Count       int
}

// Shown is a message ready to display. Person is the key of the author's
// saved picture (see avatars.go); App marks an app or bot.
type Shown = struct {
	Author, Person string
	App, Edited    bool
	Spans          []Span
	Files          []ShownFile
	Reactions      []ShownReaction
}

// Show describes a message for the saved-thread page. Its text is what Text
// shows, read for a reader (see shown), so a message never shows a piece
// twice.
func (Hooks) Show(ctx context.Context, m pluginapi.Message, users map[string]pluginapi.Message) (Shown, error) {
	if e := ctx.Err(); e != nil {
		return Shown{}, e
	}
	var v Shown
	uid := str(m["user"])
	author := m
	if uid != "" && users[uid] != nil {
		author = users[uid]
	}
	v.Author = Name(author)
	// The same key avatarSource saves the picture under.
	if avatarAuthor.MatchString(uid) {
		v.Person = uid
	} else if uid == "" && avatarAuthor.MatchString(str(m["bot_id"])) {
		v.Person = str(m["bot_id"])
	}
	isBot, _ := author["is_bot"].(bool)
	v.App = isBot || str(m["bot_id"]) != "" && uid == "" || str(m["subtype"]) == "bot_message"
	_, v.Edited = m["edited"].(map[string]any)
	v.Spans = formatted(shown(m), users)
	files, _, _ := Content(m)
	for _, f := range files {
		fid := str(f["id"])
		if !id(fid, "file") {
			continue
		}
		size, _ := integer(f["size"])
		name := strings.Join(strings.Fields(str(f["name"])), " ")
		if name == "" {
			name = strings.Join(strings.Fields(str(f["title"])), " ")
		}
		switch str(f["mimetype"]) {
		case "image/png", "image/jpeg", "image/gif", "image/webp":
			v.Files = append(v.Files, ShownFile{ID: fid, Name: name, Image: true, Size: size})
		default:
			v.Files = append(v.Files, ShownFile{ID: fid, Name: name, Size: size})
		}
	}
	reactions, _ := m["reactions"].([]any)
	for _, raw := range reactions {
		r, _ := raw.(map[string]any)
		name := str(r["name"])
		if !reactionPattern.MatchString(name) {
			continue
		}
		count, _ := integer(r["count"])
		who := []string{}
		people, _ := r["users"].([]any)
		for _, p := range people {
			if u := users[str(p)]; u != nil {
				who = append(who, Name(u))
			}
		}
		if count < int64(len(people)) {
			count = int64(len(people))
		}
		v.Reactions = append(v.Reactions, ShownReaction{Name: name, Glyph: Glyph(name), Match: []string{name, baseReaction(name)}, Who: who, Count: int(count)})
	}
	return v, nil
}

// formatted reads Slack's own text formatting into spans: code blocks, quotes,
// bold, italic, strike, inline code, links, mentions, channels and emoji.
// Everything else stays text, entities unescaped. A malformed marker is shown
// as it was written.
func formatted(text string, users map[string]pluginapi.Message) []Span {
	// The private-use characters stand in for atoms below; a message's own
	// are shown as the replacement character.
	text = strings.Map(func(r rune) rune {
		if r >= atomBase && r < atomBase+maxAtoms {
			return '�'
		}
		return r
	}, text)
	var out []Span
	for {
		i := strings.Index(text, "```")
		j := -1
		if i >= 0 {
			j = strings.Index(text[i+3:], "```")
		}
		if j < 0 {
			return lines(out, text, users)
		}
		out = lines(out, strings.TrimSuffix(text[:i], "\n"), users)
		code := text[i+3 : i+3+j]
		code = strings.TrimSuffix(strings.TrimPrefix(code, "\n"), "\n")
		out = append(out, Span{Kind: "pre", Text: unescape.Replace(code)})
		text = strings.TrimPrefix(text[i+3+j+3:], "\n")
		if text == "" {
			return out
		}
	}
}

const atomBase, maxAtoms = '', 6000

var atomPattern = regexp.MustCompile("<[^<>\n]+>|`[^`\n]+`|:[a-z0-9_+'-]+:(?::skin-tone-[2-6]:)?")

// lines reads text outside code blocks, one line at a time.
func lines(out []Span, text string, users map[string]pluginapi.Message) []Span {
	if text == "" {
		return out
	}
	all := false
	for k, line := range strings.Split(text, "\n") {
		if k > 0 {
			out = append(out, Span{Kind: "break"})
		}
		quote := all
		if rest, ok := strings.CutPrefix(line, "&gt;&gt;&gt;"); ok && !all {
			// Three marks quote the rest of the message.
			all, quote, line = true, true, strings.TrimPrefix(rest, " ")
		} else if rest, ok := strings.CutPrefix(line, "&gt;"); ok && !all {
			quote, line = true, strings.TrimPrefix(rest, " ")
		}
		var atoms []Span
		line = atomPattern.ReplaceAllStringFunc(line, func(token string) string {
			if len(atoms) >= maxAtoms {
				return token
			}
			a := atom(token, users)
			if a.Kind == "text" && a.Text == unescape.Replace(token) {
				// Shown as written: it stays part of the words around it.
				return token
			}
			atoms = append(atoms, a)
			return string(atomBase + rune(len(atoms)-1))
		})
		start := len(out)
		out = styled([]rune(line), Span{Kind: "text"}, atoms, out)
		if quote {
			if start == len(out) {
				out = append(out, Span{Kind: "text"})
			}
			for i := start; i < len(out); i++ {
				out[i].Quote = true
			}
		}
	}
	return out
}

// atom reads one marked-up token: a reference in angle brackets, inline code
// or an emoji name.
func atom(token string, users map[string]pluginapi.Message) Span {
	switch {
	case strings.HasPrefix(token, "`"):
		return Span{Kind: "code", Text: unescape.Replace(token[1 : len(token)-1])}
	case strings.HasPrefix(token, ":"):
		name := strings.Trim(token, ":")
		if g := Glyph(name); g != "" {
			if tone := strings.Index(name, "::skin-tone-"); tone > 0 {
				if t := skinGlyph[name[tone+len("::skin-tone-"):]]; t != "" {
					g += t
				}
			}
			return Span{Kind: "emoji", Text: g}
		}
		if strings.ContainsAny(name, "abcdefghijklmnopqrstuvwxyz") && !strings.Contains(name, "::") {
			// A custom emoji: its picture is never loaded, so its name shows.
			return Span{Kind: "emoji", Text: token}
		}
		return Span{Kind: "text", Text: token}
	}
	inner := token[1 : len(token)-1]
	ref, shown, labelled := strings.Cut(inner, "|")
	shown = unescape.Replace(shown)
	switch {
	case strings.HasPrefix(ref, "@"):
		if user := users[ref[1:]]; user != nil {
			return Span{Kind: "mention", Text: "@" + Name(user)}
		}
		if labelled && shown != "" {
			return Span{Kind: "mention", Text: "@" + strings.TrimPrefix(shown, "@")}
		}
		return Span{Kind: "mention", Text: "@someone"}
	case strings.HasPrefix(ref, "#"):
		if labelled && shown != "" {
			return Span{Kind: "channel", Text: "#" + strings.TrimPrefix(shown, "#")}
		}
		if id(ref[1:], "channel") {
			return Span{Kind: "channel", URL: ref[1:]}
		}
		return Span{Kind: "channel", Text: "#channel"}
	case strings.HasPrefix(ref, "!"):
		word := ref[1:]
		switch {
		case word == "here" || word == "channel" || word == "everyone":
			return Span{Kind: "mention", Text: "@" + word}
		case strings.HasPrefix(word, "subteam^"):
			if labelled && shown != "" {
				return Span{Kind: "mention", Text: "@" + strings.TrimPrefix(shown, "@")}
			}
			return Span{Kind: "mention", Text: "@group"}
		case labelled && shown != "":
			return Span{Kind: "text", Text: shown}
		}
		word, _, _ = strings.Cut(word, "^")
		return Span{Kind: "text", Text: word}
	}
	address := unescape.Replace(ref)
	if u, e := url.Parse(address); e == nil && (u.Scheme == "https" || u.Scheme == "http" || u.Scheme == "mailto") && u.User == nil {
		if !labelled || shown == "" {
			shown = strings.TrimPrefix(address, "mailto:")
		}
		return Span{Kind: "link", Text: shown, URL: address}
	}
	if labelled && shown != "" && strings.Contains(ref, ":") {
		// Another kind of address (an app link, a phone number): its label.
		return Span{Kind: "text", Text: shown}
	}
	// Not a reference at all: shown as it was written.
	return Span{Kind: "text", Text: unescape.Replace(token)}
}

// skinGlyph is the Unicode modifier for Slack's skin tones 2 to 6.
var skinGlyph = map[string]string{"2": "\U0001F3FB", "3": "\U0001F3FC", "4": "\U0001F3FD", "5": "\U0001F3FE", "6": "\U0001F3FF"}

// styled reads *bold*, _italic_ and ~strike~ in one line. A marker opens
// only at the start of a word and closes only at the end of one, as in
// Slack, so snake_case and 2*3*4 stay as written.
func styled(rs []rune, style Span, atoms []Span, out []Span) []Span {
	var text []rune
	flush := func() {
		if len(text) > 0 {
			s := style
			s.Kind, s.Text = "text", unescape.Replace(string(text))
			out = append(out, s)
			text = nil
		}
	}
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		if r >= atomBase && r < atomBase+maxAtoms && int(r-atomBase) < len(atoms) {
			flush()
			a := atoms[r-atomBase]
			a.Bold, a.Italic, a.Strike = style.Bold, style.Italic, style.Strike
			out = append(out, a)
			continue
		}
		if (r == '*' || r == '_' || r == '~') && i+1 < len(rs) && !unicode.IsSpace(rs[i+1]) && rs[i+1] != r && (i == 0 || !wordRune(rs[i-1])) {
			if j := closing(rs, i); j > 0 {
				flush()
				inner := style
				switch r {
				case '*':
					inner.Bold = true
				case '_':
					inner.Italic = true
				default:
					inner.Strike = true
				}
				out = styled(rs[i+1:j], inner, atoms, out)
				i = j
				continue
			}
		}
		text = append(text, r)
	}
	flush()
	return out
}

// closing finds the marker that closes the one at i, or -1.
func closing(rs []rune, i int) int {
	for j := i + 2; j < len(rs); j++ {
		if rs[j] == rs[i] && !unicode.IsSpace(rs[j-1]) && (j == len(rs)-1 || !wordRune(rs[j+1])) {
			return j
		}
	}
	return -1
}

func wordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r >= atomBase && r < atomBase+maxAtoms
}
