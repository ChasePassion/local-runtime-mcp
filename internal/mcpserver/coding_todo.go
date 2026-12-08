package mcpserver

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type todoItem struct {
	Content    string `json:"content"`
	Status     string `json:"status"`
	ActiveForm string `json:"activeForm,omitempty"`
	Priority   string `json:"priority,omitempty"`
}
type todoInput struct {
	Todos []todoItem `json:"todos,omitempty"`
}

func todoToolSpec(m *Managed, wire string) toolSpec {
	t := tool("TodoWrite", "Update task plan", "Maintain a lightweight in-memory plan for this session. Pass todos to replace the list; [] clears it. Omit todos to recall the current plan. Each item has content, status (pending/in_progress/completed), and optional activeForm and priority. Use for multi-step work and update as results arrive; simple tasks need no plan.", true, false, true, false)
	return toolSpec{name: "TodoWrite", readOnly: true, register: func(server *mcp.Server) {
		mcp.AddTool(server, t, func(ctx context.Context, req *mcp.CallToolRequest, in todoInput) (*mcp.CallToolResult, any, error) {
			sid, _, _, _, _ := resolveCaller(ctx, m, req.Session, wire, "")
			s := m.codingState(sid)
			s.mu.Lock()
			defer s.mu.Unlock()
			if in.Todos != nil {
				s.todos = append([]todoItem(nil), in.Todos...)
			}
			var out strings.Builder
			if len(s.todos) == 0 {
				out.WriteString("No todos.")
			}
			for i, item := range s.todos {
				fmt.Fprintf(&out, "%d. [%s] %s\n", i+1, item.Status, item.Content)
			}
			return codingResult(strings.TrimSpace(out.String()), nil), nil, nil
		})
	}}
}
