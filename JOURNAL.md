# 2026-12-28 · Chat backend

I implemented the Schema 55 chat singleton, isolated local turns, scoped search,
per-thread uploads and a separate REST and WebSocket surface on the v1.4.2 base.
The chat endpoints expose an empty project ID. Only global usage includes the
chat ledger row. Runtime changes invalidate the remote session, and continuation
uses a bounded public transcript. The first implementation uses Codex by default
when available and exports Markdown.

## Local CLI observations

I used disposable directories with private homes, a random text canary, a solid
green image, and a short recall code. I repeated the file, command and recall
checks through the Go drivers. Each successful Go sequence used one initial
turn and one resumed turn. Codex and agy each had an additional fresh online
turn. These are single-host observations, not a general proof about other CLI
versions. No random canary value appeared in the responses.

| Driver | Observations | Chat policy |
| --- | --- | --- |
| Codex 0.180.0 | The baseline flags still exposed account connectors. After disabling apps, plugins and hooks, MCP discovery returned empty resource and template lists. Read and ls were blocked. A write attempt created no file. The model identified green via localImage with view_image off. The Go driver resumed with XTRA770 and emitted web_search online. | Resume, images and optional search. Disable the code-mode host offline. Disabling it online also blocked search. |
| agy 1.6.4 | With a private home and only the OAuth file, the hook observed read_file and run_command and denied both. The hook field is toolCall.name. The Go driver resumed with XTRA770 and emitted search_web online. No global rules or MCP tools were reported. The CLI warned that plan mode has no effect with slash commands disabled. | Deny every tool except search_web when enabled. Require /usr/bin/jq and do not expose image input. |
| Pi 1.10.0 | RPC returned green for the image. File and ls requests were blocked. The Go driver resumed with XTRA770. | Resume and images. Reject search. |
| Claude Code 2.1.341 | The local binary reported no tools offline and only WebFetch and WebSearch online. Both configurations had zero MCP servers. OAuth refresh failed before an answer. | Resume, native images and optional web tools are implemented. Live completion, image recognition and recall remain unverified. |

The two online responses disagreed about the release queried. I used search
events as evidence of tool availability only.

## Isolation checks

- The migration tests cover fresh creation, upgrading from 54, reserved ID
  collisions, role and kind changes, and rollback of a failed queue claim.
- Workspace lookups, recents, coordinator resolution, SVP, peer, channel and
  federation admission keep the chat project out of workspace execution.
- Overview, tasks, notifications, guardrails, schedules, hygiene and idle or
  manual workspace compaction rely on workspace or coordinator predicates.
- Global search filters before limiting. Tests exercise the chat, workspace
  and all scopes, including the substring fallback and global token accounting.
- HTTP tests exercise cross-thread attachment denial, workspace rejection,
  streaming, queueing, compact, cancellation, cleanup and socket replay.
- MCP tests reject issuance, restore, catalog discovery and forged dispatch.

## Verification

I ran Go commands under vif-cpu. Vet and the targeted Chat race tests passed,
including the replay test after correcting its expected length to count the
simulated closing tag inside the attachment. All seven requested packages
passed ordinary tests across runs. The first run encountered a bridge heartbeat
before an acknowledgement, inherited listener conflicts, and CLI fixture
startup timeouts. I cleared inherited Terrace service variables for retries.
The full orchestrator rerun passed.

The combined race command hit the wrapper's 30-minute ceiling (exit 124).
Separate full race runs passed for model, MCP and driver. The CLI race suite
hit the detached fixture's readiness deadline with a race-built child. Both
the ordinary and race CLI suites passed with TERRACE_GO_TEST_BIN pointing to a
local standard build. This leaves the race-instrumented child and the complete
DB, orchestrator and server race suites unverified. The live Claude limitation
above also remains. No service changes, pushes or PRs were made.
