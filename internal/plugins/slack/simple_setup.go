package slack

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

func (Plugin) SetupRule(ctx context.Context, st pluginapi.SetupState, in json.RawMessage, env pluginapi.Env) (pluginapi.StepResult, error) {
	if len(in) == 0 {
		return setupChannels(ctx, st, nil, env)
	}
	var input struct {
		Reactions []string `json:"reactions"`
	}
	if json.Unmarshal(in, &input) != nil || len(input.Reactions) != 1 || len(ReactionNames(input.Reactions)) != 1 {
		return pluginapi.StepResult{Messages: []string{"Choose one emoji."}}, nil
	}
	reaction, err := setupTrigger(ctx, st, in, env)
	if err != nil || !reaction.OK {
		return reaction, err
	}
	channels, err := setupChannels(ctx, st, in, env)
	if err != nil || !channels.OK {
		return channels, err
	}
	var data map[string]any
	_ = json.Unmarshal(channels.Data, &data)
	var tr map[string]any
	_ = json.Unmarshal(reaction.Data, &tr)
	data["trigger"] = tr["trigger"]
	channels.Data, _ = json.Marshal(data)
	return channels, nil
}

func (Plugin) SetupPeople(ctx context.Context, _ pluginapi.SetupState, env pluginapi.Env) ([]pluginapi.Choice, error) {
	setup, err := (Plugin{}).CleanupSetup(ctx, pluginapi.Workspace{}, env)
	return setup.Members, err
}

func (Plugin) PostTestThread(ctx context.Context, ws pluginapi.Workspace, env pluginapi.Env, channel string) error {
	c := NewClient(env.Credentials["bot_token"], env.HTTP)
	doc, err := postJSON(ctx, c, "chat.postMessage", map[string]any{"channel": channel, "text": "ChatKeeper test thread", "unfurl_links": false})
	if err != nil {
		return err
	}
	ts := str(doc["ts"])
	if !id(ts, "ts") {
		return errors.New("could not post a test thread")
	}
	_, err = postJSON(ctx, c, "chat.postMessage", map[string]any{"channel": channel, "thread_ts": ts, "text": "React to the first message with your chosen emoji to save this whole thread."})
	return err
}
