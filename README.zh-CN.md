<div align="center">

# Local Runtime MCP — Coding Agent Edition (`lrmcp`)

**将通用 Chat 客户端（Gemini / ChatGPT / Claude 等）通过一枚本地 Go 单二进制 MCP 守护进程，直接改造成具备 ZCode 级工程手感的本地 Coding Agent 工作台，同时完整保留上游的浏览器根级 CDP 与 Windows 桌面 UIA 能力。**

> **开源声明与分支说明**：本项目并非从零原创，而是基于 **[hicancan/local-runtime-mcp](https://github.com/hicancan/local-runtime-mcp)**（GNU AGPL v3.0 only）改造的 Coding Agent 分支（由 [ChasePassion](https://github.com/ChasePassion) 维护），Harness 工具契约与系统提示词设计深度参考了 **[zai-org/ZCode](https://github.com/zai-org/ZCode)**（Apache License 2.0）。上游仓库仍为底层运行时与浏览器/桌面引擎的参考实现。

[![Repository](https://img.shields.io/badge/repo-ChasePassion%2Flocal--runtime--mcp-blue?style=flat-square)](https://github.com/ChasePassion/local-runtime-mcp)
[![Upstream](https://img.shields.io/badge/upstream-hicancan%2Flocal--runtime--mcp-555?style=flat-square)](https://github.com/hicancan/local-runtime-mcp)
[![License](https://img.shields.io/badge/license-AGPL--3.0--only-blue?style=flat-square)](LICENSE)
[![Go](https://img.shields.io/badge/Go-1.27-00ADD8?style=flat-square&logo=go&logoColor=white)](go.mod)
[![Platform](https://img.shields.io/badge/platform-Windows%20%7C%20Linux-555?style=flat-square)](#安装与构建)

[English](README.md) · **简体中文**

[为什么要改造](#为什么要改造) · [核心能力与改动清单](#核心能力与改动清单) · [工具一览](#工具一览) · [快速上手](#快速上手) · [构建与测试](#安装与构建) · [开源协议与合规说明](#安全隐私与开源协议) · [引用与致谢](#引用与致谢)

</div>

---

## 为什么要改造

同一个强模型在专业 Coding Agent（如 ZCode、Claude Code）里写代码表现极强，但通过传统通用 MCP 接到 Chat 客户端里却经常显得笨拙，核心原因在 **Harness 错配**：

- 通用脚本型 MCP 要求模型每次读文件、改几行代码都手写 JS/JSON 胶水，带来严重的双重转义错误与认知税；
- `json.Marshal` 套娃输出夹带大量元数据和 `\u003c` HTML 转义，严重干扰模型阅读代码；
- 缺少服务端 `readFileState`、8 级容错匹配、Windows CRLF/GBK 保真写回、`.gitignore` 感知搜索、持久 `cwd` 与大输出落盘预算。

本分支在完整保留上游 `lrmcp` **单文件常驻守护进程、共享浏览器根级 CDP、Rust Windows UIA、SQLite 审计台与热插拔隧道** 的基础上，彻底重构了面向模型的 MCP Harness，使任意支持 MCP 的 Chat 宿主都能直接获得原生 Coding Agent 体验。

---

## 核心能力与改动清单

相较于上游 `hicancan/local-runtime-mcp`，本分支主要新增与重构了以下模块：

1. **ZCode 风格一等 Coding 工具面**
   - 直接暴露 `Read`、`Write`、`Edit`、`ApplyPatch`、`Bash`、`TaskOutput`、`TaskStop`、`Glob`、`Grep` 与 `Skill`，工具 Description 与 MCP `ServerOptions.Instructions` 对齐 ZCode 行为契约，全部返回干净纯文本（图片直出原生 `ImageContent`）。
2. **文件读写改工程闭环（`internal/filesystem/`）**
   - **编码与换行符保真**：自动识别 UTF-8 / UTF-8-BOM / UTF-16LE / GB18030，内部统一 LF 逻辑文本，写回时按原编码与原 LF/CRLF 原子落盘。
   - **服务端 `readFileState` 守卫**：告别手抄 64 位 SHA-256，服务端自动校验先读后改与外部变更（stale guard），对未变化同范围 `Read` 返回去重提示。
   - **8 级保守兜底匹配**：`Edit` 依次尝试 `exact` → `quote_normalized` → `line_number_prefix_stripped` → `escape_normalized` → `unicode_escape_normalized` → `line_trimmed` → `indentation_flexible` → `block_anchor`，严格拒绝歧义匹配。
   - **事务级 `ApplyPatch`**：支持 `*** Begin Patch` / `Add File` / `Update File` / `Move to` / `Delete File`，全部文件与 hunk 预校验通过后再统一落盘。
3. **适配 Windows 与云端网关的 Shell 执行器（`internal/mcpserver/coding_shell.go`）**
   - Windows 下自动使用 PowerShell 7（`pwsh.exe`），强制 UTF-8、注入 `NO_COLOR=1` 与 `$PSStyle.OutputRendering = 'PlainText'` 消除 ANSI 乱码，并在工具描述中明确告知 PowerShell 语法。
   - 跨调用持久 `cwd`，短命令同步直返减少轮询延迟。
   - **远端链路默认 15s 自动转后台**：针对 `http` / `openai` / `cloudflare` 链路，默认前台等待 15s（本地 `local` 保持 120s），超时自动转后台并返回 `task_id` 与日志文件路径，避免撞穿云端 MCP 20s 网关超时。
4. **上下文预算与防撑爆保护（`internal/mcpserver/result_budget.go`）**
   - 成功大输出（> 30KB）自动落盘至 `~/.lrmcp/artifacts/`，返回 `<persisted-output>` 2KB 预览与完整路径。
   - 失败命令输出保留前 5,000 + 后 5,000 字符，发生截断时保留日志文件并附带 `Full output saved to: <path>`。
   - `Read` 单次文本上限 100KB；`Glob` / `Grep` 超限时附带明确截断提示与总命中数；`run` 溢出 256KB 自动落盘并返回 `output_path`。
5. **本地 Skills 与 ZCode MCP 生态直通**
   - **`Skill` 工具**：自动扫描 `~/.agents/skills`，将技能目录（`name + description`）直接呈现在工具描述中，按需实时读取 `SKILL.md` 并展开 `${CLAUDE_SKILL_DIR}` / `${ZCODE_SKILL_DIR}`。
   - **ZCode 外部 MCP 直透**：守护进程启动时后台读取 `~/.zcode/cli/config.json` 中已启用的 `mcp.servers`（支持 `stdio` / `http` / `sse`），自动以 `mcp__<server>__<tool>` 暴露并热同步。
6. **保留上游 `run` 逃生舱并完成瘦身**
   - `run`（Goja 并发 JS 引擎 + 浏览器根级 CDP + Rust Windows UIA）完整保留，但从描述中移除 `fs.*`/`proc.*` 诱导，关闭 `json.Marshal` 的 HTML 转义，裁剪成功 `sub_ops` 噪音（完整审计仍保留在 `/ui` 与 SQLite）。

---

## 工具一览

| 分类 | 工具 | 说明 |
| --- | --- | --- |
| **文件读写与编辑** | `Read`、`Write`、`Edit`、`ApplyPatch` | `cat -n` 行号读取、图片直出、8 级容错替换、多文件事务补丁 |
| **命令与后台任务** | `Bash`、`TaskOutput`、`TaskStop` | 持久 `cwd`、Windows `pwsh` 纯文本 UTF-8、远端 15s 自动转后台 |
| **代码库搜索** | `Glob`、`Grep` | 优先直调 `fd` / `rg`（遵守 `.gitignore`、无二进制时自动 Go 降级） |
| **技能与生态桥接** | `Skill`、`mcp__<server>__<tool>` | 复用 `~/.agents/skills` 与 `~/.zcode/cli/config.json` 外部 MCP |
| **浏览器 / 桌面 / 编排** | `run`、`wait`、`session` | 继承自上游的共享根级 CDP、Windows UIA、并发 JS 编排与临时标签页回收 |

> 完整设计规格见 [docs/coding-agent-harness-design.md](docs/coding-agent-harness-design.md)。

---

## 快速上手

### 1. 初始化守护进程与浏览器扩展

```powershell
# 1. 初始化本地总线（127.0.0.1:9317）
./lrmcp.exe setup local

# 2. （可选）初始化轻量化浏览器扩展（127.0.0.1:9315），用于 Chrome/Edge 调试
./lrmcp.exe setup browser
```

### 2. 接入本地或云端 MCP 客户端

**本地 stdio 客户端（IDE / CLI）**：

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

**云端 Chat 客户端（Gemini / ChatGPT 等，通过隧道接入）**：

```powershell
# 启动常驻守护进程
Start-Process ./lrmcp.exe -ArgumentList "daemon" -WindowStyle Hidden

# 热插拔 Cloudflare 或 OpenAI 隧道
./lrmcp.exe tunnel up cloudflare
./lrmcp.exe status
```

更多连接方式与环境变量配置见 [docs/connections.zh-CN.md](docs/connections.zh-CN.md)。

### 3. 本地活动台与审计

```powershell
# 打开本机审计活动台（http://127.0.0.1:9317/ui/）
./lrmcp.exe ui

# CLI 审计查询
./lrmcp.exe audit list --limit 10
./lrmcp.exe audit tail
```

---

## 安装与构建

需要 Go 1.27+（完整构建浏览器扩展和 Windows UIA 原生工作器需 Node.js 24 与 Rust 1.96）：

```powershell
# 1. 运行核心测试
go test -count=1 ./internal/filesystem/... ./internal/mcpserver/... ./internal/jsrt/...

# 2. 编译单二进制守护进程
go build -trimpath -ldflags="-s -w" -o lrmcp.exe ./cmd/lrmcp
```

如为全新克隆且需要重新构建 Windows UIA 原生模块或浏览器扩展：

```powershell
Push-Location browser-extension; npm ci; npm run build; Pop-Location
./scripts/build-native.ps1
```

---

## 安全、隐私与开源协议

- **权限边界**：通过认证的客户端以运行 `lrmcp` 的系统账号权限执行操作；本机面（`127.0.0.1:9317`）与扩展桥（`127.0.0.1:9315`）严格拒绝非回环访问。
- **远端只读保护**：`grants.remote` 支持服务端只读模式（`lrmcp grant remote <target> --read-only`），在只读模式下写文件、执行命令与外部 MCP 调用均会被服务端拦截。
- **零遥测**：除你主动启用的隧道与外部 MCP 外，所有审计日志与运行数据均留在本地。详见 [SECURITY.md](SECURITY.md)、[PRIVACY.md](PRIVACY.md) 与 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)。
- **开源协议**：遵循上游 **[GNU Affero General Public License v3.0 only (AGPL-3.0-only)](LICENSE)**。基于本仓库的二次修改与网络服务分发须继续遵守 AGPL-3.0 条款，保留原作者版权声明、许可文本及修改说明。

---

## 引用与致谢

本项目站在以下优秀开源项目的肩膀上完成，特此致谢并列出完整引用：

1. **[hicancan/local-runtime-mcp](https://github.com/hicancan/local-runtime-mcp)**（License: `AGPL-3.0-only`）  
   本项目的上游基座，提供了单二进制 Go 守护进程、Goja 并发 JS 运行时、浏览器根级 CDP 引擎、Rust Windows UIA、SQLite WAL/FTS5 审计台以及热插拔远程隧道架构。
2. **[zai-org/ZCode](https://github.com/zai-org/ZCode)**（License: `Apache-2.0`）  
   本项目 Coding Agent Harness 改造的核心设计参考，借鉴了其 `apps/zcode-cli` 中的系统提示词契约、一等编码工具接口（`Read`/`Write`/`Edit`/`ApplyPatch`/`Bash`/`Glob`/`Grep`/`Skill`）、8 级保守编辑匹配策略、跨调用 `cwd` 捕获、编码/换行符保真、30KB 落盘预览与失败头尾截断机制，以及外部 MCP `mcp__<server>__<tool>` 接入模式。
3. **本分支仓库**：[ChasePassion/local-runtime-mcp](https://github.com/ChasePassion/local-runtime-mcp)（License: `AGPL-3.0-only`）
