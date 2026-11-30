package slack

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// The three tokens carry Slack's own names, in the order Slack's OAuth
// Tokens box shows them. The config keys are older than the names and stay.
const (
	labelUser = "User OAuth Token"
	labelBot  = "Bot User OAuth Token"
	labelApp  = "App-Level Token"
)

// connectSlots are the token fields of the Connect screen and of Settings.
func connectSlots() []pluginapi.CredentialSlot {
	return []pluginapi.CredentialSlot{
		{Key: "cleanup_token", Label: labelUser, Prefix: "xoxp-", LinkURL: AppsURL,
			Why: "Lets ChatKeeper delete threads you mark. Slack only lets admins delete other people's messages."},
		{Key: "bot_token", Label: labelBot, Prefix: "xoxb-", Required: true, LinkURL: AppsURL,
			Why: "Lets ChatKeeper read and save threads."},
		{Key: "app_token", Label: labelApp, Prefix: "xapp-", Optional: true, LinkURL: AppsURL,
			Why: "Makes ChatKeeper instant. Without it, it checks every 2 minutes."},
	}
}

// slotAnswer is the Data of a test of one token (credential_key set): who
// the token is, what to tell the person and where each token is copied
// from. The workspace ids are the same keys a full check returns.
type slotAnswer struct {
	TeamID   string `json:"team_id,omitempty"`
	TeamName string `json:"team_name,omitempty"`
	AppID    string `json:"app_id,omitempty"`
	// Identity is whose token it is ("You (ana) · admin"); Note is one more
	// sentence about what it can do.
	Identity string `json:"identity,omitempty"`
	Note     string `json:"note,omitempty"`
	// Waiting: the token is kept and checked once the bot token is there.
	Waiting bool `json:"waiting,omitempty"`
	// Pending: the token is real, but the app lacks permissions it needs.
	// It is kept, not used, so the update panel can list what is missing.
	Pending bool `json:"pending,omitempty"`
	// Refused: Slack no longer accepts the token (it was replaced or revoked).
	Refused bool `json:"refused,omitempty"`
	// Links are the pages each token is copied from, by slot key.
	Links map[string]string `json:"links,omitempty"`
}

const (
	noReach         = "ChatKeeper couldn't reach Slack. Check your internet connection, then paste the token again."
	memberNote      = "You're not a Slack admin, so Slack only lets ChatKeeper delete your own messages. Threads with other people's messages are saved and stay in Slack."
	noUserToken     = "ChatKeeper can save threads but can't delete them: the " + labelUser + " is missing."
	noAppToken      = "ChatKeeper checks every 2 minutes. Add the " + labelApp + " to make it instant."
	userNeedsUpdate = "This token can't delete yet: the Slack app is missing permissions. Update the app below, then click Check again."
	needBotFirst    = "Kept. ChatKeeper checks it as soon as the " + labelBot + " is here."
)

func refusedText(label, page string) string {
	return "Slack didn't accept this token. Copy the " + label + " again from " + page + "."
}

func botIdentity(b botInfo) string {
	if b.team == "" {
		return "ChatKeeper"
	}
	return "ChatKeeper in " + b.team
}

// answer builds the result of one token's test. A problem is the only
// message; otherwise the first message names the token and whose it is.
func (a slotAnswer) result(label, problem string) pluginapi.StepResult {
	data, _ := json.Marshal(a)
	if problem != "" {
		return pluginapi.StepResult{Messages: []string{problem}, Data: data}
	}
	out := pluginapi.StepResult{OK: true, Data: data, Messages: []string{"✓ " + label + " · " + a.Identity}}
	if a.Note != "" {
		out.Messages = append(out.Messages, a.Note)
	}
	return out
}

// connectBot tests the Bot User OAuth Token in plain words.
func connectBot(ctx context.Context, env pluginapi.Env) (slotAnswer, string) {
	if env.Credentials["bot_token"] == "" {
		return slotAnswer{}, "Paste the " + labelBot + ". ChatKeeper needs it to read and save threads."
	}
	b := inspectBot(ctx, env)
	switch b.fail {
	case "format":
		return slotAnswer{}, "This isn't a " + labelBot + ". Copy it again; it starts with xoxb-."
	case "refused", "identity":
		return slotAnswer{Refused: true}, refusedText(labelBot, "OAuth & Permissions")
	case "network":
		return slotAnswer{}, noReach
	}
	a := slotAnswer{TeamID: b.teamID, TeamName: b.team, AppID: b.appID, Identity: botIdentity(b), Links: slotLinks(b.teamID, b.appID)}
	if len(b.missing) > 0 {
		return a, "This Slack app is missing permissions ChatKeeper needs. Create the app again with the Create button above, then paste its tokens."
	}
	return a, ""
}

// connectUser tests the User OAuth Token against the bot token's workspace.
func connectUser(ctx context.Context, team string, env pluginapi.Env) (slotAnswer, string) {
	token := env.Credentials["cleanup_token"]
	if !validToken(token, "xoxp-") {
		return slotAnswer{}, "This isn't a " + labelUser + ". Copy it again; it starts with xoxp-."
	}
	c := NewClient(token, env.HTTP)
	me, scopes, e := authTest(ctx, c, token)
	if e != nil {
		var api apiError
		if errors.As(e, &api) {
			forgetScopes(token)
			return slotAnswer{Refused: true}, refusedText(labelUser, "OAuth & Permissions")
		}
		return slotAnswer{}, noReach
	}
	if !id(me["team_id"], "team") || !id(me["user_id"], "user") {
		return slotAnswer{Refused: true}, refusedText(labelUser, "OAuth & Permissions")
	}
	rememberScopes(token, tokenFacts{scopes: scopes, team: str(me["team_id"])})
	saveUserScopes(env, token, tokenFacts{scopes: scopes, team: str(me["team_id"])})
	if team != "" && str(me["team_id"]) != team {
		return slotAnswer{}, "This token is from a different workspace than the " + labelBot + ". Copy both from the same Slack app."
	}
	for _, s := range cleanupUserScopes {
		if !scopes[s] {
			return slotAnswer{Pending: true}, userNeedsUpdate
		}
	}
	doc, e := c.Call(ctx, "users.info", url.Values{"user": {str(me["user_id"])}})
	u, _ := doc["user"].(map[string]any)
	if e != nil || u["id"] != me["user_id"] {
		return slotAnswer{}, "ChatKeeper couldn't check whose token this is. Paste it again."
	}
	who := "You"
	if n := strings.TrimSpace(str(u["real_name"])); n != "" {
		who = "You (" + n + ")"
	} else if n := str(u["name"]); n != "" {
		who = "You (" + n + ")"
	}
	if u["is_admin"] == true || u["is_owner"] == true {
		return slotAnswer{Identity: who + " · admin"}, ""
	}
	return slotAnswer{Identity: who + " · not an admin", Note: memberNote}, ""
}

// connectApp opens a real connection with the App-Level Token and confirms
// it belongs to the bot token's app. It fails closed: instant capture is
// claimed only when both sides of the comparison are known.
func connectApp(ctx context.Context, st pluginapi.SetupState, env pluginapi.Env) (slotAnswer, string) {
	token := env.Credentials["app_token"]
	page := "Basic Information"
	if !validToken(token, "xapp-") {
		return slotAnswer{}, "This isn't an " + labelApp + ". Copy it again from " + page + "; it starts with xapp-."
	}
	_, want, _ := verifiedApp(ctx, st, env)
	check, got, ok := socketHandshake(ctx, NewClient("", env.HTTP), token)
	switch {
	case !ok && strings.Contains(check.Detail, "rejected"):
		return slotAnswer{Refused: true}, refusedText(labelApp, page)
	case !ok && strings.Contains(check.Detail, "lacks"):
		return slotAnswer{}, "This " + labelApp + " is missing " + AppTokenScope + ". In " + page + ", generate a new one and add " + AppTokenScope + "."
	case !ok && strings.Contains(check.Detail, "not an app-level"):
		return slotAnswer{}, "This isn't an " + labelApp + ". Copy it again from " + page + "; it starts with xapp-."
	case !ok:
		return slotAnswer{}, "ChatKeeper couldn't open a live connection to Slack with this token. Check your internet connection, then paste it again."
	case want == "" || got == "":
		return slotAnswer{}, "ChatKeeper couldn't confirm this token belongs to the same Slack app as the " + labelBot + ". Paste it again."
	case got != want:
		return slotAnswer{}, "This " + labelApp + " belongs to a different Slack app than the " + labelBot + ". Copy it from the same app."
	}
	return slotAnswer{Identity: "Instant"}, ""
}

// stateIDs reads the workspace and app ids an earlier check saved.
func stateIDs(st pluginapi.SetupState) (team, app string) {
	_ = json.Unmarshal(st["team_id"], &team)
	_ = json.Unmarshal(st["app_id"], &app)
	return team, app
}

// validateConnect tests one pasted credential (credential_key set), or all
// held credentials before continuing. Every request has a three second
// deadline, including API calls. A test of one credential answers in plain
// sentences and carries a slotAnswer; a slot with no token answers without
// calling Slack.
func validateConnect(ctx context.Context, st pluginapi.SetupState, input json.RawMessage, env pluginapi.Env) (pluginapi.StepResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var in struct {
		Key string `json:"credential_key"`
	}
	_ = json.Unmarshal(input, &in)
	team, app := stateIDs(st)
	hasBot := env.Credentials["bot_token"] != ""
	switch in.Key {
	case "bot_token":
		a, problem := connectBot(ctx, env)
		return a.result(labelBot, problem), nil
	case "cleanup_token":
		links := slotLinks(team, app)
		if env.Credentials["cleanup_token"] == "" {
			return slotAnswer{Links: links}.result(labelUser, noUserToken), nil
		}
		if !hasBot {
			return slotAnswer{Waiting: true}.result(labelUser, needBotFirst), nil
		}
		if team == "" {
			b := inspectBot(ctx, env)
			if b.fail != "" {
				return slotAnswer{Waiting: true}.result(labelUser, needBotFirst), nil
			}
			team, links = b.teamID, slotLinks(b.teamID, b.appID)
		}
		a, problem := connectUser(ctx, team, env)
		a.Links = links
		return a.result(labelUser, problem), nil
	case "app_token":
		links := slotLinks(team, app)
		if env.Credentials["app_token"] == "" {
			return slotAnswer{Links: links}.result(labelApp, noAppToken), nil
		}
		if !hasBot {
			return slotAnswer{Waiting: true}.result(labelApp, needBotFirst), nil
		}
		a, problem := connectApp(ctx, st, env)
		a.Links = links
		return a.result(labelApp, problem), nil
	}
	// Continue, and the command line: the bot token must pass; the other two
	// are checked when they are there.
	bot, err := validateBot(ctx, st, nil, env)
	if err != nil || !bot.OK {
		return bot, err
	}
	out := pluginapi.StepResult{OK: true, Data: bot.Data, Checks: bot.Checks, Messages: bot.Messages}
	var ids struct {
		Team string `json:"team_id"`
	}
	_ = json.Unmarshal(bot.Data, &ids)
	if env.Credentials["cleanup_token"] != "" {
		a, problem := connectUser(ctx, ids.Team, env)
		if problem != "" {
			out.OK = false
			out.Messages = append(out.Messages, problem)
		} else {
			out.Messages = append(out.Messages, "✓ "+labelUser+" · "+a.Identity)
			if a.Note != "" {
				out.Messages = append(out.Messages, a.Note)
			}
		}
	}
	if env.Credentials["app_token"] != "" {
		// The command line gets Slack's own reason and the page that fixes it.
		app, err := validateApp(ctx, st, nil, env)
		if err != nil {
			return app, err
		}
		out.Links = app.Links
		out.OK = out.OK && app.OK
		if app.OK {
			out.Messages = append(out.Messages, "✓ "+labelApp+" · Instant")
		} else {
			out.Messages = append(app.Messages, out.Messages...)
		}
	}
	return out, nil
}
