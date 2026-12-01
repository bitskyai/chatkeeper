package slack

import (
	"context"
	"regexp"
	"strings"
	"unicode"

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
	var b strings.Builder
	for i := 0; i < len(spans); {
		j := i
		var inner strings.Builder
		for ; j < len(spans) && spans[j].Bold == spans[i].Bold && spans[j].Italic == spans[i].Italic && spans[j].Strike == spans[i].Strike; j++ {
			inner.WriteString(markdownSpan(spans[j], i == 0 && j == 0))
		}
		text := inner.String()
		open, shut := "", ""
		if spans[i].Bold {
			open, shut = open+"**", "**"+shut
		}
		if spans[i].Italic {
			open, shut = open+"_", "_"+shut
		}
		if spans[i].Strike {
			open, shut = open+"~~", "~~"+shut
		}
		body := strings.TrimSpace(text)
		if open == "" || body == "" {
			b.WriteString(text)
		} else {
			lead := text[:len(text)-len(strings.TrimLeftFunc(text, unicode.IsSpace))]
			tail := text[len(strings.TrimRightFunc(text, unicode.IsSpace)):]
			b.WriteString(lead + open + body + shut + tail)
		}
		i = j
	}
	return b.String()
}

// markdownSpan writes one span without its style marks.
func markdownSpan(s Span, first bool) string {
	switch s.Kind {
	case "code":
		ticks := markdownFence(s.Text, 1)
		if strings.HasPrefix(s.Text, "`") || strings.HasSuffix(s.Text, "`") {
			return ticks + " " + s.Text + " " + ticks
		}
		return ticks + s.Text + ticks
	case "link":
		address := markdownDestination(s.URL)
		if s.Text == s.URL && address == s.URL && markdownEscape(s.Text, first) == s.Text {
			// A bare address that Markdown reads back as written.
			return s.URL
		}
		if s.Text == strings.TrimPrefix(s.URL, "mailto:") && s.Text != s.URL {
			return markdownEscape(s.Text, first)
		}
		return "[" + markdownEscape(s.Text, false) + "](" + address + ")"
	case "channel":
		if s.Text == "" {
			return unnamedChannel
		}
	}
	return markdownEscape(s.Text, first)
}

// markdownDestination writes a link address so Markdown reads it back as
// exactly that address: a backslash, an angle bracket and an ampersand that
// would start a character reference are escaped (Markdown decodes escapes and
// references in an address too), and an address with spacing or brackets
// stands between angle brackets.
func markdownDestination(url string) string {
	var b strings.Builder
	for i, r := range url {
		if r == '\\' || r == '<' || r == '>' || r == '&' && markdownEntity.MatchString(url[i:min(len(url), i+40)]) {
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
// underscore inside a word and a lone tilde mean nothing and stay.
func markdownEscape(text string, lineStart bool) string {
	rs := []rune(text)
	word := func(i int) bool { return i >= 0 && i < len(rs) && (unicode.IsLetter(rs[i]) || unicode.IsDigit(rs[i])) }
	tildes := strings.Count(text, "~") > 1
	var b strings.Builder
	for i, r := range rs {
		switch {
		case r == '\\' || r == '`' || r == '*' || r == '[' || r == ']' || r == '<',
			r == '_' && !(word(i-1) && word(i+1)),
			r == '~' && tildes,
			r == '&' && markdownEntity.MatchString(string(rs[i:min(len(rs), i+40)])),
			lineStart && i == 0 && (r == '#' || r == '>'):
			b.WriteRune('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}
