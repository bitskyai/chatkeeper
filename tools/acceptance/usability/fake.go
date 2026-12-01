//go:build !noslack

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Arrange a mutable four-author-capable fixture on top of the shipped fake.
// The observer has a separate identity and sees the same server-side state.
func (h *harness) configureFake() {
	var mu sync.Mutex
	threads := map[string][]map[string]any{}
	reactions := map[string]map[string][]string{}
	// posted is the channel each thread was posted in.
	posted := map[string]string{}
	counter := 0
	epoch := time.Now().Unix()
	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	ownerToken, memberToken, botToken, observerToken := h.user, h.second, h.bot, h.independent
	who := func(r *http.Request) string {
		switch strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ") {
		case botToken:
			return "UBOT"
		case memberToken:
			return "UMEMBER"
		case observerToken:
			return "UOBSERVER"
		case ownerToken:
			return "UOWNER"
		default:
			return "UUNKNOWN"
		}
	}
	h.fake.Overrides["auth.test"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-OAuth-Scopes", "channels:history,channels:read,channels:join,groups:history,groups:read,reactions:read,reactions:write,files:read,users:read,emoji:read,chat:write")
		v := map[string]any{"ok": true, "team": "Fixture", "team_id": "TFIXTURE", "user_id": who(r), "user": "fixture"}
		if who(r) == "UBOT" {
			v["bot_id"] = "BFIXTURE"
		}
		reply(w, v)
	}
	h.fake.Overrides["users.info"] = func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("user")
		reply(w, map[string]any{"ok": true, "user": map[string]any{"id": id, "name": "Fixture member", "is_admin": id == "UOWNER", "profile": map[string]string{"display_name": "Fixture member"}}})
	}
	members := map[string]bool{"CFIXTURE": true, "COTHER": false}
	h.fake.Overrides["conversations.list"] = func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		reply(w, map[string]any{"ok": true, "channels": []any{map[string]any{"id": "CFIXTURE", "name": "fixture", "is_member": members["CFIXTURE"]}, map[string]any{"id": "COTHER", "name": "other-channel", "is_member": members["COTHER"]}}})
	}
	h.fake.Overrides["conversations.join"] = func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var args map[string]string
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		args, _ = decodeArgs(body, r.Header.Get("Content-Type"))
		members[args["channel"]] = true
		reply(w, map[string]any{"ok": true, "channel": map[string]any{"id": args["channel"], "is_member": true}})
	}
	h.fake.Overrides["conversations.info"] = func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		id := r.URL.Query().Get("channel")
		reply(w, map[string]any{"ok": true, "channel": map[string]any{"id": id, "name": "fixture", "is_member": members[id]}})
	}
	h.fake.Overrides["users.list"] = func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"ok": true, "members": []any{map[string]any{"id": "UOWNER", "name": "Fixture owner", "is_admin": true}, map[string]any{"id": "UMEMBER", "name": "Fixture member", "is_admin": false}}})
	}

	for _, method := range []string{"chat.postMessage", "chat.delete", "reactions.add", "reactions.remove", "reactions.get", "conversations.replies", "conversations.history"} {
		h.fake.Overrides[method] = func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			args := map[string]string{}
			if r.Method == "POST" {
				body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
				args, _ = decodeArgs(body, r.Header.Get("Content-Type"))
			} else {
				for k, v := range r.URL.Query() {
					args[k] = v[0]
				}
			}
			out := map[string]any{"ok": true}
			// A thread is in the channel it was posted in and in no other:
			// a second channel of the workflow does not show the first
			// one's threads.
			in := func(root string) bool { return args["channel"] == "" || posted[root] == args["channel"] }
			root := args["ts"]
			if root == "" {
				root = args["timestamp"]
			}
			switch strings.TrimPrefix(r.URL.Path, "/api/") {
			case "chat.postMessage":
				counter++
				// Slack timestamps are post times; a future one would never reach
				// any delete age, so count up from when the fake started.
				ts := fmt.Sprintf("%d.%06d", epoch, counter)
				root = args["thread_ts"]
				if root == "" {
					root = ts
				}
				m := map[string]any{"ts": ts, "user": who(r), "text": args["text"], "thread_ts": root}
				if posted[root] == "" {
					posted[root] = args["channel"]
				}
				threads[root] = append(threads[root], m)
				out["ts"] = ts
				out["channel"] = h.channel
			case "chat.delete":
				// Slack echoes the deleted message's channel and ts; the app checks both.
				out["channel"] = args["channel"]
				out["ts"] = args["ts"]
				for k, ms := range threads {
					for i, m := range ms {
						if m["ts"] == args["ts"] {
							threads[k] = append(ms[:i], ms[i+1:]...)
							break
						}
					}
				}
			case "reactions.add":
				if reactions[root] == nil {
					reactions[root] = map[string][]string{}
				}
				name := args["name"]
				reactions[root][name] = append(reactions[root][name], who(r))
			case "reactions.remove":
				name := args["name"]
				users := reactions[root][name]
				for i, u := range users {
					if u == who(r) {
						reactions[root][name] = append(users[:i], users[i+1:]...)
						break
					}
				}
			case "conversations.replies":
				if len(threads[root]) == 0 || !in(root) {
					out["ok"] = false
					out["error"] = "thread_not_found"
				} else {
					out["messages"] = withReactions(threads[root], reactions[root])
				}
			case "conversations.history":
				ms := []map[string]any{}
				for k, v := range threads {
					if len(v) > 0 && in(k) {
						ms = append(ms, withReactions(v, reactions[k])[0])
					}
				}
				out["messages"] = ms
			case "reactions.get":
				ms := withReactions(threads[root], reactions[root])
				if len(ms) > 0 && in(root) {
					// Slack's reactions.get names the item type and channel; the app checks both.
					out["type"] = "message"
					out["channel"] = args["channel"]
					out["message"] = ms[0]
				} else {
					out["ok"] = false
					out["error"] = "message_not_found"
				}
			}
			reply(w, out)
			if strings.TrimPrefix(r.URL.Path, "/api/") == "reactions.add" || strings.TrimPrefix(r.URL.Path, "/api/") == "reactions.remove" {
				typ := "reaction_added"
				if strings.HasSuffix(r.URL.Path, "remove") {
					typ = "reaction_removed"
				}
				go h.fake.Emit("TFIXTURE", map[string]any{"type": typ, "user": who(r), "reaction": args["name"], "item": map[string]any{"type": "message", "channel": h.channel, "ts": root}})
			}
		}
	}
}
func withReactions(ms []map[string]any, rs map[string][]string) []map[string]any {
	out := make([]map[string]any, len(ms))
	for i, m := range ms {
		c := map[string]any{}
		for k, v := range m {
			c[k] = v
		}
		out[i] = c
	}
	if len(out) > 0 {
		out[0]["reply_count"] = len(out) - 1
		r := []map[string]any{}
		for name, users := range rs {
			if len(users) > 0 {
				r = append(r, map[string]any{"name": name, "users": users, "count": len(users)})
			}
		}
		out[0]["reactions"] = r
	}
	return out
}
