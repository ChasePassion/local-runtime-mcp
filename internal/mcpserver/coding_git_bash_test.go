package mcpserver

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	runtimeprocess "github.com/hicancan/local-runtime-mcp/internal/process"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestGitGrepExitClassification(t *testing.T) {
	p := filepath.Join(t.TempDir(), "output.txt")
	if err := os.WriteFile(p, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		command   string
		code      int
		wantError bool
	}{
		{"git grep absent", 1, false}, {"git\tgrep absent", 1, false},
		{"git grep found", 0, false}, {"git grep invalid", 128, true},
		{"git status", 1, true}, {"git grepper absent", 1, true},
		{"git grep absent; exit 1", 1, true}, {"git grep absent && false", 1, true},
	} {
		task := &codingTask{command: tc.command, outputPath: p, result: runtimeprocess.Result{ExitCode: tc.code}}
		_, _, err := taskOutput(task)
		if (err != nil) != tc.wantError {
			t.Errorf("%q exit %d: error=%v", tc.command, tc.code, err)
		}
		r := taskOutputResult(task, true)
		var state struct {
			ExitCode int `json:"exit_code"`
		}
		decodeStructured(t, r, &state)
		if state.ExitCode != tc.code {
			t.Fatal("exit code was changed")
		}
	}
}

func TestGitBashDoesNotRunLogout(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", filepath.ToSlash(home))
	if err := os.WriteFile(filepath.Join(home, ".bash_logout"), []byte("printf x > \"$HOME/logout.marker\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s, _ := testSession(t, nil, false)
	callOK(t, s, "Bash", map[string]any{"shell": "bash", "command": "true"})
	if _, err := os.Stat(filepath.Join(home, "logout.marker")); !os.IsNotExist(err) {
		t.Fatalf("logout hook ran: %v", err)
	}
}

func TestGitBashNativeSSHAndTools(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows SSH integration")
	}
	native := filepath.Join(os.Getenv("WINDIR"), "System32", "OpenSSH", "ssh.exe")
	if _, err := os.Stat(native); err != nil {
		t.Skip("native OpenSSH unavailable")
	}
	s, _ := testSession(t, nil, false)
	root := t.TempDir()
	cmd := `cygpath -w "$(command -v ssh)" > ssh-path.txt
ssh -G localhost 2>/dev/null > ssh-config.txt
command -v git > git-path.txt
command -v sed > sed-path.txt
printf '%s\n%s\n%s' "$LANG" "$LC_ALL" "$TERM" > env.txt`
	callOK(t, s, "Bash", map[string]any{"shell": "bash", "cwd": root, "command": cmd})
	b, err := os.ReadFile(filepath.Join(root, "ssh-path.txt"))
	if err != nil || !strings.EqualFold(filepath.Clean(strings.TrimSpace(string(b))), filepath.Clean(native)) {
		t.Fatalf("wrong SSH executable: %q %v", b, err)
	}
	b, err = os.ReadFile(filepath.Join(root, "ssh-config.txt"))
	if err != nil {
		t.Fatal(err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	// Compare path data, not OpenSSH's human-facing diagnostics.
	if !bytes.Contains(b, []byte(home+"/.ssh/known_hosts")) {
		t.Fatal("native user profile path lost")
	}
	for _, name := range []string{"git-path.txt", "sed-path.txt"} {
		b, err = os.ReadFile(filepath.Join(root, name))
		if err != nil || len(bytes.TrimSpace(b)) == 0 {
			t.Fatalf("missing tool: %s %v", name, err)
		}
	}
	b, err = os.ReadFile(filepath.Join(root, "env.txt"))
	if err != nil || string(b) != "C.UTF-8\nC.UTF-8\ndumb" {
		t.Fatalf("wrong Bash environment: %q %v", b, err)
	}
}

func TestGitGrepRealBash(t *testing.T) {
	s, _ := testSession(t, nil, false)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "source.txt"), []byte("needle\n"), 0600); err != nil {
		t.Fatal(err)
	}
	callOK(t, s, "Bash", map[string]any{"shell": "bash", "cwd": root, "command": "git init --quiet && git add source.txt"})
	callOK(t, s, "Bash", map[string]any{"shell": "bash", "command": "git grep needle -- source.txt"})
	callOK(t, s, "Bash", map[string]any{"shell": "bash", "command": "git grep absent -- source.txt"})
	r, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "Bash", Arguments: map[string]any{"shell": "bash", "command": "git grep --invalid-option -- source.txt"}})
	if err != nil || !r.IsError {
		t.Fatalf("real git failure was suppressed: %v", err)
	}
}
