# Feishu channel adapter

This executable connects an enterprise custom Feishu app to the Terrace channel listener. It receives events over an outbound WebSocket and sends replies through Feishu's messaging API. Use one running process and one private spool per bot and adapter identity.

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

## Delivery

The adapter accepts direct user messages, group mentions of the bot and user follow-ups in topics it has joined. An ordinary quoted reply carries quoted context. A per-topic group binding starts a new topic from each top-level question. Under a shared binding, a top-level mention leaves future threads silent until the bot participates in that thread. An unavailable display name stays empty. The core receives the sender's open ID, display name and tenant comparison, and assigns the role.

The event callback commits each accepted message to the local spool before returning. The default debounce interval is 750 ms (`-debounce`). A batch can combine up to 32 messages from the same chat, topic and sender. Quotes, topic seeds and supported images/files are fetched after acknowledgement. Attachments are limited to 25 MiB each, with two minutes per platform download. An unavailable or oversized attachment is marked in the text. Rate limits and temporary service failures leave the draft available for retry. For chats absent from the active binding list, the worker discards the draft and queues only the chat ID and kind for discovery. It does this before fetching sender names, chat titles, quotes, or files. It posts this metadata to `/channel/v1/discoveries` independently of bound deliveries. A 404 from an older core completes the signal locally. Temporary failures retry the metadata, including across restarts. Once prepared, the serialized batch survives restarts and is posted unchanged until Terrace accepts it, recognizes a duplicate or reports an unbound conversation. Invalid, oversized and overlapping event responses leave the intact batch in the spool's `held` bucket for inspection. The adapter logs its batch ID.

The spool keeps the 65,536 most recent completed message IDs. It tracks up to 8,192 ignored IDs separately so unrelated group traffic cannot evict a completed delivery. Every ID in a pending or held batch stays pinned. After an upgrade from the original spool format, the old ID index stays read-only for 24 hours. If a redelivery arrives after its ID has left the local history, the core still checks its message IDs and can return an overlap for inspection.

The adapter renders native rich-text posts and language-wrapped variants. When multiple renditions are available, it selects Chinese, then English, then the first remaining locale sorted by key. Text mentions and rich-text mention nodes use the supplied display names.

The outbox poll claims one lease at a time. Confirmed segments are recorded locally. If a send's outcome is unknown, its next attempt uses the same platform UUID, formed from the outbox ID and the one-based segment number. A completed item gets one final receipt containing all message IDs and available topic aliases. A stale lease gives way to the new owner. An empty `-failure-text` suppresses the notice for a failed turn.

Feishu documents a 3-second event-processing deadline on its SDK WebSocket connection. Send and reply both accept a `uuid` of up to 50 characters and deduplicate for one hour. An ambiguous send retried after that window can appear twice. [Long connection](https://open.feishu.cn/document/server-docs/event-subscription-guide/event-subscription-configure-/request-url-configuration-case) · [Send](https://open.feishu.cn/document/server-docs/im-v1/message/create) · [Reply](https://open.feishu.cn/document/server-docs/im-v1/message/reply).

## Verify

Run `go test -race ./...` from this directory. The suite uses a local fake Feishu gateway, messaging API and Terrace channel socket with fictional credentials. For a manual test with a dedicated tenant, check a direct message, group mention, new topic, unmentioned topic follow-up, a silent turn and disconnect/reconnect. Record the server and adapter revisions alongside the tenant test results.
