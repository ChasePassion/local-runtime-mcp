package filesystem

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

type patchHunk struct {
	hintLine  int
	unified   bool
	context   string
	old, next []string
	eof       bool
}
type patchSection struct {
	kind, path, move string
	added            []string
	hunks            []patchHunk
}
type PatchChange struct {
	Kind, Path, Move string
	Data             []byte
	Format           TextFormat
}

func patchHeader(line string) bool {
	return strings.HasPrefix(line, "*** Add File:") || strings.HasPrefix(line, "*** Update File:") || strings.HasPrefix(line, "*** Delete File:")
}

var unifiedHeader = regexp.MustCompile(`^@@\s+-(\d+)(?:,\d+)?\s+\+\d+(?:,\d+)?\s+@@(?:\s*(.*))?$`)

func parsePatch(input string) ([]patchSection, error) {
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(input, "\r\n", "\n"), "\r", "\n")), "\n")
	if patchHeader(lines[0]) {
		for _, l := range lines[1:] {
			if patchHeader(l) {
				return nil, errors.New("multiple files require patch markers")
			}
		}
		lines = append([]string{"*** Begin Patch"}, lines...)
		if lines[len(lines)-1] != "*** End Patch" {
			lines = append(lines, "*** End Patch")
		}
	}
	if len(lines) < 3 || lines[0] != "*** Begin Patch" || lines[len(lines)-1] != "*** End Patch" {
		return nil, errors.New("patch must begin with *** Begin Patch and end with *** End Patch")
	}
	var sections []patchSection
	for i := 1; i < len(lines)-1; {
		line := lines[i]
		if strings.TrimSpace(line) == "" {
			i++
			continue
		}
		var s patchSection
		switch {
		case strings.HasPrefix(line, "*** Add File:"):
			s.kind = "add"
			s.path = strings.TrimSpace(strings.TrimPrefix(line, "*** Add File:"))
		case strings.HasPrefix(line, "*** Update File:"):
			s.kind = "update"
			s.path = strings.TrimSpace(strings.TrimPrefix(line, "*** Update File:"))
		case strings.HasPrefix(line, "*** Delete File:"):
			s.kind = "delete"
			s.path = strings.TrimSpace(strings.TrimPrefix(line, "*** Delete File:"))
		default:
			return nil, fmt.Errorf("invalid patch section: %s", line)
		}
		if s.path == "" {
			return nil, errors.New("patch path is empty")
		}
		i++
		if s.kind == "add" {
			for i < len(lines)-1 && !patchHeader(lines[i]) {
				if !strings.HasPrefix(lines[i], "+") {
					return nil, fmt.Errorf("invalid add line: %s", lines[i])
				}
				s.added = append(s.added, lines[i][1:])
				i++
			}
		}
		if s.kind == "update" {
			if i+1 < len(lines) && strings.HasPrefix(lines[i], "--- ") && strings.HasPrefix(lines[i+1], "+++ ") {
				i += 2
			}
			if i < len(lines)-1 && strings.HasPrefix(lines[i], "*** Move to:") {
				s.move = strings.TrimSpace(strings.TrimPrefix(lines[i], "*** Move to:"))
				if s.move == "" {
					return nil, errors.New("move path is empty")
				}
				i++
			}
			for i < len(lines)-1 && !patchHeader(lines[i]) {
				if !strings.HasPrefix(lines[i], "@@") {
					return nil, fmt.Errorf("invalid hunk header: %s", lines[i])
				}
				h := patchHunk{context: strings.TrimSpace(lines[i][2:])}
				if m := unifiedHeader.FindStringSubmatch(lines[i]); m != nil {
					h.unified = true
					h.hintLine, _ = strconv.Atoi(m[1])
					h.context = m[2]
				}
				i++
				for i < len(lines)-1 && !patchHeader(lines[i]) && !strings.HasPrefix(lines[i], "@@") {
					line = lines[i]
					i++
					if line == "*** End of File" {
						h.eof = true
						break
					}
					if line == "" {
						return nil, errors.New("invalid empty hunk line")
					}
					switch line[0] {
					case ' ':
						h.old = append(h.old, line[1:])
						h.next = append(h.next, line[1:])
					case '-':
						h.old = append(h.old, line[1:])
					case '+':
						h.next = append(h.next, line[1:])
					default:
						return nil, fmt.Errorf("invalid hunk line: %s", line)
					}
				}
				s.hunks = append(s.hunks, h)
			}
			if len(s.hunks) == 0 {
				return nil, errors.New("update section has no hunks")
			}
		}
		sections = append(sections, s)
	}
	if len(sections) == 0 {
		return nil, errors.New("patch has no file sections")
	}
	return sections, nil
}

func patchNormalize(s string) string {
	return strings.NewReplacer("‘", "'", "’", "'", "‚", "'", "‛", "'", "“", "\"", "”", "\"", "„", "\"", "‟", "\"", "‐", "-", "‑", "-", "‒", "-", "–", "-", "—", "-", "―", "-", "…", "...", " ", " ").Replace(strings.TrimSpace(s))
}
func patchFind(lines, pattern []string, start int, eof bool) int {
	if len(pattern) == 0 {
		return -1
	}
	compare := []func(string) string{func(s string) string { return s }, func(s string) string { return strings.TrimRight(s, " \t\r\n") }, strings.TrimSpace, patchNormalize}
	for _, norm := range compare {
		if eof {
			i := len(lines) - len(pattern)
			if i >= start {
				match := true
				for j, v := range pattern {
					if norm(lines[i+j]) != norm(v) {
						match = false
						break
					}
				}
				if match {
					return i
				}
			}
		}
		for i := start; i+len(pattern) <= len(lines); i++ {
			match := true
			for j, v := range pattern {
				if norm(lines[i+j]) != norm(v) {
					match = false
					break
				}
			}
			if match {
				return i
			}
		}
	}
	return -1
}
func applyHunks(text string, hunks []patchHunk) (string, error) {
	lines := strings.Split(text, "\n")
	if strings.HasSuffix(text, "\n") {
		lines = lines[:len(lines)-1]
	}
	if text == "" {
		lines = nil
	}
	cursor := 0
	type replacement struct {
		start, count int
		next         []string
	}
	var replacements []replacement
	for _, h := range hunks {
		snippet := func() string {
			var b strings.Builder
			at := min(len(lines), max(cursor, h.hintLine-1))
			for i := max(0, at-8); i < min(len(lines), at+9); i++ {
				fmt.Fprintf(&b, "\n%d\t%.300s", i+1, lines[i])
			}
			return b.String()
		}
		if h.context != "" && !h.unified {
			at := patchFind(lines, []string{h.context}, cursor, false)
			if at < 0 {
				return "", fmt.Errorf("hunk context not found: %s%s", h.context, snippet())
			}
			cursor = at + 1
		}
		at := len(lines)
		old, next := h.old, h.next
		if h.unified && len(old) == 0 {
			at = min(len(lines), max(cursor, h.hintLine))
			cursor = at
		}
		if len(h.old) > 0 {
			at = h.locate(lines, old, cursor)
			if at < 0 && old[len(old)-1] == "" {
				old = old[:len(old)-1]
				if len(next) > 0 && next[len(next)-1] == "" {
					next = next[:len(next)-1]
				}
				at = h.locate(lines, old, cursor)
			}
			if at < 0 {
				return "", fmt.Errorf("hunk lines were not found%s", snippet())
			}
			cursor = at + len(old)
		}
		replacements = append(replacements, replacement{start: at, count: len(old), next: next})
	}
	sort.SliceStable(replacements, func(i, j int) bool { return replacements[i].start < replacements[j].start })
	for i := len(replacements) - 1; i >= 0; i-- {
		r := replacements[i]
		next := make([]string, 0, len(lines)-r.count+len(r.next))
		next = append(next, lines[:r.start]...)
		next = append(next, r.next...)
		next = append(next, lines[r.start+r.count:]...)
		lines = next
	}
	if len(lines) == 0 {
		return "", nil
	}
	return strings.Join(lines, "\n") + "\n", nil
}

type patchFile struct {
	path            string
	before, after   []byte
	existed, remove bool
	mode            os.FileMode
}

// ApplyCodingPatch locks all paths in stable order, validates every section and
// encoding before writing, and attempts rollback if a later filesystem commit fails.
func (s *Service) ApplyCodingPatch(ctx context.Context, cwd, patch string) ([]PatchChange, error) {
	sections, err := parsePatch(patch)
	if err != nil {
		return nil, err
	}
	paths := map[string]string{}
	for i := range sections {
		section := &sections[i]
		if !filepath.IsAbs(section.path) {
			section.path = filepath.Join(cwd, section.path)
		}
		section.path, err = resolve(section.path)
		if err != nil {
			return nil, err
		}
		if section.move != "" {
			if !filepath.IsAbs(section.move) {
				section.move = filepath.Join(cwd, section.move)
			}
			section.move, err = resolve(section.move)
			if err != nil {
				return nil, err
			}
		}
		for _, p := range []string{section.path, section.move} {
			if p == "" {
				continue
			}
			key, e := commitIdentity(p)
			if e != nil {
				return nil, e
			}
			if _, ok := paths[key]; ok {
				return nil, fmt.Errorf("path occurs more than once in patch: %s", p)
			}
			paths[key] = p
		}
	}
	if len(paths) > 128 {
		return nil, errors.New("patch exceeds 128 paths")
	}
	keys := make([]string, 0, len(paths))
	for k := range paths {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var unlocks []func()
	defer func() {
		for i := len(unlocks) - 1; i >= 0; i-- {
			unlocks[i]()
		}
	}()
	for _, k := range keys {
		unlock, e := s.acquire(ctx, paths[k])
		if e != nil {
			return nil, e
		}
		unlocks = append(unlocks, unlock)
	}
	var changes []PatchChange
	var files []patchFile
	for _, section := range sections {
		info, e := os.Lstat(section.path)
		exists := e == nil
		if e != nil && !os.IsNotExist(e) {
			return nil, e
		}
		if exists && !info.Mode().IsRegular() {
			return nil, fmt.Errorf("not a regular file: %s", section.path)
		}
		if section.kind == "add" {
			if exists {
				return nil, fmt.Errorf("file already exists: %s", section.path)
			}
			data := []byte(strings.Join(section.added, "\n") + "\n")
			files = append(files, patchFile{path: section.path, after: data, mode: 0644})
			changes = append(changes, PatchChange{Kind: "add", Path: section.path, Data: data, Format: TextFormat{Encoding: "utf8", Newline: "\n"}})
			continue
		}
		if !exists {
			return nil, fmt.Errorf("file not found: %s", section.path)
		}
		old, e := os.ReadFile(section.path)
		if e != nil {
			return nil, e
		}
		mode := info.Mode().Perm()
		if section.kind == "delete" {
			files = append(files, patchFile{path: section.path, before: old, existed: true, remove: true, mode: mode})
			changes = append(changes, PatchChange{Kind: "delete", Path: section.path})
			continue
		}
		text, format, e := DecodeCodingText(old)
		if e != nil {
			return nil, e
		}
		text, e = applyHunks(text, section.hunks)
		if e != nil {
			return nil, fmt.Errorf("%s: %w", section.path, e)
		}
		data, e := EncodeCodingText(text, format)
		if e != nil {
			return nil, e
		}
		if section.move != "" {
			if _, e = os.Lstat(section.move); e == nil {
				return nil, fmt.Errorf("move destination already exists: %s", section.move)
			} else if !os.IsNotExist(e) {
				return nil, e
			}
			files = append(files, patchFile{path: section.move, after: data, mode: mode}, patchFile{path: section.path, before: old, existed: true, remove: true, mode: mode})
			changes = append(changes, PatchChange{Kind: "move", Path: section.path, Move: section.move, Data: data, Format: format})
		} else {
			files = append(files, patchFile{path: section.path, before: old, after: data, existed: true, mode: mode})
			changes = append(changes, PatchChange{Kind: "update", Path: section.path, Data: data, Format: format})
		}
	}
	for _, file := range files {
		if !file.remove {
			if err = ensureParent(file.path, true); err != nil {
				return nil, err
			}
		}
	}
	committed := 0
	for _, file := range files {
		if err = ctx.Err(); err == nil && file.existed {
			var current []byte
			current, err = os.ReadFile(file.path)
			if err == nil && !bytes.Equal(current, file.before) {
				err = fmt.Errorf("file changed during patch: %s", file.path)
			}
		}
		if err != nil {
			// Roll back the earlier files below.
		} else if file.remove {
			err = os.Remove(file.path)
		} else {
			err = atomicWrite(ctx, file.path, file.after, file.mode, !file.existed)
		}
		if err != nil {
			var rollback []string
			for i := committed - 1; i >= 0; i-- {
				f := files[i]
				var e error
				if f.remove {
					if _, statErr := os.Lstat(f.path); !os.IsNotExist(statErr) {
						e = fmt.Errorf("cannot restore externally changed path %s", f.path)
					} else {
						e = atomicWrite(context.Background(), f.path, f.before, f.mode, true)
					}
				} else if current, readErr := os.ReadFile(f.path); readErr != nil || !bytes.Equal(current, f.after) {
					e = fmt.Errorf("cannot roll back externally changed path %s", f.path)
				} else if f.existed {
					e = atomicWrite(context.Background(), f.path, f.before, f.mode, false)
				} else {
					e = os.Remove(f.path)
				}
				if e != nil {
					rollback = append(rollback, e.Error())
				}
			}
			if len(rollback) > 0 {
				return nil, fmt.Errorf("patch failed: %w; rollback failed: %s", err, strings.Join(rollback, "; "))
			}
			return nil, err
		}
		committed++
	}
	return changes, nil
}

func (h patchHunk) locate(lines, old []string, cursor int) int {
	if h.hintLine > 0 && !h.eof {
		target := min(len(lines), h.hintLine-1)
		for d := 0; d <= 30; d++ {
			for _, pos := range []int{target - d, target + d} {
				if pos >= cursor && pos+len(old) <= len(lines) && slices.Equal(lines[pos:pos+len(old)], old) {
					return pos
				}
			}
		}
	}
	return patchFind(lines, old, cursor, h.eof)
}
