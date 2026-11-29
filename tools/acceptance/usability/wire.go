//go:build !noslack

package main

import (
	"encoding/json"
	"errors"
	"net/url"
	"strings"
)

// Fixture writers use JSON; the production delete client uses form encoding.
func decodeArgs(body []byte, contentType string) (map[string]string, error) {
	args := map[string]string{}
	if strings.Contains(contentType, "application/json") {
		// Slack's JSON bodies mix strings with booleans (unfurl_links) and
		// numbers. Keep every argument; addressing fields must be strings.
		var raw map[string]json.RawMessage
		if e := json.Unmarshal(body, &raw); e != nil {
			return nil, e
		}
		for k, v := range raw {
			var s string
			if json.Unmarshal(v, &s) == nil {
				args[k] = s
				continue
			}
			if k == "channel" || k == "ts" || k == "thread_ts" || k == "timestamp" {
				return nil, errors.New("non-string addressing argument")
			}
			args[k] = string(v)
		}
		return args, nil
	}
	values, e := url.ParseQuery(string(body))
	if e != nil {
		return nil, e
	}
	for k, v := range values {
		if len(v) != 1 {
			return nil, errors.New("duplicate argument")
		}
		if len(v) > 0 {
			args[k] = v[0]
		}
	}
	return args, nil
}
