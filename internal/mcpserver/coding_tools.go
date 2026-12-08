package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"github.com/hicancan/local-runtime-mcp/internal/audit"
	"mime"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/hicancan/local-runtime-mcp/internal/filesystem"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type codingRecord struct {
	raw     []byte
	format  filesystem.TextFormat
	partial bool
}
type codingSession struct {
	mu             sync.Mutex
	cwd, workspace string
	files          map[string]codingRecord
	tasks          map[string]*codingTask
	injected       map[string]bool
	artifacts      []string
	closed         bool
	todos          []todoItem
	id             string
	store          *audit.Store
	restoreErr     error
}

func (m *Managed) releaseCodingSession(id string) {
	m.codingMu.Lock()
	state := m.codingSessions[id]
	delete(m.codingSessions, id)
	m.codingMu.Unlock()
	if state != nil {
		state.closeTasks()
	}
}

func (m *Managed) codingState(id string) *codingSession {
	m.codingMu.Lock()
	defer m.codingMu.Unlock()
	if s := m.codingSessions[id]; s != nil {
		return s
	}
	cwd, _ := os.Getwd()
	s := &codingSession{id: id, store: m.checkpoints, cwd: cwd, files: make(map[string]codingRecord), tasks: make(map[string]*codingTask), injected: make(map[string]bool)}
	s.restoreDirectory()
	m.codingSessions[id] = s
	return s
}
func (s *codingSession) path(p string) (string, error) {
	if strings.TrimSpace(p) == "" {
		return "", errors.New("file_path is required")
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(s.cwd, p)
	}
	return filepath.Abs(p)
}
func codingKey(p string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(filepath.Clean(p))
	}
	return filepath.Clean(p)
}
func codingResult(text string, err error) *mcp.CallToolResult {
	if err != nil {
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "<tool_use_error>" + err.Error() + "</tool_use_error>"}}}
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

type codingReadInput struct {
	FilePath string `json:"file_path"`
	Offset   int    `json:"offset,omitempty"`
	Limit    int    `json:"limit,omitempty"`
}
type codingWriteInput struct {
	FilePath string `json:"file_path"`
	Content  string `json:"content"`
}
type codingEditInput struct {
	FilePath   string `json:"file_path"`
	Old        string `json:"old_string"`
	New        string `json:"new_string"`
	ReplaceAll bool   `json:"replace_all,omitempty"`
}

func codingToolSpecs(m *Managed, fs *filesystem.Service, wire string) []toolSpec {
	state := func(ctx context.Context, req *mcp.CallToolRequest) *codingSession {
		sid, _, _, _, _ := resolveCaller(ctx, m, req.Session, wire, "")
		return m.codingState(sid)
	}
	read := tool("Read", "Read file", `Reads a file from the local filesystem.

- file_path can be an absolute path or relative to the session working directory (prefer absolute paths when known).
- Reads up to 2000 lines by default.
- When you already know which part of the file you need, only read that part. This can be important for larger files.
- Results are returned using cat -n format, with line numbers starting at 1 (<lineNumber>\t<content>).
- Reads images (PNG, JPG, GIF, WEBP) and presents them visually.
- Reading a directory, a missing file, or an empty file returns an error or system reminder rather than content.
- Do NOT re-read a file you just edited to verify — Edit/Write/ApplyPatch would have errored if the change failed, and the harness tracks file state for you.`, true, false, true, false)
	write := tool("Write", "Write file", `Writes a file to the local filesystem, overwriting if one exists.

When to use: creating a new file, or fully replacing one you've already Read. Overwriting an existing file you haven't Read will fail. For partial changes, use Edit instead.`, true, false, false, false)
	edit := tool("Edit", "Edit file", `Performs exact string replacement in a file.

- You must Read the file in this conversation before editing, or the call will fail.
- old_string must match the file exactly, including indentation, and be unique — the edit fails otherwise. Strip the Read line prefix (line number + tab) before matching.
- replace_all: true replaces every occurrence instead.`, true, false, false, false)
	return []toolSpec{
		{name: "Read", readOnly: true, register: func(server *mcp.Server) {
			mcp.AddTool(server, read, func(ctx context.Context, req *mcp.CallToolRequest, in codingReadInput) (*mcp.CallToolResult, any, error) {
				s := state(ctx, req)
				s.mu.Lock()
				defer s.mu.Unlock()
				p, e := s.path(in.FilePath)
				if e != nil {
					return codingResult("", e), nil, nil
				}
				if in.Offset < 0 || in.Limit < 0 {
					return codingResult("", errors.New("offset and limit must be non-negative")), nil, nil
				}
				b, e := os.ReadFile(p)
				if e != nil {
					return codingResult("", e), nil, nil
				}
				ext := strings.ToLower(filepath.Ext(p))
				if ext == ".png" || ext == ".jpg" || ext == ".jpeg" || ext == ".gif" || ext == ".webp" {
					typ := mime.TypeByExtension(ext)
					return &mcp.CallToolResult{Content: []mcp.Content{&mcp.ImageContent{MIMEType: typ, Data: b}}}, nil, nil
				}
				text, format, e := filesystem.DecodeCodingText(b)
				lossy := false
				if e != nil && isTaskArtifact(p) {
					// Logs may mix legacy output with UTF-8 or end mid-codepoint.
					// This is a display-only recovery; never authorize an overwrite.
					text = strings.ReplaceAll(strings.ToValidUTF8(string(b), "\uFFFD"), "\r\n", "\n")
					lossy, e = true, nil
				}
				if e != nil {
					return codingResult("", e), nil, nil
				}
				offset := in.Offset
				if offset < 1 {
					offset = 1
				}
				limit := in.Limit
				if limit == 0 {
					limit = 2000
				}
				key := codingKey(p)
				lines := strings.Split(text, "\n")
				if strings.HasSuffix(text, "\n") {
					lines = lines[:len(lines)-1]
				}
				if text == "" {
					lines = nil
				}
				var out strings.Builder
				partial := lossy
				if len(lines) == 0 {
					out.WriteString("<system-reminder>Warning: the file exists but the contents are empty.</system-reminder>")
				} else if offset > len(lines) {
					fmt.Fprintf(&out, "<system-reminder>Warning: the file exists but is shorter than the provided offset (%d). The file has %d lines.</system-reminder>", offset, len(lines))
				} else {
					for i := offset - 1; i < len(lines) && i-(offset-1) < limit; i++ {
						line := fmt.Sprintf("%d\t%s\n", i+1, lines[i])
						if out.Len()+len(line) > 100*1024 {
							partial = true
							break
						}
						out.WriteString(line)
					}
				}
				if e = s.rememberFile(key, codingRecord{raw: append([]byte{}, b...), format: format, partial: partial}); e != nil {
					return codingResult("", e), nil, nil
				}
				if partial {
					if lossy {
						out.WriteString("\n<system-reminder>Task log contained invalid encoding; replacement characters mark undecodable bytes. This read cannot be used to overwrite the file.</system-reminder>")
					} else {
						out.WriteString("\n<system-reminder>Output truncated; read a smaller range before editing.</system-reminder>")
					}
				}
				return codingResult(out.String(), nil), nil, nil
			})
		}},
		{name: "Write", register: func(server *mcp.Server) {
			mcp.AddTool(server, write, func(ctx context.Context, req *mcp.CallToolRequest, in codingWriteInput) (*mcp.CallToolResult, any, error) {
				if m.isReadOnlyCall(ctx) {
					return codingResult("", errors.New("write is disabled in read-only mode")), nil, nil
				}
				s := state(ctx, req)
				s.mu.Lock()
				defer s.mu.Unlock()
				p, e := s.path(in.FilePath)
				if e != nil {
					return codingResult("", e), nil, nil
				}
				key := codingKey(p)
				rec, read, e := s.fileRecord(key)
				if e != nil {
					return codingResult("", e), nil, nil
				}
				_, e = os.Lstat(p)
				exists := e == nil
				if e != nil && !os.IsNotExist(e) {
					return codingResult("", e), nil, nil
				}
				if exists && (!read || rec.partial) {
					return codingResult("", errors.New("File has not been read yet. Read it first before writing to it.")), nil, nil
				}
				if !exists && read {
					return codingResult("", errors.New("File has been modified since read, either by the user or by a linter. Read it again before attempting to write it.")), nil, nil
				}
				f := rec.format
				if !exists {
					f = filesystem.TextFormat{Encoding: "utf8", Newline: "\n"}
				}
				data, e := filesystem.EncodeCodingText(in.Content, f)
				if e == nil {
					var expected []byte
					if exists {
						expected = rec.raw
					}
					e = fs.CommitCodingText(ctx, p, expected, data)
				}
				if e != nil {
					return codingResult("", e), nil, nil
				}
				if e = s.rememberFile(key, codingRecord{raw: append([]byte{}, data...), format: f}); e != nil {
					return codingResult("", e), nil, nil
				}
				if !exists {
					return codingResult("File created successfully at: "+p+" (file state is current in your context — no need to Read it back)", nil), nil, nil
				}
				return codingResult("The file "+p+" has been updated successfully. (file state is current in your context — no need to Read it back)", nil), nil, nil
			})
		}},
		{name: "Edit", register: func(server *mcp.Server) {
			mcp.AddTool(server, edit, func(ctx context.Context, req *mcp.CallToolRequest, in codingEditInput) (*mcp.CallToolResult, any, error) {
				if m.isReadOnlyCall(ctx) {
					return codingResult("", errors.New("edit is disabled in read-only mode")), nil, nil
				}
				s := state(ctx, req)
				s.mu.Lock()
				defer s.mu.Unlock()
				p, e := s.path(in.FilePath)
				if e != nil {
					return codingResult("", e), nil, nil
				}
				rec, ok, e := s.fileRecord(codingKey(p))
				if e != nil {
					return codingResult("", e), nil, nil
				}
				if !ok || rec.partial {
					return codingResult("", errors.New("File has not been read yet. Read it first before writing to it.")), nil, nil
				}
				if in.Old == "" || in.Old == in.New {
					return codingResult("", errors.New("old_string must be non-empty and differ from new_string")), nil, nil
				}
				text, _, e := filesystem.DecodeCodingText(rec.raw)
				if e != nil {
					return codingResult("", e), nil, nil
				}
				old := strings.ReplaceAll(in.Old, "\r\n", "\n")
				match, e := filesystem.FindEditMatch(text, old, in.ReplaceAll)
				if e != nil {
					return codingResult("", e), nil, nil
				}
				data, e := filesystem.EncodeCodingText(match.Replace(text, strings.ReplaceAll(in.New, "\r\n", "\n")), rec.format)
				if e == nil {
					e = fs.CommitCodingText(ctx, p, rec.raw, data)
				}
				if e != nil {
					return codingResult("", e), nil, nil
				}
				rec.raw = append([]byte{}, data...)
				if e = s.rememberFile(codingKey(p), rec); e != nil {
					return codingResult("", e), nil, nil
				}
				recordEditAudit(ctx, text, strings.ReplaceAll(in.New, "\r\n", "\n"), match)
				if in.ReplaceAll {
					return codingResult("The file "+p+" has been updated. All occurrences were successfully replaced. (file state is current in your context — no need to Read it back)", nil), nil, nil
				}
				return codingResult("The file "+p+" has been updated successfully. (file state is current in your context — no need to Read it back)", nil), nil, nil
			})
		}},
	}
}

// Limit lossy decoding to task logs created under the runtime's artifact root.
func isTaskArtifact(path string) bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	root, err := filepath.EvalSymlinks(filepath.Join(home, ".lrmcp", "artifacts", "tasks"))
	if err != nil {
		return false
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || codingKey(filepath.Dir(resolved)) != codingKey(root) {
		return false
	}
	base := filepath.Base(resolved)
	return strings.HasPrefix(base, "task-") && strings.HasSuffix(base, ".txt")
}
