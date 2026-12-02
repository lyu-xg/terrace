<div align="center">
  <img src="static/icons/icon.svg" alt="Terrace logo" width="68" height="68" />
  <h1>Terrace</h1>
  <p><strong>Orchestrate Claude Code, Codex, and Pi in parallel Git worktrees from one local-first browser workspace.</strong></p>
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
    <a href="#architecture">Architecture</a>
  </p>
</div>

<br />

![Terrace live workflow: Coordinator delegates to parallel Git-worktree Workers, split-pane diff and runtime inspection, and provider quota pacing](docs/terrace-demo.webp)

<p align="center"><sub>A Coordinator breaks a task into parallel Git-worktree Workers across Claude Code and Codex, streams live traces, opens branch diffs in the browser, and tracks provider quota pacing.</sub></p>

## Why Terrace

Running multiple coding agents in separate terminals breaks down as soon as two branches edit overlapping files, a turn needs mid-flight correction, or you step away from your desk. Terrace invokes your locally installed coding CLIs with your own API keys or authorized provider credentials inside a single Go binary—web UI, SQLite/FTS5 store, worktree manager, and Unix-socket MCP hub included.

- **One static Go binary.** No Node runtime, Docker stack, or external database. Run `./terrace serve` and open `http://127.0.0.1:8088/`.
- **Zero CLI lock-in.** Mix **Claude Code**, **OpenAI Codex**, and **Pi** (with OpenRouter, Anthropic, OpenAI, or custom providers) in the same project. Pick the runtime, model, and reasoning effort per thread or set Coordinator and Worker defaults per project.
- **Real Git worktree isolation.** Each coding Worker runs on its own branch (`terrace/<slug>-<short-id>`) and checkout, with optional setup hooks, split-pane review with unified diff inspection, inline review comments, and one-click landing.
- **Native mid-turn steer and detached turns.** Steer active turns in place across all three primary drivers—Claude Code (`stream-json` bidirectional steering + native base64 image input), Codex (`app-server --stdio` `turn/steer` with CAS `expectedTurnId`, live `agentMessage/delta` streaming, and online token usage), and Pi (`--mode rpc`)—with graceful cancel-and-restart fallback for optional drivers that do not support in-turn steer. Follow live work traces that fold once turns settle, **Queue** follow-ups, and opt into detached turn supervisors (`TERRACE_DETACHED_TURNS=1`) that survive service restarts.
- **Mobile PWA built for triage.** Install on iOS or Android, left-swipe any message block to quote-reply, inspect Worker diffs, and resolve pending approvals in **Needs your input**.
- **Provider quota pacing alongside usage.** Open **Usage** or run `/usage` to inspect recorded turn/token totals next to reset countdowns and usage-vs-cycle pacing (`Under pace`, `On pace`, `Ahead of pace`) for supported CLIs that expose local quota windows.

## Workspace Tour

### Coordinator + Parallel Workers

Compact single-row thread headers (44 px desktop, 46 px mobile) align flush across split Coordinator and Worker panes, while a single dismissible 30 px bottom Git strip consolidates branch status, diffstat, checks, inline diff review, and landing controls. Switch a thread's runtime and reasoning effort on the fly, see immediate local photo thumbnails and file chips with cancel/retry while uploads are in progress, and preview images inline in the Project Library alongside shared Project Memory, Quick Jump (`Ctrl/⌘+K`), and Workspace File Preview (`Ctrl/⌘+P`).

![Terrace desktop workspace with Coordinator and Worker conversations side by side in a fictional project](docs/terrace-workspace.png)

### Mobile PWA

Use the same workspace from your phone over an authenticated reverse proxy. Left-swipe any assistant block to quote-reply, check Worker commit diffstats and land branches, or monitor quota windows on the go.

![Terrace mobile PWA showing left-swipe quote-reply in the Coordinator, Worker Git diff and land controls, and responsive provider quota pacing](docs/terrace-mobile.png)

### Provider Quota Pacing & Local Ledger

Track recorded turns, input/output/cache/thinking tokens, and telemetry coverage by driver, model, and project alongside live provider reset windows.

![Terrace Usage dialog showing provider quota pacing and the local usage ledger with sample data](docs/terrace-usage.png)

## Quick Start

Install Git for worktree features and configure at least one supported CLI with your own API keys or authorized provider credentials as the OS account that will run Terrace. When only one CLI is installed, Terrace selects it automatically.

| Runtime | Executable | Path override | Notes |
| --- | --- | --- | --- |
| Claude Code | `claude` | `CLAUDE_BIN` | Primary driver (`stream-json` native steer & base64 image input); configure API key or commercial cloud credentials (Bedrock, Vertex AI, Foundry) |
| OpenAI Codex | `codex` | `CODEX_BIN` | Primary driver (`app-server --stdio` native steer, live streaming & online token usage); configure OpenAI API or authorized provider credentials |
| Pi | `pi` | `PI_BIN` | Primary driver (`--mode rpc` native steer); configure a model provider (OpenRouter, Anthropic, OpenAI, Ollama, etc.) |
| Antigravity | `agy` | `AGY_BIN` | Optional driver (cancel-and-restart steer fallback); enable only where permitted by your provider agreement and credentials |

Terrace looks for executables in `~/.local/bin` and on `PATH`. Review [Provider Terms & Credentials](#provider-terms--credentials) before orchestrating any CLI.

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

## Headless CLI (`terrace exec`)

Run Terrace from scripts, cron jobs, CI checks, or chat bots without starting a browser session. `terrace exec` runs the in-process Orchestrator and MCP hub, waits for spawned parallel Workers and the Coordinator's final synthesis by default (`--wait-workers=true`), and writes only the consolidated reply to `stdout` (progress logs go to `stderr`).

```sh
# One-shot parallel run in an ephemeral temporary data directory (auto-cleaned on exit)
terrace exec --cwd /path/to/repo "Audit auth and SQLite migrations in parallel"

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

## Local state and file access

Terrace stores SQLite, Memory, the Library, uploads, and worktrees under `$XDG_DATA_HOME/terrace` or `~/.local/share/terrace` by default. Set `TERRACE_DATA_DIR` (or use `--data-dir`) to choose another location. The bundled SQLite driver includes FTS5. Install `pdftotext` if you want PDF text extraction.

Use one server process per data directory. When migrating an existing deployment, keep its data directory and workspace paths available so uploads, Library files, and worktrees still resolve. Follow the [upgrade guide](docs/upgrade.md) to back up the database and switch binaries.

Use `TERRACE_FILE_SCOPE` or `--file-scope` to select how much of the filesystem the browser can preview and edit (`workspace` by default; `home` and `host` are opt-in).

| Scope | Files accessible to the web editor |
| --- | --- |
| `workspace` (default) | The current project's repositories, Worker worktrees, configured extra directories, uploads, and Library storage |
| `home` | Project paths plus the workspace scan root (the user's home by default) and `/tmp` |
| `host` | Paths accessible to the Terrace OS account |

### Project repositories and worktrees

Add repositories in **Project Settings → Repositories**. The default repository is the Coordinator's workspace and the fallback for new Workers. New directory bindings must be inside `TERRACE_SCAN_ROOT` under `workspace` scope. The `home` scope also permits `/tmp`. Non-Git directories support shared Workers.

Select a repository when creating a Worker. The Coordinator can pass its ID or name as `repo` to `spawn_worker_thread`, and optionally provide a checkout-relative `subdir` and a local Git `base_branch`. With no base override, Terrace uses `origin/HEAD` when available, preferring the corresponding local branch. Without that symbolic ref, it tries local `main`, then `master`, then the checked-out branch.

Managed worktrees live at `<data-dir>/worktrees/<project-id>/<thread-id>`. Set `TERRACE_WORKTREES_DIR` to use another directory. Use storage outside your repositories or a Git-ignored path inside the source checkout. Keep the configured root available for the lifetime of its managed worktrees. Branches use `terrace/<title-slug>-<short-thread-id>` with a numeric suffix when needed. Project worktree preparation runs in the selected repository's checkout.

When resolving a Worker, you can request checkout cleanup. Terrace removes a checkout only when it is clean, contains no ignored files, and its branch is already contained in its recorded base. The resolution reports why a checkout was kept. A worker whose checkout was removed remains available as a transcript.

### Database backup

Run `terrace backup-db` as the Terrace service account to create and integrity-check a standalone SQLite snapshot while the server is running. See the [backup options](docs/upgrade.md#back-up-the-database-before-a-cutover) for explicit paths and JSON output.

## Trust model and deployment

Run one instance per trusted operator or mutually trusted group. Users of an instance share its projects and the OS account that launches the agents. New projects default to **Standard** (`standard`) approval mode, with **Auto (local & git)** (`auto_local`) and **Auto (all)** (`auto_all`) selectable per project; interactive approval cards require an SSO-authenticated browser session.

Git worktrees isolate checkouts. With unrestricted execution off, Claude Code uses `acceptEdits`, Codex runs `app-server --stdio` with `workspace-write` sandboxing and an approval policy of `never`, Pi exposes read-only built-in tools and the capability-checked Project Hub, and the optional Antigravity (`agy`) driver uses its configured permission mode. The Claude Code, Codex, and Antigravity default modes can apply edits without a prompt. To explicitly grant unrestricted agent execution, pass `--unrestricted-agents` or set `TERRACE_UNRESTRICTED_AGENTS=1`. Keep the OS account's filesystem access and credentials scoped to the projects it serves.

The default server binds to loopback. For remote access, use HTTPS and an authenticating reverse proxy over a private Unix socket. Set `TERRACE_REQUIRE_SSO=1` and set `TERRACE_ORIGIN` to the public scheme and authority. The proxy must strip client-supplied `X-Sso-User` and `X-Sso-Sub` headers and forward verified identity on HTTP and WebSocket requests.

- **Linux.** Adapt the [systemd unit](examples/terrace.service.example) to your service account and the [Caddy configuration](examples/Caddyfile.example) to your domain and authentication service. The examples use `/run/terrace/web.sock` and serve Terrace at `/projects/`. The unit enables detached turns with `TERRACE_DETACHED_TURNS=1` and uses `KillMode=process` so active turns can survive a service restart. Follow the [upgrade guide](docs/upgrade.md) to switch binaries while turns are running.
- **macOS.** Run `terrace serve` in the foreground or configure a per-user launchd agent with the absolute binary path and `serve` in `ProgramArguments`. Set the data directory, `PATH`, and provider environment for that account. Use short paths for Unix sockets.

See [SECURITY.md](SECURITY.md) for the deployment checklist and private vulnerability reporting.

## Provider Terms & Credentials

Terrace is a pure local process orchestrator. It invokes your locally installed CLIs over their standard interfaces—it never modifies vendor CLI binaries, never extracts, stores, or proxies OAuth tokens, and never resells or pools credentials.

- **User responsibility:** You are solely responsible for complying with each provider's Terms of Service and authenticating each CLI with eligible credentials.
- **Recommended credentials for orchestration:** For third-party orchestration and automated workflows, use pay-as-you-go API keys or commercial cloud credentials (for example, the Anthropic Console API, Amazon Bedrock, Google Cloud Vertex AI, Microsoft Foundry, the OpenAI API, or OpenRouter / self-hosted endpoints via Pi).
- **Consumer plan restrictions:** Consumer subscription plans (such as Google Antigravity consumer plans under Section 6 and Anthropic consumer OAuth terms) restrict third-party wrappers and orchestrators. Only enable optional drivers (including `agy`) where permitted by your provider agreement and credentials.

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
    Orchestrator --> CLI["claude, codex, pi, or optional agy subprocess"]
    CLI <-->|"MCP over stdio"| Bridge
    Bridge <-->|"Turn capability over Unix socket"| Orchestrator
```

## License

Terrace is licensed under the [MIT License](LICENSE). Third-party Go modules, inherited upstream notices, and vendored frontend assets (including KaTeX) are listed in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).

---

[Contributing](CONTRIBUTING.md) · [Changelog](CHANGELOG.md) · [Security](SECURITY.md) · [MIT License](LICENSE) · [Third-Party Notices](THIRD_PARTY_NOTICES.md)
