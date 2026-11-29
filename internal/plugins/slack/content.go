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

// written returns the message text that is kept beside rich text blocks:
// bold as *x*, italic as _x_, strike as ~x~, code as `x`, links, mentions,
// emoji and dates as their tokens, lists, quotes and preformatted text as
// their lines. It reports false for anything it does not know how to write
// exactly: a block that is not rich text, an unknown run, an unexpected
// shape, a field it does not know. It guesses nothing and passes over
// nothing, so a text equal to it says all that the blocks say.
func written(m pluginapi.Message) (string, bool) {
	blocks, ok := m["blocks"].([]any)
	if !ok || len(blocks) == 0 || len(blocks) > maxList {
		return "", false
	}
	var parts []string
	for _, v := range blocks {
		block, _ := v.(map[string]any)
		elements, ok := block["elements"].([]any)
		if str(block["type"]) != "rich_text" || !ok || len(elements) > maxList || !only(block, "type", "block_id", "elements") {
			return "", false
		}
		for _, v := range elements {
			n, _ := v.(map[string]any)
			kind := str(n["type"])
			if !only(n, "type", "elements", "style", "indent", "offset", "border", "language") {
				return "", false
			}
			switch kind {
			case "rich_text_section", "rich_text_preformatted", "rich_text_quote":
				line, ok := writtenRuns(n, kind != "rich_text_preformatted")
				if !ok {
					return "", false
				}
				switch kind {
				case "rich_text_preformatted":
					line = "```" + line + "```"
				case "rich_text_quote":
					line = "&gt; " + strings.ReplaceAll(line, "\n", "\n&gt; ")
				}
				parts = append(parts, line)
			case "rich_text_list":
				items, ok := n["elements"].([]any)
				if !ok || len(items) > maxList {
					return "", false
				}
				indent, offset := int64(0), int64(0)
				if v, has := n["indent"]; has {
					if indent, ok = integer(v); !ok || indent < 0 || indent > maxContentDepth {
						return "", false
					}
				}
				if v, has := n["offset"]; has {
					if offset, ok = integer(v); !ok || offset < 0 {
						return "", false
					}
				}
				for i, item := range items {
					m, _ := item.(map[string]any)
					if str(m["type"]) != "rich_text_section" || !only(m, "type", "elements") {
						return "", false
					}
					line, ok := writtenRuns(m, true)
					if !ok {
						return "", false
					}
					var mark string
					switch {
					case n["style"] == "bullet":
						mark = []string{"•", "◦", "▪︎"}[indent%3] + " "
					case n["style"] == "ordered" && indent == 0:
						mark = strconv.FormatInt(offset+int64(i)+1, 10) + ". "
					default:
						// Nested numbering is lettered; it is not guessed here.
						return "", false
					}
					parts = append(parts, strings.Repeat("    ", int(indent))+mark+line)
				}
			default:
				return "", false
			}
		}
	}
	return strings.Join(parts, "\n"), true
}

// writtenRuns writes the runs of one rich text line. With styled unset, as in
// preformatted text, the runs carry no style marks.
func writtenRuns(n map[string]any, styled bool) (string, bool) {
	runs, ok := n["elements"].([]any)
	if !ok || len(runs) > maxList {
		return "", false
	}
	var line strings.Builder
	for _, run := range runs {
		m, _ := run.(map[string]any)
		text, isText := m["text"].(string)
		if _, has := m["text"]; has && !isText {
			return "", false
		}
		fields := map[string][]string{"text": {"text"}, "link": {"url", "text", "unsafe"}, "emoji": {"name", "unicode", "skin_tone"}, "user": {"user_id"}, "channel": {"channel_id"}, "usergroup": {"usergroup_id"}, "broadcast": {"range"}, "date": {"timestamp", "format", "url", "fallback"}}
		if !only(m, append([]string{"type", "style"}, fields[str(m["type"])]...)...) {
			return "", false
		}
		var s string
		switch str(m["type"]) {
		case "text":
			if !isText {
				return "", false
			}
			s = escape.Replace(text)
		case "link":
			address, _ := m["url"].(string)
			if address == "" {
				return "", false
			}
			s = "<" + escape.Replace(address) + ">"
			if text != "" && text != address {
				s = "<" + escape.Replace(address) + "|" + escape.Replace(text) + ">"
			}
		case "emoji":
			name := str(m["name"])
			if name == "" || strings.ContainsAny(name, ": \t\n&<>") {
				return "", false
			}
			s = ":" + name + ":"
			if v, has := m["skin_tone"]; has {
				tone, ok := integer(v)
				if !ok || tone < 2 || tone > 6 {
					return "", false
				}
				s += ":skin-tone-" + strconv.FormatInt(tone, 10) + ":"
			}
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
			if !ok || stamp < 0 || format == "" || fallback == "" || strings.ContainsAny(format+fallback, "^|") {
				return "", false
			}
			s = "<!date^" + strconv.FormatInt(stamp, 10) + "^" + escape.Replace(format)
			if v, has := m["url"]; has {
				address, _ := v.(string)
				if address == "" || strings.ContainsAny(address, "^|") {
					return "", false
				}
				s += "^" + escape.Replace(address)
			}
			s += "|" + escape.Replace(fallback) + ">"
		default:
			return "", false
		}
		if v, has := m["style"]; has {
			style, ok := v.(map[string]any)
			if !ok {
				return "", false
			}
			// Marks enclose the words; spacing at the ends of a run stays
			// outside them. Code is innermost, bold outermost.
			core := s
			if isText && str(m["type"]) == "text" {
				core = strings.TrimSpace(s)
			}
			at := strings.Index(s, core)
			before, after := s[:at], s[at+len(core):]
			for _, mark := range [][2]string{{"code", "`"}, {"strike", "~"}, {"italic", "_"}, {"bold", "*"}} {
				on, isBool := style[mark[0]].(bool)
				if _, has := style[mark[0]]; has && !isBool {
					return "", false
				}
				if on && styled && core != "" {
					core = mark[1] + core + mark[1]
				}
			}
			s = before + core + after
		}
		line.WriteString(s)
	}
	return line.String(), true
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
	// inline renders the runs of one rich text line as a single text. Runs
	// continue each other mid-sentence, so they are joined as they stand.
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
			ok := false
			switch str(m["type"]) {
			case "text":
				s, ok = escape.Replace(text), isText
			case "link":
				if address, has := m["url"].(string); has && address != "" {
					s, ok = "<"+escape.Replace(address)+">", true
					if isText && text != "" && text != address {
						s = "<" + escape.Replace(address) + "|" + escape.Replace(text) + ">"
					}
				}
			case "emoji":
				if name := str(m["name"]); name != "" {
					s, ok = ":"+escape.Replace(name)+":", true
					if tone, has := integer(m["skin_tone"]); has && tone >= 2 && tone <= 6 {
						s += ":skin-tone-" + strconv.FormatInt(tone, 10) + ":"
					}
				}
			case "user":
				if id(m["user_id"], "user") {
					s, ok = "<@"+str(m["user_id"])+">", true
				}
			case "channel":
				if id(m["channel_id"], "channel") {
					s, ok = "<#"+str(m["channel_id"])+">", true
				}
			case "broadcast":
				if scope := str(m["range"]); scope != "" {
					s, ok = "<!"+escape.Replace(scope)+">", true
				}
			}
			if ok {
				if e = spend(depth + 1); e != nil {
					return "", nil, e
				}
				line.WriteString(s)
				continue
			}
			// Any other run, or one with an unexpected shape, is read like
			// every other element and its texts follow the line.
			outer := texts
			texts = nil
			e = visit(run, depth+1)
			rest = append(rest, texts...)
			texts = outer
			if e != nil {
				return "", nil, e
			}
		}
		return strings.TrimSuffix(line.String(), "\n"), rest, nil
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
			if e != nil {
				return e
			}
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
			return nil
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
				if e != nil {
					return e
				}
				mark := "• "
				if n["style"] == "ordered" {
					mark = strconv.FormatInt(offset+int64(i)+1, 10) + ". "
				}
				if line != "" {
					texts = append(texts, strings.Repeat("    ", int(indent))+mark+line)
				}
				texts = append(texts, rest...)
			}
			return nil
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
			fallback, ok := n["fallback"].(string)
			if !ok {
				stamp, valid := integer(n["timestamp"])
				if !valid || stamp < 0 {
					return nil
				}
				fallback = "date " + strconv.FormatInt(stamp, 10)
			}
			texts = append(texts, label(fallback))
			return nil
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
	var attachments func(map[string]any, int) error
	attachments = func(c map[string]any, depth int) error {
		a, e := list(c, "attachments")
		if e != nil {
			return e
		}
		for _, v := range a {
			if e = spend(depth); e != nil {
				return e
			}
			m, ok := v.(map[string]any)
			if !ok {
				continue
			}
			before := len(texts)
			for _, k := range []string{"pretext", "author_name", "title", "text"} {
				if s, _ := m[k].(string); s != "" {
					texts = append(texts, s)
				}
			}
			fields, e := list(m, "fields")
			if e != nil {
				return e
			}
			for _, f := range fields {
				if e = spend(depth + 1); e != nil {
					return e
				}
				fm, ok := f.(map[string]any)
				if !ok {
					continue
				}
				for _, k := range []string{"title", "value"} {
					if s, _ := fm[k].(string); s != "" {
						texts = append(texts, s)
					}
				}
			}
			if e = fileList(m); e != nil {
				return e
			}
			if e = blocks(m, depth+1); e != nil {
				return e
			}
			// The fallback is a plain copy of the attachment for clients that
			// cannot show it. It is left out only when it is exactly a piece
			// already shown, or exactly all of them.
			if s, _ := m["fallback"].(string); s != "" && !repeats(s, texts[before:]) {
				texts = append(texts, s)
			}
			if s, _ := m["footer"].(string); s != "" {
				texts = append(texts, s)
			}
			if e = attachments(m, depth+1); e != nil {
				return e
			}
		}
		return nil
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
// message text is always shown, with one exception: when it is, character for
// character, a piece its blocks already show. The blocks are always shown,
// with one exception: when they are rich text whose written form is exactly
// the message text, which then stands for them, style marks included. Only
// spacing at the two ends of a text is disregarded, never inside it. Anything
// else shows both the text and the blocks; a repeat is better than a loss.
func (Hooks) Text(_ context.Context, m pluginapi.Message, users map[string]pluginapi.Message) (string, error) {
	_, texts, own, e := extract(m)
	if text := str(m["text"]); text != "" {
		form, ok := written(m)
		switch {
		case e == nil && repeats(text, texts[:own]):
		case e == nil && ok && strings.TrimSpace(text) == strings.TrimSpace(form):
			texts = append([]string{text}, texts[own:]...)
		default:
			texts = append([]string{text}, texts...)
		}
	}
	if e != nil {
		// Extraction limits affect only this item; preserve any text already found.
		texts = append(texts, "[unrendered: "+pluginapi.Redact(e.Error())+"]")
	}
	out := strings.Join(texts, "\n")
	out = mentionPattern.ReplaceAllStringFunc(out, func(token string) string {
		id := mentionPattern.FindStringSubmatch(token)[1]
		if user := users[id]; user != nil {
			return "@" + Name(user)
		}
		return "@" + id
	})
	return out, nil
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
	if count < 0 || m.Schema == 1 && count != int64(len(v.Messages)-1) || m.Schema == 2 && count > int64(len(v.Messages)-1) || len(v.Blobs) != len(m.Files) {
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
	var channel, ts, typ string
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
	return pluginapi.Event{Channel: channel, RootTS: ts, Kind: typ}
}
