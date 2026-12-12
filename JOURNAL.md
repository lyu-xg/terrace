# Engineering journal

## 2026-12-12 — Remote worktree runner spike

Added opt-in per-worker placement, a private mutual TLS listener and a pull daemon. The master uses a local spool and lease to reuse existing transcript, plan and review handling. Git pushes enter a per-request quarantine before a fast-forward of the worker checkout. The prototype interrupts lost leases and keeps uncommitted changes on the runner.

In Linux loopback tests, separate runner processes using synthetic Claude and Codex CLIs each delivered a streamed reply and committed a file to a worker branch (one turn per CLI per invocation). Targeted Go tests, including detached server restart, passed after increasing the timeout. The remote tests also passed with the race detector. Go vet and a Darwin arm64 cross-build passed. These checks do not measure CPU savings. Native macOS, real provider logins, tailnet transport and browser interactions remain unverified.

The draft uses migration 41. Resolve the temporary gap after 39 before merging. See [the setup and recovery guide](docs/remote-runner.md).

The first CI run passed the command package on native macOS and Linux. Two database upgrade fixtures removed the migration ledger entry without removing the runner tables. Added the runner rollback step to the fixture chain and tested migration replay, expired codes and revoked credentials. The targeted upgrade tests and vet passed locally.

Integrated the new quota fallback migration from main at version 39. Remote turns bypass master-side quota routing because the CLI accounts are separate.

The next CI run passed native macOS and Linux Go tests. Both frontend catalog failures pointed to a partial translation key in the runner dialog. Replaced dynamic concatenation with literal keys and reran both frontend checks, the runner tests, vet and the Darwin arm64 build successfully.
