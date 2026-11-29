package web

import (
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// helpView is one rendered "?" popover. ID is unique within a page so the same
// topic can appear twice (for example next to a link and a field).
type helpView struct {
	ID, Key, Title  string
	Illustration    bool
	Images          []pluginapi.HelpImage
	Steps, Mistakes [][]pluginapi.HelpSpan
}

// permView is a permission group with its rendered help.
type permView struct {
	pluginapi.PermissionGroup
	HelpViews []*helpView
}

// permCard is the "What ChatKeeper needs" summary for one plugin.
type permCard struct {
	Simple   bool
	Copy     []copyItem
	Platform string
	Open     bool
	Groups   []permView
}

// helper renders help topics of one plugin; plugins without a SetupGuide get
// no popovers.
type helper struct {
	plugin string
	topics map[string]pluginapi.HelpTopic
	n      int
}

func newHelper(p pluginapi.Plugin) *helper {
	h := &helper{topics: map[string]pluginapi.HelpTopic{}}
	if p == nil {
		return h
	}
	h.plugin = p.Manifest().ID
	if g, ok := p.(pluginapi.SetupGuide); ok {
		for _, t := range g.HelpTopics() {
			h.topics[t.Key] = t
		}
	}
	return h
}

func spans(lines []string) [][]pluginapi.HelpSpan {
	out := make([][]pluginapi.HelpSpan, 0, len(lines))
	for _, l := range lines {
		out = append(out, pluginapi.HelpText(l))
	}
	return out
}

// view returns the popover for key, or nil for an unknown key.
func (h *helper) view(key string) *helpView {
	t, ok := h.topics[key]
	if !ok {
		return nil
	}
	h.n++
	v := &helpView{ID: "help-" + idSafe(key) + "-" + strconv.Itoa(h.n), Key: key, Title: t.Title, Illustration: t.Illustration, Steps: spans(t.Steps), Mistakes: spans(t.Mistakes)}
	for _, img := range t.Images() {
		v.Images = append(v.Images, pluginapi.HelpImage{Image: "/help/" + h.plugin + "/" + img.Image, Alt: img.Alt})
	}
	return v
}

// idSafe keeps a help key usable in an element id and a CSS #selector:
// keys may contain dots (for example "workflow.confirm").
func idSafe(key string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			return r
		}
		return '-'
	}, key)
}

func (h *helper) views(keys []string) []*helpView {
	out := []*helpView{}
	seen := map[string]bool{}
	for _, k := range keys {
		if seen[k] {
			continue
		}
		seen[k] = true
		if v := h.view(k); v != nil {
			out = append(out, v)
		}
	}
	return out
}

// decorate attaches help popovers for step-level keys, links and fields.
func (h *helper) decorate(pg *page, step []string) {
	pg.Help = h.views(step)
	pg.LinkHelp = map[string]*helpView{}
	for _, l := range pg.Links {
		if l.Help != "" {
			pg.LinkHelp[l.URL] = h.view(l.Help)
		}
	}
	for i := range pg.Fields {
		if k := pg.Fields[i].HelpKey; k != "" {
			pg.Fields[i].Help = h.view(k)
		}
	}
}

// permissions builds the "What ChatKeeper needs" card, or nil.
func (h *helper) permissions(p pluginapi.Plugin) *permCard {
	g, ok := p.(pluginapi.SetupGuide)
	if !ok {
		return nil
	}
	card := &permCard{Platform: p.Manifest().Name}
	for _, grp := range g.Permissions() {
		card.Groups = append(card.Groups, permView{PermissionGroup: grp, HelpViews: h.views(grp.Help)})
	}
	if len(card.Groups) == 0 {
		return nil
	}
	return card
}

// serveHelpAsset serves /help/<plugin>/<image> from the plugin's bundled
// assets. Only images named by one of the plugin's help topics are served.
func serveHelpAsset(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" && r.Method != "HEAD" {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id, name, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/help/"), "/")
	p, found := pluginapi.Lookup(id)
	g, guided := p.(pluginapi.SetupGuide)
	if !ok || !found || !guided || name == "" || path.Clean(name) != name {
		http.NotFound(w, r)
		return
	}
	known := false
	for _, t := range g.HelpTopics() {
		for _, img := range t.Images() {
			known = known || img.Image == name
		}
	}
	assets := g.HelpAssets()
	if !known || assets == nil {
		http.NotFound(w, r)
		return
	}
	b, e := fs.ReadFile(assets, name)
	if e != nil {
		http.NotFound(w, r)
		return
	}
	switch path.Ext(name) {
	case ".png":
		w.Header().Set("Content-Type", "image/png")
	case ".webp":
		w.Header().Set("Content-Type", "image/webp")
	case ".jpg", ".jpeg":
		w.Header().Set("Content-Type", "image/jpeg")
	default:
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(b)
}
