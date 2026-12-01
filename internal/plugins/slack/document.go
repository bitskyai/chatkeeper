package slack

import (
	"context"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// DocumentText writes a message for the thread file: as Markdown and as
// plain words. Both are read from the very spans the saved-thread page shows
// (see shown and formatted), so the file and the page never disagree: the
// platform's escapes are decoded, a link is a Markdown link or its label and
// address, a code block stands between fences on lines of their own with its
// tabs kept, and bold, italic, strike and inline code are Markdown's.
func (Hooks) DocumentText(ctx context.Context, m pluginapi.Message, users map[string]pluginapi.Message) (string, string, error) {
	if e := ctx.Err(); e != nil {
		return "", "", e
	}
	spans := formatted(shown(m), users)
	return documentMarkdown(spans), documentPlain(spans), nil
}

// unnamedChannel stands for a channel the text names by its id alone.
const unnamedChannel = "#unnamed channel"

// documentLine is one line of a message, or one code block.
type documentLine struct {
	spans []Span
	pre   bool
	code  string
}

// documentLines splits spans at their line breaks and code blocks.
func documentLines(spans []Span) []documentLine {
	lines := []documentLine{}
	open := false
	for _, s := range spans {
		switch s.Kind {
		case "break":
			if !open {
				lines = append(lines, documentLine{})
			}
			open = false
		case "pre":
			lines = append(lines, documentLine{pre: true, code: s.Text})
			// The line a code block ends is over with it.
			open = true
			lines = append(lines, documentLine{})
		default:
			if !open {
				lines = append(lines, documentLine{})
				open = true
			}
			last := &lines[len(lines)-1]
			last.spans = append(last.spans, s)
		}
	}
	// The empty line opened after a code block holds only what follows it.
	out := lines[:0]
	for i, l := range lines {
		if !l.pre && len(l.spans) == 0 && i > 0 && lines[i-1].pre {
			continue
		}
		out = append(out, l)
	}
	return out
}

func (l documentLine) quoted() bool { return len(l.spans) > 0 && l.spans[0].Quote }

// documentPlain is a message as plain words: no marks, a link as its label
// and address, a quote behind "> " and code on lines of its own.
func documentPlain(spans []Span) string {
	var out []string
	afterPre := false
	for _, l := range documentLines(spans) {
		if l.pre {
			out, afterPre = append(out, l.code), true
			continue
		}
		var b strings.Builder
		for _, s := range l.spans {
			switch {
			case s.Kind == "link" && s.Text != s.URL && s.Text != strings.TrimPrefix(s.URL, "mailto:"):
				b.WriteString(s.Text + " (" + s.URL + ")")
			case s.Kind == "channel" && s.Text == "":
				b.WriteString(unnamedChannel)
			default:
				b.WriteString(s.Text)
			}
		}
		out, afterPre = append(out, documentEdge(b.String(), l.quoted(), afterPre)), false
	}
	return strings.Trim(strings.Join(out, "\n"), "\n")
}

// documentEdge finishes a line: spacing at its end says nothing (and two
// spaces there are a line break in Markdown), nor does spacing between a
// code block and the words typed right behind it; a quote stands behind its
// mark.
func documentEdge(line string, quote, afterPre bool) string {
	line = strings.TrimRightFunc(line, unicode.IsSpace)
	if afterPre {
		line = strings.TrimLeft(line, " ")
	}
	if quote {
		return strings.TrimRight("> "+line, " ")
	}
	return line
}

// documentMarkdown is a message as Markdown. Lines stay lines; a quote and a
// code block are set apart by an empty line, as Markdown needs.
func documentMarkdown(spans []Span) string {
	const (
		none = iota
		words
		quote
		pre
	)
	var out []string
	last := none
	gap := func() {
		if len(out) > 0 && out[len(out)-1] != "" {
			out = append(out, "")
		}
	}
	for _, l := range documentLines(spans) {
		if l.pre {
			gap()
			fence := markdownFence(l.code, 3)
			out = append(out, fence, l.code, fence)
			last = pre
			continue
		}
		kind := words
		if l.quoted() {
			kind = quote
		}
		if last != none && last != kind {
			gap()
		}
		line := documentEdge(markdownLine(l.spans), kind == quote, last == pre)
		if line == "" && last != none && last != kind {
			// The empty line is there already.
			last = kind
			continue
		}
		out, last = append(out, line), kind
	}
	return strings.Trim(strings.Join(out, "\n"), "\n")
}

// markdownFence is a run of backticks longer than any in the code, and at
// least min long.
func markdownFence(code string, min int) string {
	longest, run := 0, 0
	for _, r := range code {
		if r == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	return strings.Repeat("`", max(min, longest+1))
}

// markdownLine writes the spans of one line. Neighbours of one style share
// its marks, and spacing at the ends of a styled run stands outside them,
// where Markdown reads the marks.
func markdownLine(spans []Span) string {
	// A carriage return is a line break to Markdown, and code pieces that
	// touch would read as one run of backticks.
	var line []Span
	tildes := 0
	for _, s := range spans {
		s.Text = strings.ReplaceAll(s.Text, "\r", " ")
		if s.Strike {
			tildes = 2
		}
		if s.Kind != "code" {
			tildes += strings.Count(s.Text, "~")
		}
		if n := len(line) - 1; n >= 0 && s.Kind == "code" && line[n].Kind == "code" && sameStyle(s, line[n]) {
			line[n].Text += s.Text
			continue
		}
		line = append(line, s)
	}
	glued := markdownGlued(line)
	var b strings.Builder
	for i := 0; i < len(line); {
		j := i
		var inner strings.Builder
		for ; j < len(line) && sameStyle(line[j], line[i]); j++ {
			markdownJoin(&inner, markdownSpan(line[j], tildes > 1, glued[j]))
		}
		text := inner.String()
		open, shut := "", ""
		if line[i].Bold {
			open, shut = open+"**", "**"+shut
		}
		if line[i].Italic {
			open, shut = open+"_", "_"+shut
		}
		if line[i].Strike {
			open, shut = open+"~~", "~~"+shut
		}
		body := strings.TrimSpace(text)
		if open == "" || body == "" {
			markdownJoin(&b, text)
		} else {
			lead := text[:len(text)-len(strings.TrimLeftFunc(text, unicode.IsSpace))]
			tail := text[len(strings.TrimRightFunc(text, unicode.IsSpace)):]
			markdownJoin(&b, lead+open+body+shut+tail)
		}
		i = j
	}
	return markdownStart(b.String())
}

// markdownGlued reports which spans run into code or a link with no spacing
// between.
func markdownGlued(line []Span) []bool {
	glued := make([]bool, len(line))
	on := false
	for i := len(line) - 1; i >= 0; i-- {
		s := line[i]
		on = on && strings.TrimRightFunc(s.Text, unicode.IsSpace) == s.Text
		glued[i] = on
		on = s.Kind == "code" || s.Kind == "link" || on && !strings.ContainsFunc(s.Text, unicode.IsSpace)
	}
	return glued
}

// markdownUnlinked keeps the last words of an escaped text from being read as
// a bare address, which would take in the marks of what stands right behind.
func markdownUnlinked(text string) string {
	i := strings.LastIndexFunc(text, unicode.IsSpace) + 1
	for i < len(text) && !utf8.RuneStart(text[i]) {
		i++
	}
	return text[:i] + strings.NewReplacer(":", `\:`, "w.", `w\.`).Replace(text[i:])
}

func sameStyle(a, b Span) bool {
	return a.Bold == b.Bold && a.Italic == b.Italic && a.Strike == b.Strike
}

// markdownJoin adds a piece to a line, so that the two mean together what
// they mean apart: a "!" right before a link would make it an image, and an
// "&" right before a word a character reference.
func markdownJoin(b *strings.Builder, piece string) {
	s := b.String()
	if s != "" && piece != "" {
		end, c := s[len(s)-1], piece[0]
		letter := c == '#' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
		escaped := (len(s)-1-len(strings.TrimRight(s[:len(s)-1], `\`)))%2 == 1
		if !escaped && (end == '!' && c == '[' || end == '&' && letter) {
			b.Reset()
			b.WriteString(s[:len(s)-1] + `\` + s[len(s)-1:])
		}
	}
	b.WriteString(piece)
}

var (
	// markdownMark is a mark that makes a heading or a quote of its line.
	markdownMark = regexp.MustCompile(`^[ \t]*[#>]`)
	// markdownRule is a line that makes a rule, a heading or a table of the
	// lines around it. A table's rows are cut at their bars even inside code.
	markdownRule = regexp.MustCompile(`^[ \t]*[-=:|+][-=:|+ \t]*$`)
)

// markdownStart keeps a line's own first character from deciding what the
// line is.
func markdownStart(line string) string {
	if markdownMark.MatchString(line) || markdownRule.MatchString(line) {
		rest := strings.TrimLeft(line, " \t")
		return line[:len(line)-len(rest)] + `\` + rest
	}
	return line
}

// markdownSpan writes one span without its style marks. A glued one stands
// right before code or a link.
func markdownSpan(s Span, tildes, glued bool) string {
	plain := func(text string) string {
		if glued {
			return markdownUnlinked(text)
		}
		return text
	}
	switch s.Kind {
	case "code":
		ticks := markdownFence(s.Text, 1)
		if strings.HasPrefix(s.Text, "`") || strings.HasSuffix(s.Text, "`") {
			return ticks + " " + s.Text + " " + ticks
		}
		return ticks + s.Text + ticks
	case "link":
		address := markdownDestination(s.URL)
		text := markdownEscape(s.Text, tildes)
		if s.Text == s.URL && address == s.URL && text == s.Text && !glued {
			// A bare address that Markdown reads back as written.
			return s.URL
		}
		if s.Text == strings.TrimPrefix(s.URL, "mailto:") && s.Text != s.URL {
			return plain(text)
		}
		return "[" + text + "](" + address + ")"
	case "channel":
		if s.Text == "" {
			return unnamedChannel
		}
	}
	return plain(markdownEscape(s.Text, tildes))
}

// markdownDestination writes a link address so Markdown reads it back as
// exactly that address: a character that could start or end markup, should
// Markdown not take the link for one, and an ampersand that would start a
// character reference are escaped (Markdown decodes escapes and references in
// an address too), and an address with spacing or brackets stands between
// angle brackets.
func markdownDestination(url string) string {
	var b strings.Builder
	for i, r := range url {
		switch {
		case r == '<':
			b.WriteString("&lt;")
			continue
		case strings.ContainsRune("\\`[]>|", r), r == '&' && markdownEntity.MatchString(url[i:min(len(url), i+40)]):
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	if strings.ContainsAny(url, "()") || strings.ContainsFunc(url, unicode.IsSpace) {
		return "<" + b.String() + ">"
	}
	return b.String()
}

// markdownEntity is what Markdown would read as a character reference.
var markdownEntity = regexp.MustCompile(`^&(?:#[0-9]{1,7}|#[xX][0-9a-fA-F]{1,6}|[A-Za-z][A-Za-z0-9]{1,31});`)

// markdownEscape keeps a text's own characters from being read as Markdown,
// and no more than that, so the file still reads well as it is: an
// underscore inside a word and a lone tilde in its line mean nothing and
// stay. A "<" is a character reference, not escaped with a backslash: a
// Markdown that links bare addresses takes the backslash for the end of the
// address before it, and what follows for HTML.
func markdownEscape(text string, tildes bool) string {
	rs := []rune(text)
	word := func(i int) bool { return i >= 0 && i < len(rs) && (unicode.IsLetter(rs[i]) || unicode.IsDigit(rs[i])) }
	var b strings.Builder
	for i, r := range rs {
		switch {
		case r == '<':
			b.WriteString("&lt;")
			continue
		case r == '\\' || r == '`' || r == '*' || r == '[' || r == ']',
			r == '_' && !(word(i-1) && word(i+1)),
			r == '~' && tildes,
			r == '&' && markdownEntity.MatchString(string(rs[i:min(len(rs), i+40)])):
			b.WriteRune('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}
