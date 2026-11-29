package secrets

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVaultScopesNamesAndDeletes(t *testing.T) {
	home := t.TempDir()
	s := &Store{Home: home}
	a, b := s.Vault("workspace-a"), s.Vault("workspace-b")
	if e := a.Set("wftoken_abc", "sealed-value"); e != nil {
		t.Fatal(e)
	}
	if v, _ := a.Get("wftoken_abc"); v != "sealed-value" {
		t.Fatal("get", v)
	}
	if v, _ := b.Get("wftoken_abc"); v != "" {
		t.Fatal("vault not scoped to workspace", v)
	}
	raw, _ := os.ReadFile(filepath.Join(home, "secrets.env"))
	if !strings.HasPrefix(string(raw), vaultPrefix) {
		t.Fatal("name not prefixed", string(raw))
	}
	if st, _ := os.Stat(filepath.Join(home, "secrets.env")); st.Mode().Perm() != 0o600 {
		t.Fatal("mode", st.Mode())
	}
	if e := a.Delete("wftoken_abc"); e != nil {
		t.Fatal(e)
	}
	if v, _ := a.Get("wftoken_abc"); v != "" {
		t.Fatal("not deleted")
	}
	if a.Set("bad name", "x") == nil || a.Set("../x", "x") == nil {
		t.Fatal("invalid name accepted")
	}
}
