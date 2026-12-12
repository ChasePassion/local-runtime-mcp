package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type globInput struct {
	MaxTokens int    `json:"max_output_tokens,omitempty" jsonschema:"optional ZCode estimated token budget for output text"`
	Pattern   string `json:"pattern"`
	Path      string `json:"path,omitempty"`
}
type grepInput struct {
	MaxTokens    int    `json:"max_output_tokens,omitempty" jsonschema:"optional ZCode estimated token budget for output text"`
	Fixed        bool   `json:"fixed_strings,omitempty"`
	Pattern      string `json:"pattern"`
	Path         string `json:"path,omitempty"`
	Glob         string `json:"glob,omitempty"`
	Type         string `json:"type,omitempty"`
	OutputMode   string `json:"output_mode,omitempty"`
	After        int    `json:"-A,omitempty"`
	Before       int    `json:"-B,omitempty"`
	Context      int    `json:"-C,omitempty"`
	ContextAlias int    `json:"context,omitempty"`
	LineNumber   *bool  `json:"-n,omitempty"`
	IgnoreCase   bool   `json:"-i,omitempty"`
	OnlyMatching bool   `json:"-o,omitempty"`
	HeadLimit    int    `json:"head_limit,omitempty"`
	Offset       int    `json:"offset,omitempty"`
	Multiline    bool   `json:"multiline,omitempty"`
}

func searchToolSpecs(m *Managed, wire string) []toolSpec {
	get := func(ctx context.Context, req *mcp.CallToolRequest) *codingSession {
		sid, _, _, _, _ := resolveCaller(ctx, m, req.Session, wire, "")
		return m.codingState(sid)
	}
	glob := tool("Glob", "Find files", `Fast file pattern matching. Supports glob patterns like "**/*.js" or "src/**/*.ts". Returns matching file paths sorted by modification time.`, true, false, true, false)
	grep := tool("Grep", "Search content", `Content search built on ripgrep. Prefer this over grep/rg via Bash.

- Full regex syntax (e.g. "log.*Error", "function\s+\w+"). Ripgrep, not grep — escape literal braces (interface\{\}).
- Filter with glob (e.g. "**/*.tsx") or type (e.g. "js", "py", "rust").
- output_mode: "content" (matching lines), "files_with_matches" (paths only, default), or "count".
- multiline: true for patterns that span lines.`, true, false, true, false)
	return []toolSpec{
		{name: "Glob", readOnly: true, register: func(server *mcp.Server) {
			mcp.AddTool(server, glob, func(ctx context.Context, req *mcp.CallToolRequest, in globInput) (*mcp.CallToolResult, any, error) {
				if in.Pattern == "" {
					return codingResult("", errors.New("pattern is required")), nil, nil
				}
				s := get(ctx, req)
				s.mu.Lock()
				cwd := s.cwd
				path := in.Path
				if path == "" {
					path = cwd
				}
				if !filepath.IsAbs(path) {
					path = filepath.Join(cwd, path)
				}
				s.mu.Unlock()
				if _, e := os.Stat(path); e != nil {
					return codingResult("", e), nil, nil
				}
				var candidates []string
				if fd, e := exec.LookPath("fd"); e == nil {
					cmd := exec.CommandContext(ctx, fd, "--type", "f", "--color", "never", "--exclude", "node_modules", "--print0", "--base-directory", path)
					cmd.Dir = cwd
					out, err := cmd.Output()
					if err != nil {
						if exit, ok := err.(*exec.ExitError); ok && len(exit.Stderr) > 0 {
							err = errors.New(string(exit.Stderr))
						}
						return codingResult("", err), nil, nil
					}
					for _, rel := range strings.Split(string(out), "\x00") {
						if rel == "" {
							continue
						}
						match, err := globMatches(in.Pattern, rel)
						if err != nil {
							return codingResult("", err), nil, nil
						}
						if match {
							candidates = append(candidates, filepath.Join(path, rel))
						}
					}
				} else {
					var err error
					candidates, err = fallbackGlob(ctx, path, in.Pattern)
					if err != nil {
						return codingResult("", err), nil, nil
					}
				}
				type match struct {
					path string
					mod  time.Time
				}
				var matches []match
				for _, p := range candidates {
					info, err := os.Stat(p)
					if err != nil {
						continue
					}
					rel, err := filepath.Rel(cwd, p)
					if err != nil {
						rel = p
					}
					matches = append(matches, match{rel, info.ModTime()})
				}
				sort.Slice(matches, func(i, j int) bool { return matches[i].mod.After(matches[j].mod) })
				total := len(matches)
				truncated := false
				if total > 100 {
					matches = matches[:100]
					truncated = true
				}
				var lines []string
				for _, v := range matches {
					lines = append(lines, v.path)
				}
				if len(lines) == 0 {
					return codingResult("(Glob completed with no output)", nil), nil, nil
				}
				resultText := strings.Join(lines, "\n")
				if truncated {
					resultText += fmt.Sprintf("\n[Truncated: showing %d of %d matching files. Narrow your pattern or path.]", len(lines), total)
				}
				return codingResult(resultText, nil), nil, nil
			})
		}},
		{name: "Grep", readOnly: true, register: func(server *mcp.Server) {
			mcp.AddTool(server, grep, func(ctx context.Context, req *mcp.CallToolRequest, in grepInput) (*mcp.CallToolResult, any, error) {
				if in.Pattern == "" {
					return codingResult("", errors.New("pattern is required")), nil, nil
				}
				if in.After < 0 || in.Before < 0 || in.Context < 0 || in.ContextAlias < 0 || in.HeadLimit < 0 || in.Offset < 0 {
					return codingResult("", errors.New("search limits must be non-negative")), nil, nil
				}
				s := get(ctx, req)
				s.mu.Lock()
				cwd := s.cwd
				path := in.Path
				if path == "" {
					path = "."
				} else if filepath.IsAbs(path) {
					if rel, err := filepath.Rel(cwd, path); err == nil {
						path = rel
					}
				}
				s.mu.Unlock()
				check := path
				if !filepath.IsAbs(check) {
					check = filepath.Join(cwd, path)
				}
				if _, e := os.Stat(check); e != nil {
					return codingResult("", e), nil, nil
				}
				if _, err := exec.LookPath("rg"); err != nil {
					if in.Fixed {
						in.Pattern = regexp.QuoteMeta(in.Pattern)
					}
					out, err := fallbackGrep(ctx, cwd, path, in)
					if err != nil {
						return codingResult("", err), nil, nil
					}
					return codingResult(limitSearchOutput(out, in.Offset, in.HeadLimit), nil), nil, nil
				}
				args := []string{"--color=never", "--glob", "!**/node_modules/**"}
				if in.Fixed {
					args = append(args, "-F")
				}
				switch in.OutputMode {
				case "", "files_with_matches":
					args = append(args, "--files-with-matches")
				case "content":
					if in.LineNumber == nil || *in.LineNumber {
						args = append(args, "--line-number")
					}
				case "count":
					args = append(args, "--count")
				default:
					return codingResult("", errors.New("invalid output_mode")), nil, nil
				}
				if in.Glob != "" {
					args = append(args, "--glob", in.Glob)
				}
				if in.Type != "" {
					args = append(args, "--type", in.Type)
				}
				if in.After > 0 {
					args = append(args, "-A", fmt.Sprint(in.After))
				}
				if in.Before > 0 {
					args = append(args, "-B", fmt.Sprint(in.Before))
				}
				c := in.Context
				if c == 0 {
					c = in.ContextAlias
				}
				if c > 0 {
					args = append(args, "-C", fmt.Sprint(c))
				}
				if in.IgnoreCase {
					args = append(args, "-i")
				}
				if in.OnlyMatching {
					args = append(args, "-o")
				}
				if in.Multiline {
					args = append(args, "--multiline", "--multiline-dotall")
				}
				args = append(args, "--", in.Pattern, path)
				cmd := exec.CommandContext(ctx, "rg", args...)
				cmd.Dir = cwd
				out, e := cmd.Output()
				if e != nil {
					var exit *exec.ExitError
					if !errors.As(e, &exit) || exit.ExitCode() != 1 {
						if exit != nil && len(exit.Stderr) > 0 {
							msg := string(exit.Stderr)
							if strings.Contains(msg, "regex parse error") {
								msg += "\nFor literal text use fixed_strings: true"
							}
							e = errors.New(msg)
						}
						return codingResult("", e), nil, nil
					}
				}
				return codingResult(limitSearchOutput(string(out), in.Offset, in.HeadLimit), nil), nil, nil
			})
		}},
	}
}

func limitSearchOutput(out string, offset, limit int) string {
	if out == "" {
		return "(Grep completed with no output)"
	}
	lines := strings.Split(strings.TrimSuffix(strings.ReplaceAll(out, "\r\n", "\n"), "\n"), "\n")
	total := len(lines)
	if offset >= total {
		return "(Grep completed with no output)"
	}
	lines = lines[offset:]
	if limit == 0 {
		limit = 250
	}
	truncated := false
	if len(lines) > limit {
		lines = lines[:limit]
		truncated = true
	}
	result := strings.Join(lines, "\n")
	if truncated {
		result += fmt.Sprintf("\n[Truncated: showing %d of %d lines (offset %d, head_limit %d). Narrow your pattern/path or adjust offset/head_limit.]", len(lines), total, offset, limit)
	}
	return result
}
