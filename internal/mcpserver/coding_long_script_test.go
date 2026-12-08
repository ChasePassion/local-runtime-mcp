package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestBashLongScripts(t *testing.T) {
	shells := []string{"bash"}
	if runtime.GOOS == "windows" {
		shells = append(shells, "powershell")
	}
	for _, shell := range shells {
		t.Run(shell, func(t *testing.T) {
			s, _ := testSession(t, nil, false)
			root := t.TempDir()
			if err := os.Mkdir(filepath.Join(root, "child"), 0700); err != nil {
				t.Fatal(err)
			}
			command := strings.Repeat("# long script 中文🙂\n", 5000)
			if shell == "powershell" {
				command += "[IO.File]::WriteAllText((Join-Path (Get-Location) 'child/value.txt'), '中文🙂'); Set-Location child"
			} else {
				command += "printf '中文🙂' > child/value.txt\ncd child"
			}
			callOK(t, s, "Bash", map[string]any{"shell": shell, "cwd": root, "command": command})
			callOK(t, s, "Read", map[string]any{"file_path": "value.txt"})
			b, err := os.ReadFile(filepath.Join(root, "child", "value.txt"))
			if err != nil || string(b) != "中文🙂" {
				t.Fatalf("long script result: %q %v", b, err)
			}
		})
	}
}

func TestBashLongBackgroundFailure(t *testing.T) {
	s, m := testSession(t, nil, false)
	command := strings.Repeat("# padding\n", 10000) + "sleep 1; exit 7"
	if runtime.GOOS == "windows" {
		command = strings.Repeat("# padding\n", 10000) + "Start-Sleep -Seconds 1; exit 7"
	}
	callOK(t, s, "Bash", map[string]any{"command": command, "run_in_background": true})
	var id string
	var scriptPath string
	m.codingMu.Lock()
	for _, st := range m.codingSessions {
		st.mu.Lock()
		for k, task := range st.tasks {
			id = k
			scriptPath = task.scriptPath
		}
		st.mu.Unlock()
	}
	m.codingMu.Unlock()
	r, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "TaskOutput", Arguments: map[string]any{"task_id": id, "timeout": 10000}})
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Status   string `json:"status"`
		ExitCode int    `json:"exit_code"`
	}
	decodeStructured(t, r, &result)
	if !r.IsError || result.Status != "completed" || result.ExitCode != 7 {
		t.Fatalf("incorrect exit result: %+v (isError=%v)", result, r.IsError)
	}
	if scriptPath == "" {
		t.Fatal("background script was not materialized")
	}
	if _, err := os.Stat(scriptPath); !os.IsNotExist(err) {
		t.Fatalf("finished script not removed: %v", err)
	}
}
