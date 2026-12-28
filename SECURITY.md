# Security policy

## Supported versions

Security fixes target the latest `v1.x` release of Terrace. Please upgrade to the latest `v1.x` release before reporting an issue; older `v1.x` releases and pre-release builds are outside the security support window.

## Report a vulnerability

Send reports through [GitHub private vulnerability reporting](https://github.com/lyu-xg/terrace/security/advisories/new). Include the Terrace version, affected route or component, relevant deployment settings, and reproducible steps using synthetic data. Remove credentials, MCP capabilities, private paths, and conversation contents from attachments. Use the private report to coordinate disclosure.

## Self-hosting checklist

- Serve a single trusted operator or mutually trusted group per instance. Give each group a separate OS identity and data directory. Agents can execute commands using the service account's privileges.
- Keep the default loopback binding for local use. For remote access, use a private backend Unix socket and an HTTPS reverse proxy with SSO. Restrict socket access to Terrace and the proxy. If the proxy connects over TCP, set `TERRACE_TRUSTED_PROXIES` to its peer CIDRs and restrict backend ingress to those peers.
- Set `TERRACE_REQUIRE_SSO=1` and strip client-supplied identity headers at ingress before setting authenticated values. The defaults are `X-Sso-User` and `X-Sso-Sub`. Keep authentication active on the WebSocket route as well as the HTTP routes.
- Approval decisions and rule management use authenticated SSO ingress. For Unix sockets the proxy must run under a different UID from Terrace, and socket permissions must restrict other clients. With TCP, use explicit trusted proxy CIDRs and firewall direct backend access from agent processes. Keep Terrace's database and service credentials inside the deployment's trust boundary.
- Set `TERRACE_ORIGIN` to the exact public origin, including scheme and any non-default port. Keep the public origin consistent across asset, API, and WebSocket requests, including subpath installations.
- `TERRACE_FILE_SCOPE` defaults to `workspace`, limiting browser access to project roots, configured extra directories, uploads, and Library files. Trusted users with project settings access can select host directories as workspaces or extra roots within `TERRACE_SCAN_ROOT`. Broader `home` and `host` scopes are opt-in via `TERRACE_FILE_SCOPE` or `--file-scope`; enabling `host` extends browser access to files available to the OS account. Excluding chat sandbox and upload paths from the browser does not isolate account data under host scope. The Terrace database, its WAL and CLI credential files can still be readable. Browser file scope and agent execution permissions are independent controls. Keep unrestricted agent execution off unless you intend to grant the CLIs broader access.
- Protect the SQLite database, uploads, Library, worktrees, backups, and provider credentials. MCP capabilities identify an active turn and are revoked when that turn ends. Processes running as the same UID share an OS trust boundary and may be able to observe credentials or capabilities. Use separate OS identities when you need that isolation.

## Cross-instance federation

Federation is off by default (`TERRACE_FEDERATION_ENABLED=0`). Each instance keeps its own trust group, operating system identity, data directory, SSO policy and approval authority. Pairing authenticates an endpoint and exposes no projects. Both owners must explicitly map a local Coordinator to a remote alias before they can exchange messages. Treat all remote text as untrusted input. A peer cannot approve local actions.

### Deployment

1. Follow the SSO checklist above on both instances. Set `TERRACE_FEDERATION_ENABLED=1` and `TERRACE_FEDERATION_PUBLIC_URL=https://alice.example/terrace`, including the actual subpath. Set `TERRACE_ORIGIN=https://alice.example` and optionally set `TERRACE_FEDERATION_DISPLAY_NAME` for invitations. Each endpoint must be reachable from the other over HTTPS without redirects.
2. Use [the Caddy examples](examples/Caddyfile.example). Exempt only the path ending in `/api/federation/v1/*` from browser SSO. Strip cookies, both identity headers and the deployment prefix, preserve `Origin`, and forward to that instance's private socket. The isolated gateway rejects browser origins and accepts only signed protocol requests. Keep the UI, WebSocket, all other APIs and especially `/api/federation/admin/*` behind SSO. With federation off there is no gateway or SSO exemption.
3. Prefer separate hostnames for independent browser trust boundaries. Pattern B uses separate sockets and SSO policies on one host. Paths share a [browser origin](https://developer.mozilla.org/en-US/docs/Web/Security/Same-origin_policy), so code running on either page could access the other as a signed-in user. Use that layout only when both web applications can share that level of trust.
4. Leave `TERRACE_FEDERATION_ALLOW_PRIVATE_ENDPOINTS=0` unless the instance needs private callbacks. A direct SSO user accepting an invite can set `allow_private_endpoint` for that peer. The instance-wide override also permits private and loopback destinations chosen by invite holders during callbacks. Restrict outbound networking accordingly. The client checks resolved addresses at dial time and always rejects link-local and known metadata addresses.

### Pairing and revocation

Only a direct SSO user from a trusted proxy can manage peers, invitations, links or draft exchanges. Local accounts, implicit loopback trust and same-UID socket clients cannot manage federation. Restrict SSO admission to trusted owners. `/api/meta` advertises `federation_admin` only to eligible callers.

Terrace stores the Ed25519 private key in `federation/identity_ed25519.pem` under the data directory (directory mode 0700, key mode 0600). Protect it with the database and backups. Replacing the key changes the instance ID and requires fresh pairing. Share the single-use invitation privately and compare the public key fingerprint over a trusted channel. Never put the invitation in a URL, log or ticket. It expires after 15 minutes. Only its hash is stored. A failed callback can consume it, in which case issue a new invite.

The accepting instance pins the signed invite key and sends a signed challenge. The inviter redeems the secret and calls the advertised endpoint back with that challenge. Both sides verify signed acknowledgements. Requests bind the sender, target instance, prefix-stripped API path, timestamp, nonce and exact body. Keep clocks synchronized within five minutes. SQLite rejects nonce replays across restarts. Successful responses sign the status, request nonce and response body digest.

Pause blocks traffic locally. Revoking a peer immediately revokes its links, cancels pending sends and withdraws matching grants. The signed remote notice is best effort. If the remote instance is offline, its owner should revoke separately. A ping tests authenticated reachability without exposing project names.

The transport accepts envelopes up to 32 KiB and UTF-8 text or Markdown up to 16 KiB. Inbound turns default to read-only. Outbound drafts require approval by default. Review the exact text with **View full draft** before approving. An owner can allow ordinary text for an exact destination or set `auto_allow_replies` for replies on a link. Review these settings carefully when multiple Coordinators share a destination.

Choose an inbound mode for each link.

- **Read-only** (`read_only`, the default) runs each message in a separate session without the Coordinator's conversation history. The driver must enforce read-only access. The turn cannot steer a running session or replace its session ID.
- **Standard** (`standard`) uses and updates the bound Coordinator's session. Use this mode only with peers you trust with that conversation. Earlier private messages may influence a reply, and later owner turns can see remote input. Treat the contents of remote messages as untrusted, even when the sender is authenticated.

In standard mode an incoming question waits for its own turn so another task's answer cannot be sent as its reply. An owner can steer that turn. Replies and notifications can steer ordinary owner work when the Coordinator uses steer mode. If the running driver lacks native steering or runs unrestricted, Terrace interrupts that work and resumes the session with restricted permissions. Turns with a separate reply destination or a pending decision keep incoming messages queued.

External input grants no local authority. The running turn remains restricted after a remote steer. Project auto-approval and saved grants cannot authorize local actions for that turn. External turns cannot enumerate other peers or start a new cross-project conversation. Review outbound reply policies before enabling standard mode.

## Push notifications

Push notifications are on where approval cards are, and `TERRACE_WEB_PUSH=0` turns them off. Their routes accept only the direct SSO user that may decide approvals, and each user sees and removes only their own devices. Every user who turns notifications on gets the instance's asks, as they see the same cards in the app; run separate instances for people who should not see each other's work. A device's push endpoint works as a bearer address for that device, so the API never returns it and it is not logged; of a push service's error reply only a short reason code is kept, because error text can echo the address, and a failed connection is recorded without its URL. Terrace sends only to the Apple, Google, Mozilla and Microsoft push services over HTTPS and does not follow redirects. A notification carries the project and thread names and the one-sentence ask, encrypted end to end to the device; the push service sees only its size and timing. Write asks that are safe to show on a lock screen. The VAPID private key in `webpush/vapid_private.pem` under the data directory signs every push; keep it with the database. If it is lost or replaced, Terrace makes a new one and each device shows notifications as off until they are turned on again there. A notification only opens Terrace. Decisions still go through the signed-in page and its approval checks.

## Voice input

Voice input is off by default. In Settings → General → Voice input, choose a trusted OpenAI-compatible service. Stopping a recording, including at the five-minute limit, sends the audio through Terrace to that service. Cancel before stopping to discard it. Terrace keeps the recording in memory during the request and inserts the transcript into the browser's draft. Check the provider's retention policy before dictating sensitive information.

Protect `stt.json` in the data directory and its backups. A saved key is stored in this file (mode 0600) and takes precedence over the configured environment variable. Changing the base URL preserves the saved key. For a keyless loopback server, clear **both** the saved key and the environment variable name. Use `TERRACE_OWNER_SUBJECT` to restrict settings to a trusted owner. Anyone allowed to edit these settings can choose the destination and which environment variable to send as a bearer token.

## Chat channels

The optional Linux operator listener accepts only peers with UID 0 from `SO_PEERCRED` and serves operator routes including channel management, outbound sending and recording, and maintenance. PID 1 creates the root-owned mode-0600 socket and passes its named descriptor to the service. Terrace checks the socket with `Lstat` and requires root ownership and no group or other write bits on every directory in the path. Mode 0755 lets the service inspect the socket. Web binding management retains its existing SSO and proxy checks.

A proactive send authorizes delivery to an existing binding. The Web outbound routes require a trusted direct SSO user when SSO is enabled. Otherwise they require the local Web Unix socket. Protect both operator and Web sockets from untrusted processes.

The adapter bearer token authorizes proactive sends and delivery records only for that adapter’s active bindings. Anyone with the token and access to the adapter socket can queue messages to those chats. The token grants no operator or approval access. Recorded content and labels are untrusted transcript data, visible to project readers and included in search, backups and future agent context. A display label provides no authority. Do not include credentials, private download URLs or tokens in message summaries or internal thread context.

Use a distinct unprivileged agent identity without sudo, control of privileged containers or access to credentials for a privileged account. A process that can become host root can use root's operator rights. Direct write access to the service database or executable also grants control independently of the socket.

Auto-bind trusts the authenticated adapter to report conversation kind, tenant membership and tenant key. Only direct chats from configured internal tenants qualify. Policy owners are explicit IDs. Auto-created projects inherit the template project’s approval mode, including `auto_all` when configured. A template with a shared working directory gives the new Coordinator the same filesystem access. The adapter discovery listing exposes only that adapter's conversation metadata.

When targeting the Web Unix socket, the binding CLI uses the same access model as `terrace exec --server` and expects a dedicated non-SSO instance. Web binding routes on an SSO instance require the existing authenticated direct-user identity. The adapter listener exposes only its adapter routes. Restrict Web socket access to the operator and trusted processes.

The authenticated binding UI lists unbound chats across the instance because a chat has no project until an operator binds it. With SSO enabled, this list requires the same direct-user identity as binding creation. Each adapter can report a conversation ID (up to 1024 bytes), kind and optional display title. The core keeps those fields, the adapter identity, first and last observation times and a signal count. Retries may increase the count. Message content, sender identity, quotes and attachments are excluded. The most recent 100 chats per adapter are eligible for binding from discovery for seven days after last observation. Expired entries are hidden immediately and deleted on new observations, at startup and hourly. Creating a binding copies the title and last observation time into the binding and clears the discovery record in the same transaction. Accepted events update the binding’s last-seen time. A new observation after disabling a binding can rediscover the chat.

Binding a conversation extends the instance's trust group to everyone who can post in it. Their messages drive agents with the service account's privileges. Binding also grants standing permission to send final replies to that conversation. Sender roles give the model identity context. Access control and isolation require separate instances, OS identities, and data directories for different trust groups.

Projects can share a working directory. Within a project, Coordinators share the workspace, Memory and Library, and can read each other's Workers. Instructions planted by one participant can reach another conversation through these stores. Adopting a Worker changes who receives its report. A report for an earlier chat assignment retains that chat’s reply destination when the new owner synthesizes the result. Processes with the service UID can access credentials, sockets and data available to that UID. On instances without SSO, any process with access to the Web API can change bindings and owner lists.

Use the adapter-supplied typed identifier in TurnContext when a persona needs to recognize a sender. Display names and message text can be chosen by chat participants. Feishu user IDs are tenant-scoped, so compare the tenant key together with a `user_id`. Owner roles are assigned by Terrace from the binding’s owner-list principal (the app-scoped open ID for Feishu).

An adapter token can submit messages as any sender, including an owner, in its bound conversations. Keep the adapter token and Feishu app secret in separate mode-0600 files. Run the adapter under its own OS identity with access to the dedicated channel listener and its private spool directory. The spool includes queued message content and delivery records. Keep the Web socket and Terrace data directory inaccessible to that identity.

When direct-user SSO approval cards are enabled, only the authenticated Web user can record a decision. Chat messages cannot resolve a card or a handoff. Agents still need to request approval when required. With cards disabled (including persona mode), a model may treat a direct owner reply as authorization. Only the transcript records that exchange. Its reliability depends on the platform identity, adapter integrity, token secrecy and model judgment.

Only verified channel owners retain the project's normal approval settings. Member and external chat turns and unattended scheduled briefings disable unrestricted agent mode and bypass automatic approval, including standing rules, thread grants and `auto_all`. Delegated work and reports carry the same restrictions. Workers still hand requests to their Coordinator. With cards disabled, the Coordinator cannot obtain a grant for a restricted turn.

Channel replies use at-least-once delivery. Adapters should remove local paths, `file://` media and `thread://` references before rendering replies, and use the outbox ID for platform deduplication. Retries outside the platform's deduplication window can produce duplicate messages.

A configured `-dead-command` runs with the adapter’s OS privileges. Use an operator-controlled executable. It receives the conversation ID and bounded error summary as well as delivery status metadata. Keep adapter error summaries free of message content and credentials.

## Pending approvals

Newer direct user messages and unconsumed user input in the queue, including verified channel owner messages, require explicit confirmation before approval. Messages already incorporated by a native steer follow transcript order. For Git pushes and history rewrites tied to a checkout, Terrace records the commit at request time and checks HEAD again at approval. A changed or unavailable HEAD requires denial and a new request. Neither check prevents denial. The check covers the commit at decision time and does not lock the checkout during subsequent execution.
