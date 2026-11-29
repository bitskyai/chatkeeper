package web

import (
	"context"
	"encoding/json"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestSortPastedCredentials(t *testing.T) {
	slots := []pluginapi.CredentialSlot{{Key: "reader", Prefix: "read-"}, {Key: "writer", Prefix: "write-"}}
	got, err := sortPastedCredentials("write-synthetic\nread-synthetic", slots)
	if err != nil || got["reader"] != "read-synthetic" || got["writer"] != "write-synthetic" {
		t.Fatal("tokens not sorted")
	}
	for _, in := range []string{"", "unknown-synthetic", "read-a read-b", "read-"} {
		if _, err := sortPastedCredentials(in, slots); err == nil {
			t.Errorf("accepted invalid/ambiguous input")
		}
	}
}

func TestSortPastedCredentialsFromPageText(t *testing.T) {
	slots := []pluginapi.CredentialSlot{{Key: "bot", Prefix: "xoxb-"}, {Key: "user", Prefix: "xoxp-"}, {Key: "app", Prefix: "xapp-"}}
	for _, input := range []string{
		"User OAuth Token: (xoxp-synthetic)",
		"OAuth & Permissions\nUser OAuth Token\nxoxp-synthetic\nBot User OAuth Token\nxoxb-synthetic\nApp Token: xapp-synthetic.",
		"xapp-synthetic, xoxb-synthetic; xoxp-synthetic xoxp-synthetic",
	} {
		got, err := sortPastedCredentials(input, slots)
		if err != nil || got["user"] != "xoxp-synthetic" || (strings.Contains(input, "xoxb-synthetic") && got["bot"] != "xoxb-synthetic") || (strings.Contains(input, "xapp-synthetic") && got["app"] != "xapp-synthetic") {
			t.Fatalf("page paste: %v %v", got, err)
		}
	}
	if _, err := sortPastedCredentials("User xoxp-one and xoxp-two", slots); err == nil {
		t.Fatal("conflicting tokens accepted")
	}
}

func TestPasteNewerCheckWins(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	step := pluginapi.SetupStep{CredentialSlots: []pluginapi.CredentialSlot{{Key: "reader", Prefix: "read-"}}, Test: func(_ context.Context, _ pluginapi.SetupState, _ json.RawMessage, env pluginapi.Env) (pluginapi.StepResult, error) {
		if env.Credentials["reader"] == "read-old" {
			close(started)
			<-release
		}
		return pluginapi.StepResult{OK: true}, nil
	}}
	z := &wizard{Credentials: pluginapi.Credentials{}, References: map[string]string{}, Data: pluginapi.SetupState{}}
	a := &App{}
	request := func(value string) *httptest.ResponseRecorder {
		form := url.Values{"paste": {value}}
		r := httptest.NewRequest("POST", "/setup/step", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		_ = r.ParseForm()
		w := httptest.NewRecorder()
		z.mu.Lock()
		defer z.mu.Unlock()
		a.checkPastedCredentials(w, r, z, step)
		return w
	}
	old := make(chan *httptest.ResponseRecorder, 1)
	go func() { old <- request("read-old") }()
	<-started
	newer := request("read-new")
	close(release)
	previous := <-old
	if newer.Code != 200 || previous.Code != 409 || z.Credentials["reader"] != "read-new" {
		t.Fatal("stale check replaced a newer credential")
	}
}
