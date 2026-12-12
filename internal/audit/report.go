package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"sort"
	"time"
)

type Series struct {
	Client        string  `json:"client"`
	Tool          string  `json:"tool"`
	Calls         int     `json:"calls"`
	Errors        int     `json:"errors"`
	Canceled      int     `json:"canceled"`
	WriteFailures int     `json:"write_failures"`
	Duplicates    int     `json:"repeats"`
	Truncated     int     `json:"truncated"`
	Peak          int     `json:"peak_concurrency"`
	P50           float64 `json:"p50_ms"`
	P95           float64 `json:"p95_ms"`
	P99           float64 `json:"p99_ms"`
	times         []int64
}
type Report struct {
	Since     time.Time        `json:"since"`
	Counts    map[string]int   `json:"observations"`
	Tools     []*Series        `json:"tools"`
	Anomalies []map[string]any `json:"recent_anomalies"`
}

// Read-only access never starts a second writer, pruning loop or migration.
func Performance(ctx context.Context, path string, since time.Time, client string) (Report, error) {
	out := Report{Since: since, Counts: map[string]int{}, Tools: []*Series{}, Anomalies: []map[string]any{}}
	name, e := filepath.Abs(path)
	if e != nil {
		return out, e
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(name), RawQuery: "mode=ro&_pragma=busy_timeout(2000)"}
	if filepath.VolumeName(name) != "" {
		u.Path = "/" + u.Path
	}
	db, e := sql.Open("sqlite", u.String())
	if e != nil {
		return out, e
	}
	defer db.Close()
	rows, e := db.QueryContext(ctx, "SELECT at_ms,kind,trace_id,detail FROM runtime_observations WHERE at_ms>=? ORDER BY at_ms DESC", since.UnixMilli())
	if e != nil {
		return out, e
	}
	defer rows.Close()
	groups := map[[2]string]*Series{}
	for rows.Next() {
		var at int64
		var kind, id, body string
		if e = rows.Scan(&at, &kind, &id, &body); e != nil {
			return out, e
		}
		out.Counts[kind]++
		var v struct {
			RepeatTrace          string `json:"repeat_trace"`
			Client, Tool, Status string
			HTTP                 int    `json:"http_status"`
			Total                int64  `json:"total_us"`
			Dispatch             int64  `json:"dispatch_us"`
			Canceled             *int64 `json:"canceled_us"`
			Write                string `json:"write_error"`
			Repeat               string `json:"duplicate_of"`
			Truncated            bool
			Concurrency          int
		}
		if kind == "network" && len(out.Anomalies) < 30 {
			out.Anomalies = append(out.Anomalies, map[string]any{"at_ms": at, "network": json.RawMessage(body)})
		}
		if kind != "http" && kind != "tool" {
			continue
		}
		if e = json.Unmarshal([]byte(body), &v); e != nil {
			return out, fmt.Errorf("observation %s: %w", id, e)
		}
		if client != "" && v.Client != client || v.Tool == "" {
			continue
		}
		key := [2]string{v.Client, v.Tool}
		s := groups[key]
		if s == nil {
			s = &Series{Client: v.Client, Tool: v.Tool}
			groups[key] = s
			out.Tools = append(out.Tools, s)
		}
		s.Calls++
		s.Peak = max(s.Peak, v.Concurrency)
		s.times = append(s.times, max(v.Total, v.Dispatch))
		if v.Status == "error" || v.HTTP >= 400 {
			s.Errors++
		}
		if v.Canceled != nil {
			s.Canceled++
		}
		if v.Write != "" {
			s.WriteFailures++
		}
		if v.Repeat != "" || v.RepeatTrace != "" {
			s.Duplicates++
		}
		if v.Truncated {
			s.Truncated++
		}
		if len(out.Anomalies) < 30 && (v.Canceled != nil || v.Write != "" || v.Total > 20000000 || v.Repeat != "") {
			out.Anomalies = append(out.Anomalies, map[string]any{"at_ms": at, "trace_id": id, "tool": v.Tool, "total_us": v.Total, "canceled_us": v.Canceled, "write_error": v.Write, "duplicate_of": v.Repeat})
		}
	}
	for _, s := range out.Tools {
		sort.Slice(s.times, func(i, j int) bool { return s.times[i] < s.times[j] })
		p := func(n int) float64 { return float64(s.times[(s.Calls*n-1)/100]) / 1000 }
		s.P50 = p(50)
		s.P95 = p(95)
		s.P99 = p(99)
	}
	sort.Slice(out.Tools, func(i, j int) bool { return out.Tools[i].Calls > out.Tools[j].Calls })
	return out, rows.Err()
}
