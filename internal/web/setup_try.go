package web

import (
	"context"
	"encoding/json"
	"fmt"

	"net/http"

	"strings"
	"time"

	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

type simpleTryView struct {
	Emoji, Channel, Message string
	// NoChannel is the platform's sentence for a workflow that watches every
	// channel ChatKeeper is in while it is in none: what to do about it.
	NoChannel string
	Poll      bool
	Posted    bool
	Runs      []simpleRun
}
type simpleRun struct {
	Label, URL, Delete, Channel, Root string
	Pending, CanDeleteNow             bool
}

func (a *App) simpleTry(w http.ResponseWriter, r *http.Request, csrf string, z *wizard, p pluginapi.Plugin) {
	v := &simpleTryView{Emoji: p.Manifest().Defaults.Trigger, Poll: time.Since(z.TestStarted) < 5*time.Minute, Posted: z.TestPosted}
	pg := page{Simple: true, Title: "Try it", Kind: "simple-try", CSRF: csrf, Step: 3, Steps: 3, Try: v, Platform: p.Manifest().Name}
	for _, running := range a.Manager.List() {
		if running.Entry.Workspace.ID != z.Workspace {
			continue
		}
		if v.Poll {
			until := time.Now().Add(12 * time.Second)
			if limit := z.TestStarted.Add(5 * time.Minute); limit.Before(until) {
				until = limit
			}
			running.Runtime.SetSetupPolling(until)
		}
		ws := running.Entry.Workspace
		if r.URL.Path == "/setup/run" && r.Method == "POST" {
			action := r.FormValue("action")
			if action != "keep" && action != "delete_now" {
				http.Error(w, "Choose a listed action.", http.StatusBadRequest)
				return
			}
			if err := a.pendingDeleteAction(r.Context(), ws.ID, pluginapi.Key{Channel: r.FormValue("channel"), RootTS: r.FormValue("root")}, action); err != nil {
				pg.Error = "Could not change this thread. Refresh and try again."
			}
		}
		if len(ws.Trigger.Reactions) > 0 {
			v.Emoji = ws.Trigger.Reactions[0]
		}
		channels := ws.Channels
		if ws.AutoChannels {
			// This screen polls every few seconds, so it reads the stored
			// channel list and never asks the platform: asking on each poll
			// used up the calls that saving and deleting the test thread need.
			facts := a.directory(r.Context(), ws.ID)
			channels = append(channels, memberChannels(facts)...)
			if len(channels) == 0 && r.Method == "POST" && r.URL.Path == "/setup/post-test" {
				// The person asked for a test thread and no channel is known:
				// they may have just invited ChatKeeper, so read the list again.
				if reader := factReaderOf(running.Entry); reader != nil {
					ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
					_ = reader.Refresh(ctx, ws, a.factEnv(running.Entry), pluginapi.FactChannels)
					cancel()
					a.forgetFacts(ws.ID)
					facts = a.directory(r.Context(), ws.ID)
					channels = memberChannels(facts)
				}
			}
			if c, ok := capabilityOf(facts.Capabilities, "channels", pluginapi.CapabilityUnavailable); ok && len(channels) == 0 {
				v.NoChannel = c.Why
			}
		}
		channel := ""
		if len(channels) > 0 {
			channel = channels[0]
			v.Channel = channelLabel(running, channel)
		}
		if r.Method == "POST" && r.URL.Path == "/setup/post-test" && !z.TestPosted {
			if channel == "" {
				// Nothing on this screen picks a channel: say what is missing.
				pg.Error = "ChatKeeper still isn't in any channel. Add it to one, then try again."
			} else {
				e := core.Guard(r.Context(), 15*time.Second, func(c context.Context) error {
					return p.(pluginapi.SimpleSetup).PostTestThread(c, ws, pluginapi.Env{Credentials: z.Credentials, HTTP: a.opts.HTTP}, channel)
				})
				if e != nil {
					pg.Error = "Could not post a test thread. Check the channel and try again."
				} else {
					z.TestPosted = true
					v.Posted = true
				}
			}
		}
		for _, row := range a.recentRuns(r.Context(), running, 5) {
			item := simpleRun{Label: strings.Split(row.Label, " · ")[0], URL: row.URL, Channel: row.Channel, Root: row.Root, Pending: row.Pending, CanDeleteNow: row.CanDeleteNow}
			if title := a.rootTitle(r.Context(), running, pluginapi.Key{Channel: row.Channel, RootTS: row.Root}); title != "" {
				item.Label = title
			}
			var raw string
			if a.db.QueryRow("SELECT state FROM builtin_workflow_runs WHERE workspace=? AND channel=? AND root=?", ws.ID, row.Channel, row.Root).Scan(&raw) == nil {
				var state runState
				_ = json.Unmarshal([]byte(raw), &state)
				if d := state.Steps[stepDelete]; d != nil {
					switch d.Status {
					case statusDone:
						item.Delete = "Deleted ✓"
					case statusScheduled:
						seconds := max(int(time.Until(time.Unix(d.Due, 0)).Seconds()), 0)
						item.Delete = fmt.Sprintf("Deleting in %d:%02d", seconds/60, seconds%60)
					case statusSkipped:
						item.Delete = "Kept in " + p.Manifest().Name
					case statusFailed:
						item.Delete = "Could not delete. Your saved copy is safe."
					}
				}
			}
			v.Runs = append(v.Runs, item)
		}
		if !running.Runtime.Health().Realtime {
			v.Message = "React on the first message of the thread."
		}
	}
	a.render(w, pg)
}

// memberChannels lists the channels ChatKeeper is in, from a workspace's facts.
func memberChannels(facts pluginapi.WorkspaceFacts) []string {
	var out []string
	for _, ch := range facts.Channels {
		if ch.Group == "member" {
			out = append(out, ch.ID)
		}
	}
	return out
}
