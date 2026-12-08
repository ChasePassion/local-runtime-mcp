<div align="center">

# Local Runtime MCP — Coding Agent Edition (`lrmcp`)

**Turn any general-purpose Chat client (Gemini / ChatGPT / Claude) into a full-featured local Coding Agent through a single-binary Go MCP daemon, while preserving upstream's native browser-root CDP and Windows UIA capabilities.**

> **Attribution & Fork Notice**: This repository is **not** a from-scratch original project. It is a Coding Agent-focused public fork of **[hicancan/local-runtime-mcp](https://github.com/hicancan/local-runtime-mcp)** (GNU AGPL v3.0 only), maintained by [ChasePassion](https://github.com/ChasePassion). Its Coding Agent harness design, tool contracts, and prompt conventions are adapted from **[zai-org/ZCode](https://github.com/zai-org/ZCode)** (Apache License 2.0). Upstream remains the reference implementation for the core runtime, browser CDP, and desktop automation engines.

[![Repository](https://img.shields.io/badge/repo-ChasePassion%2Flocal--runtime--mcp-blue?style=flat-square)](https://github.com/ChasePassion/local-runtime-mcp)
[![Upstream](https://img.shields.io/badge/upstream-hicancan%2Flocal--runtime--mcp-555?style=flat-square)](https://github.com/hicancan/local-runtime-mcp)
[![License](https://img.shields.io/badge/license-AGPL--3.0--only-blue?style=flat-square)](LICENSE)
[![Go](https://img.shields.io/badge/Go-1.27-00ADD8?style=flat-square&logo=go&logoColor=white)](go.mod)
[![Platform](https://img.shields.io/badge/platform-Windows%20%7C%20Linux-555?style=flat-square)](#build-and-test)

**English** · [简体中文](README.zh-CN.md)

[Why This Fork](#why-this-fork) · [Key Changes](#key-changes-over-upstream) · [Tool Catalog](#tool-catalog) · [Quick Start](#quick-start) · [Build & Test](#build-and-test) · [License & Security](#security-privacy-and-license) · [References](#references-and-acknowledgments)

</div>

---

## Why This Fork

Frontier models excel inside dedicated coding agents (such as ZCode or Claude Code), yet often underperform when connected to a local machine through generic script-style MCP servers due to **Harness mismatch**:

- Forcing the model to wrap every file read or small edit in JavaScript strings introduces double-escaping bugs and high cognitive overhead;
- Wrapping source code inside `json.Marshal` payloads (with Go's default HTML escaping `\u003c`/`\u003e` and noisy telemetry fields) degrades code comprehension and wastes context tokens;
- Missing server-side `readFileState`, tolerant edit matching, Windows CRLF/GBK round-trip fidelity, `.gitignore`-aware search, persistent `cwd`, and output budgeting causes frequent retry loops.

This fork keeps upstream `lrmcp`'s **single-binary daemon, shared browser-root CDP, Rust Windows UIA, SQLite audit Studio, and hot-plug tunnels**, and rebuilds the model-facing MCP harness into a first-class Coding Agent layer.

---

## Key Changes Over Upstream

1. **ZCode-Style First-Class Coding Tools**
   - Exposes `Read`, `Write`, `Edit`, `ApplyPatch`, `Bash`, `TaskOutput`, `TaskStop`, `Glob`, `Grep`, and `Skill` with ZCode-aligned descriptions, MCP `ServerOptions.Instructions`, and clean plain-text outputs (native `ImageContent` for images).
2. **Reliable File Read/Edit/Patch Loop (`internal/filesystem/`)**
   - **Encoding & line-ending fidelity**: Automatically detects UTF-8, UTF-8-BOM, UTF-16LE, and GB18030; presents LF logical text to the model and writes back atomically in the original encoding and LF/CRLF style.
   - **Server-side `readFileState` guard**: Replaces manual 64-char SHA-256 copy-paste with automatic read-before-edit and stale-file checks, plus unchanged-range `Read` deduplication.
   - **8-stage conservative edit matcher**: Falls back in order (`exact` → `quote_normalized` → `line_number_prefix_stripped` → `escape_normalized` → `unicode_escape_normalized` → `line_trimmed` → `indentation_flexible` → `block_anchor`) while strictly rejecting ambiguous matches.
   - **Transactional `ApplyPatch`**: Supports `*** Begin Patch` / `Add File` / `Update File` / `Move to` / `Delete File` with full pre-verification before writing any file.
3. **Windows- and Cloud-Gateway-Friendly Shell (`internal/mcpserver/coding_shell.go`)**
   - Runs PowerShell 7 (`pwsh.exe`) on Windows with UTF-8 output, `NO_COLOR=1`, and `$PSStyle.OutputRendering = 'PlainText'` (eliminating ANSI escape noise), while clearly documenting PowerShell syntax in the tool description.
   - Tracks persistent `cwd` across foreground calls and returns short commands synchronously without extra polling latency.
   - **15s auto-backgrounding on remote wires**: On `http` / `openai` / `cloudflare` wires, foreground `Bash` defaults to `15000ms` (keeping `120000ms` on `local`) and automatically moves longer commands to the background with a `task_id` and output log path—preventing 20s cloud MCP gateway timeouts.
4. **Output Budgeting & Context Protection (`internal/mcpserver/result_budget.go`)**
   - Successful outputs over `30KB` spill to `~/.lrmcp/artifacts/` and return a compact `<persisted-output>` 2KB preview plus file path.
   - Failed command outputs preserve the first 5,000 + last 5,000 characters inline and retain the full log path (`Full output saved to: <path>`) when truncated.
   - Caps single `Read` responses at `100KB`, appends truncation/total counts on `Glob`/`Grep`, and spills truncated `run` outputs (> 256KB) to disk with `output_path`.
5. **Local Skills & ZCode Upstream MCP Bridge**
   - **`Skill` tool**: Scans `~/.agents/skills`, lists available skills inline in the tool description, loads `SKILL.md` on demand, and expands `${CLAUDE_SKILL_DIR}` / `${ZCODE_SKILL_DIR}`.
   - **ZCode MCP passthrough**: Reads enabled `mcp.servers` from `~/.zcode/cli/config.json` (`stdio` / `http` / `sse`) asynchronously at daemon startup and exposes them directly as `mcp__<server>__<tool>`.
6. **Slimmed `run` Escape Hatch**
   - Preserves upstream's Goja JS VM, browser-root CDP, and Windows UIA under `run`/`wait`/`session`, while removing `fs.*`/`proc.*` prompts from `run`'s description, disabling HTML escaping in JSON serialization, and keeping verbose `sub_ops` in SQLite `/ui` audit rather than model context.

---

## Tool Catalog

| Category | Tools | Purpose |
| --- | --- | --- |
| **Files & Editing** | `Read`, `Write`, `Edit`, `ApplyPatch` | `cat -n` reads, native images, 8-stage matcher, multi-file transactional patches |
| **Shell & Tasks** | `Bash`, `TaskOutput`, `TaskStop` | Persistent `cwd`, UTF-8 plain-text `pwsh`, 15s remote auto-backgrounding |
| **Search** | `Glob`, `Grep` | `fd` / `rg`-backed `.gitignore`-aware search with Go fallback |
| **Skills & Ecosystem** | `Skill`, `mcp__<server>__<tool>` | Reuse `~/.agents/skills` and `~/.zcode/cli/config.json` MCP servers |
| **Browser / Desktop / JS** | `run`, `wait`, `session` | Upstream browser-root CDP, Windows UIA, stateful JS orchestration, tab cleanup |

See [docs/coding-agent-harness-design.md](docs/coding-agent-harness-design.md) for the full architecture specification.

---

## Quick Start

### 1. Initialize Daemon & Optional Browser Extension

```powershell
# 1. Initialize local plane (127.0.0.1:9317)
./lrmcp.exe setup local

# 2. (Optional) Initialize slim browser extension (127.0.0.1:9315)
./lrmcp.exe setup browser
```

### 2. Connect Local or Cloud MCP Clients

**Local stdio client (IDE / CLI)**:

```json
{
  "mcpServers": {
    "lrmcp": {
      "command": "E:\\code\\local-runtime-mcp-runtime\\lrmcp.exe",
      "args": ["serve", "--transport", "stdio", "--agent", "my-client"]
    }
  }
}
```

**Cloud Chat client (Gemini / ChatGPT via tunnel)**:

```powershell
Start-Process ./lrmcp.exe -ArgumentList "daemon" -WindowStyle Hidden
./lrmcp.exe tunnel up cloudflare
./lrmcp.exe status
```

See [docs/connections.md](docs/connections.md) for full connection and environment variable details.

### 3. Local Activity Studio & Audit

```powershell
./lrmcp.exe ui
./lrmcp.exe audit list --limit 10
./lrmcp.exe audit tail
```

---

## Build and Test

Requires Go 1.27+ (Node.js 24 and Rust 1.96 if rebuilding the browser extension or Windows UIA worker):

```powershell
go test -count=1 ./internal/filesystem/... ./internal/mcpserver/... ./internal/jsrt/...
go build -trimpath -ldflags="-s -w" -o lrmcp.exe ./cmd/lrmcp
```

For a fresh clone needing native Windows UIA or browser extension artifacts:

```powershell
Push-Location browser-extension; npm ci; npm run build; Pop-Location
./scripts/build-native.ps1
```

---

## Security, Privacy, and License

- Authenticated clients execute with the privileges of the OS account running `lrmcp`. Local (`127.0.0.1:9317`) and extension (`127.0.0.1:9315`) listeners strictly reject non-loopback hosts.
- Remote wires enforce `grants.remote` policies (including `--read-only`, which blocks file writes, shell execution, and upstream MCP calls server-side).
- **Zero telemetry** — everything stays on your machine unless you explicitly plug in a tunnel. See [SECURITY.md](SECURITY.md), [PRIVACY.md](PRIVACY.md), and [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
- Licensed under **[GNU Affero General Public License v3.0 only (AGPL-3.0-only)](LICENSE)**, inherited from upstream. Derivative works and network-accessible modified deployments must remain under AGPL-3.0 with original copyright notices, license text, and modification notices intact.

---

## References and Acknowledgments

This fork builds directly on the following open-source projects:

1. **[hicancan/local-runtime-mcp](https://github.com/hicancan/local-runtime-mcp)** (`AGPL-3.0-only`)  
   Upstream runtime foundation providing the single-binary Go daemon, Goja JS VM, native browser-root CDP engine, Rust Windows UIA worker, SQLite WAL/FTS5 audit Studio, and hot-pluggable remote tunnels.
2. **[zai-org/ZCode](https://github.com/zai-org/ZCode)** (`Apache-2.0`)  
   Primary reference for the Coding Agent harness design, including its `apps/zcode-cli` system prompt contract, first-class coding tool interfaces (`Read`/`Write`/`Edit`/`ApplyPatch`/`Bash`/`Glob`/`Grep`/`Skill`), 8-stage conservative edit matching, persistent `cwd` capture, encoding/line-ending fidelity, 30KB artifact persistence, failure head/tail truncation, and `mcp__<server>__<tool>` passthrough conventions.
3. **This Fork**: [ChasePassion/local-runtime-mcp](https://github.com/ChasePassion/local-runtime-mcp) (`AGPL-3.0-only`)
