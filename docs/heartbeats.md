# Project heartbeats

In project settings, expand **Project heartbeats** and choose **New heartbeat**.
Enter a name, choose a trigger, check **Enabled**, and save. No schedules are
created during upgrade. **Run now** checks an enabled schedule immediately
without moving its next interval. **Edit** lets you pause it. Deleting a
schedule removes its run history. Both actions cancel any active summary.

An interval checks the project every 300 to 604800 seconds, anchored in UTC.
After downtime, Terrace checks once and advances to the next slot. An event
schedule watches one kind of evidence, such as a failed check. It reconciles
current state on updates and every 30 seconds, so short-lived events between
observations can be missed. Changes during a run are coalesced.

The default check uses Go and costs no model tokens. It compares up to 32
sorted items per kind from decisions awaiting a user, blocked tasks, failed latest
checks, unacknowledged guardrails and verified tasks ready to land. It ignores
progress, timestamps and its own output. New items and changed evidence produce
one short alert per schedule. Requests between workers and coordinators stay
quiet. The Tasks overview keeps unresolved items visible even after the
original alert leaves the history. Resolving some items updates the overview
without sending another alert. Open
**Recent changes** to see actionable results from the last 64 runs. Owner Web
Push follows the project mute setting. A quiet check adds no chat, unread
count, worker report, channel message or push.

An optional pinned Codex, Claude or Pi model can select the most relevant
evidence IDs. It sees only the bounded snapshot and a fixed instruction,
without project files, conversations or tools. Summaries use normal usage
accounting and have a five-minute limit or the shorter configured guardrail.
Private summaries count toward the project budget. When the budget permits
work again, resume a paused project from its visible incident in Tasks.
An unavailable runtime, exhausted budget or guardrail can prevent a summary.
The check still reports new evidence. SVP daily briefings remain independent.

Schema 54 is additive. Older servers reject newer databases. To downgrade,
restore a verified backup from before the upgrade.
