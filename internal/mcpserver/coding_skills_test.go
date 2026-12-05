package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hicancan/local-runtime-mcp/internal/filesystem"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestSkillToolListsAndLoadsFromAgentsDir(t *testing.T) {
	skillsDir := t.TempDir()
	bugDir := filepath.Join(skillsDir, "bug-fix")
	if err := os.MkdirAll(bugDir, 0755); err != nil {
		t.Fatal(err)
	}
	skillBody := "---\nname: bug-fix\ndescription: Locate and fix software defects.\n---\n\n# Bug Fix\nUse script at ${CLAUDE_SKILL_DIR}/check.sh and ${ZCODE_SKILL_DIR}/run.sh.\n"
	if err := os.WriteFile(filepath.Join(bugDir, "SKILL.md"), []byte(skillBody), 0644); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	managed := NewManaged(Dependencies{
		Filesystem: filesystem.New(),
		SkillsDir:  skillsDir,
		Wire:       "local",
	})
	t.Cleanup(managed.Close)

	cSide, sSide := mcp.NewInMemoryTransports()
	if _, err := managed.Server.Connect(ctx, sSide, nil); err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "skill-test", Version: "1"}, nil)
	sess, err := client.Connect(ctx, cSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	listed, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var skillTool *mcp.Tool
	for _, tl := range listed.Tools {
		if tl.Name == "Skill" {
			skillTool = tl
			break
		}
	}
	if skillTool == nil {
		t.Fatal("Skill tool not registered")
	}
	if !strings.Contains(skillTool.Description, "- bug-fix: Locate and fix software defects.") {
		t.Fatalf("Skill description missing listing: %s", skillTool.Description)
	}

	res := callOK(t, sess, "Skill", map[string]any{"skill": "/bug-fix", "args": "case-42"})
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("expected text content, got %T", res.Content[0])
	}
	for _, want := range []string{
		`<skill_content name="bug-fix">`,
		"Base directory for this skill: " + bugDir,
		bugDir + "/check.sh",
		bugDir + "/run.sh",
		"Arguments: case-42",
		"</skill_content>",
	} {
		if !strings.Contains(tc.Text, want) {
			t.Fatalf("missing %q in skill result:\n%s", want, tc.Text)
		}
	}
}
