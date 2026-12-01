package slack

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// PlatformNow implements pluginapi.Clock: one auth.test call, read for the
// Date header Slack stamps the answer with. The answer is written after the
// request arrived, and the header drops the fraction of the second, so one
// second later is never before Slack's time when the call began. An answer
// a cache says it stored (Age) or one without a date is refused: an old
// date would make threads look newer than they are.
//
// The call gives up at once while Slack asks for a pause instead of waiting
// it out; the host asks again later.
func (Plugin) PlatformNow(ctx context.Context, _ pluginapi.Workspace, env pluginapi.Env) (time.Time, error) {
	token := env.Credentials["bot_token"]
	if !validToken(token, "xoxb-") {
		return time.Time{}, pluginapi.ErrInvalid
	}
	client := NewClient(token, env.HTTP)
	var date, age string
	client.header = func(h http.Header) { date, age = h.Get("Date"), h.Get("Age") }
	c, cancel := context.WithTimeout(withoutWaiting(ctx), 10*time.Second)
	defer cancel()
	if _, e := client.Call(c, "auth.test", nil); e != nil {
		return time.Time{}, e
	}
	if age != "" && age != "0" {
		return time.Time{}, errors.New("the answer came from a cache; its date is not the time now")
	}
	at, e := http.ParseTime(date)
	if e != nil {
		return time.Time{}, errors.New("the answer carried no usable date")
	}
	return at.Add(time.Second), nil
}

// Posted implements pluginapi.Clock: a message's ts is the time Slack
// accepted it, in seconds and microseconds.
func (Plugin) Posted(k pluginapi.Key) (time.Time, bool) {
	if !id(k.RootTS, "ts") {
		return time.Time{}, false
	}
	whole, frac, _ := strings.Cut(k.RootTS, ".")
	sec, e := strconv.ParseInt(whole, 10, 64)
	if e != nil || sec <= 0 {
		return time.Time{}, false
	}
	micro, e := strconv.ParseInt((frac + "000000")[:6], 10, 64)
	if e != nil {
		return time.Time{}, false
	}
	return time.Unix(sec, micro*1000), true
}
