# Manage channel bindings

## Import in the Channels tab

Open **Channels → Import binding plan**, paste the JSON plan or choose a file, then select **Preview plan**. Review the conversation, target Coordinator, modes and owners for each entry. A plan can include other projects. Check the highlighted session resets and acknowledge them before selecting **Apply plan**. Starting a fresh session keeps the thread transcript. Editing the JSON requires a new preview. If an entry conflicts at apply time, the entire plan is rolled back.

You can bind a conversation by ID before the adapter starts. It appears in the preview with its ID and the “Not seen yet” note. Terrace fills in the name when the first message arrives. The binding plan accepts routing IDs and settings. Conversation names come from the adapter.

On an SSO deployment, open Terrace through the authenticated proxy connected to the Web Unix socket. The browser uses your signed-in identity. The JSON format is shown below.

## Roll back from Channels

| Action | English | 中文 |
| --- | --- | --- |
| Open the plan importer | Import binding plan | 导入绑定计划 |
| Preview | Preview plan | 预览计划 |
| Commit the bindings | Apply plan | 执行计划 |
| Roll back this import | Disable all bindings created by this plan | 停用本计划创建的全部绑定 |
| Open the inventory | Bindings across all projects | 所有项目的绑定 |
| Choose an adapter | Adapter | 适配器 |
| Roll back an adapter | Disable active bindings for this adapter | 停用此适配器的全部有效绑定 |
| Disable one binding | Disable | 停用 |
| Confirm the selection | Confirm disable | 确认停用 |

Immediately after Apply, choose **Disable all bindings created by this plan**, review the projects, Coordinator titles and binding IDs, then **Confirm disable**. Only newly created binding IDs are included. Rows reported as unchanged remain active.

To roll back later, open **Channels → Bindings across all projects**. Select the adapter, choose **Disable active bindings for this adapter**, review every target, then confirm. This action includes every active binding on that adapter, including bindings created by other imports. Use **Disable** on an individual row for a narrower rollback.

Each confirmed ID is disabled through the existing per-binding endpoint under the browser operator’s identity. Bulk disable reports partial completion if an individual request fails. Refresh the inventory and retry any remaining active IDs. Disabled rows show the time recorded by Terrace. The endpoint does not record the operator’s name. Disabling stops delivery; it does not undo a session reset.

A reset checkbox appears only when the preview would actually clear a session. If a Coordinator gains history after a clean preview, Apply refuses a newly required reset. Preview again to review it.

## Command line

Connect to the operator socket described below, or to the Web Unix socket on a dedicated non-SSO server. Set `TERRACE_SERVER` once or pass `--server /path/to/web.sock` after each subcommand.

```sh
export TERRACE_SERVER=unix:///path/to/web.sock
terrace channel list
terrace channel list --project PROJECT_ID --json
```

The list includes active and disabled bindings. Unbound discoveries are visible across projects. Use the adapter ID and conversation ID together to identify a chat. Copy the listed kind into the binding plan so incoming events match the binding. The title and last-seen time come from discovery or an accepted inbound event. A manual binding can have an empty title and no observation time. For bindings created before schema 32, Terrace recovers the time from accepted events when available.

## Send or record an outbound message

### From a bound Coordinator

`channel_send` queues a message to the Coordinator’s own active conversation. For example, a Web, `exec` or `message_coordinator` turn can call `channel_send({"text":"Build 128 is ready.","idempotency_key":"build-128-ready"})` while its final answer stays internal. Omit local paths, `file://` media and `thread://` links.

In legacy mode, for a direct chat message Terrace sends the final answer automatically. A `queued` or `duplicate` result from `channel_send` suppresses that automatic reply. Use `channel_no_reply` for silence.

For a background update that inherits a chat destination, final answers, choices and turn failures stay internal. Call `channel_send` to report to the chat. Background updates do not quote the triggering message by default. Set `inherit_reply: true` to request the original reference.

On a direct chat turn, `channel_send` quotes the triggering platform message on the same binding by default in both modes. Set `inherit_reply: false` for a new message without that reference. An explicit `reply_to_message_id` takes precedence. Topic routing still applies, including any root needed to reach the topic. In `shared` mode a stale inherited reference falls back to a top-level post. The tool cannot select another binding.

The tool accepts up to 16 KiB of UTF-8 `text`. The optional `content_kind` is `markdown` (default) or `text`. Feishu can fall back to text. Use a known platform `reply_to_message_id` to quote a message and `in_thread: true` to reply in a thread. Each turn can queue five messages. Reusing an `idempotency_key` on the same binding returns `duplicate` with the original IDs and consumes no additional slot. Workers and all inbound federation turns, including `standard` and `read_only`, cannot use `channel_send`.

A `shared` binding keeps the message in the calling thread. In a `per_topic` or `on_reply` direct chat or group, a topic Coordinator automatically targets its topic. A new top-level tool send from the base Coordinator creates a topic Coordinator immediately. The result includes `created_thread`, `thread_id`, `message_id`, `binding_id` and `outbox_id`. The adapter’s delivery receipt associates the platform root and topic with that thread. On Feishu, replies to any segment can continue there without another mention.

### From the CLI or HTTP API

In both `legacy` and `explicit` modes, authorized operators, Web clients and adapters with send permission can queue proactive messages using `send`. This includes opening a topic with `-new-topic` or `open_topic: true`. Use `record` when another bot or service has already delivered the message. Recording creates a transcript entry without contacting the platform or starting an agent turn.

```sh
terrace channel send --adapter example --conversation release-room \
  --source-label "Release desk" --text "Build 128 is ready." \
  --idempotency-key build-128-ready --json

terrace channel record --binding bind_example --source-label "Preview bot" \
  --content-kind card --text "Preview published for build 128." \
  --platform-message-id preview-128 --sent-at 2026-03-08T12:30:00Z --json
```

Select an active binding with `--adapter` and `--conversation`, `--binding`, or `--thread`. Combined selectors must agree. With per-topic routing, include `--topic-id` or `--root-id` for a topic. A proactive send to a topic needs an explicit root message ID unless Terrace already knows the anchor. Without a topic or root, the destination defaults to the main thread. Shared bindings use the main thread for every destination.

To give a new post its own Coordinator before anyone replies, use `-new-topic` (`open_topic: true` on the send API). This requires a `per_topic` or `on_reply` binding. Omit topic and root IDs. If you supply a thread ID, use the base Coordinator. Terrace sends a top-level post and binds its receipt to the new thread. Both a Feishu topic reply and an ordinary quote of that post reach the same Coordinator.

```sh
terrace channel send --binding bind_example -new-topic --text "Build 128 is ready." \
  -thread-context "Use the staging report for build 128 when answering questions." \
  --idempotency-key build-128-topic --json
```

Both `send` and `record` accept `-thread-context` (`thread_context` in JSON), up to 32 KiB of UTF-8. Terrace stores the note in the outbound message metadata. It stays out of the delivery queue and the chat. Authorized transcript readers and the receiving agent can see it. Only `send` accepts `open_topic`.

The operator socket and authorized Web clients accept JSON at `POST /api/channels/outbound/send` and `POST /api/channels/outbound/record`.

On the adapter socket (`channel.sock`), use `POST /channel/v1/outbound/send` to queue a message or `POST /channel/v1/outbound/record` to mirror a delivery. Both require a bearer token. The token supplies the adapter ID and limits every binding, thread and conversation lookup to that adapter’s active bindings. Omit `adapter_id` or supply the matching ID. A mismatch returns HTTP 403. The adapter socket exposes no Web, operator or approval routes.

For a process that only mirrors deliveries, pass `--channel-recorder ID=/path/to/token` to `terrace serve`. Repeat the flag for additional adapters. The same ID can also have a full `--channel-adapter` credential. Use a distinct random token in a private mode-0600 file for each credential. A `record_only` token permits only `POST /channel/v1/outbound/record`. Other routes return HTTP 403. Invalid credentials return HTTP 401.

For example, an adapter can record a delivery with this JSON body.

```json
{
  "conversation_id": "release-room",
  "content": "Preview published for build 128.",
  "platform_message_id": "preview-128"
}
```

- `content` is required. The UTF-8 limit is 16 KiB for sending and 32 KiB for recording. `content_kind` describes the text or summary and accepts `text` (default), `markdown`, `card`, `image`, `file` or `mixed`. It does not upload media. `source_label` is a single display line of up to 120 characters.
- Supply a stable `idempotency_key` for retries. Recording requires a key or platform ID. Only `record` accepts platform IDs and `sent_at`. For segmented messages use `platform_message_ids` with 1 to 20 distinct strings, or repeat the CLI flag. `platform_message_id` is the single-ID shorthand. Acknowledged IDs from the outbox share the same binding-scoped keys. A matching key returns `duplicate` with the original IDs. Keys identifying different messages return HTTP 409.
- A successful response includes `status` (`queued`, `recorded` or `duplicate`), `binding_id`, `thread_id`, `message_id`, `created_thread` and, when applicable, `outbox_id`. The boolean `created_thread` is true only when this request created a thread. A duplicate returns false and the original IDs. Check the timeline for final delivery. An unknown or disabled binding returns HTTP 404 without creating a discovery or binding.
- Optional `sent_at` uses RFC 3339 and changes the displayed time only. Server insertion order determines what the next turn sees. Set `source_message_id` only for a message originating from an assistant turn in that thread. A completed source turn prevents redundant context injection unless the outbound record adds internal context.

The timeline keeps delivery failures and silent turns visible. A silent badge means the assistant output stayed in Terrace, including when a binding was disabled during the turn. The next ordinary turn receives up to 10 recent outbound records as quoted context, with 800 UTF-8 bytes per body and 4,000 bytes overall for public excerpts. Only a successful turn that received outbound records advances the thread’s position. Failed, interrupted, read-only federation and scheduled turns leave them available for the next ordinary turn. Resetting the session starts a new context boundary. A fallback or fork can receive them in quoted transcript history instead.

When an incoming message explicitly quotes platform message IDs, Terrace retrieves up to 10 distinct matching deliveries in the same active binding, including previously consumed records. Each quoted body gets up to 2,400 UTF-8 bytes. The 32 KiB internal note budget is shared, with explicit quotes taking priority. Terrace includes whole notes and marks omissions.

`GET /api/projects/{id}/channel-bindings` returns an `outbound` array with `binding_id`, `thread_id`, `outbound_seen_seq` and `unseen_outbound_count` for each active thread. When the recent window omits or clips messages, the server logs the previous watermark, eligible count (`unseen_total`), number included and number omitted or shortened (`truncated_rows`). These logs contain no message bodies.

Schema 44 stores deduplication keys in `channel_outbound_keys` and tracks each thread’s position in `threads.outbound_seen_seq`.

## Bind, configure and disable

```sh
terrace channel bind --project PROJECT_ID --adapter ADAPTER_ID \
  --conversation CHAT_ID --kind group --topic-mode per_topic \
  --running-mode queue --owner-ids USER_A,USER_B

terrace channel configure --project PROJECT_ID --binding BINDING_ID --running-mode steer
terrace channel configure --project PROJECT_ID --binding BINDING_ID --owner-ids ''
terrace channel disable --project PROJECT_ID --binding BINDING_ID
```

`bind` prints the new binding ID. The project default Coordinator receives the chat unless you specify `--thread THREAD_ID`. Each chat needs its own available Coordinator. Use `direct` or `group` for the kind, `shared`, `per_topic` or `on_reply` for topic routing, and `queue` or `steer` for running turns. The defaults are `shared`, `queue` and an empty owner list. A thread with history or a remote session requires explicit `--reset-session`, which clears its remote session and context-token count and preserves its transcript. Busy threads and threads with pending requests retain their existing conflict checks. Configure updates only the supplied fields. Disable stops delivery for the binding.

With `on_reply`, top-level Feishu messages stay on the base Coordinator and receive flat replies. A topic reply or ordinary quote starts an independent Coordinator for its root, or resumes the one already linked to it. The base Coordinator can keep working in parallel. Replies follow the incoming style, threaded for topics and flat for quotes. Direct chats ignore `-dm-topic-window` in this mode. Group participation rules still apply. Schema 52 enables this mode on both bindings and auto-bind policies, preserving existing modes and the `shared` default.

With `per_topic`, consecutive top-level Feishu messages in a direct chat share one event within a debounce batch. Later batches reuse the first message as their topic and reply target for a sliding `-dm-topic-window` (default `60s`). The adapter saves the window in its spool across restarts. Replying to or quoting a different topic resets it. Set `-dm-topic-window 0` to start a new topic for each batch. In groups, each top-level trigger still starts a separate topic.

Two topics can run at the same time. Replies stay in the platform thread, and ordinary quotes follow their original root without forcing a threaded reply. With `shared`, the same Coordinator handles the whole chat, including quotes.

### Execution and approvals

When the server enables `--unrestricted-agents`, owners and same-tenant internal members can use unrestricted execution in the Coordinator and its Workers. Read-only Workers stay read-only. External visitors remain restricted. The adapter supplies the tenant classification, so enable this option only where you trust the adapter and internal members with host access.

Every non-owner keeps the `channel_non_owner` approval floor. Terrace requires explicit approval for high-risk requests and federation sends even if the project would otherwise approve them automatically. This check governs Terrace approval requests. It does not sandbox commands run by an unrestricted agent.

## Apply a binding plan

Create a JSON object with a `bindings` array. Entries can target different projects. Use IDs from the target instance. Omit `thread_id` to select that project's default Coordinator.

```json
{
  "bindings": [
    {
      "project_id": "PROJECT_ID",
      "adapter_id": "ADAPTER_ID",
      "conversation_id": "GROUP_ID",
      "conversation_kind": "group",
      "thread_id": "COORDINATOR_ID",
      "topic_mode": "per_topic",
      "running_mode": "queue",
      "owner_ids": ["USER_ID"]
    },
    {
      "project_id": "OTHER_PROJECT_ID",
      "adapter_id": "ADAPTER_ID",
      "conversation_id": "DIRECT_CHAT_ID",
      "conversation_kind": "direct"
    }
  ]
}
```

```sh
terrace channel apply -f plan.json --dry-run
terrace channel apply -f plan.json
terrace channel apply -f plan.json --json
```

Dry-run checks each entry in order against the running server, including conflicts between entries. It prints the proposed settings, the adapter’s observed kind when available, and any session reset, then rolls the transaction back. Check that the requested and discovered kinds agree. Incoming events must match the configured kind. Set `"reset_session": true` on the individual entry to confirm a reset. Apply repeats the checks and commits all entries together. A rejected plan exits nonzero and reports the affected entries. Correct the plan and rerun it.

Repeating an applied plan reports `unchanged` for matching bindings and preserves their sessions. A different target, kind, mode or owner membership on an existing binding produces a conflict. Use `configure` to edit its modes or owners. An identical repeated entry within a preview is marked `already_planned`. Pass `--json` to either invocation for the ordered result array.

## Dedicated operator socket on Linux

A root operator can run the binding CLI unattended while the Web API continues to require SSO. The operator listener serves binding inventory, bind, configure, disable, plan application, outbound send and record, failure alert listing and acknowledgement, and direct-chat policy management. The adapter keeps its separate listener and bearer token.

Install the [example socket unit](../examples/terrace-operator.socket.example) as `terrace-operator.socket`. Set its `Service=` to the existing service unit. PID 1 creates `/run/terrace-operator/` with `DirectoryMode=0755` and owns the `manage.sock` node as `root:root` with mode `0600`. The directory is traversable so the service account can inspect the socket's metadata. Connecting requires write access to the socket.

`DirectoryMode` applies when systemd creates the directory. If a preview installation already has a root-owned `0700` directory, change it to `0755` before restarting. Remove the old boot-time directory rule that would restore `0700`, and replace the preview service drop-in with the one below. Keep the socket itself at `0600`.

For a socket-activated Web listener, add a service drop-in that lists both sockets. In the example below, replace `terrace.socket` with the name of the existing Web socket unit. For a service that binds its own Web listener, list just `terrace-operator.socket`.

```ini
[Unit]
Requires=terrace-operator.socket
After=terrace-operator.socket

[Service]
Sockets=terrace.socket terrace-operator.socket
```

Append `--operator-uds /run/terrace-operator/manage.sock` to the existing `serve` command. The service takes the named descriptor, checks its Unix address and uses `Lstat` on the socket and each directory back to the filesystem root. Every directory must be root-owned with group and other write bits clear. The socket must be root-owned with mode `0600`. Each connection must report UID 0 through `SO_PEERCRED`. The Web listener and operator listener can arrive in either descriptor order.

Run agents under an identity without paths to host root. The [channel trust model](../SECURITY.md#chat-channels) describes the deployment boundary.

```sh
export TERRACE_SERVER=/run/terrace-operator/manage.sock
terrace channel list --json
terrace channel apply -f plan.json --dry-run
terrace channel apply -f plan.json
```

## Automatically bind new direct chats

Policies are per adapter and disabled by default. From the operator socket:

```sh
terrace channel autobind set --adapter ADAPTER --template-project PROJECT_ID \
  --name 'dm:{conversation_id}' --tenant-keys TENANT_KEY \
  --owners OWNER_ID --hourly-limit 20 --topic-mode per_topic --running-mode steer
terrace channel autobind show --adapter ADAPTER
terrace channel autobind disable --adapter ADAPTER
```

The adapter must identify the sender as internal and supply an exact tenant-key match. Groups, external contacts, missing tenant keys and previously disabled conversations keep the discovery flow. The owner list is fixed by the policy. Disabling the policy stops new bindings. Existing bindings can be disabled individually.

Use `--running-mode queue|steer` to control messages that arrive during a turn. The default, `queue`, waits for the turn to finish. With `steer`, a follow-up in the same conversation and topic can guide the active turn when no earlier message is waiting. A quote chain and a topic on the same root are separate destinations.

In legacy mode, when the driver accepts a follow-up mid-turn, Terrace can queue visible text from the previous direct chat message if its automatic reply was still enabled. The new message gets its own automatic reply even if the previous segment was internal, used `channel_no_reply` or sent a message with `channel_send`. The five-send limit applies across all segments. If steering requires a restart, Terrace also checks that no tool was running and the turn had not failed. Stopping or resolving a turn still suppresses its reply.

Schema 58 adds `--outbound-mode default|explicit` and `--exec-policy JSON` (or `@path`) to `autobind set`. The operator API and `autobind show` expose `outbound_mode` and `exec_policy`. The default maps to the binding's `legacy` automatic delivery mode.

For local commands on an isolated agy runner, use OS isolation first. Enable `--allow-unrestricted` on the runner and in `terrace ops bridge configure BRIDGE_ID`. Set `unrestricted: true` in the execution policy only within that isolation. Server restrictions and mandatory safety floors still apply.

New bindings use the policy's execution, outbound, topic and running modes whether Terrace creates or reuses a project. Changing the policy leaves existing bindings unchanged.

Use `--topic-mode shared|per_topic|on_reply` to select topic routing. On the operator socket, `PUT /api/channel-autobind/{adapter}` accepts `topic_mode` and `running_mode`. Omitted values default to `shared` and `queue`, respectively. Schema 51 adds `channel_autobind_policies.topic_mode` and sets it to `shared` for existing policies. Schema 45 supplied the `queue` default for `running_mode`. `GET` returns both fields under `policy`. The `autobind show` command prints them at the top level.

Terrace looks up the expanded name in the same order as `exec --project`. It binds the first exact match's default Coordinator. Add `--reset-session` to allow clearing its remote session when the thread has history. A busy Coordinator or a required reset without permission leaves the draft pending for retry. The transcript survives a reset.

When the name is new, Terrace creates a project and default Coordinator using the template's approval mode and custom instructions, and the Coordinator's driver, model, effort, workspace mode and working directory. That directory becomes the new project's workspace so the first turn starts there. The new project copies the template's Coordinator running mode as the default for unbound Coordinators. A Coordinator with an active channel binding uses the binding's `running_mode` by default, including for web messages. The server supplies persona and server-wide system instructions to every turn.

If the expanded name exceeds the project-name limit, the conversation appears in discovery. The adapter retains the first draft and checks for a manual binding or an edited policy. The rolling hourly limit counts new projects per adapter. Reuse and retries do not consume slots. Schema 35 stores successful binding decisions in `channel_autobind_audit`, with project and binding IDs, creation or reuse, reset outcome and Unix timestamp in nanoseconds.

Upgrade the Feishu adapter alongside core before enabling the policy. The adapter resolves a new internal direct chat using sender and conversation metadata before fetching content or uploading the first attachment. It retains the draft on a conflict, rate limit or temporary failure and delivers the first event through the usual queue and deduplication. Older adapters can discard an unbound draft during discovery.

An adapter can list its own pending discoveries with `GET /channel/v1/discoveries` using its bearer token on the adapter listener. Each row contains only `id`, `kind`, `title` and `last_seen`.

## Explicit outbound mode

Schema 57 adds `outbound_mode` to each binding. Existing bindings keep the empty string, which has the same behavior as `legacy`. Read the value in `GET /api/projects/{id}/channel-bindings`. An instance owner signed in directly through SSO can send `{"outbound_mode":"explicit"}` to `PATCH /api/projects/{id}/channel-bindings/{binding_id}`. Omit the field to preserve it. Send `"legacy"` or `""` to restore automatic replies. Other values return HTTP 400. The root operator can use the dedicated Unix socket. Project Hub tools cannot change the mode or manage alerts.

```sh
socket=/run/terrace-operator/manage.sock
terrace channel configure --server "$socket" --project PROJECT_ID --binding BINDING_ID --outbound-mode explicit
terrace channel configure --server "$socket" --project PROJECT_ID --binding BINDING_ID --outbound-mode legacy
```

In `explicit` mode an agent must call `channel_send` to send a chat message. Final text, partial answers before a steer, `ask_user` cards, failure notices and automatic guardrail alerts stay in Terrace. Authenticated proactive sends through the CLI and HTTP APIs remain available.

Switching to `explicit` cancels pending automatic deliveries. An adapter can still complete an existing lease, but Terrace will never retry that automatic delivery, even after switching back to `legacy`. Queued tool and authenticated proactive sends keep their place.

If a direct chat turn finishes normally without calling `channel_send` or `channel_no_reply`, Terrace queues one internal decision turn with the original delivery and permissions. It asks the Coordinator to call `channel_send` if a reply is needed or finish silently. No further reminder follows. The delivery marker and queue entry commit together, including for detached turns. Background updates, failures, cancellations, steered-away segments and turns waiting for a choice or approval receive no reminder. Disabling the binding stops delivery and removes outstanding reminders.

### Internal failure alerts

Channel turn failures, including guardrail stops and interrupted runs recovered at startup, create a `turn_failed` alert in `channel_ops_alerts` for explicit bindings. The alert and structured log omit conversation content and driver diagnostics. Normal completion and user cancellation do not raise alerts.

The instance owner can list alerts with `GET /api/projects/{id}/channel-ops-alerts?unacked=true` and acknowledge an alert with `POST /api/projects/{id}/channel-ops-alerts/{alert_id}/ack`. Omit the filter for acknowledged history. The Web response wraps the list in `alerts`. The operator CLI prints a JSON array. A watchdog can process each ID, then acknowledge it after handling succeeds. Repeated acknowledgements preserve the first timestamp.

```sh
terrace channel alerts --server "$socket" --project PROJECT_ID --unacked
terrace channel alerts --server "$socket" --project PROJECT_ID --ack ALERT_ID
```

## Workspace execution policies

Schema 56 adds an optional `exec_policy` to each project and channel binding. Existing rows keep the host environment. The instance owner can sign in directly through SSO and send the following body to `PATCH /api/projects/{id}` or `PATCH /api/projects/{id}/channel-bindings/{binding_id}`.

```json
{
  "exec_policy": {
    "env_mode": "allowlist",
    "env_allowlist": ["HTTPS_PROXY", "NO_PROXY"],
    "env_set": {"APP_REGION": "test"},
    "unrestricted": false
  }
}
```

A patch replaces the entire policy at that level. Omit `exec_policy` to preserve it or send `null` or `{}` to clear it. The root operator can also configure a binding through the dedicated operator socket.

```sh
terrace channel configure --server /run/terrace-operator/manage.sock \
  --project PROJECT_ID --binding BINDING_ID \
  --exec-policy '{"env_mode":"allowlist","env_allowlist":[],"unrestricted":false}'
```

- An allowlist at either level applies. Two allowlists intersect, so the example binding removes both proxy variables from the project example. Matching is exact and case-sensitive. An empty list keeps only basic runtime variables (`PATH`, home, user, shell, temporary directory, locale, terminal and XDG paths), static settings and required driver wiring.
- Workers, pipeline stages and compaction inherit active bindings from the thread, its parent and its pipeline owner. A queued delivery keeps its explicit binding policy even after the binding is disabled.
- Static values override inherited values. Apply project settings first, then active bindings in ascending binding ID order, then the explicit delivery binding. Later values win on duplicate keys. Without `env_mode`, static values alone leave host inheritance enabled. Use only non-secret settings. Values are stored in plaintext and visible in configuration responses.
- Static settings cannot replace runtime paths, user identity or driver directories (`CODEX_HOME`, `CLAUDE_CONFIG_DIR`, `PI_CODING_AGENT_DIR`). Allowlist mode inherits these from the host. Terrace can override them for isolated sessions.
- Each list or map accepts up to 128 entries. Use ASCII shell variable names of up to 128 characters. Values may contain up to 4096 bytes without NUL, CR or LF. Loader, shell startup and Terrace internal names are reserved. A merged policy exceeding the limits stops the launch.
- Setting `unrestricted` to false at either level forces restricted execution, including for internal members. True grants no additional privileges. Agents cannot change these settings through Project Hub.
- Changes apply to new launches. Stop running turns first if immediate isolation is required. On a remote runner, names refer to that runner's environment. Turns requiring filtering or static settings stay queued until a bridge advertises `exec_policy` support.
- Filtering limits the environment passed to workspace drivers, worktree setup and branch checks. It does not isolate files, login profiles, network access or other processes running as the same operating-system user. Keep credentials out of shared homes and startup files. Standalone chat retains its separate environment rules.

### Verify the identity of a workspace turn

Set `"turn_identity_audience": "example/api"` in the project or binding `exec_policy` to request a signed JWT for each launch. Use a distinct audience per relying service. The value accepts 1–128 ASCII letters, digits or characters from `._:/-`. Omit it or use an empty string to leave this level unset. A single configured audience applies across levels. Different nonempty audiences block launch. The same direct SSO owner and root operator controls apply. MCP cannot change the policy.

`terrace serve` creates a private Ed25519 key once and publishes its public key at startup. Configure the following flags or their environment equivalents.

| Flag | Environment | Default |
| --- | --- | --- |
| `--turn-identity-key-file` | `TERRACE_TURN_IDENTITY_KEY_FILE` | `<data-dir>/turn_identity_ed25519.key` (PKCS#8 PEM, 0600) |
| `--turn-identity-pub-file` | `TERRACE_TURN_IDENTITY_PUB_FILE` | `<data-dir>/turn_identity_ed25519.pub` (PKIX PEM, 0644) |
| `--turn-identity-ttl` | `TERRACE_TURN_IDENTITY_TTL` | `15m`, range `1m` through `2h` |

Keep the private key outside runner mounts and accessible only to the server account. Invalid keys, group or other access to the private key, and invalid lifetimes stop startup. To share the verification key with another account, choose a public path in a traversable directory writable only by the server. An operator can also export it offline without modifying files.

```sh
terrace identity public-key --data-dir /var/lib/terrace --format pem
terrace identity public-key --key-file /var/lib/terrace/turn_identity_ed25519.key --format jwks
```

The JWT header contains `alg=EdDSA`, `typ=JWT` and `kid`. The key ID is the unpadded base64url encoding of the first 16 bytes of SHA-256 over the raw Ed25519 public key. The JWKS contains one `OKP` key with `crv=Ed25519`, `x`, `kid`, `alg=EdDSA` and `use=sig`. Pin the trusted public key, check the signature and exact issuer and audience, and require `nbf <= now < exp`. The Go helper `identity.Verify(pub, token, expectedAud, now)` performs these checks. Synchronize clocks across hosts.

| Claims | Meaning |
| --- | --- |
| `iss`, `aud` | `terrace` and the configured audience string |
| `iat`, `nbf`, `exp` | Unix seconds. `nbf = iat` and `exp = iat + TTL` in whole seconds |
| `jti` | 16 fresh random bytes encoded as 32 lowercase hexadecimal characters |
| `project_id`, `thread_id`, `turn_id`, `role` | Launch identifiers and `coordinator` or `worker` |
| `binding_id` | Channel binding when available |
| `conversation_id`, `conversation_kind` | Channel conversation and `direct` or `group` when available |
| `actor_kind` | `user` for a verified human sender, otherwise `service` |
| `sender_id`, `stable_id`, `stable_id_type`, `sender_role` | Available channel sender fields. A direct authenticated Web submission uses the SSO subject as `sender_id`. Service turns omit all four fields. |

Worker assignments and pipeline tasks retain the initiating sender and conversation through queueing and restart. Group members keep their original roles. Worker reports, unattended continuations, scheduled turns, heartbeats and incoming federation turns run as services. A binding owner list alone never supplies a human identity.

When a Web SSO user steers an active channel turn or answers a pending channel request, Terrace issues the next token with `actor_kind: "service"` to avoid attributing the input to either user or granting their privileges.

The workspace CLI receives `TERRACE_TURN_IDENTITY_TOKEN` through its environment even with an empty allowlist. Terrace strips inherited values and reserves the name. Remote dispatch requires a trusted runner advertising both `exec_policy` and `turn_identity`. The private offer and supervisor input carry the credential. Each new launch, including a steer or resumed session, gets a fresh token. Reattaching to a still-running process preserves its environment. Jobs that outlive the TTL need a new turn to obtain a fresh token.

Treat the token as a bearer credential. The CLI and its children can read it. Keep it out of commands, prompts, logs, transcripts and tool arguments. Run untrusted work in an isolated account and sandbox. Verifiers must apply their own authorization rules and can use `jti` to detect reuse. Distribute the new public key to verifiers when rotating the signing key.

### Route workspace turns to a low-privilege runner

Set the project policy to cover all its Coordinators and workers, or set a binding policy for its channel threads and their workers. Both use the existing owner-only settings and JSON storage. For example, after pairing a runner named `isolated`, start it under a dedicated unprivileged Linux account.

```sh
terrace bridge run --sandbox=bwrap --max-turns 2 \
  --sandbox-ro-bind /srv/agent/auth.json:/run/terrace-turn/home/.codex/auth.json
```

Use the following policy on the server.

```json
{
  "exec_policy": {
    "runner_bridge": "isolated",
    "sandbox_mode": "bwrap",
    "env_mode": "allowlist",
    "unrestricted": false
  }
}
```

`runner_bridge` accepts 1–128 ASCII letters, digits or characters from `._:-`. Use a stable bridge ID where possible. Terrace tries an exact ID first, then a unique active name. Different selectors in inherited policies conflict even when they currently refer to the same runner. A manual worker assignment must match the selected runner. When spawning a worker without a bridge selector, an inherited runner takes precedence over the project default. A sandbox requirement survives every merge. Without a selector it requires an explicitly assigned compatible runner.

The server checks project access, runtime and advertised capabilities before dispatch. Offline or full runners keep eligible turns queued. Missing, revoked or incompatible runners stop dispatch. The server never substitutes its own driver. Queued deliveries retain their explicit binding. After a binding is disabled, isolation still applies to its original Coordinator, threads linked by topic keys, outbound records or inbound deliveries, and their workers and pipeline stages. This includes topics created by `channel send -new-topic` or `channel record` before any inbound delivery. MCP discovery and calls use the authenticated bridge connection. The server binds each token to the accepted turn, its thread role and its runner.

The runner uses its own workspace mapping or a private scratch directory per thread. Each sandbox sees only its working directory at `/workspace` (read-only for read-only turns), its authorized read-only attachments, its hub socket and its own context files. Private user, PID, IPC and UTS namespaces, private procfs, minimal root filesystem, private `HOME` at `/run/terrace-turn/home`, and private `/tmp`, `/dev/shm` and `/run` separate concurrent turns. The runner removes temporary context and attachment files at turn end. It also sweeps orphaned attachment directories on startup and after turns, skipping live supervisors and CLI groups. Network access remains available.

- `--sandbox=bwrap` or `TERRACE_BRIDGE_SANDBOX=bwrap` applies to every turn on that runner. The runner probes bubblewrap on startup and exits on failure. Use `--bwrap-bin` to override PATH lookup. An unconfigured runner rejects sandbox-required offers.
- Sandbox drivers default to an environment allowlist. Supply CLI credentials explicitly. Repeat `--sandbox-ro-bind` or `--sandbox-rw-bind` with absolute `src` or `src:dst` paths without control characters. Sources must exist. The runner resolves host symlinks and rejects mounts exposing the runner home or private state. Under the data directory only descendants of `cli-home` are eligible. A writable source there must be a directory.
- Reserve `/`, `/tmp`, `/dev`, `/proc`, `/workspace`, `/run`, `/usr`, `/bin`, `/sbin`, `/lib`, `/lib64`, `/lib32` and `/etc`. Custom destinations can use paths such as `/opt/tools` and subpaths of `/run/terrace-turn/home`. The home directory itself cannot be replaced.
- Mount the complete installation of a non-system CLI, including wrappers, symlink targets and their dependencies. For example, `--sandbox-ro-bind /srv/tools:/opt/tools` maps `/srv/tools/bin/cli` to `/opt/tools/bin/cli`. An unmapped executable must be a standalone static binary.
- By default the CLI home is ephemeral. Terrace replays bounded quoted history instead of resuming a CLI session. To persist sessions and token refreshes, explicitly bind a writable directory at the driver's home subdirectory. Use `.codex` for Codex, `.claude` for Claude, `.gemini` for agy or `.pi` for Pi. For example, after isolated Codex login, add `--sandbox-rw-bind "$HOME/.terrace-bridge/cli-home/.codex:/run/terrace-turn/home/.codex"` to `bridge run --isolated-cli-home --sandbox=bwrap`. A read-only credential file or a writable directory for another driver leaves session replay unchanged.
- Every turn on a runner can read every mounted credential and modify every writable bind, including saved sessions. Use separate runners for different trust boundaries.
- Host worktree setup and branch check commands are blocked for routed turns. Pipelines still require verifiable server checkout evidence and stop at unsupported pinned reviews or host checks. The bridge does not synchronize Git repositories.
- Manual and idle compaction and project heartbeats cannot use this runner protocol and fail closed. Coordinator forks use transcript replay when the project preserves placement. A fork that would lose binding-specific isolation is rejected.
