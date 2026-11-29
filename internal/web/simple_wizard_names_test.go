package web

import "testing"

func TestWorkspaceSlugProducesUsableDerivedNames(t *testing.T) {
	for _, tc := range []struct{ in, want string }{{"Acme Team", "acme-team"}, {"API", "team-api"}, {"mcp", "team-mcp"}, {"healthz", "team-healthz"}, {"view", "team-view"}, {"__", "workspace"}, {"東京", "workspace"}} {
		if got := workspaceSlug(tc.in); got != tc.want {
			t.Errorf("%q: %q, want %q", tc.in, got, tc.want)
		}
	}
}
