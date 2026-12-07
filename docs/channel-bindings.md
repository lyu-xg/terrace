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

## Bind, configure and disable

```sh
terrace channel bind --project PROJECT_ID --adapter ADAPTER_ID \
  --conversation CHAT_ID --kind group --topic-mode per_topic \
  --running-mode queue --owner-ids USER_A,USER_B

terrace channel configure --project PROJECT_ID --binding BINDING_ID --running-mode steer
terrace channel configure --project PROJECT_ID --binding BINDING_ID --owner-ids ''
terrace channel disable --project PROJECT_ID --binding BINDING_ID
```

`bind` prints the new binding ID. The project default Coordinator receives the chat unless you specify `--thread THREAD_ID`. Each chat needs its own available Coordinator. Use `direct` or `group` for the kind, `shared` or `per_topic` for topic routing, and `queue` or `steer` for running turns. The defaults are `shared`, `queue` and an empty owner list. A thread with history or a remote session requires explicit `--reset-session`, which clears its remote session and context-token count and preserves its transcript. Busy threads and threads with pending requests retain their existing conflict checks. Configure updates only the supplied fields. Disable stops delivery for the binding.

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

A root operator can run the binding CLI unattended while the Web API continues to require SSO. The operator listener serves binding inventory, bind, configure, disable, plan application and direct-chat policy management. The adapter keeps its separate listener and bearer token.

Use a system-level socket unit. Choose a private directory directly under a trusted directory such as `/run`. Provision it with systemd-tmpfiles at boot, before the socket unit starts. For the example below, the tmpfiles.d entry is:

```text
d /run/terrace-operator 0700 root root -
```

Example `terrace-operator.socket`:

```ini
[Unit]
After=systemd-tmpfiles-setup.service

[Socket]
ExecStartPre=/usr/bin/test -d /run/terrace-operator
ListenStream=/run/terrace-operator/manage.sock
FileDescriptorName=terrace-operator
SocketUser=root
SocketGroup=root
SocketMode=0600
Service=terrace.service

[Install]
WantedBy=sockets.target
```

Add these settings to the existing service. Keep its existing Web socket in `Sockets=` if it uses socket activation. A service that creates its own Web listener can use the operator socket alone.

```ini
[Unit]
Requires=terrace-operator.socket
After=terrace-operator.socket

[Service]
Sockets=terrace-operator.socket
BindReadOnlyPaths=/run/terrace-operator/manage.sock:/run/terrace-operator.manage.sock.inode
```

Append `--operator-uds /run/terrace-operator/manage.sock` to the existing `serve` command. PID 1 creates the socket and passes the listening descriptor to the service. The service verifies the descriptor name and address, the root-owned 0700 parent and trusted ancestors, and the root-owned 0600 socket. The private bind mount lets an unprivileged service inspect the filesystem inode. Its destination is the private directory path followed by a dot, the socket filename and `.inode`. Terrace checks the mount's origin and read-only flag. It uses Linux socket diagnostics (`NETLINK_SOCK_DIAG`) to match the activated descriptor to the verified filesystem inode. The service needs neither directory search permission nor additional capabilities. Both listener types may arrive in either descriptor order.

`--operator-uids` accepts a comma-separated list of numeric peer UIDs and defaults to `0`. Every accepted connection must also pass the filesystem access check. Listing another UID does not grant it filesystem access. The non-root service UID cannot be listed. Run the agent under an identity without paths to host root. See [SECURITY.md](../SECURITY.md#chat-channels).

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
  --owners OWNER_ID --hourly-limit 20
terrace channel autobind show --adapter ADAPTER
terrace channel autobind disable --adapter ADAPTER
```

The adapter must identify the sender as internal and supply an exact tenant-key match. Groups, external contacts, missing tenant keys and previously disabled conversations keep the discovery flow. The owner list is fixed by the policy. Disabling the policy stops new bindings. Existing bindings can be disabled individually.

Terrace looks up the expanded name in the same order as `exec --project`. It binds the first exact match's default Coordinator. Add `--reset-session` to allow clearing its remote session when the thread has history. A busy Coordinator or a required reset without permission leaves the draft pending for retry. The transcript survives a reset.

When the name is new, Terrace creates a project and default Coordinator using the template's custom instructions and the Coordinator's driver, model, effort, workspace mode and working directory. That directory becomes the new project's workspace so the first turn starts there. The server supplies persona and server-wide system instructions to every turn. The binding uses `shared` topics and `queue` delivery. If the expanded name exceeds the project-name limit, the conversation appears in discovery. The adapter retains the first draft and checks for a manual binding or an edited policy. The rolling hourly limit counts new projects per adapter. Reuse and retries do not consume slots. Schema 35 stores successful binding decisions in `channel_autobind_audit`, with project and binding IDs, creation or reuse, reset outcome and Unix timestamp in nanoseconds.

Upgrade the Feishu adapter alongside core before enabling the policy. The adapter resolves a new internal direct chat using sender and conversation metadata before fetching content or uploading the first attachment. It retains the draft on a conflict, rate limit or temporary failure and delivers the first event through the usual queue and deduplication. Older adapters can discard an unbound draft during discovery.

An adapter can list its own pending discoveries with `GET /channel/v1/discoveries` using its bearer token on the adapter listener. Each row contains only `id`, `kind`, `title` and `last_seen`.
