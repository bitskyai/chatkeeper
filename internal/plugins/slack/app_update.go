package slack

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// The "Update the app in Slack" panel (pluginapi.AppUpdater) lives here. An
// app made before ChatKeeper needed something has to be changed in Slack
// first and then reinstalled; reinstalling alone adds nothing. The panel
// lists exactly what the app lacks: for each token, the scopes ChatKeeper
// asks for minus the scopes Slack says the token has, and for Workflow
// Builder the lines that carry the steps.

// planScope lets ChatKeeper read the workspace's plan (team.billing.info).
const planScope = "team.billing:read"

// askPlanScope: the panel asks for planScope only once ChatKeeper's own
// manifest does (live gate G1 of the design: a manifest-created app must be
// shown to get the scope and an answer). Until then a new app would be told
// to add what the app ChatKeeper just created does not have.
var askPlanScope = strings.Contains(AppManifest, "- "+planScope+"\n")

// tokenFacts is what auth.test said about a token: its scopes (the
// X-OAuth-Scopes header) and whose it is.
type tokenFacts struct {
	scopes    map[string]bool
	team, app string
}

// known holds tokenFacts by a digest of the token, never the token.
var known sync.Map

func tokenDigest(token string) [32]byte { return sha256.Sum256([]byte(token)) }

func rememberScopes(token string, f tokenFacts) {
	known.Store(tokenDigest(token), f)
}

func forgetScopes(token string) { known.Delete(tokenDigest(token)) }

// manifestScopes reads one list (bot or user) under oauth_config > scopes.
func manifestScopes(manifest, kind string) []string {
	var out []string
	in := false
	for _, line := range strings.Split(manifest, "\n") {
		switch {
		case line == "    "+kind+":":
			in = true
		case in && strings.HasPrefix(line, "      - "):
			out = append(out, strings.TrimPrefix(line, "      - "))
		case in:
			return out
		}
	}
	return out
}

// withScope adds a bot scope to a manifest that does not ask for it yet.
func withScope(manifest, scope string) string {
	for _, s := range manifestScopes(manifest, "bot") {
		if s == scope {
			return manifest
		}
	}
	return strings.Replace(manifest, "    bot:\n", "    bot:\n      - "+scope+"\n", 1)
}

// stepLines are the lines the steps manifest has and the plain one lacks,
// each under a "# Under …" line saying where it goes.
func stepLines(plain, steps string) []string {
	have := map[string]bool{}
	for _, l := range strings.Split(plain, "\n") {
		have[l] = true
	}
	var out []string
	section, said := "", ""
	for _, l := range strings.Split(steps, "\n") {
		if l != "" && !strings.HasPrefix(l, " ") {
			section = strings.TrimSuffix(l, ":")
		}
		if l == "" || have[l] {
			continue
		}
		if section != said {
			if l == section+":" {
				out = append(out, "# At the end, add:")
			} else {
				out = append(out, "# Under "+section+", add or change:")
			}
			said = section
		}
		out = append(out, l)
	}
	return out
}

func wants(want []string, w string) bool {
	for _, v := range want {
		if v == w {
			return true
		}
	}
	return false
}

// AppUpdate implements pluginapi.AppUpdater. Lines holds only what is
// missing, grouped under lines that start with "# " and say where they go;
// it is empty when the app has everything. It reads what token tests
// already learned. Explicit Check again validates tokens and refreshes facts.
func (Plugin) AppUpdate(_ context.Context, ws pluginapi.Workspace, env pluginapi.Env, want []string) pluginapi.AppUpdate {
	return snapshotAppUpdate(ws, env, want)
}

// snapshotAppUpdate renders saved scope information, even after its TTL.
// Only an explicit update check may probe credentials synchronously.
func snapshotAppUpdate(ws pluginapi.Workspace, env pluginapi.Env, want []string) pluginapi.AppUpdate {
	return appUpdate(ws, env, want, func(token string) (tokenFacts, bool) {
		if token == env.Credentials["bot_token"] {
			var identity identityFact
			if snapshotOf(ws, env).load(pluginapi.FactIdentity, &identity) {
				f := tokenFacts{team: identity.TeamID, app: identity.AppID, scopes: map[string]bool{}}
				for _, scope := range identity.Scopes {
					f.scopes[scope] = true
				}
				return f, true
			}
		}
		if token == env.Credentials["cleanup_token"] {
			if rec, ok := stepsStore(env).Get("~scopes:"+fingerprint(token), pluginapi.FactIdentity); ok {
				var saved struct {
					Scopes map[string]bool
					Team   string
				}
				if rec.Version == 1 && json.Unmarshal(rec.Data, &saved) == nil {
					return tokenFacts{scopes: saved.Scopes, team: saved.Team}, true
				}
			}
		}
		// A previous explicit token check can also supply user scopes. Expiry
		// means refresh is due, not that a page may perform that refresh.
		if v, ok := known.Load(tokenDigest(token)); ok {
			return v.(tokenFacts), true
		}
		return tokenFacts{}, false
	})
}

func appUpdate(ws pluginapi.Workspace, env pluginapi.Env, want []string, scopes func(string) (tokenFacts, bool)) pluginapi.AppUpdate {
	st := pluginapi.SetupState{}
	_ = json.Unmarshal(ws.Settings, &st)
	team, app := stateIDs(st)
	full := AppManifest
	plan := askPlanScope && wants(want, pluginapi.WantPlan)
	if plan {
		full = withScope(full, planScope)
	}
	var out pluginapi.AppUpdate
	missing := func(kind, token string) {
		f, ok := scopes(token)
		if !ok {
			return
		}
		if id(f.team, "team") && team == "" {
			team = f.team
		}
		if appPattern.MatchString(f.app) && app == "" {
			app = f.app
		}
		var lines []string
		for _, s := range manifestScopes(full, kind) {
			// The plan scope is asked for only when the plan is wanted, so
			// the caller can tell "the plan is hidden" from anything else.
			if s == planScope && !plan {
				continue
			}
			if !f.scopes[s] {
				lines = append(lines, "      - "+s)
			}
		}
		if len(lines) > 0 {
			out.Lines = append(out.Lines, "# Under oauth_config → scopes → "+kind+", add:")
			out.Lines = append(out.Lines, lines...)
		}
	}
	missing("bot", env.Credentials["bot_token"])
	if validToken(env.Credentials["cleanup_token"], "xoxp-") {
		missing("user", env.Credentials["cleanup_token"])
	}
	if wants(want, pluginapi.WantSteps) {
		steps := WorkflowManifest(pluginapi.Actions())
		out.Lines = append(out.Lines, stepLines(AppManifest, steps)...)
		full = steps
		if plan {
			full = withScope(full, planScope)
		}
	}
	out.FullManifest = full
	out.EditURL = settingsPage(team, app, pageManifest)
	out.InstallURL = settingsPage(team, app, pageInstall)
	return out
}

// Keep user scopes alongside the snapshot so update instructions survive restart.
func saveUserScopes(env pluginapi.Env, token string, f tokenFacts) {
	data, err := json.Marshal(struct {
		Scopes map[string]bool
		Team   string
	}{f.scopes, f.team})
	if err == nil {
		_ = stepsStore(env).Put(pluginapi.FactRecord{Workspace: "~scopes:" + fingerprint(token), Kind: pluginapi.FactIdentity, Version: 1, Data: data, FetchedAt: time.Now()})
	}
}
