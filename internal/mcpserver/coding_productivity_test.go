package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestBashSelectableShellAndCWD(t *testing.T) {
	s, _ := testSession(t, nil, false)
	root := t.TempDir()
	child := filepath.Join(root, "child")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	callOK(t, s, "Bash", map[string]any{"shell": "bash", "cwd": root, "command": "cat <<'EOF' > child/value.txt\n中文 shell\nEOF\ncd child"})
	callOK(t, s, "Read", map[string]any{"file_path": "value.txt"})
	b, err := os.ReadFile(filepath.Join(child, "value.txt"))
	if err != nil || string(b) != "中文 shell\n" {
		t.Fatalf("heredoc/cwd failed: %q %v", b, err)
	}
	if runtime.GOOS == "windows" {
		callOK(t, s, "Bash", map[string]any{"shell": "powershell", "command": "[IO.File]::WriteAllText((Join-Path (Get-Location) 'pwsh.txt'), 'ok')"})
		if _, err := os.Stat(filepath.Join(child, "pwsh.txt")); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTodoWriteSessionState(t *testing.T) {
	s, _ := testSession(t, nil, false)
	initial := callOK(t, s, "TodoWrite", map[string]any{"todos": []map[string]any{{"content": "inspect", "status": "completed"}, {"content": "implement", "status": "in_progress", "activeForm": "implementing", "priority": "high"}}})
	retained := callOK(t, s, "TodoWrite", map[string]any{})
	if !reflect.DeepEqual(initial.Content, retained.Content) {
		t.Fatal("plan was not retained")
	}
	other, _ := testSession(t, nil, false)
	empty := callOK(t, other, "TodoWrite", map[string]any{})
	cleared := callOK(t, s, "TodoWrite", map[string]any{"todos": []any{}})
	if !reflect.DeepEqual(empty.Content, cleared.Content) || reflect.DeepEqual(initial.Content, cleared.Content) {
		t.Fatal("session isolation/clear failed")
	}
}

func TestReadCanRecallUnchangedContent(t *testing.T) {
	s, _ := testSession(t, nil, false)
	p := filepath.Join(t.TempDir(), "source.txt")
	if err := os.WriteFile(p, []byte("recall data\n"), 0600); err != nil {
		t.Fatal(err)
	}
	first := callOK(t, s, "Read", map[string]any{"file_path": p})
	second := callOK(t, s, "Read", map[string]any{"file_path": p})
	if !reflect.DeepEqual(first.Content, second.Content) {
		t.Fatal("unchanged read lost file content")
	}
}

func TestTaskOutputReportsLifecycle(t *testing.T) {
	s, m := testSession(t, nil, false)
	cmd := "sleep 2; exit 7"
	if runtime.GOOS == "windows" {
		cmd = "Start-Sleep -Seconds 2; exit 7"
	}
	callOK(t, s, "Bash", map[string]any{"command": cmd, "run_in_background": true})
	var id string
	m.codingMu.Lock()
	for _, st := range m.codingSessions {
		st.mu.Lock()
		for k := range st.tasks {
			id = k
		}
		st.mu.Unlock()
	}
	m.codingMu.Unlock()
	r := callOK(t, s, "TaskOutput", map[string]any{"task_id": id, "block": false})
	var state struct {
		TaskID   string `json:"task_id"`
		Status   string `json:"status"`
		ExitCode *int   `json:"exit_code"`
	}
	decodeStructured(t, r, &state)
	if state.Status != "running" || state.ExitCode != nil || state.TaskID != id {
		t.Fatalf("incorrect running state: %+v", state)
	}
	r, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "TaskOutput", Arguments: map[string]any{"task_id": id, "timeout": 10000}})
	if err != nil || !r.IsError {
		t.Fatalf("missing failure: %v", err)
	}
	decodeStructured(t, r, &state)
	if state.Status != "completed" || state.ExitCode == nil || *state.ExitCode != 7 {
		t.Fatalf("incorrect final state: %+v", state)
	}
}
