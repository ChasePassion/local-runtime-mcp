package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hicancan/local-runtime-mcp/internal/audit"
	proc "github.com/hicancan/local-runtime-mcp/internal/process"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type taskWriter struct {
	t    *codingTask
	file *os.File
}

func (w taskWriter) Write(b []byte) (int, error) {
	n, e := w.file.Write(b)
	if n == 0 {
		return n, e
	}
	t := w.t
	t.signalMu.Lock()
	first := t.written == 0
	t.written += int64(n)
	data := b[:n]
	if len(t.pending) > 0 {
		data = append(t.pending, data...)
		t.pending = nil
	}
	for len(data) > 0 {
		if !utf8.FullRune(data) {
			t.pending = append([]byte(nil), data...)
			break
		}
		r, size := utf8.DecodeRune(data)
		t.streamUnits += int64(tokenWeight(r))
		data = data[size:]
	}
	t.last = time.Now()
	if first {
		t.first = t.last
	}
	close(t.changed)
	t.changed = make(chan struct{})
	t.signalMu.Unlock()
	if first {
		t.record("first_output", nil)
	}
	return n, e
}
func (t *codingTask) finished() bool {
	select {
	case <-t.done:
		return true
	default:
		return false
	}
}
func (t *codingTask) record(event string, v map[string]any) {
	if t.store == nil {
		return
	}
	if v == nil {
		v = map[string]any{}
	}
	v["task_id"] = t.id
	v["state"] = event
	v["elapsed_ms"] = time.Since(t.startedAt).Milliseconds()
	t.signalMu.Lock()
	v["bytes"] = t.written
	v["stream_tokens_estimate"] = (t.streamUnits + 2) / 3
	if !t.last.IsZero() {
		v["last_ms"] = t.last.UnixMilli()
	}
	t.signalMu.Unlock()
	t.store.Observe("task", t.traceID, v)
}
func duplicateHint(id string) string {
	if id == "" {
		return ""
	}
	return "\nIdentical command also active at launch: " + id
}
func (s *codingSession) backgroundTasks() []*codingTask {
	s.mu.Lock()
	var tasks []*codingTask
	for _, t := range s.tasks {
		if t.background.Load() {
			tasks = append(tasks, t)
		}
	}
	s.mu.Unlock()
	sort.Slice(tasks, func(i, j int) bool { return tasks[i].startedAt.After(tasks[j].startedAt) })
	return tasks
}
func (s *codingSession) notices(budget int) string {
	var b strings.Builder
	for _, t := range s.backgroundTasks() {
		if !t.finished() || t.pollers.Load() != 0 || t.notified.Load() {
			continue
		}
		line := fmt.Sprintf("\n<background_task id=%q exit_code=%d>%.120s</background_task>", t.id, t.result.ExitCode, t.description)
		if budget >= 0 && estimateTokens(b.String()+line) > budget {
			break
		}
		if t.notified.CompareAndSwap(false, true) {
			b.WriteString(line)
			t.record("notified", nil)
			if b.Len() > 800 {
				break
			}
		}
	}
	return b.String()
}
func taskJSON(v any) *mcp.CallToolResult {
	data, e := json.Marshal(v)
	return codingResult(string(data), e)
}
func (s *codingSession) taskList() *mcp.CallToolResult {
	out := []map[string]any{}
	for _, t := range s.backgroundTasks() {
		entry := map[string]any{"task_id": t.id, "description": t.description, "cwd": t.cwd, "tty": t.tty, "started_ms": t.startedAt.UnixMilli(), "output_path": t.outputPath, "status": "running"}
		if t.finished() {
			entry["status"] = "completed"
			entry["exit_code"] = t.result.ExitCode
			if t.err != nil {
				entry["status"] = "failed"
			}
		}
		t.signalMu.Lock()
		entry["bytes_total"] = t.written
		t.signalMu.Unlock()
		out = append(out, entry)
	}
	return taskJSON(map[string]any{"tasks": out})
}
func (m *Managed) pollTasks(ctx context.Context, req *mcp.CallToolRequest, s *codingSession, wire string, in taskOutputInput) *mcp.CallToolResult {
	fail := func(msg string) *mcp.CallToolResult { return codingResult("", errors.New(msg)) }
	if in.List {
		return s.taskList()
	}
	ids := in.IDs
	if in.TaskID != "" {
		ids = append([]string{in.TaskID}, ids...)
	}
	if len(ids) == 0 {
		return fail("provide task_id, task_ids or list=true")
	}
	if in.Timeout < 0 || in.Timeout > 600000 {
		return fail("invalid timeout")
	}
	if in.WaitFor != "" && in.WaitFor != "output" && in.WaitFor != "completion" && in.WaitFor != "any_completed" && in.WaitFor != "either" {
		return fail("wait_for: output, completion, either or any_completed")
	}
	var pattern *regexp.Regexp
	if in.Pattern != "" {
		var e error
		pattern, e = regexp.Compile(in.Pattern)
		if e != nil {
			return codingResult("", e)
		}
	}
	var tasks []*codingTask
	seen := map[string]bool{}
	s.mu.Lock()
	for _, id := range ids {
		if t := s.tasks[id]; t != nil && !seen[id] {
			tasks = append(tasks, t)
			seen[id] = true
		}
	}
	s.mu.Unlock()
	if len(tasks) != len(ids) {
		return fail("unknown or duplicate task ID; use list=true")
	}
	for _, t := range tasks {
		t.pollers.Add(1)
		defer t.pollers.Add(-1)
	}
	audit.Field(ctx, "task_ids", ids)
	block := in.Block == nil || *in.Block
	ms := in.Timeout
	if ms == 0 {
		ms = 30000
		if isRemoteShellWire(wire) {
			ms = m.blockLimit()
		}
	}
	capMS := 0
	if block && isRemoteShellWire(wire) && ms > m.blockLimit() {
		ms = m.blockLimit()
		capMS = ms
	}
	call, cancel := context.WithTimeout(ctx, time.Duration(ms)*time.Millisecond)
	if disconnect := audit.CallMetaFromContext(ctx).RequestDone; disconnect != nil {
		go func() {
			select {
			case <-disconnect:
				cancel()
			case <-call.Done():
			}
		}()
	}
	defer cancel()
	t := tasks[0]
	defer heartbeat(ctx, req, t.outputPath)()
	if in.Input != "" || in.Columns != 0 || in.Rows != 0 || in.EOF || in.Interrupt {
		if len(tasks) != 1 {
			return fail("send input to a single task")
		}
		if m.isReadOnlyCall(ctx) {
			return fail("stdin disabled in read-only mode")
		}
		if policy := audit.CallMetaFromContext(ctx).Policy; policy != nil && !policy("Bash", false, false) {
			return fail("Bash is required to control a task")
		}
		select {
		case <-t.ready:
		case <-call.Done():
			return codingResult("", call.Err())
		}
		if t.finished() || t.processID == "" {
			return fail("task completed")
		}
		if in.Interrupt {
			if !t.tty {
				return fail("interrupt requires tty; use TaskStop for pipes")
			}
			in.Input += "\x03"
		}
		if in.EOF && t.tty {
			in.Input += "\x04"
			in.EOF = false
		}
		_, e := m.process.Continue(call, proc.ContinueOptions{SessionID: t.processID, Stdin: in.Input, CloseStdin: in.EOF, Columns: in.Columns, Rows: in.Rows, YieldTimeMS: 1})
		if e != nil && !t.finished() {
			return codingResult("", e)
		}
	}
	if block {
		end := audit.Phase(ctx, "task_wait")
		e := waitTasks(call, tasks, in, pattern)
		end()
		if e != nil {
			return codingResult("", e)
		}
		if call.Err() == context.Canceled {
			return codingResult("", context.Canceled)
		}
		if ctx.Err() != nil {
			return codingResult("", ctx.Err())
		}
	}
	if len(tasks) > 1 && in.MaxTokens > 0 {
		in.MaxTokens = max(1, in.MaxTokens/len(tasks))
	}
	var items []json.RawMessage
	for _, task := range tasks {
		done := task.finished()
		if done {
			os.Remove(task.cwdPath)
		}
		r := task.delta(done, in, capMS)
		if len(tasks) == 1 {
			return r
		}
		text := r.Content[0].(*mcp.TextContent).Text
		if !json.Valid([]byte(text)) {
			return r
		}
		items = append(items, json.RawMessage(text))
	}
	return taskJSON(map[string]any{"tasks": items})
}

// Capture the change channel and the committed byte count under one lock.
// A write racing the check closes this exact channel, so no wakeup is lost.
func waitTasks(ctx context.Context, tasks []*codingTask, in taskOutputInput, re *regexp.Regexp) error {
	starts := make([]int64, len(tasks))
	for i, t := range tasks {
		t.readMu.Lock()
		starts[i] = t.readOffset
		t.readMu.Unlock()
		if in.Cursor != nil {
			starts[i] = *in.Cursor
		}
		if in.FromStart {
			starts[i] = 0
		}
		if starts[i] < 0 {
			return errors.New("negative cursor")
		}
	}
	output := in.WaitFor == "output" || in.WaitFor == "either" || re != nil
	recv := func(ch <-chan struct{}) reflect.SelectCase {
		return reflect.SelectCase{Dir: reflect.SelectRecv, Chan: reflect.ValueOf(ch)}
	}
	for ctx.Err() == nil {
		cases := []reflect.SelectCase{recv(ctx.Done())}
		for i, t := range tasks {
			if t.finished() {
				return nil
			}
			cases = append(cases, recv(t.done))
			if !output {
				continue
			}
			t.signalMu.Lock()
			changed, n := t.changed, t.written
			t.signalMu.Unlock()
			cases = append(cases, recv(changed))
			if n <= starts[i] {
				continue
			}
			if re == nil {
				return nil
			}
			f, e := os.Open(t.outputPath)
			if e != nil {
				return e
			}
			for starts[i] < n && ctx.Err() == nil {
				off := starts[i]
				size := min(n-off, 65536)
				b := make([]byte, size)
				_, e = f.ReadAt(b, off)
				if e != nil {
					f.Close()
					return e
				}
				if re.Match(b) {
					f.Close()
					return nil
				}
				starts[i] += size
				if starts[i] < n {
					starts[i] -= 1024
				}
			}
			f.Close()
			starts[i] = max(0, starts[i]-1024)
		}
		if len(cases) > 65536 {
			return errors.New("too many tasks")
		}
		if idx, _, _ := reflect.Select(cases); idx == 0 {
			return nil
		}
	}
	return nil
}
