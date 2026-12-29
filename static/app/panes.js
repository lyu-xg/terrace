import { syncVoicePane } from "./voice.js";
import { syncWebPushPresence } from "./push.js";
import {
  state, $, escHtml, i18n, tr, desktopConversations, conversationPanes, hasSplitView, isPaneVisible,
  isDiffModalOpen, shared, isChatMode,
} from "./state.js";
import { threadIndicatorStatus, threadStatusDot, displayThreadTitle } from "./thread-status.js";
import { scheduleBootSnapshotSave } from "./storage.js";
import { renderLoadStatus } from "./loading.js";
import { renderChangesBranchReview } from "./branch-review.js";
import { partitionWorkerThreads, renderSidebarThreads, getActiveThread } from "./sidebar-threads.js";
import { renderAttention } from "./approvals.js";
import {
  markVisibleThreadRead, clearMessageJump, landAtReadDivider, captureConversationPosition,
  restoreConversationPosition, keepReadingPosition,
} from "./timeline.js";
import { syncDiffScopeUI, closeProjectPage, refreshDiff } from "./project-page.js";
import { closeWorkerConversation, selectThread } from "./navigation.js";
import { openProjectModal } from "./project-settings.js";
import { openNewThreadModal } from "./thread-modals.js";
import { resizeComposerInput, wireConversationViewport, renderComposerSlashMenu } from "./composer.js";
import { closeRuntimePicker } from "./runtime-picker.js";
import { closeWorkerGitMenu, wireWorkerGitBar } from "./git-bar.js";
import { resumeConfirmedMessageSend } from "./send.js";
import { closeAllHeaderMenus, setSidebarOpen } from "./shell.js";
import {
  wireComposer, wirePaneAttention, wirePaneActions, wirePaneNavigation, wirePanePlan,
} from "./pane-wiring.js";
import { runInitialBootLoad, preview } from "./boot.js";
import {
  syncNotesPaneProject, notesPanePlacement, applyNotesPanePlacement, applyNotesWidth, notesTrackWidth,
  persistConversationRatio, wireNotesPane,
} from "./notes-pane.js";


  function applyNoAutofillAttrs(el) {
    if (!el) return el;
    el.setAttribute("autocomplete", "off");
    if (String(el.tagName || "").toUpperCase() !== "FORM") {
      el.setAttribute("data-1p-ignore", "");
      el.setAttribute("data-lpignore", "true");
      el.setAttribute("data-bwignore", "true");
      el.setAttribute("data-protonpass-ignore", "true");
      el.setAttribute("data-form-type", "other");
    }
    return el;
  }

  function createConversationPane(root) {
    const elements = new Map([...root.querySelectorAll("[id]")].map((node) => [node.id, node]));
    return {
      root,
      el: (id) => elements.get(id),
      elements,
      activeThreadId: null,
      selectSeq: 0,
      cachedMessages: null,
      cachedHasMore: false,
      pendingOlderAutoLoad: false,
      lastRenderedSignature: "",
      readVisit: { ready: false },
      stickToBottom: true,
      lastMessageScrollTop: 0,
      readingWidth: 0,
      readingSample: null,
      readingSampleTimer: 0,
      pendingPeerMedia: null,
      messageScrollInputUntil: 0,
      pendingMessageSend: null,
      messageJumpTarget: null,
      messageJumpKind: "bottom",
      messageJumpTimer: null,
      messageSearch: null,
      scrollByThread: new Map(),
      hiddenScroll: null,
      runtimePicker: null,
      workerGitMenuOpen: false,
      slashMenuKey: "",
      slashMenuScope: "",
      slashMatches: [],
      slashIndex: 0,
    };
  }

  function wireConversationPanes() {
    const primary = $("coordinator-pane");
    const worker = primary.cloneNode(true);
    worker.id = "worker-pane";
    worker.setAttribute("role", "region");
    worker.hidden = true;
    const workerHeaderLeft = worker.querySelector(".chat-header-left");
    workerHeaderLeft.insertBefore($("worker-pane-left-actions").content.cloneNode(true), workerHeaderLeft.querySelector("#active-project-title"));
    worker.querySelector(".chat-header-right").append($("worker-pane-actions").content.cloneNode(true));
    const workerMenu = worker.querySelector("#header-actions-menu");
    workerMenu.insertBefore($("worker-pane-menu-actions").content.cloneNode(true), workerMenu.querySelector("#btn-cleanup-worktree"));
    primary.querySelector("#worker-plan").remove();
    // Chat-only controls live in the coordinator pane; Chat mode never opens the worker pane.
    for (const id of ["btn-chat-promote", "btn-chat-delete", "chat-welcome", "chat-composer-notice"]) {
      worker.querySelector(`#${id}`)?.remove();
    }
    primary.querySelector("#worker-git-bar").remove();
    worker.querySelector("#boot-loading-state")?.remove();
    primary.parentNode.insertBefore(worker, $("conversation-splitter").nextSibling);
    conversationPanes.coordinator = createConversationPane(primary);
    conversationPanes.worker = createConversationPane(worker);
    layoutConversations();

    conversationPanes.coordinator.el("btn-boot-retry")?.addEventListener("click", () => {
      void runInitialBootLoad();
    });

    for (const pane of Object.values(conversationPanes)) {
      const focus = (event) => {
        if (!event.target.closest?.(".chat-header-tools, .header-more-wrap, .worker-pane-controls, .notes-toggle-btn")) focusConversation(pane);
      };
      pane.root.addEventListener("focusin", focus);
      pane.root.addEventListener("pointerdown", focus);
      wirePaneNavigation(pane);
      wirePaneActions(pane);
      wirePaneAttention(pane);
      wirePanePlan(pane);
      wireWorkerGitBar(pane);
      wireComposer(pane);
      pane.el("btn-empty-new-project").addEventListener("click", () => openProjectModal());
      pane.el("btn-browse-worktree").addEventListener("click", () => {
        const thread = getActiveThread(pane);
        if (!thread) return;
        focusConversation(pane);
        preview.openPicker({
          threadId: thread.id,
          workspace: thread.checkout_path || thread.workdir || state.activeProject?.workspace_path,
          returnFocus: pane.el("btn-header-more"),
        });
      });
    }

    wireWorkerPaneHeaderControls();
    $("btn-close-worker-pane").addEventListener("click", () => closeWorkerConversation({ navigate: true, focus: true, rememberClosed: true }));
    desktopConversations?.addEventListener("change", () => {
      layoutConversations();
      renderSidebarThreads();
      if (isDiffModalOpen()) syncDiffScopeUI();
    });
    wireConversationViewport();
    wireConversationSplitter();
    wireNotesPane();
  }

  function syncWorkerMaximizeButton() {
    const btn = $("btn-maximize-worker-pane");
    if (!btn) return;
    const maximized = Boolean(state.workerMaximized);
    const key = maximized ? "header.restoreWorker" : "header.maximizeWorker";
    const label = tr(key);
    btn.dataset.i18n = key;
    btn.dataset.i18nTitle = key;
    btn.dataset.i18nAria = key;
    btn.textContent = label;
    btn.setAttribute("aria-pressed", String(maximized));
    btn.title = label;
    btn.setAttribute("aria-label", label);
  }

  function setWorkerMaximized(maximized, { focus = false } = {}) {
    const next = Boolean(maximized && conversationPanes.worker?.activeThreadId && desktopConversations?.matches);
    if (state.workerMaximized === next) return;
    state.workerMaximized = next;
    setWorkerThreadsOpen(false);
    closeAllHeaderMenus();
    if (next) shared.focusedPaneName = "worker";
    layoutConversations();
    renderSidebarThreads();
    if (focus) conversationPanes.worker?.el("btn-header-more")?.focus({ preventScroll: true });
  }

  function setWorkerThreadsOpen(open, restoreFocus = false) {
    const trigger = $("btn-worker-threads");
    const popover = $("worker-threads-popover");
    if (!trigger || !popover) return;
    const next = Boolean(open && conversationPanes.worker?.activeThreadId && desktopConversations?.matches);
    const wasOpen = !popover.classList.contains("hidden");
    if (next) {
      closeAllHeaderMenus();
      renderWorkerThreadsList();
    }
    popover.classList.toggle("hidden", !next);
    trigger.setAttribute("aria-expanded", String(next));
    if (!next && wasOpen && restoreFocus) trigger.focus({ preventScroll: true });
  }

  function renderWorkerThreadsList() {
    const list = $("worker-threads-list");
    if (!list) return;
    const { active, resolved } = partitionWorkerThreads(state.threads, getActiveThread(conversationPanes.coordinator));
    const currentId = conversationPanes.worker?.activeThreadId;
    const lang = i18n?.getLang() || "";
    const listKey = JSON.stringify([
      lang,
      currentId || "",
      active.map((t) => [t.id, threadIndicatorStatus(t), t.title, t.unread_count, t.branch_name, t.driver, t.model]),
      resolved.map((t) => [t.id, t.status, t.title, t.branch_name, t.driver, t.model]),
    ]);
    if (list.dataset.listKey === listKey) return;
    list.dataset.listKey = listKey;
    const prevScrollTop = list.scrollTop;
    const focusedThreadId = list.contains(document.activeElement)
      ? document.activeElement.closest(".worker-thread-option[data-thread-id]")?.dataset.threadId
      : null;
    if (!active.length && !resolved.length) {
      list.innerHTML = `<div class="picker-empty">${escHtml(tr("sidebar.noActiveThreads"))}</div>`;
      return;
    }
    const buildOption = (t) => {
      const isCurrent = t.id === currentId;
      const isRes = t.status === "resolved";
      const showUnread = t.unread_count > 0 && !isRes;
      const meta = [t.branch_name, t.driver, t.model].filter(Boolean).join(" · ");
      return `<button type="button" class="worker-thread-option${isCurrent ? " active" : ""}${isRes ? " is-resolved" : ""}" role="listitem" data-thread-id="${escHtml(t.id)}"${isCurrent ? ' aria-current="true"' : ""}>
        <span class="thread-row-top">
          ${threadStatusDot(threadIndicatorStatus(t), t.role)}
          <span class="thread-name">${escHtml(displayThreadTitle(t))}</span>
          ${showUnread ? `<span class="unread-badge">${t.unread_count}</span>` : ""}
          ${isCurrent ? `<svg class="ico worker-thread-check" viewBox="0 0 24 24" aria-hidden="true"><path d="M20 6 9 17l-5-5"/></svg>` : ""}
        </span>
        <span class="thread-row-meta"><span class="thread-model-tag" title="${escHtml(meta)}">${escHtml(meta)}</span></span>
      </button>`;
    };
    const sections = [];
    for (const t of active) sections.push(buildOption(t));
    if (resolved.length) {
      sections.push(`<div class="worker-threads-divider">${escHtml(tr("sidebar.resolvedCount", { n: resolved.length }))}</div>`);
      for (const t of resolved) sections.push(buildOption(t));
    }
    list.innerHTML = sections.join("");
    if (prevScrollTop > 0) list.scrollTop = prevScrollTop;
    if (focusedThreadId) {
      const restored = list.querySelector(`.worker-thread-option[data-thread-id="${CSS.escape(focusedThreadId)}"]`)
        || list.querySelector(".worker-thread-option.active")
        || list.querySelector(".worker-thread-option");
      restored?.focus({ preventScroll: true });
    }
  }

  function wireWorkerPaneHeaderControls() {
    const trigger = $("btn-worker-threads");
    const popover = $("worker-threads-popover");
    const list = $("worker-threads-list");
    trigger.addEventListener("click", (e) => {
      e.stopPropagation();
      const open = popover.classList.contains("hidden");
      setWorkerThreadsOpen(open, true);
      if (open) {
        const current = list.querySelector(".worker-thread-option.active") || list.querySelector(".worker-thread-option");
        current?.focus({ preventScroll: true });
      }
    });
    $("btn-worker-popover-new").addEventListener("click", () => {
      setWorkerThreadsOpen(false);
      void openNewThreadModal();
    });
    $("btn-worker-open-sidebar")?.addEventListener("click", () => {
      setWorkerThreadsOpen(false);
      setSidebarOpen(true);
    });
    $("btn-worker-new-thread").addEventListener("click", () => {
      setWorkerThreadsOpen(false);
      void openNewThreadModal();
    });
    $("btn-maximize-worker-pane").addEventListener("click", () => {
      setWorkerMaximized(!state.workerMaximized, { focus: true });
    });
    list.addEventListener("click", (e) => {
      const option = e.target.closest(".worker-thread-option[data-thread-id]");
      if (!option) return;
      setWorkerThreadsOpen(false);
      void selectThread(option.dataset.threadId, { pushHistory: true });
    });
    popover.addEventListener("keydown", (e) => {
      if (e.isComposing) return;
      const options = [...list.querySelectorAll(".worker-thread-option")];
      if (!options.length) return;
      if (e.key === "ArrowDown" || e.key === "ArrowUp") {
        e.preventDefault();
        const index = options.indexOf(document.activeElement);
        const step = e.key === "ArrowDown" ? 1 : -1;
        const next = index < 0 ? (step > 0 ? 0 : options.length - 1) : (index + step + options.length) % options.length;
        options[next].focus({ preventScroll: true });
      }
    });
    document.addEventListener("click", (e) => {
      if (!popover.classList.contains("hidden") && !popover.contains(e.target) && !trigger.contains(e.target)) {
        setWorkerThreadsOpen(false);
      }
    });
  }

  function isWorkerOnlyElementId(id) {
    return id.startsWith("worker-plan") ||
      id.startsWith("worker-git-bar") ||
      id.startsWith("worker-threads") ||
      id.startsWith("btn-worker-") ||
      id === "btn-close-worker-pane" ||
      id === "btn-maximize-worker-pane";
  }

  function paneElementIds(pane, mappedId) {
    const oldIds = new Map([...pane.elements].map(([id, node]) => [node.id, id]));
    for (const [id, node] of pane.elements) {
      node.id = mappedId(id);
      for (const attribute of ["aria-controls", "aria-labelledby", "aria-describedby", "for"]) {
        const original = node.getAttribute(attribute);
        if (!original) continue;
        node.setAttribute(attribute, original.split(" ").map((ref) => {
          const id = oldIds.get(ref);
          return id ? mappedId(id) : ref;
        }).join(" "));
      }
    }
    pane.root.setAttribute("aria-labelledby", pane.el("active-thread-title").id);
  }

  function layoutConversations() {
    keepReadingPosition(applyConversationLayout);
  }

  function applyConversationLayout() {
    const { coordinator, worker } = conversationPanes;
    const app = $("app");
    if (state.projectPageOpen && !state.activeProjectId && !state.pendingProjectId) closeProjectPage({ restoreFocus: false });
    const switched = syncNotesPaneProject();
    if (switched) conversationRatio = switched.chatRatio ?? 0.5;
    const desktop = Boolean(desktopConversations?.matches);
    // Chat mode is a single centered conversation: no worker pane, no notes.
    const chatMode = isChatMode();
    const workerOpen = !chatMode && Boolean(worker.activeThreadId || worker.comparisonId);
    const notes = chatMode
      ? { shown: false, docked: false, single: false, coversWorker: false }
      : notesPanePlacement({ workerOpen: workerOpen && desktop, desktop });
    // Notes brought forward below the three-pane width take the worker's place until it is selected again.
    const desktopWorker = Boolean(workerOpen && desktop && !notes.coversWorker);
    if (notes.coversWorker && shared.focusedPaneName === "worker") shared.focusedPaneName = "coordinator";
    if (!desktopWorker && state.workerMaximized) state.workerMaximized = false;
    const maximized = desktopWorker && state.workerMaximized;
    const split = desktopWorker && !maximized;
    const narrowWorker = Boolean(workerOpen && shared.focusedPaneName === "worker" && !desktop);

    // Keep the single-pane anchors (and their ARIA references) on the visible
    // conversation at narrow widths, without detaching either transcript.
    const switchingPane = app.dataset.singleWorker !== String(narrowWorker);
    const transferSidebarFocus = switchingPane && document.activeElement === $("btn-toggle-sidebar");
    if (switchingPane) {
      for (const pane of [coordinator, worker]) {
        closeRuntimePicker(pane);
        closeWorkerGitMenu(pane);
        renderComposerSlashMenu(pane, true);
      }
      paneElementIds(coordinator, (id) => narrowWorker ? "coordinator-" + id : id);
      paneElementIds(worker, (id) => narrowWorker || isWorkerOnlyElementId(id) ? id : "worker-" + id);
      app.dataset.singleWorker = String(narrowWorker);
    }
    worker.root.setAttribute("aria-labelledby", worker.comparisonId ? "compare-heading" : worker.el("active-thread-title").id);
    for (const [pane, hide] of [
      [coordinator, narrowWorker || maximized || notes.single],
      [worker, (!desktopWorker && !narrowWorker) || notes.single],
    ]) {
      if (hide && !pane.root.hidden) {
        pane.hiddenScroll = pane.pendingMessageSend?.historyBeforeSend || capturePaneScroll(pane);
      }
      pane.root.hidden = hide;
    }
    syncWebPushPresence();
    if (transferSidebarFocus && !desktop && !notes.single) {
      const toggle = $("btn-toggle-sidebar");
      if (toggle.checkVisibility()) toggle.focus({ preventScroll: true });
      else $("btn-header-more").focus({ preventScroll: true });
    }
    app.classList.toggle("has-conversation-split", split);
    renderLoadStatus();
    app.classList.toggle("is-worker-maximized", maximized);
    $("conversation-splitter").classList.toggle("hidden", !split);
    $("btn-close-worker-pane").classList.toggle("hidden", !desktopWorker);
    $("btn-maximize-worker-pane").classList.toggle("hidden", !desktopWorker);
    $("btn-worker-new-thread").classList.toggle("hidden", !desktopWorker);
    $("btn-worker-threads").classList.toggle("hidden", !desktopWorker);
    if (!desktopWorker) setWorkerThreadsOpen(false);
    syncWorkerMaximizeButton();
    applyNotesPanePlacement(notes);
    refreshConversationSplit();

    for (const pane of [coordinator, worker]) {
      pane.el("btn-open-file").disabled = !state.activeProjectId;
      pane.el("btn-menu-open-file").disabled = !state.activeProjectId;
      pane.el("btn-open-diff").disabled = !state.activeProjectId;
      if (!isPaneVisible(pane)) continue;
      resizeComposerInput(pane, { viewportChanged: true });
      const scroll = pane.hiddenScroll;
      if (scroll) {
        const landed = scroll.stick && !pane.stickToBottom &&
          landAtReadDivider(pane, pane.el("messages-container"));
        if (!landed) {
          restorePaneScroll(pane, scroll);
          if (scroll.stick) markVisibleThreadRead(pane);
        }
        pane.hiddenScroll = null;
      }
      resumeConfirmedMessageSend(pane);
      renderAttention(pane, getActiveThread(pane));
    }
    syncConversationFocus();
  }

  function syncConversationFocus() {
    syncVoicePane();
    for (const [name, pane] of Object.entries(conversationPanes)) {
      pane.root.classList.toggle("is-focused-pane", name === shared.focusedPaneName);
    }
  }

  function focusConversation(pane) {
    const name = pane === conversationPanes.worker ? "worker" : "coordinator";
    if (!isPaneVisible(pane) || shared.focusedPaneName === name) return;
    shared.focusedPaneName = name;
    syncConversationFocus();
    renderSidebarThreads();
    if (!state.bootHydratedFromSnapshot) scheduleBootSnapshotSave();
    if (isDiffModalOpen()) {
      syncDiffScopeUI();
      renderChangesBranchReview();
      void refreshDiff();
    }
  }

  function capturePaneScroll(pane) {
    const position = captureConversationPosition(pane, pane.el("messages-container"));
    return { stick: pane.stickToBottom, position };
  }

  function restorePaneScroll(pane, scroll) {
    pane.stickToBottom = scroll.stick;
    clearMessageJump(pane);
    restoreConversationPosition(pane, pane.el("messages-container"), scroll.position);
  }

  // The coordinator's share of the split, remembered per project. appliedRatio is
  // the share after clamping to the minimum widths; that is what gets stored.
  let conversationRatio = 0.5;
  let appliedRatio = 0.5;
  let resizeConversationSplit = () => {};

  function refreshConversationSplit() {
    resizeConversationSplit(conversationRatio);
  }

  function wireConversationSplitter() {
    const handle = $("conversation-splitter");
    const app = $("app");
    const left = conversationPanes.coordinator.root;
    const limits = () => {
      const width = app.clientWidth - $("sidebar").offsetWidth - handle.offsetWidth - notesTrackWidth();
      return { width, min: Math.min(340, width / 2) };
    };
    const resize = (ratio) => keepReadingPosition(() => resizeSplit(ratio));
    const resizeSplit = (ratio) => {
      conversationRatio = ratio;
      if (!hasSplitView() || state.workerMaximized || handle.classList.contains("hidden")) return;
      const { width, min } = limits();
      if (width <= 0) return;
      const pixels = Math.max(min, Math.min(width - min, width * ratio));
      appliedRatio = pixels / width;
      app.style.setProperty("--coordinator-size", `${pixels}px`);
      handle.setAttribute("aria-valuemin", Math.ceil(min / width * 100));
      handle.setAttribute("aria-valuemax", Math.floor((width - min) / width * 100));
      handle.setAttribute("aria-valuenow", Math.round(pixels / width * 100));
    };
    resizeConversationSplit = resize;
    new ResizeObserver(() => keepReadingPosition(() => {
      applyNotesWidth();
      resizeSplit(conversationRatio);
    })).observe(app);
    const drag = (event) => {
      const { width } = limits();
      const ratio = (event.clientX - left.getBoundingClientRect().left - handle.offsetWidth / 2) / width;
      resize(Math.max(0, Math.min(1, ratio)));
    };
    // Stores the clamped share, so a divider pushed to its limit reloads at that limit.
    const settle = () => {
      conversationRatio = appliedRatio;
      persistConversationRatio(appliedRatio);
    };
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
      drag(event);
    });
    handle.addEventListener("lostpointercapture", () => {
      app.classList.remove("resizing-conversations");
      if (dragged) settle();
      dragged = false;
    });
    handle.addEventListener("dblclick", () => {
      resize(0.5);
      settle();
    });
    handle.addEventListener("keydown", (event) => {
      const adjustment = { ArrowLeft: -0.04, ArrowRight: 0.04 }[event.key];
      if (event.key !== "Home" && !adjustment) return;
      event.preventDefault();
      resize(event.key === "Home" ? 0.5 : appliedRatio + adjustment);
      settle();
    });
  }

export {
  applyNoAutofillAttrs, wireConversationPanes, syncWorkerMaximizeButton, setWorkerMaximized,
  setWorkerThreadsOpen, renderWorkerThreadsList, layoutConversations, focusConversation, capturePaneScroll,
  restorePaneScroll, refreshConversationSplit,
};
