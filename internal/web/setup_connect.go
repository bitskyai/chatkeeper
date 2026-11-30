package web

import (
	"net/http"

	"regexp"
	"slices"

	"strings"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

var slugSeparators = regexp.MustCompile(`[^a-z0-9_-]+`)

func workspaceSlug(name string) string {
	s := strings.Trim(slugSeparators.ReplaceAllString(strings.ToLower(name), "-"), "-_")
	if len(s) > 64 {
		s = strings.TrimRight(s[:64], "-_")
	}
	if s == "" {
		return "workspace"
	}
	if slices.Contains([]string{"api", "healthz", "mcp", "view"}, s) {
		return "team-" + s
	}
	return s
}
func (a *App) simpleSetup(w http.ResponseWriter, r *http.Request, id, csrf string, z *wizard, p pluginapi.Plugin) bool {
	if r.URL.Path == "/setup/back" && r.Method == "POST" && z.Workspace == "" {
		z.Step = 0
		http.Redirect(w, r, "/setup/step", http.StatusSeeOther)
		return true
	}
	if r.URL.Path == "/setup/finish" && r.Method == "POST" {
		if z.Workspace == "" {
			http.Redirect(w, r, "/setup/step", http.StatusSeeOther)
			return true
		}
		for _, running := range a.Manager.List() {
			if running.Entry.Workspace.ID == z.Workspace {
				running.Runtime.SetSetupPolling(time.Time{})
			}
		}
		return false
	}
	if (r.URL.Path == "/setup/post-test" || r.URL.Path == "/setup/run") && z.Workspace == "" {
		http.Error(w, "Save your rule first.", http.StatusBadRequest)
		return true
	}
	if r.URL.Path != "/setup/step" && r.URL.Path != "/setup/channels" && r.URL.Path != "/setup/post-test" && r.URL.Path != "/setup/run" {
		http.NotFound(w, r)
		return true
	}
	if z.Workspace != "" {
		a.simpleTry(w, r, csrf, z, p)
		return true
	}
	a.simpleRule(w, r, id, csrf, z, p)
	return true
}
