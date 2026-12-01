package slack

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// Capability keys: one per thing that works, or does not, in a workspace.
const (
	capSave     = "save"
	capDelete   = "delete_all"
	capInstant  = "instant"
	capSteps    = "builder_steps"
	capHistory  = "old_history"
	capPlan     = "plan"
	capSlowDown = "slow_down"
	// capChannels is reported only while the workflow cannot start because
	// the app is in no channel.
	capChannels = "channels"
)

// Runtime evidence is scoped to both credentials, so a rotated token must
// establish its own connection and receive its own step event.
var liveConnections sync.Map // credential pair -> *Session
var executedSteps sync.Map   // credential pair -> bool

func runtimeKey(bot, app string) string { return sha([]byte(bot + "\x00" + app)) }

var stepsState = func(ws pluginapi.Workspace, env pluginapi.Env) (added, ran bool) {
	_, ran = executedSteps.Load(runtimeKey(env.Credentials["bot_token"], env.Credentials["app_token"]))
	return ws.WorkflowSteps, ran
}

func liveConnected(env pluginapi.Env) bool {
	v, ok := liveConnections.Load(runtimeKey(env.Credentials["bot_token"], env.Credentials["app_token"]))
	if !ok {
		return false
	}
	connected, _ := v.(*Session).RealtimeStatus()
	return connected
}

// asksForPlan reports whether ChatKeeper's app asks Slack for the plan.
// While it does not, an app that cannot read the plan is not something the
// person can fix, so nothing is said about it.
var asksForPlan = func() bool {
	_, optional := optionalScopes[planScope]
	return optional || slices.Contains(requiredScopes, planScope)
}

// capabilities reports what works in this workspace, from the stored facts
// only: it never calls Slack. A line whose facts were not read yet is left
// out, so the report never guesses.
func capabilities(_ context.Context, ws pluginapi.Workspace, env pluginapi.Env) []pluginapi.Capability {
	s := snapshotOf(ws, env)
	if !s.usable() {
		return nil
	}
	// Fix links lead into ChatKeeper's own pages, which only a saved
	// workspace has; during setup the fields are on the screen already.
	saved := ws.ID != "" && !strings.HasPrefix(ws.ID, "~")
	link := func(path string, q url.Values) string {
		if !saved {
			return ""
		}
		if q == nil {
			return path
		}
		return path + "?" + q.Encode()
	}
	paste := link("/settings/connect", url.Values{"workspace": {ws.ID}})
	addApp := link("/settings/connect", url.Values{"workspace": {ws.ID}, "step": {"app_token"}})
	update := link("/settings/#workspace-"+ws.ID, nil)
	out := []pluginapi.Capability{}

	var who identityFact
	known := s.load(pluginapi.FactIdentity, &who)
	var health healthFact
	s.load(pluginapi.FactHealth, &health)
	switch {
	case known && who.Rejected || health.Rejected:
		return append(out, pluginapi.Capability{Key: capSave, State: pluginapi.CapabilityUnavailable, Why: "Slack no longer accepts ChatKeeper's token.", FixLabel: "Paste a new token", FixURL: paste})
	case known:
		out = append(out, pluginapi.Capability{Key: capSave, State: pluginapi.CapabilityOK})
	}
	if s.inNoChannel() {
		name := "ChatKeeper"
		if n := strings.TrimSpace(who.Name); n != "" && len(n) <= 80 && !strings.ContainsAny(n, "\r\n") {
			name = n
		}
		out = append(out, pluginapi.Capability{Key: capChannels, State: pluginapi.CapabilityUnavailable, Why: "ChatKeeper isn't in any channel yet, so it can't see reactions there. In Slack, open a channel and type /invite @" + name + ".", FixLabel: "Pick channels", FixURL: link("/workflow", url.Values{"workspace": {ws.ID}, "open": {"channels"}})})
	}

	user := env.Credentials["cleanup_token"]
	var admin adminFact
	switch {
	case user == "":
		out = append(out, pluginapi.Capability{Key: capDelete, State: pluginapi.CapabilityUnavailable, Why: "ChatKeeper can save threads but can't delete them: the User OAuth Token is missing.", FixLabel: "Paste it", FixURL: paste})
	case health.UserRejected:
		out = append(out, pluginapi.Capability{Key: capDelete, State: pluginapi.CapabilityUnavailable, Why: "ChatKeeper can save threads but can't delete them: Slack doesn't accept the User OAuth Token.", FixLabel: "Paste a new token", FixURL: paste})
	case !s.load(pluginapi.FactAdmin, &admin):
	case admin.Level == "all":
		out = append(out, pluginapi.Capability{Key: capDelete, State: pluginapi.CapabilityOK})
	case admin.Level == "own" && !validToken(user, "xoxp-"):
		out = append(out, pluginapi.Capability{Key: capDelete, State: pluginapi.CapabilityLimited, Why: "ChatKeeper can only delete its own posts: the User OAuth Token is missing.", FixLabel: "Paste it", FixURL: paste})
	case admin.Level == "own":
		out = append(out, pluginapi.Capability{Key: capDelete, State: pluginapi.CapabilityLimited, Why: "You're not a Slack admin, so Slack only lets ChatKeeper delete your own messages. Threads with other people's messages are saved and stay in Slack.", FixLabel: "Ask an admin"})
	default:
		out = append(out, pluginapi.Capability{Key: capDelete, State: pluginapi.CapabilityUnavailable, Why: "ChatKeeper can save threads but can't delete them: Slack doesn't accept the User OAuth Token.", FixLabel: "Paste a new token", FixURL: paste})
	}

	app := validToken(env.Credentials["app_token"], "xapp-")
	if app && liveConnected(env) {
		out = append(out, pluginapi.Capability{Key: capInstant, State: pluginapi.CapabilityOK})
	} else if app {
		out = append(out, pluginapi.Capability{Key: capInstant, State: pluginapi.CapabilityUnknown, Why: "ChatKeeper has not confirmed an open live connection to Slack. It checks " + every(ws.PollInterval) + "."})
	} else {
		out = append(out, pluginapi.Capability{Key: capInstant, State: pluginapi.CapabilityLimited, Why: "ChatKeeper checks " + every(ws.PollInterval) + ". Add the App-Level Token to make it instant.", FixLabel: "Add it", FixURL: addApp})
	}

	var fact planFact
	if s.load(pluginapi.FactPlan, &fact) {
		plan := s.plan()
		// An unknown plan the person cannot do anything about is treated as
		// no obstacle: the steps then depend on the token and the app alone.
		silent := plan.State == pluginapi.PlanUnknown && !asksForPlan()
		steps := pluginapi.Capability{Key: capSteps}
		added, ran := stepsState(ws, env)
		switch {
		case plan.State == pluginapi.PlanUnknown && !silent:
			steps.State, steps.Why, steps.FixLabel, steps.FixURL = pluginapi.CapabilityUnknown, "ChatKeeper can't see your Slack plan, so it can't tell whether steps will work.", "Update the app", update
		case plan.State == pluginapi.PlanFree:
			steps.State, steps.Why, steps.FixLabel, steps.FixURL = pluginapi.CapabilityUnavailable, "Workflow Builder steps need a paid Slack plan. Your workspace is on Free. The built-in workflow does the same job.", "Open Workflow", link("/workflow", url.Values{"workspace": {ws.ID}})
		case !app:
			steps.State, steps.Why, steps.FixLabel, steps.FixURL = pluginapi.CapabilityUnavailable, "Workflow Builder steps need the App-Level Token.", "Add it", addApp
		case !added:
			steps.State, steps.Why, steps.FixLabel, steps.FixURL = pluginapi.CapabilityLimited, "Your Slack app doesn't have ChatKeeper's steps yet.", "Update the app", update
		case !ran:
			steps.State, steps.Why, steps.FixLabel = pluginapi.CapabilityLimited, "Almost ready. Add a ChatKeeper step to a workflow in Slack and run it once; ChatKeeper will confirm here.", "How to add a step"
		default:
			steps.State = pluginapi.CapabilityOK
		}
		out = append(out, steps)
		switch {
		case plan.State == pluginapi.PlanFree:
			out = append(out, pluginapi.Capability{Key: capHistory, State: pluginapi.CapabilityLimited, Why: "Slack's Free plan hides messages older than 90 days. ChatKeeper can only save what Slack still shows."})
			out = append(out, pluginapi.Capability{Key: capPlan, State: pluginapi.CapabilityOK, Why: "Your Slack plan: " + plan.Name})
		case plan.State == pluginapi.PlanPaid:
			out = append(out, pluginapi.Capability{Key: capHistory, State: pluginapi.CapabilityOK})
			out = append(out, pluginapi.Capability{Key: capPlan, State: pluginapi.CapabilityOK, Why: "Your Slack plan: " + plan.Name})
		case !silent:
			out = append(out, pluginapi.Capability{Key: capPlan, State: pluginapi.CapabilityUnknown, Why: "ChatKeeper can't see your Slack plan yet.", FixLabel: "Update the app in Slack", FixURL: update})
		}
	}

	if !app && slowedOften(env.Credentials["bot_token"]) {
		out = append(out, pluginapi.Capability{Key: capSlowDown, State: pluginapi.CapabilityLimited, Why: "This usually means ChatKeeper watches many channels without the App-Level Token.", FixLabel: "Make it instant", FixURL: addApp})
	}
	return out
}

// inNoChannel reports whether a workspace that watches every channel the app
// is in has none to watch. It reads the stored channel list and the stored
// health check and believes the one read last, so the answer changes as soon
// as either sees the app in a channel. Unknown is false.
func (s snapshot) inNoChannel() bool {
	if !s.ws.AutoChannels {
		return false
	}
	var list []pluginapi.Choice
	var health healthFact
	listed, checked := s.load(pluginapi.FactChannels, &list), s.load(pluginapi.FactHealth, &health)
	none := !slices.ContainsFunc(list, func(ch pluginapi.Choice) bool { return ch.Group == "member" })
	if listed && checked {
		l, _, _ := s.record(pluginapi.FactChannels)
		h, _, _ := s.record(pluginapi.FactHealth)
		if h.FetchedAt.After(l.FetchedAt) {
			return health.NoChannels
		}
		return none
	}
	return listed && none || checked && health.NoChannels
}

// every says a checking interval in words: "every 2 minutes".
func every(d time.Duration) string {
	if d <= 0 {
		d = 2 * time.Minute
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("every %d seconds", int(d/time.Second))
	case d < 2*time.Minute:
		return "every minute"
	case d < time.Hour:
		return fmt.Sprintf("every %d minutes", int(d/time.Minute))
	case d < 2*time.Hour:
		return "every hour"
	}
	return fmt.Sprintf("every %d hours", int(d/time.Hour))
}
