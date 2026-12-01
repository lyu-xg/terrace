# Changelog

This changelog follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and [Semantic Versioning](https://semver.org/).

## [1.0.0] - 2026-11-30

### Added

- Run a Coordinator and parallel Workers in separate Git worktrees. Open them side by side with compact single-row thread headers (44 px desktop, 46 px mobile) aligned flush across panes, inspect branch status, checks, and unified diffs with inline comments from a single dismissible 30 px bottom Git bar, and land changes from the workspace.
- Orchestrate Claude Code, Codex, and Pi as primary drivers (plus optional local CLI drivers such as Antigravity where permitted by provider terms). Set Coordinator and Worker defaults per project and choose an effort level supported by the selected model.
- Native mid-turn steer across all three primary drivers: Claude Code (`stream-json` bidirectional steering and native base64 image input), Codex (`app-server --stdio` `turn/steer` with CAS `expectedTurnId`, live `agentMessage/delta` streaming, and online token usage), and Pi (`--mode rpc`), with graceful cancel-and-restart fallback for optional drivers that do not support in-turn steer.
- Queue follow-ups and follow live work traces that fold when a turn finishes. The **Needs your input** list collects pending handoffs and approval requests. New projects default to Standard (`standard`) approval mode, with `auto_local` and `auto_all` selectable per project.
- Show immediate local photo thumbnails and file chips with cancel and retry controls while uploads are in progress, and preview images inline in the Project Library.
- Find transcript messages through Quick Jump, resume at the last-read marker, and quote-reply to any message block on mobile with a left swipe. Preview workspace files from conversation and diff links, and keep shared context in Project Memory and the Library.
- Inspect recorded turn and token totals in Usage. Supported provider quota windows show reset countdowns and compare quota used with elapsed time.
- Opt in to detached turn supervisors that let active agent turns continue through a service restart.
- Run the Coordinator from scripts or chat bots with `terrace exec` (ephemeral, persistent persona, or shared daemon thin-client mode) and create an integrity-checked SQLite snapshot with `terrace backup-db`.

### Changed

- Package the Go server, MCP bridge, and responsive web UI in one static binary, with third-party license notices in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md) included in source and release archives. Frontend development can serve live assets from `TERRACE_STATIC_DIR`.
- Bind to loopback by default, support authenticated reverse proxies over a private Unix socket, and protect Project Hub calls with per-turn MCP capabilities.
- Store local state in the per-user XDG data directory by default and restrict browser file access to `workspace` scope by default (`home` and `host` scopes are opt-in via `TERRACE_FILE_SCOPE` or `--file-scope`).

[1.0.0]: https://github.com/lyu-xg/terrace/releases/tag/v1.0.0
