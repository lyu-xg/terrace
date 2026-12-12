# Run a worktree worker on another machine

An optional runner moves Claude Code or Codex and its child processes to a Mac or Linux machine. The master keeps SQLite, the transcript, the MCP hub, approvals, the review checkout and landing. Coordinators and shared workers stay on the master. The runner connects out to the master over your private network. It needs no inbound port, no SSH access and no account on the master.

Terrace guides you through these steps. Open a worktree worker, then **More thread actions → Workspace Diff → Runner**. The dialog is available to signed-in SSO operators. With the listener off it explains how to turn it on. With the listener on it shows where the worker runs, each paired machine and the steps to add one.

## Prepare the master

1. Use a working SSO approval proxy. For a first trial use a test instance with its own data directory and a small, non-sensitive Git repository. Schema 41 follows schema 40 (SVP). Back up the database before upgrading. To roll back, stop the instance and restore the matching database backup and executable together.
2. Choose a stable Tailscale IP on the master. Restrict the runner port to runner devices in the tailnet policy. Set `TERRACE_RUNNER_LISTEN=100.100.100.10:9443` in the server environment, substituting its actual address, and restart Terrace. Leave this variable unset to disable remote execution. Use a tailnet IP literal for both ends. Loopback is supported for single-machine tests only. IP range checks cannot establish tailnet membership. Keep the listener behind tailnet access controls. Do not publish it through a public proxy.
3. Create an idle worktree worker on a separate branch with Claude Code or Codex. Setup commands and copy paths configured for normal worker creation still run on the master. They are never copied by the runner protocol. The complete committed history reachable from the worker head is shared with the runner. Check it for sensitive material first.

## Connect a machine

Use the same OS account and terminal on the runner for all commands. Your existing account works without SSH or administrator access. Only pair with a master you trust. Its agents can read files available to that account. For more isolation, use a separate standard account without personal files, SSH keys or cloud credentials.

### 1. Prepare the machine

Open **Add a machine**. Check the master address and version. A loopback address works only on the master itself. For a remote connection, join the same Tailscale network and install Git. Use the network check in the dialog to confirm reachability. Git needs a TLS backend that accepts PEM client certificates. Terrace supplies an author identity for explicit file submissions.

Copy the install command for the master's release from the dialog. Run it in a terminal on the runner. It installs Terrace in `$HOME/.local/bin`, verifies the checksum and prints the version. A published release requires no Go installation.

<details>
<summary>Preview or local build</summary>

Use the source revision shown in **Install Terrace** and the Go version in `go.mod`. If the revision is private or missing, use the same checkout that built the master. From that checkout run

```sh
mkdir -p "$HOME/.local/bin" && go build -o "$HOME/.local/bin/terrace" ./cmd/terrace && "$HOME/.local/bin/terrace" version
```

</details>

Install the CLI this worker uses. Put it on the PATH of the process that starts the runner. Pairing with Terrace does not sign you in to a model provider.

- **Codex** uses a private runner profile even when you already use Codex in your regular account. Run this in a foreground terminal. A working runner login skips the interactive exchange.

  ```sh
  "$HOME/.local/bin/terrace" runner login codex && "$HOME/.local/bin/terrace" runner status codex
  ```

  On a Mac with a source checkout, you can also open [runner-login-codex.command](../contrib/runner-login-codex.command) in Finder. It runs the login step in Terminal for the default profile. It looks for an executable you own in `~/.local/bin` or `~/bin` and stops if it finds two different copies. Use the terminal commands for a custom install or data directory.

  The runner sets both `HOME` and `CODEX_HOME` to its private `codex` directory. Keep personal settings, hooks and rules out of it. Login preserves a newly generated `config.toml` under `login-config-*`. Status hides provider output and exits with 0 when ready, 1 when signed out, 2 for a configuration error or 3 for a missing CLI.

- **Claude Code** uses the chosen OS account. Run `claude` once in a terminal, sign in if requested and quit.

If you override `~/.terrace-runner`, use the same private directory (mode 0700) for every operation, including login, status, pairing, checks and startup. For example, `"$HOME/.local/bin/terrace" runner --data-dir "$HOME/runner-data" status codex` checks that directory's Codex login.

### 2. Pair and start

Copy and run the command **before** creating a code. Leave the terminal waiting at the hidden input prompt.

```sh
"$HOME/.local/bin/terrace" runner --pair
```

In Terrace, expand **I see the pairing prompt**, name the machine and click **Create code**. Copy the masked code and paste it directly at the waiting prompt, then press Enter. Copying another command would replace the code on the clipboard. Never put it on a command line, in a URL or in a file or chat. Clear the clipboard after use. The code includes the master address, pinned TLS certificate and a single-use secret. It expires after ten minutes.

When **Paired** appears, run the following command and leave it running.

```sh
"$HOME/.local/bin/terrace" runner
```

### 3. Verify and assign

Wait for **Online** and check that the machine lists your CLI. Select it under **Where this worker runs**, then click **Assign**. Check the **Now** label. Switching machines starts a fresh CLI session and preserves the transcript. Review, checks and landing stay on the master.

**Paired** means the machine has an identity. **Online** means it contacted the master in the last 45 seconds. Only **Assign** changes where the worker runs. An assigned worker never falls back automatically. To return to local execution, select **This server** while idle and click **Assign**. With the listener off, use **Run on this server**.

If Terrace warns about unsynced changes, first save the work on the original machine. Inspect `git status` and `git log` in the worker checkout, normally `~/.terrace-runner/worktrees/<thread-id>`. Switching clears the warning and leaves those files and commits behind. Confirm that you understand this for the selected destination. If the assignment or sync state changes before the switch, review the refreshed status and choose again.

### Verify delivery

In a disposable repository, ask the worker to create `trial.txt` with a line of sample text and call `project_hub.submit_worktree` with these arguments.

```json
{"paths":["trial.txt"],"message":"Add trial file"}
```

Review the files first. Name each file relative to the checkout root, including deletions. Leave the index unstaged and exclude secrets and unrelated edits. The tool creates a local commit on the worker branch. A successful turn with a clean checkout and a valid lease can then deliver it. Check the worker diff on the master and confirm that the base branch is unchanged. Failed or cancelled turns can leave a local commit on the runner.

Ordinary Git commits require an existing author identity and permission to write Git metadata. Restricted agents may lack these permissions. Keep the restrictions in place. Stop the foreground runner with Control-C before installing a login service.

## Troubleshooting

- **Cannot reach the server.** Run `"$HOME/.local/bin/terrace" runner --check`. After pairing, it tests the connection without taking work or marking the runner online. It reports network, identity and certificate errors.
- **Code expired or already used.** If the prompt is still open, choose **Create a new code**. If the command exited, run it again before requesting another code.
- **Offline.** Start the runner. A sleeping or logged-out machine is offline. The daemon reconnects by itself after sleep or a network change. Interrupted turns are not replayed.
- **Codex not signed in on the runner.** Run `"$HOME/.local/bin/terrace" runner status codex`, then `"$HOME/.local/bin/terrace" runner login codex` if needed. This authorization is separate from pairing and from any other Codex sign-in on the machine.
- **Different or unverified build.** Install the master's build and restart the runner. If revision information is missing, check the release or source checkout on both machines. A successful connection check verifies reachability and identity. It does not verify CLI sign-in or build compatibility.
- **Lost or replaced machine.** Click **Revoke**. The master invalidates the identity and interrupts its turns. The foreground daemon exits with a diagnostic and status 1 when the master rejects it. Workers assigned to it stay blocked until you choose another host. A service manager may keep restarting the process. Follow the cleanup steps below when you have access.

## Start at login with launchd

Add the directories of Git and your agent CLI to the PATH below. `dirname "$(command -v codex)"` prints one. A login service does not read your shell profile, so a CLI that only exists in an interactive shell's PATH will be missing. The login agent runs while this user is logged in. It cannot keep a closed laptop awake.

```sh
mkdir -p "$HOME/Library/LaunchAgents"
plist="$HOME/Library/LaunchAgents/org.terrace.runner.plist"
cat >"$plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>org.terrace.runner</string>
  <key>ProgramArguments</key><array>
    <string>$HOME/.local/bin/terrace</string><string>runner</string>
  </array>
  <key>EnvironmentVariables</key><dict>
    <key>PATH</key><string>$HOME/.local/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>
  </dict>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ThrottleInterval</key><integer>15</integer>
</dict></plist>
EOF
plutil -lint "$plist" && launchctl bootstrap "gui/$(id -u)" "$plist"
launchctl print "gui/$(id -u)/org.terrace.runner"
```

Stop it with `launchctl bootout "gui/$(id -u)/org.terrace.runner"`. For permanent removal, move the plist out of `~/Library/LaunchAgents` so it will stay stopped at the next login.

## Start at login with systemd on Linux

```sh
mkdir -p "$HOME/.config/systemd/user"
cat >"$HOME/.config/systemd/user/terrace-runner.service" <<EOF
[Unit]
Description=Terrace runner
After=network-online.target

[Service]
ExecStart=$HOME/.local/bin/terrace runner
Environment=PATH=$HOME/.local/bin:/usr/local/bin:/usr/bin:/bin
Restart=on-failure
RestartSec=15

[Install]
WantedBy=default.target
EOF
systemctl --user daemon-reload && systemctl --user enable --now terrace-runner
journalctl --user -u terrace-runner -n 20
```

Keeping the service running after logout depends on your system’s user service policy.

## Retire or replace a runner

Stop the foreground daemon or unload the login service. On Linux use `systemctl --user disable --now terrace-runner`. Revoke the identity in Terrace and check that no detached agent is still running. Revocation leaves local checkouts and provider sign-ins on the device. Recover any local commits, edits and untracked files before retiring the private directory. For a replacement, use a fresh code and a new private directory. Repeat Codex login if applicable and use the same `--data-dir` for pairing, checks, startup and the service definition.

## Protocol and recovery

- TLS 1.3 authenticates the master against the SSO ticket and proves possession of the client key. The master stores the client certificate fingerprint and a hash of each unused code. Each endpoint rechecks enrollment. Keys are generated locally in mode 0600. The runner directory is 0700. Rotate the identities and pair again if the master address changes or before certificate expiry.
- Master-side quota fallback is skipped because the runner has separate accounts. The daemon polls for work and runs one turn at a time. It renews the lease every five seconds. Unclaimed turns and turns without a heartbeat expire after 45 seconds. Each submitted turn already has a transcript entry. A sleep, lost connection, expired lease, stopped daemon or master restart can interrupt it. Check for a surviving process on the Mac before retrying. There is no automatic replay or failover. Stop travels on a heartbeat. Steer uses the existing interrupt-and-requeue path.
- The runner reuses a private bare repository and a worktree per worker. It checks the pinned SHA before invoking the local detached supervisor. A turn-scoped Unix socket relays MCP calls. CLI credential stores, master copy paths and extra directories stay on their original machines. Prompts, outputs, tool results and committed files cross the connection. An agent can disclose anything it reads through these channels.
- Git push is restricted to one new `refs/terrace/runners/<runner>/<thread>/<turn>` ref. The master validates a single create, receives into an isolated bare repository with hooks disabled, verifies ancestry and fast-forwards only the clean, unchanged shadow worker branch. The master never gives the runner an upstream push credential. The runner transfers full history in both directions, limited to 128 MiB per transfer. Use SHA-1 repositories without LFS or submodule dependencies.
- Explicit submission applies Git's built-in `text` and `eol` rules to committed blobs and leaves working files intact. It rejects active `filter`, `ident` and `working-tree-encoding` attributes on submitted files. The runner also refuses a cache configured with external clean, smudge or process filters. Preserve the files and review the configuration before running Git commands that could invoke a filter. Arrange manual submission of affected files in a trusted checkout.
- Only committed work syncs. If sync failed, inspect `~/.terrace-runner/worktrees/<thread-id>` on the runner with `git status` and `git log` once the checkout is trusted. Save local commits, edits and untracked files separately. Reconcile any divergence with the master before retrying. Unsynced status blocks land. Switching hosts does not recover remote files. Attachments, live remote previews, native steer, periodic snapshots, reconnect replay and automatic runner cache cleanup are unsupported.
