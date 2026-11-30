package web

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/bitskyai/chatkeeper/internal/core"
	"maps"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

func sortPastedCredentials(input string, slots []pluginapi.CredentialSlot) (pluginapi.Credentials, error) {
	out := pluginapi.Credentials{}
	for _, slot := range slots {
		pattern := regexp.MustCompile(regexp.QuoteMeta(slot.Prefix) + `[A-Za-z0-9_-]+`)
		for _, token := range pattern.FindAllString(input, -1) {
			if out[slot.Key] != "" && out[slot.Key] != token {
				return nil, errors.New("conflicting tokens of the same kind")
			}
			out[slot.Key] = token
		}
	}
	if len(out) == 0 {
		return nil, errors.New("no tokens found")
	}

	return out, nil
}

// wizardSteps leaves optional upgrade pages available through SetupFlow while
// keeping them out of the required setup path.
func wizardSteps(p pluginapi.Plugin) []pluginapi.SetupStep {
	var steps []pluginapi.SetupStep
	for _, step := range p.SetupFlow() {
		if !step.Deferred {
			steps = append(steps, step)
		}
	}
	return steps
}

type pasteReply struct {
	OK       bool     `json:"ok"`
	Messages []string `json:"messages"`
}

func pasteResult(result pluginapi.StepResult, err error, creds pluginapi.Credentials) pasteReply {
	pg := page{Messages: result.Messages}
	if err != nil {
		pg.Messages = []string{"Connection check took too long. Check your connection and try again."}
	}
	for _, message := range result.FieldErrors {
		pg.Messages = append(pg.Messages, message)
	}
	(&App{}).redactPage(&pg, creds)
	return pasteReply{OK: err == nil && result.OK, Messages: pg.Messages}
}

// checkPastedCredentials is called with the wizard locked and returns with it
// locked. Hooks receive snapshots and run concurrently under a shared deadline.
func (a *App) checkPastedCredentials(w http.ResponseWriter, r *http.Request, z *wizard, step pluginapi.SetupStep) {
	pasted := pluginapi.Credentials{}
	var err error
	if r.FormValue("paste") != "" || r.FormValue("saved") != "true" {
		pasted, err = sortPastedCredentials(r.FormValue("paste"), step.CredentialSlots)
	}
	if err != nil {
		http.Error(w, "Paste one token of each kind.", http.StatusBadRequest)
		return
	}
	creds := maps.Clone(z.Credentials)
	for key, value := range pasted {
		creds[key] = value
	}
	keys := []string{}
	requested := r.FormValue("credential_key")
	for _, slot := range step.CredentialSlots {
		if requested == slot.Key || requested == "" && (pasted[slot.Key] != "" || r.FormValue("saved") == "true" && creds[slot.Key] != "") {
			keys = append(keys, slot.Key)
		}
	}
	if len(keys) == 0 {
		http.Error(w, "Paste a token first.", http.StatusBadRequest)
		return
	}
	state := pluginapi.SetupState{}
	for key, value := range z.Data {
		state[key] = append(json.RawMessage(nil), value...)
	}
	z.CredentialVersion++
	version, index := z.CredentialVersion, z.Step
	type checked struct {
		key    string
		result pluginapi.StepResult
		err    error
	}
	results := make(chan checked, len(keys))
	func() {
		z.mu.Unlock()
		defer z.mu.Lock()
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		for _, key := range keys {
			go func() {
				st := pluginapi.SetupState{}
				for k, v := range state {
					st[k] = append(json.RawMessage(nil), v...)
				}
				env := pluginapi.Env{Credentials: maps.Clone(creds), HTTP: a.opts.HTTP}
				input, _ := json.Marshal(map[string]string{"credential_key": key})
				result, err := core.Call(ctx, 3*time.Second, func(c context.Context) (pluginapi.StepResult, error) { return step.Test(c, st, input, env) })
				results <- checked{key, result, err}
			}()
		}
		// Wait in this scope so the deadline stays alive until all checks finish.
		var all []checked
		for range keys {
			all = append(all, <-results)
		}
		for _, result := range all {
			results <- result
		}
	}()
	if z.CredentialVersion != version || z.Step != index {
		http.Error(w, "A newer token check replaced this one.", http.StatusConflict)
		return
	}
	reply := map[string]pasteReply{}
	for range keys {
		got := <-results
		if z.Simple {
			got.result = simpleConnectionResult(got.result)
		}
		result := pasteResult(got.result, got.err, creds)
		reply[got.key] = result
		if result.OK {
			z.Credentials[got.key] = creds[got.key]
			if pasted[got.key] != "" {
				delete(z.References, got.key)
			}
		} else {
			// A rejected optional environment credential can be replaced or omitted
			// for this setup, without changing the environment itself.
			delete(z.Credentials, got.key)
			delete(z.References, got.key)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(reply)
}

// Detailed API errors belong in diagnostics, not the first-time setup screens.
func simpleConnectionResult(result pluginapi.StepResult) pluginapi.StepResult {
	if result.OK {
		return result
	}
	text := strings.Join(result.Messages, " ")
	if strings.Contains(text, "pending") || strings.Contains(text, "Paste ChatKeeper's token") {
		return result
	}
	result.Messages = []string{"This token is invalid or missing permissions. Copy a fresh token after installing the app from the manifest."}
	result.FieldErrors = nil
	return result
}

// appUpdateCheck is POST /api/app-update/check: "Check again" on the
// update-the-app panel. It answers pluginapi.AppUpdateCheck.
func (a *App) appUpdateCheck(w http.ResponseWriter, r *http.Request) { notBuilt(w) }

// setupPaste is POST /setup/paste: which field a pasted token belongs to
// and whose it is, for the setup in z. It answers pluginapi.PasteResult.
// The caller holds z.mu; the workspace's facts are setupDirectory(ctx, z).
func (a *App) setupPaste(w http.ResponseWriter, r *http.Request, z *wizard, p pluginapi.Plugin) {
	if r.Method != "POST" {
		w.Header().Set("Allow", "POST")
		jsonReply(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	notBuilt(w)
}
