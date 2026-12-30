# Feishu channel adapter

This executable connects an enterprise custom Feishu app to the Terrace channel listener. It receives events over an outbound WebSocket and sends replies through Feishu's messaging API. Use one running process and one private spool per bot and adapter identity. Feishu documents cluster delivery for this connection. “If multiple clients (enterprise custom apps) are deployed for the same application, only one random client will receive the message.” Stop an existing consumer before handing event reception to its replacement. [Feishu Go SDK, Handle events, “Precautions”](https://open.feishu.cn/document/server-side-sdk/golang-sdk-guide/handle-events.md).

## Set up

1. Use a Terrace server with the channel API. Configure its dedicated Unix listener with `terrace serve --channel-uds "$CHANNEL_SOCKET" --channel-adapter "feishu=$SERVER_TOKEN_FILE"`. Give the adapter its own copy of the matching bearer token and a separate file containing the app secret. Both files must be regular files with mode 0600. Grant the adapter access to the channel socket.
2. Enable the bot capability, select long-connection event delivery and subscribe to `im.message.receive_v1`. Start the adapter when the developer console asks for a connection. Publish the app with the required permissions and add the bot to the intended group. Give it permission to receive direct messages and group mentions, read quoted messages and resources, and send as the bot. Receiving unmentioned follow-ups requires permission to receive other group messages. Contact and chat read access supplies sender and group names where available. [Receive message permissions](https://open.feishu.cn/document/server-docs/im-v1/message/events/receive).
3. Build from this directory and run with the bot's open ID, its own tenant key and an adapter-owned spool directory (0700). The example uses symbolic configuration values.

```sh
go build -o channel-feishu .
./channel-feishu \
  -app-id "$APP_ID" -app-secret-file "$APP_SECRET_FILE" \
  -tenant-key "$APP_TENANT_KEY" -bot-open-id "$BOT_OPEN_ID" \
  -channel-uds "$CHANNEL_SOCKET" -token-file "$ADAPTER_TOKEN_FILE" \
  -spool "$ADAPTER_SPOOL"
```

After starting the adapter, message the bot directly or mention it in a group. In the target project open **Project & settings → Channels**, refresh, check the adapter and conversation ID, and bind it to the intended Coordinator. Use the Web binding API to configure topic mode and owner open IDs.

Upgrade the core and adapter together to enable quote-chain routing and typed sender context.

## Delivery

By default, the adapter accepts direct user messages, explicit group mentions of this bot, and unmentioned follow-ups in joined topics. In groups it skips mentions addressed only to others, any mention of another identified bot, and @all, even inside a joined topic or quote chain. Mentioning this bot and another person together is supported. Bot-authored messages are ignored.

By default, in an ordinary group quote chain, the first confirmed outgoing reply records participation under the chat and root message ID. If a quote arrives while the first send is awaiting confirmation, the callback asks Feishu to retry it. Subsequent unmentioned replies with that root can start turns, including after an adapter restart. A silent turn or a reply sent only inside a topic leaves an ordinary quote chain unjoined. When starting with a fresh spool, mention the bot again to resume an older chain. Under a per-topic binding, messages in the chain share a Coordinator and use ordinary quoted replies. Top-level questions still start topics.

To receive all human messages in selected groups, grant Feishu `im:message.group_msg` and set `-unmentioned-groups 'oc_example_a,oc_example_b'` with group chat IDs. Use `-unmentioned-groups '*'` for every group. This option is off by default. It includes top-level messages, unjoined topics and quote chains, human mentions and `@_all`. The adapter still skips bot senders and messages mentioning another identified bot. The model can use `mentioned_bot` to decide when to stay silent with `channel_no_reply`. Terrace ignores content from unbound chats.

The core assigns the sender role using `sender.id` (Feishu’s app-scoped open ID) and tenant membership. For persona identity checks, the adapter also supplies `stable_id` and `stable_id_type` from the event, preferring `union_id`, then a `user_id` with a tenant key, then `open_id`. When using a tenant-scoped user ID, match its accompanying `tenant_key` as well. An event with only a stable ID can still start a turn. An owner match requires the configured open ID. Older adapters’ untyped IDs appear as type `id`. The union ID is shared across apps from the same provider. [Feishu user identity scopes](https://open.feishu.cn/document/home/user-identity-introduction/introduction.md).

The event callback commits each accepted message to the local spool before returning. The default debounce interval is 750 ms (`-debounce`). A batch can combine up to 32 messages from the same chat, topic and sender. Quotes, topic seeds and supported images/files are fetched after acknowledgement. Attachments are limited to 25 MiB each, with two minutes per platform download. An unavailable or oversized attachment is marked in the text. Rate limits and temporary service failures leave the draft available for retry. When the core advertises automatic binding, the worker first resolves a new internal direct chat using its conversation ID and sender identity. A matching tenant policy returns a binding before attachment upload or event submission. The binding lookup is scoped to the draft's chat. If the generated project name is too long, the draft waits for a manual binding or a policy edit. A rate limit or conflict preserves the first draft for retry. For chats that remain unbound, the worker discards the draft and queues only the chat ID and kind for discovery. It does this before fetching sender names, chat titles, quotes, or files. It posts this metadata to `/channel/v1/discoveries` independently of bound deliveries. A 404 from an older core completes the signal locally. Temporary failures retry the metadata, including across restarts. Once prepared, the serialized batch survives restarts and is posted unchanged until Terrace accepts it, recognizes a duplicate or reports an unbound conversation. Invalid, oversized and overlapping event responses leave the intact batch in the spool's `held` bucket for inspection. The adapter logs its batch ID.

TurnContext lists the conversation ID, all triggering message IDs in order, and the available platform thread and root IDs. An ordinary quote chain can have a root ID without a topic thread ID. The optional event field `mentioned_bot` is true when any message in that batch explicitly mentioned this bot. A missing flag or an unresolved mention displays as `unknown`. The adapter supplies `platform_root_id` independently of the root used for reply routing, including an empty value when the platform omitted it. A legacy reply anchor with uncertain platform provenance is labeled as a routing root. Missing or unsafe IDs display as `unavailable`.

The spool keeps the 65,536 most recent completed message IDs. It tracks up to 8,192 ignored IDs separately so unrelated group traffic cannot evict a completed delivery. Every ID in a pending or held batch stays pinned. After an upgrade from the original spool format, the old ID index stays read-only for 24 hours. If a redelivery arrives after its ID has left the local history, the core still checks its message IDs and can return an overlap for inspection.

The adapter renders native rich-text posts and language-wrapped variants. When multiple renditions are available, it selects Chinese, then English, then the first remaining locale sorted by key. Text mentions and rich-text mention nodes use the supplied display names.

### Outgoing replies

The default `-reply-format post` sends Markdown in a single `md` element per ordinary Feishu message bubble. Direct messages, groups, quoted replies and topic replies use the same format. No new configuration is required. Use `-reply-format text` for plain text. Turn failure notices always use text. The spool preserves the format of pending segments across restarts, including text queued by older versions.

In posts, the adapter escapes `$` before digits outside code, mentions, URLs and link destinations to prevent Feishu from treating prices as math and breaking bold formatting. Plain text, including fallbacks, keeps the original dollar signs.

By default, the adapter redacts drive-letter paths such as `D:\share\data\app.db` and `C:/logs/app.log` only on Windows. Set `-scrub-windows-paths=true` to redact them on other hosts or `-scrub-windows-paths=false` to preserve them on Windows. This applies to plain text and Markdown link destinations. The adapter always filters `file://`, `thread://`, `~/` and recognized POSIX paths such as `/home/` and `/tmp/`.

Use Feishu's [native mention syntax](https://open.feishu.cn/document/uAjLw4CM/ukTMukTMukTM/im-v1/message/create_json) in the reply, for example `<at user_id="ou_example123">Example</at>`. Both formats accept it. A display name such as `@Example` alone performs no ID lookup.

The adapter targets 8,000 UTF-8 bytes per segment and budgets for JSON escaping under the 30 KB post limit. It preserves mention tags and keeps top-level backtick and tilde code fences together when they fit. Larger blocks continue in separately fenced bubbles. Feishu may expand styled content further.

On an explicit invalid parameter (230001) or message length (230025) rejection from the send or reply API, the adapter retries that segment as text with a separate UUID ending in `t`. Retries after a restart reuse that text UUID. The invalid parameter code can also indicate a routing error, in which case text delivery may fail too. Timeouts, missing confirmations, throttling and server failures never trigger a format change.

The outbox poll claims one lease at a time. Confirmed segments are recorded locally. If a send's outcome is unknown, its next attempt uses the same platform UUID, formed from the outbox ID and the one-based segment number. A completed item gets one final receipt containing all message IDs and available topic aliases. A stale lease gives way to the new owner. An empty `-failure-text` suppresses the notice for a failed turn.

Feishu documents a 3-second event-processing deadline on its SDK WebSocket connection. Send and reply both accept a `uuid` of up to 50 characters and deduplicate for one hour. An ambiguous send retried after that window can appear twice. [Long connection](https://open.feishu.cn/document/server-docs/event-subscription-guide/event-subscription-configure-/request-url-configuration-case) · [Send](https://open.feishu.cn/document/server-docs/im-v1/message/create) · [Reply](https://open.feishu.cn/document/server-docs/im-v1/message/reply).

### Failed turn notifications

Set `-failure-command` to an operator executable to receive a notification when the adapter claims a `turn_failed` outbox item. This works with an empty `-failure-text` and also when sending the chat notice fails. The adapter runs the executable directly with no arguments and supplies one JSON object on stdin.

```json
{"binding_id":"binding-example","conversation_id":"room","thread_id":"coordinator-example","topic_id":"topic-example","root_id":"root-example","outbox_id":"out-example","error_class":"turn_failed"}
```

`thread_id` identifies the Terrace thread. The platform topic and root IDs are omitted when absent. Upgrade the core to include binding and Terrace thread IDs in outbox claims. Older cores leave those two values empty. The payload contains only these identifiers and the static error class.

The hook is disabled by default. When enabled, the adapter spools one notice per failed outbox ID before chat delivery. A separate worker consumes notices in arrival order, gives each command ten seconds, and waits five seconds after each attempt. Keep the same spool across restarts. It retains the outbox IDs to suppress duplicate notifications. Pending notices survive a restart. A crash after a notice is claimed or a command failure can lose that alert.

### Undelivered reply notifications

Pass `-dead-command /absolute/path/to/notify` to run an operator executable. The executable receives one JSON object on stdin. The adapter invokes the path directly with no arguments. For example, a lease that expired on its final attempt produces the following input.

```json
{"outbox_id":"out_example","conversation_id":"room","kind":"reply","attempts":8,"last_error":"Delivery lease expired"}
```

A dedicated worker claims one notice at a time for the adapter’s active bindings, waits for the command to finish, and waits five seconds before claiming another. Each invocation has a ten-second timeout. Normal sends and receipts continue independently. A permanent failure, a failed eighth attempt, or expiry of the eighth lease can produce a notice. The core marks expired leases dead on the next outbox poll.

The hook is disabled by default and requires core schema 31. Unclaimed dead items, including existing ones, are eligible when enabled. Claiming consumes a notice. A lost claim response, adapter shutdown, or command failure can therefore lose that alert. The thread’s undelivered count remains available. The payload excludes message text and attachments. Feishu send errors contain only status and error codes or a local delivery reason. The core caps the error summary at 256 characters.

## Verify

Run `go test -race ./...` from this directory. The suite uses a local fake Feishu gateway, messaging API and Terrace channel socket with fictional credentials. For a manual test with a dedicated tenant, check a direct message, group mention, new topic, unmentioned topic follow-up, a quoted reply, a silent turn and disconnect/reconnect. Check Markdown rendering, actual mention notifications and long code blocks in the client. Record the server and adapter revisions alongside the tenant test results.
