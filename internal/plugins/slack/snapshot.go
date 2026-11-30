package slack

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// facts answers from the same reads the pickers use today, so it does call
// Slack; the host keeps its answer for a minute, as it does today. The
// stored snapshot replaces this body.
func facts(ctx context.Context, ws pluginapi.Workspace, env pluginapi.Env) pluginapi.WorkspaceFacts {
	now := time.Now()
	out := pluginapi.WorkspaceFacts{Plan: pluginapi.Plan{State: pluginapi.PlanUnknown}, FetchedAt: map[pluginapi.FactKind]time.Time{}, Problems: map[pluginapi.FactKind]string{}}
	c := NewClient(env.Credentials["bot_token"], env.HTTP)

	var raw map[string]any
	_ = json.Unmarshal(ws.Settings, &raw)
	me := whoAmI(ctx, c, str(raw["app_id"]))
	out.Self = me.ids()
	members, e := fetchMembers(ctx, c)
	for _, u := range members {
		if choice, ok := memberChoice(u, me); ok {
			out.People = append(out.People, personOf(choice))
		}
	}
	sort.SliceStable(out.People, func(i, j int) bool { return out.People[i].Label < out.People[j].Label })
	if e != nil {
		out.Problems[pluginapi.FactPeople] = e.Error()
	} else {
		out.FetchedAt[pluginapi.FactPeople] = now
	}

	if channels, e := setupChannels(ctx, nil, nil, env); e != nil {
		out.Problems[pluginapi.FactChannels] = e.Error()
	} else {
		for _, ch := range channels.Choices {
			if ch.ID != "auto" {
				out.Channels = append(out.Channels, ch)
			}
		}
		out.FetchedAt[pluginapi.FactChannels] = now
	}

	reactions, _ := reactionChoices(ctx, nil, env)
	for _, r := range reactions.Choices {
		out.Emoji = append(out.Emoji, emojiOf(r))
	}
	out.FetchedAt[pluginapi.FactEmoji] = now
	if len(reactions.Messages) > 0 {
		out.Problems[pluginapi.FactEmoji] = strings.Join(reactions.Messages, " ")
	}

	out.Capabilities = capabilities(ctx, ws, env)
	if wait := c.cooldown(); wait > 0 {
		out.Rate.Until = now.Add(wait)
	}
	return out
}

// refresh has nothing to do while facts reads Slack itself.
func refresh(ctx context.Context, _ pluginapi.Workspace, _ pluginapi.Env, _ pluginapi.FactKind) error {
	return ctx.Err()
}

// personOf turns a member choice into a person. The choice's Group carries
// the kind; an empty one is a person.
func personOf(c pluginapi.Choice) pluginapi.Person {
	p := pluginapi.Person{ID: c.ID, Label: c.Label, Title: c.Title, Kind: pluginapi.KindPerson}
	if c.Group == pluginapi.KindBot {
		p.Kind, p.Badge = pluginapi.KindBot, "APP"
	}
	return p
}

func emojiOf(c pluginapi.Choice) pluginapi.Emoji {
	return pluginapi.Emoji{Name: c.ID, Glyph: c.Glyph, Image: c.Image, Group: c.Group, Keywords: strings.Fields(c.Keywords)}
}
