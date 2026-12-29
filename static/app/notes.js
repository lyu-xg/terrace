import { state, $, escHtml, tr, CLOSE_SVG } from "./state.js";
import { getThreadLookup, renderMarkdown, toast } from "./markdown.js";
import { apiJson, formatRelativeTime } from "./format.js";
import { readPreference, writePreference } from "./storage.js";

  // -------------------------------------------------------------------------
  // Project Notes: a note list and side-by-side Markdown columns
  // -------------------------------------------------------------------------
  const NOTE_SAVE_DELAY_MS = 700;
  const NOTE_KEEPALIVE_BUDGET = 64 * 1024 - 1024;
  const NOTE_MAX_OPEN = 6;
  const NOTE_MIN_COLUMN_PX = 280;
  const NOTE_LIST_PX = 220;
  const NOTE_RAIL_PX = 40;
  const NOTE_QUICK_LIMIT = 50;
  const NOTE_COLUMNS_PADDING_PX = 28;
  const NOTE_RESIZER_PX = 10;
  const NOTE_SLUG_RE = /^[a-z0-9]+(?:-[a-z0-9]+)*$/;
  const NOTE_RENAME_SVG = `<svg class="ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M12 20h9"/><path d="M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4Z"/></svg>`;
  const NOTE_DELETE_SVG = `<svg class="ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M3 6h18M8 6V4h8v2M6 6l1 14h10l1-14"/></svg>`;

  const notesState = {
    projectId: null,
    list: [],
    listLoaded: false,
    listError: "",
    query: "",
    listSeq: 0,
    searchTimer: null,
    open: [],
    active: null,
    mobileView: "list",
    docs: new Map(),
    // Set from the pane's width: a compact pane shows the list or one note, a wide one as many columns as fit.
    compact: false,
    fit: NOTE_MAX_OPEN,
    windowStart: 0,
    // The user's explicit choice for this project; null follows the default (hidden while a note is open).
    listCollapsed: null,
    quick: { open: false, items: [], index: 0, seq: 0 },
  };

  function notesPath(projectId, slug = "", params = null) {
    const base = `/api/projects/${encodeURIComponent(projectId)}/notes${slug ? "/" + encodeURIComponent(slug) : ""}`;
    return params ? `${base}?${new URLSearchParams(params)}` : base;
  }

  function noteLayoutKey(projectId) {
    return `notes_layout_${projectId}`;
  }

  function readNoteLayout(projectId) {
    try {
      const saved = JSON.parse(readPreference(noteLayoutKey(projectId)) || "null");
      const open = Array.isArray(saved?.open) ? saved.open : [];
      const seen = new Set();
      const columns = [];
      for (const col of open) {
        if (!NOTE_SLUG_RE.test(col?.slug || "") || seen.has(col.slug)) continue;
        seen.add(col.slug);
        const weight = Number(col.weight);
        columns.push({
          slug: col.slug,
          mode: col.mode === "source" ? "source" : "live",
          weight: Number.isFinite(weight) && weight > 0.05 && weight < 20 ? weight : 1,
        });
        if (columns.length >= NOTE_MAX_OPEN) break;
      }
      const active = columns.some((col) => col.slug === saved?.active) ? saved.active : columns[0]?.slug || null;
      return {
        open: columns, active, mobileView: saved?.mobileView === "note" && active ? "note" : "list",
        listCollapsed: typeof saved?.listCollapsed === "boolean" ? saved.listCollapsed : null,
      };
    } catch {
      return { open: [], active: null, mobileView: "list", listCollapsed: null };
    }
  }

  function saveNoteLayout() {
    if (!notesState.projectId) return;
    writePreference(noteLayoutKey(notesState.projectId), JSON.stringify({
      open: notesState.open.map(({ slug, mode, weight }) => ({ slug, mode, weight: Math.round(weight * 1000) / 1000 })),
      active: notesState.active,
      mobileView: notesState.mobileView,
      ...(notesState.listCollapsed === null ? {} : { listCollapsed: notesState.listCollapsed }),
    }));
  }

  // Both editors work on text with "\n" line breaks. An edit puts back each line's
  // original break by position ("\r\n", "\r" or "\n"), as the file preview does, so a
  // CRLF note stays CRLF.
  function editorText(text) {
    return String(text ?? "").replace(/\r\n?/g, "\n");
  }

  function withLineEndings(text, original) {
    const endings = String(original ?? "").match(/\r\n|\r|\n/g) || [];
    let index = 0;
    return text.replace(/\n/g, () => endings[index++] || endings[0] || "\n");
  }

  function noteDoc(slug) {
    return notesState.docs.get(slug) || null;
  }

  function noteDirty(doc) {
    return Boolean(doc && doc.loaded && doc.draft !== doc.content);
  }

  function noteTitle(doc, slug) {
    return doc?.title || notesState.list.find((item) => item.slug === slug)?.title || slug;
  }

  // Mirrors the server: the first ATX heading outside a code fence, else the file name.
  function titleFromMarkdown(text, slug) {
    let fence = "";
    for (const line of String(text || "").split("\n")) {
      const trimmed = line.replace(/^ +/, "");
      if (fence) {
        if (trimmed.startsWith(fence)) fence = "";
        continue;
      }
      if (trimmed.startsWith("```") || trimmed.startsWith("~~~")) {
        fence = trimmed.slice(0, 3);
        continue;
      }
      const match = line.match(/^ {0,3}#{1,6}[ \t]+(.+?)(?:[ \t]+#+)?[ \t]*$/);
      if (match && match[1].trim()) return match[1].trim();
    }
    return slug;
  }

  // -------------------------------------------------------------------------
  // The live editor (static/app/note-editor.js and its CodeMirror bundle) loads
  // the first time the notes show. If it cannot load, notes open as Markdown source.
  // -------------------------------------------------------------------------
  const liveEditor = { module: null, promise: null, failed: false };

  function loadLiveEditor() {
    if (!liveEditor.promise) {
      liveEditor.promise = import("./note-editor.js").then((mod) => {
        liveEditor.module = mod;
      }).catch((err) => {
        liveEditor.failed = true;
        toast(tr("notes.editorLoadFailed", { msg: err.message }));
      }).finally(() => {
        for (const col of notesState.open) if (col.mode === "live") renderNoteColumn(col.slug);
      });
    }
    return liveEditor.promise;
  }

  function liveHandle(root) {
    return root?.querySelector(".note-live")?.noteLive || null;
  }

  function destroyLiveEditors(root) {
    for (const wrap of root?.querySelectorAll(".note-live") || []) {
      wrap.noteLive?.destroy();
      wrap.noteLive = null;
    }
  }

  // -------------------------------------------------------------------------
  // Loading
  // -------------------------------------------------------------------------
  function ensureNotes() {
    const projectId = state.activeProjectId;
    if (!projectId) return;
    if (notesState.projectId !== projectId) switchNotesProject(projectId);
    void loadLiveEditor();
    measureNotesLayout({ render: false });
    renderNotes();
    void refreshNotesList();
    for (const col of notesState.open) void loadNoteDoc(col.slug);
  }

  function switchNotesProject(projectId) {
    flushNotes();
    for (const doc of notesState.docs.values()) clearTimeout(doc.timer);
    clearTimeout(notesState.searchTimer);
    closeNoteQuick({ restoreFocus: false });
    const layout = readNoteLayout(projectId);
    Object.assign(notesState, {
      projectId, list: [], listLoaded: false, listError: "", query: "", listSeq: notesState.listSeq + 1,
      open: layout.open, active: layout.active, mobileView: layout.mobileView, docs: new Map(), windowStart: 0,
      listCollapsed: layout.listCollapsed,
    });
    const search = $("notes-search");
    if (search) search.value = "";
    destroyLiveEditors($("notes-columns"));
    $("notes-columns")?.replaceChildren();
  }

  async function refreshNotesList() {
    const projectId = notesState.projectId;
    if (!projectId) return;
    const seq = ++notesState.listSeq;
    const query = notesState.query.trim();
    try {
      const data = await apiJson(notesPath(projectId, "", query ? { q: query } : null));
      if (seq !== notesState.listSeq || projectId !== notesState.projectId) return;
      notesState.list = data.notes || [];
      notesState.listLoaded = true;
      notesState.listError = "";
    } catch (err) {
      if (seq !== notesState.listSeq || projectId !== notesState.projectId) return;
      notesState.listError = err.message;
    }
    renderNotesList();
  }

  // draftAtStart is the draft the user had when the reload was asked for. A
  // follow-up fetch passes the original along, so typing during the first
  // request is never mistaken for the baseline and replaced.
  async function loadNoteDoc(slug, { reload = false, draftAtStart } = {}) {
    const projectId = notesState.projectId;
    let doc = noteDoc(slug);
    if (doc?.loading && reload) {
      // A newer version arrived while a fetch is running; fetch again when it ends.
      doc.reloadPending = true;
      return doc;
    }
    if (doc && (doc.loading || (doc.loaded && !reload))) return doc;
    if (!doc) {
      doc = {
        projectId, slug, title: slug, version: "", content: "", draft: "", loaded: false, loading: false,
        saving: false, timer: null, conflict: null, error: "", renaming: false, savedOnce: false,
      };
      notesState.docs.set(slug, doc);
    }
    doc.loading = true;
    doc.reloadPending = false;
    const baseline = draftAtStart ?? doc.draft;
    renderNoteColumn(slug);
    // The response applies only to this note, in this project, under the name it was fetched by.
    const owned = () => projectId === notesState.projectId && doc.slug === slug && noteDoc(slug) === doc;
    let refetch = null;
    try {
      const { note } = await apiJson(notesPath(projectId, slug));
      if (!owned()) {
        // Renamed while the request ran: fetch the new name against the same baseline.
        if (noteOwned(doc)) refetch = baseline;
        return doc;
      }
      if (doc.loaded && doc.draft !== baseline) {
        // The user typed while the newer version loaded: keep the draft and let them choose.
        doc.conflict = { deleted: false, current: note };
      } else {
        applyNoteFromServer(doc, note, { replaceDraft: true });
        doc.conflict = null;
        doc.error = "";
        if (doc.reloadPending) refetch = doc.draft;
      }
    } catch (err) {
      if (!owned()) {
        if (noteOwned(doc)) refetch = baseline;
        return doc;
      }
      if (err.status === 404 && !doc.loaded) {
        // A remembered column whose note is gone simply closes.
        doc.loading = false;
        removeNoteColumn(doc.slug);
        return null;
      }
      doc.error = err.message;
    } finally {
      doc.loading = false;
      doc.reloadPending = false;
      if (refetch !== null) void loadNoteDoc(doc.slug, { reload: true, draftAtStart: refetch });
    }
    renderNoteColumn(doc.slug);
    return doc;
  }

  // Whether doc is still the live note of the current project under its own name.
  function noteOwned(doc) {
    return Boolean(doc) && doc.projectId === notesState.projectId && noteDoc(doc.slug) === doc;
  }

  function applyNoteFromServer(doc, note, { replaceDraft = false } = {}) {
    const content = note.content ?? "";
    const keepDraft = !replaceDraft && noteDirty(doc);
    doc.slug = note.slug;
    doc.version = note.version;
    doc.content = content;
    doc.updatedAt = note.updated_at;
    if (!keepDraft) doc.draft = content;
    doc.title = titleFromMarkdown(doc.draft, doc.slug);
    doc.loaded = true;
  }

  // -------------------------------------------------------------------------
  // Saving
  // -------------------------------------------------------------------------
  function scheduleNoteSave(doc) {
    clearTimeout(doc.timer);
    doc.timer = setTimeout(() => void saveNote(doc), NOTE_SAVE_DELAY_MS);
  }

  function saveNote(doc, options = {}) {
    if (doc.saving) return doc.savePromise;
    doc.savePromise = saveNoteNow(doc, options).finally(() => { doc.savePromise = null; });
    return doc.savePromise;
  }

  async function saveNoteNow(doc, { force = false, keepalive = false } = {}) {
    clearTimeout(doc.timer);
    doc.timer = null;
    if (!doc.loaded || (doc.conflict && !force) || (!noteDirty(doc) && !force)) return;
    const projectId = doc.projectId;
    const slug = doc.slug;
    const sent = doc.draft;
    doc.saving = true;
    doc.error = "";
    updateNoteColumnState(doc);
    try {
      // apiJson starts the request synchronously, so a keepalive save leaves during pagehide.
      const { note } = await apiJson(notesPath(projectId, slug), {
        method: "PUT",
        keepalive,
        body: noteSaveBody(doc, sent, force),
      });
      doc.version = note.version;
      doc.content = sent;
      doc.updatedAt = note.updated_at;
      doc.conflict = null;
      doc.failed = false;
      doc.savedOnce = true;
      if (notesState.projectId === projectId) {
        upsertNoteListItem({ ...note, title: titleFromMarkdown(sent, note.slug), content: undefined });
      }
    } catch (err) {
      if (err.status === 409 && err.data?.deleted && doc.slug !== slug) {
        // Renamed while this save was in flight; the content and version moved with it.
      } else if (err.status === 409 && err.data?.conflict === true) {
        doc.conflict = { deleted: Boolean(err.data.deleted), current: err.data.current || null };
      } else {
        if (!doc.failed) toast(tr("notes.saveFailedToast", { title: doc.title, msg: err.message }));
        doc.error = err.message;
        doc.failed = true;
      }
    } finally {
      doc.saving = false;
    }
    // Edits typed during the request still get saved, even after a project switch.
    if (!doc.closed && noteDirty(doc) && !doc.conflict && !doc.error) scheduleNoteSave(doc);
    if (noteDoc(doc.slug) === doc && notesState.projectId === projectId) {
      updateNoteColumnState(doc);
      renderNotesList();
    }
  }

  function noteSaveBody(doc, content, force = false) {
    return JSON.stringify({ content, version: doc.version, force });
  }

  // Saves pending edits now. With keepalive the request survives page unload,
  // and if the page stays alive the response still updates the note's version.
  // Browsers refuse keepalive requests once their bodies pass 64 KiB in total,
  // counted as sent bytes after JSON escaping; larger drafts use a normal request.
  function flushNotes({ keepalive = false } = {}) {
    let budget = NOTE_KEEPALIVE_BUDGET;
    const encoder = new TextEncoder();
    for (const doc of notesState.docs.values()) {
      if (!noteDirty(doc) || doc.conflict || doc.saving) continue;
      const size = encoder.encode(noteSaveBody(doc, doc.draft)).length;
      const useKeepalive = keepalive && size <= budget;
      if (useKeepalive) budget -= size;
      void saveNote(doc, { keepalive: useKeepalive });
    }
  }

  async function reloadNote(doc) {
    if (doc.saving) return;
    doc.conflict = null;
    doc.error = "";
    await loadNoteDoc(doc.slug, { reload: true });
    if (mayFocusNotes()) focusNoteEditor(doc.slug);
  }

  // Work that finishes after a request only takes focus while the user is still in
  // the notes, or nowhere: a reply landing after they moved to the chat leaves the caret there.
  function mayFocusNotes() {
    const pane = $("notes-pane");
    if (!pane || pane.hidden || $("notes-layout")?.hidden) return false;
    const active = document.activeElement;
    return !active || active === document.body || pane.contains(active);
  }

  // -------------------------------------------------------------------------
  // Opening, closing, creating, renaming, deleting
  // -------------------------------------------------------------------------
  function openNoteColumn(slug, { focus = true } = {}) {
    if (!notesState.open.some((col) => col.slug === slug)) {
      if (notesState.open.length >= NOTE_MAX_OPEN) {
        toast(tr("notes.openLimit", { n: NOTE_MAX_OPEN }));
        return;
      }
      notesState.open.push({ slug, mode: "live", weight: 1 });
    }
    notesState.active = slug;
    notesState.mobileView = "note";
    saveNoteLayout();
    renderNotes();
    void Promise.all([loadNoteDoc(slug), loadLiveEditor()]).then(() => {
      if (focus && notesState.active === slug && mayFocusNotes()) focusNoteEditor(slug);
    });
  }

  function removeNoteColumn(slug) {
    const index = notesState.open.findIndex((col) => col.slug === slug);
    if (index === -1) return;
    notesState.open.splice(index, 1);
    const doc = noteDoc(slug);
    if (doc) {
      clearTimeout(doc.timer);
      doc.closed = true;
    }
    notesState.docs.delete(slug);
    if (notesState.active === slug) {
      notesState.active = notesState.open[Math.min(index, notesState.open.length - 1)]?.slug || null;
    }
    if (!notesState.active) notesState.mobileView = "list";
    saveNoteLayout();
    renderNotes();
  }

  async function closeNoteColumn(slug) {
    const projectId = notesState.projectId;
    const doc = noteDoc(slug);
    // After a wait, act only if the same note is still open in the same project.
    const stillOwned = () => notesState.projectId === projectId && noteDoc(slug) === doc;
    if (doc && noteDirty(doc)) {
      if (doc.conflict || doc.error) {
        if (!confirm(tr("preview.discard"))) return;
      } else {
        if (doc.saving) await doc.savePromise;
        await saveNote(doc);
        if (!stillOwned()) return;
        if (noteDirty(doc) && !confirm(tr("preview.discard"))) return;
      }
    }
    if (!stillOwned()) return;
    removeNoteColumn(slug);
    const next = notesState.active && $("notes-columns")?.querySelector(`[data-note-slug="${notesState.active}"] .note-col-title`);
    if (mayFocusNotes()) (next || newNoteButton())?.focus({ preventScroll: true });
  }

  async function createNote() {
    const projectId = notesState.projectId;
    if (!projectId) return;
    if (notesState.open.length >= NOTE_MAX_OPEN) {
      toast(tr("notes.openLimit", { n: NOTE_MAX_OPEN }));
      return;
    }
    const heading = tr("notes.untitled");
    try {
      const { note } = await apiJson(notesPath(projectId), {
        method: "POST",
        body: JSON.stringify({ content: `# ${heading}\n\n` }),
      });
      if (projectId !== notesState.projectId) return;
      const doc = {
        projectId, slug: note.slug, title: note.title, version: note.version, content: note.content ?? "",
        draft: note.content ?? "", loaded: true, loading: false, saving: false, timer: null, conflict: null,
        error: "", renaming: false, savedOnce: true, updatedAt: note.updated_at,
      };
      notesState.docs.set(note.slug, doc);
      upsertNoteListItem(note);
      openNoteColumn(note.slug, { focus: false });
      // Select the placeholder heading so typing replaces it, once the editor is there.
      await loadLiveEditor();
      if (projectId !== notesState.projectId || !noteDoc(note.slug)) return;
      if (noteEditor(note.slug) && mayFocusNotes()) {
        focusNoteEditor(note.slug);
        selectNoteText(note.slug, 2, 2 + heading.length);
      }
    } catch (err) {
      toast(tr("error.failed", { msg: err.message }));
    }
  }

  async function renameNote(doc, nextSlug) {
    const target = nextSlug.trim();
    if (target === doc.slug) return true;
    if (!NOTE_SLUG_RE.test(target) || target.length > 64) {
      toast(tr("notes.renameInvalid"));
      return false;
    }
    if (doc.saving) await doc.savePromise;
    if (noteDirty(doc)) await saveNote(doc);
    if (doc.closed || doc.conflict || noteDirty(doc)) return false;
    const projectId = doc.projectId;
    const oldSlug = doc.slug;
    try {
      const { note } = await apiJson(notesPath(projectId, oldSlug), {
        method: "PATCH",
        body: JSON.stringify({ slug: target, version: doc.version }),
      });
      // A closed column or another project must not get the note back.
      if (projectId !== notesState.projectId || doc.closed ||
          (noteDoc(oldSlug) !== doc && noteDoc(note.slug) !== doc)) return true;
      doc.version = note.version;
      if (doc.slug === oldSlug) moveNoteDoc(doc, oldSlug, note.slug);
      notesState.list = notesState.list.filter((item) => item.slug !== oldSlug);
      upsertNoteListItem({ ...note, title: doc.title, content: undefined });
      renderNotes();
      return true;
    } catch (err) {
      toast(tr("error.failed", { msg: err.message }));
      return false;
    }
  }

  async function deleteNote(doc) {
    if (!confirm(tr("notes.deleteConfirm", { title: doc.title }))) return;
    clearTimeout(doc.timer);
    const { projectId, slug } = doc;
    const params = doc.conflict || !doc.version ? null : { version: doc.version };
    try {
      await apiJson(notesPath(projectId, slug, params), { method: "DELETE" });
    } catch (err) {
      if (err.status === 409 && err.data?.conflict === true) {
        doc.conflict = { deleted: false, current: err.data.current || null };
        updateNoteColumnState(doc);
        return;
      }
      if (err.status !== 404) {
        toast(tr("error.failed", { msg: err.message }));
        return;
      }
    }
    doc.closed = true;
    // The user may have switched project while the request ran; leave that project alone.
    if (notesState.projectId !== projectId) return;
    notesState.list = notesState.list.filter((item) => item.slug !== slug);
    if (noteDoc(slug) === doc) removeNoteColumn(slug);
    else renderNotesList();
    toast(tr("notes.deleted", { title: doc.title }));
    if (mayFocusNotes()) newNoteButton()?.focus({ preventScroll: true });
  }

  function upsertNoteListItem(note) {
    const index = notesState.list.findIndex((item) => item.slug === note.slug);
    const entry = { ...(index === -1 ? {} : notesState.list[index]), ...note };
    delete entry.content;
    if (index !== -1) notesState.list.splice(index, 1);
    notesState.list.unshift(entry);
    notesState.list.sort((a, b) => (Date.parse(b.updated_at) || 0) - (Date.parse(a.updated_at) || 0));
  }

  // Follows a note to its new file name: docs map, column, active note, DOM and title.
  function moveNoteDoc(doc, oldSlug, newSlug) {
    notesState.docs.delete(oldSlug);
    doc.slug = newSlug;
    notesState.docs.set(newSlug, doc);
    const col = notesState.open.find((item) => item.slug === oldSlug);
    if (col) col.slug = newSlug;
    if (notesState.active === oldSlug) notesState.active = newSlug;
    noteColumnEl(oldSlug)?.setAttribute("data-note-slug", newSlug);
    doc.title = titleFromMarkdown(doc.draft, newSlug);
    saveNoteLayout();
  }

  // -------------------------------------------------------------------------
  // Rendering
  // -------------------------------------------------------------------------
  // Reads the pane width: below one list plus one column the pane switches
  // between the list and a single note; otherwise it shows as many columns as fit.
  function measureNotesLayout({ render = true } = {}) {
    const root = $("notes-layout");
    const width = root?.clientWidth || 0;
    if (!width) return;
    // Whether the pane is compact does not depend on the list being hidden, so hiding it never
    // flips the pane between the list-or-note view and columns; it only makes room for more columns.
    const compact = width < NOTE_LIST_PX + NOTE_MIN_COLUMN_PX + NOTE_COLUMNS_PADDING_PX;
    const columns = width - (isNoteListCollapsed() ? NOTE_RAIL_PX : NOTE_LIST_PX) - NOTE_COLUMNS_PADDING_PX;
    const fit = compact ? 1 : Math.max(1, Math.min(NOTE_MAX_OPEN,
      Math.floor((columns + NOTE_RESIZER_PX) / (NOTE_MIN_COLUMN_PX + NOTE_RESIZER_PX))));
    if (compact === notesState.compact && fit === notesState.fit) return;
    notesState.compact = compact;
    notesState.fit = fit;
    if (render) renderNotes();
  }

  // The open columns shown side by side: a run of at most `fit` that holds the active note.
  function noteWindow() {
    const count = notesState.open.length;
    const fit = notesState.compact ? 1 : Math.max(1, notesState.fit);
    if (count <= fit) return [0, count];
    const active = Math.max(0, notesState.open.findIndex((col) => col.slug === notesState.active));
    const start = Math.max(0, Math.min(count - fit, active, Math.max(notesState.windowStart, active - fit + 1)));
    notesState.windowStart = start;
    return [start, start + fit];
  }

  // -------------------------------------------------------------------------
  // Hiding the note list
  // -------------------------------------------------------------------------
  // Without an explicit choice the list hides while a note is open, so the columns get the width.
  function isNoteListCollapsed() {
    return notesState.listCollapsed ?? notesState.open.length > 0;
  }

  // Applies the list state to the DOM and refits the columns to the width it leaves.
  function syncNoteListCollapsed() {
    const root = $("notes-layout");
    if (!root) return;
    const collapsed = isNoteListCollapsed();
    root.classList.toggle("is-list-collapsed", collapsed);
    $("notes-list-expand")?.setAttribute("aria-expanded", "false");
    $("notes-list-collapse")?.setAttribute("aria-expanded", "true");
    if (!collapsed) closeNoteQuick({ restoreFocus: false });
    measureNotesLayout({ render: false });
  }

  // Shows or hides the note list and remembers the choice for this project. A compact pane
  // already switches between the list and one note, so it has nothing to hide.
  function toggleNoteList(collapsed = !isNoteListCollapsed()) {
    if (!notesState.projectId || notesState.compact) return false;
    const sidebar = $("notes-sidebar");
    const hadFocus = sidebar?.contains(document.activeElement);
    notesState.listCollapsed = collapsed;
    saveNoteLayout();
    renderNotes();
    // Focus that was in the part being hidden moves to the button that brings it back.
    if (hadFocus) $(collapsed ? "notes-list-expand" : "notes-list-collapse")?.focus({ preventScroll: true });
    return true;
  }

  // A quick switcher over note titles, opened from the hidden list's rail.
  function openNoteQuick() {
    const box = $("notes-quick");
    const input = $("notes-quick-input");
    if (!box || !input || !notesState.projectId) return;
    notesState.quick.open = true;
    notesState.quick.index = 0;
    box.hidden = false;
    $("notes-rail-search")?.setAttribute("aria-expanded", "true");
    input.value = "";
    renderNoteQuick();
    input.focus({ preventScroll: true });
    // The list on hand may be filtered by the sidebar search; the switcher wants every note.
    const projectId = notesState.projectId;
    const seq = ++notesState.quick.seq;
    apiJson(notesPath(projectId)).then((data) => {
      if (seq !== notesState.quick.seq || projectId !== notesState.projectId || !notesState.quick.open) return;
      notesState.quick.all = data.notes || [];
      renderNoteQuick();
    }).catch(() => {});
  }

  function closeNoteQuick({ restoreFocus = true } = {}) {
    const box = $("notes-quick");
    if (!box || box.hidden) return;
    const hadFocus = box.contains(document.activeElement);
    box.hidden = true;
    notesState.quick.open = false;
    notesState.quick.all = null;
    notesState.quick.seq++;
    $("notes-rail-search")?.setAttribute("aria-expanded", "false");
    if (restoreFocus && hadFocus) $("notes-rail-search")?.focus({ preventScroll: true });
  }

  // Ranks titles that start with the query first, then any title or file name containing it.
  function noteQuickMatches(query) {
    const source = notesState.quick.all || (notesState.query.trim() ? [] : notesState.list);
    const q = query.trim().toLocaleLowerCase();
    const scored = [];
    for (const item of source) {
      const doc = noteDoc(item.slug);
      const title = (doc?.loaded ? doc.title : item.title) || item.slug;
      const lower = title.toLocaleLowerCase();
      let score = 0;
      if (q) {
        if (lower.startsWith(q)) score = 3;
        else if (lower.includes(q)) score = 2;
        else if (item.slug.includes(q)) score = 1;
        else continue;
      }
      scored.push({ slug: item.slug, title, score });
    }
    // Array.prototype.sort is stable, so equal scores keep the most recently updated first.
    return scored.sort((a, b) => b.score - a.score).slice(0, NOTE_QUICK_LIMIT);
  }

  function renderNoteQuick() {
    const list = $("notes-quick-list");
    const input = $("notes-quick-input");
    if (!list || !input || !notesState.quick.open) return;
    const items = noteQuickMatches(input.value);
    notesState.quick.items = items;
    notesState.quick.index = Math.max(0, Math.min(notesState.quick.index, items.length - 1));
    if (!items.length) {
      list.innerHTML = `<li class="notes-list-empty" role="presentation">${escHtml(tr(notesState.listLoaded || notesState.quick.all ? "notes.noMatches" : "notes.loading"))}</li>`;
      input.removeAttribute("aria-activedescendant");
      return;
    }
    const openSlugs = new Set(notesState.open.map((col) => col.slug));
    list.innerHTML = items.map((item, index) => `<li id="notes-quick-opt-${index}" role="option" class="notes-quick-item${openSlugs.has(item.slug) ? " is-open" : ""}" data-note-slug="${escHtml(item.slug)}" aria-selected="${index === notesState.quick.index}">
        <span class="notes-quick-title" dir="auto">${escHtml(item.title)}</span><span class="notes-quick-slug">${escHtml(item.slug)}.md</span>
      </li>`).join("");
    input.setAttribute("aria-activedescendant", `notes-quick-opt-${notesState.quick.index}`);
    list.querySelector('[aria-selected="true"]')?.scrollIntoView({ block: "nearest" });
  }

  function chooseNoteQuick(slug) {
    if (!slug) return;
    closeNoteQuick({ restoreFocus: false });
    openNoteColumn(slug);
  }

  function wireNoteQuick() {
    const box = $("notes-quick");
    const input = $("notes-quick-input");
    if (!box || !input) return;
    $("notes-list-expand").addEventListener("click", () => toggleNoteList(false));
    $("notes-list-collapse").addEventListener("click", () => toggleNoteList(true));
    $("notes-rail-new").addEventListener("click", () => void createNote());
    $("notes-rail-search").addEventListener("click", () => {
      if (notesState.quick.open) closeNoteQuick();
      else openNoteQuick();
    });
    input.addEventListener("input", () => {
      notesState.quick.index = 0;
      renderNoteQuick();
    });
    input.addEventListener("keydown", (event) => {
      if (event.isComposing || event.keyCode === 229) return;
      const count = notesState.quick.items.length;
      if (event.key === "ArrowDown" || event.key === "ArrowUp") {
        event.preventDefault();
        if (!count) return;
        notesState.quick.index = (notesState.quick.index + (event.key === "ArrowDown" ? 1 : count - 1)) % count;
        renderNoteQuick();
      } else if (event.key === "Enter") {
        event.preventDefault();
        chooseNoteQuick(notesState.quick.items[notesState.quick.index]?.slug);
      } else if (event.key === "Escape") {
        event.preventDefault();
        closeNoteQuick();
      }
    });
    $("notes-quick-list").addEventListener("mousedown", (event) => {
      // Keep focus in the input so the click below is not lost to the focusout that closes the switcher.
      if (event.target.closest(".notes-quick-item")) event.preventDefault();
    });
    $("notes-quick-list").addEventListener("click", (event) => {
      chooseNoteQuick(event.target.closest(".notes-quick-item")?.dataset.noteSlug);
    });
    box.addEventListener("focusout", (event) => {
      const next = event.relatedTarget;
      if (next && (box.contains(next) || next === $("notes-rail-search"))) return;
      closeNoteQuick({ restoreFocus: false });
    });
  }

  function renderNotes() {
    const root = $("notes-layout");
    if (!root) return;
    root.dataset.mobileView = notesState.active ? notesState.mobileView : "list";
    syncNoteListCollapsed();
    root.classList.toggle("is-compact", notesState.compact);
    renderNotesList();
    renderNoteSwitcher();
    renderNoteColumns();
  }

  function renderNotesList() {
    const list = $("notes-list");
    if (!list) return;
    const openSlugs = new Set(notesState.open.map((col) => col.slug));
    if (notesState.listError && !notesState.list.length) {
      list.innerHTML = `<p class="notes-list-empty">${escHtml(tr("notes.loadFailed", { msg: notesState.listError }))}</p>`;
      return;
    }
    if (!notesState.list.length) {
      const key = !notesState.listLoaded ? "" : notesState.query.trim() ? "notes.noMatches" : "notes.empty";
      list.innerHTML = key ? `<p class="notes-list-empty">${escHtml(tr(key))}</p>` : "";
      return;
    }
    list.innerHTML = notesState.list.map((item) => {
      const doc = noteDoc(item.slug);
      const title = doc?.loaded ? doc.title : item.title || item.slug;
      const dirty = noteDirty(doc);
      const isOpen = openSlugs.has(item.slug);
      return `<li><button type="button" class="note-list-item${isOpen ? " is-open" : ""}${item.slug === notesState.active ? " is-active" : ""}" data-note-slug="${escHtml(item.slug)}" aria-current="${isOpen ? "true" : "false"}">
        <span class="note-list-title" dir="auto">${escHtml(title)}${dirty ? `<span class="note-dirty-dot" aria-hidden="true">●</span>` : ""}</span>
        <span class="note-list-meta"><span class="note-list-slug">${escHtml(item.slug)}.md</span><span>${escHtml(formatRelativeTime(item.updated_at))}</span></span>
        ${item.preview ? `<span class="note-list-preview" dir="auto">${escHtml(item.preview)}</span>` : ""}
      </button></li>`;
    }).join("");
  }

  function renderNoteSwitcher() {
    const bar = $("notes-switcher-tabs");
    if (!bar) return;
    bar.innerHTML = notesState.open.map((col) => {
      const active = col.slug === notesState.active;
      return `<button type="button" class="note-switch-chip${active ? " is-active" : ""}" data-note-slug="${escHtml(col.slug)}" aria-pressed="${active}" dir="auto">${escHtml(noteTitle(noteDoc(col.slug), col.slug))}</button>`;
    }).join("");
  }

  function noteColumnEl(slug) {
    return $("notes-columns")?.querySelector(`.note-col[data-note-slug="${slug}"]`) || null;
  }

  // The element that takes the caret: the source textarea or the live editor's content.
  function noteEditor(slug) {
    return noteColumnEl(slug)?.querySelector("textarea.note-editor, .note-live .cm-content") || null;
  }

  function renderNoteColumns() {
    const container = $("notes-columns");
    if (!container) return;
    const wanted = notesState.open.map((col) => col.slug);
    const existing = new Map([...container.querySelectorAll(".note-col")].map((el) => [el.dataset.noteSlug, el]));
    for (const [slug, el] of existing) {
      if (!wanted.includes(slug)) {
        destroyLiveEditors(el);
        el.remove();
        existing.delete(slug);
      }
    }
    container.querySelectorAll(".note-resizer").forEach((el) => el.remove());
    const empty = container.querySelector(".notes-columns-empty");
    if (!wanted.length) {
      $("notes-layout")?.classList.remove("is-windowed");
      if (!empty) {
        container.insertAdjacentHTML("beforeend", `<p class="notes-columns-empty">${escHtml(tr("notes.emptyColumns"))}</p>`);
      }
      return;
    }
    empty?.remove();
    const [start, end] = noteWindow();
    $("notes-layout")?.classList.toggle("is-windowed", end - start < wanted.length);
    let previous = null;
    notesState.open.forEach((col, index) => {
      let el = existing.get(col.slug);
      if (!el) {
        el = buildNoteColumn(col.slug);
      }
      if (index > 0) {
        const resizer = document.createElement("div");
        resizer.className = "note-resizer";
        resizer.setAttribute("role", "separator");
        resizer.setAttribute("aria-orientation", "vertical");
        resizer.setAttribute("aria-label", tr("notes.resize"));
        resizer.tabIndex = 0;
        resizer.dataset.index = String(index);
        resizer.classList.toggle("is-offscreen", index <= start || index >= end);
        if (previous) previous.after(resizer);
        else container.prepend(resizer);
        previous = resizer;
      }
      if (previous) {
        if (previous.nextElementSibling !== el) previous.after(el);
      } else if (container.firstElementChild !== el) {
        container.prepend(el);
      }
      previous = el;
      el.style.flexGrow = String(col.weight);
      el.classList.toggle("is-active", col.slug === notesState.active);
      el.classList.toggle("is-offscreen", index < start || index >= end);
      renderNoteColumn(col.slug);
    });
  }

  function buildNoteColumn(slug) {
    const el = document.createElement("section");
    el.className = "note-col";
    el.dataset.noteSlug = slug;
    el.innerHTML = `
      <header class="note-col-head">
        <button type="button" class="note-col-title" dir="auto"></button>
        <form class="note-rename hidden">
          <input class="text-input note-rename-input" autocomplete="off" spellcheck="false" maxlength="64" data-1p-ignore data-lpignore="true" data-bwignore="true" data-protonpass-ignore="true" data-form-type="other" />
          <span class="note-rename-ext" aria-hidden="true">.md</span>
        </form>
        <span class="note-col-state" role="status"></span>
        <div class="note-col-actions">
          <button type="button" class="note-source-btn" aria-pressed="false"></button>
          <button type="button" class="icon-btn note-rename-btn">${NOTE_RENAME_SVG}</button>
          <button type="button" class="icon-btn note-delete-btn">${NOTE_DELETE_SVG}</button>
          <button type="button" class="icon-btn note-close-btn">${CLOSE_SVG}</button>
        </div>
      </header>
      <div class="fp-conflict note-conflict hidden">
        <div role="alert" class="note-conflict-text"></div>
        <div class="fp-conflict-actions">
          <button type="button" class="btn btn-ghost btn-xs note-reload-btn"></button>
          <button type="button" class="btn btn-ghost btn-xs note-overwrite-btn"></button>
        </div>
      </div>
      <div class="note-col-body"></div>`;
    return el;
  }

  function renderNoteColumn(slug) {
    const el = noteColumnEl(slug);
    const col = notesState.open.find((item) => item.slug === slug);
    if (!el || !col) return;
    const doc = noteDoc(slug);
    const title = noteTitle(doc, slug);
    const titleBtn = el.querySelector(".note-col-title");
    titleBtn.textContent = title;
    titleBtn.title = `${slug}.md`;
    const sourceBtn = el.querySelector(".note-source-btn");
    sourceBtn.textContent = tr("notes.source");
    sourceBtn.title = tr("notes.sourceTitle");
    sourceBtn.setAttribute("aria-pressed", String(col.mode === "source"));
    const label = (key) => tr(key, { title });
    for (const [selector, key] of [[".note-rename-btn", "notes.rename"], [".note-delete-btn", "notes.delete"], [".note-close-btn", "notes.close"]]) {
      const btn = el.querySelector(selector);
      btn.title = label(key);
      btn.setAttribute("aria-label", label(key));
    }
    el.querySelector(".note-rename-input").setAttribute("aria-label", label("notes.renameAria"));
    el.querySelector(".note-reload-btn").textContent = tr("preview.reload");
    renderNoteBody(el, col, doc);
    updateNoteColumnState(doc, el);
  }

  function renderNoteBody(el, col, doc) {
    const body = el.querySelector(".note-col-body");
    if (!doc?.loaded) {
      destroyLiveEditors(body);
      body.innerHTML = doc?.error
        ? `<p class="notes-list-empty">${escHtml(tr("notes.loadFailed", { msg: doc.error }))}</p>`
        : `<p class="notes-list-empty">${escHtml(tr("notes.loading"))}</p>`;
      body.dataset.mode = "";
      return;
    }
    const label = tr("notes.editorAria", { title: doc.title });
    if (col.mode === "source" || liveEditor.failed) {
      let editor = body.querySelector("textarea.note-editor");
      const shown = editorText(doc.draft);
      if (!editor) {
        destroyLiveEditors(body);
        body.innerHTML = `<textarea class="fp-editor note-editor" spellcheck="false" autocomplete="off" data-1p-ignore data-lpignore="true" data-bwignore="true" data-protonpass-ignore="true" data-form-type="other"></textarea>`;
        editor = body.querySelector(".note-editor");
        editor.value = shown;
      } else if (editor.value !== shown) {
        editor.value = shown;
      }
      editor.setAttribute("aria-label", label);
      body.dataset.mode = "source";
      return;
    }
    if (!liveEditor.module) {
      if (body.dataset.mode !== "loading") {
        body.innerHTML = `<p class="notes-list-empty">${escHtml(tr("notes.loading"))}</p>`;
        body.dataset.mode = "loading";
      }
      void loadLiveEditor();
      return;
    }
    let handle = liveHandle(body);
    if (!handle) {
      body.innerHTML = `<div class="note-live"></div>`;
      const wrap = body.querySelector(".note-live");
      const context = { projectId: doc.projectId };
      handle = liveEditor.module.createNoteEditor({
        parent: wrap,
        text: editorText(doc.draft),
        label,
        // The column may have been renamed since, so look the note up when the edit happens.
        onChange: (text) => {
          const ctx = columnContext(wrap);
          if (ctx?.doc?.loaded) noteDraftChanged(ctx.el, ctx.doc, text);
        },
        slashLabel: (id) => tr(`notes.slash.${id}`),
        renderBlock: (md) => renderMarkdown(md, getThreadLookup(), context),
      });
      wrap.noteLive = handle;
    } else {
      handle.setText(editorText(doc.draft));
      handle.setLabel(label);
    }
    body.dataset.mode = "live";
  }

  // The selection in a column's editor, as offsets into the Markdown text.
  function noteSelection(slug) {
    const body = noteColumnEl(slug)?.querySelector(".note-col-body");
    const live = liveHandle(body);
    if (live) return live.getSelection();
    const area = body?.querySelector("textarea.note-editor");
    return area ? { anchor: area.selectionStart, head: area.selectionEnd } : null;
  }

  function selectNoteText(slug, anchor, head = anchor) {
    const body = noteColumnEl(slug)?.querySelector(".note-col-body");
    const live = liveHandle(body);
    if (live) {
      live.select(anchor, head);
      return;
    }
    body?.querySelector("textarea.note-editor")?.setSelectionRange(Math.min(anchor, head), Math.max(anchor, head));
  }

  function updateNoteColumnState(doc, el = doc && noteColumnEl(doc.slug)) {
    // A note from another project, or one no longer open, must not paint a same-named column.
    if (!el || (doc && !noteOwned(doc))) return;
    const badge = el.querySelector(".note-col-state");
    let key = "";
    let kind = "";
    if (doc?.loaded) {
      if (doc.conflict) [key, kind] = ["notes.conflictShort", "conflict"];
      else if (doc.saving) [key, kind] = ["notes.saving", "saving"];
      else if (doc.error) [key, kind] = ["notes.saveFailed", "error"];
      else if (noteDirty(doc)) [key, kind] = ["notes.unsaved", "dirty"];
      else [key, kind] = ["notes.saved", "saved"];
    }
    badge.textContent = key ? tr(key) : "";
    badge.title = badge.textContent;
    badge.dataset.state = kind;
    el.dataset.saveState = kind;
    const banner = el.querySelector(".note-conflict");
    banner.classList.toggle("hidden", !doc?.conflict);
    if (doc?.conflict) {
      const deleted = doc.conflict.deleted;
      el.querySelector(".note-conflict-text").textContent = tr(deleted ? "notes.deletedElsewhere" : "notes.changedElsewhere");
      el.querySelector(".note-reload-btn").classList.toggle("hidden", deleted);
      el.querySelector(".note-overwrite-btn").textContent = tr(deleted ? "notes.restore" : "preview.overwrite");
    }
    for (const btn of el.querySelectorAll(".note-reload-btn, .note-overwrite-btn")) btn.disabled = Boolean(doc?.saving);
    const title = el.querySelector(".note-col-title");
    if (doc?.loaded && title.textContent !== doc.title) title.textContent = doc.title;
  }

  function focusNoteEditor(slug) {
    const target = noteEditor(slug) || noteColumnEl(slug)?.querySelector(".note-col-title");
    target?.focus({ preventScroll: true });
    noteColumnEl(slug)?.scrollIntoView({ block: "nearest", inline: "nearest" });
  }

  // Switches a column between the live editor and Markdown source. The text is
  // the same in both, so the caret keeps its offset.
  function setNoteMode(slug, mode) {
    const col = notesState.open.find((item) => item.slug === slug);
    if (!col || col.mode === mode) return;
    const selection = noteSelection(slug);
    col.mode = mode;
    saveNoteLayout();
    renderNoteColumn(slug);
    focusNoteEditor(slug);
    if (selection) selectNoteText(slug, selection.anchor, selection.head);
  }

  function setActiveNote(slug, { mobileView } = {}) {
    if (notesState.active === slug && !mobileView) return;
    const windowBefore = noteWindow().join();
    notesState.active = slug;
    if (mobileView) notesState.mobileView = mobileView;
    saveNoteLayout();
    $("notes-layout").dataset.mobileView = notesState.active ? notesState.mobileView : "list";
    if (noteWindow().join() !== windowBefore) {
      renderNoteColumns();
    } else {
      for (const el of $("notes-columns").querySelectorAll(".note-col")) {
        el.classList.toggle("is-active", el.dataset.noteSlug === slug);
      }
    }
    renderNoteSwitcher();
    renderNotesList();
  }

  function startRename(el, doc) {
    const form = el.querySelector(".note-rename");
    const input = form.querySelector("input");
    el.querySelector(".note-col-title").classList.add("hidden");
    form.classList.remove("hidden");
    input.value = doc.slug;
    input.focus();
    input.select();
  }

  function endRename(el) {
    el.querySelector(".note-rename").classList.add("hidden");
    el.querySelector(".note-col-title").classList.remove("hidden");
  }

  // -------------------------------------------------------------------------
  // Column resizing
  // -------------------------------------------------------------------------
  function resizeNoteColumns(index, deltaPx) {
    const left = notesState.open[index - 1];
    const right = notesState.open[index];
    const leftEl = left && noteColumnEl(left.slug);
    const rightEl = right && noteColumnEl(right.slug);
    if (!leftEl || !rightEl) return;
    const leftPx = leftEl.getBoundingClientRect().width;
    const rightPx = rightEl.getBoundingClientRect().width;
    const total = leftPx + rightPx;
    if (total <= NOTE_MIN_COLUMN_PX * 2) return;
    const nextLeft = Math.min(total - NOTE_MIN_COLUMN_PX, Math.max(NOTE_MIN_COLUMN_PX, leftPx + deltaPx));
    const weight = left.weight + right.weight;
    left.weight = weight * (nextLeft / total);
    right.weight = weight - left.weight;
    leftEl.style.flexGrow = String(left.weight);
    rightEl.style.flexGrow = String(right.weight);
  }

  function wireNoteResizer(container) {
    container.addEventListener("pointerdown", (event) => {
      const resizer = event.target.closest(".note-resizer");
      if (!resizer || event.button !== 0) return;
      event.preventDefault();
      const index = Number(resizer.dataset.index);
      let lastX = event.clientX;
      resizer.setPointerCapture?.(event.pointerId);
      resizer.classList.add("is-dragging");
      const move = (e) => {
        resizeNoteColumns(index, e.clientX - lastX);
        lastX = e.clientX;
      };
      const end = () => {
        resizer.classList.remove("is-dragging");
        resizer.removeEventListener("pointermove", move);
        resizer.removeEventListener("pointerup", end);
        resizer.removeEventListener("pointercancel", end);
        saveNoteLayout();
      };
      resizer.addEventListener("pointermove", move);
      resizer.addEventListener("pointerup", end);
      resizer.addEventListener("pointercancel", end);
    });
    container.addEventListener("keydown", (event) => {
      const resizer = event.target.closest?.(".note-resizer");
      if (!resizer) return;
      const step = { ArrowLeft: -32, ArrowRight: 32 }[event.key];
      if (!step) return;
      event.preventDefault();
      resizeNoteColumns(Number(resizer.dataset.index), step);
      saveNoteLayout();
    });
  }

  // -------------------------------------------------------------------------
  // Events
  // -------------------------------------------------------------------------
  // Applies an edit from either editor: title, save state, then the autosave.
  function noteDraftChanged(el, doc, text) {
    doc.draft = withLineEndings(text, doc.draft);
    const title = titleFromMarkdown(doc.draft, doc.slug);
    const titleChanged = title !== doc.title;
    doc.title = title;
    doc.error = "";
    updateNoteColumnState(doc, el);
    if (titleChanged) {
      renderNoteSwitcher();
      renderNotesList();
    }
    if (!doc.conflict) scheduleNoteSave(doc);
  }

  function columnContext(target) {
    const el = target.closest?.(".note-col");
    if (!el) return null;
    const slug = el.dataset.noteSlug;
    return { el, slug, doc: noteDoc(slug) };
  }

  function wireNotesEvents() {
    const layout = $("notes-layout");
    if (!layout) return;
    $("notes-new").addEventListener("click", () => void createNote());
    wireNoteQuick();
    $("notes-search").addEventListener("input", (event) => {
      notesState.query = event.target.value;
      clearTimeout(notesState.searchTimer);
      notesState.searchTimer = setTimeout(() => void refreshNotesList(), 200);
    });
    $("notes-list").addEventListener("click", (event) => {
      const item = event.target.closest(".note-list-item");
      if (item) openNoteColumn(item.dataset.noteSlug);
    });
    $("notes-show-list").addEventListener("click", () => {
      notesState.mobileView = "list";
      saveNoteLayout();
      $("notes-layout").dataset.mobileView = "list";
      $("notes-search").focus({ preventScroll: true });
    });
    $("notes-switcher-tabs").addEventListener("click", (event) => {
      const chip = event.target.closest(".note-switch-chip");
      if (!chip) return;
      setActiveNote(chip.dataset.noteSlug, { mobileView: "note" });
      focusNoteEditor(chip.dataset.noteSlug);
    });

    const columns = $("notes-columns");
    wireNoteResizer(columns);
    columns.addEventListener("focusin", (event) => {
      const ctx = columnContext(event.target);
      if (ctx && ctx.slug !== notesState.active) setActiveNote(ctx.slug);
    });
    columns.addEventListener("input", (event) => {
      if (!event.target.matches?.("textarea.note-editor")) return;
      const ctx = columnContext(event.target);
      if (ctx?.doc?.loaded) noteDraftChanged(ctx.el, ctx.doc, event.target.value);
    });
    // Saves when the caret leaves a note. The DOM event, unlike the editor's own focus
    // tracking, fires before a click on Reload or Overwrite runs, so it never races them.
    columns.addEventListener("focusout", (event) => {
      if (!event.target.matches?.("textarea.note-editor, .cm-content")) return;
      const doc = columnContext(event.target)?.doc;
      if (doc && noteDirty(doc)) void saveNote(doc);
    });
    columns.addEventListener("keydown", (event) => {
      if (event.target.closest?.(".note-editor, .note-live") && (event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "s") {
        event.preventDefault();
        const doc = columnContext(event.target)?.doc;
        if (doc) void saveNote(doc);
      }
      if (event.target.classList?.contains("note-rename-input") && event.key === "Escape") {
        event.preventDefault();
        const ctx = columnContext(event.target);
        endRename(ctx.el);
        ctx.el.querySelector(".note-col-title").focus();
      }
    });
    columns.addEventListener("submit", async (event) => {
      if (!event.target.classList.contains("note-rename")) return;
      event.preventDefault();
      const ctx = columnContext(event.target);
      if (!ctx?.doc) return;
      const input = event.target.querySelector("input");
      if (await renameNote(ctx.doc, input.value)) {
        const el = noteColumnEl(ctx.doc.slug) || ctx.el;
        endRename(el);
        if (mayFocusNotes()) el.querySelector(".note-col-title").focus();
      } else if (mayFocusNotes()) {
        input.focus();
      }
    });
    columns.addEventListener("click", (event) => {
      const ctx = columnContext(event.target);
      if (!ctx) return;
      const { el, slug, doc } = ctx;
      const button = event.target.closest("button");
      if (!button) return;
      if (button.matches(".note-source-btn")) {
        const col = notesState.open.find((item) => item.slug === slug);
        if (col) setNoteMode(slug, col.mode === "source" ? "live" : "source");
      }
      else if (button.matches(".note-close-btn")) void closeNoteColumn(slug);
      else if (button.matches(".note-col-title")) focusNoteEditor(slug);
      else if (button.matches(".note-rename-btn") && doc?.loaded) startRename(el, doc);
      else if (button.matches(".note-delete-btn") && doc) void deleteNote(doc);
      else if (button.matches(".note-reload-btn") && doc) void reloadNote(doc);
      else if (button.matches(".note-overwrite-btn") && doc) void saveNote(doc, { force: true });
    });

    window.addEventListener("pagehide", () => flushNotes({ keepalive: true }));
    document.addEventListener("visibilitychange", () => {
      if (document.visibilityState === "hidden") flushNotes({ keepalive: true });
    });
    if (typeof ResizeObserver === "function") new ResizeObserver(() => measureNotesLayout()).observe(layout);
  }

  // WebSocket updates from other tabs, devices or the API.
  function handleNotesEvent(type, data) {
    if (!data || data.project_id !== notesState.projectId) return;
    const pane = $("notes-pane");
    const visible = Boolean(pane && !pane.hidden && !$("notes-layout")?.hidden);
    if (visible) void refreshNotesList();
    else notesState.listLoaded = false;
    const slug = data.old_slug || data.slug;
    const doc = noteDoc(slug);
    if (!doc || (doc.saving && !data.old_slug)) return;
    if (type === "notes.deleted") {
      if (!noteDirty(doc)) {
        removeNoteColumn(slug);
        return;
      }
      doc.conflict = { deleted: true, current: null };
      updateNoteColumnState(doc);
    } else if (data.old_slug && data.old_slug !== data.slug) {
      if (noteDoc(data.slug)) return;
      moveNoteDoc(doc, data.old_slug, data.slug);
      // A save that reached the old name first saw it as deleted; the note only moved.
      if (doc.conflict?.deleted) {
        doc.conflict = null;
        if (noteDirty(doc)) scheduleNoteSave(doc);
      }
      renderNotes();
    } else if (data.version && data.version !== doc.version && !noteDirty(doc) && !doc.conflict) {
      void loadNoteDoc(slug, { reload: true });
    }
  }

  // Focuses the active note's editor, or the new-note button when no note is open.
  function focusNotes() {
    const slug = notesState.active;
    const target = slug && (!notesState.compact || notesState.mobileView === "note")
      ? noteEditor(slug) || noteColumnEl(slug)?.querySelector(".note-col-title")
      : null;
    (target || newNoteButton())?.focus({ preventScroll: true });
  }

  // The visible "new note" control: the list's button, or the rail's while the list is hidden.
  function newNoteButton() {
    return $(isNoteListCollapsed() && !notesState.compact ? "notes-rail-new" : "notes-new");
  }

export {
  ensureNotes, renderNotes, flushNotes, wireNotesEvents, handleNotesEvent, measureNotesLayout, focusNotes,
  titleFromMarkdown, toggleNoteList,
};
