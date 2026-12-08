package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/hicancan/local-runtime-mcp/internal/audit"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func checkpointClient(t *testing.T, db, name string) (*mcp.ClientSession, func()) {
	t.Helper()
	store, err := audit.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	m := NewManaged(Dependencies{Audit: store, Wire: "http"})
	a, b := mcp.NewInMemoryTransports()
	if _, err = m.Server.Connect(context.Background(), b, nil); err != nil {
		t.Fatal(err)
	}
	s, err := mcp.NewClient(&mcp.Implementation{Name: name, Version: "1"}, nil).Connect(context.Background(), a, nil)
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	close := func() { once.Do(func() { s.Close(); m.Close(); store.Close() }) }
	t.Cleanup(close)
	return s, close
}

func TestCodingReadStateSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "audit.db")
	p := filepath.Join(dir, "source.txt")
	if err := os.WriteFile(p, []byte("before\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s, close := checkpointClient(t, db, "restart-client")
	callOK(t, s, "session", map[string]any{"action": "start", "workspace": dir})
	callOK(t, s, "Read", map[string]any{"file_path": "source.txt"})
	close()
	s, close = checkpointClient(t, db, "restart-client")
	callOK(t, s, "Edit", map[string]any{"file_path": "source.txt", "old_string": "before", "new_string": "after"})
	close()
	s, close = checkpointClient(t, db, "restart-client")
	callOK(t, s, "Write", map[string]any{"file_path": "source.txt", "content": "final\n"})
	b, err := os.ReadFile(p)
	if err != nil || string(b) != "final\r\n" {
		t.Fatalf("wrong restored encoding: %q %v", b, err)
	}
	close()
	if err = os.WriteFile(p, []byte("external\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s, _ = checkpointClient(t, db, "restart-client")
	r, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "Edit", Arguments: map[string]any{"file_path": "source.txt", "old_string": "final", "new_string": "bad"}})
	if err != nil || !r.IsError {
		t.Fatalf("missed external change: %v", err)
	}
	b, err = os.ReadFile(p)
	if err != nil || string(b) != "external\r\n" {
		t.Fatal("external change overwritten")
	}
}

func TestCodingCheckpointPatchIsolationAndDone(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "audit.db")
	s, close := checkpointClient(t, db, "owner")
	callOK(t, s, "session", map[string]any{"action": "start", "workspace": dir, "session_id": "durable-task"})
	callOK(t, s, "ApplyPatch", map[string]any{"patch_text": "*** Begin Patch\n*** Add File: old.txt\n+first\n*** End Patch"})
	callOK(t, s, "ApplyPatch", map[string]any{"patch_text": "*** Begin Patch\n*** Update File: old.txt\n*** Move to: new.txt\n@@\n-first\n+second\n*** End Patch"})
	close()
	s, close = checkpointClient(t, db, "other")
	r, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "Edit", Arguments: map[string]any{"file_path": filepath.Join(dir, "new.txt"), "old_string": "second", "new_string": "wrong"}})
	if err != nil || !r.IsError {
		t.Fatalf("other session inherited state: %v", err)
	}
	close()
	s, close = checkpointClient(t, db, "owner")
	callOK(t, s, "Edit", map[string]any{"file_path": "new.txt", "old_string": "second", "new_string": "third"})
	callOK(t, s, "session", map[string]any{"action": "done"})
	close()
	s, _ = checkpointClient(t, db, "owner")
	callOK(t, s, "session", map[string]any{"action": "start", "workspace": dir, "session_id": "durable-task"})
	r, err = s.CallTool(context.Background(), &mcp.CallToolParams{Name: "Edit", Arguments: map[string]any{"file_path": "new.txt", "old_string": "third", "new_string": "wrong"}})
	if err != nil || !r.IsError {
		t.Fatalf("completed session state resurrected: %v", err)
	}
}
