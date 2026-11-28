package pluginapi

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
)

// ValidateGuide checks a SetupGuide for drift: unique keys, a title and
// numbered steps for every topic, an existing image with alt text, and that
// every help key referenced by the setup flow, its links, schema fields
// ("x-help"), permission groups and extra (for example cleanup help) exists.
func ValidateGuide(p Plugin, extra ...string) error {
	g, ok := p.(SetupGuide)
	if !ok {
		return fmt.Errorf("plugin has no setup guide")
	}
	topics := map[string]bool{}
	assets := g.HelpAssets()
	for _, t := range g.HelpTopics() {
		switch {
		case t.Key == "" || strings.ContainsAny(t.Key, " /\\\"'<>&"):
			return fmt.Errorf("help topic %q: invalid key", t.Key)
		case topics[t.Key]:
			return fmt.Errorf("help topic %q: duplicate key", t.Key)
		case strings.TrimSpace(t.Title) == "" || len(t.Steps) == 0:
			return fmt.Errorf("help topic %q: needs a title and steps", t.Key)
		case t.Image == "":
			return fmt.Errorf("help topic %q: needs an image", t.Key)
		}
		for _, s := range append(append([]string{}, t.Steps...), t.Mistakes...) {
			if strings.Count(s, "**")%2 != 0 {
				return fmt.Errorf("help topic %q: unbalanced ** in %q", t.Key, s)
			}
		}
		if assets == nil {
			return fmt.Errorf("help topic %q: no help assets", t.Key)
		}
		for _, img := range t.Images() {
			if strings.TrimSpace(img.Alt) == "" {
				return fmt.Errorf("help topic %q: image %q needs alt text", t.Key, img.Image)
			}
			if path.Clean(img.Image) != img.Image || strings.HasPrefix(img.Image, "/") || strings.HasPrefix(img.Image, ".") {
				return fmt.Errorf("help topic %q: invalid image name %q", t.Key, img.Image)
			}
			info, e := fs.Stat(assets, img.Image)
			if e != nil || info.IsDir() || info.Size() == 0 {
				return fmt.Errorf("help topic %q: image %q missing", t.Key, img.Image)
			}
		}
		topics[t.Key] = true
	}
	refs := append([]string{}, extra...)
	for _, s := range p.SetupFlow() {
		refs = append(refs, s.Help...)
		for _, l := range s.Links {
			if l.Help != "" {
				refs = append(refs, l.Help)
			}
		}
		refs = append(refs, SchemaHelp(s.Schema)...)
	}
	for _, grp := range g.Permissions() {
		if grp.Feature == "" || len(grp.Permissions) == 0 {
			return fmt.Errorf("permission group %q: needs a feature name and permissions", grp.Feature)
		}
		for _, perm := range grp.Permissions {
			if perm.Name == "" || perm.Where == "" || strings.TrimSpace(perm.Why) == "" {
				return fmt.Errorf("permission %q in %q: needs a name, where and why", perm.Name, grp.Feature)
			}
		}
		refs = append(refs, grp.Help...)
	}
	for _, k := range refs {
		if !topics[k] {
			return fmt.Errorf("help key %q is referenced but has no topic", k)
		}
	}
	return nil
}

// SchemaHelp returns the "x-help" keys of a form schema's properties.
func SchemaHelp(raw json.RawMessage) []string {
	var s struct {
		Properties map[string]struct {
			Help string `json:"x-help"`
		}
	}
	if json.Unmarshal(raw, &s) != nil {
		return nil
	}
	out := []string{}
	for _, v := range s.Properties {
		if v.Help != "" {
			out = append(out, v.Help)
		}
	}
	sort.Strings(out)
	return out
}

// HelpSpan is one run of HelpTopic text; Bold marks a ** delimited label.
type HelpSpan struct {
	Text string
	Bold bool
}

// HelpText splits help text on ** into plain and bold runs.
func HelpText(s string) []HelpSpan {
	parts := strings.Split(s, "**")
	out := make([]HelpSpan, 0, len(parts))
	for i, p := range parts {
		if p != "" {
			out = append(out, HelpSpan{Text: p, Bold: i%2 == 1})
		}
	}
	return out
}
