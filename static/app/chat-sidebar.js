import { state, $, tr, WORK_ORB_SVG } from "./state.js";
import { apiJson } from "./format.js";
import { chatModeSelect, chatModeNewChat, chatModeRename, chatModePin, chatModeOpenPromote, chatModeConfirmDelete, chatModeVisibleThreads, chatModeIsPromotable, chatModeTitle } from "./chat-mode.js";

  // The chat list: groups, rows, search and the shared row menu. Everything here reads state.chat only.
  const chatListState = { menuId: "", renamingId: "", searchTimer: 0, searchSeq: 0 };
  const CHAT_PIN_SVG = `<svg class="ico chat-item-pin" viewBox="0 0 24 24" aria-hidden="true"><path d="M12 17v5M9 3h6l-1 6 3 4H7l3-4Z"/></svg>`;
  const CHAT_MORE_SVG = `<svg class="ico" viewBox="0 0 24 24" aria-hidden="true"><circle cx="5" cy="12" r="1.5" fill="currentColor" stroke="none"/><circle cx="12" cy="12" r="1.5" fill="currentColor" stroke="none"/><circle cx="19" cy="12" r="1.5" fill="currentColor" stroke="none"/></svg>`;

  const chatListTime = (thread) => Date.parse(thread.updated_at || thread.created_at || "") || 0;

  // Pure: Pinned first, then Today / Yesterday / Previous 7 days / Older by local calendar day. Empty groups are omitted.
  function groupChatsByRecency(threads, now = new Date()) {
    const dayStart = (offset) => new Date(now.getFullYear(), now.getMonth(), now.getDate() - offset).getTime();
    const bounds = { today: dayStart(0), yesterday: dayStart(1), week: dayStart(7) };
    const groups = { pinned: [], today: [], yesterday: [], week: [], older: [] };
    for (const thread of threads || []) {
      const at = chatListTime(thread);
      if (thread.pinned) groups.pinned.push(thread);
      else if (at >= bounds.today) groups.today.push(thread);
      else if (at >= bounds.yesterday) groups.yesterday.push(thread);
      else if (at >= bounds.week) groups.week.push(thread);
      else groups.older.push(thread);
    }
    groups.pinned.sort((a, b) => (Date.parse(b.pinned_at || "") || chatListTime(b)) - (Date.parse(a.pinned_at || "") || chatListTime(a)));
    for (const key of ["today", "yesterday", "week", "older"]) groups[key].sort((a, b) => chatListTime(b) - chatListTime(a));
    return ["pinned", "today", "yesterday", "week", "older"]
      .filter((key) => groups[key].length)
      .map((key) => ({ key, threads: groups[key] }));
  }

  // Pure: the threads a query keeps. Titles filter at once; message hits come from the server search.
  function chatListFilter(threads, query, hits = null) {
    const needle = String(query || "").trim().toLowerCase();
    if (!needle) return threads;
    return threads.filter((thread) => String(thread.title || "").toLowerCase().includes(needle) || hits?.has(thread.id));
  }

  function chatListTitle(thread) {
    return chatModeTitle(thread);
  }

  function chatListRowSignature(thread, active, snippet) {
    return JSON.stringify([
      thread.id, thread.title, thread.pinned, thread.is_running, active, snippet,
      chatListState.renamingId === thread.id, chatListState.menuId === thread.id, tr("chat.menuMore"),
    ]);
  }

  function chatListCreateRow(thread) {
    const row = document.createElement("div");
    row.className = "chat-item";
    row.setAttribute("role", "listitem");
    row.dataset.chatId = thread.id;
    row.innerHTML = `<button type="button" class="chat-item-main">
        <span class="chat-item-dot status-dot running hidden" role="img">${WORK_ORB_SVG}</span>
        <span class="chat-item-text"><span class="chat-item-title" dir="auto"></span><span class="chat-item-snippet hidden" dir="auto"></span></span>
        ${CHAT_PIN_SVG}
      </button>
      <button type="button" class="chat-item-more" aria-haspopup="menu" aria-expanded="false">${CHAT_MORE_SVG}</button>`;
    return row;
  }

  function chatListSyncRow(row, thread, active, snippet) {
    const sig = chatListRowSignature(thread, active, snippet);
    if (row.dataset.sig === sig) return;
    row.dataset.sig = sig;
    const title = chatListTitle(thread);
    const main = row.querySelector(".chat-item-main");
    const more = row.querySelector(".chat-item-more");
    row.classList.toggle("is-active", active);
    row.classList.toggle("is-pinned", Boolean(thread.pinned));
    row.classList.toggle("is-running", Boolean(thread.is_running));
    main.title = title;
    if (active) main.setAttribute("aria-current", "true");
    else main.removeAttribute("aria-current");
    const dot = row.querySelector(".chat-item-dot");
    dot.classList.toggle("hidden", !thread.is_running);
    const runningLabel = tr("status.running");
    dot.title = runningLabel;
    dot.setAttribute("aria-label", runningLabel);
    const titleEl = row.querySelector(".chat-item-title");
    titleEl.textContent = title;
    const editing = chatListState.renamingId === thread.id;
    main.hidden = more.hidden = editing;
    const input = row.querySelector(".chat-item-rename");
    if (editing && !input) chatListMountRenameInput(row, thread);
    if (!editing) input?.remove();
    const snippetEl = row.querySelector(".chat-item-snippet");
    snippetEl.textContent = snippet || "";
    snippetEl.classList.toggle("hidden", !snippet);
    const moreLabel = `${tr("chat.menuMore")}: ${title}`;
    more.title = moreLabel;
    more.setAttribute("aria-label", moreLabel);
    more.setAttribute("aria-expanded", String(chatListState.menuId === thread.id));
  }

  function chatListMountRenameInput(host, thread) {
    const input = document.createElement("input");
    input.type = "text";
    input.className = "chat-item-rename";
    input.value = chatListTitle(thread);
    input.maxLength = 200;
    input.setAttribute("aria-label", tr("thread.rename"));
    input.setAttribute("dir", "auto");
    let done = false;
    const finish = (save) => {
      if (done) return;
      done = true;
      chatListState.renamingId = "";
      const value = input.value.trim();
      if (save && value && value !== thread.title) void chatModeRename(thread.id, value);
      chatListRender();
    };
    input.addEventListener("keydown", (event) => {
      event.stopPropagation();
      if (event.isComposing || event.keyCode === 229) return;
      if (event.key === "Enter") { event.preventDefault(); finish(true); }
      else if (event.key === "Escape") { event.preventDefault(); finish(false); }
    });
    input.addEventListener("blur", () => finish(true));
    input.addEventListener("click", (event) => event.stopPropagation());
    host.appendChild(input);
    queueMicrotask(() => { input.focus(); input.select(); });
  }

  function chatListRender() {
    const list = $("chat-list");
    if (!list) return;
    const { query, results, activeId } = state.chat;
    if (chatListState.menuId) {
      const item = chatListMenuThread();
      if (item) chatListSyncMenu(item);
      else return chatListCloseMenu();
    }
    const hits = results && results.query === String(query || "").trim() ? results.hits : null;
    const threads = chatListFilter(chatModeVisibleThreads(), query, hits);
    const groups = String(query || "").trim()
      ? (threads.length ? [{ key: "results", threads: threads.slice().sort((a, b) => chatListTime(b) - chatListTime(a)) }] : [])
      : groupChatsByRecency(threads);
    const rows = new Map([...list.querySelectorAll(".chat-item")].map((row) => [row.dataset.chatId, row]));
    const labels = new Map([...list.querySelectorAll(".chat-group-label")].map((label) => [label.dataset.group, label]));
    const nodes = [];
    for (const group of groups) {
      let label = labels.get(group.key);
      if (!label) {
        label = document.createElement("h2");
        label.className = "rail-label chat-group-label";
        label.dataset.group = group.key;
      }
      label.textContent = tr(`chat.group.${group.key}`);
      nodes.push(label);
      for (const thread of group.threads) {
        let row = rows.get(thread.id);
        if (!row) row = chatListCreateRow(thread);
        chatListSyncRow(row, thread, thread.id === activeId, hits?.get(thread.id) || "");
        nodes.push(row);
      }
    }
    const current = [...list.children];
    if (current.length !== nodes.length || current.some((node, index) => node !== nodes[index])) {
      list.replaceChildren(...nodes);
    }
    const empty = $("chat-list-empty");
    if (empty) {
      const searching = Boolean(String(query || "").trim());
      empty.classList.toggle("hidden", nodes.length > 0 || !state.chat.loaded);
      empty.textContent = tr(searching ? "chat.noResults" : "chat.listEmpty");
    }
  }

  function chatListScheduleSearch() {
    clearTimeout(chatListState.searchTimer);
    const seq = ++chatListState.searchSeq;
    const query = String(state.chat.query || "").trim();
    if ([...query].length < 2) {
      state.chat.results = null;
      chatListRender();
      return;
    }
    chatListState.searchTimer = setTimeout(async () => {
      try {
        const res = await apiJson(`/api/chats/search?${new URLSearchParams({ q: query })}`);
        if (seq !== chatListState.searchSeq) return;
        const hits = new Map();
        for (const message of res.messages || []) {
          if (message.thread_id && !hits.has(message.thread_id)) hits.set(message.thread_id, String(message.snippet || "").replace(/\s+/g, " ").trim());
        }
        for (const thread of res.threads || []) if (thread.id && !hits.has(thread.id)) hits.set(thread.id, "");
        state.chat.results = { query, hits };
        chatListRender();
      } catch {
        if (seq === chatListState.searchSeq) {
          state.chat.results = null;
          chatListRender();
        }
      }
    }, 220);
  }

  // ---- shared row menu --------------------------------------------------------------------------------------
  function chatListMenuThread() {
    return state.chat.threads.find((thread) => thread.id === chatListState.menuId) || null;
  }

  function chatListCloseMenu({ restoreFocus = false } = {}) {
    const menu = $("chat-item-menu");
    const id = chatListState.menuId;
    chatListState.menuId = "";
    if (!menu || menu.classList.contains("hidden")) return false;
    menu.classList.add("hidden");
    chatListRender();
    if (restoreFocus && id) document.querySelector(`.chat-item[data-chat-id="${CSS.escape(id)}"] .chat-item-more`)?.focus({ preventScroll: true });
    return true;
  }

  function chatListSyncMenu(thread) {
    const pin = $("chat-menu-pin");
    pin.textContent = tr(thread.pinned ? "chat.unpin" : "chat.pin");
    const promote = $("chat-menu-promote");
    const promotable = chatModeIsPromotable(thread);
    promote.disabled = !promotable;
    promote.title = promotable ? "" : tr("chat.promoteBusy");
    $("chat-menu-delete").disabled = Boolean(thread.is_running);
    $("chat-menu-delete").title = thread.is_running ? tr("chat.busy") : "";
  }

  function chatListOpenMenu(thread, anchor) {
    const menu = $("chat-item-menu");
    if (!menu || !thread) return;
    chatListState.menuId = thread.id;
    chatListSyncMenu(thread);
    menu.classList.remove("hidden");
    const rect = anchor.getBoundingClientRect();
    const width = menu.offsetWidth || 200;
    const height = menu.offsetHeight || 160;
    const left = Math.max(8, Math.min(rect.right - width, window.innerWidth - width - 8));
    const top = rect.bottom + 4 + height > window.innerHeight ? Math.max(8, rect.top - height - 4) : rect.bottom + 4;
    menu.style.left = `${left}px`;
    menu.style.top = `${top}px`;
    chatListRender();
    menu.querySelector("button:not(:disabled)")?.focus({ preventScroll: true });
  }

  function chatListWire() {
    const list = $("chat-list");
    const search = $("chat-search");
    const menu = $("chat-item-menu");
    $("btn-chat-new")?.addEventListener("click", () => void chatModeNewChat({ focus: true }));
    search?.addEventListener("input", () => {
      state.chat.query = search.value;
      list.scrollTop = 0;
      chatListRender();
      chatListScheduleSearch();
    });
    search?.addEventListener("keydown", (event) => {
      if (event.isComposing || event.keyCode === 229) return;
      if (event.key === "Escape" && search.value) {
        event.preventDefault();
        event.stopPropagation();
        search.value = "";
        state.chat.query = "";
        list.scrollTop = 0;
        state.chat.results = null;
        chatListRender();
      } else if (event.key === "Enter") {
        const first = list.querySelector(".chat-item");
        if (first) {
          event.preventDefault();
          void chatModeSelect(first.dataset.chatId, { focus: true, pushHistory: true });
        }
      }
    });
    list?.addEventListener("click", (event) => {
      const row = event.target.closest?.(".chat-item");
      if (!row) return;
      const id = row.dataset.chatId;
      if (event.target.closest(".chat-item-more")) {
        event.stopPropagation();
        if (chatListState.menuId === id) chatListCloseMenu();
        else chatListOpenMenu(state.chat.threads.find((thread) => thread.id === id), row.querySelector(".chat-item-more"));
      } else if (event.target.closest(".chat-item-main") && chatListState.renamingId !== id) {
        void chatModeSelect(id, { focus: true, pushHistory: true });
      }
    });
    list?.addEventListener("contextmenu", (event) => {
      const row = event.target.closest?.(".chat-item");
      if (!row) return;
      event.preventDefault();
      chatListOpenMenu(state.chat.threads.find((thread) => thread.id === row.dataset.chatId), row.querySelector(".chat-item-more"));
    });
    const act = (fn) => () => {
      const thread = chatListMenuThread();
      chatListCloseMenu();
      if (thread) fn(thread);
    };
    $("chat-menu-rename")?.addEventListener("click", act((thread) => {
      chatListState.renamingId = thread.id;
      chatListRender();
    }));
    $("chat-menu-pin")?.addEventListener("click", act((thread) => void chatModePin(thread.id, !thread.pinned)));
    $("chat-menu-promote")?.addEventListener("click", act((thread) => chatModeOpenPromote(thread.id)));
    $("chat-menu-delete")?.addEventListener("click", act((thread) => chatModeConfirmDelete(thread.id)));
    menu?.addEventListener("keydown", (event) => {
      if (event.key === "Escape") {
        event.preventDefault();
        event.stopPropagation();
        chatListCloseMenu({ restoreFocus: true });
      } else if (event.key === "ArrowDown" || event.key === "ArrowUp") {
        const items = [...menu.querySelectorAll("button:not(:disabled)")];
        const index = items.indexOf(document.activeElement);
        event.preventDefault();
        items[(index + (event.key === "ArrowDown" ? 1 : -1) + items.length) % items.length]?.focus({ preventScroll: true });
      }
    });
    document.addEventListener("click", (event) => {
      if (chatListState.menuId && !menu.contains(event.target)) chatListCloseMenu();
    });
    window.addEventListener("resize", () => chatListCloseMenu());
    list?.addEventListener("scroll", () => chatListCloseMenu(), { passive: true });
  }

export {
  groupChatsByRecency, chatListFilter, chatListRender, chatListWire, chatListCloseMenu, chatListState,
};
