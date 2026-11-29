package storage

import (
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"testing"
)

func TestRawInformationPreservesNestedSourceFields(t *testing.T) {
	cases := [][2]string{
		{`{"messages":[{"attachments":[{"latest_reply":"a"}]}]}`, `{"messages":[{"attachments":[{"latest_reply":"b"}]}]}`},
		{`{"messages":[{"files":[{"users":["a","b"]}]}]}`, `{"messages":[{"files":[{"users":["b","a"]}]}]}`},
		{`{"messages":[{"attachments":[{"type":"rich_text","block_id":"a"}]}]}`, `{"messages":[{"attachments":[{"type":"rich_text","block_id":"b"}]}]}`},
	}
	rules := pluginapi.RawNormalization{Ignore: []pluginapi.RawIgnorePath{{Path: []string{"messages", "*", "latest_reply"}}, {Path: []string{"messages", "*", "blocks", "*", "block_id"}, MatchKey: "type", MatchValue: "rich_text"}}, Unordered: [][]string{{"messages", "*", "reactions", "*", "users"}}}
	for _, tc := range cases {
		if rawInformation([]byte(tc[0]), rules) == rawInformation([]byte(tc[1]), rules) {
			t.Errorf("distinct responses compared equal: %s / %s", tc[0], tc[1])
		}
	}
}
