# Resolving done Workers

Open **Settings → Housekeeping** in any project to preview all projects. The panel requires direct SSO through a trusted proxy and a subject matching `TERRACE_OWNER_SUBJECT`. With no owner configured, use the [Linux operator socket](channel-bindings.md#dedicated-operator-socket-on-linux). Channel adapters cannot invoke either interface.

**Resolve** marks a thread read, keeps its summary and remote session, and removes it from the active list. The panel submits only the eligible IDs in the preview. The existing immediate resolve action in each project is unchanged. Resolving leaves checkouts, branches and files in place. [Disk cleanup](disk.md) has a separate policy and schedule.

## Operator commands

Run as root with `TERRACE_OPERATOR_UDS` set or pass `--operator-uds /run/terrace-operator/manage.sock`.

```sh
terrace ops resolve-done --project example --json
terrace ops resolve-done --project example --older-than 14d --dry-run
terrace ops resolve-done --project example --older-than 14d --apply --json
```

The default is a read-only preview. Omitting `--project` scans all projects. The optional age overrides the saved cooldown for this invocation only. The command sends a POST to `/ops/hygiene/resolve-done` on the root-only socket. It never opens the database. Every apply rechecks workers before resolving them.

## Eligibility

Only done Workers qualify. Pending and answering requests, running, settling, detached and queued turns all block resolution. The cooldown uses the latest message creation, request update or queued input. Administrative changes to thread timestamps have no effect. Workers without activity evidence remain in cooldown.

Shared Workers require no file checks. For a worktree, Terrace checks registration, Git locks and operation markers, staged and unstaged changes, and untracked files outside ignore rules. The tip must be reachable from the base or a local remote-tracking ref. Terrace never fetches during this check. Local tracking refs can be stale.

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
  "projects": {
    "example": { "cooldown_days": 14, "include_worktree_workers": false }
  }
}
```

Save changes in Settings to refresh the preview. Each enabled project participates at startup and hourly. An all-project run honors both the instance cap and each project cap. A single-project run uses that project's cap. Remaining workers appear as `max_per_run`. The policy accepts 1 to 3650 days and 1 to 10000 workers per run.

The owner API supports GET and PATCH on `/api/hygiene/policy`. A partial `done_workers` update preserves the other settings. Including `projects` replaces the overrides. POST `{}` to `/api/hygiene/resolve-done` to preview. Add `"project_id":"example"` to scope the request. Set `"apply":true` to apply, optionally restricting the action to a `thread_ids` array.

The policy is saved by atomic replacement. Real runs append a timestamp, actor (`operator-uds`, `owner-sso` or `auto`), project, thread, decision and reason to `$DATA_DIR/housekeeping/manifest.jsonl`. Both files use mode `0600`. No channel messages or alerts are sent.
