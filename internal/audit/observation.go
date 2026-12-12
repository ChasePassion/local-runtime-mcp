package audit

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"runtime"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/mem"
	"golang.org/x/crypto/blake2b"
)

type traceKey struct{}
type Trace struct {
	mu     sync.Mutex
	id     string
	fields map[string]any
}

func WithTrace(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, traceKey{}, &Trace{id: id, fields: map[string]any{}})
}
func TraceID(ctx context.Context) string {
	if t, ok := ctx.Value(traceKey{}).(*Trace); ok {
		return t.id
	}
	return ""
}
func Field(ctx context.Context, key string, value any) {
	if t, ok := ctx.Value(traceKey{}).(*Trace); ok {
		t.mu.Lock()
		t.fields[key] = value
		t.mu.Unlock()
	}
}
func Phase(ctx context.Context, name string) func() {
	start := time.Now()
	return func() {
		if t, ok := ctx.Value(traceKey{}).(*Trace); ok {
			t.mu.Lock()
			key := name + "_us"
			n, _ := t.fields[key].(int64)
			t.fields[key] = n + time.Since(start).Microseconds()
			t.mu.Unlock()
		}
	}
}
func (s *Store) FinishTrace(ctx context.Context, kind string) {
	if t, ok := ctx.Value(traceKey{}).(*Trace); ok {
		t.mu.Lock()
		defer t.mu.Unlock()
		s.Observe(kind, t.id, t.fields)
	}
}
func (s *Store) Observe(kind, id string, fields any) {
	if s == nil {
		return
	}
	b, err := json.Marshal(fields)
	if err != nil {
		return
	}
	at := time.Now().UnixMilli()
	if !s.writer.enqueue(func(tx *sql.Tx) (func(), error) {
		_, err := tx.Exec("INSERT INTO runtime_observations(at_ms,kind,trace_id,detail) VALUES(?,?,?,?)", at, kind, id, string(b))
		return nil, err
	}) {
		s.dropped.Add(1)
	}
}
func (s *Store) sample() {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	s.writer.mu.RLock()
	depth := len(s.writer.q)
	s.writer.mu.RUnlock()
	v := map[string]any{"heap_bytes": m.HeapAlloc, "gc_count": m.NumGC, "gc_pause_ns": m.PauseTotalNs, "goroutines": runtime.NumGoroutine(), "queue": depth, "dropped": s.dropped.Load(), "active": s.active.Load(), "batch_us": s.writer.lastUS.Load()}
	if cpuPct, e := cpu.Percent(0, false); e == nil && len(cpuPct) > 0 {
		v["cpu_percent"] = cpuPct[0]
	}
	if ram, e := mem.VirtualMemory(); e == nil {
		v["available_bytes"] = ram.Available
		v["used_percent"] = ram.UsedPercent
		v["swap_free_bytes"] = ram.SwapFree
	}
	s.Observe("system", "", v)
}
func (s *Store) BeginCall(ctx context.Context) func() {
	if s == nil {
		return func() {}
	}
	Field(ctx, "concurrency", s.active.Add(1))
	return func() { s.active.Add(-1) }
}

// Only a bounded in-memory signature is used to correlate repeat requests.
// This is observational and must never suppress the call.
type repeatIndex struct {
	mu   sync.Mutex
	last map[[32]byte]repeatEntry
}
type repeatEntry struct {
	at time.Time
	id string
}

func (s *Store) TrackRepeat(ctx context.Context, session, tool, cwd string, raw json.RawMessage) {
	if s == nil || tool != "Read" && tool != "Bash" {
		return
	}
	var fields map[string]any
	if json.Unmarshal(raw, &fields) != nil {
		return
	}
	delete(fields, "description")
	delete(fields, "timeout")
	delete(fields, "yield_time_ms")
	var b bytes.Buffer
	_ = json.NewEncoder(&b).Encode([]any{session, tool, cwd, fields})
	key := blake2b.Sum256(b.Bytes())
	now := time.Now()
	s.repeats.mu.Lock()
	if s.repeats.last == nil || len(s.repeats.last) >= 4096 {
		s.repeats.last = make(map[[32]byte]repeatEntry)
	}
	prev, ok := s.repeats.last[key]
	s.repeats.last[key] = repeatEntry{now, TraceID(ctx)}
	s.repeats.mu.Unlock()
	if ok && now.Sub(prev.at) < 10*time.Minute {
		Field(ctx, "repeat_trace", prev.id)
		Field(ctx, "repeat_ms", now.Sub(prev.at).Milliseconds())
	}
}
