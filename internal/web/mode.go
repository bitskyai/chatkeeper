package web

import (
	"encoding/json"

	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"

	"os"
	"path/filepath"

	"strings"
)

// DataRoot is the server-side boundary for browser-selected archive locations.
func (a *App) DataRoot() string { return filepath.Join(a.opts.Home, "data") }

// ConfiguredMode resolves environment defaults without putting deployment logic in templates.
func ConfiguredMode(explicit, host string) string {
	if explicit != "" {
		return explicit
	}
	if v := os.Getenv("CHATKEEPER_MODE"); v != "" {
		return v
	}
	if config.Loopback(strings.TrimSpace(host)) {
		return "desktop"
	}
	return "server"
}

func credentialReference(p pluginapi.Plugin, raw map[string]any, key string) string {
	if v, ok := raw[key+"_env"].(string); ok {
		return v
	}
	var cs struct {
		Properties map[string]struct {
			Env string `json:"x-env-default"`
		}
	}
	_ = json.Unmarshal(p.CredentialSchema(), &cs)
	return cs.Properties[key].Env
}
