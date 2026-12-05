package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestSearchFallbackRespectsNestedIgnores(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{".git", "node_modules", "sub"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{".gitignore": "ignored.go\n", "sub/.gitignore": "nested.go\n", "main.go": "needle\n", "ignored.go": "needle\n", "sub/nested.go": "needle\n", "sub/keep.go": "needle\n", "node_modules/bad.go": "needle\n"}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(name)), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := fallbackGlob(context.Background(), root, "**/*.go")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("unexpected number of files: %d", len(got))
	}
	for _, p := range got {
		rel, err := filepath.Rel(root, p)
		if err != nil {
			t.Fatal(err)
		}
		if rel != "main.go" && rel != filepath.Join("sub", "keep.go") {
			t.Fatalf("ignored file returned: %s", rel)
		}
	}
	out, err := fallbackGrep(context.Background(), root, root, grepInput{Pattern: "needle", OutputMode: "count", Type: "go"})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(splitSearchLines(out)); n != 2 {
		t.Fatalf("unexpected result count: %d", n)
	}
}

func TestGlobWithInstalledFD(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "nested"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "nested", "file.go"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	s, _ := testSession(t, nil, false)
	callOK(t, s, "session", map[string]any{"action": "start", "workspace": root})
	result := callOK(t, s, "Glob", map[string]any{"pattern": "nested/**/*.go"})
	if len(result.Content) == 0 {
		t.Fatal("no result content")
	}
	v, ok := result.Content[0].(*mcp.TextContent)
	if !ok || filepath.Clean(v.Text) != filepath.Join("nested", "file.go") {
		t.Fatal("expected file was not found")
	}
}

func TestSearchToolsWithoutExternalBinaries(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("excluded.go\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"visible.go", "excluded.go"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("token\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	s, _ := testSession(t, nil, false)
	callOK(t, s, "session", map[string]any{"action": "start", "workspace": root})
	t.Setenv("PATH", t.TempDir())
	for _, call := range []struct {
		name string
		args map[string]any
	}{{"Glob", map[string]any{"pattern": "**/*.go"}}, {"Grep", map[string]any{"pattern": "token"}}} {
		r := callOK(t, s, call.name, call.args)
		if len(r.Content) == 0 {
			t.Fatal("missing search result")
		}
		v, ok := r.Content[0].(*mcp.TextContent)
		if !ok || filepath.Clean(v.Text) != "visible.go" {
			t.Fatalf("unexpected fallback result for %s", call.name)
		}
	}
}

func splitSearchLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}
