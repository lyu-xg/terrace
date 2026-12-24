# Turn guardrails

Open **Terrace Settings → General → Turn guardrails**. The policy applies to
all projects. It starts disabled. A zero threshold turns off that check.

- **No visible progress** measures time since the last change to text, a tool
  call, work trace or plan. A quiet command can exceed this limit while still
  doing useful work. Waiting, connection heartbeats and usage reports do not
  extend the deadline.
- **Total time** includes waits, native steers and quota retries. Queue time
  and waiting for a Bridge slot are excluded.
- **Consecutive tool failures** counts distinct structured failures. Success,
  a declined action or an unknown result breaks the streak. Output text never
  determines the result.

Timing settings apply when execution begins. Local detached supervisors keep
checking them during a server outage. Bridge runners use server-side checks
and the existing stop control. They have no offline enforcement. Older clients
may omit tool outcomes. Settings shows the number of timed runs and Bridges.

## Rolling budgets

A project or thread pauses when observed usage reaches a limit. Budget changes
apply on the next check. The window uses assistant creation time, including
any still-running assistant that started earlier. Billable tokens include
input, output, cache reads and cache creation. A separate thinking counter
does not add to this total. Costs use provider reports. Local estimates are
excluded. Cost-only policies block autonomous starts without evidence of
reported costs for that driver in the project window. Coverage measures the
share of assistant rows with usage telemetry.

Providers can report late and several turns may run before a checkpoint.
For a hard spending limit use the provider's controls. Automatic idle
compaction pauses while a budget is enabled. Manual compaction has a
15-minute deadline.

## Recovery

**Tasks → Needs you** shows outstanding incidents. Acknowledge a pause to
allow queued work to continue. The interrupted input stays in the transcript.
Check the effects of interrupted commands before asking for a retry. For a
timing or tool failure a fresh Web message or owner channel message can also
resume the conversation. For a budget pause, wait for usage to fall or adjust
the limit first. Automatic successors still require acknowledgement.

Settings uses GET and PUT at `/api/settings/guardrails`. PUT accepts the
policy object returned under `policy`. Persisted settings are stored in
`guardrails.json` under the data directory. A malformed file blocks autonomous
starts until corrected. To acknowledge an incident, POST a JSON body such as
`{"incident":"guard_example"}` to
`/api/threads/{thread_id}/guardrail/resume`. Use the incident identifier from
the current task's `request_id`. Project incidents share a single identifier.
A stale acknowledgement, active interruption or exhausted budget returns 409.
The endpoints use the same access checks as disk settings.
