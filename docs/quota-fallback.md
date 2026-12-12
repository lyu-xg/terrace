# Runtime fallback when usage runs out

This proposal covers Coordinator and Worker turns. A thread keeps its selected driver, model and effort as its primary runtime. If that runtime runs out of usage, Terrace can send a turn to another configured runtime. Once the limit resets, the next turn uses the primary again.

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

An enabled, empty list tries the other available drivers in catalog order (Claude, Codex, Pi, agy). Skip the primary, duplicate candidates, unavailable drivers and runtimes with an active limit. A disabled policy always uses the primary. If all alternatives are unavailable, show why the turn cannot switch. Do not loop or silently expand the list.

**Data and cost boundary.** A different CLI may send the prompt, attached files and recent conversation to a different provider, use another account or incur separate charges. Show this in both languages next to the controls. The proposed default for new projects is enabled with an empty list. Keep existing projects disabled until explicitly enabled to preserve their provider choices.

## Detecting exhaustion

Classify only terminal driver failures as `quota_exhausted`. Prefer explicit provider codes and reset fields, then narrowly matched usage-limit messages. A bare HTTP 429, transient overload, sign-in failure, billing error, tool error, or quota text quoted in a successful response cannot trigger a switch.

| Driver | Terminal evidence | Passive evidence |
| --- | --- | --- |
| Codex | App-server failure on the active turn after internal retries, including a failed turn/completed event | Primary and secondary windows in local rollout token-count events |
| Claude | API error or failed result after the stream settles | Local rate_limit_event windows, including separate Opus and Sonnet limits |
| agy | Structured error or unsuccessful result with an explicit usage limit | Previously cached quota buckets only when the model mapping is unambiguous |
| Pi | Final provider error after Pi's own retries | No common meter across providers |

Use the same passive snapshots as the usage dashboard. Consider only fresh, applicable windows with zero remaining and a future reset. Respect provider credits that still allow usage. Routing must never launch a quota probe. Scope limits to the model or model family unless a shared account window is explicit. Scope Pi to the provider and model. Keep only the scope, observation time, source and expiry. Never store raw failure text in the limit registry.

Use a future timestamp from the provider when available. Parse an explicit zone before assuming the service's local time for a date without a zone. For example, resolve a month and day near New Year against the nearest plausible future reset. If the reset is missing or ambiguous, allow another primary attempt after 15 minutes and label that time as an estimate. An old observation cannot extend its own expiry.

## Running a turn

1. Resolve project defaults and explicit runtime overrides first. Check limits when an auto-started worker runs and whenever a direct or queued turn starts. An idle spawn keeps its primary selection. Record the effective runtime before creating the assistant message or detached runner.
2. On a confirmed primary quota failure, retry once only if the attempt ended cleanly with no visible output, tool activity or other side effects. Track activity as it happens, including replaced text, work traces, plans and MCP actions. Session initialization and the terminal diagnostic alone do not count as output. If cancellation, steering, interrupted delivery or lost runner state makes the outcome uncertain, stop. A turn that already started on an alternative cannot switch again.
3. Keep one input and one final delivery. Persist the attempt number and activity through detached checkpoints. Retire the first runner and its token before starting another with a fresh spool. Recovery must never replay an ambiguous attempt or deliver a second approval response.
4. Start a fresh remote session on a runtime transition, including the return to primary. Clear the context counter and never reuse a remote ID across runtimes. Only resume an ID associated with the effective runtime. A manual session reset also establishes a history boundary.
5. Add a bounded, chronological excerpt of prior visible user and assistant messages since that boundary to the new session. Mark it as quoted conversation. Exclude the current input, hidden context, tool payloads and previous attachments. Include the normal project snapshot and current input once. The existing driver-change path clears the session, and the snapshot alone cannot reconstruct prior conversation.

## What users see

Show the limited runtime, reset or estimated retry time, and selected alternative in the transcript and thread header. Include the same event in Worker updates to the Coordinator. If work has started, preserve the partial response and explain why the turn stopped without retrying. Keep the primary selected in the settings. Attribute assistant usage to the runtime that produced it through the persisted author label, keeping any usage reported by a failed attempt separate.
