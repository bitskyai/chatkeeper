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
	at        time.Time
}

// tokenKept is how long an answer is used before Slack is asked again
// (identity is kept 10 minutes, see the design's table of kept-for times).
const tokenKept = 10 * time.Minute

// known holds tokenFacts by a digest of the token, never the token.
var known sync.Map

func tokenDigest(token string) [32]byte { return sha256.Sum256([]byte(token)) }

func rememberScopes(token string, f tokenFacts) {
	f.at = time.Now()
	known.Store(tokenDigest(token), f)
}

func forgetScopes(token string) { known.Delete(tokenDigest(token)) }

// scopesOf answers from what a token test already learned; only when
// nothing recent is known does it ask Slack (one auth.test).
func scopesOf(ctx context.Context, env pluginapi.Env, token string) (tokenFacts, bool) {
	if token == "" {
		return tokenFacts{}, false
	}
	if v, ok := known.Load(tokenDigest(token)); ok && time.Since(v.(tokenFacts).at) < tokenKept {
		return v.(tokenFacts), true
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	doc, scopes, e := authTest(ctx, NewClient(token, env.HTTP), token)
	if e != nil {
		return tokenFacts{}, false
	}
	f := tokenFacts{scopes: scopes, team: str(doc["team_id"])}
	if strings.HasPrefix(token, "xoxb-") {
		// Keep the app id an earlier bot test found.
		if v, ok := known.Load(tokenDigest(token)); ok {
			f.app = v.(tokenFacts).app
		}
	}
	rememberScopes(token, f)
	f.at = time.Now()
	return f, true
}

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
// already learned and asks Slack only when that is older than tokenKept.
func (Plugin) AppUpdate(ctx context.Context, ws pluginapi.Workspace, env pluginapi.Env, want []string) pluginapi.AppUpdate {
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
		f, ok := scopesOf(ctx, env, token)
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
