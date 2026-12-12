# Local Runtime MCP (`lrmcp`) 彻底优化方案

> 生成日期：2026-12-12  
> 代码核查基线：`E:\code\local-runtime-mcp`（已逐一核对 `coding_tools.go`、`coding_shell.go`、`coding_patch.go`、`coding_search.go`、`coding_checkpoint.go`、`coding_skills.go`、`result_budget.go`、`server.go`、`filesystem/{apply_patch,coding_text}.go`、`audit/{store,checkpoints}.go`、`transport/http.go`、`oauth/oauth.go`）  
> 目标：根治远端 HTTP/Tailscale Funnel 链路频繁连接中断与高延迟卡顿，同时吸收 **Codex**（`unified_exec` / `write_stdin`、Head+Tail 截断）与 **ZCode**（轻量 `read-file-state`、高信息量反馈）的 Harness 设计，全面提升 Gemini 在本机开发场景下的稳定性与编码能力。

---

## 一、诊断基线与实证数据（2026-12-12 72h 实测）

基于 `lrmcp-audit.db`（72h 内 `http` 链路共 **9,726 次**工具调用：Gemini 6,707 次、ChatGPT 3,019 次）、Tailscale Funnel 服务日志及 Windows 系统事件日志的交叉分析：

| 指标 | Gemini (`http`) | ChatGPT (`http`) | 暴露的核心问题 |
| :--- | :---: | :---: | :--- |
| 总调用 / 总错误率 | 6,707 / **2.9%** (194) | 3,019 / **0.7%** (21) | Gemini 失败率是 ChatGPT 的 4.1 倍 |
| `TaskOutput` p50 / p95 | **35,003ms / 50,070ms** | 17ms / 323ms | 70.8% 超过 20s，38.3% 超过 40s，反复撞云端网关超时 |
| `Bash` ≥20s / ≥40s 次数（48h） | 304 次 / 134 次 | 25 次 / 8 次 | 远端链路无单次阻塞硬上限，模型显式传 45s–90s |
| `ApplyPatch` 失败率 | **24.7%** (19/77) | 1.9% (2/106) | `parsePatch` 把 `@@ -L,N +L,N @@` 当字面上下文行搜索 |
| `Edit` 失败主因 | 22/30 为 Stale 冲突 | 0 次 | 外部修改后仅返回裸错误，迫使模型盲读重试 |
| `Skill` 调用次数 | **4 次** (0.06%) | 0 次 | Gemini 延迟加载工具，展开前看不到 56 个本地 Skill |
| 非阻塞/只读异常卡顿 | `Read` 6–12s、`TaskOutput(block=false)` 16–27s、`TaskOutput(45s)` 卡 **93.9s** | 同上 | `Read` 全程持有 `s.mu` 锁 + 同步单连接 SQLite（243MB / 43MB Checkpoints）叠加本机内存分页抖动 |
| 网络与系统侧 | Tailscale `proxy error: context canceled` 多次；Wi-Fi 24h 重协商 36–39 次；48h 虚拟内存耗尽 5 次 | 同上 | 网关超时 + 本机 16GB RAM 分页抖动 + OAuth 严格单次轮转风险 |

---

## 二、核心设计原则与明确红线

1. **红线（不可妥协）**：**完整保留 `Edit` / `Write` 的 `Read-before-Edit/Write` 与 `Stale`（外部修改检测）硬拒绝守卫**。在 Gemini、ChatGPT、ZCode 与本地脚本并行操作同一仓库时，这是防止静默覆盖的底线；优化方向是“**用 SHA-256 替代 43MB 整文存储 + 报错时直接提供差异上下文**”，而非拆除守卫。
2. **热路径零阻塞**：工具执行热路径不持有跨 I/O 的会话全局锁，不等待 SQLite 磁盘写入。
3. **远端网关友好**：单次 HTTP 请求绝不长时间静默挂起，长任务走“短阻塞 + 增量尾部反馈”模式。
4. **模型容错优先**：针对 72h 实测中 Gemini 暴露的真实摩擦点（unified diff 行号头、仅看开头 2KB、裸 `exit status`、延迟加载 Skill 不可见）逐一精确修复。

---

## 三、完整优化方案（四大模块 · 11 项改造）

### 模块 A：并发性能与连接稳定性（根治断连与 10–90s 卡顿）

#### A1. 解除 `Read` / `Write` / `Edit` 的跨 I/O 全局会话锁
- **现有代码定位**：
  - `internal/mcpserver/coding_tools.go:124-125`：`Read` 入口直接 `s.mu.Lock(); defer s.mu.Unlock()`，全程包住 `os.ReadFile`、`DecodeCodingText` 与 `s.rememberFile`（同步写 SQLite）。并行发出的多个 `Read` 在进程内完全串行排队。
  - `internal/mcpserver/coding_tools.go:204,256`：`Write`/`Edit` 同样跨整个磁盘 I/O 与 `CommitCodingText` 持有 `s.mu.Lock()`，而 `filesystem.Service` 内部已有按路径细粒度的 `s.acquire(ctx, resolved)` 锁（`internal/filesystem/coding_text.go:99`）。
- **改造方案**：
  - `s.mu` 缩窄为仅保护 `s.cwd` 读取与 `s.files` 内存 map 的微秒级读写临界区。
  - `os.ReadFile`、编解码、行号格式化及 `fs.CommitCodingTextHash` 全部在 `s.mu` 锁外执行，充分利用 `filesystem.Service` 的按路径锁实现跨文件真并发。

#### A2. Audit 写入全异步化 + `runtime_checkpoints` 轻量 SHA-256 化
- **现有代码定位**：
  - `internal/audit/store.go:201` 使用 `db.SetMaxOpenConns(1)` 单连接 SQLite，`StartTool`（第 477 行）、`FinishTool`（第 555 行）与 `PutCheckpoint`（`internal/audit/checkpoints.go:17`）全部在工具热路径同步阻塞。
  - `internal/mcpserver/coding_checkpoint.go:10-14` 的 `fileCheckpoint` 把完整 `Raw []byte` 写入 SQLite（已膨胀至 **43 MB**，单条日志达 5.3 MB）；`coding_tools.go:185,241,289` 与 `coding_patch.go:62` 每次读/写/改都会触发全量序列化落盘。
- **改造方案**：
  - **异步 Audit 写队列**：在 `audit.Store` 中引入有界缓冲通道（容量 `2048`）+ 后台批量事务 worker（每 100ms 或攒够 32 条合并 `BEGIN/COMMIT`）。`StartTool` / `FinishTool` 在内存分配递增 ID 并异步投递，热路径 **0ms 等待 SQLite**；队列满时丢弃审计而非阻塞工具。
  - **轻量 `fileCheckpoint` + `CommitCodingTextHash`（对齐 ZCode `read-file-state.ts`）**：
    - `fileCheckpoint` 改为仅存 `{SHA256 [32]byte, Size int64, ModTimeUnixNano int64, Format TextFormat, Partial bool}`（单条 <200 字节，43 MB → <200 KB），兼容反序列化旧版含 `Raw` 的记录并自动升级。
    - 在 `internal/filesystem/coding_text.go` 新增 `CommitCodingTextHash(ctx, path string, expectedSHA256 *[32]byte, updated []byte) error`：在原有 `s.acquire(ctx, resolved)` 路径锁内读取当前文件并校验 `sha256.Sum256(current) == *expectedSHA256`（`expectedSHA256 == nil` 要求文件不存在），保持 **100% 字节级精确的 Stale 守卫**。
    - `Edit`（`coding_tools.go:272`）改为从磁盘读取当前字节 → 校验 `sha256.Sum256(current) == rec.sha256` → 解码并执行 `FindEditMatch` → 调用 `CommitCodingTextHash` 落盘；`Write` 与 `ApplyPatch`（`coding_patch.go:62`）同步改为写入 `SHA256`。
    - 仅在进程内存中用有界 LRU（如上限 64 个、单文件 ≤256 KB）保留最近 `Read`/`Edit` 的 `raw` 副本，专供 C2 生成 Stale 差异摘要，绝不落盘。
    - `PutCheckpoint` 同样走异步/去重写入（若同一 `(namespace, key)` 内容未变则跳过 SQLite 写），启动迁移时清理历史超大 `runtime_checkpoints` 并执行 `PRAGMA incremental_vacuum`。

#### A3. 远端 HTTP 链路阻塞时间硬封顶 + MCP Progress 心跳
- **现有代码定位**：
  - `internal/mcpserver/coding_shell.go:369-375`：`Bash` 远端默认 15s，但显式 `in.Timeout` 允许高达 `600000ms` 且未对远端链路钳制。
  - `internal/mcpserver/coding_shell.go:568-575`：`TaskOutput` 默认硬编码 `ms = 30000`（未区分远端链路），且显式 `in.Timeout` 允许高达 `600000ms`。
  - `internal/transport/http.go:118-124`：当前 `StreamableHTTPOptions` 使用 `Stateless: true, JSONResponse: true, PropagateRequestCancellation: true`，网关一旦超时就会触发 `ctx.Done()`。
- **改造方案**：
  - 定义远端单次阻塞硬上限 `remoteMaxBlockMS = 15000`（支持配置文件覆盖）。
  - 当 `isRemoteShellWire(wire)` 为真时：
    - `Bash` 的前台等待上限钳制为 `min(timeout, 15000)`；超时转后台时，除返回 `task_id` 与 `output_path` 外，附带已产生的最新尾部输出预览。
    - `TaskOutput` 默认超时改为 `15000ms`（本地仍为 `30000ms`），且 `block=true` 时钳制 `ms = min(ms, 15000)`；若发生钳制，在返回 JSON 中标注 `wait_capped_ms: 15000`。
  - **MCP `notifications/progress` 心跳**：在 `Bash` / `TaskOutput` / `wait` 阻塞循环中，若 `req.Params.GetProgressToken() != nil`，每 5s 调用 `req.Session.NotifyProgress` 发送已运行秒数与输出字节数，兼容支持进度续期的客户端。

#### A4. OAuth `refresh_token` 60 秒幂等宽限期与长效 Access Token
- **现有代码定位**：`internal/oauth/oauth.go:33` 中 `accessLifetime = time.Hour`；第 `511-517` 行一旦 `refresh.used == true` 立即 `s.revokeFamily(refresh.family)` 吊销整条授权链。
- **改造方案**：
  - `accessLifetime` 调整为 `8 * time.Hour`（大幅降低刷新频率）。
  - 为刚轮转过的 `refreshGrant` 在内存中保留 60 秒宽限缓存（记录 `usedAt` 及当次签发的 `(access, nextRefresh)`）：60 秒内同一 `clientID` 重放同一旧 `refresh_token` 时直接幂等返回该对新 token 而不吊销 family；超过 60 秒再重放仍按原逻辑吊销。

---

### 模块 B：Shell 与长任务执行（对齐 Codex `unified_exec`）

#### B1. `TaskOutput` 升级为“增量 Delta + 尾部优先”读取
- **现有代码定位**：`internal/mcpserver/coding_shell.go:23-30, 168-197, 219-251` 中，`codingTask` 无读取偏移追踪，`taskSnapshot` 超 30KB 时仅返回 `Preview (first 2.0KB)`，运行中长任务完全看不到尾部最新日志。
- **改造方案**：
  - 在 `codingTask` 增加 `startedAt time.Time`、`readOffset int64`（受 task 独立小锁保护）。
  - `taskOutputInput` 增加可选字段：`TailBytes int`（默认 `8192`）、`FromStart bool`（默认 `false`）、`Input string`（交互式 stdin，见 B3）。
  - 默认读取逻辑：
    - 从 `readOffset` 读取新增字节并推进 `readOffset`；
    - 新增内容超过 10KB 时，采用 **Head 2KB + 省略统计 + Tail 8KB** 截断；
    - 无新增输出且仍在运行时，返回最近 1KB 尾部快照并标注 `no_new_output: true`；
    - 返回 JSON 增加 `elapsed_sec`、`bytes_total`、`bytes_delta`、`output_path`，让模型清晰判断进展，彻底消除 20–37 次盲目轮询。

#### B2. 全工具统一 Codex 式 Head+Tail 截断
- **现有代码定位**：
  - `internal/mcpserver/coding_shell.go:229-239`（`taskSnapshot`）与 `internal/mcpserver/result_budget.go:78-88`（`persistResult`）目前都是**只保留开头 2.0KB**，丢弃尾部报错栈与汇总。
  - `result_budget.go:91-103` 已有 `truncateMiddleWithPath`，但仅在 `call.IsError` 时启用。
- **改造方案**：
  - 改造 `persistResult` 与 `taskSnapshot`：超 30KB 落盘后，预览改为 **Head 2KB + `... [N bytes omitted] ...` + Tail 6KB** + `Full output saved to: <path>`，同时兼顾命令头上下文与末尾核心结论/报错栈。

#### B3. `TaskOutput` 支持向运行中后台任务写 `stdin`
- **现有代码定位**：`coding_shell.go:466-498` 的后台协程循环调用 `m.process.Continue(..., YieldTimeMS: 1000)`，尚未接入 `ContinueOptions.Input`；`internal/process/process.go` 底层已支持 stdin 写入。
- **改造方案**：
  - 在 `codingTask` 增加 `inputCh chan string`；`TaskOutput` 收到非空 `Input` 时投递到后台协程，通过 `ContinueOptions{SessionID: ..., Input: text, YieldTimeMS: ...}` 写入进程 stdin 并等待增量输出返回，实现 Codex `write_stdin` 同等交互能力。

---

### 模块 C：文件编辑与代码质量增强（守住 Read/Stale 红线）

#### C1. `ApplyPatch` 升级为全格式兼容引擎（把 24.7% 失败率打到 <2%）
- **现有代码定位**：
  - `internal/filesystem/apply_patch.go:125-160` 的 `patchFind` **已经具备** 4 级归一化匹配（精确 / `TrimRight` / `TrimSpace` / `patchNormalize`）。
  - 真正的失败根因在 `parsePatch` 第 `35` 行（强制首尾 `*** Begin Patch` / `*** End Patch`）与第 `84` 行（`h := patchHunk{context: strings.TrimSpace(lines[i][2:])}` 直接把 `@@ -47,13 +47,17 @@` 当成字面文本去 `applyHunks:177` 搜索），以及 `applyHunks:179,195` 失败时只吐一句裸错误。
- **改造方案**：
  - 在 `patchHunk` 新增 `hintLine int`（1-based 旧文件行号提示）。
  - 解析 `@@` 头时用正则 `^@@\s+-(\d+)(?:,\d+)?\s+\+(\d+)(?:,\d+)?\s+@@(?:\s*(.*))?$`：
    - 命中标准 unified diff 行号头时，记录 `hintLine` 并将尾部可选函数签名作为软上下文（不把 `-47,13 +47,17 @@` 当字面文本搜）；
    - `applyHunks` 搜索时若 `hintLine > 0`，先在 `[max(cursor, hintLine-30), ...]` 窗口优先匹配，未命中再从 `cursor` 全文回退搜索。
  - 容忍单文件 patch 省略 `*** Begin Patch` / `*** End Patch`（当首行是 `*** Update File:`/`*** Add File:`/`*** Delete File:` 时自动包装），并忽略紧跟在 `*** Update File:` 后的标准 `--- a/...` / `+++ b/...` 冗余头。
  - **可操作失败反馈**：`hunk context not found` 或 `hunk lines were not found` 时，在错误文本中直接附带 `hintLine`（或最相似首行）附近 **±8 行带行号的真实文件片段**，让模型下一轮一次命中。

#### C2. 保留 Read/Stale 守卫，增强 Stale 冲突反馈 + `Edit` 批量 `edits[]`
- **现有代码定位**：`internal/mcpserver/coding_tools.go:250-298` 中，`Edit` 每次只能替换一处，且遇到外部修改只返回 `<tool_use_error>file has been modified since read</tool_use_error>`。
- **改造方案**：
  - **严格保留守卫**：未 `Read` 禁止 `Edit`/`Write` 覆盖；磁盘 `SHA256` 与记录不符时继续硬拒绝写入。
  - **高信息量 Stale 报错**：拒绝时，若进程内存 LRU 缓存命中了上次读取的 `raw` 副本（≤256KB），计算一份精简变更摘要（最多 40 行变更区间 / 局部 diff）附在报错末尾，明确告知模型外部改了哪些行，再提示 `Read` 校准后重试。
  - **单次原子多点编辑**：在 `codingEditInput` 新增可选字段 `Edits []singleEdit`（每项含 `old_string`、`new_string`、`replace_all`），保持现有单处参数完全向后兼容；在同一次 Read/Stale 校验下按序验证全部修改、全部命中后原子调用 `CommitCodingTextHash` 落盘，任一失败则整批回滚并指出具体失败项索引。

#### C3. 编辑后极速内联语法诊断（Post-Edit Diagnostics）
- **现有代码定位**：`Edit` / `ApplyPatch` / `Write` 成功落盘后只返回固定成功文案，语法错误要等到后续跑 `Bash` 测试才暴露。
- **改造方案**：
  - 新增 `internal/mcpserver/diagnostics.go`，在 `Edit`/`ApplyPatch`/`Write` 落盘成功后对支持的后缀执行 **<100ms 预算**的纯语法校验（无副作用、超时静默跳过）：
    - `.json`：Go 原生 `encoding/json`（<1ms，精确到行列号）；
    - `.go`：Go 原生 `go/parser.ParseFile`（<2ms）；
    - `.py`：可选调用本机 Python `ast.parse`（100ms 超时）。
  - 无错误时零额外输出；有语法错误时在成功返回末尾追加 `<diagnostics>Syntax error in <path>: line N: ...</diagnostics>`，让模型当轮立即自修。

---

### 模块 D：搜索容错与 Skill 发现

#### D1. `Grep` / `Glob` 真实错误透传与字面搜索降级
- **现有代码定位**：
  - `internal/mcpserver/coding_search.go:70-75`：`Glob` 调用 `fd` 时直接 `return codingResult("", err)`，未提取 `exit.Stderr`，导致路径不存在时只返回裸 `exit status 1`。
  - `internal/mcpserver/coding_search.go:201-212`：`Grep` 虽然检查了 `exit.Stderr`，但未做路径预检，且缺少 `fixed_strings` 参数，正则语法错时模型常反复重试。
- **改造方案**：
  - `Glob` 与 `Grep` 执行前先 `os.Stat(searchPath)`，路径不存在时直接返回清晰路径错误；
  - `Glob` 统一提取 `exit.Stderr` 文本，杜绝裸 `exit status 1`；
  - `Grep` 新增 `fixed_strings: bool`（对应 `rg -F`）；当 `rg` 返回正则解析错误时在报错末尾追加提示“若要按字面匹配，请传 `fixed_strings: true`”。

#### D2. `server.instructions` 前置核心高频 Skill 索引
- **现有代码定位**：`internal/mcpserver/server.go:26-46, 133-136` 使用静态 `const instructions`；`coding_skills.go:118-137` 把全部 56 个 skill 列表放在 `Skill` 工具描述里，导致 Gemini 延迟加载展开 `Skill` 前完全看不到 skill 清单。
- **改造方案**：
  - 将 `server.go` 的 `instructions` 改为在 `NewManaged` 中动态拼装，追加一个紧凑的 `# Core Local Skills` 小节（按配置白名单或精选前 8–10 个高频 skill 的 `name: 简短触发场景`，总计 <600 字节，明确包含 `codex-subagent` 等），让模型在未展开 `Skill` 前即可识别何时该调用。

---

## 四、配套本机环境建议（非代码层）

1. **缓解 16GB 内存分页抖动**：避免同时运行 `UnrealEditor.exe` + 本地 `llama-server.exe` + 大内存 Python 实验脚本；页面文件固定在最快 NVMe SSD 并预留足够余量。
2. **抑制 Intel Wi-Fi 频繁重协商**：设备管理器关闭 Intel 无线网卡节电模式、调低“漫游主动性”（或改用有线网），减少 `WLAN-AutoConfig 11004/11005` 引发的高频瞬断。
3. **清理闲置后台隧道**：当前公网入口走 Tailscale Funnel（`127.0.0.1:9316`），若 `cloudflared` 服务不再使用可停用。

---

## 五、分阶段实施路线与验收标准

| 阶段 | 包含改造项 | 涉及主要文件 | 核心验收指标 |
| :--- | :--- | :--- | :--- |
| **Phase 1（止血与架构根治）** | **A1** 无锁 `Read`/细粒度锁、**A2** 异步 Audit + SHA-256 Checkpoint + `CommitCodingTextHash`、**A3** 远端 15s 硬封顶 + Progress 心跳、**A4** OAuth 60s 宽限期 & 8h Token、**B1/B2** `TaskOutput` 增量尾部 & 全工具 Head+Tail | `coding_tools.go`, `coding_checkpoint.go`, `coding_patch.go`, `coding_shell.go`, `result_budget.go`, `filesystem/coding_text.go`, `audit/store.go`, `audit/checkpoints.go`, `oauth/oauth.go` | 1. 远端 `TaskOutput`/`Bash` 0 次超过 20s；<br>2. `TaskOutput(block=false)` p95 < 100ms；<br>3. `runtime_checkpoints` 体积从 43MB 降至 <1MB；<br>4. Tailscale `proxy error: context canceled` 归零 |
| **Phase 2（编码能力拉升）** | **C1** 全格式 `ApplyPatch` + 失败上下文、**C2** Stale 差异摘要 + `Edit` 批量 `edits[]`（严格保留 Read/Stale 守卫）、**D1** `Grep`/`Glob` 错误透传 & `fixed_strings` | `filesystem/apply_patch.go`, `coding_tools.go`, `coding_search.go` | 1. Gemini `ApplyPatch` 失败率从 24.7% 降至 <3%；<br>2. `Grep`/`Glob` 0 次裸 `exit status 1/2`；<br>3. Read-before-Edit/Write 与 Stale 守卫单测 100% 通过 |
| **Phase 3（进阶增强）** | **B3** `TaskOutput` 交互式 `stdin`、**C3** 编辑后内联语法诊断（Go/JSON/Python）、**D2** `instructions` 高频 Skill 索引 | `coding_shell.go`, `diagnostics.go`, `server.go`, `coding_skills.go` | 1. JSON/Go/Python 语法错当轮即报；<br>2. 交互式命令行可通过 `TaskOutput(input=...)` 驱动；<br>3. 高频 Skill 能被 Gemini 主动触发 |

> **部署提醒**：替换运行中的 `lrmcp.exe` 时，先在仓库编译 `lrmcp.new.exe`，再由本机 `pwsh` 停止旧进程、替换二进制并重启 `lrmcp.exe daemon`，切勿在活跃 MCP 会话内部自杀进程。
