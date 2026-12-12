# 连接与 OAuth

[English](connections.md) · **简体中文**

一个 `lrmcp` 进程管理一个 Runtime Host。所有 MCP 入口共享核心内建工具（`run` / `wait` / `session`、coding 工具与上游 MCP 工具）；能力工具、所有者注册的应用与工具过滤按网线和授权范围变化。它们共享进程会话、浏览器目标、文件提交协调、桌面控制以及内置 SQLite WAL + FTS5 审计流（`lrmcp ui` / `lrmcp audit`）。

## 选择传输与热插拔远端网线

```powershell
# 本地 MCP 客户端（配置 local.token 后自动拉起并附着后台独立 Daemon）
./lrmcp.exe serve --transport stdio

# 后台 Daemon 生命周期与状态
./lrmcp.exe start
./lrmcp.exe status
./lrmcp.exe stop

# 在运行中的 Daemon 上实时热插拔远端网线（0 重启、不中断本地会话）
./lrmcp.exe tunnel up openai --ttl 2h
./lrmcp.exe tunnel up cloudflare
./lrmcp.exe tunnel up http
./lrmcp.exe tunnel down openai
./lrmcp.exe tunnel down all

# 实时收窄远端网线权限边界（立即推送 tools/list_changed）
./lrmcp.exe grant remote openai --read-only
```

远端网线默认全部断开、零外网暴露；通过命令行或浏览器 `L` 扩展面板按需热插拔。OpenAI 网线自动建立私有回环源站，`http` 与 `cloudflare` 使用公开回环源站（`127.0.0.1:9316`），与所有本地 `stdio` 客户端共享同一个运行时内核。

每条网线独立管理生命周期：单条网线报错会记录在 `lrmcp status` 中，不影响本地客户端或其他在线网线。执行 `lrmcp stop`（或在前台 `lrmcp daemon` 按 `Ctrl+C`）优雅断开全部网线并关闭 Host。

## 凭据职责

| 凭据 | 使用者 | 权限 |
| --- | --- | --- |
| OpenAI Tunnel ID 与 API key | OpenAI 转发客户端 | 连接对应 OpenAI Tunnel |
| Cloudflare Tunnel token | `cloudflared` | 连接对应 Cloudflare Tunnel |
| HTTP Bearer token | Bearer 模式下的 MCP 客户端 | 调用完整运行时工具 |
| OAuth client ID 与 secret | 注册的 MCP 客户端授权流程 | 标识并认证该客户端 |
| 所有者批准密钥 | 授权页面上的机器操作者 | 批准请求的运行时访问 |
| OAuth 访问 token 与刷新 token | 已授权 MCP 客户端 | 调用或续期运行时访问 |
| Browser Bridge token | Chromium 扩展 | 将该 Profile 连接到本地 Bridge |

需要持久化的凭据保存在程序同目录。准备命令在本地生成 OAuth 凭据。妥善保护配置、生成的扩展设置、终端输出和移动存储。

## Gemini 配置

1. 创建 Cloudflare 管理的 Tunnel 和公开域名，例如 `mcp.example.com`。将整个域名路由到 loopback 源站，通常为 `http://127.0.0.1:9316`，使 MCP 路径和 OAuth 发现、授权、token 路径均可访问。
2. 在程序同目录的 `local-runtime-mcp.yaml` 中填写 `http.public_host` 与 `cloudflare.tunnel_token`。
3. 在 Gemini 自定义 MCP 连接窗口填写 `https://mcp.example.com/mcp`，展开附加设置，复制 Gemini 提供的 redirect URI。
4. 在本地注册准确地址：

   ```powershell
   ./lrmcp.exe setup oauth --client-name gemini --redirect-uri "https://<复制的回调域名>/<复制的回调路径>"
   ./lrmcp.exe setup oauth --client-name gemini --show
   ```

5. 将生成的 client ID 和 client secret 填入 Gemini 对应字段。保留所有者批准密钥用于授权确认。准备命令选择 `http.auth: oauth`，凭据保存在同目录配置。
6. 实时热插 Cloudflare 或同时挂载两条远端网线：

   ```powershell
   ./lrmcp.exe tunnel up cloudflare
   # 可选：./lrmcp.exe tunnel up openai
   ```

7. 继续客户端连接流程。在 Local Runtime 授权页面核对公开域名、注册客户端和访问范围，使用所有者批准密钥确认。浏览器经注册回调返回客户端应用，随后完成令牌交换和工具发现。
8. 确认客户端发现内建工具目录及所有者启用的注册能力。先验证只读版本查询、浏览器状态和文件元数据，再验证有副作用的操作。

### 单条 Cloudflare 隧道并发接入多个云端实例（与 OAuth 共存）

当多个云端并发工作节点共用同一条 Cloudflare Tunnel（`https://<public_host>/mcp`）时，可通过 `lrmcp setup remote-token` 在 `grants.remote.tokens` 下签发带独立标识与最小权限的命名 Bearer Token——即使 `http.auth` 为 `oauth`，两者也可安全共存（传统静态 `http.bearer_token` 仍严格保持拒绝）：

```powershell
./lrmcp.exe setup remote-token --id worker-1
./lrmcp.exe setup remote-token --id worker-ro --read-only
```

远端调用方携带 `Authorization: Bearer <token>` 与可选 `X-LRMCP-Agent: <实例标识>` 请求头，即可在 `lrmcp ui` 与 `lrmcp audit` 中按独立时间线实时观测每个并发节点的工作进展。

回调 URI 需要准确匹配，包括路径和查询参数。同一客户端需要多个允许回调时重复传入 `--redirect-uri`。再次为同名客户端执行准备命令会追加回调，保留已有凭据。客户端名称就是 client ID，默认为 `gemini`。注册和 `--show` 都会在本地显示该客户端的凭据。

本地协议测试验证 OAuth 实现。Gemini 实际验收还取决于当前 Host 集成、账户是否开放自定义应用、复制的回调和公网路由，应在真实客户端中确认这些条件。

## 授权生命周期

公开源站选择 Bearer 或 OAuth 模式。OAuth 使用 Authorization Code 流程、S256 PKCE、准确回调匹配、所有者批准和刷新 token 轮换。OpenAI 私有链路凭据在进程启动时生成，与公开认证独立。

OAuth 授权开放完整机器控制能力，权限等于运行 `lrmcp` 的账户。资源 ID 和桌面控制权在这套共享权限内协调任务；需要独立安全边界时使用不同操作系统账户或机器。

授权码与待批准请求仅驻留内存；已签发的 OAuth 授权家族、访问令牌与刷新令牌以 **SHA-256 摘要形式（零明文落盘）** 原子持久化在程序同目录的 `lrmcp-oauth-grants.json`（权限 `0600`），并采用 **30 天滑动不活跃有效期**——因此升级程序、重启电脑或重连 Cloudflare 隧道后，ChatGPT / Gemini 等云端客户端无需反复重新授权。修改 `owner_token`、轮换对应客户端的 `client_secret` 或删除 `lrmcp-oauth-grants.json` 即可立即作废对应持久化授权。注册客户端凭据与所有者批准密钥保留在便携 YAML 中。

## 跨 Provider 验收

使用一个经 OpenAI 连接的客户端和一个经 Cloudflare 连接的客户端验证同一个 Host。各工具单独调用，记录结果和时间。报告中隐去凭据、控制 token、截图和私密页面内容。

| 验收项 | 证据 |
| --- | --- |
| 同一个运行时 | 两端取得同一个程序版本，并发现相同的工具目录。 |
| 共享进程注册表 | A 创建带独特标记的短异步进程，只把 `session_id` 交给 B。B 用明确游标调用 `process_continue` 读取；A 仍能重读保留输出。 |
| 共享浏览器注册表 | 两端看到相同在线浏览器实例 ID，并能明确选择不同实例或已有标签页。 |
| 共享桌面协调 | A 用测试标签获取控制权；A 持有期间 B 获取得到 busy，状态显示 A 的标签；A 只释放自己的 token。 |
| 独立进程工作 | [双会话提示词](concurrency-acceptance.zh-CN.md)得到时间区间重叠、标记分别纯净、游标采集完整的进程输出。 |
| 原生图像结果 | 分别检查 image block 与结构化元数据；仅有 MIME 和尺寸不能证明 Host 已把像素交给模型。 |

跨客户端读取进程是有意证明共享注册表，并发协调与独立租户隔离属于不同验收。各客户端只清理自己创建的进程或取得的控制权。缺少浏览器 Profile 或图像路径不可访问时标记未覆盖。

## 多台机器

每台机器运行独立 Host，使用可以明确区分的连接身份和公网地址。进程会话、浏览器 Profile 与交互桌面属于对应机器。Cloudflare 同一 Tunnel 的 replicas 用于可互换的源站；不同机器具有独立资源 ID 时，使用独立 Tunnel 或明确路由。

## 远端任务与重试

HTTP、OpenAI 和 Cloudflare 连接每次默认最多等待 15 秒。可在现有配置的 `http` 节点设置 `remote_max_block_ms`，单位为毫秒。前台命令超时后继续在后台运行。用 `TaskOutput` 查询同一任务，避免重复启动命令。

- 默认只返回新增内容。传 `from_start: true` 可重新预览完整范围，长日志通过 `output_path` 读取。
- `block: false` 立即取样。任务运行但没有新输出时，`no_new_output` 为真，返回的末尾内容可能重复。
- `input` 写入进程标准输入。需要按回车时，在输入末尾添加换行符。
- 支持 SSE 的客户端可提供 MCP 进度令牌，每 5 秒接收一次进度通知。

OAuth 访问令牌有效期为 8 小时。同一客户端在轮转后 60 秒内重试旧刷新令牌，可取回同一组凭据。重试缓存只保存在内存中。超过宽限期或服务重启后重放已用令牌会撤销该授权链。

升级前备份审计数据库。首次启动会将旧版文件检查点转换为 BLAKE2b-256 摘要，保留编码、换行和部分读取状态。回滚旧版时需同步恢复旧版数据库。审计按 32 条或 100 毫秒批量提交，队列满时可能丢弃审计事件。正常退出会等待队列排空。

## 工具并发和任务恢复

同一会话可以同时等待多个后台进程、读文件和提交编辑。同一路径的编辑在提交时串行复核文件版本。并行命令请显式传 `cwd`，以免依赖其他命令完成的先后顺序。工具保持原名。

| 调用 | 用途 |
|---|---|
| `Bash(command="python -q", tty=true, yield_time_ms=500)` | 在 PTY 内启动交互程序。指定尺寸时同时提供 `columns` 和 `rows` |
| `TaskOutput(list=true)` | 找回同一会话的后台任务 ID、描述、工作目录、状态和日志路径 |
| `TaskOutput(task_id="…", wait_for="output", cursor=0)` | 已有输出立即返回，否则等待输出、退出或超时。下一次传返回的 `next_cursor` |
| `TaskOutput(task_id="…", until_regex="Epoch 10")` | 在新日志中等待匹配。正则以 64 KiB 窗口、1 KiB 重叠扫描，适合局部模式 |
| `TaskOutput(task_ids=["…","…"], wait_for="any_completed")` | 任一任务结束或超时时获取各任务快照 |
| `TaskOutput(task_id="…", input="print(42)\r", wait_for="output")` | 将输入直接送入现有终端。管道通常使用换行符，终端通常使用回车符 |
| `TaskOutput(task_id="…", interrupt=true)` | 向 PTY 发送 Ctrl+C。管道进程可用 TaskStop |
| `TaskOutput(task_id="…", eof=true)` | 关闭管道输入或向 PTY 发送 Ctrl+D，终端的解释方式取决于平台及程序 |

省略 `cursor` 时沿用自动推进的任务读偏移。显式游标以日志字节为单位，不会改变自动偏移，适合并发消费者。截断预览后游标指向本次快照末尾，完整数据仍在 `output_path`。进程在远端 HTTP 请求断开后继续执行。恢复范围是同一守护进程、同一会话，重启不会恢复进程。任务完成后，下一次符合条件的 Read、Bash、Grep 或 Glob 可附带一次通知。已读取终态的任务不再提示。通知不主动唤醒客户端。相同命令仍会执行，响应中提示启动时发现的同类运行任务。

## Read 与输出预算

- `tail` 读取最后 N 行，不能与 `offset`、`limit` 同用。大文件尾读从末尾逆向定位，`tail+1` 表示返回范围内的相对行号。`if_changed=true` 可复用相同视图。大文件的范围预览不授予整文件覆盖资格。
- 前台 Bash 的简单单文件 cat、head、tail、sed -n 和 Get-Content 读取，只有输出与文件视图相符才登记。部分视图只用于可验证的单次精确编辑。发生外部修改时仍须重新 Read。
- PDF 用 `pages="1-3"` 选择连续的 1 至 8 页，默认第一页。需要当前 Python 的隔离环境可以导入 PyMuPDF。视频用 `start_sec`、`end_sec` 和 `frames` 选择时间范围及 1 至 12 个等距采样帧，默认 6 帧，需要 ffprobe 和 ffmpeg。返回 JPEG 拼图及文本信息。
- 可为 Read、Bash、TaskOutput、Glob、Grep、run、wait 指定 `max_output_tokens`。文本估算采用 ZCode 的 `estimateTokens`，取 UTF-16 单元数加 U+4E00 至 U+9FFF 字符数，再除以 3 向上取整。TaskOutput 对输出正文分配预算，JSON 元数据另计。图像与模型实际计费不在此估算范围内。

## 观测与报告

新版启动后，在运行目录执行以下命令。也可以通过 `--db` 指定已有数据库。

```powershell
.\lrmcp.exe audit performance --since 24h --client gemini
```

报告按客户端和工具汇总调用数、错误、取消、重复、峰值、P50/P95/P99。详细记录位于 `runtime_observations`，通过 `trace_id` 和明细里的 `event_id` 与原审计事件关联。常规清理每 6 小时执行，保留最近 14 天且最多 10 万条观测。系统样本约每 30 秒一条。网络观测只在本机 tailscale 命令可用、Funnel 对应当前监听地址时启用，仅记录代理错误类别和时间。网络时间关联不能证明某次请求失败。HTTP 写入完成也不证明 Gemini 使用了结果。旧版事件没有这些字段，首次升级后报告从新请求开始累计。
