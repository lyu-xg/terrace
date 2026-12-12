# Engineering journal

## 2026-12-12 — Remote worktree runner spike

Added opt-in per-worker placement, a private mutual TLS listener and a pull daemon. The master uses a local spool and lease to reuse existing transcript, plan and review handling. Git pushes enter a per-request quarantine before a fast-forward of the worker checkout. The prototype interrupts lost leases and keeps uncommitted changes on the runner.

In Linux loopback tests, separate runner processes using synthetic Claude and Codex CLIs each delivered a streamed reply and committed a file to a worker branch (one turn per CLI per invocation). Targeted Go tests, including detached server restart, passed after increasing the timeout. The remote tests also passed with the race detector. Go vet and a Darwin arm64 cross-build passed. These checks do not measure CPU savings. Native macOS, real provider logins, tailnet transport and browser interactions remain unverified.

For current migration and trial instructions see [the setup and recovery guide](docs/remote-runner.md).

The first CI run passed the command package on native macOS and Linux. Two database upgrade fixtures removed the migration ledger entry without removing the runner tables. Added the runner rollback step to the fixture chain and tested migration replay, expired codes and revoked credentials. The targeted upgrade tests and vet passed locally.

Integrated the new quota fallback migration from main at version 39. Remote turns bypass master-side quota routing because the CLI accounts are separate.

The next CI run passed native macOS and Linux Go tests. Both frontend catalog failures pointed to a partial translation key in the runner dialog. Replaced dynamic concatenation with literal keys and reran both frontend checks, the runner tests, vet and the Darwin arm64 build successfully.

## 2026-12-13 — Remote runner integration

Merged the SVP and project settings changes. Runner migration 41 now follows SVP migration 40 under the normal sequence check. The upgrade fixture reopens a version 40 database and verifies preserved routing state, fallback settings and local placement. Earlier upgrade fixtures remove the runner tables before replaying migrations.

Restricted the peer address range, rejected coordinator capabilities on both ends and rechecked the lease after reading MCP and Git requests. A delayed request test expires the lease while reading the body. A duplicate claim test checks that a leased or expired turn cannot be offered again.

Targeted Go tests and vet passed on Linux. The runner race checks included a separate daemon and one synthetic turn per CLI with committed Git delivery. The detached restart test exceeded the initial five-minute limit and passed with a prebuilt server and a longer timeout. The focused Chrome rerun passed all seven tests, including synthetic SSO pairing, assignment, revocation, settings, SVP and mobile branch review. Inspected the dialog at desktop and phone widths. Frontend catalog and module checks and a Darwin arm64 cross-build passed. Native sign-in, tailnet access, launchd, sleep and wake remain hardware trial items.

## 2026-12-13 — Protect unsynced work when switching machines

The placement transaction now checks the displayed source and sync state before removing an assignment. A stale request leaves the assignment and CLI session intact. The dialog explains recovery on the original machine and requires acknowledgement only for an unsynced move. A revoked machine remains identifiable for recovery. Moving back to this server still works with the listener off.

Targeted Linux Go tests and vet passed. The focused browser and frontend run passed (five synthetic Chrome cases and two catalog/module checks). The English desktop and Chinese phone cases held a real assignment request until the database marked the worker unsynced, then verified the conflict and explicit recovery. Inspected both layouts. Hardware and full CI checks remain outside this run.
