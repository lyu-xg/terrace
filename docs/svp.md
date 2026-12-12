# Instance briefing Coordinator (SVP)

Choose a dedicated Coordinator in a project with no channel binding. Open its conversation and copy the thread ID after `#thread/` in the URL. Set `TERRACE_SVP_THREAD` to that ID in the server environment and restart Terrace. Remove it and restart to disable the feature. A worker, resolved thread or channel-bound Coordinator is ineligible. This is an instance-wide setting. Everyone with access to the instance can open the briefing thread.

Scheduled briefings and direct SVP turns stay on the configured provider even when project fallback is enabled. A quota rejection ends the turn without sending project summaries to another provider.

Select **SVP · All projects** at the top of Pinned Projects to open the designated conversation. This shortcut leaves saved pins in their original order. Ask for a briefing when you need one. The Coordinator reads pending questions and approvals, blockers, active work and recent reports from the local database. Overview includes the three most recently updated threads per project. Project detail includes the latest twelve. Both prioritize pending requests and active work updated within a day. Results are capped at 24 KiB of compact JSON in the MCP text returned to the model. When truncated, use a project or thread ID to narrow the request. Ask for a specific project or thread to drill down. Usage defaults to the last 24 hours and supports 1–744 hours. Reported costs can be incomplete. Opening a briefing spends the SVP turn only.

For direction, name the project and action explicitly. A direct user request to the SVP allows up to 32 outgoing messages from the SVP and 64 total routing legs. Other senders retain their own limits. The SVP accepts replies and completion notifications for its own requests. Other Coordinators cannot initiate requests to the SVP. The normal approval policy still applies.

## Optional daily briefing

Set both `TERRACE_SVP_DAILY=09:00` and `TERRACE_SVP_ZONE=Asia/Shanghai` in the server environment and restart. Choose a two-digit local hour and minute and an IANA time zone. Leave the time unset for on-demand use only.

The server checks twice a minute. It skips a missed minute or a busy thread. A date claim in the data directory prevents duplicate turns across restarts and repeated local times. If submission fails after the claim, that day is skipped.

Scheduled turns start a fresh session and read the database snapshot through `svp_overview` and `svp_detail`. If the reason for a delay is unclear, the briefing offers to ask and waits for your direction. Claude uses plan mode with native tools disabled. Codex uses a read-only sandbox with shell, image viewing and web search disabled, and a temporary configuration that loads only the project hub and the existing file-based login. Pi exposes only the two reporting tools. The agy driver refuses scheduled briefings because it has no read-only mode.

A successful daily turn sends a best-effort Web Push to subscribed devices, respecting project mutes and presence. The push links to the SVP conversation and contains no report text. Read the conversation for the report even if delivery fails.
