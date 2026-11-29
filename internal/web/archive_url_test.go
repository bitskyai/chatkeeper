package web

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// The link back to a saved thread follows the configured public URL, or the
// address ChatKeeper listens on with its port. Each case goes through NewApp
// so its defaults (the allowed hosts among them) apply as they do when
// ChatKeeper runs.
func TestArchiveURLFollowsPublicURLOrListener(t *testing.T) {
	key := pluginapi.Key{Channel: "CFIXTURE", RootTS: "100.000001"}
	const path = "/view/fixture/CFIXTURE/100.000001"
	for _, tc := range []struct {
		name, server string
		opts         Options
		want         string
	}{
		{"default bind", "", Options{Host: "127.0.0.1", Address: "127.0.0.1:8787"}, "http://127.0.0.1:8787"},
		{"bind another port", "{port: 9100}", Options{Host: "127.0.0.1", Address: "127.0.0.1:8899"}, "http://127.0.0.1:8899"},
		{"listener unknown", "{port: 9100}", Options{Host: "127.0.0.1"}, "http://127.0.0.1:9100"},
		{"every interface", "", Options{Host: "0.0.0.0", Address: "0.0.0.0:8899"}, "http://localhost:8899"},
		{"every interface, v6", "", Options{Host: "::", Address: "[::]:8899"}, "http://localhost:8899"},
		{"ipv6 loopback", "", Options{Host: "::1", Address: "[::1]:8899"}, "http://[::1]:8899"},
		{"ipv6 address", "", Options{Host: "fd00::1", Address: "[fd00::1]:8899", SecureCookies: true}, "https://[fd00::1]:8899"},
		{"allowed hosts leave the listener alone", "", Options{Host: "0.0.0.0", Address: "0.0.0.0:8899", AllowedHosts: []string{"keeper.example", "localhost"}}, "http://localhost:8899"},
		{"public url", "{public_url: \"https://keeper.example/chat/\"}", Options{Host: "0.0.0.0", Address: "0.0.0.0:8899"}, "https://keeper.example/chat"},
		{"public url on a desktop", "{port: 9100, public_url: \"http://keeper.example:8080\"}", Options{Host: "127.0.0.1", Address: "127.0.0.1:8899"}, "http://keeper.example:8080"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.opts.Home = t.TempDir()
			tc.opts.LaunchToken, tc.opts.AdminPassword = "synthetic-launch", "synthetic-password"
			if tc.server != "" {
				if e := os.WriteFile(filepath.Join(tc.opts.Home, "config.yaml"), []byte("server: "+tc.server+"\nworkspaces: []\n"), 0o600); e != nil {
					t.Fatal(e)
				}
			}
			a, e := NewApp(tc.opts)
			if e != nil {
				t.Fatal(e)
			}
			t.Cleanup(a.Close)
			got := a.archiveURL("fixture", key)
			if got != tc.want+path {
				t.Fatalf("%s, want %s", got, tc.want+path)
			}
			// A link to the listener itself is one the app answers.
			if u, e := url.Parse(got); e != nil {
				t.Fatal(e)
			} else if tc.server == "" && !a.allowedHost(&http.Request{Host: u.Host}) {
				t.Fatalf("%s is not an allowed host (%v)", u.Host, a.opts.AllowedHosts)
			}
		})
	}
}
