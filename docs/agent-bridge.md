# Agent Bridges

A Bridge runs worker turns on a Mac or Linux device. Coordinators stay on the server. Each worker uses the selected device's driver, model and effort choices, even when the server lacks that CLI.

## Prepare the server

Enable a dedicated listener in the Terrace service environment. Use a private tailnet IP such as `TERRACE_BRIDGE_LISTEN=100.64.0.8:9443`, loopback for a tunnel, or `TERRACE_BRIDGE_SOCKET=/private/directory/bridge.sock` for a same-host client. The socket directory must be private. Apply this change at service startup. Keep the listener separate from the web proxy.

In a direct SSO session, open **Settings → Agent Bridges** from the sidebar or **Project Settings → Agent Bridges**. Select **Pair New Bridge**, supply a device name, choose **runner**, and set a concurrency limit. Leave unrestricted access off unless you trust the project and the device. Each operator can also issue a ticket with `terrace ops bridge pair` on the server.

## Install and pair

Use a dedicated unprivileged OS account on the runner. Workers can access files readable by that account, including other checkouts, keys and credentials. An isolated CLI home separates configuration and login state. It provides no filesystem sandbox. Install Git and the desired agent CLI on the device.

Install a GitHub release that includes `terrace bridge` on both hosts. The installer selects a platform archive and verifies its checksum.

```sh
curl -fsSL https://raw.githubusercontent.com/lyu-xg/terrace/main/install.sh | sh
export PATH="$HOME/.local/bin:/opt/homebrew/bin:$PATH"
terrace version
terrace bridge pair --server https://100.64.0.8:9443 --code '<one-time-ticket>'
terrace bridge login claude
terrace bridge login codex
terrace bridge status --isolated-cli-home
```

With `--isolated-cli-home`, the worker's `HOME` is `<data-dir>/cli-home`. After login, set the Git author there to avoid `Author identity unknown` on the first remote commit. Replace the example identity and adjust the path if you use a custom data directory.

```sh
HOME="$HOME/.terrace-bridge/cli-home" git config --global user.name "Example Developer" &&
HOME="$HOME/.terrace-bridge/cli-home" git config --global user.email "developer@example.com"
terrace bridge run --isolated-cli-home --max-turns 2
```

Copy the actual pairing command from Settings. Keep the one-time ticket out of chat, shell history and URLs. It expires after ten minutes and pins the server's Ed25519 key. TCP uses TLS 1.3. For a separate certificate pin use `--fingerprint` with the leaf SHA-256 hex digest, or trust a PEM file with `--ca-file`. Avoid skipping certificate checks. For a Unix socket use `--server unix:///private/directory/bridge.sock`.

The default data directory is `~/.terrace-bridge` (0700). Keep `bridge.json` (0600) private. Never copy a paired directory to a second device. Pass the same `--data-dir` to all commands. Login opens the selected CLI locally under `cli-home`. Sign in only to the CLIs you use. For agy run `terrace bridge login agy`. For Pi use `terrace bridge login pi --provider PROVIDER` or run `/login` in the interactive Pi session. Restart the runner after adding CLIs or changing login state to advertise the new capabilities.

## Start at login

On macOS save this LaunchAgent as `~/Library/LaunchAgents/org.terrace.bridge.plist`. Replace the example home directory and include each CLI's installation directory on PATH. LaunchAgents start in a logged-in user session.

```xml
<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
  <key>Label</key><string>org.terrace.bridge</string>
  <key>ProgramArguments</key><array>
    <string>/Users/runner/.local/bin/terrace</string>
    <string>bridge</string><string>run</string>
    <string>--isolated-cli-home</string>
  </array>
  <key>EnvironmentVariables</key><dict>
    <key>PATH</key><string>/Users/runner/.local/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin</string>
  </dict>
  <key>RunAtLoad</key><true/>
</dict></plist>
```

Stop the foreground runner first. Run `launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/org.terrace.bridge.plist`. On Linux use the same foreground command or save this user unit as `~/.config/systemd/user/terrace-bridge.service` and run `systemctl --user enable --now terrace-bridge`.

```ini
[Unit]
Description=Terrace Agent Bridge
[Service]
Environment=PATH=%h/.local/bin:/usr/local/bin:/usr/bin:/bin
ExecStart=%h/.local/bin/terrace bridge run --isolated-cli-home
[Install]
WantedBy=default.target
```

For an existing GPU pod, set the server listener to `127.0.0.1:9443`. From the server keep `ssh -NT -o ExitOnForwardFailure=yes -R 127.0.0.1:19443:127.0.0.1:9443 pod` open. Pair from the pod using the original ticket with `--server https://127.0.0.1:19443`. Revoke the device before discarding the pod.

## Run and recover

Select **Default Bridge** in Project Settings, or choose a device per **New Worker**. Choose **Shared** for a directory on the runner, or **Worktree** for Git synchronization. The Coordinator can discover devices with `list_worker_runtimes` and pass a Bridge ID, exact name or `local` to `spawn_worker_thread`. Both ends enforce concurrency limits. Unrestricted turns also require `--allow-unrestricted` on the device.

### Reuse Git objects on a runner

Git workers automatically share a private bare repository under `<data-dir>/mirrors/` for each repository ID (or project ID when the repository ID is absent). Each thread has its own checkout, index and branch refs under `<data-dir>/worktrees/<thread_id>`. Two workers can use the same branch name at once. Keep the mirrors in place while these checkouts exist. Git reads their objects through `objects/info/alternates`.

To reuse a clone already on the device, start the runner with a mapping:

```sh
terrace bridge run --repo app=/srv/git/app --repo docs=/srv/git/docs
```

The equivalent `<data-dir>/config.json` is:

```json
{
  "repos": {"app": "/srv/git/app", "docs": "/srv/git/docs"}
}
```

Each repeated `--repo key=path` overrides the matching file entry. Lookup order is repository ID, repository name, project ID, then project name. Prefer IDs to avoid collisions. Use clean absolute paths to existing Git repositories or linked worktrees. Keys are trimmed and must be unique within each source. The configuration file is limited to 1 MiB.

The runner seeds a mirror from committed objects, using hardlinks where possible. It leaves the mapped checkout, index, refs, filters and hooks alone. Only map repositories whose entire Git history you trust the workers to read, including local branches. Uncommitted edits stay in the mapped checkout. When the requested commit is available locally, checkout skips the Bridge Git download. Otherwise Git negotiates missing objects with the server. A missing mapping path fails startup. If a repository becomes unavailable later, the runner warns and continues with the cache and server. Writable workers still publish commits through the Bridge.

### Shared workspaces and driver selection

Use **Shared** for computer use, graphics, or local compute on a runner. This works with or without a Git repository. Ordinary shared workers use files already on the device. Terrace transfers attachments and checks their hashes, but never fetches or pushes the directory. A disconnected turn can still fail. Its local files remain on the device and need no Git reconciliation. Pinned read-only Git comparisons still require the named branch and clean checkout at the pinned commit. Older runners without `supports_local_workspace` can take Git worktrees and pinned Git comparisons only.

Create the directories on the runner before starting it. For example, use these flags or save the equivalent settings in the optional regular file `<data-dir>/config.json`. Symlinks and unknown fields are rejected.

```sh
terrace bridge status --drivers codex,agy --disable-driver claude,pi
terrace bridge run --drivers codex,agy --disable-driver claude,pi \
  --workdir /srv/tasks --workspace Example=/srv/example
```

```json
{
  "drivers": ["codex", "agy"],
  "disable_drivers": ["claude", "pi"],
  "default_workdir": "/srv/tasks",
  "workspaces": {"Example": "/srv/example"}
}
```

`--drivers` replaces the configured allowlist. Omit both allowlists to consider all four drivers. Repeat `--disable-driver` or separate names with commas. The combined exclusions always win and skipped drivers are never probed or advertised. Claude must return JSON with `loggedIn` explicitly true and exit successfully.

Each `--workspace key=path` overrides one mapping. The runner checks project ID, project name, repository ID and repository name in that order. Prefer IDs to avoid name collisions. Unmatched workers use `--workdir` (overrides `default_workdir`), or a private, persistent `<data-dir>/workspaces/<thread_id>` directory if no default is set. Use clean absolute paths without tilde expansion. A selected subdirectory must exist and resolve inside that root. Workers mapped to the same directory share changes immediately. Only map directories you trust the selected projects to use.

### Publishing files

A writable runner worker can call `project_library_promote_file` in either workspace mode. For example, give it `path="output/plot.png"`, `title="Render preview"` and an optional caption, tags or `supersedes_item_id`. Use a regular, non-executable file inside the runner workspace. Parent traversal, symlinks and sensitive names are blocked. The runner sends the file over the authenticated Bridge connection and verifies its SHA-256 receipt. The server consumes the upload once, applies the Project Library format and secret checks, and saves accepted evidence. The server never opens a device path on its own disk. Each turn allows up to 16 uploads and 64 MiB in total, with a 10 MiB limit per file. Unused uploads are removed when the turn ends.

### Git synchronization

In **Worktree** mode the runner fetches the assigned base, checks attachment hashes, and streams events and MCP calls. Commit work before finishing. The runner sends committed changes to a scoped ref and the server fast-forwards its clean shadow checkout. Review the result before landing. Untracked files and local edits remain on the device.

After a brief network loss or sleep the runner reconnects and replays events from the server checkpoint. For Git workspaces, beyond the 45-second lease, or after an interrupted push, the outcome can be unknown. Landing stays blocked. Inspect both the server checkout and `worktrees/THREAD_ID` on the device. Recover missing commits and resolve dirty state before confirming **Reconcile**. This action acknowledges the server checkout and does not transfer files. An incompatible wire version, duplicate identity or revocation stops the client. Upgrade both sides or pair a separate device as appropriate.

## Custom agents

Choose **agent** at pairing and run the [Go example](../examples/byo-agent/README.md). Custom clients authenticate over the same WebSocket, advertise drivers and stream sequenced records. They can call Terrace tools with the offer's turn token. The server enforces worker permissions and approvals. Agent mode has no Git transfer.
