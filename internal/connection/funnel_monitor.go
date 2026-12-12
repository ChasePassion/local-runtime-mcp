package connection

import (
	"bufio"
	"context"
	"os/exec"
	"strings"
	"time"

	"github.com/hicancan/local-runtime-mcp/internal/audit"
)

// logtap has no MCP request IDs. Keep only the timestamp and error class,
// never persist daemon log text or assume that a proxy fault is an MCP failure.
func watchFunnel(ctx context.Context, store *audit.Store, addr string) {
	if store == nil {
		return
	}
	path, err := exec.LookPath("tailscale")
	if err != nil {
		return
	}
	for ctx.Err() == nil {
		probe, cancel := context.WithTimeout(ctx, 4*time.Second)
		out, e := exec.CommandContext(probe, path, "funnel", "status").Output()
		cancel()
		if e == nil && strings.Contains(string(out), addr) && strings.Contains(strings.ToLower(string(out)), "funnel on") {
			cmd := exec.CommandContext(ctx, path, "debug", "daemon-logs", "--time")
			stream, e := cmd.StdoutPipe()
			if e != nil {
				return
			}
			if cmd.Start() != nil {
				return
			}
			scanner := bufio.NewScanner(stream)
			for scanner.Scan() {
				line := strings.ToLower(scanner.Text())
				if !strings.Contains(line, "proxy error") && !strings.Contains(line, "funnel error") {
					continue
				}
				class := "other"
				for _, v := range []string{"context canceled", "deadline exceeded", "connection reset", "broken pipe", "timeout", "refused"} {
					if strings.Contains(line, v) {
						class = v
						break
					}
				}
				store.Observe("network", "", map[string]string{"source": "tailscale", "class": class})
			}
			stream.Close()
			_ = cmd.Wait()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
	}
}
