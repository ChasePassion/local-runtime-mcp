package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gopkg.in/yaml.v3"
)

const (
	maxSkillContentBytes     = 100_000
	maxSkillDescSummaryRunes = 180
)

type skillInput struct {
	Skill string `json:"skill"`
	Args  string `json:"args,omitempty"`
}

type skillEntry struct {
	Name        string
	Description string
	BaseDir     string
	FilePath    string
}

type skillFrontmatter struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
}

func scanSkillsDir(dir string) []skillEntry {
	if strings.TrimSpace(dir) == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []skillEntry
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		baseDir := filepath.Join(dir, name)
		info, err := os.Stat(baseDir)
		if err != nil || !info.IsDir() {
			continue
		}
		skillFile := filepath.Join(baseDir, "SKILL.md")
		data, err := os.ReadFile(skillFile)
		if err != nil {
			continue
		}
		fm, _ := parseSkillMarkdown(string(data))
		skillName := strings.TrimSpace(fm.Name)
		if skillName == "" {
			skillName = name
		}
		out = append(out, skillEntry{
			Name:        skillName,
			Description: summarizeSkillDesc(fm.Description),
			BaseDir:     baseDir,
			FilePath:    skillFile,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

func parseSkillMarkdown(raw string) (skillFrontmatter, string) {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	trimmed := strings.TrimPrefix(normalized, "\uFEFF")
	if !strings.HasPrefix(trimmed, "---\n") {
		return skillFrontmatter{}, strings.TrimSpace(trimmed)
	}
	rest := trimmed[len("---\n"):]
	idx := strings.Index(rest, "\n---\n")
	bodyStart := 0
	fmText := ""
	if idx >= 0 {
		fmText = rest[:idx]
		bodyStart = idx + len("\n---\n")
	} else if strings.HasSuffix(rest, "\n---") {
		fmText = rest[:len(rest)-len("\n---")]
		bodyStart = len(rest)
	} else {
		return skillFrontmatter{}, strings.TrimSpace(trimmed)
	}
	var fm skillFrontmatter
	_ = yaml.Unmarshal([]byte(fmText), &fm)
	return fm, strings.TrimSpace(rest[bodyStart:])
}

func summarizeSkillDesc(desc string) string {
	fields := strings.Fields(strings.TrimSpace(desc))
	if len(fields) == 0 {
		return ""
	}
	clean := strings.Join(fields, " ")
	runes := []rune(clean)
	if len(runes) > maxSkillDescSummaryRunes {
		return string(runes[:maxSkillDescSummaryRunes-1]) + "…"
	}
	return clean
}

func buildSkillToolDescription(skills []skillEntry) string {
	var b strings.Builder
	b.WriteString(`Invoke a skill.

A skill is a packaged set of instructions the user has set up for a particular kind of task (review checklist, bug fixing, research workflow, document generation, etc.). When the task at hand matches a listed skill, call this tool first — the skill's full instructions load into the turn for you to follow in place of your default approach.

- skill: exact name from the listing below, no leading slash.
- args: optional arguments to pass through.`)
	if len(skills) > 0 {
		b.WriteString("\n\nAvailable skills:\n")
		for _, sk := range skills {
			if sk.Description != "" {
				fmt.Fprintf(&b, "- %s: %s\n", sk.Name, sk.Description)
			} else {
				fmt.Fprintf(&b, "- %s\n", sk.Name)
			}
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func expandSkillVars(content, baseDir string) string {
	r := strings.NewReplacer(
		"${CLAUDE_SKILL_DIR}", baseDir,
		"${ZCODE_SKILL_DIR}", baseDir,
	)
	return r.Replace(content)
}

func truncateSkillBytes(s string, maxBytes int) (string, bool) {
	if len(s) <= maxBytes {
		return s, false
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}

func skillToolSpec(skillsDir string) toolSpec {
	skills := scanSkillsDir(skillsDir)
	t := tool("Skill", "Invoke skill", buildSkillToolDescription(skills), true, false, true, false)
	return toolSpec{
		name:     "Skill",
		readOnly: true,
		register: func(server *mcp.Server) {
			mcp.AddTool(server, t, func(ctx context.Context, req *mcp.CallToolRequest, in skillInput) (*mcp.CallToolResult, any, error) {
				target := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(in.Skill), "/"))
				if target == "" {
					return codingResult("", errors.New("skill name is required")), nil, nil
				}
				// Re-scan on demand so newly added or edited skills work without restart.
				current := scanSkillsDir(skillsDir)
				var matched *skillEntry
				for i := range current {
					if strings.EqualFold(current[i].Name, target) || strings.EqualFold(filepath.Base(current[i].BaseDir), target) {
						matched = &current[i]
						break
					}
				}
				if matched == nil {
					return codingResult("", fmt.Errorf("skill %q not found in %s", target, skillsDir)), nil, nil
				}
				data, err := os.ReadFile(matched.FilePath)
				if err != nil {
					return codingResult("", err), nil, nil
				}
				_, body := parseSkillMarkdown(string(data))
				if body == "" {
					body = strings.TrimSpace(string(data))
				}
				expanded := expandSkillVars(body, matched.BaseDir)
				expanded, truncated := truncateSkillBytes(expanded, maxSkillContentBytes)

				var out strings.Builder
				fmt.Fprintf(&out, "<skill_content name=%q>\n# Skill: %s\n\n%s\n\nBase directory for this skill: %s\nRelative paths in this skill are relative to this base directory.",
					matched.Name, matched.Name, expanded, matched.BaseDir)
				if strings.TrimSpace(in.Args) != "" {
					fmt.Fprintf(&out, "\nArguments: %s", strings.TrimSpace(in.Args))
				}
				if truncated {
					out.WriteString("\n[Skill content truncated]")
				}
				out.WriteString("\n</skill_content>")
				return codingResult(out.String(), nil), nil, nil
			})
		},
	}
}

func coreSkills(dir string) string {
	entries := scanSkillsDir(dir)
	var out strings.Builder
	seen := map[string]bool{}
	add := func(e skillEntry) {
		if seen[e.Name] || len(seen) >= 10 {
			return
		}
		desc, _ := truncateSkillBytes(strings.Join(strings.Fields(e.Description), " "), 34)
		line := "\n" + e.Name + ": " + desc
		if out.Len()+len(line) > 560 {
			return
		}
		seen[e.Name] = true
		out.WriteString(line)
	}
	for _, name := range []string{"codex-subagent", "bug-fix", "code-review-excellence", "find-docs", "ui-ux-pro-max", "react-best-practices", "test-quality-engineering", "code-simplification"} {
		for _, e := range entries {
			if e.Name == name {
				add(e)
			}
		}
	}
	for _, e := range entries {
		add(e)
	}
	if out.Len() == 0 {
		return ""
	}
	return "\n# Core Local Skills\nUse Skill(skill=…)" + out.String()
}
