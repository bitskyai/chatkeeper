package mcp

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestHTTPProtocolCompatibility(t *testing.T) {
	for _, version := range []string{"2025-06-18", "2026-07-28"} {
		t.Run(version, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			server := httptest.NewServer(HTTP(nil))
			defer server.Close()
			client := sdk.NewClient(&sdk.Implementation{Name: "fixture", Version: "1"}, nil)
			session, err := client.Connect(ctx, &sdk.StreamableClientTransport{Endpoint: server.URL}, &sdk.ClientSessionOptions{ProtocolVersion: version})
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			tools, err := session.ListTools(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			names := map[string]bool{}
			for _, tool := range tools.Tools {
				names[tool.Name] = true
			}
			for _, name := range []string{"search_threads", "get_thread", "list_workspaces"} {
				if !names[name] {
					t.Fatalf("missing tool %q", name)
				}
			}
			// Invalid arguments must be rejected before invoking the archive service.
			result, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "search_threads", Arguments: map[string]any{"q": 42}})
			if err != nil {
				t.Fatalf("validation returned RPC error: %v", err)
			}
			if !result.IsError {
				t.Fatal("invalid arguments accepted")
			}
		})
	}
}
