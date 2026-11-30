package slack

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"github.com/coder/websocket"

	"time"
)

// SocketCheck performs one complete Socket Mode handshake.
func SocketCheck(ctx context.Context, c *Client, token string) (pluginapi.Check, bool) {
	check, _, ok := socketHandshake(ctx, c, token)
	return check, ok
}

// socketHandshake also returns the app id from hello's connection_info.
func socketHandshake(ctx context.Context, c *Client, token string) (pluginapi.Check, string, bool) {
	fail := func(detail string) (pluginapi.Check, string, bool) {
		return pluginapi.Check{Label: "Socket Mode", Detail: detail}, "", false
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	b, e := c.get(ctx, "POST", "https://slack.com/api/apps.connections.open", token, maxJSON, false)
	if e != nil {
		return fail("could not reach Slack")
	}
	doc, e := parse(b)
	var api apiError
	if errors.As(e, &api) {
		switch api.code {
		case "invalid_auth", "not_authed", "token_revoked", "token_expired", "account_inactive":
			return fail("Slack rejected the app-level token (" + api.code + "). It may have been revoked or mistyped: click Open Basic Information, generate a new token with " + AppTokenScope + " and paste it")
		case "not_allowed_token_type":
			return fail("this is not an app-level token; paste the token that starts with xapp- from Basic Information > App-Level Tokens")
		case "missing_scope":
			return fail("the token lacks " + AppTokenScope + ". Click Open Basic Information, open the token under App-Level Tokens, click Add Scope and choose " + AppTokenScope + " (or generate a new token with it)")
		case "ratelimited":
			return fail("Slack is rate limiting connections; wait a minute and test again")
		default:
			return fail("Slack refused the connection (" + api.code + "). Click Open Socket Mode and switch on Enable Socket Mode, then test again")
		}
	}
	if e != nil || SocketURL(str(doc["url"])) != nil {
		return fail("Slack returned an invalid Socket Mode address")
	}
	conn, _, e := websocket.Dial(ctx, str(doc["url"]), &websocket.DialOptions{HTTPClient: c.http})
	if e != nil {
		return fail("the Socket Mode websocket could not connect. Check that Enable Socket Mode is on and your network allows wss:// to slack.com")
	}
	defer conn.CloseNow()
	conn.SetReadLimit(1 << 20)
	_, raw, e := conn.Read(ctx)
	if e != nil {
		return fail("connected, but Slack sent no hello")
	}
	var hello struct {
		Type string `json:"type"`
		Info struct {
			AppID string `json:"app_id"`
		} `json:"connection_info"`
	}
	if json.Unmarshal(raw, &hello) != nil || hello.Type != "hello" {
		return fail("connected, but Slack did not confirm the session")
	}
	_ = conn.Close(websocket.StatusNormalClosure, "")
	appID := ""
	if appPattern.MatchString(hello.Info.AppID) {
		appID = hello.Info.AppID
	}
	return pluginapi.Check{Label: "Socket Mode", Detail: "connected (hello received)", OK: true}, appID, true
}
