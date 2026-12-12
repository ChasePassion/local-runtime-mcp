package mcpserver

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/hicancan/local-runtime-mcp/internal/audit"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/crypto/blake2b"
)

type readView struct {
	offset, limit, tail, budget int
	digest                      [32]byte
}

func viewBytes(tokens int) int { return max(100<<10, min(tokens, 1<<20)*9) }

// Range views never create a whole-file editing checkpoint. Seek backwards for
// tails, and scan only to the end of the requested range for forward reads.
func (s *codingSession) largeView(ctx context.Context, p string, in codingReadInput) *mcp.CallToolResult {
	info, e := os.Stat(p)
	if e != nil || info.Size() <= 1<<20 || !info.Mode().IsRegular() {
		return nil
	}
	// An unqualified Read on editable sources still establishes an exact
	// whole-file checkpoint. Explicit ranges and large logs avoid the full read.
	ext := strings.ToLower(filepath.Ext(p))
	if in.Tail == 0 && in.Offset == 0 && in.Limit == 0 && ext != ".log" && !isTaskArtifact(p) {
		return nil
	}
	switch ext {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return nil
	}
	f, e := os.Open(p)
	if e != nil {
		return codingResult("", e)
	}
	defer f.Close()
	start, limit := max(1, in.Offset), in.Limit
	if limit == 0 {
		limit = 2000
	}
	size := info.Size()
	var pos int64
	if in.Tail > 0 {
		limit = in.Tail
		remaining := limit
		pos = size
		buf := make([]byte, 65536)
	outer:
		for pos > 0 {
			if ctx.Err() != nil {
				return codingResult("", ctx.Err())
			}
			n := min(pos, int64(len(buf)))
			pos -= n
			if _, e = f.ReadAt(buf[:n], pos); e != nil {
				return codingResult("", e)
			}
			for j := n - 1; j >= 0; j-- {
				if buf[j] == '\n' && pos+j != size-1 {
					remaining--
					if remaining == 0 {
						pos += j + 1
						break outer
					}
				}
			}
		}
	}
	r := bufio.NewReaderSize(io.NewSectionReader(f, pos, size-pos), 128<<10)
	var b strings.Builder
	for line := 1; line < start || line-start < limit; line++ {
		if ctx.Err() != nil {
			return codingResult("", ctx.Err())
		}
		part, err := r.ReadSlice('\n')
		if line < start {
			for err == bufio.ErrBufferFull {
				_, err = r.ReadSlice('\n')
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				return codingResult("", err)
			}
			continue
		}
		if err != nil && err != io.EOF && err != bufio.ErrBufferFull {
			return codingResult("", err)
		}
		if len(part) == 0 {
			break
		}
		part = bytes.TrimSuffix(bytes.TrimSuffix(part, []byte("\n")), []byte("\r"))
		if (!utf8.Valid(part) || bytes.IndexByte(part, 0) >= 0) && !isTaskArtifact(p) {
			return nil
		}
		label := fmt.Sprint(line)
		if pos > 0 {
			label = fmt.Sprintf("tail+%d", line)
		}
		if b.Len()+len(part) > viewBytes(in.MaxTokens) || err == bufio.ErrBufferFull {
			b.WriteString("[range truncated; use a smaller range]")
			break
		}
		fmt.Fprintf(&b, "%s\t%s\n", label, strings.ToValidUTF8(string(part), "�"))
		if err == io.EOF {
			break
		}
	}
	if b.Len() == 0 {
		return codingResult("", errors.New("offset past end of file"))
	}
	value := b.String()
	key := codingKey(p)
	view := readView{in.Offset, in.Limit, in.Tail, in.MaxTokens, blake2b.Sum256([]byte(value))}
	s.mu.Lock()
	if s.largeViews == nil || len(s.largeViews) >= 512 {
		s.largeViews = make(map[string]readView)
	}
	unchanged := s.largeViews[key] == view
	s.largeViews[key] = view
	s.mu.Unlock()
	audit.Field(ctx, "range_read", true)
	if in.IfChanged && unchanged {
		return codingResult("Requested range unchanged.", nil)
	}
	return codingResult(value, nil)
}
