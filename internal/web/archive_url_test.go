package web

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// The link back to a saved thread uses the address ChatKeeper listens on,
// not the configured or default port.
func TestArchiveURLUsesListenAddress(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "config.yaml")
	if e := os.WriteFile(cfg, []byte("server: {port: 9100}\nworkspaces: []\n"), 0o600); e != nil {
		t.Fatal(e)
	}
	key := pluginapi.Key{Channel: "CFIXTURE", RootTS: "100.000001"}
	for _, tc := range []struct {
		name string
		opts Options
		want string
	}{
		{"default", Options{Host: "127.0.0.1"}, "http://127.0.0.1:8787/view/fixture/CFIXTURE/100.000001"},
		{"configured port", Options{Host: "127.0.0.1", Config: cfg}, "http://127.0.0.1:9100/view/fixture/CFIXTURE/100.000001"},
		{"bind wins over config", Options{Host: "127.0.0.1", Config: cfg, Address: "127.0.0.1:8899"}, "http://127.0.0.1:8899/view/fixture/CFIXTURE/100.000001"},
		{"ipv6 loopback", Options{Host: "::1", Address: "[::1]:8899"}, "http://[::1]:8899/view/fixture/CFIXTURE/100.000001"},
		{"all interfaces", Options{Host: "0.0.0.0", Mode: "server", Address: "0.0.0.0:8899"}, "http://127.0.0.1:8899/view/fixture/CFIXTURE/100.000001"},
		{"public host", Options{Host: "0.0.0.0", Mode: "server", Address: "0.0.0.0:8899", AllowedHosts: []string{"localhost", "keeper.example"}, SecureCookies: true}, "https://keeper.example/view/fixture/CFIXTURE/100.000001"},
	} {
		if got := (&App{opts: tc.opts}).archiveURL("fixture", key); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}
