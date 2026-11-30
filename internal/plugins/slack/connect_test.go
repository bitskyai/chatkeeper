package slack_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack"
	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

func TestConnectTokenLinesAndDeleteAccess(t *testing.T) {
	for _, role := range []string{"admin", "owner", "member", "missing", "revoked", "scope", "other"} {
		t.Run(role, func(t *testing.T) {
			f := slacktest.New(t)
			f.Overrides["auth.test"] = func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer xoxp-") {
					if role == "revoked" {
						fmt.Fprint(w, `{"ok":false,"error":"token_revoked"}`)
						return
					}
					scopes := "chat:write,users:read,channels:history,groups:history"
					if role == "scope" {
						scopes = "users:read"
					}
					w.Header().Set("X-OAuth-Scopes", scopes)
					team := "TFIXTURE"
					if role == "other" {
						team = "TOTHER"
					}
					fmt.Fprintf(w, `{"ok":true,"team":"Fixture","team_id":%q,"user_id":"UOWNER"}`, team)
					return
				}
				w.Header().Set("X-OAuth-Scopes", "channels:history,channels:read,groups:history,groups:read,reactions:read,files:read,users:read")
				fmt.Fprint(w, `{"ok":true,"team":"Fixture","team_id":"TFIXTURE","user_id":"UBOT","bot_id":"BFIXTURE"}`)
			}
			f.Overrides["users.info"] = func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"ok":true,"user":{"id":"UOWNER","name":"fixture","is_admin":%t,"is_owner":%t}}`, role == "admin", role == "owner")
			}
			token := "xoxp-synthetic"
			if role == "missing" {
				token = ""
			}
			env := pluginapi.Env{Credentials: pluginapi.Credentials{"bot_token": "xoxb-synthetic", "cleanup_token": token}, HTTP: f.Client()}
			access := (slack.Plugin{}).DeleteAccess(context.Background(), pluginapi.Workspace{Settings: pluginapi.Settings(`{"team_id":"TFIXTURE"}`)}, env, token)
			want := "none"
			if role == "admin" || role == "owner" {
				want = "all"
			}
			if role == "member" {
				want = "own"
			}
			if access.Level != want {
				t.Fatalf("want %s, got %+v", want, access)
			}
			res, err := step(t, "connect").Run(context.Background(), nil, nil, env)
			if err != nil {
				t.Fatal(err)
			}
			text := strings.Join(res.Messages, "\n")
			if !strings.Contains(text, "✓ Bot User OAuth Token · ChatKeeper in Fixture") {
				t.Fatal(text)
			}
			if want != "none" {
				line := "✓ User OAuth Token · You (fixture) · admin"
				if want == "own" {
					line = "✓ User OAuth Token · You (fixture) · not an admin\nYou're not a Slack admin, so Slack only lets ChatKeeper delete your own messages."
				}
				if !res.OK || !strings.Contains(text, line) {
					t.Fatal(text, res.OK)
				}
			} else if role != "missing" && res.OK {
				t.Fatal("bad user token passed")
			}
			if strings.Contains(text, token) && token != "" {
				t.Fatal("token leaked")
			}
		})
	}
}

func TestUserTokenCanBePastedBeforeBot(t *testing.T) {
	f := slacktest.New(t)
	f.Overrides["auth.test"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-OAuth-Scopes", "chat:write,users:read,channels:history,groups:history")
		fmt.Fprint(w, `{"ok":true,"team_id":"TFIXTURE","user_id":"UOWNER"}`)
	}
	f.Overrides["users.info"] = func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":true,"user":{"id":"UOWNER","name":"fixture","is_admin":true}}`)
	}
	res, err := step(t, "connect").Test(context.Background(), nil, json.RawMessage(`{"credential_key":"cleanup_token"}`), pluginapi.Env{Credentials: pluginapi.Credentials{"cleanup_token": "xoxp-synthetic"}, HTTP: f.Client()})
	if err != nil || res.OK || !strings.Contains(strings.Join(res.Messages, " "), "Kept. ChatKeeper checks it as soon as the Bot User OAuth Token is here.") {
		t.Fatal(res, err)
	}
	f.Overrides["auth.test"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-OAuth-Scopes", "channels:history,channels:read,groups:history,groups:read,reactions:read,files:read,users:read,chat:write")
		team := "TFIXTURE"
		if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer xoxp-") {
			team = "TOTHER"
		}
		fmt.Fprintf(w, `{"ok":true,"team":"Fixture","team_id":%q,"user_id":"UOWNER"}`, team)
	}
	env := pluginapi.Env{Credentials: pluginapi.Credentials{"bot_token": "xoxb-synthetic", "cleanup_token": "xoxp-synthetic"}, HTTP: f.Client()}
	res, err = step(t, "connect").Run(context.Background(), nil, nil, env)
	if err != nil || res.OK {
		t.Fatal("cross-workspace user token accepted on Continue", res, err)
	}
}

func TestConnectRechecksAppTokenBeforeContinue(t *testing.T) {
	f := slacktest.New(t)
	env := pluginapi.Env{Credentials: pluginapi.Credentials{"bot_token": "xoxb-synthetic", "app_token": "xapp-other"}, HTTP: f.Client()}
	f.Overrides["apps.connections.open"] = func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"ok":false,"error":"invalid_auth"}`) }
	res, err := step(t, "connect").Run(context.Background(), nil, nil, env)
	if err != nil || res.OK {
		t.Fatal("unverified app token accepted", err)
	}
}

func TestAppTokenBeforeBotWaitsForIdentity(t *testing.T) {
	f := slacktest.New(t)
	env := pluginapi.Env{Credentials: pluginapi.Credentials{"app_token": "xapp-synthetic"}, HTTP: f.Client()}
	input := json.RawMessage(`{"credential_key":"app_token"}`)
	result, err := step(t, "connect").Test(context.Background(), nil, input, env)
	if err != nil || result.OK || !strings.Contains(strings.Join(result.Messages, " "), "as soon as the Bot User OAuth Token is here") {
		t.Fatal("missing dependency not explained", result, err)
	}
	env.Credentials["bot_token"] = "xoxb-synthetic"
	result, err = step(t, "connect").Test(context.Background(), nil, input, env)
	if err != nil || !result.OK || !strings.Contains(strings.Join(result.Messages, " "), "✓ App-Level Token · Instant") {
		t.Fatal(result, err)
	}
}
