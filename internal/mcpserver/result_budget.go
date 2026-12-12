package mcpserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func modelCellText(text string) string {
	var value map[string]json.RawMessage
	if json.Unmarshal([]byte(text), &value) != nil {
		return text
	}
	if raw, ok := value["sub_ops"]; ok {
		var operations []map[string]json.RawMessage
		if json.Unmarshal(raw, &operations) == nil {
			var failed []map[string]json.RawMessage
			for _, op := range operations {
				var status string
				_ = json.Unmarshal(op["status"], &status)
				if status == "error" {
					failed = append(failed, op)
				}
			}
			if len(failed) == 0 {
				delete(value, "sub_ops")
			} else {
				value["sub_ops"], _ = json.Marshal(failed)
			}
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if enc.Encode(value) != nil {
		return text
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

func persistResult(s *codingSession, value string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, ".lrmcp", "artifacts", "outputs")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	file, err := os.CreateTemp(dir, "output-*.txt")
	if err != nil {
		return "", err
	}
	path := file.Name()
	if _, err = file.WriteString(value); err != nil {
		file.Close()
		os.Remove(path)
		return "", err
	}
	if err = file.Close(); err != nil {
		os.Remove(path)
		return "", err
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = os.Remove(path)
		return "", fmt.Errorf("session is closed")
	}
	s.artifacts = append(s.artifacts, path)
	s.mu.Unlock()
	if len(value) <= 8192 {
		return value, nil
	}
	return previewRange(strings.NewReader(value), 0, int64(len(value)), 6144, path)
}
func previewRange(r io.ReaderAt, start, end, tail int64, path string) (string, error) {
	read := func(at, n int64) (string, error) {
		b, e := io.ReadAll(io.NewSectionReader(r, at, n))
		if int64(len(b)) != n && e == nil {
			e = io.ErrUnexpectedEOF
		}
		return strings.ToValidUTF8(string(b), "�"), e
	}
	if end-start <= 2048+tail {
		return read(start, end-start)
	}
	head, e := read(start, 2048)
	if e != nil {
		return "", e
	}
	last, e := read(end-tail, tail)
	if e != nil {
		return "", e
	}
	return fmt.Sprintf("<persisted-output>\n%s\n... [%d bytes omitted] ...\n%s\nFull output saved to: %s\n</persisted-output>", head, end-start-tail-2048, last, path), nil
}
func truncateMiddleWithPath(text, savedPath string) string {
	runes := []rune(text)
	if len(runes) <= 11024 {
		return text
	}
	head := string(runes[:5000])
	tail := string(runes[len(runes)-5000:])
	out := head + fmt.Sprintf("\n\n... [%d characters truncated] ...\n\n", len(runes)-10000) + tail
	if savedPath != "" {
		out += "\n\nFull output saved to: " + savedPath
	}
	return out
}

func persistRawArtifact(s *codingSession, value string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, ".lrmcp", "artifacts", "outputs")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	file, err := os.CreateTemp(dir, "output-*.txt")
	if err != nil {
		return "", err
	}
	path := file.Name()
	if _, err = file.WriteString(value); err != nil {
		file.Close()
		os.Remove(path)
		return "", err
	}
	if err = file.Close(); err != nil {
		os.Remove(path)
		return "", err
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = os.Remove(path)
		return "", fmt.Errorf("session is closed")
	}
	s.artifacts = append(s.artifacts, path)
	s.mu.Unlock()
	return path, nil
}

func (m *Managed) budgetResult(sid, name string, result mcp.Result, err error) (mcp.Result, error) {
	if err != nil {
		return result, err
	}
	switch name {
	case "run", "wait", "Glob", "Grep":
	default:
		return result, nil
	}
	call, ok := result.(*mcp.CallToolResult)
	if !ok || call == nil {
		return result, nil
	}
	clone := *call
	clone.Content = append([]mcp.Content(nil), call.Content...)
	for i, item := range clone.Content {
		tc, ok := item.(*mcp.TextContent)
		if !ok {
			continue
		}
		text := tc.Text
		if name == "run" || name == "wait" {
			text = modelCellText(text)
		}
		if len(text) > 30000 {
			if call.IsError {
				savedPath, _ := persistRawArtifact(m.codingState(sid), text)
				text = truncateMiddleWithPath(text, savedPath)
			} else {
				var e error
				text, e = persistResult(m.codingState(sid), text)
				if e != nil {
					return codingResult("", fmt.Errorf("cannot persist large tool output: %w", e)), nil
				}
			}
		}
		copyText := *tc
		copyText.Text = text
		clone.Content[i] = &copyText
	}
	return &clone, nil
}
