package mcpserver

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestApplyPatchUpdatesSessionState(t *testing.T) {
	s, _ := testSession(t, nil, false)
	root := t.TempDir()
	p := filepath.Join(root, "file.txt")
	if err := os.WriteFile(p, []byte("old\n"), 0644); err != nil {
		t.Fatal(err)
	}
	callOK(t, s, "session", map[string]any{"action": "start", "workspace": root})
	callOK(t, s, "ApplyPatch", map[string]any{"patch_text": "*** Begin Patch\n*** Update File: file.txt\n@@\n-old\n+new\n*** End Patch"})
	callOK(t, s, "Edit", map[string]any{"file_path": "file.txt", "old_string": "new", "new_string": "final"})
	got, err := os.ReadFile(p)
	if err != nil || !bytes.Equal(got, []byte("final\n")) {
		t.Fatalf("updated file: %v", err)
	}
}

func TestApplyPatchReadOnly(t *testing.T) {
	s, _ := testSession(t, nil, true)
	p := filepath.Join(t.TempDir(), "test.txt")
	result, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "ApplyPatch", Arguments: map[string]any{"patch_text": "*** Begin Patch\n*** Add File: " + p + "\n+test\n*** End Patch"}})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatal("read-only patch succeeded")
	}
	if _, err = os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("unexpected file: %v", err)
	}
}

func TestApplyPatchRejectsGeneratedHunkContext(t *testing.T) {
	s, _ := testSession(t, nil, false)
	root := t.TempDir()
	p := filepath.Join(root, "file.txt")
	original := []byte("alpha\ntail\n")
	if err := os.WriteFile(p, original, 0644); err != nil {
		t.Fatal(err)
	}
	callOK(t, s, "session", map[string]any{"action": "start", "workspace": root})
	patch := "*** Begin Patch\n*** Update File: file.txt\n@@\n-alpha\n+generated\n@@ generated\n-tail\n+replaced\n*** End Patch"
	result, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "ApplyPatch", Arguments: map[string]any{"patch_text": patch}})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatal("patch matched generated content")
	}
	got, err := os.ReadFile(p)
	if err != nil || !bytes.Equal(got, original) {
		t.Fatalf("failed patch changed file: %v", err)
	}
}
