package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	runtimeprocess "github.com/hicancan/local-runtime-mcp/internal/process"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestShellCWDAndBackgroundTask(t *testing.T) {
	s, managed := testSession(t, nil, false)
	root := t.TempDir()
	sub := filepath.Join(root, "child")
	if err := os.Mkdir(sub, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "a.txt"), []byte("before"), 0644); err != nil {
		t.Fatal(err)
	}
	callOK(t, s, "session", map[string]any{"action": "start", "workspace": root})
	callOK(t, s, "Bash", map[string]any{"command": "cd child"})
	callOK(t, s, "Read", map[string]any{"file_path": "a.txt"})
	callOK(t, s, "Edit", map[string]any{"file_path": "a.txt", "old_string": "before", "new_string": "after"})
	data, err := os.ReadFile(filepath.Join(sub, "a.txt"))
	if err != nil || string(data) != "after" {
		t.Fatalf("relative edit did not reach child: %v", err)
	}
	command := "sleep 10"
	if runtime.GOOS == "windows" {
		command = "Start-Sleep -Seconds 10"
	}
	callOK(t, s, "Bash", map[string]any{"command": command, "run_in_background": true})
	managed.codingMu.Lock()
	var taskID string
	var scriptPath string
	for _, state := range managed.codingSessions {
		state.mu.Lock()
		for id, task := range state.tasks {
			select {
			case <-task.done:
			default:
				taskID = id
				scriptPath = task.scriptPath
			}
		}
		state.mu.Unlock()
	}
	managed.codingMu.Unlock()
	if taskID == "" {
		t.Fatal("background task missing")
	}
	callOK(t, s, "TaskStop", map[string]any{"task_id": taskID})
	if _, err := os.Stat(scriptPath); !os.IsNotExist(err) {
		t.Fatalf("stopped script not removed: %v", err)
	}
}

func TestTaskOutputBoundsLargeStreams(t *testing.T) {
	p := filepath.Join(t.TempDir(), "stream.txt")
	content := strings.Repeat("甲", 12000) + strings.Repeat("乙", 12000)
	if err := os.WriteFile(p, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	preview, err := taskSnapshot(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview) >= 30000 {
		t.Fatalf("preview too large: %d", len(preview))
	}
	info, err := os.Stat(p)
	if err != nil || info.Size() != int64(len([]byte(content))) {
		t.Fatalf("source output changed: %v", err)
	}
	task := &codingTask{outputPath: p, result: runtimeprocess.Result{ExitCode: 2}}
	text, truncated, err := failureOutput(task)
	if err != nil {
		t.Fatal(err)
	}
	if !truncated {
		t.Fatal("expected failure output to be marked truncated")
	}
	suffix := "\n\nFull output saved to: " + p
	if !strings.HasSuffix(text, suffix) {
		t.Fatalf("missing saved path suffix in failure output")
	}
	body := strings.TrimSuffix(text, suffix)
	runes := []rune(body)
	if len(runes) < 10000 || len(runes) > 10500 {
		t.Fatalf("unexpected failure size: %d", len(runes))
	}
	for _, r := range runes[len(runes)-5000:] {
		if r != '乙' {
			t.Fatal("failure tail lost")
		}
	}
}

func TestReadOnlyShellRejected(t *testing.T) {
	s, _ := testSession(t, nil, true)
	r, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "Bash", Arguments: map[string]any{"command": "pwd"}})
	if err != nil {
		t.Fatal(err)
	}
	if !r.IsError {
		t.Fatal("read-only shell succeeded")
	}
}

func TestShellLargeOutputAndExitStatus(t *testing.T) {
	s, managed := testSession(t, nil, false)
	command := "printf '%035000d' 0"
	if runtime.GOOS == "windows" {
		command = `"x" * 35000`
	}
	callOK(t, s, "Bash", map[string]any{"command": command})
	managed.codingMu.Lock()
	var task *codingTask
	for _, state := range managed.codingSessions {
		state.mu.Lock()
		for _, candidate := range state.tasks {
			task = candidate
		}
		state.mu.Unlock()
	}
	managed.codingMu.Unlock()
	if task == nil {
		t.Fatal("large output was not retained")
	}
	info, err := os.Stat(task.outputPath)
	if err != nil || info.Size() < 35000 {
		t.Fatalf("incomplete retained output: %v", err)
	}
	command = "exit 7"
	result, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "Bash", Arguments: map[string]any{"command": command}})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatal("nonzero exit reported success")
	}
}
