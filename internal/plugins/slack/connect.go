package slack

import (
	"context"
	"encoding/json"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// validateConnect tests one pasted credential, or all saved credentials before
// continuing. Every request has a three second deadline, including API calls.
func validateConnect(ctx context.Context, st pluginapi.SetupState, input json.RawMessage, env pluginapi.Env) (pluginapi.StepResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var in struct {
		Key string `json:"credential_key"`
	}
	_ = json.Unmarshal(input, &in)
	out := pluginapi.StepResult{OK: true}
	var settings json.RawMessage
	if in.Key == "" || in.Key == "bot_token" {
		bot, err := validateBot(ctx, st, nil, env)
		if err != nil || !bot.OK {
			return bot, err
		}
		out.Data = bot.Data
		settings = bot.Data
		out.Messages = append(out.Messages, bot.Messages...)
	}
	if settings == nil {
		raw := map[string]json.RawMessage{}
		if v := st["team_id"]; len(v) > 0 {
			raw["team_id"] = v
		}
		settings, _ = json.Marshal(raw)
		if env.Credentials["bot_token"] != "" {
			doc, _, err := authTest(ctx, NewClient(env.Credentials["bot_token"], env.HTTP), env.Credentials["bot_token"])
			if err != nil {
				return pluginapi.StepResult{Messages: []string{"Test ChatKeeper's token again before checking your token."}}, nil
			}
			settings, _ = json.Marshal(map[string]any{"team_id": doc["team_id"]})
		}
	}
	if in.Key == "cleanup_token" && env.Credentials["cleanup_token"] != "" && env.Credentials["bot_token"] == "" {
		return pluginapi.StepResult{Messages: []string{"Your token pending: will be checked against ChatKeeper's token"}}, nil
	}
	if in.Key == "cleanup_token" && env.Credentials["cleanup_token"] == "" {
		return pluginapi.StepResult{Messages: []string{"Without your token ChatKeeper saves threads but can't delete them. Paste your User OAuth Token from OAuth & Permissions."}}, nil
	}
	if (in.Key == "" || in.Key == "cleanup_token") && env.Credentials["cleanup_token"] != "" {
		if !validToken(env.Credentials["cleanup_token"], "xoxp-") {
			return pluginapi.StepResult{Messages: []string{"Your token must be the User OAuth Token starting with xoxp-."}}, nil
		}

		access := (Plugin{}).DeleteAccess(ctx, pluginapi.Workspace{Settings: pluginapi.Settings(settings)}, env, env.Credentials["cleanup_token"])
		if access.Level == "none" {
			out.OK = false
			out.Messages = append(out.Messages, access.Note+" "+access.Fix)
		} else {
			out.Messages = append(out.Messages, "✓ Your token · "+access.Note)
		}
	}
	if in.Key == "app_token" && env.Credentials["bot_token"] == "" {
		return pluginapi.StepResult{Messages: []string{"Instant mode token received. Paste ChatKeeper's token so we can check they belong to the same app."}}, nil
	}
	if in.Key == "app_token" || in.Key == "" && env.Credentials["app_token"] != "" {
		app, err := validateApp(ctx, st, nil, env)
		if err != nil {
			return app, err
		}
		out.Links = app.Links
		out.OK = out.OK && app.OK
		if app.OK {
			out.Messages = append(out.Messages, "✓ Instant mode · connected")
		} else {
			out.Messages = append(app.Messages, out.Messages...)
		}
	}
	return out, nil
}
