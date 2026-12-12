# Runtime fallback when usage runs out

Runtime fallback covers Coordinator and Worker turns. A thread keeps its selected driver, model and effort as its primary runtime. If that runtime runs out of usage, Terrace can send a turn to another configured runtime. Once the limit resets, the next turn uses the primary again.

## Project settings

Each role has an independent policy in Project settings. The project API accepts `coordinator_fallback` and `worker_fallback` with the same shape. For example, a project could restrict Worker fallback to Claude and disable Coordinator fallback.

```json
{
  "worker_fallback": {
    "enabled": true,
    "runtimes": [{"driver": "claude", "model": "", "effort": ""}]
  },
  "coordinator_fallback": {"enabled": false, "runtimes": []}
}
```

An omitted field in a PATCH preserves that role's policy. Each role's policy can be copied together with its other runtime settings. An explicit list is exhaustive and ordered. Empty model and effort values select the driver's defaults. Validate effort against each candidate independently.

An enabled, empty list tries other installed subscription CLIs in order (Claude, Codex, agy). Pi may incur per-token API charges and requires an explicit list entry. Skip the primary, duplicate candidates, unavailable drivers and runtimes with an active limit. A disabled policy always uses the primary. If all alternatives are unavailable, show why the turn cannot switch. Do not loop or silently expand the list.

**Data and cost boundary.** A different CLI may send the prompt, attached files and recent conversation to a different provider, use another account or incur separate charges. Show this in both languages next to the controls. New projects created through the project API enable fallback with an empty list by default. Existing projects keep it disabled until explicitly enabled. Projects created from a channel template inherit the template settings.

## Detecting exhaustion

Classify only terminal driver failures as `quota_exhausted`. Prefer explicit provider codes and reset fields, then narrowly matched usage-limit messages. A bare HTTP 429, transient overload, sign-in failure, billing error, tool error, or quota text quoted in a successful response cannot trigger a switch.

| Driver | Terminal evidence | Passive evidence |
| --- | --- | --- |
| Codex | App-server usage-limit code or an explicit exhausted-credit or usage-limit message after internal retries | Primary and secondary windows in local rollout token-count events |
| Claude | A rejected rate_limit_event unless the request recovers, or an explicit usage, session, weekly or Opus limit | Local rate_limit_event windows, including separate Opus and Sonnet limits |
| agy | Model quota exhaustion or the five-hour usage limit | Previously cached quota buckets only when the model mapping is unambiguous |
| Pi | Final provider error after Pi's own retries | No common meter across providers |

Use the same passive snapshots as the usage dashboard. Consider only fresh, applicable windows with zero remaining and a future reset. Respect provider credits that still allow usage. Routing must never launch a quota probe. A passive window can cover a model family or a shared account. Terminal errors cool down the whole Codex or Claude account for that driver. A model-specific agy error cools down the selected model. Pi uses the provider prefix of a provider/model selection, with a shared key for unqualified defaults. The limit registry holds the expiry and whether it was estimated. It clears on restart. The passive monitor can still supply fresh observations after restart.

Use a future timestamp from the provider when available. Parse an explicit zone before assuming the service's local time for a date without a zone. For example, resolve a month and day near New Year against the nearest plausible future reset. Recognize Claude epoch seconds, absolute dates with ordinal days and years, local clock times, and relative countdowns such as three hours. If the reset is missing or ambiguous, allow another primary attempt after 15 minutes and label that time as an estimate. An old observation cannot extend its own expiry.

## Running a turn

1. Resolve project defaults and explicit runtime overrides first. Check limits when an auto-started worker runs and whenever a direct or queued turn starts. An idle spawn keeps its primary selection. Update the streaming assistant label and any detached snapshot with the effective runtime before launching the CLI.
2. On a confirmed primary quota failure, retry once only if the attempt ended cleanly with no visible output, tool activity or other side effects. Track activity as it happens, including replaced text, work traces, plans and MCP actions. Session initialization and the terminal diagnostic alone do not count as output. If cancellation, steering, interrupted delivery or lost runner state makes the outcome uncertain, stop. A turn that already started on an alternative cannot switch again.
3. Keep one input and one final delivery. Keep the failed attempt as a separate assistant row for the usage ledger. For detached turns, atomically retire the previous runner record and create the new attempt. Use a fresh token and spool. A recovered runner can finish its current attempt. It cannot start another attempt. Approval replies stay on the primary. A known limit stops delivery before launch. A terminal quota error stops delivery without retrying on another provider.
4. Start a fresh remote session on a runtime transition, including the return to primary. Clear the context counter and never reuse a remote ID across runtimes. Each fallback turn uses a fresh session. Subsequent primary turns may resume their own session. A manual session reset establishes a history boundary. Migration 39 establishes the same boundary at the last pre-upgrade message because older resets left no marker.
5. Look back up to 26 rows and include up to 12,000 characters of completed user and assistant messages since that boundary, in chronological order. Mark it as quoted conversation. Exclude the current input, hidden context, tool payloads and previous attachments. Include the normal project snapshot and current input once. The existing driver-change path clears the session, and the snapshot alone cannot reconstruct prior conversation.

## What users see

Show the limited runtime, reset or estimated retry time, and selected alternative in the transcript and thread header. Include the same event in Worker updates to the Coordinator. If work has started, preserve the partial response and explain why the turn stopped without retrying. Keep the primary selected in the settings. Attribute assistant usage to the runtime that produced it through the persisted author label, keeping any usage reported by a failed attempt separate.
