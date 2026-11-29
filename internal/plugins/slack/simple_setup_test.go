package slack

import (
	"context"
	"fmt"
	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"net/http"
	"testing"
)

func TestSimpleRuleJoinsOnlySelectedPublicChannels(t *testing.T) {
	fake := slacktest.New(t)
	fake.Overrides["conversations.list"] = func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":true,"channels":[{"id":"CJOIN","name":"join-me","is_member":false},{"id":"GPRIVATE","name":"private","is_private":true,"is_member":false}],"response_metadata":{"next_cursor":""}}`)
	}
	env := pluginapi.Env{Credentials: pluginapi.Credentials{"bot_token": "xoxb-synthetic"}, HTTP: fake.Client()}
	bad, err := (Plugin{}).SetupRule(context.Background(), nil, []byte(`{"channels":["CJOIN"],"reactions":["not an emoji"]}`), env)
	if err != nil || bad.OK || fake.Calls("conversations.join") != 0 {
		t.Fatalf("invalid rule joined a channel: %+v %v", bad, err)
	}
	res, err := (Plugin{}).SetupRule(context.Background(), nil, []byte(`{"channels":["CJOIN"],"reactions":["file_cabinet"]}`), env)
	if err != nil || !res.OK || fake.Calls("conversations.join") != 1 {
		t.Fatalf("public join: %v %+v", err, res)
	}
	for _, channel := range []string{"GPRIVATE", "CUNKNOWN"} {
		res, err = (Plugin{}).SetupRule(context.Background(), nil, []byte(fmt.Sprintf(`{"channels":[%q],"reactions":["file_cabinet"]}`, channel)), env)
		if err != nil || res.OK || fake.Calls("conversations.join") != 1 {
			t.Fatalf("unlisted/private channel joined: %v %+v", err, res)
		}
	}
}

func TestPostTestThreadPostsRootAndReply(t *testing.T) {
	fake := slacktest.New(t)
	err := (Plugin{}).PostTestThread(context.Background(), pluginapi.Workspace{}, pluginapi.Env{Credentials: pluginapi.Credentials{"bot_token": "xoxb-synthetic"}, HTTP: fake.Client()}, "CFIXTURE")
	if err != nil {
		t.Fatal(err)
	}
	posts := fake.Posts()
	if len(posts) != 2 || posts[0].Body["text"] != "ChatKeeper test thread" || posts[0].Body["thread_ts"] != nil || posts[1].Body["thread_ts"] != "2000000000.000001" || posts[1].Body["channel"] != "CFIXTURE" {
		t.Fatalf("posts: %+v", posts)
	}
}
