package web

import "net/http"

// emojiAPI is GET /api/emoji?workspace=: the emoji a workspace can react
// with, from directory() only.
func (a *App) emojiAPI(w http.ResponseWriter, r *http.Request) { notBuilt(w) }

// peopleAPI is GET /api/people?workspace=&kind=person|bot: who can be
// chosen, from directory() only.
func (a *App) peopleAPI(w http.ResponseWriter, r *http.Request) { notBuilt(w) }
