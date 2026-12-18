# Disk usage and cleanup

Open **Settings → Disk usage** in any project. The panel covers **all projects on this server**. When `TERRACE_OWNER_SUBJECT` is set, both reads and writes on `/api/disk` require the matching direct SSO owner. Local accounts cannot act as the owner. When unset, the panel remains readable to users with access to Terrace and any direct SSO approval actor can save the policy, request a dry run or start cleanup.

Save changes before previewing. A dry run refreshes the measurements and eligibility checks without writing archives, deleting files or updating threads. Review the skipped rows as well as the eligible count.

## Schedule and policy

Automatic cleanup starts **off**. When enabled, the server cleans at startup and hourly. **Clean now** applies the saved policy once, including archive expiry, even when the schedule is off. Saving settings triggers a scan only. The same monitor serializes scheduled runs and operator requests.

Terrace stores the policy in `$DATA_DIR/janitor.json` and loads it at startup. The defaults are shown below.

```json
{
  "enabled": false,
  "idle_days": 3,
  "retention_days": 30,
  "warning_percent": 10,
  "tmp_enabled": true,
  "tmp_hours": 24,
  "system_tmp": false,
  "compact_enabled": false,
  "compact_after_days": 7,
  "backup_rotate_enabled": false,
  "backup_keep_pre_upgrade": 3,
  "backup_keep_daily": 7,
  "backup_keep_weekly": 4
}
```

`GET /api/disk` returns the policy, cached snapshot, retention preview, last run and running flag. Send `POST /api/disk` with `{"mode":"dry"}`, `{"mode":"real"}` or `{"mode":"settings","policy":{...}}` with the complete policy above. The separate [SQLite retention](../README.md#sqlite-retention) actions use `retention` for a preview, `compact` to shorten tool details and `rotate-backups` to remove expired managed backups. Days range from 1 to 3650, backup counts from 0 to 3650, temporary file hours from 1 to 8760 and the warning threshold from 1 to 99. The latest manual preview lives in memory. The last real run survives a restart in `janitor-last.json`. No database migration is required.

Terrace measures the root filesystem and sums regular file lengths at startup and hourly. Sparse files, hard links and compression can make these sums differ from allocated blocks. The data total includes the managed temporary directory. External worktrees are counted separately. With Web Push configured, subscribed devices receive a warning below the free space threshold (default 10%). The warning resets when space recovers or Terrace restarts.

## Worktrees

* A managed worker must be done or resolved with no updates for the grace period (default 72 hours). Running, idle and waiting threads are protected. Active turns, queued messages, open requests and branch operations block cleanup. A real run reserves the branch and checks the thread again before removal.
* Terrace also scans `worktrees/<project>/<thread>` under the data directory or the configured worktree root. If SQLite confirms that the thread is gone, the preview identifies an orphan. The newest modification in its tree must be older than the same grace period. A missing database row alone never authorizes deletion. Only a registered linked checkout on a Terrace branch qualifies. The primary repository must confirm the registration. Terrace checks for detached turns, visible processes using the checkout and concurrent thread creation. It always keeps the orphan branch.
* Dirty files, unfinished Git operations and locked checkouts block cleanup. Git must show the tip in the base (the current default branch for an orphan) or a local remote-tracking ref. Terrace does not fetch. Tracking refs can be stale, so Terrace retains the local branch for a pushed tip outside the base. A unique unmerged tip stays in place with reason `local`. After removal, Terrace runs `git worktree prune` in the owning repository using Git's normal expiry rules.

The panel shows a reason per checkout. The API reports `last.orphans`, `last.skipped` and `last.skipped_reasons`. Each real run records decisions in `archive/manifest.jsonl` under the data directory. A prepared entry precedes removal. The final entry records the outcome and the measured checkout size. A `record` or `prune` error means the checkout was removed but the database update or Git pruning failed.

## Temporary files

`$DATA_DIR/tmp` is private (0700). Terrace uses it for Git rebase previews, quota query scratch directories and archive builds. Uploads stream into their secured destination. Files that require atomic replacement, Git index files, turn state and independent CLI data directories stay with their owners.

* `tmp_enabled` includes temporary files in scheduled and manual cleanup. Each immediate entry is considered as a unit. All contents must be older than `tmp_hours` (default 24). Expired scratch files are **deleted without an archive**.
* `system_tmp` additionally opts into directories named `terrace-*` directly under the system temporary directory, with a minimum age of 24 hours. The system temporary directory must have the sticky bit if other accounts can write there. Leave this off if unrelated tools share the prefix. Loose system files, other names and `terrace-exec-*` directories (which may contain explicitly retained data) are excluded.
* Every entry and descendant must belong to the server UID. Links, special files, foreign devices, group- or world-writable directories, recent writes, and lock or activity markers such as `.lock`, `.open`, `.active` and `.in-progress` protect the whole entry. Visible open files and working directories are checked via Linux procfs or `lsof` elsewhere. Process visibility depends on host permissions. Use a marker for long-lived jobs even if they close their files. A failed process scan blocks cleanup.

`snapshot.sizes.tmp` counts managed bytes only. `snapshot.tmp` previews eligible entries, bytes and skipped entries across the selected locations. `last.tmp` and the manifest record the sweep totals, including removed entries and bytes. Temporary filenames are omitted from the manifest.

## Recovering ignored outputs

Terrace archives ignored outputs under `archive/<project>/<thread>.tar.zst`. List contents with `tar --zstd -tf FILE` and extract into an empty directory with `tar --zstd -xf FILE -C DIRECTORY`. Treat outputs as private. Common credential filenames and nested repositories block cleanup. Filename checks cannot identify every secret. Virtual environments, dependency directories and common caches are discarded without archiving.

Limits are 512 MiB per file, 2 GiB total uncompressed content and 100,000 files per checkout. Exceeding a limit, failing to archive or finding an existing archive keeps the checkout. Archive publication uses a hard link, so keep the temporary and archive directories on the same filesystem. If removal fails after archiving, verify the existing archive and move it aside before retrying. Archives expire after 30 days by default. Copy any outputs you need longer elsewhere.
