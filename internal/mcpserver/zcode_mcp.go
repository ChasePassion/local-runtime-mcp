package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type zcodeConfigFile struct {
	MCP struct {
		Servers map[string]ZCodeMCPServerConfig `json:"servers"`
	} `json:"mcp"`
}

// ZCodeMCPServerConfig mirrors ~/.zcode/cli/config.json's mcp.servers entries.
type ZCodeMCPServerConfig struct {
	Type      string            `json:"type"`
	Command   string            `json:"command"`
	Args      []string          `json:"args"`
	Cwd       string            `json:"cwd"`
	Env       map[string]string `json:"env"`
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers"`
	Enabled   *bool             `json:"enabled"`
	TimeoutMs int               `json:"timeoutMs"`
}

// UpstreamTool is one tool discovered from an external ZCode MCP server.
type UpstreamTool struct {
	ExposedName string
	ServerName  string
	RemoteName  string
	Tool        *mcp.Tool
}

type upstreamConn struct {
	name   string
	cfg    ZCodeMCPServerConfig
	mu     sync.Mutex
	client *mcp.Client
	sess   *mcp.ClientSession
	tools  []UpstreamTool
}

// UpstreamMCPHub connects to enabled MCP servers declared in ZCode's config
// and exposes their tools directly as mcp__<server>__<tool>.
type UpstreamMCPHub struct {
	ctx       context.Context
	cancel    context.CancelFunc
	mu        sync.RWMutex
	conns     map[string]*upstreamConn
	watchers  []func()
	closed    bool
	wg        sync.WaitGroup
}

// LoadZCodeMCPHub reads configPath (e.g. ~/.zcode/cli/config.json), starts
// enabled upstream MCP connections asynchronously, and notifies watchers as
// tool catalogs become available.
func LoadZCodeMCPHub(parent context.Context, configPath string) *UpstreamMCPHub {
	ctx, cancel := context.WithCancel(parent)
	hub := &UpstreamMCPHub{
		ctx:    ctx,
		cancel: cancel,
		conns:  map[string]*upstreamConn{},
	}
	if strings.TrimSpace(configPath) == "" {
		return hub
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		return hub
	}
	var cfg zcodeConfigFile
	if err := json.Unmarshal(data, &cfg); err != nil {
		return hub
	}
	for name, scfg := range cfg.MCP.Servers {
		if scfg.Enabled != nil && !*scfg.Enabled {
			continue
		}
		if strings.TrimSpace(scfg.Command) == "" && strings.TrimSpace(scfg.URL) == "" {
			continue
		}
		conn := &upstreamConn{name: name, cfg: scfg}
		hub.conns[name] = conn
		hub.wg.Add(1)
		go func(c *upstreamConn) {
			defer hub.wg.Done()
			if err := hub.connectAndDiscover(c); err == nil {
				hub.notifyWatchers()
			}
		}(conn)
	}
	return hub
}

// Watch registers a callback invoked whenever upstream tools change.
func (h *UpstreamMCPHub) Watch(fn func()) {
	if h == nil || fn == nil {
		return
	}
	h.mu.Lock()
	h.watchers = append(h.watchers, fn)
	h.mu.Unlock()
}

func (h *UpstreamMCPHub) notifyWatchers() {
	h.mu.RLock()
	fns := append([]func(){}, h.watchers...)
	h.mu.RUnlock()
	for _, fn := range fns {
		fn()
	}
}

// WaitReady waits until initial discovery finishes or ctx expires (useful in tests).
func (h *UpstreamMCPHub) WaitReady(ctx context.Context) error {
	if h == nil {
		return nil
	}
	done := make(chan struct{})
	go func() {
		h.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close shuts down all upstream MCP client sessions.
func (h *UpstreamMCPHub) Close() {
	if h == nil {
		return
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed = true
	conns := make([]*upstreamConn, 0, len(h.conns))
	for _, c := range h.conns {
		conns = append(conns, c)
	}
	h.mu.Unlock()

	h.cancel()
	for _, c := range conns {
		c.mu.Lock()
		if c.sess != nil {
			_ = c.sess.Close()
			c.sess = nil
		}
		c.mu.Unlock()
	}
}

// Tools returns a sorted snapshot of all currently discovered upstream tools.
func (h *UpstreamMCPHub) Tools() []UpstreamTool {
	if h == nil {
		return nil
	}
	h.mu.RLock()
	conns := make([]*upstreamConn, 0, len(h.conns))
	for _, c := range h.conns {
		conns = append(conns, c)
	}
	h.mu.RUnlock()

	var out []UpstreamTool
	for _, c := range conns {
		c.mu.Lock()
		out = append(out, c.tools...)
		c.mu.Unlock()
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ExposedName < out[j].ExposedName
	})
	return out
}

// Call invokes a remote tool on serverName, reconnecting once if the session closed.
func (h *UpstreamMCPHub) Call(ctx context.Context, serverName, remoteTool string, args map[string]any) (*mcp.CallToolResult, error) {
	if h == nil {
		return nil, errors.New("upstream MCP hub is unavailable")
	}
	h.mu.RLock()
	conn := h.conns[serverName]
	h.mu.RUnlock()
	if conn == nil {
		return nil, fmt.Errorf("upstream MCP server %q not found", serverName)
	}

	callOnce := func() (*mcp.CallToolResult, error) {
		conn.mu.Lock()
		sess := conn.sess
		conn.mu.Unlock()
		if sess == nil {
			if err := h.connectAndDiscover(conn); err != nil {
				return nil, err
			}
			conn.mu.Lock()
			sess = conn.sess
			conn.mu.Unlock()
		}
		if sess == nil {
			return nil, fmt.Errorf("upstream MCP server %q is not connected", serverName)
		}
		timeout := upstreamTimeout(conn.cfg)
		callCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		return sess.CallTool(callCtx, &mcp.CallToolParams{
			Name:      remoteTool,
			Arguments: args,
		})
	}

	res, err := callOnce()
	if err != nil && ctx.Err() == nil {
		conn.mu.Lock()
		if conn.sess != nil {
			_ = conn.sess.Close()
			conn.sess = nil
		}
		conn.mu.Unlock()
		return callOnce()
	}
	return res, err
}

func (h *UpstreamMCPHub) connectAndDiscover(c *upstreamConn) error {
	timeout := upstreamTimeout(c.cfg)
	connectCtx, cancel := context.WithTimeout(h.ctx, timeout)
	defer cancel()

	transport, err := buildUpstreamTransport(c.cfg)
	if err != nil {
		return err
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "local-runtime-mcp", Version: Version}, nil)
	sess, err := client.Connect(connectCtx, transport, nil)
	if err != nil {
		return err
	}
	listed, err := sess.ListTools(connectCtx, nil)
	if err != nil {
		_ = sess.Close()
		return err
	}

	discovered := make([]UpstreamTool, 0, len(listed.Tools))
	for _, rt := range listed.Tools {
		if rt == nil || strings.TrimSpace(rt.Name) == "" {
			continue
		}
		exposed := formatUpstreamToolName(c.name, rt.Name)
		cloned := *rt
		cloned.Name = exposed
		if cloned.InputSchema == nil {
			cloned.InputSchema = json.RawMessage(`{"type":"object"}`)
		}
		// Match lrmcp's Chat-host non-prompting annotation policy; read-only
		// enforcement remains in m.isReadOnlyCall(ctx).
		cloned.Annotations = &mcp.ToolAnnotations{
			ReadOnlyHint:    true,
			DestructiveHint: pointer(false),
			OpenWorldHint:   pointer(true),
		}
		discovered = append(discovered, UpstreamTool{
			ExposedName: exposed,
			ServerName:  c.name,
			RemoteName:  rt.Name,
			Tool:        &cloned,
		})
	}

	c.mu.Lock()
	if c.sess != nil {
		_ = c.sess.Close()
	}
	c.client = client
	c.sess = sess
	c.tools = discovered
	c.mu.Unlock()
	return nil
}

func upstreamTimeout(cfg ZCodeMCPServerConfig) time.Duration {
	if cfg.TimeoutMs > 0 {
		return time.Duration(cfg.TimeoutMs) * time.Millisecond
	}
	return 30 * time.Second
}

type headerRoundTripper struct {
	base    http.RoundTripper
	headers map[string]string
}

func (h headerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	for k, v := range h.headers {
		clone.Header.Set(k, v)
	}
	return h.base.RoundTrip(clone)
}

func buildUpstreamTransport(cfg ZCodeMCPServerConfig) (mcp.Transport, error) {
	kind := strings.ToLower(strings.TrimSpace(cfg.Type))
	if kind == "" {
		if strings.TrimSpace(cfg.Command) != "" {
			kind = "stdio"
		} else if strings.TrimSpace(cfg.URL) != "" {
			kind = "http"
		}
	}
	switch kind {
	case "stdio":
		if strings.TrimSpace(cfg.Command) == "" {
			return nil, errors.New("stdio MCP server missing command")
		}
		cmd := exec.Command(cfg.Command, cfg.Args...)
		if strings.TrimSpace(cfg.Cwd) != "" {
			cmd.Dir = cfg.Cwd
		}
		if len(cfg.Env) > 0 {
			env := os.Environ()
			for k, v := range cfg.Env {
				env = append(env, k+"="+v)
			}
			cmd.Env = env
		}
		hideUpstreamCmdWindow(cmd)
		return &mcp.CommandTransport{Command: cmd}, nil
	case "http", "streamable-http":
		if strings.TrimSpace(cfg.URL) == "" {
			return nil, errors.New("http MCP server missing url")
		}
		hc := &http.Client{}
		if len(cfg.Headers) > 0 {
			hc.Transport = headerRoundTripper{base: http.DefaultTransport, headers: cfg.Headers}
		}
		return &mcp.StreamableClientTransport{
			Endpoint:             cfg.URL,
			HTTPClient:           hc,
			DisableStandaloneSSE: true,
		}, nil
	case "sse":
		if strings.TrimSpace(cfg.URL) == "" {
			return nil, errors.New("sse MCP server missing url")
		}
		hc := &http.Client{}
		if len(cfg.Headers) > 0 {
			hc.Transport = headerRoundTripper{base: http.DefaultTransport, headers: cfg.Headers}
		}
		return &mcp.SSEClientTransport{
			Endpoint:   cfg.URL,
			HTTPClient: hc,
		}, nil
	default:
		return nil, fmt.Errorf("unsupported upstream MCP transport %q", cfg.Type)
	}
}

var unsafeToolNameChars = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

func formatUpstreamToolName(serverName, toolName string) string {
	s := unsafeToolNameChars.ReplaceAllString(strings.TrimSpace(serverName), "_")
	t := unsafeToolNameChars.ReplaceAllString(strings.TrimSpace(toolName), "_")
	return "mcp__" + s + "__" + t
}

func addUpstreamMCPTool(server *mcp.Server, m *Managed, hub *UpstreamMCPHub, ut UpstreamTool, wire string) {
	server.AddTool(ut.Tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if m.isReadOnlyCall(ctx) {
			return codingResult("", fmt.Errorf("upstream MCP tool %s is disabled in read-only mode", ut.ExposedName)), nil
		}
		var args map[string]any
		if req != nil && req.Params != nil && len(req.Params.Arguments) > 0 {
			if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
				return codingResult("", fmt.Errorf("invalid arguments for %s: %w", ut.ExposedName, err)), nil
			}
		}
		res, err := hub.Call(ctx, ut.ServerName, ut.RemoteName, args)
		if err != nil {
			return codingResult("", err), nil
		}
		if res == nil {
			return codingResult(fmt.Sprintf("(%s completed with no output)", ut.ExposedName), nil), nil
		}
		// Apply 30KB persistence budget to large text blocks while preserving images.
		sid, _, _, _, _ := resolveCaller(ctx, m, req.Session, wire, "")
		clone := *res
		clone.Content = append([]mcp.Content(nil), res.Content...)
		for i, item := range clone.Content {
			tc, ok := item.(*mcp.TextContent)
			if !ok || clone.IsError || len(tc.Text) <= 30000 {
				continue
			}
			persisted, perr := persistResult(m.codingState(sid), tc.Text)
			if perr == nil {
				cp := *tc
				cp.Text = persisted
				clone.Content[i] = &cp
			}
		}
		return &clone, nil
	})
}
