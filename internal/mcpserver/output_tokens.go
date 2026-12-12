package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/hicancan/local-runtime-mcp/internal/audit"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Mirrors ZCode core/src/context/utils.ts and shared/src/usage-stats.ts.
// JS counts UTF-16 units. Only U+4E00..U+9FFF receives an extra unit.
func tokenWeight(r rune) int {
	if r > 0xffff || r >= 0x4e00 && r <= 0x9fff {
		return 2
	}
	return 1
}
func estimateTokens(text string) int {
	units := 0
	for _, r := range text {
		units += tokenWeight(r)
	}
	return (units + 2) / 3
}
func tokenPrefix(text string, units int) string {
	for i, r := range text {
		units -= tokenWeight(r)
		if units < 0 {
			return text[:i]
		}
	}
	return text
}
func fitTokens(text string, limit int) (string, int) {
	n := estimateTokens(text)
	if limit <= 0 || n <= limit {
		return text, n
	}
	marker := fmt.Sprintf("\n… [%d estimated tokens, truncated] …\n", n)
	units := 3 * (limit - estimateTokens(marker))
	if units < 9 {
		return tokenPrefix(text, limit*3), n
	}
	head := tokenPrefix(text, units/3)
	remaining := units - units/3
	idx := len(text)
	for idx > len(head) {
		r, width := utf8.DecodeLastRuneInString(text[:idx])
		remaining -= tokenWeight(r)
		if remaining < 0 {
			break
		}
		idx -= width
	}
	return head + marker + text[idx:], n
}
func textMetrics(call *mcp.CallToolResult) (int, int, int) {
	n, blocks, images := 0, 0, 0
	for _, c := range call.Content {
		switch v := c.(type) {
		case *mcp.TextContent:
			blocks++
			k := estimateTokens(v.Text)
			n += k
		case *mcp.ImageContent:
			images++
		}
	}
	return n, blocks, images
}
func (m *Managed) formatObserved(ctx context.Context, sid, agent, name string, limit int, r mcp.Result, e error) (mcp.Result, error) {
	if e != nil {
		return r, e
	}
	call, ok := r.(*mcp.CallToolResult)
	if !ok || call == nil {
		return r, nil
	}
	defer audit.Phase(ctx, "result_format")()
	original, _, _ := textMetrics(call)
	if limit == 0 {
		r, e = m.budgetResult(sid, name, r, e)
		if e != nil {
			return r, e
		}
		call = r.(*mcp.CallToolResult)
	}
	var texts []string
	var content []mcp.Content
	for _, item := range call.Content {
		if t, ok := item.(*mcp.TextContent); ok {
			texts = append(texts, t.Text)
		} else {
			content = append(content, item)
		}
	}
	if len(texts) == 0 && call.StructuredContent != nil && agent == "gemini" {
		if b, err := json.Marshal(call.StructuredContent); err == nil {
			texts = append(texts, string(b))
		}
	}
	if len(texts) > 0 {
		text := strings.Join(texts, "\n")
		if limit > 0 && name != "TaskOutput" {
			if name == "run" || name == "wait" {
				text = modelCellText(text)
			}
			if clipped, n := fitTokens(text, limit); n > limit {
				if (name == "Grep" || name == "Glob" || name == "run" || name == "wait") && limit > 128 {
					if path, err := persistRawArtifact(m.codingState(sid), text); err == nil {
						notice := "\nFull output saved to: " + path
						cost := estimateTokens(notice)
						if cost < limit-10 {
							clipped, _ = fitTokens(text, limit-cost)
							clipped += notice
						}
					}
				}
				text = clipped
			}
		}
		if !call.IsError && (name == "Read" || name == "Bash" || name == "Grep" || name == "Glob") {
			room := -1
			if limit > 0 {
				room = max(0, limit-estimateTokens(text))
			}
			text += m.codingState(sid).notices(room)
		}
		content = append(content, &mcp.TextContent{Text: text})
		cp := *call
		cp.Content = content
		call = &cp
	}
	returned, blocks, images := textMetrics(call)
	audit.Field(ctx, "token_estimator", "zcode_utf16_cjk_div3")
	audit.Field(ctx, "original_tokens", original)
	audit.Field(ctx, "returned_tokens", returned)
	audit.Field(ctx, "text_blocks", blocks)
	audit.Field(ctx, "images", images)
	audit.Field(ctx, "truncated", returned < original || strings.Contains(strings.Join(texts, ""), "<persisted-output>"))
	return call, nil
}
