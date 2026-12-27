# Resolving done Workers and stale channel topics

Open **Settings → Housekeeping** in any project to preview all projects. The panel requires direct SSO through a trusted proxy and a subject matching `TERRACE_OWNER_SUBJECT`. With no owner configured, use the [Linux operator socket](channel-bindings.md#dedicated-operator-socket-on-linux). Channel adapters cannot invoke either interface.

**Resolve** marks a thread read, keeps its summary and remote session, and removes it from the active list. The panel submits only the eligible IDs in the preview. The existing immediate resolve action in each project is unchanged. Resolving leaves checkouts, branches and files in place. [Disk cleanup](disk.md) has a separate policy and schedule.

## Operator commands

Run as root with `TERRACE_OPERATOR_UDS` set or pass `--operator-uds /run/terrace-operator/manage.sock`.

```sh
terrace ops resolve-done --project example --json
terrace ops resolve-done --project example --older-than 14d --dry-run
terrace ops resolve-done --project example --older-than 14d --apply --json
terrace ops resolve-stale-topics --project example --older-than 7d --dry-run --json
```

The default is a read-only preview. Omitting `--project` scans all projects. The optional age overrides the saved cooldown for this invocation only. The commands POST to `/ops/hygiene/resolve-done` or `/ops/hygiene/resolve-stale-topics` on the root-only socket. The CLI never opens the database. Every apply rechecks threads before resolving them.

## Eligibility

For `done_workers`, only done Workers qualify. Pending and answering requests, running, settling, detached and queued turns all block resolution. The cooldown uses the latest message creation, request update or queued input. Administrative changes to thread timestamps have no effect. Workers without activity evidence remain in cooldown.

Shared Workers require no file checks. For a worktree, Terrace checks registration, Git locks and operation markers, staged and unstaged changes, and untracked files outside ignore rules. The tip must be reachable from the base or a local remote-tracking ref. Terrace never fetches during this check. Local tracking refs can be stale.

For `stale_topics`, only idle child Coordinators with a routing key on an enabled channel binding qualify. Default, base binding and standalone Coordinators are excluded. The activity clock also includes inbound events and outbound creation and update times. Without activity evidence a topic stays in `cooldown`. An unclaimed delivery failure blocks resolution as `dead_outbox` until its notice is claimed and the cooldown has elapsed. Manual Stop pauses (`paused`) block both automatic and bulk manual runs. Owners can still resolve a paused topic individually. Open requests on the topic or its Workers, active or queued turns, guardrail pauses, pending deliveries, unfinished or detached Workers, pending Coordinator updates, peer exchanges and federation links block resolution.

A channel reply reopens the original topic with its transcript, handle and remote session. MCP `list_coordinators` hides resolved Coordinators and reports `omitted_resolved_count` when nonzero. Pass `include_resolved: true` to show them.

## Policy and audit

The default policy in `$DATA_DIR/hygiene-policy.json` has automatic resolution disabled. The example adds one optional project override. Omitted override fields inherit the instance defaults.

```json
{
  "done_workers": {
    "auto": false,
    "cooldown_days": 7,
    "include_worktree_workers": true,
    "max_per_run": 50
  },
  "stale_topics": { "auto": false, "cooldown_days": 7, "max_per_run": 50 },
  "projects": {
    "example": { "cooldown_days": 14, "include_worktree_workers": false, "stale_topics": { "auto": true } }
  }
}
```

Save changes in Settings to refresh the preview. Each enabled project participates at startup and hourly. An all-project run honors both the instance cap and each project cap. A single-project run uses that project's cap. Remaining threads appear as `max_per_run`. The policy accepts 1 to 3650 days and 1 to 10000 threads per run.

The owner API supports GET and PATCH on `/api/hygiene/policy`. A partial `done_workers` or `stale_topics` update preserves the other settings. A nonempty `projects` object merges fields by project, including nested `stale_topics` fields. Omitted fields and other projects are preserved. Set a project, its `stale_topics` section or an override field to `null` to remove it. Setting `projects` to `{}` or `null` clears all overrides. POST `{}` to `/api/hygiene/resolve-done` or `/api/hygiene/resolve-stale-topics` to preview. Add `"project_id":"example"` to scope the request. Set `"apply":true` to apply, optionally restricting the action to a `thread_ids` array.

The policy is saved by atomic replacement. Real runs append a timestamp, actor (`operator-uds`, `owner-sso` or `auto`), project, thread, decision and reason to `$DATA_DIR/housekeeping/manifest.jsonl`. Topic records include `"kind":"stale_topic"`. Automatic topic runs record only resolved and failed decisions. Skips remain visible in previews and manual runs. Both files use mode `0600`. No channel messages or alerts are sent.
