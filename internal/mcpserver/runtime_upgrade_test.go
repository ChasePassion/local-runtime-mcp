package mcpserver

import (
	"bytes"
	"context"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestTaskEventAndRecovery(t *testing.T) {
	s, _ := testWireSession(t, nil, false, "http", 5000)
	cmd := "sleep 0.4; echo 178; read n; echo $((n+1))"
	if runtime.GOOS == "windows" {
		cmd = "Start-Sleep -Milliseconds 400; Write-Output 178; [int]([Console]::ReadLine())+1"
	}
	callOK(t, s, "Bash", map[string]any{"command": cmd, "run_in_background": true})
	var list struct {
		Tasks []struct {
			ID string `json:"task_id"`
		}
	}
	decodeStructured(t, callOK(t, s, "TaskOutput", map[string]any{"list": true}), &list)
	if len(list.Tasks) != 1 {
		t.Fatal(list)
	}
	id := list.Tasks[0].ID
	var out struct {
		Output string
		Next   int64 `json:"next_cursor"`
		Exit   *int  `json:"exit_code"`
	}
	decodeStructured(t, callOK(t, s, "TaskOutput", map[string]any{"task_id": id, "until_regex": "178", "cursor": 0}), &out)
	if out.Next < 3 || out.Exit != nil {
		t.Fatal(out)
	}
	decodeStructured(t, callOK(t, s, "TaskOutput", map[string]any{"task_id": id, "cursor": out.Next, "input": "40\n"}), &out)
	if out.Exit == nil || strings.TrimSpace(out.Output) != "41" {
		t.Fatal(out)
	}
}
func TestPTYMirrorsInteractiveOutput(t *testing.T) {
	s, _ := testSession(t, nil, false)
	cmd := "read n; echo $((n+1))"
	if runtime.GOOS == "windows" {
		cmd = "[int]([Console]::ReadLine())+1"
	}
	callOK(t, s, "Bash", map[string]any{"command": cmd, "tty": true, "run_in_background": true})
	var list struct {
		Tasks []struct {
			ID string `json:"task_id"`
		}
	}
	decodeStructured(t, callOK(t, s, "TaskOutput", map[string]any{"list": true}), &list)
	if len(list.Tasks) != 1 {
		t.Fatal(list)
	}
	var result struct {
		Output string
		Exit   *int `json:"exit_code"`
	}
	decodeStructured(t, callOK(t, s, "TaskOutput", map[string]any{"task_id": list.Tasks[0].ID, "columns": 100, "rows": 30, "input": "81\r", "timeout": 8000}), &result)
	if result.Exit == nil || !strings.Contains(result.Output, "82") {
		t.Fatalf("PTY result %+v", result)
	}
}
func TestBashReadEditsAndTail(t *testing.T) {
	s, _ := testSession(t, nil, false)
	dir := t.TempDir()
	p := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(p, []byte("101\n202\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := "cat a.txt"
	if runtime.GOOS == "windows" {
		cmd = "Get-Content a.txt"
	}
	callOK(t, s, "Bash", map[string]any{"cwd": dir, "command": cmd})
	callOK(t, s, "Edit", map[string]any{"file_path": p, "old_string": "101", "new_string": "303"})
	if e := os.WriteFile(p, []byte(strings.Repeat("0\n", 600000)+"56789\n"), 0600); e != nil {
		t.Fatal(e)
	}
	r := callOK(t, s, "Read", map[string]any{"file_path": p, "tail": 1})
	if v := r.Content[0].(*mcp.TextContent).Text; !strings.HasSuffix(v, "\t56789\n") || len(v) > 32 {
		t.Fatal(len(v))
	}
}
func TestParallelTaskAndFileCalls(t *testing.T) {
	s, _ := testWireSession(t, nil, false, "http", 5000)
	dir := t.TempDir()
	p := filepath.Join(dir, "a.txt")
	callOK(t, s, "Write", map[string]any{"file_path": p, "content": "123"})
	cmd := "sleep 8"
	if runtime.GOOS == "windows" {
		cmd = "Start-Sleep -Seconds 8"
	}
	callOK(t, s, "Bash", map[string]any{"command": cmd, "run_in_background": true})
	var l struct {
		Tasks []struct {
			ID string `json:"task_id"`
		}
	}
	decodeStructured(t, callOK(t, s, "TaskOutput", map[string]any{"list": true}), &l)
	id := l.Tasks[0].ID
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			r, e := s.CallTool(ctx, &mcp.CallToolParams{Name: "TaskOutput", Arguments: map[string]any{"task_id": id, "timeout": 1400}})
			if e != nil || r.IsError {
				t.Errorf("wait: %v", e)
			}
		})
	}
	time.Sleep(100 * time.Millisecond)
	reads := time.Now()
	var readers sync.WaitGroup
	for range 6 {
		readers.Go(func() {
			r, e := s.CallTool(ctx, &mcp.CallToolParams{Name: "Read", Arguments: map[string]any{"file_path": p}})
			if e != nil || r.IsError {
				t.Errorf("read: %v", e)
			}
		})
	}
	readers.Wait()
	if time.Since(reads) >= 1300*time.Millisecond {
		t.Error("reads queued behind task waits")
	}
	wg.Wait()
	callOK(t, s, "TaskStop", map[string]any{"task_id": id})
	if ctx.Err() != nil {
		t.Fatal(ctx.Err())
	}
}
func TestMediaRendering(t *testing.T) {
	for _, ext := range []string{".pdf", ".mp4"} {
		t.Run(ext, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "x"+ext)
			var cmd *exec.Cmd
			if ext == ".pdf" {
				if exec.Command("python", "-I", "-c", "import pymupdf").Run() != nil {
					t.Skip("PyMuPDF unavailable")
				}
				cmd = exec.Command("python", "-I", "-c", "import pymupdf,sys;d=pymupdf.open();d.new_page();d.new_page();d.save(sys.argv[1])", p)
			} else {
				if _, e := exec.LookPath("ffmpeg"); e != nil {
					t.Skip("ffmpeg unavailable")
				}
				cmd = exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc=size=96x64:rate=10", "-t", "2", "-c:v", "mpeg4", p)
			}
			if b, e := cmd.CombinedOutput(); e != nil {
				t.Fatalf("%v %s", e, b)
			}
			r := readMedia(context.Background(), p, codingReadInput{Pages: "1-2", Frames: 3})
			if r.IsError {
				t.Fatal(r.Content[0].(*mcp.TextContent).Text)
			}
			cfg, e := jpeg.DecodeConfig(bytes.NewReader(r.Content[0].(*mcp.ImageContent).Data))
			if e != nil || cfg.Width == 0 || ext == ".pdf" && cfg.Height < 2000 || ext == ".mp4" && cfg.Width != 1440 {
				t.Fatal(cfg, e)
			}
		})
	}
}
func TestTokenBudget(t *testing.T) {
	s, _ := testSession(t, nil, false)
	p := filepath.Join(t.TempDir(), "s.txt")
	if e := os.WriteFile(p, []byte(strings.Repeat("汉字 hello 123\n", 1000)), 0600); e != nil {
		t.Fatal(e)
	}
	v := callOK(t, s, "Read", map[string]any{"file_path": p, "max_output_tokens": 180}).Content[0].(*mcp.TextContent).Text
	if n := estimateTokens(v); n > 180 || n < 130 {
		t.Fatal(n)
	}
}

func TestZCodeEstimates(t *testing.T) {
	for text, want := range map[string]int{"": 0, "abc": 1, "你好": 2, "界a": 1, "\U0001f600\U0001f600": 2, "\U00020000A": 1, "一鿿": 2, "αβ\U0001d11e": 2, "A中\U0001f600\n": 2} {
		if got := estimateTokens(text); got != want {
			t.Fatalf("%q got %d want %d", text, got, want)
		}
	}
}

func TestSamePathConcurrentCommits(t *testing.T) {
	s, _ := testSession(t, nil, false)
	p := filepath.Join(t.TempDir(), "n")
	callOK(t, s, "Write", map[string]any{"file_path": p, "content": "100"})
	results := make(chan bool, 2)
	for _, v := range []string{"200", "300"} {
		go func() {
			r, e := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "Edit", Arguments: map[string]any{"file_path": p, "old_string": "100", "new_string": v}})
			results <- e == nil && !r.IsError
		}()
	}
	if <-results == <-results {
		t.Fatal("expected exactly one edit to commit")
	}
}

func TestCompletionConsumedOnce(t *testing.T) {
	s := &codingSession{tasks: map[string]*codingTask{}}
	for _, id := range []string{"a", "b"} {
		task := &codingTask{id: id, done: make(chan struct{})}
		task.background.Store(true)
		close(task.done)
		s.tasks[id] = task
	}
	s.tasks["a"].notified.Store(true)
	if s.notices(-1) == "" || !s.tasks["b"].notified.Load() || s.notices(-1) != "" {
		t.Fatal("completion not delivered exactly once")
	}
}
