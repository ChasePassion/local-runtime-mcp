package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/hicancan/local-runtime-mcp/internal/audit"
	"github.com/hicancan/local-runtime-mcp/internal/browser"
	"github.com/hicancan/local-runtime-mcp/internal/capability"
	"github.com/hicancan/local-runtime-mcp/internal/computer"
	"github.com/hicancan/local-runtime-mcp/internal/filesystem"
	"github.com/hicancan/local-runtime-mcp/internal/jsrt"
	runtimeprocess "github.com/hicancan/local-runtime-mcp/internal/process"
	"github.com/hicancan/local-runtime-mcp/internal/version"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const Version = version.Version

const instructions = `You are a coding agent working with the user on their local machine via Local Runtime MCP, using your own judgment along the way.

# Harness
- Prefer Read, Edit, Write, ApplyPatch, Glob and Grep over Bash when one fits. Independent read-only tool calls can run in parallel.
- When a task matches a listed skill in Skill, invoke Skill(skill=...) first and follow its instructions.
- Use run for browser CDP debugging, Windows desktop automation, or multi-step scripting that dedicated tools cannot cleanly express. Use wait to continue a running cell.
- Use session(action='start', workspace=...) for a multi-step task, and session(action='done') when finished to reclaim temporary resources.
- For multi-step work, use TodoWrite to keep a short working plan and update it as results arrive. TodoWrite without arguments recalls the plan after context loss. This is a planning aid, not a prerequisite for using any tool.
- Reference code as file_path:line_number. Read an existing file before editing it. After a successful edit, the file state is tracked; re-read if external changes are suspected.
- Use TaskOutput(task_id=..., block=true, timeout=...) to wait for background Bash tasks, or block=false for a progress snapshot. Never use Bash Start-Sleep plus Get-Content loops to poll task logs.

# Required Coding Verification
- Prefer Edit or ApplyPatch for reviewable source changes. For a justified mechanical transformation, Bash scripts are available: inspect the resulting diff and validate affected behavior. Before deleting functions, search their call sites and update live dependencies; a function name alone does not prove it is dead code.
- If an edit reports that the file has been modified since read, Read the current file, reconcile external changes, then retry a precise Edit or ApplyPatch. Never bypass this conflict with a script or whole-file overwrite.
- After code changes, especially function removal or refactoring, run the project's relevant static analysis (linter/typecheck; for Python, pyflakes or an equivalent undefined-name check) AND exercise the affected real entry point or meaningful behavior tests. py_compile or syntax/build checks alone do not establish correctness. Fix failures before claiming completion; if checks cannot run, report the limitation explicitly.
- Before any authorized git commit, inspect git status --short, git diff, and git diff --cached. Stage only intended changes; exclude run logs, generated runtime artifacts and temporary files. Review the staged diff before committing.

# Coding & Action Discipline
Write code that reads like the surrounding code: match its comment density, naming, and idiom.
When you have enough information to act, act. Do not re-derive established facts or re-litigate decisions. Give a recommendation when weighing a choice.
For hard-to-reverse or outward-facing actions, confirm first unless explicitly authorized. Before deleting or overwriting, inspect the target. Report test failures, skipped steps, and verified outcomes faithfully.`

const runToolDescription = `Execute async JavaScript in this session's persistent VM for browser CDP debugging, Windows desktop UIA automation, image emission, and host-transferred files.
IMPORTANT: For local file reading, editing, writing, searching, and shell commands, ALWAYS use the dedicated tools (Read, Edit, Write, ApplyPatch, Glob, Grep, Bash) instead of run.

Top-level let/const/var/function persist across turns; bare final expressions auto-return in cell.value; parallelize with await Promise.allSettled([...]); call help(topic?) anytime for full docs. All SDK options use strict snake_case.

SDK signatures (all async unless noted):
- browser.status() -> { connected, extension_connected, instances: [{ browser_id, label, state, cdp_url, connected, extension_version }] }
- browser.connect(browser_id?); browser.tabs(browser_id? | { browser_id?, include_workers? }?) -> TabHandle[]
- browser.open(url, { browser_id?, active?, control_id?, session_name?, group? }?) -> TabHandle; browser.tab(id) (sync); browser.cleanup()
- browser.cdp(method, params?, browser_id?); browser.traceStart({ browser_id?, tab_id?, reload?, ignore_cache?, categories? }?); browser.traceStop(file_path? | { file_path?, browser_id? }?, browser_id?)
- TabHandle (.id/.title/.url/.browser_id): .goto(url) | .reload() | .back() | .forward() | .close() | .markHandoff() (sync) | .snapshot({ diff?, max_elements?, max_text? }?) | .screenshot({ full_page?, clip_x?, clip_y?, clip_width?, clip_height? }?) | .eval(jsOrFn, ...args) | .cdp(method, params?) | .getByRole(role, nameOrOpts?)/.getByText/.getByLabel/.getByPlaceholder/.locator(css) -> .click()/.fill(t)/.type(t)/.press(k)/.select(o)/.check(b)/.uploadFiles(paths)/.waitFor({ timeout_ms? })/.nth(i) | .network({ resource_types?, url_contains?, include_preserved?, failed_only?, limit? }?) | .networkBody(req_id) | .console({ levels?, limit? }?) | .emulate({ width?, height?, mobile?, cpu_throttling_rate?, network_preset?, color_scheme?, ... }) | .css(selectorOrLoc) | .heapSnapshot(path?) | .logpoint(url, line1Based, expr, col0Based?) | .screencastStart(opts?) | .screencastStop()
- desktop.targets({ pid?, title?, process? }?) -> { displays, windows: [{ target_id, pid, process, title, bounds, state, active }] }; desktop.state({ target_id?, display_id?, control_id?, image?, elements?: "all"|"interactive"|"none", max_elements?, offset?, max_width?, max_height? }?); desktop.wait({ target_id, name?, role?, automation_id?, until?: "present"|"absent", timeout_ms?, image? }); desktop.action({ kind, control_id?, target_id?, state_id?, ref_id?, ... }); desktop.control("status"|"acquire"|"release", { control_id?, label? }?)
- img.read(path, { max_bytes?, max_pixels?, max_width?, max_height?, crop_x?, crop_y?, crop_width?, crop_height? }?); emitImage(imgOrShotOrPath, label?) (sync)
- inputFiles / inputFile: host-uploaded or generated files passed via run's optional files parameter are automatically downloaded locally and bound as inputFiles ([{ file_id, name, path, mime_type, size, sha256 }]) and inputFile (inputFiles[0] || null)
- caps.list() -> Capability[]; caps.call(name, args?, browser_id?, tab_id?); help(topic?) (sync); print(...); sleep(ms)`

// ToolFilter reports whether a tool with the given name and side-effect hints
// should be visible and callable on this MCP server.
type ToolFilter func(name string, readOnly, destructive bool) bool

// Dependencies are owned by the Runtime Host, never by a client connection.
type Dependencies struct {
	Runtime          *jsrt.Engine
	Process          *runtimeprocess.Manager
	Filesystem       *filesystem.Service
	Browser          *browser.Bridge
	Computer         computer.Controller
	Capabilities     *capability.Registry
	Audit            *audit.Store
	InboundDir       string
	RemoteMaxBlockMS int
	SkillsDir        string
	UpstreamMCP      *UpstreamMCPHub
	Wire             string
	LocalApps        bool
	ReadOnly         bool
	Filter           ToolFilter
}

// Managed wraps an MCP server whose active tool catalog can be dynamically
// resynchronized when owner grants or approved webpage capabilities change.
type Managed struct {
	remoteMaxBlockMS int
	Server           *mcp.Server

	mu          sync.Mutex
	wire        string
	readOnly    bool
	filter      ToolFilter
	registered  map[string]string
	static      []toolSpec
	registry    *capability.Registry
	upstreamMCP *UpstreamMCPHub
	runtime     *jsrt.Engine
	inbound     *inboundStore
	ownsRuntime bool
	process     *runtimeprocess.Manager
	ownsProcess bool

	taskMu         sync.RWMutex
	activeTasks    map[string]string
	taskOrder      []string
	codingMu       sync.Mutex
	codingSessions map[string]*codingSession
	checkpoints    *audit.Store
	checkpointErr  error
}

type toolSpec struct {
	name        string
	readOnly    bool
	destructive bool
	register    func(*mcp.Server)
}

func New(deps Dependencies) *mcp.Server {
	return NewManaged(deps).Server
}

func NewManaged(deps Dependencies) *Managed {
	if deps.Filesystem == nil {
		deps.Filesystem = filesystem.New()
	}
	ownsProcess := deps.Process == nil
	if ownsProcess {
		deps.Process = runtimeprocess.NewManager(context.Background())
	}
	server := mcp.NewServer(
		&mcp.Implementation{Name: "local-runtime-mcp", Version: Version},
		&mcp.ServerOptions{Instructions: instructions + coreSkills(deps.SkillsDir), Capabilities: &mcp.ServerCapabilities{}},
	)

	engine := deps.Runtime
	ownsRuntime := false
	if engine == nil {
		ownsRuntime = true
		engine = jsrt.NewEngine(context.Background(), jsrt.Dependencies{
			Process:      deps.Process,
			Filesystem:   deps.Filesystem,
			Browser:      deps.Browser,
			Computer:     deps.Computer,
			Capabilities: deps.Capabilities,
			LocalApps:    deps.LocalApps,
		})
	}

	managed := &Managed{remoteMaxBlockMS: deps.RemoteMaxBlockMS,
		Server:         server,
		wire:           deps.Wire,
		readOnly:       deps.ReadOnly,
		filter:         deps.Filter,
		registered:     map[string]string{},
		registry:       deps.Capabilities,
		upstreamMCP:    deps.UpstreamMCP,
		runtime:        engine,
		inbound:        newInboundStore(deps.InboundDir),
		ownsRuntime:    ownsRuntime,
		process:        deps.Process,
		ownsProcess:    ownsProcess,
		activeTasks:    map[string]string{},
		codingSessions: map[string]*codingSession{},
		checkpoints:    deps.Audit,
	}
	managed.restoreActiveTasks()

	static := []toolSpec{
		runToolSpec(managed, deps.Wire),
		waitToolSpec(managed, deps.Wire),
		sessionToolSpec(managed, deps.Audit, deps.Wire),
	}
	static = append(static, codingToolSpecs(managed, deps.Filesystem, deps.Wire)...)
	static = append(static, patchToolSpec(managed, deps.Filesystem, deps.Wire))
	static = append(static, searchToolSpecs(managed, deps.Wire)...)
	static = append(static, shellToolSpecs(managed, deps.Wire)...)
	static = append(static, todoToolSpec(managed, deps.Wire))
	if strings.TrimSpace(deps.SkillsDir) != "" {
		static = append(static, skillToolSpec(deps.SkillsDir))
	}
	if deps.Capabilities.Proposes() {
		static = append(static, proposeToolSpec(deps.Capabilities))
	}
	if deps.LocalApps {
		registerLocalAppTools(server, deps.Capabilities)
	}
	managed.static = static

	managed.installMiddleware(deps.Audit, deps.Wire)
	managed.Sync()
	if deps.Capabilities != nil {
		deps.Capabilities.Watch(managed.Sync)
	}
	if deps.UpstreamMCP != nil {
		deps.UpstreamMCP.Watch(managed.Sync)
	}
	return managed
}

// SetFilter replaces the active tool filter and immediately reconciles the
// server's published tool catalog, pushing tools/list_changed to connected clients.
func (m *Managed) SetFilter(filter ToolFilter, readOnly bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.filter = filter
	m.readOnly = readOnly
	m.syncLocked()
}

// Sync reconciles registered tools against the current filter and capability catalog.
func (m *Managed) Sync() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.syncLocked()
}

func (m *Managed) syncLocked() {
	allow := func(name string, readOnly, destructive bool) bool {
		return m.filter == nil || m.filter(name, readOnly, destructive)
	}
	current := map[string]bool{}
	for _, spec := range m.static {
		if !allow(spec.name, spec.readOnly, spec.destructive) {
			continue
		}
		current[spec.name] = true
		if m.registered[spec.name] == "static" {
			continue
		}
		m.registered[spec.name] = "static"
		spec.register(m.Server)
	}
	if m.registry != nil {
		for _, definition := range m.registry.List() {
			if !allow(definition.Name, definition.Annotations.ReadOnlyHint, definition.Annotations.DestructiveHint) {
				continue
			}
			current[definition.Name] = true
			fingerprint, _ := json.Marshal(definition)
			if m.registered[definition.Name] == string(fingerprint) {
				continue
			}
			m.registered[definition.Name] = string(fingerprint)
			addCapabilityTool(m.Server, m.registry, definition)
		}
	}
	if m.upstreamMCP != nil {
		for _, ut := range m.upstreamMCP.Tools() {
			if !allow(ut.ExposedName, false, false) {
				continue
			}
			current[ut.ExposedName] = true
			fingerprint, _ := json.Marshal(ut.Tool)
			if m.registered[ut.ExposedName] == string(fingerprint) {
				continue
			}
			m.registered[ut.ExposedName] = string(fingerprint)
			addUpstreamMCPTool(m.Server, m, m.upstreamMCP, ut, m.wire)
		}
	}
	var gone []string
	for name := range m.registered {
		if !current[name] {
			gone = append(gone, name)
			delete(m.registered, name)
		}
	}
	if len(gone) > 0 {
		m.Server.RemoveTools(gone...)
	}
}

func (m *Managed) isReadOnlyCall(ctx context.Context) bool {
	m.mu.Lock()
	ro := m.readOnly
	m.mu.Unlock()
	if ro {
		return true
	}
	return audit.CallMetaFromContext(ctx).ReadOnly
}

type runInput struct {
	MaxTokens      int              `json:"max_output_tokens,omitempty" jsonschema:"optional ZCode estimated token budget for output text"`
	Title          string           `json:"title" jsonschema:"required concise 4-16 word description of what this step is doing (shown live in lrmcp ui)"`
	DoneTitle      string           `json:"done_title,omitempty" jsonschema:"optional completed past-tense summary replacing title once finished"`
	Code           string           `json:"code" jsonschema:"async JavaScript executed in this session's persistent VM with proc, fs, browser, desktop, img, caps, emitImage, inputFiles, inputFile, print, sleep"`
	Files          []InboundFileRef `json:"files,omitempty" jsonschema:"optional chat-host files (user-uploaded or generated images, PDFs, documents) staged locally and exposed in JS as inputFiles and inputFile"`
	SessionID      string           `json:"session_id,omitempty" jsonschema:"optional explicit task session_id returned by session(action='start')"`
	YieldMS        int              `json:"yield_ms,omitempty" jsonschema:"milliseconds to wait before returning a running cell_id (1-60000; default 15000)"`
	MaxOutputBytes int              `json:"max_output_bytes,omitempty" jsonschema:"maximum retained print/console output bytes (default 262144)"`
}

type waitInput struct {
	MaxTokens int    `json:"max_output_tokens,omitempty" jsonschema:"optional ZCode estimated token budget for output text"`
	CellID    string `json:"cell_id" jsonschema:"cell_id returned by a running run call"`
	YieldMS   int    `json:"yield_ms,omitempty" jsonschema:"milliseconds to wait for completion or incremental output (1-60000; default 15000)"`
	Terminate bool   `json:"terminate,omitempty" jsonschema:"when true, immediately cancel the running cell and all its in-flight sub-operations"`
}

func runToolSpec(m *Managed, defaultWire string) toolSpec {
	runTool := inputTool[runInput](
		tool(
			"run",
			"Run stateful runtime script",
			runToolDescription,
			true, false, false, true,
		),
		func(schema *jsonschema.Schema) {
			schema.Required = []string{"title", "code"}
			// Enforce OpenAI Apps SDK's strict _meta["openai/fileParams"] array schema:
			// exact type="array" (never nullable union), all 4 file properties declared,
			// and required=["download_url", "file_id"] only.
			schema.Properties["files"] = &jsonschema.Schema{
				Type:        "array",
				Description: "Optional chat-host files (user-uploaded images, PDFs, documents, or generated artifacts) automatically downloaded locally and bound in JS as inputFiles ([{ file_id, name, path, mime_type, size, sha256 }]) and inputFile (inputFiles[0] || null).",
				Items: &jsonschema.Schema{
					Type: "object",
					Properties: map[string]*jsonschema.Schema{
						"download_url": {Type: "string", Description: "HTTPS download URL provided by the chat host"},
						"file_id":      {Type: "string", Description: "Opaque file identifier provided by the chat host"},
						"mime_type":    {Type: "string", Description: "Optional MIME type of the file"},
						"file_name":    {Type: "string", Description: "Optional original filename"},
					},
					Required: []string{"download_url", "file_id"},
				},
			}
		},
	)
	runTool.Meta = mcp.Meta{
		"openai/fileParams": []string{"files"},
	}
	return toolSpec{
		name:     "run",
		readOnly: true, // read-only remote grants remain allowed and enforce SDK-level read-only inside jsrt
		register: func(s *mcp.Server) {
			mcp.AddTool(s, runTool, func(ctx context.Context, req *mcp.CallToolRequest, in runInput) (*mcp.CallToolResult, any, error) {
				if strings.TrimSpace(in.Title) == "" {
					return nil, nil, errors.New("title is required")
				}
				if strings.TrimSpace(in.Code) == "" {
					return nil, nil, errors.New("code is required")
				}
				readOnly := m.isReadOnlyCall(ctx)
				var stagedFiles []jsrt.InboundFile
				if len(in.Files) > 0 {
					if readOnly {
						return nil, nil, errors.New("read-only grant forbids receiving inbound files")
					}
					var err error
					stagedFiles, err = m.inbound.FetchAll(ctx, in.Files)
					if err != nil {
						return nil, nil, err
					}
				}
				sid, _, _, wire, _ := resolveCaller(ctx, m, req.Session, defaultWire, "")
				if explicit := audit.SanitizeID(in.SessionID); explicit != "" {
					if strings.Contains(explicit, ":") {
						sid = explicit
					} else {
						sid = wire + ":" + explicit
					}
				}
				res, err := m.runtime.Run(ctx, jsrt.RunOptions{
					SessionID:      sid,
					Title:          strings.TrimSpace(in.Title),
					DoneTitle:      strings.TrimSpace(in.DoneTitle),
					Code:           in.Code,
					YieldMS:        in.YieldMS,
					MaxOutputBytes: in.MaxOutputBytes,
					ReadOnly:       readOnly,
					InboundFiles:   stagedFiles,
				})
				if err != nil {
					return nil, nil, err
				}
				return cellResultToMCP(res), nil, nil
			})
		},
	}
}

// Close releases any JS runtime engine owned directly by this Managed server.
func (m *Managed) Close() {
	if m == nil {
		return
	}
	m.codingMu.Lock()
	states := m.codingSessions
	m.codingSessions = make(map[string]*codingSession)
	m.codingMu.Unlock()
	for _, state := range states {
		state.closeTasks()
	}
	if m != nil && m.ownsRuntime && m.runtime != nil {
		m.runtime.Close()
	}
	if m != nil && m.ownsProcess && m.process != nil {
		_ = m.process.Close()
	}
}

func waitToolSpec(m *Managed, defaultWire string) toolSpec {
	waitTool := inputTool[waitInput](
		tool(
			"wait",
			"Wait for or cancel running cell",
			"Await completion, collect incremental output/images, or cancel a running cell_id returned by run.",
			true, false, false, true,
		),
		func(schema *jsonschema.Schema) {
			schema.Required = []string{"cell_id"}
		},
	)
	return toolSpec{
		name:     "wait",
		readOnly: true,
		register: func(s *mcp.Server) {
			mcp.AddTool(s, waitTool, func(ctx context.Context, req *mcp.CallToolRequest, in waitInput) (*mcp.CallToolResult, any, error) {
				sid, _, _, _, _ := resolveCaller(ctx, m, req.Session, defaultWire, "")
				meta := audit.CallMetaFromContext(ctx)
				enforce := meta.Policy != nil || meta.ReadOnly
				defer heartbeat(ctx, req, "")()
				if isRemoteShellWire(defaultWire) && (in.YieldMS > m.blockLimit() || in.YieldMS == 0 && m.blockLimit() < 15000) {
					in.YieldMS = m.blockLimit()
				}
				res, err := m.runtime.Wait(ctx, jsrt.WaitOptions{
					CellID:         strings.TrimSpace(in.CellID),
					YieldMS:        in.YieldMS,
					Terminate:      in.Terminate,
					SessionID:      sid,
					EnforceSession: enforce,
				})
				if err != nil {
					return nil, nil, err
				}
				return cellResultToMCP(res), nil, nil
			})
		},
	}
}

func cellResultToMCP(res jsrt.CellResult) *mcp.CallToolResult {
	var content []mcp.Content
	for _, img := range res.Images {
		if len(img.Data) > 0 && img.MIMEType != "" {
			content = append(content, &mcp.ImageContent{Data: img.Data, MIMEType: img.MIMEType})
		}
	}
	var payload bytes.Buffer
	encoder := json.NewEncoder(&payload)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(res); err != nil {
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("failed to encode cell result: %v", err)}}}
	}
	content = append(content, &mcp.TextContent{Text: strings.TrimSuffix(payload.String(), "\n")})
	return &mcp.CallToolResult{
		IsError: res.Status == "error",
		Content: content,
	}
}

func tool(name, title, description string, readOnly, destructive, idempotent, openWorld bool) *mcp.Tool {
	return &mcp.Tool{
		Name: name, Title: title, Description: description,
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint: readOnly, DestructiveHint: pointer(destructive),
			IdempotentHint: idempotent, OpenWorldHint: pointer(openWorld),
		},
	}
}

func pointer(value bool) *bool { return &value }

func inputTool[Input any](value *mcp.Tool, configure func(*jsonschema.Schema)) *mcp.Tool {
	schema, err := jsonschema.For[Input](nil)
	if err != nil {
		panic(fmt.Sprintf("create input schema for %s: %v", value.Name, err))
	}
	configure(schema)
	value.InputSchema = schema
	return value
}

func enum(values ...string) []any {
	result := make([]any, len(values))
	for index, value := range values {
		result[index] = value
	}
	return result
}
