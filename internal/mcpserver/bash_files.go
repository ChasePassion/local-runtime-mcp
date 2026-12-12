package mcpserver

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/hicancan/local-runtime-mcp/internal/filesystem"
	"golang.org/x/crypto/blake2b"
)

// Only simple, single-source commands qualify. Compare the returned view
// against the file again, never infer a read from a path in a script.
var shellRead = regexp.MustCompile(`(?i)^(cat|head|tail|sed|get-content|gc)\s+(?:(?:-n\s*)?([0-9]+)\s+|-n\s+['"]?([0-9]+),([0-9]+)p['"]?\s+)?(?:-literalpath\s+|-path\s+|--\s+)?("[^"]+"|'[^']+'|[^\s"'|;&$<>]+)(?:\s+-(tail|totalcount|first|last)\s+([0-9]+)|\s+-raw)?$`)

func (s *codingSession) bashEffects(cwd, command, output string, limit int) string {
	if limit > 0 {
		if n := estimateTokens(output); n > limit {
			return ""
		}
	}
	if m := shellRead.FindStringSubmatch(strings.TrimSpace(command)); m != nil {
		p := strings.Trim(m[5], "'\u0022")
		if !filepath.IsAbs(p) {
			p = filepath.Join(cwd, p)
		}
		if info, e := os.Stat(p); e == nil && info.Mode().IsRegular() && info.Size() <= 1<<20 {
			b, e := os.ReadFile(p)
			if e != nil {
				return ""
			}
			text, f, e := filesystem.DecodeCodingText(b)
			if e != nil {
				return ""
			}
			lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
			lo, hi := 0, len(lines)
			op := strings.ToLower(m[1])
			count := 10
			if m[2] != "" {
				count, _ = strconv.Atoi(m[2])
			}
			if m[6] != "" {
				op = strings.ToLower(m[6])
				count, _ = strconv.Atoi(m[7])
			}
			switch op {
			case "head", "first", "totalcount":
				hi = min(hi, count)
			case "tail", "last":
				lo = max(0, hi-count)
			case "sed":
				a, _ := strconv.Atoi(m[3])
				z, _ := strconv.Atoi(m[4])
				lo = max(0, a-1)
				hi = min(hi, z)
			}
			if lo >= hi {
				return ""
			}
			selected := strings.Join(lines[lo:hi], "\n")
			if selected == "" || selected != strings.TrimSuffix(strings.ReplaceAll(output, "\r\n", "\n"), "\n") {
				return ""
			}
			if e = s.rememberFile(codingKey(p), codingRecord{raw: b, format: f, viewOnly: lo != 0 || hi != len(lines), view: selected}); e != nil {
				return "\n" + e.Error()
			}
		}
		return ""
	}
	s.mu.Lock()
	recent := make(map[string]codingRecord, len(s.recent))
	for _, k := range s.recent {
		recent[k] = s.files[k]
	}
	s.mu.Unlock()
	var changed []string
	for p, r := range recent {
		info, e := os.Stat(p)
		if e == nil && info.ModTime().UnixNano() == r.mtime && info.Size() == int64(len(r.raw)) {
			continue
		}
		if e == nil && info.Size() == int64(len(r.raw)) {
			b, e := os.ReadFile(p)
			if e == nil && blake2b.Sum256(b) == r.digest {
				continue
			}
		}
		changed = append(changed, p)
		if len(changed) == 8 {
			break
		}
	}
	if len(changed) == 0 {
		return ""
	}
	return fmt.Sprintf("\nPreviously read files changed; Read before editing: %s", strings.Join(changed, ", "))
}
