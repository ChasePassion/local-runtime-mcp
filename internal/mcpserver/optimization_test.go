package mcpserver

import (
	"context"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestAtomicEditsAndUnifiedPatch(t *testing.T) {
	s, _ := testSession(t, nil, false)
	p := filepath.Join(t.TempDir(), "a.txt")
	callOK(t, s, "Write", map[string]any{"file_path": p, "content": "a\nb\na\n"})
	edits := []singleEdit{{"b", "c", false}, {"x", "d", false}}
	args := map[string]any{"file_path": p, "edits": edits}
	r, e := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "Edit", Arguments: args})
	if e != nil || !r.IsError {
		t.Fatalf("batch failure: %v %v", r, e)
	}
	edits[1].Old = "c"
	callOK(t, s, "Edit", args)
	callOK(t, s, "ApplyPatch", map[string]any{"patch_text": "*** Update File: " + p + "\n--- a/a.txt\n+++ b/a.txt\n@@ -3 +3 @@ fn\n-a\n+z"})
	b, e := os.ReadFile(p)
	if e != nil || string(b) != "a\nd\nz\n" {
		t.Fatalf("%q %v", b, e)
	}
}
func TestShellInteractiveDelta(t *testing.T) {
	s, m := testSession(t, nil, false)
	cmd := "read n; echo $((n+1))"
	if runtime.GOOS == "windows" {
		cmd = "[int]([Console]::ReadLine()) + 1"
	}
	callOK(t, s, "Bash", map[string]any{"command": cmd, "run_in_background": true})
	var id string
	m.codingMu.Lock()
	for _, state := range m.codingSessions {
		state.mu.Lock()
		for k := range state.tasks {
			id = k
		}
		state.mu.Unlock()
	}
	m.codingMu.Unlock()
	var result struct {
		Output string
		Delta  int `json:"bytes_delta"`
	}
	poll := func(args map[string]any) {
		args["task_id"] = id
		decodeStructured(t, callOK(t, s, "TaskOutput", args), &result)
	}
	poll(map[string]any{"input": "41\n", "timeout": 10000})
	if strings.TrimSpace(result.Output) != "42" || result.Delta == 0 {
		t.Fatalf("%+v", result)
	}
	poll(map[string]any{"block": false})
	if result.Delta != 0 {
		t.Fatal(result)
	}
	poll(map[string]any{"from_start": true})
	if result.Delta == 0 {
		t.Fatal(result)
	}
}
func TestInlineParsers(t *testing.T) {
	for path, src := range map[string]string{"a.json": "{", "a.go": "package p\nfunc ("} {
		if diagnostics(path, src) == "" {
			t.Fatal(path)
		}
	}
}
func BenchmarkTaskDelta(b *testing.B) {
	p := filepath.Join(b.TempDir(), "out")
	if err := os.WriteFile(p, []byte(strings.Repeat("a", 1<<20)), 0600); err != nil {
		b.Fatal(err)
	}
	task := codingTask{startedAt: time.Now(), outputPath: p}
	for b.Loop() {
		if task.delta(false, taskOutputInput{}, 0).IsError {
			b.FailNow()
		}
	}
}

func TestRemoteWaitCap(t *testing.T) {
	s, m := testWireSession(t, nil, false, "http", 200)
	cmd := "sleep 15"
	if runtime.GOOS == "windows" {
		cmd = "Start-Sleep -Seconds 15"
	}
	start := time.Now()
	callOK(t, s, "Bash", map[string]any{"command": cmd, "timeout": 60000})
	var id string
	m.codingMu.Lock()
	for _, state := range m.codingSessions {
		state.mu.Lock()
		for k := range state.tasks {
			id = k
		}
		state.mu.Unlock()
	}
	m.codingMu.Unlock()
	if id == "" {
		t.Fatal("missing task")
	}
	var result struct {
		Capped int `json:"wait_capped_ms"`
	}
	decodeStructured(t, callOK(t, s, "TaskOutput", map[string]any{"task_id": id, "timeout": 60000}), &result)
	elapsed := time.Since(start)
	callOK(t, s, "TaskStop", map[string]any{"task_id": id})
	if result.Capped != 200 || elapsed >= 10*time.Second {
		t.Fatalf("cap %d elapsed %v", result.Capped, elapsed)
	}
	t.Logf("Bash plus TaskOutput: %v", elapsed)
}

func TestPythonDiagnostic(t *testing.T) {
	start := time.Now()
	if diagnostics("a.py", "def f(:") == "" {
		t.Skip("optional Python parser unavailable or over budget")
	}
	t.Log(time.Since(start))
}
