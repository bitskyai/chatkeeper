package slack

import (
	"go.yaml.in/yaml/v3"
	"testing"
)

func TestOneInstallManifest(t *testing.T) {
	var m struct {
		OAuth struct{ Scopes struct{ User, Bot []string } } `yaml:"oauth_config"`
	}
	if err := yaml.Unmarshal([]byte(AppManifest), &m); err != nil {
		t.Fatal(err)
	}
	has := func(a []string, s string) bool {
		for _, v := range a {
			if v == s {
				return true
			}
		}
		return false
	}
	for _, s := range cleanupUserScopes {
		if !has(m.OAuth.Scopes.User, s) {
			t.Errorf("missing user scope %s", s)
		}
	}
	for _, s := range []string{"channels:join", "chat:write", "reactions:write"} {
		if !has(m.OAuth.Scopes.Bot, s) {
			t.Errorf("missing bot scope %s", s)
		}
	}
}
