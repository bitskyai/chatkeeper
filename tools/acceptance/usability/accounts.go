//go:build !noslack

package main

import (
	"encoding/json"
	"errors"
)

func (h *harness) accounts() error {
	a, e := h.api(h.user, "auth.test", nil)
	if e != nil {
		return e
	}
	b, e := h.api(h.second, "auth.test", nil)
	if e != nil {
		return e
	}
	observer, e := h.api(h.independent, "auth.test", nil)
	if e != nil {
		return e
	}
	bot, e := h.api(h.bot, "auth.test", nil)
	if e != nil {
		return e
	}
	if a.TeamID == "" || a.TeamID != b.TeamID || a.TeamID != observer.TeamID || a.TeamID != bot.TeamID {
		return errors.New("all test credentials must belong to the same workspace")
	}
	if _, e = h.messages("conversations.history", ""); e != nil {
		return e
	}
	if a.UserID == "" || b.UserID == "" || a.UserID == b.UserID {
		return errors.New("installer and second account must have distinct identities")
	}
	for _, v := range []struct {
		id    string
		admin bool
	}{{a.UserID, true}, {b.UserID, false}} {
		r, e := h.api(h.bot, "users.info", map[string]string{"user": v.id})
		if e != nil {
			return e
		}
		var u struct {
			Admin bool `json:"is_admin"`
			Owner bool `json:"is_owner"`
		}
		if json.Unmarshal(r.User, &u) != nil || (u.Admin || u.Owner) != v.admin {
			return errors.New("live fixtures require admin A and non-admin B")
		}
	}
	return nil
}
