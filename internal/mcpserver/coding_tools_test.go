package mcpserver

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestCodingFileLifecycle(t *testing.T) {
	s, _ := testSession(t, nil, false)
	p := filepath.Join(t.TempDir(), "source.txt")
	original := []byte("one\r\ntwo\r\n")
	if err := os.WriteFile(p, original, 0644); err != nil {
		t.Fatal(err)
	}
	call := func(name string, args map[string]any) *mcp.CallToolResult {
		t.Helper()
		result, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	edit := map[string]any{"file_path": p, "old_string": "one", "new_string": "first"}
	if !call("Edit", edit).IsError {
		t.Fatal("edit before read succeeded")
	}
	if call("Read", map[string]any{"file_path": p}).IsError {
		t.Fatal("read failed")
	}
	if call("Edit", edit).IsError {
		t.Fatal("edit failed")
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, []byte("first\r\ntwo\r\n")) {
		t.Fatalf("unexpected bytes: %q", got)
	}
	if err := os.WriteFile(p, []byte("external"), 0644); err != nil {
		t.Fatal(err)
	}
	if !call("Write", map[string]any{"file_path": p, "content": "replacement"}).IsError {
		t.Fatal("stale overwrite succeeded")
	}
	got, err = os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, []byte("external")) {
		t.Fatal("external change was overwritten")
	}
}

func TestCodingReadOnlyCannotWrite(t *testing.T) {
	s, _ := testSession(t, nil, true)
	p := filepath.Join(t.TempDir(), "new.txt")
	r, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "Write", Arguments: map[string]any{"file_path": p, "content": "data"}})
	if err != nil {
		t.Fatal(err)
	}
	if !r.IsError {
		t.Fatal("read-only write succeeded")
	}
	if _, err = os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("unexpected file state: %v", err)
	}
}

func TestEditNormalizesLineNumbers(t *testing.T) {
	s, _ := testSession(t, nil, false)
	p := filepath.Join(t.TempDir(), "f.txt")
	if err := os.WriteFile(p, []byte("alpha\r\nbeta\r\n"), 0644); err != nil {
		t.Fatal(err)
	}
	callOK(t, s, "Read", map[string]any{"file_path": p})
	callOK(t, s, "Edit", map[string]any{"file_path": p, "old_string": "1\talpha\n2\tbeta", "new_string": "result"})
	got, err := os.ReadFile(p)
	if err != nil || !bytes.Equal(got, []byte("result\r\n")) {
		t.Fatalf("unexpected file bytes: %v", err)
	}
}

func TestWriteRejectsExternalDeletionAndHandlesEmptyFile(t *testing.T) {
	s, _ := testSession(t, nil, false)
	p := filepath.Join(t.TempDir(), "empty.txt")
	if err := os.WriteFile(p, nil, 0644); err != nil {
		t.Fatal(err)
	}
	callOK(t, s, "Read", map[string]any{"file_path": p})
	callOK(t, s, "Write", map[string]any{"file_path": p, "content": ""})
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	r, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "Write", Arguments: map[string]any{"file_path": p, "content": "new"}})
	if err != nil {
		t.Fatal(err)
	}
	if !r.IsError {
		t.Fatal("deleted file was recreated")
	}
	if _, err = os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("unexpected file: %v", err)
	}
}
