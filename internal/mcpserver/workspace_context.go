package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func repositoryRoot(path string) string {
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		path = filepath.Dir(path)
	}
	for {
		if _, err := os.Stat(filepath.Join(path, ".git")); err == nil {
			return path
		}
		parent := filepath.Dir(path)
		if parent == path {
			return ""
		}
		path = parent
	}
}

func (m *Managed) addWorkspaceReminder(sid, toolName string, args []byte, result any, err error) {
	if err != nil {
		return
	}
	switch toolName {
	case "Read", "Grep", "Glob", "Bash":
	default:
		return
	}
	call, ok := result.(*mcp.CallToolResult)
	if !ok || call == nil || call.IsError {
		return
	}
	var in struct {
		FilePath string `json:"file_path"`
		Path     string `json:"path"`
	}
	_ = json.Unmarshal(args, &in)
	path := in.FilePath
	if path == "" {
		path = in.Path
	}
	reminder := workspaceReminder(m.codingState(sid), path, false)
	if reminder != "" {
		// Append into the existing TextContent block so clients that only render
		// the last text part (e.g. Gemini MCP) never drop the actual tool output.
		for i, item := range call.Content {
			if tc, ok := item.(*mcp.TextContent); ok {
				cp := *tc
				if cp.Text != "" {
					cp.Text = cp.Text + "\n\n" + reminder
				} else {
					cp.Text = reminder
				}
				call.Content[i] = &cp
				return
			}
		}
		call.Content = append(call.Content, &mcp.TextContent{Text: reminder})
	}
}
func gitSummary(root string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
	data, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// workspaceReminder returns a repository summary at most once per session.
func workspaceReminder(s *codingSession, path string, explicit bool) string {
	s.mu.Lock()
	cwd := s.cwd
	workspace := s.workspace
	s.mu.Unlock()
	if path == "" {
		path = cwd
	} else if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	root := repositoryRoot(filepath.Clean(path))
	if root == "" && explicit {
		root = workspace
	}
	if root == "" {
		return ""
	}
	key := codingKey(root)
	s.mu.Lock()
	if s.injected[key] {
		s.mu.Unlock()
		return ""
	}
	s.injected[key] = true
	s.mu.Unlock()
	var b strings.Builder
	fmt.Fprintf(&b, "<system-reminder>\nWorkspace: %s\nWorking directory: %s", root, cwd)
	if branch := gitSummary(root, "branch", "--show-current"); branch != "" {
		fmt.Fprintf(&b, "\nGit branch: %s", branch)
	}
	if status := gitSummary(root, "status", "--short", "--untracked-files=normal"); status != "" {
		lines := strings.Split(status, "\n")
		fmt.Fprint(&b, "\nGit status:")
		for _, line := range lines[:min(10, len(lines))] {
			fmt.Fprintf(&b, "\n%s", line)
		}
		if len(lines) > 10 {
			fmt.Fprintf(&b, "\n... (%d more entries)", len(lines)-10)
		}
	}
	for _, name := range []string{"AGENTS.md", "AGENTS-local.md", "CLAUDE.md"} {
		p := filepath.Join(root, name)
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			fmt.Fprintf(&b, "\nProject instructions: %s", p)
		}
	}
	b.WriteString("\n</system-reminder>")
	return b.String()
}
