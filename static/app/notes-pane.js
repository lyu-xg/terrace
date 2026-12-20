import { state, $, conversationPanes, desktopConversations, focusedPane, shared } from "./state.js";
import { readPreference, writePreference } from "./storage.js";
import { ensureNotes, flushNotes, focusNotes } from "./notes.js";
import { ensureBoard, wireBoard } from "./board.js";
import { layoutConversations, refreshConversationSplit } from "./panes.js";
import { focusComposerInput } from "./composer-input.js";

  // -------------------------------------------------------------------------
  // Notes pane: project notes docked beside the conversations
  // -------------------------------------------------------------------------
  // Desktop: sidebar | chat | [worker] | notes. Below the three-pane width the
  // notes and the worker share the right side; below the desktop width the
  // notes replace the conversation, like the worker pane does on a phone.
  const NOTES_PANE_MIN_PX = 320;
  const NOTES_PANE_SHARE = 0.5;
  const NOTES_CHAT_MIN_PX = 340;
  const NOTES_SPLITTER_PX = 8;
  const notesBesideWorkerMq = window.matchMedia?.("(min-width: 1600px)");

  const notesPane = {
    board: false,
    projectId: undefined,
    shownProjectId: null,
    width: null,
    applied: 0,
  };

  function paneLayoutKey(projectId) {
    return `pane_layout_${projectId}`;
  }

  function readPaneLayout(projectId) {
    try {
      const saved = JSON.parse(readPreference(paneLayoutKey(projectId)) || "null");
      const width = Number(saved?.notesWidth);
      const ratio = Number(saved?.chatRatio);
      return {
        notes: saved?.notes === true,
        board: saved?.board === true,
        front: saved?.front !== false,
        notesWidth: Number.isFinite(width) && width >= NOTES_PANE_MIN_PX && width < 10000 ? Math.round(width) : null,
        chatRatio: Number.isFinite(ratio) && ratio > 0 && ratio < 1 ? ratio : null,
      };
    } catch {
      return { notes: false, front: true, notesWidth: null, chatRatio: null };
    }
  }

  function writePaneLayout(projectId, patch) {
    if (!projectId) return;
    writePreference(paneLayoutKey(projectId), JSON.stringify({ ...readPaneLayout(projectId), ...patch }));
  }

  function notesBesideWorker() {
    return Boolean(notesBesideWorkerMq?.matches);
  }

  // Loads the per-project pane layout when the active project changes.
  // Returns the saved layout on a change, otherwise null.
  function syncNotesPaneProject() {
    const projectId = state.activeProjectId || null;
    if (notesPane.projectId === projectId) return null;
    if (notesPane.projectId) flushNotes();
    notesPane.projectId = projectId;
    notesPane.shownProjectId = null;
    const saved = projectId ? readPaneLayout(projectId) : { notes: false, front: true, notesWidth: null, chatRatio: null };
    state.notesPaneOpen = saved.notes;
    notesPane.board = Boolean(saved.board);
    // A navigation into this project may already have said which side comes forward.
    // Otherwise a desktop restores the side that was in front; a phone always arrives on the chat.
    if (shared.notesFrontProject !== projectId) {
      shared.notesFront = Boolean(desktopConversations?.matches) && saved.front;
      shared.notesFrontProject = projectId;
    }
    notesPane.width = saved.notesWidth;
    return saved;
  }

  // Records whether the notes (true) or the conversation (false) should be in
  // front where they share space, for the project that is active now.
  // A desktop remembers it per project; a phone's choice is not stored.
  function setNotesFront(front) {
    shared.notesFront = front;
    shared.notesFrontProject = state.activeProjectId || null;
    if (desktopConversations?.matches && readPaneLayout(state.activeProjectId).front !== front) {
      writePaneLayout(state.activeProjectId, { front });
    }
  }

  // Decides where the notes go for the current conversations and width.
  function notesPanePlacement({ workerOpen, desktop }) {
    const open = Boolean(state.notesPaneOpen && state.activeProjectId);
    const shown = open && (desktop ? !workerOpen || notesBesideWorker() || shared.notesFront : shared.notesFront);
    return {
      shown,
      docked: shown && desktop,
      single: shown && !desktop,
      coversWorker: shown && desktop && workerOpen && !notesBesideWorker(),
    };
  }

  function applyNotesPanePlacement({ shown, docked, single }) {
    const app = $("app");
    const pane = $("notes-pane");
    if (!app || !pane) return;
    app.classList.toggle("has-notes-pane", docked);
    app.classList.toggle("is-notes-single", single);
    pane.hidden = !shown;
    const board = notesPane.board;
    $("board-dock").hidden = !board;
    $("notes-layout").hidden = board;
    $("dock-board").setAttribute("aria-pressed", String(board));
    $("dock-notes").setAttribute("aria-pressed", String(!board));
    $("notes-splitter").classList.toggle("hidden", !docked);
    for (const conversation of Object.values(conversationPanes)) {
      for (const name of ["board", "notes"]) {
        const btn = conversation.el("btn-toggle-" + name);
        if (!btn) continue;
        btn.disabled = !state.activeProjectId;
        btn.setAttribute("aria-pressed", String(shown && board === (name === "board")));
      }
    }
    applyNotesWidth();
    if (!shown) {
      // Notes leaving the screen save now rather than waiting for the debounce.
      if (notesPane.shownProjectId) flushNotes();
      notesPane.shownProjectId = null;
    } else if (notesPane.shownProjectId !== state.activeProjectId) {
      notesPane.shownProjectId = state.activeProjectId;
      if (board) ensureBoard();
      else ensureNotes();
    }
  }

  function isNotesPaneShown() {
    return Boolean($("notes-pane") && !$("notes-pane").hidden);
  }

  // Clamps the preferred width so each visible conversation keeps its minimum.
  function applyNotesWidth() {
    const app = $("app");
    if (!app?.classList.contains("has-notes-pane")) {
      notesPane.applied = 0;
      return 0;
    }
    const total = app.clientWidth - $("sidebar").offsetWidth;
    const chats = app.classList.contains("has-conversation-split") ? 2 : 1;
    const max = Math.max(NOTES_PANE_MIN_PX,
      total - NOTES_SPLITTER_PX * chats - NOTES_CHAT_MIN_PX * chats);
    const wanted = notesPane.width ?? Math.round(total * NOTES_PANE_SHARE);
    const px = Math.round(Math.max(NOTES_PANE_MIN_PX, Math.min(max, wanted)));
    notesPane.applied = px;
    app.style.setProperty("--notes-size", `${px}px`);
    const handle = $("notes-splitter");
    if (handle && total > 0) {
      handle.setAttribute("aria-valuemin", Math.ceil(NOTES_PANE_MIN_PX / total * 100));
      handle.setAttribute("aria-valuemax", Math.floor(max / total * 100));
      handle.setAttribute("aria-valuenow", Math.round(px / total * 100));
    }
    return px;
  }

  // Width the docked notes take from the conversations, splitter included.
  function notesTrackWidth() {
    return notesPane.applied ? notesPane.applied + NOTES_SPLITTER_PX : 0;
  }

  // Persists the width actually applied, so a value pushed past either bound is
  // stored clamped and a reload restores the same pane.
  function setNotesWidth(px, { persist = false } = {}) {
    notesPane.width = px === null ? null : Math.round(px);
    applyNotesWidth();
    refreshConversationSplit();
    if (!persist) return;
    if (notesPane.width !== null && notesPane.applied) notesPane.width = notesPane.applied;
    writePaneLayout(state.activeProjectId, { notesWidth: notesPane.width });
  }

  function persistConversationRatio(ratio) {
    if (!(ratio > 0 && ratio < 1)) return;
    writePaneLayout(state.activeProjectId, { chatRatio: Math.round(ratio * 1000) / 1000 });
  }

  function openNotesPane({ focus = false, board = false } = {}) {
    if (!state.activeProjectId) return;
    const before = document.activeElement;
    if (notesPane.board !== board) {
      if (board) flushNotes();
      notesPane.shownProjectId = null;
      notesPane.board = board;
    }
    state.notesPaneOpen = true;
    setNotesFront(true);
    writePaneLayout(state.activeProjectId, { notes: true, board });
    layoutConversations();
    // Without a request to focus, keep the caret where it was unless the notes just hid it.
    if (!focus && before && before !== document.body && before.checkVisibility?.() !== false) return;
    // On a phone the editor would raise the keyboard, so focus lands on the way back instead.
    if ($("app").classList.contains("is-notes-single")) $("btn-notes-back").focus({ preventScroll: true });
    else if (board) $("dock-board").focus({ preventScroll: true });
    else focusNotes();
  }

  function closeNotesPane() {
    const pane = $("notes-pane");
    const hadFocus = pane?.contains(document.activeElement);
    const single = $("app").classList.contains("is-notes-single");
    flushNotes();
    state.notesPaneOpen = false;
    writePaneLayout(state.activeProjectId, { notes: false });
    layoutConversations();
    if (!hadFocus) return;
    // A phone gets the Notes button back, never the composer, which would raise the keyboard.
    if (single) focusedPane()?.el(notesPane.board ? "btn-toggle-board" : "btn-toggle-notes")?.focus({ preventScroll: true });
    else focusComposerInput(focusedPane()?.el("composer-input"), { preventScroll: true, restoreSelection: true });
  }

  // Shows hidden or covered notes, or closes notes already on screen. Focus
  // moves into the notes only when asked, so the composer keeps its caret.
  function toggleNotesPane({ focus = false, board = false } = {}) {
    if (!state.activeProjectId) return;
    if (isNotesPaneShown() && notesPane.board === board) closeNotesPane();
    else openNotesPane({ focus, board });
  }

  function wireNotesSplitter() {
    const handle = $("notes-splitter");
    const app = $("app");
    // A press without a drag stores nothing, so a stray click keeps the saved width.
    let dragged = false;
    handle.addEventListener("pointerdown", (event) => {
      if (event.button !== 0) return;
      dragged = false;
      handle.setPointerCapture(event.pointerId);
      app.classList.add("resizing-conversations");
    });
    handle.addEventListener("pointermove", (event) => {
      if (!handle.hasPointerCapture(event.pointerId)) return;
      dragged = true;
      setNotesWidth(app.getBoundingClientRect().right - event.clientX - handle.offsetWidth / 2);
    });
    handle.addEventListener("lostpointercapture", () => {
      app.classList.remove("resizing-conversations");
      if (dragged) setNotesWidth(notesPane.applied, { persist: true });
      dragged = false;
    });
    handle.addEventListener("dblclick", () => setNotesWidth(null, { persist: true }));
    handle.addEventListener("keydown", (event) => {
      // The notes sit on the right, so moving the divider left widens them.
      const step = { ArrowLeft: 32, ArrowRight: -32 }[event.key];
      if (event.key !== "Home" && !step) return;
      event.preventDefault();
      setNotesWidth(event.key === "Home" ? null : notesPane.applied + step, { persist: true });
    });
  }

  function wireNotesPane() {
    if (!$("notes-pane")) return;
    wireNotesSplitter();
    wireBoard();
    $("dock-board").addEventListener("click", () => openNotesPane({ board: true }));
    $("dock-notes").addEventListener("click", () => openNotesPane());
    $("btn-close-notes-pane").addEventListener("click", () => closeNotesPane());
    $("btn-notes-back").addEventListener("click", () => closeNotesPane());
    for (const conversation of Object.values(conversationPanes)) {
      conversation.el("btn-toggle-notes")?.addEventListener("click", () => toggleNotesPane({ focus: true }));
      conversation.el("btn-toggle-board")?.addEventListener("click", () => toggleNotesPane({ focus: true, board: true }));
    }
    notesBesideWorkerMq?.addEventListener?.("change", () => layoutConversations());
  }

export {
  syncNotesPaneProject, notesPanePlacement, applyNotesPanePlacement, applyNotesWidth, notesTrackWidth,
  persistConversationRatio, openNotesPane, closeNotesPane, toggleNotesPane, isNotesPaneShown, wireNotesPane,
  setNotesFront,
};
