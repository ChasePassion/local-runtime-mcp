package mcpserver

import (
	"bufio"
	"context"
	"encoding/json"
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

	runtimeprocess "github.com/hicancan/local-runtime-mcp/internal/process"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type codingTask struct {
	startedAt                                    time.Time
	readOffset                                   int64
	readMu                                       sync.Mutex
	inputCh                                      chan string
	id, outputPath, cwdPath, scriptPath, command string
	done                                         chan struct{}
	stop                                         chan struct{}
	stopOnce                                     sync.Once
	result                                       runtimeprocess.Result
	err                                          error
}
type bashInput struct {
	Command     string `json:"command"`
	Timeout     int    `json:"timeout,omitempty"`
	Description string `json:"description,omitempty"`
	Background  bool   `json:"run_in_background,omitempty"`
	Shell       string `json:"shell,omitempty"`
	CWD         string `json:"cwd,omitempty"`
}
type taskOutputInput struct {
	TailBytes int    `json:"tail_bytes,omitempty"`
	FromStart bool   `json:"from_start,omitempty"`
	Input     string `json:"input,omitempty"`

	TaskID  string `json:"task_id"`
	Block   *bool  `json:"block,omitempty"`
	Timeout int    `json:"timeout,omitempty"`
}
type taskStopInput struct {
	TaskID string `json:"task_id"`
}

func shellCommand(command, shell string) (string, []string, error) {
	shell = strings.ToLower(strings.TrimSpace(shell))
	if shell == "" {
		shell = strings.ToLower(strings.TrimSpace(os.Getenv("LRMCP_SHELL")))
	}
	if shell == "" {
		if runtime.GOOS == "windows" {
			shell = "powershell"
		} else {
			shell = "bash"
		}
	}
	if shell == "powershell" || shell == "pwsh" {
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
	if shell != "bash" && shell != "git-bash" {
		return "", nil, fmt.Errorf("unknown shell %q; use bash or powershell", shell)
	}
	program, pwd := "bash", "pwd -P"
	bootstrap := ""
	if runtime.GOOS == "windows" {
		var err error
		program, err = gitBashPath()
		if err != nil {
			return "", nil, err
		}
		pwd = "pwd -W"
		// Git Bash's launcher may prepend its own tools to PATH. Select native
		// OpenSSH after startup, while retaining all other Git/MSYS tool paths.
		bootstrap = "if [ -n \"${LRMCP_NATIVE_SSH_DIR:-}\" ]; then\n  lrmcp_ssh_dir=\"$(cygpath -u \"$LRMCP_NATIVE_SSH_DIR\")\" && export PATH=\"$lrmcp_ssh_dir:$PATH\"\n  unset lrmcp_ssh_dir\nfi\n"
	}
	return program, []string{"-c", bootstrap + "{\n" + command + "\n}; lrmcp_status=$?; if [ \"$lrmcp_status\" -eq 0 ]; then " + pwd + " > \"$LRMCP_CWD_CAPTURE\"; fi; exit \"$lrmcp_status\""}, nil
}

func shellEnvironment(cwdPath, scriptPath string) map[string]string {
	env := map[string]string{"LRMCP_CWD_CAPTURE": cwdPath, "NO_COLOR": "1", "PYTHONUTF8": "1", "PYTHONIOENCODING": "utf-8", "CHERE_INVOKING": "1"}
	if filepath.Ext(scriptPath) == ".sh" {
		env["TERM"] = "dumb"
		if runtime.GOOS == "windows" {
			env["LANG"], env["LC_ALL"] = "C.UTF-8", "C.UTF-8"
			root := os.Getenv("SystemRoot")
			if root == "" {
				root = os.Getenv("WINDIR")
			}
			env["LRMCP_NATIVE_SSH_DIR"] = ""
			if root != "" {
				dir := filepath.Join(root, "System32", "OpenSSH")
				if info, err := os.Stat(filepath.Join(dir, "ssh.exe")); err == nil && !info.IsDir() {
					env["LRMCP_NATIVE_SSH_DIR"] = dir
				}
			}
		}
	}
	return env
}

func gitBashPath() (string, error) {
	if p := os.Getenv("LRMCP_GIT_BASH"); p != "" {
		return exec.LookPath(p)
	}
	var candidates []string
	if git, err := exec.LookPath("git.exe"); err == nil {
		dir := filepath.Dir(git)
		candidates = append(candidates, filepath.Join(dir, "bash.exe"), filepath.Join(dir, "..", "bin", "bash.exe"), filepath.Join(dir, "..", "..", "bin", "bash.exe"))
	}
	for _, root := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"), filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs")} {
		if root != "" {
			candidates = append(candidates, filepath.Join(root, "Git", "bin", "bash.exe"))
		}
	}
	for _, p := range candidates {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p, nil
		}
	}
	return "", errors.New("Git Bash not found; set LRMCP_GIT_BASH to its bash.exe path, or use shell=powershell")
}

// Pass only a script path to CreateProcess, regardless of command length.
// A file also leaves stdin available to commands inside the script.
func shellScriptFile(args []string, dir string) ([]string, string, error) {
	powershell := len(args) >= 2 && args[len(args)-2] == "-Command"
	pattern := "script-*.sh"
	if powershell {
		pattern = "script-*.ps1"
	}
	file, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return nil, "", err
	}
	path := file.Name()
	script := args[len(args)-1]
	if powershell {
		script = "\uFEFF" + script
	} // Windows PowerShell 5.1 needs the UTF-8 BOM.
	_, err = file.WriteString(script)
	closeErr := file.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(path)
		return nil, "", err
	}
	if powershell {
		args = append(append([]string(nil), args[:len(args)-2]...), "-ExecutionPolicy", "Bypass", "-File", path)
	} else {
		args = []string{"--noprofile", "--norc", filepath.ToSlash(path)}
	}
	return args, path, nil
}

func taskOutputResult(task *codingTask, completed bool) *mcp.CallToolResult {
	return task.delta(completed, taskOutputInput{}, 0)
}
func (task *codingTask) delta(completed bool, in taskOutputInput, capped int) *mcp.CallToolResult {
	task.readMu.Lock()
	defer task.readMu.Unlock()
	f, e := os.Open(task.outputPath)
	if e != nil {
		return codingResult("", e)
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil {
		return codingResult("", e)
	}
	end := info.Size()
	start := min(task.readOffset, end)
	if in.FromStart {
		start = 0
	}
	delta := end - start
	tail := int64(in.TailBytes)
	if tail <= 0 {
		tail = 8192
	}
	tail = min(tail, 24000)
	status := "running"
	failed := false
	payload := map[string]any{"task_id": task.id, "elapsed_sec": int(time.Since(task.startedAt).Seconds()), "bytes_total": end, "bytes_delta": delta, "output_path": task.outputPath}
	if completed {
		status = "completed"
		payload["exit_code"] = task.result.ExitCode
		failed = task.result.ExitCode != 0 && !(task.result.ExitCode == 1 && semanticNoMatchCommand.MatchString(task.command) && !strings.ContainsAny(task.command, "\r\n;|&"))
		if task.err != nil {
			status = "failed"
			failed = true
			delete(payload, "exit_code")
			payload["error"] = task.err.Error()
		}
	} else if delta == 0 {
		start = max(0, end-1024)
		payload["no_new_output"] = true
	}
	if capped > 0 {
		payload["wait_capped_ms"] = capped
	}
	text, e := previewRange(f, start, end, tail, task.outputPath)
	if e != nil {
		return codingResult("", e)
	}
	task.readOffset = end
	payload["output"] = text
	payload["status"] = status
	data, _ := json.Marshal(payload)
	return &mcp.CallToolResult{IsError: failed, Content: []mcp.Content{&mcp.TextContent{Text: string(data)}}}
}
func taskTail(path string) string {
	f, e := os.Open(path)
	if e != nil {
		return ""
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil {
		return ""
	}
	v, _ := previewRange(f, max(0, info.Size()-2048), info.Size(), 2048, path)
	return "\n" + v
}
func (m *Managed) blockLimit() int {
	if m.remoteMaxBlockMS > 0 {
		return min(600000, m.remoteMaxBlockMS)
	}
	return 15000
}
func heartbeat(ctx context.Context, req *mcp.CallToolRequest, path string) func() {
	if req == nil || req.Params == nil || req.Session == nil || req.Params.GetProgressToken() == nil {
		return func() {}
	}
	token := req.Params.GetProgressToken()
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for sec := 5; ; sec += 5 {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				msg := fmt.Sprintf("%ds", sec)
				if path != "" {
					if info, e := os.Stat(path); e == nil {
						msg += fmt.Sprintf(", %d bytes", info.Size())
					}
				}
				if req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{ProgressToken: token, Progress: float64(sec), Message: msg}) != nil {
					return
				}
			}
		}
	}()
	return cancel
}

var semanticNoMatchCommand = regexp.MustCompile(`(?i)^\s*(?:rg|grep|diff|test|git[\t ]+grep)(?:\s|$)`)

func taskOutput(task *codingTask) (string, bool, error) {
	if task.err != nil {
		return "", false, task.err
	}
	// Restrict no-match handling to recognizable standalone commands. A compound
	// command's final failure may belong to another operation.
	semanticExit := task.result.ExitCode == 1 && semanticNoMatchCommand.MatchString(task.command) && !strings.ContainsAny(task.command, "\r\n;|&")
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
		return previewRange(file, 0, info.Size(), 6144, path)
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
	return strings.ToValidUTF8(string(b), "\uFFFD"), nil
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
		_ = os.Remove(task.scriptPath)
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
		shellHeader = "Executes a shell command in PowerShell or Git Bash on Windows and returns its output."
		shellNote = "\n- For shell=\"powershell\", use PowerShell syntax (e.g., `@' ... '@ | python -`). Do NOT wrap commands in `powershell -Command`."
		shellNote += "\n- Set shell=\"bash\" for Git Bash: POSIX heredocs, pipes, ssh, and /e/path syntax. Set shell=\"powershell\" for PowerShell. Default is PowerShell unless LRMCP_SHELL is set. Git Bash is discovered from Git for Windows or LRMCP_GIT_BASH; the Windows WSL bash.exe is not used."
		shellNote += "\n- Git Bash runs as a non-login shell with UTF-8 locale; installed Windows OpenSSH is preferred while other Git/MSYS tools remain available."
	}
	return fmt.Sprintf(`%s%s

- Working directory persists between foreground calls, but prefer absolute paths when unambiguous. Shell state (env vars, functions) does not persist; each call runs in a fresh shell initialized from the session working directory.
- cwd optionally selects a working directory for this command without a cd prefix (use native absolute paths, e.g. E:/code/project). On foreground success the final directory becomes the session working directory.
- IMPORTANT: Avoid using this tool to run find, grep, cat, head, tail, sed, awk, or echo commands, unless explicitly instructed or after you have verified that a dedicated tool cannot accomplish your task. Instead, use the appropriate dedicated tool (Read, Edit, Write, Glob, Grep) as this will provide a much better experience.
- timeout is in milliseconds: default %d, max 600000 for a foreground command. Commands exceeding the foreground timeout automatically move to the background and return a task_id and output file path.
- run_in_background runs the command detached and returns a task_id and output file path. Use TaskOutput to inspect progress or wait for completion; do not poll with Start-Sleep plus Get-Content. No & needed.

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
	desc := bashToolDescription(wire)
	if isRemoteShellWire(wire) {
		desc = strings.Replace(desc, "default 15000, max 600000", fmt.Sprintf("default and maximum wait %d", m.blockLimit()), 1)
	}
	bash := tool("Bash", "Execute command", desc, true, false, false, true)
	output := tool("TaskOutput", "Read task output", "Read or wait for a background task started in this session. Returns task_id, status (running/completed/failed), output, and exit_code when completed. block=true waits, block=false snapshots progress. Reads deltas by default. Use from_start for replay, tail_bytes to adjust preview, input to send stdin including any newline.", true, false, true, false)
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
					if isRemoteShellWire(wire) {
						timeout = m.blockLimit()
					}
				}
				if isRemoteShellWire(wire) {
					timeout = min(timeout, m.blockLimit())
				}
				program, args, err := shellCommand(in.Command, in.Shell)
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
				args, scriptPath, err := shellScriptFile(args, dir)
				if err != nil {
					file.Close()
					os.Remove(file.Name())
					return codingResult("", err), nil, nil
				}
				task := &codingTask{inputCh: make(chan string, 16), startedAt: time.Now(), id: shortTaskID(), outputPath: file.Name(), cwdPath: cwdPath, scriptPath: scriptPath, command: in.Command, done: make(chan struct{}), stop: make(chan struct{})}
				s := get(ctx, req)
				s.mu.Lock()
				if s.closed {
					s.mu.Unlock()
					file.Close()
					os.Remove(file.Name())
					os.Remove(cwdPath)
					os.Remove(scriptPath)
					return codingResult("", errors.New("session is closed")), nil, nil
				}
				cwd := s.cwd
				if in.CWD != "" {
					cwd, err = s.path(in.CWD)
					if err != nil {
						s.mu.Unlock()
						file.Close()
						os.Remove(file.Name())
						os.Remove(scriptPath)
						return codingResult("", err), nil, nil
					}
				}
				s.tasks[task.id] = task
				s.mu.Unlock()
				startedAt := task.startedAt
				defer heartbeat(ctx, req, task.outputPath)()
				yieldMS := 1
				if !in.Background {
					yieldMS = min(timeout, 15000)
					if yieldMS < 1 {
						yieldMS = 1
					}
				}
				res, err := m.process.Run(ctx, runtimeprocess.Options{
					Program:       program,
					Args:          args,
					Directory:     cwd,
					Environment:   shellEnvironment(cwdPath, scriptPath),
					Output:        file,
					YieldTimeMS:   yieldMS,
					KeepStdinOpen: true, TimeoutSeconds: 86400,
				})
				if err != nil {
					file.Close()
					task.err = err
					close(task.done)
					os.Remove(file.Name())
					os.Remove(cwdPath)
					os.Remove(scriptPath)
					s.mu.Lock()
					delete(s.tasks, task.id)
					s.mu.Unlock()
					return codingResult("", err), nil, nil
				}
				if !res.Running {
					_ = file.Close()
					_ = os.Remove(scriptPath)
					task.result = res
					close(task.done)
				} else {
					go func() {
						defer close(task.done)
						defer file.Close()
						defer os.Remove(scriptPath)
						inputCtx, cancel := context.WithCancel(context.Background())
						defer cancel()
						go func() {
							select {
							case <-task.stop:
								cancel()
							case <-inputCtx.Done():
							}
						}()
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
							var input string
							select {
							case input = <-task.inputCh:
							default:
							}
							callCtx := context.Background()
							if input != "" {
								callCtx = inputCtx
							}
							next, e := m.process.Continue(callCtx, runtimeprocess.ContinueOptions{SessionID: res.SessionID, Stdin: input, YieldTimeMS: 1000})
							if e != nil && input != "" && inputCtx.Err() != nil {
								continue
							}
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
							return codingResult(fmt.Sprintf("Command did not complete within its %ds timeout and was moved to the background (ID: %s). Output file: %s. Use TaskOutput to inspect progress or wait for completion, or TaskStop to terminate.", max(1, (timeout+500)/1000), task.id, task.outputPath)+taskTail(task.outputPath), nil), nil, nil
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
								err := s.saveDirectory()
								s.mu.Unlock()
								if err != nil {
									return codingResult("", err), nil, nil
								}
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
				return codingResult(fmt.Sprintf("Command is running in background (ID: %s). Output file: %s. Use TaskOutput to inspect progress or wait for completion, or TaskStop to terminate.", task.id, task.outputPath), nil), nil, nil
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
					if isRemoteShellWire(wire) {
						ms = m.blockLimit()
					}
				}
				capped := 0
				if block && isRemoteShellWire(wire) && ms > m.blockLimit() {
					ms = m.blockLimit()
					capped = ms
				}
				if len(in.Input) > 16<<20 {
					return codingResult("", errors.New("stdin exceeds 16 MiB")), nil, nil
				}
				if in.Input != "" {
					if m.isReadOnlyCall(ctx) {
						return codingResult("", errors.New("stdin disabled in read-only mode")), nil, nil
					}
					select {
					case <-task.done:
						return codingResult("", errors.New("task completed")), nil, nil
					default:
					}
					select {
					case task.inputCh <- in.Input:
					default:
						return codingResult("", errors.New("stdin queue full")), nil, nil
					}
				}
				defer heartbeat(ctx, req, task.outputPath)()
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
					return task.delta(true, in, capped), nil, nil
				default:
					return task.delta(false, in, capped), nil, nil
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
