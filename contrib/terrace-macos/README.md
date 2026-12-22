# Terrace for macOS

A native AppKit window for a Terrace server. The app uses the system WebKit
and UserNotifications frameworks. It has no external Swift dependencies.

## Build and install

Use macOS 14 or later with a Swift 6 toolchain and the macOS SDK. From the
repository root, run

```sh
cd contrib/terrace-macos
swift test
./build-app.sh
open build/Terrace.app
```

The script builds for the current Mac, converts the repository icon with
`sips` and `iconutil`, and verifies the ad-hoc signature. For local installation,
quit Terrace and drag `build/Terrace.app` into `~/Applications` or `/Applications`.
This local build is not notarized. Launch the bundle so macOS can identify it
for notifications.

## Connect

Enter the full base URL of a trusted Terrace server and optionally a name.
Prefer HTTPS. Plain HTTP is supported for local development. Use **Settings**
(⌘,) to add, edit, remove, reorder or set a default server. Profiles live in
UserDefaults. All windows share the app's persistent WebKit website data,
including sign-in cookies. Profiles on the same origin share a session.

- **New Window** (⌘N) opens the default server. The toolbar, Server menu and
  ⌘1–9 switch the current window. ⌘W closes a window. Click the Dock or menu
  bar icon to return, or use ⌘Q to quit.
- ⌘R reloads. ⌘+, ⌘− and ⌘0 control zoom. The toolbar can copy the current
  URL or open it in your browser. External links from Terrace and external
  popups open in the default browser. Sign-in redirects, form submissions
  and same-window links between identity providers stay in WebKit.
- Downloads go to the Mac's Downloads folder with numbered names on collision.
  Click the completion notification to reveal the file. When notifications
  are unavailable, the app reveals it directly.

For a temporary server, quit the running app and use either command below.
`--url` takes precedence. Neither option changes saved profiles.

```sh
open build/Terrace.app --args --url https://terrace.example.com
TERRACE_DESKTOP_URL=http://127.0.0.1:8080 build/Terrace.app/Contents/MacOS/Terrace
```

## Notifications and troubleshooting

- Enable native notifications in Settings, turn on attention notifications
  in the Terrace web interface and allow the macOS prompt. Terrace v1.3.1
  sends these when the page lacks focus and Web Push is inactive. Keep a
  window open for each server you want to monitor. If alerts are missing,
  check **System Settings → Notifications → Terrace** and Focus.
- The Dock and optional menu bar count requests for input by default.
  Settings can switch to unread messages shown in the sidebar. Duplicate
  windows use the highest count per server URL. The menu shows the local
  Agent Bridge status only if its LaunchAgent plist is present.
- If sign-in loops, verify the base URL and certificate, then use **Clear
  Website Data** in Settings if needed. This clears cookies and local website
  storage for all profiles. For debugging, use Web Inspector from Safari's
  Develop menu.

The built-in bridge works with v1.3.1 without server changes. On the configured
origin, the main page can detect `window.terraceDesktop?.version === 1` and
post directly to `window.webkit.messageHandlers.terraceDesktop.postMessage`.
It accepts `{type: "badge", unread, attention}` or
`{type: "notify", title, body, url, tag}`. Notification targets must share
the server origin. The app also observes the sidebar and title, and associates
live request tags with thread links for notification clicks.
