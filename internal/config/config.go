// Package config loads strict YAML with neutral keys and registered plugin schemas.
// Credentials are resolved per workspace and are never part of serializable settings.
package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"go.yaml.in/yaml/v3"
	"io"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

var ErrConfig = errors.New("invalid configuration")

type Entry struct {
	Workspace   pluginapi.Workspace
	Plugin      pluginapi.Plugin
	Credentials pluginapi.Credentials
}
type Config struct {
	Workspaces []Entry
	Host       string
	Port       int
	// PublicURL is where people reach this ChatKeeper, when that differs
	// from the listener (a reverse proxy, a public host name). It has no
	// trailing slash.
	PublicURL string
	Token     pluginapi.Credentials
	TokenEnv  string
}

func (c *Config) Address() string { return net.JoinHostPort(c.Host, strconv.Itoa(c.Port)) }

var wsID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
var reactionName = regexp.MustCompile(`^[a-zA-Z0-9_+\-]{1,100}(::skin-tone-[2-6])?$`)
var envID = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func mapping(v any) (map[string]any, bool) { m, ok := v.(map[string]any); return m, ok }
func keys(m map[string]any, allowed ...string) bool {
	set := map[string]bool{}
	for _, k := range allowed {
		set[k] = true
	}
	for k := range m {
		if !set[k] {
			return false
		}
	}
	return true
}

// publicURL validates server.public_url: an http(s) URL with a host and an
// optional path, and nothing else. The result has no trailing slash.
func publicURL(raw string) (string, bool) {
	u, e := url.Parse(raw)
	if e != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(raw, " \t\r\n#") {
		return "", false
	}
	if p := u.Port(); p != "" {
		if n, e := strconv.Atoi(p); e != nil || n < 1 || n > 65535 {
			return "", false
		}
	} else if strings.HasSuffix(u.Host, ":") {
		return "", false
	}
	return strings.TrimRight(u.String(), "/"), true
}

func text(v any) string { s, _ := v.(string); return s }
func stringList(v any) ([]string, bool) {
	a, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := []string{}
	seen := map[string]bool{}
	for _, v := range a {
		s, ok := v.(string)
		if !ok || s == "" || seen[s] {
			return nil, false
		}
		seen[s] = true
		out = append(out, s)
	}
	return out, true
}
func seconds(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case float64:
		return x, !math.IsInf(x, 0) && !math.IsNaN(x)
	}
	return 0, false
}
func canonicalPath(p string) (string, error) {
	absolute, e := filepath.Abs(p)
	if e != nil {
		return "", e
	}
	resolved, e := filepath.EvalSymlinks(absolute)
	if e == nil {
		return resolved, nil
	}
	if !os.IsNotExist(e) {
		return "", e
	}
	parent := filepath.Dir(absolute)
	if parent == absolute {
		return "", e
	}
	resolved, e = canonicalPath(parent)
	if e != nil {
		return "", e
	}
	return filepath.Join(resolved, filepath.Base(absolute)), nil
}
func overlap(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+string(filepath.Separator)) || strings.HasPrefix(b, a+string(filepath.Separator))
}
func Load(name string, requireSecrets bool) (*Config, error) {
	return loadConfig(name, requireSecrets, os.Getenv, true)
}
func LoadWithResolver(name string, requireSecrets bool, resolve func(string) string) (*Config, error) {
	return loadConfig(name, requireSecrets, resolve, false)
}
func loadConfig(name string, requireSecrets bool, resolve func(string) string, requirePublicToken bool) (*Config, error) {
	f, e := os.Open(name)
	if e != nil {
		return nil, ErrConfig
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if e != nil || len(b) > 1<<20 {
		return nil, ErrConfig
	}
	d := yaml.NewDecoder(bytes.NewReader(b))
	var doc map[string]any
	if d.Decode(&doc) != nil || doc == nil || !keys(doc, "server", "workspaces") {
		return nil, ErrConfig
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return nil, ErrConfig
	}
	c := &Config{Host: "127.0.0.1", Port: 8787, Token: pluginapi.Credentials{}}
	server := map[string]any{}
	if v, has := doc["server"]; has {
		var ok bool
		server, ok = mapping(v)
		if !ok || !keys(server, "host", "port", "token_env", "public_url") {
			return nil, ErrConfig
		}
	}
	if v, has := server["host"]; has {
		c.Host = text(v)
		if c.Host == "" {
			return nil, ErrConfig
		}
	}
	if v, has := server["port"]; has {
		n, ok := v.(int)
		if !ok || n < 1 || n > 65535 {
			return nil, ErrConfig
		}
		c.Port = n
	}
	if v, has := server["public_url"]; has {
		u, ok := publicURL(text(v))
		if !ok {
			return nil, ErrConfig
		}
		c.PublicURL = u
	}
	tokenEnv := "CHATKEEPER_API_TOKEN"
	if v, has := server["token_env"]; has {
		tokenEnv = text(v)
		if !envID.MatchString(tokenEnv) {
			return nil, ErrConfig
		}
	}
	c.TokenEnv = tokenEnv
	if requireSecrets {
		token := os.Getenv(tokenEnv)
		if token == "" && tokenEnv == "CHATKEEPER_API_TOKEN" {
			token = os.Getenv("THREADKEEP_API_TOKEN")
		}
		if token != "" && !regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`).MatchString(token) {
			return nil, ErrConfig
		}
		c.Token["bearer"] = token
		if requirePublicToken && token == "" && !Loopback(c.Host) {
			return nil, ErrConfig
		}
	}
	items, ok := doc["workspaces"].([]any)
	if !ok || len(items) > 100 {
		return nil, ErrConfig
	}
	ids := map[string]bool{}
	byPlugin := map[string][]pluginapi.Settings{}
	for _, item := range items {
		raw, ok := mapping(item)
		if !ok {
			return nil, ErrConfig
		}
		wid := text(raw["id"])
		if !wsID.MatchString(wid) || ids[wid] || wid == "api" || wid == "healthz" || wid == "mcp" || wid == "view" {
			return nil, ErrConfig
		}
		ids[wid] = true
		platform := text(raw["platform"])
		var p pluginapi.Plugin
		if platform == "" {
			p, ok = pluginapi.Legacy()
		} else {
			p, ok = pluginapi.Lookup(platform)
		}
		if !ok {
			return nil, ErrConfig
		}
		manifest, e := core.Call(context.Background(), 10*time.Second, func(context.Context) (pluginapi.Manifest, error) { return p.Manifest(), nil })
		if e != nil || manifest.APIVersion != pluginapi.APIVersion {
			return nil, ErrConfig
		}
		platform = manifest.ID
		schema, e := core.Call(context.Background(), 10*time.Second, func(context.Context) (json.RawMessage, error) { return p.ConfigSchema(), nil })
		if e != nil {
			return nil, ErrConfig
		}
		credSchema, e := core.Call(context.Background(), 10*time.Second, func(context.Context) (json.RawMessage, error) { return p.CredentialSchema(), nil })
		if e != nil {
			return nil, ErrConfig
		}
		var sch, cs struct {
			Properties map[string]map[string]any `json:"properties"`
			Required   []string                  `json:"required"`
		}
		if json.Unmarshal(schema, &sch) != nil || json.Unmarshal(credSchema, &cs) != nil {
			return nil, ErrConfig
		}
		allowed := []string{"id", "platform", "channels", "storage", "trigger", "poll_interval", "cleanup", "workflow_steps", "export_dir", "workflow"}
		for key := range sch.Properties {
			allowed = append(allowed, key)
		}
		for key := range cs.Properties {
			allowed = append(allowed, key+"_env")
		}
		if !keys(raw, allowed...) {
			return nil, ErrConfig
		}
		ws := pluginapi.Workspace{ID: wid, Platform: platform, PollInterval: 120 * time.Second, Cleanup: pluginapi.CleanupPolicy{MinAge: 24 * time.Hour, TokenEnv: "CHATKEEPER_CLEANUP_TOKEN"}, AutoChannels: true, Trigger: pluginapi.Trigger{Reactions: append([]string{}, manifest.DefaultReactions...), Who: "any"}}
		if v, has := raw["channels"]; has && v != "auto" {
			chs, ok := stringList(v)
			if !ok || len(chs) == 0 {
				return nil, ErrConfig
			}
			ws.AutoChannels = false
			ws.Channels = chs
		}
		if v, has := raw["poll_interval"]; has {
			n, ok := seconds(v)
			if !ok || n <= 0 || n > float64(math.MaxInt64)/float64(time.Second) {
				return nil, ErrConfig
			}
			ws.PollInterval = time.Duration(n * float64(time.Second))
		}
		if v, has := raw["trigger"]; has {
			t, ok := mapping(v)
			if !ok || !keys(t, "reactions", "who", "owners", "match") {
				return nil, ErrConfig
			}
			if v, has := t["reactions"]; has {
				ws.Trigger.Reactions, ok = stringList(v)
				if !ok || len(ws.Trigger.Reactions) == 0 {
					return nil, ErrConfig
				}
			}
			if v, has := t["who"]; has {
				ws.Trigger.Who = text(v)
			}
			if ws.Trigger.Who != "any" && ws.Trigger.Who != "owner" {
				return nil, ErrConfig
			}
			if v, has := t["match"]; has {
				ws.Trigger.Match = text(v)
				if ws.Trigger.Match != "any" && ws.Trigger.Match != "all" {
					return nil, ErrConfig
				}
			}
			if v, has := t["owners"]; has {
				ws.Trigger.Owners, ok = stringList(v)
				if !ok {
					return nil, ErrConfig
				}
			}
			if ws.Trigger.Who == "owner" && len(ws.Trigger.Owners) == 0 {
				return nil, ErrConfig
			}
		}
		store, ok := mapping(raw["storage"])
		if !ok || !keys(store, "type", "path") {
			return nil, ErrConfig
		}
		if kind, has := store["type"]; has && kind != "folder" {
			return nil, ErrConfig
		}
		location := text(store["path"])
		if location == "" {
			return nil, ErrConfig
		}
		if !filepath.IsAbs(location) {
			location = filepath.Join(filepath.Dir(name), location)
		}
		location, e = canonicalPath(location)
		if e != nil {
			return nil, ErrConfig
		}
		for _, prior := range c.Workspaces {
			if overlap(prior.Workspace.Storage, location) {
				return nil, ErrConfig
			}
		}
		ws.Storage = location
		if v, has := raw["workflow_steps"]; has {
			b, ok := v.(bool)
			if !ok {
				return nil, ErrConfig
			}
			ws.WorkflowSteps = b
		}
		if v, has := raw["export_dir"]; has {
			dir, ok := v.(string)
			if !ok || !filepath.IsAbs(dir) || strings.ContainsRune(dir, 0) {
				return nil, ErrConfig
			}
			ws.ExportDir = filepath.Clean(dir)
		}
		if v, has := raw["cleanup"]; has {
			cleanup, ok := mapping(v)
			if !ok || !keys(cleanup, "enabled", "token_env", "allow_others", "min_age_hours", "buffer_max_age_seconds", "own_only", "delete_own_posts", "allow_zero_age", "approval", "scope", "every_hours", "schedule_since") {
				return nil, ErrConfig
			}
			if v, has := cleanup["approval"]; has {
				b, _ := json.Marshal(v)
				var t pluginapi.Trigger
				var fields map[string]any
				if json.Unmarshal(b, &t) != nil || json.Unmarshal(b, &fields) != nil || !keys(fields, "who", "owners", "reactions", "match") || t.Who != "owner" || t.Match != "" && t.Match != "any" && t.Match != "all" {
					return nil, ErrConfig
				}
				ws.Cleanup.Approval = &t
			}
			if v, has := cleanup["scope"]; has {
				if v != "thread" && v != "messages" {
					return nil, ErrConfig
				}
				ws.Cleanup.Scope = text(v)
			}
			if v, has := cleanup["schedule_since"]; has {
				var err error
				ws.Cleanup.ScheduleSince, err = time.Parse(time.RFC3339Nano, text(v))
				if err != nil {
					return nil, ErrConfig
				}
			}
			if v, has := cleanup["every_hours"]; has {
				n, ok := seconds(v)
				if !ok || n < 0 || n > 1000000 || n > 0 && n < 1 {
					return nil, ErrConfig
				}
				ws.Cleanup.Every = time.Duration(n * float64(time.Hour))
			}
			for _, k := range []string{"enabled", "allow_others", "own_only", "delete_own_posts", "allow_zero_age"} {
				if v, has := cleanup[k]; has {
					b, ok := v.(bool)
					if !ok {
						return nil, ErrConfig
					}
					switch k {
					case "enabled":
						ws.Cleanup.Enabled = b
					case "allow_others":
						ws.Cleanup.AllowOthers = b
					case "own_only":
						ws.Cleanup.OwnOnly = b
					case "delete_own_posts":
						ws.Cleanup.DeleteOwnPosts = b
					}
				}
			}
			for _, k := range []string{"min_age_hours", "buffer_max_age_seconds"} {
				if v, has := cleanup[k]; has {
					n, ok := seconds(v)
					if !ok || n < 0 || n > 1000000 || n == 0 && (k == "buffer_max_age_seconds" || cleanup["allow_zero_age"] != true) {
						return nil, ErrConfig
					}
					if k == "min_age_hours" {
						ws.Cleanup.MinAge = time.Duration(n * float64(time.Hour))
						if ws.Cleanup.MinAge == 0 && cleanup["allow_zero_age"] != true {
							return nil, ErrConfig
						}
					}
				}
			}
			if v, has := cleanup["token_env"]; has {
				if !envID.MatchString(text(v)) {
					return nil, ErrConfig
				}
				ws.Cleanup.TokenEnv = text(v)
			}
		}
		_, legacy := raw["workflow_steps"]
		if e := parseWorkflow(raw["workflow"], &ws, legacy); e != nil {
			return nil, ErrConfig
		}
		creds := pluginapi.Credentials{}

		for k, property := range cs.Properties {
			env := text(property["x-env-default"])
			if v, has := raw[k+"_env"]; has {
				env = text(v)
			}
			if !envID.MatchString(env) {
				return nil, ErrConfig
			}
			if requireSecrets {
				creds[k] = resolve(env)
			}
		}
		if requireSecrets {
			for _, required := range cs.Required {
				if creds[required] == "" {
					return nil, ErrConfig
				}
			}
		}
		// Credential references remain settings; secret values do not.
		encoded, e := json.Marshal(raw)
		if e != nil {
			return nil, ErrConfig
		}
		settings, e := core.Call(context.Background(), 10*time.Second, func(ctx context.Context) (pluginapi.Settings, error) { return p.ParseWorkspace(ctx, encoded, creds) })
		if e != nil {
			return nil, ErrConfig
		}
		ws.Settings = settings
		byPlugin[platform] = append(byPlugin[platform], settings)
		c.Workspaces = append(c.Workspaces, Entry{Workspace: ws, Plugin: p, Credentials: creds})
	}
	for id, settings := range byPlugin {
		p, _ := pluginapi.Lookup(id)
		if core.Guard(context.Background(), 10*time.Second, func(ctx context.Context) error { return p.ValidateWorkspaces(ctx, settings) }) != nil {
			return nil, ErrConfig
		}
	}
	return c, nil
}

// Loopback accepts only literal loopback addresses; DNS names can resolve elsewhere.
func Loopback(host string) bool {
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// WorkflowFormats maps accepted save-file format names to canonical ones.
var WorkflowFormats = map[string]string{"json": pluginapi.FormatJSON, "markdown": pluginapi.FormatMarkdown, "md": pluginapi.FormatMarkdown, "text": pluginapi.FormatText, "txt": pluginapi.FormatText}

// MaxUndoMinutes bounds the built-in delete step's undo window.
const MaxUndoMinutes = 1440

// DefaultUndo is the built-in delete step's undo window when unset.
const DefaultUndo = 10 * time.Minute

// ValidFolderTemplate reports whether a save-file subfolder template is
// relative, bounded and free of parent references.
func ValidFolderTemplate(t string) bool {
	if t == "" {
		return true
	}
	if len(t) > 200 || strings.ContainsAny(t, "\x00:") || strings.HasPrefix(t, "/") || strings.HasPrefix(t, "\\") || filepath.IsAbs(t) || filepath.VolumeName(t) != "" {
		return false
	}
	parts := strings.FieldsFunc(t, func(r rune) bool { return r == '/' || r == '\\' })
	if len(parts) > 4 {
		return false
	}
	for _, p := range parts {
		if strings.TrimSpace(p) == ".." || strings.TrimSpace(p) == "." {
			return false
		}
	}
	return true
}

// parseWorkflow reads the built-in workflow settings. legacy reports whether
// the workspace sets workflow_steps, which must agree with mode.
func parseWorkflow(v any, ws *pluginapi.Workspace, legacy bool) error {
	wf := pluginapi.BuiltinWorkflow{Mode: pluginapi.WorkflowBuiltin, SaveFile: pluginapi.SaveFileStep{Format: pluginapi.FormatMarkdown}, Delete: pluginapi.DeleteStep{Undo: DefaultUndo}}
	if ws.WorkflowSteps {
		wf.Mode = pluginapi.WorkflowBuilder
	}
	if v != nil {
		m, ok := mapping(v)
		if !ok || !keys(m, "mode", "save", "save_file", "notify", "delete", "steps_off") {
			return ErrConfig
		}
		if mode, has := m["mode"]; has {
			wf.Mode = text(mode)
			if wf.Mode != pluginapi.WorkflowBuiltin && wf.Mode != pluginapi.WorkflowBuilder {
				return ErrConfig
			}
			// The automation steps may run beside the rule, but steps
			// instead of the rule need them on.
			if legacy && !ws.WorkflowSteps && wf.Mode == pluginapi.WorkflowBuilder {
				return ErrConfig
			}
		}
		flag := func(m map[string]any, k string, dst *bool) error {
			if v, has := m[k]; has {
				b, ok := v.(bool)
				if !ok {
					return ErrConfig
				}
				*dst = b
			}
			return nil
		}
		if flag(m, "steps_off", &wf.StepsOff) != nil {
			return ErrConfig
		}
		if v, has := m["save"]; has {
			save, ok := mapping(v)
			on := true
			if !ok || !keys(save, "enabled") || flag(save, "enabled", &on) != nil {
				return ErrConfig
			}
			wf.SaveOff = !on
		}
		if v, has := m["save_file"]; has {
			sf, ok := mapping(v)
			if !ok || !keys(sf, "enabled", "format", "folder") || flag(sf, "enabled", &wf.SaveFile.Enabled) != nil {
				return ErrConfig
			}
			if f, has := sf["format"]; has {
				wf.SaveFile.Format, ok = WorkflowFormats[strings.ToLower(text(f))]
				if !ok {
					return ErrConfig
				}
			}
			if f, has := sf["folder"]; has {
				s, ok := f.(string)
				if !ok || !ValidFolderTemplate(s) {
					return ErrConfig
				}
				wf.SaveFile.Folder = s
			}
		}
		if v, has := m["notify"]; has {
			n, ok := mapping(v)
			if !ok || !keys(n, "enabled", "reaction", "reply") || flag(n, "enabled", &wf.Notify.Enabled) != nil || flag(n, "reply", &wf.Notify.Reply) != nil {
				return ErrConfig
			}
			if r, has := n["reaction"]; has {
				s, ok := r.(string)
				if !ok || s != "" && !reactionName.MatchString(s) {
					return ErrConfig
				}
				wf.Notify.Reaction = s
			}
		}
		if v, has := m["delete"]; has {
			d, ok := mapping(v)
			if !ok || !keys(d, "enabled", "undo_minutes", "marker", "in_thread") || flag(d, "enabled", &wf.Delete.Enabled) != nil || flag(d, "in_thread", &wf.Delete.InThread) != nil {
				return ErrConfig
			}
			if r, has := d["marker"]; has {
				s, ok := r.(string)
				if !ok || s != "" && !reactionName.MatchString(s) {
					return ErrConfig
				}
				wf.Delete.Marker = s
			}
			if u, has := d["undo_minutes"]; has {
				n, ok := seconds(u)
				if !ok || n < 0 || n > MaxUndoMinutes {
					return ErrConfig
				}
				wf.Delete.Undo = time.Duration(n * float64(time.Minute))
			}
		}
	}
	if r := wf.Notify.Reaction; r != "" {
		if slices.Contains(ws.Trigger.Reactions, r) || slices.Contains(ws.CleanupApproval().Reactions, r) {
			return ErrConfig
		}
	}
	// The marker is the host's own reaction: it must never trigger, approve
	// or be mistaken for the notify reaction.
	if r := wf.Delete.Marker; r != "" {
		if slices.Contains(ws.Trigger.Reactions, r) || slices.Contains(ws.CleanupApproval().Reactions, r) || r == wf.Notify.Reaction {
			return ErrConfig
		}
	}
	if wf.Notify.Enabled && wf.Notify.Reply && wf.Delete.Enabled {
		return ErrConfig
	}
	// Every other step acts on the saved copy: with Save off none may be
	// on, and nothing may delete.
	if wf.SaveOff && (wf.SaveFile.Enabled || wf.Notify.Enabled || wf.Delete.Enabled || ws.Cleanup.Enabled) {
		return ErrConfig
	}
	ws.Workflow = wf
	ws.WorkflowSteps = ws.WorkflowSteps || wf.Mode == pluginapi.WorkflowBuilder
	return nil
}
