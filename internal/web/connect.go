package web

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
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
	// Fields are the token fields as they are now, in the slots' order.
	Fields []connectField
}

// Field pairs a slot with its field, for the template.
type slotField struct {
	pluginapi.CredentialSlot
	Field connectField
}

// TokenRows lists the token fields with what is known about each.
func (v *connectView) TokenRows() []slotField {
	var out []slotField
	for i, s := range v.Slots {
		row := slotField{CredentialSlot: s, Field: connectField{Slot: s.Key, Link: s.LinkURL}}
		if i < len(v.Fields) {
			row.Field = v.Fields[i]
		}
		out = append(out, row)
	}
	return out
}

// TokenRows lists the token fields of the setup screen. What is known about
// each arrives after the page, from POST /setup/paste.
func (p page) TokenRows() []slotField {
	return (&connectView{Slots: p.CredentialSlots}).TokenRows()
}

// savedFields describes a running workspace's token fields without asking
// the platform anything: which tokens are saved, and where each is copied.
func (a *App) savedFields(ctx context.Context, entry config.Entry, step pluginapi.SetupStep) []connectField {
	creds := a.savedCredentials(entry)
	var out []connectField
	for _, slot := range step.CredentialSlots {
		f := a.testSlot(ctx, step, slot, setupState(entry.Workspace), pluginapi.Credentials{}).field
		switch {
		case creds[slot.Key] != "":
			f.State, f.Text, f.Hint = fieldOK, "✓ Saved", maskToken(slot.Prefix, creds[slot.Key])
		case slot.Optional:
			f.Text = "Not added"
		}
		out = append(out, f)
	}
	return out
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
	v := &connectView{Workspace: entry.Workspace.ID, Fields: a.savedFields(r.Context(), entry, step)}
	for _, slot := range step.CredentialSlots {
		// Any one token may be replaced on its own.
		slot.Required = false
		v.Slots = append(v.Slots, slot)
	}
	pg := page{Simple: true, Title: "Paste a new token", Kind: "connect", CSRF: csrf, Connect: v, Platform: entry.Plugin.Manifest().Name, Managed: !config.Writable(a.opts.Config)}
	pg.Body = "In " + pg.Platform + ", click Copy next to the token and paste it here. Each token is checked as soon as you paste it and saved when it works."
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
	// Each field's "Where is this?" help.
	newHelper(entry.Plugin).decorate(&pg, step.Help)
	a.render(w, pg)
}

// connectCheck tests the pasted tokens against this workspace and saves
// each one that passes. It answers what a paste during setup answers.
func (a *App) connectCheck(w http.ResponseWriter, r *http.Request, entry config.Entry, step pluginapi.SetupStep) {
	if !config.Writable(a.opts.Config) {
		http.Error(w, "Configuration is managed; change credentials on the host.", http.StatusConflict)
		return
	}
	from := r.FormValue("field")
	text := r.FormValue("token")
	if text == "" {
		text = r.FormValue("paste")
	}
	pasted, err := sortPastedCredentials(text, step.CredentialSlots)
	if err != nil {
		problem := notAToken
		if strings.Contains(err.Error(), "conflicting") {
			problem = twoOfOneKind
		}
		pasteProblem(w, from, problem, a.savedFields(r.Context(), entry, step), true)
		return
	}
	ws := entry.Workspace
	var raw map[string]any
	_ = json.Unmarshal(ws.Settings, &raw)
	creds := a.savedCredentials(entry)
	maps.Copy(creds, pasted)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Second)
	defer cancel()
	results := a.testSlots(ctx, step, setupState(ws), creds, slices.Collect(maps.Keys(pasted)))
	first := requiredSlot(step.CredentialSlots)
	savedKeys := []string{}
	checked := map[string]connectField{}
	for _, slot := range step.CredentialSlots {
		got, ok := results[slot.Key]
		if !ok {
			continue
		}
		key, f := slot.Key, got.field
		if from != "" && from != key {
			f.MovedFrom = from
		}
		// A saved workspace keeps no token that is not in use.
		if f.State == fieldWaiting || f.State == fieldPending {
			f.State, f.Hint = fieldProblem, ""
		}
		// The token must belong to this workspace's team.
		var team string
		_ = json.Unmarshal(got.data.TeamID, &team)
		if want, _ := raw["team_id"].(string); f.State == fieldOK && key == first && want != "" && team != "" && team != want {
			f.State, f.Text, f.Note, f.Hint = fieldProblem, "This token belongs to a different workspace.", "", ""
		}
		if f.State == fieldOK {
			name := credentialReference(entry.Plugin, raw, key)
			if key == "cleanup_token" && ws.Cleanup.TokenEnv != "" {
				name = ws.Cleanup.TokenEnv
			}
			if name == "" || a.Secrets.Set(name, pasted[key]) != nil {
				f.State, f.Text, f.Note, f.Hint = fieldProblem, "This token works but could not be saved. Environment credentials must be changed on the host.", "", ""
			} else {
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
		checked[key] = f
	}
	if len(savedKeys) > 0 {
		a.stepsOnWithLiveToken(entry, savedKeys)
		_ = a.Manager.Reload()
		a.reconcileBuiltin()
		a.forgetProbe(ws.ID)
		a.forgetDirectory(ws.ID)
		if running := a.running(ws.ID); running != nil {
			entry = running.Entry
		}
	}
	fields := a.savedFields(r.Context(), entry, step)
	for i, f := range fields {
		if got, ok := checked[f.Slot]; ok {
			if got.State == fieldOK {
				got.Text += " · saved"
			}
			fields[i] = got
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonReply(w, http.StatusOK, connectReply{PasteResult: pasteAnswer(fields, pasted, from), Fields: fields, Ready: true})
}

// connectURL is the repair page of a workspace.
func connectURL(id string) string {
	return "/settings/connect?" + url.Values{"workspace": {id}}.Encode()
}
