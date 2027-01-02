<div align="center">
  <img src="static/icons/icon.svg" alt="Terrace logo" width="68" height="68" />
  <h1>Terrace</h1>
  <p><strong>Orchestrate your favorite agent harnesses in parallel Git worktrees from one local-first browser workspace.</strong></p>
  <p>
    <a href="https://github.com/lyu-xg/terrace/actions/workflows/ci.yml"><img src="https://github.com/lyu-xg/terrace/actions/workflows/ci.yml/badge.svg" alt="CI" /></a>
    <a href="go.mod"><img src="https://img.shields.io/badge/Go-1.26-2E6F5E?style=flat" alt="Go 1.26" /></a>
    <a href="LICENSE"><img src="https://img.shields.io/badge/License-MIT-52525b?style=flat" alt="MIT License" /></a>
  </p>
  <p><strong>English</strong> · <a href="README.zh-CN.md">简体中文</a></p>
  <p>
    <a href="#quick-start">Quick Start</a> ·
    <a href="#why-terrace">Why Terrace</a> ·
    <a href="#workspace-tour">Workspace Tour</a> ·
    <a href="#headless-cli-terrace-exec">Headless CLI</a> ·
    <a href="#trust-model-and-deployment">Deployment</a> ·
    <a href="#provider-terms--credentials">Provider Terms</a> ·
    <a href="#how-terrace-compares">Compare &amp; FAQ</a> ·
    <a href="#architecture">Architecture</a>
  </p>
</div>

<br />

![Terrace live workflow: Coordinator delegates to parallel Git-worktree Workers, split-pane diff and runtime inspection, and provider quota pacing](docs/terrace-demo.webp)

<p align="center"><sub>A Coordinator breaks a task into parallel Git-worktree Workers across your local coding-agent CLIs, streams live traces, opens branch diffs in the browser, and tracks provider quota pacing. Currently ships with native drivers for Claude Code, Codex, and Pi.</sub></p>

## Why Terrace

Running multiple coding agents in separate terminals breaks down as soon as two branches edit overlapping files, a turn needs mid-flight correction, or you step away from your desk. Rather than rebuilding another agent harness, Terrace invokes your favorite agent harnesses—your locally installed coding-agent CLIs—with your own API keys or authorized provider credentials inside a single Go binary: web UI, SQLite/FTS5 store, worktree manager, and Unix-socket MCP hub included.

- **One static Go binary.** No Node runtime, Docker stack, or external database. Run `./terrace serve` and open `http://127.0.0.1:8088/`.
- **Zero CLI lock-in.** Mix **your favorite agent harnesses** in the same project—currently shipping with native drivers for Claude Code, OpenAI Codex, and Pi (see [supported CLIs](#quick-start)) across direct provider APIs, commercial clouds, OpenRouter, Ollama, or custom endpoints. Pick the runtime, model, and reasoning effort per thread or set Coordinator and Worker defaults per project.
- **Real Git worktree isolation.** Each coding Worker runs on its own branch (`terrace/<slug>-<short-id>`) and checkout, with optional setup hooks, split-pane review with unified diff inspection, inline review comments, and one-click landing.
- **Native mid-turn steer and detached turns.** Steer active turns in place across primary drivers over each local coding-agent CLI's structured protocol (with native image input, live delta streaming, and online token usage where exposed by the CLI), with graceful cancel-and-restart fallback for optional drivers that do not support in-turn steer. Follow live work traces that fold once turns settle, **Queue** follow-ups, and opt into detached turn supervisors (`TERRACE_DETACHED_TURNS=1`) that survive service restarts.
- **Mobile PWA built for triage.** Install on iOS or Android, left-swipe any message block to quote-reply, inspect Worker diffs, and resolve pending approvals in **Needs your input**.
- **Provider quota pacing alongside usage.** Open **Usage** or run `/usage` to inspect recorded turn/token totals next to reset countdowns and usage-vs-cycle pacing (`Under pace`, `On pace`, `Ahead of pace`) for supported CLIs that expose local quota windows.

## Workspace Tour

### Coordinator + Parallel Workers

Compact single-row thread headers (44 px desktop, 46 px mobile) align flush across split Coordinator and Worker panes, while a single dismissible 30 px bottom Git strip consolidates branch status, diffstat, checks, inline diff review, and landing controls. Switch a thread's runtime and reasoning effort on the fly, see immediate local photo thumbnails and file chips with cancel/retry while uploads are in progress, and preview images inline in the Project Library alongside shared Project Memory, Quick Jump (`Ctrl/⌘+K`), and Workspace File Preview (`Ctrl/⌘+P`).

![Terrace desktop workspace with Coordinator and Worker conversations side by side in a fictional project](docs/terrace-workspace.png)

### Mobile PWA

Use the same workspace from your phone over an authenticated reverse proxy—either via the [3-command Tailscale Serve recipe](#fast-single-user-mobile-pwa-with-tailscale-serve) or [Caddy + SSO](#trust-model-and-deployment). Left-swipe any assistant block to quote-reply, check Worker commit diffstats and land branches, or monitor quota windows on the go.

![Terrace mobile PWA showing left-swipe quote-reply in the Coordinator, Worker Git diff and land controls, and responsive provider quota pacing](docs/terrace-mobile.png)

### Provider Quota Pacing & Local Ledger

Track recorded turns, input/output/cache/thinking tokens, and telemetry coverage by driver, model, and project alongside live provider reset windows.

![Terrace Usage dialog showing provider quota pacing and the local usage ledger with sample data](docs/terrace-usage.png)

## Quick Start

> **60-second local tryout:** zero Docker, zero Node/Electron, zero auth, and zero reverse proxy required on `localhost`.

Install Git for worktree features and configure at least one supported CLI with your own API keys or authorized provider credentials as the OS account that will run Terrace. When only one CLI is installed, Terrace selects it automatically.

| Runtime | Executable | Path override | Notes |
| --- | --- | --- | --- |
| Claude Code | `claude` | `CLAUDE_BIN` | Primary driver (`stream-json` native steer & base64 image input); configure API key or commercial cloud credentials (Bedrock, Vertex AI, Foundry) |
| OpenAI Codex | `codex` | `CODEX_BIN` | Primary driver (`app-server --stdio` native steer, live streaming & online token usage); configure OpenAI API or authorized provider credentials |
| Pi | `pi` | `PI_BIN` | Primary driver (`--mode rpc` native steer); configure a model provider (OpenRouter, Anthropic, OpenAI, Ollama, etc.) |
| Antigravity | `agy` | `AGY_BIN` | Optional driver (cancel-and-restart steer fallback); enable only where permitted by your provider agreement and credentials |

Terrace looks for executables in `~/.local/bin` and on `PATH`. Review [Provider Terms & Credentials](#provider-terms--credentials) before orchestrating any CLI.

For Pi, run `pi auth login kimi-coding` for Kimi Code or set a provider key such as `KIMI_API_KEY` or `MOONSHOT_API_KEY` (Moonshot AI) in the environment that starts Terrace. Check `pi --list-models` under the same OS account and select a provider/model in Terrace. After login or edits to `models.json`, reload the page to refresh the model list. Both processes must use the same Pi directory (`PI_CODING_AGENT_DIR`, default `~/.pi/agent`).

### One-line install (Linux & macOS)

```sh
curl -fsSL https://raw.githubusercontent.com/lyu-xg/terrace/main/install.sh | sh
```

The installer detects Linux/macOS (`amd64` / `arm64`), verifies the release archive against `SHA256SUMS.txt` before extracting, and installs `terrace` to `~/.local/bin`. Override the release tag or install directory with `TERRACE_VERSION` and `TERRACE_INSTALL_DIR` (for example, `TERRACE_VERSION=v1.0.1 TERRACE_INSTALL_DIR=/usr/local/bin sh`). Once installed, run:

```sh
terrace version
terrace serve
```

### From GitHub Releases

Download the prebuilt Linux or macOS archive for your architecture from [GitHub Releases](https://github.com/lyu-xg/terrace/releases), extract it, and run:

```sh
./terrace version
./terrace serve
```

### From source

Requires the Go toolchain declared in [go.mod](go.mod).

```sh
git clone https://github.com/lyu-xg/terrace.git
cd terrace
CGO_ENABLED=0 go build ./cmd/terrace
./terrace serve
```

Open [http://127.0.0.1:8088/](http://127.0.0.1:8088/), create a project pointing at a local Git checkout, and brief the Coordinator to delegate a scoped task to a Worker. Click the Worker in the sidebar to inspect its worktree output and diff—when it finishes, its report flows back to the Coordinator automatically.

## Working with multiple Coordinators

Each Coordinator has a project-local handle. Use [**Edit handle and charter**](docs/coordinator-directory-editor.webp) in its thread menu, including on the default Coordinator. Once a handle changes, its old spelling stays reserved in that project. The Coordinator tool `list_coordinators` lists the current project's directory, or accepts a project ID or unique project name. Each entry gives the address, charter, last finished turn summary and activity time, plus the open worker count and up to three recently updated worker titles. The activity timestamp is `null` when the turn has no recorded duration. A blank charter uses the bound channel title, project description or published thread title in that order. A Coordinator can set or clear its own charter with `set_my_charter`. Peers see an automatic description for projects without one, and the default Coordinator can set one with `update_project_description`.

Use the **+** beside the Coordinators list to start another conversation in the same project. Each Coordinator can delegate Workers, uses the same project Memory and Library, and receives reports from the Workers it owns. Workers created from the sidebar initially report to the default Coordinator. The first Coordinator to assign one becomes its owner. A Coordinator can take over another's Worker by passing `adopt: true` to `message_worker_thread`.

You can rename, resolve, reopen, or delete an additional Coordinator. Finish its running Workers, open requests, report deliveries, and outstanding project messages before resolving or deleting it. After deletion its Workers, including their queued work, belong to the default Coordinator. The default Coordinator follows project runtime changes. A peer follows them while its driver, model, and effort still match the previous project settings. With `terrace exec`, omit `--thread` for the default or pass a peer's thread ID. The wait for Workers follows the selected Coordinator.

Before upgrading an existing instance, run `terrace backup-db`. To return to an older binary after the schema upgrade, restore the pre-upgrade backup first.

## Usage efficiency

Open **Usage → Efficiency & Outcomes** or read `efficiency` from `GET /api/usage?window=7d`. The window can be `today` (the last 24 hours), `7d` (default), `30d` or `all`. On Linux, the [root-only operator socket](docs/channel-bindings.md#dedicated-operator-socket-on-linux) serves the same metrics at `GET /ops/usage/efficiency` without reading provider quotas.

```sh
sudo terrace ops roi-report --server /run/terrace-operator/manage.sock --window 7d
```

Add `--json` for the operator response. The socket path also defaults to `TERRACE_OPERATOR_UDS`.

- **Workers** count once by current state if updated in the window. Completion divides resolved and done Workers by all terminal Workers, including failed and cancelled ones. The average divides tokens recorded on those completed Workers during the window by their count.
- **Turns** follow the ledger's stored assistant rows. Pass rate divides completed turns by completed plus failed or interrupted turns. A retry can produce separate failed and completed attempts. The table lists the 20 driver and model pairs with the most recorded tokens.
- **Tokens** count uncached input plus output. The ledger lists cache reads, cache creation and thinking separately. For cumulative counters, each turn contributes the change from its previous session snapshot, including snapshots before the window. In older records without session IDs, a counter drop or a driver change starts a new series.
- **Waste** is the share of those tokens on failed or interrupted turns. Providers may omit usage, especially on interruption. Check telemetry coverage before comparing models. These measurements describe recorded execution outcomes and do not estimate monetary returns.

## Operator hygiene report

On Linux, configure the [root-only operator socket](docs/channel-bindings.md#dedicated-operator-socket-on-linux). With `TERRACE_REQUIRE_SSO=1`, the Web listener still requires SSO. Only the operator socket serves `GET /ops/hygiene/report`.

```sh
sudo terrace ops hygiene-report --operator-uds /run/terrace-operator/manage.sock --json
```

The client also accepts `TERRACE_OPERATOR_UDS`. Pass `--project ID` to inspect one project. Add `--titles` for project and thread titles or `--keys` for the first 120 characters of each live memory key. Treat these fields as sensitive. The report omits message and memory bodies. Lists show up to 200 entries each. Counts include all matching rows within each project. If `projects_truncated` is true, request individual project IDs.

The read-only preview checks done Workers for open requests, active or queued turns, a configurable cooldown (seven days by default) and worktree safety. The cooldown starts at the most recent message, request update or queued input. Turn counts cover assistant attempts over seven days. Fallbacks include preemptive switches. Retries count attempts explicitly marked after a failed attempt, so older records without that marker can undercount retries.

Use [Settings → Housekeeping](docs/housekeeping.md) or `terrace ops resolve-done --dry-run --json` to see all eligible and skipped Workers. Resolving requires an explicit action or an opt-in schedule. The existing project action stays immediate.

The composer ring uses the server's context pressure. It turns amber at 60% occupancy, recommends a summary at 75%, and turns red at 90%. A thread at 50% or higher also receives the recommendation when its last 24 hours of context measurements total at least 20 context windows. To receive critical alerts, set `TERRACE_OWNER_SUBJECT` on the server to the owner's verified SSO subject and enable Web Push for that account. The server limits alerts to one per thread per 24 hours and respects muted projects. With no owner configured, alerts stay in the UI and the report.

### SQLite retention

Settings → Disk usage shows the database, WAL, free pages and backup inventory. When `TERRACE_OWNER_SUBJECT` is set, only the matching direct SSO owner can view or change these instance-wide settings. Otherwise, any direct SSO approval actor can preview the saved policy, run either action once, or enable hourly compaction and rotation independently in `janitor.json`. Both start disabled. Worktree and temporary file cleanup use separate controls. The hourly monitor also requests a passive WAL checkpoint.

New tool details limit parameters to 16 KiB and a message to 2 MiB. Larger artifact bodies stay in the library. When a message exceeds the cap, Terrace groups the middle calls and preserves the first 50 and last 200 where they fit. If those alone exceed the limit, it shortens their details. The original count remains visible.

The operator commands use the same root-only socket as the report. Preview first. Pass `--apply` with one or more actions to make changes.

```sh
sudo terrace ops retention --operator-uds /run/terrace-operator/manage.sock --dry-run --json
sudo terrace ops retention --operator-uds /run/terrace-operator/manage.sock --compact --rotate-backups --apply
sudo terrace ops retention --operator-uds /run/terrace-operator/manage.sock --vacuum --apply
```

- Compaction shortens tool inputs and outputs on assistant messages older than seven days by default. It skips active and detached threads. A verified hot backup precedes the first batch. The estimated savings refer to payload bytes. SQLite can reuse free pages before the database file shrinks.
- Rotation keeps the newest three pre-upgrade backups and one regular backup per UTC day for seven days including today, then one per seven-day window for four weeks. A count of zero disables that slot. The newest backup always stays. Only `projects-YYYYMMDD-HHMMSSZ.db` and `pre-vX.Y.Z-YYYYMMDD-HHMMSSZ/projects.db` with matching SQLite sidecars are managed under `backups/`. Directories with other entries stay unmanaged.
- Run VACUUM during maintenance through the operator socket. It requires idle turns, a verified hot backup and free space of at least 2.2 times the combined size of the database and WAL. Terrace checks space before starting and again immediately before VACUUM. If the second check fails, the backup and any completed compaction batches remain in place. VACUUM blocks writes while rebuilding the database and then truncates the WAL.

Retention actions are logged under `housekeeping/manifest.jsonl` in the data directory.

## Messaging a Coordinator

Use `list_coordinators` to find an address. With `message_coordinator(to, message, expect_reply)`, a local handle reaches a peer, a project reaches its front desk, and a qualified address or thread ID reaches a particular Coordinator. An ask returns an internal reply. Set `expect_reply=false` for a notification without a return turn. Each cause allows four accepted sends per sender and sixteen across the whole chain. The receiving project retains its own approval policy. When handling an incoming ask as the default Coordinator, use `forward_request(to, note?)` to send the original question to the appropriate Coordinator. Its answer goes directly to the asker. End the turn after a successful forward. If the tool rejects the target, answer locally or choose another.

The sender gets the current turn’s reply when the receiving Coordinator delegates to a local Worker or waits for approval (later results need a new message), and an interruption receipt if a user steers that turn.

## Capabilities

Open **Project & settings → Capabilities** to see installed agent CLIs, cached and built-in model counts, Project Hub tools by role, and skills. The read-only Web endpoint is `GET /api/capabilities` with an optional `project_id`. Tool availability depends on the current turn. Inventory reads never launch a driver.

Terrace looks for `*/SKILL.md` in the selected workspace’s `.agents/skills` and `.gemini/skills`, then in the same directories under the server user's home when `TERRACE_FILE_SCOPE` permits home access. The first definition of each name wins. Discovery skips symlinks and reads only YAML frontmatter, up to 100 files and 16 KiB per file. To install the [Terrace CLI skill](skills/terrace/SKILL.md) for a project, copy `skills/terrace` into its `.agents/skills/` directory.

## Chat channels

The server checks reply and proactive message text before enqueueing a delivery. `TERRACE_CHANNEL_SECRET_GUARD=redact` (default) masks recognized credentials as `[REDACTED:kind]`. Set `block` to reject delivery or `off` to disable scanning. Warnings contain only the mode and counts by kind. The guard leaves local transcripts, incoming messages, existing queued deliveries and externally sent mirrors unchanged. Keep secrets out of messages even with the guard enabled.

The optional Feishu adapter accepts direct messages and group mentions of the bot. It follows joined topics and ordinary quoted replies in chains where it has already replied. In groups it skips messages addressed only to others, messages mentioning another bot, and @all. Final replies go back to the originating conversation. Build the adapter separately from Terrace. [Feishu adapter setup and delivery](contrib/channel-feishu/README.md).

Adapters connect to Terrace through a dedicated listener. To enable it, pass `--channel-uds /path/to/channel.sock` or `--channel-listen 127.0.0.1:PORT` to `terrace serve`, plus one `--channel-adapter ID=/path/to/token` per adapter. Give each adapter its own random bearer token in a mode-0600 file. Keep the Web listener private. Back up the database before upgrading to schema 35.

To discover a conversation, send the bot a direct message or mention it in a group. Open **Project & settings → Channels** in the target project and click **Refresh**. Check the adapter and conversation ID, select a Coordinator, then click **Bind to Coordinator**. The next eligible message starts a turn. The discovery list is shared across projects on this instance. The bound list shows the current project.

For a scripted cutover, set `TERRACE_SERVER` to the systemd-managed, UID-0-only operator Unix socket or a dedicated non-SSO Web Unix socket. Run `terrace channel list --json` to inspect bindings and unbound chats, then `terrace channel apply -f plan.json --dry-run` to preview the whole plan. Omit `--dry-run` to commit it atomically. See the [channel binding CLI guide](docs/channel-bindings.md).

An operator can enable automatic binding for new internal direct chats from allowed tenants. Terrace reuses an exact-name project or creates one with the template’s approval mode and Coordinator settings before processing the first DM. Groups stay in discovery. See the [setup and policy commands](docs/channel-bindings.md#automatically-bind-new-direct-chats).

Adapters report one observation per unbound batch with `POST /channel/v1/discoveries` and a JSON object such as `{"id":"release-room","kind":"group"}`. The optional `title` is a conversation label. The core acknowledges with HTTP 200 even if the conversation has since been bound. A 404 from an older core means discovery is unavailable. With automatic binding off, full events for unbound conversations return `ignored/unbound` and contribute only conversation metadata. Authenticated Web GET on the binding collection returns `bindings` and `discoveries`.

Create a binding with an authenticated Web `POST /api/projects/{id}/channel-bindings`:

```json
{"adapter_id":"example","conversation_id":"release-room","conversation_kind":"group","thread_id":"COORDINATOR_ID","topic_mode":"per_topic","running_mode":"queue","owner_ids":["USER_ID"]}
```

With `shared` (the default), all messages use the selected Coordinator. With `per_topic`, each topic gets its own Coordinator. Both direct and group conversations default to `queue`. Use `steer` to interrupt a running turn. A thread with existing history requires `reset_session: true`. List bindings with GET on the same path. PATCH a binding by ID to edit its modes or owners. DELETE disables it and stops further outbound delivery. On the Web listener, SSO binding management requires a direct SSO user.

Adapters authenticate with `Authorization: Bearer TOKEN` on `/channel/v1`. GET `/bindings` lists active bindings. POST raw files (up to 25 MiB) to `/attachments?conversation_id=…` with `X-Filename`, then include the returned attachment IDs in POST `/events`. Deduplication is scoped to a binding. Drain the adapter’s pending batches before rebinding a conversation. Retry an immutable event batch verbatim. A 409 overlap needs reconciliation. Poll `GET /outbox?wait=30&limit=20` and POST a sent or failed receipt with its lease ID to `/outbox/{id}/ack`. Use the outbox ID as the platform idempotency key. Lease duration is 60 seconds. Retryable failures back off. A failed eighth attempt, or an eighth lease that expires without an acknowledgement, marks the item undeliverable on the next poll at the latest. Later replies to that target can then proceed. The thread title shows undelivered items.

The bound Coordinator sees the sender’s name, role, and typed ID in TurnContext. Feishu prefers `union_id`, then `user_id` with a tenant key, then `open_id`. Compare a `user_id` within its tenant. Binding owner lists continue to use the bot app’s open IDs.

With schema 31 the Feishu adapter can run a local `-dead-command /path/to/executable` for undelivered replies. Its independent worker claims one notice at a time through `POST /channel/v1/outbox/dead/claim`. The command receives delivery metadata on stdin. Failed commands leave the item visible as undelivered.

Binding a chat authorizes replies to its participants. Read the [trust model](SECURITY.md#chat-channels) before connecting an adapter.

## Headless CLI (`terrace exec`)

Run Terrace from scripts, cron jobs, CI checks, or chat bots without starting a browser session. `terrace exec` runs the in-process Orchestrator and MCP hub, waits for spawned parallel Workers and the Coordinator's final synthesis by default (`--wait-workers=true`), and writes only the consolidated reply to `stdout` (progress logs go to `stderr`).

```sh
# One-shot parallel run in an ephemeral temporary data directory (auto-cleaned on exit)
terrace exec --cwd /path/to/repo "Audit auth and SQLite migrations in parallel"
```

Standalone and server-backed calls wait for their own peer replies and synthesis, including with `--wait-workers=false`. To reach existing projects, use their persistent data directory or connect to its running server with `--server`.

```sh
# Structured JSON or streaming NDJSON output
terrace exec --output json "Inspect build scripts and summarize risks"
echo "Summarize recent changes" | terrace exec --output stream-json

# Persistent persona for a team triage integration
terrace exec \
  --data-dir ~/.local/share/terrace-triage \
  --project "ops:triage:team-a" \
  --persona \
  --system-prompt-file ./PERSONA.md \
  "Check the build status of both repositories"

# Shared daemon + concurrent thin-client mode (no .terrace.lock contention across calls)
terrace serve \
  --data-dir ~/.local/share/terrace-headless \
  --uds /tmp/terrace-headless.sock \
  --persona \
  --system-prompt-file ./PERSONA.md

# Run concurrent clients against the same private server
terrace exec --server unix:///tmp/terrace-headless.sock --project "ops:triage:team-a" "Audit auth and cache in parallel"
terrace exec --server /tmp/terrace-headless.sock --project "group:ops" --thread "topic:deploy" "Check release readiness"
```

Use `--driver`, `--model`, and `--effort` to override the runtime for a run. Use `--thread` to address a named thread, with `--workspace-mode worktree` to isolate a new thread in its own checkout.

Thin-client mode requires `--project` and a dedicated, private server with SSO disabled. Set the server address with `--server` or `TERRACE_SERVER`. Configure server-owned options such as the data directory, persona mode, file scope, and unrestricted execution on `terrace serve`. Run `terrace exec --help` for the full flag list.

### Disable drivers

Set `TERRACE_DISABLE_DRIVERS=claude,pi` for the server or standalone `terrace exec`. The repeatable `terrace serve --disable-driver` flag adds to that list and also accepts comma-separated IDs (`claude`, `codex`, `pi`, `agy`). Unknown IDs prevent startup. Exclusions apply to local and bridged workers, runtime choices and quota checks. Models served by other drivers remain available. Existing transcripts and usage history stay readable. Select an enabled driver before starting another turn.

## Local state and file access

Terrace stores SQLite, Memory, the Library, project Notes, uploads, and worktrees under `$XDG_DATA_HOME/terrace` or `~/.local/share/terrace` by default. Set `TERRACE_DATA_DIR` (or use `--data-dir`) to choose another location. The bundled SQLite driver includes FTS5. Install `pdftotext` if you want PDF text extraction.

Use one server process per data directory. When migrating an existing deployment, keep its data directory and workspace paths available so uploads, Library files, and worktrees still resolve. Follow the [upgrade guide](docs/upgrade.md) to back up the database and switch binaries.

Open **Settings → Disk usage** for a cached, instance-wide breakdown and a cleanup preview. The [disk access policy](docs/disk.md) also governs worktree cleanup, temporary file expiry and archive retention. Automatic cleanup starts disabled.

Use `TERRACE_FILE_SCOPE` or `--file-scope` to select how much of the filesystem the browser can preview and edit (`workspace` by default; `home` and `host` are opt-in).

| Scope | Files accessible to the web editor |
| --- | --- |
| `workspace` (default) | The current project's repositories, Worker worktrees, configured extra directories, uploads, and Library storage |
| `home` | Project paths plus the workspace scan root (the user's home by default) and `/tmp` |
| `host` | Paths accessible to the Terrace OS account |

After moving a deployment to a new home directory or mount path, set `TERRACE_PATH_ALIASES` to comma-separated `from=to` absolute path prefix pairs (for example, `TERRACE_PATH_ALIASES=/old/home=/new/home`) so historical `file://` links still resolve on read-only file endpoints (`info`, `raw`, `list`). Existing paths always take precedence, the longest matching prefix wins, writes never use aliases, and mapped targets still pass `TERRACE_FILE_SCOPE` and private Chat isolation checks. Invalid entries prevent `terrace serve` from starting.

### Project repositories and worktrees

Add repositories in **Project Settings → Repositories**. The default repository is the Coordinator's workspace and the fallback for new Workers. New directory bindings must be inside `TERRACE_SCAN_ROOT` under `workspace` scope. The `home` scope also permits `/tmp`. Non-Git directories support shared Workers.

Select a repository when creating a Worker. The Coordinator can pass its ID or name as `repo` to `spawn_worker_thread`, and optionally provide a checkout-relative `subdir` and a local Git `base_branch`. With no base override, Terrace uses `origin/HEAD` when available, preferring the corresponding local branch. Without that symbolic ref, it tries local `main`, then `master`, then the checked-out branch.

Managed worktrees live at `<data-dir>/worktrees/<project-id>/<thread-id>`. Set `TERRACE_WORKTREES_DIR` to use another directory. Use storage outside your repositories or a Git-ignored path inside the source checkout. Keep the configured root available for the lifetime of its managed worktrees. Branches use `terrace/<title-slug>-<short-thread-id>` with a numeric suffix when needed. Project worktree preparation runs in the selected repository's checkout.

When resolving a Worker, you can request checkout cleanup. Terrace removes a clean checkout only after its branch is merged into the recorded base. Immediate cleanup discards [recognized caches and unchanged setup copies](docs/disk.md#worktrees). Other ignored files block removal. The resolution reports why a checkout was kept. A worker whose checkout was removed remains available as a transcript.

### Database backup

Run `terrace backup-db` as the Terrace service account to create and integrity-check a standalone SQLite snapshot while the server is running. See the [backup options](docs/upgrade.md#back-up-the-database-before-a-cutover) for explicit paths and JSON output.

## Trust model and deployment

Run one instance per trusted operator or mutually trusted group. Users of an instance share its projects and the OS account that launches the agents. New projects default to **Standard** (`standard`) approval mode, with **Auto (local & git)** (`auto_local`) and **Auto (all)** (`auto_all`) selectable per project; interactive approval cards require an SSO-authenticated browser session.

Workers send blockers and questions to their owning Coordinator. Reply there after completing an external step. The Coordinator forwards the answer with the pending request ID so the worker can check again. A text reply grants no approval. Project policy and saved grants still apply to structured requests. Only the Coordinator can open a new approval card. Human-only steps such as signing in remain dependencies even under **Auto (all)**.

Git worktrees isolate checkouts. With unrestricted execution off, Claude Code uses `acceptEdits`, Codex runs `app-server --stdio` with `workspace-write` sandboxing and an approval policy of `never`, Pi exposes read-only built-in tools and the capability-checked Project Hub, and the optional Antigravity (`agy`) driver uses its configured permission mode. The Claude Code, Codex, and Antigravity default modes can apply edits without a prompt. To explicitly grant unrestricted agent execution, pass `--unrestricted-agents` or set `TERRACE_UNRESTRICTED_AGENTS=1`. Keep the OS account's filesystem access and credentials scoped to the projects it serves.

The default server binds to loopback. For remote access, use HTTPS and an authenticating reverse proxy over a private Unix socket. Set `TERRACE_REQUIRE_SSO=1` and set `TERRACE_ORIGIN` to the public scheme and authority. The proxy must strip client-supplied `X-Sso-User` and `X-Sso-Sub` headers and forward verified identity on HTTP and WebSocket requests.

### Fast single-user mobile PWA with Tailscale Serve

If you already use Tailscale with HTTPS enabled on your tailnet, you can reach Terrace on iOS or Android over private HTTPS in three steps—no public port or Caddyfile required:

```sh
# 1. Start Terrace on loopback, trusting your tailnet HTTPS origin and Tailscale identity headers
TERRACE_ORIGIN=https://<machine>.<tailnet>.ts.net TERRACE_REQUIRE_SSO=1 \
  TERRACE_TRUSTED_PROXIES=127.0.0.1/32,::1/128 \
  TERRACE_AUTH_USER_HEADER=Tailscale-User-Name TERRACE_AUTH_SUB_HEADER=Tailscale-User-Login \
  terrace serve
# 2. Proxy loopback :8088 over private tailnet HTTPS (auto-TLS; strips spoofed identity headers)
tailscale serve --bg 8088
# 3. Open https://<machine>.<tailnet>.ts.net on your phone and choose "Add to Home Screen"
```

> This shortcut is for a single-user dev box. On shared or multi-user hosts where untrusted local processes could connect to `127.0.0.1:8088`, use the private Unix socket + Caddy setup below instead.

To get approvals and questions as push notifications, open Terrace from the Home Screen icon, tap the bell in the sidebar footer, choose **Turn on for this device**, allow notifications, and send a test. iOS delivers push only to the Home Screen app, not to a Safari tab. Mute a project from its Settings tab.

### Reverse proxy and service managers

- **Linux.** Adapt the [systemd unit](examples/terrace.service.example) to your service account and the [Caddy configuration](examples/Caddyfile.example) to your domain and authentication service. The examples use `/run/terrace/web.sock` and serve Terrace at `/projects/`. The unit enables detached turns with `TERRACE_DETACHED_TURNS=1` and uses `KillMode=process` so active turns can survive a service restart. Follow the [upgrade guide](docs/upgrade.md) to switch binaries while turns are running.
- **macOS.** Run `terrace serve` in the foreground or configure a per-user launchd agent with the absolute binary path and `serve` in `ProgramArguments`. Set the data directory, `PATH`, and provider environment for that account. Use short paths for Unix sockets.

See [SECURITY.md](SECURITY.md) for the deployment checklist and private vulnerability reporting.

## Provider Terms & Credentials

Terrace is a pure local process orchestrator. It invokes your locally installed CLIs over their standard interfaces—it never modifies vendor CLI binaries, never extracts, stores, or proxies OAuth tokens, and never resells or pools credentials.

- **User responsibility:** You are solely responsible for complying with each provider's Terms of Service and authenticating each CLI with eligible credentials.
- **Recommended credentials for orchestration:** For third-party orchestration and automated workflows, use pay-as-you-go API keys or commercial cloud credentials (for example, the Anthropic Console API, Amazon Bedrock, Google Cloud Vertex AI, Microsoft Foundry, the OpenAI API, or OpenRouter / self-hosted endpoints via Pi).
- **Consumer plan restrictions:** Consumer subscription plans (such as Google Antigravity consumer plans under Section 6 and Anthropic consumer OAuth terms) restrict third-party wrappers and orchestrators. Only enable optional drivers (including `agy`) where permitted by your provider agreement and credentials.

## How Terrace Compares

Terrace sits in a specific niche: a **single static MIT Go binary** for self-hosted web/PWA orchestration and headless CLI automation over your favorite agent harnesses. Other tools make very reasonable—and different—tradeoffs:

| Category / Tools | Runtime & Deployment | Workflow Focus | When to pick it |
| --- | --- | --- | --- |
| **Terrace** *(this repo, MIT)* | Single static Go binary (`//go:embed`, pure-Go SQLite/FTS5); zero Node, Electron, Docker, or relay | Coordinator → parallel Git worktree Workers, native mid-turn steer across primary drivers, browser diff & safe land, headless `terrace exec`, detached turns | You run a Linux dev box, VPS, or Mac mini and want a lightweight self-hosted web/PWA workspace plus scriptable headless orchestration |
| **Electron / TS multi-agent ADEs** *(Orca, T3 Code, Paseo)* | Electron desktop app + Node/TS daemon (+ native mobile apps / relays) | Full desktop ADE with wide CLI/ACP support, native push notifications, embedded terminals/previews, and bot integrations | You want an all-in-one desktop suite with App Store push notifications and rich IDE-style previews |
| **First-party desktop & cloud tools** *(Claude Code Desktop/Remote, Codex App)* | Vendor desktop app or vendor cloud relay | Native `--worktree`, Agent Teams / subagents, zero-config first-party experience | You work within one vendor ecosystem and don't need cross-provider mixing, Linux self-hosted web UI, or a local multi-driver ledger |
| **Go TUI & tmux orchestrators** *(Gas Town, Claude Squad)* | Go CLI + tmux (+ Dolt/Beads for Gas Town) | Pure terminal multi-session management and large-fleet tmux workflows | You live exclusively in the terminal and don't need browser diff review, inline comments, or mobile PWA triage |
| **Mobile-first remote relays** *(Happy, Hapi)* | Native mobile apps / PWA + E2E encrypted relay | Seamless local-terminal ↔ phone session handoff and AFK approvals | Your priority is zero-config phone continuation of a single terminal session rather than Coordinator/Worker branch orchestration |
| **CLI config & provider switchers** *(`cc-switch`)* | Desktop config utility (Rust) | Manages API keys, model endpoints, and profiles across coding CLIs | **Complementary, not competing** — Terrace spawns your locally configured CLIs, so profiles managed by `cc-switch` work directly |

### FAQ

- **Why invoke native CLIs instead of building another agent harness?** Your favorite agent harnesses already handle tool loops, context compaction, and model-specific quirks well. Invoking your local coding-agent CLIs over their standard structured interfaces keeps Terrace small, avoids patching vendor binaries or proxying OAuth tokens, and lets you use your own API keys or authorized commercial cloud credentials.
- **What is Terrace's security and trust boundary?** Terrace is built for a single operator or mutually trusted small team—not multi-tenant public SaaS. Defaults lock to `127.0.0.1`, `workspace` file scope, and `standard` approval mode; each turn gets a scoped per-turn MCP capability token over a private Unix socket so Workers cannot invoke Coordinator-only `spawn`/`land` tools. Process isolation relies on the OS service account and each CLI's own sandbox.
- **Why deep structured drivers instead of a generic PTY wrapper, and why BYO reverse proxy for mobile?** Integrating each local coding-agent CLI's structured protocol lets us ship native mid-turn steer, structured live traces, and local usage/quota pacing rather than scraping a raw terminal. Keeping remote access BYO (3-command Tailscale Serve or Caddy + SSO) means your prompts, code, and diffs never pass through a hosted relay. Share your setup or ask questions in [GitHub Discussions](https://github.com/lyu-xg/terrace/discussions).

## Architecture

The browser reaches the Go server over HTTP and WebSocket. Terrace stores project state in SQLite and uses FTS5 for local search. The Orchestrator launches agent CLI subprocesses, and each turn gets its own capability for calling Project Hub tools through the MCP bridge.

The binary serves the embedded UI by default. During frontend development, run `TERRACE_STATIC_DIR="$PWD/static" ./terrace serve` from a checkout to serve assets from disk. Browser reloads pick up edits without a Go rebuild.

```mermaid
flowchart LR
    Browser["Browser UI"]
    subgraph Binary["terrace Go binary"]
        Embedded["HTML, CSS, JS and icons via //go:embed"]
        Serve["terrace serve"]
        Orchestrator["Orchestrator and local MCP hub"]
        Bridge["terrace mcp-bridge"]
    end
    Browser <-->|"HTTP and WebSocket"| Serve
    Embedded --> Serve
    Serve <--> Orchestrator
    Serve <--> State["SQLite and FTS5"]
    Orchestrator <--> Worktrees["Git worktrees"]
    Orchestrator --> CLI["Local coding-agent CLI subprocess"]
    CLI <-->|"MCP over stdio"| Bridge
    Bridge <-->|"Turn capability over Unix socket"| Orchestrator
```

## Community

- [GitHub Discussions](https://github.com/lyu-xg/terrace/discussions) — Q&A and Show & Tell.
- [GitHub Issues](https://github.com/lyu-xg/terrace/issues) — bug reports and scoped feature requests.

## License

Terrace is licensed under the [MIT License](LICENSE). Third-party Go modules, inherited upstream notices, and vendored frontend assets (including KaTeX) are listed in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).

---

[Discussions](https://github.com/lyu-xg/terrace/discussions) · [Contributing](CONTRIBUTING.md) · [Changelog](CHANGELOG.md) · [Security](SECURITY.md) · [MIT License](LICENSE) · [Third-Party Notices](THIRD_PARTY_NOTICES.md)
