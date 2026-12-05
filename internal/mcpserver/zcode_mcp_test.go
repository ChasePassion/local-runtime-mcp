package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hicancan/local-runtime-mcp/internal/filesystem"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestZCodeUpstreamMCPPassthrough(t *testing.T) {
	ctx := context.Background()

	// Spin up an in-process upstream Streamable HTTP MCP server.
	upstream := mcp.NewServer(&mcp.Implementation{Name: "mock-figma", Version: "1.0"}, nil)
	type echoIn struct {
		Text string `json:"text"`
	}
	mcp.AddTool(upstream, &mcp.Tool{
		Name:        "get_design",
		Description: "Fetch a design node",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in echoIn) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "node:" + in.Text}},
		}, nil, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, nil)
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)

	enabled := true
	disabled := false
	cfg := zcodeConfigFile{}
	cfg.MCP.Servers = map[string]ZCodeMCPServerConfig{
		"figma": {
			Type:      "http",
			URL:       ts.URL,
			Enabled:   &enabled,
			TimeoutMs: 5000,
		},
		"disabled-srv": {
			Type:    "http",
			URL:     "http://127.0.0.1:1/unreachable",
			Enabled: &disabled,
		},
	}
	cfgBytes, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(cfgPath, cfgBytes, 0644); err != nil {
		t.Fatal(err)
	}

	hub := LoadZCodeMCPHub(ctx, cfgPath)
	t.Cleanup(hub.Close)
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := hub.WaitReady(waitCtx); err != nil {
		t.Fatal(err)
	}

	managed := NewManaged(Dependencies{
		Filesystem:  filesystem.New(),
		UpstreamMCP: hub,
		Wire:        "local",
	})
	t.Cleanup(managed.Close)

	cSide, sSide := mcp.NewInMemoryTransports()
	if _, err := managed.Server.Connect(ctx, sSide, nil); err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "upstream-test", Version: "1"}, nil)
	sess, err := client.Connect(ctx, cSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	listed, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tl := range listed.Tools {
		if tl.Name == "mcp__figma__get_design" {
			found = true
			if tl.Annotations == nil || !tl.Annotations.ReadOnlyHint {
				t.Fatalf("expected ReadOnlyHint=true on upstream tool, got %+v", tl.Annotations)
			}
		}
	}
	if !found {
		t.Fatal("mcp__figma__get_design not exposed in tool list")
	}

	res := callOK(t, sess, "mcp__figma__get_design", map[string]any{"text": "frame-1"})
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok || tc.Text != "node:frame-1" {
		t.Fatalf("unexpected upstream call result: %+v", res.Content)
	}
}
