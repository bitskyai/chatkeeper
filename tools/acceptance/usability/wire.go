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
		e := json.Unmarshal(body, &args)
		return args, e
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
