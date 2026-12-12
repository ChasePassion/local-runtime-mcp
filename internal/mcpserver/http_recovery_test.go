package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/hicancan/local-runtime-mcp/internal/audit"
	"github.com/hicancan/local-runtime-mcp/internal/transport"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Use separate HTTP requests and cancel a foreground call while its process is live.
func TestHTTPDisconnectRecovery(t *testing.T) {
	p := filepath.Join(t.TempDir(), "audit.db")
	store, e := audit.Open(p)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { store.Close() })
	_, m := testWireSession(t, store, false, "http", 15000)
	const token = "12345678901234567890123456789012"
	srv, e := transport.NewHTTP(m.Server, transport.HTTPConfig{Listen: "127.0.0.1:0", BearerToken: token, Audit: store})
	if e != nil {
		t.Fatal(e)
	}
	root, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Run(root) }()
	defer func() { stop(); <-done }()
	call := func(ctx context.Context, id int, tool string, args map[string]any) (*mcp.CallToolResult, error) {
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}})
		req, e := http.NewRequestWithContext(ctx, "POST", "http://"+srv.Address()+"/mcp", bytes.NewReader(body))
		if e != nil {
			return nil, e
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Content-Type", "application/json")
		resp, e := http.DefaultClient.Do(req)
		if e != nil {
			return nil, e
		}
		defer resp.Body.Close()
		var envelope struct{ Result *mcp.CallToolResult }
		e = json.NewDecoder(resp.Body).Decode(&envelope)
		return envelope.Result, e
	}
	cmd := "sleep 2; echo 91"
	if runtime.GOOS == "windows" {
		cmd = "Start-Sleep -Seconds 2; Write-Output 91"
	}
	ctx, cancel := context.WithTimeout(root, 750*time.Millisecond)
	defer cancel()
	if _, e := call(ctx, 1, "Bash", map[string]any{"command": cmd}); e == nil || ctx.Err() == nil {
		t.Fatalf("expected disconnect: %v", e)
	}
	var list struct {
		Tasks []struct {
			ID string `json:"task_id"`
		}
	}
	for i := 0; i < 15; i++ {
		time.Sleep(100 * time.Millisecond)
		r, e := call(root, 2+i, "TaskOutput", map[string]any{"list": true})
		if e != nil || r == nil || r.IsError {
			t.Fatalf("list: %v %+v", e, r)
		}
		decodeStructured(t, r, &list)
		if len(list.Tasks) > 0 {
			break
		}
	}
	if len(list.Tasks) != 1 {
		t.Fatalf("recovery: %+v", list)
	}
	r, e := call(root, 20, "TaskOutput", map[string]any{"task_id": list.Tasks[0].ID, "timeout": 10000})
	if e != nil || r == nil || r.IsError {
		t.Fatalf("output: %v %+v", e, r)
	}
	var result struct {
		Exit  *int `json:"exit_code"`
		Bytes int  `json:"bytes_total"`
	}
	decodeStructured(t, r, &result)
	if result.Exit == nil || *result.Exit != 0 || result.Bytes == 0 {
		t.Fatal(result)
	}
	if _, e = store.Stats(); e != nil {
		t.Fatal(e)
	}
	report, e := audit.Performance(root, p, time.Now().Add(-time.Minute), "remote-bearer")
	if e != nil || len(report.Tools) != 2 || report.Counts["task"] < 4 {
		t.Fatalf("report: %+v %v", report, e)
	}
	var canceled int
	for _, s := range report.Tools {
		canceled += s.Canceled
	}
	if canceled == 0 {
		t.Fatal("disconnect not observed")
	}
}
