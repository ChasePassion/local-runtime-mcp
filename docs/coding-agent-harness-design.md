# Local Runtime MCP (lrmcp) → Coding Agent Harness 彻底重构方案

> **目标**：将 `local-runtime-mcp` 从“4 原语通用自动化脚本运行时”彻底改造为**对标 ZCode 的 Coding Agent MCP Harness**，使任意通用 Chat 宿主（Gemini / ChatGPT / Claude 等）通过本 MCP 连接本机后，直接具备与顶级本地 Coding Agent 等价的代码探索、精准编辑、命令执行与长程稳定迭代能力。
>
> **参考蓝本**：`E:\code\ZCode\apps\zcode-cli`（ZCode v3.18.x Agent CLI & Runtime Harness）  
> **目标仓库**：`E:\code\local-runtime-mcp`（v18.4.9 基线）

---

## 2026-12-07：执行能力增量

- 文件读取状态按会话和规范化路径增量保存到现有 `lrmcp-audit.db` 的 `runtime_checkpoints` 表，包括原始字节、编码、换行和部分读取标志；工作目录、workspace 和对话到任务的映射同步保存。重启后按需恢复，`Read` / `Write` / `Edit` / `ApplyPatch` 均更新快照；外部修改仍按原始字节检测。`session(action='done')` 清除对应状态。HTTP 同一调用身份自动恢复；stdio 新连接可用之前返回的 `session_id` 恢复逻辑任务。首次启用前仅在旧进程内存中的读取状态无法追溯补回。JS VM、后台进程和 Todo 不在本轮持久化范围内。

- `Bash` 支持 `shell: "bash"`（Windows 使用 Git for Windows）及 `shell: "powershell"`。Windows 默认仍为 PowerShell；可通过运行时环境变量 `LRMCP_SHELL=bash` 改变默认值，或用 `LRMCP_GIT_BASH` 指定 `bash.exe`。Git Bash 支持 heredoc、管道及 `/e/path`；成功后的工作目录用 Windows 原生路径保存。
- Bash 临时脚本使用非 login 模式 `--noprofile --norc script.sh`，不执行 logout 清屏钩子，默认 `TERM=dumb`、`NO_COLOR=1`。Windows Git Bash 使用 UTF-8 locale，并在启动脚本内部优先选择已安装的 Windows 原生 OpenSSH，保留 Git/MSYS 和继承的其他工具路径。独立 `git grep` 的退出码 1 按无匹配处理，真实退出码仍保留；复合命令和其他失败码不受此规则影响。
- `Bash.cwd` 接受原生绝对路径（如 `E:/code/project`）或相对会话路径，避免重复拼接 `cd`。成功的前台命令会更新会话目录；后台命令不改变前台目录。
- Shell 脚本统一写入临时 `.ps1` / `.sh` 文件，启动参数只传路径，避免长脚本触发 Windows 启动命令行长度限制。PowerShell 使用带 BOM 的 UTF-8 以兼容 Windows PowerShell 5.1；前台完成、后台结束或停止以及启动失败时清理临时脚本，不占用脚本内子命令的标准输入。
- `TodoWrite` 在当前会话内存中维护计划，纯文本回显。`todos` 整表替换，`[]` 清空，省略参数读取。条目兼容 `content`、`status`、`activeForm`、`priority`。会话结束后释放，不作为执行其他工具的前置条件。
- `TaskOutput` 返回 JSON 文本，含 `task_id`、`status`、`output`；任务完成时含 `exit_code`。仍运行且没有输出时，`output` 为空。失败仍使用 MCP `isError` 标志。
- `Read` 每次返回请求的内容，不再用 “Wasted call” 替代重复读取结果，支持模型丢失上下文后的重新获取。
- 上述工具继续走现有 MCP 审计链；新增 Todo 更新、Shell/cwd 参数和任务生命周期结果均可从现有审计记录核对。

## 1. 问题根因与定位重构

### 1.1 为什么同一个强模型在 ZCode 里很强、接 `lrmcp` 却表现很差？

`lrmcp` 底层基础设施（单二进制 Go 守护进程、共享浏览器根级 CDP、Rust Windows UIA、路径锁原子写入）质量很高，但它原本是面向**多域并发自动化脚本**设计的，直接用来做 Coding Agent 时存在 6 个结构性 Harness 摩擦：

1. **工具形态违背模型后训练肌肉记忆**：强模型在后训练阶段深度对齐了 `Read` / `Edit` / `Write` / `ApplyPatch` / `Bash` / `Glob` / `Grep` 等一等语义工具。`lrmcp` 强迫模型每次读写改搜都手写异步 JS 放进 `run.code`，带来“JSON 字符串内嵌 JS 字符串内嵌 Windows 路径/正则/多行补丁”的**双重转义地狱**和极高认知税。
2. **结果序列化严重污染上下文**：`internal/mcpserver/server.go:cellResultToMCP` 直接 `json.Marshal(res)`，把代码正文塞进单行转义 JSON 字符串，且 Go 标准库默认开启 `EscapeHTML`，把源码里的 `<`、`>`、`&` 全部变成 `\u003c`、`\u003e`、`\u0026`，还夹带大量 `sub_ops` / `duration_ms` UI 审计噪音。
3. **`fs.read` + `fs.patch` 编辑闭环反人类**：`fs.read` 无行号、默认不返回 `sha256`；`fs.patch` 强制模型手抄 64 位 `expected_sha256` 且只做 `bytes.Index` 字节级精确匹配，在 Windows CRLF（`\r\n`）和 GBK/GB18030 文件上极易反复失败。
4. **`fs.search` 缺乏代码库级过滤**：`SearchTextContext` 用纯 Go `WalkDir`，只跳过隐藏文件，不读 `.gitignore`、不跳 `node_modules`/`dist`，不支持 `glob`/`type`/`files_with_matches`/上下文行，且每行吐出冗长绝对路径。
5. **无输出预算控制与头尾截断**：`fs.read` / `proc.run` 默认上限 1MB，`cell.value` 无上限，大日志或构建输出直接撑爆 Chat 上下文或丢失尾部堆栈。
6. **无 Session 级 `cwd` 与编码行为契约**：MCP `instructions` 仅 3 行脚本说明；没有跨调用持久工作目录、没有项目 `AGENTS.md` 自动提示。

### 1.2 重构后的总定位

- **高频编码走一等专用工具**：直接照搬 ZCode 的工具集合、Schema、Prompt 描述与纯文本 `formatModelContent` 输出协议。
- **保留 `run` 对齐 ZCode `node_repl`**：`run`（Goja JS VM + 浏览器 CDP + Windows UIA + `emitImage` + `inputFiles`）保留为复杂多域编排、浏览器调试和桌面自动化的专用逃生舱，不再承担日常代码读写。
- **服务端补齐 Coding Agent 状态机**：在 MCP Server 内部按会话自动维护 `WorkspaceRoot`、`CWD`、`ReadFileStateMap`、`BackgroundTasks` 与 `ArtifactStore`，让无状态 Chat 宿主无缝获得有状态 Coding Harness 体验。

---

## 2. 关键源码对照索引（ZCode 蓝本 → `lrmcp` 落点）

所有实现细节均以 ZCode 源码为权威参考，改造时可直接对照以下文件索引：

| 模块 | ZCode 蓝本源码（`E:\code\ZCode\apps\zcode-cli\`） | 关键符号 / 设计要点 | `lrmcp` 改造落点（`E:\code\local-runtime-mcp\`） |
| --- | --- | --- | --- |
| **系统提示词（静态+动态）** | `packages/core/src/context/sections/cli-prefix.ts`<br>`packages/core/src/context/sections/identity.ts`<br>`packages/core/src/context/dynamic-sections.ts`<br>`docs/design/v2/loop/system-prompt-contract.md` | `buildHarnessBlock`、`COMMUNICATION_PROMPT`、`ACTION_CAUTION_PROMPT`、`ACT_DONT_REDERIVE_PROMPT` | `internal/mcpserver/server.go`（`instructions` 常量） |
| **项目指令自动发现** | `packages/core/src/context/sections/instruction-files.ts` | 首次加载工作区 `AGENTS.md` / Git 快照 | 新增 `internal/harness/workspace_context.go` |
| **工具注册总表与契约** | `packages/core/src/tool/handlers/index.ts`<br>`docs/design/v2/tool/README.md` | `builtInTools`、统一生命周期与 `resultBudget` | `internal/mcpserver/server.go`<br>新增 `internal/mcpserver/coding_tools.go` |
| **`Read` 工具与去重** | `packages/core/src/tool/handlers/read.ts`<br>`packages/core/src/tool/handlers/read-text.ts`<br>`docs/design/v2/tool/01-read.md`<br>`docs/design/v2/tool/17-read-file-state-resume.md` | `READ_PROVIDER_DESCRIPTION`、`cat -n`（`<line>\t<text>`）、`READ_FILE_UNCHANGED_STUB`、`ReadFileStateMap` | `internal/filesystem/filesystem.go`<br>新增 `internal/harness/read_state.go` |
| **`Edit` + 8 级兜底匹配** | `packages/core/src/tool/handlers/edit.ts`<br>`packages/core/src/tool/edit-matchers.ts`<br>`docs/design/v2/tool/03-edit.md` | `EDIT_PROVIDER_DESCRIPTION`、`findEditMatch`（8 级策略）、`preserveQuoteStyle`、`formatEditModelContent` | 新增 `internal/filesystem/edit_matchers.go`<br>修改 `internal/filesystem/filesystem.go` |
| **`Write` 工具** | `packages/core/src/tool/handlers/write.ts`<br>`docs/design/v2/tool/02-write.md` | `WRITE_PROVIDER_DESCRIPTION`、覆盖前 `readFileState` 保护、`formatWriteModelContent` | `internal/filesystem/filesystem.go` |
| **`ApplyPatch` 事务补丁** | `packages/core/src/tool/handlers/apply-patch.ts`<br>`packages/core/src/tool/patch-parser.ts`<br>`packages/core/src/tool/patch-apply.ts`<br>`docs/design/v2/tool/14-apply-patch.md` | `APPLY_PATCH_MODEL_INSTRUCTIONS`、`*** Begin Patch` 协议、全文件预校验事务写回 | 新增 `internal/filesystem/apply_patch.go` |
| **编码与换行符保真** | `packages/adapters/src/fs/text-metadata.ts` | `detectTextEncoding`（UTF-8/UTF-16LE/GB2312/GBK/GB18030）、`decodeTextBuffer`、`encodeTextContent`、LF/CRLF 往返保真 | 新增 `internal/filesystem/encoding.go` |
| **`Bash` + 持久 `cwd` + 后台任务** | `packages/core/src/tool/handlers/bash.ts`<br>`packages/core/src/tool/handlers/bash-prompt.ts`<br>`packages/core/src/tool/handlers/bash-model-content.ts`<br>`packages/adapters/src/exec/cwd-capture.ts`<br>`docs/design/v2/tool/04-bash.md` | `createBashProviderDescription`、`createCwdCapturePlan`、`formatBashModelContent`、后台日志预创建、语义非零码 | `internal/process/process.go`<br>新增 `internal/harness/shell.go` |
| **`Glob` / `Grep` 搜索** | `packages/core/src/tool/handlers/glob.ts`<br>`packages/core/src/tool/handlers/grep.ts`<br>`docs/design/v2/tool/08-glob.md`<br>`docs/design/v2/tool/09-grep.md` | `GLOB_TOOL_DESCRIPTION`、`GREP_TOOL_DESCRIPTION`、ripgrep 能力、`files_with_matches` 默认值、相对路径输出 | 新增 `internal/filesystem/search_rg.go` |
| **输出预算、落盘与头尾截断** | `packages/core/src/tool/executor/result-serialization.ts`<br>`packages/core/src/tool/result-persistence-format.ts` | 30KB 落盘 `<persisted-output>` + 2KB 预览；失败 `truncateMiddleForModel`（5K+5K）；空输出占位 | 新增 `internal/harness/result_budget.go` |
| **输入宽容归一化** | `docs/design/v2/tool/12-input-normalization.md` | 字符串数字/布尔值容错解析（如 `"100"` → `100`、`"true"` → `true`） | 新增 `internal/mcpserver/normalize.go` |
| **`node_repl`（保留 `run`）** | `packages/node-repl-host/src/server.ts`<br>`docs/design/v2/tool/20-node-repl-call-ledger.md` | 复杂 JS/浏览器/CUA 逃生舱；禁止 HTML 转义；精简模型侧噪音 | `internal/mcpserver/server.go`<br>`internal/jsrt/cell.go` |

---

## 3. 系统提示词改造（照搬 ZCode 契约）

### 3.1 MCP `ServerOptions.Instructions` 全文

在 `internal/mcpserver/server.go` 中替换原有 3 行 `instructions`。以下文本直接提取自 ZCode `identity.ts`（`buildHarnessBlock`）与 `dynamic-sections.ts`（`COMMUNICATION_PROMPT`、`ACTION_CAUTION_PROMPT`、`ACT_DONT_REDERIVE_PROMPT`），仅剔除 ZCode 私有 CLI 概念（如 15M token 计数器、slash skill），保持英文以获得跨语言最稳定的模型遵循度：

```text
You are a coding agent working with the user on their local machine via Local Runtime MCP, using your own judgment along the way.

# Harness
 - Prefer the dedicated file and search tools (`Read`, `Edit`, `Write`, `ApplyPatch`, `Glob`, `Grep`) over `Bash` when one fits. Independent read-only tool calls can run in parallel in one response.
 - Use `run` (stateful JS runtime) only for browser CDP debugging, Windows desktop UIA automation, or multi-step batch scripting that dedicated tools cannot cleanly express.
 - Reference code as `file_path:line_number`.
 - Before modifying an existing file, always `Read` it first. Do NOT re-read a file you just edited to verify — `Edit`/`Write`/`ApplyPatch` will error if the change failed, and the harness tracks file state for you.

# Coding & Action Discipline
Write code that reads like the surrounding code: match its comment density, naming, and idiom.

When you have enough information to act, act. Do not re-derive facts already established in the conversation, re-litigate a decision the user has already made, or narrate options you will not pursue. If you are weighing a choice, give a recommendation, not an exhaustive survey.

For actions that are hard to reverse or outward-facing, confirm first unless explicitly told to proceed without asking. Before deleting or overwriting, look at the target. Report outcomes faithfully: if tests fail, say so with the output; if a step was skipped, say that; when something is done and verified, state it plainly without hedging.
```

### 3.2 工作区上下文首次自动注入（`internal/harness/workspace_context.go`）

当某 session 通过 `session(action='start', workspace=...)` 绑定工作区，或首次在某个包含 `.git` 的目录执行 `Read`/`Grep`/`Glob`/`Bash` 时，服务端检测该仓库根目录（仅注入一次，避免重复消耗 Token），在该次工具返回正文末尾追加轻量 `<system-reminder>`：

- 当前生效的 `workspace` 与 `cwd`；
- 当前 Git 分支名与简要脏状态（`git status --short` 前 10 行，超长折叠）；
- 若根目录存在 `AGENTS.md` / `AGENTS-local.md` / `CLAUDE.md`，直接提示其路径，引导模型先 `Read` 项目规范。

---

## 4. 一等 Coding 工具完整规范（1:1 对齐 ZCode）

将 `internal/mcpserver/server.go` 的静态工具集扩展为 **9 个一等 Coding 工具 + 3 个保留扩展原语**（`run` / `wait` / `session`，及可选 `capability_propose`）。

### 4.1 `Read`

- **参考**：`packages/core/src/tool/handlers/read.ts`、`read-text.ts`
- **Input Schema**：
  - `file_path` (`string`, required)：绝对路径或相对当前 session `cwd` 的路径。
  - `offset` (`number`, optional)：1-based 起始行号（`0` 和 `1` 均按第 1 行处理）。
  - `limit` (`number`, optional)：读取行数，未传时默认最多 `2000` 行。
- **Provider Description（照搬 ZCode）**：
  ```text
  Reads a file from the local filesystem.

  - `file_path` can be an absolute path or relative to the current working directory (prefer absolute paths when known).
  - Reads up to 2000 lines by default.
  - When you already know which part of the file you need, only read that part. This can be important for larger files.
  - Results are returned using cat -n format, with line numbers starting at 1 (`<lineNumber>\t<content>`).
  - Reads images (PNG, JPG, GIF, WEBP) and presents them visually.
  - Reading a directory, a missing file, or an empty file returns an error or system reminder rather than content.
  - Do NOT re-read a file you just edited to verify — Edit/Write/ApplyPatch would have errored if the change failed, and the harness tracks file state for you.
  ```
- **核心行为与输出格式**：
  1. **文本**：经 `internal/filesystem/encoding.go` 自动检测 UTF-8 / UTF-16LE / GB2312 / GBK / GB18030，解码为 Unicode 并统一转换为 LF 逻辑行；按 `<lineNumber>\t<lineContent>` 拼接为**纯文本**返回（不包 JSON）。
  2. **图片**：识别 `.png`/`.jpg`/`.jpeg`/`.gif`/`.webp`，复用 `internal/image` 直接返回原生 `mcp.ImageContent`。
  3. **去重 stub**：若同 session 对同一路径、同一 `(offset, limit)` 再次 `Read` 且磁盘 `mtime`/`sha256` 未变，返回：
     `Wasted call — file unchanged since your last Read. Refer to that earlier tool_result instead.`
  4. **空文件 / 越界提醒**：
     - 空文件：`<system-reminder>Warning: the file exists but the contents are empty.</system-reminder>`
     - `offset > totalLines`：`<system-reminder>Warning: the file exists but is shorter than the provided offset (<offset>). The file has <totalLines> lines.</system-reminder>`
  5. **状态记录**：写入 `SessionState.ReadFileState[canonicalPath]`，记录 `MtimeMS`、`SHA256`、`Encoding`、`LineEndings (LF|CRLF)`、`Offset`、`Limit`、`IsPartialView`（仅因 token/byte cap 被强制截断时为 `true`，显式 `offset`/`limit` 不算 `isPartialView`）。

### 4.2 `Edit`

- **参考**：`packages/core/src/tool/handlers/edit.ts`、`packages/core/src/tool/edit-matchers.ts`
- **Input Schema**：
  - `file_path` (`string`, required)
  - `old_string` (`string`, required)：非空，必须与 `new_string` 不同。
  - `new_string` (`string`, required)
  - `replace_all` (`boolean`, optional, default `false`)
- **Provider Description（照搬 ZCode）**：
  ```text
  Performs exact string replacement in a file.

  - You must Read the file in this conversation before editing, or the call will fail.
  - `old_string` must match the file exactly, including indentation, and be unique — the edit fails otherwise. Strip the Read line prefix (line number + tab) before matching.
  - `replace_all: true` replaces every occurrence instead.
  ```
- **核心行为**：
  1. **Read-before-edit & Stale Guard**：
     - 未在当前 session `Read` 过（或 `IsPartialView == true`）→ 返回错误：`File has not been read yet. Read it first before writing to it.`
     - 磁盘文件已被外部改动（`mtime` 变化且完整内容 `sha256` 与记录不一致）→ 返回错误：`File has been modified since read, either by the user or by a linter. Read it again before attempting to write it.`
  2. **8 级保守兜底匹配链（完整移植 `edit-matchers.ts`，统一在 LF 逻辑文本上匹配）**：
     1. `exact`（精确子串匹配）
     2. `quote_normalized`（弯引号 `‘’“”` 与直引号 `'"` 归一化，写回时用 `preserveQuoteStyle` 还原原引号风格）
     3. `line_number_prefix_stripped`（自动剥离模型不小心带上的 `<line>\t` 或 `<line>: ` 行号前缀）
     4. `escape_normalized`（字面量 `\n`/`\t`/`\r` 转义归一化）
     5. `unicode_escape_normalized`（Unicode 转义归一化）
     6. `line_trimmed`（逐行 trim 匹配，**`replace_all=true` 禁用**）
     7. `indentation_flexible`（共同缩进弹性匹配，**`replace_all=true` 禁用**）
     8. `block_anchor`（首尾行锚点 + 中间块相似度 ≥ 0.8，**`replace_all=true` 禁用**）
     - **唯一性铁律**：当 `replace_all=false` 时，任何一级若匹配到 > 1 处候选，立刻拒绝并返回 `old_string is not unique in the file. Provide more surrounding context or set replace_all to true.`。
  3. **保真写回与状态刷新**：按原文件 `LineEndings`（CRLF/LF）与 `Encoding`（含 GBK/GB18030 round-trip 校验，无法编码时拒绝写入）经路径锁 `atomicWrite` 落盘，更新 `ReadFileState`，在审计日志记录 `matchStrategy` 和 diff hunk。
  4. **模型可见纯文本返回**：
     `The file <file_path> has been updated successfully. (file state is current in your context — no need to Read it back)`

### 4.3 `Write`

- **参考**：`packages/core/src/tool/handlers/write.ts`
- **Input Schema**：`{ file_path: string (required), content: string (required) }`
- **Provider Description（照搬 ZCode）**：
  ```text
  Writes a file to the local filesystem, overwriting if one exists.

  When to use: creating a new file, or fully replacing one you've already Read. Overwriting an existing file you haven't Read will fail. For partial changes, use Edit instead.
  ```
- **核心行为**：
  - 文件不存在：自动 `MkdirAll` 创建父目录，UTF-8 LF 原子写入，登记 `ReadFileState`，返回 `File created successfully at: <path> (file state is current in your context — no need to Read it back)`。
  - 文件已存在：强制走 `readFileState` 守卫（未读或 stale 均拒绝），写回时保留原编码与原换行风格，更新 `ReadFileState`，返回纯文本更新确认。

### 4.4 `ApplyPatch`

- **参考**：`packages/core/src/tool/handlers/apply-patch.ts`、`docs/design/v2/tool/14-apply-patch.md`
- **Input Schema**：`{ patch_text: string (required) }`
- **Provider Description（照搬 ZCode）**：
  ```text
  Use ApplyPatch for structured, reviewable edits that are easier to express as local diff hunks than exact old_string replacements.
  The patch must start with `*** Begin Patch` and end with `*** End Patch`.
  Use `*** Update File: <path>` with `@@` hunks for existing files. Prefix context lines with a space, removed lines with `-`, and added lines with `+`.
  Use `*** Add File: <path>` for new files and prefix every content line with `+`.
  Use `*** Delete File: <path>` only when deleting the file is intentional.
  Patch hunks are logical Unicode text, just like Read output. Updates preserve each existing file's detected original text encoding and line endings when possible, including GB2312, GBK, and GB18030.
  If verification fails, re-read the relevant range and provide more exact context; do not switch to Python or shell replacement scripts.
  ```
- **核心行为**：
  1. 解析 envelope 与全部文件 section（支持 `Add File` / `Update File` / `Move to` / `Delete File` / `*** End of File`）。
  2. **两阶段事务**：第一阶段在内存中校验所有文件与全部 hunk（匹配优先级：`exact` → `trimEnd` → `trim` → Unicode 标点归一化），并校验目标编码可无损编码；**任意一处失败则整次中止、零文件写入**。
  3. 第二阶段按文件原子写入/移动/删除，刷新 `ReadFileState`，返回纯文本摘要（如 `Patch applied successfully.\nM internal/mcpserver/server.go\nA internal/harness/session.go`）。

### 4.5 `Bash` + `TaskOutput` + `TaskStop`

- **参考**：`packages/core/src/tool/handlers/bash.ts`、`bash-prompt.ts`、`bash-model-content.ts`、`packages/adapters/src/exec/cwd-capture.ts`
- **Input Schema**：
  - `Bash`: `{ command: string (required), timeout?: number (ms, default 120000, max 600000), description?: string, run_in_background?: boolean }`
  - `TaskOutput`: `{ task_id: string (required), block?: boolean (default true), timeout?: number (ms, default 30000) }`
  - `TaskStop`: `{ task_id: string (required) }`
- **`Bash` Provider Description（照搬 ZCode `createBashProviderDescription`）**：
  ```text
  Executes a shell command and returns its output.

  - Working directory persists between calls, but prefer absolute paths when unambiguous. Shell state (env vars, functions) does not persist; each call runs in a fresh shell initialized from the session working directory.
  - IMPORTANT: Avoid using this tool to run `find`, `grep`, `cat`, `head`, `tail`, `sed`, `awk`, or `echo` commands, unless explicitly instructed or after you have verified that a dedicated tool cannot accomplish your task. Instead, use the appropriate dedicated tool (`Read`, `Edit`, `Write`, `Glob`, `Grep`) as this will provide a much better experience.
  - `timeout` is in milliseconds: default 120000, max 600000 for a foreground command.
  - `run_in_background` runs the command detached and returns a `task_id` and output file path that you can inspect with `Read` or `TaskOutput`. No `&` needed.

  # Git
  - Interactive flags (`-i`, e.g. `git rebase -i`, `git add -i`) are not supported in this environment.
  - Use the `gh` CLI for GitHub operations (PRs, issues, API).
  - Commit or push only when the user asks. If on the default branch, branch first.
  ```
- **核心行为**：
  1. **Windows Shell 与 UTF-8 规范化**：Windows 默认使用 `pwsh.exe -NoProfile -NonInteractive -Command`（若无 `pwsh` 降级 `powershell.exe`），命令前自动注入 UTF-8 控制台编码初始化，确保 stdout/stderr 无 GBK 乱码；Unix 使用 `bash -lc`。
  2. **跨调用持久 `cwd`（移植 `cwd-capture.ts`）**：前台命令自动包裹临时 cwd 捕获尾句（仅当用户命令退出码为 0 时将最终工作目录写入临时文件，主进程读回校验为合法目录后更新 `SessionState.CWD`，再清理临时文件）。
  3. **统一输出文件 + 后台任务**：每次执行在 spawn 前即打开 canonical 输出文件（stdout/stderr 合并写入）；前台短小输出读回后尽力清理临时文件，后台任务或前台超时自动转后台时保留该文件，并返回：
     `Command is running in background (ID: <task_id>). Output file: <path>. Use Read or TaskOutput to inspect progress, or TaskStop to terminate.`
  4. **语义型非零退出码**：`grep`/`rg` 无匹配（exit 1）、`diff` 有差异（exit 1）、`test` 条件为假不标为 `IsError: true`；其余非零退出标为 `IsError: true` 并走失败头尾截断路径（见第 5 节）。

### 4.6 `Glob` 与 `Grep`

- **参考**：`packages/core/src/tool/handlers/glob.ts`、`grep.ts`
- **`Glob` Schema**：`{ pattern: string (required), path?: string }`
  - **Description（照搬 ZCode）**：`Fast file pattern matching. Supports glob patterns like "**/*.js" or "src/**/*.ts". Returns matching file paths sorted by modification time.`
  - **实现**：优先直调本机 `fd`（argv 数组，零 shell 注入，天然遵守 `.gitignore`），按 mtime 降序截断前 100 条，输出**相对 `cwd` 的路径纯文本列表**；本机无 `fd` 时降级到支持 `.gitignore` 的 Go `WalkDir`。
- **`Grep` Schema**：
  `{ pattern: string (required), path?: string, glob?: string, type?: string, output_mode?: "content"|"files_with_matches"|"count", -A?: number, -B?: number, -C?: number, context?: number, -n?: boolean, -i?: boolean, -o?: boolean, head_limit?: number, offset?: number, multiline?: boolean }`
  - **Description（照搬 ZCode）**：
    ```text
    Content search built on ripgrep. Prefer this over `grep`/`rg` via Bash.

    - Full regex syntax (e.g. "log.*Error", "function\s+\w+"). Ripgrep, not grep — escape literal braces (`interface\{\}`).
    - Filter with `glob` (e.g. "**/*.tsx") or `type` (e.g. "js", "py", "rust").
    - `output_mode`: "content" (matching lines), "files_with_matches" (paths only, default), or "count".
    - `multiline: true` for patterns that span lines.
    ```
  - **实现**：优先直调本机 `rg`（`--color=never`，天然遵守 `.gitignore`），默认 `output_mode="files_with_matches"`、`head_limit=250`、`-n=true`；路径转为相对 `cwd` 节省 Token；无 `rg` 时降级到带 `.gitignore` 过滤的 Go 实现。

### 4.7 保留原语改造（`run` / `wait` / `session`）

- **`run`**：定位收口为 ZCode 的 `node_repl`（浏览器 CDP、桌面 UIA、复杂并发脚本）。
  1. `cellResultToMCP` 改用 `json.NewEncoder` + `enc.SetEscapeHTML(false)`，彻底消除 `\u003c`/`\u003e`/`\u0026`。
  2. 模型侧返回移除 `sub_ops` 成功明细（仅在 `sub_op_errors > 0` 时附带错误子项），完整 `sub_ops` 仍落 SQLite 供 `/ui` 展示。
  3. 同步纳入第 5 节的 30KB 落盘预算控制。
- **`session`**：`action='start'` 新增可选 `workspace` 字段，设置后立刻初始化 `SessionState.WorkspaceRoot` 和 `SessionState.CWD`，并在返回中附带一次性的工作区摘要（`AGENTS.md` / Git 分支）。

---

## 5. 输出序列化、预算控制与错误处理（`internal/harness/result_budget.go`）

完整移植 ZCode `result-serialization.ts`、`result-persistence-format.ts` 与 `bash-model-content.ts` 的四条硬规则：

1. **纯文本优先（告别 JSON 套娃）**：所有一等 Coding 工具只返回 `mcp.TextContent`（图片返回 `mcp.ImageContent`）。空输出统一返回 `(<ToolName> completed with no output)`。
2. **成功大输出自动落盘（30KB 阈值 + 2KB 预览）**：
   - 凡 `Bash` / `Grep` / `Glob` / `run` 成功输出超过 `30,000 bytes`，自动将完整原文写入 `~/.lrmcp/artifacts/<session_id>/<call_id>.txt`（定期随 session 清理），仅向模型返回：
     ```text
     <persisted-output>
     Output too large (142.3KB). Full output saved to: C:\Users\...\.lrmcp\artifacts\...\c_xxxx.txt

     Preview (first 2.0KB):
     <前 2000 字符，优先在前半段之后的最后一个换行处截断>
     ...
     </persisted-output>
     ```
3. **失败命令输出头尾保留（不落盘）**：
   - `Bash` 失败（非语义非零退出或超时/中断）时，先拼接 `Exit code <N>\n<stdout前30KB>\n<stderr>`（超时/取消时末尾追加 `<error>Command was aborted before completion</error>`）。
   - 若字符数 > `10,000 + 1,024`，保留**前 5,000 字符 + 后 5,000 字符**，中间替换为 `\n\n... [<K> characters truncated] ...\n\n`，确保既看到开头命令上下文，也看到最关键的尾部报错堆栈。
4. **结构化错误外包 + 宽容输入归一化**：
   - 可预期拒绝（`read_before_edit` / `stale_file` / `not_unique` / `not_found` / `encoding_unsupported`）统一返回 `IsError: true` 且正文外包 `<tool_use_error>...</tool_use_error>`。
   - 新增 `internal/mcpserver/normalize.go`，在反序列化 MCP 工具入参前做宽容归一化：接受字符串形式的整数与布尔（`"200"` → `200`、`"true"` → `true`），消除模型偶发类型漂移造成的无效往返。

---

## 6. 服务端 Session 状态机与 Chat 宿主协议调优

### 6.1 `SessionState` 核心数据结构（`internal/harness/session.go`）

```go
type SessionState struct {
    mu                 sync.RWMutex
    SessionID          string
    WorkspaceRoot      string
    CWD                string
    ReadFileState      map[string]*ReadFileRecord // key: canonicalPath (Windows lower-cased)
    BackgroundTasks    map[string]*BackgroundTask
    InjectedWorkspaces map[string]bool            // 已注入过 AGENTS.md/Git 提示的仓库根
    LastUsed           time.Time
}

type ReadFileRecord struct {
    Path          string
    MtimeMS       int64
    Size          int64
    SHA256        string
    Encoding      string // "utf8" | "utf8-bom" | "utf16le" | "gb2312" | "gbk" | "gb18030"
    LineEndings   string // "LF" | "CRLF"
    Offset        int    // 0 表示整文件视图
    Limit         int
    IsPartialView bool   // 仅因字节/Token 上限被强制截断时为 true
}
```

- **连接粘性**：沿用 `internal/mcpserver/server.go` 现有的 `resolveCaller` 将同一 MCP 连接自动映射到同一个 `SessionState`，无需 Chat 宿主每次显式传 `session_id`。

### 6.2 MCP `ToolAnnotations` 降噪配置（避免 Chat 宿主频繁打断）

| 工具 | `ReadOnlyHint` | `DestructiveHint` | `IdempotentHint` | `OpenWorldHint` |
| --- | --- | --- | --- | --- |
| `Read`, `Glob`, `Grep`, `TaskOutput` | `true` | `false` | `true` | `false` |
| `Edit`, `Write`, `ApplyPatch` | `false` | `false` | `false` | `false` |
| `Bash`, `TaskStop` | `false` | `false` | `false` | `true` |
| `run`, `wait`, `session` | 保持现有 | `false` | `false` | `true` |

> 注：`readOnly` 远端授权模式（`lrmcp grant remote ... --read-only`）仍通过现有 `Managed.SetFilter` 严格过滤，只放行 `Read`/`Glob`/`Grep`/`TaskOutput` 与只读 `run`。

---

## 7. Go 目录规划与分阶段实施路线

### 新增 / 改造文件清单

```text
internal/
├── harness/
│   ├── session.go             # SessionState 管理器（WorkspaceRoot / CWD / 清理）
│   ├── read_state.go          # ReadFileStateMap、去重判断、read-before-edit & stale guard
│   ├── result_budget.go       # 30KB 落盘 <persisted-output>、失败 5K+5K 头尾截断、空输出占位
│   ├── shell.go               # Bash 执行器、pwsh UTF-8 注入、cwd-capture、后台日志与 TaskOutput/TaskStop
│   └── workspace_context.go   # 首次命中 Git 仓库时自动发现 AGENTS.md 与分支状态
├── filesystem/
│   ├── encoding.go            # UTF-8 / UTF-16LE / GB2312 / GBK / GB18030 检测、LF/CRLF 保真写回
│   ├── edit_matchers.go       # ZCode 8 级 findEditMatch + preserveQuoteStyle
│   ├── apply_patch.go         # *** Begin Patch 解析、全文件预校验事务与原子应用
│   ├── search_rg.go           # Glob（fd 优先）/ Grep（rg 优先）+ .gitignore Go 降级
│   └── filesystem.go          # 复用路径锁与 atomicWrite
└── mcpserver/
    ├── server.go              # 替换 ZCode 级 instructions、注册新工具、run 关闭 EscapeHTML
    ├── coding_tools.go        # Read / Write / Edit / ApplyPatch / Bash / TaskOutput / TaskStop / Glob / Grep 注册与纯文本返回
    └── normalize.go           # 宽容输入反序列化归一化
```

### 分阶段实施与验收标准

1. **Phase 1：读写改核心闭环（立竿见影）**
   - 实现 `internal/harness/{session,read_state,result_budget}.go`；
   - 实现 `internal/filesystem/{encoding,edit_matchers,apply_patch}.go`；
   - 在 `mcpserver` 注册 `Read` / `Edit` / `Write` / `ApplyPatch`，替换 `instructions`，关闭 `run` 的 `EscapeHTML`；
   - **验收**：覆盖 UTF-8/GBK、LF/CRLF、8 级 matcher 命中与歧义拒绝、read-before-edit、stale 拒绝、`ApplyPatch` 失败全回滚单元测试。
2. **Phase 2：Shell 持久 CWD、后台任务与高速搜索**
   - 实现 `internal/harness/shell.go` 与 `internal/filesystem/search_rg.go`；
   - 注册 `Bash` / `TaskOutput` / `TaskStop` / `Glob` / `Grep` 及输入归一化层；
   - **验收**：验证 `Bash("cd subdir")` 后下一次 `Bash("pwd")` 与 `Read("relative.go")` 正确继承 `cwd`；验证 >30KB 成功输出自动落盘 + 失败输出保留头尾各 5K 字符；验证 `Grep`/`Glob` 自动忽略 `.git` 与 `node_modules`。
3. **Phase 3：工作区自动感知与实机端到端验收**
   - 实现 `workspace_context.go` 与 `session(action='start', workspace=...)`；
   - 编译更新本机 `lrmcp.exe`，在真实仓库通过 Chat 宿主完整跑通 `Glob → Grep → Read → Edit/ApplyPatch → Bash(go test)` 全链路并校验 `/ui` 审计记录正常。
