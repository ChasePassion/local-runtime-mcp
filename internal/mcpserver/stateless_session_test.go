package mcpserver

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/hicancan/local-runtime-mcp/internal/audit"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestStatelessHTTPSessionRetainsWorkspaceAndReadState(t *testing.T) {
	_, managed := testSession(t, nil, false)
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return managed.Server }, &mcp.StreamableHTTPOptions{Stateless: true})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := audit.WithCallMeta(r.Context(), audit.CallMeta{Wire: "http", AgentID: "test-client"})
		handler.ServeHTTP(w, r.WithContext(ctx))
	}))
	defer server.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: server.URL, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	root := t.TempDir()
	path := filepath.Join(root, "file.txt")
	if err = os.WriteFile(path, []byte("before"), 0644); err != nil {
		t.Fatal(err)
	}
	callOK(t, session, "session", map[string]any{"action": "start", "workspace": root})
	callOK(t, session, "Read", map[string]any{"file_path": "file.txt"})
	callOK(t, session, "Edit", map[string]any{"file_path": "file.txt", "old_string": "before", "new_string": "after"})
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(data, []byte("after")) {
		t.Fatalf("relative edit failed: %v", err)
	}
	callOK(t, session, "session", map[string]any{"action": "done"})
}
