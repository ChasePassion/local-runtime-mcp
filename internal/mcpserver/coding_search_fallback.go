package mcpserver

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
	dotignore "github.com/codeglyph/go-dotignore/v2"
)

func globMatches(pattern, path string) (bool, error) {
	pattern = filepath.ToSlash(pattern)
	path = filepath.ToSlash(filepath.Clean(path))
	if !strings.Contains(pattern, "/") {
		path = filepath.Base(path)
	}
	return doublestar.Match(pattern, path)
}

// fallbackFiles uses a hierarchical gitignore matcher and avoids hidden trees.
func fallbackFiles(ctx context.Context, path string) ([]string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return []string{path}, nil
	}
	root := repositoryRoot(path)
	if root == "" {
		root = path
	}
	config := dotignore.DefaultRepositoryConfig()
	config.SkipFolders = []string{".git", "node_modules"}
	matcher, err := dotignore.NewRepositoryMatcherWithConfig(root, config)
	if err != nil {
		return nil, err
	}
	var result []string
	err = matcher.Walk(func(p string, d fs.DirEntry, ignored bool, walkErr error) error {
		if e := ctx.Err(); e != nil {
			return e
		}
		if walkErr != nil {
			return walkErr
		}
		if p == root {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if ignored || d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		rel, e := filepath.Rel(path, p)
		if e != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil
		}
		result = append(result, p)
		return nil
	})
	return result, err
}

func fallbackGlob(ctx context.Context, root, pattern string) ([]string, error) {
	files, err := fallbackFiles(ctx, root)
	if err != nil {
		return nil, err
	}
	var result []string
	for _, path := range files {
		rel, e := filepath.Rel(root, path)
		if e != nil {
			continue
		}
		yes, e := globMatches(pattern, rel)
		if e != nil {
			return nil, e
		}
		if yes {
			result = append(result, path)
		}
	}
	return result, nil
}

func typeMatches(kind, path string) (bool, error) {
	if kind == "" {
		return true, nil
	}
	ext := strings.ToLower(filepath.Ext(path))
	types := map[string][]string{"go": {".go"}, "js": {".js", ".jsx", ".mjs", ".cjs"}, "ts": {".ts", ".tsx", ".mts", ".cts"}, "py": {".py", ".pyi"}, "rust": {".rs"}, "java": {".java"}, "json": {".json"}, "html": {".html", ".htm"}, "css": {".css"}, "md": {".md", ".markdown"}, "c": {".c", ".h"}, "cpp": {".cc", ".cpp", ".cxx", ".hpp", ".h"}, "sh": {".sh", ".bash"}}
	list, ok := types[kind]
	if !ok {
		return false, fmt.Errorf("unsupported file type %q without ripgrep", kind)
	}
	for _, v := range list {
		if ext == v {
			return true, nil
		}
	}
	return false, nil
}

func fallbackGrep(ctx context.Context, cwd, path string, in grepInput) (string, error) {
	pattern := in.Pattern
	if in.IgnoreCase {
		pattern = "(?i)" + pattern
	}
	if in.Multiline {
		pattern = "(?s)" + pattern
	}
	rx, err := regexp.Compile(pattern)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	files, err := fallbackFiles(ctx, path)
	if err != nil {
		return "", err
	}
	sort.Strings(files)
	mode := in.OutputMode
	if mode == "" {
		mode = "files_with_matches"
	}
	if mode != "content" && mode != "files_with_matches" && mode != "count" {
		return "", fmt.Errorf("invalid output_mode")
	}
	var output []string
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		rel, err := filepath.Rel(cwd, file)
		if err != nil {
			rel = file
		}
		if in.Glob != "" {
			match, e := globMatches(in.Glob, filepath.ToSlash(rel))
			if e != nil {
				return "", e
			}
			if !match {
				continue
			}
		}
		ok, e := typeMatches(in.Type, file)
		if e != nil {
			return "", e
		}
		if !ok {
			continue
		}
		data, e := os.ReadFile(file)
		if e != nil {
			return "", e
		}
		if strings.ContainsRune(string(data), 0) {
			continue
		}
		text := strings.ReplaceAll(string(data), "\r\n", "\n")
		lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
		hit := make(map[int][]string)
		if in.Multiline {
			for _, span := range rx.FindAllStringIndex(text, -1) {
				start := strings.Count(text[:span[0]], "\n")
				end := strings.Count(text[:span[1]], "\n")
				if end >= len(lines) {
					end = len(lines) - 1
				}
				for i := start; i <= end; i++ {
					hit[i] = append(hit[i], lines[i])
				}
			}
		} else {
			for i, line := range lines {
				matches := rx.FindAllString(line, -1)
				if len(matches) > 0 {
					hit[i] = matches
				}
			}
		}
		if len(hit) == 0 {
			continue
		}
		if mode == "files_with_matches" {
			output = append(output, rel)
			continue
		}
		if mode == "count" {
			output = append(output, rel+":"+strconv.Itoa(len(hit)))
			continue
		}
		before, after := in.Before, in.After
		if in.Context > 0 {
			before, after = in.Context, in.Context
		} else if in.ContextAlias > 0 {
			before, after = in.ContextAlias, in.ContextAlias
		}
		selected := map[int]bool{}
		for i := range hit {
			for j := max(0, i-before); j <= min(len(lines)-1, i+after); j++ {
				selected[j] = true
			}
		}
		for i, line := range lines {
			if !selected[i] {
				continue
			}
			prefix := rel + ":"
			if in.LineNumber == nil || *in.LineNumber {
				prefix += strconv.Itoa(i+1) + ":"
			}
			if in.OnlyMatching {
				for _, match := range hit[i] {
					output = append(output, prefix+match)
				}
			} else {
				output = append(output, prefix+line)
			}
		}
	}
	return strings.Join(output, "\n"), nil
}
