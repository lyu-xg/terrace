<div align="center">
  <img src="static/icons/icon.svg" alt="Terrace logo" width="68" height="68" />
  <h1>Terrace</h1>
  <p><strong>在本地优先的单个浏览器工作台中，用并行 Git worktree 编排你常用的 Agent Harness。</strong></p>
  <p>
    <a href="https://github.com/lyu-xg/terrace/actions/workflows/ci.yml"><img src="https://github.com/lyu-xg/terrace/actions/workflows/ci.yml/badge.svg" alt="CI" /></a>
    <a href="go.mod"><img src="https://img.shields.io/badge/Go-1.26-2E6F5E?style=flat" alt="Go 1.26" /></a>
    <a href="LICENSE"><img src="https://img.shields.io/badge/License-MIT-52525b?style=flat" alt="MIT License" /></a>
  </p>
  <p><a href="README.md">English</a> · <strong>简体中文</strong></p>
  <p>
    <a href="#快速开始">快速开始</a> ·
    <a href="#为什么用-terrace">为什么用 Terrace</a> ·
    <a href="#工作区一览">工作区一览</a> ·
    <a href="#headless-cli-terrace-exec">Headless CLI</a> ·
    <a href="#信任模型与部署">部署与安全</a> ·
    <a href="#供应商条款与凭据">供应商条款</a> ·
    <a href="#与其他工具的对比与常见问题">对比与 FAQ</a> ·
    <a href="#架构">架构</a>
  </p>
</div>

<br />

![Terrace 实时工作流：Coordinator 将任务委派给并行 Git worktree Worker、分栏 Diff 与运行时查看，以及供应商配额节奏监控](docs/terrace-demo.webp)

<p align="center"><sub>Coordinator 将任务拆解给并行 Git worktree Worker，流式展示实时执行轨迹，在浏览器中审阅分支 Diff，并跟踪供应商配额节奏。当前开箱原生支持 Claude Code、Codex 与 Pi，不锁死单一工具。</sub></p>

## 为什么用 Terrace

同时驱动多个本地编码 Agent CLI 并行工作时，开发者的重心会从逐行盯改代码转向**「Agent 牧」**。你常用的 Agent Harness 已经把工具循环与上下文管理打磨得很完善，Terrace 不重造 Harness，只补上多 Agent 并行协作缺的那几块：用独立 Git worktree 隔开分支防止互踩，交由 Coordinator 派发并跟进任务，在回合进行中通过原生 Steer 随时纠偏，并在浏览器里审阅 Diff、完成合入。整个系统打包为单个 Go 二进制文件（内置 Web UI、SQLite/FTS5 存储、worktree 管理与 Unix socket MCP hub），直接调用本机已安装的编码 Agent CLI，并使用你自己的 API Key 或经授权的供应商凭据。

- **单个静态 Go 二进制文件。** 无需 Node 运行时、Docker 套件或外部数据库。执行 `./terrace serve`，打开 `http://127.0.0.1:8088/` 即可使用。
- **不绑定单一 CLI。** 在同一项目中自由混用**你常用的 Agent Harness**——当前开箱原生支持 Claude Code、OpenAI Codex 与 Pi（见[受支持的 CLI](#快速开始)），不锁死单一工具，支持直连模型 API、商业云、OpenRouter、Ollama 或自定义端点。按线程独立指定运行时、模型与 Effort，也可为项目配置默认的 Coordinator 和 Worker 组合。
- **真正的 Git worktree 隔离。** 每个编码 Worker 都在独立分支（`terrace/<slug>-<short-id>`）与检出目录中工作，支持可选的初始化钩子、分栏审阅（含统一 Diff 视图）、行内评审批注与一键合入（Land）。
- **原生回合内 Steer 与 Detached Turns。** 所有主驱动均通过各本地编码 Agent CLI 的结构化协议支持在回合执行中原地 Steer（并在 CLI 支持时提供原生图片输入、实时 delta 流式输出与在线 Token 统计），不支持回合内 Steer 的可选驱动则优雅降级为取消并重启。可实时追踪执行轨迹（回合结束后自动折叠）、通过 **Queue** 排队追加指令，并可启用独立回合守护进程（`TERRACE_DETACHED_TURNS=1`），让活跃回合跨服务重启继续运行。
- **适合随时巡检的移动端 PWA。** 可安装到 iOS 或 Android 主屏幕，左滑任意消息块即可引用回复，随时审阅 Worker Diff，并在 **Needs your input** 中处理待决审批。
- **用量账本与供应商配额节奏同屏呈现。** 打开 **Usage** 或输入 `/usage`，即可将已记录的回合数、Token 总量与配额重置倒计时及周期消耗节奏（`Under pace`、`On pace`、`Ahead of pace`）并排对照（适用于暴露本地配额窗口的受支持 CLI）。

## 工作区一览

### Coordinator 与并行 Worker

紧凑的单行线程标题栏（桌面端 44 px、移动端 46 px）在分栏的 Coordinator 与 Worker 面板间齐平对齐；底部一条可收起的 30 px Git 状态栏汇总分支状态、diffstat、检查结果、行内 Diff 审阅与合入操作。你可以随时切换当前线程的运行时与 Effort，在附件上传期间立即查看本地图片缩略图与文件标签（支持取消与重试），并在 Project Library 中直接内联预览图片，配合共享的 Project Memory、Quick Jump（`Ctrl/⌘+K`）与工作区文件预览（`Ctrl/⌘+P`）协同工作。

![Terrace 桌面工作区：在示例项目中并排展示 Coordinator 与 Worker 对话](docs/terrace-workspace.png)

### 移动端 PWA

通过带身份认证的反向代理，在手机上使用同一套工作区——可直接用下方的 [Tailscale Serve 3 行配方](#使用-tailscale-serve-快速搭建单人手机-pwa)，或使用 [Caddy + SSO 部署](#信任模型与部署)。左滑任意助手回复块即可引用回复，随时核对 Worker 的提交 diffstat、合入分支，或查看配额窗口状态。

![Terrace 移动端 PWA：展示 Coordinator 左滑引用回复、Worker Git Diff 与合入控制，以及响应式供应商配额节奏](docs/terrace-mobile.png)

### 供应商配额节奏与本地用量账本

按驱动、模型与项目维度统计已记录的回合数、input/output/cache/thinking Token 用量及遥测覆盖率，并与供应商实时重置窗口并排对照。

![Terrace Usage 弹窗：使用示例数据展示供应商配额节奏与本地用量账本](docs/terrace-usage.png)

## 快速开始

> **60 秒本机试用：** 本机 `localhost` 访问无需 Docker、无需 Node/Electron、无需认证配置，也无需反向代理。

如需使用 worktree 功能，请先安装 Git；并在运行 Terrace 的操作系统账户下，用你自己的 API Key 或经授权的供应商凭据配置好至少一个受支持的 CLI。当本机仅安装了一个受支持 CLI 时，Terrace 会自动选用。

| 运行时 | 可执行文件 | 路径覆盖变量 | 说明 |
| --- | --- | --- | --- |
| Claude Code | `claude` | `CLAUDE_BIN` | 主驱动（`stream-json` 原生 Steer 与 Base64 图片输入）；配置 API Key 或商业云凭据（Bedrock、Vertex AI、Foundry） |
| OpenAI Codex | `codex` | `CODEX_BIN` | 主驱动（`app-server --stdio` 原生 Steer、实时流式输出与在线 Token 统计）；配置 OpenAI API 或经授权的供应商凭据 |
| Pi | `pi` | `PI_BIN` | 主驱动（`--mode rpc` 原生 Steer）；配置模型供应商（OpenRouter、Anthropic、OpenAI、Ollama 等） |
| Antigravity | `agy` | `AGY_BIN` | 可选驱动（取消并重启的 Steer 降级方案）；仅在你的供应商协议与凭据允许的情况下启用 |

Terrace 会在 `~/.local/bin` 和 `PATH` 中查找可执行文件。在编排任何 CLI 之前，请先阅读[供应商条款与凭据](#供应商条款与凭据)。

### 一键安装（Linux 与 macOS）

```sh
curl -fsSL https://raw.githubusercontent.com/lyu-xg/terrace/main/install.sh | sh
```

安装脚本会自动识别 Linux/macOS（`amd64` / `arm64`），先对照 `SHA256SUMS.txt` 校验发布包 SHA256 再解压，并将 `terrace` 原子安装至 `~/.local/bin`。可通过 `TERRACE_VERSION` 与 `TERRACE_INSTALL_DIR` 指定版本或安装目录（例如 `TERRACE_VERSION=v1.0.1 TERRACE_INSTALL_DIR=/usr/local/bin sh`）。安装完成后执行：

```sh
terrace version
terrace serve
```

### 从 GitHub Releases 安装

从 [GitHub Releases](https://github.com/lyu-xg/terrace/releases) 下载对应架构的 Linux 或 macOS 预编译压缩包，解压后运行：

```sh
./terrace version
./terrace serve
```

### 从源码编译

需要满足 [go.mod](go.mod) 中声明的 Go 工具链版本。

```sh
git clone https://github.com/lyu-xg/terrace.git
cd terrace
CGO_ENABLED=0 go build ./cmd/terrace
./terrace serve
```

在浏览器中打开 [http://127.0.0.1:8088/](http://127.0.0.1:8088/)，创建一个指向本地 Git 仓库的项目，向 Coordinator 交代需求，让它将明确的子任务派发给 Worker。点击侧边栏中的 Worker 即可实时查看其 worktree 输出与 Diff；Worker 完成后，汇报结果会自动回传给 Coordinator。

## 在项目内使用多个 Coordinator

每个 Coordinator 在项目内都有唯一的寻址名，包括默认 Coordinator。可在线程菜单中选择[「编辑寻址名和职责」](docs/coordinator-directory-editor.webp)，改名后原名在该项目内保留。Coordinator 可调用 `list_coordinators` 查看本项目目录，也可传入项目 ID 或唯一的项目名查询其他项目。目录列出地址、职责、最近结束回合的摘要和时间，以及尚未关闭的 worker 数量和最近更新的三个标题。回合缺少耗时记录时，活动时间为 `null`。职责留空时，依次回退到所绑定的频道名称、项目描述和公开线程标题。协调者可用 `set_my_charter` 设置或清空自己的职责。项目描述为空时，其他项目会看到自动生成的简介，默认协调者也可用 `update_project_description` 填写。

点击 Coordinator 列表旁的 **+**，即可在同一项目中开一个平级会话。各 Coordinator 都能派工，共享项目 Memory 与 Library，各自接收名下 Worker 的报告。从侧边栏创建的 Worker 起初向默认 Coordinator 汇报，首次给它派工的 Coordinator 会自动成为其 owner。要接手已有归属的 Worker，新的 Coordinator 可在调用 `message_worker_thread` 时传入 `adopt: true`。

新增的 Coordinator 可以改名、归档、重新打开或删除。归档或删除前，需等名下运行中的 Worker 结束、处理待答请求，并完成报告投递及跨项目问答。删除后，原有 Worker 及其排队任务转归默认 Coordinator。修改项目运行设置时，默认 Coordinator 同步更新。平级会话的 driver、model 和 effort 仍与项目原设置全部一致时，也随之更新。`terrace exec` 省略 `--thread` 时使用默认 Coordinator，传入平级 Coordinator 的线程 ID 则进入该会话，并按其 Worker 的进展等待汇总。

升级已有实例前，请运行 `terrace backup-db`。数据库升级后如需回退旧二进制，请先恢复升级前的备份。

## 向协调者发消息

使用 `list_coordinators` 查找地址，再用 `message_coordinator(to, message, expect_reply)` 发送。项目内可直接使用寻址名，项目名指向该项目的默认协调者，限定地址或线程 ID 可指定具体协调者。提问会收到内部回复；设为 `expect_reply=false` 可只发通知。每个根请求下，每位发送方最多发送四次，整条请求链累计最多十六次。接收方仍按本项目的审批规则执行。 默认协调者处理收到的问题时，可调用 `forward_request(to, note?)` 将原问题转交给其他协调者，由接收方直接答复原提问方。转发成功后结束本回合；若目标被拒绝，可本地回答或改选目标。

接收方委派本项目的 Worker 或等待审批时，发件方会自动收到当前回合的答复（后续结果需要另发消息），如果用户中途改向（Steer），该回合会中断，发件方会收到中断回执。

## 聊天通道

可选的飞书 adapter 会把私聊、群内对机器人的 @ 提及，以及已参与话题里的追问交给 Coordinator。机器人在普通引用链中回复过一次后，也会处理同一条链内未 @ 它的追问。只 @ 其他人、@ 其他机器人或 @ 全体成员的群消息会被跳过。最终答复发回原会话。飞书 adapter 与 Terrace 分开构建。[飞书 adapter 配置和投递说明](contrib/channel-feishu/README.md)。

Adapter 通过独立 listener 连接 Terrace。启动 `terrace serve` 时指定 `--channel-uds /path/to/channel.sock` 或 `--channel-listen 127.0.0.1:PORT`，每个 adapter 各指定一次 `--channel-adapter ID=/path/to/token`。各 adapter 使用独立的随机 bearer token，文件权限设为 0600。限制 Web listener 的访问。升级到 schema 32 前先备份数据库。

在专用本地服务上批量绑定时，将 `TERRACE_SERVER` 设为 Web Unix socket。用 `terrace channel list --json` 查看绑定和待绑定会话，再用 `terrace channel apply -f plan.json --dry-run` 预览。去掉 `--dry-run` 即可在一个事务中提交整份计划。[绑定 CLI 指南](docs/channel-bindings.md)。

私聊机器人或在群里 @ 它，然后在目标项目打开「项目主页与设置 → 聊天通道」，点击「刷新」。核对 adapter 和会话 ID，选择协调者，点击「绑定到协调者」。绑定后，下一条符合条件的消息可启动回合。实例中的所有项目共用未绑定会话列表，各项目只显示自己的绑定。

Adapter 可通过 `POST /channel/v1/discoveries` 为一个未绑定批次上报一次，例如 `{"id":"release-room","kind":"group"}`，也可附带会话标题 `title`。成功返回 HTTP 200，期间已被绑定的会话也返回 200。旧版核心返回 404，表示不支持发现。未绑定的完整事件仍返回 `ignored/unbound`，仅记录会话元数据。通过认证的 Web GET 绑定接口同时返回 `bindings` 和 `discoveries`。

通过 Web 的 `POST /api/projects/{id}/channel-bindings` 创建绑定，例如：

```json
{"adapter_id":"example","conversation_id":"release-room","conversation_kind":"group","thread_id":"COORDINATOR_ID","topic_mode":"per_topic","running_mode":"queue","owner_ids":["USER_ID"]}
```

`shared`（默认）把整个会话交给指定 Coordinator；`per_topic` 为每个话题创建独立 Coordinator。私聊与群聊都默认排队（`queue`）。选 `steer` 可中断运行中的回合。绑定已有转写的线程需要显式传入 `reset_session: true`。在同一路径使用 GET 列出绑定，用 PATCH 按 ID 修改策略或所有者，用 DELETE 停用绑定并停止发送。启用 SSO 时，管理绑定需要直接登录的 SSO 用户身份。

Adapter 携带 `Authorization: Bearer TOKEN` 访问 `/channel/v1`。通过 GET `/bindings` 获取有效绑定。向 `/attachments?conversation_id=…` POST 文件原文（上限 25 MiB），以 `X-Filename` 指定文件名，再将返回的附件 ID 放入 POST `/events`。去重以绑定为单位，改绑前应投完 adapter 暂存的批次。重试时原样重放批次；409 表示重叠，需要核对。通过 `GET /outbox?wait=30&limit=20` 领取回复，使用 outbox ID 作为平台幂等键，然后向 `/outbox/{id}/ack` POST 租约 ID 和成功或失败回执。租约为 60 秒，可重试错误按退避策略重发。第八次尝试回报失败，或第八次租约到期仍未回执，最迟在下次领取时标记为未送达，同一目标的后续回复即可投递。线程标题显示未送达数。

绑定的 Coordinator 会在 TurnContext 里看到发送者的显示名、角色和带类型的 ID。飞书优先使用 `union_id`，其次是带租户标识的 `user_id`，最后回退到 `open_id`。核对 `user_id` 时应同时核对租户。绑定中的 `owner_ids` 继续使用机器人应用的 open ID。

使用 schema 31 时，可在飞书 adapter 上配置 `-dead-command /path/to/executable`。独立后台任务通过 `POST /channel/v1/outbox/dead/claim` 每次领取一条未送达告警，将投递元数据写入命令的标准输入。命令失败后，线程仍显示未送达记录。

绑定即授权向该会话发送回复。接入前请阅读[通道信任模型](SECURITY.md#chat-channels)。

## Headless CLI (`terrace exec`)

无需打开浏览器，即可在脚本、定时任务、CI 检查或聊天机器人中调用 Terrace。`terrace exec` 会在进程内启动 Orchestrator 与 MCP hub，默认等待派生的并行 Worker 完成并由 Coordinator 汇总收口（`--wait-workers=true`），仅向 `stdout` 输出最终整合回复（进度日志写入 `stderr`）。

```sh
# 在临时数据目录中执行一次并行任务（退出后自动清理）
terrace exec --cwd /path/to/repo "Audit auth and SQLite migrations in parallel"
```

独立调用和 `--server` 调用都会等待本次提问的回执和汇总，包括使用 `--wait-workers=false` 时。访问已有项目时，使用其持久化数据目录，或用 `--server` 连接占用该目录的服务。

```sh
# 结构化 JSON 或流式 NDJSON 输出
terrace exec --output json "Inspect build scripts and summarize risks"
echo "Summarize recent changes" | terrace exec --output stream-json

# 为团队巡检集成配置持久化 Persona
terrace exec \
  --data-dir ~/.local/share/terrace-triage \
  --project "ops:triage:team-a" \
  --persona \
  --system-prompt-file ./PERSONA.md \
  "Check the build status of both repositories"

# 共享守护进程 + 并发瘦客户端模式（多次调用无 .terrace.lock 争用）
terrace serve \
  --data-dir ~/.local/share/terrace-headless \
  --uds /tmp/terrace-headless.sock \
  --persona \
  --system-prompt-file ./PERSONA.md

# 并发连接同一个私有服务端执行任务
terrace exec --server unix:///tmp/terrace-headless.sock --project "ops:triage:team-a" "Audit auth and cache in parallel"
terrace exec --server /tmp/terrace-headless.sock --project "group:ops" --thread "topic:deploy" "Check release readiness"
```

可通过 `--driver`、`--model` 与 `--effort` 覆盖单次运行的运行时、模型与 Effort。使用 `--thread` 指定命名线程，配合 `--workspace-mode worktree` 可为新线程分配独立的 worktree 检出目录。

瘦客户端模式需要同时指定 `--project`，并连接到关闭 SSO 的专用私有服务端。服务端地址通过 `--server` 或 `TERRACE_SERVER` 设置。数据目录、Persona 模式、文件访问范围和无限制执行等服务端级选项应在 `terrace serve` 侧配置。完整参数列表请运行 `terrace exec --help`。

## 本地状态与文件访问

Terrace 默认将 SQLite 数据库、Memory、Library、上传文件与 worktree 保存在 `$XDG_DATA_HOME/terrace` 或 `~/.local/share/terrace` 下，可通过 `TERRACE_DATA_DIR` 或 `--data-dir` 指定其他目录。内置 SQLite 驱动已包含 FTS5 全文检索；如需提取 PDF 文本，请安装 `pdftotext`。

每个数据目录只应运行一个服务端进程。迁移已有部署时，请保持原有数据目录与工作区路径可访问，以确保上传文件、Library 资源与 worktree 正常解析。数据库备份与二进制切换步骤请参阅[升级指南](docs/upgrade.md)。

通过 `TERRACE_FILE_SCOPE` 或 `--file-scope` 控制浏览器可预览和编辑的文件系统范围（默认为 `workspace`；`home` 与 `host` 需显式开启）。

| 范围 | Web 编辑器可访问的文件 |
| --- | --- |
| `workspace`（默认） | 当前项目的仓库目录、Worker worktree、已配置的附加目录、上传文件及 Library 存储 |
| `home` | 以上项目路径，加上工作区扫描根目录（默认为用户主目录）和 `/tmp` |
| `host` | 运行 Terrace 的操作系统账户有权访问的全部路径 |

### 项目仓库与 Worktree

在 **Project Settings → Repositories** 中添加仓库。默认仓库既是 Coordinator 的工作区，也是新建 Worker 的默认回退仓库。在 `workspace` 范围下，新增目录绑定必须位于 `TERRACE_SCAN_ROOT` 之内；`home` 范围额外允许 `/tmp`。非 Git 目录支持共享工作区模式的 Worker。

创建 Worker 时可指定目标仓库。Coordinator 调用 `spawn_worker_thread` 时，可将仓库 ID 或名称传入 `repo`，并可选提供相对仓库根目录的 `subdir` 与本地 Git `base_branch`。若未显式指定基准分支，Terrace 会在 `origin/HEAD` 可用时采用它（优先对应的本地分支）；若该符号引用不存在，则依次尝试本地 `main`、`master` 以及当前检出分支。

托管 worktree 存放在 `<data-dir>/worktrees/<project-id>/<thread-id>`，可通过 `TERRACE_WORKTREES_DIR` 改到其他目录。请将其放在代码仓库之外，或放在源仓库中已加入 `.gitignore` 的路径下，并在托管 worktree 的整个生命周期内保持该根目录可用。分支命名规则为 `terrace/<title-slug>-<short-thread-id>`，冲突时自动追加数字后缀。项目级 worktree 初始化钩子会在所选仓库的检出目录中执行。

结束（Resolve）Worker 时，可以请求清理其检出目录。Terrace 仅在工作区干净且分支已并入记录的基准分支时才会删除目录。即时清理会丢弃[可识别的缓存和未修改的初始化副本](docs/disk.md#worktrees)。其他被 Git 忽略的文件会阻止清理，结果中会说明保留原因。检出目录被移除后，该 Worker 的完整对话记录仍会保留。

### 数据库备份

以 Terrace 服务账户身份运行 `terrace backup-db`，即可在服务运行期间创建独立的 SQLite 快照并执行完整性校验。指定输出路径与 JSON 输出格式等选项见[备份说明](docs/upgrade.md#back-up-the-database-before-a-cutover)。

## 信任模型与部署

请为每位受信任的操作者或互信小团队部署独立实例。同一实例的用户共享项目内容以及启动 Agent 的操作系统账户。新建项目默认采用 **Standard**（`standard`）审批模式，并可按项目切换为 **Auto (local & git)**（`auto_local`）或 **Auto (all)**（`auto_all`）；交互式审批卡片要求浏览器处于已通过 SSO 认证的会话中。

Worker 会将阻塞事项和问题交给所属 Coordinator。完成外部操作后，在 Coordinator 中回复即可。Coordinator 会按请求 ID 转发答复，唤醒 Worker 复查。文字回复不授予审批权限。结构化申请仍会检查项目策略和已有授权。只有 Coordinator 可以发起新的审批卡片。即使启用了 **Auto (all)**，登录等需要本人完成的步骤仍须单独处理。

Git worktree 提供代码检出隔离。在关闭无限制执行（unrestricted execution）时：Claude Code 使用 `acceptEdits`；Codex 通过 `app-server --stdio` 以 `workspace-write` 沙箱与 `never` 审批策略运行；Pi 仅暴露只读内置工具与带权限校验的 Project Hub；可选的 Antigravity（`agy`）驱动则按其配置的权限模式运行。注意 Claude Code、Codex 与 Antigravity 的默认模式均可在不经确认的情况下直接应用编辑。如需显式授予 Agent 无限制执行权限，请传入 `--unrestricted-agents` 或设置 `TERRACE_UNRESTRICTED_AGENTS=1`。请确保运行 Terrace 的操作系统账户只拥有其服务项目所需的文件系统权限与凭据。

服务端默认仅监听回环地址（loopback）。如需远程访问，请通过私有 Unix socket 配合带身份认证的 HTTPS 反向代理对外暴露，设置 `TERRACE_REQUIRE_SSO=1`，并将 `TERRACE_ORIGIN` 设为公网协议与主机地址。反向代理必须剥离客户端伪造的 `X-Sso-User` 与 `X-Sso-Sub` 请求头，并在 HTTP 与 WebSocket 请求上透传经验证的用户身份。

### 使用 Tailscale Serve 快速搭建单人手机 PWA

如果你已经在使用 Tailscale 并在 tailnet 开启了 HTTPS，只需 3 步就能在 iPhone / Android 上通过私有 HTTPS 访问 Terrace，无需开放公网端口或编写 Caddyfile：

```sh
# 1. 启动回环监听，信任 tailnet HTTPS Origin 与 Tailscale 身份请求头
TERRACE_ORIGIN=https://<machine>.<tailnet>.ts.net TERRACE_REQUIRE_SSO=1 \
  TERRACE_TRUSTED_PROXIES=127.0.0.1/32,::1/128 \
  TERRACE_AUTH_USER_HEADER=Tailscale-User-Name TERRACE_AUTH_SUB_HEADER=Tailscale-User-Login \
  terrace serve
# 2. 将本机 8088 代理至私有 tailnet HTTPS（自动签发 TLS 证书并剥离伪造身份头）
tailscale serve --bg 8088
# 3. 手机浏览器打开 https://<machine>.<tailnet>.ts.net，选择「添加到主屏幕」
```

> 该快捷方案适用于单人开发机。如果是多用户共享主机、存在其他本地进程访问 `127.0.0.1:8088` 的风险，请改用下方的私有 Unix socket + Caddy 部署方案。

要把待批准和待回答的事项收成推送通知：从主屏幕图标打开 Terrace，点侧栏底部的铃铛，选「在这台设备上开启」，允许通知，再发一条测试通知。iOS 只向主屏幕应用推送，Safari 标签页收不到。要静音某个项目，到该项目的设置页。

### 反向代理与服务管理

- **Linux。** 参考 [systemd unit 示例](examples/terrace.service.example) 调整服务账户，参考 [Caddy 配置示例](examples/Caddyfile.example) 调整域名与认证服务。示例配置使用 `/run/terrace/web.sock` 并将 Terrace 挂载在 `/projects/` 路径下；unit 文件启用了 `TERRACE_DETACHED_TURNS=1` 与 `KillMode=process`，使活跃回合在服务重启时持续运行。带活跃回合升级二进制的步骤见[升级指南](docs/upgrade.md)。
- **macOS。** 可在前台直接运行 `terrace serve`，或配置用户级 `launchd` agent，在 `ProgramArguments` 中填写二进制的绝对路径与 `serve`，并为该账户设置好数据目录、`PATH` 及各模型供应商环境变量。Unix socket 路径应尽量简短。

完整部署安全清单与私密漏洞报告方式请参阅 [SECURITY.md](SECURITY.md)。

## 供应商条款与凭据

Terrace 是纯粹的本地进程编排器。它仅通过标准接口调用你本机已安装的 CLI，不修改任何厂商 CLI 二进制文件，不提取、存储或代理 OAuth Token，也不转售或共享凭据池。

- **用户责任：** 你需自行确保使用方式符合各模型供应商的服务条款（Terms of Service），并使用符合资格的凭据为每个 CLI 完成认证。
- **编排场景推荐凭据：** 用于第三方编排与自动化工作流时，建议使用按量计费的 API Key 或商业云凭据（例如 Anthropic Console API、Amazon Bedrock、Google Cloud Vertex AI、Microsoft Foundry、OpenAI API，或通过 Pi 接入 OpenRouter / 自托管端点）。
- **个人订阅套餐限制：** 面向个人消费者的订阅套餐（例如 Google Antigravity 个人套餐条款第 6 条以及 Anthropic 个人 OAuth 相关条款）通常限制通过第三方封装或编排器调用。请仅在你的供应商协议与凭据明确允许的前提下启用可选驱动（包括 `agy`）。

## 与其他工具的对比与常见问题

Terrace 选择的是一条明确克制的路线：**单个 MIT 协议静态 Go 二进制文件**，把自托管 Web/PWA 多 Agent 编排工作台与无头命令行自动化装在一起，直接驱动你常用的 Agent Harness。不同工具有各自合理的设计取舍：

| 类别 / 代表工具 | 运行形态与部署 | 核心侧重 | 更适合的场景 |
| --- | --- | --- | --- |
| **Terrace** *（本项目，MIT）* | 单个静态 Go 二进制（`//go:embed` + 纯 Go SQLite/FTS5）；无 Node、Electron、Docker 或云中继 | Coordinator → 并行 Git worktree Worker、主驱动原生回合内 Steer、浏览器 Diff 与安全 Land、`terrace exec` 无头编排、Detached Turns | 常驻 Linux 开发机、VPS 或 Mac mini，希望轻量自托管 Web/PWA 工作台并兼顾脚本/机器人自动化 |
| **Electron / TS 多 Agent ADE** *（Orca、T3 Code、Paseo）* | Electron 桌面端 + Node/TS 守护进程（+ 原生移动 App / 中继） | 一站式桌面 IDE 级编排、广泛的 CLI/ACP 覆盖、原生系统推送、内嵌终端/预览与 Bot 集成 | 需要功能齐全的桌面套件、原生 App Store 推送与深度预览/协作集成的开发者或团队 |
| **第一方官方工具** *（Claude Code Desktop/Remote、Codex App）* | 厂商桌面应用或官方云端中继 | 原生 `--worktree`、Agent Teams / 子 Agent、开箱即用的第一方体验 | 专注单一模型厂商生态，不需要跨供应商混编、Linux 自托管 Web 界面或本地统一用量账本 |
| **Go TUI / tmux 编排器** *（Gas Town、Claude Squad）* | Go CLI + tmux（Gas Town 另需 Dolt/Beads） | 纯终端多会话调度与高并发 tmux 流水线 | 纯键盘终端重度用户，不需要浏览器 Diff 审阅、行内批注或移动端 PWA 巡检 |
| **移动端优先的远程接力** *（Happy、Hapi）* | 原生移动 App / PWA / Telegram Mini App + 端到端加密中继 | 本地终端 ↔ 手机零重启无缝接力与离桌审批 | 核心诉求是把单个活跃终端会话零配置延伸到手机，而非 Coordinator/Worker 并行分支审阅合入 |
| **CLI 配置与供应商切换器** *（`cc-switch`）* | 桌面配置工具（Rust） | 统一管理多个本地编码 Agent CLI 的 API Key、模型端点与配置方案 | **完全互补而非竞品** — Terrace 直接拉起本机配好的 CLI，天然兼容 `cc-switch` 管理的配置环境 |

### 常见问题（FAQ）

- **为什么坚持「不重造 Harness」，而是调用原生 CLI？** 你常用的 Agent Harness 已经在工具循环、上下文压缩和模型细节上打磨得很深。通过各自标准本地结构化接口编排本机编码 Agent CLI，既能让 Terrace 保持轻量，又不修改厂商二进制、不代理 OAuth Token，你可以直接用自己的 API Key 或商业云凭据，并自动享受上游 CLI 的持续演进。
- **Terrace 的安全与信任边界是什么？** 定位是单人开发者或互信小团队的自托管实例，而非多租户公网 SaaS。默认仅监听 `127.0.0.1`、文件范围锁死在 `workspace`、新项目默认 `standard` 审批模式；每个回合通过私有 Unix socket 获得独立的 per-turn MCP capability 令牌，从服务端硬隔离 Worker 权限（无法调用 Coordinator 专属的 `spawn`/`land` 工具）。进程级隔离依赖操作系统服务账户及各 CLI 自身沙箱。
- **为什么坚持深度结构化驱动而非通用 PTY 封装，且手机访问要求自配反代？** 深入对接各本地编码 Agent CLI 的结构化协议，才能把原生回合内 Steer、结构化实时轨迹与本地用量/配额节奏做透，而不是浅层抓取终端输出。坚持 BYO 远程接入（3 行 Tailscale Serve 或 Caddy + SSO）则是为了避免让你的提示词、代码和 Diff 经过任何第三方托管中继服务器。欢迎在 [GitHub Discussions](https://github.com/lyu-xg/terrace/discussions) 分享你的配置或提出使用问题。

## 架构

浏览器通过 HTTP 与 WebSocket 与 Go 服务端通信。Terrace 将项目状态保存在 SQLite 中，并通过 FTS5 提供本地全文搜索。Orchestrator 负责拉起各 Agent CLI 子进程，每个回合都会获得独立的 capability，经由 MCP bridge 调用 Project Hub 工具。

二进制文件默认直接提供内嵌的前端资源。前端开发期间，可在仓库目录执行 `TERRACE_STATIC_DIR="$PWD/static" ./terrace serve` 从磁盘实时加载静态资源，刷新浏览器即可看到修改，无需重新编译 Go。

```mermaid
flowchart LR
    Browser["浏览器 UI"]
    subgraph Binary["terrace Go 二进制"]
        Embedded["HTML、CSS、JS 与图标（//go:embed）"]
        Serve["terrace serve"]
        Orchestrator["Orchestrator 与本地 MCP hub"]
        Bridge["terrace mcp-bridge"]
    end
    Browser <-->|"HTTP 与 WebSocket"| Serve
    Embedded --> Serve
    Serve <--> Orchestrator
    Serve <--> State["SQLite 与 FTS5"]
    Orchestrator <--> Worktrees["Git worktree"]
    Orchestrator --> CLI["本地编码 Agent CLI 子进程"]
    CLI <-->|"MCP over stdio"| Bridge
    Bridge <-->|"基于 Unix socket 的回合 capability"| Orchestrator
```

## 社区与反馈

- [GitHub Discussions](https://github.com/lyu-xg/terrace/discussions) — 使用问答与 Show & Tell。
- [GitHub Issues](https://github.com/lyu-xg/terrace/issues) — Bug 反馈与明确范围的功能建议。

## 许可证

Terrace 基于 [MIT License](LICENSE) 开源。第三方 Go 模块、继承的上游声明以及内置前端资源（含 KaTeX）均列于 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)。

---

[Discussions](https://github.com/lyu-xg/terrace/discussions) · [参与贡献](CONTRIBUTING.md) · [更新日志](CHANGELOG.md) · [安全说明](SECURITY.md) · [MIT License](LICENSE) · [第三方声明](THIRD_PARTY_NOTICES.md)
