# Upgrading Terrace with active turns

Set `TERRACE_DETACHED_TURNS=1` to run new agent turns under detached supervisors. The supervisor stays up during a web service restart and saves its output under `TERRACE_DATA_DIR/turns`. The new server reattaches using the same data directory and service account. Agents continue executing during the restart. The web UI and Project Hub are briefly unavailable, and a Project Hub call made during that gap may fail.

On systemd, use `KillMode=process` from the [unit template](../examples/terrace.service.example) and run `systemctl daemon-reload` after updating the installed unit. Keep the existing data directory and any working directory that relative workspace paths depend on. Starting with the first release that uses detached supervisors, the following procedure preserves active turns:

1. Stage the executable alongside the installed one on the same filesystem. Set the intended owner, mode, and any required security labels before switching.
2. Run the staged binary's `version` command and verify its revision or SHA-256 against the release you intend to install **immediately before the swap**. If using a scheduled cutover, perform this check in the cutover job at swap time. This lets you update the candidate before the job runs and still verify the exact artifact being installed.
3. Keep a copy of the previous executable and atomically rename the verified file over the installed path. Check the installed version, restart the service, and check `/healthz`. A restart can use the same HTTP socket and data directory.
4. Check an active thread for resumed output or a completed reply after the restart.

For the first upgrade from an older service, let its in-process turns finish before restarting. Drain detached turns before rolling back to a build without the detached guardian command. A running supervisor may start another CLI attempt using the installed binary. Keep the same data directory and Project Hub socket path across restarts.

Set `TERRACE_DETACHED_TURNS=0` to launch new turns in the service process and cancel those turns on graceful service shutdown. The server still reattaches supervisors already running. Detached supervisors stop their agent process group after 24 hours without a server heartbeat. Set `TERRACE_DETACHED_MAX_OFFLINE` to a Go duration such as `2h` to change that limit for new supervisors. Finished, ingested spool files become eligible for cleanup after one hour.

For permanent service shutdown, use Stop on each running turn before stopping the service. The systemd process-only policy leaves detached supervisors active during both restart and stop.

If an external signal force-kills the supervisor, its process-group guardian sends TERM and then KILL to its own group. Terrace waits for the guardian lease to release before recording the error and pausing automatic queue replay.

## Back up the database before a cutover

Run the staged binary as the Terrace service account against the service's data directory. The command can run while Terrace is serving requests. It creates a standalone SQLite snapshot, runs `PRAGMA integrity_check`, and reports the destination, size, and schema version.

```sh
terrace backup-db --data-dir /var/lib/terrace
```

Substitute your service's configured data directory if it differs from the example. The default destination is `backups/projects-<UTC timestamp>.db` inside the data directory. Use `--out` for a named snapshot and `--json` for a machine-readable result.

Keep at least the five newest verified SQLite snapshots and the pre-cutover snapshots for deployments still within their rollback window. After each successful cutover, verify the retained snapshots before pruning older superseded backups. Keep each legacy backup and its matching `-wal` or `-shm` files together until you retire that backup. Preserve the operational logs and scripts.

## Coordinator messaging

Migration 34 adds persisted routing causes and cumulative budgets. Replace `message_project_coordinator({project_id, message})` with `message_coordinator({to: project_id, message})`. Existing open questions can finish. A continuation with an unprovable pre-upgrade cause receives `routing_frozen` if it tries to send another peer message. A new direct request starts its own budget. A correction steered into the active local turn, explicitly or by the project’s running-mode setting, retains that turn’s cause. Queued independent requests retain their own roots. Standalone `terrace exec` stores notifications for the serving process and can exit immediately. Use `--server` for immediate delivery while the caller exits.

## Coordinator directory

Migration 33 assigns a unique handle to every existing Coordinator, including resolved threads and channel topics. Web threads start with their title. Bound threads use their conversation title when one is available. Thread IDs and existing links continue to identify the same threads. Restore the pre-upgrade backup to run an older binary.

The directory displays the handle for a channel topic whose thread title came from a message. The original title stays visible inside the thread. For older topic threads, the migration uses the same conservative default. Editing the thread title gives it an explicit directory title.

## Upgrading chat channels

Back up the database before applying schema 44. This additive migration adds `threads.outbound_seen_seq` with an initial value of zero, creates `channel_outbound_keys` and indexes, then imports platform IDs from sent outbox rows with surviving messages. It skips malformed JSON, empty items and missing messages. Existing messages retain their roles and content. The upgrade does not resend deliveries or reconstruct old silent badges.

Schema 45 adds `channel_autobind_policies.running_mode`. Existing policies default to `queue`. Existing bindings keep their running mode.

Upgrade the core before enabling [outbound capture](channel-bindings.md#send-or-record-an-outbound-message). Existing adapters can continue to acknowledge deliveries. To mirror a separate bot, have its adapter submit a record with stable platform IDs after delivery. Before rolling back, stop outbound producers and drain pending deliveries. Restore the pre-upgrade snapshot for an older binary and reconcile any messages sent since the snapshot before retrying.

Before upgrading, take a database snapshot as described above. Terrace applies migration 28 for channel bindings, 29 for conversation discovery, 30 for conversation titles on bindings, 31 to track which undelivered reply notices an adapter has claimed, and 32 for binding last-seen times. Existing bindings keep their IDs and show a name after the adapter supplies one in a bound event. To return to an older server, restore the pre-upgrade snapshot.

Upgrade both the core and the Feishu adapter to enable discovery. An older adapter skips unbound chats, and an older core has no discovery endpoint. Bound traffic uses the existing wire protocol. The Feishu adapter has its own executable and module. Check that the target Terrace build supports `serve --channel-uds` and `--channel-adapter` before enabling it. Existing installations can leave channels disabled.

Stop the adapter before copying its spool directory or replacing its executable. Restart it with the same spool directory, app identity, dedicated channel socket and token. Pending inbound batches and confirmed outbound segments survive in the spool. Restoring an older spool can replay messages, especially after the platform's deduplication window. [Feishu adapter guide](../contrib/channel-feishu/README.md).
