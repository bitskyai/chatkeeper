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
	for _, in := range []string{"unknown-synthetic", "read-a read-b", "read-"} {
		if _, err := sortPastedCredentials(in, slots); err == nil {
			t.Errorf("accepted invalid/ambiguous input")
		}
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
