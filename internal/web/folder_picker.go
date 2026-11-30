package web

import "net/http"

// foldersAPI is GET /api/folders: the in-page folder browser.
func (a *App) foldersAPI(w http.ResponseWriter, r *http.Request) { notBuilt(w) }

// pickFolder is POST /api/desktop/pick-folder: the system folder dialog,
// in the desktop app only. A page asks with its session and the CSRF token
// (the router has checked both); the launcher may ask with its bearer token.
func (a *App) pickFolder(w http.ResponseWriter, r *http.Request) {
	if a.opts.Mode != "desktop" {
		jsonReply(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	if r.Method != "POST" {
		w.Header().Set("Allow", "POST")
		jsonReply(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	notBuilt(w)
}
