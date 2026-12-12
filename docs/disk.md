# Disk usage and worktree cleanup

Open **Settings → Disk usage** in any project. The policy and buttons apply to **all projects**. Only a direct SSO approval actor can change settings, request a dry run or run cleanup. Review the preview before enabling automatic cleanup.

Terrace measures the root filesystem and sums regular file lengths in the data directory at startup and hourly. Sparse files, hard links and compression can make those sums differ from allocated disk blocks. An external worktree directory is measured separately and excluded from the data directory total. With Web Push configured, subscribed devices receive a warning below the free space threshold (default 10%). The warning resets when space recovers or Terrace restarts.

## Cleanup policy

Automatic cleanup is off by default. When enabled it runs at startup and hourly. **Clean now** also runs archive expiry, even if automatic cleanup is off. **Dry run** refreshes the cached preview without removing files, writing archives or updating threads. The latest manual preview lives in memory. The last real run survives a restart.

Only clean, managed worker checkouts in done or resolved threads idle for at least three days by default qualify. Active turns, queued messages, outstanding requests, unfinished Git operations and locked checkouts block removal. Git must show the tip in the base or a local remote-tracking ref. Terrace does not fetch. Tracking refs can be stale, so it retains the local branch for a pushed tip outside the base.

## Recovering ignored outputs

Each real run records decisions in `archive/manifest.jsonl` under the data directory. A prepared entry precedes removal. The final entry records the outcome. The byte count is the measured checkout size before cleanup. A record error means the checkout was removed but the database update failed.

Terrace archives ignored outputs under `archive/<project>/<thread>.tar.zst`. List contents with `tar --zstd -tf FILE` and extract into an empty directory with `tar --zstd -xf FILE -C DIRECTORY`. Treat outputs as private. Common credential filenames and nested repositories block cleanup. Filename checks cannot identify every secret. Virtual environments, dependency directories and common caches are discarded without archiving.

Limits are 512 MiB per file, 2 GiB total uncompressed content and 100,000 files per checkout. Exceeding a limit, failing to archive or finding an existing archive keeps the checkout. If removal fails after archiving, verify the existing archive and move it aside before retrying. Archives expire after 30 days by default. Copy any outputs you need longer elsewhere.
