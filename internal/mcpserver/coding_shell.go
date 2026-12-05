package mcpserver

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	runtimeprocess "github.com/hicancan/local-runtime-mcp/internal/process"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type codingTask struct {
	id, outputPath, cwdPath, command string
	done                             chan struct{}
	stop                             chan struct{}
	stopOnce                         sync.Once
	result                           runtimeprocess.Result
	err                              error
}
type bashInput struct {
	Command     string `json:"command"`
	Timeout     int    `json:"timeout,omitempty"`
	Description string `json:"description,omitempty"`
	Background  bool   `json:"run_in_background,omitempty"`
}
type taskOutputInput struct {
	TaskID  string `json:"task_id"`
	Block   *bool  `json:"block,omitempty"`
	Timeout int    `json:"timeout,omitempty"`
}
type taskStopInput struct {
	TaskID string `json:"task_id"`
}

func shellCommand(command string) (string, []string, error) {
	if runtime.GOOS == "windows" {
		program, err := exec.LookPath("pwsh.exe")
		if err != nil {
			program, err = exec.LookPath("powershell.exe")
		}
		if err != nil {
			return "", nil, err
		}
		script := `$OutputEncoding = [Console]::OutputEncoding = [System.Text.UTF8Encoding]::new(); if ($PSStyle) { $PSStyle.OutputRendering = 'PlainText' }; $global:LASTEXITCODE = 0; & {` + "\n" + command + "\n" + `}; $ok = $?; $code = if ($ok) { 0 } elseif ($global:LASTEXITCODE -ne 0) { $global:LASTEXITCODE } else { 1 }; if ($code -eq 0) { [System.IO.File]::WriteAllText($env:LRMCP_CWD_CAPTURE, (Get-Location).ProviderPath, [System.Text.UTF8Encoding]::new($false)) }; exit $code`
		return program, []string{"-NoProfile", "-NonInteractive", "-Command", script}, nil
	}
	return "bash", []string{"-lc", "{\n" + command + "\n}; lrmcp_status=$?; if [ \"$lrmcp_status\" -eq 0 ]; then pwd -P > \"$LRMCP_CWD_CAPTURE\"; fi; exit \"$lrmcp_status\""}, nil
}

func taskOutput(task *codingTask) (string, bool, error) {
	if task.err != nil {
		return "", false, task.err
	}
	semanticExit := task.result.ExitCode == 1 && regexp.MustCompile(`(?i)^\s*(rg|grep|diff|test)(?:\s|$)`).MatchString(task.command) && !strings.ContainsAny(task.command, "\n;|&")
	if task.result.ExitCode != 0 && !semanticExit {
		text, truncated, err := failureOutput(task)
		if err != nil {
			return "", false, err
		}
		return text, truncated, errors.New(text)
	}
	text, err := taskSnapshot(task.outputPath)
	return text, false, err
}

func taskSnapshot(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	if info.Size() > 30000 {
		preview, err := io.ReadAll(io.LimitReader(file, 2000))
		if err != nil {
			return "", err
		}
		for !utf8.Valid(preview) && len(preview) > 0 {
			preview = preview[:len(preview)-1]
		}
		if i := strings.LastIndexByte(string(preview), '\n'); i > len(preview)/2 {
			preview = preview[:i]
		}
		return fmt.Sprintf("<persisted-output>\nOutput too large (%.1fKB). Full output saved to: %s\n\nPreview (first 2.0KB):\n%s\n...\n</persisted-output>", float64(info.Size())/1024, path, string(preview)), nil
	}
	b, err := io.ReadAll(io.LimitReader(file, 30001))
	if err != nil {
		return "", err
	}
	if len(b) > 30000 {
		return taskSnapshot(path)
	}
	if len(b) == 0 {
		return "(Bash completed with no output)", nil
	}
	return string(b), nil
}

func failureOutput(task *codingTask) (string, bool, error) {
	file, err := os.Open(task.outputPath)
	if err != nil {
		return "", false, err
	}
	defer file.Close()
	suffix := ""
	if task.result.TimedOut {
		suffix = "\n<error>Command was aborted before completion</error>"
	}
	reader := bufio.NewReader(io.MultiReader(strings.NewReader(fmt.Sprintf("Exit code %d\n", task.result.ExitCode)), file, strings.NewReader(suffix)))
	first := make([]rune, 0, 11024)
	tail := make([]rune, 5000)
	total := 0
	for {
		r, _, e := reader.ReadRune()
		if errors.Is(e, io.EOF) {
			break
		}
		if e != nil {
			return "", false, e
		}
		if len(first) < 11024 {
			first = append(first, r)
		}
		tail[total%len(tail)] = r
		total++
	}
	if total <= 11024 {
		return string(first), false, nil
	}
	end := make([]rune, 0, 5000)
	start := total % len(tail)
	end = append(end, tail[start:]...)
	end = append(end, tail[:start]...)
	return string(first[:5000]) + fmt.Sprintf("\n\n... [%d characters truncated] ...\n\n", total-10000) + string(end) + "\n\nFull output saved to: " + task.outputPath, true, nil
}

func (s *codingSession) closeTasks() {
	s.mu.Lock()
	s.closed = true
	tasks := make([]*codingTask, 0, len(s.tasks))
	artifacts := append([]string(nil), s.artifacts...)
	for _, task := range s.tasks {
		tasks = append(tasks, task)
	}
	s.mu.Unlock()
	for _, task := range tasks {
		task.stopOnce.Do(func() { close(task.stop) })
		<-task.done
		_ = os.Remove(task.cwdPath)
		_ = os.Remove(task.outputPath)
	}
	for _, path := range artifacts {
		_ = os.Remove(path)
	}
}

func isRemoteShellWire(wire string) bool {
	switch strings.ToLower(strings.TrimSpace(wire)) {
	case "http", "openai", "cloudflare":
		return true
	default:
		return false
	}
}

func defaultBashTimeoutMS(wire string) int {
	if isRemoteShellWire(wire) {
		return 15000
	}
	return 120000
}

func bashToolDescription(wire string) string {
	defTimeout := defaultBashTimeoutMS(wire)
	shellHeader := "Executes a shell command and returns its output."
	shellNote := ""
	if runtime.GOOS == "windows" {
		shellHeader = "Executes a shell command in PowerShell 7 (pwsh.exe) on Windows and returns its output."
		shellNote = "\n- Use PowerShell syntax (e.g., `@' ... '@ | python -` instead of POSIX `<< 'EOF'`, `;` instead of `&&`). Do NOT wrap commands in `powershell -Command`."
	}
	return fmt.Sprintf(`%s%s

- Working directory persists between foreground calls, but prefer absolute paths when unambiguous. Shell state (env vars, functions) does not persist; each call runs in a fresh shell initialized from the session working directory.
- IMPORTANT: Avoid using this tool to run find, grep, cat, head, tail, sed, awk, or echo commands, unless explicitly instructed or after you have verified that a dedicated tool cannot accomplish your task. Instead, use the appropriate dedicated tool (Read, Edit, Write, Glob, Grep) as this will provide a much better experience.
- timeout is in milliseconds: default %d, max 600000 for a foreground command. Commands exceeding the foreground timeout automatically move to the background and return a task_id and output file path.
- run_in_background runs the command detached and returns a task_id and output file path that you can inspect with Read or TaskOutput. No & needed.

# Git
- Interactive flags (-i, e.g. git rebase -i, git add -i) are not supported in this environment.
- Use the gh CLI for GitHub operations (PRs, issues, API).
- Commit or push only when the user asks. If on the default branch, branch first.`, shellHeader, shellNote, defTimeout)
}

func shellToolSpecs(m *Managed, wire string) []toolSpec {
	get := func(ctx context.Context, req *mcp.CallToolRequest) *codingSession {
		sid, _, _, _, _ := resolveCaller(ctx, m, req.Session, wire, "")
		return m.codingState(sid)
	}
	bash := tool("Bash", "Execute command", bashToolDescription(wire), true, false, false, true)
	output := tool("TaskOutput", "Read task output", "Read or wait for a background task started in this session.", true, false, true, false)
	stop := tool("TaskStop", "Stop task", "Stop a background task started in this session.", true, false, false, true)
	return []toolSpec{
		{name: "Bash", register: func(server *mcp.Server) {
			mcp.AddTool(server, bash, func(ctx context.Context, req *mcp.CallToolRequest, in bashInput) (*mcp.CallToolResult, any, error) {
				if m.isReadOnlyCall(ctx) {
					return codingResult("", errors.New("shell is disabled in read-only mode")), nil, nil
				}
				if strings.TrimSpace(in.Command) == "" {
					return codingResult("", errors.New("command is required")), nil, nil
				}
				if in.Timeout < 0 || in.Timeout > 600000 {
					return codingResult("", errors.New("timeout must be between 1 and 600000 milliseconds")), nil, nil
				}
				timeout := in.Timeout
				if timeout == 0 {
					timeout = defaultBashTimeoutMS(wire)
				}
				program, args, err := shellCommand(in.Command)
				if err != nil {
					return codingResult("", err), nil, nil
				}
				home, err := os.UserHomeDir()
				if err != nil {
					return codingResult("", err), nil, nil
				}
				dir := filepath.Join(home, ".lrmcp", "artifacts", "tasks")
				if err = os.MkdirAll(dir, 0700); err != nil {
					return codingResult("", err), nil, nil
				}
				file, err := os.CreateTemp(dir, "task-*.txt")
				if err != nil {
					return codingResult("", err), nil, nil
				}
				cwdFile, err := os.CreateTemp(dir, "cwd-*.tmp")
				if err != nil {
					file.Close()
					os.Remove(file.Name())
					return codingResult("", err), nil, nil
				}
				cwdPath := cwdFile.Name()
				cwdFile.Close()
				os.Remove(cwdPath)
				task := &codingTask{id: shortTaskID(), outputPath: file.Name(), cwdPath: cwdPath, command: in.Command, done: make(chan struct{}), stop: make(chan struct{})}
				s := get(ctx, req)
				s.mu.Lock()
				if s.closed {
					s.mu.Unlock()
					file.Close()
					os.Remove(file.Name())
					os.Remove(cwdPath)
					return codingResult("", errors.New("session is closed")), nil, nil
				}
				cwd := s.cwd
				s.tasks[task.id] = task
				s.mu.Unlock()
				startedAt := time.Now()
				yieldMS := 1
				if !in.Background {
					yieldMS = min(timeout, 15000)
					if yieldMS < 1 {
						yieldMS = 1
					}
				}
				res, err := m.process.Run(ctx, runtimeprocess.Options{
					Program:        program,
					Args:           args,
					Directory:      cwd,
					Environment:    map[string]string{"LRMCP_CWD_CAPTURE": cwdPath, "NO_COLOR": "1"},
					Output:         file,
					YieldTimeMS:    yieldMS,
					TimeoutSeconds: 86400,
				})
				if err != nil {
					file.Close()
					task.err = err
					close(task.done)
					os.Remove(file.Name())
					os.Remove(cwdPath)
					s.mu.Lock()
					delete(s.tasks, task.id)
					s.mu.Unlock()
					return codingResult("", err), nil, nil
				}
				if !res.Running {
					_ = file.Close()
					task.result = res
					close(task.done)
				} else {
					go func() {
						defer close(task.done)
						defer file.Close()
						stopping := false
						for {
							select {
							case <-task.stop:
								if !stopping {
									next, e := m.process.Continue(context.Background(), runtimeprocess.ContinueOptions{SessionID: res.SessionID, Terminate: true, YieldTimeMS: 1000})
									if e != nil {
										task.err = e
										return
									}
									if !next.Running {
										task.result = next
										return
									}
									stopping = true
								}
							default:
							}
							next, e := m.process.Continue(context.Background(), runtimeprocess.ContinueOptions{SessionID: res.SessionID, YieldTimeMS: 1000})
							if e != nil {
								task.err = e
								return
							}
							if !next.Running {
								task.result = next
								return
							}
						}
					}()
				}
				if !in.Background {
					if !res.Running {
						<-task.done
					} else {
						remaining := time.Duration(timeout)*time.Millisecond - time.Since(startedAt)
						if remaining < 0 {
							remaining = 0
						}
						timer := time.NewTimer(remaining)
						defer timer.Stop()
						select {
						case <-task.done:
						case <-timer.C:
							return codingResult(fmt.Sprintf("Command did not complete within its %ds timeout and was moved to the background (ID: %s). Output file: %s. Use Read or TaskOutput to inspect progress, or TaskStop to terminate.", max(1, (timeout+500)/1000), task.id, task.outputPath), nil), nil, nil
						case <-ctx.Done():
							task.stopOnce.Do(func() { close(task.stop) })
							return codingResult("", ctx.Err()), nil, nil
						}
					}
					if task.result.ExitCode == 0 && task.err == nil {
						if b, e := os.ReadFile(task.cwdPath); e == nil {
							p := strings.TrimSpace(string(b))
							if info, e := os.Stat(p); e == nil && info.IsDir() {
								s.mu.Lock()
								s.cwd = p
								s.mu.Unlock()
							}
						}
					}
					os.Remove(task.cwdPath)
					text, failTruncated, e := taskOutput(task)
					info, statErr := os.Stat(task.outputPath)
					keepFile := failTruncated || (e == nil && statErr == nil && info.Size() > 30000)
					if !keepFile {
						_ = os.Remove(task.outputPath)
						s.mu.Lock()
						delete(s.tasks, task.id)
						s.mu.Unlock()
					} else if failTruncated {
						s.mu.Lock()
						delete(s.tasks, task.id)
						s.artifacts = append(s.artifacts, task.outputPath)
						s.mu.Unlock()
					}
					if e != nil {
						if text == "" {
							text = e.Error()
						}
						return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, nil
					}
					return codingResult(text, nil), nil, nil
				}
				return codingResult(fmt.Sprintf("Command is running in background (ID: %s). Output file: %s. Use Read or TaskOutput to inspect progress, or TaskStop to terminate.", task.id, task.outputPath), nil), nil, nil
			})
		}},
		{name: "TaskOutput", readOnly: true, register: func(server *mcp.Server) {
			mcp.AddTool(server, output, func(ctx context.Context, req *mcp.CallToolRequest, in taskOutputInput) (*mcp.CallToolResult, any, error) {
				s := get(ctx, req)
				s.mu.Lock()
				task := s.tasks[in.TaskID]
				s.mu.Unlock()
				if task == nil {
					return codingResult("", errors.New("task not found in this session")), nil, nil
				}
				if in.Timeout < 0 || in.Timeout > 600000 {
					return codingResult("", errors.New("invalid timeout")), nil, nil
				}
				block := in.Block == nil || *in.Block
				ms := in.Timeout
				if ms == 0 {
					ms = 30000
				}
				if block {
					timer := time.NewTimer(time.Duration(ms) * time.Millisecond)
					defer timer.Stop()
					select {
					case <-task.done:
					case <-timer.C:
					case <-ctx.Done():
						return codingResult("", ctx.Err()), nil, nil
					}
				}
				select {
					case <-task.done:
						os.Remove(task.cwdPath)
						text, _, e := taskOutput(task)
						if e != nil {
						if text == "" {
							text = e.Error()
						}
						return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, nil
					}
					return codingResult(text, nil), nil, nil
				default:
					text, e := taskSnapshot(task.outputPath)
					return codingResult(text, e), nil, nil
				}
			})
		}},
		{name: "TaskStop", register: func(server *mcp.Server) {
			mcp.AddTool(server, stop, func(ctx context.Context, req *mcp.CallToolRequest, in taskStopInput) (*mcp.CallToolResult, any, error) {
				if m.isReadOnlyCall(ctx) {
					return codingResult("", errors.New("task stop is disabled in read-only mode")), nil, nil
				}
				s := get(ctx, req)
				s.mu.Lock()
				task := s.tasks[in.TaskID]
				s.mu.Unlock()
				if task == nil {
					return codingResult("", errors.New("task not found in this session")), nil, nil
				}
				task.stopOnce.Do(func() { close(task.stop) })
				select {
				case <-task.done:
					os.Remove(task.cwdPath)
					return codingResult("Task stopped.", nil), nil, nil
				case <-ctx.Done():
					return codingResult("", ctx.Err()), nil, nil
				}
			})
		}},
	}
}
