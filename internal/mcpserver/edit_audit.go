package mcpserver

import (
	"context"
	"unicode/utf8"

	"github.com/hicancan/local-runtime-mcp/internal/filesystem"
)

type editAuditKey struct{}
type editAuditDetail struct {
	Strategy string                `json:"match_strategy"`
	Hunks    []filesystem.EditHunk `json:"diff_hunks"`
}

func recordEditAudit(ctx context.Context, content, replacement string, match filesystem.EditMatch) {
	detail, ok := ctx.Value(editAuditKey{}).(*editAuditDetail)
	if !ok {
		return
	}
	detail.Strategy = match.Strategy
	detail.Hunks = match.Hunks(content, replacement)
	for i := range detail.Hunks {
		detail.Hunks[i].Removed = clipAudit(detail.Hunks[i].Removed)
		detail.Hunks[i].Added = clipAudit(detail.Hunks[i].Added)
	}
}
func clipAudit(value string) string {
	if len(value) <= 4096 {
		return value
	}
	value = value[:4096]
	for !utf8.ValidString(value) {
		value = value[:len(value)-1]
	}
	return value + "…"
}
