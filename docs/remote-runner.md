# Run a worktree worker on a Mac

This opt-in spike moves Claude Code or Codex and its child processes to a Mac or Linux machine. The master keeps SQLite, the transcript, the MCP hub, approvals, the review checkout and landing. Select an existing worktree worker in the Changes view. Coordinators and shared workers stay on the master.

**Use a dedicated macOS standard user.** The runner and its agent processes can read whatever their OS user can read, including the runner identity, CLI logins and other checkouts owned by that user. A compromised master can send arbitrary prompts. Keep personal files, SSH keys, GitHub credentials, cloud credentials, shared folders and Full Disk Access away from this account. Use one trust domain per account. Normal CLI permissions apply even when the master allows unrestricted agents.

## Prepare the master

1. Use the same Terrace revision on both hosts. Use a test instance with its own data directory, a working SSO approval proxy and a small, non-sensitive Git repository. The draft migration uses version 41 with a gap for the pending version 40. Keep it away from production databases.
2. Choose a stable Tailscale IP on the master. Restrict the runner port to the Mac in the tailnet policy. Set `TERRACE_RUNNER_LISTEN=100.100.100.10:9443` in the test server environment, substituting its actual address. Start Terrace normally. Leave this variable unset to disable remote execution. The listener only accepts a tailnet-range or loopback IP literal and has no web API. Do not publish it through a public proxy. Local detached turns can remain disabled.
3. Create an idle worktree worker on a separate branch with Claude or Codex. Use a clean checkout. Setup commands and copy paths configured for normal worker creation still run on the master. They are never copied by the runner protocol. The complete committed history reachable from the worker head is shared with the runner. Check it for sensitive material first.

## Prepare the Mac

1. In System Settings → Users & Groups, add a **Standard** account, for example `terracerunner`. Sign into its desktop. The following commands run as this account.
2. Install Tailscale, join the same tailnet and confirm connectivity with `tailscale ping 100.100.100.10`. The Mac only makes outbound connections. It also needs access to each model provider.
3. Install Git with a TLS backend that accepts PEM client certificates, Claude Code and Codex. Configure a Git author name and email for commits. Run `claude` and `codex` interactively to sign in under this account. Complete any initial prompts and quit. Use `command -v git claude codex` to find their directories. On Apple Silicon a Homebrew Git installation commonly uses `/opt/homebrew/bin`.
4. Put the matching executable in `$HOME/bin/terrace`. To build from a trusted checkout using the Go version in `go.mod`, run

   ```sh
   mkdir -p "$HOME/bin"
   go build -o "$HOME/bin/terrace" ./cmd/terrace
   "$HOME/bin/terrace" version
   ```

## Pair and verify

1. In the SSO browser, open the worker's Changes view → **Runner** → **Pair**. Give the Mac a name. Copy the code from the dialog. It contains the master address, pinned TLS certificate and a single-use secret valid for ten minutes. Only use a code obtained directly from your trusted Terrace instance.
2. On the Mac, run

   ```sh
   pbpaste | "$HOME/bin/terrace" runner --pair && pbcopy </dev/null
   "$HOME/bin/terrace" runner
   ```

   The first command consumes the clipboard and clears it on success. Avoid putting the code in shell history. On Linux supply the code over stdin to the same command. Use the same `--data-dir` for pairing and serving if overriding `~/.terrace-runner`.
3. Reopen **Runner**, select the online Mac, and click **Apply**. Switching hosts clears the CLI session ID and preserves the transcript. Send a short request to add and commit a harmless file. Watch the reply stream, then inspect the diff on the master. Review, checks and land still run there. To return to local execution, select **Local** while idle. Do this before disabling the listener. Assigned workers will refuse a local fallback.
4. After the trial turn finishes, press Control-C on the Mac before installing the login agent.

## Start at login with launchd

Adjust the PATH below to include the directories found earlier. The login agent runs while this user is logged in. It cannot keep a closed laptop awake.

```sh
mkdir -p "$HOME/Library/LaunchAgents"
plist="$HOME/Library/LaunchAgents/org.terrace.runner.plist"
cat >"$plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>org.terrace.runner</string>
  <key>ProgramArguments</key><array>
    <string>$HOME/bin/terrace</string><string>runner</string>
  </array>
  <key>EnvironmentVariables</key><dict>
    <key>PATH</key><string>$HOME/bin:$HOME/.local/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>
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

## Protocol and recovery

- TLS 1.3 authenticates the master against the SSO ticket and proves possession of the client key. The master stores the client certificate fingerprint and a hash of each unused code. Each endpoint rechecks enrollment. Keys are generated locally in mode 0600. The runner directory is 0700. Rotate the identities and pair again if the master address changes or before certificate expiry.
- Master-side quota fallback is skipped because the runner has separate accounts. The daemon polls for work and runs one turn at a time. It renews the lease every five seconds. Unclaimed turns and turns without a heartbeat expire after 45 seconds. Each submitted turn already has a transcript entry. A sleep, lost connection, expired lease, stopped daemon or master restart can interrupt it. Check for a surviving process on the Mac before retrying. There is no automatic replay or failover. Stop travels on a heartbeat. Steer uses the existing interrupt-and-requeue path.
- The runner reuses a private bare repository and a worktree per worker. It checks the pinned SHA before invoking the local detached supervisor. A turn-scoped Unix socket relays MCP calls. CLI credential stores, master copy paths and extra directories stay on their original machines. Prompts, outputs, tool results and committed files cross the connection. An agent can disclose anything it reads through these channels.
- Git push is restricted to one new `refs/terrace/runners/<runner>/<thread>/<turn>` ref. The master validates a single create, receives into an isolated bare repository with hooks disabled, verifies ancestry and fast-forwards only the clean, unchanged shadow worker branch. The master never gives the runner an upstream push credential. This prototype transfers full history in both directions, limited to 128 MiB per transfer. Use SHA-1 repositories without LFS or submodule dependencies.
- Only committed work syncs. If sync failed, inspect `~/.terrace-runner/worktrees/<thread-id>` on the Mac with `git status` and `git log`. Save changes to a separate patch or branch first. Reconcile any divergence with the master before retrying. Unsynced status blocks land. Switching hosts does not recover remote files. Attachments, live remote previews, native steer, periodic snapshots, reconnect replay and automatic runner cache cleanup are outside this spike.
