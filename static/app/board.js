import { state, $, tr } from "./state.js";
import { apiJson, formatRelativeTime } from "./format.js";
import { renderMarkdown, getThreadLookup } from "./markdown.js";
import { handleMarkdownAction } from "./message-element.js";
import { jumpToThread } from "./navigation.js";
import { closeModal } from "./modals.js";

  // One draft per project, shared by both surfaces. Do not persist shared
  // content in the browser or put it in a cached project snapshot.
  const boards = new Map();

  function boardVisible() {
    return (state.projectPageOpen && state.projectPageTab === "board") ||
      (!$("notes-pane")?.hidden && !$("board-dock")?.hidden);
  }

  function boardDirty(doc) {
    return doc.editing && (doc.text !== doc.base.content || doc.title !== doc.base.title);
  }

  function boardURL(doc) {
    return `/api/projects/${encodeURIComponent(doc.id)}/board`;
  }

  function ensureBoard() {
    const id = state.activeProjectId;
    if (!id) return;
    for (const [key, doc] of boards) {
      if (key === id) continue;
      doc.load?.abort();
      if (!boardDirty(doc) && !doc.saving) boards.delete(key);
    }
    if (!boards.has(id)) boards.set(id, { id });
    const doc = boards.get(id);
    renderBoard(doc);
    void loadBoard(doc);
  }

  function refreshVisibleBoard() {
    if (boardVisible()) ensureBoard();
  }

  function acceptBoard(doc, board) {
    doc.base = board;
    doc.title = board.title;
    doc.text = board.content;
    doc.error = "";
    if (doc.remote?.version <= board.version) doc.remote = null;
  }

  async function loadBoard(doc, discard = false) {
    if (doc.saving) return;
    doc.load?.abort();
    const request = new AbortController();
    doc.load = request;
    doc.error = "";
    const draft = [doc.title, doc.text];
    try {
      const { board } = await apiJson(boardURL(doc), { signal: request.signal });
      if (request.signal.aborted || board.version < doc.base?.version || board.version < doc.remote?.version) return;
      // An edit can start even after a clean refresh has been requested.
      if (boardDirty(doc) && !(discard && draft[0] === doc.title && draft[1] === doc.text)) {
        if (board.version > doc.base.version) doc.remote = board;
      } else {
        acceptBoard(doc, board);
        if (discard) doc.editing = false;
      }
    } catch (err) {
      if (request.signal.aborted || err.name === "AbortError") return;
      doc.error = tr("board.loadError");
    } finally {
      if (doc.load === request) doc.load = null;
    }
    renderBoard(doc);
  }

  function handleBoardEvent(data) {
    if (data.project_id !== state.activeProjectId || data.scope_kind !== "project" || !boardVisible()) return;
    const doc = boards.get(data.project_id);
    if (!doc || data.version <= (doc.remote?.version ?? doc.base?.version ?? 0)) return;
    doc.remote = data;
    renderBoard(doc);
    if (!boardDirty(doc) && !doc.saving) void loadBoard(doc);
  }

  function boardSize(doc) {
    return new TextEncoder().encode(doc.text).length;
  }

  async function saveBoard(doc, force = false) {
    if (doc.saving || !boardDirty(doc) || (doc.remote && !force) || boardSize(doc) > doc.base.max_bytes) return;
    doc.load?.abort();
    doc.saving = true;
    doc.error = "";
    renderBoard(doc);
    try {
      const body = { content: doc.text, expected_version: doc.base.version };
      if (doc.title !== doc.base.title) body.title = doc.title;
      if (force) body.force = true;
      const { board } = await apiJson(boardURL(doc), { method: "PUT", body: JSON.stringify(body) });
      acceptBoard(doc, board);
      doc.editing = false;
    } catch (error) {
      const latest = error.data?.board;
      if (error.status === 409 && latest) {
        if (!doc.remote || latest.version > doc.remote.version) doc.remote = latest;
      } else {
        doc.error = tr("board.saveError");
      }
    } finally {
      doc.saving = false;
      renderBoard(doc);
      if (doc.remote && !boardDirty(doc)) void loadBoard(doc);
    }
  }

  async function boardAction(root, action) {
    const doc = boards.get(state.activeProjectId);
    if (!doc || doc.saving || root.dataset.project !== doc.id) return;
    if (action === "retry") return loadBoard(doc);
    if (action === "save" || action === "overwrite") return saveBoard(doc, action === "overwrite");
    if (action === "copy") {
      const { title, text } = doc;
      try {
        await navigator.clipboard.writeText(title === doc.base.title ? text : `# ${title}\n\n${text}`);
      } catch {
        doc.error = tr("board.copyError");
        renderBoard(doc);
        return;
      }
      if (title !== doc.title || text !== doc.text) return;
    }
    if (action === "reload" || action === "copy") return loadBoard(doc, true);
    if (action === "cancel") {
      doc.editing = false;
      acceptBoard(doc, doc.base);
      if (doc.remote) void loadBoard(doc);
    }
    if (action === "edit") doc.editing = true;
    renderBoard(doc);
    root.querySelector(doc.editing ? "textarea" : ".board-edit").focus();
  }

  function renderBoard(doc = boards.get(state.activeProjectId)) {
    if (!doc || doc.id !== state.activeProjectId || boards.get(doc.id) !== doc) return;
    for (const root of [$("board-page"), $("board-dock")]) {
      if (!root) continue;
      const find = (selector) => root.querySelector(selector);
      root.dataset.project = doc.id;
      const base = doc.base;
      const editing = Boolean(doc.editing);
      const conflict = Boolean(doc.remote && boardDirty(doc) && !doc.saving);
      find(".board-main").hidden = !base;
      find(".board-error").hidden = Boolean(base && !doc.error);
      find(".board-error span").textContent = doc.error || tr("board.loading");
      find(".board-retry").hidden = !doc.error;
      if (!base) continue;
      const current = doc.remote || base;
      find(".board-name").textContent = base.title;
      find(".board-name").hidden = editing;
      find(".board-version").textContent = "v" + current.version;
      find(".board-author").textContent = base.updated_at
        ? tr("board.by", { time: formatRelativeTime(base.updated_at), name: base.updated_by_label })
        : tr("board.shared");
      find(".board-author").title = base.updated_at;
      find(".board-edit").hidden = editing;
      find(".board-save").hidden = find(".board-cancel").hidden = !editing || conflict;
      const size = editing ? boardSize(doc) : base.size_bytes;
      const over = size > base.max_bytes;
      const amount = size && size < 1024 ? `${size} B` : Number((size / 1024).toFixed(2));
      find(".board-count").textContent = `${amount} / 64 KiB`;
      find(".board-count").title = tr("board.bytes", { n: size });
      find(".board-count").classList.toggle("is-over", over);
      find(".board-save").disabled = over || !boardDirty(doc) || doc.saving || !!doc.remote;
      find(".board-overwrite").disabled = over;
      find(".board-cancel").disabled = doc.saving;
      find(".board-conflict").hidden = !conflict;
      if (conflict) find(".board-conflict span").textContent = tr("board.conflict", {
        version: current.version, name: current.updated_by_label,
      });
      const title = find("input");
      const editor = find("textarea");
      const preview = find(".board-preview");
      editor.hidden = title.hidden = !editing;
      preview.hidden = editing;
      if (editing) {
        editor.readOnly = title.readOnly = Boolean(doc.saving);
        if (editor.value !== doc.text) editor.value = doc.text;
        if (title.value !== doc.title) title.value = doc.title;
      } else if (preview.board !== base || !base.content.trim()) {
        preview.board = base;
        preview.mediaContext = { projectId: doc.id, threadId: state.activeThreadId };
        if (base.content.trim()) preview.innerHTML = renderMarkdown(base.content, getThreadLookup(), preview.mediaContext);
        else preview.textContent = tr("board.empty");
        preview.classList.toggle("is-empty", !base.content.trim());
      }
    }
  }

  function wireBoard() {
    for (const root of [$("board-page"), $("board-dock")]) {
      root.append($("board-template").content.cloneNode(true));
      // The preview replaces its Markdown on every live refresh. Keep its
      // handlers on the container and resolve files in the rendered workspace.
      const preview = root.querySelector(".board-preview");
      const onAction = (event) => {
        if (preview.mediaContext?.projectId === state.activeProjectId) {
          handleMarkdownAction(event, preview.mediaContext);
        }
      };
      preview.addEventListener("click", onAction);
      preview.addEventListener("keydown", onAction);
      root.addEventListener("click", (e) => {
        const action = e.target.closest("[data-board-action]")?.dataset.boardAction;
        if (action) void boardAction(root, action);
        const link = e.target.closest("[data-jump-thread]");
        if (!link || e.ctrlKey || e.metaKey || e.altKey || e.shiftKey) return;
        e.preventDefault();
        if (jumpToThread(link.dataset.jumpThread, { pushHistory: true }) && state.projectPageOpen) closeModal("project-page");
      });
      root.addEventListener("input", (e) => {
        const doc = boards.get(state.activeProjectId);
        if (!doc?.editing || doc.id !== root.dataset.project) return;
        if (e.target.matches("textarea")) doc.text = e.target.value;
        else if (e.target.matches("input")) doc.title = e.target.value;
        doc.error = "";
        renderBoard(doc);
        if (!boardDirty(doc) && doc.remote) void loadBoard(doc);
      });
      root.addEventListener("keydown", (e) => {
        if ((e.ctrlKey || e.metaKey) && !e.altKey && !e.isComposing && e.key.toLowerCase() === "s") {
          e.preventDefault();
          void boardAction(root, "save");
        }
      });
    }
    window.addEventListener("beforeunload", (e) => {
      if (![...boards.values()].some(boardDirty)) return;
      e.preventDefault();
      e.returnValue = true;
    });
  }

export { wireBoard, ensureBoard, renderBoard, refreshVisibleBoard, handleBoardEvent };
