package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestWriteSandboxArguments(t *testing.T) {
	s, _ := testSession(t, nil, false)
	dir := t.TempDir()
	p := filepath.Join(dir, "new.txt")
	callOK(t, s, "Write", map[string]any{"TargetFile": p, "Content": "中文🙂", "Description": "create", "Overwrite": true})
	b, err := os.ReadFile(p)
	if err != nil || !bytes.Equal(b, []byte("中文🙂")) {
		t.Fatalf("incorrect file bytes: %x, %v", b, err)
	}
	for _, extra := range []map[string]any{
		{"TargetFile": filepath.Join(dir, "other.txt")},
		{"unknown": true},
	} {
		args := map[string]any{"file_path": p, "content": "overwrite"}
		for k, v := range extra {
			args[k] = v
		}
		r, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "Write", Arguments: args})
		if err == nil && !r.IsError {
			t.Fatal("invalid arguments accepted")
		}
	}
	callOK(t, s, "Read", map[string]any{"file_path": p})
	callOK(t, s, "Write", map[string]any{"file_path": p, "TargetFile": p, "content": "updated", "Description": "replace"})
	b, err = os.ReadFile(p)
	if err != nil || !bytes.Equal(b, []byte("updated")) {
		t.Fatalf("replacement failed: %x, %v", b, err)
	}
}

func TestReadMixedEncodingTaskArtifact(t *testing.T) {
	s, _ := testSession(t, nil, false)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, ".lrmcp", "artifacts", "tasks")
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	f, err := os.CreateTemp(dir, "task-*.txt")
	if err != nil {
		t.Fatal(err)
	}
	p := f.Name()
	t.Cleanup(func() { os.Remove(p) })
	original := append([]byte("中文🙂\n"), 0xff)
	original = append(original, []byte("\n尾部\n")...)
	if _, err = f.Write(original); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	r := callOK(t, s, "Read", map[string]any{"file_path": p})
	var body string
	for _, c := range r.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			body += tc.Text
		}
	}
	// Check decoded data, not tool message wording.
	if !strings.Contains(body, "1\t中文🙂\n2\t�\n3\t尾部\n") {
		t.Fatalf("lost valid UTF-8 spans: %q", body)
	}
	r, err = s.CallTool(context.Background(), &mcp.CallToolParams{Name: "Write", Arguments: map[string]any{"file_path": p, "content": "changed"}})
	if err != nil || !r.IsError {
		t.Fatalf("lossy overwrite accepted: %v", err)
	}
	b, err := os.ReadFile(p)
	if err != nil || !bytes.Equal(b, original) {
		t.Fatal("artifact bytes changed")
	}
	source := filepath.Join(t.TempDir(), "source.py")
	if err = os.WriteFile(source, original, 0600); err != nil {
		t.Fatal(err)
	}
	r, err = s.CallTool(context.Background(), &mcp.CallToolParams{Name: "Read", Arguments: map[string]any{"file_path": source}})
	if err != nil || !r.IsError {
		t.Fatalf("invalid source accepted: %v", err)
	}
}

func TestBashPythonUTF8(t *testing.T) {
	if _, err := exec.LookPath("python"); err != nil {
		t.Skip("python unavailable")
	}
	// Preserve the reported condition: a legacy-encoding parent and piped Python output.
	t.Setenv("PYTHONUTF8", "0")
	t.Setenv("PYTHONIOENCODING", "cp936")
	s, _ := testSession(t, nil, false)
	r := callOK(t, s, "Bash", map[string]any{"command": `python -c 'import json,sys; print(json.dumps([sys.flags.utf8_mode,sys.stdout.encoding,sys.stderr.encoding],ensure_ascii=False)); print(chr(0x4e2d)+chr(0x1f642))'`})
	var output string
	for _, c := range r.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			output += tc.Text
		}
	}
	var settings []any
	if err := json.Unmarshal([]byte(strings.SplitN(output, "\n", 2)[0]), &settings); err != nil {
		t.Fatal(err)
	}
	if len(settings) != 3 || settings[0] != float64(1) || settings[1] != "utf-8" || settings[2] != "utf-8" {
		t.Fatalf("incorrect Python settings: %v", settings)
	}
	lines := strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n")
	if !utf8.ValidString(output) || len(lines) < 2 || lines[1] != "中🙂" {
		t.Fatalf("corrupt Python data: %q", output)
	}
}

func TestTaskSnapshotMixedEncoding(t *testing.T) {
	p := filepath.Join(t.TempDir(), "task.txt")
	for _, size := range []int{1, 35000} {
		b := append([]byte("中文\n"), 0xff)
		b = append(b, []byte("\n尾部\n"+strings.Repeat("x", size))...)
		if err := os.WriteFile(p, b, 0600); err != nil {
			t.Fatal(err)
		}
		out, err := taskSnapshot(p)
		if err != nil || !utf8.ValidString(out) || !strings.Contains(out, "尾部") {
			t.Fatalf("lost snapshot data: %q, %v", out, err)
		}
	}
}
