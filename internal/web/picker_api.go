package web

import (
	"net/http"
	"slices"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// The pickers' data (design §4.2, Picker contract). Both handlers answer
// from requestDirectory and nothing else, so opening a picker never asks
// the platform; "Refresh list" is POST /api/facts/refresh.

type emojiItem struct {
	Name     string   `json:"name"`
	Glyph    string   `json:"glyph,omitempty"`
	Image    string   `json:"image,omitempty"`
	Group    string   `json:"group"`
	Keywords []string `json:"keywords"`
}

type personItem struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Kind  string `json:"kind"`
	Badge string `json:"badge,omitempty"`
}

// pickerGET answers false, after replying, when the request is not a GET.
func pickerGET(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == "GET" || r.Method == "HEAD" {
		return true
	}
	w.Header().Set("Allow", "GET")
	jsonReply(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	return false
}

// emojiAPI is GET /api/emoji?workspace=: the emoji a workspace can react
// with, from directory() only.
func (a *App) emojiAPI(w http.ResponseWriter, r *http.Request) {
	if !pickerGET(w, r) {
		return
	}
	facts := a.requestDirectory(r, r.FormValue("workspace"))
	out := make([]emojiItem, 0, len(facts.Emoji))
	for _, e := range facts.Emoji {
		if e.Name == "" {
			continue
		}
		words := e.Keywords
		if words == nil {
			words = []string{}
		}
		out = append(out, emojiItem{Name: e.Name, Glyph: e.Glyph, Image: e.Image, Group: e.Group, Keywords: words})
	}
	jsonReply(w, http.StatusOK, out)
}

// peopleAPI is GET /api/people?workspace=&kind=person|bot: who can be
// chosen, from directory() only. Without kind both are listed.
func (a *App) peopleAPI(w http.ResponseWriter, r *http.Request) {
	if !pickerGET(w, r) {
		return
	}
	kind := r.FormValue("kind")
	if kind != "" && kind != pluginapi.KindPerson && kind != pluginapi.KindBot {
		jsonReply(w, http.StatusBadRequest, map[string]string{"error": "kind is person or bot"})
		return
	}
	facts := a.requestDirectory(r, r.FormValue("workspace"))
	out := make([]personItem, 0, len(facts.People))
	for _, p := range facts.People {
		k := p.Kind
		if k != pluginapi.KindBot {
			k = pluginapi.KindPerson
		}
		if p.ID == "" || kind != "" && k != kind || slices.Contains(facts.Self, p.ID) {
			continue
		}
		// A label that is only the id reads "a member": ids are never shown.
		item := personItem{ID: p.ID, Label: personLabel(p.Label, p.ID), Kind: k, Badge: p.Badge}
		if k == pluginapi.KindBot && item.Badge == "" {
			item.Badge = "APP"
		}
		out = append(out, item)
	}
	jsonReply(w, http.StatusOK, out)
}

// ErrOwnBot is what RefuseOwnBot answers. Its text is shown as it is, in
// words a person can act on.
var ErrOwnBot error = ownBotError{}

type ownBotError struct{}

func (ownBotError) Error() string {
	return "ChatKeeper itself can't be chosen: its own reactions would start the workflow. Remove it and save again."
}

// RefuseOwnBot is the server side of R24 (design §2.3): the pickers never
// list this app's own bot, and a save must not take it either, whatever the
// form sent. facts is the workspace's directory; actors are every chosen
// id (who may archive, who approves deletion). It matches the ids the
// platform reported for the app itself (WorkspaceFacts.Self), never names,
// so a renamed app is still refused. The Workflow save calls it before it
// writes anything.
func RefuseOwnBot(facts pluginapi.WorkspaceFacts, actors []string) error {
	for _, actor := range actors {
		if actor != "" && slices.Contains(facts.Self, actor) {
			return ErrOwnBot
		}
	}
	return nil
}
