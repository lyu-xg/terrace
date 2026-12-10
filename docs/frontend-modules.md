# Frontend modules

The web UI is plain JavaScript with no build step. `static/index.html` loads the
helper scripts (`dom.js`, `math.js`, `i18n.js`, `usage.js`, `preview.js`,
`channel-plan.js`) as classic scripts, then `static/app.js` as an ES module.
`app.js` imports `app/boot.js`, which imports every module under `static/app/`.

## Rules

- **Shared state.** `app/state.js` holds the `state` object, the constants and the
  caches. ES module imports are read-only, so a top-level `let` can only be
  assigned in the module that declares it. A value that several modules assign
  is a field of `shared` in `app/state.js` (for example `shared.focusedPaneName`).
- **Load order.** `boot.js` imports every module, so it evaluates last and
  `boot()` runs after every module has initialised. Outside `boot.js`, top-level
  code declares functions and values and may read values from `state.js`, which
  imports nothing and evaluates first. It must not call into other modules while
  they load.
- **Cache busting.** Each module has an entry in the import map in
  `index.html`. The server replaces every `?v=` there, as in `src` and `href`,
  with the file's content hash, both for the embedded assets and for
  `TERRACE_STATIC_DIR`. A new module needs an import-map entry;
  `tests/test_api_and_frontend.py` checks that the map matches the files.
- **Tests.** The Node tests run the frontend in `vm`, which cannot load
  modules. `tests/app_bundle.py` joins the module bodies, without their import
  and export lines, into one IIFE in evaluation order, and the tests load that.

## Modules

| Module | Lines | Contents |
| --- | ---: | --- |
| `state.js` | 300 | The `state` object, constants, icons, caches, and `shared` (fields written from several modules) |
| `panes.js` | 483 | Coordinator and worker conversation panes: layout (with the notes pane), focus, splitter, worker maximize |
| `thread-status.js` | 87 | Thread status labels and dots, coordinator ownership, thread titles |
| `markdown.js` | 444 | Safe Markdown renderer, thread links, media links, toasts |
| `downloads.js` | 458 | Safe downloads in the iOS home-screen PWA |
| `storage.js` | 672 | Preferences, drafts, pending uploads, thread caches, boot snapshot |
| `format.js` | 138 | `apiJson`, number and time formatting, relative-time refresh |
| `runtime-select.js` | 115 | Driver, model and effort `<select>` helpers |
| `projects.js` | 1228 | Project list, pins, colours, approval and coordinator modes, project switcher, attention notifications |
| `push.js` | 424 | Push notifications: the Notifications dialog, subscribing this device, devices, per-project mute, presence reports over the WebSocket. The service worker it registers is `static/sw/sw.js`, served at `/sw.js` |
| `sidebar.js` | 473 | Worker previews, worker plans, sidebar thread items |
| `branch-review.js` | 286 | Branch review and land actions |
| `sidebar-threads.js` | 295 | Sidebar thread list, recent threads, cross-project threads |
| `approvals.js` | 392 | Approval cards and legacy request actions |
| `chat-header.js` | 269 | Chat header, boot state, project title and token summary |
| `work-trace.js` | 814 | Tool-call work trace and live work status |
| `message-blocks.js` | 687 | Worker reports, replies, block copy and hover menus |
| `dispatch.js` | 383 | Coordinator dispatch rows and the dispatch plan popover |
| `doc-preview.js` | 374 | Markdown document preview cards and system alerts |
| `message-element.js` | 500 | Message elements and their actions |
| `timeline.js` | 1530 | Timeline grouping, read state, scrolling, older-message loading, `renderMessages` |
| `project-page.js` | 757 | Project page, channels, memory and library views, diff modal and diff review |
| `notes.js` | 1311 | Notes: note list (hides to a rail, with a quick switcher), side-by-side note columns that fit the pane, live or source editing, autosave and conflicts, per-project layout |
| `note-editor.js` | 832 | The Notes live editor, loaded on first use: CodeMirror 6 over the Markdown text, markup hidden away from the caret, rendered tables, math, images and task boxes, Markdown shortcuts and a slash menu |
| `notes-pane.js` | 217 | The docked notes pane: placement beside the conversations, width, toggle, per-project pane layout |
| `data.js` | 1003 | Loading projects, memory and library; project snapshots and switching; message merging |
| `navigation.js` | 825 | Thread locations, quick jump, thread selection, pane hydration |
| `ws.js` | 836 | WebSocket updates, optimistic messages, reconnects |
| `modals.js` | 71 | `openModal` and `closeModal` |
| `project-settings.js` | 541 | Workspace creation, project modal, project page settings |
| `thread-modals.js` | 211 | New thread, resolve, reset session and title forms |
| `composer.js` | 826 | Composer queue, input, Markdown editing, slash commands |
| `runtime-picker.js` | 740 | Runtime, model and effort picker; context ring |
| `git-bar.js` | 335 | Worker git bar |
| `send.js` | 743 | Attachments, uploads, sending messages |
| `shell.js` | 476 | Language, header menus, sidebar, swipe navigation |
| `pane-wiring.js` | 365 | Composer and pane event wiring |
| `theme.js` | 254 | Theme preference and picker |
| `events.js` | 717 | Page-level event wiring |
| `boot.js` | 468 | Meta loading, boot snapshot hydration, `boot()`, and the channel plan, usage and preview services |

The split from the single `app.js` (December 2026) moved lines without editing
them. `docs/app-js-split/move-map.tsv` maps every old line range to its new
place. `python3 docs/app-js-split/verify_move_map.py` checks the map against the
old file.
