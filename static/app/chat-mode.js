import { API, state, $, tr, conversationPanes, shared, desktopConversations, isChatMode, isChatThreadId, findThread, isPreviewableImageFile, wsTiming, WS_DEFAULT_PING_INTERVAL_MS, WS_DEFAULT_PONG_TIMEOUT_MS } from "./state.js";
import { apiJson } from "./format.js";
import { readPreference, writePreference } from "./storage.js";
import { toast } from "./markdown.js";
import { layoutConversations } from "./panes.js";
import { forgetThread, hydratePane, resetConversation, selectThread, writeThreadLocation } from "./navigation.js";
import { setSidebarOpen, closeAllHeaderMenus } from "./shell.js";
import { isSidebarCollapsed, setSidebarCollapsed } from "./sidebar-collapse.js";
import { renderBootState, syncComposerSendButtonMeta, renderChatHeader } from "./chat-header.js";
import { composerRuntime, renderRuntimePicker, renderContextRing, formatRuntimeTriggerLabel, openRuntimePicker, closeRuntimePicker } from "./runtime-picker.js";
import { renderComposerQueue, renderComposerSlashMenu, resizeComposerInput } from "./composer.js";
import { getComposerInputValue, setComposerInputPlaceholder, focusComposerInput } from "./composer-input.js";
import { isThreadRunning, pendingUserRequest, needsUserInput, defaultCoordinator } from "./thread-status.js";
import { applyThreadScopedEvent } from "./ws.js";
import { openModal, closeModal } from "./modals.js";
import { runInitialBootLoad } from "./boot.js";
import { refreshProjects, loadProject } from "./data.js";
import { applyActiveProjectAccent, openAttentionThread, setProjectSwitcherOpen } from "./projects.js";
import { refreshWorkspaceSuggestions } from "./project-settings.js";
import { closeProjectPage } from "./project-page.js";
import { renderAttention } from "./approvals.js";
import { populateDriverSelect, populateModelSelect, populateEffortSelect, resolveProjectRuntimeSelection } from "./runtime-select.js";
import { chatListRender, chatListWire, chatListCloseMenu } from "./chat-sidebar.js";

  // Chat mode: a parallel top-level mode beside the project workspace. It reuses the coordinator pane, keeps its
  // own thread list in state.chat and talks to /api/chats and /ws/chat. Nothing here touches state.threads.
  const CHAT_ROUTE = /^#chat(?:\/(chat_[A-Za-z0-9_-]+))?$/;
  const CHAT_EMPTY_TITLE = "New chat";
  const chatModeToasted = new Set();
  let chatModeNewInFlight = null;
  let chatModeNoticeTimer = 0;
  let chatModeResyncing = false;

  // ---- pure helpers -----------------------------------------------------------------------------------------
  function parseModeHash(hash = typeof location !== "undefined" ? location.hash : "") {
    const match = CHAT_ROUTE.exec(String(hash || ""));
    return match ? { mode: "chat", id: match[1] || "" } : null;
  }

  const chatModeTitle = (thread) => (!thread?.title || thread.title === CHAT_EMPTY_TITLE ? tr("chat.untitled") : thread.title);
  const chatModeHash = (id) => (id ? `#chat/${id}` : "#chat");

  function chatModeNormalize(thread) {
    const usage = thread?.context_usage || {};
    return {
      ...thread,
      kind: "chat",
      context_tokens: usage.context_tokens ?? thread?.context_tokens ?? 0,
      context_window: usage.context_window ?? thread?.context_window ?? 0,
    };
  }

  // The list hides chats nobody has written in, except the one that is open.
  function chatModeVisibleThreads() {
    return state.chat.threads.filter((thread) => thread.message_count > 0 || thread.is_running ||
      thread.id === state.chat.activeId || Boolean(thread.title && thread.title !== CHAT_EMPTY_TITLE));
  }

  function chatModeIsEmpty(thread) {
    return Boolean(thread) && !(thread.message_count > 0) && !(state.messagesByThread[thread.id] || []).length;
  }

  const chatModeCapability = (driver) => state.chat.capabilities?.[driver] || {};

  function chatModeDrivers() {
    const caps = state.chat.capabilities || {};
    return (state.catalog?.drivers || []).filter((driver) => driver.available !== false && caps[driver.id]?.chat_supported === true);
  }

  function chatModeIsPromotable(thread) {
    return Boolean(thread) && !thread.is_running && !(state.queueByThread[thread.id] || []).length;
  }

  const chatModeClientMsgId = () => (typeof crypto !== "undefined" && crypto.randomUUID
    ? crypto.randomUUID()
    : `${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`);

  // Runtime fields that ride along with a message. A running chat refuses a runtime change, so those stay a draft.
  function chatModeRequestPatch(thread, { driver, model, effort, effortSet }) {
    if (isThreadRunning(thread)) return {};
    const patch = {};
    if (driver && driver !== thread.driver) patch.driver = driver;
    if (driver !== thread.driver || (model ?? "") !== (thread.model ?? "")) patch.model = model ?? "";
    if (effortSet && (effort ?? "") !== (thread.effort ?? "")) patch.effort = effort ?? "";
    const wanted = chatModeWebSearchState(thread).on;
    if (wanted !== Boolean(thread.web_search)) patch.web_search = wanted;
    return patch;
  }

  // ---- thread list ------------------------------------------------------------------------------------------
  function chatModeUpsert(thread) {
    if (!thread?.id) return null;
    const next = chatModeNormalize(thread);
    const index = state.chat.threads.findIndex((item) => item.id === next.id);
    if (index < 0) state.chat.threads.unshift(next);
    else if (String(next.updated_at || "") >= String(state.chat.threads[index].updated_at || "")) state.chat.threads[index] = next;
    else return state.chat.threads[index];
    return next;
  }

  function chatModeStoreThread(thread) {
    const stored = chatModeUpsert(thread);
    if (stored) chatModeRefreshViews(stored.id);
    return stored;
  }

  function chatModeRefreshViews(id) {
    chatListRender();
    const pane = conversationPanes.coordinator;
    if (isChatMode() && pane?.activeThreadId === id) renderChatHeader(pane);
  }

  async function chatModeLoadList() {
    try {
      const res = await apiJson("/api/chats");
      state.chat.threads = (res.threads || []).map(chatModeNormalize);
      state.chat.loaded = true;
      state.chat.loadError = false;
    } catch (err) {
      state.chat.loadError = true;
      state.chat.loaded = true;
      toast(tr("error.failed", { msg: err.message }));
    }
    chatListRender();
  }

  async function chatModeLoadCapabilities() {
    if (Object.keys(state.chat.capabilities || {}).length) return;
    try {
      state.chat.capabilities = await apiJson("/api/chat/capabilities");
    } catch {}
  }

  // GET /api/chats/{id} and its first message page, in the shape hydratePane reads.
  async function chatModeReadThread(id) {
    try {
      const [{ thread }, page] = await Promise.all([
        apiJson(`/api/chats/${id}`),
        apiJson(`/api/chats/${id}/messages?include_tool_calls=1`),
      ]);
      return {
        thread: chatModeNormalize(thread),
        messages: page.messages || [],
        previous_message_id: page.previous_message_id || "",
        has_more: Boolean(page.has_more),
        queue: state.queueByThread[id] || [],
      };
    } catch (err) {
      if (err.status === 404) chatModeRemove(id);
      throw err;
    }
  }

  function chatModeForget(id) {
    state.chat.threads = state.chat.threads.filter((thread) => thread.id !== id);
    forgetThread(id);
    if (state.chat.activeId === id) state.chat.activeId = "";
    if (readPreference("last_chat_id") === id) writePreference("last_chat_id", null);
  }

  // A chat gone from the server: drop it and, if it was open, open the next one.
  function chatModeRemove(id) {
    const wasActive = state.chat.activeId === id;
    chatModeForget(id);
    chatListRender();
    const promoting = state.chat.promoteId === id && $("cp-submit").disabled;
    if (wasActive && isChatMode() && !promoting) void chatModeOpenNext();
  }

  async function chatModeOpenNext() {
    const next = chatModeVisibleThreads().filter((thread) => thread.message_count > 0).sort((a, b) =>
      String(b.updated_at || "").localeCompare(String(a.updated_at || "")))[0];
    if (next) await chatModeSelect(next.id, { replace: true });
    else await chatModeNewChat({ replace: true });
  }

  // ---- routing ----------------------------------------------------------------------------------------------
  function chatModeWriteLocation(id, { pushHistory = false, replace = false } = {}) {
    const hash = chatModeHash(id);
    if (location.hash === hash && history.state?.terraceMode === "chat") return;
    const url = new URL(location.href);
    url.hash = hash;
    const entry = { ...history.state, terraceMode: "chat", terraceChatId: id };
    if (pushHistory && !replace) history.pushState(entry, "", url);
    else history.replaceState(entry, "", url);
  }

  function chatModeWriteProjectsLocation(pushHistory) {
    const url = new URL(location.href);
    url.hash = "";
    const entry = { ...history.state, terraceMode: "projects", terraceChatId: null };
    if (pushHistory) history.pushState(entry, "", url);
    else history.replaceState(entry, "", url);
  }

  // Where Chat mode starts: an explicit #chat route, else the saved mode. Deep links to a project always win.
  function chatModeInitialRoute() {
    const route = parseModeHash();
    const url = new URL(location.href);
    if (location.hash.startsWith("#thread/") || url.searchParams.has("project")) return null;
    if (route) return route;
    return readPreference("mode") === "chat" ? { mode: "chat", id: "" } : null;
  }

  // ---- mode switching ---------------------------------------------------------------------------------------
  function chatModeRenderSwitch() {
    const chat = isChatMode();
    $("btn-mode-projects")?.setAttribute("aria-pressed", String(!chat));
    $("btn-mode-chat")?.setAttribute("aria-pressed", String(chat));
  }

  function chatModeFlip(mode) {
    const chat = mode === "chat";
    state.appMode = mode;
    document.documentElement.dataset.appMode = mode;
    writePreference("mode", mode);
    applyActiveProjectAccent();
    closeAllHeaderMenus();
    chatListCloseMenu();
    if (state.projectPageOpen) closeProjectPage({ restoreFocus: false });
    for (const id of ["modal-tasks", "modal-quickjump"]) {
      if (!$(id)?.classList.contains("hidden")) closeModal(id);
    }
    setProjectSwitcherOpen(false);
    const { coordinator, worker } = conversationPanes;
    for (const pane of [coordinator, worker]) closeRuntimePicker(pane);
    state.workerMaximized = false;
    resetConversation(worker);
    resetConversation(coordinator);
    shared.focusedPaneName = "coordinator";
    if (!chat) {
      clearTimeout(state.chat.wsTimer);
      chatModeResetHeader(coordinator);
      setSidebarOpen(false);
    }
    layoutConversations();
    chatModeRenderSwitch();
    renderModeAttention();
    renderChatHeader(coordinator);
  }

  // A project-side navigation (a thread link, Tasks, Recents, an approval) leaves Chat mode first.
  function ensureProjectsMode() {
    if (!isChatMode()) return;
    state.chat.deferredBoot = false;
    chatModeFlip("projects");
  }

  async function chatModeEnter({ chatId = "", pushHistory = true, newChat = false, focus = false } = {}) {
    const wasChat = isChatMode();
    if (!wasChat) {
      const { coordinator, worker } = conversationPanes;
      state.chat.memo = {
        coordinatorId: coordinator.activeThreadId, workerId: worker.activeThreadId, focused: shared.focusedPaneName,
      };
      chatModeFlip("chat");
    }
    chatModeConnectWs();
    await Promise.all([
      chatModeLoadCapabilities(),
      (!state.chat.loaded || state.chat.loadError || !wasChat) && chatModeLoadList(),
    ]);
    if (!isChatMode()) return;
    if (state.chat.loadError) {
      chatModeRerender();
      return;
    }
    if (newChat) return chatModeNewChat({ pushHistory, focus });
    const known = (id) => id && state.chat.threads.some((thread) => thread.id === id);
    let id = known(chatId) ? chatId : "";
    if (!id && known(readPreference("last_chat_id"))) id = readPreference("last_chat_id");
    if (!id) id = chatModeVisibleThreads().find((thread) => thread.message_count > 0)?.id || "";
    if (!id) return chatModeNewChat({ pushHistory: pushHistory && !wasChat, replace: wasChat || !pushHistory, focus });
    return chatModeSelect(id, { pushHistory: pushHistory && !wasChat, replace: wasChat || !pushHistory, focus });
  }

  async function chatModeLeave({ pushHistory = true } = {}) {
    if (!isChatMode()) return;
    const memo = state.chat.memo;
    const deferred = state.chat.deferredBoot;
    chatModeFlip("projects");
    if (deferred) {
      // Booted straight into Chat: the project workspace has never loaded. Boot it now.
      state.chat.deferredBoot = false;
      chatModeWriteProjectsLocation(pushHistory);
      await runInitialBootLoad();
      return;
    }
    if (!state.activeProjectId) {
      chatModeWriteProjectsLocation(pushHistory);
      layoutConversations();
      renderChatHeader(conversationPanes.coordinator);
      return;
    }
    if (!state.projects.some((p) => p.id === state.activeProjectId)) {
      chatModeWriteProjectsLocation(pushHistory);
      return runInitialBootLoad();
    }
    if (state.chat.projectStale) {
      state.chat.projectStale = false;
      await loadProject(state.activeProjectId, true, {
        threadId: memo?.workerId || memo?.coordinatorId || "", historyWorkerId: memo?.workerId || null, pushHistory,
      });
      return;
    }
    const exists = (id) => id && state.threads.some((thread) => thread.id === id);
    const coordinatorId = exists(memo?.coordinatorId) ? memo.coordinatorId : defaultCoordinator(state.threads)?.id;
    const workerId = exists(memo?.workerId) && (desktopConversations?.matches || memo.focused === "worker") ? memo.workerId : null;
    const target = memo?.focused === "worker" && workerId ? workerId : coordinatorId;
    if (!target) {
      chatModeWriteProjectsLocation(pushHistory);
      layoutConversations();
      renderChatHeader(conversationPanes.coordinator);
      return;
    }
    await selectThread(target, { pushHistory, allowCached: true, refresh: false, keepWorker: true });
    if (workerId && target !== workerId && !conversationPanes.worker.activeThreadId) {
      await hydratePane(conversationPanes.worker, workerId, { refresh: false });
      layoutConversations();
      writeThreadLocation(target, false);
    }
  }

  // Popstate and hashchange: a #chat route opens Chat, anything else while in Chat returns to Projects.
  async function chatModeOpenFromLocation(route) {
    await chatModeEnter({ chatId: route.id, pushHistory: false });
  }

  async function chatModeBootEnter(route) {
    state.appMode = "chat";
    writePreference("mode", "chat");
    document.documentElement.dataset.appMode = "chat";
    state.chat.deferredBoot = true;
    chatModeRenderSwitch();
    await chatModeEnter({ chatId: route.id, pushHistory: false });
  }

  // ---- selection and actions --------------------------------------------------------------------------------
  async function chatModeSelect(id, { pushHistory = false, replace = false, focus = false } = {}) {
    if (!id || !isChatMode()) return;
    if (!findThread(id)) {
      await chatModeLoadList();
      if (!findThread(id)) {
        toast(tr("thread.notFoundToast"));
        return chatModeOpenNext();
      }
    }
    if (!isChatMode()) return;
    const pane = conversationPanes.coordinator;
    if (id !== state.chat.activeId) chatModeNotice("");
    state.chat.activeId = id;
    writePreference("last_chat_id", id);
    chatModeWriteLocation(id, { pushHistory, replace });
    closeAllHeaderMenus();
    if (window.matchMedia?.("(max-width: 760px)")?.matches) setSidebarOpen(false);
    chatListRender();
    await hydratePane(pane, id, { refresh: true });
    if (focus && isChatMode() && pane.activeThreadId === id) focusComposerInput(pane.el("composer-input"), { preventScroll: true });
  }

  function chatModeEmptyChat() {
    return state.chat.threads.find((thread) => !(thread.message_count > 0) && !thread.is_running &&
      !(state.messagesByThread[thread.id] || []).length) || null;
  }

  async function chatModeNewChat({ pushHistory = true, replace = false, focus = true } = {}) {
    if (!isChatMode()) {
      await chatModeEnter({ newChat: true, focus });
      return;
    }
    if (chatModeNewInFlight) return chatModeNewInFlight;
    if (!state.chat.loaded || state.chat.loadError) return chatModeEnter({ newChat: true, focus });
    if (state.chat.query) {
      $("chat-search").value = "";
      $("chat-search").dispatchEvent(new Event("input"));
    }
    chatModeNewInFlight = Promise.resolve().then(async () => {
      try {
        let thread = chatModeEmptyChat();
        if (!thread) {
          // /api/chat/capabilities can arrive before /api/meta supplies the model catalog.
          const capabilities = Object.values(state.chat.capabilities);
          if (capabilities.length && !capabilities.some((cap) => cap.chat_supported)) {
            chatModeRerender();
            toast(tr("chat.driverUnsupported"));
            return;
          }
          const active = findThread(state.chat.activeId);
          const runtime = active ? { driver: active.driver, model: active.model, effort: active.effort } : {};
          let res;
          try {
            res = await apiJson("/api/chats", { method: "POST", body: JSON.stringify(runtime) });
          } catch (err) {
            if (!active || !err.status || err.status >= 500) throw err;
            res = await apiJson("/api/chats", { method: "POST", body: JSON.stringify({}) });
          }
          thread = chatModeUpsert(res.thread);
        }
        await chatModeSelect(thread.id, { pushHistory: pushHistory && !replace, replace, focus });
      } catch (err) {
        chatModeRerender();
        toast(tr("error.failed", { msg: err.message }));
      } finally {
        chatModeNewInFlight = null;
      }
    });
    return chatModeNewInFlight;
  }

  async function chatModePatch(id, body) {
    try {
      const { thread } = await apiJson(`/api/chats/${id}`, { method: "PATCH", body: JSON.stringify(body) });
      return chatModeStoreThread(thread);
    } catch (err) {
      toast(err.status === 409 ? tr("chat.busy") : tr("error.failed", { msg: err.message }));
      return null;
    }
  }

  const chatModeRename = (id, title) => chatModePatch(id, { title });
  const chatModePin = (id, pinned) => chatModePatch(id, { pinned });

  function chatModeRenameActive(pane) {
    const thread = findThread(pane.activeThreadId);
    const titleEl = pane.el("active-thread-title");
    if (!thread || !titleEl || titleEl.querySelector("input")) return;
    const input = document.createElement("input");
    input.type = "text";
    input.className = "chat-title-input";
    input.value = thread.title || "";
    input.maxLength = 200;
    input.setAttribute("aria-label", tr("thread.rename"));
    input.setAttribute("dir", "auto");
    let done = false;
    const finish = (save) => {
      if (done) return;
      done = true;
      const value = input.value.trim();
      titleEl.replaceChildren();
      renderChatHeader(pane);
      if (save && value && value !== thread.title) void chatModeRename(thread.id, value);
    };
    input.addEventListener("keydown", (event) => {
      event.stopPropagation();
      if (event.isComposing || event.keyCode === 229) return;
      if (event.key === "Enter") { event.preventDefault(); finish(true); }
      else if (event.key === "Escape") { event.preventDefault(); finish(false); }
    });
    input.addEventListener("blur", () => finish(true));
    titleEl.replaceChildren(input);
    input.focus();
    input.select();
  }

  function chatModeConfirmDelete(id) {
    const thread = findThread(id);
    if (!thread) return;
    state.chat.deleteId = id;
    $("chat-delete-name").textContent = chatModeTitle(thread);
    openModal("modal-chat-delete");
    $("chat-delete-confirm").focus();
  }

  async function chatModeDeleteConfirmed() {
    const id = state.chat.deleteId;
    state.chat.deleteId = "";
    closeModal("modal-chat-delete");
    if (!id) return;
    try {
      await apiJson(`/api/chats/${id}`, { method: "DELETE" });
      // The chat.deleted event normally gets here first; make the removal idempotent.
      if (findThread(id)) chatModeRemove(id);
    } catch (err) {
      if (err.status === 404) chatModeRemove(id);
      else toast(err.status === 409 ? tr("chat.busy") : tr("error.failed", { msg: err.message }));
    }
  }

  // ---- notices, images, web search --------------------------------------------------------------------------
  function chatModeNotice(text) {
    const el = conversationPanes.coordinator?.el("chat-composer-notice");
    if (!el) return;
    clearTimeout(chatModeNoticeTimer);
    el.textContent = text || "";
    el.classList.toggle("hidden", !text);
    if (text) chatModeNoticeTimer = setTimeout(() => chatModeNotice(""), 7000);
  }

  const chatModeDriverName = (id) => ({ agy: "Agy", codex: "Codex", claude: "Claude", pi: "Pi" })[id] || id;

  function chatModeImagesAllowed(pane, files) {
    const thread = findThread(pane?.activeThreadId);
    if (!thread || !files.some((file) => isPreviewableImageFile(file, file.name))) return true;
    const { driver } = composerRuntime(thread);
    const capability = state.chat.capabilities?.[driver];
    if (!capability || capability.supports_images) return true;
    chatModeNotice(tr("chat.imagesUnsupported", { driver: chatModeDriverName(driver) }));
    return false;
  }

  function chatModeWebSearchState(thread) {
    const runtime = composerRuntime(thread);
    const supported = chatModeCapability(runtime.driver).supports_web_search === true;
    const draft = state.composerOptionsByThread[thread.id]?.webSearch;
    const on = supported && (typeof draft === "boolean" ? draft : Boolean(thread.web_search));
    return { supported, on, driver: runtime.driver };
  }

  function chatModeRenderWebSearch(pane, thread) {
    const pill = pane.el("btn-chat-websearch");
    if (!pill) return;
    const { supported, on, driver } = chatModeWebSearchState(thread);
    // The runtime caption is a button into the composer's runtime picker.
    const runtime = composerRuntime(thread);
    const caption = formatRuntimeTriggerLabel(runtime.driver, runtime.model, runtime.effort, thread).label;
    const meta = pane.el("active-thread-meta");
    const metaKey = `chat:${caption}:${tr("chat.runtimeCaption")}`;
    if (meta.dataset.metaKey !== metaKey) {
      meta.dataset.metaKey = metaKey;
      meta.classList.remove("worker-repo-meta");
      const button = document.createElement("button");
      button.type = "button";
      button.className = "chat-runtime-caption";
      button.setAttribute("aria-haspopup", "dialog");
      button.title = tr("chat.runtimeCaption");
      button.textContent = caption;
      meta.replaceChildren(button);
    }
    pill.classList.remove("hidden");
    pill.setAttribute("aria-pressed", String(on));
    pill.setAttribute("aria-disabled", String(!supported));
    pill.classList.toggle("is-unsupported", !supported);
    const label = supported ? tr("chat.webSearch.title") : tr("chat.webSearch.unsupported", { driver: chatModeDriverName(driver) });
    pill.title = label;
    pill.setAttribute("aria-label", `${tr("chat.webSearch")}: ${label}`);
  }

  async function chatModeToggleWebSearch(pane) {
    const thread = findThread(pane.activeThreadId);
    if (!thread) return;
    const { supported, on } = chatModeWebSearchState(thread);
    if (!supported) {
      chatModeNotice(pane.el("btn-chat-websearch").title);
      return;
    }
    const next = !on;
    if (isThreadRunning(thread) || state.composerOptionsByThread[thread.id]) {
      const draft = state.composerOptionsByThread[thread.id] || {};
      state.composerOptionsByThread[thread.id] = { ...draft, webSearch: next };
      chatModeRenderWebSearch(pane, thread);
      renderRuntimePicker(pane, thread);
      return;
    }
    const saved = await chatModePatch(thread.id, { web_search: next });
    if (!saved) {
      // A 409 (running) or 422 (unsupported) leaves the old value; show what the server holds.
      chatModeRerender();
    }
  }

  // ---- header -----------------------------------------------------------------------------------------------
  const CHAT_HIDDEN_MENU_ITEMS = [
    "btn-menu-open-file", "btn-open-diff", "btn-browse-worktree", "btn-cleanup-worktree", "btn-fork-coordinator",
    "btn-edit-handle", "btn-reset-session", "btn-resolve-thread",
  ];

  function chatModeResetHeader(pane) {
    pane?.el("btn-chat-websearch")?.classList.add("hidden");
    pane?.el("chat-welcome")?.classList.add("hidden");
    pane?.el("btn-chat-promote")?.classList.add("hidden");
    pane?.el("btn-chat-delete")?.classList.add("hidden");
    if (pane?.root?.dataset) delete pane.root.dataset.chatEmpty;
    delete pane.el("active-thread-title").dataset.chatTitle;
    const meta = pane?.el("active-thread-meta");
    if (meta) {
      delete meta.dataset.metaKey;
      meta.replaceChildren();
    }
    pane?.el("btn-steer")?.classList.remove("hidden");
    chatModeNotice("");
  }

  function chatModeRenderHeader(pane, thread) {
    if (pane !== conversationPanes.coordinator) return;
    const welcome = pane.el("chat-welcome");
    const messages = pane.el("messages-container");
    const composer = pane.el("composer-wrap");
    const titleEl = pane.el("active-thread-title");
    pane.el("empty-state").classList.add("hidden");
    pane.el("btn-resolve-thread")?.classList.add("hidden");
    if (!thread) {
      renderBootState(pane, state.chat.loaded ? "chat" : "loading");
      welcome.classList.toggle("hidden", !state.chat.loaded);
      const heading = welcome.querySelector(".chat-welcome-title");
      heading.textContent = tr(state.chat.loadError ? "boot.loadFailed" : !chatModeDrivers().length ? "chat.driverUnsupported" : "chat.welcome.title");
      messages.classList.add("hidden");
      composer.classList.add("hidden");
      pane.el("btn-header-more").classList.add("hidden");
      titleEl.textContent = tr("chat.untitled");
      return;
    }
    renderBootState(pane, "chat");
    const empty = chatModeIsEmpty(thread);
    if (empty) welcome.querySelector(".chat-welcome-title").textContent = tr("chat.welcome.title");
    pane.root.dataset.chatEmpty = empty ? "1" : "";
    welcome.classList.toggle("hidden", !empty);
    messages.classList.toggle("hidden", empty);
    composer.classList.remove("hidden");
    renderAttention(pane, thread);
    const running = isThreadRunning(thread);
    titleEl.dataset.chatTitle = "1";
    if (!titleEl.querySelector("input")) {
      delete titleEl.dataset.i18n;
      titleEl.textContent = chatModeTitle(thread);
      titleEl.title = titleEl.textContent;
    }
    const more = pane.el("btn-header-more");
    more.classList.remove("hidden");
    for (const id of CHAT_HIDDEN_MENU_ITEMS) pane.el(id)?.classList.add("hidden");
    pane.el("btn-rename-thread").classList.remove("hidden");
    const promote = pane.el("btn-chat-promote");
    const promotable = chatModeIsPromotable(thread);
    promote.classList.remove("hidden");
    promote.disabled = !promotable;
    promote.title = promotable ? "" : tr("chat.promoteBusy");
    const compact = pane.el("btn-compact-session");
    compact.classList.remove("hidden");
    compact.disabled = running || !(thread.message_count > 0);
    const exportLink = pane.el("btn-export-md");
    exportLink.href = API(`/api/chats/${thread.id}/export`);
    exportLink.classList.remove("hidden");
    const remove = pane.el("btn-chat-delete");
    remove.classList.remove("hidden");
    remove.disabled = running;
    remove.title = running ? tr("chat.busy") : "";

    const input = pane.el("composer-input");
    const placeholderKey = running ? "chat.composer.queue" : "chat.composer.placeholder";
    setComposerInputPlaceholder(input, tr(placeholderKey), placeholderKey);
    if (!getComposerInputValue(input)) resizeComposerInput(pane);
    renderRuntimePicker(pane, thread);
    renderContextRing(pane, thread);
    pane.el("composer-box").classList.toggle("is-running", running);
    pane.el("btn-stop").classList.toggle("is-waiting", false);
    pane.el("btn-stop").classList.toggle("hidden", !running);
    pane.el("btn-steer").classList.add("hidden");
    syncComposerSendButtonMeta(pane, thread);
    renderComposerQueue(pane);
    renderComposerSlashMenu(pane);
  }

  function chatModeRerender() {
    const pane = conversationPanes.coordinator;
    if (pane && isChatMode()) renderChatHeader(pane);
    chatListRender();
  }

  function chatModeApplyLanguage() {
    renderModeAttention();
    chatListRender();
    if (isChatMode()) renderChatHeader(conversationPanes.coordinator);
    if (!$("modal-chat-promote").classList.contains("hidden")) chatModeWorkspaceFields();
  }

  // ---- Needs-You attention while in Chat --------------------------------------------------------------------
  function renderModeAttention(needsYou = state.projects.reduce((sum, p) => sum + Math.max(0, Number(p.needs_input_count) || 0), 0)) {
    const count = Math.max(0, Number(needsYou) || 0);
    const chat = isChatMode();
    const dot = $("mode-projects-attention");
    const button = $("btn-mode-projects");
    if (dot) dot.classList.toggle("hidden", !(chat && count > 0));
    if (button) {
      const label = count > 0 && chat ? `${tr("mode.projects")} · ${tr("attention.count", { n: count })}` : tr("mode.projects");
      button.title = label;
      button.setAttribute("aria-label", label);
    }
    const hamburger = conversationPanes.coordinator?.el("btn-toggle-sidebar");
    if (hamburger?.dataset) {
      if (chat && count > 0) hamburger.dataset.attention = "1";
      else delete hamburger.dataset.attention;
    }
  }

  // One toast per new request on a project, only while Chat is open. "Open" goes to Projects and opens the thread.
  function chatModeNotifyAttention(thread) {
    if (!isChatMode() || isChatThreadId(thread?.id)) return;
    const request = pendingUserRequest(thread);
    if (!request || !needsUserInput(thread)) return;
    const key = `${request.id}/${request.source_message_id || ""}`;
    if (chatModeToasted.has(key)) return;
    if (chatModeToasted.size >= 256) chatModeToasted.delete(chatModeToasted.values().next().value);
    chatModeToasted.add(key);
    const el = document.createElement("div");
    el.className = "toast toast-interactive";
    const text = document.createElement("span");
    text.textContent = tr("chat.attention.toast");
    const open = document.createElement("button");
    open.type = "button";
    open.className = "toast-action-btn";
    open.textContent = tr("chat.attention.open");
    open.addEventListener("click", () => {
      el.remove();
      void openAttentionThread(thread).catch((err) => toast(tr("error.failed", { msg: err.message })));
    });
    el.append(text, open);
    $("toast-container")?.appendChild(el);
    setTimeout(() => el.remove(), 9000);
  }

  // ---- /ws/chat ---------------------------------------------------------------------------------------------
  function chatModeConnectWs() {
    const chat = state.chat;
    if (!isChatMode() || (chat.ws && chat.ws.readyState <= 1)) return;
    clearInterval(chat.wsPingTimer);
    clearTimeout(chat.wsPongTimer);
    chat.wsPongTimer = null;
    clearTimeout(chat.wsTimer);
    const proto = location.protocol === "https:" ? "wss://" : "ws://";
    const cursor = chat.wsEpoch ? `?${new URLSearchParams({ epoch: chat.wsEpoch, after_seq: String(chat.wsSeq) })}` : "";
    const ws = new WebSocket(`${proto}${location.host}${API("/ws/chat")}${cursor}`);
    chat.ws = ws;
    const reconnecting = chat.wsEverOpened;
    ws.onopen = () => {
      if (chat.ws !== ws) return;
      chat.wsEverOpened = true;
      chat.wsRetryMs = 1000;
      chat.wsPingTimer = setInterval(chatModeVerifyLiveness, wsTiming("pingIntervalMs", WS_DEFAULT_PING_INTERVAL_MS));
      if (reconnecting && isChatMode()) void chatModeResync();
    };
    ws.onclose = () => {
      if (chat.ws !== ws) return;
      clearInterval(chat.wsPingTimer);
      clearTimeout(chat.wsPongTimer);
      chat.wsPongTimer = null;
      chat.ws = null;
      if (!isChatMode()) return;
      const delay = chat.wsRetryMs;
      chat.wsRetryMs = Math.min(chat.wsRetryMs * 1.6, 10000);
      chat.wsTimer = setTimeout(chatModeConnectWs, delay);
    };
    ws.onerror = () => { try { ws.close(); } catch {} };
    ws.onmessage = (event) => {
      if (chat.ws !== ws) return;
      clearTimeout(chat.wsPongTimer);
      chat.wsPongTimer = null;
      if (event.data === "pong") return;
      let frame;
      try { frame = JSON.parse(event.data); } catch { return; }
      const { type, data, epoch, seq } = frame;
      if (type === "pong") return;
      if (type === "ws.hello") {
        const changed = Boolean(chat.wsEpoch && data?.epoch && chat.wsEpoch !== data.epoch);
        if (data?.epoch) chat.wsEpoch = data.epoch;
        const latest = Number.isSafeInteger(data?.latest_seq) ? data.latest_seq : 0;
        const replayed = Number.isSafeInteger(data?.replayed) ? data.replayed : 0;
        chat.wsSeq = changed || data?.resync_required || chat.wsSeq > latest ? latest : Math.max(chat.wsSeq, latest - replayed);
        if (changed || data?.resync_required) void chatModeResync();
        return;
      }
      if (epoch === chat.wsEpoch && Number.isSafeInteger(seq)) {
        if (seq <= chat.wsSeq) return;
        const gap = seq > chat.wsSeq + 1;
        chat.wsSeq = seq;
        if (gap) void chatModeResync();
      }
      if (data) routeChatEvent(type, data);
    };
  }

  function routeChatEvent(type, data) {
    if (data?.kind !== "chat" || data.project_id || !isChatThreadId(data.thread_id)) return;
    if (type === "chat.created" || type === "chat.updated") {
      if (data.thread?.id !== data.thread_id || data.thread.kind !== "chat") return;
      const previous = findThread(data.thread.id);
      const stored = chatModeStoreThread(data.thread);
      const pane = conversationPanes.coordinator;
      // A finished turn can leave a streaming row behind when the final event was missed.
      if (stored && previous && isChatMode() && pane.activeThreadId === stored.id && !isThreadRunning(stored) &&
          (state.messagesByThread[stored.id] || []).some((m) => m.status === "streaming" && !m._optimistic && m.created_at)) {
        void hydratePane(pane, stored.id);
      }
    } else if (type === "chat.deleted") {
      if (data.thread_id) chatModeRemove(data.thread_id);
    } else if (type === "message.error" && !data.message) {
      if (data.error) toast(tr("error.failed", { msg: data.error }));
    } else if (type === "message.error") {
      applyThreadScopedEvent("message.done", data);
    } else if (type.startsWith("message.") || type.startsWith("queue.")) {
      applyThreadScopedEvent(type, data);
      if (type === "queue.updated") chatModeRefreshViews(data.thread_id);
    }
  }

  async function chatModeResync() {
    if (chatModeResyncing) return;
    chatModeResyncing = true;
    try {
      await chatModeLoadList();
      const pane = conversationPanes.coordinator;
      if (!isChatMode() || state.chat.loadError || !pane.activeThreadId) return;
      if (!findThread(pane.activeThreadId)) chatModeRemove(pane.activeThreadId);
      else await hydratePane(pane, pane.activeThreadId, { refresh: true });
    } finally {
      chatModeResyncing = false;
    }
  }

  function chatModeVerifyLiveness() {
    const chat = state.chat;
    const ws = chat.ws;
    if (!ws || ws.readyState > WebSocket.OPEN) return chatModeConnectWs();
    if (ws.readyState !== WebSocket.OPEN || chat.wsPongTimer) return;
    const reconnect = () => {
      if (chat.ws !== ws) return;
      ws.close();
      chatModeConnectWs();
    };
    try {
      ws.send("ping");
      chat.wsPongTimer = setTimeout(reconnect, wsTiming("pongTimeoutMs", WS_DEFAULT_PONG_TIMEOUT_MS));
    } catch {
      reconnect();
    }
  }

  // ---- Promote to project -----------------------------------------------------------------------------------
  function chatModePromoteRuntimeFields(thread) {
    const driverEl = $("cp-driver");
    const available = (state.catalog?.drivers || []).some((d) => d.id === thread.driver && d.available !== false);
    const driver = available ? thread.driver : (state.catalog?.defaults?.coordinator?.driver || state.catalog?.drivers?.find((d) => d.available !== false)?.id || "");
    populateDriverSelect(driverEl, driver);
    const model = driver === thread.driver ? thread.model : "";
    populateModelSelect($("cp-model"), driver, model, { resolveVariant: true });
    populateEffortSelect($("cp-effort"), driver, driver === thread.driver ? thread.effort : "", $("cp-model").value, { disableWhenEmpty: true });
  }

  function chatModeWorkspaceFields() {
    const create = $("cp-create").checked;
    const path = $("cp-path");
    const root = state.workspaceRoot;
    $("cp-git").disabled = !create;
    path.required = !create;
    path.dataset.i18nPlaceholder = create ? "chat.promote.pathPlaceholder" : "project.workspacePlaceholder";
    path.placeholder = tr(path.dataset.i18nPlaceholder);
    const label = $("cp-path-label");
    label.dataset.i18n = create ? "chat.promote.path" : "chat.promote.existingPath";
    label.textContent = tr(label.dataset.i18n);
    $("cp-path-hint").textContent = !create ? tr("chat.promote.existing")
      : root ? tr("chat.promote.pathHintRoot", { root }) : tr("chat.promote.pathHint");
    $("cp-path-options").replaceChildren(...state.workspaceSuggestions.map(({ name, path }) => new Option(name, path)));
  }

  function chatModeOpenPromote(id) {
    const thread = findThread(id);
    if (!thread) return;
    if (!chatModeIsPromotable(thread)) {
      toast(tr("chat.promoteBusy"));
      return;
    }
    state.chat.promoteId = id;
    $("cp-name").value = chatModeTitle(thread).slice(0, 120);
    $("cp-path").value = "";
    $("cp-create").checked = true;
    $("cp-git").checked = true;
    $("cp-desc").value = "";
    $("cp-delete").checked = false;
    $("cp-error").hidden = true;
    $("cp-error").textContent = "";
    $("cp-submit").disabled = false;
    $("cp-submit").removeAttribute("aria-busy");
    chatModePromoteRuntimeFields(thread);
    chatModeWorkspaceFields();
    void refreshWorkspaceSuggestions().then(() => {
      if (state.chat.promoteId === id) chatModeWorkspaceFields();
    });
    openModal("modal-chat-promote");
    $("cp-name").focus();
    $("cp-name").select();
  }

  async function chatModeSubmitPromote(event) {
    event.preventDefault();
    const id = state.chat.promoteId;
    const thread = findThread(id);
    const submit = $("cp-submit");
    if (!thread || submit.disabled) return;
    if (!chatModeIsPromotable(thread)) {
      $("cp-error").textContent = tr("chat.promoteBusy");
      $("cp-error").hidden = false;
      return;
    }
    const name = $("cp-name").value.trim();
    if (!name) return;
    const create = $("cp-create").checked;
    const runtime = resolveProjectRuntimeSelection($("cp-driver"), $("cp-model"), $("cp-effort"));
    const body = {
      name,
      workspace_path: $("cp-path").value.trim(),
      create_workspace: create,
      init_git: create && $("cp-git").checked,
      description: $("cp-desc").value.trim(),
      coordinator_driver: runtime.driver,
      coordinator_model: runtime.model,
      coordinator_effort: runtime.effort,
      delete_chat: $("cp-delete").checked,
    };
    submit.disabled = true;
    submit.setAttribute("aria-busy", "true");
    const error = $("cp-error");
    error.hidden = true;
    try {
      const result = await apiJson(`/api/chats/${id}/promote`, { method: "POST", body: JSON.stringify(body) });
      closeModal("modal-chat-promote");
      state.chat.promoteId = "";
      if (body.delete_chat && findThread(id)) chatModeForget(id);
      toast(tr("chat.promote.done", { name: result.project?.name || name }));
      await chatModeOpenPromoted(result).catch((err) => toast(tr("error.failed", { msg: err.message })));
    } catch (err) {
      submit.disabled = false;
      submit.removeAttribute("aria-busy");
      // 409: the chat started a turn or has queued messages; 422: the form is invalid.
      error.textContent = err.status === 409 ? tr("chat.promoteBusy") : err.message;
      error.hidden = false;
    }
  }

  async function chatModeOpenPromoted(result) {
    const projectId = result.project?.id;
    chatModeFlip("projects");
    state.chat.deferredBoot = false;
    setSidebarOpen(false);
    await refreshProjects().catch(() => {});
    if (projectId) {
      await loadProject(projectId, true, { threadId: result.coordinator?.id || "", pushHistory: true });
    }
  }

  // ---- wiring -----------------------------------------------------------------------------------------------
  function chatModeWire() {
    const pane = conversationPanes.coordinator;
    $("btn-mode-projects")?.addEventListener("click", () => {
      if (isChatMode()) void chatModeLeave({ pushHistory: true });
    });
    $("btn-mode-chat")?.addEventListener("click", () => {
      if (!isChatMode()) void chatModeEnter({ pushHistory: true, focus: true });
    });
    chatListWire();
    pane.el("btn-chat-websearch")?.addEventListener("click", () => void chatModeToggleWebSearch(pane));
    pane.el("btn-chat-promote")?.addEventListener("click", () => chatModeOpenPromote(pane.activeThreadId));
    pane.el("btn-chat-delete")?.addEventListener("click", () => chatModeConfirmDelete(pane.activeThreadId));
    pane.el("active-thread-meta")?.addEventListener("click", (event) => {
      if (event.target.closest?.(".chat-runtime-caption")) {
        event.stopPropagation();
        closeAllHeaderMenus();
        openRuntimePicker(pane);
      }
    });
    pane.el("active-thread-title")?.addEventListener("dblclick", () => {
      if (isChatMode()) chatModeRenameActive(pane);
    });
    $("chat-promote-form")?.addEventListener("submit", chatModeSubmitPromote);
    $("chat-delete-form")?.addEventListener("submit", (event) => {
      event.preventDefault();
      void chatModeDeleteConfirmed();
    });
    $("cp-driver")?.addEventListener("change", () => {
      populateModelSelect($("cp-model"), $("cp-driver").value, "", { resolveVariant: true });
      populateEffortSelect($("cp-effort"), $("cp-driver").value, "", $("cp-model").value, { disableWhenEmpty: true });
    });
    $("cp-model")?.addEventListener("change", () => {
      populateEffortSelect($("cp-effort"), $("cp-driver").value, $("cp-effort").value, $("cp-model").value, { disableWhenEmpty: true });
    });
    $("cp-create")?.addEventListener("change", chatModeWorkspaceFields);
    $("cp-path")?.addEventListener("input", () => {
      if (state.workspaceSuggestions.some((ws) => ws.path === $("cp-path").value)) {
        $("cp-create").checked = false;
        chatModeWorkspaceFields();
      }
    });
    chatModeRenderSwitch();
  }

  // Ctrl/Cmd+K in Chat searches chats, opening the sidebar first where it is folded or a phone drawer.
  function chatModeFocusSearch() {
    if (!isChatMode()) return false;
    if (window.matchMedia?.("(max-width: 760px)")?.matches) setSidebarOpen(true);
    else if (isSidebarCollapsed()) setSidebarCollapsed(false);
    const input = $("chat-search");
    input?.focus();
    input?.select();
    return true;
  }

  function chatModeShortcutNewChat() {
    void chatModeNewChat({ focus: true });
  }

export {
  parseModeHash, chatModeHash, chatModeTitle, chatModeNormalize, chatModeVisibleThreads, chatModeIsEmpty, chatModeDrivers,
  chatModeIsPromotable, chatModeClientMsgId, chatModeRequestPatch, chatModeStoreThread,
  chatModeReadThread, chatModeInitialRoute, chatModeBootEnter, chatModeOpenFromLocation, ensureProjectsMode,
  chatModeEnter, chatModeLeave, chatModeSelect, chatModeNewChat, chatModeRename, chatModePin,
  chatModeRenameActive, chatModeConfirmDelete, chatModeNotice, chatModeImagesAllowed, chatModeRenderHeader,
  chatModeResetHeader, chatModeRerender, chatModeApplyLanguage, renderModeAttention, chatModeNotifyAttention,
  chatModeConnectWs, routeChatEvent, chatModeResync, chatModeVerifyLiveness, chatModeOpenPromote,
  chatModeWire, chatModeFocusSearch, chatModeShortcutNewChat, chatModeLoadCapabilities,
  chatModeRenderWebSearch, chatModeWebSearchState,
};
