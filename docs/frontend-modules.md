# Frontend modules

The web UI is plain JavaScript with no build step. `static/index.html` loads the
helper scripts (`dom.js`, `math.js`, `i18n.js`, `usage.js`, `preview.js`,
`channel-plan.js`) as classic scripts, then `static/app.js` as an ES module.
`app.js` imports `app/boot.js`, which loads the main UI through static imports.
`notes.js` imports `note-editor.js` on demand when the live editor opens.

## Rules

- **Shared state.** `app/state.js` holds the `state` object, the constants and the
  caches. ES module imports are read-only, so a top-level `let` can only be
  assigned in the module that declares it. A value that several modules assign
  is a field of `shared` in `app/state.js` (for example `shared.focusedPaneName`).
- **Load order.** `app.js` calls `boot()` after the static module graph has
  finished evaluating. Several modules import services from `boot.js`, so
  calling them at module scope can read a binding before it is initialized.
  Outside `boot.js`, keep cross-module calls inside functions. Top-level code
  can read values from `state.js`, which imports nothing and evaluates first.
- **Cache busting.** Each module has an entry in the import map in
  `index.html`. The server replaces every `?v=` there, as in `src` and `href`,
  with the file's content hash, both for the embedded assets and for
  `TERRACE_STATIC_DIR`. A new module needs an import-map entry;
  `tests/test_api_and_frontend.py` checks that the map matches the files.
- **Tests.** The Node tests use `vm.runInNewContext` with a classic script.
  `tests/app_bundle.py` follows static imports from `app.js`, strips the import
  and export statements, and wraps the modules in one function in evaluation
  order. Use Chrome tests to check browser module loading and lazy imports.

## Modules

| Module | Contents |
| --- | --- |
| `state.js` | The `state` object, constants, icons, caches, and `shared` (fields written from several modules) |
| `panes.js` | Coordinator and worker conversation panes: layout (with the notes pane), focus, splitter, worker maximize |
| `thread-status.js` | Thread status labels and dots, coordinator ownership, thread titles |
| `markdown.js` | Safe Markdown renderer, thread links, media links, toasts |
| `downloads.js` | Safe downloads in the iOS home-screen PWA |
| `storage.js` | Preferences, drafts, pending uploads, thread caches, boot snapshot |
| `format.js` | `apiJson`, number and time formatting, relative-time refresh |
| `runtime-select.js` | Driver, model and effort `<select>` helpers |
| `projects.js` | Project list, pins, colours, approval and coordinator modes, project switcher, attention notifications |
| `push.js` | Push notifications: the Notifications dialog, subscribing this device, devices, per-project mute, presence reports over the WebSocket. The service worker it registers is `static/sw/sw.js`, served at `/sw.js` |
| `sidebar.js` | Worker previews, worker plans, sidebar thread items |
| `branch-review.js` | Branch review and land actions |
| `sidebar-threads.js` | Sidebar thread list, recent threads, cross-project threads |
| `approvals.js` | Approval cards and legacy request actions |
| `federation.js` | Instance pairing, remote peer settings and the outbound draft viewer |
| `ask-highlight.js` | Highlight the decision line when jumping to a question and clear it when the pane changes |
| `chat-header.js` | Chat header, boot state, project title and token summary |
| `work-trace.js` | Tool-call work trace and live work status |
| `message-blocks.js` | Worker reports, replies, block copy and hover menus |
| `message-selection.js` | Message text selection, floating actions and opening an Explain Worker |
| `dispatch.js` | Coordinator dispatch rows and the dispatch plan popover |
| `doc-preview.js` | Markdown document preview cards and system alerts |
| `message-element.js` | Message elements and their actions |
| `timeline.js` | Timeline grouping, read state, scrolling, older-message loading, `renderMessages` |
| `project-page.js` | Project page, channels, memory and library views, diff modal and diff review |
| `notes.js` | Notes: note list (hides to a rail, with a quick switcher), side-by-side note columns that fit the pane, live or source editing, autosave and conflicts, per-project layout |
| `note-editor.js` | The Notes live editor, loaded on first use: CodeMirror 6 over the Markdown text, markup hidden away from the caret, rendered tables, math, images and task boxes, Markdown shortcuts and a slash menu |
| `notes-pane.js` | The docked notes pane: placement beside the conversations, width, toggle, per-project pane layout |
| `data.js` | Loading projects, memory and library; project snapshots and switching; message merging |
| `navigation.js` | Thread locations, quick jump, thread selection, pane hydration |
| `ws.js` | WebSocket updates, optimistic messages, reconnects |
| `modals.js` | `openModal` and `closeModal` |
| `project-settings.js` | Workspace creation, project modal, project page settings |
| `thread-modals.js` | New thread, resolve, reset session and title forms |
| `composer-input.js` | Plain-text `contenteditable` adapter for composer text, selection, focus restoration, placeholder, and paste |
| `voice.js` | Microphone capture, recording lifecycle, transcription and draft insertion |
| `composer.js` | Composer queue, input, Markdown editing, slash commands |
| `runtime-picker.js` | Runtime, model and effort picker; context ring |
| `git-bar.js` | Worker git bar |
| `send.js` | Attachments, uploads, sending messages |
| `shell.js` | Language, header menus, sidebar, swipe navigation |
| `pane-wiring.js` | Composer and pane event wiring |
| `theme.js` | Theme preference and picker |
| `tasks-view.js` | Cross-project Tasks & Needs You overview modal, sidebar count badges, and live updates |
| `events.js` | Page-level event wiring |
| `boot.js` | Meta loading, boot snapshot hydration, `boot()`, and the channel plan, usage and preview services |

The December 2026 split of `app.js` is documented in
[`move-map.tsv`](app-js-split/move-map.tsv). The line ranges refer to that split.
See [the verification script](app-js-split/verify_move_map.py) for the original comparison.
