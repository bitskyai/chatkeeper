package slack

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"sync"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// Profile pictures are saved inside the thread when it is saved, so the saved
// copy shows faces without ever loading anything from Slack. A picture is
// display only: one that cannot be fetched is simply left out and the viewer
// shows the author's initials instead. No gap is recorded for it.

// maxAvatar bounds one picture; Slack's 72-pixel pictures are a few KB.
const maxAvatar = 512 << 10

// maxAvatars bounds the pictures fetched for one thread.
const maxAvatars = 50

// avatarHosts are the only places a picture is fetched from: Slack's own
// picture servers and Gravatar, which Slack uses for people without one.
// Tests replace it.
var avatarHosts = map[string]bool{"avatars.slack-edge.com": true, "ca.slack-edge.com": true, "a.slack-edge.com": true, "secure.gravatar.com": true}

// avatarAuthor matches the keys a picture is saved under: a person's id, or
// an app's bot id for posts without a person.
var avatarAuthor = regexp.MustCompile(`^[UWB][A-Z0-9]{2,}$`)

// avatarCache keeps recently fetched pictures by address, so saving many
// threads by the same people fetches each picture once.
var avatarCache = struct {
	sync.Mutex
	m map[string][]byte
}{m: map[string][]byte{}}

const maxAvatarCache = 512

// saveAvatars adds each author's picture to a thread being saved.
func saveAvatars(ctx context.Context, s *Session, v *pluginapi.Snapshot) {
	if s == nil || s.client == nil || v == nil {
		return
	}
	pictures := map[string]string{}
	for _, m := range v.Messages {
		key, address := avatarSource(m, v.Users)
		if key != "" && address != "" && pictures[key] == "" {
			pictures[key] = address
		}
	}
	keys := make([]string, 0, len(pictures))
	for k := range pictures {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) > maxAvatars {
		keys = keys[:maxAvatars]
	}
	for _, key := range keys {
		b := fetchAvatar(ctx, s.client.http, pictures[key])
		if b == nil {
			continue
		}
		sum := sha(b)
		p := "avatars/" + sum + ".img"
		if v.Blobs == nil {
			v.Blobs = map[string]pluginapi.Blob{}
		}
		v.Blobs[p] = blob(b)
		v.Manifest.Avatars = append(v.Manifest.Avatars, pluginapi.Avatar{User: key, Path: p, SHA256: sum})
	}
}

// avatarSource names whose picture a message shows and where Slack keeps it:
// the author's profile picture, or for an app's post the icon it was posted
// with, else the app's own icon.
func avatarSource(m pluginapi.Message, users map[string]pluginapi.Message) (string, string) {
	if uid := str(m["user"]); uid != "" {
		if !avatarAuthor.MatchString(uid) {
			return "", ""
		}
		user := users[uid]
		profile, _ := user["profile"].(map[string]any)
		if profile == nil {
			profile, _ = m["user_profile"].(map[string]any)
		}
		return uid, firstPicture(profile)
	}
	bot := str(m["bot_id"])
	if !avatarAuthor.MatchString(bot) {
		return "", ""
	}
	icons, _ := m["icons"].(map[string]any)
	if address := firstPicture(icons); address != "" {
		return bot, address
	}
	profile, _ := m["bot_profile"].(map[string]any)
	icons, _ = profile["icons"].(map[string]any)
	return bot, firstPicture(icons)
}

// firstPicture picks the picture closest to the size shown (36 pixels, drawn
// at twice that on sharp screens).
func firstPicture(m map[string]any) string {
	for _, k := range []string{"image_72", "image_48", "image_64", "image_96", "image_36", "image_192"} {
		if s := str(m[k]); avatarURL(s) {
			return s
		}
	}
	return ""
}

// avatarURL accepts a plain https address on one of avatarHosts.
func avatarURL(raw string) bool {
	u, e := url.Parse(raw)
	return e == nil && u.Scheme == "https" && u.User == nil && u.Port() == "" && avatarHosts[u.Hostname()]
}

// fetchAvatar downloads one picture without any token and returns it only
// when it is a PNG, JPEG, GIF or WebP image within maxAvatar; nil otherwise.
func fetchAvatar(ctx context.Context, client *http.Client, address string) []byte {
	avatarCache.Lock()
	cached, ok := avatarCache.m[address]
	avatarCache.Unlock()
	if ok {
		return cached
	}
	c := http.Client{Timeout: 15 * time.Second}
	if client != nil {
		c.Transport = client.Transport
	}
	c.Jar = nil
	c.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if len(via) > 3 || !avatarURL(r.URL.String()) {
			return http.ErrUseLastResponse
		}
		return nil
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if e != nil {
		return nil
	}
	req.Header.Set("User-Agent", "chatkeeper/0.1 (+https://github.com/bitskyai/chatkeeper)")
	res, e := c.Do(req)
	if e != nil {
		return nil
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil
	}
	b, e := io.ReadAll(io.LimitReader(res.Body, maxAvatar+1))
	if e != nil || len(b) == 0 || len(b) > maxAvatar || !pictureType(b) {
		return nil
	}
	avatarCache.Lock()
	if len(avatarCache.m) >= maxAvatarCache {
		avatarCache.m = map[string][]byte{}
	}
	avatarCache.m[address] = b
	avatarCache.Unlock()
	return b
}

// pictureType reports whether bytes are an image a browser shows safely.
func pictureType(b []byte) bool {
	switch http.DetectContentType(b) {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return true
	}
	return false
}
