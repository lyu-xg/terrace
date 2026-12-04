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
- `TERRACE_FILE_SCOPE` defaults to `workspace`, limiting browser access to project roots, configured extra directories, uploads, and Library files. Trusted users with project settings access can select host directories as workspaces or extra roots within `TERRACE_SCAN_ROOT`. Broader `home` and `host` scopes are opt-in via `TERRACE_FILE_SCOPE` or `--file-scope`; enabling `host` extends browser access to files available to the OS account. Browser file scope and agent execution permissions are independent controls. Keep unrestricted agent execution off unless you intend to grant the CLIs broader access.
- Protect the SQLite database, uploads, Library, worktrees, backups, and provider credentials. MCP capabilities identify an active turn and are revoked when that turn ends. Processes running as the same UID share an OS trust boundary and may be able to observe credentials or capabilities. Use separate OS identities when you need that isolation.

## Bound chat conversations

Binding a chat extends the instance's trust group to everyone who can post there. Their messages drive agents with service-account privileges. A binding grants standing permission to send final replies into the chat. Sender roles give the model identity context. Projects and Coordinators share the instance's OS privileges, and Coordinators in a project share its Memory and workspace. Use a separate instance, OS identity and data directory for a different trust group.

A channel token holder can inject a message identifying any sender, including an owner, into the adapter's bound chats. Give each adapter a separate mode-0600 token file. Run it under an OS identity that can reach its dedicated channel listener and its private spool. Restrict the Terrace web socket and data directory to their existing trusted processes. Processes under the same UID share access to files readable by that UID.

With SSO approval cards enabled, a channel message cannot record an approval decision. With cards disabled, actions can depend on how the model interprets an owner's message. A project's automatic approval rules also apply to turns triggered from chat. On an instance without SSO, access to the web API can include changing bindings and their owner IDs.
