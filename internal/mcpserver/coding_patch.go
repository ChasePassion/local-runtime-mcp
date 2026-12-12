package mcpserver

import (
	"context"
	"errors"
	"strings"

	"github.com/hicancan/local-runtime-mcp/internal/filesystem"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type patchInput struct {
	PatchText string `json:"patch_text"`
}

func patchToolSpec(m *Managed, fs *filesystem.Service, wire string) toolSpec {
	t := tool("ApplyPatch", "Apply patch", `Use ApplyPatch for structured, reviewable edits that are easier to express as local diff hunks than exact old_string replacements.
Wrap multiple files in *** Begin Patch and *** End Patch. Single-file sections also accept unified @@ line ranges.
Use *** Update File: <path> with @@ hunks for existing files. Prefix context lines with a space, removed lines with -, and added lines with +.
Use *** Add File: <path> for new files and prefix every content line with +.
Use *** Delete File: <path> only when deleting the file is intentional.
Patch hunks are logical Unicode text, just like Read output. Updates preserve each existing file's detected original text encoding and line endings when possible, including GB2312, GBK, and GB18030.
If verification fails, re-read the relevant range and provide more exact context; do not switch to Python or shell replacement scripts.`, true, false, false, false)
	return toolSpec{name: "ApplyPatch", register: func(server *mcp.Server) {
		mcp.AddTool(server, t, func(ctx context.Context, req *mcp.CallToolRequest, in patchInput) (*mcp.CallToolResult, any, error) {
			if m.isReadOnlyCall(ctx) {
				return codingResult("", errors.New("patch is disabled in read-only mode")), nil, nil
			}
			sid, _, _, _, _ := resolveCaller(ctx, m, req.Session, wire, "")
			s := m.codingState(sid)
			s.mu.Lock()
			cwd := s.cwd
			s.mu.Unlock()
			changes, err := fs.ApplyCodingPatch(ctx, cwd, in.PatchText)
			if err != nil {
				return codingResult("", err), nil, nil
			}
			var out strings.Builder
			out.WriteString("Patch applied successfully.")
			for _, change := range changes {
				var mark string
				switch change.Kind {
				case "add":
					mark = "A"
				case "delete":
					mark = "D"
					if err := s.forgetFile(codingKey(change.Path)); err != nil {
						return codingResult("", err), nil, nil
					}
				case "update":
					mark = "M"
				case "move":
					mark = "M"
					if err := s.forgetFile(codingKey(change.Path)); err != nil {
						return codingResult("", err), nil, nil
					}
				}
				path := change.Path
				if change.Move != "" {
					path = change.Move
				}
				if change.Kind != "delete" {
					if err := s.rememberFile(codingKey(path), codingRecord{raw: change.Data, format: change.Format}); err != nil {
						return codingResult("", err), nil, nil
					}
				}
				out.WriteString("\n" + mark + " " + path)
				if change.Kind != "delete" {
					if text, _, e := filesystem.DecodeCodingText(change.Data); e == nil {
						out.WriteString(diagnostics(path, text))
					}
				}
			}
			return codingResult(out.String(), nil), nil, nil
		})
	}}
}
