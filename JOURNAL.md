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

## 2026-12-13 — Remote worker commits under restricted CLI permissions

The runner now offers `project_hub.submit_worktree` to its active worker. For example, `{"paths":["trial.txt"],"message":"Add trial file"}` commits that file on the assigned worker branch. The runner supplies a synthetic Git identity for this operation. It commits literal file bytes without hooks or clean filters, rejects existing staged edits, and checks the assignment before advancing the branch. Path exclusions and checks for common credential formats cannot recognize every secret. Review the files before submitting.

A CLI without this tool can use ordinary Git only if it already has an author identity and permission to update the Git directory outside the checkout. A file edit can succeed while a commit fails. If work remains unsynced, inspect the reported runner checkout, save the local commits, edits and untracked files, then reconcile with the master worker branch. Switching hosts leaves those files on the runner.

Linux loopback checks used three synthetic CLI turns. The restricted Codex fixture failed to stage and commit directly, then obtained a commit SHA from the stdio bridge. The Claude fixture used ordinary Git. Each delivered one commit containing only its 2 MiB random file to the worker checkout and left the base branch unchanged. A third fixture left an edit uncommitted and received recovery instructions. The master retained the unsynced state. A push-scoped HTTP buffer avoids Git's standalone flush probe while retaining the server's receive limits and single-ref check.

## 2026-12-13 — Remote CLI configuration isolation

The runner stamps its own data directory and checkout root on the request sent to the supervisor. Remote launches filter inherited environment variables and reject extra writable directories, custom bridges and unrestricted requests. Local and scheduled launches keep their existing configuration.

Claude Code uses restricted mode, explicit file tools and only the Terrace MCP bridge. The default local login remains available. The runner does not enable shell tools. Older clients need an update and can sign in locally with `claude auth login`. See the [CLI reference](https://code.claude.com/docs/en/cli-reference) and [hook settings](https://code.claude.com/docs/en/hooks).

Codex uses a private login-only directory because project distrust leaves user hooks and rules active. Run `terrace runner login codex` in a terminal on the runner, then check `terrace runner status codex`. For a custom directory, pass the same `--data-dir` to both commands and the daemon. The runner checks login through the CLI, marks every project layer untrusted and disables hooks, apps and login shells. The sandbox stays workspace-write. See [Codex config precedence](https://developers.openai.com/codex/config-basic/), [config reference](https://developers.openai.com/codex/config-reference/) and [sign-in](https://developers.openai.com/codex/auth/).

Linux checks used disposable settings and synthetic CLIs through the drivers and the runner process. On a Mac, use a disposable repository and harmless marker hooks, MCP entries and permission settings. Check first and resumed turns for the expected file edit, a working project_hub, no extra servers or marker output and no broader access. Confirm a signed-out runner home stops Codex before a turn. Verify Git delivery separately. Machine and organization policy still apply. This is configuration isolation within one OS account.

## 2026-12-13 — Restricted delivery integration

A driver can emit an error and exit normally after a local commit. The runner now requires a successful completion event and a clean checkout before pushing. Failed turns retain the runner checkout and report where to recover work. Delivery instructions precede the project context so a long resumed turn keeps them.

The process regression covers six synthetic turns. Claude and Codex each submit one named 2 MiB random file over the worker bridge with an unwritable index. An unrelated file stays outside each commit. A separate fixture covers an ordinary Git commit. An uncommitted edit, an unrelated file left behind and a driver failure after a clean commit each keep the master worker branch at its original head. Lease tests expire the assignment while reading both MCP and submit authorization requests.

## 2026-12-13 — Runner-local Codex sign-in

The foreground login command shares the supervisor's CLI lookup, working directory, filtered environment and profile checks. Only the interactive CLI uses the controlling terminal. A runner with a working login skips the exchange. The [Codex CLI status implementation](https://github.com/openai/codex/blob/main/codex-rs/cli/src/login.rs) uses exit 1 for both missing login and errors. Terrace requires the explicit signed-out message before starting login and suppresses status output. Status returns 0 for ready, 1 for signed out, 2 for configuration errors and 3 for a missing CLI.

The CLI owns credential storage. Terrace sets aside a newly generated regular `config.toml` in a private `login-config-*` subdirectory and checks the profile again. Pre-existing settings, hooks and rules block the command. For the default Mac installation, opening `contrib/runner-login-codex.command` runs the same command in Terminal. It starts from the home folder and uses `~/.local/bin/terrace` (the `install.sh` default) or `~/bin/terrace`, and stops with a clear message when neither or two different copies exist.

On Linux, focused CLI and driver tests passed with synthetic providers. A pseudo-terminal exercised success, cancellation, failure and output redirection. Launching the Finder script twice against a Linux build and a fake Codex CLI produced one interactive exchange. Runner process, personal Codex and scheduled briefing checks, Go vet and the Darwin arm64 cross-build passed. Native macOS login and the full CI suite remain unverified.

## 2026-12-13 — Connect a runner from an existing account

Joined the setup guide and the runner's separate Codex authorization. The dialog shows the master address and build, explains account access, and separates preparation, pairing and assignment. The operator opens the code form after starting the terminal prompt. While the ticket is active, other copy buttons are unavailable. Once online, the machine appears in the placement list without changing the operator's selection.

Linux checks used synthetic CLIs, a loopback master and an in-memory browser clipboard. Three Chrome scenarios passed with screenshots and again without them. Desktop and phone coverage included the hidden terminal prompt, probe, assignment and revocation. The desktop test shortened the first browser countdown to exercise reissue. A local release fixture exercised the pinned installer, and a foreground CLI fixture covered repeat login. Targeted Go tests, vet, installer tests and translation checks passed. Real provider authorization, native macOS, a remote tailnet and full CI remain unverified.

## 2026-12-13 | Guided setup through worker delivery

Combined the setup dialog, isolated Codex login, Finder launcher and text conversion with restricted submission. The daemon resolves the data directory before starting its supervisor. Pairing and connection checks warn when build information is missing or differs. Operator help now covers explicit file submission and how to retire a login service. The earlier literal-byte description predates support for Git text and EOL rules.

Linux loopback checks used synthetic credentials and disposable repositories. Targeted Go race tests passed for the CLI, drivers, remote service, MCP tool listing, server and database. Six process cases covered both restricted drivers, ordinary Git, uncommitted edits, an unrelated file and failure after a local commit. The successful cases also exited cleanly on interrupt. Separate tests rejected a stopped submission, expired leases, redirected Git metadata and external filters. Text and EOL cases checked both committed blobs and unchanged working files.

Three Chrome scenarios passed. The desktop test ran the displayed Codex login and status chain in a pseudo-terminal and checked the private home. Desktop and mobile tests exercised hidden pairing input, the connection probe, online assignment and revocation. A rejected daemon exited with status 1 and a recovery message. A subsequent probe also failed. The listener-off dialog was checked separately.

The guided local build and a pinned release install with a loopback archive passed. Running the Finder script twice with that Linux binary and a fake Codex CLI prompted one login. Installer, catalog and module checks, targeted Go vet and a Darwin arm64 cross-build passed. Native macOS, provider authorization, a remote network and the full CI suite remain unverified.

## 2026-12-13 — Protect unsynced work when switching machines

The placement transaction now checks the displayed source and sync state before removing an assignment. A stale request leaves the assignment and CLI session intact. The dialog explains recovery on the original machine and requires acknowledgement only for an unsynced move. A revoked machine remains identifiable for recovery. Moving back to this server still works with the listener off.

Targeted Linux Go tests and vet passed. The focused browser and frontend run passed (five synthetic Chrome cases and two catalog/module checks). The English desktop and Chinese phone cases held a real assignment request until the database marked the worker unsynced, then verified the conflict and explicit recovery. Inspected both layouts. Hardware and full CI checks remain outside this run.

## 2026-12-13 | Switching and handback across runner processes

Merged guarded placement with the setup and submission paths, then integrated the latest Settings and reconnect changes. The lease test now specifies the source and acknowledges the unsynced move. The setup guide explains recovery before switching. Added a browser check that follows the Claude Code sign-in instructions to the point of displaying the command, pairs two independent loopback daemons and moves one worker between them and back to the server.

Targeted Linux Go tests, race checks and vet passed. Six synthetic process cases exercised both restricted drivers, ordinary Git and recovery from uncommitted edits, an unrelated file and failure after a local commit. The existing five runner Chrome cases and the new switching case passed in separate runs. Eight focused Chrome regressions for pinned projects, Settings and reconnect passed. Thirteen installer and frontend checks passed. Local tests used synthetic accounts and CLI fixtures. Native macOS, live authorization, remote networking and the full CI suite remain outside these local checks.
