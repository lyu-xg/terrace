# Manage channel bindings

## Import in the Channels tab

Open **Channels → Import binding plan**, paste the JSON plan or choose a file, then select **Preview plan**. Review the conversation, target Coordinator, modes and owners for each entry. A plan can include other projects. Check the highlighted session resets and acknowledge them before selecting **Apply plan**. Starting a fresh session keeps the thread transcript. Editing the JSON requires a new preview. If an entry conflicts at apply time, the entire plan is rolled back.

You can bind a conversation by ID before the adapter starts. It appears in the preview with its ID and the “Not seen yet” note. Terrace fills in the name when the first message arrives. The binding plan accepts routing IDs and settings. Conversation names come from the adapter.

On an SSO deployment, open Terrace through the authenticated proxy connected to the Web Unix socket. The browser uses your signed-in identity. The JSON format is shown below.

## Command line

Use a running, dedicated non-SSO Terrace server that includes the binding-plan API. Connect to its Web Unix socket. Set `TERRACE_SERVER` once or pass `--server /path/to/web.sock` after each subcommand.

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
