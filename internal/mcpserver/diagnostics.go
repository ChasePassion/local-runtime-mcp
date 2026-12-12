package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/hicancan/local-runtime-mcp/internal/filesystem"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func staleError(path string, r codingRecord) error {
	msg := "file has been modified since read. Read again before retrying."
	if r.raw == nil {
		return fmt.Errorf("%s", msg)
	}
	if info, e := os.Stat(path); e != nil || info.Size() > 256<<10 {
		return fmt.Errorf("%s", msg)
	}
	now, e := os.ReadFile(path)
	if e != nil {
		return fmt.Errorf("%s", msg)
	}
	a, _, _ := filesystem.DecodeCodingText(r.raw)
	b, _, _ := filesystem.DecodeCodingText(now)
	old, cur := strings.Split(a, "\n"), strings.Split(b, "\n")
	i := 0
	for i < len(old) && i < len(cur) && old[i] == cur[i] {
		i++
	}
	for len(old) > i && len(cur) > i && old[len(old)-1] == cur[len(cur)-1] {
		old = old[:len(old)-1]
		cur = cur[:len(cur)-1]
	}
	for _, part := range []struct {
		prefix string
		lines  []string
	}{{"-", old}, {"+", cur}} {
		for j := i; j < min(i+20, len(part.lines)); j++ {
			msg += fmt.Sprintf("\n%s%d %.240s", part.prefix, j+1, part.lines[j])
		}
	}
	return fmt.Errorf("%s", msg)
}
func diagnostics(path, text string) string {
	ext := strings.ToLower(filepath.Ext(path))
	if ext != ".go" && ext != ".py" && ext != ".json" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	out := make(chan string, 1)
	go func() {
		msg := ""
		switch ext {
		case ".go":
			if _, err := parser.ParseFile(token.NewFileSet(), path, text, parser.SkipObjectResolution); err != nil {
				msg = err.Error()
			}
		case ".json":
			var v json.RawMessage
			if e, ok := json.Unmarshal([]byte(text), &v).(*json.SyntaxError); ok {
				p := text[:max(0, e.Offset-1)]
				msg = fmt.Sprintf("%s:%d:%d: %s", path, 1+strings.Count(p, "\n"), len(p)-strings.LastIndexByte(p, '\n'), e)
			}
		case ".py":
			cmd := exec.CommandContext(ctx, "python", "-I", "-S", "-c", `import sys,_ast
try: compile(sys.stdin.buffer.read().decode('utf8'),'<input>','exec',_ast.PyCF_ONLY_AST)
except SyntaxError as e: print(e.lineno,e.offset,e.msg)`)
			cmd.Stdin = strings.NewReader(text)
			if b, e := cmd.Output(); e == nil && len(b) > 0 {
				msg = path + " line " + strings.TrimSpace(string(b))
			}
		}
		out <- msg
	}()
	select {
	case msg := <-out:
		if msg != "" {
			return "\n<diagnostics>Syntax error in " + msg + "</diagnostics>"
		}
	case <-ctx.Done():
	}
	return ""
}
