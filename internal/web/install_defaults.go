package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// After-archive choices. Setup never picks one silently for the CLI: a
// person chooses whether marked threads are deleted.
const (
	AfterArchiveDelete = "delete"
	AfterArchiveKeep   = "keep"
)

// errDeleteNeedsAccess is returned when deletion was chosen but the
// credential cannot delete anything.
var errDeleteNeedsAccess = errors.New("deleting after archiving needs your own token, verified, so ChatKeeper can delete with your identity; add it, or choose keep")

// applyInstallDefaults writes the defaults of a new install into entry (a
// workspace built by BuildEntry): the installer is the only person whose
// reaction saves and deletes, one reaction does both, a thread file is
// saved, the thread gets the notify reaction, and, when after is "delete",
// the thread is deleted from the source one minute after it is saved, with
// the marker reaction during that minute. Existing workspaces never pass
// through here; the configuration parser keeps every old default.
func applyInstallDefaults(ctx context.Context, p pluginapi.Plugin, entry map[string]any, creds pluginapi.Credentials, httpClient *http.Client, after string) error {
	if after != AfterArchiveDelete && after != AfterArchiveKeep {
		return errors.New("choose what happens after a thread is archived: delete or keep")
	}
	defaults := p.Manifest().Defaults
	access := pluginapi.DeleteAccess{Level: "none"}
	if da, ok := p.(pluginapi.DeleteAccessor); ok && creds["cleanup_token"] != "" {
		settings, _ := json.Marshal(entry)
		env := pluginapi.Env{Credentials: creds, HTTP: httpClient}
		access, _ = core.Call(ctx, 30*time.Second, func(c context.Context) (pluginapi.DeleteAccess, error) {
			return da.DeleteAccess(c, pluginapi.Workspace{Settings: pluginapi.Settings(settings)}, env, creds["cleanup_token"]), nil
		})
	}
	installer := access.Who.UserID
	if after == AfterArchiveDelete && (access.Level != "own" && access.Level != "all" || installer == "") {
		return errDeleteNeedsAccess
	}
	trigger, _ := entry["trigger"].(map[string]any)
	if trigger == nil {
		trigger = map[string]any{}
	}
	reactions := stringsOf(trigger["reactions"])
	if len(reactions) == 0 && defaults.Trigger != "" {
		reactions = []string{defaults.Trigger}
	}
	if len(reactions) > 0 {
		trigger["reactions"] = reactions
	}
	trigger["match"] = "any"
	if installer != "" {
		trigger["who"], trigger["owners"] = "owner", []string{installer}
	}
	entry["trigger"] = trigger
	differs := func(r string) bool {
		for _, t := range reactions {
			if t == r {
				return false
			}
		}
		return r != ""
	}
	notify := map[string]any{"enabled": differs(defaults.Notify), "reply": false}
	if differs(defaults.Notify) {
		notify["reaction"] = defaults.Notify
	}
	del := map[string]any{"enabled": after == AfterArchiveDelete, "undo_minutes": 1, "in_thread": true}
	if differs(defaults.Marker) && defaults.Marker != defaults.Notify {
		del["marker"] = defaults.Marker
	}
	entry["workflow"] = map[string]any{
		"mode":      pluginapi.WorkflowBuiltin,
		"save_file": map[string]any{"enabled": true, "format": pluginapi.FormatMarkdown},
		"notify":    notify,
		"delete":    del,
	}
	// The platform's automation steps run beside the rule; they need the
	// live-connection token and the steps added to the app.
	entry["workflow_steps"] = true
	if after == AfterArchiveDelete {
		cleanup, _ := entry["cleanup"].(map[string]any)
		if cleanup == nil {
			cleanup = map[string]any{}
		}
		cleanup["enabled"] = true
		cleanup["scope"] = "thread"
		cleanup["allow_others"] = access.Level == "all"
		cleanup["delete_own_posts"] = true
		cleanup["min_age_hours"] = 0
		cleanup["allow_zero_age"] = true
		cleanup["approval"] = map[string]any{"who": "owner", "owners": []string{installer}, "reactions": reactions}
		entry["cleanup"] = cleanup
	}
	return nil
}

func stringsOf(v any) []string {
	out := []string{}
	switch x := v.(type) {
	case []string:
		out = append(out, x...)
	case []any:
		for _, s := range x {
			if s, ok := s.(string); ok && s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}
