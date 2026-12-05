package mcpserver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/hicancan/local-runtime-mcp/internal/audit"
	"github.com/hicancan/local-runtime-mcp/internal/filesystem"
)

func TestEditAuditContainsActualMatchAndDiff(t *testing.T) {
	store, err := audit.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	s, _ := testSession(t, store, false)
	path := filepath.Join(t.TempDir(), "file.txt")
	if err = os.WriteFile(path, []byte("first\n  second\n"), 0644); err != nil {
		t.Fatal(err)
	}
	callOK(t, s, "Read", map[string]any{"file_path": path})
	callOK(t, s, "Edit", map[string]any{"file_path": path, "old_string": "1\tfirst\n2\t  second", "new_string": "changed"})
	events, err := store.ListEvents(audit.EventFilter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var detail struct {
		Strategy string                `json:"match_strategy"`
		Hunks    []filesystem.EditHunk `json:"diff_hunks"`
	}
	found := false
	for _, event := range events {
		if event.ToolName == "Edit" {
			if err = json.Unmarshal([]byte(event.ResultJSON), &detail); err != nil {
				t.Fatal(err)
			}
			found = true
			break
		}
	}
	if !found || detail.Strategy != "line_number_prefix_stripped" || len(detail.Hunks) != 1 || detail.Hunks[0].Line != 1 || detail.Hunks[0].Removed != "first\n  second" || detail.Hunks[0].Added != "changed" {
		t.Fatalf("invalid audit detail: %+v", detail)
	}
}
