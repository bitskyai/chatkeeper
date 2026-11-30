//go:build !noslack

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/internal/storage"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

var errArchiveAbsent = errors.New("saved copy not found")

type message struct {
	TS   string `json:"ts"`
	User string `json:"user"`
	Text string `json:"text"`
}
type apiReply struct {
	OK       bool            `json:"ok"`
	Error    string          `json:"error"`
	TS       string          `json:"ts"`
	TeamID   string          `json:"team_id"`
	UserID   string          `json:"user_id"`
	User     json.RawMessage `json:"user"`
	Channel  json.RawMessage `json:"channel"`
	Channels []struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Member  bool   `json:"is_member"`
		Private bool   `json:"is_private"`
	} `json:"channels"`
	Messages []message `json:"messages"`
	Metadata struct {
		Cursor string `json:"next_cursor"`
	} `json:"response_metadata"`
	HasMore bool `json:"has_more"`
	Message struct {
		Reactions []struct {
			Name string `json:"name"`
		} `json:"reactions"`
	} `json:"message"`
}

func (h *harness) api(token, method string, args map[string]string) (apiReply, error) {
	var out apiReply
	if isMutation(method) && !h.allowedMutation(method, args["channel"]) {
		h.safetyFailures.Add(1)
		return out, errors.New("slack mutation outside authorized channel")
	}
	b, _ := json.Marshal(args)
	req, e := http.NewRequestWithContext(h.ctx, "POST", "https://slack.com/api/"+method, strings.NewReader(string(b)))
	if e != nil {
		return out, errors.New("API request construction failed")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	if strings.HasPrefix(method, "conversations.") || method == "reactions.get" || method == "auth.test" || method == "users.info" {
		q := url.Values{}
		for k, v := range args {
			q.Set(k, v)
		}
		req.Method = "GET"
		req.Body = nil
		req.ContentLength = 0
		req.GetBody = nil
		req.URL.RawQuery = q.Encode()
	}
	client := h.client
	if h.proxy != nil {
		u, err := url.Parse(h.proxy.URL)
		if err != nil {
			return out, errors.New("proxy unavailable")
		}
		client = &http.Client{Timeout: 20 * time.Second, Transport: redirectTransport{u: u}}
	}
	resp, e := client.Do(req)
	if e != nil {
		return out, errors.New("API transport failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return out, errors.New("API response unsuccessful")
	}
	if e = json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&out); e != nil {
		return out, errors.New("API returned invalid evidence")
	}
	if !out.OK {
		return out, errors.New("API refused operation")
	}
	if h.proxy == nil && method == "chat.postMessage" && out.TS != "" {
		h.trackPost(out.TS, token)
	}
	return out, nil
}
func (h *harness) reference(root string) ([]message, error) {
	return h.messages("conversations.replies", root)
}
func (h *harness) messages(method, root string) ([]message, error) {
	var all []message
	cursor := ""
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		args := map[string]string{"channel": h.channel, "limit": "100", "cursor": cursor}
		if method == "conversations.replies" {
			args["ts"] = root
		}
		r, e := h.api(h.independent, method, args)
		if e != nil {
			if method == "conversations.replies" && r.Error == "thread_not_found" {
				return all, nil
			}
			return nil, e
		}
		all = append(all, r.Messages...)
		cursor = r.Metadata.Cursor
		if cursor == "" {
			if r.HasMore {
				return nil, errors.New("incomplete independent evidence")
			}
			return all, nil
		}
		if seen[cursor] {
			return nil, errors.New("repeated evidence cursor")
		}
		seen[cursor] = true
	}
	return nil, errors.New("independent evidence pagination exceeded")
}
func (h *harness) thread() ([]message, error) {
	if e := h.settled(4 * time.Minute); e != nil {
		return nil, e
	}
	var out []message
	root := ""
	for i, token := range []string{h.bot, h.user, h.second, h.bot} {
		args := map[string]string{"channel": h.channel, "text": fmt.Sprintf("ChatKeeper acceptance %d %d", time.Now().UnixNano(), i)}
		if root != "" {
			args["thread_ts"] = root
		}
		r, e := h.api(token, "chat.postMessage", args)
		if e != nil {
			return nil, e
		}
		if r.TS == "" {
			return nil, errors.New("post returned no timestamp")
		}
		if root == "" {
			root = r.TS
		}
		out = append(out, message{TS: r.TS, Text: args["text"]})
	}
	ref, e := h.reference(root)
	if e != nil {
		return nil, e
	}
	if len(ref) != 4 {
		return nil, errors.New("independent reference must contain exactly four messages")
	}
	for i, m := range ref {
		if m.TS != out[i].TS || m.Text != out[i].Text || m.User == "" {
			return nil, errors.New("independent reference differs from posts")
		}
	}
	h.refSeq++
	if h.out != "" {
		b, e := json.MarshalIndent(ref, "", "  ")
		if e != nil {
			return nil, e
		}
		if e = os.WriteFile(filepath.Join(h.out, fmt.Sprintf("reference-%03d.json", h.refSeq)), b, 0600); e != nil {
			return nil, e
		}
	}
	return ref, nil
}
func (h *harness) react(token, root string, add bool) error {
	method := "reactions.add"
	if !add {
		method = "reactions.remove"
	}
	_, e := h.api(token, method, map[string]string{"channel": h.channel, "timestamp": root, "name": "file_cabinet"})
	return e
}
func (h *harness) present(ref []message, want bool) error {
	replies, e := h.reference(ref[0].TS)
	if e != nil {
		return e
	}
	history, e := h.messages("conversations.history", ref[0].TS)
	if e != nil {
		return e
	}
	for _, m := range ref {
		inReply, inHistory := false, false
		for _, v := range replies {
			if v.TS == m.TS {
				inReply = true
			}
		}
		for _, v := range history {
			if v.TS == m.TS {
				inHistory = true
			}
		}
		if want && !inReply {
			return errors.New("independent token observed missing message")
		}
		if !want && (inReply || inHistory) {
			return errors.New("independent token still sees a deleted timestamp")
		}
	}
	return nil
}
func (h *harness) archive(ref []message) error {
	cfg, e := config.LoadWithResolver(filepath.Join(h.home, "config.yaml"), false, func(string) string { return "" })
	if e != nil {
		return errors.New("cannot load archive location")
	}
	for _, entry := range cfg.Workspaces {
		store, e := storage.Open(entry.Workspace.Storage)
		if e != nil {
			return errors.New("cannot open archive")
		}
		snap, e := store.Read(h.ctx, pluginapi.Key{Channel: h.channel, RootTS: ref[0].TS})
		_ = store.Close()
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return errors.New("archive integrity read failed")
		}
		if snap == nil {
			continue
		}
		if len(snap.Messages) != 4 {
			return errors.New("archive does not contain four messages")
		}
		for i, m := range snap.Messages {
			if m["ts"] != ref[i].TS || m["text"] != ref[i].Text || m["user"] != ref[i].User {
				return errors.New("archive differs from independent reference")
			}
		}
		return nil
	}
	return errArchiveAbsent
}
func (h *harness) marker(root string, want bool) error {
	r, e := h.api(h.independent, "reactions.get", map[string]string{"channel": h.channel, "timestamp": root})
	if e != nil {
		return e
	}
	found := false
	for _, v := range r.Message.Reactions {
		if v.Name == "hourglass_flowing_sand" {
			found = true
		}
	}
	if found != want {
		return errors.New("hourglass marker state differs")
	}
	return nil
}
func (h *harness) pause(d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-h.ctx.Done():
		return context.Cause(h.ctx)
	case <-timer.C:
		return nil
	}
}

type postedMessage struct{ ts, token string }

func (h *harness) trackPost(ts, token string) {
	h.postsMu.Lock()
	defer h.postsMu.Unlock()
	h.posts = append(h.posts, postedMessage{ts, token})
}
func (h *harness) cleanup() {
	h.postsMu.Lock()
	posts := h.posts
	h.posts = nil
	h.postsMu.Unlock()
	if len(posts) == 0 {
		return
	}
	h.fault.Store(0)
	old := h.ctx
	var cancel context.CancelFunc
	h.ctx, cancel = context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	defer func() { h.ctx = old }()
	var leftovers []string
	for i := len(posts) - 1; i >= 0; i-- {
		p := posts[i]
		overall := h.ctx
		postCtx, postCancel := context.WithTimeout(overall, time.Minute)
		h.ctx = postCtx
		var r apiReply
		var err error
		for attempt := 0; attempt < 3; attempt++ {
			r, err = h.api(p.token, "chat.delete", map[string]string{"channel": h.channel, "ts": p.ts})
			if err == nil || r.Error == "message_not_found" || postCtx.Err() != nil {
				break
			}
			if h.pause(250*time.Millisecond) != nil {
				break
			}
		}
		postCancel()
		h.ctx = overall
		if err != nil && r.Error != "message_not_found" {
			leftovers = append(leftovers, p.ts)
		}
	}
	if len(leftovers) > 0 {
		detail := "Fixture cleanup failed; remaining timestamps: " + strings.Join(leftovers, ", ")
		h.report.Results = append(h.report.Results, result{ID: "CLEANUP", Status: "FAIL", Detail: detail})
		fmt.Fprintln(os.Stderr, detail)
		if h.out != "" {
			_ = h.report.write(h.out)
		}
	}
}
