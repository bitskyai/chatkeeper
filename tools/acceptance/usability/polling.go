//go:build !noslack

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/internal/secrets"
)

func (h *harness) pollingScenario() (string, error) {
	originalHome, originalApp, originalInstant := h.home, h.appToken, h.instant
	h.stop()
	home, e := os.MkdirTemp("", "chatkeeper-usability-polling-")
	if e != nil {
		return "", e
	}
	defer os.RemoveAll(home)
	h.home = home
	h.appToken = ""
	h.instant = false
	defer func() {
		h.stop()
		h.home = originalHome
		h.appToken = originalApp
		h.instant = originalInstant
		_ = h.start()
	}()
	if e = h.start(); e != nil {
		return "", e
	}
	detail, e := h.setup(false)
	if e != nil {
		return "", e
	}
	if strings.HasPrefix(detail, missing) {
		return detail, nil
	}
	if e = h.finishSetup(); e != nil {
		return "", e
	}
	cfg, e := config.LoadWithResolver(filepath.Join(home, "config.yaml"), true, func(k string) string { v, _, _ := (&secrets.Store{Home: home}).Get(k); return v })
	if e != nil || len(cfg.Workspaces) != 1 {
		return "", errors.New("cannot verify polling configuration")
	}
	if cfg.Workspaces[0].Credentials["app_token"] != "" {
		return "", errors.New("polling-only setup stored an app token")
	}
	return h.defaultThread(false)
}
