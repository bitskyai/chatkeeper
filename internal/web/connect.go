package web

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"time"

	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// The connect page repairs a running workspace's credentials with the same
// paste box as setup: tokens are sorted by prefix, each is tested against
// this workspace the moment it lands and saved when it passes. It is the fix
// for the dashboard's token problem cards.

type connectView struct {
	// Guide titles the instructions for creating an optional token.
	Guide     string
	Workspace string
	Slots     []pluginapi.CredentialSlot
}

// connectStep is the plugin's setup step with credential slots.
func connectStep(p pluginapi.Plugin) (pluginapi.SetupStep, bool) {
	for _, step := range p.SetupFlow() {
		if len(step.CredentialSlots) > 0 && step.Test != nil {
			return step, true
		}
	}
	return pluginapi.SetupStep{}, false
}

func (a *App) connect(w http.ResponseWriter, r *http.Request, csrf string) {
	running := a.running(r.FormValue("workspace"))
	if running == nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	entry := running.Entry
	step, ok := connectStep(entry.Plugin)
	if !ok {
		http.Redirect(w, r, "/settings/#workspace-"+entry.Workspace.ID, http.StatusSeeOther)
		return
	}
	if r.Method == "POST" {
		if r.FormValue("action") == "credential" {
			a.connectCheck(w, r, running.Entry, step)
			return
		}
		http.Redirect(w, r, "/#workspace-"+entry.Workspace.ID, http.StatusSeeOther)
		return
	}
	v := &connectView{Workspace: entry.Workspace.ID}
	for _, slot := range step.CredentialSlots {
		// Any one token may be replaced on its own.
		slot.Required = false
		v.Slots = append(v.Slots, slot)
	}
	pg := page{Simple: true, Title: "Paste a new token", Kind: "connect", CSRF: csrf, Connect: v, Platform: entry.Plugin.Manifest().Name, Managed: !config.Writable(a.opts.Config)}
	pg.Body = "Copy the token from the page " + pg.Platform + " shows for your app after installing, then paste it here. Each token is checked as soon as you paste it and saved when it works."
	// An optional upgrade (Make it instant) shows how to create its token,
	// then takes it in the same paste box.
	for _, up := range entry.Plugin.SetupFlow() {
		if up.ID != r.FormValue("step") || up.Upgrade == "" {
			continue
		}
		pg.Title, pg.Body, pg.CardBody = up.Upgrade, "", true
		v.Guide = up.Title
		pg.BodyParts, pg.Copy = stepBody(up.Body, up.Copy)
		if len(pg.BodyParts) == 0 {
			pg.BodyParts = []bodyPart{{Text: up.Body}}
		}
		pg.Links = up.Links
		if up.Prepare != nil {
			env := pluginapi.Env{Credentials: a.savedCredentials(entry), HTTP: a.opts.HTTP}
			prepared, e := core.Call(r.Context(), 10*time.Second, func(c context.Context) (pluginapi.StepResult, error) {
				return up.Prepare(c, setupState(entry.Workspace), env)
			})
			if e == nil {
				pg.Links = mergeLinks(up.Links, prepared.Links)
			}
		}
	}
	a.render(w, pg)
}

// connectCheck tests the pasted tokens against this workspace and saves
// each one that passes.
func (a *App) connectCheck(w http.ResponseWriter, r *http.Request, entry config.Entry, step pluginapi.SetupStep) {
	if !config.Writable(a.opts.Config) {
		http.Error(w, "Configuration is managed; change credentials on the host.", http.StatusConflict)
		return
	}
	pasted, err := sortPastedCredentials(r.FormValue("paste"), step.CredentialSlots)
	if err != nil {
		http.Error(w, "Paste one token of each kind.", http.StatusBadRequest)
		return
	}
	ws := entry.Workspace
	var raw map[string]any
	_ = json.Unmarshal(ws.Settings, &raw)
	creds := a.savedCredentials(entry)
	maps.Copy(creds, pasted)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Second)
	defer cancel()
	reply := map[string]pasteReply{}
	saved := false
	savedKeys := []string{}
	// The connection token first, so the others are checked against it.
	keys := []string{}
	for _, slot := range step.CredentialSlots {
		if pasted[slot.Key] != "" {
			keys = append(keys, slot.Key)
		}
	}
	for _, key := range keys {
		input, _ := json.Marshal(map[string]string{"credential_key": key})
		env := pluginapi.Env{Credentials: maps.Clone(creds), HTTP: a.opts.HTTP}
		result, e := core.Call(ctx, 3*time.Second, func(c context.Context) (pluginapi.StepResult, error) {
			return step.Test(c, setupState(ws), input, env)
		})
		if e == nil && result.OK && len(result.Data) > 0 {
			// The token must belong to this workspace's team.
			var got map[string]any
			_ = json.Unmarshal(result.Data, &got)
			if team, _ := raw["team_id"].(string); team != "" && got["team_id"] != nil && got["team_id"] != team {
				result = pluginapi.StepResult{Messages: []string{"This token belongs to a different workspace."}}
			}
		}
		res := pasteResult(simpleConnectionResult(result), e, creds)
		if res.OK {
			name := credentialReference(entry.Plugin, raw, key)
			if key == "cleanup_token" && ws.Cleanup.TokenEnv != "" {
				name = ws.Cleanup.TokenEnv
			}
			if name == "" || a.Secrets.Set(name, pasted[key]) != nil {
				res = pasteReply{Messages: []string{"This token works but could not be saved. Environment credentials must be changed on the host."}}
			} else {
				saved = true
				savedKeys = append(savedKeys, key)
				if key == "cleanup_token" && ws.Cleanup.TokenEnv == "" {
					cl, _ := raw["cleanup"].(map[string]any)
					if cl == nil {
						cl = map[string]any{}
					}
					cl["token_env"] = name
					raw["cleanup"] = cl
					_ = config.UpdateValidated(a.opts.Config, ws.ID, raw, func(path string) error { _, err := config.Load(path, false); return err })
				}
			}
		}
		reply[key] = res
	}
	if saved {
		a.stepsOnWithLiveToken(entry, savedKeys)
		_ = a.Manager.Reload()
		a.reconcileBuiltin()
		a.forgetProbe(ws.ID)
		a.forgetDirectory(ws.ID)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(reply)
}

// connectURL is the repair page of a workspace.
func connectURL(id string) string {
	return "/settings/connect?" + url.Values{"workspace": {id}}.Encode()
}
