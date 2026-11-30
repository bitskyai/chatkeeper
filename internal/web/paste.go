package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// The token fields of Connect and of "Replace a token" work the same way:
// each field carries the platform's own name for its token, any field takes
// any token, and a token is checked the moment it lands. The server holds
// the truth: every answer lists all fields as they now are, so the page
// only draws what it is told and never keeps a token.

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

// Field states.
const (
	fieldOK      = "ok"
	fieldEmpty   = "empty"
	fieldWaiting = "waiting"
	fieldProblem = "problem"
	// fieldPending: the token is real but its app lacks permissions. It is
	// kept apart from the tokens in use (wizard.Pending) so the update panel
	// can say which lines are missing; nothing else is done with it.
	fieldPending = "pending"
)

// connectField is one token field as the page shows it.
type connectField struct {
	Slot  string `json:"slot"`
	State string `json:"state"`
	// Text is whose token it is ("✓ You (Ana) · admin"), what is wrong with
	// it, or what is missing without it; Note is one more sentence.
	Text string `json:"text"`
	Note string `json:"note,omitempty"`
	// Hint stands in for the token in the field: its first and last
	// characters, never the token.
	Hint string `json:"hint,omitempty"`
	// Link opens the page the token is copied from.
	Link string `json:"link,omitempty"`
	// MovedFrom is the field the token was pasted into, when it belongs here.
	MovedFrom string `json:"moved_from,omitempty"`
}

// connectReply answers a paste. Its first four members are
// pluginapi.PasteResult for the pasted token (the first one when several
// were pasted at once); Fields is every field as it now is.
type connectReply struct {
	pluginapi.PasteResult
	Fields []connectField `json:"fields"`
	// Ready: the required tokens are in, so the person can continue.
	Ready bool `json:"ready"`
	// Report is the "what works here" block, when it was asked for.
	Report string `json:"report,omitempty"`
}

// slotData is what a plugin's test of one token may say in its Data.
type slotData struct {
	TeamID   json.RawMessage   `json:"team_id"`
	TeamName json.RawMessage   `json:"team_name"`
	AppID    json.RawMessage   `json:"app_id"`
	Identity string            `json:"identity"`
	Note     string            `json:"note"`
	Waiting  bool              `json:"waiting"`
	Pending  bool              `json:"pending"`
	Refused  bool              `json:"refused"`
	Links    map[string]string `json:"links"`
}

type slotCheck struct {
	field   connectField
	data    slotData
	refused bool
	links   map[string]string
}

// maskToken shows which token a field holds without showing the token.
func maskToken(prefix, token string) string {
	if len(token) < len(prefix)+8 {
		return prefix + "…"
	}
	return prefix + "…" + token[len(token)-4:]
}

// testSlot asks the plugin about one token and turns the answer into a field.
func (a *App) testSlot(ctx context.Context, step pluginapi.SetupStep, slot pluginapi.CredentialSlot, st pluginapi.SetupState, creds pluginapi.Credentials) slotCheck {
	state := pluginapi.SetupState{}
	for k, v := range st {
		state[k] = append(json.RawMessage(nil), v...)
	}
	env := pluginapi.Env{Credentials: maps.Clone(creds), HTTP: a.opts.HTTP}
	input, _ := json.Marshal(map[string]string{"credential_key": slot.Key})
	result, err := core.Call(ctx, 3*time.Second, func(c context.Context) (pluginapi.StepResult, error) { return step.Test(c, state, input, env) })
	out := slotCheck{field: connectField{Slot: slot.Key, Link: slot.LinkURL}}
	if err != nil {
		out.field.State, out.field.Text = fieldProblem, "This took too long to check. Check your internet connection, then paste the token again."
		return out
	}
	_ = json.Unmarshal(result.Data, &out.data)
	out.links, out.refused = out.data.Links, out.data.Refused
	if l := out.links[slot.Key]; l != "" {
		out.field.Link = l
	}
	messages := slices.Clone(result.Messages)
	for _, m := range result.FieldErrors {
		messages = append(messages, m)
	}
	secrets := slices.Collect(maps.Values(creds))
	text := pluginapi.Redact(strings.Join(messages, " "), secrets...)
	identity, note := pluginapi.Redact(out.data.Identity, secrets...), pluginapi.Redact(out.data.Note, secrets...)
	switch {
	case result.OK:
		out.field.State, out.field.Hint = fieldOK, maskToken(slot.Prefix, creds[slot.Key])
		if identity != "" {
			out.field.Text, out.field.Note = "✓ "+identity, note
		} else {
			out.field.Text = text
		}
	case creds[slot.Key] == "":
		out.field.State, out.field.Text = fieldEmpty, text
	case out.data.Waiting:
		out.field.State, out.field.Text, out.field.Hint = fieldWaiting, text, maskToken(slot.Prefix, creds[slot.Key])
	case out.data.Pending && text != "":
		out.field.State, out.field.Text, out.field.Hint = fieldPending, text, maskToken(slot.Prefix, creds[slot.Key])
	default:
		out.field.State, out.field.Text = fieldProblem, text
		if text == "" {
			out.field.Text = "This token didn't work. Copy it again and paste it here."
		}
	}
	return out
}

// requiredSlot is the token the others are checked against: the first
// required one.
func requiredSlot(slots []pluginapi.CredentialSlot) string {
	for _, s := range slots {
		if s.Required {
			return s.Key
		}
	}
	return ""
}

// testSlots checks the named slots under one three second deadline: the
// required token first, because the others are compared with it, then the
// rest at the same time. st gains the ids the required token's check found.
func (a *App) testSlots(ctx context.Context, step pluginapi.SetupStep, st pluginapi.SetupState, creds pluginapi.Credentials, keys []string) map[string]slotCheck {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out := map[string]slotCheck{}
	first := requiredSlot(step.CredentialSlots)
	var rest []pluginapi.CredentialSlot
	for _, slot := range step.CredentialSlots {
		if !slices.Contains(keys, slot.Key) {
			continue
		}
		if slot.Key != first {
			rest = append(rest, slot)
			continue
		}
		got := a.testSlot(ctx, step, slot, st, creds)
		out[slot.Key] = got
		if got.field.State == fieldOK {
			for k, v := range map[string]json.RawMessage{"team_id": got.data.TeamID, "team_name": got.data.TeamName, "app_id": got.data.AppID} {
				if len(v) > 0 {
					st[k] = v
				}
			}
		} else {
			// The others cannot be compared with a token that did not pass.
			creds = maps.Clone(creds)
			delete(creds, first)
			for _, k := range []string{"team_id", "team_name", "app_id"} {
				delete(st, k)
			}
		}
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, slot := range rest {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got := a.testSlot(ctx, step, slot, st, creds)
			mu.Lock()
			out[slot.Key] = got
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}

// connectMemo is what a setup's token checks found, so that showing the
// page again asks the platform nothing. It holds no token.
type connectMemo struct {
	at     time.Time
	fields map[string]connectField
}

var connectMemos sync.Map // the setup's facts id → *connectMemo

func (z *wizard) memo() *connectMemo {
	connectMemos.Range(func(k, v any) bool {
		if time.Since(v.(*connectMemo).at) > 2*time.Hour {
			connectMemos.Delete(k)
		}
		return true
	})
	v, _ := connectMemos.LoadOrStore(z.factsWorkspace(), &connectMemo{at: time.Now(), fields: map[string]connectField{}})
	return v.(*connectMemo)
}

// pasteProblem answers a paste that holds no usable token.
func pasteProblem(w http.ResponseWriter, from, problem string, fields []connectField, ready bool) {
	w.Header().Set("Cache-Control", "no-store")
	jsonReply(w, http.StatusOK, connectReply{PasteResult: pluginapi.PasteResult{Slot: from, Problem: problem}, Fields: fields, Ready: ready})
}

const (
	notAToken    = "That doesn't look like one of these tokens. Use the Copy button next to the token and paste it here."
	twoOfOneKind = "You pasted two different tokens of the same kind. Paste one of each."
)

// pasteAnswer picks pluginapi.PasteResult out of the fields: the first
// pasted token, in the fields' order.
func pasteAnswer(fields []connectField, pasted pluginapi.Credentials, from string) pluginapi.PasteResult {
	for _, f := range fields {
		if pasted[f.Slot] == "" {
			continue
		}
		out := pluginapi.PasteResult{Slot: f.Slot, MovedFrom: f.MovedFrom}
		if f.State == fieldOK || f.State == fieldWaiting {
			out.Identity = strings.TrimPrefix(f.Text, "✓ ")
		} else {
			out.Problem = f.Text
		}
		return out
	}
	return pluginapi.PasteResult{Slot: from}
}

// setupFields lists every field of the setup in z. A field nothing was
// pasted into says what is missing without it, once any token is in; an
// optional one only says it can wait.
func (a *App) setupFields(ctx context.Context, z *wizard, step pluginapi.SetupStep) ([]connectField, bool) {
	memo := z.memo()
	var fields []connectField
	ready := true
	for _, slot := range step.CredentialSlots {
		f, ok := memo.fields[slot.Key]
		if !ok || z.Credentials[slot.Key] == "" && z.Pending[slot.Key] == "" && f.State != fieldProblem {
			f = a.testSlot(ctx, step, slot, z.Data, pluginapi.Credentials{}).field
			switch {
			case slot.Optional:
				f.Text = "Add later"
			case len(z.Credentials) == 0:
				f.Text = ""
			}
		}
		if slot.Required && f.State != fieldOK {
			ready = false
		}
		fields = append(fields, f)
	}
	return fields, ready
}

// setupPaste is POST /setup/paste: which field a pasted token belongs to
// and whose it is, for the setup in z. It answers connectReply, whose first
// members are pluginapi.PasteResult. The caller holds z.mu.
//
// token is the pasted text and may hold several tokens; field is the slot
// it was pasted into. With no token it only lists the fields, checking
// tokens the setup holds but never checked (ones from the environment).
// With report=1 it answers the "what works here" block instead, reading the
// facts again first when refresh=1 (a token was just pasted).
func (a *App) setupPaste(w http.ResponseWriter, r *http.Request, z *wizard, p pluginapi.Plugin) {
	if r.Method != "POST" {
		w.Header().Set("Allow", "POST")
		jsonReply(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	step, ok := connectStep(p)
	if !ok || z.Workspace != "" {
		jsonReply(w, http.StatusConflict, map[string]string{"error": "nothing to paste here"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.FormValue("report") != "" {
		a.setupReport(w, r, z, p, step)
		return
	}
	a.pasteTokens(w, r, z, step)
}

// pasteTokens checks the tokens in a paste for the setup in z and answers
// with every field. The caller holds z.mu.
func (a *App) pasteTokens(w http.ResponseWriter, r *http.Request, z *wizard, step pluginapi.SetupStep) {
	text, from := r.FormValue("token"), r.FormValue("field")
	if text == "" {
		text = r.FormValue("paste")
	}
	pasted := pluginapi.Credentials{}
	if strings.TrimSpace(text) != "" {
		var err error
		if pasted, err = sortPastedCredentials(text, step.CredentialSlots); err != nil {
			problem := notAToken
			if len(pasted) == 0 && strings.Contains(err.Error(), "conflicting") {
				problem = twoOfOneKind
			}
			fields, ready := a.setupFields(r.Context(), z, step)
			pasteProblem(w, from, problem, fields, ready)
			return
		}
	}
	memo := z.memo()
	// Pending tokens are checked again with the others, never used.
	creds := maps.Clone(z.Credentials)
	maps.Copy(creds, z.Pending)
	maps.Copy(creds, pasted)
	first := requiredSlot(step.CredentialSlots)
	var keys []string
	for _, slot := range step.CredentialSlots {
		_, checked := memo.fields[slot.Key]
		switch {
		case pasted[slot.Key] != "":
			keys = append(keys, slot.Key)
		case creds[slot.Key] == "":
		case pasted[first] != "" || !checked || memo.fields[slot.Key].State == fieldWaiting && creds[first] != "":
			// Held tokens are compared again with a new required token.
			keys = append(keys, slot.Key)
		}
	}
	if len(keys) > 0 {
		state := pluginapi.SetupState{}
		for k, v := range z.Data {
			state[k] = append(json.RawMessage(nil), v...)
		}
		z.CredentialVersion++
		version := z.CredentialVersion
		var results map[string]slotCheck
		func() {
			// The checks run unlocked, so a newer paste can replace this one.
			z.mu.Unlock()
			defer z.mu.Lock()
			results = a.testSlots(r.Context(), step, state, creds, keys)
		}()
		if z.CredentialVersion != version {
			jsonReply(w, http.StatusConflict, map[string]string{"error": "a newer paste replaced this one"})
			return
		}
		for key, got := range results {
			f := got.field
			if pasted[key] != "" && from != "" && from != key {
				f.MovedFrom = from
			}
			memo.fields[key] = f
			switch f.State {
			case fieldOK, fieldWaiting:
				z.Credentials[key] = creds[key]
				delete(z.Pending, key)
				if pasted[key] != "" {
					delete(z.References, key)
				}
			case fieldPending:
				// Kept for the update panel, which lists the permissions
				// its app lacks. It is not one of the tokens in use.
				if z.Pending == nil {
					z.Pending = pluginapi.Credentials{}
				}
				z.Pending[key] = creds[key]
				delete(z.Credentials, key)
				delete(z.References, key)
			default:
				// A token that did not pass is not kept; one from the
				// environment can be replaced for this setup.
				delete(z.Credentials, key)
				delete(z.Pending, key)
				delete(z.References, key)
			}
			if key != first {
				continue
			}
			for _, k := range []string{"team_id", "team_name", "app_id"} {
				delete(z.Data, k)
			}
			if f.State == fieldOK {
				ids, _ := json.Marshal(map[string]json.RawMessage{"team_id": got.data.TeamID, "team_name": got.data.TeamName, "app_id": got.data.AppID})
				var clean map[string]json.RawMessage
				_ = json.Unmarshal(ids, &clean)
				maps.DeleteFunc(clean, func(_ string, v json.RawMessage) bool { return len(v) == 0 || string(v) == "null" })
				ids, _ = json.Marshal(clean)
				_ = z.merge(ids)
			}
			// Every field's link follows the app the required token belongs to.
			for k, old := range memo.fields {
				if l := got.links[k]; l != "" {
					old.Link = l
					memo.fields[k] = old
				}
			}
		}
		memo.at = time.Now()
		if id, _ := a.session(r); id != "" {
			a.persist(id, z)
		}
	}
	fields, ready := a.setupFields(r.Context(), z, step)
	reply := connectReply{PasteResult: pasteAnswer(fields, pasted, from), Fields: fields, Ready: ready}
	jsonReply(w, http.StatusOK, reply)
	// A moved token is said once.
	for k, f := range memo.fields {
		f.MovedFrom = ""
		memo.fields[k] = f
	}
}

// connectReport is what the "what works here" block is drawn from.
type connectReport struct {
	Platform     string
	Plan         pluginapi.Plan
	Capabilities []pluginapi.Capability
	// Update is set when the app lacks something ChatKeeper asks for.
	Update *pluginapi.AppUpdate
	// PlanHidden: the plan could be read after the app is updated.
	PlanHidden bool
}

// setupReport answers the block under the token fields: the plan, what
// works with the tokens pasted so far, and what the app lacks. It reads
// stored facts only; refresh=1 (sent after a paste) reads them again first.
func (a *App) setupReport(w http.ResponseWriter, r *http.Request, z *wizard, p pluginapi.Plugin, step pluginapi.SetupStep) {
	fields, ready := a.setupFields(r.Context(), z, step)
	reply := connectReply{Fields: fields, Ready: ready}
	if !ready {
		jsonReply(w, http.StatusOK, reply)
		return
	}
	var html string
	version := z.CredentialVersion
	func() {
		z.mu.Unlock()
		defer z.mu.Lock()
		src, ok := a.factSourceOf(r, setupWorkspace)
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		up, _ := p.(pluginapi.AppUpdater)
		rep := a.buildReport(ctx, p.Manifest().Name, src, up, r.FormValue("refresh") != "", func() pluginapi.WorkspaceFacts { return a.requestDirectory(r, setupWorkspace) })
		html = renderReport(rep)
	}()
	if z.CredentialVersion != version {
		jsonReply(w, http.StatusConflict, map[string]string{"error": "a newer paste replaced this one"})
		return
	}
	reply.Report = html
	jsonReply(w, http.StatusOK, reply)
}

// buildReport reads what works in the workspace of src. It reads stored
// facts only, through facts; with refresh (a person just pasted a token) it
// first has identity, plan and admin level read again.
func (a *App) buildReport(ctx context.Context, platform string, src factSource, up pluginapi.AppUpdater, refresh bool, facts func() pluginapi.WorkspaceFacts) connectReport {
	rep := connectReport{Platform: platform}
	if src.reader != nil {
		if refresh {
			for _, kind := range []pluginapi.FactKind{pluginapi.FactIdentity, pluginapi.FactPlan, pluginapi.FactAdmin} {
				_ = src.reader.Refresh(ctx, src.ws, src.env, kind)
			}
			a.forgetFacts(src.ws.ID)
		}
		got := facts()
		rep.Plan, rep.Capabilities = got.Plan, got.Capabilities
	}
	if up != nil {
		rep.Update, rep.PlanHidden = appUpdateFor(ctx, up, src.ws, src.updateEnv(), rep.Plan)
	}
	return rep
}

func renderReport(rep connectReport) string {
	var b bytes.Buffer
	if pages.ExecuteTemplate(&b, "connect-report", rep) != nil {
		return ""
	}
	return b.String()
}

// appUpdateFor says what the app lacks. While the plan is unknown it asks
// for what reads the plan too; planHidden then says the update would show it.
func appUpdateFor(ctx context.Context, up pluginapi.AppUpdater, ws pluginapi.Workspace, env pluginapi.Env, plan pluginapi.Plan) (update *pluginapi.AppUpdate, planHidden bool) {
	var want []string
	if plan.State == "" || plan.State == pluginapi.PlanUnknown {
		want = []string{pluginapi.WantPlan}
	}
	got := up.AppUpdate(ctx, ws, env, want)
	if len(got.Lines) == 0 {
		return nil, false
	}
	if len(want) > 0 {
		planHidden = len(up.AppUpdate(ctx, ws, env, nil).Lines) < len(got.Lines)
	}
	return &got, planHidden
}

// checkPastedCredentials is the older address of a paste on the setup
// screen (POST /setup/step, action=credential). It is called with the
// wizard locked and answers what setupPaste answers.
func (a *App) checkPastedCredentials(w http.ResponseWriter, r *http.Request, z *wizard, step pluginapi.SetupStep) {
	w.Header().Set("Cache-Control", "no-store")
	a.pasteTokens(w, r, z, step)
}

// Detailed API errors belong in diagnostics, not the first-time setup
// screens: a failed Continue says what to do next.
func simpleConnectionResult(result pluginapi.StepResult) pluginapi.StepResult {
	if result.OK {
		return result
	}
	result.Messages = []string{"ChatKeeper couldn't check your tokens just now. Paste them again, then continue."}
	result.FieldErrors = nil
	return result
}

// updateTarget finds what "Check again" is about: a saved workspace by its
// id, or with setupWorkspace the one being connected in this session.
func (a *App) updateTarget(r *http.Request, workspaceID string) (p pluginapi.Plugin, src factSource, ok bool) {
	src, found := a.factSourceOf(r, workspaceID)
	if !found {
		return nil, src, false
	}
	if p, ok = pluginapi.Lookup(src.ws.Platform); !ok {
		return nil, src, false
	}
	return p, src, true
}

// settlePending acts on what "Check again" found about a setup's pending
// tokens: one that now passes joins the tokens in use, one the platform
// refuses is dropped. It answers whether the tokens in use changed.
func (a *App) settlePending(r *http.Request, src factSource, results map[string]slotCheck) bool {
	if len(src.pending) == 0 {
		return false
	}
	id, _ := a.session(r)
	a.mu.Lock()
	z := a.wizards[id]
	a.mu.Unlock()
	if z == nil {
		return false
	}
	z.mu.Lock()
	defer z.mu.Unlock()
	if z.CredentialVersion != src.version {
		return false
	}
	memo, changed := z.memo(), false
	for key, token := range src.pending {
		got, tested := results[key]
		if !tested || z.Pending[key] != token {
			continue
		}
		switch {
		case got.field.State == fieldOK:
			z.Credentials[key] = token
			delete(z.Pending, key)
			changed = true
		case got.refused:
			delete(z.Pending, key)
		case got.field.State != fieldPending:
			// Not answered this time (no connection): as it was.
			continue
		}
		memo.fields[key] = got.field
	}
	if changed {
		z.CredentialVersion++
		memo.at = time.Now()
	}
	return changed
}

// appUpdateCheck is POST /api/app-update/check?workspace=&want=: "Check
// again" on the update-the-app panel. It answers pluginapi.AppUpdateCheck,
// one of three ways: nothing is missing any more; the platform still does
// not list it; or the platform refuses a token, which then has to be pasted
// again (Retoken names its fields). It makes no promise about tokens: it
// looks.
func (a *App) appUpdateCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		w.Header().Set("Allow", "POST")
		jsonReply(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	id := r.FormValue("workspace")
	if id == "" {
		id = setupWorkspace
	}
	p, src, ok := a.updateTarget(r, id)
	up, can := p.(pluginapi.AppUpdater)
	if !ok || !can {
		jsonReply(w, http.StatusBadRequest, map[string]string{"error": "unknown workspace"})
		return
	}
	ws, reader := src.ws, src.reader
	// held is the tokens in use and the pending ones: all are looked at.
	env, held := src.env, src.updateEnv()
	var want []string
	for _, v := range r.Form["want"] {
		for _, one := range strings.Split(v, ",") {
			if one == pluginapi.WantPlan || one == pluginapi.WantSteps {
				want = append(want, one)
			}
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	w.Header().Set("Cache-Control", "no-store")
	name := p.Manifest().Name
	// Look at the tokens first: a refused one explains everything else.
	if step, has := connectStep(p); has {
		var st pluginapi.SetupState
		_ = json.Unmarshal(ws.Settings, &st)
		if st == nil {
			st = pluginapi.SetupState{}
		}
		var keys []string
		for _, slot := range step.CredentialSlots {
			if held.Credentials[slot.Key] != "" {
				keys = append(keys, slot.Key)
			}
		}
		out := pluginapi.AppUpdateCheck{Retoken: []string{}}
		unreachable := ""
		results := a.testSlots(ctx, step, st, held.Credentials, keys)
		if a.settlePending(r, src, results) {
			// A pending token passed: from here on it is one in use.
			if _, again, found := a.updateTarget(r, id); found {
				src = again
				env, held = src.env, src.updateEnv()
			}
		}
		for _, slot := range step.CredentialSlots {
			got, tested := results[slot.Key]
			switch {
			case !tested:
			case got.refused:
				out.Retoken = append(out.Retoken, slot.Key)
			case got.field.State == fieldProblem && slot.Required:
				unreachable = got.field.Text
			}
		}
		if len(out.Retoken) > 0 {
			out.Sentence = name + " issued a new token. Paste it here."
			jsonReply(w, http.StatusOK, out)
			return
		}
		if unreachable != "" {
			out.Sentence = unreachable
			jsonReply(w, http.StatusOK, out)
			return
		}
	}
	if reader != nil {
		for _, kind := range []pluginapi.FactKind{pluginapi.FactIdentity, pluginapi.FactPlan} {
			_ = reader.Refresh(ctx, ws, env, kind)
		}
		a.forgetFacts(ws.ID)
	}
	out := pluginapi.AppUpdateCheck{Retoken: []string{}}
	if len(up.AppUpdate(ctx, ws, held, want).Lines) > 0 {
		out.Sentence = name + " still doesn't list it. Did you click Save Changes before reinstalling?"
		jsonReply(w, http.StatusOK, out)
		return
	}
	out.Done, out.Sentence = true, "✓ The app has everything ChatKeeper asks for."
	if reader != nil && slices.Contains(want, pluginapi.WantPlan) {
		if plan := a.requestDirectory(r, id).Plan; plan.Name != "" && plan.State != pluginapi.PlanUnknown {
			out.Sentence = "✓ " + name + " plan: " + plan.Name
		}
	}
	jsonReply(w, http.StatusOK, out)
}
