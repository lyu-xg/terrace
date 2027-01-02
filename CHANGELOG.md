# Changelog

This changelog follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and [Semantic Versioning](https://semver.org/).

## [Unreleased]

## [1.5.21] - 2027-01-03

### Added

- **Opt-in read-only `TERRACE_PATH_ALIASES` fallback**: Support comma-separated `from=to` absolute path prefix aliases with fail-fast startup validation and longest-prefix matching for read-only file endpoints (`info`, `raw`, `list`) when historical links point to missing pre-migration paths, preserving literal `#L` filename symmetry, write isolation (`PUT /files/content` never aliases), symlink safety, `privateChatPath` protection, and `TERRACE_FILE_SCOPE` boundaries (#248).

### Fixed

- **Fold local cross-project replies into outbound peer bar**: Atomically link the answering Coordinator's local `assistant` reply to the caller's `peer_reply` receipt inside `finishPeerDelivery` (single-hop, multi-hop synthesis, and detached completions; zero DB migration) and propagate it on `message.done`, rendering local peer replies collapsed in the outbound peer exchange bar with jump links while preserving full thinking/tool traces, dispatched workers, local media links, and approvals/choices when expanded (#249).

## [1.5.20] - 2027-01-02

### Fixed

- **Choice & approval cards stay above post-steer replies**: Native soft steer (including auto soft-steered choice answers) now preserves a completed pre-steer assistant anchor row inside the split transaction and repoints pre-steer `thread_requests.source_message_id` to that anchor, preventing answered choice/approval cards from rendering underneath subsequent replies (#246).
- **Detached restart & frontend race protection**: Persisted `RequestAnchors` atomically in detached split state for restart recovery (`needs_user` and final summary updates), unified `turnOwnsRequest` across channel fallback and worker clarifications, and added per-thread `splitAnchors` guards on the web client across choices, approvals, and `pending_request` updates (#246).

## [1.5.19] - 2027-01-01

### Added

- Schema 58 stores outbound mode and execution policy on direct-chat autobind policies. Both apply when creating a binding in a new or existing project.
- The operator socket supports `terrace ops bridge configure` and `terrace ops project exec-policy`.

### Fixed

- Coordinators see the receiving project's approval mode. Federation drafts honor `auto_all` when the originating turn permits automatic approval.
- Runner bridges resolve saved agy model variants through the catalog. Restricted agy turns now report denied tools when no reply follows.
- Channel scheduling records permanent admission failures and advances the queue. Adapters can retry transient storage failures.

## [1.5.18] - 2027-01-01

### Added

- **Policy-bound runner bridge routing for Coordinators & opt-in Linux `bwrap` sandbox**: extend `ExecutionPolicy` with optional `runner_bridge` and sticky `sandbox_mode: "bwrap"` (default off), monotonically inherited across projects, channel bindings, Coordinators, spawned Workers, pipeline stages, and disabled-binding sticky threads, failing closed on conflicts, offline/incapable runners, and host-side `WorktreeSetupCmd`/`CheckCmd`. Support running Coordinators on designated low-privilege `terrace bridge` runners with server-authoritative MCP permissions and opt-in per-turn Linux `bwrap` pid+mount+uts namespace isolation (`--sandbox=bwrap`, `--sandbox-ro-bind`/`--sandbox-rw-bind`, canonical symlink checks, read-only per-turn attachment binds, and named `cli-home` persistent session mounts) (#242).
- **Opt-in Ed25519 short-lived turn identity tokens (`TERRACE_TURN_IDENTITY_TOKEN`)**: add a zero-dependency standard-library Ed25519 JWT issuer/verifier (`internal/identity`) with `0600` key storage, offline PKIX PEM / RFC 7517 OKP JWKS export (`terrace identity public-key`), strict protected-header validation, and opt-in `ExecutionPolicy.turn_identity_audience`. Inject fresh short-lived tokens across local CLIs, detached supervisors, capability-negotiated runner bridges, and `bwrap` sandboxes with full error/notice redaction, preserving immutable sender and group claims across spawned Workers and pipeline stages while emitting `actor_kind: "service"` for background, scheduled, and federation turns (#243).

### Notes

- Zero database migration (SQLite Schema 57 unchanged from `v1.5.16`–`v1.5.17`; Bridge wire v1 unchanged; zero new third-party Go dependencies).

## [1.5.17] - 2026-12-31

### Added

- **Touch swipe sidebar expand/collapse on tablet layouts**: extend touch swipe sidebar gestures beyond the `<= 760px` phone drawer to cover iPad/tablet portrait (`761-1023px`) and landscape (`>= 1024px`) collapsible sidebars via `setSidebarCollapsed` — swiping right in Coordinator/Chat expands a collapsed sidebar, swiping left on `#sidebar` or Coordinator/Chat prioritizes collapsing an expanded sidebar (restoring block-swipe quick reply once collapsed), while preserving phone drawer gestures, `< 1024px` back swipes, `.pane-splitter` drags, and horizontal scrolling (#240).

### Notes

- Zero database migration (SQLite Schema 57 unchanged from `v1.5.16`).

## [1.5.16] - 2026-12-31

### Added

- **Optional explicit channel outbound mode & internal failure alerts**: add opt-in per-binding `outbound_mode: "explicit"` via idempotent SQLite Schema 57 migration (`channel_bindings.outbound_mode`, `channel_delivery_state`, `channel_ops_alerts`), gating all implicit agent-turn chat deliveries (final replies, steer splits, `ask_user` cards, crash recovery, turn failures, and guardrail alerts) at the transactional outbox boundary while keeping legacy bindings unchanged and authenticated external `/outbound/send` / `terrace channel send` proactive sends available. Add persistent 1-shot anti-silent-drop decision nudges for direct-chat turns (exempting `channel_no_reply`, soft-steer splits, blocked `ask_user`/approval turns, background turns, and disabled bindings), atomic retirement of queued/leased legacy implicit outbox rows on cutover to `explicit`, owner/operator `channel-ops-alerts` API & `terrace channel alerts` CLI, and default `reply_to_message_id` inheritance with explicit `inherit_reply` override on `channel_send` (#236).
- **All / External conversation view toggle on channel-bound threads**: add a lightweight segmented `All` / `External` (`全部` / `外部对话`) view switcher in channel-bound thread headers (hidden on non-channel threads and Chat mode) that filters the timeline to genuine external channel dialogue (inbound messages, non-silent `channel_outbound` messages, and legacy delivered replies without internal tool folds or notices), with empty-state restore, live WS sync, and automatic fallback to `All` on QuickJump, Attention jump, and hidden reply-quote jump (#237).
- **3-tier Conversation width preference in Settings -> General**: widen default conversation columns from `760px` to `880px` (`820px` compact / `940px` large) across Workspace and Chat views via shared CSS variables (`--conversation-max-width`, `--user-bubble-max-width`) and add a `Standard` / `Wide` (`1120px`) / `Full width` (`100%`) selector in **Settings -> General** with pre-paint `localStorage` persistence and cross-tab sync (#238).

### Notes

- Includes idempotent SQLite Schema 56 -> 57 migration (`channel_bindings.outbound_mode` empty default, `channel_delivery_state`, `channel_ops_alerts`, and automatic guardrail metadata backfill; opt-in with zero behavior change for existing legacy bindings).

## [1.5.15] - 2026-12-31

### Added

- **Per-project and per-binding `ExecutionPolicy` with environment allowlist isolation**: add opt-in `exec_policy` configuration on projects and channel bindings (`env_mode: "allowlist"`, `env_allow`, `env_set`, and `unrestricted: false`) via idempotent SQLite Schema 56 migration (`exec_policy_json` columns, backward-compatible empty default). Policies merge monotonically (intersection of allowlists, sticky restriction) across project/binding scopes, spawned workers, task/pipeline ownership, disabled-binding in-flight/queued turns, compaction/heartbeat/fork turns, and `RunBranchCheck`/`PrepareWorktree` setup/check commands. Enforce across all workspace drivers (`agy`, `agy_acp`, `claude`, `codex`, `codex_fork`, `pi`), detached runners, and remote bridge capability checks (fail-closed on bridges lacking `exec_policy` support), blocking injection-equivalent environment keys and preventing `env_set` from overriding runtime path variables (#233).

### Changed

- **Longer live thinking excerpts scaled to body typography**: raise live thinking excerpt limits to 80 CJK / 160 Latin characters and stop truncating active streaming paragraphs at the first comma so wide viewports display complete thoughts while mobile viewports cleanly single-line ellipsize; scale live thinking/activity excerpt font size with the user's selected body text size (`calc(var(--fs-body) - 0.5px)` -> `13.5 / 14.5 / 15.5px`) in `--text-secondary`, enlarge the orbiting sparkle indicator to `22px` and tool icon to `16px`, and keep trailing `· elapsed >` metadata at `13px` in `--text-muted` (#234).

### Notes

- Includes idempotent SQLite Schema 55 -> 56 migration (`projects.exec_policy_json`, `channel_bindings.exec_policy_json`; opt-in empty default with zero behavior change for existing projects and bindings).

## [1.5.14] - 2026-12-31

### Fixed

- **Auto soft-steer for choice answers during active turns**: when a user selects an \`ask_user\` card option while the thread is still running and the new answer sits at the front of the queue, automatically attempt native/soft steer across both in-process and detached turns (preserving \`[Choice answer]\` context and \`ChoiceRequestID\`), falling back safely to queued delivery without ever canceling or restarting the running turn (#231).
- **Lock queued choice replies**: treat \`ChoiceRequestID\` queue items as protected request replies (\`IsRequestReply: true\`), blocking queue edits and removals on the backend and hiding edit/remove actions in the composer queue tray (#231).
- **Normalize assistant author labels without trailing colon**: omit the \`:\` separator when a thread uses the default/unspecified model (eliminating \`agy:\` labels), strip trailing colons on historical rows across Workspace, Chat, and search views, and attribute both label formats consistently in usage reports (#231).

### Notes

- Zero database migration (SQLite Schema 55 unchanged from \`v1.5.0\`–\`v1.5.13\`).

## [1.5.13] - 2026-12-31

### Added

- **Scoped \`record_only\` channel recorder credentials**: add repeatable \`--channel-recorder id=token_file\` alongside \`--channel-adapter\` so mirror-only callers can authenticate strictly to \`POST /channel/v1/outbound/record\` for their bound adapter while receiving \`403 Forbidden\` on \`/outbound/send\`, \`/events\`, \`/outbox*\`, and all other \`/channel/v1/*\` routes, rejecting duplicate tokens across flags (#229).
- **Binding-scoped quoted outbound recall & watermark observability**: resolve explicitly quoted historic outbound/mirrored \`platform_message_id\` references strictly within active binding boundaries (even beyond the 10-row unseen window or already-consumed watermark) with UTF-8-safe 2,400-byte truncation, deduplication, and control/bidi sanitization without misadvancing \`outbound_seen_seq\`; expose per-thread \`outbound_seen_seq\` and \`unseen_outbound_count\` on \`GET /api/projects/{id}/channel-bindings\` and log content-free truncation metrics (#229).
- **\`project_memory_patch\` metadata updates**: add \`project_memory_patch\` MCP tool and \`PatchMemory\` DB operation to update \`pinned\` and/or \`superseded_by\` by \`item_id\` within the caller's project without rewriting \`content\`, supporting atomic \`expected_updated_at\` optimistic concurrency checks, self-reference rejection, and standard write-permission enforcement (#229).

### Notes

- Zero database migration (SQLite Schema 55 unchanged from \`v1.5.0\`–\`v1.5.12\`).

## [1.5.12] - 2026-12-31

### Added

- **Live thinking excerpt carousel & Chat thinking passthrough**: stream thinking-only `work_trace` events in Chat mode with strict allowlist isolation (never tools or commentary, muted during compaction, recorded `worked_ms`, `PromoteChat` remains content-only), and replace the bordered live thinking pill with a quiet, borderless single-line excerpt row featuring a 3-sparkle orbiting indicator, feathered left-to-right mask reveal (Chrome & Firefox verified, full `prefers-reduced-motion: reduce` support), deterministic Markdown heading and prose excerpt extraction with 2.6s dwell pacing, default-collapsed thinking details during `working`, and `Thought for <duration>` settled labels for thinking-only turns (#226).

### Fixed

- **Inline image budgeting & safe ACP media-limit retry**: add a unified in-memory inline image budgeter (`internal/driver/inline_media.go`) shared across `agy_acp`, `pi`, and `claude` enforcing a 25 MiB Base64 total budget with fair multi-image allocation, stepped quality/dimension downsampling (up to 2048px -> 1024px, JPEG q85 -> q60), pure-Go EXIF orientation (1–8, MM/II), white-background alpha compositing, decompression-bomb pixel/WebP frame checks (50MP / 64MiB) using pure-Go `golang.org/x/image v0.41.0` (no CGo), and filename-only graceful degradation without modifying disk originals. When `agy_acp` synchronously rejects `session/prompt` for inline media limits before any tool activity, permission request, output, or steer, automatically retry once with text alone in the same session (#227).

### Notes

- Zero database migration (SQLite Schema 55 unchanged from `v1.5.0`–`v1.5.11`).

## [1.5.11] - 2026-12-30

### Fixed

- **Feishu rich-text Markdown currency escaping (`channel-feishu`)**: escape unescaped currency dollar signs (single `$` followed by an ASCII digit, outside fenced/inline code, `<at>` mentions, bare URLs, CommonMark §6.3 link destinations/titles, and `$$` display math) to `\$` strictly when building Feishu `post` (`tag: "md"`) payloads, preventing Feishu's client Markdown parser from treating even counts of `$` on a line as inline math and breaking adjacent `**...**` bold spans. Plain-text sends, spool segments, and `230001`/`230025` text fallback retries remain unescaped, and `wireSize` budgets for the extra escape bytes under Feishu's 30 KB post limit (#224).

### Notes

- Zero database migration (SQLite Schema 55 unchanged from `v1.5.0`–`v1.5.10`).
- This release only changes `contrib/channel-feishu/`; core `terrace` server behavior is identical to `v1.5.10`.

## [1.5.10] - 2026-12-30

### Changed

- **Disposable cache cleanup for \`cleanup_worktree=true\`**: share a strict ignored-file safety classifier across \`BranchReview\`, \`land_worker_thread\`, \`resolve_worker_thread\`, and Janitor so clean merged worktrees containing only disposable build/test caches under git-ignored directories or unmodified \`PrepareWorktree\` setup copies are removed immediately instead of blocked by \`cleanup_files\`, while continuing to protect non-cache ignored outputs, credentials, nested \`.git\` repositories, and special files (#222).
- **Janitor recovery for \`resolved\` worktrees**: add \`resolved_idle_hours\` (default \`24\`, backward compatible with existing \`janitor.json\`, configurable in Settings -> Disk), archive unmerged \`local\` commits on expired \`resolved\` workers into verified incremental Git bundles (\`.bundle\`, expired alongside \`.tar.zst\` under \`retention_days\`, with rollback on publish failure and unmerged branch refs preserved) before removing the checkout, safely skip external symlink targets without deleting them, and reconcile missing \`resolved\` checkouts to \`worktree_cleaned=1\` without changing thread activity dates (#222).

### Notes

- Zero database migration (SQLite Schema 55 unchanged from \`v1.5.0\`–\`v1.5.9\`).

## [1.5.9] - 2026-12-30

### Changed

- **Stronger interactive selection prompting**: update Coordinator prompts and the \`ask_user\` tool description to prefer interactive selection cards whenever offering 2–6 concrete options (plans, tradeoffs, preferences, scope, or next steps) instead of plain-text \`1. 2. 3. 4.\` numbered lists, while keeping risk approvals strictly on \`request_approval\` (#220).
- **Immediate PWA Web Push for selection cards & per-thread presence scoping**: treat \`ask_user\` choice cards as immediately settled so Web Push delivers during streaming turns without waiting for turn end or \`SettleWait\`, and scope browser presence suppression to currently visible conversation \`thread_ids\` (\`PresentInThread\`) so active viewing of another thread or project no longer suppresses PWA notifications on mobile/desktop (backward compatible with older clients) (#220).

### Notes

- Zero database migration (SQLite Schema 55 unchanged from \`v1.5.0\`–\`v1.5.8\`).

## [1.5.8] - 2026-12-30

### Changed

- **Fail-closed outbound delivery for background channel turns**: background and inherited channel turns (`!origin.FromChat()`, such as `worker_report` / background task updates) now keep their final assistant text, interrupted turns, pending choices, and crash/error states internal (`SilentReason: "internal_turn"` / `"interrupted"`) and never auto-enqueue to `channel_outbox`; Coordinators report to the chat explicitly via `channel_send`, which inherits original reply/topic targeting across `shared`, `per_topic`, and `on_reply` modes (preserving explicit `reply_to_message_id` overrides and safe top-level fallback when an inherited target is no longer valid). Direct human channel turns (`origin.FromChat()`) retain automatic final reply delivery and now automatically suppress the segment's final reply (`SilentReason: "channel_send"`) once `channel_send` succeeds (`queued` or `duplicate`), resetting per-segment across native steers while keeping the 5-send per-turn quota and detached crash-recovery persistence (#218).

### Fixed

- **Remote Agent Bridge reconnect grace & half-open socket recovery**: give accepted and restored remote Bridge turns a 10-minute reconnect grace window while preserving the 45-second connection lease, 30-second offer TTL, and 45-second deadline clamp when canceled; lower Bridge client read timeout to 35s with a 10s reconnect backoff cap and continuous local heartbeat renewal until `bridge.retain` or grace expiry so transient network blips or server restarts no longer terminate healthy remote workers (#216).
- **Quick Jump & Chat search results scrolling**: pin `#quickjump-input` above a single unified `.quickjump-results` scroll container, reset nested `.thread-list` overflow/overscroll traps, and add flex height constraints (`flex: 1 1 0%; min-height: 0;`) to `.chat-list` and `.modal-body` so search results scroll smoothly by wheel and keyboard across Firefox and Chrome on desktop and narrow viewports (#217).

### Notes

- Zero database migration (SQLite Schema 55 unchanged from `v1.5.0`–`v1.5.7`).
- Wire v1 backward compatible with existing remote Bridge clients; upgrade remote Bridge binaries to `v1.5.8` to enable the 35s half-open detection and offline heartbeat renewal on the client side.

## [1.5.7] - 2026-12-29

### Added

- **Offline interactive 3D model file previews**: preview `.glb`, `.stl`, `.3mf`, and `.obj` workspace files (up to 50 MiB, zero CDN) using vendored Three.js `0.184.0` + `fflate` `0.8.2` (`static/model3d-viewer.js`), with orbit/pan/zoom, standard engineering views (Iso/Front/Right/Top/Fit), X/Y/Z clipping section planes, 2-point surface measurement, per-part visibility toggles, wireframe, reference grid, bounding-box dimensions, dark/light theme sync, strict external-URL blocking, and full WebGL resource cleanup (#211).
- **Offline code syntax highlighting, line numbers & `#L` anchor focus**: vendor offline `highlight.js` `11.11.1` (BSD-3-Clause, 34 languages, zero CDN) to add syntax highlighting, non-copyable line numbers, and read-only `#L<start>(-L<end>)` target-line highlighting + auto-scroll (aligned with Edit mode and verified byte-identical drag-selection copy in Chrome and Firefox) to workspace file previews, plus shared offline highlighting for Markdown fenced code blocks while preserving Mermaid and copy-text behavior (#213).
- **Per-browser Font size setting (`Settings -> General`)**: add a 3-tier **Font size** selector (`Compact` / `Standard` / `Large`) stored in `localStorage` (`terrace_font_size`) with zero-FOUC first-paint bootstrap and cross-tab sync (#214).

### Changed

- **Larger default reading typography**: raise the default (`Standard`) reading scale across conversations, Notes, composer, code blocks, file previews, sidebar items, and headers (body `14.5px -> 15.5px`, code `12–12.5px -> 13.5px`, sidebar/titles `13–13.5px -> 14–14.5px`) while preserving iOS `>= 16px` input zoom guards and Firefox line-height/glyph alignment (#214).

### Fixed

- **Antigravity (`agy`) ACP stale `AGENTS.md` cleanup**: remove any stale pre-`v1.5.3` `ctx/<thread>/AGENTS.md` file before spawning `agy acp --stdio` so resumed conversations no longer load obsolete CLI instructions or trigger 24 KB rule truncation warnings, while preserving CLI fallback regeneration (#212).
- **macOS 26+ Security Code AutoFill opt-out**: add `autocomplete="off"` to `#composer-input` and set `NSAutoFillRequiresTextContentTypeForOneTimeCodeOnMac = true` in `contrib/terrace-macos/Info.plist` (#212).

### Notes

- Zero database migration (SQLite Schema 55 unchanged from `v1.5.0`–`v1.5.6`).

## [1.5.6] - 2026-12-29

### Changed

- **Notes live-preview Markdown typography**: upgrade the CodeMirror live-preview Notes editor with true 24 px/level nested list indentation and stable hanging indents (keeping body edits aligned and revealing raw Markdown prefixes only when the caret enters the prefix), crisp geometric solid/hollow circle bullets, aligned multi-digit ordered list markers and task checkboxes, elevated inline code pills and distinct code blocks across dark and light themes, cleaner heading-to-body vertical rhythm, and spellcheck disabled by default while preserving byte-for-byte Markdown fidelity (#209).

### Notes

- Zero database migration (SQLite Schema 55 unchanged from `v1.5.0`–`v1.5.5`).

## [1.5.5] - 2026-12-29

### Added

- **Global Custom Instructions (`Settings -> General`)**: store instance-wide instructions atomically (`0600`, symlink-safe `os.OpenRoot` / `O_NOFOLLOW` reads, 16,000-rune UTF-8 limit) in `DataDir/global_instructions.json` via `GET`/`PUT /api/settings/global-instructions` (SSO + Origin enforced) and apply hot on the next turn across all Projects (local, detached, and remote Agent Bridges) and non-compact Chat turns while preserving role, sandbox, compact, and heartbeat isolation (#204).
- **Server-level driver disabling & MCP driver-choice scoping**: add `TERRACE_DISABLE_DRIVERS` and `terrace serve --disable-driver` (aligned with `terrace bridge --disable-driver`) so disabled drivers are never probed and are completely omitted from catalogs, `/api/meta`, `/api/config`, `/api/capabilities`, `/api/usage` quotas, bridge capability lists, `list_worker_runtimes` (including `include_unavailable=true`), and UI pickers while preserving read-only access to historical threads; attach dynamic eligible-driver enums to `compare_workers` and `create_project_task` alongside `spawn_worker_thread` (#205).

### Changed

- **Running Worker threads default to soft steer**: default/auto sends to active Worker threads now route directly through native soft steer (independent of `coordinator_running_mode`), hiding the redundant secondary Steer button while preserving explicit `mode=queue` requests and FIFO queuing/claiming for pending approvals, questions, and Worker handoffs (#207).
- **Quieter sidebar footer and steer UX**: hide the always-on connected sidebar WebSocket dot unless `.err` (preserving DOM status hooks) and remove the redundant steering-in-progress toast on successful steer (#206).

### Fixed

- **Activity trace auto-fold & multi-wave Antigravity (`agy`) replies**: automatically collapse `.activity-fold` once the final reply starts streaming or completes (while keeping post-reply manual expansion intact), and preserve settled earlier reply waves across `agy` CLI/ACP soft-steer and delayed background tool completions without demoting or clearing visible text (#203).

### Notes

- Zero database migration (SQLite Schema 55 unchanged from `v1.5.0`–`v1.5.4`).

## [1.5.4] - 2026-12-29

### Fixed

- **Antigravity (`agy`) ACP MCP bridge cleanup**: remove any stale per-thread `.agents/plugins/project-hub` CLI plugin directory before spawning `agy acp --stdio` so resumed pre-`v1.5.3` conversations no longer load a duplicate expired `project-hub_project_hub` MCP bridge alongside the fresh ACP `project_hub` server (#201).

### Notes

- Zero database migration (SQLite Schema 55 unchanged from `v1.5.0`–`v1.5.3`).

## [1.5.3] - 2026-12-29

### Added

- **Native soft mid-turn steer for Antigravity (`agy`)**: standard workspace turns now run over `agy acp --stdio` and inject mid-turn steers via concurrent `session/prompt` without cancelling active tools (`session/resume` restores existing `agy -p` conversation UUIDs; `chat`, `compact`, read-only workers, and legacy `agy` binaries stay on `-p`) (#199).
  - Pre-steer parallel tools, `toolCallId` completions, trailing `messageId` chunks, and anonymous thought chunks drain cleanly before `SteerAcceptedEvent`.
  - Channel Mode suppresses partial pre-steer `agy` flushes so external chats only receive complete replies; unconfirmed post-write steer delivery returns HTTP `409 Conflict` without automatic replay.

### Changed

- **Chat Mode always-on Web Search**: Chat turns now automatically enable Web Search whenever the selected driver supports it (Codex, `agy`, Claude) and disable it on unsupported drivers (Pi); removed the `#btn-chat-websearch` toggle pill from the Chat UI (#198).

### Fixed

- **Chat Mode isolation & state-machine hardening** (#198):
  - Canonicalized `DataDir` and target paths in `privateChatPath` and blocked `DataDir`, `uploads`, `chat-sandbox`, and ancestor directories across Chat promote, project creation, repo registration, and additional directories.
  - Marked streaming Chat messages as `interrupted` (instead of `done`) and reset Chat threads to `idle` on server restart recovery.
  - Stopped advancing queued Chat messages on cancel or unauthorized-tool policy violations, bound queued entries to their runtime, fixed late-cancel/dedup/compact/terminal-DB-failure recovery, honored `CODEX_HOME`, fixed `agy` `PrepareTurn` ordering, hardened OAuth `syncBack` with locked file-identity checks, rolled back newly created promote directories on failure, and serialized attachment deletion against turn claim.

### Notes

- Zero database migration (SQLite Schema 55 unchanged from `v1.5.0`–`v1.5.2`).

## [1.5.2] - 2026-12-29

### Added

- `channel-feishu`: opt-in `-unmentioned-groups` (`*` or comma-separated chat IDs, default off) to deliver unmentioned top-level group messages while preserving bot filtering and accurate `mentioned_bot` status (#193).
- `channel-feishu`: OS-gated outbound Windows drive-path scrubbing (`runtime.GOOS == "windows"` by default) with explicit `-scrub-windows-paths` override so Linux/macOS hosts do not redact remote Windows paths (#193).

### Changed

- Remote Bridge runners now run exclusively in device-local shared workspaces; removed devbox-to-bridge HTTP Git sync (`git-upload-pack`/`git-receive-pack`, quarantine repos, mirrors, shadow worktrees, and reconcile locks) while preserving authenticated attachment downloads, evidence uploads, wire v1, and Schema 55 compatibility (#195).

### Fixed

- Bridge `turn.lost` frames now forward sanitized, length-bounded diagnostic reasons instead of always falling back to generic missing-exit errors (#195).
- Peer turns preempted by an owner mid-turn steer now release and requeue cleanly (bounded to 3 retries per leg, zero migration) with private peer context isolated from the owner's replacement prompt, and `[User Steered Mid-Turn]` always emits a trailing newline (#194).
- Background idle auto-compaction now skips Coordinators that own active/running or pending-request workers (manual `/compact` remains allowed), and `compactFacts` is capped to 2 KiB with prioritized actionable workers so accumulated open workers never truncate the distilled session summary (#196).

### Notes

- Zero database migration (SQLite Schema 55 unchanged from `v1.5.0`/`v1.5.1`). Existing `v1.4.0`–`v1.5.1` Bridge daemons remain wire-compatible with a `v1.5.2` server; before upgrading a Bridge daemon binary itself to `v1.5.2`, remove any legacy `--repo` flags or `repos` key from its `config.json`.

## [1.5.1] - 2026-12-28

### Changed

- Newly created Chat threads now default Web Search to enabled whenever the selected driver supports it (Codex, agy, Claude), while unsupported drivers (Pi) default to off and explicit `web_search: false` overrides are preserved (#191).

## [1.5.0] - 2026-12-28

### Added

- **Parallel Chat Mode (`Projects | Chat`)**: a standalone, ChatGPT-style single-column workspace alongside project workspaces for everyday Q&A (#188, #189).
  - Hard driver-level isolation across Codex, Antigravity (`agy`), Pi, and Claude Code: no `project_hub` MCP, no local file/shell tools, empty `work/.git` boundary preventing upward `AGENTS.md`/skill discovery, explicit env allowlist, locked OAuth credential sync/writeback, runtime unauthorized tool-call guard, and per-thread attachments via `/api/chats/{id}/uploads`.
  - Optional per-chat **Web Search** toggle pill (Codex live search, `agy` `PreToolUse`-restricted `search_web`, Claude `WebSearch`-only without `WebFetch`; disabled and coerced off on unsupported drivers such as Pi).
  - Dedicated `/api/chats/*`, `/api/chat/capabilities`, and isolated `/ws/chat` event stream (Schema 55: `projects.kind` with singleton hidden `prj_system_chat`, `threads.chat_web_search`, `threads.pinned_at`, and integrity triggers), fully isolated from project switching, SVP, peer discovery, Federation, Channels, Tasks, Schedules, Hygiene, and workspace search while remaining visible in global Usage.
  - Chronological Chat sidebar (`Pinned`, `Today`, `Yesterday`, `Previous 7 days`, `Older`), inline rename, search, pin/unpin, neutral light/dark theme without project accent bleed, desktop collapsible sidebar integration, and quiet Needs-You indicators & toast so pending project approvals are never missed while chatting.
- **Promote Chat to Project**: convert any idle chat into a real workspace project via `POST /api/chats/{id}/promote` or the Promote modal, archiving the full public transcript into the new project's Library, seeding a 12 KiB bounded opening handoff on a fresh Coordinator session, copying chat attachments, and optionally deleting the source chat (#188, #189).

### Notes

- Upgrading from `v1.4.x` runs automatic SQLite Schema 54 → 55 migration; take a `terrace backup-db` snapshot before upgrading if you need a clean rollback path to `v1.4.x`.

## [1.4.3] - 2026-12-28

### Added

- Collapsible desktop left sidebar (`> 760px`) with a header collapse button and focus-aware `Ctrl/Cmd+\` shortcut (persisted before first paint in `terrace_sidebar_collapsed`), an expand button carrying the Needs-You indicator dot in the leftmost visible pane header (including single-pane Notes at `761–1023px`), and automatic unfold on `/project` while keeping the `<= 760px` mobile drawer unchanged (#186).

### Changed

- Removed the redundant theme picker from the sidebar top bar; theme selection remains in Settings → General and `/theme` (#186).

### Fixed

- Mermaid diagrams now load reliably in Firefox by resolving vendor script URLs against `document.baseURI` and listing their explicit `origin + pathname` sources in the `srcdoc` iframe `script-src` CSP with an `about:blank` onload guard (#186).
- Scrolled conversation transcripts preserve their reading block position (and bottom-pinned transcripts stay pinned) across Notes open/close, splitter drags, sidebar collapse/expand, and window resize (#186).

## [1.4.2] - 2026-12-27

### Added

- Optional daily allowed time window (`window_start` and `window_end`, 24-hour `HH:MM` server local time, including overnight ranges) for Idle Auto-Compact. Scans outside the configured window are skipped without interrupting in-flight compactions or manual `/compact`; existing policies without window fields continue to run anytime. Configure under Settings → General → Idle Auto-Compact or `/api/settings/idle-compact` (#184). Note: downgrading back to `v1.4.1` after configuring a time window ignores the window fields and reverts to 24/7 scanning.

## [1.4.1] - 2026-12-27

### Added

- Opt-in stale channel-topic housekeeping automatically resolves quiet child topic Coordinators while keeping routing keys, remote sessions, and history intact for future replies. Configure under Settings → Housekeeping, Owner API, or `terrace ops resolve-stale-topics` (#182).

### Changed

- MCP `list_coordinators` now hides resolved Coordinators by default and reports `omitted_resolved_count`; pass `include_resolved: true` to list resolved entries (#182).

### Fixed

- Thread session resets and Worker resolutions now release stale in-memory scheduler pauses when no queued turns remain while preserving active guardrail incidents, interrupted-turn pauses, and accurate activity counters (#181).

## [1.4.0] - 2026-12-25

### Added

- Project heartbeats monitor decisions, blockers, failed checks, guardrails and work ready to land. Configure [interval or event schedules](docs/heartbeats.md) in project settings (#179).
- Project tasks can wait for dependencies, run trusted checks, request an independent review and flag overlapping worktree changes. Landing remains explicit. See [verified pipelines](docs/pipelines.md) (#178).
- Dictate a draft on desktop or mobile with an OpenAI-compatible transcription service. Enable voice input in Settings → General (#177).
- Optional turn guardrails stop stalled turns, long runs and repeated tool failures. Rolling token and reported-cost limits pause threads or projects. Review and resume paused work in Tasks (#176).
- Usage shows live Kimi for Coding quotas and DeepSeek balances for providers configured in Pi (#174).

### Fixed

- Compaction banners now distinguish manual and idle compaction and show the estimated summary size instead of zero tokens (#175).

## [1.3.10] - 2026-12-24

### Added

- Enable idle compaction in Settings to compact idle coordinator sessions while the prompt cache is warm. This option is off by default and yields to incoming messages (#172).
- Chat shows context pressure and offers a one-click compact action when space runs low (#172).

### Changed

- Resumed sessions receive only the Project Snapshot sections that changed. Codex keeps the full developer instructions on resume (#171).

## [1.3.9] - 2026-12-24

### Changed

- Feishu now splits long messages into more even parts, keeping headings with their text and preserving code blocks and mentions. When a table spans multiple messages, each part repeats the header (#169).

### Fixed

- Markdown tables now render directly after a paragraph and respect column alignment. Escaped pipes and pipes inside inline code stay in their cells (#168).

## [1.3.8] - 2026-12-24

### Added

- View Mermaid diagrams in conversations once the code block closes. Switch between the diagram and its source, zoom and pan in a larger view, or download the diagram as SVG. Terrace loads the bundled renderer on demand in a sandboxed frame (#166).

## [1.3.7] - 2026-12-23

### Added

- Use `/compact [focus]` or the thread header to summarize a conversation and start a fresh session. The next session receives the summary, which stays visible in a collapsible handoff even when you switch drivers (#163).
- Read text from Feishu interactive cards, including received message elements and Card JSON v1 and v2 (#164).

### Fixed

- Keep quoted replies on the active thread in `on_reply` mode. When Feishu combines group replies, keep the original message as the topic anchor (#164).

## [1.3.6] - 2026-12-23

### Fixed

- Count only the tokens used in each turn when sessions resume or reporting windows change. This corrects inflated usage totals for threads, detached runs, Bridge runs and comparisons (#161).
- Report cached reads separately from uncached input for Codex so the same tokens are counted only once (#161).

## [1.3.5] - 2026-12-23

### Fixed

- Count unread messages only in open Coordinators when showing project totals (#159).
- Route worker blockers to the parent Coordinator and allow stale handoffs to be resolved or dismissed after a worker stops or encounters an error. Pending approval cards and running or detached turns stay protected (#159).

## [1.3.4] - 2026-12-23

### Added

- See live unread message totals across unresolved threads on pinned projects and in the project switcher (#156).
- Set `--topic-mode on_reply` to keep top-level Feishu messages with the base Coordinator. Replies and quotes start or resume a separate thread for the original message (#157).
- Open a topic with `terrace channel send -new-topic` or `open_topic` in the send API. The result includes `created_thread`. Use `thread_context` to add a note visible to the agent and authorized transcript readers without sending it to the chat (#157).
- Adapters can queue messages through `POST /channel/v1/outbound/send` on `channel.sock`. The bearer token limits each adapter to its own active bindings (#157).

### Upgrade

- SQLite Schema 52 adds `on_reply` to channel bindings and auto-bind policies. Existing topic modes and the `shared` default stay unchanged. Update the Feishu adapter alongside Terrace to use the new routing mode (#157).

## [1.3.3] - 2026-12-22

### Added

- Build a native Swift desktop app for macOS from `contrib/terrace-macos/`. It opens a Terrace server in an AppKit window with WebKit and supports system notifications (#153).

### Changed

- In Feishu `per_topic` direct chats, consecutive top-level messages share the first message's topic and reply target within a batch and across a sliding 60-second window. Set `-dm-topic-window 0` to group messages only within each batch (#154).

### Upgrade

- SQLite Schema 51 is unchanged. No database migrations are required.

## [1.3.2] - 2026-12-22

### Added

- Browse images from the current session in the lightbox with buttons, arrow keys or swipes (#149).
- Route direct chats by topic with `--topic-mode per_topic`. Each top-level Feishu message starts a separate Coordinator thread, so topics can run in parallel (#151).

### Changed

- With `--unrestricted-agents` enabled, same-tenant internal members can run unrestricted commands. Enable this option only if you trust the adapter and those members with host access. Non-owner approval requests still require explicit approval for high-risk actions and Federation sends. External visitors remain restricted (#151).

### Fixed

- Open bare HTTP and HTTPS links and standalone URLs in inline code without including surrounding emphasis or trailing punctuation (#148).
- Preserve visible channel replies when steering a turn and send the next reply to the follow-up message. Limit how long Terrace waits for agy to exit after a terminal event (#150).

### Upgrade

- SQLite Schema 51 sets the topic mode of existing auto-binding policies to `shared`. Existing bindings keep their topic modes. Agent Bridge wire version 1 is unchanged (#151).

## [1.3.1] - 2026-12-21

### Fixed

- Direct owner messages can restart a restricted turn when unrestricted mode is enabled and policy permits it. Promoting a queued Federation message preserves its exchange and quota (#146).

### Added

- Federation links can opt into `inbound_mode=trusted` and `reply_policy=auto_allow_all`. The defaults remain `read_only` and `require_approval`. Mandatory approval checks still apply (#146).

### Upgrade

- SQLite Schema 50 preserves existing Federation links and exchange history. Agent Bridge wire version 1 is unchanged.

## [1.3.0] - 2026-12-21

### Added

- Run Agent Bridge Workers in a shared directory on the runner, with or without Git. Workers can upload evidence to the Project Library with `project_library_promote_file` (#141).
- Map an existing clone with `--repo` or `config.json`. A shared bare mirror caches Git objects while each thread keeps independent refs, so comparisons can check out the same branch concurrently (#142).

### Changed

- Choose runner drivers and workspace paths with `--drivers`, `--disable-driver`, `--workdir`, `--workspace` or `config.json`. The runner now requires an explicit signed-in result from the `claude` login probe (#141).
- Open General, Usage, Agent Bridges, Notifications and Connected Instances from one Terrace Settings dialog. The sidebar footer keeps status and a single Settings entry (#143).
- SQLite schema 49 and Agent Bridge wire version 1 are unchanged.

### Fixed

- Bridge checkout cancellation now reaches repository validation so disconnected Workers can retry (#142).
- New and historical federated approvals no longer show duplicate approval or denial messages in timelines, fork transcripts or Explain results (#144).

## [v1.2.25] - 2026-12-21

### Added

- Use **Compare** to send the same prompt to two to four read-only Workers. Choose local models or models available through Agent Bridge. Each Worker uses the same project context snapshot and Git commit, stays on its selected runtime and works independently (#137, #138).
- Review responses side by side on desktop or switch between candidates on mobile. Blind review hides model identities in the comparison, thread lists, search results and live updates. You can reveal models while responses stream in. Once the comparison is ready, pick a winner or record no winner (#138).
- Coordinators can start, inspect and resolve comparisons with `compare_workers`, `get_comparison` and `resolve_comparison`. The Coordinator receives one group report when all candidates finish. Pending reports survive a server restart (#137).

### Changed

- Back up `projects.db` before upgrading. SQLite migration 49 advances the schema from 48 to 49 and adds `worker_comparisons` and `worker_comparison_candidates` (#137).

### Fixed

- Updated the Coordinator prompt test for the current small-task guidance and fixed the Bridge Git test's loopback TLS proxy on macOS with LibreSSL (#139).

## [v1.2.24] - 2026-12-21

### Added

- Run Workers on a Mac or Linux device with Agent Bridge. Pair a device in **Settings → Agent Bridges**, set a project default in **Project Settings**, or choose a device and one of its advertised runtimes in **New Worker**. Use `terrace bridge pair`, `run`, `status` and `login` on the device. See [Agent Bridges](docs/agent-bridge.md) and the [custom agent example](examples/byo-agent/) (#133, #134).
- Bridge wire version 1 uses WebSockets over TLS or a Unix socket, mutual Ed25519 authentication and duplicate identity detection. Incremental Git sync uses `.have` advertisements. Each remote turn uses a bridge-pinned MCP token (#133, #134).
- Choose `access_mode` independently of the Worker workspace. Both shared checkouts and worktrees default to `write`. Use `read_only` for reviews, pin a worktree to a commit with `base_sha` or disable runtime fallback with `pin_runtime`. Worker badges show read-only access and effort. A repository can override the project check with its own `check_cmd` (#135).

### Changed

- Coordinators can discover drivers, models, efforts and repositories with `list_worker_runtimes`. Worker reports separate uncached input, cache reads and cache creation alongside output, reported cost and `worked_ms`. The role prompts reflect the updated tools (#132).
- Filter `get_worker_diff` by path or request a summary with `stat_only`. Pass the reviewed `expected_head` to `land_worker_thread`. A single `resolve_worker_thread` call can dismiss an obsolete request, resolve the Worker and clean up a merged worktree (#132).
- Back up `projects.db` before upgrading. SQLite migrations 47 and 48 add Agent Bridge state, Worker access and pinning fields and repository checks. The schema advances from 46 to 48. Upgrade the server and runner together for signed pairing receipts (#133, #134, #135).

### Fixed

- Worker model validation checks driver availability and tolerates a cold model cache (#132).
- Read-only Bridge turns pass the access restriction to the local driver and report checkout state without pushing Git objects (#134, #135).
- Switching languages keeps the Bridge sync warning and Reconcile button visible without another status request (#134).

## [v1.2.23] - 2026-12-21

### Added

- A bound Coordinator can use `channel_send` to queue a message to its own conversation or topic. The Feishu adapter records joined topic roots with `joinedRoot` so it can route follow-ups even when the thread ID is missing (#126).
- Open **Usage → Efficiency & Outcomes** to see recorded tokens alongside Worker and turn outcomes. Use `GET /api/usage?window=7d` or `terrace ops roi-report` on Linux for the same metrics. These figures describe execution outcomes and token use (#128).
- Open **Project & settings → Capabilities** to see agent availability, model counts, skills and Project Hub tools by role. The repository includes a CLI skill at `skills/terrace/SKILL.md` (#129).
- Share a live Markdown status board from **Project & settings → Board** or the Notes drawer. Coordinators and Workers can use `read_board` and `update_board`. Version checks protect concurrent edits (#130).

### Changed

- The outbound secret guard redacts recognized credentials in channel replies and proactive sends by default. Set `TERRACE_CHANNEL_SECRET_GUARD` to `block` to reject a delivery or `off` to disable scanning (#129).
- Back up `projects.db` before upgrading. SQLite migration 46 adds `project_boards` and advances the schema from 45 to 46 (#130).

### Fixed

- Choice answers now appear once when the completed card is visible. Queued previews update when the answer arrives, including when live events arrive out of order (#127).

## [v1.2.22] - 2026-12-20

### Added

- Choose a Federation `reply_policy` for each link in **Settings → Remote Peers**. `list_remote_peers` now reports the effective reply policy for each link (#122).
- Use `terrace channel send` to queue a message or `terrace channel record` to capture one already delivered. Web clients and the operator Unix socket support `POST /api/channels/outbound/send` and `POST /api/channels/outbound/record`. The adapter Unix socket can record deliveries at `POST /channel/v1/outbound/record` but cannot send messages through this API (#123).
- The web timeline shows outbound message cards and badges for delivery status and silent replies. Resumed sessions receive unseen outbound messages as context. Terrace tracks what each thread has seen in `threads.outbound_seen_seq` (#123).
- Set `running_mode` to `queue` (the default) or `steer` with `terrace channel autobind set --running-mode` or `PUT /api/channel-autobind/{adapter}`. Read it with `GET /api/channel-autobind/{adapter}`. New bindings use the policy on both new and reused projects. New projects keep the template's default for unbound Coordinators (#124).

### Changed

- Terrace records outbound messages under the dedicated `channel_outbound` role and settles delivery atomically, including when a binding is disabled. Schema 44 deduplicates messages per binding using `channel_outbound_keys` and backfills keys from sent outbox receipts (#123).
- Back up `projects.db` before upgrading. Additive SQLite migrations 44 and 45 advance the schema from 43 to 45. Schema 45 sets existing autobind policies to `queue`. Existing bindings keep their running mode (#124).

## [v1.2.21] - 2026-12-19

### Fixed

- Tasks Overview now uses neutral running indicators for cross-project totals. Each task and approval card uses its own project's color, with Stone as the fallback for Auto or unset colors.
- Manually resolving the open worker thread closes its pane on desktop and returns to its Coordinator on mobile. Resolving a non-default Coordinator returns to the default Coordinator. If requested cleanup leaves the worktree in place, the thread stays open for inspection. Background updates leave the current view alone.
- No database migrations are required. The schema remains at version 43.

## [v1.2.20] - 2026-12-19

### Changed

- Once the cached `agy` model list is six hours old, the next turn or catalog request triggers a background refresh. Both can keep using the cached list without waiting for discovery to finish.
- If the refresh fails, Terrace keeps the last successful list and waits 15 minutes before retrying automatically.
- No database migrations are required. The schema remains at version 43.

## [v1.2.19] - 2026-12-19

### Changed

- Switch back to an unchanged project without waiting for the conversation to reload. Terrace still checks for updates when a thread is running or the connection has dropped.
- When opening a project, Terrace can load the project summary and the last conversation in parallel. It can also preload pinned Coordinators while idle without marking messages as read.

## [v1.2.18] - 2026-12-18

### Added

- Answer a Coordinator's question by choosing one or more options or entering a reply when offered.
- Preview and resolve inactive, completed Workers in **Settings → Housekeeping** or with `terrace ops resolve-done`. Resolving preserves their sessions and files.
- Inspect SQLite usage, shorten old tool details and rotate managed backups in **Settings → Disk usage** or with `terrace ops retention`. Automatic compaction and rotation start disabled.

### Changed

- Each conversation pane shows its own sync status above the composer.
- When `TERRACE_OWNER_SUBJECT` is set, only the configured SSO owner can read or change disk settings.
- Back up the database before upgrading. Schema 43 adds `thread_requests.choices_json` to store question options.

### Fixed

- Keep questions visible while the Coordinator is still writing and clear stale streaming indicators after an interruption or reconnect.

## [v1.2.17] - 2026-12-18

### Added

- Send a short quoted reply from the toolbar on a message block or a text selection.
- Save a workspace file in the Project Library and preview the indexed content after the workspace is gone.
- See when Terrace is loading a conversation or refreshing cached messages.

### Changed

- Standard federation links now share the bound Coordinator's session. Incoming questions wait for their own turn. Read-only links still use isolated sessions by default.
- Unattended and external turns require explicit approval for restricted actions, including after a remote steer. Pending approvals check for newer instructions and changes to the checkout.
- Project Library reads return up to 32 KiB per page. The MCP bridge retries transient connection failures.
- The dispatch indicator uses the same animation as a running turn. A gutter marker identifies the message block under the pointer.

### Fixed

- Refresh the Pi model list after provider settings change and display the selected model's context window.
- Reconcile streaming messages with saved history after reconnecting so completed replies no longer appear to be running.

## [v1.2.16] - 2026-12-17

### Added

- Connect independently hosted Terrace instances through **Connected Instances** and link Coordinators under **Remote Peers**. Federation is opt-in. Signed exchanges support requests, replies and notifications, with per-link policies, pause and revocation controls.
- Review the exact outbound text with **View full draft** before approving an exchange. External conversations carry a dashed border and an **External** badge. Exchanges on the same instance use compact, project-colored cards with a link to the other conversation.
- Fork a Coordinator from the latest turn or a selected message. The new conversation has its own session and keeps the visible transcript up to that point.
- Select text to copy it, quote it in a reply or ask a separate, read-only Explain Worker about a Coordinator response.
- Inspect **Settings → Disk usage**, preview cleanup and configure low-space warnings, archive retention and temporary file expiry. Scheduled cleanup of eligible worktrees and scratch files starts disabled.
- Check context pressure in the composer ring and receive reminders when space runs low. Operators can inspect activity and cleanup candidates with `terrace ops hygiene-report --json` over the operator socket.

### Changed

- Project snapshots prioritize pending Worker handoffs. Coordinators see available Worker drivers during tool discovery, and Terrace checks availability again before starting a Worker.
- SQLite schema 42 adds federation state and records the origin of external messages. Back up the data directory before upgrading as described in the [upgrade guide](docs/upgrade.md).

### Security and reliability

- Federation administration and external grants require direct SSO. Terrace isolates remote turns from local sessions, checks signed messages for replay and invalidates pending work when a link is revoked.
- Explain Workers have a restricted tool list and stay outside normal Coordinator assignment and reporting flows. Forks preserve external provenance without inheriting routing authority.
- Cleanup checks for active work, local edits and unmerged commits before removing a managed checkout.

## [1.2.15] - 2026-12-16

### Added

- Cross-project **Tasks & Needs You** overview panel (`GET /api/overview/tasks`) aggregating pending user approvals and questions, active Coordinator and Worker runs, and recently finished workers across all projects, with a live sidebar badge, `Ctrl/Cmd+Shift+K` shortcut, click-through navigation, and debounced WebSocket refresh.
- Optional structured preview and unified diff section on `request_approval` cards (`approvals.preview_json`, schema 41), rendered via safe DOM nodes without `innerHTML`, with scroll-anchored expand/collapse toggles across desktop and mobile and graceful fallback on corrupt stored preview JSON.

### Changed

- Upgraded the live turn status capsule with spring width morphing, 1×/2× DPR antialiased gooey orb ↔ semantic tool icon transitions, smooth first-reply arrival handoffs, calm inline worker dispatch indicators, and full `prefers-reduced-motion` support.

## [1.2.14] - 2026-12-16

### Changed

- Migrated the chat composer from `<textarea>` to a non-form `contenteditable="plaintext-only"` textbox (with a `contenteditable="true"` plain-text paste fallback where unsupported) so browser password managers do not overlay autofill prompts on the composer. Drafts, Markdown formatting and Undo, slash commands, attachments, and Coordinator/Worker pane isolation behave the same across desktop and mobile themes.

### Fixed

- Restored the cached caret position (or end of draft) on programmatic and `Tab` focus into the chat composer while preserving pointer clicks at offset 0.
- Aligned empty composer placeholders in Gecko so the caret sits cleanly at single-line height, reset IME composition state on `blur` with paste guards while composing, and kept `aria-placeholder` synchronized with translated placeholder text across updates and test coverage.

## [1.2.13] - 2026-12-14

### Added

- Cycle through pinned projects with `Command+Option+[` and `Command+Option+]` on macOS or `Ctrl+Alt+[` and `Ctrl+Alt+]` on Windows and Linux. The shortcuts pause while a dialog is open and leave AltGr input alone.
- The Feishu adapter now sends replies as rich-text posts with Markdown by default. It retries a segment as plain text if Feishu reports an invalid parameter or an excessive message length. Use `-reply-format text` to always send plain text.

## [1.2.12] - 2026-12-14

### Fixed

- Workers now route blockers and questions to their owning Coordinator. Reply there to trigger a re-check. The parent can dismiss an obsolete handoff by ID when resolving the worker. Only a Coordinator can open a new approval card. Existing cards and user clarification requests remain available.
- Improved text contrast across public progress commentary, tool previews, timestamps, and metadata in both light and dark themes.
- Persistent Codex replies now remain visible across waiting boundaries and page reloads, while the active timer pauses during sleep and resumes cleanly on follow-up input.

## [1.2.11] - 2026-12-13

### Changed

- When enabled, **SVP · All projects** appears first in Pinned Projects. Open its conversation in place without reloading the page or changing your saved pins.

### Fixed

- Project Settings opens while the workspace loads. You can edit the name, description and instructions immediately. If the repository list fails to load, you can retry without losing edits.
- Project Settings reports each save by project name, even after you close Settings or switch projects. A failed write is reported separately from a refresh that failed after the save. Saving sends only the fields you changed, so edits you have not saved and updates made elsewhere are preserved. Notifications appear above Save instead of covering it.
- Public progress stays visible when you send follow-up messages during a turn. Reconnecting keeps messages in order even when a reply finishes during the refresh.

## [1.2.10] - 2026-12-12

### Added

- The [instance-wide SVP Coordinator](docs/svp.md) is off by default. Set `TERRACE_SVP_THREAD` to enable on-demand briefings across projects. Ask about pending decisions, blockers and recent work, or narrow the briefing to a project or thread. Everyone with access to the instance can open the briefing thread.
- You can explicitly ask SVP to send a request to a project Coordinator. The usual approval rules apply, and completion notifications can return to the requester. Schema 40 raises routing limits for direct user requests to SVP.
- Enable daily briefings separately. Scheduled briefings read only the local database snapshot. If a delay is unexplained, SVP offers to ask the project Coordinator and waits for your direction.

## [1.2.9] - 2026-12-12

### Added

- Choose from 16 project colors or use the color picker and hex field to set a custom accent. Terrace adjusts the shade for light and dark themes. Auto keeps each project’s original color.
- Project settings can switch Coordinator and Worker turns to another runtime when usage runs out. Choose an ordered list for each role, leave it empty to try other installed subscription CLIs (Claude, Codex, agy), or turn switching off. Pi requires an explicit list entry because it can incur per-token API charges. A turn can retry once before work starts. Approval replies stay on the primary runtime. The transcript and header show the switch and reset time. New projects created in the web app enable fallback by default. Existing projects keep it off until enabled (schema 39). Other providers may receive conversation history and attachments and charge separately.
- In Project Settings, use **Apply to all projects** beside Coordinator or Worker to copy that role’s driver, model and effort. Review the affected projects by name before confirming. Terrace leaves matching projects and existing threads alone and reports skipped projects. A model saved on a project can still be copied to existing projects if its driver is available, even when the catalog no longer lists it. New project defaults require a listed model or the CLI default. Choose **Also make this the default for new projects** to save the selected role’s default for this instance, even when every project already matches. Settings shows the current defaults. Creating a project never starts a CLI to list models. If a saved default is known to be unavailable, Terrace logs a warning and uses the catalog default for that role. The new `PUT /api/projects/runtime` route requires the same authorization as bulk approval changes. Schema 38 stores the optional defaults in the same transaction as project changes.

### Changed

- Wide image previews use the available screen space in Fit mode. Zoom in and drag with the mouse to pan across the image.
- The [frontend module guide](docs/frontend-modules.md) explains when modules load. Remote runtime setup and reply handling each have their own source file. An unused configuration helper was removed.

### Fixed

- Switching projects keeps the sidebar at its current scroll position, even when a worker reopens below the visible rows.

## [1.2.8] - 2026-12-11

### Added

- Push notifications for approvals and questions that wait on you, including on an iPhone or iPad with Terrace added to the Home Screen (iOS and iPadOS 16.4 or later). They are available where approval cards are: an instance with `TERRACE_REQUIRE_SSO=1` behind a Unix socket or `TERRACE_TRUSTED_PROXIES`. Set `TERRACE_WEB_PUSH=0` to turn them off. The bell in the sidebar footer opens Notifications (通知), where you turn them on for the current device, send a test now or in 10 seconds, and see or remove your devices. On iPhone and iPad the dialog explains that push works only in the Home Screen app, and the browser's permission prompt comes from the button press, as iOS requires. A project's Settings tab has a mute for that project. Devices, mutes and delivery history are per signed-in user (schema 37).
- A notification is sent once per request to every signed-in user who has turned notifications on, on each of their devices. Users of an instance share its projects, so this is the same set of cards each of them sees in the app. Its title is the project and thread names and its text is the one-sentence ask: an approval's action, or a request's question. A question waits until the worker's turn ends, at most five minutes, so the text is the "Needs from user" line of the final report. No report text, target or command is sent. Tapping a notification opens Terrace on that thread and shows the card, as Jump to question does. You approve or answer there; a notification has no action buttons. Nothing is sent while you are using Terrace (a Terrace page is visible and focused and had input in the last three minutes), and nothing is sent later for an ask that arrived while you were. One thread gets at most one notification a minute, and the next one waits. When a request is answered elsewhere, its shown notification is replaced by a silent "Handled. Nothing left to do." (已处理，无需操作。), which Terrace closes the next time you bring it to the front. A notification you tapped is left alone.
- Pushes are encrypted with `aes128gcm` (RFC 8291) and signed with VAPID (RFC 8292), using only the Go standard library. The VAPID key pair is created at first start in `webpush/vapid_private.pem` under the data directory, mode 0600, and is never logged. If it is replaced, each device shows notifications as off until they are turned on again. `TERRACE_VAPID_SUBJECT` (an `https:` URL or a `mailto:` address) defaults to `TERRACE_ORIGIN` when that is HTTPS; an empty or malformed one stops Terrace at start, before any key is written. Terrace sends only to the Apple, Google, Mozilla and Microsoft push services over HTTPS on port 443 and does not follow redirects. A failed send is retried up to five times, 15 seconds apart; a device the push service reports gone (404 or 410) is removed. A push service's `Retry-After` is honoured, up to an hour, and only a short reason code from its reply is kept, since error text can echo the device's address. A user keeps at most 20 devices, and a device not seen for 30 days is removed. A device removed from the list, or turned on by another user in the same browser, stays off until it is turned on there again. When a browser replaces a device's subscription, the service worker reports the new one against the old, and the server swaps it into that device only if the device is still on; otherwise the browser's new subscription is ended. The API never returns a device's endpoint. The service worker is served at `/sw.js` and handles only notifications; it caches nothing. The routes are `GET /api/notify`, `POST /api/notify/subscriptions`, `POST /api/notify/subscriptions/rotate`, `DELETE /api/notify/subscriptions/{id}`, `PUT /api/notify/projects/{project_id}`, `POST /api/notify/test` and `POST /api/notify/notifications/{id}/opened`, and they accept only the same direct SSO user as approval decisions.

## [1.2.7] - 2026-12-10

### Fixed

- Creating a project, or a worker without a named runtime, no longer waits on a CLI's model listing. Both need only the default runtimes, which come from the installed binaries and the Codex models cache. Before, they built the full model catalog. An installed Pi with no provider signed in lists no models, so in 1.2.6 every create ran `pi --list-models` again and took 5 to 15 seconds on a busy host. On a cold start, a new project's agy or Pi effort is checked against the driver's effort tiers rather than the model's own, because no listing is needed for that check.
- An agy turn resolves its model against agy's listing when it starts, in the server, for detached and in-process turns alike. If the server has not recorded a listing yet, the turn runs `agy models` first. Turns that start together share that one probe, which times out after 15 seconds. Before, a grouped model and effort could reach agy unresolved after a restart, and the retry for an unrecognized model was off, until something else had read the catalog. `terrace serve` also lists agy's models in the background at startup. If that listing is empty, it is not recorded, so the next request probes again.
- A double click or Enter in the New Project dialog no longer creates the project twice. The dialog's button now reads Create Project (创建项目); editing a project keeps Save Project. While the request runs the button is disabled and marked busy, and it re-enables on an error. The dialog sends an `Idempotency-Key` header with `POST /api/projects`, using one key per form content. For ten minutes, a repeat of a key with the same request body returns the project already created, with `"reused": true`, instead of making another. A repeat that arrives while the first request is still running waits for it. The same key with a different body gets 409. Keys are kept in memory per signed-in user, at most 4,096 (the oldest finished ones are dropped first), and must be 1 to 128 visible ASCII characters in a single header. A failed create frees its key, and so does deleting the project.
- A channel message no longer steers a running turn that replies somewhere else. Before, a reply in a second Feishu topic ended the first topic's turn without a reply and answered both in the second topic. In a `steer` binding, a message now steers the running turn only when all of these hold: both reply to the same place (the same topic, the same quote root, or the main chat, with topic and root aliases resolved as the outbox does); both take the same form, so a topic thread and a group quote reply on the same root do not steer each other; nothing is queued ahead of the message, whatever its target, so a steer never overtakes earlier input and a busy topic cannot starve the queue; and the running turn is not already being stopped or steered. Any other message, including one that arrives during a web or peer turn, waits in the queue and gets its own turn and reply. Direct-message quote replies carry no topic, so they count as the main chat and still steer each other. A new Feishu adapter test checks that one sender's direct messages in different topics or quote replies never share an event.
- A worker's pending request card now states the decision it asks for. When a worker raises a request for you and its turn ends, the request's question becomes the "Needs from user" (需用户决定) line of the worker's report header, in place of the summary the worker passed, which was often the opening of a status report. The thread summary follows, and so do the Coordinator's project snapshot and `list_worker_threads`, so you and the Coordinator see the same sentence. The header is the five labelled lines that end the first paragraph of the worker's final reply, as the Coordinator's report reader already defines them. Progress lines above it in that paragraph are allowed only as plain text: a code fence marker anywhere in the paragraph, or a quote, list item, heading, rule, display math or table separator line, means the reply has no header. Later paragraphs never count, and a decision of None, 无, a hyphen or a dash keeps the recorded question, as do approval requests and requests for the Coordinator. A question longer than three lines gets Show more and Show less (展开/收起) and expands in the card. Jump to question now centers the decision line and marks it when that line states the card's question, and otherwise scrolls to the message as before. It never marks a message that is still streaming. The mark is removed when the request is answered or replaced, when you switch threads or projects or close the pane, and when you change the language. The request type label now follows a language change. Agents are told that a `report_to_coordinator` summary is the ask itself, one plain sentence with the cost or risk, and that a `request_approval` action is one line of at most 160 characters that states its cost or effect.
- The model picker follows CLI upgrades without a restart or `?refresh_models=1`. Antigravity (`agy`) and Pi model lists are now cached per resolved binary (path, size and modification time), as Claude Code's already were, so a self-update, a reinstall or a re-pointed launcher is probed once by the next catalog request. An unchanged binary is not run again. A probe that fails or lists nothing keeps the previous list and is retried at most once a minute, where before it ran on every request.
- Claude Code builds that ship compiled bytecode in place of the bundled alias table no longer shrink the picker to unversioned Opus, Sonnet and Haiku. Terrace takes each family's newest model ID found in the binary, and counts a family beyond those three only when the binary also names its `ANTHROPIC_DEFAULT_<FAMILY>_MODEL` override. These inferred targets describe first-party use, so with Bedrock, Vertex and the other providers their labels stay unversioned. A build Terrace cannot read at all keeps the families it showed before the upgrade, and a family carried over this way keeps the earlier build's provider mappings.

## [1.2.6] - 2026-12-10

### Changed

- The Notes pane's note list hides to a 40 px rail with buttons to show the list, create a note and find a note, so the note columns get the width. It hides by default while a note is open and shows while none is; showing or hiding it yourself is remembered per project. Ctrl/⌘\\ shows or hides it from anywhere in the notes, a note's editor included; Shift and Alt variants still reach the browser. The rail's find button opens a quick switcher that filters note titles as you type (titles that start with the text first), with arrow keys, Enter and Escape. A narrow pane, which already shows the list or one note, has no rail.
- Notes edit in place. The Edit and Preview modes are replaced by a live editor (CodeMirror 6) in which headings, bold and italic, lists, task boxes, links, inline and block code, quotes, tables, KaTeX math, inline images and rules render as you write. Only raster images embedded as data URLs display; a remote or SVG image shows as its source, and a remote one opens as a link, so opening a note never fetches anything. Markup is hidden away from the caret and shows on the line you are editing. The Markdown text stays the document, so a note on disk is never rewritten: opening, revealing and editing a note leaves every untouched byte as it was, line breaks included (a CRLF note stays CRLF in both the live editor and Source). Markdown shortcuts work as you type (`# `, `- `, `1. `, `> `, `[] ` for a task, `**bold**`), Enter continues a list and Enter on an empty item ends it, Tab and Shift+Tab indent list items, and Ctrl/⌘B, Ctrl/⌘I and Ctrl/⌘E wrap the selection in bold, italic or code. Typing `/` at the start of a line opens a block menu (headings, lists, to-do, quote, code, math, table, divider). A task box toggles with a click. A rendered link opens with a click, or with Ctrl/⌘-click on the line being edited, and only for http, https, mailto and `#` links. Note content never runs as script: tables render through the chat renderer, math through KaTeX with `trust` off, and raw HTML stays text. Each column has a Source toggle for the raw Markdown, which keeps the caret position and is remembered per column. The editor bundle (`static/vendor/codemirror/`, about 104 KB gzipped, built by `contrib/vendor-codemirror`) loads when the Notes pane first opens; if it cannot load, notes open as source. Autosave, versions and the conflict banner work as before.

### Fixed

- The message hover toolbar (reply, copy, more) is no longer cut off by the pane header when the hovered message sits at the top of the Coordinator or worker transcript. On desktop, when there is no room above the message, the toolbar moves inside it, clear of the quote and download buttons: to the timestamp row of a user message, or to the visible top of an assistant block. A message focused with the keyboard and then scrolled out of view hides its toolbar instead of leaving it under the header. Tapping a message on touch screens places the toolbar the same way as before.

## [1.2.5] - 2026-12-09

### Added

- Project Notes in a pane docked beside the chat, so a note and the conversation stay open together. Each project keeps Markdown notes as plain files in `notes/<project_id>/<name>.md` under the data directory, never in the workspace. From 1600 px wide the layout is sidebar, chat and notes, or sidebar, chat, worker and notes when a worker is open. Between 1024 and 1599 px the notes and the worker share the right side, and whichever was brought forward last shows. Below 1024 px the notes replace the chat, with a back button and a swipe back to it. Every divider drags, and the notes width, the chat and worker split and whether the notes are open are remembered per project. Open or close the notes with the Notes button in the chat header, `/notes`, or Ctrl/⌘J, which works from anywhere, including from inside a note. While you type in a note, no other app shortcut fires: Ctrl/⌘K and Ctrl/⌘P do nothing, and "/" and Escape stay in the note. Shift and Alt variants such as ⇧⌘J still reach the browser. The pane shows as many note columns side by side as fit, at least 280 px each, with chips to switch to the rest; a narrow pane shows the list or one note. Each column has edit and Markdown preview modes (with math and code blocks), autosaves after a short pause and shows whether it is saved. A save made against an older version gets a conflict banner to reload or overwrite. The open columns, their modes and widths are also remembered per project. The API lists, creates, reads, saves (with an `If-Match` or `version` check), renames and deletes notes, using lowercase-hyphen file names, no symlinks and a 1 MiB cap. Coordinators can read notes with `list_notes` (at most 100 per call, with `total` and `truncated`) and `read_note` (at most 400 lines and 32 KiB per call, with `next_start_line`).
- The Coordinator directory (`list_coordinators`) shows each Coordinator's charter, a summary of its last finished turn and up to three open workers, built from stored metadata without model calls. Coordinators set their own charter with `set_my_charter`, and the default Coordinator can set the project description with `update_project_description`. Operators edit a Coordinator's handle and charter together (schema 36).
- Word documents (`.docx`) preview in the file viewer, from the workspace and from chat attachments. They render in the browser with the bundled docx-preview and JSZip libraries, loaded only when a document opens. The page is sanitized and shown in a sandboxed frame with an opaque origin that cannot run scripts, reach Terrace's cookies or load remote resources. Script and data links are removed, and bookmark links show as plain text. Files over 25 MiB, archives that expand past 100 MiB or hold more than 2,000 entries, and files that fail to parse fall back to the download view.

### Changed

- A project front desk can forward an incoming ask with an optional note. The receiving Coordinator answers the original asker directly.
- Built-in role prompts are shorter and default to cheaper behaviour. Coordinators start a fresh worker for each task or PR instead of reusing long threads. They decide defaults within standing decisions and report only results and real decisions. Workers search and then read line ranges, show only log tails and failures, wait with one blocking command instead of polling, and run checks before every push.

### Fixed

- A message steered into a running turn now appears where the turn accepted it. The output streamed before the steer stays in place, and the reply continues below the steer instead of rendering above the question it answers. Existing transcripts keep their stored order.

## [1.2.4] - 2026-12-07

### Added

- A Linux systemd operator socket for unattended binding management with root peer credentials.
- Per-adapter, tenant-limited direct-chat auto-binding with project reuse, first-message delivery, creation limits and a durable audit (schema 35). Adapter tokens can list their own discovery metadata.

### Changed

- The project panel opens on Settings, followed by Memory, Library, and Channels. Use the left and right arrow keys to move between tabs.
- `message_coordinator` replaces `message_project_coordinator` for addressed questions and one-way notifications. Schema 34 retains the root cause and cumulative send limits across worker reports and resumed requests. Native steering now separates assignments from different roots, including Web requests without a channel origin.

### Fixed

- Cancelling a Codex turn now gives the app-server time to receive the interrupt when another request is finishing its write to stdin.

## [1.2.3] - 2026-12-07

### Added

- Coordinators can use `list_coordinators` to find stable, project-local handles in the Coordinator directory (migration 33). Choose **Edit handle** in the Coordinator menu to rename one. Retired handles stay reserved for the life of the project.
- Import a JSON binding plan from a file or the clipboard in the Channels tab. Preview the targets and session resets before applying the plan, even when no chats have been discovered. Disable one binding or all bindings created by the plan from the same tab.

### Fixed

- Closing a worker pane keeps it closed when you switch projects and return. An open worker selection is also restored on mobile.

## [1.2.2] - 2026-12-07

### Added

- Channel TurnContext includes the conversation ID, all triggering message IDs, topic thread and root IDs, and whether any triggering message explicitly mentioned the bot.
- The Feishu adapter can run an optional `-failure-command` with routing metadata for a failed turn, independently of chat delivery. Its local spool tracks notifications across restarts.
- Manage channel bindings over the local Web Unix socket with `terrace channel`. Preview and apply a JSON plan atomically, and inspect bindings and discovered chats with their last-seen times (schema 32).

### Changed

- Cross-project questions and replies collapse to a header and a three-line preview. Expand or collapse a message in place. The transcript keeps your reading position as images load.
- The sidebar and inline thread indicators distinguish running turns, turns waiting for your input, finished turns ready for review, and failed or interrupted turns. Finished indicators stay aligned with the thread text.

## [1.2.1] - 2026-12-06

### Added

- Channel TurnContext includes the sender’s typed identifier alongside their display name and role. The Feishu adapter prefers a union ID, then a tenant user ID, then an app open ID.
- The Feishu adapter follows ordinary quote chains after a confirmed reply and skips group messages addressed only to others, messages mentioning other bots, and @all.
- An optional Feishu `-dead-command` receives a rate-limited notification for terminal delivery failures, including exhausted leases. Schema 31 tracks which notifications have been claimed.

### Fixed

- The Channels tab shows the name of a bound conversation alongside its ID once the adapter supplies a title (database migration 30).
- Switching projects while sending preserves the draft if an older queued message with the same text is delivered and the new send fails.

## [1.2.0] - 2026-12-05

### Added

- Bind chat conversations to Coordinators through an optional adapter listener. Channel messages carry sender context, route by conversation or topic, and receive durable replies after delegated work. The Web transcript shows their source. The separately built Feishu adapter supports direct messages, group mentions and topic follow-ups, and retains pending deliveries across restarts.

### Fixed

- Unbound conversations now appear in the project’s Channels tab. Operators can select a Coordinator and bind the conversation by ID. Feishu reports only chat metadata until a binding exists.
- Switching projects now shows the destination’s cached threads or loading placeholders immediately. A late response from an earlier switch can no longer replace the selected project.
- Clear the composer immediately on send, queue and steer. Text and attachments survive a reload while delivery is unconfirmed. Failed sends restore untouched drafts and quoted replies, and confirming an IME candidate keeps the draft open.

## [1.1.0] - 2026-12-04

### Added

- Projects can host multiple peer Coordinator threads. Worker reports, handoffs, browser panes, and headless waits follow the owning Coordinator. The existing Coordinator remains the default after upgrade.
- Coordinators can ask another project on the same instance a question and receive a linked reply in their own transcript. Persona and standalone or server-backed `terrace exec` support the same exchange.
- The Claude model picker lists every model family found in the installed Claude Code CLI.

### Fixed

- Fixed default-mode Claude Coordinators and Workers being unable to use Terrace Project Hub tools.
- Preserve the final reply and usage of completed Codex and Pi turns when their CLI process groups need termination after stdin closes.
- Claude projects created without a model use the Claude Code CLI default instead of Sonnet. Saved model choices are unchanged.
- The Usage page no longer times out on large databases. New indexes (migration 25) speed up the usage ledger, and provider quota cards still load when the ledger fails.
- A late "Recent threads" load no longer shifts the sidebar under the pointer after a reload or project switch.

## [1.0.1] - 2026-12-02

### Added

- One-command installer (`install.sh`) for Linux and macOS (`amd64` / `arm64`) with mandatory `SHA256SUMS.txt` verification, atomic install, and offline stdlib test coverage (`tests/test_install_script.py`).
- Simplified Chinese documentation ([README.zh-CN.md](README.zh-CN.md)) with a top bilingual switcher, a 3-command Tailscale Serve mobile PWA setup recipe, a concise comparison table and candid FAQ, and structured GitHub Issue Forms (`.github/ISSUE_TEMPLATE/`).

### Changed

- Rebalanced mobile and desktop composer proportions into a cleaner single-row bottom action layout with an airy top textarea, inline circular stop button when running with an empty draft, and zero height jump between idle and active states.
- Collapsed the cross-project **Recent threads** sidebar section by default while preserving manual expand/collapse state.
- Slimmed static Coordinator and Worker system prompts by ~60%, moved volatile project snapshots into `TurnContext` to keep LLM prompt prefix caching warm, and unified approval guidance around server-enforced `request_approval`.
- Removed dead Go core code, retired legacy CLI/environment aliases, trimmed dead frontend modal/merge shims, and guarded `/reviews` polling when a project has no active worktree branches.

### Fixed

- Avoided iOS standalone PWA download navigation traps via Web Share file handoff, retryable recovery toasts, and safe fallback opening across all download entry points.
- Fixed scroll-to-top transcript history loading with cursor pagination and scroll anchor preservation.
- Fixed Claude Code async background task tracking, subagent message isolation, and bounded post-EOF teardown so settled replies are preserved if the CLI lingers during cleanup.
- Fixed remote `terrace exec` cancellation cleanup, Codex turn accounting, and concurrent macOS APFS quota-lock creation races.
- Fixed viewport/keyboard resize scroll stranding, overscroll bounce navigation, unread read-divider finalization when a bottom jump is interrupted, composer placeholder i18n syncing, and Linux headless Chrome E2E stability.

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

[Unreleased]: https://github.com/lyu-xg/terrace/compare/v1.5.7...main
[1.5.7]: https://github.com/lyu-xg/terrace/compare/v1.5.6...v1.5.7
[1.5.6]: https://github.com/lyu-xg/terrace/compare/v1.5.5...v1.5.6
[1.5.5]: https://github.com/lyu-xg/terrace/compare/v1.5.4...v1.5.5
[1.5.4]: https://github.com/lyu-xg/terrace/compare/v1.5.3...v1.5.4
[1.5.3]: https://github.com/lyu-xg/terrace/compare/v1.5.2...v1.5.3
[1.5.2]: https://github.com/lyu-xg/terrace/compare/v1.5.1...v1.5.2
[1.5.1]: https://github.com/lyu-xg/terrace/compare/v1.5.0...v1.5.1
[1.5.0]: https://github.com/lyu-xg/terrace/compare/v1.4.3...v1.5.0
[1.4.3]: https://github.com/lyu-xg/terrace/compare/v1.4.2...v1.4.3
[1.4.2]: https://github.com/lyu-xg/terrace/compare/v1.4.1...v1.4.2
[1.4.1]: https://github.com/lyu-xg/terrace/compare/v1.4.0...v1.4.1
[1.4.0]: https://github.com/lyu-xg/terrace/compare/v1.3.10...v1.4.0
[1.3.10]: https://github.com/lyu-xg/terrace/compare/v1.3.9...v1.3.10
[1.3.9]: https://github.com/lyu-xg/terrace/compare/v1.3.8...v1.3.9
[1.3.8]: https://github.com/lyu-xg/terrace/compare/v1.3.7...v1.3.8
[1.3.7]: https://github.com/lyu-xg/terrace/compare/v1.3.6...v1.3.7
[1.3.6]: https://github.com/lyu-xg/terrace/compare/v1.3.5...v1.3.6
[1.3.5]: https://github.com/lyu-xg/terrace/compare/v1.3.4...v1.3.5
[1.3.4]: https://github.com/lyu-xg/terrace/compare/v1.3.3...v1.3.4
[1.3.3]: https://github.com/lyu-xg/terrace/compare/v1.3.2...v1.3.3
[1.3.2]: https://github.com/lyu-xg/terrace/compare/v1.3.1...v1.3.2
[1.3.1]: https://github.com/lyu-xg/terrace/compare/v1.3.0...v1.3.1
[1.3.0]: https://github.com/lyu-xg/terrace/compare/v1.2.25...v1.3.0
[v1.2.25]: https://github.com/lyu-xg/terrace/compare/v1.2.24...v1.2.25
[v1.2.24]: https://github.com/lyu-xg/terrace/compare/v1.2.23...v1.2.24
[v1.2.23]: https://github.com/lyu-xg/terrace/compare/v1.2.22...v1.2.23
[v1.2.22]: https://github.com/lyu-xg/terrace/compare/v1.2.21...v1.2.22
[v1.2.21]: https://github.com/lyu-xg/terrace/compare/v1.2.20...v1.2.21
[v1.2.20]: https://github.com/lyu-xg/terrace/compare/v1.2.19...v1.2.20
[v1.2.19]: https://github.com/lyu-xg/terrace/compare/v1.2.18...v1.2.19
[v1.2.18]: https://github.com/lyu-xg/terrace/compare/v1.2.17...v1.2.18
[v1.2.17]: https://github.com/lyu-xg/terrace/compare/v1.2.16...v1.2.17
[v1.2.16]: https://github.com/lyu-xg/terrace/compare/v1.2.15...v1.2.16
[1.2.15]: https://github.com/lyu-xg/terrace/compare/v1.2.14...v1.2.15
[1.2.14]: https://github.com/lyu-xg/terrace/compare/v1.2.13...v1.2.14
[1.2.13]: https://github.com/lyu-xg/terrace/compare/v1.2.12...v1.2.13
[1.2.12]: https://github.com/lyu-xg/terrace/compare/v1.2.11...v1.2.12
[1.2.11]: https://github.com/lyu-xg/terrace/compare/v1.2.10...v1.2.11
[1.2.10]: https://github.com/lyu-xg/terrace/compare/v1.2.9...v1.2.10
[1.2.9]: https://github.com/lyu-xg/terrace/compare/v1.2.8...v1.2.9
[1.2.8]: https://github.com/lyu-xg/terrace/compare/v1.2.7...v1.2.8
[1.2.7]: https://github.com/lyu-xg/terrace/compare/v1.2.6...v1.2.7
[1.2.6]: https://github.com/lyu-xg/terrace/compare/v1.2.5...v1.2.6
[1.2.5]: https://github.com/lyu-xg/terrace/compare/v1.2.4...v1.2.5
[1.2.4]: https://github.com/lyu-xg/terrace/compare/v1.2.3...v1.2.4
[1.2.3]: https://github.com/lyu-xg/terrace/compare/v1.2.2...v1.2.3
[1.2.2]: https://github.com/lyu-xg/terrace/compare/v1.2.1...v1.2.2
[1.2.1]: https://github.com/lyu-xg/terrace/compare/v1.2.0...v1.2.1
[1.2.0]: https://github.com/lyu-xg/terrace/compare/v1.1.0...v1.2.0
[1.1.0]: https://github.com/lyu-xg/terrace/compare/v1.0.1...v1.1.0
[1.0.1]: https://github.com/lyu-xg/terrace/compare/v1.0.0...v1.0.1
[1.0.0]: https://github.com/lyu-xg/terrace/releases/tag/v1.0.0
