package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hicancan/local-runtime-mcp/internal/audit"
	"github.com/hicancan/local-runtime-mcp/internal/jsrt"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestCodingArgumentNormalization(t *testing.T) {
	s, _ := testSession(t, nil, false)
	p := filepath.Join(t.TempDir(), "a.txt")
	if err := os.WriteFile(p, []byte("a\nb\n"), 0644); err != nil {
		t.Fatal(err)
	}
	callOK(t, s, "Read", map[string]any{"file_path": p, "offset": "1", "limit": "2"})
	callOK(t, s, "Edit", map[string]any{"file_path": p, "old_string": "a", "new_string": "x", "replace_all": "false"})
}

func TestRunAuditKeepsSuccessfulSubOperations(t *testing.T) {
	store, err := audit.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	s, _ := testSession(t, store, false)
	p := filepath.Join(t.TempDir(), "source.txt")
	if err = os.WriteFile(p, []byte("data"), 0644); err != nil {
		t.Fatal(err)
	}
	quoted, _ := json.Marshal(p)
	r := callOK(t, s, "run", map[string]any{"title": "Inspect file", "code": "await fs.stat(" + string(quoted) + ")"})
	var model jsrt.CellResult
	for _, part := range r.Content {
		if text, ok := part.(*mcp.TextContent); ok {
			if err = json.Unmarshal([]byte(text.Text), &model); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(model.SubOps) != 0 {
		t.Fatal("successful operations reached model")
	}
	events, err := store.ListEvents(audit.EventFilter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var auditResult jsrt.CellResult
	found := false
	for _, event := range events {
		if event.ToolName == "run" {
			if err = json.Unmarshal([]byte(event.ResultJSON), &auditResult); err != nil {
				t.Fatal(err)
			}
			found = true
			break
		}
	}
	if !found || len(auditResult.SubOps) == 0 {
		t.Fatal("audit did not retain operations")
	}
}

func TestLargeRunOutputAndCleanup(t *testing.T) {
	s, m := testSession(t, nil, false)
	callOK(t, s, "session", map[string]any{"action": "start"})
	r := callOK(t, s, "run", map[string]any{"title": "Generate data", "code": "'x'.repeat(35000)"})
	var length int
	for _, c := range r.Content {
		if v, ok := c.(*mcp.TextContent); ok {
			length += len(v.Text)
		}
	}
	if length >= 30000 {
		t.Fatalf("model result not bounded: %d", length)
	}
	m.codingMu.Lock()
	var artifact string
	for _, state := range m.codingSessions {
		state.mu.Lock()
		if len(state.artifacts) > 0 {
			artifact = state.artifacts[0]
		}
		state.mu.Unlock()
	}
	m.codingMu.Unlock()
	if artifact == "" {
		t.Fatal("artifact not recorded")
	}
	data, err := os.ReadFile(artifact)
	if err != nil || len(data) < 35000 || !strings.Contains(string(data), strings.Repeat("x", 35000)) {
		t.Fatalf("artifact incomplete: %v", err)
	}
	callOK(t, s, "session", map[string]any{"action": "done"})
	if _, err = os.Stat(artifact); !os.IsNotExist(err) {
		t.Fatalf("artifact not cleaned: %v", err)
	}
}

func TestManagedCloseCleansArtifacts(t *testing.T) {
	s, m := testSession(t, nil, false)
	callOK(t, s, "run", map[string]any{"title": "Generate data", "code": "'x'.repeat(35000)"})
	m.codingMu.Lock()
	var path string
	for _, state := range m.codingSessions {
		state.mu.Lock()
		if len(state.artifacts) > 0 {
			path = state.artifacts[0]
		}
		state.mu.Unlock()
	}
	m.codingMu.Unlock()
	if path == "" {
		t.Fatal("artifact missing")
	}
	m.Close()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("artifact remains after close: %v", err)
	}
}

func TestReadOnlyPolicyStillRejectsWrites(t *testing.T) {
	s, _ := testSession(t, nil, true)
	result, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "Edit", Arguments: map[string]any{"file_path": "unused", "old_string": "a", "new_string": "b", "replace_all": "true"}})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatal("read-only edit succeeded")
	}
}
