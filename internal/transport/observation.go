package transport

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/felixge/httpsnoop"
	"github.com/hicancan/local-runtime-mcp/internal/audit"
)

func acceptsEvents(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "text/event-stream")
}
func inspectRPC(ctx context.Context, b []byte) bool {
	var call struct {
		ID     json.RawMessage
		Method string
		Params struct {
			Name, ProtocolVersion string
			ClientInfo            struct{ Name, Version string }
			Capabilities          map[string]json.RawMessage
			Meta                  struct {
				Token any `json:"progressToken"`
			} `json:"_meta"`
		}
	}
	if json.Unmarshal(b, &call) != nil {
		return false
	}
	audit.Field(ctx, "request_bytes", len(b))
	audit.Field(ctx, "method", call.Method)
	if len(call.ID) < 129 {
		audit.Field(ctx, "rpc_id", string(call.ID))
	}
	p := call.Params
	if call.Method == "initialize" {
		audit.Field(ctx, "protocol", p.ProtocolVersion)
		audit.Field(ctx, "client_info", p.ClientInfo)
		var keys []string
		for k := range p.Capabilities {
			keys = append(keys, k)
		}
		audit.Field(ctx, "capabilities", keys)
	}
	audit.Field(ctx, "tool", p.Name)
	audit.Field(ctx, "progress_token", p.Meta.Token != nil)
	return p.Meta.Token != nil
}
func observeHTTP(store *audit.Store, next http.Handler) http.Handler {
	if store == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ctx := audit.WithTrace(r.Context(), rand.Text())
		audit.Field(ctx, "started_ms", start.UnixMilli())
		audit.Field(ctx, "http_method", r.Method)
		audit.Field(ctx, "has_session", audit.HeaderSessionID(r.Header) != "")
		audit.Field(ctx, "accept_sse", acceptsEvents(r))
		audit.Field(ctx, "protocol_header", r.Header.Get("Mcp-Protocol-Version"))
		done := make(chan struct{})
		stop := context.AfterFunc(ctx, func() {
			audit.Field(ctx, "canceled_us", time.Since(start).Microseconds())
			audit.Field(ctx, "cancel_cause", ctx.Err().Error())
			close(done)
		})
		var first sync.Once
		mark := func() { first.Do(func() { audit.Field(ctx, "first_write_us", time.Since(start).Microseconds()) }) }
		wrapped := httpsnoop.Wrap(w, httpsnoop.Hooks{
			Write: func(next httpsnoop.WriteFunc) httpsnoop.WriteFunc {
				return func(p []byte) (int, error) {
					mark()
					n, e := next(p)
					if e != nil {
						audit.Field(ctx, "write_error", fmt.Sprintf("%T: %v", e, e))
					}
					return n, e
				}
			},
			Flush: func(next httpsnoop.FlushFunc) httpsnoop.FlushFunc { return func() { mark(); next() } },
		})
		metrics := httpsnoop.CaptureMetrics(next, wrapped, r.WithContext(ctx))
		if !stop() {
			<-done
		}
		audit.Field(ctx, "handler_us", metrics.Duration.Microseconds())
		audit.Field(ctx, "http_status", metrics.Code)
		audit.Field(ctx, "response_bytes", metrics.Written)
		audit.Field(ctx, "content_type", w.Header().Get("Content-Type"))
		audit.Field(ctx, "total_us", time.Since(start).Microseconds())
		store.FinishTrace(ctx, "http")
	})
}
