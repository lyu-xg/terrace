# Run a worktree worker on another machine

An optional runner moves Claude Code or Codex and its child processes to a Mac or Linux machine. The master keeps SQLite, the transcript, the MCP hub, approvals, the review checkout and landing. Coordinators and shared workers stay on the master. The runner connects out to the master over your private network. It needs no inbound port, no SSH access and no account on the master.

Terrace guides you through these steps. Open a worktree worker, then **More thread actions → Workspace Diff → Runner**. The dialog is available to signed-in SSO operators. With the listener off it explains how to turn it on. With the listener on it shows where the worker runs, each paired machine and the steps to add one.

## Choose the account

The runner and its agent processes can read whatever their OS user can read, including the runner identity, CLI logins and other checkouts owned by that user. A compromised master can send arbitrary prompts. Normal CLI permissions apply even when the master allows unrestricted agents.

- **Your existing account** is the quickest path and needs no new account. Tools installed for it are available to the runner. Provider sign-in for the runner is still a separate step (below). Use it on a machine whose files you are willing to let the agent see.
- **A separate standard user** is optional and safer. On macOS add a **Standard** account in System Settings → Users & Groups, for example `terracerunner`, and sign into its desktop. Keep personal files, SSH keys, GitHub credentials, cloud credentials, shared folders and Full Disk Access away from it. Use one trust domain per account.

Run the remaining runner-side commands as the chosen account.

## Prepare the master

1. Use a working SSO approval proxy. For a first trial use a test instance with its own data directory and a small, non-sensitive Git repository. Schema 41 follows schema 40 (SVP). Back up the database before upgrading. To roll back, stop the instance and restore the matching database backup and executable together.
2. Choose a stable Tailscale IP on the master. Restrict the runner port to runner devices in the tailnet policy. Set `TERRACE_RUNNER_LISTEN=100.100.100.10:9443` in the server environment, substituting its actual address, and restart Terrace. Leave this variable unset to disable remote execution. Use a tailnet IP literal for both ends. Loopback is supported for single-machine tests only. IP range checks cannot establish tailnet membership. Keep the listener behind tailnet access controls. Do not publish it through a public proxy.
3. Create an idle worktree worker on a separate branch with Claude Code or Codex. Setup commands and copy paths configured for normal worker creation still run on the master. They are never copied by the runner protocol. The complete committed history reachable from the worker head is shared with the runner. Check it for sensitive material first.

## Prepare the runner machine

1. Install Tailscale, join the same tailnet and check the path with `tailscale ping 100.100.100.10`. The runner only makes outbound connections. It also needs access to its model provider.
2. Install Git with a TLS backend that accepts PEM client certificates, and configure a Git author name and email for commits.
3. Install **one** agent CLI, the one your worker uses. The other CLI is not needed. The runner reports which CLIs it finds, and the Runner dialog warns when the worker's CLI is missing. If a CLI lives in a shell-managed directory such as a Node version manager, make sure that directory is on the PATH of the process that starts the runner.
4. Install the same Terrace build as the master at `$HOME/.local/bin/terrace`. The Runner dialog shows the exact command for the master's build.
   - A **published release** installs with the release installer. It verifies the checksum and needs no Go or admin rights:

     ```sh
     curl -fsSL https://raw.githubusercontent.com/lyu-xg/terrace/main/install.sh | TERRACE_VERSION=vX.Y.Z TERRACE_INSTALL_DIR="$HOME/.local/bin" sh
     ```

   - A **preview build** has no release artifact. Build the same revision with Git and the Go version in `go.mod`:

     ```sh
     git clone https://github.com/lyu-xg/terrace.git terrace && cd terrace
     git checkout <revision shown in the dialog>
     mkdir -p "$HOME/.local/bin"
     go build -o "$HOME/.local/bin/terrace" ./cmd/terrace
     ```

   Check it with `"$HOME/.local/bin/terrace" version` and `"$HOME/.local/bin/terrace" runner --help`.

## Authorize the agent CLI on the runner

Pairing connects the runner to the master. It does not sign in to a model provider. Authorize the provider on the runner machine itself, once, after installing Terrace there.

- **Codex.** The runner keeps its own Codex authorization. A Codex sign-in elsewhere on the machine is not used automatically. Sign in and confirm:

  ```sh
  "$HOME/.local/bin/terrace" runner login codex
  "$HOME/.local/bin/terrace" runner status codex
  ```

- **Claude Code.** Run `claude` once in a terminal as the runner's account to sign in, complete any first-run prompts and quit.

## Pair and verify

1. In the Runner dialog open **Add a machine**, name the machine and click **Create code**. The code contains the master address, pinned TLS certificate and a single-use secret valid for ten minutes. It is shown masked, stays only in the open dialog and is dropped when the dialog closes. Only use a code obtained directly from your trusted Terrace instance.
2. On the runner machine run

   ```sh
   "$HOME/.local/bin/terrace" runner --pair
   ```

   and paste the code at the prompt. The input is hidden and stays out of shell history. Scripts can pipe the code on stdin instead, for example `pbpaste | "$HOME/.local/bin/terrace" runner --pair && pbcopy </dev/null` on macOS. The dialog reports when the machine has paired.
3. Start the runner and leave it running:

   ```sh
   "$HOME/.local/bin/terrace" runner
   ```

   It logs when it connects. The machine appears as **Online** within a few seconds. Use the same `--data-dir` for every command if overriding `~/.terrace-runner`.
4. Select the machine under **Where this worker runs** and click **Assign**. Switching hosts clears the CLI session ID and preserves the transcript. Ask the worker to add and commit `trial.txt` with a single line of sample text. Confirm the file appears in the worker diff on the master and the base branch is unchanged. Review, checks and land still run there.
5. In a separate disposable turn, put the runner to sleep for longer than 45 seconds. Check that the turn is interrupted on the master, wake the machine and verify that the turn does not restart. Inspect the runner checkout before any retry.
6. Press Control-C before installing a login service. Use the same data directory there.

The dialog distinguishes three states. **Paired** means the identity exists. **Online** means the runner has contacted the master in the last 45 seconds. **Assigned** means this worker's turns go to that machine. An assigned worker never falls back to the master. To return to local execution, select **This server** while idle. If the listener has been turned off, the dialog still offers **Run on this server** for an assigned worker.

## Troubleshooting

- **Cannot reach the server.** Run `"$HOME/.local/bin/terrace" runner --check`. It makes one authenticated request without taking work and explains a failure: network path, refused identity or changed server certificate.
- **Code expired or already used.** Codes last ten minutes and work once. Create a new one.
- **Offline.** Start the runner. A sleeping or logged-out machine is offline. The daemon reconnects by itself after sleep or a network change. Interrupted turns are not replayed.
- **Codex not signed in on the runner.** Run `"$HOME/.local/bin/terrace" runner status codex`, then `"$HOME/.local/bin/terrace" runner login codex` if needed. This authorization is separate from pairing and from any other Codex sign-in on the machine.
- **Different build.** The dialog flags a runner whose build differs from the master. Install the master's build and restart the runner.
- **Lost or replaced machine.** Click **Revoke**. The identity stops working at once, its running turns stop, and a running daemon exits with a message. Workers assigned to it stay blocked until you choose another host. Recover any local work, then pair a replacement with a new code in a new `--data-dir`.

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

Stop it with `launchctl bootout "gui/$(id -u)/org.terrace.runner"`. Use **Runner → Revoke** in Terrace to invalidate that identity across all its workers. Recover any local work before pairing a replacement in a new private directory.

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

Run `loginctl enable-linger "$USER"` if the runner should keep running after you log out.

## Protocol and recovery

- TLS 1.3 authenticates the master against the SSO ticket and proves possession of the client key. The master stores the client certificate fingerprint and a hash of each unused code. Each endpoint rechecks enrollment. Keys are generated locally in mode 0600. The runner directory is 0700. Rotate the identities and pair again if the master address changes or before certificate expiry.
- Master-side quota fallback is skipped because the runner has separate accounts. The daemon polls for work and runs one turn at a time. It renews the lease every five seconds. Unclaimed turns and turns without a heartbeat expire after 45 seconds. Each submitted turn already has a transcript entry. A sleep, lost connection, expired lease, stopped daemon or master restart can interrupt it. Check for a surviving process on the Mac before retrying. There is no automatic replay or failover. Stop travels on a heartbeat. Steer uses the existing interrupt-and-requeue path.
- The runner reuses a private bare repository and a worktree per worker. It checks the pinned SHA before invoking the local detached supervisor. A turn-scoped Unix socket relays MCP calls. CLI credential stores, master copy paths and extra directories stay on their original machines. Prompts, outputs, tool results and committed files cross the connection. An agent can disclose anything it reads through these channels.
- Git push is restricted to one new `refs/terrace/runners/<runner>/<thread>/<turn>` ref. The master validates a single create, receives into an isolated bare repository with hooks disabled, verifies ancestry and fast-forwards only the clean, unchanged shadow worker branch. The master never gives the runner an upstream push credential. The runner transfers full history in both directions, limited to 128 MiB per transfer. Use SHA-1 repositories without LFS or submodule dependencies.
- Only committed work syncs. If sync failed, inspect `~/.terrace-runner/worktrees/<thread-id>` on the Mac with `git status` and `git log`. Save changes to a separate patch or branch first. Reconcile any divergence with the master before retrying. Unsynced status blocks land. Switching hosts does not recover remote files. Attachments, live remote previews, native steer, periodic snapshots, reconnect replay and automatic runner cache cleanup are unsupported.
