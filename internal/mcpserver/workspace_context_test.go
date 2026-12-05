package mcpserver

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWorkspaceReminderOncePerRoot(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "sub")
	if err := os.Mkdir(sub, 0755); err != nil {
		t.Fatal(err)
	}
	s := &codingSession{cwd: sub, injected: map[string]bool{}}
	first := workspaceReminder(s, "", false)
	second := workspaceReminder(s, "", false)
	if len(first) == 0 || len(second) != 0 || len(s.injected) != 1 {
		t.Fatal("workspace was not injected exactly once")
	}
}
