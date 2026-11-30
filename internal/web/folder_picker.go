package web

import "net/http"

// foldersAPI is GET /api/folders: the in-page folder browser.
func (a *App) foldersAPI(w http.ResponseWriter, r *http.Request) { notBuilt(w) }

// pickFolder is POST /api/desktop/pick-folder: the system folder dialog.
func (a *App) pickFolder(w http.ResponseWriter, r *http.Request) { notBuilt(w) }
