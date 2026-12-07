/* Terrace frontend — zero-dependency reactive SPA supporting subpath mounts */

(() => {
  "use strict";

  const BASE = window.location.pathname.replace(/\/[^/]*$/, "");
  const API = (path) => `${BASE}${path}`;

  const state = {
    user: "",
    catalog: { drivers: [], defaults: {} },
    efforts: {},
    projects: [],
    bootStatus: "loading",
    bootError: "",
    bootHydratedFromSnapshot: false,
    bootSnapshotUser: "",
    bootSnapshotProjectId: null,
    bootHydratedHadActiveWorker: false,
    bootHydratedImplicitWorkerId: null,
    bootNeedsResync: false,
    activeProjectId: null,
    pendingProjectId: null,
    projectTransition: null,
    projectVisit: 0,
    activeProject: null,
    activeProjectIsGit: false,
    threads: [],
    get activeThreadId() { return focusedPane()?.activeThreadId; },
    readDividerByThread: {},
    readRequests: new Map(),
    messagesByThread: {},
    historyByThread: {},
    loadedThreads: new Set(),
    queueByThread: {},
    busyComposers: new Set(),
    runtimePatches: new Set(),
    effortPatches: new Set(),
    draftsByThread: {},
    submittedDrafts: new Map(),
    replyTargets: {},
    dismissedSlashDrafts: new Map(),
    attachmentsByThread: {},
    composerOptionsByThread: {},
    uploadsInFlight: {},
    pendingUploadsByThread: {},
    composerSlotOrderByThread: {},
    pendingLibraryUploadsByProject: {},
    memory: [],
    library: [],
    memoryProjectId: null,
    libraryProjectId: null,
    projectPageOpen: false,
    projectPageTab: "settings",
    workerMaximized: false,
    recentThreads: [],
    recentThreadsProjectId: null,
    recentThreadsSeq: 0,
    ws: null,
    wsRetryMs: 1000,
    wsPingTimer: null,
    wsPongTimer: null,
    wsReconnectTimer: null,
    wsLastMessageAt: 0,
    wsLastHiddenAt: 0,
    lastVisibilityHydrateAt: 0,
    wsEverOpened: false,
    lastWsEpoch: "",
    lastWsSeq: 0,
    wsNeedsSnapshot: false,
    projectLoadSeq: 0,
    projectRevalidateSeq: 0,
    workspaceSuggestions: [],
    workspaceRoot: "",
    recentWorkspaces: [],
    openCoordinatorContexts: new Set(),
    openPeerMessages: new Set(),
  };
  let bootLoadInFlight = false;
  let initialAttentionProject = null;
  let metaLoaded = false;
  let branchReviewTimerStarted = false;
  let bootSnapshotSaveTimer = null;

  const { $, escHtml } = window.TerraceDOM;
  const i18n = window.TerraceI18n;
  const tr = (key, vars) => (i18n ? i18n.t(key, vars) : key);
  const CHEVRON_SVG = `<svg class="ico" style="width:12px;height:12px" viewBox="0 0 24 24"><path d="m9 18 6-6-6-6"/></svg>`;
  const FILE_SVG = `<svg class="ico" style="width:13px;height:13px" viewBox="0 0 24 24"><path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8Z"/><path d="M14 2v6h6"/></svg>`;
  const VIDEO_SVG = `<svg class="ico" style="width:13px;height:13px" viewBox="0 0 24 24" aria-hidden="true"><rect x="2" y="5" width="15" height="14" rx="2"/><path d="m17 10 5-3v10l-5-3z"/></svg>`;
  const CHECK_SVG = `<svg class="ico" style="width:12px;height:12px" viewBox="0 0 24 24"><path d="M20 6 9 17l-5-5"/></svg>`;
  const REOPEN_SVG = `<svg class="ico" style="width:12px;height:12px" viewBox="0 0 24 24"><path d="M3 12a9 9 0 1 0 3-6.7L3 8"/><path d="M3 3v5h5"/></svg>`;
  const CLOSE_SVG = `<svg class="ico" style="width:12px;height:12px" viewBox="0 0 24 24" aria-hidden="true"><path d="m6 6 12 12M18 6 6 18"/></svg>`;
  const DOWNLOAD_SVG = `<svg class="ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 3.5v11m-4-4 4 4 4-4M4 15.5v3a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2v-3"/></svg>`;
  const WORKTREE_SVG = `<svg class="ico recent-mode-ico" viewBox="0 0 24 24" aria-hidden="true"><circle cx="6" cy="6" r="2.5"/><circle cx="18" cy="6" r="2.5"/><circle cx="6" cy="18" r="2.5"/><path d="M6 8.5v7M18 8.5c0 4-3 5-6 5H6"/></svg>`;
  const WORKSPACE_SVG = `<svg class="ico recent-mode-ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2Z"/></svg>`;
  const ALERT_TRIANGLE_SVG = `<svg class="ico system-alert-icon" viewBox="0 0 24 24" aria-hidden="true"><path d="M10.29 3.86 1.82 18a2 2 0 0 0 1.71 3h16.94a2 2 0 0 0 1.71-3L13.71 3.86a2 2 0 0 0-3.42 0Z"/><path d="M12 9v4"/><path d="M12 17h.01"/></svg>`;
  const COPY_SVG = `<svg class="ico" viewBox="0 0 24 24" aria-hidden="true"><rect x="9" y="9" width="13" height="13" rx="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/></svg>`;
  const REPLY_SVG = `<svg class="ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M9 14 4 9l5-5"/><path d="M20 20v-7a4 4 0 0 0-4-4H4"/></svg>`;
  const MORE_SVG = `<svg class="ico" viewBox="0 0 24 24" aria-hidden="true"><circle cx="5" cy="12" r="1.5" fill="currentColor" stroke="none"/><circle cx="12" cy="12" r="1.5" fill="currentColor" stroke="none"/><circle cx="19" cy="12" r="1.5" fill="currentColor" stroke="none"/></svg>`;
  const QUOTE_ARC_RIGHT_SVG = `<svg class="msg-reply-arc" viewBox="0 0 18 14" aria-hidden="true"><path d="M1 3.5h4.5A8.5 8.5 0 0 1 14 12v1.5"/></svg>`;
  const QUOTE_ARC_LEFT_SVG = `<svg class="msg-reply-arc" viewBox="0 0 18 14" aria-hidden="true"><path d="M17 3.5h-4.5A8.5 8.5 0 0 0 4 12v1.5"/></svg>`;
  const MARK_UNREAD_SVG = `<svg class="ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M19 21 12 16 5 21V5a2 2 0 0 1 2-2h10a2 2 0 0 1 2 2Z"/></svg>`;
  const HISTORY_UP_SVG = `<svg class="ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M12 19V5m-6 6 6-6 6 6"/></svg>`;
  const HISTORY_SPINNER_SVG = `<svg class="ico history-spinner" viewBox="0 0 24 24" aria-hidden="true"><path d="M21 12a9 9 0 1 1-6.219-8.56"/></svg>`;
  const OLDER_LOAD_THRESHOLD_PX = 120;
  const OLDER_MESSAGES_PAGE_LIMIT = 40;
  const localReplyToByMsgId = new Map();
  const localReplyToByQueueId = new Map();
  const recentDequeuedRepliesByThread = new Map();
  const postSendSyncTimers = new Map();
  let optimisticMsgSeq = 0;
  const WS_DEFAULT_PING_INTERVAL_MS = 25000;
  const WS_DEFAULT_PONG_TIMEOUT_MS = 8000;
  const WS_DEFAULT_POST_SEND_SYNC_MS = 1500;
  const WS_DEFAULT_RETRY_BASE_MS = 1000;
  const WS_DEFAULT_RETRY_MAX_MS = 10000;
  function wsTiming(key, fallback) {
    const value = window.__terraceWsTiming?.[key];
    return Number.isFinite(value) && value > 0 ? value : fallback;
  }
  const DISPATCH_BRANCH_SVG = `<svg class="ico coord-dispatch-branch" viewBox="0 0 16 16" aria-hidden="true"><path d="M4 2.5v5.8a2.7 2.7 0 0 0 2.7 2.7h5.8"/><path d="M10 8.5 12.5 11 10 13.5"/></svg>`;
  const DISPATCH_THREAD_SVG = `<svg class="ico coord-dispatch-icon" viewBox="0 0 16 16" aria-hidden="true"><rect x="2.2" y="2.5" width="11.6" height="11" rx="2.4"/><path d="M5.2 6h5.6M5.2 9.5h3.6"/></svg>`;
  const TOOL_TERMINAL_SVG = `<svg class="ico work-tool-svg" viewBox="0 0 24 24" aria-hidden="true"><rect x="3" y="4" width="18" height="16" rx="3"/><path d="m8 10 2.5 2.5L8 15"/><path d="M13 15h3"/></svg>`;
  const TOOL_WEB_SVG = `<svg class="ico work-tool-svg" viewBox="0 0 24 24" aria-hidden="true"><circle cx="12" cy="12" r="9"/><path d="M3 12h18"/><path d="M12 3a14 14 0 0 1 0 18 14 14 0 0 1 0-18Z"/></svg>`;
  const TOOL_FILE_SVG = `<svg class="ico work-tool-svg" viewBox="0 0 24 24" aria-hidden="true"><path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8Z"/><path d="M14 2v6h6"/><path d="M8 13h8M8 17h5"/></svg>`;
  const TOOL_EDIT_SVG = `<svg class="ico work-tool-svg" viewBox="0 0 24 24" aria-hidden="true"><path d="M12 20h9"/><path d="M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4Z"/></svg>`;
  const TOOL_SEARCH_SVG = `<svg class="ico work-tool-svg" viewBox="0 0 24 24" aria-hidden="true"><circle cx="11" cy="11" r="7"/><path d="m20 20-3.5-3.5"/></svg>`;
  const TOOL_WORKER_SVG = `<svg class="ico work-tool-svg" viewBox="0 0 24 24" aria-hidden="true"><circle cx="6" cy="6" r="2.5"/><circle cx="18" cy="6" r="2.5"/><circle cx="6" cy="18" r="2.5"/><path d="M6 8.5v7M18 8.5c0 4-3 5-6 5H6"/></svg>`;
  const TOOL_GENERIC_SVG = `<svg class="ico work-tool-svg" viewBox="0 0 24 24" aria-hidden="true"><path d="M14.7 6.3a1 1 0 0 0 0 1.4l1.6 1.6a1 1 0 0 0 1.4 0l3.77-3.77a6 6 0 0 1-7.94 7.94l-6.91 6.91a2.12 2.12 0 0 1-3-3l6.91-6.91a6 6 0 0 1 7.94-7.94l-3.76 3.76Z"/></svg>`;
  const workTraceUserChoice = new Map();
  const openWorkToolGroups = new Map();
  let liveWorkTimerId = null;
  const STATUS_RANK = { waiting_user: 0, running: 1, error: 2, done: 3, idle: 4, resolved: 5 };
  const CACHE_PREFIX = "terrace_cache_";
  const CACHE_MAX_THREADS = 20;
  const CACHE_MAX_MESSAGES = 40;
  const CACHE_MAX_BYTES = 250 * 1024;
  const CACHE_TOOL_MAX_BYTES = 4 * 1024;
  const BOOT_SNAPSHOT_KEY = "terrace_boot_snapshot_v1";
  const BOOT_SNAPSHOT_VERSION = 1;
  const BOOT_SNAPSHOT_MAX_BYTES = 64 * 1024;
  const BOOT_SNAPSHOT_MAX_AGE_MS = 7 * 24 * 60 * 60 * 1000;
  const BOOT_SNAPSHOT_WRITE_DEBOUNCE_MS = 120;
  const BOOT_SNAPSHOT_SAFE_STATUSES = new Set(["idle", "done", "error", "resolved"]);
  const LIVE_DELTA_ONLY = Symbol();
  const LIVE_REPLACEMENT = Symbol();
  const SUMMARY_REVALIDATED = Symbol();
  const BOOT_CACHED_THREAD = Symbol("bootCachedThread");
  const liveContentSizes = new WeakMap();
  const toolCallsByThread = new Map();
  const desktopConversations = window.matchMedia?.("(min-width: 1024px)");
  const conversationPanes = {};
  let focusedPaneName = "coordinator";
  const focusedPane = () => conversationPanes[focusedPaneName];
  const paneForThread = (id) => id && Object.values(conversationPanes).find((pane) => pane.activeThreadId === id);
  const hasSplitView = () => Boolean(conversationPanes.worker?.activeThreadId && desktopConversations?.matches);
  const isPaneVisible = (pane) => !pane.root.hidden;
  const isThreadVisibleInPane = (id) => {
    const pane = paneForThread(id);
    return Boolean(pane && isPaneVisible(pane));
  };
  const THREAD_ID_PATTERN = "thr_[a-zA-Z0-9_-]{4,48}";
  const THREAD_ID = new RegExp("^" + THREAD_ID_PATTERN + "$");
  const THREAD_LINK_TARGET = new RegExp("^(?:thread://|thread:|#thread/)(" + THREAD_ID_PATTERN + ")$");
  const MARKDOWN_LABEL_CHAR = String.raw`(?:\\[^\r\n]|[^\\[\]\r\n])`;
  const MARKDOWN_IMAGE_TARGET = String.raw`<[^<>\r\n]*>|(?:\\[^\r\n]|[^\\()\r\n]|\([^()\r\n]*\))*`;
  const IMAGE_EXT = /\.(?:png|jpe?g|gif|webp|avif)$/i;
  const VIDEO_EXT = /\.(?:mp4|webm|mov|m4v)$/i;
  const DOC_PREVIEW_EXT = /\.(?:md|markdown)$/i;
  const DOC_PREVIEW_LINE_ANCHOR = /#L?[0-9]+(?:-L?[0-9]+)?$/;
  const DOC_PREVIEW_MAX_CARDS = 3;
  const DOC_PREVIEW_CACHE_MAX = 200;
  const DOC_PREVIEW_FALLBACK_TTL_MS = 30_000;
  const docPreviewCache = new Map();
  const MARKDOWN_CACHE_MAX = 400;
  const MARKDOWN_CACHE_MAX_CHARS = 65536;
  const markdownHtmlCache = new Map();
  const threadLookupSigCache = new WeakMap();
  const projectSnapshotCache = new Map();
  const projectSnapshotInFlight = new Map();
  const PINNED_PREFETCH_MAX = 6;
  const PINNED_PREFETCH_DELAY_MS = 1200;
  let pinnedPrefetchTimer = null;
  let pinnedPrefetchIdleId = null;
  const VIDEO_MIME = new Set(["video/mp4", "video/quicktime", "video/webm", "video/ogg"]);
  const SAFE_IMAGE_MIME = new Set(["image/png", "image/jpeg", "image/webp", "image/gif", "image/avif"]);
  let pendingUploadSeq = 0;

  function isVideoAttachment(att) {
    if (!att || att.is_image) return false;
    const mime = String(att.mime_type || "").split(";")[0].trim().toLowerCase();
    if (VIDEO_MIME.has(mime)) return true;
    return (!mime || mime === "application/octet-stream" || mime.startsWith("video/")) && VIDEO_EXT.test(att.filename || "");
  }

  function isPreviewableImageFile(file, filename = "") {
    const mime = String(file?.type || "").split(";")[0].trim().toLowerCase();
    if (SAFE_IMAGE_MIME.has(mime)) return true;
    return (!mime || mime === "application/octet-stream") && IMAGE_EXT.test(filename || file?.name || "");
  }

  function isLibraryImageItem(item) {
    if (!item || !["upload", "file", "artifact"].includes(item.kind)) return false;
    const mime = String(item.mime_type || "").split(";")[0].trim().toLowerCase();
    if (SAFE_IMAGE_MIME.has(mime)) return true;
    return (!mime || mime === "application/octet-stream") && IMAGE_EXT.test(item.filename || "");
  }

  function createPreviewObjectUrl(file) {
    if (!file || typeof URL === "undefined" || typeof URL.createObjectURL !== "function") return "";
    try {
      return URL.createObjectURL(file);
    } catch {
      return "";
    }
  }

  function revokeObjectUrlSafely(url) {
    if (!url || typeof URL === "undefined" || typeof URL.revokeObjectURL !== "function") return;
    try {
      URL.revokeObjectURL(url);
    } catch {}
  }

  async function extractHttpErrorMessage(res) {
    const text = await res.text().catch(() => "");
    if (text) {
      try {
        const parsed = JSON.parse(text);
        if (typeof parsed?.detail === "string" && parsed.detail.trim()) return parsed.detail.trim();
        if (typeof parsed?.error === "string" && parsed.error.trim()) return parsed.error.trim();
      } catch {}
      return text.trim();
    }
    return `HTTP ${res.status}`;
  }

  function libraryInlineImageUrls(projectId, item) {
    if (!projectId || !item?.id) return { primary: "", fallback: "" };
    const primary = API(`/api/projects/${projectId}/library/${item.id}/download?inline=1`);
    const fallback = item.file_path
      ? API(`/api/projects/${projectId}/files/raw?${new URLSearchParams({ path: item.file_path, literal: "1" })}`)
      : "";
    return { primary, fallback };
  }

  function bindLibraryImageFallback(img, fallbackUrl, onFinalError) {
    if (!img) return;
    img.addEventListener("error", () => {
      if (fallbackUrl && !img.dataset.fallbackTried) {
        img.dataset.fallbackTried = "1";
        img.src = fallbackUrl;
        return;
      }
      if (typeof onFinalError === "function") onFinalError();
    });
  }
  const diffReviewDrafts = new Map();
  let displayedDiff = null;
  let diffRequest = 0;
  let diffTargetThreadId = null;
  let diffReturnFocus = null;
  let projectPageReturnFocus = null;
  let projectPageOpenSeq = 0;
  let projectPageOpenPending = false;
  const isDiffModalOpen = () => !$("modal-diff").classList.contains("hidden");
  const CONTEXT_RING_CIRCUMFERENCE = 2 * Math.PI * 6;
  const EFFORT_ORDER = ["minimal", "low", "medium", "high", "xhigh", "max", "ultra"];
  const EFFORT_LABEL_KEYS = {
    "": "effort.default",
    minimal: "effort.minimal",
    low: "effort.low",
    medium: "effort.medium",
    high: "effort.high",
    xhigh: "effort.xhigh",
    max: "effort.max",
    ultra: "effort.ultra",
  };
  const workerDiffStats = new Map();
  const workerDiffStatTimers = new Map();
  const workerDiffStatSeq = new Map();
  const dismissedGitBars = new Map();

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
    primary.querySelector("#worker-git-bar").remove();
    worker.querySelector("#boot-loading-state")?.remove();
    worker.querySelector("#composer-input")?.setAttribute("name", "worker-chat-message");
    primary.parentNode.insertBefore(worker, $("conversation-splitter").nextSibling);
    conversationPanes.coordinator = createConversationPane(primary);
    conversationPanes.worker = createConversationPane(worker);
    layoutConversations();

    conversationPanes.coordinator.el("btn-boot-retry")?.addEventListener("click", () => {
      void runInitialBootLoad();
    });

    $("btn-project-retry").addEventListener("click", () => void state.projectTransition?.retry());

    for (const pane of Object.values(conversationPanes)) {
      const focus = (event) => {
        if (!event.target.closest?.(".chat-header-tools, .header-more-wrap, .worker-pane-controls")) focusConversation(pane);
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
    if (next) focusedPaneName = "worker";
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
      const meta = [t.branch_name, `${t.driver} · ${t.model}`].filter(Boolean).join(" · ");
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
    const { coordinator, worker } = conversationPanes;
    const app = $("app");
    if (state.projectPageOpen && !state.activeProjectId) closeProjectPage({ restoreFocus: false });
    const desktopWorker = Boolean(worker.activeThreadId && desktopConversations?.matches);
    if (!desktopWorker && state.workerMaximized) state.workerMaximized = false;
    const maximized = desktopWorker && state.workerMaximized;
    const split = desktopWorker && !maximized;
    const narrowWorker = Boolean(worker.activeThreadId && focusedPaneName === "worker" && !desktopWorker);

    // Keep the single-pane anchors (and their ARIA references) on the visible
    // conversation at narrow widths, without detaching either transcript.
    if (app.dataset.singleWorker !== String(narrowWorker)) {
      for (const pane of [coordinator, worker]) {
        closeRuntimePicker(pane);
        closeWorkerGitMenu(pane);
        renderComposerSlashMenu(pane, true);
      }
      paneElementIds(coordinator, (id) => narrowWorker ? "coordinator-" + id : id);
      paneElementIds(worker, (id) => narrowWorker || isWorkerOnlyElementId(id) ? id : "worker-" + id);
      app.dataset.singleWorker = String(narrowWorker);
    }
    for (const [pane, hide] of [[coordinator, narrowWorker || maximized], [worker, !desktopWorker && !narrowWorker]]) {
      if (hide && !pane.root.hidden) {
        pane.hiddenScroll = pane.pendingMessageSend?.historyBeforeSend || capturePaneScroll(pane);
      }
      pane.root.hidden = hide;
    }
    app.classList.toggle("has-conversation-split", split);
    app.classList.toggle("is-worker-maximized", maximized);
    $("conversation-splitter").classList.toggle("hidden", !split);
    $("btn-close-worker-pane").classList.toggle("hidden", !desktopWorker);
    $("btn-maximize-worker-pane").classList.toggle("hidden", !desktopWorker);
    $("btn-worker-new-thread").classList.toggle("hidden", !desktopWorker);
    $("btn-worker-threads").classList.toggle("hidden", !desktopWorker);
    if (!desktopWorker) setWorkerThreadsOpen(false);
    syncWorkerMaximizeButton();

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
    for (const [name, pane] of Object.entries(conversationPanes)) {
      pane.root.classList.toggle("is-focused-pane", name === focusedPaneName);
    }
  }

  function focusConversation(pane) {
    const name = pane === conversationPanes.worker ? "worker" : "coordinator";
    if (!isPaneVisible(pane) || focusedPaneName === name) return;
    focusedPaneName = name;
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

  function wireConversationSplitter() {
    const handle = $("conversation-splitter");
    const app = $("app");
    const left = conversationPanes.coordinator.root;
    const limits = () => {
      const width = app.clientWidth - $("sidebar").offsetWidth - handle.offsetWidth;
      return { width, min: Math.min(340, width / 2) };
    };
    let preferredRatio = 0.5;
    const resize = (ratio) => {
      preferredRatio = ratio;
      if (!hasSplitView() || state.workerMaximized) return;
      const { width, min } = limits();
      if (width <= 0) return;
      const pixels = Math.max(min, Math.min(width - min, width * ratio));
      app.style.setProperty("--coordinator-size", `${pixels}px`);
      handle.setAttribute("aria-valuemin", Math.ceil(min / width * 100));
      handle.setAttribute("aria-valuemax", Math.floor((width - min) / width * 100));
      handle.setAttribute("aria-valuenow", Math.round(pixels / width * 100));
    };
    new ResizeObserver(() => resize(preferredRatio)).observe(app);
    const drag = (event) => {
      const { width } = limits();
      const ratio = (event.clientX - left.getBoundingClientRect().left - handle.offsetWidth / 2) / width;
      resize(Math.max(0, Math.min(1, ratio)));
    };
    handle.addEventListener("pointerdown", (event) => {
      if (event.button !== 0) return;
      handle.setPointerCapture(event.pointerId);
      app.classList.add("resizing-conversations");
    });
    handle.addEventListener("pointermove", (event) => {
      if (handle.hasPointerCapture(event.pointerId)) drag(event);
    });
    handle.addEventListener("lostpointercapture", () => app.classList.remove("resizing-conversations"));
    handle.addEventListener("dblclick", () => resize(0.5));
    handle.addEventListener("keydown", (event) => {
      const adjustment = { ArrowLeft: -0.04, ArrowRight: 0.04 }[event.key];
      if (event.key !== "Home" && !adjustment) return;
      event.preventDefault();
      resize(event.key === "Home" ? 0.5 : Number(handle.getAttribute("aria-valuenow")) / 100 + adjustment);
    });
  }

  function statusLabel(status, role) {
    const key = status === "done" && role === "coordinator" ? "status.turnFinished" : `status.${status}`;
    const v = tr(key);
    return v === key ? status : v;
  }

  function isThreadRunning(thread) {
    return thread?.status === "running" || thread?.is_running === true;
  }

  function pendingUserRequest(thread) {
    const request = thread?.pending_request;
    return request?.owner === "user" && request.status === "pending" ? request : null;
  }

  function threadIndicatorStatus(thread) {
    const status = thread?.status || "idle";
    if (status === "resolved") return status;
    if (pendingUserRequest(thread) || status === "waiting_user") return "waiting_user";
    if (isThreadRunning(thread)) return "running";
    if (status === "idle") {
      if (thread?.last_turn_status === "interrupted") return "interrupted";
      if (thread?.role === "coordinator" && thread.last_turn_status === "done") return "done";
    }
    return status;
  }

  function threadStatusDot(status, role) {
    const label = escHtml(statusLabel(status, role));
    return `<span class="status-dot ${escHtml(status)}" role="img" aria-label="${label}" title="${label}"></span>`;
  }

  function syncThreadStatusDot(dot, status, role) {
    const cls = `status-dot ${status}`;
    const label = statusLabel(status, role);
    if (dot.className !== cls) dot.className = cls;
    if (dot.title !== label) {
      dot.title = label;
      dot.setAttribute("aria-label", label);
    }
  }

  function needsUserInput(thread) {
    if (!thread || thread.status === "resolved") return false;
    const request = pendingUserRequest(thread);
    return Boolean(request?.approval || (thread.role === "worker" && (request || thread.status === "waiting_user")));
  }

  function isResolvableDone(thread) {
    if (isBranchWorker(thread) && !thread.worktree_cleaned) {
      const review = branchReviews.get(thread.id);
      if (!review?.head_sha || review.ahead > 0) return false;
    }
    return thread.role === "worker" && thread.status === "done" &&
      !thread.pending_request && !isThreadRunning(thread);
  }

  function defaultCoordinator(threads) {
    return threads.find((t) => t.role === "coordinator" && t.is_default) || null;
  }

  function ownerCoordinator(thread, threads) {
    if (thread?.role === "coordinator") return thread;
    if (thread?.parent_thread_id) {
      const owner = threads.find((t) => t.role === "coordinator" && t.id === thread.parent_thread_id);
      if (owner) return owner;
    }
    return defaultCoordinator(threads);
  }

  function displayThreadTitle(t) {
    if (!t) return "";
    if (t.is_default && t.title === "Coordinator") {
      return tr("sidebar.coordinator");
    }
    return t.title;
  }

  // -------------------------------------------------------------------------
  // Utilities & Safe Markdown Renderer
  // -------------------------------------------------------------------------
  function downloadLink(href, filename) {
    const label = escHtml(tr("action.downloadNamed", { name: filename }));
    return `<a class="icon-btn download-btn" href="${escHtml(href)}" download="${escPathAttribute(filename)}" data-i18n-title="action.downloadNamed" data-i18n-aria="action.downloadNamed" title="${label}" aria-label="${label}">${DOWNLOAD_SVG}</a>`;
  }

  function escPathAttribute(path) {
    // HTML parsing normalizes literal carriage returns, which are valid in filenames.
    return escHtml(path).replace(/\r/g, "&#13;");
  }

  function unescapeLinkLabel(label) {
    return label.replace(/\\([\\[\]])/g, "$1");
  }

  function getThreadLookup() {
    return new Map(state.threads.map((thread) => [thread.id, thread]));
  }

  function threadRefInfo(threadId, threadLookup, caption) {
    const thread = threadLookup?.get(threadId);
    const status = threadIndicatorStatus(thread);
    const label = displayThreadTitle(thread) || threadId;
    const missing = Boolean(threadLookup?.size && !thread);
    const title = missing
      ? tr("thread.notFoundToast")
      : tr("thread.jumpTitle", { title: label, status: statusLabel(status, thread?.role) });
    return { status, role: thread?.role, label, missing, title: caption && caption !== label ? `${title}\n${caption}` : title };
  }

  function renderMarkdownMedia(label, target, context) {
    const { projectId = state.activeProjectId, threadId = state.activeThreadId } = context || {};
    const alt = unescapeLinkLabel(label);
    const trimmed = target.trim();
    const destination = trimmed.match(/^(<[^<>]*>|\S+)[ \t]+(?:"[^"]*"|'[^']*'|\([^()]*\))$/)?.[1] ?? trimmed;
    const path = destination.startsWith("<") && destination.endsWith(">")
      ? destination.slice(1, -1)
      : destination.replace(/\\([()])/g, "$1");
    if (/^https?:\/\/\S+$/i.test(path)) {
      return `<a href="${escHtml(path)}" target="_blank" rel="noopener noreferrer">${escHtml(alt || path)}</a>`;
    }

    const isFileURI = path.startsWith("file:///");
    const local = isFileURI ? path.slice("file://".length) : path;
    if (!local || /^(?:\/\/|[a-z][a-z\d+.-]*:)|[\\\x00-\x1f\x7f]/i.test(local)) {
      return `![${escHtml(alt)}](${escHtml(target)})`;
    }
    let filenamePath = local;
    if (isFileURI) {
      try {
        filenamePath = decodeURIComponent(local);
      } catch {
        // A raw filesystem path can contain a literal percent sign.
      }
    }
    const name = workspaceBasename(filenamePath);
    const caption = escHtml(alt || name);
    const relative = !local.startsWith("/") && !local.startsWith("~/");
    const filePath = relative && context?.directory ? context.directory + path : path;
    const pathAttr = escPathAttribute(filePath);
    const image = IMAGE_EXT.test(name);
    const video = VIDEO_EXT.test(name);
    if (!projectId || (!image && !video)) {
      return `<span role="button" tabindex="0" class="local-file-ref file-ref-link" data-file-path="${pathAttr}" title="${pathAttr}">${caption}</span>`;
    }

    const thread = threadId ? `&thread_id=${encodeURIComponent(threadId)}` : "";
    const rawUrl = API(`/api/projects/${encodeURIComponent(projectId)}/files/raw?path=${encodeURIComponent(filePath)}${thread}&literal=1`);
    const src = escHtml(rawUrl);
    if (image) {
      return `<span class="md-media-figure"><button type="button" class="md-media-img-btn" data-file-path="${pathAttr}" aria-label="${caption}"><img src="${src}" alt="${escHtml(alt)}" loading="lazy"></button><span class="md-media-caption">${caption}</span></span>`;
    }
    return `<span class="md-media-figure md-media-figure-video">
      <video class="md-media-video" controls playsinline preload="metadata" src="${src}" controlslist="nodownload" aria-label="${caption}"></video>
      <span class="md-media-caption"><span class="md-media-label">${caption}</span>
        <button type="button" class="btn btn-ghost btn-sm md-media-action" data-file-path="${pathAttr}">${escHtml(tr("preview.open"))}</button>
        ${downloadLink(`${rawUrl}&download=1`, name)}
      </span>
    </span>`;
  }

  function renderInline(text, threadLookup, mediaContext) {
    const tokens = [];
    const keep = (html) => "\0" + (tokens.push(html) - 1) + "\0";
    const emphasis = (value) => value
      .replace(/\*\*\*([^*\n]+)\*\*\*/g, "<strong><em>$1</em></strong>")
      .replace(/\*\*([^*\n]+)\*\*/g, "<strong>$1</strong>")
      .replace(/(^|[^*])\*([^*\n]+)\*/g, "$1<em>$2</em>");
    const renderRef = (threadId, label, ref) => {
      const id = escHtml(threadId);
      const cssClass = ref.missing ? "thread-ref-link is-missing" : "thread-ref-link";
      return `<a href="#thread/${id}" class="${cssClass}" data-jump-thread="${id}" title="${escHtml(ref.title)}">${threadStatusDot(ref.status, ref.role)}<span class="thread-ref-label">${escHtml(label)}</span><span class="thread-ref-arrow" aria-hidden="true">↗</span></a>`;
    };

    // Scan code, media and links together so their contents stay opaque
    // while formatting surrounding text.
    const pattern = new RegExp(
      String.raw`\x60([^\x60\r\n]+)\x60|(\\?)!\[(${MARKDOWN_LABEL_CHAR}*)\]\((${MARKDOWN_IMAGE_TARGET})\)|\[(${MARKDOWN_LABEL_CHAR}+)\]\(([^)\r\n]*)\)`,
      "g"
    );
    const source = String(text ?? "").replace(/\0/g, "\uFFFD");
    const replaceToken = (match, code, escapedBang, alt, mediaTarget, label, target) => {
      if (code !== undefined) {
        if (THREAD_ID.test(code) && threadLookup?.has(code)) {
          const ref = threadRefInfo(code, threadLookup);
          return keep(renderRef(code, ref.label, ref));
        }
        return keep(`<code>${escHtml(code)}</code>`);
      }
      if (alt !== undefined) {
        return keep(escapedBang ? escHtml(match.slice(1)) : renderMarkdownMedia(alt, mediaTarget, mediaContext));
      }
      const threadId = target.match(THREAD_LINK_TARGET)?.[1];
      const linkLabel = unescapeLinkLabel(label);
      if (threadId) return keep(renderRef(threadId, linkLabel, threadRefInfo(threadId, threadLookup, linkLabel)));

      const url = escHtml(target);
      const caption = emphasis(escHtml(linkLabel)).replace(/`([^`\n]+)`/g, "<code>$1</code>");
      if (/^https?:\/\/\S+$/.test(target)) {
        return keep(`<a href="${url}" target="_blank" rel="noopener noreferrer">${caption}</a>`);
      }
      if (/^(?:file:\/\/|\/|\.\.?\/|~\/)\S+$/.test(target)) {
        return keep(`<span role="button" tabindex="0" class="local-file-ref" data-preview-path="${url}" data-copy-path="${url}" title="${url}">${caption}</span>`);
      }
      return keep(`[${caption}](${url})`);
    };
    const math = typeof window !== "undefined" ? window.TerraceMath : globalThis.TerraceMath;
    const out = math
      ? math.scanInline(source, pattern, replaceToken, keep)
      : source.replace(pattern, replaceToken);
    return emphasis(escHtml(out)).replace(/\0(\d+)\0/g, (_, i) => tokens[i]);
  }

  function parseMarkdownListLine(line) {
    const match = line.match(/^([ \t]*)([-*+]|\d+\.)([ \t]+)(.*)$/);
    if (!match || isMarkdownThematicBreak(line)) return null;
    const [, indent, marker, spacing, rest] = match;
    const ordered = marker.endsWith(".");
    const task = ordered ? null : rest.match(/^\[([ xX])\]([ \t]+|$)(.*)$/);
    const content = task ? task[3] : rest;
    return {
      indent,
      marker,
      spacing,
      kind: ordered ? "number" : task ? "task" : "bullet",
      checked: Boolean(task && task[1] !== " "),
      taskSpacing: task?.[2] || " ",
      content,
      prefixLength: line.length - content.length,
    };
  }

  function isMarkdownThematicBreak(line) {
    return /^ {0,3}([-*_])(?:[ \t]*\1){2,}[ \t]*$/.test(line);
  }

  function renderMarkdownList(lines, start, inline) {
    const math = typeof window !== "undefined" ? window.TerraceMath : globalThis.TerraceMath;
    const stack = [];
    const html = [];
    const closeList = () => html.push(`</li></${stack.pop().tag}>`);
    let index = start;
    for (; index < lines.length; index++) {
      const line = lines[index];
      if (!line.trim()) continue;
      if (isMarkdownThematicBreak(line)) {
        const indent = line.length - line.trimStart().length;
        while (stack.length && stack.at(-1).contentIndent > indent) closeList();
        if (!stack.length) break;
        html.push("<hr />");
        continue;
      }
      const item = parseMarkdownListLine(line);
      if (!item) {
        if (stack.length && math) {
          const lineIndent = line.slice(0, line.length - line.trimStart().length).replace(/\t/g, "    ").length;
          if (lineIndent > stack[0].indent) {
            const mathBlock = math.matchDisplayBlock(lines, index);
            if (mathBlock) {
              while (stack.length > 1 && stack.at(-1).indent >= lineIndent) closeList();
              html.push(math.renderDisplay(mathBlock.tex));
              index = mathBlock.nextIndex - 1;
              continue;
            }
          }
        }
        break;
      }

      const indent = item.indent.replace(/\t/g, "    ").length;
      const tag = item.kind === "number" ? "ol" : "ul";
      let parent = stack.at(-1);
      while (parent && (parent.indent > indent || (parent.indent === indent && parent.tag !== tag))) {
        closeList();
        parent = stack.at(-1);
      }
      if (parent?.indent === indent) {
        html.push("</li>");
      } else {
        const firstNumber = item.marker.slice(0, -1).replace(/^0+(?=\d)/, "");
        const offset = tag === "ol" && firstNumber !== "1" ? ` start="${firstNumber}"` : "";
        html.push(`<${tag}${offset}>`);
        stack.push({ indent, tag });
      }
      stack.at(-1).contentIndent = indent + item.marker.length + item.spacing.replace(/\t/g, "    ").length;

      if (item.kind === "task") {
        html.push(`<li class="md-task-item"><input type="checkbox" disabled${item.checked ? " checked" : ""}>`);
      } else {
        html.push("<li>");
      }
      const itemMath = math?.matchListItemDisplayBlock(item.content, lines, index, indent);
      if (itemMath) {
        html.push(math.renderDisplay(itemMath.tex));
        index = itemMath.lastIndex;
      } else {
        html.push(inline(item.content));
      }
    }
    while (stack.length) closeList();
    return { html: html.join(""), index };
  }

  function renderMarkdown(md, threadLookup, mediaContext, options) {
    if (!md) return "";
    const partitionBlocks = Boolean(options?.partitionBlocks);
    const math = typeof window !== "undefined" ? window.TerraceMath : globalThis.TerraceMath;
    const inline = (text) => renderInline(text, threadLookup, mediaContext);
    const text = String(md).replace(/\r\n/g, "\n");
    const blocks = [];
    // Keep accepting backtick fences after a list or quote marker.
    const openingFence = /^ {0,3}(`{3,}|~{3,})([^\n]*)\n|(`{3,})([a-zA-Z0-9_-]*)\n/gm;
    let lastIdx = 0;
    let match;
    while ((match = openingFence.exec(text)) !== null) {
      const [, standalone, info, legacyFence, legacyLang] = match;
      const fence = standalone || legacyFence;
      if (fence[0] === "`" && info?.includes("`")) continue;
      if (match.index > lastIdx) {
        blocks.push({ type: "text", body: text.slice(lastIdx, match.index) });
      }
      const lang = legacyLang ?? (info.trim().match(/^[a-zA-Z0-9_-]+(?=[ \t]|$)/)?.[0] || "");
      const closingMarker = `${fence[0]}{${fence.length},}`;
      const closingFence = new RegExp(legacyFence ? closingMarker : `^ {0,3}${closingMarker}[ \\t]*(?:\\n|$)`, "gm");
      closingFence.lastIndex = openingFence.lastIndex;
      const close = closingFence.exec(text);
      blocks.push({ type: "code", lang, body: text.slice(openingFence.lastIndex, close?.index ?? text.length) });
      lastIdx = close ? closingFence.lastIndex : text.length;
      openingFence.lastIndex = lastIdx;
    }
    if (lastIdx < text.length) {
      blocks.push({ type: "text", body: text.slice(lastIdx) });
    }

    const htmlParts = [];
    const headingPattern = /^(#{1,6})\s+(.+)$/;
    for (const blk of blocks) {
      if (blk.type === "code") {
        const escaped = escHtml(blk.body);
        htmlParts.push(
          `<pre><button class="copy-code-btn" type="button">${escHtml(tr("action.copy"))}</button><code class="lang-${escHtml(
            blk.lang
          )}">${escaped}</code></pre>`
        );
        continue;
      }
      const lines = blk.body.split("\n");
      let i = 0;
      while (i < lines.length) {
        const ln = lines[i];
        if (!ln.trim()) {
          i++;
          continue;
        }
        // Headings
        const hm = ln.match(headingPattern);
        if (hm) {
          const lvl = hm[1].length;
          htmlParts.push(`<h${lvl}>${inline(hm[2])}</h${lvl}>`);
          i++;
          continue;
        }
        // Blockquote
        if (ln.startsWith(">")) {
          const rawQlines = [];
          while (i < lines.length && lines[i].startsWith(">")) {
            rawQlines.push(lines[i].replace(/^>\s?/, ""));
            i++;
          }
          const qHtml = math
            ? math.renderBlockquoteLines(rawQlines, inline)
            : rawQlines.map((line) => inline(line)).join("<br>");
          htmlParts.push(`<blockquote>${qHtml}</blockquote>`);
          continue;
        }
        // Display math block ($$...$$ or \[...\], single-line or multi-line)
        const mathBlock = math?.matchDisplayBlock(lines, i);
        if (mathBlock) {
          htmlParts.push(math.renderDisplay(mathBlock.tex));
          i = mathBlock.nextIndex;
          continue;
        }
        // Simple markdown table
        if (ln.includes("|") && i + 1 < lines.length && /^\s*\|?[\s:-]+\|[\s|:-]+\s*$/.test(lines[i + 1])) {
          const headerCells = ln.split("|").map((c) => c.trim()).filter((_, idx, arr) => !(idx === 0 && !ln.trim().startsWith("|") ? false : false));
          const parseRow = (r) => {
            let s = r.trim();
            if (s.startsWith("|")) s = s.slice(1);
            if (s.endsWith("|")) s = s.slice(0, -1);
            return s.split("|").map((c) => c.trim());
          };
          const headers = parseRow(ln);
          i += 2;
          const rows = [];
          while (i < lines.length && lines[i].includes("|") && lines[i].trim()) {
            rows.push(parseRow(lines[i]));
            i++;
          }
          htmlParts.push(
            `<div class="md-table-wrap"><table><thead><tr>${headers
              .map((h) => `<th>${inline(h)}</th>`)
              .join("")}</tr></thead><tbody>${rows
              .map((r) => `<tr>${r.map((c) => `<td>${inline(c)}</td>`).join("")}</tr>`)
              .join("")}</tbody></table></div>`
          );
          continue;
        }
        if (isMarkdownThematicBreak(ln)) {
          htmlParts.push("<hr />");
          i++;
          continue;
        }
        if (parseMarkdownListLine(ln)) {
          const list = renderMarkdownList(lines, i, inline);
          htmlParts.push(list.html);
          i = list.index;
          continue;
        }
        // Paragraph
        const plines = [];
        while (
          i < lines.length &&
          lines[i].trim() &&
          !headingPattern.test(lines[i]) &&
          !lines[i].startsWith(">") &&
          !isMarkdownThematicBreak(lines[i]) &&
          !parseMarkdownListLine(lines[i]) &&
          !(math && math.matchDisplayBlock(lines, i))
        ) {
          plines.push(inline(lines[i]));
          i++;
        }
        // Dashes directly beneath paragraph text are a Setext heading underline.
        if (/^ {0,3}-{3,}[ \t]*$/.test(lines[i] || "")) {
          htmlParts.push(`<h2>${plines.join("<br>")}</h2>`);
          i++;
        } else {
          htmlParts.push(`<p>${plines.join("<br>")}</p>`);
        }
      }
    }
    if (!partitionBlocks) return htmlParts.join("");
    let blockIdx = 0;
    return htmlParts
      .map((part) => (part === "<hr />" ? part : `<div class="md-block" data-block-idx="${blockIdx++}">${part}</div>`))
      .join("");
  }

  function threadLookupSignature(threadLookup) {
    if (!threadLookup || !threadLookup.size) return "";
    const cached = threadLookupSigCache.get(threadLookup);
    if (cached !== undefined) return cached;
    const parts = [];
    for (const [id, thread] of threadLookup) {
      parts.push(`${id}:${thread?.role || ""}:${threadIndicatorStatus(thread)}:${displayThreadTitle(thread) || ""}`);
    }
    parts.sort();
    const sig = String(hashText(parts.join("|")));
    threadLookupSigCache.set(threadLookup, sig);
    return sig;
  }

  function renderMessageMarkdown(md, threadLookup, mediaContext, { cacheable = true, partitionBlocks = false } = {}) {
    const text = String(md ?? "");
    if (!text) return "";
    if (!cacheable || text.length > MARKDOWN_CACHE_MAX_CHARS) {
      return renderMarkdown(text, threadLookup, mediaContext, { partitionBlocks });
    }
    const lang = i18n?.getLang() || "";
    const projectId = mediaContext?.projectId ?? state.activeProjectId ?? "";
    const threadId = mediaContext?.threadId ?? state.activeThreadId ?? "";
    const directory = mediaContext?.directory ?? "";
    const modeFlag = partitionBlocks ? "b" : "p";
    const refSig = text.includes("thr_") ? threadLookupSignature(threadLookup) : "";
    const key = `${lang}\0${projectId}\0${threadId}\0${directory}\0${modeFlag}\0${refSig}\0${text}`;
    const hit = markdownHtmlCache.get(key);
    if (hit !== undefined) {
      markdownHtmlCache.delete(key);
      markdownHtmlCache.set(key, hit);
      return hit;
    }
    const html = renderMarkdown(text, threadLookup, mediaContext, { partitionBlocks });
    if (markdownHtmlCache.size >= MARKDOWN_CACHE_MAX) {
      const oldestKey = markdownHtmlCache.keys().next().value;
      if (oldestKey !== undefined) markdownHtmlCache.delete(oldestKey);
    }
    markdownHtmlCache.set(key, html);
    return html;
  }

  function toast(msg) {
    const el = document.createElement("div");
    el.className = "toast";
    el.textContent = msg;
    $("toast-container").appendChild(el);
    setTimeout(() => {
      if (!el.isConnected) return;
      if (window.matchMedia?.("(prefers-reduced-motion: reduce)")?.matches) {
        el.remove();
        return;
      }
      el.classList.add("is-leaving");
      const done = () => el.remove();
      el.addEventListener("transitionend", done, { once: true });
      setTimeout(done, 200);
    }, 3300);
  }

  // -------------------------------------------------------------------------
  // Safe Downloads for iOS Home-Screen Standalone PWA
  // -------------------------------------------------------------------------
  const DOWNLOAD_MIME_BY_EXT = {
    png: "image/png",
    jpg: "image/jpeg",
    jpeg: "image/jpeg",
    gif: "image/gif",
    webp: "image/webp",
    avif: "image/avif",
    bmp: "image/bmp",
    heic: "image/heic",
    heif: "image/heif",
    svg: "image/svg+xml",
    mp4: "video/mp4",
    m4v: "video/mp4",
    mov: "video/quicktime",
    webm: "video/webm",
    ogg: "video/ogg",
    mp3: "audio/mpeg",
    wav: "audio/wav",
    m4a: "audio/mp4",
    pdf: "application/pdf",
    md: "text/markdown",
    markdown: "text/markdown",
    txt: "text/plain",
    csv: "text/csv",
    json: "application/json",
    html: "text/html",
    htm: "text/html",
    xml: "application/xml",
    yaml: "text/yaml",
    yml: "text/yaml",
    zip: "application/zip",
    gz: "application/gzip",
    tar: "application/x-tar",
    doc: "application/msword",
    docx: "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
    xls: "application/vnd.ms-excel",
    xlsx: "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
    ppt: "application/vnd.ms-powerpoint",
    pptx: "application/vnd.openxmlformats-officedocument.presentationml.presentation",
  };

  let pendingDownloadToast = null;
  let standaloneDownloadSeq = 0;
  let standalonePwaDownloadsWired = false;

  function currentNavigator(win = window) {
    if (win && typeof win.navigator === "object" && win.navigator) return win.navigator;
    return typeof navigator !== "undefined" ? navigator : null;
  }

  function isStandalonePWA(win = window) {
    const nav = currentNavigator(win);
    return Boolean(nav?.standalone) || Boolean(win?.matchMedia?.("(display-mode: standalone)")?.matches);
  }

  function isIOSDevice(win = window) {
    const nav = currentNavigator(win);
    if (!nav) return false;
    const ua = String(nav.userAgent || "");
    const platform = String(nav.platform || "");
    const touchPoints = Number(nav.maxTouchPoints || 0);
    return /iPad|iPhone|iPod/.test(ua) || (platform === "MacIntel" && touchPoints > 1);
  }

  function isIOSStandalonePWA(win = window) {
    return isStandalonePWA(win) && isIOSDevice(win);
  }

  function sanitizeDownloadFilename(name) {
    const text = String(name ?? "").replace(/[\x00-\x1f\x7f]/g, "").trim();
    if (!text) return "";
    const parts = text.split(/[\\/]/).filter(Boolean);
    const leaf = parts.length ? parts[parts.length - 1] : text;
    if (leaf === "." || leaf === "..") return "";
    return leaf;
  }

  function parseContentDispositionFilename(header) {
    if (!header || typeof header !== "string") return "";
    const extMatch = header.match(/filename\*\s*=\s*(?:[^'\s;]*'[^'\s;]*')([^;\r\n]+)/i);
    if (extMatch && extMatch[1]) {
      const raw = extMatch[1].trim().replace(/^"(.*)"$/, "$1");
      try {
        const clean = sanitizeDownloadFilename(decodeURIComponent(raw));
        if (clean) return clean;
      } catch {
        const clean = sanitizeDownloadFilename(raw);
        if (clean) return clean;
      }
    }
    const quotedMatch = header.match(/filename\s*=\s*"((?:\\.|[^"\\])+)"/i);
    if (quotedMatch && quotedMatch[1]) {
      const clean = sanitizeDownloadFilename(quotedMatch[1].replace(/\\(.)/g, "$1"));
      if (clean) return clean;
    }
    const plainMatch = header.match(/filename\s*=\s*([^;\r\n]+)/i);
    if (plainMatch && plainMatch[1]) {
      const clean = sanitizeDownloadFilename(plainMatch[1].trim());
      if (clean) return clean;
    }
    return "";
  }

  function filenameFromUrl(url, win = window) {
    if (!url) return "";
    try {
      const base = win?.location?.href || "http://localhost/";
      const parsed = new URL(url, base);
      const pathParam = parsed.searchParams.get("path");
      if (pathParam) {
        const cleanParam = sanitizeDownloadFilename(pathParam);
        if (cleanParam) return cleanParam;
      }
      const seg = parsed.pathname.split("/").filter(Boolean).pop() || "";
      if (!seg || seg === "download" || seg === "export" || seg === "raw") return "";
      try {
        return sanitizeDownloadFilename(decodeURIComponent(seg));
      } catch {
        return sanitizeDownloadFilename(seg);
      }
    } catch {
      return "";
    }
  }

  function inferDownloadMimeType(filename, headerMime = "", blobType = "") {
    const normalize = (value) => String(value || "").split(";")[0].trim().toLowerCase();
    const fromHeader = normalize(headerMime);
    const fromBlob = normalize(blobType);
    const specific = (fromHeader && fromHeader !== "application/octet-stream")
      ? fromHeader
      : (fromBlob && fromBlob !== "application/octet-stream" ? fromBlob : "");
    if (specific) return specific;
    const match = String(filename || "").toLowerCase().match(/\.([a-z0-9]{1,10})$/);
    if (match && DOWNLOAD_MIME_BY_EXT[match[1]]) return DOWNLOAD_MIME_BY_EXT[match[1]];
    return fromHeader || fromBlob || "application/octet-stream";
  }

  function isDownloadAnchor(anchor, win = window) {
    if (!anchor || String(anchor.tagName || "").toLowerCase() !== "a") return false;
    const rawHref = anchor.getAttribute?.("href") ?? anchor.href ?? "";
    if (!rawHref || rawHref.startsWith("#") || /^\s*javascript:/i.test(rawHref)) return false;
    if (anchor.hasAttribute?.("download") || anchor.classList?.contains?.("download-btn")) return true;
    try {
      const base = win?.location?.href || "http://localhost/";
      const resolved = new URL(anchor.href || rawHref, base);
      const origin = win?.location?.origin;
      if (origin && resolved.origin !== origin) return false;
      if (resolved.searchParams.get("download") === "1") return true;
      if (/\/api\/projects\/[^/]+\/library\/[^/]+\/download$/.test(resolved.pathname) && resolved.searchParams.get("inline") !== "1") {
        return true;
      }
      if (/\/api\/threads\/[^/]+\/export$/.test(resolved.pathname)) return true;
    } catch {
      return false;
    }
    return false;
  }

  function openSafeFallbackUrl(url, win = window) {
    if (!url) return false;
    if (typeof win?.open === "function") {
      win.open(url, "_blank", "noopener,noreferrer");
      return true;
    }
    const link = document.createElement("a");
    link.href = url;
    link.target = "_blank";
    link.rel = "noopener noreferrer";
    if (link.style) link.style.display = "none";
    document.body?.appendChild?.(link);
    link.click?.();
    link.remove?.();
    return true;
  }

  function openSafeBlobFallback(blob, win = window) {
    const UrlApi = win?.URL || (typeof URL !== "undefined" ? URL : null);
    if (!blob || typeof UrlApi?.createObjectURL !== "function") return false;
    const objUrl = UrlApi.createObjectURL(blob);
    openSafeFallbackUrl(objUrl, win);
    if (typeof UrlApi.revokeObjectURL === "function") {
      setTimeout(() => {
        try { UrlApi.revokeObjectURL(objUrl); } catch {}
      }, 60000);
    }
    return true;
  }

  function setDownloadTriggerBusy(trigger, busy, token) {
    if (!trigger) return;
    if (busy) {
      if (trigger.dataset) {
        trigger.dataset.downloading = "1";
        trigger.dataset.downloadToken = token;
      }
      trigger.classList?.add("is-downloading");
      trigger.setAttribute?.("aria-busy", "true");
      trigger.setAttribute?.("aria-disabled", "true");
      return;
    }
    if (trigger.dataset?.downloadToken && trigger.dataset.downloadToken !== token) return;
    if (trigger.dataset) {
      delete trigger.dataset.downloading;
      delete trigger.dataset.downloadToken;
    }
    trigger.classList?.remove("is-downloading");
    trigger.removeAttribute?.("aria-busy");
    trigger.removeAttribute?.("aria-disabled");
  }

  function dismissPendingDownloadToast() {
    const active = pendingDownloadToast;
    pendingDownloadToast = null;
    active?.dismiss?.();
  }

  function showDownloadReadyToast({ file, url = "", nav = currentNavigator(), win = window }) {
    dismissPendingDownloadToast();
    const container = $("toast-container");
    if (!container || !file) return null;

    let pendingFile = file;
    let dismissed = false;

    const el = document.createElement("div");
    el.className = "toast toast-interactive toast-download-ready";
    el.setAttribute?.("role", "alert");

    const text = document.createElement("span");
    text.className = "toast-download-text";
    text.textContent = tr("download.readyToSave", { name: file.name });

    const actions = document.createElement("div");
    actions.className = "toast-download-actions";

    const actionBtn = document.createElement("button");
    actionBtn.type = "button";
    actionBtn.className = "toast-action-btn";
    actionBtn.textContent = tr("download.saveOrShare");

    const dismissBtn = document.createElement("button");
    dismissBtn.type = "button";
    dismissBtn.className = "toast-dismiss-btn";
    const closeLabel = tr("action.close");
    dismissBtn.title = closeLabel;
    dismissBtn.setAttribute?.("aria-label", closeLabel);
    dismissBtn.innerHTML = CLOSE_SVG;

    const dismiss = () => {
      if (dismissed) return;
      dismissed = true;
      pendingFile = null;
      if (pendingDownloadToast?.el === el) pendingDownloadToast = null;
      el.remove?.();
    };

    actionBtn.addEventListener("click", () => {
      const readyFile = pendingFile;
      if (!readyFile || actionBtn.disabled) return;
      actionBtn.disabled = true;
      let sharePromise;
      try {
        sharePromise = nav.share({ files: [readyFile], title: readyFile.name });
      } catch (err) {
        sharePromise = Promise.reject(err);
      }
      Promise.resolve(sharePromise).then(
        () => dismiss(),
        (err) => {
          dismiss();
          if (err?.name === "AbortError") return;
          if (url) {
            openSafeFallbackUrl(url, win);
          } else {
            toast(tr("download.failed", { msg: err?.message || String(err) }));
          }
        }
      );
    });

    dismissBtn.addEventListener("click", dismiss);

    actions.appendChild(actionBtn);
    actions.appendChild(dismissBtn);
    el.appendChild(text);
    el.appendChild(actions);
    container.appendChild(el);

    pendingDownloadToast = { el, actionBtn, dismissBtn, dismiss, hasFile: () => Boolean(pendingFile) };
    return pendingDownloadToast;
  }

  async function downloadInStandalonePwa({
    url = "",
    filename = "",
    blob = null,
    mimeType = "",
    trigger = null,
    win = window,
  } = {}) {
    if (trigger?.dataset?.downloading === "1") return { status: "busy" };

    const nav = currentNavigator(win);
    const FileCtor = win?.File || (typeof File !== "undefined" ? File : null);
    const hasShareApi = typeof nav?.share === "function"
      && typeof nav?.canShare === "function"
      && typeof FileCtor === "function";

    if (!hasShareApi) {
      if (url) {
        openSafeFallbackUrl(url, win);
        return { status: "fallback", method: "blank" };
      }
      if (blob) {
        openSafeBlobFallback(blob, win);
        return { status: "fallback", method: "blob-blank" };
      }
      return { status: "noop" };
    }

    const token = String(++standaloneDownloadSeq);
    setDownloadTriggerBusy(trigger, true, token);
    try {
      let payloadBlob = blob;
      let resolvedFilename = sanitizeDownloadFilename(filename);
      let resolvedMime = "";

      if (payloadBlob) {
        resolvedFilename = resolvedFilename || "download";
        resolvedMime = inferDownloadMimeType(resolvedFilename, mimeType, payloadBlob.type);
      } else {
        if (!url) return { status: "noop" };
        const fetchFn = typeof win?.fetch === "function" ? win.fetch.bind(win) : fetch;
        const res = await fetchFn(url, { credentials: "same-origin" });
        if (!res || !res.ok) {
          throw new Error(`HTTP ${res?.status || 0}`);
        }
        const cdHeader = res.headers?.get?.("Content-Disposition") || res.headers?.get?.("content-disposition") || "";
        const ctHeader = res.headers?.get?.("Content-Type") || res.headers?.get?.("content-type") || "";
        payloadBlob = await res.blob();
        resolvedFilename = parseContentDispositionFilename(cdHeader)
          || resolvedFilename
          || filenameFromUrl(url, win)
          || "download";
        resolvedMime = inferDownloadMimeType(resolvedFilename, ctHeader, payloadBlob?.type);
      }

      const file = new FileCtor([payloadBlob], resolvedFilename, { type: resolvedMime });
      let canShareFile = false;
      try {
        canShareFile = Boolean(nav.canShare({ files: [file] }));
      } catch {
        canShareFile = false;
      }

      if (!canShareFile) {
        if (url) {
          openSafeFallbackUrl(url, win);
          return { status: "fallback", method: "blank", filename: resolvedFilename, mimeType: resolvedMime };
        }
        openSafeBlobFallback(payloadBlob, win);
        return { status: "fallback", method: "blob-blank", filename: resolvedFilename, mimeType: resolvedMime };
      }

      try {
        await nav.share({ files: [file], title: resolvedFilename });
        dismissPendingDownloadToast();
        return { status: "shared", filename: resolvedFilename, mimeType: resolvedMime };
      } catch (err) {
        if (err?.name === "AbortError") {
          return { status: "aborted", filename: resolvedFilename, mimeType: resolvedMime };
        }
        if (err?.name === "NotAllowedError") {
          showDownloadReadyToast({ file, url, nav, win });
          return { status: "ready", filename: resolvedFilename, mimeType: resolvedMime };
        }
        if (url) {
          openSafeFallbackUrl(url, win);
          return { status: "fallback", method: "blank", filename: resolvedFilename, mimeType: resolvedMime };
        }
        toast(tr("download.failed", { msg: err?.message || String(err) }));
        return { status: "error", error: err };
      }
    } catch (err) {
      toast(tr("download.failed", { msg: err?.message || String(err) }));
      return { status: "error", error: err };
    } finally {
      setDownloadTriggerBusy(trigger, false, token);
    }
  }

  async function triggerSafeDownload(options = {}) {
    const win = options.win || window;
    if (isIOSStandalonePWA(win)) {
      return downloadInStandalonePwa(options);
    }
    const { url = "", blob = null, filename = "" } = options;
    const UrlApi = win?.URL || (typeof URL !== "undefined" ? URL : null);
    let href = url;
    let revokeUrl = "";
    if (!href && blob && typeof UrlApi?.createObjectURL === "function") {
      href = UrlApi.createObjectURL(blob);
      revokeUrl = href;
    }
    if (!href) return { status: "noop" };
    const link = document.createElement("a");
    link.href = href;
    const cleanName = sanitizeDownloadFilename(filename);
    if (cleanName) link.download = cleanName;
    else link.setAttribute?.("download", "");
    if (link.style) link.style.display = "none";
    document.body?.appendChild?.(link);
    link.click?.();
    link.remove?.();
    if (revokeUrl && typeof UrlApi?.revokeObjectURL === "function") {
      setTimeout(() => {
        try { UrlApi.revokeObjectURL(revokeUrl); } catch {}
      }, 1000);
    }
    return { status: "native", filename: cleanName };
  }

  function handleStandalonePwaDownloadClick(event, win = window) {
    if (!event || event.defaultPrevented) return false;
    if (!isIOSStandalonePWA(win)) return false;
    if (event.button && event.button !== 0) return false;
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return false;
    const target = event.target;
    const targetEl = target?.closest ? target : target?.parentElement;
    const anchor = targetEl?.closest
      ? targetEl.closest("a")
      : (String(target?.tagName || "").toLowerCase() === "a" ? target : null);
    if (!isDownloadAnchor(anchor, win)) return false;
    event.preventDefault();
    if (anchor.dataset?.downloading === "1") return true;
    const url = anchor.href || anchor.getAttribute?.("href") || "";
    const filename = anchor.getAttribute?.("download") || anchor.download || "";
    void downloadInStandalonePwa({ url, filename, trigger: anchor, win });
    return true;
  }

  function wireStandalonePwaDownloads() {
    if (standalonePwaDownloadsWired) return;
    standalonePwaDownloadsWired = true;
    document.addEventListener("click", (event) => handleStandalonePwaDownloadClick(event), true);
  }

  function readLocal(key) {
    try {
      return localStorage.getItem(key);
    } catch {
      return null;
    }
  }

  function writeLocal(key, value) {
    try {
      if (value === null) localStorage.removeItem(key);
      else localStorage.setItem(key, value);
    } catch {
      // Storage can be disabled or full. The current session still works.
    }
  }

  function readPreference(name) {
    return readLocal(`terrace_${name}`) ?? readLocal(`agy_projects_${name}`);
  }

  function writePreference(name, value) {
    writeLocal(`terrace_${name}`, value);
  }

  function readDraft(threadId) {
    return state.draftsByThread[threadId] ?? readLocal(`terrace_draft_${threadId}`) ?? "";
  }

  function clearSubmittedDraftStorage(threadId, sent) {
    if (!sent.restorable || sent.storageCleared) return;
    const textKey = `terrace_draft_${threadId}`;
    const filesKey = `terrace_draft_attachments_${threadId}`;
    // Another tab can have saved a different draft for this thread.
    if (readLocal(textKey) === (sent.draft || null) && readLocal(filesKey) === sent.storedFiles) {
      writeLocal(textKey, null);
      writeLocal(filesKey, null);
      sent.storageCleared = true;
    }
  }

  function releaseStoredDraft(threadId) {
    const sent = state.submittedDrafts.get(threadId);
    if (!sent?.restorable) return;
    clearSubmittedDraftStorage(threadId, sent);
    sent.restorable = false;
  }

  function saveDraft(threadId, value, persist = true) {
    if (!threadId) return;
    if (persist) releaseStoredDraft(threadId);
    if (state.dismissedSlashDrafts.get(threadId) !== value) state.dismissedSlashDrafts.delete(threadId);
    state.draftsByThread[threadId] = value;
    if (persist) writeLocal(`terrace_draft_${threadId}`, value || null);
  }

  function readDraftAttachments(threadId) {
    const existing = state.attachmentsByThread[threadId];
    if (existing) return existing;
    try {
      const stored = JSON.parse(readLocal(`terrace_draft_attachments_${threadId}`));
      if (Array.isArray(stored) && stored.every((a) => typeof a?.id === "string")) {
        state.attachmentsByThread[threadId] = stored;
        return stored;
      }
    } catch {}
    return [];
  }

  function readPendingUploads(threadId) {
    return (threadId && state.pendingUploadsByThread[threadId]) || [];
  }

  function syncUploadsInFlightCount(threadId) {
    if (!threadId) return;
    const uploadingCount = readPendingUploads(threadId).filter((entry) => entry.status === "uploading").length;
    if (uploadingCount > 0) state.uploadsInFlight[threadId] = uploadingCount;
    else delete state.uploadsInFlight[threadId];
  }

  function reconcileComposerSlotOrder(threadId, attachments = readDraftAttachments(threadId), pending = readPendingUploads(threadId)) {
    if (!threadId) return [];
    const attIds = new Set(attachments.map((a) => a.id));
    const pendingIds = new Set(pending.map((u) => u.localId));
    const prev = state.composerSlotOrderByThread[threadId] || [];
    const next = [];
    const seenAtt = new Set();
    const seenPending = new Set();
    for (const slot of prev) {
      if (slot.kind === "att" && attIds.has(slot.id) && !seenAtt.has(slot.id)) {
        seenAtt.add(slot.id);
        next.push(slot);
      } else if (slot.kind === "pending" && pendingIds.has(slot.localId) && !seenPending.has(slot.localId)) {
        seenPending.add(slot.localId);
        next.push(slot);
      }
    }
    for (const att of attachments) {
      if (!seenAtt.has(att.id)) {
        seenAtt.add(att.id);
        next.push({ kind: "att", id: att.id });
      }
    }
    for (const entry of pending) {
      if (!seenPending.has(entry.localId)) {
        seenPending.add(entry.localId);
        next.push({ kind: "pending", localId: entry.localId });
      }
    }
    if (next.length) state.composerSlotOrderByThread[threadId] = next;
    else delete state.composerSlotOrderByThread[threadId];
    return next;
  }

  function cleanupPendingUploadsForThread(threadId) {
    if (!threadId) return;
    const list = state.pendingUploadsByThread[threadId] || [];
    for (const entry of list) {
      entry.cancelled = true;
      try { entry.controller?.abort(); } catch {}
      if (entry.previewUrl) {
        revokeObjectUrlSafely(entry.previewUrl);
        entry.previewUrl = "";
      }
    }
    delete state.pendingUploadsByThread[threadId];
    delete state.composerSlotOrderByThread[threadId];
    delete state.uploadsInFlight[threadId];
  }

  function saveDraftAttachments(threadId, attachments, persist = true) {
    const pane = paneForThread(threadId);
    if (persist) releaseStoredDraft(threadId);
    state.attachmentsByThread[threadId] = attachments;
    reconcileComposerSlotOrder(threadId, attachments);
    if (persist) writeLocal(
      `terrace_draft_attachments_${threadId}`,
      attachments.length ? JSON.stringify(attachments) : null
    );
    if (pane) renderPendingAttachments(pane);
  }

  function sanitizeCachedThreadMessages(messages) {
    if (!Array.isArray(messages)) return [];
    return messages
      .filter((m) => m && m.status !== "streaming" && !m._optimistic)
      .map((m) => {
        if (!Array.isArray(m.tool_calls) || !m.tool_calls.some((tool) => tool?.status === "running")) {
          return m;
        }
        return {
          ...m,
          tool_calls: m.tool_calls.map((tool) => (tool?.status === "running" ? { ...tool, status: "done" } : tool)),
        };
      });
  }

  function readThreadCache(threadId) {
    try {
      const snapshot = JSON.parse(readLocal(CACHE_PREFIX + threadId));
      if (!Array.isArray(snapshot?.messages)) return null;
      const valid = snapshot.messages.every((m) => typeof m?.id === "string" &&
        (m.content == null || typeof m.content === "string") &&
        [m.tool_calls, m.work_trace, m.attachments].every((items) =>
          items == null || (Array.isArray(items) && items.every((item) => item && typeof item === "object"))
        ));
      if (!valid) return null;
      return {
        ...snapshot,
        hasMore: Boolean(snapshot.hasMore),
        messages: sanitizeCachedThreadMessages(snapshot.messages),
      };
    } catch {
      return null;
    }
  }

  function cacheThreadMessages(threadId, messages) {
    const encoder = new TextEncoder();
    const buffer = new Uint8Array(CACHE_TOOL_MAX_BYTES);
    const sanitized = sanitizeCachedThreadMessages(messages);
    const compact = sanitized.slice(-CACHE_MAX_MESSAGES).map(({ hidden_context, ...message }) => ({
      ...message,
      has_hidden_context: Boolean(hidden_context || message.has_hidden_context),
      tool_calls: (message.tool_calls || []).map((tool) => {
        const output = String(tool.output ?? "");
        const { read } = encoder.encodeInto(output, buffer);
        return read < output.length
          ? { ...tool, output: output.slice(0, read), output_truncated: true }
          : tool;
      }),
    }));
    const history = typeof state !== "undefined" ? state?.historyByThread?.[threadId] : null;
    const hasMore = Boolean(history?.hasMore || sanitized.length > compact.length);
    const json = JSON.stringify({ savedAt: Date.now(), hasMore, messages: compact });
    if (encoder.encode(json).length > CACHE_MAX_BYTES) {
      writeLocal(CACHE_PREFIX + threadId, null);
      return;
    }

    try {
      const otherCaches = [];
      for (let i = 0; i < localStorage.length; i++) {
        const key = localStorage.key(i);
        if (!key?.startsWith(CACHE_PREFIX)) continue;
        const oldThreadId = key.slice(CACHE_PREFIX.length);
        if (oldThreadId === threadId) continue;
        otherCaches.push({ key, savedAt: readThreadCache(oldThreadId)?.savedAt || 0 });
      }
      otherCaches.sort((a, b) => b.savedAt - a.savedAt);
      for (const entry of otherCaches.slice(CACHE_MAX_THREADS - 1)) {
        localStorage.removeItem(entry.key);
      }
      localStorage.setItem(CACHE_PREFIX + threadId, json);
    } catch {
      // Cache writes are optional, including when available quota is exhausted.
    }
  }

  function sanitizeBootSnapshotProject(project) {
    if (!project || typeof project.id !== "string" || !project.id || typeof project.name !== "string") return null;
    return {
      id: project.id,
      name: project.name,
      theme_color: typeof project.theme_color === "string" ? project.theme_color : "",
      pinned: Boolean(project.pinned),
      coordinator_driver: typeof project.coordinator_driver === "string" ? project.coordinator_driver : "",
      coordinator_model: typeof project.coordinator_model === "string" ? project.coordinator_model : "",
      coordinator_effort: typeof project.coordinator_effort === "string" ? project.coordinator_effort : "",
      worker_driver: typeof project.worker_driver === "string" ? project.worker_driver : "",
      worker_model: typeof project.worker_model === "string" ? project.worker_model : "",
      worker_effort: typeof project.worker_effort === "string" ? project.worker_effort : "",
      approval_mode: typeof project.approval_mode === "string" ? project.approval_mode : "",
      coordinator_running_mode: typeof project.coordinator_running_mode === "string" ? project.coordinator_running_mode : "",
      workspace_path: typeof project.workspace_path === "string" ? project.workspace_path : "",
      updated_at: typeof project.updated_at === "string" ? project.updated_at : "",
    };
  }

  function sanitizeBootSnapshotThreadStatus(status) {
    if (status === "running" || status === "waiting_user") return "idle";
    return BOOT_SNAPSHOT_SAFE_STATUSES.has(status) ? status : "idle";
  }

  function sanitizeBootSnapshotThread(thread) {
    if (!thread || typeof thread.id !== "string" || !thread.id ||
        typeof thread.project_id !== "string" || !thread.project_id) return null;
    return {
      id: thread.id,
      project_id: thread.project_id,
      parent_thread_id: typeof thread.parent_thread_id === "string" ? thread.parent_thread_id : null,
      role: thread.role === "coordinator" ? "coordinator" : "worker",
      // Snapshots saved before peer coordinators always had a single default.
      channel_running_mode: thread.channel_running_mode || "",
      channel_dead_items: Number(thread.channel_dead_items) || 0,
      is_default: thread.role === "coordinator" && (thread.is_default === true || thread.is_default == null),
      handle: typeof thread.handle === "string" ? thread.handle : "",
      charter: typeof thread.charter === "string" ? thread.charter : "",
      title: typeof thread.title === "string" ? thread.title : "",
      status: sanitizeBootSnapshotThreadStatus(thread.status),
      last_turn_status: thread.status === "idle" && ["done", "interrupted"].includes(thread.last_turn_status)
        ? thread.last_turn_status : undefined,
      driver: typeof thread.driver === "string" ? thread.driver : "",
      model: typeof thread.model === "string" ? thread.model : "",
      effort: typeof thread.effort === "string" ? thread.effort : "",
      branch_name: typeof thread.branch_name === "string" ? thread.branch_name : "",
      base_branch: typeof thread.base_branch === "string" ? thread.base_branch : "",
      workspace_mode: typeof thread.workspace_mode === "string" ? thread.workspace_mode : "",
      worktree_cleaned: Boolean(thread.worktree_cleaned),
      updated_at: typeof thread.updated_at === "string" ? thread.updated_at : "",
      unread_count: Number.isFinite(thread.unread_count) && thread.unread_count > 0 ? Math.floor(thread.unread_count) : 0,
    };
  }

  function sanitizeBootSnapshotCatalog(catalog) {
    if (!catalog || !Array.isArray(catalog.drivers)) return null;
    const drivers = [];
    for (const d of catalog.drivers) {
      if (!d || typeof d.id !== "string" || !d.id) continue;
      const models = Array.isArray(d.models)
        ? d.models
            .filter((m) => m && typeof m.id === "string")
            .map((m) => {
              const entry = { id: m.id, label: typeof m.label === "string" ? m.label : m.id };
              if (Array.isArray(m.efforts) && m.efforts.length) {
                entry.efforts = m.efforts.filter((e) => typeof e === "string");
              }
              if (typeof m.default_effort === "string" && m.default_effort) {
                entry.default_effort = m.default_effort;
              }
              if (m.effort_models && typeof m.effort_models === "object") {
                const em = {};
                for (const [k, v] of Object.entries(m.effort_models)) {
                  if (typeof v === "string") em[k] = v;
                }
                if (Object.keys(em).length) entry.effort_models = em;
              }
              return entry;
            })
        : [];
      const driver = {
        id: d.id,
        label: typeof d.label === "string" ? d.label : d.id,
        available: d.available !== false,
        models,
      };
      if (Array.isArray(d.efforts) && d.efforts.length) {
        driver.efforts = d.efforts.filter((e) => typeof e === "string");
      }
      drivers.push(driver);
    }
    if (!drivers.length) return null;
    const defaults = catalog.defaults && typeof catalog.defaults === "object" ? { ...catalog.defaults } : {};
    return { drivers, defaults };
  }

  function buildBootSnapshot(input) {
    if (!input || !Array.isArray(input.projects) || !input.projects.length) return null;
    const projects = [];
    const seenProjects = new Set();
    for (const raw of input.projects) {
      const proj = sanitizeBootSnapshotProject(raw);
      if (!proj || seenProjects.has(proj.id)) continue;
      seenProjects.add(proj.id);
      projects.push(proj);
    }
    if (!projects.length) return null;
    const activeProjectId = typeof input.activeProjectId === "string" && seenProjects.has(input.activeProjectId)
      ? input.activeProjectId
      : null;
    if (!activeProjectId) return null;
    const threads = [];
    const seenThreads = new Set();
    for (const raw of Array.isArray(input.threads) ? input.threads : []) {
      const thread = sanitizeBootSnapshotThread(raw);
      if (!thread || thread.project_id !== activeProjectId || seenThreads.has(thread.id)) continue;
      seenThreads.add(thread.id);
      threads.push(thread);
    }
    const activeThreadId = typeof input.activeThreadId === "string" && seenThreads.has(input.activeThreadId)
      ? input.activeThreadId
      : null;
    if (!activeThreadId) return null;
    const workerCandidate = typeof input.activeWorkerId === "string" && seenThreads.has(input.activeWorkerId)
      ? threads.find((t) => t.id === input.activeWorkerId && t.role === "worker")
      : null;
    const savedAt = typeof input.savedAt === "number" && Number.isFinite(input.savedAt) ? input.savedAt : Date.now();
    return {
      version: BOOT_SNAPSHOT_VERSION,
      savedAt,
      user: typeof input.user === "string" ? input.user : "",
      projects,
      activeProjectId,
      activeProjectIsGit: Boolean(input.activeProjectIsGit),
      activeThreadId,
      activeWorkerId: workerCandidate ? workerCandidate.id : null,
      threads,
      catalog: sanitizeBootSnapshotCatalog(input.catalog),
    };
  }

  function serializeBootSnapshot(input) {
    const base = buildBootSnapshot(input);
    if (!base) return null;
    const encoder = new TextEncoder();
    const fits = (obj) => {
      const json = JSON.stringify(obj);
      return encoder.encode(json).length <= BOOT_SNAPSHOT_MAX_BYTES ? json : null;
    };

    let json = fits(base);
    if (json) return json;

    // 1. Drop optional catalog summary first.
    const slim = { ...base, catalog: null };
    json = fits(slim);
    if (json) return json;

    // 2. Trim threads while keeping activeThreadId, activeWorkerId, and coordinator.
    const keepIds = new Set([slim.activeThreadId, slim.activeWorkerId].filter(Boolean));
    const active = slim.threads.find((thread) => thread.id === slim.activeThreadId);
    const coord = ownerCoordinator(active, slim.threads);
    if (coord) keepIds.add(coord.id);
    const primary = defaultCoordinator(slim.threads);
    if (primary) keepIds.add(primary.id);
    const essentialThreads = slim.threads.filter((t) => keepIds.has(t.id));
    const otherActive = slim.threads.filter((t) => !keepIds.has(t.id) && t.status !== "resolved");
    const otherResolved = slim.threads.filter((t) => !keepIds.has(t.id) && t.status === "resolved");
    const rankedThreads = [...essentialThreads, ...otherActive, ...otherResolved];
    let hi = rankedThreads.length;
    while (hi > essentialThreads.length) {
      hi = Math.max(essentialThreads.length, Math.floor(hi * 0.6));
      slim.threads = rankedThreads.slice(0, hi);
      json = fits(slim);
      if (json) return json;
    }
    slim.threads = essentialThreads;
    json = fits(slim);
    if (json) return json;

    // 3. Trim non-active projects while preserving order and activeProjectId.
    const activeProj = slim.projects.find((p) => p.id === slim.activeProjectId);
    const otherProjects = slim.projects.filter((p) => p.id !== slim.activeProjectId);
    const rankedProjects = activeProj ? [activeProj, ...otherProjects] : otherProjects;
    let pHi = rankedProjects.length;
    while (pHi > 1) {
      pHi = Math.max(1, Math.floor(pHi * 0.6));
      const kept = new Set(rankedProjects.slice(0, pHi).map((p) => p.id));
      slim.projects = base.projects.filter((p) => kept.has(p.id));
      json = fits(slim);
      if (json) return json;
    }
    return null;
  }

  function readBootSnapshot(nowMs = Date.now()) {
    try {
      const raw = JSON.parse(readLocal(BOOT_SNAPSHOT_KEY));
      if (!raw || typeof raw !== "object" || raw.version !== BOOT_SNAPSHOT_VERSION) return null;
      if (typeof raw.savedAt !== "number" || !Number.isFinite(raw.savedAt)) return null;
      if (nowMs - raw.savedAt > BOOT_SNAPSHOT_MAX_AGE_MS) return null;
      return buildBootSnapshot(raw);
    } catch {
      return null;
    }
  }

  function hasBootUserMismatch(snapshotUser, serverUser) {
    const cached = String(snapshotUser || "").trim();
    const live = String(serverUser || "").trim();
    return Boolean(cached && live && cached !== live);
  }

  function resolveBootSnapshotHydration(snapshot, {
    attentionProject = null,
    hashThreadId = null,
    historyProjectId = null,
    historyWorkerId,
    lastPidPref = null,
    isDesktop = false,
  } = {}) {
    if (!snapshot || !Array.isArray(snapshot.projects) || !snapshot.projects.length ||
        !snapshot.activeProjectId || !snapshot.activeThreadId || !Array.isArray(snapshot.threads)) {
      return { mode: "none", reason: "invalid" };
    }
    const activeProject = snapshot.projects.find((p) => p.id === snapshot.activeProjectId);
    if (!activeProject) return { mode: "none", reason: "missing_project" };

    if (attentionProject && attentionProject !== snapshot.activeProjectId) {
      return { mode: "none", reason: "url_project_mismatch" };
    }
    if (historyProjectId && historyProjectId !== snapshot.activeProjectId) {
      return { mode: "none", reason: "history_project_mismatch" };
    }
    if (!attentionProject && !historyProjectId && !hashThreadId && lastPidPref && lastPidPref !== snapshot.activeProjectId) {
      return { mode: "none", reason: "pref_project_mismatch" };
    }

    const threadById = new Map(snapshot.threads.map((t) => [t.id, t]));
    if (!threadById.has(snapshot.activeThreadId)) {
      return { mode: "none", reason: "missing_thread" };
    }

    const coord = ownerCoordinator(threadById.get(snapshot.activeThreadId), snapshot.threads);
    let targetThreadId = snapshot.activeThreadId;
    if (hashThreadId && hashThreadId !== snapshot.activeThreadId) {
      const matchesOpenSplitPair = Boolean(
        isDesktop &&
        snapshot.activeWorkerId &&
        threadById.has(hashThreadId) &&
        ((hashThreadId === snapshot.activeWorkerId && ownerCoordinator(threadById.get(hashThreadId), snapshot.threads)?.id === coord?.id) ||
          (coord && hashThreadId === coord.id && snapshot.activeThreadId === snapshot.activeWorkerId))
      );
      if (!matchesOpenSplitPair) {
        return { mode: "none", reason: "url_thread_mismatch" };
      }
      targetThreadId = hashThreadId;
    }

    let workerId = null;
    const targetThread = threadById.get(targetThreadId);
    if (isDesktop && targetThread?.role === "coordinator") {
      // Hashless entries are pending project switches; their null worker is a placeholder.
      const hasHistoryPane = historyWorkerId !== undefined && Boolean(hashThreadId || historyWorkerId);
      const candidateWorkerId = historyProjectId === snapshot.activeProjectId && hasHistoryPane
        ? historyWorkerId
        : snapshot.activeWorkerId;
      if (candidateWorkerId) {
        const w = threadById.get(candidateWorkerId);
        if (w?.role === "worker" && w.status !== "resolved" && ownerCoordinator(w, snapshot.threads)?.id === targetThread.id) {
          workerId = w.id;
        }
      }
    }

    return {
      mode: "full",
      projectId: snapshot.activeProjectId,
      threadId: targetThreadId,
      workerId,
    };
  }

  function clearBootSnapshot() {
    if (bootSnapshotSaveTimer) {
      clearTimeout(bootSnapshotSaveTimer);
      bootSnapshotSaveTimer = null;
    }
    writeLocal(BOOT_SNAPSHOT_KEY, null);
  }

  function persistBootSnapshot() {
    if (bootSnapshotSaveTimer) {
      clearTimeout(bootSnapshotSaveTimer);
      bootSnapshotSaveTimer = null;
    }
    if (state.bootHydratedFromSnapshot) return false;
    if (!state.projects.length) {
      writeLocal(BOOT_SNAPSHOT_KEY, null);
      return false;
    }
    if (!state.activeProjectId || !state.activeThreadId || !state.threads.length) return false;
    const json = serializeBootSnapshot({
      user: state.user,
      projects: state.projects,
      activeProjectId: state.activeProjectId,
      activeProjectIsGit: state.activeProjectIsGit,
      activeThreadId: state.activeThreadId,
      activeWorkerId: hasSplitView() ? conversationPanes.worker?.activeThreadId || null : null,
      threads: state.threads,
      catalog: metaLoaded ? state.catalog : null,
    });
    if (!json) {
      writeLocal(BOOT_SNAPSHOT_KEY, null);
      return false;
    }
    writeLocal(BOOT_SNAPSHOT_KEY, json);
    return true;
  }

  function scheduleBootSnapshotSave() {
    if (state.bootHydratedFromSnapshot) return;
    if (!state.projects.length) {
      clearBootSnapshot();
      return;
    }
    if (bootSnapshotSaveTimer) clearTimeout(bootSnapshotSaveTimer);
    bootSnapshotSaveTimer = setTimeout(() => {
      bootSnapshotSaveTimer = null;
      persistBootSnapshot();
    }, BOOT_SNAPSHOT_WRITE_DEBOUNCE_MS);
  }

  function flushBootSnapshotSave() {
    if (!bootSnapshotSaveTimer) return;
    persistBootSnapshot();
  }

  function clearAllThreadMessageCaches() {
    try {
      const toDelete = [];
      for (let i = 0; i < localStorage.length; i++) {
        const key = localStorage.key(i);
        if (!key) continue;
        if (key.startsWith(CACHE_PREFIX) ||
            key.startsWith("terrace_last_tid_") ||
            key.startsWith("terrace_last_worker_tid_") ||
            key.startsWith("agy_projects_last_tid_") ||
            key.startsWith("agy_projects_last_worker_tid_")) {
          toDelete.push(key);
        }
      }
      for (const key of toDelete) localStorage.removeItem(key);
    } catch {
      // Ignore storage failures.
    }
    writeLocal("terrace_last_pid", null);
    writeLocal("agy_projects_last_pid", null);
    writeLocal(PROJECT_COLORS_STORAGE_KEY, null);
  }

  function clearUserScopedCaches({ keepProjects = false } = {}) {
    clearBootSnapshot();
    clearAllThreadMessageCaches();
    state.projectLoadSeq++;
    state.projectRevalidateSeq++;
    projectSnapshotCache.clear();
    projectSnapshotInFlight.clear();
    state.bootHydratedFromSnapshot = false;
    state.bootSnapshotUser = "";
    state.bootSnapshotProjectId = null;
    state.bootHydratedHadActiveWorker = false;
    state.bootHydratedImplicitWorkerId = null;
    state.bootNeedsResync = false;
    if (!keepProjects) state.projects = [];
    for (const thread of state.threads.slice()) {
      forgetThread(thread.id);
    }
    resetProjectSwitchUi();
    state.activeProjectId = null;
    state.activeProject = null;
    state.activeProjectIsGit = false;
    state.threads = [];
    state.messagesByThread = {};
    state.historyByThread = {};
    state.loadedThreads.clear();
    state.queueByThread = {};
    state.readDividerByThread = {};
    state.memory = [];
    state.library = [];
    state.memoryProjectId = null;
    state.libraryProjectId = null;
    state.recentThreads = [];
    applyActiveProjectAccent(null);
    layoutConversations();
    renderProjectPicker();
    renderSidebarThreads();
    renderChatHeader(conversationPanes.coordinator);
  }

  function clearStaleHydratedProject(projectId) {
    if (projectId) {
      projectSnapshotCache.delete(projectId);
      clearProjectThreadPreferences(projectId);
      writeStoredProjectColor(projectId, "");
    }
    for (const thread of state.threads.slice()) {
      forgetThread(thread.id);
    }
    resetProjectSwitchUi();
    state.activeProjectId = null;
    state.activeProject = null;
    state.activeProjectIsGit = false;
    state.threads = [];
    state.memory = [];
    state.library = [];
    state.memoryProjectId = null;
    state.libraryProjectId = null;
    state.bootHydratedFromSnapshot = false;
    state.bootSnapshotProjectId = null;
    state.bootHydratedHadActiveWorker = false;
    state.bootHydratedImplicitWorkerId = null;
  }

  async function apiJson(path, opts = {}, parse) {
    const res = await fetch(API(path), {
      headers: { "Content-Type": "application/json", ...(opts.headers || {}) },
      ...opts,
    });
    const read = async () => parse ? parse(await res.text()) : res.json();
    if (!res.ok) {
      let detail = `${res.status} ${res.statusText}`;
      let data;
      try {
        data = await read();
        detail = data.detail || data.error || detail;
      } catch (_) {}
      throw Object.assign(new Error(detail), { status: res.status, data });
    }
    return read();
  }

  function fmtTokens(n) {
    if (!n) return "0";
    if (n >= 1000000) return `${(n / 1000000).toFixed(1)}M`;
    if (n >= 1000) return `${(n / 1000).toFixed(1)}k`;
    return String(n);
  }

  function fmtBytes(n) {
    if (!n) return "0 B";
    if (n >= 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(1)} MB`;
    if (n >= 1024) return `${(n / 1024).toFixed(1)} KB`;
    return `${n} B`;
  }

  function shortTime(iso) {
    if (!iso) return "";
    try {
      const d = new Date(iso);
      return d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
    } catch {
      return "";
    }
  }

  function fullTime(iso) {
    if (!iso) return "";
    try {
      const d = new Date(iso);
      if (Number.isNaN(d.getTime())) return "";
      return d.toLocaleString([], {
        year: "numeric",
        month: "short",
        day: "numeric",
        hour: "2-digit",
        minute: "2-digit",
      });
    } catch {
      return "";
    }
  }

  function formatRelativeTime(iso, nowMs = Date.now()) {
    if (!iso) return "";
    const ts = Date.parse(iso);
    if (!Number.isFinite(ts)) return "";
    const diffSec = Math.floor((nowMs - ts) / 1000);
    if (diffSec < 60) return tr("time.justNow");
    if (diffSec < 3600) return tr("time.minutesAgo", { n: Math.floor(diffSec / 60) });
    if (diffSec < 86400) return tr("time.hoursAgo", { n: Math.floor(diffSec / 3600) });
    if (diffSec < 86400 * 7) return tr("time.daysAgo", { n: Math.floor(diffSec / 86400) });
    try {
      const d = new Date(ts);
      return d.toLocaleDateString([], { month: "short", day: "numeric" });
    } catch {
      return "";
    }
  }

  function localDateKey(isoOrMs) {
    if (isoOrMs == null || isoOrMs === "") return "";
    const d = typeof isoOrMs === "number" ? new Date(isoOrMs) : new Date(isoOrMs);
    if (Number.isNaN(d.getTime())) return "";
    const y = d.getFullYear();
    const m = String(d.getMonth() + 1).padStart(2, "0");
    const day = String(d.getDate()).padStart(2, "0");
    return `${y}-${m}-${day}`;
  }

  function formatDateDividerLabel(iso, nowMs = Date.now()) {
    const targetKey = localDateKey(iso);
    if (!targetKey) return "";
    const todayDate = new Date(nowMs);
    if (targetKey === localDateKey(todayDate.getTime())) return tr("date.today");
    const yesterdayDate = new Date(todayDate.getFullYear(), todayDate.getMonth(), todayDate.getDate() - 1);
    if (targetKey === localDateKey(yesterdayDate.getTime())) return tr("date.yesterday");
    const d = new Date(iso);
    const locale = i18n?.getLang() === "zh" ? "zh-CN" : "en-US";
    const sameYear = d.getFullYear() === todayDate.getFullYear();
    try {
      return d.toLocaleDateString(
        locale,
        sameYear ? { month: "short", day: "numeric" } : { year: "numeric", month: "short", day: "numeric" }
      );
    } catch {
      return targetKey;
    }
  }

  function buildDateDivider(iso, dateKey = localDateKey(iso)) {
    const wrap = document.createElement("div");
    wrap.className = "date-divider";
    wrap.setAttribute("role", "separator");
    wrap.dataset.dateKey = dateKey;
    const label = document.createElement("span");
    label.className = "date-divider-label";
    label.textContent = formatDateDividerLabel(iso);
    wrap.appendChild(label);
    return wrap;
  }

  function refreshRelativeTimes() {
    if (typeof document === "undefined" || document.hidden) return;
    const now = Date.now();
    document.querySelectorAll("time.msg-rel-time[data-iso]").forEach((el) => {
      const next = formatRelativeTime(el.dataset.iso, now);
      if (next && el.textContent !== next) el.textContent = next;
    });
  }

  if (typeof window !== "undefined" && typeof window.setInterval === "function") {
    window.setInterval(refreshRelativeTimes, 30000);
  }

  // -------------------------------------------------------------------------
  // Driver / Model Selector Helpers
  // -------------------------------------------------------------------------
  function populateDriverSelect(selectEl, selectedDriver) {
    selectEl.innerHTML = "";
    for (const d of state.catalog.drivers || []) {
      if (d.id === "agy" && d.available === false && selectedDriver !== "agy") continue;
      const opt = document.createElement("option");
      opt.value = d.id;
      opt.disabled = d.available === false;
      opt.textContent = opt.disabled ? tr("project.driverUnavailable", { label: d.label }) : d.label;
      selectEl.appendChild(opt);
    }
    selectEl.value = selectedDriver ?? "";
  }

  function populateModelSelect(selectEl, driverId, selectedModel, { resolveVariant = false } = {}) {
    const drv = (state.catalog.drivers || []).find((d) => d.id === driverId) || state.catalog.drivers[0];
    const models = drv ? drv.models : [];
    const matched = resolveVariant && selectedModel ? findCatalogModel(drv?.id || driverId, selectedModel) : null;
    const effectiveModel = matched ? matched.model.id : selectedModel;
    selectEl.innerHTML = "";
    let found = false;
    for (const m of models) {
      const opt = document.createElement("option");
      opt.value = m.id;
      opt.textContent = m.label;
      if (m.id === effectiveModel) {
        opt.selected = true;
        found = true;
      }
      selectEl.appendChild(opt);
    }
    if (effectiveModel && !found) {
      const opt = document.createElement("option");
      opt.value = effectiveModel;
      opt.textContent = effectiveModel;
      opt.selected = true;
      selectEl.appendChild(opt);
    }
  }

  function populateEffortSelect(selectEl, driverId, selectedEffort = "", modelId = "", { disableWhenEmpty = false } = {}) {
    if (!selectEl) return;
    const field = selectEl.closest(".field");
    const efforts = driverId ? supportedEffortsForModel(driverId, modelId) : [];
    const found = driverId ? findCatalogModel(driverId, modelId ?? "") : null;
    const grouped = Boolean(found && isGroupedEffortModel(found.model));
    selectEl.innerHTML = "";
    if (!efforts.length) {
      if (disableWhenEmpty) {
        field?.classList.remove("hidden");
        const opt = document.createElement("option");
        opt.value = "";
        if (opt.dataset) opt.dataset.i18n = EFFORT_LABEL_KEYS[""];
        opt.textContent = effortDisplayLabel("");
        opt.selected = true;
        selectEl.appendChild(opt);
        selectEl.disabled = true;
      } else {
        selectEl.disabled = false;
        field?.classList.add("hidden");
      }
      return;
    }
    selectEl.disabled = false;
    field?.classList.remove("hidden");
    const items = grouped ? efforts : ["", ...efforts];
    let active;
    if (grouped) {
      active = efforts.includes(selectedEffort)
        ? selectedEffort
        : (nearestEffort(selectedEffort, efforts) || found.variantEffort || found.model.default_effort || efforts[0]);
    } else {
      active = efforts.includes(selectedEffort) ? selectedEffort : nearestEffort(selectedEffort, efforts);
    }
    for (const value of items) {
      const opt = document.createElement("option");
      opt.value = value;
      const labelKey = EFFORT_LABEL_KEYS[value || ""];
      if (labelKey && opt.dataset) opt.dataset.i18n = labelKey;
      opt.textContent = effortDisplayLabel(value);
      opt.selected = value === active;
      selectEl.appendChild(opt);
    }
  }

  function resolveProjectRuntimeSelection(driverEl, modelEl, effortEl) {
    const driver = driverEl?.value || "";
    let model = modelEl?.value || "";
    let effort = (!effortEl || effortEl.disabled || effortEl.closest?.(".field")?.classList.contains("hidden"))
      ? ""
      : (effortEl.value || "");
    const found = driver ? findCatalogModel(driver, model) : null;
    if (found && isGroupedEffortModel(found.model)) {
      model = found.model.effort_models[effort] || model;
      effort = "";
    } else if (effort) {
      const supported = supportedEffortsForModel(driver, model);
      if (!supported.includes(effort)) {
        effort = nearestEffort(effort, supported);
      }
    }
    return { driver, model, effort };
  }

  // -------------------------------------------------------------------------
  // Rendering
  // -------------------------------------------------------------------------
  const projectPicker = {
    reordering: false, dragging: null, pending: null, revision: 0, listRequest: 0, appliedListRequest: 0,
  };
  const pendingProjectPins = new Map();
  const projectRowMarkup = new WeakMap();
  const PIN_SVG = `<svg class="ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M8 4h8l-1 7 3 3v2H6v-2l3-3-1-7Zm4 12v5"/></svg>`;
  const UNPIN_SVG = `<svg class="ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M9 4h7l-1 7 3 3v1M6 14v2h9m-3 0v5M4 4l16 16"/></svg>`;
  const PROJECT_PAGE_SVG = `<svg class="ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M3 6h5.75M13.25 6H21M3 12h10.75M18.25 12H21M3 18h3.75M11.25 18H21"/><circle cx="11" cy="6" r="2.25"/><circle cx="16" cy="12" r="2.25"/><circle cx="9" cy="18" r="2.25"/></svg>`;
  const workspaceBasename = (path = "") => path.replace(/\/+$/, "").split("/").pop() || path;

  function moveProject(projects, fromId, toId, after = false) {
    const from = projects.findIndex((project) => project.id === fromId);
    const to = projects.findIndex((project) => project.id === toId);
    if (from === -1 || to === -1 || from === to) return projects;
    const insertAt = to + Number(after) - Number(from < to);
    if (insertAt === from) return projects;
    const next = projects.slice();
    next.splice(insertAt, 0, next.splice(from, 1)[0]);
    return next;
  }

  function settleProjectOrder(current, pending, { projects, failed = false } = {}) {
    if (current !== pending.optimistic) return current;
    if (failed) return pending.previous;
    return Array.isArray(projects) ? projects : current;
  }

  function isProjectPinned(project) {
    const pending = pendingProjectPins.get(project.id);
    return pending?.optimistic ? pending.pinned : Boolean(project.pinned);
  }

  function projectPageButton(project, pinnedRow = false) {
    const title = escHtml(tr("projectPage.nav"));
    const label = escHtml(tr("projectPage.openNamed", { name: project.name }));
    return `<button type="button" class="icon-btn project-page-trigger${pinnedRow ? " pinned-project-page" : ""}"
      aria-haspopup="dialog" aria-controls="project-page"
      aria-label="${label}" title="${title}">${PROJECT_PAGE_SVG}</button>`;
  }

  function projectPinButton(project, quick = false) {
    const pinned = isProjectPinned(project);
    const title = escHtml(pinned ? tr("project.unpin") : tr("project.pin"));
    const label = escHtml(tr(quick ? "project.unpinNamed" : "project.pinNamed", { name: project.name }));
    const pressed = quick ? "" : ` aria-pressed="${pinned}"`;
    return `<button type="button" class="icon-btn project-pin-toggle${quick ? " pinned-project-unpin" : ""}"
      ${pressed} aria-disabled="${pendingProjectPins.has(project.id)}"
      aria-label="${label}" title="${title}">${quick ? UNPIN_SVG : PIN_SVG}</button>`;
  }

  function projectStatusBadges(project, storedColors = null) {
    const { needs_input_count: attention, running_count: running } = project;
    const attentionLabel = attention > 0 ? escHtml(tr("attention.count", { n: attention })) : "";
    const color = running > 0 ? resolveDisplayProjectColor(project, storedColors) : "";
    return `${attentionLabel ? `<span class="attention-pill project-attention-count" aria-label="${attentionLabel}" title="${attentionLabel}">${attention}</span>` : ""}
      ${running > 0 ? `<span class="project-running-count" data-project-color="${color}" aria-label="${escHtml(tr("project.runningCount", { n: running }))}">${running}</span>` : ""}`;
  }

  function renderProjectRows(list, projects, renderRow, storedColors = null) {
    const rows = new Map([...list.children].map((row) => [row.dataset.projectId, row]));
    const ids = new Set(projects.map((project) => project.id));
    const colorMap = storedColors || readStoredProjectColors();
    for (const [id, row] of rows) {
      if (!ids.has(id)) row.remove();
    }
    for (const [index, project] of projects.entries()) {
      let row = rows.get(project.id);
      const markup = renderRow(project);
      const badges = projectStatusBadges(project, colorMap);
      const previous = projectRowMarkup.get(row);
      // Count refreshes must keep the button under a pointer press attached.
      // Replace a row only when the controls or the project itself change.
      if (previous?.markup !== markup) {
        const template = document.createElement("template");
        template.innerHTML = markup;
        const next = template.content.firstElementChild;
        row?.replaceWith(next);
        row = next;
      }
      if (previous?.markup !== markup || previous.badges !== badges) {
        row.querySelector(".project-status-badges").innerHTML = badges;
        projectRowMarkup.set(row, { markup, badges });
      }
      const current = list.children[index] || null;
      if (row !== current) list.insertBefore(row, current);
    }
  }

  const displayProjectId = () => state.pendingProjectId || state.activeProjectId;

  const PROJECT_COLOR_PRESETS = [
    { id: "pine", labelKey: "project.color.pine" },
    { id: "blue", labelKey: "project.color.blue" },
    { id: "indigo", labelKey: "project.color.indigo" },
    { id: "violet", labelKey: "project.color.violet" },
    { id: "rose", labelKey: "project.color.rose" },
    { id: "amber", labelKey: "project.color.amber" },
    { id: "teal", labelKey: "project.color.teal" },
    { id: "stone", labelKey: "project.color.stone" },
  ];
  const PROJECT_COLOR_IDS = new Set(PROJECT_COLOR_PRESETS.map((preset) => preset.id));
  const PROJECT_COLORS_STORAGE_KEY = "terrace_project_colors";
  const pendingProjectColors = new Map();
  let projectModalColor = "";

  function normalizeProjectColor(color) {
    if (typeof color !== "string") return "";
    const normalized = color.trim().toLowerCase();
    return PROJECT_COLOR_IDS.has(normalized) ? normalized : "";
  }

  function readStoredProjectColors() {
    const raw = readLocal(PROJECT_COLORS_STORAGE_KEY);
    if (!raw) return {};
    try {
      const parsed = JSON.parse(raw);
      if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return {};
      const out = {};
      for (const [projectId, value] of Object.entries(parsed)) {
        const valid = normalizeProjectColor(value);
        if (projectId && valid) out[projectId] = valid;
      }
      return out;
    } catch {
      return {};
    }
  }

  function writeStoredProjectColor(projectId, color) {
    if (!projectId) return {};
    const map = readStoredProjectColors();
    const valid = normalizeProjectColor(color);
    if (valid) map[projectId] = valid;
    else delete map[projectId];
    const keys = Object.keys(map);
    writeLocal(PROJECT_COLORS_STORAGE_KEY, keys.length ? JSON.stringify(map) : null);
    return map;
  }

  function syncStoredProjectColors(projects, pendingMap = null) {
    if (!Array.isArray(projects)) return readStoredProjectColors();
    const serverAuthoritative = projects.some((project) => project && typeof project.theme_color === "string");
    if (!serverAuthoritative) return readStoredProjectColors();
    const existing = readStoredProjectColors();
    const next = {};
    for (const project of projects) {
      if (!project?.id) continue;
      const pending = pendingMap?.get?.(project.id);
      if (pending) {
        const pendingColor = normalizeProjectColor(pending.color);
        if (pendingColor) next[project.id] = pendingColor;
        continue;
      }
      if (typeof project.theme_color === "string") {
        const valid = normalizeProjectColor(project.theme_color);
        if (valid) next[project.id] = valid;
      } else if (existing[project.id]) {
        next[project.id] = existing[project.id];
      }
    }
    const keys = Object.keys(next);
    const serialized = keys.length ? JSON.stringify(next) : null;
    if (readLocal(PROJECT_COLORS_STORAGE_KEY) !== serialized) {
      writeLocal(PROJECT_COLORS_STORAGE_KEY, serialized);
    }
    return next;
  }

  function hashProjectColor(seed) {
    const text = String(seed || "");
    let hash = 2166136261;
    for (let i = 0; i < text.length; i++) {
      hash ^= text.charCodeAt(i);
      hash = Math.imul(hash, 16777619);
    }
    return PROJECT_COLOR_PRESETS[(hash >>> 0) % PROJECT_COLOR_PRESETS.length].id;
  }

  function resolveProjectColor(project, storedMap = null) {
    if (!project) return "stone";
    if (typeof project.theme_color === "string") {
      const fromProject = normalizeProjectColor(project.theme_color);
      return fromProject || hashProjectColor(project.id || project.name || "");
    }
    const map = storedMap && typeof storedMap === "object" ? storedMap : readStoredProjectColors();
    const fromStorage = normalizeProjectColor(map[project.id]);
    if (fromStorage) return fromStorage;
    return hashProjectColor(project.id || project.name || "");
  }

  function syncProjectColorCache(projects) {
    return syncStoredProjectColors(projects, pendingProjectColors);
  }

  function syncProjectColorCacheEntry(project) {
    if (!project?.id || typeof project.theme_color !== "string") return;
    if (pendingProjectColors.has(project.id)) return;
    writeStoredProjectColor(project.id, project.theme_color);
  }

  function getExplicitProjectColor(project, storedMap = null) {
    if (!project?.id) return "";
    const pending = pendingProjectColors.get(project.id);
    if (pending) return normalizeProjectColor(pending.color);
    if (typeof project.theme_color === "string") return normalizeProjectColor(project.theme_color);
    const map = storedMap && typeof storedMap === "object" ? storedMap : readStoredProjectColors();
    return normalizeProjectColor(map[project.id]);
  }

  function effectiveProjectForColor(project) {
    if (!project?.id) return project;
    const pending = pendingProjectColors.get(project.id);
    if (!pending) return project;
    return { ...project, theme_color: pending.color };
  }

  function resolveDisplayProjectColor(project, storedMap = null) {
    if (!project) return "stone";
    const target = effectiveProjectForColor(project);
    return normalizeProjectColor(resolveProjectColor(target, storedMap)) || "stone";
  }

  function projectColorDotHtml(color) {
    const safe = normalizeProjectColor(color) || "stone";
    return `<span class="project-color-dot" data-project-color-dot data-project-color="${safe}" aria-hidden="true"></span>`;
  }

  function applyActiveProjectAccent(projectOverride = null) {
    const currentId = displayProjectId();
    const baseTarget = projectOverride || state.projects.find((item) => item.id === currentId) || state.activeProject;
    const color = resolveDisplayProjectColor(baseTarget);
    document.documentElement.dataset.projectAccent = color;
    const switcherDot = $("project-switcher-dot");
    if (switcherDot) {
      switcherDot.classList.toggle("hidden", !baseTarget);
      switcherDot.dataset.projectColor = color;
    }
    const pageDot = $("project-page-dot");
    if (pageDot) {
      pageDot.classList.toggle("hidden", !baseTarget);
      pageDot.dataset.projectColor = color;
    }
    return color;
  }

  function renderProjectColorPicker(prefix, project = null) {
    const group = $(`${prefix}-color-picker`);
    const autoBtn = $(`${prefix}-color-auto`);
    if (!group) return;
    const isNew = !project?.id;
    const storedMap = readStoredProjectColors();
    let customColor = "";
    let effectiveColor = "";
    if (isNew) {
      customColor = normalizeProjectColor(projectModalColor);
      effectiveColor = customColor;
    } else {
      const live = effectiveProjectForColor(project);
      customColor = getExplicitProjectColor(live, storedMap);
      effectiveColor = resolveProjectColor(live, storedMap);
    }
    const activeCheckId = effectiveColor || "";
    const focusableId = activeCheckId || PROJECT_COLOR_PRESETS[0].id;
    const existingSwatches = group.querySelectorAll("[data-color-swatch]");
    if (existingSwatches.length === PROJECT_COLOR_PRESETS.length) {
      PROJECT_COLOR_PRESETS.forEach((preset, idx) => {
        const btn = existingSwatches[idx];
        const checked = preset.id === activeCheckId;
        const label = tr(preset.labelKey);
        btn.setAttribute("aria-checked", String(checked));
        btn.tabIndex = preset.id === focusableId ? 0 : -1;
        btn.setAttribute("aria-label", label);
        btn.title = label;
      });
    } else {
      group.innerHTML = PROJECT_COLOR_PRESETS.map((preset) => {
        const checked = preset.id === activeCheckId;
        const label = escHtml(tr(preset.labelKey));
        const tabIndex = preset.id === focusableId ? "0" : "-1";
        return `<button type="button" class="project-color-swatch" role="radio"
          aria-checked="${checked}" tabindex="${tabIndex}"
          data-project-color="${preset.id}" data-color-swatch="${preset.id}"
          aria-label="${label}" title="${label}">
          <svg class="ico swatch-check" viewBox="0 0 24 24" aria-hidden="true"><path d="M20 6 9 17l-5-5"/></svg>
        </button>`;
      }).join("");
    }
    if (autoBtn) {
      const isAuto = !customColor;
      autoBtn.setAttribute("aria-pressed", String(isAuto));
      autoBtn.disabled = isAuto;
    }
  }

  async function persistProjectThemeColor(projectId, color) {
    const normalized = normalizeProjectColor(color);
    const existing = pendingProjectColors.get(projectId);
    if (existing) {
      existing.color = normalized;
      existing.dirty = true;
      return;
    }
    const entry = {
      color: normalized,
      dirty: true,
      previousStored: readStoredProjectColors()[projectId] || "",
    };
    pendingProjectColors.set(projectId, entry);
    try {
      while (entry.dirty) {
        entry.dirty = false;
        const sentColor = entry.color;
        try {
          const { project: updated } = await apiJson(`/api/projects/${projectId}`, {
            method: "PATCH",
            body: JSON.stringify({ theme_color: sentColor }),
          });
          if (pendingProjectColors.get(projectId) !== entry) return;
          if (updated && typeof updated.theme_color === "string") {
            const listProject = state.projects.find((item) => item.id === projectId);
            acceptProjectPickerSettings(listProject, updated);
            if (state.activeProject?.id === projectId) {
              acceptProjectPickerSettings(state.activeProject, updated);
              syncActiveProjectSnapshot();
            } else {
              applyWsEventToProjectSnapshot(projectId, "project.updated", { project: updated });
            }
          } else {
            entry.previousStored = sentColor;
            writeStoredProjectColor(projectId, sentColor);
          }
        } catch (err) {
          if (pendingProjectColors.get(projectId) !== entry) return;
          if (entry.dirty) continue;
          pendingProjectColors.delete(projectId);
          const confirmed = state.projects.find((item) => item.id === projectId)
            || (state.activeProject?.id === projectId ? state.activeProject : null);
          if (confirmed && typeof confirmed.theme_color === "string") {
            writeStoredProjectColor(projectId, confirmed.theme_color);
          } else {
            writeStoredProjectColor(projectId, entry.previousStored);
          }
          applyActiveProjectAccent();
          renderProjectPicker();
          if (state.projectPageOpen && state.projectPageTab === "settings" && projectId === state.activeProjectId && confirmed) {
            renderProjectColorPicker("pp", confirmed);
          }
          toast(tr("project.themeColorFailed", { msg: err.message }));
          return;
        }
      }
    } finally {
      if (pendingProjectColors.get(projectId) === entry) {
        pendingProjectColors.delete(projectId);
      }
    }
    const confirmed = state.projects.find((item) => item.id === projectId)
      || (state.activeProject?.id === projectId ? state.activeProject : null);
    if (confirmed && typeof confirmed.theme_color === "string") {
      syncProjectColorCacheEntry(confirmed);
    }
    applyActiveProjectAccent();
    renderProjectPicker();
    if (state.projectPageOpen && state.projectPageTab === "settings" && projectId === state.activeProjectId && confirmed) {
      renderProjectColorPicker("pp", confirmed);
    }
  }

  function selectProjectColor(prefix, colorId, { focusSwatch = false } = {}) {
    const normalized = normalizeProjectColor(colorId);
    if (prefix === "pp") {
      if (!state.activeProjectId) return;
      const targetProject = state.projects.find((item) => item.id === state.activeProjectId) || state.activeProject;
      if (!targetProject) return;
      const currentExplicit = getExplicitProjectColor(targetProject);
      if (currentExplicit !== normalized) {
        const savePromise = persistProjectThemeColor(targetProject.id, normalized);
        writeStoredProjectColor(targetProject.id, normalized);
        applyActiveProjectAccent();
        renderProjectPicker();
        renderProjectColorPicker("pp", targetProject);
        void savePromise;
      }
    } else if (prefix === "pf") {
      projectModalColor = normalized;
      renderProjectColorPicker("pf", null);
    }
    if (focusSwatch) {
      const group = $(`${prefix}-color-picker`);
      const targetBtn = group?.querySelector(`[data-color-swatch="${normalized}"]`)
        || group?.querySelector('[tabindex="0"]');
      targetBtn?.focus();
    }
  }

  function wireProjectColorPicker(prefix) {
    const group = $(`${prefix}-color-picker`);
    const autoBtn = $(`${prefix}-color-auto`);
    if (group) {
      group.addEventListener("click", (event) => {
        const swatch = event.target.closest("[data-color-swatch]");
        if (!swatch) return;
        selectProjectColor(prefix, swatch.dataset.colorSwatch);
      });
      group.addEventListener("keydown", (event) => {
        const swatch = event.target.closest("[data-color-swatch]");
        if (!swatch) return;
        const swatches = [...group.querySelectorAll("[data-color-swatch]")];
        const idx = swatches.indexOf(swatch);
        if (idx === -1) return;
        let nextIdx = -1;
        if (event.key === "ArrowRight" || event.key === "ArrowDown") nextIdx = (idx + 1) % swatches.length;
        else if (event.key === "ArrowLeft" || event.key === "ArrowUp") nextIdx = (idx - 1 + swatches.length) % swatches.length;
        else if (event.key === "Home") nextIdx = 0;
        else if (event.key === "End") nextIdx = swatches.length - 1;
        else return;
        event.preventDefault();
        selectProjectColor(prefix, swatches[nextIdx].dataset.colorSwatch, { focusSwatch: true });
      });
    }
    if (autoBtn) {
      autoBtn.addEventListener("click", () => selectProjectColor(prefix, ""));
    }
  }

  function renderPinnedProjects() {
    const list = $("pinned-projects-list");
    const focused = document.activeElement;
    const focusId = list.contains(focused) ? focused.closest("[data-project-id]")?.dataset.projectId : null;
    const projects = state.projects.filter(isProjectPinned);
    const currentId = displayProjectId();
    const storedColors = readStoredProjectColors();
    $("pinned-projects-section").hidden = !projects.length;
    renderProjectRows(list, projects, (project) => {
      const current = project.id === currentId ? ' aria-current="true"' : "";
      const name = escHtml(project.name);
      const color = resolveDisplayProjectColor(project, storedColors);
      return `<div class="pinned-project-row" data-project-id="${escHtml(project.id)}">
        <button type="button" class="pinned-project-select"${current} title="${name} · ${escHtml(project.workspace_path)}">
          ${projectColorDotHtml(color)}<span class="pinned-project-name">${name}</span><span class="project-status-badges"></span>
        </button>
        ${projectPageButton(project, true)}${projectPinButton(project, true)}
      </div>`;
    }, storedColors);
    if (focusId) {
      const row = [...list.children].find((item) => item.dataset.projectId === focusId);
      const controlSelector = focused.matches(".project-pin-toggle")
        ? ".project-pin-toggle"
        : focused.matches(".project-page-trigger")
          ? ".project-page-trigger"
          : ".pinned-project-select";
      const control = row?.querySelector(controlSelector);
      (control || list.querySelector(".pinned-project-select") || $("btn-project-switcher")).focus({ preventScroll: true });
    }
  }

  function acceptProjectPickerSettings(project, updated) {
    if (!project || !updated || updated.updated_at < project.updated_at) return false;
    const name = typeof updated.name === "string" ? updated.name : project.name;
    const description = typeof updated.description === "string" ? updated.description : project.description;
    const pinned = typeof updated.pinned === "boolean" ? updated.pinned : project.pinned;
    const checkCmd = typeof updated.check_cmd === "string" ? updated.check_cmd : project.check_cmd;
    const approvalMode = updated.approval_mode ?? project.approval_mode;
    const hasCoordRunningMode = typeof updated.coordinator_running_mode === "string";
    const coordRunningMode = hasCoordRunningMode
      ? normalizeCoordRunningMode(updated.coordinator_running_mode)
      : project.coordinator_running_mode;
    const hasThemeColor = typeof updated.theme_color === "string";
    const themeColor = hasThemeColor ? normalizeProjectColor(updated.theme_color) : project.theme_color;
    if (project.name === name && project.description === description && project.pinned === pinned && project.check_cmd === checkCmd &&
        project.approval_mode === approvalMode &&
        project.coordinator_running_mode === coordRunningMode &&
        project.theme_color === themeColor &&
        project.updated_at === updated.updated_at) return false;
    project.name = name;
    project.description = description;
    project.pinned = pinned;
    project.check_cmd = checkCmd;
    project.approval_mode = approvalMode;
    if (hasCoordRunningMode) project.coordinator_running_mode = coordRunningMode;
    if (hasThemeColor) project.theme_color = themeColor;
    project.updated_at = updated.updated_at;
    return true;
  }

  function preserveNewerProjectPickerSettings(projects, timestampsAtRequest) {
    const current = new Map(state.projects.map((project) => [project.id, project]));
    for (const project of projects) {
      const previous = current.get(project.id);
      const updatedDuringRequest = !timestampsAtRequest || previous?.updated_at !== timestampsAtRequest.get(project.id);
      if (updatedDuringRequest && previous?.updated_at > project.updated_at) acceptProjectPickerSettings(project, previous);
    }
    return projects;
  }

  async function toggleProjectPin(id) {
    const project = state.projects.find((item) => item.id === id);
    if (!project || pendingProjectPins.has(id)) return;
    const pinned = !isProjectPinned(project);
    pendingProjectPins.set(id, { pinned, optimistic: true });
    renderProjectPicker();
    try {
      const { project: updated } = await apiJson(`/api/projects/${id}`, {
        method: "PATCH",
        body: JSON.stringify({ pinned }),
      });
      acceptProjectPickerSettings(state.projects.find((entry) => entry.id === id), updated);
    } catch (err) {
      toast(tr("project.pinFailed", { msg: err.message }));
    } finally {
      pendingProjectPins.delete(id);
      renderProjectPicker();
      refreshProjects().catch(() => {});
    }
  }

  const approvalModes = {
    standard: { label: "approval.modeStandard", help: "approval.modeStandardHelp", pill: "approval.modeStandardPill" },
    auto_local: { label: "approval.modeAutoLocal", help: "approval.modeAutoLocalHelp", pill: "approval.modeAutoLocalPill" },
    auto_all: { label: "approval.modeAutoAll", help: "approval.modeAutoAllHelp" },
  };
  const pendingProjectApprovalModes = new Map();
  let ppApprovalApplyAllSaving = false;

  function effectiveApprovalMode(project) {
    if (!project) return "";
    const pending = project.id && pendingProjectApprovalModes.get(project.id);
    return pending ? pending.mode : (project.approval_mode || "");
  }

  function syncProjectPageApprovalRulesVisibility(mode) {
    const details = $("pp-approvals");
    if (!details) return;
    const hide = mode === "auto_all";
    details.classList.toggle("hidden", hide);
    if (hide) details.open = false;
  }

  function renderApprovalModeHelp(selectId = "pp-approval-mode", helpId = "pp-approval-mode-help") {
    const { value } = $(selectId);
    $(helpId).textContent = tr(approvalModes[value]?.help || "approval.modeStandardHelp");
  }

  function syncApprovalModeSetting(project, reset = false) {
    const select = $("pp-approval-mode");
    const savedMode = project?.approval_mode ?? "standard";
    const pending = project?.id ? pendingProjectApprovalModes.get(project.id) : null;
    $("pp-approval-mode-field").classList.toggle("hidden", !project?.approval_mode);
    if (pending) {
      select.value = pending.mode;
    } else if (reset || select.value === select.dataset.savedMode) {
      select.value = savedMode;
    }
    select.dataset.savedMode = savedMode;
    renderApprovalModeHelp("pp-approval-mode", "pp-approval-mode-help");
    syncProjectPageApprovalRulesVisibility(select.value);
  }

  function applyBulkProjectsUpdate(updatedProjects) {
    if (!Array.isArray(updatedProjects) || !updatedProjects.length) return;
    const byId = new Map(updatedProjects.map((item) => [item.id, item]));
    let listMatched = 0;
    for (const project of state.projects) {
      const updated = byId.get(project.id);
      if (!updated) continue;
      listMatched++;
      acceptProjectPickerSettings(project, updated);
      syncProjectColorCacheEntry(project);
      applyWsEventToProjectSnapshot(updated.id, "project.updated", { project: updated });
    }
    if (state.activeProjectId && byId.has(state.activeProjectId)) {
      const activeUpdated = byId.get(state.activeProjectId);
      if (state.activeProject) acceptProjectPickerSettings(state.activeProject, activeUpdated);
      syncActiveProjectSnapshot();
      for (const pane of Object.values(conversationPanes)) renderChatHeader(pane);
    }
    renderProjectPicker();
    if (!state.bootHydratedFromSnapshot) scheduleBootSnapshotSave();
    if (listMatched !== updatedProjects.length || state.projects.length !== updatedProjects.length) {
      refreshProjects().catch(() => {});
    }
  }

  async function persistProjectApprovalMode(projectId, mode) {
    if (!projectId || !approvalModes[mode]) return;
    const existing = pendingProjectApprovalModes.get(projectId);
    if (existing) {
      existing.mode = mode;
      existing.dirty = true;
      return;
    }
    const entry = { mode, dirty: true };
    pendingProjectApprovalModes.set(projectId, entry);
    try {
      while (entry.dirty) {
        entry.dirty = false;
        const sentMode = entry.mode;
        try {
          const { project: updated } = await apiJson(`/api/projects/${projectId}`, {
            method: "PATCH",
            body: JSON.stringify({ approval_mode: sentMode }),
          });
          if (pendingProjectApprovalModes.get(projectId) !== entry) return;
          if (updated && typeof updated.approval_mode === "string") {
            const listProject = state.projects.find((item) => item.id === projectId);
            acceptProjectPickerSettings(listProject, updated);
            if (state.activeProject?.id === projectId) {
              acceptProjectPickerSettings(state.activeProject, updated);
              syncActiveProjectSnapshot();
            } else {
              applyWsEventToProjectSnapshot(projectId, "project.updated", { project: updated });
            }
          }
        } catch (err) {
          if (pendingProjectApprovalModes.get(projectId) !== entry) return;
          if (entry.dirty) continue;
          pendingProjectApprovalModes.delete(projectId);
          const confirmed = state.projects.find((item) => item.id === projectId)
            || (state.activeProject?.id === projectId ? state.activeProject : null);
          renderProjectPicker();
          if (state.projectPageOpen && state.projectPageTab === "settings" && projectId === state.activeProjectId && confirmed) {
            syncApprovalModeSetting(confirmed, true);
          }
          toast(tr("approval.modeFailedToast", { msg: err.message }));
          return;
        }
      }
    } finally {
      if (pendingProjectApprovalModes.get(projectId) === entry) {
        pendingProjectApprovalModes.delete(projectId);
      }
    }
    const confirmed = state.projects.find((item) => item.id === projectId)
      || (state.activeProject?.id === projectId ? state.activeProject : null);
    renderProjectPicker();
    if (state.projectPageOpen && state.projectPageTab === "settings" && projectId === state.activeProjectId && confirmed) {
      syncApprovalModeSetting(confirmed, true);
    }
    const confirmedMode = confirmed?.approval_mode || entry.mode;
    toast(tr("approval.modeSavedToast", { mode: tr(approvalModes[confirmedMode]?.label || "approval.modeStandard") }));
  }

  function handleProjectPageApprovalModeChange() {
    const select = $("pp-approval-mode");
    const mode = select.value;
    renderApprovalModeHelp("pp-approval-mode", "pp-approval-mode-help");
    syncProjectPageApprovalRulesVisibility(mode);
    const projectId = state.activeProjectId;
    if (!projectId || !approvalModes[mode]) return;
    const targetProject = state.projects.find((item) => item.id === projectId) || state.activeProject;
    if (!targetProject || effectiveApprovalMode(targetProject) === mode) return;
    const savePromise = persistProjectApprovalMode(projectId, mode);
    renderProjectPicker();
    void savePromise;
  }

  async function applyApprovalModeToAllProjects() {
    if (ppApprovalApplyAllSaving) return;
    const select = $("pp-approval-mode");
    const button = $("btn-pp-approval-apply-all");
    const mode = select?.value;
    if (!mode || !approvalModes[mode]) return;
    ppApprovalApplyAllSaving = true;
    if (button) button.disabled = true;
    try {
      const data = await apiJson("/api/projects/approval-mode", {
        method: "PUT",
        body: JSON.stringify({ approval_mode: mode }),
      });
      const updatedProjects = Array.isArray(data?.projects) ? data.projects : [];
      const count = typeof data?.updated_count === "number" ? data.updated_count : updatedProjects.length;
      pendingProjectApprovalModes.clear();
      applyBulkProjectsUpdate(updatedProjects);
      if (state.projectPageOpen && state.projectPageTab === "settings" && state.activeProjectId) {
        const confirmed = state.projects.find((item) => item.id === state.activeProjectId) || state.activeProject;
        if (confirmed) syncApprovalModeSetting(confirmed, true);
      }
      const modeLabel = tr(approvalModes[mode]?.label || "approval.modeStandard");
      toast(tr("approval.applyAllToast", { mode: modeLabel, n: count }));
    } catch (err) {
      toast(tr("approval.applyAllFailedToast", { msg: err.message }));
    } finally {
      ppApprovalApplyAllSaving = false;
      if (button) button.disabled = false;
    }
  }

  const coordRunningModes = {
    steer: { label: "project.coordRunningModeSteer", help: "project.coordRunningModeSteerHelp" },
    queue: { label: "project.coordRunningModeQueue", help: "project.coordRunningModeQueueHelp" },
  };
  const pendingProjectCoordModes = new Map();

  function normalizeCoordRunningMode(mode) {
    return mode === "queue" ? "queue" : "steer";
  }

  function effectiveCoordRunningMode(project) {
    if (!project) return "steer";
    const pending = project.id && pendingProjectCoordModes.get(project.id);
    return normalizeCoordRunningMode(pending ? pending.mode : project.coordinator_running_mode);
  }

  function isCoordinatorSteerDefault(
    thread,
    project = (state.projects?.find((item) => item.id === state.activeProjectId) || state.activeProject)
  ) {
    if (!thread || thread.role !== "coordinator") return false;
    if (thread.channel_running_mode) return thread.channel_running_mode === "steer";
    return effectiveCoordRunningMode(project) !== "queue";
  }

  function composerRunningSendMode(thread, project) {
    if (!thread || thread.pending_request) return "queue";
    const useSteer = project === undefined
      ? isCoordinatorSteerDefault(thread)
      : isCoordinatorSteerDefault(thread, project);
    return useSteer ? "steer" : "queue";
  }

  function renderCoordRunningModeHelp() {
    const select = $("pp-coord-running-mode");
    const help = $("pp-coord-running-mode-help");
    if (!select || !help) return;
    help.textContent = tr(coordRunningModes[select.value]?.help || "project.coordRunningModeSteerHelp");
  }

  function syncCoordRunningModeSetting(project, reset = false) {
    const select = $("pp-coord-running-mode");
    if (!select) return;
    const savedMode = normalizeCoordRunningMode(project?.coordinator_running_mode);
    const pending = project?.id ? pendingProjectCoordModes.get(project.id) : null;
    if (pending) {
      select.value = pending.mode;
    } else if (reset || select.value === select.dataset.savedMode) {
      select.value = savedMode;
    }
    select.dataset.savedMode = savedMode;
    renderCoordRunningModeHelp();
  }

  async function persistProjectCoordRunningMode(projectId, mode) {
    if (!projectId || !coordRunningModes[mode]) return;
    const existing = pendingProjectCoordModes.get(projectId);
    if (existing) {
      existing.mode = mode;
      existing.dirty = true;
      return;
    }
    const entry = { mode, dirty: true };
    pendingProjectCoordModes.set(projectId, entry);
    try {
      while (entry.dirty) {
        entry.dirty = false;
        const sentMode = entry.mode;
        try {
          const { project: updated } = await apiJson(`/api/projects/${projectId}`, {
            method: "PATCH",
            body: JSON.stringify({ coordinator_running_mode: sentMode }),
          });
          if (pendingProjectCoordModes.get(projectId) !== entry) return;
          if (updated && typeof updated.coordinator_running_mode === "string") {
            const listProject = state.projects.find((item) => item.id === projectId);
            acceptProjectPickerSettings(listProject, updated);
            if (state.activeProject?.id === projectId) {
              acceptProjectPickerSettings(state.activeProject, updated);
              syncActiveProjectSnapshot();
            } else {
              applyWsEventToProjectSnapshot(projectId, "project.updated", { project: updated });
            }
          }
        } catch (err) {
          if (pendingProjectCoordModes.get(projectId) !== entry) return;
          if (entry.dirty) continue;
          pendingProjectCoordModes.delete(projectId);
          const confirmed = state.projects.find((item) => item.id === projectId)
            || (state.activeProject?.id === projectId ? state.activeProject : null);
          if (projectId === state.activeProjectId) {
            for (const pane of Object.values(conversationPanes)) renderChatHeader(pane);
          }
          if (state.projectPageOpen && state.projectPageTab === "settings" && projectId === state.activeProjectId && confirmed) {
            syncCoordRunningModeSetting(confirmed, true);
          }
          toast(tr("project.coordRunningModeFailedToast", { msg: err.message }));
          return;
        }
      }
    } finally {
      if (pendingProjectCoordModes.get(projectId) === entry) {
        pendingProjectCoordModes.delete(projectId);
      }
    }
    const confirmed = state.projects.find((item) => item.id === projectId)
      || (state.activeProject?.id === projectId ? state.activeProject : null);
    if (projectId === state.activeProjectId) {
      for (const pane of Object.values(conversationPanes)) renderChatHeader(pane);
    }
    if (state.projectPageOpen && state.projectPageTab === "settings" && projectId === state.activeProjectId && confirmed) {
      syncCoordRunningModeSetting(confirmed, true);
    }
    const confirmedMode = normalizeCoordRunningMode(confirmed?.coordinator_running_mode || entry.mode);
    toast(tr("project.coordRunningModeSavedToast", {
      mode: tr(coordRunningModes[confirmedMode]?.label || "project.coordRunningModeSteer"),
    }));
  }

  function handleProjectPageCoordRunningModeChange() {
    const select = $("pp-coord-running-mode");
    const mode = select?.value;
    renderCoordRunningModeHelp();
    const projectId = state.activeProjectId;
    if (!projectId || !coordRunningModes[mode]) return;
    const targetProject = state.projects.find((item) => item.id === projectId) || state.activeProject;
    if (!targetProject || effectiveCoordRunningMode(targetProject) === mode) return;
    const savePromise = persistProjectCoordRunningMode(projectId, mode);
    for (const pane of Object.values(conversationPanes)) renderChatHeader(pane);
    void savePromise;
  }

  let ppPinEdited = false;

  function syncProjectPagePinSetting(project, reset = false) {
    const pin = $("pp-pinned");
    if (reset) ppPinEdited = false;
    if (!ppPinEdited) pin.checked = Boolean(project && isProjectPinned(project));
    pin.disabled = Boolean(project && pendingProjectPins.has(project.id));
  }

  function resolveProjectSwitcherState(bootStatus, project) {
    if (project?.name) return { key: null, text: project.name };
    const key = bootStatus === "loading"
      ? "boot.loadingShort"
      : bootStatus === "error"
        ? "boot.loadFailedShort"
        : "project.noneYet";
    return { key, text: tr(key) };
  }

  function renderProjectPicker() {
    const currentId = displayProjectId();
    const active = state.projects.find((project) => project.id === currentId);
    const project = active || (state.projects.length ? state.activeProject : null);
    const workspace = project?.workspace_path || "";
    i18n?.setNeedsInputCount(state.projects.reduce((total, item) => total + (item.needs_input_count || 0), 0));
    const notifications = $("btn-attention-notifications");
    notifications.classList.toggle("hidden", !window.Notification);
    notifications.setAttribute("aria-pressed", String(attentionNotificationsEnabled()));
    const switcherName = $("project-switcher-name");
    const switcherState = resolveProjectSwitcherState(state.projectTransition ? "loading" : state.bootStatus, project);
    if (switcherState.key) switcherName.dataset.i18n = switcherState.key;
    else delete switcherName.dataset.i18n;
    switcherName.textContent = switcherState.text;
    applyActiveProjectAccent(project);
    const approvalPill = $("project-approval-mode-pill");
    const label = approvalModes[effectiveApprovalMode(project)]?.pill;
    approvalPill.classList.toggle("hidden", !label);
    approvalPill.textContent = label ? tr(label) : "";
    renderCoordinatorProjectTitle(conversationPanes.coordinator, getActiveThread(conversationPanes.coordinator));
    const running = project?.running_count || 0;
    $("project-switcher-status").classList.toggle("hidden", !running);
    $("btn-project-switcher").title = running ? tr("project.runningCount", { n: running }) : "";
    $("project-path-pill").textContent = workspace;
    $("project-path-pill").title = workspace;
    $("btn-sidebar-search").disabled = !state.projects.length;
    for (const pane of Object.values(conversationPanes)) {
      pane.el("btn-open-file").disabled = !state.activeProjectId;
      pane.el("btn-menu-open-file").disabled = !state.activeProjectId;
      pane.el("btn-open-diff").disabled = !state.activeProjectId;
    }
    renderPinnedProjects();
    if (state.projectPageOpen && state.activeProjectId) {
      const liveProject = state.projects.find((item) => item.id === state.activeProjectId) || state.activeProject;
      renderProjectPageHeader(liveProject);
      if (state.projectPageTab === "settings" && liveProject) {
        syncProjectPagePinSetting(liveProject);
        syncApprovalModeSetting(liveProject, false);
        syncCoordRunningModeSetting(liveProject, false);
        renderProjectColorPicker("pp", liveProject);
      }
    }
    if ($("btn-project-switcher").getAttribute("aria-expanded") === "true") renderProjectSwitcherList();
  }

  function renderProjectSwitcherList() {
    const list = $("project-switcher-list");
    const search = $("project-switcher-search");
    const reorder = $("btn-project-reorder");
    const empty = $("project-switcher-empty");
    const focused = document.activeElement;
    const focusRow = list.contains(focused) ? focused.closest("[data-project-id]") : null;
    const pinFocused = focused?.matches(".project-pin-toggle");
    const pageFocused = focused?.matches(".project-page-trigger");
    const focusStep = focused?.dataset.step;
    const canFilter = state.projects.length >= 3;
    search.classList.toggle("hidden", !canFilter);
    reorder.classList.toggle("hidden", state.projects.length < 2);
    reorder.setAttribute("aria-pressed", String(projectPicker.reordering));
    const filter = canFilter ? search.value.trim().toLowerCase() : "";
    const projects = state.projects.filter((project) =>
      project.name.toLowerCase().includes(filter) || workspaceBasename(project.workspace_path).toLowerCase().includes(filter)
    );
    const touchOnly = window.matchMedia("(any-pointer: coarse)").matches
      && !window.matchMedia("(any-pointer: fine)").matches;
    const draggable = !filter && !touchOnly;
    const buttonDisabled = Boolean(projectPicker.pending || filter);
    const activeId = displayProjectId();
    const storedColors = readStoredProjectColors();
    renderProjectRows(list, projects, (project) => {
      const id = escHtml(project.id);
      const name = escHtml(project.name);
      const active = project.id === activeId;
      const color = resolveDisplayProjectColor(project, storedColors);
      const index = state.projects.indexOf(project);
      const handle = draggable && state.projects.length > 1
        ? `<span class="project-drag-handle" draggable="true" aria-hidden="true">⋮⋮</span>`
        : "";
      const buttons = projectPicker.reordering && state.projects.length > 1
        ? `<div class="project-reorder-actions">
            <button type="button" class="icon-btn" data-step="-1" aria-label="${escHtml(tr("project.moveUp", { name: project.name }))}" aria-disabled="${buttonDisabled || index === 0}">↑</button>
            <button type="button" class="icon-btn" data-step="1" aria-label="${escHtml(tr("project.moveDown", { name: project.name }))}" aria-disabled="${buttonDisabled || index === state.projects.length - 1}">↓</button>
          </div>`
        : "";
      const pageBtn = projectPicker.reordering ? "" : projectPageButton(project);
      return `<div class="project-switcher-row" role="listitem" data-project-id="${id}">${handle}
        <button type="button" class="project-switcher-option" aria-current="${active}">
          ${projectColorDotHtml(color)}
          <span class="project-switcher-labels">
            <span class="project-switcher-option-name">${name}</span>
            <span class="project-switcher-workspace">${escHtml(workspaceBasename(project.workspace_path))}</span>
          </span>
          <span class="project-status-badges"></span>
          <span class="project-switcher-check" aria-hidden="true">${active ? "✓" : ""}</span>
        </button>${pageBtn}${projectPinButton(project)}${buttons}</div>`;
    }, storedColors);
    empty.classList.toggle("hidden", projects.length > 0);
    empty.textContent = state.projects.length
      ? tr("project.noMatches")
      : state.bootStatus === "loading"
        ? tr("boot.loadingShort")
        : state.bootStatus === "error"
          ? tr("boot.loadFailedShort")
          : tr("project.noneYet");
    if (focusRow) {
      const row = [...list.children].find((item) => item.dataset.projectId === focusRow.dataset.projectId);
      const selector = focusStep
        ? `[data-step="${focusStep}"]`
        : pinFocused
          ? ".project-pin-toggle"
          : pageFocused
            ? ".project-page-trigger"
            : ".project-switcher-option";
      (row?.querySelector(selector) || list).focus({ preventScroll: true });
    }
  }

  function attentionNotificationsEnabled() {
    return window.Notification?.permission === "granted" && readPreference("attention_notifications") === "1";
  }

  async function toggleAttentionNotifications() {
    if (!window.Notification) return;
    if (attentionNotificationsEnabled()) {
      writePreference("attention_notifications", "0");
    } else {
      const permission = await window.Notification.requestPermission();
      if (permission === "granted") writePreference("attention_notifications", "1");
      else if (permission === "denied") toast(tr("attention.notificationsDenied"));
    }
    renderProjectPicker();
  }

  const attentionNotified = new Set();

  function notifyPendingRequest(thread) {
    const request = pendingUserRequest(thread);
    if (!request || !needsUserInput(thread) || !attentionNotificationsEnabled() ||
        (!document.hidden && document.hasFocus())) return;
    const key = `${request.id}/${request.source_message_id || ""}`;
    const saved = (readPreference("attention_notified") || "").split(",");
    if (attentionNotified.has(key) || saved.includes(key)) return;
    let notification;
    try {
      notification = new window.Notification(tr("attention.needsInput"), {
        body: displayThreadTitle(thread),
        tag: `terrace-${key}`,
      });
    } catch {
      return;
    }
    attentionNotified.add(key);
    writePreference("attention_notified", [...saved.filter(Boolean), key].slice(-100).join(","));
    notification.onclick = () => {
      window.focus();
      notification.close();
      void openAttentionThread(thread).catch((err) => toast(tr("error.failed", { msg: err.message })));
    };
  }

  async function openAttentionThread(thread) {
    if (thread.project_id === state.activeProjectId) {
      jumpToThread(thread.id, { pushHistory: true });
      return;
    }
    const hash = `#thread/${thread.id}`;
    if (document.querySelector(".modal-backdrop:not(.hidden), #memory-form:not(.hidden)")) {
      // Keep any unfinished project-scoped form in its original tab.
      const url = new URL(window.location.href);
      url.searchParams.set("project", thread.project_id);
      url.hash = hash;
      window.open(url.href, "_blank", "noopener");
      return;
    }
    setSidebarOpen(false);
    const position = (history.state?.terracePosition ?? conversationHistoryPosition) + 1;
    history.pushState({ ...history.state, terraceProjectId: thread.project_id, terracePosition: position }, "", hash);
    await loadProject(thread.project_id, true, { threadId: thread.id, question: true });
  }

  function setProjectSwitcherOpen(open, restoreFocus = false) {
    const trigger = $("btn-project-switcher");
    if (trigger.getAttribute("aria-expanded") === String(open)) return;
    trigger.setAttribute("aria-expanded", String(open));
    $("project-switcher-popover").classList.toggle("hidden", !open);
    if (open) {
      closeThemePicker(false);
      $("project-switcher-search").value = "";
      projectPicker.reordering = false;
      renderProjectSwitcherList();
      const search = $("project-switcher-search");
      (search.classList.contains("hidden") ? $("project-switcher-list") : search).focus();
    } else {
      projectPicker.dragging = null;
      if (restoreFocus) trigger.focus();
    }
  }

  function chooseProject(id) {
    projectPageOpenSeq++;
    projectPageOpenPending = false;
    setProjectSwitcherOpen(false, true);
    setSidebarOpen(false);
    const toggle = $("btn-toggle-sidebar");
    if (toggle?.checkVisibility()) toggle.focus({ preventScroll: true });
    loadProject(id, true, { pushHistory: true, restoreLast: "panes" }).catch((err) => toast(tr("error.failed", { msg: err.message })));
  }

  async function reorderProjects(next) {
    if (projectPicker.pending || next === state.projects) return;
    const pending = { previous: state.projects, optimistic: next, refresh: false };
    projectPicker.pending = pending;
    projectPicker.revision++;
    state.projects = next;
    renderProjectPicker();
    try {
      const result = await apiJson("/api/projects/reorder", {
        method: "PUT",
        body: JSON.stringify({ project_ids: next.map((project) => project.id) }),
      }, (body) => body.trim() ? JSON.parse(body) : null);
      const settled = settleProjectOrder(state.projects, pending, result || {});
      if (settled !== state.projects) state.projects = preserveNewerProjectPickerSettings(settled);
    } catch (err) {
      state.projects = settleProjectOrder(state.projects, pending, { failed: true });
      toast(tr("project.reorderFailed", { msg: err.message }));
    } finally {
      projectPicker.pending = null;
      renderProjectPicker();
      if (pending.refresh) refreshProjects().catch(() => {});
    }
  }

  function bindProjectSwitcher() {
    const trigger = $("btn-project-switcher");
    const popover = $("project-switcher-popover");
    const list = $("project-switcher-list");
    trigger.addEventListener("click", () => setProjectSwitcherOpen(trigger.getAttribute("aria-expanded") !== "true", true));
    trigger.addEventListener("keydown", (event) => {
      if (event.key !== "ArrowDown" && event.key !== "ArrowUp") return;
      event.preventDefault();
      setProjectSwitcherOpen(true);
      const options = list.querySelectorAll(".project-switcher-option");
      (event.key === "ArrowDown" ? options[0] : options[options.length - 1])?.focus();
    });
    document.addEventListener("click", (event) => {
      const path = event.composedPath();
      if (!path.includes(trigger) && !path.includes(popover)) setProjectSwitcherOpen(false);
    });
    $("project-switcher-search").addEventListener("input", renderProjectSwitcherList);
    $("btn-project-reorder").addEventListener("click", () => {
      projectPicker.reordering = !projectPicker.reordering;
      renderProjectSwitcherList();
    });
    $("btn-switcher-new-project").addEventListener("click", () => {
      setProjectSwitcherOpen(false, true);
      openProjectModal();
    });
    popover.addEventListener("keydown", (event) => {
      if (event.isComposing || event.target.closest("button:not(.project-switcher-option)")) return;
      const options = [...list.querySelectorAll(".project-switcher-option")];
      const index = options.indexOf(event.target);
      if (event.key === "ArrowDown" || event.key === "ArrowUp") {
        event.preventDefault();
        const next = event.key === "ArrowDown" ? index + 1 : index < 0 ? options.length - 1 : index - 1;
        options[Math.max(0, Math.min(options.length - 1, next))]?.focus();
      } else if (event.key === "Enter" && index === -1) {
        const option = options.find((item) => item.getAttribute("aria-current") === "true") || options[0];
        if (!option) return;
        event.preventDefault();
        chooseProject(option.parentElement.dataset.projectId);
      }
    });
    $("pinned-projects-list").addEventListener("click", (event) => {
      const row = event.target.closest("[data-project-id]");
      if (!row) return;
      if (event.target.closest(".project-page-trigger")) {
        event.stopPropagation();
        const pid = row.dataset.projectId;
        void openProjectPageForProject(pid, {
          returnFocus: () => $("pinned-projects-list").querySelector(`[data-project-id="${CSS.escape(pid)}"] .project-page-trigger`) || $("btn-project-switcher"),
        });
      } else if (event.target.closest(".project-pin-toggle")) {
        event.stopPropagation();
        void toggleProjectPin(row.dataset.projectId);
      } else if (event.target.closest(".pinned-project-select")) {
        chooseProject(row.dataset.projectId);
      }
    });
    list.addEventListener("click", (event) => {
      const row = event.target.closest("[data-project-id]");
      if (!row) return;
      if (event.target.closest(".project-page-trigger")) {
        event.stopPropagation();
        void openProjectPageForProject(row.dataset.projectId, {
          returnFocus: () => $("btn-project-switcher"),
        });
        return;
      }
      if (event.target.closest(".project-pin-toggle")) {
        event.stopPropagation();
        void toggleProjectPin(row.dataset.projectId);
        return;
      }
      const step = event.target.closest("[data-step]");
      if (step?.getAttribute("aria-disabled") === "false") {
        const index = state.projects.findIndex((project) => project.id === row.dataset.projectId);
        const direction = Number(step.dataset.step);
        const target = state.projects[index + direction];
        if (target) reorderProjects(moveProject(state.projects, row.dataset.projectId, target.id, direction > 0));
      } else if (event.target.closest(".project-switcher-option")) {
        chooseProject(row.dataset.projectId);
      }
    });

    function clearDropTarget() {
      list.querySelector(".drop-before, .drop-after")?.classList.remove("drop-before", "drop-after");
    }
    list.addEventListener("dragstart", (event) => {
      const handle = event.target.closest(".project-drag-handle");
      if (!handle || projectPicker.pending) {
        event.preventDefault();
        return;
      }
      projectPicker.dragging = handle.parentElement.dataset.projectId;
      event.dataTransfer.effectAllowed = "move";
      event.dataTransfer.setData("text/plain", projectPicker.dragging);
    });
    list.addEventListener("dragover", (event) => {
      const row = event.target.closest("[data-project-id]");
      clearDropTarget();
      if (!row || !projectPicker.dragging || row.dataset.projectId === projectPicker.dragging) return;
      event.preventDefault();
      event.dataTransfer.dropEffect = "move";
      const rect = row.getBoundingClientRect();
      row.classList.add(event.clientY > rect.top + rect.height / 2 ? "drop-after" : "drop-before");
    });
    list.addEventListener("drop", (event) => {
      const row = event.target.closest("[data-project-id]");
      if (!row || !projectPicker.dragging) return;
      event.preventDefault();
      const rect = row.getBoundingClientRect();
      const next = moveProject(state.projects, projectPicker.dragging, row.dataset.projectId, event.clientY > rect.top + rect.height / 2);
      projectPicker.dragging = null;
      clearDropTarget();
      reorderProjects(next);
    });
    list.addEventListener("dragleave", (event) => {
      if (!list.contains(event.relatedTarget)) clearDropTarget();
    });
    list.addEventListener("dragend", () => {
      projectPicker.dragging = null;
      clearDropTarget();
    });
  }

  const sidebarWorkerRows = new Map();
  const sidebarWorkerActivity = new Map();
  const pendingWorkerPreviews = new Set();
  const collapsedWorkerPlans = new Set();
  let workerPreviewTimer = null;

  function updateWorkerPreview(thread) {
    const row = sidebarWorkerRows.get(thread.id);
    if (!row) return;
    const activity = sidebarWorkerActivity.get(thread.id) || thread;
    const text = activity.current_tool
      ? tr("sidebar.workerUsingTool", { name: activity.current_tool })
      : activity.live_preview || "";
    const preview = row.querySelector(".thread-activity");
    preview.textContent = text;
    preview.title = text;
    preview.classList.toggle("hidden", !text);
    row.querySelector(".thread-details").classList.toggle("hidden", Boolean(text));
  }

  function scheduleWorkerPreview({ thread_id: threadId, worker_activity: activity }) {
    if (!activity) return;
    sidebarWorkerActivity.set(threadId, activity);
    pendingWorkerPreviews.add(threadId);
    if (workerPreviewTimer !== null) return;
    workerPreviewTimer = setTimeout(() => {
      workerPreviewTimer = null;
      for (const thread of state.threads) {
        if (pendingWorkerPreviews.has(thread.id)) {
          updateWorkerPreview(thread);
          refreshDispatchPlanPopover(thread.id);
        }
      }
      pendingWorkerPreviews.clear();
    }, 250);
  }

  function workerPlanProgress(thread) {
    const steps = thread?.role === "worker" ? thread.plan?.steps : null;
    if (!steps?.length) return null;
    const active = steps.findIndex((step) => step.status === "in_progress");
    const done = steps.filter((step) => step.status === "done").length;
    const total = steps.length;
    const label = active >= 0
      ? tr("workerPlan.current", { position: active + 1, total, title: steps[active].title })
      : tr("workerPlan.completed", { done, total });
    return { steps, active, done, total, label };
  }

  function workerPlanStepIcon(status) {
    if (status === "done") {
      return `<svg class="ico worker-plan-step-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M3.2 8.4 6.4 11.4 12.8 4.6"/></svg>`;
    }
    if (status === "in_progress") {
      return `<svg class="ico worker-plan-step-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="5.2"/><circle cx="8" cy="8" r="2" fill="currentColor" stroke="none"/></svg>`;
    }
    if (status === "blocked") {
      return `<svg class="ico worker-plan-step-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="5.5"/><path d="M8 5.3v3.1M8 10.7h.01"/></svg>`;
    }
    if (status === "skipped") {
      return `<svg class="ico worker-plan-step-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M4.5 8h7"/></svg>`;
    }
    return `<svg class="ico worker-plan-step-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="5"/></svg>`;
  }

  function buildWorkerPlanStepEl(step, isActive, statusLabelText) {
    const li = document.createElement("li");
    li.className = "worker-plan-step";
    li.dataset.planStepId = step.id;
    li.dataset.status = step.status;
    if (isActive) li.setAttribute("aria-current", "step");
    li.innerHTML = `${workerPlanStepIcon(step.status)}<div class="worker-plan-step-title" dir="auto"></div><span class="worker-plan-step-status"></span>`;
    const titleEl = li.querySelector(".worker-plan-step-title");
    if (titleEl) titleEl.textContent = step.title || "";
    const statusEl = li.querySelector(".worker-plan-step-status");
    if (statusEl) statusEl.textContent = statusLabelText;
    if (step.note) {
      const noteEl = document.createElement("div");
      noteEl.className = "worker-plan-note";
      noteEl.setAttribute("dir", "auto");
      noteEl.textContent = step.note;
      li.appendChild(noteEl);
    }
    return li;
  }

  function syncWorkerPlanStepEl(li, step, isActive, statusLabelText) {
    const prevStatus = li.dataset.status;
    if (prevStatus !== step.status) {
      li.dataset.status = step.status;
      const oldIcon = li.querySelector(".worker-plan-step-icon");
      if (oldIcon) {
        const tmp = document.createElement("span");
        tmp.innerHTML = workerPlanStepIcon(step.status);
        const nextIcon = tmp.firstElementChild;
        if (nextIcon) {
          if (typeof oldIcon.replaceWith === "function") oldIcon.replaceWith(nextIcon);
          else {
            li.insertBefore(nextIcon, oldIcon);
            oldIcon.remove?.();
          }
        }
      }
    }
    if (isActive) li.setAttribute("aria-current", "step");
    else li.removeAttribute("aria-current");
    const titleEl = li.querySelector(".worker-plan-step-title");
    const nextTitle = step.title || "";
    if (titleEl && titleEl.textContent !== nextTitle) titleEl.textContent = nextTitle;
    const statusEl = li.querySelector(".worker-plan-step-status");
    if (statusEl && statusEl.textContent !== statusLabelText) statusEl.textContent = statusLabelText;
    const existingNote = li.querySelector(".worker-plan-note");
    if (step.note) {
      if (existingNote) {
        if (existingNote.textContent !== step.note) existingNote.textContent = step.note;
      } else {
        const noteEl = document.createElement("div");
        noteEl.className = "worker-plan-note";
        noteEl.setAttribute("dir", "auto");
        noteEl.textContent = step.note;
        li.appendChild(noteEl);
      }
    } else if (existingNote) {
      existingNote.remove?.();
    }
    return li;
  }

  function renderWorkerPlan(pane, thread) {
    const disclosure = pane.el("worker-plan");
    if (!disclosure) return;
    const plan = workerPlanProgress(thread);
    const threadId = thread?.id || "";
    if (disclosure.dataset.threadId !== threadId) {
      disclosure.dataset.threadId = threadId;
      disclosure.open = !collapsedWorkerPlans.has(threadId);
      delete disclosure.dataset.planKey;
    }
    disclosure.classList.toggle("hidden", !plan);
    const stepsList = pane.el("worker-plan-steps");
    if (!plan) {
      delete disclosure.dataset.planKey;
      stepsList.replaceChildren();
      return;
    }
    const planKey = JSON.stringify([i18n?.getLang(), plan.active, plan.done, plan.total, plan.steps]);
    if (disclosure.dataset.planKey === planKey) return;
    disclosure.dataset.planKey = planKey;

    const count = pane.el("worker-plan-count");
    count.textContent = `${plan.done}/${plan.total}`;
    count.title = tr("workerPlan.completed", plan);
    pane.el("worker-plan-progress").style.width = `${plan.done / plan.total * 100}%`;
    const current = pane.el("worker-plan-current");
    current.textContent = plan.active >= 0 ? plan.label : "";
    current.title = current.textContent;
    const statuses = {
      done: tr("workerPlan.done"),
      in_progress: tr("workerPlan.inProgress"),
      pending: tr("workerPlan.pending"),
      skipped: tr("workerPlan.skipped"),
      blocked: tr("workerPlan.blocked"),
    };
    const existingById = new Map();
    for (const child of Array.from(stepsList.children || [])) {
      const sid = child.dataset?.planStepId;
      if (sid && !existingById.has(sid)) existingById.set(sid, child);
    }
    const desired = plan.steps.map((step, index) => {
      const isActive = index === plan.active;
      const statusText = statuses[step.status] || "";
      const reused = step.id ? existingById.get(step.id) : null;
      if (reused) {
        existingById.delete(step.id);
        return syncWorkerPlanStepEl(reused, step, isActive, statusText);
      }
      return buildWorkerPlanStepEl(step, isActive, statusText);
    });
    const desiredSet = new Set(desired);
    for (const child of Array.from(stepsList.children || [])) {
      if (!desiredSet.has(child)) child.remove?.();
    }
    for (let i = 0; i < desired.length; i++) {
      const node = desired[i];
      if (stepsList.children[i] !== node) stepsList.insertBefore(node, stepsList.children[i] || null);
    }
  }

  function refreshWorkerPlan(pane, thread) {
    const box = pane.el("messages-container");
    const position = captureConversationPosition(pane, box);
    renderWorkerPlan(pane, thread);
    restoreConversationPosition(pane, box, position);
  }

  const threadItemRefs = new WeakMap();

  function createThreadItem(t, showWorkerActivity = false, ownerTitle = "") {
    const el = document.createElement("div");
    el.dataset.threadId = t.id;

    const top = document.createElement("div");
    top.className = "thread-row-top";
    const dot = document.createElement("span");
    dot.setAttribute("role", "img");
    const titleEl = document.createElement(needsUserInput(t) ? "button" : "span");
    if (titleEl.tagName === "BUTTON") {
      titleEl.type = "button";
      titleEl.className = "thread-name attention-thread-link";
    } else {
      titleEl.className = "thread-name";
    }
    top.append(dot, titleEl);

    const meta = document.createElement("div");
    meta.className = "thread-row-meta";
    const details = document.createElement("span");
    details.className = "thread-details";
    const modelTag = document.createElement("span");
    modelTag.className = "thread-model-tag";
    details.appendChild(modelTag);
    meta.appendChild(details);

    el.append(top, meta);

    const refs = {
      thread: t,
      top,
      dot,
      titleEl,
      unreadBadge: null,
      planChip: null,
      resBtn: null,
      delBtn: null,
      meta,
      details,
      modelTag,
      branchTag: null,
      activityEl: null,
      planTrack: null,
      planFill: null,
    };
    threadItemRefs.set(el, refs);

    el.addEventListener("click", () => {
      const cur = threadItemRefs.get(el)?.thread;
      if (!cur) return;
      setSidebarOpen(false);
      jumpToThread(cur.id, { pushHistory: true });
    });
    if (!t.is_default) {
      el.addEventListener("dblclick", (event) => {
        event.stopPropagation();
        const thread = threadItemRefs.get(el)?.thread;
        if (thread) openThreadTitleForm(thread);
      });
    }
    syncThreadItem(el, t, showWorkerActivity, ownerTitle);
    return el;
  }

  function syncThreadItem(el, t, showWorkerActivity = false, ownerTitle = "") {
    const refs = threadItemRefs.get(el);
    if (!refs) return createThreadItem(t, showWorkerActivity, ownerTitle);
    refs.thread = t;

    const openPane = paneForThread(t.id);
    const isSplitOpen = Boolean(openPane && hasSplitView() && !state.workerMaximized && isPaneVisible(openPane));
    const itemCls = [
      "thread-item",
      t.role === "coordinator" ? "coordinator-item" : "",
      t.status === "resolved" ? "is-resolved" : "",
      t.id === state.activeThreadId ? "active" : "",
      isSplitOpen ? "is-open-thread" : "",
    ].filter(Boolean).join(" ");
    if (el.className !== itemCls) el.className = itemCls;
    if (el.dataset.threadId !== t.id) el.dataset.threadId = t.id;

    // Keep the status dot mounted and untouched when status is unchanged so pulse never restarts.
    syncThreadStatusDot(refs.dot, threadIndicatorStatus(t), t.role);

    const wantsButton = needsUserInput(t);
    const titleText = displayThreadTitle(t);
    if ((refs.titleEl.tagName === "BUTTON") !== wantsButton) {
      const nextTitle = document.createElement(wantsButton ? "button" : "span");
      if (wantsButton) {
        nextTitle.type = "button";
        nextTitle.className = "thread-name attention-thread-link";
      } else {
        nextTitle.className = "thread-name";
      }
      nextTitle.textContent = titleText;
      refs.titleEl.replaceWith(nextTitle);
      refs.titleEl = nextTitle;
    } else if (refs.titleEl.textContent !== titleText) {
      refs.titleEl.textContent = titleText;
    }

    const showUnread = t.unread_count > 0 && t.status !== "resolved";
    if (showUnread) {
      if (!refs.unreadBadge) {
        refs.unreadBadge = document.createElement("span");
        refs.unreadBadge.className = "unread-badge";
      }
      const unreadText = String(t.unread_count);
      if (refs.unreadBadge.textContent !== unreadText) refs.unreadBadge.textContent = unreadText;
    } else {
      refs.unreadBadge?.remove();
      refs.unreadBadge = null;
    }

    const plan = workerPlanProgress(t);
    if (plan) {
      if (!refs.planChip) {
        refs.planChip = document.createElement("span");
        refs.planChip.className = "worker-progress-chip";
      }
      const chipText = `${plan.active >= 0 ? plan.active + 1 : plan.done}/${plan.total}`;
      if (refs.planChip.textContent !== chipText) refs.planChip.textContent = chipText;
      if (refs.planChip.title !== plan.label) {
        refs.planChip.title = plan.label;
        refs.planChip.setAttribute("aria-label", plan.label);
      }
    } else {
      refs.planChip?.remove();
      refs.planChip = null;
    }

    const isRes = t.status === "resolved";
    const showResolve = !t.is_default && !t.pending_request && !(t.worktree_cleaned && isRes);
    if (showResolve) {
      if (!refs.resBtn) {
        const resBtn = document.createElement("button");
        resBtn.className = "thread-resolve-btn";
        resBtn.addEventListener("click", (e) => {
          const cur = threadItemRefs.get(el)?.thread;
          if (!cur) return;
          e.stopPropagation();
          void resolveOrReopenThread(cur);
        });
        refs.resBtn = resBtn;
      }
      const resMode = isRes ? "reopen" : "resolve";
      if (refs.resBtn.dataset.mode !== resMode) {
        refs.resBtn.dataset.mode = resMode;
        refs.resBtn.innerHTML = isRes ? REOPEN_SVG : CHECK_SVG;
      }
      const resTitle = isRes ? tr("thread.reopenTitle") : tr("thread.resolveTitle");
      if (refs.resBtn.title !== resTitle) refs.resBtn.title = resTitle;
    } else {
      refs.resBtn?.remove();
      refs.resBtn = null;
    }

    if (!t.is_default) {
      if (!refs.delBtn) {
        const del = document.createElement("button");
        del.className = "thread-del-btn";
        del.innerHTML = CLOSE_SVG;
        del.addEventListener("click", async (e) => {
          const cur = threadItemRefs.get(el)?.thread;
          if (!cur) return;
          e.stopPropagation();
          const confirmKey = cur.role === "coordinator" ? "thread.deleteCoordinatorConfirm" : "thread.deleteConfirm";
          if (!confirm(tr(confirmKey, { title: cur.title }))) return;
          try {
            await apiJson(`/api/threads/${cur.id}`, { method: "DELETE" });
            const pane = paneForThread(cur.id);
            forgetThread(cur.id);
            if (pane === conversationPanes.worker) closeWorkerConversation({ navigate: true });
            await loadProject(state.activeProjectId, false);
            toast(tr("thread.deletedToast", { title: cur.title }));
          } catch (err) {
            toast(tr("thread.deleteFailedToast", { msg: err.message }));
          }
        });
        refs.delBtn = del;
      }
      const delTitle = tr(t.role === "coordinator" ? "thread.deleteCoordinator" : "thread.deleteTitle");
      if (refs.delBtn.title !== delTitle) {
        refs.delBtn.title = delTitle;
        refs.delBtn.setAttribute("aria-label", delTitle);
      }
    } else {
      refs.delBtn?.remove();
      refs.delBtn = null;
    }

    const orderedTop = [refs.dot, refs.titleEl, refs.unreadBadge, refs.planChip, refs.resBtn, refs.delBtn].filter(Boolean);
    for (let i = 0; i < orderedTop.length; i++) {
      if (refs.top.children[i] !== orderedTop[i]) refs.top.insertBefore(orderedTop[i], refs.top.children[i] || null);
    }
    while (refs.top.children.length > orderedTop.length) refs.top.lastElementChild.remove();

    const modelText = [ownerTitle, t.driver, t.model].filter(Boolean).join(" · ");
    if (refs.modelTag.textContent !== modelText) refs.modelTag.textContent = modelText;
    if (t.branch_name) {
      if (!refs.branchTag) {
        refs.branchTag = document.createElement("span");
        refs.branchTag.className = "thread-branch-tag";
        refs.details.appendChild(refs.branchTag);
      }
      if (refs.branchTag.textContent !== t.branch_name) {
        refs.branchTag.textContent = t.branch_name;
        refs.branchTag.title = t.branch_name;
      }
    } else if (refs.branchTag) {
      refs.branchTag.remove();
      refs.branchTag = null;
    }

    if (showWorkerActivity) {
      if (!refs.activityEl) {
        refs.activityEl = document.createElement("span");
        refs.activityEl.className = "thread-activity hidden";
        refs.meta.appendChild(refs.activityEl);
      }
      sidebarWorkerRows.set(t.id, refs.meta);
      updateWorkerPreview(t);
    } else {
      if (refs.activityEl) {
        refs.activityEl.remove();
        refs.activityEl = null;
      }
      refs.details.classList.remove("hidden");
    }

    if (plan) {
      if (!refs.planTrack) {
        refs.planTrack = document.createElement("div");
        refs.planTrack.className = "worker-progress-track";
        refs.planTrack.setAttribute("aria-hidden", "true");
        refs.planFill = document.createElement("div");
        refs.planTrack.append(refs.planFill);
        el.append(refs.planTrack);
      }
      const nextWidth = `${plan.done / plan.total * 100}%`;
      if (refs.planFill.style.width !== nextWidth) refs.planFill.style.width = nextWidth;
    } else if (refs.planTrack) {
      refs.planTrack.remove();
      refs.planTrack = null;
      refs.planFill = null;
    }

    return el;
  }

  function renderThreadItem(t, showWorkerActivity = false) {
    return createThreadItem(t, showWorkerActivity);
  }

  const branchReviews = new Map();
  const reviewTimers = new Map();
  const reviewRequests = new Map();
  const appliedReviews = new Map();
  let reviewSequence = 0;
  const branchActions = new Map();
  let landConfirmation = null;

  function isBranchWorker(t) {
    return t?.role === "worker" && t.workspace_mode === "worktree" && Boolean(t.branch_name && t.base_branch);
  }

  function reviewReason(reason) {
    const key = `land.reason.${reason || "git_state"}`;
    const value = tr(key);
    return value === key ? tr("land.reason.git_state") : value;
  }

  function checkLabel(status) {
    const key = `land.check.${status}`;
    const value = tr(key);
    return value === key ? tr("land.check.unknown") : value;
  }

  function applyBranchReview(review, sequence) {
    const { thread_id: id } = review;
    if (!state.threads.some((t) => t.id === id) || sequence < (appliedReviews.get(id) || 0)) return false;
    appliedReviews.set(id, sequence);
    if (JSON.stringify(branchReviews.get(id)) === JSON.stringify(review)) return false;
    branchReviews.set(id, review);
    return true;
  }

  function renderReviewChanges() {
    renderWorkerGitBar(conversationPanes.worker);
    renderChangesBranchReview();
    renderSidebarThreads();
  }

  function hasActiveBranchWorker(projectId = state.activeProjectId) {
    return Boolean(
      projectId &&
      projectId === state.activeProjectId &&
      state.threads.some((t) => t.status !== "resolved" && isBranchWorker(t))
    );
  }

  async function refreshProjectReviews(projectId) {
    if (!hasActiveBranchWorker(projectId)) return;
    const pending = reviewRequests.get(projectId);
    if (pending) {
      pending.again = true;
      return;
    }
    const request = { sequence: ++reviewSequence, again: false };
    reviewRequests.set(projectId, request);
    try {
      const { reviews } = await apiJson(`/api/projects/${projectId}/reviews`);
      if (reviewRequests.get(projectId) !== request || projectId !== state.activeProjectId) return;
      let changed = false;
      for (const review of reviews) changed = applyBranchReview(review, request.sequence) || changed;
      if (changed) renderReviewChanges();
    } finally {
      if (reviewRequests.get(projectId) === request) {
        reviewRequests.delete(projectId);
        if (request.again) scheduleProjectReviews(projectId);
      }
    }
  }

  function scheduleProjectReviews(projectId) {
    if (!hasActiveBranchWorker(projectId)) {
      clearTimeout(reviewTimers.get(projectId));
      reviewTimers.delete(projectId);
      return;
    }
    clearTimeout(reviewTimers.get(projectId));
    reviewTimers.set(projectId, setTimeout(() => {
      reviewTimers.delete(projectId);
      refreshProjectReviews(projectId).catch(() => {});
    }, 100));
  }

  async function refreshSelectedReview(threadId, force = false) {
    const t = state.threads.find((thread) => thread.id === threadId);
    if (!isBranchWorker(t)) return;
    const sequence = ++reviewSequence;
    const { review } = await apiJson(`/api/threads/${threadId}/review${force ? "?refresh=1" : ""}`);
    if (review && applyBranchReview(review, sequence)) renderReviewChanges();
  }

  function branchButton(action, label, options = {}) {
    const { disabled, reason, primary } = options;
    return `<button type="button" class="btn btn-xs ${primary ? "btn-primary" : "btn-ghost"}" data-branch-action="${action}"
      ${disabled ? `disabled title="${escHtml(reason || reviewReason("thread_busy"))}"` : ""}>${escHtml(label)}</button>`;
  }

  function branchReviewContent(t) {
    const show = isBranchWorker(t);
    const review = show && branchReviews.get(t.id);
    const action = show && branchActions.get(t.id);
    let html = "", controls = "";
    if (show) {
      const refs = `${t.base_branch} ← ${t.branch_name}`;
      html = `<span class="branch-ref" title="${escHtml(refs)}">${escHtml(refs)}</span>`;
      if (review) {
        const status = action === "check" ? "running" : review.check_status;
        const busy = Boolean(action) || isThreadRunning(t);
        const needsCheck = review.check_cmd && status !== "passed";
        const reason = busy ? "thread_busy" : review.blocker || (needsCheck ? "check_required" : "");
        if (!t.worktree_cleaned && review.head_sha) {
          html += `<span>${escHtml(tr("land.commits", { ahead: review.ahead, behind: review.behind }))}</span>`;
        }
        if (status !== "off" && !t.worktree_cleaned) {
          html += `<span class="branch-check" data-status="${escHtml(status)}">${escHtml(checkLabel(status))}</span>`;
        }
        if (review.landed || t.worktree_cleaned) {
          html += `<span>${escHtml(tr(t.worktree_cleaned ? "land.cleaned" : "land.landed"))}</span>`;
          if (t.status !== "resolved") html += branchButton("resolve", tr("header.resolve"), { disabled: busy });
          if (review.cleanup && !t.worktree_cleaned) html += branchButton("cleanup", tr("land.cleanup"), { disabled: busy });
          if (review.cleanup_blocker) html += `<span class="branch-review-reason">${escHtml(reviewReason(review.cleanup_blocker))}</span>`;
        } else {
          if (review.check_cmd) {
            html += branchButton("check", tr("land.runCheck"), {
              disabled: busy || !review.can_check, reason: reviewReason(review.dirty ? "worker_dirty" : reason),
            });
          }
          controls += branchButton("land", tr(review.can_ff ? "land.land" : "land.rebaseLand"), {
            primary: true, disabled: busy || !review.ready || needsCheck, reason: reviewReason(reason),
          });
          if (!busy && review.ready && needsCheck) controls += branchButton("override", tr("land.override"));
          if (reason) controls += `<span class="branch-review-reason">${escHtml(reviewReason(reason))}</span>`;
          else if (review.rebase === "unknown") controls += `<span class="branch-review-reason">${escHtml(tr("land.rebaseUnknown"))}</span>`;
        }
        html += branchButton("refresh", tr("action.refresh"), { disabled: busy });
      } else {
        html += `<span>${escHtml(tr("land.loading"))}</span>`;
      }
    }
    return { show, html, controls, review };
  }

  function renderChangesBranchReview() {
    const { show, html, controls, review } = branchReviewContent(getDiffThread());
    const changes = $("changes-branch-review");
    changes.classList.toggle("hidden", !show);
    const check = review?.check;
    const log = check ? [check.head_sha.slice(0, 12), check.summary, check.log_tail].filter(Boolean).join("\n") : "";
    const nextHtml = html + controls + (log ? `<details class="branch-check-details">
      <summary>${escHtml(tr("land.checkOutput"))}</summary><pre>${escHtml(log)}</pre>
    </details>` : "");
    if (changes.dataset.markup === nextHtml) return;
    const wasCheckOpen = Boolean(changes.querySelector(".branch-check-details")?.open);
    changes.dataset.markup = nextHtml;
    changes.innerHTML = nextHtml;
    if (wasCheckOpen) {
      const details = changes.querySelector(".branch-check-details");
      if (details) details.open = true;
    }
  }

  function confirmLand(t, review, force) {
    const mode = review.can_ff ? "ff" : "rebase";
    landConfirmation = {
      id: t.id,
      body: { mode, expected_head: review.head_sha, expected_base: review.base_sha, force, expected_check: review.check_cmd },
    };
    $("land-dialog-branch").textContent = `${review.base} ← ${review.branch}`;
    $("land-dialog-sha").textContent = review.head_sha;
    $("land-dialog-diffstat").textContent = review.diffstat || tr("land.noDiffstat");
    $("land-dialog-check").textContent = checkLabel(review.check_status);
    $("land-dialog-command").textContent = review.check_cmd;
    $("land-dialog-mode").textContent = tr(mode === "ff" ? "land.ffConfirm" :
      force ? "land.rebaseForceConfirm" : "land.rebaseConfirm");
    $("land-dialog-force").textContent = force ? tr("land.forceConfirm") : "";
    $("land-dialog-log").classList.toggle("hidden", !review.check?.log_tail);
    $("land-dialog-log").open = false;
    $("land-dialog-tail").textContent = review.check?.log_tail || "";
    $("land-dialog-error").textContent = "";
    $("land-dialog-submit").textContent = tr(force ? "land.forceLand" : "land.land");
    $("land-dialog-submit").disabled = false;
    $("land-dialog").showModal();
    $("land-dialog-cancel").focus();
  }

  async function branchMutation(t, action, suffix, payload, success) {
    branchActions.set(t.id, action);
    renderReviewChanges();
    try {
      const result = await apiJson(`/api/threads/${t.id}/${suffix}`, {
        method: "POST", body: JSON.stringify(payload),
      });
      if (result.thread) {
        const index = state.threads.findIndex((thread) => thread.id === t.id);
        if (index >= 0 && state.threads[index].updated_at <= result.thread.updated_at) {
          state.threads[index] = result.thread;
          syncActiveProjectSnapshot();
        }
        const pane = paneForThread(t.id);
        if (pane) renderChatHeader(pane);
      }
      if (success) toast(tr(success));
      return result;
    } finally {
      branchActions.delete(t.id);
      scheduleProjectReviews(t.project_id);
      renderReviewChanges();
      if (paneForThread(t.id)) {
        await refreshSelectedReview(t.id, true).catch(() => {});
        if (t.role === "worker") scheduleWorkerDiffStat(t.id, { delay: 80, resetDismiss: true });
        if (isDiffModalOpen()) void refreshDiff();
      }
    }
  }

  async function activateBranchAction(action, t = getActiveThread()) {
    const review = t && branchReviews.get(t.id);
    if (!review || branchActions.has(t.id)) return;
    switch (action) {
      case "land":
      case "override":
        confirmLand(t, review, action === "override");
        break;
      case "refresh":
        await refreshSelectedReview(t.id, true);
        scheduleProjectReviews(t.project_id);
        break;
      case "check":
        await branchMutation(t, action, "checks/run", { expected_head: review.head_sha });
        break;
      case "cleanup":
        if (confirm(tr("land.cleanupConfirm"))) await branchMutation(t, action, "land/cleanup", {}, "land.cleaned");
        break;
      case "resolve":
        await branchMutation(t, action, "resolve", {});
        break;
    }
  }

  function wireBranchReview() {
    $("changes-branch-review").addEventListener("click", (event) => {
      const action = event.target.closest("[data-branch-action]")?.dataset.branchAction;
      if (action) void activateBranchAction(action, getDiffThread()).catch((err) => toast(reviewReason(err.data?.code)));
    });
    const dialog = $("land-dialog");
    const cancel = $("land-dialog-cancel");
    const submit = $("land-dialog-submit");
    cancel.addEventListener("click", () => dialog.close());
    dialog.addEventListener("cancel", (event) => {
      if (cancel.disabled) event.preventDefault();
    });
    $("land-form").addEventListener("submit", async (event) => {
      event.preventDefault();
      const request = landConfirmation;
      const t = request && state.threads.find((thread) => thread.id === request.id);
      if (!t || submit.disabled) return;
      submit.disabled = cancel.disabled = true;
      submit.textContent = tr("land.working");
      try {
        await branchMutation(t, "land", "land", request.body, "land.landed");
        dialog.close();
      } catch (err) {
        $("land-dialog-error").textContent = reviewReason(err.data?.code);
      } finally {
        cancel.disabled = false;
        submit.textContent = tr(request.body.force ? "land.forceLand" : "land.land");
      }
    });
  }

  function partitionWorkerThreads(threads, coordinator = null) {
    const coordinatorIds = coordinator?.is_default ? new Set(threads.filter((t) => t.role === "coordinator").map((t) => t.id)) : null;
    const workers = (threads || []).filter((t) => t.role === "worker" &&
      (!coordinator || t.parent_thread_id === coordinator.id || (coordinatorIds && !coordinatorIds.has(t.parent_thread_id))));
    const active = workers
      .filter((t) => t.status !== "resolved")
      .sort((a, b) => {
        const ra = STATUS_RANK[a.status] ?? 4;
        const rb = STATUS_RANK[b.status] ?? 4;
        if (ra !== rb) return ra - rb;
        return String(b.updated_at || "").localeCompare(String(a.updated_at || ""));
      });
    const resolved = workers
      .filter((t) => t.status === "resolved")
      .sort((a, b) => String(b.updated_at || "").localeCompare(String(a.updated_at || "")));
    return { active, resolved };
  }

  function reconcileThreadList(container, threads, showWorkerActivity, existingById, emptyMessage = null, ownerTitles = null) {
    if (!threads.length && emptyMessage !== null) {
      const existingEmpty = container.querySelector(":scope > .thread-list-empty");
      if (existingEmpty && container.children.length === 1) {
        if (existingEmpty.textContent !== emptyMessage) existingEmpty.textContent = emptyMessage;
        return;
      }
      const empty = existingEmpty || document.createElement("div");
      empty.className = "thread-list-empty";
      empty.style.cssText = "padding:10px 6px;font-size:12px;color:var(--text-faint)";
      empty.textContent = emptyMessage;
      container.replaceChildren(empty);
      return;
    }
    const desired = threads.map((thread) => {
      const owner = thread.role === "worker" && ownerTitles &&
        (ownerTitles.get(thread.parent_thread_id) || ownerTitles.get(null));
      const reused = existingById.get(thread.id);
      if (reused) {
        existingById.delete(thread.id);
        return syncThreadItem(reused, thread, showWorkerActivity, owner);
      }
      return createThreadItem(thread, showWorkerActivity, owner);
    });
    const desiredSet = new Set(desired);
    for (const child of Array.from(container.children)) {
      if (!desiredSet.has(child)) child.remove();
    }
    for (let i = 0; i < desired.length; i++) {
      const node = desired[i];
      if (container.children[i] !== node) container.insertBefore(node, container.children[i] || null);
    }
  }

  function scrollRowIntoContainer(container, row) {
    if (!container || !row || container.clientHeight <= 0) return;
    const cRect = container.getBoundingClientRect();
    const rRect = row.getBoundingClientRect();
    if (rRect.height <= 0) return;
    if (rRect.top < cRect.top) {
      container.scrollTop -= (cRect.top - rRect.top) + 4;
    } else if (rRect.bottom > cRect.bottom) {
      container.scrollTop += (rRect.bottom - cRect.bottom) + 4;
    }
  }

  function revealOpenSidebarThread(threadId) {
    if (!threadId) return;
    const sidebar = $("sidebar");
    const scrollBox = sidebar?.querySelector(".sidebar-scroll");
    if (!sidebar || !scrollBox) return;
    const row = sidebar.querySelector(`.thread-item[data-thread-id="${CSS.escape(threadId)}"]`);
    if (!row) return;
    const resolvedSection = $("resolved-section");
    const resolvedList = $("resolved-list");
    if (resolvedSection?.contains(row)) {
      if (!resolvedSection.open) {
        scrollRowIntoContainer(scrollBox, resolvedSection.querySelector(":scope > summary"));
        return;
      }
      scrollRowIntoContainer(resolvedList, row);
      scrollRowIntoContainer(scrollBox, resolvedSection);
      return;
    }
    scrollRowIntoContainer(scrollBox, row);
  }

  function renderSidebarThreads() {
    const coordSlot = $("coordinator-slot");
    const attentionWorkers = $("attention-workers");
    const workerList = $("worker-list");
    const resolvedSection = $("resolved-section");
    const resolvedSummary = resolvedSection.querySelector(":scope > summary");
    const resolvedList = $("resolved-list");
    const resolvedLabel = $("resolved-label");
    const resolvedOpenIndicator = $("resolved-open-indicator");
    const resolvedOpenTitle = $("resolved-open-title");
    const resolveDoneBtn = $("btn-resolve-done");

    const existingById = new Map();
    for (const box of [coordSlot, attentionWorkers, workerList, resolvedList]) {
      for (const row of box.querySelectorAll(":scope > .thread-item[data-thread-id]")) {
        existingById.set(row.dataset.threadId, row);
      }
    }
    sidebarWorkerRows.clear();

    const coordinators = state.threads.filter((t) => t.role === "coordinator");
    const ownerTitles = new Map();
    if (coordinators.length > 1) {
      for (const thread of coordinators) {
        const title = displayThreadTitle(thread);
        ownerTitles.set(thread.id, title);
        if (thread.is_default) ownerTitles.set(null, title);
      }
    }
    reconcileThreadList(coordSlot, coordinators.filter((t) => t.status !== "resolved"), false, existingById);
    $("btn-new-coordinator").disabled = !state.activeProjectId;

    const { active, resolved: resolvedWorkers } = partitionWorkerThreads(state.threads);
    const resolved = [...coordinators.filter((t) => t.status === "resolved"), ...resolvedWorkers];
    const attention = active.filter(needsUserInput);
    $("attention-group").classList.toggle("hidden", !attention.length);
    reconcileThreadList(attentionWorkers, attention, true, existingById, null, ownerTitles);
    const hasDone = active.some(isResolvableDone);
    resolveDoneBtn.classList.toggle("hidden", !hasDone);
    renderComposerSlashMenu(focusedPane());

    const regularActive = active.filter((thread) => !needsUserInput(thread));
    if (!active.length) {
      const msg = !state.activeProject && state.bootStatus !== "ready"
        ? null
        : (resolvedWorkers.length ? tr("sidebar.allResolved") : tr("sidebar.noActiveThreads"));
      reconcileThreadList(workerList, [], true, existingById, msg);
    } else {
      reconcileThreadList(workerList, regularActive, true, existingById, null, ownerTitles);
    }

    const openResolved = resolved.find((t) => isThreadVisibleInPane(t.id)) || null;
    if (resolved.length) {
      resolvedSection.classList.remove("hidden");
      const nextLabel = tr("sidebar.resolvedCount", { n: resolved.length });
      if (resolvedLabel.textContent !== nextLabel) resolvedLabel.textContent = nextLabel;
      reconcileThreadList(resolvedList, resolved, false, existingById, null, ownerTitles);
      const hasOpenResolved = Boolean(openResolved);
      const openResolvedActive = Boolean(openResolved && openResolved.id === state.activeThreadId);
      resolvedSection.classList.toggle("has-open-thread", hasOpenResolved);
      resolvedSummary?.classList.toggle("has-open-thread", hasOpenResolved);
      resolvedSummary?.classList.toggle("is-active-open", openResolvedActive);
      if (openResolved) {
        const openTitle = displayThreadTitle(openResolved);
        if (resolvedOpenTitle && resolvedOpenTitle.textContent !== openTitle) resolvedOpenTitle.textContent = openTitle;
        resolvedOpenIndicator?.classList.remove("hidden");
        if (resolvedSummary) resolvedSummary.title = openTitle;
      } else {
        resolvedOpenIndicator?.classList.add("hidden");
        if (resolvedOpenTitle && resolvedOpenTitle.textContent) resolvedOpenTitle.textContent = "";
        resolvedSummary?.removeAttribute("title");
      }
    } else {
      resolvedSection.classList.add("hidden");
      resolvedSection.classList.remove("has-open-thread");
      resolvedSummary?.classList.remove("has-open-thread", "is-active-open");
      resolvedSummary?.removeAttribute("title");
      resolvedOpenIndicator?.classList.add("hidden");
      if (resolvedOpenTitle && resolvedOpenTitle.textContent) resolvedOpenTitle.textContent = "";
      reconcileThreadList(resolvedList, [], false, existingById);
    }
    if ($("btn-worker-threads")?.getAttribute("aria-expanded") === "true") {
      renderWorkerThreadsList();
    }
    renderRecentThreads();
  }

  let recentThreadsTimer = null;

  function scheduleRecentThreadsRefresh() {
    clearTimeout(recentThreadsTimer);
    recentThreadsTimer = setTimeout(() => {
      recentThreadsTimer = null;
      refreshRecentThreads().catch(() => {});
    }, 200);
  }

  async function refreshRecentThreads() {
    const seq = ++state.recentThreadsSeq;
    const excludedProjectId = displayProjectId() || "";
    const params = new URLSearchParams({ limit: "15" });
    if (excludedProjectId) params.set("exclude_project_id", excludedProjectId);
    const res = await apiJson(`/api/threads/recent?${params}`);
    if (seq !== state.recentThreadsSeq || excludedProjectId !== (displayProjectId() || "")) return;
    state.recentThreads = Array.isArray(res.threads) ? res.threads : [];
    state.recentThreadsProjectId = excludedProjectId || null;
    renderRecentThreads();
  }

  function recentThreadTitle(t) {
    if (t.is_default && t.title === "Coordinator") {
      return tr("sidebar.coordinator");
    }
    return t.title || tr("msg.workerFallbackTitle");
  }

  function renderRecentThreads() {
    const section = $("recents-section");
    const list = $("recents-list");
    if (!section || !list) return;
    const projectId = displayProjectId();
    const items = (state.recentThreads || [])
      .filter((t) => t.project_id !== projectId)
      .slice(0, 10);
    if (!items.length) {
      const pendingSwitchRefresh = Boolean(
        state.projects.length > 1 &&
        projectId &&
        state.recentThreadsProjectId &&
        state.recentThreadsProjectId !== projectId &&
        !section.open &&
        !section.classList.contains("hidden")
      );
      if (!pendingSwitchRefresh) section.classList.add("hidden");
      if (list.dataset.recentsKey !== "") {
        list.dataset.recentsKey = "";
        list.replaceChildren();
      }
      return;
    }
    section.classList.remove("hidden");
    const recentsKey = JSON.stringify([
      i18n?.getLang() || "",
      projectId || "",
      items.map((t) => [t.id, t.project_id, t.project_name, t.role, t.is_default, t.title, threadIndicatorStatus(t), t.unread_count, t.workspace_mode, t.branch_name]),
    ]);
    if (list.dataset.recentsKey === recentsKey) return;
    list.dataset.recentsKey = recentsKey;
    list.innerHTML = items.map((t) => {
      const title = recentThreadTitle(t);
      const isWorktree = t.workspace_mode === "worktree";
      const modeTitle = tr(isWorktree ? "sidebar.modeWorktree" : "sidebar.modeShared");
      const modeIcon = isWorktree ? WORKTREE_SVG : WORKSPACE_SVG;
      const showUnread = t.unread_count > 0 && t.status !== "resolved";
      const fullTooltip = [t.project_name, title, t.branch_name || modeTitle].filter(Boolean).join(" · ");
      return `<button type="button" class="thread-item recent-thread-item" data-project-id="${escHtml(t.project_id)}" data-thread-id="${escHtml(t.id)}" title="${escHtml(fullTooltip)}">
        <span class="thread-row-top">
          ${threadStatusDot(threadIndicatorStatus(t), t.role)}
          <span class="thread-name">${escHtml(title)}</span>
          ${showUnread ? `<span class="unread-badge">${t.unread_count}</span>` : ""}
        </span>
        <span class="thread-row-meta recent-thread-meta">
          <span title="${escHtml(modeTitle)}">${modeIcon}</span>
          <span class="recent-project-tag">${escHtml(t.project_name)}</span>
        </span>
      </button>`;
    }).join("");
  }

  async function openCrossProjectThread(projectId, threadId, { messageId = "" } = {}) {
    if (!projectId || !threadId) return;
    setSidebarOpen(false);
    setProjectSwitcherOpen(false);
    setWorkerThreadsOpen(false);
    if (projectId === state.activeProjectId && state.threads.some((t) => t.id === threadId)) {
      const target = state.threads.find((t) => t.id === threadId);
      await selectThread(threadId, {
        question: !messageId && needsUserInput(target),
        messageId,
        pushHistory: true,
      });
      return;
    }
    await loadProject(projectId, true, { threadId, messageId, pushHistory: true });
  }

  function getActiveThread(pane = focusedPane()) {
    return state.threads.find((t) => t.id === pane.activeThreadId) || null;
  }

  const requestKindLabels = {
    clarification: "attention.question",
    authorization: "attention.approval",
    dependency: "attention.dependency",
    review: "attention.review",
  };

  const approvalsByThread = new Map();
  const approvalSelections = new Set();
  const pendingApprovalDecisions = new Set();
  const openApprovalDetails = new Set();
  const approvalRiskLabels = { low: "approval.low", medium: "approval.medium", high: "approval.high" };
  const approvalScopeLabels = {
    once: "approval.once", thread: "approval.thread", project_rule: "approval.projectRule",
    project_policy: "approval.projectPolicy",
  };
  const approvalSourceLabels = {
    project_policy: "approval.byPolicy",
    project_rule: "approval.byRule",
    thread: "approval.byThread",
  };
  const approvalCategoryLabels = {
    external_message: "approval.externalMessage",
  };
  const APPROVAL_CHECK_SVG = `<svg class="ico approval-status-icon" aria-hidden="true" viewBox="0 0 24 24"><path d="M20 6 9 17l-5-5"/></svg>`;
  const APPROVAL_DENY_SVG = `<svg class="ico approval-status-icon" aria-hidden="true" viewBox="0 0 24 24"><path d="m18 6-12 12M6 6l12 12"/></svg>`;
  const APPROVAL_CHEVRON_SVG = `<svg class="ico approval-fold-chevron" aria-hidden="true" viewBox="0 0 24 24"><path d="m9 18 6-6-6-6"/></svg>`;

  function rememberApproval(approval) {
    let items = approvalsByThread.get(approval.thread_id);
    if (!items) approvalsByThread.set(approval.thread_id, items = new Map());
    const current = items.get(approval.id);
    if (current?.decision && !approval.decision) return;
    if (current?.delivery_interrupted && !approval.delivery_interrupted) return;
    items.set(approval.id, approval);
  }

  function approvalDate(value) {
    return new Date(value).toLocaleString(i18n?.getLang() === "zh" ? "zh-CN" : "en", {
      dateStyle: "medium", timeStyle: "short",
    });
  }

  function buildApprovalCard(approval, inBanner = false) {
    const card = document.createElement("section");
    const decided = Boolean(approval.decision);
    card.className = decided ? "approval-card approval-card-decided" : "approval-card";
    card.dataset.approvalId = approval.id;
    card.dataset.state = approval.decision || "pending";
    card.dataset.cardRisk = approval.risk || "low";
    card.setAttribute("aria-label", tr("attention.approval"));
    const enabled = state.approvalDecisions && !pendingApprovalDecisions.has(approval.id);
    const riskLabel = tr(approvalRiskLabels[approval.risk] || "approval.low");
    const scopeLabel = tr(approvalScopeLabels[approval.decision_scope || approval.scope] || "approval.once");
    const targetBlock = `
      <div class="approval-section">
        <span class="approval-section-label">${escHtml(tr("approval.target"))}</span>
        <code class="approval-target-code" dir="auto">${escHtml(approval.target)}</code>
      </div>`;
    const alternativeBlock = approval.alternative ? `
      <div class="approval-section approval-alternative">
        <span class="approval-section-label">${escHtml(tr("approval.alternative"))}</span>
        <p class="approval-alternative-text" dir="auto">${escHtml(approval.alternative)}</p>
      </div>` : "";
    if (decided) {
      const approved = approval.decision === "approved";
      const sourceKey = approvalSourceLabels[approval.decision_source];
      const actor = approval.decided_by ? escHtml(approval.decided_by) : "";
      const timestamp = approval.decided_at
        ? `<time datetime="${escHtml(approval.decided_at)}">${escHtml(approvalDate(approval.decided_at))}</time>`
        : "";
      const decidedMeta = actor && timestamp ? `${actor} · ${timestamp}` : (actor || timestamp);
      card.innerHTML = `
        <header class="approval-card-header">
          <strong class="approval-card-action" dir="auto">${escHtml(approval.action)}</strong>
          <div class="approval-card-pills">
            <span class="approval-risk" data-risk="${escHtml(approval.risk)}">${escHtml(riskLabel)}</span>
          </div>
        </header>
        <div class="approval-result" data-decision="${escHtml(approval.decision)}" role="status">
          <span class="approval-status-badge" data-decision="${escHtml(approval.decision)}">
            ${approved ? APPROVAL_CHECK_SVG : APPROVAL_DENY_SVG}
            <strong>${escHtml(tr(approved ? "approval.approved" : "approval.denied"))}</strong>
          </span>
          ${decidedMeta ? `<span class="approval-decided-meta">${decidedMeta}</span>` : ""}
          ${sourceKey ? `<span class="approval-source-pill">${escHtml(tr(sourceKey))}</span>` : ""}
          ${approval.delivery_interrupted ? `<span class="approval-warn-pill">${escHtml(tr("approval.resumeInterrupted"))}</span>` : ""}
        </div>
        <details class="approval-card-fold"${openApprovalDetails.has(approval.id) ? " open" : ""}>
          <summary class="approval-card-fold-trigger">
            ${APPROVAL_CHEVRON_SVG}
            <span>${escHtml(tr("approval.details"))}</span>
          </summary>
          <div class="approval-card-fold-body">
            ${targetBlock}
            <div class="approval-meta-row">
              <span class="approval-section-label">${escHtml(tr("approval.scope"))}</span>
              <span class="approval-scope-pill">${escHtml(scopeLabel)}</span>
            </div>
            ${alternativeBlock}
          </div>
        </details>`;
      card.querySelector(".approval-card-fold")?.addEventListener("toggle", (event) => {
        if (event.target.open) openApprovalDetails.add(approval.id);
        else openApprovalDetails.delete(approval.id);
      });
      return card;
    }
    card.innerHTML = `
      <header class="approval-card-header">
        <strong class="approval-card-action" dir="auto">${escHtml(approval.action)}</strong>
        <div class="approval-card-pills">
          <span class="approval-risk" data-risk="${escHtml(approval.risk)}">${escHtml(riskLabel)}</span>
          <span class="approval-scope-pill" title="${escHtml(`${tr("approval.scope")}: ${scopeLabel}`)}">${escHtml(scopeLabel)}</span>
        </div>
      </header>
      <div class="approval-card-body">
        ${targetBlock}
        ${alternativeBlock}
      </div>
      <footer class="approval-card-footer">
        ${approval.can_save_rule && state.approvalDecisions ? `
          <label class="approval-always"><input type="checkbox" ${approvalSelections.has(approval.id) ? "checked" : ""} ${enabled ? "" : "disabled"}>
            <span>${escHtml(tr("approval.always"))}</span>
          </label>` : ""}
        <div class="approval-actions">
          <button type="button" class="btn btn-primary btn-sm" data-decision="approved" ${enabled ? "" : "disabled"}>${escHtml(tr("approval.approve"))}</button>
          <button type="button" class="btn btn-ghost btn-sm" data-decision="denied" ${enabled ? "" : "disabled"}>${escHtml(tr("approval.deny"))}</button>
          ${inBanner ? `<button type="button" class="btn btn-ghost btn-sm approval-jump">${escHtml(tr("approval.jump"))}</button>` : ""}
        </div>
        ${state.approvalDecisions ? "" : `<p class="approval-note">${escHtml(tr("approval.ssoRequired"))}</p>`}
      </footer>`;
    card.querySelector(".approval-jump")?.addEventListener("click", () => {
      void jumpToQuestion(paneForThread(approval.thread_id), approval.thread_id, { interactive: true })
        .catch((err) => toast(tr("error.failed", { msg: err.message })));
    });
    card.querySelector(".approval-always input")?.addEventListener("change", (event) => {
      if (event.target.checked) approvalSelections.add(approval.id);
      else approvalSelections.delete(approval.id);
      for (const checkbox of approvalCardControls(approval.id, "input")) checkbox.checked = event.target.checked;
    });
    for (const button of card.querySelectorAll("button[data-decision]")) {
      button.addEventListener("click", () => void sendApprovalDecision(approval, button.dataset.decision));
    }
    return card;
  }

  function approvalCardControls(id, selector = "button[data-decision], input") {
    return [...document.querySelectorAll(`.approval-card[data-approval-id="${CSS.escape(id)}"]`)]
      .flatMap((card) => [...card.querySelectorAll(selector)]);
  }

  function applyApprovalUpdate(approval) {
    rememberApproval(approval);
    if (approval.decision) approvalSelections.delete(approval.id);
    const pane = paneForThread(approval.thread_id);
    if (pane) {
      renderAttention(pane, getActiveThread(pane));
      renderMessages(pane);
    }
  }

  async function sendApprovalDecision(approval, decision) {
    if (pendingApprovalDecisions.has(approval.id) || !state.approvalDecisions) return;
    pendingApprovalDecisions.add(approval.id);
    for (const control of approvalCardControls(approval.id)) control.disabled = true;
    try {
      const data = await apiJson(`/api/threads/${approval.thread_id}/approvals/${approval.id}/decision`, {
        method: "POST",
        body: JSON.stringify({ decision, always_allow: decision === "approved" && approvalSelections.has(approval.id) }),
      });
      applyApprovalUpdate(data.approval);
    } catch (err) {
      const pane = paneForThread(approval.thread_id);
      if (err.status === 409 && pane) void hydratePane(pane, approval.thread_id);
      toast(tr("error.failed", { msg: err.message }));
    } finally {
      pendingApprovalDecisions.delete(approval.id);
      for (const control of approvalCardControls(approval.id)) control.disabled = false;
    }
  }

  function isSilentPolicyApproval(approval) {
    return Boolean(approval && approval.decision === "approved" && approval.decision_source === "project_policy");
  }

  function messageApprovals(message, threadId = message.thread_id) {
    return Array.from(approvalsByThread.get(threadId)?.values() || [])
      .filter((approval) => approval.source_message_id === message.id && !isSilentPolicyApproval(approval));
  }

  function appendMessageApprovals(wrap, message, threadId) {
    if (message.role !== "assistant") return;
    for (const approval of messageApprovals(message, threadId)) {
      wrap.appendChild(buildApprovalCard(approval));
    }
  }

  const pendingLegacyRequestActions = new Set();

  function focusPaneComposer(pane) {
    if (!pane || !isPaneVisible(pane)) return;
    focusConversation(pane);
    setComposerPreview(pane, false);
    const input = pane.el("composer-input");
    if (!input) return;
    pane.el("composer-wrap")?.scrollIntoView({ block: "nearest" });
    input.focus();
  }

  function setLegacyAttentionBusy(pane, busy) {
    for (const id of ["attention-approve", "attention-deny", "attention-dismiss"]) {
      const btn = pane.el(id);
      if (btn) btn.disabled = busy;
    }
  }

  function renderAttention(pane, thread) {
    const request = pendingUserRequest(thread);
    const approval = request?.approval && (approvalsByThread.get(thread.id)?.get(request.id) || request.approval);
    const show = needsUserInput(thread) && !approval?.decision;
    const approvalSlot = pane.el("attention-approval");
    const cardKey = show && approval ? JSON.stringify([approval.id, state.approvalDecisions, i18n?.getLang()]) : "";
    if (approvalSlot.dataset.cardKey !== cardKey) {
      approvalSlot.dataset.cardKey = cardKey;
      approvalSlot.replaceChildren(...(cardKey ? [buildApprovalCard(approval, true)] : []));
    }
    pane.el("attention-banner").classList.toggle("hidden", !show);
    pane.el("attention-banner").classList.toggle("has-approval", Boolean(cardKey));
    pane.el("attention-legacy").classList.toggle("hidden", Boolean(cardKey));
    const owner = thread?.role === "worker" && ownerCoordinator(thread, state.threads);
    const back = pane.el("btn-return-coordinator");
    back.classList.toggle("hidden", hasSplitView() || !owner);
    if (owner) {
      back.title = tr("attention.returnOwner", { title: displayThreadTitle(owner) });
      back.setAttribute("aria-label", back.title);
    }
    if (!show || approval) return;
    pane.el("attention-kind").textContent = tr(requestKindLabels[request?.kind] || "attention.question");
    pane.el("attention-question").textContent = request?.question || thread.last_summary || tr("attention.needsInput");
    const isAuth = request?.kind === "authorization";
    const busy = Boolean(request?.id && pendingLegacyRequestActions.has(request.id)) ||
      state.busyComposers.has(thread.id) || isRuntimeSaving(thread.id);
    const approveBtn = pane.el("attention-approve");
    const denyBtn = pane.el("attention-deny");
    const replyBtn = pane.el("attention-reply");
    const jump = pane.el("attention-jump");
    const dismissBtn = pane.el("attention-dismiss");
    approveBtn.classList.toggle("hidden", !isAuth);
    denyBtn.classList.toggle("hidden", !isAuth);
    replyBtn.classList.toggle("hidden", false);
    jump.classList.toggle("hidden", !request?.source_message_id);
    jump.href = `#thread/${thread.id}`;
    dismissBtn.classList.toggle("hidden", !request);
    setLegacyAttentionBusy(pane, busy);
  }

  async function jumpToQuestion(pane, threadId, { interactive = false } = {}) {
    if (!pane || !isPaneVisible(pane)) return false;
    const request = pendingUserRequest(getActiveThread(pane));
    const source = request?.source_message_id;
    if (!source || pane.activeThreadId !== threadId) {
      if (interactive && pane.activeThreadId === threadId) {
        toast(tr("attention.questionUnavailable"));
        focusPaneComposer(pane);
      }
      return false;
    }
    const box = pane.el("messages-container");
    const selector = `[data-msg-id="${CSS.escape(source)}"]`;
    let row = box.querySelector(selector);
    if (!row) {
      let message = null;
      try {
        ({ message } = await apiJson(`/api/threads/${threadId}/messages/${encodeURIComponent(source)}`));
      } catch (err) {
        if (err.status === 404) {
          if (interactive && isPaneVisible(pane) && pane.activeThreadId === threadId) {
            toast(tr("attention.questionUnavailable"));
            focusPaneComposer(pane);
          }
          return false;
        }
        throw err;
      }
      if (!isPaneVisible(pane) || pane.activeThreadId !== threadId || pendingUserRequest(getActiveThread(pane))?.source_message_id !== source) return false;
      if (message) {
        const messages = (state.messagesByThread[threadId] ||= []);
        if (!messages.some((item) => item.id === source)) messages.unshift(message);
        renderMessages(pane);
        row = box.querySelector(selector);
      }
    }
    if (row) {
      for (let parent = row.parentElement; parent && parent !== box; parent = parent.parentElement) {
        if (parent.tagName === "DETAILS" && !parent.open) parent.open = true;
      }
    }
    if (!row || row.getBoundingClientRect().height === 0) {
      if (interactive && isPaneVisible(pane) && pane.activeThreadId === threadId) {
        toast(tr("attention.questionUnavailable"));
        focusPaneComposer(pane);
      }
      return false;
    }
    box.scrollTop += row.getBoundingClientRect().top - box.getBoundingClientRect().top - 12;
    pane.stickToBottom = false;
    pane.pendingMessageSend = null;
    clearMessageJump(pane);
    pane.lastMessageScrollTop = box.scrollTop;
    updateScrollBottomButton(pane, box);
    return true;
  }

  async function sendLegacyRequestDecision(pane, decision) {
    const thread = getActiveThread(pane);
    const request = pendingUserRequest(thread);
    if (!thread || !request || request.approval) return;
    const threadId = thread.id;
    const requestId = request.id;
    if (pendingLegacyRequestActions.has(requestId) || state.busyComposers.has(threadId) || isRuntimeSaving(threadId)) return;
    const content = decision === "approved" ? "Approved." : "Denied.";
    const { driver, model, effort, effortSet } = composerRuntime(thread);
    const queueAtRequest = state.queueByThread[threadId];
    pendingLegacyRequestActions.add(requestId);
    setComposerBusy(threadId, true);
    setLegacyAttentionBusy(pane, true);
    try {
      const requestBody = {
        content,
        driver,
        model,
        attachment_ids: [],
        request_id: requestId,
        mode: "auto",
      };
      if (effortSet) requestBody.effort = effort;
      const res = await apiJson(`/api/threads/${threadId}/messages`, {
        method: "POST",
        body: JSON.stringify(requestBody),
      });
      applyQueueResponse(threadId, res.queue, queueAtRequest);
      const index = state.threads.findIndex((item) => item.id === threadId);
      if (index >= 0) {
        const current = state.threads[index];
        const nextRequest = current.pending_request?.id === requestId
          ? { ...current.pending_request, status: "answering" }
          : current.pending_request;
        state.threads[index] = {
          ...current,
          pending_request: nextRequest,
          status: res.action === "started" ? "running" : (current.status === "waiting_user" ? "idle" : current.status),
          is_running: res.action === "started" ? true : current.is_running,
        };
        renderSidebarThreads();
        renderChatHeader(pane);
        renderAttention(pane, state.threads[index]);
      }
      if (isPaneVisible(pane) && pane.activeThreadId === threadId) {
        jumpToMessageBottom(pane, pane.el("messages-container"));
      }
    } catch (err) {
      if (err.status === 409) void hydratePane(pane, threadId);
      toast(tr("error.failed", { msg: err.message }));
    } finally {
      pendingLegacyRequestActions.delete(requestId);
      setComposerBusy(threadId, false);
      renderAttention(pane, getActiveThread(pane));
    }
  }

  function renderCoordinatorProjectTitle(pane, thread) {
    const pendingId = !thread && state.projectTransition ? displayProjectId() : null;
    const projectId = thread?.is_default ? thread.project_id : pendingId;
    const project = projectId && (state.projects.find((item) => item.id === projectId) || state.activeProject);
    const name = project?.name || "";
    const title = pane.el("active-project-title");
    title.textContent = name;
    title.title = name;
    title.hidden = !name;
  }

  function renderProjectTokenSummary() {
    const pill = $("project-token-pill");
    if (!state.activeProjectId || !state.threads.length) {
      pill.classList.add("hidden");
      pill.textContent = "";
      return;
    }
    let totalTok = 0;
    for (const thread of state.threads) {
      totalTok += (thread.total_input_tokens || 0) + (thread.total_output_tokens || 0);
    }
    if (totalTok > 0) {
      pill.textContent = tr("header.tokens", { n: fmtTokens(totalTok) });
      pill.classList.remove("hidden");
    } else {
      pill.classList.add("hidden");
      pill.textContent = "";
    }
  }

  function resolveEmptyPaneView(bootStatus, projectsLength, hasActiveProject, hasActiveThread) {
    if (hasActiveProject && hasActiveThread) return "chat";
    if (bootStatus === "loading") return "loading";
    if (bootStatus === "error") return "error";
    if (!hasActiveProject && projectsLength > 0) return "loading";
    return "empty";
  }

  function renderBootState(pane, view) {
    const bootEl = pane.el("boot-loading-state");
    if (!bootEl) return;
    const active = view === "loading" || view === "error";
    bootEl.classList.toggle("hidden", !active);
    if (!active) return;
    const isError = view === "error";
    bootEl.dataset.bootState = isError ? "error" : "loading";
    bootEl.setAttribute("role", isError ? "alert" : "status");
    bootEl.setAttribute("aria-live", isError ? "assertive" : "polite");
    const titleEl = pane.el("boot-loading-title");
    if (titleEl) {
      const key = isError ? "boot.loadFailed" : "boot.loading";
      titleEl.dataset.i18n = key;
      titleEl.textContent = tr(key);
    }
    const detailEl = pane.el("boot-loading-detail");
    if (detailEl) {
      const detail = isError ? (state.bootError || tr("boot.loadFailedDetail")) : "";
      detailEl.textContent = detail;
      detailEl.classList.toggle("hidden", !detail);
    }
    const retryBtn = pane.el("btn-boot-retry");
    if (retryBtn) {
      retryBtn.classList.toggle("hidden", !isError);
      retryBtn.disabled = !isError || bootLoadInFlight;
    }
  }

  function renderChatHeader(pane) {
    const t = getActiveThread(pane);
    renderCoordinatorProjectTitle(pane, t);
    renderAttention(pane, t);
    renderProjectTokenSummary();
    if (isDiffModalOpen() && t?.id === getDiffThread()?.id) renderChangesBranchReview();
    const isCoordinatorPane = pane === conversationPanes.coordinator;
    const view = resolveEmptyPaneView(
      state.bootStatus,
      state.projects.length,
      Boolean(state.activeProject),
      Boolean(t)
    );
    if (view !== "chat") {
      renderBootState(pane, isCoordinatorPane ? view : "chat");
      pane.el("empty-state").classList.toggle("hidden", !isCoordinatorPane || view !== "empty");
      pane.el("messages-container").classList.add("hidden");
      pane.el("composer-wrap").classList.add("hidden");
      closeRuntimePicker(pane);
      closeWorkerGitMenu(pane);
      renderWorkerGitBar(pane);
      pane.el("btn-scroll-bottom").classList.add("hidden", "instant-hide");
      pane.el("btn-reset-session").classList.add("hidden");
      pane.el("btn-rename-thread").classList.add("hidden");
      pane.el("btn-edit-handle").classList.add("hidden");
      pane.el("btn-resolve-thread").classList.add("hidden");
      pane.el("btn-menu-open-file").classList.add("hidden");
      pane.el("btn-open-diff").classList.add("hidden");
      pane.el("btn-browse-worktree").classList.add("hidden");
      pane.el("btn-cleanup-worktree").classList.add("hidden");
      pane.el("btn-worker-refresh-branch")?.classList.add("hidden");
      pane.el("btn-worker-show-git-bar")?.classList.add("hidden");
      pane.el("btn-export-md").classList.add("hidden");
      pane.el("btn-header-more").classList.add("hidden");
      pane.el("header-actions-menu").classList.remove("open");
      pane.el("btn-header-more").setAttribute("aria-expanded", "false");
      pane.el("composer-box").classList.remove("is-running", "has-draft");
      pane.el("active-role-badge").textContent = tr("header.roleCoordinatorCompact");
      pane.el("active-role-badge").className = "role-badge";
      const titleKey = view === "loading"
        ? "boot.loadingShort"
        : view === "error"
          ? "boot.loadFailedShort"
          : "header.selectOrCreate";
      const titleEl = pane.el("active-thread-title");
      titleEl.dataset.i18n = titleKey;
      titleEl.textContent = tr(titleKey);
      titleEl.title = "";
      const emptyMeta = pane.el("active-thread-meta");
      delete emptyMeta.dataset.metaKey;
      emptyMeta.textContent = "";
      renderComposerQueue(pane);
      renderComposerSlashMenu(pane);
      return;
    }
    renderBootState(pane, "chat");
    pane.el("empty-state").classList.add("hidden");
    pane.el("messages-container").classList.remove("hidden");
    pane.el("composer-wrap").classList.toggle("hidden", Boolean(t.worktree_cleaned));
    pane.el("btn-reset-session").classList.toggle("hidden", Boolean(t.worktree_cleaned));
    pane.el("btn-rename-thread").classList.toggle("hidden", Boolean(t.is_default));
    pane.el("btn-edit-handle").classList.toggle("hidden", t.role !== "coordinator");
    pane.el("btn-menu-open-file").classList.toggle("hidden", !state.activeProjectId);
    pane.el("btn-open-diff").classList.toggle("hidden", !state.activeProjectId);
    pane.el("btn-header-more").classList.remove("hidden");
    const resBtn = pane.el("btn-resolve-thread");
    if (!t.is_default && !t.pending_request && !(t.worktree_cleaned && t.status === "resolved")) {
      resBtn.classList.remove("hidden");
      resBtn.textContent = t.status === "resolved" ? tr("header.reopen") : tr("header.resolve");
    } else {
      resBtn.classList.add("hidden");
    }
    pane.el("btn-browse-worktree").classList.toggle("hidden", !(
      t.role === "worker" && t.workspace_mode === "worktree" && !t.worktree_cleaned
    ));
    pane.el("btn-cleanup-worktree").classList.toggle("hidden", !(
      t.status === "resolved" && t.branch_name && t.workspace_mode === "worktree" &&
      !t.worktree_cleaned && !t.pending_request
    ));
    const expBtn = pane.el("btn-export-md");
    expBtn.href = API(`/api/threads/${t.id}/export`);
    expBtn.classList.remove("hidden");

    const badge = pane.el("active-role-badge");
    badge.textContent =
      t.role === "coordinator" ? tr("header.roleCoordinatorCompact") : tr("header.roleWorker");
    badge.className = `role-badge ${t.role === "worker" ? "worker" : ""}`;

    const activeTitleEl = pane.el("active-thread-title");
    delete activeTitleEl.dataset.i18n;
    const threadTitle = displayThreadTitle(t);
    activeTitleEl.textContent = t.channel_dead_items
      ? threadTitle + " · " + tr("msg.channelDead", { n: t.channel_dead_items })
      : threadTitle;
    activeTitleEl.title = t.role === "coordinator"
      ? [threadTitle, t.workdir].filter(Boolean).join(" · ")
      : [threadTitle, t.repo, t.branch_name, t.workdir].filter(Boolean).join(" · ");
    const meta = pane.el("active-thread-meta");
    const details = [
      [t.repo, "worker-repo-name"],
      [t.branch_name && !isBranchWorker(t) && tr("header.branchPrefix", { branch: t.branch_name }), "worker-repo-branch"],
      [t.workdir, "thread-workdir"],
    ];
    const metaKey = JSON.stringify([Boolean(t.repo), details]);
    if (meta.dataset.metaKey !== metaKey) {
      meta.dataset.metaKey = metaKey;
      meta.replaceChildren();
      meta.classList.toggle("worker-repo-meta", Boolean(t.repo));
      for (const [value, className] of details) {
        if (!value) continue;
        const part = document.createElement("span");
        part.className = className;
        part.textContent = value;
        part.title = value;
        meta.appendChild(part);
      }
    }

    const isRunning = isThreadRunning(t);
    const composerInput = pane.el("composer-input");
    const placeholderKey = pendingUserRequest(t) ? "attention.reply" : isRunning
      ? "composer.placeholderRunning"
      : t.role === "coordinator"
        ? "composer.placeholderCoord"
        : "composer.placeholderWorker";
    if (composerInput.dataset) composerInput.dataset.i18nPlaceholder = placeholderKey;
    composerInput.placeholder = tr(placeholderKey);
    if (!composerInput.value) resizeComposerInput(pane);

    renderRuntimePicker(pane, t);
    renderContextRing(pane, t);
    renderWorkerGitBar(pane);

    const hasPendingRequest = Boolean(t.pending_request);
    const steerPrimary = isRunning && isCoordinatorSteerDefault(t) && !hasPendingRequest;
    const queuePrimary = isRunning && !steerPrimary;
    pane.el("composer-box").classList.toggle("is-running", isRunning);
    pane.el("btn-stop").classList.toggle("hidden", !isRunning);
    pane.el("btn-steer").classList.toggle("hidden", !isRunning || hasPendingRequest || steerPrimary);
    syncComposerSendButtonMeta(pane, t);
    renderComposerQueue(pane);
    renderComposerSlashMenu(pane);
  }

  function syncComposerSendButtonMeta(pane, thread = getActiveThread(pane), uploading = Boolean(state.uploadsInFlight[thread?.id])) {
    const send = pane?.el?.("btn-send");
    if (!send) return;
    const isRunning = Boolean(thread && isThreadRunning(thread));
    const hasPendingRequest = Boolean(thread?.pending_request);
    const steerPrimary = isRunning && isCoordinatorSteerDefault(thread) && !hasPendingRequest;
    const queuePrimary = isRunning && !steerPrimary;
    if (uploading) {
      const waitLabel = tr("composer.waitUploads");
      send.title = waitLabel;
      send.setAttribute?.("aria-label", waitLabel);
      if (send.dataset) send.dataset.uploading = "1";
    } else {
      send.title = steerPrimary
        ? tr("composer.steerSendTitle")
        : queuePrimary
          ? tr("composer.queueTitle")
          : tr("composer.sendTitle");
      send.setAttribute?.("aria-label", steerPrimary
        ? tr("composer.steerSendTitle")
        : queuePrimary
          ? tr("composer.queueTitle")
          : tr("composer.sendAria"));
      if (send.dataset) delete send.dataset.uploading;
    }
    send.classList?.toggle("is-queue-mode", queuePrimary);
    send.classList?.toggle("is-steer-mode", steerPrimary);
  }

  function firstLinePreview(text, maxLen = 130) {
    const lines = String(text || "")
      .replace(/\r\n/g, "\n")
      .split("\n")
      .map((l) => l.replace(/^[#>*\-\s`]+/, "").replace(/\*\*/g, "").trim())
      .filter((l) => l && !l.startsWith("[Worker Update") && !l.startsWith("Branch:") && !l.startsWith("Status:"));
    const pick = lines[0] || "";
    return pick.length > maxLen ? pick.slice(0, maxLen - 1) + "…" : pick;
  }

  const DISPATCH_TOOL_RE = /(?:^|[:./_-])(?:spawn_worker_thread|message_worker_thread)$/;

  function extractThreadIdFromToolOutput(output, depth = 0) {
    if (output == null || depth > 3) return "";
    if (typeof output === "object") {
      if (typeof output.thread_id === "string" && THREAD_ID.test(output.thread_id)) {
        return output.thread_id;
      }
      if (Array.isArray(output.content)) {
        for (const entry of output.content) {
          const found = extractThreadIdFromToolOutput(entry?.text ?? entry, depth + 1);
          if (found) return found;
        }
      }
      if (typeof output.text === "string") {
        const found = extractThreadIdFromToolOutput(output.text, depth + 1);
        if (found) return found;
      }
      return "";
    }
    const raw = String(output).trim();
    if (!raw) return "";
    const firstChar = raw.charCodeAt(0);
    if (firstChar === 123 || firstChar === 91) {
      try {
        const parsed = JSON.parse(raw);
        const found = extractThreadIdFromToolOutput(parsed, depth + 1);
        if (found) return found;
      } catch {
        // Fall through to regex extraction for truncated/partial JSON strings.
      }
    }
    const m = raw.match(/\\?"thread_id\\?"\s*:\s*\\?"(thr_[a-zA-Z0-9_-]+)\\?"/);
    return m && THREAD_ID.test(m[1]) ? m[1] : "";
  }

  const WORK_TOOL_ICONS = {
    command: TOOL_TERMINAL_SVG,
    web: TOOL_WEB_SVG,
    read: TOOL_FILE_SVG,
    edit: TOOL_EDIT_SVG,
    search: TOOL_SEARCH_SVG,
    worker: TOOL_WORKER_SVG,
    tool: TOOL_GENERIC_SVG,
  };

  const WORK_STATUS_KEYS = {
    command: "work.statusCommand",
    web: "work.statusWeb",
    read: "work.statusRead",
    edit: "work.statusEdit",
    search: "work.statusSearch",
    worker: "work.statusWorker",
    tool: "work.statusTool",
  };

  const WORK_ACTION_KEYS = {
    command: {
      doneOne: "work.action.commandOne",
      doneMany: "work.action.commandMany",
      runOne: "work.action.commandRunningOne",
      runMany: "work.action.commandRunningMany",
    },
    web: {
      doneOne: "work.action.web",
      doneMany: "work.action.web",
      runOne: "work.action.webRunning",
      runMany: "work.action.webRunning",
    },
    read: {
      doneOne: "work.action.readOne",
      doneMany: "work.action.readMany",
      runOne: "work.action.readRunningOne",
      runMany: "work.action.readRunningMany",
    },
    edit: {
      doneOne: "work.action.editOne",
      doneMany: "work.action.editMany",
      runOne: "work.action.editRunningOne",
      runMany: "work.action.editRunningMany",
    },
    search: {
      doneOne: "work.action.search",
      doneMany: "work.action.search",
      runOne: "work.action.searchRunning",
      runMany: "work.action.searchRunning",
    },
    worker: {
      doneOne: "work.action.worker",
      doneMany: "work.action.worker",
      runOne: "work.action.workerRunning",
      runMany: "work.action.workerRunning",
    },
    tool: {
      doneOne: "work.action.toolOne",
      doneMany: "work.action.toolMany",
      runOne: "work.action.toolRunningOne",
      runMany: "work.action.toolRunningMany",
    },
  };

  function classifyWorkToolCategory(rawName, params) {
    const toolName = String(params?.ToolName || params?.tool_name || rawName || "").trim().toLowerCase();
    if (!toolName) return "tool";
    if (toolName.includes("command") || toolName === "bash" || toolName === "shell" || toolName === "exec" || toolName === "terminal") {
      return "command";
    }
    if (toolName.includes("web") || toolName.includes("url") || toolName.includes("fetch") || toolName.includes("browser")) {
      return "web";
    }
    if (DISPATCH_TOOL_RE.test(toolName) || toolName.includes("worker") || toolName.includes("report_to_coordinator") ||
        toolName.includes("sibling") || toolName === "update_plan") {
      return "worker";
    }
    if (toolName.includes("grep") || toolName.includes("ripgrep") || toolName.includes("search")) {
      return "search";
    }
    if (toolName.includes("write") || toolName.includes("edit") || toolName.includes("replace") ||
        toolName.includes("file_change") || toolName.includes("patch")) {
      return "edit";
    }
    if (toolName.includes("read") || toolName.includes("view") || toolName.includes("find") ||
        toolName.includes("glob") || toolName.includes("list") || toolName === "ls") {
      return "read";
    }
    return "tool";
  }

  function formatWorkDuration(ms) {
    const raw = Number(ms);
    if (!Number.isFinite(raw) || raw < 0) return tr("work.durSeconds", { s: 0 });
    if (raw > 0 && raw < 1000) return tr("work.durSubSecond");
    const totalSec = Math.floor(raw / 1000);
    if (totalSec < 60) return tr("work.durSeconds", { s: totalSec });
    const totalMin = Math.floor(totalSec / 60);
    const remSec = totalSec % 60;
    if (totalMin < 60) {
      if (remSec === 0) return tr("work.durMinutes", { m: totalMin });
      return tr("work.durMinutesSeconds", { m: totalMin, s: remSec });
    }
    const hours = Math.floor(totalMin / 60);
    const remMin = totalMin % 60;
    return tr("work.durHoursMinutes", { h: hours, m: remMin });
  }

  function formatElapsedSince(createdAtIso, nowMs = Date.now()) {
    const started = Date.parse(createdAtIso || "");
    if (!Number.isFinite(started)) return tr("work.durSeconds", { s: 0 });
    const elapsedSec = Math.max(0, Math.floor((nowMs - started) / 1000));
    return formatWorkDuration(elapsedSec * 1000);
  }

  function summarizeToolCalls(toolCalls) {
    let runningTool = null;
    let totalDur = 0;
    const dispatchedIds = [];
    const seenIds = new Set();

    for (const tc of toolCalls || []) {
      if (tc.status === "running") runningTool = tc;
      if (tc.duration_seconds) totalDur += Number(tc.duration_seconds) || 0;
      const rawName = String(tc.name || "");
      const toolName = String(tc.parameters?.ToolName || tc.parameters?.tool_name || rawName).trim().toLowerCase();

      if (DISPATCH_TOOL_RE.test(toolName)) {
        if (tc.status !== "error" && !tc.error) {
          const tid =
            extractThreadIdFromToolOutput(tc.output) ||
            tc.parameters?.thread_id ||
            tc.parameters?.Arguments?.thread_id ||
            "";
          if (tid && THREAD_ID.test(tid) && !seenIds.has(tid)) {
            seenIds.add(tid);
            const title =
              tc.parameters?.title ||
              tc.parameters?.Arguments?.title ||
              state.threads.find((x) => x.id === tid)?.title ||
              tid;
            dispatchedIds.push({ id: tid, title });
          }
        }
      }
    }

    return {
      runningTool,
      totalDur,
      dispatchedIds,
    };
  }

  function renderSingleToolCardHtml(tc) {
    const paramStr =
      typeof tc.parameters === "string"
        ? tc.parameters
        : JSON.stringify(tc.parameters || {}, null, 2);
    const preview =
      tc.parameters?.CommandLine ||
      tc.parameters?.command ||
      tc.parameters?.title ||
      tc.parameters?.Arguments?.title ||
      tc.parameters?.Path ||
      tc.parameters?.path ||
      tc.parameters?.query ||
      tc.parameters?.ToolName ||
      "";
    const dur = tc.duration_seconds ? ` · ${Number(tc.duration_seconds).toFixed(1)}s` : "";
    const outStr = String(tc.output || "");
    const displayName = tc.parameters?.ToolName || tc.name;
    const toolStatus = tc.status || "done";
    const toolLabel = toolStatus === "interrupted" ? tr("msg.toolInterrupted") : toolStatus;

    return `
      <details class="tool-card">
        <summary>
          <span class="tool-name">${escHtml(displayName)}</span>
          <span class="tool-preview">${escHtml(String(preview).slice(0, 90))}</span>
          <span class="tool-state ${escHtml(toolStatus)}">${escHtml(toolLabel + dur)}</span>
        </summary>
        <div class="tool-body"><strong>${escHtml(tr("msg.toolInput"))}</strong>\n${escHtml(paramStr)}${
      outStr ? `\n\n<strong>${escHtml(tr("msg.toolOutput"))}</strong>\n${escHtml(outStr)}` : ""
    }${tc.output_truncated ? `\n… ${escHtml(tr("msg.cachedOutputTruncated"))}` : ""
    }${tc.error ? `\n\n<strong>${escHtml(tr("msg.toolError"))}</strong>\n${escHtml(JSON.stringify(tc.error))}` : ""}</div>
      </details>
    `;
  }

  function toolCallsCount(message) {
    return message.tool_calls_count ?? message.tool_calls?.length ?? 0;
  }

  function hasWorkTrace(message) {
    return Boolean(
      (Array.isArray(message?.work_trace) && message.work_trace.length > 0) ||
      toolCallsCount(message) > 0 ||
      (typeof message?.thinking === "string" && message.thinking.trim())
    );
  }

  function formatLiveWorkStatus(message) {
    const info = summarizeToolCalls(message?.tool_calls);
    if (info.runningTool) {
      const cat = classifyWorkToolCategory(info.runningTool.name, info.runningTool.parameters || info.runningTool.input);
      return tr(WORK_STATUS_KEYS[cat] || "work.statusTool");
    }
    const trace = Array.isArray(message?.work_trace) ? message.work_trace : [];
    const last = trace[trace.length - 1];
    if (last?.kind === "thinking") return tr("work.statusThinking");
    if (!trace.length && !toolCallsCount(message) && !String(message?.content || "").trim()) {
      return tr("work.statusThinking");
    }
    return tr("work.statusWorking");
  }

  function formatSettledWorkLabel(message) {
    const ms = Number(message?.worked_ms) || 0;
    const hasDur = ms > 0;
    const duration = hasDur ? formatWorkDuration(ms) : "";
    if (message?.status === "error") {
      return hasDur ? tr("work.failedAfter", { duration }) : tr("work.failed");
    }
    return hasDur ? tr("work.workedFor", { duration }) : tr("work.trace");
  }

  function summarizeToolGroup(items) {
    const order = [];
    const counts = {};
    const runningCounts = {};
    let firstRunningCat = null;
    let hasError = false;

    for (const entry of items || []) {
      const call = entry.call || null;
      const name = call?.name || entry.tool_name || "tool";
      const params = call?.parameters || call?.input;
      const cat = classifyWorkToolCategory(name, params);
      if (!(cat in counts)) {
        order.push(cat);
        counts[cat] = 0;
        runningCounts[cat] = 0;
      }
      counts[cat]++;
      if (call?.status === "running") {
        runningCounts[cat]++;
        if (!firstRunningCat) firstRunningCat = cat;
      }
      if (call?.status === "error" || call?.error) hasError = true;
    }

    const clauses = order.map((cat) => {
      const spec = WORK_ACTION_KEYS[cat] || WORK_ACTION_KEYS.tool;
      const isRun = runningCounts[cat] > 0;
      const cnt = counts[cat];
      const key = isRun ? (cnt > 1 ? spec.runMany : spec.runOne) : (cnt > 1 ? spec.doneMany : spec.doneOne);
      return tr(key);
    });
    let label = clauses.join(tr("work.listSep"));
    if (label && /^[a-z]/.test(label)) {
      label = label[0].toUpperCase() + label.slice(1);
    }
    return {
      iconSvg: WORK_TOOL_ICONS[firstRunningCat || order[0] || "tool"] || TOOL_GENERIC_SVG,
      label,
      running: Boolean(firstRunningCat),
      hasError,
      count: (items || []).length,
    };
  }

  function buildWorkTraceTimeline(message) {
    const toolCalls = Array.isArray(message?.tool_calls) ? message.tool_calls : [];
    const toolById = new Map();
    for (const tc of toolCalls) {
      if (tc?.id) toolById.set(tc.id, tc);
    }
    const trace = Array.isArray(message?.work_trace) ? message.work_trace : [];
    const timeline = [];
    if (trace.length > 0) {
      const usedToolIds = new Set();
      let groupIndex = 0;
      let currentTools = null;
      const flushTools = () => {
        if (!currentTools || !currentTools.length) return;
        const key = currentTools[0]?.tool_id || `tg_${groupIndex}`;
        timeline.push({ kind: "tool_group", key, items: currentTools });
        groupIndex++;
        currentTools = null;
      };
      for (const item of trace) {
        if (!item || typeof item !== "object") continue;
        if (item.kind === "tool") {
          const toolId = String(item.tool_id || "");
          if (toolId) usedToolIds.add(toolId);
          (currentTools ||= []).push({
            tool_id: toolId,
            tool_name: item.tool_name || "",
            call: toolId ? (toolById.get(toolId) || null) : null,
          });
        } else if (item.kind === "commentary" || item.kind === "thinking") {
          const text = String(item.text || "").trim();
          if (!text) continue;
          flushTools();
          timeline.push({ kind: item.kind, id: item.id || "", text });
        }
      }
      for (const tc of toolCalls) {
        if (tc?.id && usedToolIds.has(tc.id)) continue;
        (currentTools ||= []).push({
          tool_id: tc?.id || "",
          tool_name: tc?.name || "",
          call: tc,
        });
      }
      flushTools();
      return timeline;
    }

    if (typeof message?.thinking === "string" && message.thinking.trim()) {
      timeline.push({ kind: "thinking", id: "legacy_thinking", text: message.thinking.trim() });
    }
    const count = toolCallsCount(message);
    if (count > 0) {
      timeline.push({
        kind: "legacy_tools",
        count,
        calls: toolCalls,
        omitted: Boolean(message.tool_calls_omitted),
      });
    }
    return timeline;
  }

  function workTraceSummaryHtml(message) {
    if (message?.status === "streaming") {
      const liveLabel = formatLiveWorkStatus(message);
      const elapsed = formatElapsedSince(message.created_at);
      return `
        <span class="work-trace-label work-trace-shimmer">${escHtml(liveLabel)}</span>
        <span class="work-trace-sep" aria-hidden="true">·</span>
        <span class="work-trace-elapsed" data-started-at="${escHtml(message.created_at || "")}">${escHtml(elapsed)}</span>
        <span class="work-trace-caret fold-caret" aria-hidden="true">${CHEVRON_SVG}</span>
      `;
    }
    return `
      <span class="work-trace-label">${escHtml(formatSettledWorkLabel(message))}</span>
      <span class="work-trace-caret fold-caret" aria-hidden="true">${CHEVRON_SVG}</span>
    `;
  }

  function buildLiveStatusElement(message) {
    const row = document.createElement("div");
    row.className = "work-live-status";
    row.setAttribute("role", "status");
    row.setAttribute("aria-live", "polite");
    const sync = (nextMsg) => {
      const label = formatLiveWorkStatus(nextMsg);
      const elapsed = formatElapsedSince(nextMsg.created_at);
      const labelEl = row.querySelector(".work-trace-label");
      const elapsedEl = row.querySelector(".work-trace-elapsed");
      if (labelEl && elapsedEl) {
        if (labelEl.textContent !== label) labelEl.textContent = label;
        if (elapsedEl.textContent !== elapsed) elapsedEl.textContent = elapsed;
      } else {
        row.innerHTML = `
          <span class="work-trace-label work-trace-shimmer">${escHtml(label)}</span>
          <span class="work-trace-sep" aria-hidden="true">·</span>
          <span class="work-trace-elapsed" data-started-at="${escHtml(nextMsg.created_at || "")}">${escHtml(elapsed)}</span>
        `;
      }
    };
    row._syncLiveStatus = sync;
    sync(message);
    return row;
  }

  function syncLiveWorkTimers() {
    if (typeof document === "undefined") return;
    const nodes = document.querySelectorAll(".work-trace-elapsed[data-started-at]");
    if (!nodes.length) {
      if (liveWorkTimerId !== null) {
        clearInterval(liveWorkTimerId);
        liveWorkTimerId = null;
      }
      return;
    }
    if (liveWorkTimerId === null) {
      liveWorkTimerId = setInterval(() => {
        const active = document.querySelectorAll(".work-trace-elapsed[data-started-at]");
        if (!active.length) {
          clearInterval(liveWorkTimerId);
          liveWorkTimerId = null;
          return;
        }
        const nowMs = Date.now();
        for (const el of active) {
          const next = formatElapsedSince(el.dataset.startedAt, nowMs);
          if (el.textContent !== next) el.textContent = next;
        }
      }, 1000);
    }
  }

  function buildDispatchedStrip(dispatchedIds, threadLookup) {
    if (!dispatchedIds.length) return null;
    const strip = document.createElement("div");
    strip.className = "dispatched-strip";
    strip.innerHTML = `<span>${escHtml(tr("msg.workersLabel"))}</span>`;
    for (const item of dispatchedIds) {
      const liveThread = threadLookup.get(item.id);
      const label = liveThread ? liveThread.title : item.title;
      const ref = threadRefInfo(item.id, threadLookup);
      const chip = document.createElement("button");
      chip.type = "button";
      chip.className = "dispatch-chip";
      chip.classList.toggle("is-missing", ref.missing);
      chip.dataset.jumpThread = item.id;
      chip.title = ref.title;
      chip.innerHTML = `${threadStatusDot(ref.status, ref.role)}<span class="dispatch-chip-title">${escHtml(label)}</span><span>↗</span>`;
      strip.appendChild(chip);
    }
    return strip;
  }

  function fetchMessageToolCalls(threadId, messageId) {
    if (!toolCallsByThread.has(threadId)) toolCallsByThread.set(threadId, new Map());
    const entries = toolCallsByThread.get(threadId);
    if (!entries.has(messageId)) {
      const path = `/api/threads/${encodeURIComponent(threadId)}/messages/${encodeURIComponent(messageId)}/tool-calls`;
      const entry = {};
      entry.request = apiJson(path).then((data) => {
        // Keep loaded calls across transcript snapshots and cached preview replacement.
        entry.loaded = {
          tool_calls: data.tool_calls,
          tool_calls_count: data.tool_calls_count,
          tool_calls_omitted: false,
        };
        return entry.loaded;
      }, (error) => {
        entries.delete(messageId);
        throw error;
      });
      entries.set(messageId, entry);
    }
    return entries.get(messageId).request;
  }

  function desiredWorkTraceOpen(message, fallbackOpen = false) {
    const choice = workTraceUserChoice.get(message.id);
    if (message.status === "streaming") {
      return choice ? choice === "open" : true;
    }
    if (choice) return choice === "open";
    return Boolean(fallbackOpen);
  }

  function buildActivityElement(pane, message, threadLookup, open, opts = {}) {
    const threadId = message.thread_id || pane.activeThreadId;
    const hideDispatchStrip = Boolean(opts.hideDispatchStrip);
    if (message.tool_calls_omitted) {
      const cached = toolCallsByThread.get(threadId)?.get(message.id)?.loaded;
      if (cached) Object.assign(message, cached);
    }
    if (!hasWorkTrace(message)) return null;
    const info = summarizeToolCalls(message.tool_calls);
    const fold = document.createElement("details");
    const syncFoldClasses = (m) => {
      fold.className = "activity-fold work-trace";
      if (m.status === "streaming") fold.classList.add("is-live");
      else if (m.status === "error") fold.classList.add("is-failed");
    };
    syncFoldClasses(message);
    const summary = document.createElement("summary");
    summary.className = "work-trace-summary";
    summary.innerHTML = workTraceSummaryHtml(message);
    fold.appendChild(summary);

    let body = null;
    let loading = false;
    let retryRequired = false;
    let dispatchedKey = JSON.stringify(info.dispatchedIds);
    const isCurrent = () => fold.isConnected && pane.activeThreadId === threadId;

    function updateSummary(nextMsg) {
      syncFoldClasses(nextMsg);
      const nextHtml = workTraceSummaryHtml(nextMsg);
      if (nextMsg.status === "streaming") {
        const labelEl = summary.querySelector(":scope > .work-trace-label");
        const elapsedEl = summary.querySelector(":scope > .work-trace-elapsed");
        if (labelEl && elapsedEl) {
          const nextLabel = formatLiveWorkStatus(nextMsg);
          const nextElapsed = formatElapsedSince(nextMsg.created_at);
          if (labelEl.textContent !== nextLabel) labelEl.textContent = nextLabel;
          if (elapsedEl.textContent !== nextElapsed) elapsedEl.textContent = nextElapsed;
          return;
        }
      }
      summary.innerHTML = nextHtml;
    }

    function captureOpenCards(root) {
      const map = new Map();
      if (!root) return map;
      root.querySelectorAll(".activity-tools-inner").forEach((innerEl, innerIdx) => {
        const key = innerEl.closest(".work-tool-group")?.dataset.groupKey || `__legacy_${innerIdx}`;
        const openIdx = new Set();
        Array.from(innerEl.children).forEach((child, index) => {
          if (child.classList.contains("tool-card") && child.open) openIdx.add(index);
        });
        if (openIdx.size) map.set(key, openIdx);
      });
      return map;
    }

    function renderToolStatusMarkup(innerEl) {
      if (loading) {
        innerEl.innerHTML = `<div class="activity-tools-status" role="status">${escHtml(tr("msg.loadingToolCalls"))}</div>`;
        return true;
      }
      if (retryRequired) {
        innerEl.innerHTML = `<div class="activity-tools-status" role="status">
          <span>${escHtml(tr("msg.toolCallsLoadFailed"))}</span>
          <button type="button" class="inline-open-btn activity-tools-retry">${escHtml(tr("msg.retryToolCalls"))}</button>
        </div>`;
        innerEl.querySelector("button")?.addEventListener("click", () => void loadTools());
        return true;
      }
      return false;
    }

    function renderBody(lookup) {
      if (!body) {
        body = document.createElement("div");
        body.className = "work-trace-body";
        fold.appendChild(body);
      }
      const openCards = captureOpenCards(body);
      const prevScrolls = new Map();
      body.querySelectorAll(".activity-tools-inner").forEach((innerEl, idx) => {
        if (innerEl.scrollTop) {
          const key = innerEl.closest(".work-tool-group")?.dataset.groupKey || `__legacy_${idx}`;
          prevScrolls.set(key, innerEl.scrollTop);
        }
      });
      const prevThinkScrolls = new Map();
      body.querySelectorAll(".work-trace-thinking[data-trace-id]").forEach((thinkEl) => {
        if (thinkEl.scrollTop) prevThinkScrolls.set(thinkEl.dataset.traceId, thinkEl.scrollTop);
      });

      const timeline = buildWorkTraceTimeline(message);
      const mediaContext = { projectId: state.activeProjectId, threadId };
      const cacheable = message.status !== "streaming";
      const msgOpenGroups = openWorkToolGroups.get(message.id);
      const frag = document.createDocumentFragment();

      for (const entry of timeline) {
        if (entry.kind === "commentary") {
          const el = document.createElement("div");
          el.className = "work-trace-commentary md-body";
          el.innerHTML = renderMessageMarkdown(entry.text, lookup || getThreadLookup(), mediaContext, {
            cacheable,
            partitionBlocks: false,
          });
          frag.appendChild(el);
        } else if (entry.kind === "thinking") {
          const el = document.createElement("div");
          el.className = "work-trace-thinking activity-thinking";
          if (entry.id) el.dataset.traceId = entry.id;
          el.textContent = entry.text;
          frag.appendChild(el);
        } else if (entry.kind === "tool_group") {
          const meta = summarizeToolGroup(entry.items);
          const groupEl = document.createElement("details");
          groupEl.className = `work-tool-group${meta.running ? " is-running" : ""}`;
          groupEl.dataset.groupKey = entry.key;
          const groupSummary = document.createElement("summary");
          groupSummary.className = "work-tool-group-summary";
          groupSummary.innerHTML = `
            <span class="work-tool-ico" aria-hidden="true">${meta.iconSvg}</span>
            <span class="work-tool-label">${escHtml(meta.label)}</span>
          `;
          groupEl.appendChild(groupSummary);
          const innerEl = document.createElement("div");
          innerEl.className = "activity-tools-inner";
          const populateGroupCards = () => {
            if (message.tool_calls_omitted) {
              if (!renderToolStatusMarkup(innerEl)) {
                innerEl.innerHTML = `<div class="activity-tools-status" role="status">${escHtml(tr("msg.loadingToolCalls"))}</div>`;
              }
              return;
            }
            const calls = entry.items.map((it) => it.call || {
              id: it.tool_id,
              name: it.tool_name || "tool",
              parameters: {},
              output: "",
              status: "done",
            });
            innerEl.innerHTML = calls.map(renderSingleToolCardHtml).join("");
            const savedOpen = openCards.get(entry.key);
            if (savedOpen?.size) {
              Array.from(innerEl.children).forEach((child, index) => {
                if (savedOpen.has(index) && child.classList.contains("tool-card")) child.open = true;
              });
            }
            const savedScroll = prevScrolls.get(entry.key);
            if (savedScroll) innerEl.scrollTop = savedScroll;
          };
          groupEl.appendChild(innerEl);
          const isGroupOpen = Boolean(msgOpenGroups?.has(entry.key));
          groupEl.open = isGroupOpen;
          let syncedGroupOpen = isGroupOpen;
          if (isGroupOpen) populateGroupCards();
          groupEl.addEventListener("toggle", () => {
            if (groupEl.open === syncedGroupOpen) return;
            syncedGroupOpen = groupEl.open;
            let set = openWorkToolGroups.get(message.id);
            if (!set) {
              set = new Set();
              openWorkToolGroups.set(message.id, set);
            }
            if (groupEl.open) {
              set.add(entry.key);
              if (message.status === "streaming") workTraceUserChoice.set(message.id, "open");
              populateGroupCards();
              if (message.tool_calls_omitted && !retryRequired) void loadTools();
            } else {
              set.delete(entry.key);
              if (!set.size) openWorkToolGroups.delete(message.id);
            }
          });
          frag.appendChild(groupEl);
        } else if (entry.kind === "legacy_tools") {
          const innerEl = document.createElement("div");
          innerEl.className = "activity-tools-inner";
          if (message.tool_calls_omitted) {
            if (!renderToolStatusMarkup(innerEl)) {
              innerEl.innerHTML = `<div class="activity-tools-status" role="status">${escHtml(tr("msg.loadingToolCalls"))}</div>`;
            }
          } else {
            innerEl.innerHTML = (message.tool_calls || []).map(renderSingleToolCardHtml).join("");
            const savedOpen = openCards.get("__legacy_0");
            if (savedOpen?.size) {
              Array.from(innerEl.children).forEach((child, index) => {
                if (savedOpen.has(index) && child.classList.contains("tool-card")) child.open = true;
              });
            }
            const savedScroll = prevScrolls.get("__legacy_0");
            if (savedScroll) innerEl.scrollTop = savedScroll;
          }
          frag.appendChild(innerEl);
        }
      }
      body.replaceChildren(frag);
      if (prevThinkScrolls.size) {
        body.querySelectorAll(".work-trace-thinking[data-trace-id]").forEach((thinkEl) => {
          const saved = prevThinkScrolls.get(thinkEl.dataset.traceId);
          if (saved) thinkEl.scrollTop = saved;
        });
      }
      bindMessageActions(body, mediaContext);
    }

    async function loadTools() {
      if (!isCurrent() || !fold.open || loading) return;
      if (!message.tool_calls_omitted) {
        renderBody(getThreadLookup());
        return;
      }

      loading = true;
      retryRequired = false;
      renderBody(getThreadLookup());
      try {
        Object.assign(message, await fetchMessageToolCalls(threadId, message.id));
        if (!isCurrent()) return;
        const updated = summarizeToolCalls(message.tool_calls);
        updateSummary(message);
        if (hideDispatchStrip) {
          const wrap = fold.closest(".msg-wrap");
          if (wrap) syncMessageDispatchRows(wrap, message, getThreadLookup(), threadId);
        } else {
          const strip = buildDispatchedStrip(updated.dispatchedIds, getThreadLookup());
          if (strip) {
            const oldStrip = fold.nextElementSibling?.classList.contains("dispatched-strip") ? fold.nextElementSibling : null;
            if (oldStrip) oldStrip.remove();
            fold.after(strip);
            bindMessageActions(strip, { projectId: state.activeProjectId, threadId });
          }
        }
        if (fold.open) renderBody(getThreadLookup());
        else if (body) body.replaceChildren();
      } catch {
        if (!isCurrent()) return;
        retryRequired = true;
        loading = false;
        if (fold.open) renderBody(getThreadLookup());
        return;
      } finally {
        loading = false;
      }
    }

    fold._syncSummary = (nextMessage) => {
      message = nextMessage;
      updateSummary(message);
    };

    fold._syncActivity = (nextMessage, nextLookup) => {
      message = nextMessage;
      const nextInfo = summarizeToolCalls(message.tool_calls);
      updateSummary(message);
      if (fold.open) renderBody(nextLookup);
      const nextKey = JSON.stringify(nextInfo.dispatchedIds);
      if (nextKey !== dispatchedKey) {
        dispatchedKey = nextKey;
        const oldStrip = fold.nextElementSibling?.classList.contains("dispatched-strip") ? fold.nextElementSibling : null;
        if (oldStrip) oldStrip.remove();
        if (!hideDispatchStrip) {
          const nextStrip = buildDispatchedStrip(nextInfo.dispatchedIds, nextLookup);
          if (nextStrip) {
            fold.after(nextStrip);
            bindMessageActions(nextStrip, { projectId: state.activeProjectId, threadId });
          }
        }
      }
    };

    const initialOpen = desiredWorkTraceOpen(message, open);
    let syncedOpen = initialOpen;
    if (initialOpen) {
      fold.open = true;
      renderBody(threadLookup);
      if (message.tool_calls_omitted && !retryRequired) {
        queueMicrotask(() => {
          if (isCurrent() && fold.open) void loadTools();
        });
      }
    }

    fold.addEventListener("toggle", () => {
      if (fold.open === syncedOpen) return;
      syncedOpen = fold.open;
      workTraceUserChoice.set(message.id, fold.open ? "open" : "closed");
      if (!fold.open || !isCurrent()) return;
      renderBody(threadLookup);
      if (message.tool_calls_omitted && !retryRequired) void loadTools();
    });

    if (hideDispatchStrip) return fold;
    const strip = buildDispatchedStrip(info.dispatchedIds, threadLookup);
    if (!strip) return fold;
    const frag = document.createDocumentFragment();
    frag.append(fold, strip);
    return frag;
  }

  const handoffReportHeader = /^\[Handoff req_[a-z0-9]+\]\n/;

  function parseWorkerReport(content) {
    const raw = String(content || "").replace(/\r\n/g, "\n").replace(handoffReportHeader, "");
    const linked = raw.match(new RegExp(`^\\[Worker Update\\] \\[(${MARKDOWN_LABEL_CHAR}+)\\]\\(thread://(${THREAD_ID_PATTERN})\\)`));
    const legacy = raw.match(new RegExp(`^\\[Worker Update\\s*[—-]\\s*([\\s\\S]+?) \\(\\x60(${THREAD_ID_PATTERN})\\x60\\)\\]`));
    const title = linked ? unescapeLinkLabel(linked[1]) : legacy?.[1];
    const header = linked || legacy;
    const body = header ? raw.slice(header[0].length) : raw;
    const meta = body.match(/^\s*- Status:\s*\*\*([\w-]+)\*\*[^\n]*\n?(?:- Branch:[^\n]*\n)?/);
    const report = body.slice(meta?.[0].length || 0).match(/^\s*- (Report|Summary):[^\S\n]*\n([\s\S]*)/);
    const summary = report?.[1] === "Summary" ? report[2].split("\n\nDetails:")[0] : report?.[2];
    const summaryText = firstLinePreview(summary ?? body, 130);
    return {
      threadId: header?.[2] || null,
      status: meta?.[1] === "completed" ? "done" : meta?.[1].toLowerCase() || "done",
      workerTitle: title?.trim() || tr("msg.workerFallbackTitle"),
      summary: summaryText,
    };
  }

  function renderWorkerReportMarkdown(content, threadLookup, fallbackThreadId = state.activeThreadId, { cacheable = false } = {}) {
    // Each block in a batched update can come from a different worktree.
    return (content || "").split(/\n\n---\n\n(?=\[Worker Update\] \[|\[Handoff req_)/).map((report) => {
      const { threadId } = parseWorkerReport(report);
      const body = report.replace(handoffReportHeader, "");
      const mediaContext = { threadId: threadId || fallbackThreadId };
      const rendered = cacheable
        ? renderMessageMarkdown(body, threadLookup, mediaContext, { cacheable: true })
        : renderMarkdown(body, threadLookup, mediaContext);
      return `<div data-media-thread-id="${escHtml(threadId || "")}">${rendered}</div>`;
    }).join("<hr />");
  }

  function canMarkMessageUnread(pane, message) {
    const thread = getActiveThread(pane);
    return Boolean(
      message &&
      !message._optimistic &&
      message.status !== "streaming" &&
      (typeof thread?.last_read_message_id === "string" || Boolean(thread?.[BOOT_CACHED_THREAD])) &&
      thread.status !== "resolved"
    );
  }

  function appendMessageReadAction(pane, container, message) {
    if (!canMarkMessageUnread(pane, message)) return;
    const actions = document.createElement("span");
    actions.className = "msg-actions";
    const button = document.createElement("button");
    button.type = "button";
    button.className = "mark-unread-btn msg-read-action";
    button.textContent = tr("read.markUnread");
    button.addEventListener("click", () => markUnreadFromMessage(pane, message.id));
    actions.appendChild(button);
    container.appendChild(actions);
  }

  async function copyPlainText(text) {
    const value = String(text ?? "");
    try {
      if (navigator.clipboard?.writeText) {
        await navigator.clipboard.writeText(value);
        return true;
      }
    } catch {
      // Fallback below for non-HTTPS contexts or restricted clipboard permissions.
    }
    try {
      const ta = applyNoAutofillAttrs(document.createElement("textarea"));
      ta.value = value;
      ta.setAttribute("readonly", "");
      ta.style.cssText = "position:fixed;top:-9999px;left:-9999px;opacity:0;";
      document.body.appendChild(ta);
      ta.select();
      const ok = document.execCommand("copy");
      ta.remove();
      return Boolean(ok);
    } catch {
      return false;
    }
  }

  function buildReplyExcerpt(text, maxLen = 240) {
    const collapsed = String(text ?? "").replace(/\s+/g, " ").trim();
    if (!collapsed) return "";
    if (collapsed.length <= maxLen) return collapsed;
    return `${collapsed.slice(0, Math.max(1, maxLen - 1)).trimEnd()}…`;
  }

  function normalizeReplyTo(raw) {
    if (!raw || typeof raw !== "object") return null;
    const messageId = typeof raw.message_id === "string" ? raw.message_id.trim() : "";
    if (!messageId) return null;
    const rawIdx = raw.block_index;
    const blockIndex = typeof rawIdx === "number" && Number.isInteger(rawIdx) && rawIdx >= 0 ? rawIdx : null;
    const excerpt = buildReplyExcerpt(raw.excerpt ?? "");
    const authorLabel = typeof raw.author_label === "string" ? raw.author_label.trim() : "";
    const out = { message_id: messageId, excerpt };
    if (blockIndex !== null) out.block_index = blockIndex;
    if (authorLabel) out.author_label = authorLabel;
    return out;
  }

  function buildReplyToPayload(target) {
    const norm = normalizeReplyTo(target);
    if (!norm) return null;
    const payload = {
      message_id: norm.message_id,
      excerpt: norm.excerpt,
    };
    if (Number.isInteger(norm.block_index) && norm.block_index >= 0) {
      payload.block_index = norm.block_index;
    }
    return payload;
  }

  function mathElementTex(el) {
    if (!el) return "";
    const fromAttr = typeof el.getAttribute === "function" ? el.getAttribute("data-tex") : el.dataset?.tex;
    if (fromAttr && String(fromAttr).trim()) return String(fromAttr).trim();
    const ann = el.querySelector?.('annotation[encoding="application/x-tex"]');
    if (ann?.textContent && String(ann.textContent).trim()) return String(ann.textContent).trim();
    return "";
  }

  function mathElementFallbackText(el) {
    const html = el?.querySelector?.(".katex-html");
    if (html) return String(html.textContent || "").trim();
    return String(el?.textContent || "").trim();
  }

  function replaceMathNodesWithTex(root) {
    if (!root?.querySelectorAll) return;
    // 1. Display math blocks first so nested .katex-display / .katex are not double-processed.
    root.querySelectorAll(".md-math-block").forEach((el) => {
      if (!el.parentNode) return;
      const tex = mathElementTex(el);
      const isInlineDisplay = el.classList?.contains("md-math-block-inline");
      const text = tex ? `$$${tex}$$` : mathElementFallbackText(el);
      el.replaceWith(isInlineDisplay ? text : `\n${text}\n`);
    });
    // 2. Inline math spans.
    root.querySelectorAll(".md-math-inline").forEach((el) => {
      if (!el.parentNode) return;
      const tex = mathElementTex(el);
      const text = tex ? `$${tex}$` : mathElementFallbackText(el);
      el.replaceWith(text);
    });
    // 3. Any standalone KaTeX nodes outside .md-math-* wrappers.
    root.querySelectorAll(".katex-display").forEach((el) => {
      if (!el.parentNode) return;
      const tex = mathElementTex(el);
      const text = tex ? `$$${tex}$$` : mathElementFallbackText(el);
      el.replaceWith(`\n${text}\n`);
    });
    root.querySelectorAll(".katex").forEach((el) => {
      if (!el.parentNode) return;
      const tex = mathElementTex(el);
      const text = tex ? `$${tex}$` : mathElementFallbackText(el);
      el.replaceWith(text);
    });
  }

  function extractBlockCopyText(blockEl) {
    if (!blockEl) return "";
    const clone = blockEl.cloneNode(true);
    clone.querySelectorAll(".block-hover-bar, .copy-code-btn, .md-media-action").forEach((el) => el.remove());
    replaceMathNodesWithTex(clone);
    const code = clone.querySelector(":scope > pre > code");
    if (code) return String(code.textContent || "").replace(/\n$/, "");
    const listItems = clone.querySelectorAll("li");
    if (listItems.length) {
      return Array.from(listItems, (li) => String(li.textContent || "").replace(/\s+/g, " ").trim())
        .filter(Boolean)
        .join("\n");
    }
    const tableRows = clone.querySelectorAll("tr");
    if (tableRows.length) {
      return Array.from(tableRows, (trEl) =>
        Array.from(trEl.querySelectorAll("th, td"), (cell) => String(cell.textContent || "").replace(/\s+/g, " ").trim()).join("\t")
      ).filter(Boolean).join("\n");
    }
    clone.querySelectorAll("br").forEach((br) => br.replaceWith("\n"));
    return String(clone.textContent || "")
      .replace(/[ \t]+\n/g, "\n")
      .replace(/\n{3,}/g, "\n\n")
      .trim();
  }

  function extractBlockExcerpt(blockEl) {
    return buildReplyExcerpt(extractBlockCopyText(blockEl));
  }

  function replyAuthorLabel(pane, message) {
    if (!message) return "";
    if (message.role === "user") return message.author_label || state.user || tr("reply.you");
    if (message.author_label) return message.author_label;
    if (message.role === "assistant") {
      const thread = getActiveThread(pane);
      return thread?.role === "coordinator" ? tr("sidebar.coordinator") : tr("msg.workerFallbackTitle");
    }
    return message.role || "";
  }

  function clearActiveBlocks(exceptEl = null) {
    if (typeof document === "undefined") return;
    document.querySelectorAll(".md-block.block-active, .msg-wrap.block-active").forEach((el) => {
      if (el !== exceptEl) {
        el.classList.remove("block-active", "bar-below", "bar-inside");
        const bar = el.querySelector(":scope > .block-hover-bar");
        if (bar) {
          bar.style.removeProperty("--bar-inside-top");
          bar.style.removeProperty("--bar-shift-x");
        }
      }
    });
  }

  const blockMoreMenuState = {
    el: null,
    trigger: null,
    anchorHost: null,
    open: false,
    wired: false,
  };

  function closeBlockMoreMenu({ restoreFocus = false } = {}) {
    if (!blockMoreMenuState.open) return;
    const prevTrigger = blockMoreMenuState.trigger;
    blockMoreMenuState.open = false;
    blockMoreMenuState.trigger = null;
    if (blockMoreMenuState.anchorHost) {
      blockMoreMenuState.anchorHost.classList.remove("has-menu-open");
      blockMoreMenuState.anchorHost = null;
    }
    if (prevTrigger) prevTrigger.setAttribute("aria-expanded", "false");
    if (blockMoreMenuState.el) {
      blockMoreMenuState.el.classList.add("hidden");
      blockMoreMenuState.el.replaceChildren();
    }
    if (restoreFocus && prevTrigger?.isConnected) {
      prevTrigger.focus({ preventScroll: true });
    }
  }

  function ensureBlockMoreMenu() {
    if (blockMoreMenuState.el) return blockMoreMenuState.el;
    const menu = document.createElement("div");
    menu.className = "block-more-menu hidden";
    menu.setAttribute("role", "menu");
    menu.addEventListener("keydown", (e) => {
      if (e.key === "Escape") {
        e.preventDefault();
        e.stopPropagation();
        closeBlockMoreMenu({ restoreFocus: true });
        return;
      }
      if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return;
      const items = Array.from(menu.querySelectorAll('[role="menuitem"]'));
      if (!items.length) return;
      e.preventDefault();
      const idx = items.indexOf(document.activeElement);
      const step = e.key === "ArrowDown" ? 1 : -1;
      items[(idx + step + items.length) % items.length].focus();
    });
    document.body.appendChild(menu);
    blockMoreMenuState.el = menu;
    if (!blockMoreMenuState.wired) {
      blockMoreMenuState.wired = true;
      document.addEventListener("click", (e) => {
        if (!blockMoreMenuState.open) return;
        if (blockMoreMenuState.el?.contains(e.target) || blockMoreMenuState.trigger?.contains(e.target)) return;
        closeBlockMoreMenu();
      });
      document.addEventListener("scroll", (e) => {
        if (!blockMoreMenuState.open) return;
        const target = e.target;
        const trigger = blockMoreMenuState.trigger;
        if (target === document || target === document.documentElement ||
            (target instanceof Node && trigger && target.contains(trigger))) {
          closeBlockMoreMenu();
        }
      }, { capture: true, passive: true });
      window.addEventListener("resize", () => {
        if (blockMoreMenuState.open) closeBlockMoreMenu();
      });
    }
    return menu;
  }

  function openBlockMoreMenu(triggerBtn, pane, message, { showCopyFull = true, keyboard = false } = {}) {
    if (blockMoreMenuState.open && blockMoreMenuState.trigger === triggerBtn) {
      closeBlockMoreMenu({ restoreFocus: keyboard });
      return;
    }
    closeBlockMoreMenu();
    const items = [];
    const hasContent = Boolean(String(message.content || "").trim());
    if (showCopyFull && hasContent) {
      items.push({
        icon: COPY_SVG,
        label: tr("msg.copyFullMessage"),
        className: "block-more-item block-more-copy-full",
        onSelect: async () => {
          closeBlockMoreMenu();
          const ok = await copyPlainText(message.content || "");
          if (ok) toast(tr("action.copied"));
        },
      });
    }
    if (canMarkMessageUnread(pane, message)) {
      items.push({
        icon: MARK_UNREAD_SVG,
        label: tr("read.markUnread"),
        className: "block-more-item mark-unread-btn msg-read-action",
        onSelect: () => {
          closeBlockMoreMenu();
          void markUnreadFromMessage(pane, message.id);
        },
      });
    }
    if (!items.length) return;

    const menu = ensureBlockMoreMenu();
    menu.replaceChildren();
    for (const item of items) {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = item.className;
      btn.setAttribute("role", "menuitem");
      btn.innerHTML = `${item.icon}<span>${escHtml(item.label)}</span>`;
      btn.addEventListener("click", (e) => {
        e.stopPropagation();
        void item.onSelect();
      });
      menu.appendChild(btn);
    }

    const anchorHost = triggerBtn.closest(".md-block") || triggerBtn.closest(".msg-wrap");
    blockMoreMenuState.open = true;
    blockMoreMenuState.trigger = triggerBtn;
    blockMoreMenuState.anchorHost = anchorHost;
    anchorHost?.classList.add("has-menu-open");
    triggerBtn.setAttribute("aria-expanded", "true");
    menu.classList.remove("hidden");

    const rect = triggerBtn.getBoundingClientRect();
    const mw = menu.offsetWidth || 184;
    const mh = menu.offsetHeight || 76;
    const pad = 8;
    let left = rect.right - mw;
    left = Math.max(pad, Math.min(left, window.innerWidth - mw - pad));
    let top = rect.bottom + 4;
    if (top + mh > window.innerHeight - pad && rect.top - mh - 4 >= pad) {
      top = rect.top - mh - 4;
    }
    menu.style.left = `${Math.round(left)}px`;
    menu.style.top = `${Math.round(top)}px`;
    if (keyboard) menu.querySelector('[role="menuitem"]')?.focus();
  }

  function renderComposerReplyBar(pane) {
    const bar = pane?.el("composer-reply-bar");
    if (!bar) return;
    const threadId = pane.activeThreadId;
    const target = threadId ? state.replyTargets[threadId] : null;
    bar.classList.toggle("hidden", !target);
    if (!target) {
      bar.replaceChildren();
      return;
    }
    const author = target.author_label || tr("msg.workerFallbackTitle");
    const excerpt = target.excerpt || "";
    const cancelLabel = tr("reply.cancel");
    bar.innerHTML = `
      <span class="composer-reply-icon" aria-hidden="true">${REPLY_SVG}</span>
      <button type="button" class="composer-reply-main" title="${escHtml(tr("reply.jumpTitle"))}">
        <span class="composer-reply-label">${escHtml(tr("reply.replyingTo", { author }))}</span>
        ${excerpt ? `<span class="composer-reply-excerpt" dir="auto">${escHtml(excerpt)}</span>` : ""}
      </button>
      <button type="button" class="composer-reply-cancel" title="${escHtml(cancelLabel)}" aria-label="${escHtml(cancelLabel)}">${CLOSE_SVG}</button>
    `;
    bar.querySelector(".composer-reply-main")?.addEventListener("click", () => {
      jumpToReplyTarget(pane, target);
    });
    bar.querySelector(".composer-reply-cancel")?.addEventListener("click", () => {
      clearReplyTarget(threadId, { focusInput: true });
    });
  }

  function setReplyTarget(pane, target) {
    if (!pane?.activeThreadId) return;
    const normalized = normalizeReplyTo(target);
    if (!normalized) return;
    releaseStoredDraft(pane.activeThreadId);
    state.replyTargets[pane.activeThreadId] = normalized;
    closeBlockMoreMenu();
    clearActiveBlocks();
    focusConversation(pane);
    renderComposerReplyBar(pane);
    resizeComposerInput(pane);
    setComposerPreview(pane, false);
    pane.el("composer-input")?.focus();
  }

  function clearReplyTarget(threadId, { focusInput = false } = {}) {
    if (!threadId || !state.replyTargets[threadId]) return;
    delete state.replyTargets[threadId];
    const pane = paneForThread(threadId);
    if (pane) {
      renderComposerReplyBar(pane);
      resizeComposerInput(pane);
      if (focusInput) pane.el("composer-input")?.focus();
    }
  }

  function jumpToReplyTarget(pane, replyTo) {
    const norm = normalizeReplyTo(replyTo);
    if (!pane || !norm) return;
    const box = pane.el("messages-container");
    if (!box) return;
    const row = box.querySelector(`[data-message-id="${CSS.escape(norm.message_id)}"]`) ||
      box.querySelector(`[data-msg-id="${CSS.escape(norm.message_id)}"]`);
    if (!row) {
      toast(tr("reply.targetUnavailable"));
      return;
    }
    let targetEl = row;
    if (Number.isInteger(norm.block_index) && norm.block_index >= 0) {
      const block = row.querySelector(`.md-block[data-block-idx="${norm.block_index}"]`);
      if (block) targetEl = block;
    }
    pane.stickToBottom = false;
    pane.pendingMessageSend = null;
    clearMessageJump(pane);
    const viewport = box.getBoundingClientRect();
    const rect = targetEl.getBoundingClientRect();
    const offset = Math.max(24, (viewport.height - rect.height) / 2);
    const nextTop = Math.max(0, box.scrollTop + rect.top - viewport.top - offset);
    box.scrollTo({
      top: nextTop,
      behavior: window.matchMedia?.("(prefers-reduced-motion: reduce)")?.matches ? "instant" : "smooth",
    });
    pane.lastMessageScrollTop = box.scrollTop;
    updateScrollBottomButton(pane, box);

    clearTimeout(targetEl._replyFlashTimer);
    targetEl.classList.remove("reply-jump-flash");
    void targetEl.offsetWidth;
    targetEl.classList.add("reply-jump-flash");
    const flashToken = {
      messageId: norm.message_id,
      blockIndex: Number.isInteger(norm.block_index) && norm.block_index >= 0 ? norm.block_index : null,
      expiresAt: Date.now() + 1250,
    };
    pane.activeReplyFlash = flashToken;
    targetEl._replyFlashTimer = setTimeout(() => {
      targetEl.classList.remove("reply-jump-flash");
      targetEl._replyFlashTimer = null;
      if (pane.activeReplyFlash === flashToken) pane.activeReplyFlash = null;
    }, 1250);
  }

  function buildReplyQuoteHeader(pane, replyTo, isUser) {
    const norm = normalizeReplyTo(replyTo);
    if (!norm) return null;
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = `msg-reply-quote${isUser ? " is-right" : " is-left"}`;
    btn.dataset.replyMessageId = norm.message_id;
    if (Number.isInteger(norm.block_index)) btn.dataset.replyBlockIdx = String(norm.block_index);
    const excerpt = norm.excerpt || tr("reply.quotedAttachment");
    btn.title = `${tr("reply.jumpTitle")}: ${excerpt}`;
    btn.setAttribute("aria-label", `${tr("reply.jumpTitle")}: ${excerpt}`);
    const quoteText = `<span class="msg-reply-quote-text"><span class="msg-reply-quote-open" aria-hidden="true">&ldquo;</span><span class="msg-reply-quote-body" dir="auto">${escHtml(excerpt)}</span><span class="msg-reply-quote-close" aria-hidden="true">&rdquo;</span></span>`;
    btn.innerHTML = isUser ? `${quoteText}${QUOTE_ARC_RIGHT_SVG}` : `${QUOTE_ARC_LEFT_SVG}${quoteText}`;
    btn.addEventListener("click", (e) => {
      e.stopPropagation();
      if (e.detail > 0) btn.blur();
      jumpToReplyTarget(pane, norm);
    });
    return btn;
  }

  function buildBlockHoverBar(pane, message, { blockEl = null, blockIndex = null, isUser = false } = {}) {
    const bar = document.createElement("div");
    bar.className = isUser ? "block-hover-bar msg-user-hover-bar" : "block-hover-bar";
    bar.setAttribute("role", "toolbar");
    bar.setAttribute("aria-label", tr("block.reply"));

    const triggerReply = () => {
      const excerpt = blockEl
        ? (extractBlockExcerpt(blockEl) || buildReplyExcerpt(message.content || ""))
        : (buildReplyExcerpt(message.content || "") || (message.attachments?.[0]?.filename || tr("reply.quotedAttachment")));
      setReplyTarget(pane, {
        message_id: message.id,
        block_index: Number.isInteger(blockIndex) ? blockIndex : null,
        excerpt,
        author_label: replyAuthorLabel(pane, message),
      });
    };
    bar._triggerReply = triggerReply;

    const replyBtn = document.createElement("button");
    replyBtn.type = "button";
    replyBtn.className = "block-hover-btn block-reply-btn";
    const replyLabel = tr("block.reply");
    replyBtn.title = replyLabel;
    replyBtn.setAttribute("aria-label", replyLabel);
    replyBtn.innerHTML = REPLY_SVG;
    replyBtn.addEventListener("click", (e) => {
      e.stopPropagation();
      if (e.detail > 0) replyBtn.blur();
      triggerReply();
    });
    bar.appendChild(replyBtn);

    const hasCopyText = blockEl ? Boolean(extractBlockCopyText(blockEl)) : Boolean(String(message.content || "").trim());
    if (hasCopyText) {
      const copyBtn = document.createElement("button");
      copyBtn.type = "button";
      copyBtn.className = "block-hover-btn block-copy-btn msg-copy-btn";
      const copyLabel = isUser ? tr("msg.copyMessage") : tr("block.copy");
      copyBtn.title = copyLabel;
      copyBtn.setAttribute("aria-label", copyLabel);
      copyBtn.innerHTML = COPY_SVG;
      let resetTimer = null;
      copyBtn.addEventListener("click", async (e) => {
        e.stopPropagation();
        if (e.detail > 0) copyBtn.blur();
        const textToCopy = blockEl ? extractBlockCopyText(blockEl) : (message.content || "");
        const ok = await copyPlainText(textToCopy);
        if (!ok) return;
        clearTimeout(resetTimer);
        copyBtn.classList.add("is-copied");
        copyBtn.innerHTML = CHECK_SVG;
        const copiedLabel = tr("action.copied");
        copyBtn.title = copiedLabel;
        copyBtn.setAttribute("aria-label", copiedLabel);
        resetTimer = setTimeout(() => {
          copyBtn.classList.remove("is-copied");
          copyBtn.innerHTML = COPY_SVG;
          const nextLabel = isUser ? tr("msg.copyMessage") : tr("block.copy");
          copyBtn.title = nextLabel;
          copyBtn.setAttribute("aria-label", nextLabel);
        }, 1500);
      });
      bar.appendChild(copyBtn);
    }

    const showCopyFullInMenu = !isUser && Boolean(String(message.content || "").trim());
    const showUnreadInMenu = canMarkMessageUnread(pane, message);
    if (showCopyFullInMenu || showUnreadInMenu) {
      const moreBtn = document.createElement("button");
      moreBtn.type = "button";
      moreBtn.className = "block-hover-btn block-more-btn";
      const moreLabel = tr("block.more");
      moreBtn.title = moreLabel;
      moreBtn.setAttribute("aria-label", moreLabel);
      moreBtn.setAttribute("aria-haspopup", "menu");
      moreBtn.setAttribute("aria-expanded", "false");
      moreBtn.innerHTML = MORE_SVG;
      moreBtn.addEventListener("click", (e) => {
        e.stopPropagation();
        openBlockMoreMenu(moreBtn, pane, message, {
          showCopyFull: showCopyFullInMenu,
          keyboard: e.detail === 0,
        });
      });
      bar.appendChild(moreBtn);
    }

    return bar;
  }

  function decorateAssistantBlocks(pane, bubble, message) {
    if (!bubble || !message || message.status === "streaming" || message._optimistic) return 0;
    const blocks = bubble.querySelectorAll(":scope > .md-block");
    for (const block of blocks) {
      const idx = Number.parseInt(block.dataset.blockIdx || "", 10);
      if (!Number.isInteger(idx) || idx < 0) continue;
      block.appendChild(buildBlockHoverBar(pane, message, { blockEl: block, blockIndex: idx, isUser: false }));
    }
    return blocks.length;
  }

  function buildMessageHoverChrome(pane, message, { hasBlocks = false, isUser = false } = {}) {
    const hasTime = Boolean(message.created_at);
    const showFallbackActions = !hasBlocks && !isUser && !message._optimistic && message.status !== "streaming";
    const hasContent = Boolean(String(message.content || "").trim());
    const hasUnread = canMarkMessageUnread(pane, message);
    if (!hasTime && !showFallbackActions) return null;

    const footer = document.createElement("div");
    footer.className = "msg-hover-footer";

    const metaInfo = document.createElement("div");
    metaInfo.className = "msg-hover-meta";
    if (hasTime) {
      const timeEl = document.createElement("time");
      timeEl.className = "msg-rel-time";
      timeEl.dateTime = message.created_at;
      timeEl.dataset.iso = message.created_at;
      timeEl.title = fullTime(message.created_at) || shortTime(message.created_at);
      timeEl.textContent = formatRelativeTime(message.created_at);
      metaInfo.appendChild(timeEl);
    }
    if (message.role === "assistant" && message.author_label) {
      const authorEl = document.createElement("span");
      authorEl.className = "msg-hover-author";
      authorEl.textContent = message.author_label;
      metaInfo.appendChild(authorEl);
    }
    footer.appendChild(metaInfo);

    if (showFallbackActions) {
      const actions = document.createElement("div");
      actions.className = "msg-hover-actions";

      const replyBtn = document.createElement("button");
      replyBtn.type = "button";
      replyBtn.className = "msg-hover-btn block-reply-btn";
      const replyLabel = tr("block.reply");
      replyBtn.title = replyLabel;
      replyBtn.setAttribute("aria-label", replyLabel);
      replyBtn.innerHTML = REPLY_SVG;
      replyBtn.addEventListener("click", (e) => {
        if (e.detail > 0) replyBtn.blur();
        const fallbackExcerpt = buildReplyExcerpt(message.content || "") ||
          (message.attachments?.[0]?.filename || tr("reply.quotedAttachment"));
        setReplyTarget(pane, {
          message_id: message.id,
          block_index: null,
          excerpt: fallbackExcerpt,
          author_label: replyAuthorLabel(pane, message),
        });
      });
      actions.appendChild(replyBtn);

      if (hasContent || hasUnread) {
        const moreBtn = document.createElement("button");
        moreBtn.type = "button";
        moreBtn.className = "msg-hover-btn block-more-btn";
        const moreLabel = tr("block.more");
        moreBtn.title = moreLabel;
        moreBtn.setAttribute("aria-label", moreLabel);
        moreBtn.setAttribute("aria-haspopup", "menu");
        moreBtn.setAttribute("aria-expanded", "false");
        moreBtn.innerHTML = MORE_SVG;
        moreBtn.addEventListener("click", (e) => {
          e.stopPropagation();
          openBlockMoreMenu(moreBtn, pane, message, {
            showCopyFull: hasContent,
            keyboard: e.detail === 0,
          });
        });
        actions.appendChild(moreBtn);
      }

      footer.appendChild(actions);
    }

    return footer;
  }

  function extractDispatchedThreads(message, threadLookup, currentThreadId = "") {
    const out = [];
    const seen = new Set();
    const add = (id, fallbackTitle) => {
      if (!id || !THREAD_ID.test(id) || id === currentThreadId || seen.has(id)) return;
      const live = threadLookup?.get(id);
      if (live?.role === "coordinator") return;
      seen.add(id);
      out.push({
        id,
        title: displayThreadTitle(live) || fallbackTitle || id,
      });
    };
    if (Array.isArray(message?.dispatched_threads)) {
      for (const item of message.dispatched_threads) {
        if (!item || typeof item !== "object") continue;
        add(item.id || item.thread_id, item.title);
      }
    }
    const info = summarizeToolCalls(message?.tool_calls);
    for (const item of info.dispatchedIds) {
      add(item.id, item.title);
    }
    return out;
  }

  function messageMentionsWorkerThread(message, threadLookup, currentThreadId = "") {
    const raw = String(message?.content || "");
    if (!raw || !raw.includes("thread")) return false;
    const stripped = raw
      .replace(/(^|\n)[ \t]*(`{3,}|~{3,})[^\n]*\n[\s\S]*?(?:\n[ \t]*\2[ \t]*(?=\n|$)|$)/g, "\n")
      .replace(/`[^`\r\n]+`/g, "");
    const linkRe = new RegExp(
      "\\[(" + MARKDOWN_LABEL_CHAR + "+)\\]\\((?:thread://|thread:|#thread/)(" + THREAD_ID_PATTERN + ")\\)",
      "g"
    );
    for (const match of stripped.matchAll(linkRe)) {
      const id = match[2];
      if (!id || id === currentThreadId) continue;
      const live = threadLookup?.get(id);
      if (live?.role === "coordinator") continue;
      if (!threadLookup?.size || live) return true;
    }
    return false;
  }

  const COORD_DISPATCH_HYDRATE_LIMIT = 8;

  function hydrateCoordinatorDispatchRows(pane, threadId, msgs, threadLookup) {
    if (!threadId || pane.activeThreadId !== threadId || !state.loadedThreads.has(threadId)) return;
    const candidates = [];
    let budget = COORD_DISPATCH_HYDRATE_LIMIT;
    for (let i = msgs.length - 1; i >= 0 && budget > 0; i--) {
      const m = msgs[i];
      if (!m || m.role !== "assistant" || !m.tool_calls_omitted || !toolCallsCount(m)) continue;
      if (Array.isArray(m.dispatched_threads)) continue;
      if (!messageMentionsWorkerThread(m, threadLookup, threadId)) continue;
      budget--;
      if (toolCallsByThread.get(threadId)?.has(m.id)) continue;
      candidates.push(m);
    }
    if (!candidates.length) return;
    for (const m of candidates) {
      fetchMessageToolCalls(threadId, m.id).then((loaded) => {
        Object.assign(m, loaded);
        if (pane.activeThreadId !== threadId) return;
        const box = pane.el("messages-container");
        const list = pane.el("message-list");
        const wrap = list?.querySelector(`[data-msg-id="${CSS.escape(m.id)}"]`);
        if (!wrap || wrap.querySelector(":scope > .event-fold")) return;
        const nextLookup = getThreadLookup();
        const position = captureConversationPosition(pane, box);
        const fold = wrap.querySelector(":scope > .activity-fold");
        if (fold?._syncActivity) fold._syncActivity(m, nextLookup);
        syncMessageDispatchRows(wrap, m, nextLookup, threadId);
        const curMsgs = activeConversationMessages(pane);
        const { visible: visibleMsgs } = visibleTimelineMessages(curMsgs, "coordinator", undefined, nextLookup);
        const visibleIdx = visibleMsgs.findIndex((item) => item.id === m.id);
        if (visibleIdx >= 0 && wrap.dataset) {
          wrap.dataset.entryKey = `msg:${messageEntryKey(pane, m, timelineMessageContext(visibleMsgs, visibleIdx, "coordinator"), nextLookup)}`;
        }
        pane.lastRenderedSignature = messagesRenderSignature(pane, threadId, curMsgs);
        restoreConversationPosition(pane, box, position);
      }).catch(() => {});
    }
  }

  function dispatchPlanStepIcon(status) {
    if (status === "done") {
      return `<svg class="ico dispatch-step-ico is-done" viewBox="0 0 16 16" aria-hidden="true"><path d="M3.2 8.4 6.4 11.4 12.8 4.6"/></svg>`;
    }
    if (status === "in_progress") {
      return `<svg class="ico dispatch-step-ico is-spinning" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="5.1" stroke-dasharray="7 4.2" stroke-linecap="round"/></svg>`;
    }
    if (status === "blocked") {
      return `<svg class="ico dispatch-step-ico is-blocked" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="5.4"/><path d="M8 5.2v3.1M8 10.8h.01"/></svg>`;
    }
    if (status === "skipped") {
      return `<svg class="ico dispatch-step-ico is-skipped" viewBox="0 0 16 16" aria-hidden="true"><path d="M4.5 8h7"/></svg>`;
    }
    return `<svg class="ico dispatch-step-ico is-pending" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="5.1" stroke-dasharray="2.4 2.4"/></svg>`;
  }

  function coordDispatchStateIcon(status) {
    if (status === "done") {
      return `<svg class="ico coord-dispatch-state-svg is-done" viewBox="0 0 16 16" aria-hidden="true"><path d="M3.2 8.4 6.4 11.4 12.8 4.6"/></svg>`;
    }
    if (status === "resolved") {
      return `<svg class="ico coord-dispatch-state-svg is-resolved" viewBox="0 0 16 16" aria-hidden="true"><path d="M3.2 8.4 6.4 11.4 12.8 4.6"/></svg>`;
    }
    if (status === "waiting_user") {
      return `<svg class="ico coord-dispatch-state-svg is-waiting" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="5.4"/><path d="M8 5.2v3.1M8 10.8h.01"/></svg>`;
    }
    if (status === "error" || status === "interrupted") {
      return `<svg class="ico coord-dispatch-state-svg is-error" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="5.4"/><path d="m6 6 4 4M10 6l-4 4"/></svg>`;
    }
    return "";
  }

  function buildCoordDispatchRows(dispatched, threadLookup) {
    if (!dispatched.length) return null;
    const list = document.createElement("div");
    list.className = "coord-dispatch-rows";
    list.setAttribute("role", "list");
    list.dataset.dispatchIds = dispatched.map((item) => item.id).join(",");

    for (const item of dispatched) {
      const liveThread = threadLookup?.get(item.id);
      const ref = threadRefInfo(item.id, threadLookup);
      const running = ref.status === "running";
      const label = liveThread ? displayThreadTitle(liveThread) : item.title;

      const rowItem = document.createElement("div");
      rowItem.className = "coord-dispatch-item";
      rowItem.setAttribute("role", "listitem");

      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = `coord-dispatch-row dispatch-chip${running ? " is-running" : ""}${ref.missing ? " is-missing" : ""}`;
      btn.dataset.jumpThread = item.id;
      btn.dataset.threadStatus = ref.status;
      btn.title = ref.title;
      btn.innerHTML = `
        <span class="coord-dispatch-branch-wrap" aria-hidden="true">${DISPATCH_BRANCH_SVG}</span>
        <span class="coord-dispatch-icon-wrap" aria-hidden="true">${DISPATCH_THREAD_SVG}</span>
        <span class="coord-dispatch-title" dir="auto">${escHtml(label)}</span>
        <span class="coord-dispatch-state" role="img" aria-label="${escHtml(statusLabel(ref.status, ref.role))}">
          ${threadStatusDot(ref.status, ref.role)}
          <span class="coord-dispatch-dots"><span></span><span></span><span></span></span>
          <span class="coord-dispatch-state-ico">${coordDispatchStateIcon(ref.status)}</span>
        </span>
      `;
      rowItem.appendChild(btn);
      list.appendChild(rowItem);
    }
    return list;
  }

  function syncMessageDispatchRows(wrap, message, threadLookup, currentThreadId) {
    if (!wrap || message?.role !== "assistant") return;
    const dispatched = extractDispatchedThreads(message, threadLookup, currentThreadId);
    const nextKey = dispatched.map((item) => item.id).join(",");
    const existing = wrap.querySelector(":scope > .coord-dispatch-rows");
    if ((existing?.dataset.dispatchIds || "") === nextKey) return;
    existing?.remove();
    if (!dispatched.length) return;
    const rows = buildCoordDispatchRows(dispatched, threadLookup);
    if (!rows) return;
    const anchor = wrap.querySelector(":scope > .coord-context-fold, :scope > .approval-card, :scope > .msg-hover-footer");
    if (anchor) anchor.before(rows);
    else wrap.appendChild(rows);
    bindMessageActions(rows, { projectId: state.activeProjectId, threadId: currentThreadId });
  }

  const DISPATCH_POPOVER_OPEN_MS = 100;
  const DISPATCH_POPOVER_CLOSE_MS = 140;
  const dispatchPopoverState = {
    el: null,
    anchor: null,
    threadId: null,
    openTimer: null,
    closeTimer: null,
    wired: false,
  };

  function ensureDispatchPlanPopover() {
    if (dispatchPopoverState.el) return dispatchPopoverState.el;
    const pop = document.createElement("div");
    pop.className = "dispatch-plan-popover hidden";
    pop.setAttribute("role", "tooltip");
    pop.setAttribute("aria-hidden", "true");
    pop.addEventListener("pointerenter", () => {
      clearTimeout(dispatchPopoverState.closeTimer);
      dispatchPopoverState.closeTimer = null;
    });
    pop.addEventListener("pointerleave", (e) => {
      if (dispatchPopoverState.anchor?.contains(e.relatedTarget)) return;
      scheduleDispatchPopoverClose();
    });
    document.body.appendChild(pop);
    dispatchPopoverState.el = pop;
    if (!dispatchPopoverState.wired) {
      dispatchPopoverState.wired = true;
      document.addEventListener("scroll", (e) => {
        if (!dispatchPopoverState.threadId) return;
        if (dispatchPopoverState.el?.contains(e.target)) return;
        hideDispatchPlanPopover();
      }, { capture: true, passive: true });
      window.addEventListener("resize", () => hideDispatchPlanPopover());
      window.addEventListener("hashchange", () => hideDispatchPlanPopover());
      document.addEventListener("keydown", (e) => {
        if (e.key === "Escape" && dispatchPopoverState.threadId) hideDispatchPlanPopover();
      });
    }
    return pop;
  }

  function hideDispatchPlanPopover() {
    clearTimeout(dispatchPopoverState.openTimer);
    clearTimeout(dispatchPopoverState.closeTimer);
    dispatchPopoverState.openTimer = null;
    dispatchPopoverState.closeTimer = null;
    dispatchPopoverState.anchor = null;
    dispatchPopoverState.threadId = null;
    const pop = dispatchPopoverState.el;
    if (!pop) return;
    pop.classList.remove("is-open", "is-below");
    pop.classList.add("hidden");
    pop.setAttribute("aria-hidden", "true");
  }

  function hideDispatchPlanPopoverIf(threadId) {
    if (dispatchPopoverState.threadId === threadId) hideDispatchPlanPopover();
  }

  function scheduleDispatchPopoverClose() {
    clearTimeout(dispatchPopoverState.openTimer);
    dispatchPopoverState.openTimer = null;
    clearTimeout(dispatchPopoverState.closeTimer);
    dispatchPopoverState.closeTimer = setTimeout(() => {
      hideDispatchPlanPopover();
    }, DISPATCH_POPOVER_CLOSE_MS);
  }

  function renderDispatchPlanPopoverContent(threadId) {
    const pop = ensureDispatchPlanPopover();
    const thread = state.threads.find((t) => t.id === threadId);
    if (!thread) return false;
    const plan = workerPlanProgress(thread);
    const title = displayThreadTitle(thread) || threadId;
    const status = threadIndicatorStatus(thread);

    if (plan) {
      pop.innerHTML = `
        <div class="dispatch-popover-head">
          <span class="dispatch-popover-title" dir="auto">${escHtml(title)}</span>
          <span class="dispatch-popover-count">${plan.done}/${plan.total}</span>
        </div>
        <ul class="dispatch-popover-steps">
          ${plan.steps.map((step, index) => `
            <li class="dispatch-popover-step" data-status="${escHtml(step.status)}"${index === plan.active ? ' aria-current="step"' : ""}>
              ${dispatchPlanStepIcon(step.status)}
              <span class="dispatch-popover-step-title" dir="auto">${escHtml(step.title)}</span>
            </li>
          `).join("")}
        </ul>
      `;
      return true;
    }

    const activity = sidebarWorkerActivity.get(thread.id) || thread;
    const preview = activity.current_tool
      ? tr("sidebar.workerUsingTool", { name: activity.current_tool })
      : activity.live_preview || "";
    const fallback = preview || tr(status === "running" ? "dispatchPopover.workingFallback" : "dispatchPopover.emptyFallback");
    pop.innerHTML = `
      <div class="dispatch-popover-head">
        <span class="dispatch-popover-title" dir="auto">${escHtml(title)}</span>
        <span class="dispatch-popover-status">${escHtml(statusLabel(status, thread.role))}</span>
      </div>
      <div class="dispatch-popover-fallback" dir="auto">${escHtml(fallback)}</div>
      <div class="dispatch-popover-hint">${escHtml(tr("dispatchPopover.openHint"))}</div>
    `;
    return true;
  }

  function positionDispatchPlanPopover(anchor) {
    const pop = dispatchPopoverState.el;
    if (!pop || !anchor?.isConnected) return;
    const rect = anchor.getBoundingClientRect();
    if (!rect.width && !rect.height) return;
    const margin = 12;
    const gap = 8;
    const popWidth = pop.offsetWidth;
    const popHeight = pop.offsetHeight;
    let left = rect.left;
    if (left + popWidth > window.innerWidth - margin) {
      left = Math.max(margin, window.innerWidth - popWidth - margin);
    }
    if (left < margin) left = margin;
    let top = rect.top - popHeight - gap;
    let below = false;
    if (top < margin) {
      top = Math.min(window.innerHeight - popHeight - margin, rect.bottom + gap);
      below = true;
    }
    pop.style.left = `${Math.round(left)}px`;
    pop.style.top = `${Math.round(Math.max(margin, top))}px`;
    pop.classList.toggle("is-below", below);
  }

  function showDispatchPlanPopover(anchor) {
    if (!anchor?.isConnected) return;
    const threadId = anchor.dataset.jumpThread;
    if (!threadId) return;
    if (!renderDispatchPlanPopoverContent(threadId)) {
      hideDispatchPlanPopover();
      return;
    }
    const pop = ensureDispatchPlanPopover();
    dispatchPopoverState.anchor = anchor;
    dispatchPopoverState.threadId = threadId;
    pop.classList.remove("hidden");
    pop.setAttribute("aria-hidden", "false");
    positionDispatchPlanPopover(anchor);
    pop.classList.add("is-open");
  }

  function requestOpenDispatchPopover(anchor, immediate = false) {
    const threadId = anchor?.dataset.jumpThread;
    if (!threadId || anchor.classList.contains("is-missing")) return;
    clearTimeout(dispatchPopoverState.closeTimer);
    dispatchPopoverState.closeTimer = null;
    if (dispatchPopoverState.threadId === threadId && dispatchPopoverState.anchor === anchor &&
        dispatchPopoverState.el && !dispatchPopoverState.el.classList.contains("hidden")) {
      return;
    }
    clearTimeout(dispatchPopoverState.openTimer);
    if (immediate || (dispatchPopoverState.threadId && dispatchPopoverState.el && !dispatchPopoverState.el.classList.contains("hidden"))) {
      dispatchPopoverState.openTimer = null;
      showDispatchPlanPopover(anchor);
      return;
    }
    dispatchPopoverState.openTimer = setTimeout(() => {
      dispatchPopoverState.openTimer = null;
      showDispatchPlanPopover(anchor);
    }, DISPATCH_POPOVER_OPEN_MS);
  }

  function refreshDispatchPlanPopover(threadId) {
    if (!dispatchPopoverState.threadId || dispatchPopoverState.threadId !== threadId) return;
    if (!dispatchPopoverState.anchor?.isConnected) {
      hideDispatchPlanPopover();
      return;
    }
    if (!renderDispatchPlanPopoverContent(threadId)) {
      hideDispatchPlanPopover();
      return;
    }
    positionDispatchPlanPopover(dispatchPopoverState.anchor);
  }

  function parseMarkdownDocRef(rawPath, label = "", literal = false) {
    const raw = String(rawPath || "").trim();
    if (!raw || /^https?:\/\//i.test(raw)) return null;
    const isFileURI = raw.startsWith("file://");
    let fetchPath = raw;
    if (!literal && DOC_PREVIEW_LINE_ANCHOR.test(raw)) {
      fetchPath = raw.replace(DOC_PREVIEW_LINE_ANCHOR, "");
    }
    let decoded = isFileURI ? fetchPath.slice("file://".length) : fetchPath;
    if (isFileURI) {
      try {
        decoded = decodeURIComponent(decoded);
      } catch {
        // Keep raw filesystem path when it contains a literal percent sign.
      }
    }
    const filename = workspaceBasename(decoded);
    if (!filename || !DOC_PREVIEW_EXT.test(filename)) return null;
    const dedupKey = decoded.startsWith("/")
      ? "abs:" + decoded
      : "rel:" + decoded.replace(/^(?:\.\/)+/, "");
    return {
      rawPath: raw,
      fetchPath,
      dedupKey,
      filename,
      label: String(label || filename).trim() || filename,
      literal: Boolean(literal),
    };
  }

  function formatDocPreviewSnippet(rawText) {
    const sample = String(rawText ?? "").slice(0, 2048).replace(/\r\n?/g, "\n");
    const stripped = sample.replace(/^---\n[\s\S]*?\n---(?:\n|$)/, "");
    const cleanInline = (line) => line
      .replace(/!\[([^\]]*)\]\([^)]*\)/g, "$1")
      .replace(/\[([^\]]+)\]\([^)]*\)/g, "$1")
      .replace(/`([^`]+)`/g, "$1")
      .replace(/\*\*([^*]+)\*\*/g, "$1")
      .replace(/__([^_]+)__/g, "$1")
      .replace(/(^|[^\w*])\*([^*]+)\*/g, "$1$2")
      .replace(/(^|[^\w_])_([^_]+)_/g, "$1$2")
      .replace(/\s+/g, " ")
      .trim();

    let heading = "";
    const excerptLines = [];
    for (const rawLine of stripped.split("\n")) {
      const trimmed = rawLine.trim();
      if (!trimmed) continue;
      if (/^(?:`{3,}|~{3,})/.test(trimmed)) continue;
      if (/^([-*_])(?:[ \t]*\1){2,}$/.test(trimmed)) continue;
      if (/^\|?[\s:-]+\|[\s|:-]+$/.test(trimmed)) continue;
      const headingMatch = trimmed.match(/^#{1,6}\s+(.+)$/);
      if (headingMatch) {
        const cleanHeading = cleanInline(headingMatch[1]);
        if (!cleanHeading) continue;
        if (!heading && excerptLines.length === 0) {
          heading = cleanHeading.slice(0, 88);
          continue;
        }
        excerptLines.push(cleanHeading.slice(0, 120));
      } else {
        const normalized = trimmed
          .replace(/^>\s*/, "")
          .replace(/^[-*+]\s+(?:\[[ xX]\]\s*)?/, "")
          .replace(/^\d+\.\s+/, "")
          .replace(/^\|\s*|\s*\|$/g, "")
          .replace(/\s*\|\s*/g, " · ");
        const clean = cleanInline(normalized);
        if (clean) excerptLines.push(clean.slice(0, 120));
      }
      if (excerptLines.length >= 4) break;
    }
    return {
      heading,
      excerpt: excerptLines.join("\n"),
      empty: !heading && excerptLines.length === 0,
    };
  }

  function collectMarkdownDocRefs(root, maxCards = DOC_PREVIEW_MAX_CARDS) {
    if (!root) return [];
    const seen = new Set();
    const refs = [];
    for (const el of root.querySelectorAll(".local-file-ref")) {
      if (el.closest("code, pre")) continue;
      const literal = Boolean(el.dataset.filePath);
      const path = el.dataset.filePath || el.dataset.previewPath || el.dataset.copyPath;
      const parsed = parseMarkdownDocRef(path, el.textContent, literal);
      if (!parsed || seen.has(parsed.dedupKey)) continue;
      seen.add(parsed.dedupKey);
      refs.push(parsed);
      if (refs.length >= maxCards) break;
    }
    return refs;
  }

  function docPreviewCacheKey(projectId, threadId, fetchPath) {
    return `${projectId || ""}\0${threadId || ""}\0${fetchPath || ""}`;
  }

  function setDocPreviewCache(key, value) {
    if (docPreviewCache.has(key)) docPreviewCache.delete(key);
    docPreviewCache.set(key, value);
    if (docPreviewCache.size > DOC_PREVIEW_CACHE_MAX) {
      const oldest = docPreviewCache.keys().next().value;
      if (oldest !== undefined) docPreviewCache.delete(oldest);
    }
  }

  function invalidateDocPreviewCache(projectId, filePath) {
    if (!projectId) return;
    const prefix = `${projectId}\0`;
    const base = filePath ? workspaceBasename(filePath) : "";
    for (const key of Array.from(docPreviewCache.keys())) {
      if (!key.startsWith(prefix)) continue;
      if (!base || key.endsWith("/" + base) || key.endsWith(":" + base) || (filePath && key.includes(filePath))) {
        docPreviewCache.delete(key);
      }
    }
    if (typeof document === "undefined") return;
    document.querySelectorAll(".md-doc-card").forEach((card) => {
      if (card.dataset.docProjectId !== projectId) return;
      const docKey = card.dataset.docDedupKey || "";
      if (!base || docKey.endsWith("/" + base) || docKey.endsWith(":" + base) || (filePath && docKey.includes(filePath))) {
        const ref = parseMarkdownDocRef(card.dataset.docPath, card.dataset.docName, card.dataset.docLiteral === "1");
        if (ref) {
          card.dataset.state = "loading";
          loadDocPreviewCard(card, ref, { projectId, threadId: card.dataset.docThreadId || "" });
        }
      }
    });
  }

  async function readPreviewText(res, maxBytes = 4096) {
    if (!res.body?.getReader) return (await res.text()).slice(0, maxBytes);
    const reader = res.body.getReader();
    const decoder = new TextDecoder("utf-8");
    let text = "";
    let total = 0;
    try {
      while (total < maxBytes) {
        const { value, done } = await reader.read();
        if (done) break;
        total += value.byteLength;
        text += decoder.decode(value, { stream: true });
        if (total >= maxBytes) {
          void reader.cancel().catch(() => {});
          break;
        }
      }
      text += decoder.decode();
    } finally {
      reader.releaseLock();
    }
    return text;
  }

  function applyDocPreviewContent(card, entry) {
    const headingEl = card.querySelector(".md-doc-card-heading");
    const excerptEl = card.querySelector(".md-doc-card-excerpt");
    if (!headingEl || !excerptEl) return;
    if (entry.status === "ready") {
      headingEl.textContent = entry.heading || "";
      if (entry.empty) {
        excerptEl.textContent = tr("docCard.empty");
        excerptEl.classList.add("is-muted");
      } else {
        excerptEl.textContent = entry.excerpt || "";
        excerptEl.classList.remove("is-muted");
      }
      card.dataset.state = "ready";
      return;
    }
    headingEl.textContent = "";
    excerptEl.textContent = tr("docCard.unavailable");
    excerptEl.classList.add("is-muted");
    card.dataset.state = "fallback";
  }

  function loadDocPreviewCard(card, ref, context) {
    const projectId = context.projectId;
    const threadId = context.threadId || "";
    if (!projectId) {
      applyDocPreviewContent(card, { status: "fallback" });
      return;
    }
    const key = docPreviewCacheKey(projectId, threadId, ref.dedupKey);
    const cached = docPreviewCache.get(key);
    const expiredFallback = cached?.status === "fallback" && cached.expiresAt && Date.now() >= cached.expiresAt;
    if (cached && cached.status !== "loading" && !expiredFallback) {
      applyDocPreviewContent(card, cached);
      return;
    }
    if (expiredFallback) docPreviewCache.delete(key);
    const cardRef = typeof WeakRef === "function" ? new WeakRef(card) : null;
    const applyIfConnected = (result) => {
      const target = cardRef ? cardRef.deref() : card;
      if (target?.isConnected) applyDocPreviewContent(target, result);
    };
    if (cached?.status === "loading" && cached.promise) {
      cached.promise.then(applyIfConnected);
      return;
    }
    const params = { path: ref.fetchPath };
    if (threadId) params.thread_id = threadId;
    if (ref.literal) params.literal = "1";
    const rawUrl = API(preview.fileRoute(projectId, "raw", params));
    const loadingEntry = { status: "loading", promise: null };
    const promise = fetch(rawUrl, { credentials: "same-origin" })
      .then(async (res) => {
        if (!res.ok) return { status: "fallback", expiresAt: Date.now() + DOC_PREVIEW_FALLBACK_TTL_MS };
        const text = await readPreviewText(res, 4096);
        return { status: "ready", ...formatDocPreviewSnippet(text) };
      })
      .catch(() => ({ status: "fallback", expiresAt: Date.now() + DOC_PREVIEW_FALLBACK_TTL_MS }))
      .then((result) => {
        if (docPreviewCache.get(key) === loadingEntry) {
          setDocPreviewCache(key, result);
        }
        return result;
      });
    loadingEntry.promise = promise;
    setDocPreviewCache(key, loadingEntry);
    promise.then(applyIfConnected);
  }

  function buildDocPreviewStrip(refs, context) {
    const strip = document.createElement("div");
    strip.className = "md-doc-card-strip";
    for (const ref of refs) {
      const card = document.createElement("button");
      card.type = "button";
      card.className = "md-doc-card";
      card.dataset.state = "loading";
      card.dataset.docPath = ref.rawPath;
      card.dataset.docDedupKey = ref.dedupKey;
      card.dataset.docName = ref.filename;
      card.dataset.docLiteral = ref.literal ? "1" : "0";
      card.dataset.docProjectId = context.projectId || "";
      card.dataset.docThreadId = context.threadId || "";
      card.title = ref.rawPath;
      card.setAttribute("aria-label", tr("docCard.openAria", { name: ref.filename }));
      card.innerHTML = `
        <span class="md-doc-card-preview" aria-hidden="true">
          <span class="md-doc-card-skeleton"><span></span><span></span><span></span></span>
          <span class="md-doc-card-heading"></span>
          <span class="md-doc-card-excerpt"></span>
        </span>
        <span class="md-doc-card-footer">
          <span class="md-doc-card-badge">${escHtml(tr("docCard.badge"))}</span>
          <span class="md-doc-card-name">${escHtml(ref.filename)}</span>
        </span>
      `;
      card.addEventListener("click", () => {
        preview.openFile(ref.rawPath, ref.filename, {
          projectId: context.projectId,
          threadId: context.threadId,
          literal: ref.literal,
          returnFocus: card,
        });
      });
      strip.appendChild(card);
      loadDocPreviewCard(card, ref, context);
    }
    return strip;
  }

  function classifySystemAlert(message) {
    if (!message || (message.role !== "assistant" && message.role !== "system")) return null;
    if (message.status === "streaming") return null;
    const raw = String(message.content || "").trim();
    if (!raw) return null;

    const isErrorStatus = message.status === "error";
    let leadMarkdown = "";
    let alertSegment = raw;
    let alertText = raw;
    let hasErrorPrefix = false;
    const appendedErr = isErrorStatus ? raw.match(/^([\s\S]+)\n{2,}\*\*Error:\*\*\s*([\s\S]+)$/) : null;
    if (appendedErr) {
      leadMarkdown = appendedErr[1].trim();
      alertSegment = appendedErr[2].trim();
      alertText = alertSegment;
      hasErrorPrefix = true;
    } else if (/^\*\*Error:\*\*\s*/i.test(raw)) {
      alertSegment = raw.replace(/^\*\*Error:\*\*\s*/i, "").trim();
      alertText = alertSegment;
      hasErrorPrefix = true;
    } else if (/^(?:Error:|Fatal:|CLI error:|Auth(?:entication)? error:|API Error\b|HTTP\s*(?:401|402|403|429)\b)/i.test(raw)) {
      alertSegment = raw;
      alertText = raw.replace(/^(?:Error:|Fatal:|CLI error:)\s*/i, "").trim();
      hasErrorPrefix = true;
    }
    if (!alertText) return null;

    const nonEmptyLines = alertSegment.split(/\n+/).filter((line) => line.trim());
    const hasRichMarkdown = /(?:^|\n)#{1,6}\s|```|^\|.+\||\]\((?:file:\/\/|\/|\.\.?\/|~\/|thread:\/\/)/m.test(alertSegment);
    const isCompactFailure = alertSegment.length <= 650 && nonEmptyLines.length <= 6 && !hasRichMarkdown;
    const errorContext = isErrorStatus || hasErrorPrefix;

    const quotaPattern = /\b(?:insufficient_quota|quota exceeded|out of quota|in arrears|account[^.\n]{0,30}arrears|billing(?: hard)? limit|credit balance[^.\n]{0,25}(?:low|exhausted|depleted)|payment required|usage limit reached|plan limit reached|402\s+payment)\b/i;
    const rateLimitStrong = /(?:hit|reached|exceeded|error|429|throttl\w*|too many requests)[^.\n]{0,30}rate[\s-]?limit|rate[\s-]?limit(?:ed|s)?\b[^.\n]{0,30}(?:exceeded|reached|hit|error|try again|wait|retry)|\btoo many requests\b|\b(?:http\s*429|429\s+(?:too many requests|rate[\s-]?limit|error)|status(?:\s+code)?\s*:?\s*429)\b|\boverloaded_error\b/i;
    const rateLimitErrorCtx = /\brate[\s-]?limit\b/i;
    const authStrong = /\b(?:auth(?:entication)? failed|auth(?:entication)? error|please sign in again|sign in again|log in again|you are not logged in|not logged in|login required|re-?authenticate|token(?: has)? expired|session(?: has)? expired|oauth[^.\n]{0,30}(?:expired|invalid|revoked|failed)|invalid_grant|authentication_error|credentials? (?:expired|invalid|missing)|401\s+unauthorized)\b|^\s*unauthorized\b|\bunauthorized\s*(?::|error|request|access denied)/i;
    const authApiKey = /(?:invalid|missing|expired|revoked|incorrect|unauthorized|bad|rejected|failed)[^.\n]{0,30}\bapi[\s_-]?key\b|\bapi[\s_-]?key\b[^.\n]{0,30}(?:invalid|missing|expired|revoked|incorrect|unauthorized|not found|not set|rejected|failed)/i;
    const authErrorCtx = /\b(?:unauthorized|forbidden|401|403|api[\s_-]?key|auth(?:entication)?|login|sign in|token)\b/i;

    let kind = "";
    if (quotaPattern.test(alertSegment) && (errorContext || isCompactFailure)) {
      kind = "quota";
    } else if (rateLimitStrong.test(alertSegment) && (errorContext || isCompactFailure)) {
      kind = "rate_limit";
    } else if (
      (authStrong.test(alertSegment) && (errorContext || isCompactFailure)) ||
      (authApiKey.test(alertSegment) && (errorContext || isCompactFailure))
    ) {
      kind = "auth";
    } else if (errorContext && rateLimitErrorCtx.test(alertSegment)) {
      kind = "rate_limit";
    } else if (errorContext && authErrorCtx.test(alertSegment)) {
      kind = "auth";
    } else if (isErrorStatus) {
      kind = "driver";
    } else {
      return null;
    }

    const meta = {
      auth: { tone: "danger", titleKey: "alert.auth.title", hintKey: "alert.auth.hint" },
      quota: { tone: "warning", titleKey: "alert.quota.title", hintKey: "alert.quota.hint" },
      rate_limit: { tone: "warning", titleKey: "alert.rateLimit.title", hintKey: "alert.rateLimit.hint" },
      driver: { tone: "danger", titleKey: "alert.driver.title", hintKey: "alert.driver.hint" },
    }[kind];

    return {
      kind,
      tone: meta.tone,
      titleKey: meta.titleKey,
      hintKey: meta.hintKey,
      detail: alertText,
      leadMarkdown,
    };
  }

  function buildSystemAlertCard(alert) {
    const card = document.createElement("div");
    card.className = `system-alert-card tone-${alert.tone}`;
    card.dataset.alertKind = alert.kind;
    card.setAttribute("role", "alert");
    card.innerHTML = `
      <div class="system-alert-icon-wrap" aria-hidden="true">${ALERT_TRIANGLE_SVG}</div>
      <div class="system-alert-body">
        <div class="system-alert-title">${escHtml(tr(alert.titleKey))}</div>
        <div class="system-alert-detail">${escHtml(alert.detail)}</div>
        <div class="system-alert-hint">${escHtml(tr(alert.hintKey))}</div>
      </div>
    `;
    return card;
  }

  function hasPendingImages(body) {
    return Array.from(body.querySelectorAll("img")).some(image => !image.complete);
  }

  function appendPeerDisclosure(pane, wrap, m, authorId) {
    const preview = document.createElement("div");
    preview.className = "peer-preview";
    preview.dir = "auto";
    preview.textContent = buildReplyExcerpt(m.content, 720);

    const body = document.createElement("div");
    body.id = `${pane.root.id}-peer-body-${m.id}`;
    const toggle = document.createElement("button");
    toggle.type = "button";
    toggle.className = "peer-toggle";
    toggle.setAttribute("aria-controls", body.id);
    toggle.setAttribute("aria-describedby", authorId);

    function show(expanded) {
      preview.hidden = expanded;
      body.hidden = !expanded;
      toggle.setAttribute("aria-expanded", String(expanded));
      toggle.textContent = tr(expanded ? "msg.collapsePeer" : "msg.expandPeer");
    }
    toggle.addEventListener("click", () => {
      const box = pane.el("messages-container");
      const rowTop = wrap.getBoundingClientRect().top;
      const expanded = body.hidden;
      if (expanded) state.openPeerMessages.add(m.id);
      else state.openPeerMessages.delete(m.id);
      show(expanded);
      // Keep the header in place if the browser anchors a later message while resizing.
      box.scrollTop += wrap.getBoundingClientRect().top - rowTop;
      clearMessageJump(pane);
      syncMessageScrollState(pane, box, messageBottomGap(box) <= 1);
      const sizes = pane.pendingPeerMedia?.sizes || new Map();
      if (expanded && pane.stickToBottom && hasPendingImages(body)) sizes.set(body.id, body.offsetHeight);
      else sizes.delete(body.id);
      pane.pendingPeerMedia = pane.stickToBottom && sizes.size ? { authorId, sizes } : null;
      if (pane.pendingPeerMedia) pane.pendingMessageSend = null;
    });
    show(state.openPeerMessages.has(m.id));
    wrap.append(preview, toggle, body);
    return body;
  }

  function renderMessageElement(pane, m, ctx = {}) {
    if (m.role === "assistant" && m.status === "interrupted") {
      const content = visibleMessageContent(m);
      if (content !== m.content) m = { ...m, content };
    }
    const wrap = document.createElement("div");
    const threadLookup = ctx.threadLookup || getThreadLookup();
    const mediaContext = m.peer && m.role !== "peer_sent"
      ? { projectId: m.peer.project_id, threadId: m.peer.thread_id }
      : { projectId: state.activeProjectId, threadId: pane.activeThreadId };
    const cacheable = m.status !== "streaming";
    wrap.className = `msg-wrap role-${m.role}${m.status === "streaming" ? " is-streaming" : ""}`;
    wrap.dataset.msgId = m.id;
    wrap.dataset.messageId = m.id;
    if (m._optimistic) wrap.dataset.optimistic = "1";
    const searchTarget = pane.messageSearch?.id === m.id && pane.messageSearch?.threadId === pane.activeThreadId;
    if (searchTarget && pane.messageSearch.highlight) wrap.classList.add("message-search-highlight");

    // 1. Worker Dispatch brief (on worker threads) -> collapsed by default
    const forwarded = m.role === "coordinator" && Boolean(m.hidden_context || m.has_hidden_context);
    const coordinatorTitle = m.role === "coordinator" && (m.author_label && m.author_label !== "Coordinator"
      ? m.author_label : tr("sidebar.coordinator"));
    if (forwarded) wrap.classList.add("forwarded-message");
    if (m.role === "coordinator" && !forwarded) {
      const preview = firstLinePreview(m.content, 130);
      const fold = document.createElement("details");
      fold.className = "event-fold dispatch-fold";
      if (searchTarget) fold.open = true;
      fold.innerHTML = `
        <summary>
          <span class="fold-caret">${CHEVRON_SVG}</span>
          <span class="event-fold-label">${escHtml(tr("msg.dispatchedByCoord", { title: coordinatorTitle }))}</span>
          <span class="event-fold-preview">${escHtml(preview)}</span>
          <span class="event-fold-time">${shortTime(m.created_at)}</span>
        </summary>
        <div class="event-fold-body md-body">${renderMessageMarkdown(m.content, threadLookup, mediaContext, { cacheable })}</div>
      `;
      appendMessageReadAction(pane, fold.querySelector(".event-fold-body"), m);
      wrap.appendChild(fold);
      bindMessageActions(wrap, mediaContext);
      return wrap;
    }

    // 2. Worker Report (on Coordinator thread) -> compact 1-line collapsed row + Open button
    if (m.role === "worker_report") {
      const rep = parseWorkerReport(m.content);
      const dotCls = rep.status === "error" ? "error" : rep.status === "blocked" || rep.status === "needs_user" ? "waiting_user" : "done";
      const fold = document.createElement("details");
      fold.className = "event-fold report-fold";
      if (searchTarget) fold.open = true;
      fold.innerHTML = `
        <summary>
          <span class="fold-caret">${CHEVRON_SVG}</span>
          <span class="status-dot ${escHtml(dotCls)}"></span>
          <span class="event-fold-label">${escHtml(rep.workerTitle)}</span>
          <span class="event-fold-preview">${escHtml(rep.summary)}</span>
          ${rep.threadId ? `<button type="button" class="inline-open-btn" data-jump-thread="${escHtml(rep.threadId)}">${escHtml(tr("action.open"))}</button>` : ""}
          <span class="event-fold-time">${shortTime(m.created_at)}</span>
        </summary>
        <div class="event-fold-body md-body">${renderWorkerReportMarkdown(m.content, threadLookup, pane.activeThreadId, { cacheable })}</div>
      `;
      appendMessageReadAction(pane, fold.querySelector(".event-fold-body"), m);
      wrap.appendChild(fold);
      bindMessageActions(wrap, mediaContext);
      return wrap;
    }

    // 3. Tool-only Coordinator check-in after a worker report -> collapsed summary
    if (isIntermediateCheckin(m, ctx)) {
      const toolCount = toolCallsCount(m);
      const toolChip = tr(toolCount === 1 ? "msg.toolCountOne" : "msg.toolCountMany", { n: toolCount });
      const fold = document.createElement("details");
      fold.className = "event-fold checkin-fold";
      if (searchTarget) fold.open = true;
      fold.innerHTML = `
        <summary>
          <span class="fold-caret">${CHEVRON_SVG}</span>
          <span class="event-fold-label">${escHtml(tr("msg.coordUpdate"))}</span>
          <span class="event-fold-preview">${escHtml(tr("msg.reviewedWorkerUpdate"))}</span>
          <span class="meta-chip">${escHtml(toolChip)}</span>
          <span class="event-fold-time">${shortTime(m.created_at)}</span>
        </summary>
        <div class="event-fold-body"></div>
      `;
      const body = fold.querySelector(".event-fold-body");
      const act = buildActivityElement(pane, m, threadLookup, ctx.activityOpen);
      if (act) body.appendChild(act);
      appendMessageReadAction(pane, body, m);
      wrap.appendChild(fold);
      bindMessageActions(wrap, mediaContext);
      return wrap;
    }

    // 4. Standard User / Assistant / System messages (with tool calls neatly collapsed into 1 line)
    const source = m.channel_origin?.source;
    let channelMarker = "";
    if (source) {
      const roleKey = {
        owner: "msg.channelRole.owner",
        member: "msg.channelRole.member",
        external: "msg.channelRole.external",
      }[source.sender?.role];
      const label = [tr("msg.channelSource"), source.conversation?.title || source.conversation?.id,
        roleKey ? tr(roleKey) : ""].filter(Boolean).join(" · ");
      channelMarker = `<span class="msg-channel-source">${escHtml(label)}</span>`;
    }
    const showVisibleMeta = forwarded || Boolean(m.peer || source) || m.role === "system";
    if (showVisibleMeta) wrap.classList.add("has-visible-meta");
    const meta = document.createElement("div");
    meta.className = showVisibleMeta ? "msg-meta" : "msg-meta is-quiet";
    meta.innerHTML = `
      <span class="msg-author">${escHtml(forwarded ? tr("sidebar.coordinator") : m.author_label || m.role)}</span>
      ${channelMarker}
      ${forwarded ? `<span class="forwarded-label">${escHtml(tr("attention.forwarded", { title: coordinatorTitle }))}</span>` : ""}
      <span>${shortTime(m.created_at)}</span>
    `;
    wrap.appendChild(meta);
    let contentRoot = wrap;
    if (m.peer) {
      // Reveal a jump target before its first paint. Later renders honor the reader's toggle.
      if (searchTarget && !pane.messageSearch.peerRevealed) {
        state.openPeerMessages.add(m.id);
        pane.messageSearch.peerRevealed = true;
      }
      meta.classList.add("peer-meta");
      const author = meta.querySelector(".msg-author");
      author.id = `${pane.root.id}-peer-author-${m.id}`;
      const notify = m.peer.kind === "notify";
      const key = {
        peer_sent: notify ? "msg.peerNotifySent" : "msg.peerSent",
        peer_request: "msg.peerRequest", peer_reply: "msg.peerReply", peer_notify: "msg.peerNotify",
        peer_audit: notify ? "msg.peerAuditNotify" : "msg.peerAuditAsk",
      }[m.role];
      author.textContent = tr(key, { name: m.author_label, from: m.peer.from, to: m.peer.to });
      if (m.role === "peer_sent" && (notify || m.peer.state === "rejected")) {
        const stateKey = { queued: "msg.peerQueued", delivered: "msg.peerDelivered", failed: "msg.peerFailed", rejected: "msg.peerRejected" }[m.peer.state];
        if (stateKey) author.textContent += " · " + tr(stateKey);
        if (m.peer.reason) author.textContent += " (" + m.peer.reason + ")";
      }
      const hops = m.peer.hops || [];
      const lastHop = hops.at(-1);
      const forwardedHere = lastHop && m.peer.state === "forwarded" && m.role === "peer_request";
      if (forwardedHere) author.textContent = tr("msg.peerForwardedTo", { name: lastHop.to });
      else if (lastHop) author.textContent += " · " + tr("msg.peerForwardedBy", { name: lastHop.from });
      author.title = author.textContent;
      const link = document.createElement("button");
      link.type = "button";
      link.className = "inline-open-btn peer-exchange-link";
      link.textContent = tr("msg.openExchange");
      const project = forwardedHere ? lastHop.recipient_project_id : m.peer.project_id;
      const thread = forwardedHere ? lastHop.recipient_thread_id : m.peer.thread_id;
      const message = forwardedHere ? lastHop.recipient_message_id : m.peer.message_id;
      link.addEventListener("click", () => {
        void openCrossProjectThread(project, thread, { messageId: message })
          .catch(err => toast(tr("error.failed", { msg: err.message })));
      });
      if (message && state.projects.some(p => p.id === project)) meta.appendChild(link);
      if (m.role === "peer_audit") return wrap;
      contentRoot = appendPeerDisclosure(pane, wrap, m, author.id);
      for (const hop of hops) {
        if (!hop.note) continue;
        const note = document.createElement("p");
        note.className = "peer-forward-note";
        note.textContent = tr("msg.peerForwardNote", { name: hop.from, note: hop.note });
        contentRoot.appendChild(note);
      }
    }

    const isCoordAssistant = ctx.threadRole === "coordinator" && m.role === "assistant";
    const act = buildActivityElement(pane, m, threadLookup, ctx.activityOpen, {
      hideDispatchStrip: isCoordAssistant,
    });
    if (act) {
      wrap.appendChild(act);
    } else if (m.role === "assistant" && m.status === "streaming") {
      wrap.appendChild(buildLiveStatusElement(m));
    }

    const dispatchedThreads = isCoordAssistant ? extractDispatchedThreads(m, threadLookup, pane.activeThreadId) : [];

    const replyTo = normalizeReplyTo(m.reply_to || localReplyToByMsgId.get(m.id));
    if (replyTo) {
      const quoteEl = buildReplyQuoteHeader(pane, replyTo, m.role === "user");
      if (quoteEl) {
        wrap.classList.add("has-reply-quote");
        contentRoot.appendChild(quoteEl);
      }
    }

    const atts = m.attachments || [];
    if (atts.length && state.activeProjectId) {
      const attWrap = document.createElement("div");
      attWrap.className = "msg-attachments";
      attWrap.classList.toggle("msg-attachments-multiple-images", atts.filter((att) => att.is_image).length > 1);
      for (const att of atts) {
        const fileUrl = API(`/api/projects/${state.activeProjectId}/uploads/${att.id}`);
        const dlUrl = `${fileUrl}?download=1`;
        if (att.is_image) {
          const btn = document.createElement("button");
          btn.type = "button";
          btn.className = "msg-att-img-btn";
          btn.dataset.imgUrl = fileUrl;
          btn.dataset.imgDl = dlUrl;
          btn.dataset.imgTitle = att.filename;
          btn.innerHTML = `<img src="${escHtml(fileUrl)}" alt="${escHtml(att.filename)}" loading="lazy" /><span class="msg-att-img-caption">${escHtml(att.filename)}</span>`;
          const card = document.createElement("div");
          card.className = "msg-att-image";
          card.innerHTML = downloadLink(dlUrl, att.filename);
          card.prepend(btn);
          attWrap.appendChild(card);
        } else if (isVideoAttachment(att)) {
          const card = document.createElement("div");
          card.className = "msg-att-video";
          card.innerHTML = `<video class="msg-att-video-player" controls playsinline preload="metadata" controlslist="nodownload" src="${escHtml(fileUrl)}" aria-label="${escHtml(att.filename)}"></video><div class="msg-att-video-caption">${VIDEO_SVG}<span class="att-chip-name" title="${escHtml(att.filename)}">${escHtml(att.filename)}</span><span class="att-chip-size">${fmtBytes(att.size_bytes)}</span>${downloadLink(dlUrl, att.filename)}</div>`;
          attWrap.appendChild(card);
        } else {
          const card = document.createElement("div");
          card.className = "msg-att-file";
          card.innerHTML = `${FILE_SVG}<span class="att-chip-name" title="${escHtml(att.filename)}">${escHtml(att.filename)}</span><span class="att-chip-size">${fmtBytes(att.size_bytes)}</span>${downloadLink(dlUrl, att.filename)}`;
          attWrap.appendChild(card);
        }
      }
      contentRoot.appendChild(attWrap);
    }

    const hasContent = Boolean((m.content || "").trim());
    const systemAlert = hasContent ? classifySystemAlert(m) : null;
    const partitionAssistant = m.role === "assistant";
    let blockCount = 0;
    if (systemAlert) {
      if (systemAlert.leadMarkdown) {
        const bubble = document.createElement("div");
        bubble.className = "msg-bubble md-body";
        bubble.innerHTML = renderMessageMarkdown(systemAlert.leadMarkdown, threadLookup, mediaContext, {
          cacheable,
          partitionBlocks: partitionAssistant,
        });
        if (partitionAssistant && m.status !== "streaming") {
          blockCount += decorateAssistantBlocks(pane, bubble, m);
        }
        wrap.appendChild(bubble);
        if (m.role === "assistant" && mediaContext.projectId) {
          const docRefs = collectMarkdownDocRefs(bubble, DOC_PREVIEW_MAX_CARDS);
          if (docRefs.length) wrap.appendChild(buildDocPreviewStrip(docRefs, mediaContext));
        }
      }
      wrap.appendChild(buildSystemAlertCard(systemAlert));
    } else if (hasContent) {
      const bubble = document.createElement("div");
      bubble.className = "msg-bubble md-body";
      bubble.innerHTML = renderMessageMarkdown(m.content || "", threadLookup, mediaContext, {
        cacheable,
        partitionBlocks: partitionAssistant,
      });
      if (partitionAssistant && m.status !== "streaming") {
        blockCount += decorateAssistantBlocks(pane, bubble, m);
      }
      contentRoot.appendChild(bubble);
      if (m.role === "assistant" && m.status !== "streaming" && mediaContext.projectId) {
        const docRefs = collectMarkdownDocRefs(bubble, DOC_PREVIEW_MAX_CARDS);
        if (docRefs.length) {
          wrap.appendChild(buildDocPreviewStrip(docRefs, mediaContext));
        }
      }
    }

    if (dispatchedThreads.length) {
      const dispatchRows = buildCoordDispatchRows(dispatchedThreads, threadLookup);
      if (dispatchRows) wrap.appendChild(dispatchRows);
    }

    if (forwarded && m.hidden_context) {
      const context = document.createElement("details");
      context.className = "coord-context-fold";
      context.open = state.openCoordinatorContexts.has(m.id);
      context.innerHTML = `
        <summary>${escHtml(tr("attention.context"))}</summary>
        <div class="md-body">${renderMessageMarkdown(m.hidden_context, threadLookup, mediaContext, { cacheable })}</div>
      `;
      context.addEventListener("toggle", () => {
        if (context.open) state.openCoordinatorContexts.add(m.id);
        else state.openCoordinatorContexts.delete(m.id);
      });
      wrap.appendChild(context);
    }
    appendMessageApprovals(wrap, m, pane.activeThreadId);
    if (m.role === "user" && m.status !== "streaming" && !m._optimistic) {
      wrap.appendChild(buildBlockHoverBar(pane, m, { isUser: true }));
    }
    const hoverChrome = buildMessageHoverChrome(pane, m, {
      hasBlocks: blockCount > 0,
      isUser: m.role === "user",
    });
    if (m.peer) {
      const actions = hoverChrome?.querySelector(".msg-hover-actions");
      if (actions) meta.appendChild(actions);
    } else if (hoverChrome) {
      wrap.appendChild(hoverChrome);
    }
    bindMessageActions(wrap, mediaContext);
    return wrap;
  }

  function bindMessageActions(root, context = {
    projectId: state.activeProjectId,
    threadId: state.activeThreadId,
  }) {
    root.querySelectorAll(".copy-code-btn").forEach((btn) => {
      btn.addEventListener("click", () => {
        const code = btn.parentElement.querySelector("code")?.textContent || "";
        navigator.clipboard.writeText(code).then(() => {
          btn.textContent = tr("action.copied");
          setTimeout(() => (btn.textContent = tr("action.copy")), 1500);
        });
      });
    });
    root.querySelectorAll(".local-file-ref, .md-media-img-btn, .md-media-action[data-file-path]").forEach((btn) => {
      btn.addEventListener("click", () => {
        const { filePath, previewPath, copyPath } = btn.dataset;
        const path = filePath || previewPath || copyPath;
        if (!path) return;
        const reportThread = filePath && btn.closest("[data-media-thread-id]")?.dataset.mediaThreadId;
        preview.openFile(path, btn.getAttribute("aria-label") || btn.textContent || "", {
          projectId: context.projectId,
          threadId: reportThread || context.threadId,
          literal: Boolean(filePath),
        });
      });
      if (btn.tagName !== "BUTTON") {
        btn.addEventListener("keydown", (e) => {
          if (e.key !== "Enter" && e.key !== " ") return;
          if (e.altKey || e.ctrlKey || e.metaKey) return;
          e.preventDefault();
          if (e.repeat) return;
          btn.click();
        });
      }
    });
    root.querySelectorAll("[data-jump-thread]").forEach((link) => {
      link.addEventListener("click", (e) => {
        if (link.matches("a") && (e.ctrlKey || e.metaKey || e.shiftKey || e.altKey)) return;
        e.preventDefault();
        e.stopPropagation();
        hideDispatchPlanPopover();
        jumpToThread(link.dataset.jumpThread, {
          fromPreview: Boolean(link.closest("#modal-file-preview")),
          pushHistory: true,
        });
      });
    });
    root.querySelectorAll(".coord-dispatch-row[data-jump-thread]").forEach((row) => {
      row.addEventListener("pointerenter", (e) => {
        if (e.pointerType === "touch") return;
        requestOpenDispatchPopover(row);
      });
      row.addEventListener("pointerleave", (e) => {
        if (e.pointerType === "touch") return;
        if (dispatchPopoverState.el?.contains(e.relatedTarget)) return;
        scheduleDispatchPopoverClose();
      });
      row.addEventListener("focus", () => {
        requestOpenDispatchPopover(row, true);
      });
      row.addEventListener("blur", (e) => {
        if (dispatchPopoverState.el?.contains(e.relatedTarget)) return;
        hideDispatchPlanPopover();
      });
    });
    root.querySelectorAll(".msg-att-img-btn").forEach((btn) => {
      btn.addEventListener("click", () => {
        preview.openImage(btn.dataset);
      });
    });
  }

  function syncThreadRefLinks() {
    const links = document.querySelectorAll(
      ":is(.messages-container, #fp-body, .composer-preview) :is(.thread-ref-link, .dispatch-chip, .coord-dispatch-row)[data-jump-thread]"
    );
    if (!links.length) return;
    const threadLookup = getThreadLookup();
    for (const link of links) {
      const tid = link.dataset.jumpThread;
      const isDispatchRow = link.classList.contains("coord-dispatch-row");
      const ref = threadRefInfo(tid, threadLookup, isDispatchRow ? undefined : link.querySelector(".thread-ref-label")?.textContent);
      const dot = link.querySelector(".status-dot");
      if (dot) syncThreadStatusDot(dot, ref.status, ref.role);
      link.classList.toggle("is-missing", ref.missing);
      link.title = ref.title;
      if (isDispatchRow) {
        link.classList.toggle("is-running", ref.status === "running");
        link.querySelector(".coord-dispatch-state").setAttribute("aria-label", statusLabel(ref.status, ref.role));
        const prevStatus = link.dataset.threadStatus;
        link.dataset.threadStatus = ref.status;
        const titleEl = link.querySelector(".coord-dispatch-title");
        if (titleEl && !ref.missing && titleEl.textContent !== ref.label) {
          titleEl.textContent = ref.label;
        }
        const stateIco = link.querySelector(".coord-dispatch-state-ico");
        if (stateIco && prevStatus !== ref.status) {
          stateIco.innerHTML = coordDispatchStateIcon(ref.status);
        }
      }
    }
  }

  function isIntermediateCheckin(m, ctx) {
    return (
      m.role === "assistant" &&
      m.status !== "streaming" &&
      m.status !== "interrupted" &&
      ctx.threadRole === "coordinator" &&
      ctx.prevRole === "worker_report" &&
      !ctx.isLast &&
      !String(m.content || "").trim() &&
      !m.attachments?.length &&
      toolCallsCount(m) > 0 &&
      !messageApprovals(m).length
    );
  }

  function isHiddenApprovalWakeupMsg(m) {
    if (!m || m.role !== "user" || m.attachments?.length) return false;
    const text = String(m.content || "").trim();
    if (text !== "Approval approved." && text !== "Approval denied.") return false;
    if (typeof m.hidden_context === "string" && m.hidden_context) {
      return m.hidden_context.startsWith("Approval ");
    }
    return Boolean(m.has_hidden_context);
  }

  function visibleMessageContent(m) {
    const content = String(m.content || "");
    if (m.role !== "assistant" || m.status !== "interrupted") return content;
    // Stop appends this marker to the stored transcript, outside the assistant's reply.
    return content.replace(/(^|\n\n)\*\[Turn stopped by user\]\*$/, "");
  }

  function isHiddenTimelineMessage(m, threadRole, threadLookup) {
    if (isHiddenApprovalWakeupMsg(m)) return true;
    return m.role === "assistant" && m.status === "interrupted" &&
      !visibleMessageContent(m).trim() && !m.attachments?.length && !messageApprovals(m).length &&
      (threadRole !== "coordinator" ||
        !extractDispatchedThreads(m, threadLookup || getThreadLookup(), m.thread_id).length);
  }

  function visibleTimelineMessages(messages, threadRole, boundaryId, threadLookup = getThreadLookup()) {
    const visible = [];
    let start = -1;
    let seenBoundary = false;
    for (const m of messages) {
      if (m.id === boundaryId) seenBoundary = true;
      if (isHiddenTimelineMessage(m, threadRole, threadLookup)) continue;
      if (seenBoundary && start < 0) start = visible.length;
      visible.push(m);
    }
    return { visible, start };
  }

  function isBackgroundActivityMsg(m, ctx) {
    return m.role === "worker_report" || isIntermediateCheckin(m, ctx);
  }

  function timelineMessageContext(messages, index, threadRole) {
    return {
      threadRole,
      prevRole: messages[index - 1]?.role,
      isLast: index === messages.length - 1,
    };
  }

  function groupTimelineItems(msgs, threadRole, dividerMessageId, threadLookup) {
    const { visible, start } = visibleTimelineMessages(msgs, threadRole, dividerMessageId, threadLookup);
    const out = [];
    let bgRun = [];

    const flushBg = () => {
      if (!bgRun.length) return;
      if (bgRun.length >= 2) {
        out.push({ kind: "bg_group", items: bgRun });
      } else {
        out.push({ kind: "msg", item: bgRun[0] });
      }
      bgRun = [];
    };

    for (let i = 0; i < visible.length; i++) {
      const m = visible[i];
      if (i === start) {
        flushBg();
        out.push({ kind: "unread_divider", beforeMessageId: m.id });
      }
      const ctx = timelineMessageContext(visible, i, threadRole);
      if (isBackgroundActivityMsg(m, ctx)) {
        if (bgRun.length && typeof localDateKey === "function") {
          const prevDay = localDateKey(bgRun[bgRun.length - 1].m.created_at);
          const currDay = localDateKey(m.created_at);
          if (prevDay && currDay && prevDay !== currDay) flushBg();
        }
        bgRun.push({ m, ctx });
      } else {
        flushBg();
        out.push({ kind: "msg", item: { m, ctx } });
      }
    }
    flushBg();
    return out;
  }

  function buildBackgroundGroupElement(pane, items, openActivity) {
    const wrap = document.createElement("div");
    wrap.className = "bg-group-wrap";
    wrap.dataset.bgGroupIds = items.map(({ m }) => m.id).join(",");

    let reports = 0;
    let doneCnt = 0;
    let errCnt = 0;
    let checkins = 0;
    for (const { m } of items) {
      if (m.role === "worker_report") {
        reports++;
        const rep = parseWorkerReport(m.content);
        if (rep.status === "error") errCnt++;
        else if (rep.status === "done") doneCnt++;
      } else {
        checkins++;
      }
    }

    const parts = [];
    if (reports) {
      const sub = [];
      if (doneCnt) sub.push(tr("msg.doneCount", { n: doneCnt }));
      if (errCnt) {
        sub.push(tr(errCnt > 1 ? "msg.errCountMany" : "msg.errCountOne", { n: errCnt }));
      }
      const repText = tr(reports === 1 ? "msg.workerUpdatesOne" : "msg.workerUpdatesMany", {
        n: reports,
      });
      parts.push(`${repText}${sub.length ? ` (${sub.join(", ")})` : ""}`);
    }
    if (checkins) {
      parts.push(tr(checkins === 1 ? "msg.checkinsOne" : "msg.checkinsMany", { n: checkins }));
    }

    const firstTime = shortTime(items[0].m.created_at);
    const lastTime = shortTime(items[items.length - 1].m.created_at);
    const timeRange = firstTime && lastTime && firstTime !== lastTime ? `${firstTime} – ${lastTime}` : lastTime;
    const dotCls = errCnt > 0 && doneCnt === 0 ? "error" : "done";

    const fold = document.createElement("details");
    fold.className = "bg-group-fold";
    if (pane.messageSearch?.threadId === pane.activeThreadId &&
        items.some(({ m }) => m.id === pane.messageSearch?.id)) {
      fold.open = true;
    }
    fold.innerHTML = `
      <summary>
        <span class="fold-caret">${CHEVRON_SVG}</span>
        <span class="status-dot ${dotCls}"></span>
        <span class="event-fold-label">${escHtml(tr("msg.bgActivity"))}</span>
        <span class="event-fold-preview">${escHtml(parts.join(" · "))}</span>
        ${timeRange ? `<span class="event-fold-time">${escHtml(timeRange)}</span>` : ""}
      </summary>
      <div class="bg-group-body"></div>
    `;
    const body = fold.querySelector(".bg-group-body");
    const populate = () => {
      if (body.dataset.populated) return;
      body.dataset.populated = "1";
      for (const { m, ctx } of items) {
        body.appendChild(renderMessageElement(pane, m, { ...ctx, activityOpen: openActivity.has(m.id) }));
      }
    };
    if (fold.open) populate();
    fold.addEventListener("toggle", () => {
      if (fold.open) populate();
    });

    wrap.appendChild(fold);
    return wrap;
  }

  function activeConversationMessages(pane) {
    const msgs = state.messagesByThread[pane.activeThreadId] || [];
    if (!pane.cachedMessages) return msgs;
    const display = new Map(pane.cachedMessages.map((m) => [m.id, m]));
    for (const m of msgs) {
      const preview = display.get(m.id);
      display.set(m.id, preview && m[LIVE_DELTA_ONLY]
        ? {
            ...m,
            content: preview.content,
            tool_calls: m.tool_calls.length ? m.tool_calls : preview.tool_calls,
            work_trace: m.work_trace?.length ? m.work_trace : preview.work_trace,
          }
        : m);
    }
    return Array.from(display.values());
  }

  function isUnreadMessage(message) {
    return message.role !== "user" && message.role !== "peer_audit" && message.status !== "streaming";
  }

  function firstUnreadMessage(thread, messages) {
    const marker = thread?.last_read_message_id;
    if (thread?.status === "resolved" || typeof marker !== "string") return null;
    if (!marker) {
      // Manual unread before the first message also stores an empty ID.
      if (thread.read_watermark_set) return messages[0] || null;
      // Older databases have a badge count but no message boundary.
      if (!thread.unread_count) return null;
      const unread = messages.filter(isUnreadMessage);
      return (unread.length < thread.unread_count
        ? messages[0]
        : unread[unread.length - thread.unread_count]) || null;
    }
    const index = messages.findIndex((message) => message.id === marker);
    if (index < 0 && !thread.unread_count) return null;
    return messages[index + 1] || null;
  }

  function shouldShowReadDivider(divider, messages, threadRole, threadLookup) {
    const { visible: visibleMsgs, start } = visibleTimelineMessages(messages, threadRole, divider.messageId, threadLookup);
    if (start < 0) return false;
    if (divider.manual || divider.hold) return true;
    let visible = 0;
    for (let i = start; i < visibleMsgs.length; i++) {
      const message = visibleMsgs[i];
      // Internal reports and folded check-ins do not add conversation messages.
      if (isBackgroundActivityMsg(message, timelineMessageContext(visibleMsgs, i, threadRole))) continue;
      if (!String(message.content || "").trim() && !message.attachments?.length &&
          !hasWorkTrace(message) && !messageApprovals(message).length &&
          message.status !== "interrupted") continue;
      if (++visible === 3) return true;
    }
    return false;
  }

  function applyThreadRead(data) {
    const idx = state.threads.findIndex((thread) => thread.id === data.thread_id);
    if (idx < 0) return;
    const thread = state.threads[idx];
    const { last_read_message_id, unread_count } = data;
    const read_watermark_manual = Boolean(data.read_watermark_manual);
    if (thread.last_read_message_id === last_read_message_id && thread.unread_count === unread_count &&
        thread.read_watermark_set && Boolean(thread.read_watermark_manual) === read_watermark_manual) return;
    state.threads[idx] = { ...thread, last_read_message_id, unread_count, read_watermark_set: true, read_watermark_manual };
    syncActiveProjectSnapshot();
    advanceSuppressedReadDivider(state.threads[idx], state.messagesByThread[thread.id]);
    renderSidebarThreads();
  }

  function advanceSuppressedReadDivider(thread, messages) {
    const divider = state.readDividerByThread[thread.id];
    if (!divider || divider.manual || divider.hold || divider.shown || !messages) return;
    const start = messages.findIndex((message) => message.id === divider.messageId);
    const marker = messages.findIndex((message) => message.id === thread.last_read_message_id);
    if (start < 0 || marker < start) return;
    // Keep the first remaining unread message after a read from this or another client.
    if (messages[marker + 1]) divider.messageId = messages[marker + 1].id;
    else delete state.readDividerByThread[thread.id];
  }

  async function requestThreadRead(threadId, messageId, force = false) {
    const pending = state.readRequests.get(threadId);
    if (pending && !force && !pending.force && pending.messageId === messageId) {
      return pending.promise;
    }
    const request = { messageId, force };
    const send = async () => {
      if (pending) await pending.promise.catch(() => {});
      const threadAtRequest = state.threads.find((thread) => thread.id === threadId);
      const { thread } = await apiJson(`/api/threads/${threadId}/read`, {
        method: "POST",
        body: JSON.stringify({ message_id: messageId, force }),
        keepalive: true,
      });
      if (state.threads.find((current) => current.id === threadId) === threadAtRequest) {
        applyThreadRead({ ...thread, thread_id: threadId });
      }
    };
    request.promise = send().finally(() => {
      if (state.readRequests.get(threadId) === request) state.readRequests.delete(threadId);
    });
    state.readRequests.set(threadId, request);
    return request.promise;
  }

  function markVisibleThreadRead(pane, { dismiss = false } = {}) {
    const thread = getActiveThread(pane);
    if (!isPaneVisible(pane) || !pane.readVisit?.ready || document.visibilityState !== "visible" ||
        typeof thread?.last_read_message_id !== "string" || thread.status === "resolved") return;
    const divider = state.readDividerByThread[thread.id];
    if (!dismiss && (divider?.hold || pane.pendingMessageSend?.historyBeforeSend)) return;
    const messages = state.messagesByThread[thread.id] || [];
    const latest = messages.findLast((message) => message.status !== "streaming" && !message._optimistic);
    if (!latest || (thread.last_read_message_id === latest.id && !thread.unread_count)) return;
    if (!dismiss && !isAtReadBoundary(pane, latest.id)) return;
    requestThreadRead(thread.id, latest.id).catch(() => {
      if (dismiss) toast(tr("read.updateFailed"));
    });
  }

  function prefersReducedMotion() {
    return typeof window !== "undefined" &&
      typeof window.matchMedia === "function" &&
      window.matchMedia("(prefers-reduced-motion: reduce)").matches;
  }

  function replaceDomChild(parent, oldNode, newNode) {
    if (typeof oldNode.replaceWith === "function") {
      oldNode.replaceWith(newNode);
    } else if (typeof parent.replaceChild === "function") {
      parent.replaceChild(newNode, oldNode);
    } else {
      parent.insertBefore(newNode, oldNode);
      oldNode.remove?.();
    }
  }

  function clearMessageJump(pane) {
    if (pane.messageJumpTimer) {
      clearTimeout(pane.messageJumpTimer);
      pane.messageJumpTimer = null;
    }
    pane.messageJumpTarget = null;
    pane.messageJumpKind = "bottom";
  }

  function finalizeMessageJump(pane, box) {
    const kind = pane.messageJumpKind;
    clearMessageJump(pane);
    if (kind === "divider") {
      const divider = box.querySelector(".unread-divider");
      if (divider) {
        box.scrollTop += divider.getBoundingClientRect().top - box.getBoundingClientRect().top - 24;
      }
      pane.lastMessageScrollTop = box.scrollTop;
      pane.stickToBottom = messageBottomGap(box) <= 1;
      updateScrollBottomButton(pane, box);
      if (pane.stickToBottom) markVisibleThreadRead(pane);
      return;
    }
    if (pane.stickToBottom) {
      syncMessageBottom(pane, box);
      markVisibleThreadRead(pane);
    } else {
      updateScrollBottomButton(pane, box);
    }
  }

  function scheduleMessageJumpSettle(pane, box, delayMs = 420) {
    if (pane.messageJumpTimer) clearTimeout(pane.messageJumpTimer);
    pane.messageJumpTimer = setTimeout(() => {
      pane.messageJumpTimer = null;
      if (pane.messageJumpTarget === null || !isPaneVisible(pane)) return;
      const maxTop = maxMessageScrollTop(box);
      const target = Math.min(pane.messageJumpTarget, maxTop);
      if (Math.abs(box.scrollTop - pane.lastMessageScrollTop) > 1 && box.scrollTop < target - 1) {
        pane.lastMessageScrollTop = box.scrollTop;
        scheduleMessageJumpSettle(pane, box, 180);
        return;
      }
      finalizeMessageJump(pane, box);
    }, delayMs);
  }

  function smoothScrollToTarget(pane, box, targetTop, kind = "bottom") {
    const maxTop = maxMessageScrollTop(box);
    const clamped = Math.max(0, Math.min(maxTop, targetTop));
    if (clamped <= box.scrollTop + 1 || prefersReducedMotion() || typeof box.scrollTo !== "function") {
      clearMessageJump(pane);
      if (kind === "divider") {
        box.scrollTop = clamped;
        pane.lastMessageScrollTop = box.scrollTop;
        pane.stickToBottom = messageBottomGap(box) <= 1;
        updateScrollBottomButton(pane, box);
      } else {
        pane.stickToBottom = true;
        syncMessageBottom(pane, box, true);
      }
      return false;
    }
    pane.messageScrollInputUntil = 0;
    pane.lastMessageScrollTop = box.scrollTop;
    pane.messageJumpTarget = clamped;
    pane.messageJumpKind = kind;
    pane.stickToBottom = kind === "bottom";
    box.scrollTo({ top: clamped, behavior: "smooth" });
    updateScrollBottomButton(pane, box);
    scheduleMessageJumpSettle(pane, box, 420);
    return true;
  }

  function leaveReadVisit(pane) {
    markVisibleThreadRead(pane);
    delete state.readDividerByThread[pane.activeThreadId];
    pane.readVisit = { ready: false };
    pane.pendingMessageSend = null;
    pane.messageScrollInputUntil = 0;
    clearMessageJump(pane);
  }

  async function markUnreadFromMessage(pane, messageId) {
    const thread = getActiveThread(pane);
    const visit = pane.readVisit;
    if (!visit.ready || typeof thread?.last_read_message_id !== "string" ||
        thread.status === "resolved") return;
    const messages = state.messagesByThread[thread.id] || [];
    const index = messages.findIndex((message) => message.id === messageId);
    if (index < 0) return;
    pane.pendingMessageSend = null;
    const divider = { messageId, hold: true, manual: true };
    const previous = state.readDividerByThread[thread.id];
    state.readDividerByThread[thread.id] = divider;
    renderMessages(pane);
    try {
      const previousMessageId = messages[index - 1]?.id || visit.previousMessageId || "";
      await requestThreadRead(thread.id, previousMessageId, true);
    } catch {
      if (pane.readVisit === visit && state.readDividerByThread[thread.id] === divider) {
        state.readDividerByThread[thread.id] = previous;
        renderMessages(pane);
      }
      toast(tr("read.updateFailed"));
    }
  }

  function buildUnreadDivider(pane, beforeMessageId) {
    const wrap = document.createElement("div");
    wrap.className = "unread-divider";
    wrap.dataset.beforeMessage = beforeMessageId;
    wrap.innerHTML = `
      <span class="unread-divider-pill">
        <span>${escHtml(tr("read.divider"))}</span>
        <button type="button" title="${escHtml(tr("read.dismiss"))}" aria-label="${escHtml(tr("read.dismiss"))}">${CLOSE_SVG}</button>
      </span>`;
    wrap.querySelector("button").addEventListener("click", () => dismissReadDivider(pane));
    return wrap;
  }

  function dismissReadDivider(pane) {
    if (state.readDividerByThread[pane.activeThreadId]) {
      delete state.readDividerByThread[pane.activeThreadId];
      renderMessages(pane);
    }
    markVisibleThreadRead(pane, { dismiss: true });
  }

  function landAtReadDivider(pane, box, { smooth = false } = {}) {
    const divider = box.querySelector(".unread-divider");
    if (!divider) return false;
    const targetTop = Math.max(
      0,
      Math.min(
        maxMessageScrollTop(box),
        box.scrollTop + divider.getBoundingClientRect().top - box.getBoundingClientRect().top - 24
      )
    );
    if (smooth && targetTop > box.scrollTop + 1 && !prefersReducedMotion() && typeof box.scrollTo === "function") {
      smoothScrollToTarget(pane, box, targetTop, "divider");
      return true;
    }
    clearMessageJump(pane);
    box.scrollTop = targetTop;
    pane.lastMessageScrollTop = box.scrollTop;
    pane.stickToBottom = messageBottomGap(box) <= 1;
    updateScrollBottomButton(pane, box);
    return true;
  }

  function isAtMessageBottom(gap) {
    return gap <= 32;
  }

  function maxMessageScrollTop(box) {
    return Math.max(0, box.scrollHeight - box.clientHeight);
  }

  function messageBottomGap(box) {
    return maxMessageScrollTop(box) - box.scrollTop;
  }

  function isAtReadBoundary(pane, messageId) {
    const box = pane.el("messages-container");
    const plan = pane.el("worker-plan");
    if (!plan || plan.classList.contains("hidden")) return messageBottomGap(box) <= 1;
    // An inline plan can extend past the last reply by more than a screen.
    const messages = state.messagesByThread[pane.activeThreadId] || [];
    const target = messages.find((m) => m.id === messageId);
    const threadRole = getActiveThread(pane)?.role;
    const threadLookup = getThreadLookup();
    const lookupId = target && isHiddenTimelineMessage(target, threadRole, threadLookup)
      ? messages.findLast((m) => m.status !== "streaming" && !m._optimistic &&
          !isHiddenTimelineMessage(m, threadRole, threadLookup))?.id
      : messageId;
    if (!lookupId) return messageBottomGap(box) <= 1;
    const row = box.querySelector(`[data-msg-id="${CSS.escape(lookupId)}"]`);
    const item = row?.getClientRects().length ? row : row?.closest(".bg-group-wrap");
    if (!item) return false;
    const { bottom } = item.getBoundingClientRect();
    const viewport = box.getBoundingClientRect();
    return bottom > viewport.top && bottom <= viewport.bottom + 1;
  }

  function updateScrollBottomButton(pane, box, instant = false) {
    if (!isPaneVisible(pane)) return;
    const threshold = state.readDividerByThread[pane.activeThreadId]?.shown ? 1 : 160;
    const show = pane.activeThreadId && !pane.stickToBottom && messageBottomGap(box) > threshold;
    const btn = pane.el("btn-scroll-bottom");
    btn.classList.toggle("instant-hide", !show && Boolean(instant));
    btn.classList.toggle("hidden", !show);
  }

  function syncMessageScrollState(pane, box, atBottom = isAtMessageBottom(messageBottomGap(box))) {
    pane.lastMessageScrollTop = box.scrollTop;
    pane.stickToBottom = atBottom;
    if (!pane.stickToBottom) pane.pendingMessageSend = null;
    updateScrollBottomButton(pane, box);
  }

  function preservePeerMediaPosition(pane, box) {
    const pending = pane.pendingPeerMedia;
    if (!pending) return;
    const header = $(pending.authorId);
    if (!header || !pane.stickToBottom || pane.pendingMessageSend || pane.messageJumpTarget !== null) {
      pane.pendingPeerMedia = null;
      return;
    }
    // Image metadata can resize the row before load fires. Other transcript
    // changes (including a new message) should keep their normal bottom-follow.
    let resized = false;
    let growthAboveHeader = 0;
    for (const [id, oldHeight] of pending.sizes) {
      const body = $(id);
      if (body && !body.hidden) {
        const height = body.offsetHeight;
        if (height !== oldHeight) {
          resized = true;
          if (body.compareDocumentPosition(header) & Node.DOCUMENT_POSITION_FOLLOWING) {
            growthAboveHeader += height - oldHeight;
          }
        }
        if (hasPendingImages(body)) {
          pending.sizes.set(id, height);
          continue;
        }
      }
      pending.sizes.delete(id);
    }
    if (resized) {
      box.scrollTop += growthAboveHeader;
      pane.lastMessageScrollTop = box.scrollTop;
      pane.stickToBottom = messageBottomGap(box) <= 1;
    }
    if (!pane.stickToBottom || !pending.sizes.size) pane.pendingPeerMedia = null;
  }

  function syncMessageBottom(pane, box, instantHide = false) {
    if (!isPaneVisible(pane)) return;
    preservePeerMediaPosition(pane, box);
    if (pane.stickToBottom && pane.messageJumpTarget === null) {
      box.scrollTop = box.scrollHeight;
      pane.lastMessageScrollTop = box.scrollTop;
    } else if (pane.stickToBottom && pane.messageJumpKind === "bottom" && pane.messageJumpTarget !== null) {
      const maxTop = maxMessageScrollTop(box);
      if (maxTop > pane.messageJumpTarget + 1) {
        pane.messageJumpTarget = maxTop;
        if (typeof box.scrollTo === "function" && !prefersReducedMotion()) {
          box.scrollTo({ top: maxTop, behavior: "smooth" });
          scheduleMessageJumpSettle(pane, box, 420);
        } else {
          clearMessageJump(pane);
          box.scrollTop = box.scrollHeight;
          pane.lastMessageScrollTop = box.scrollTop;
          markVisibleThreadRead(pane);
        }
      }
    } else if (!pane.stickToBottom) {
      pane.lastMessageScrollTop = Math.min(pane.lastMessageScrollTop, maxMessageScrollTop(box));
    }
    updateScrollBottomButton(pane, box, instantHide);
  }

  function getThreadHistoryState(threadId) {
    if (!threadId) return null;
    if (!state.historyByThread[threadId]) {
      state.historyByThread[threadId] = {
        hasMore: false,
        previousMessageId: "",
        loading: false,
        error: false,
        seq: 0,
      };
    }
    return state.historyByThread[threadId];
  }

  function hasActiveSearchEarlierContext(pane, threadId = pane?.activeThreadId) {
    if (!pane || !threadId || pane.messageSearch?.threadId !== threadId || !pane.messageSearch.earlier?.length) {
      return false;
    }
    const msgs = activeConversationMessages(pane);
    const recentIDs = new Set(msgs.map((m) => m.id));
    return pane.messageSearch.earlier.some((m) => !recentIDs.has(m.id));
  }

  function syncHistoryLoader(pane, { preserveScroll = true } = {}) {
    const loader = pane?.el?.("messages-history-loader");
    const btn = pane?.el?.("btn-load-earlier");
    if (!loader || !btn) return;
    const threadId = pane.activeThreadId;
    const history = threadId ? state.historyByThread[threadId] : null;
    const loaded = Boolean(threadId && state.loadedThreads.has(threadId));
    const msgs = threadId ? activeConversationMessages(pane) : [];
    const hasMore = loaded
      ? Boolean(history?.hasMore)
      : Boolean(pane.cachedMessages !== null && pane.cachedHasMore);
    const show = Boolean(
      threadId &&
      msgs.length > 0 &&
      hasMore &&
      !hasActiveSearchEarlierContext(pane, threadId)
    );
    const mode = !show ? "hidden" : (history?.loading ? "loading" : (history?.error ? "error" : "idle"));
    const lang = i18n?.getLang() || "";
    const stateKey = `${mode}:${lang}`;
    if (loader.dataset?.loaderState === stateKey && loader.classList.contains("hidden") === !show) {
      return;
    }
    const box = pane.el("messages-container");
    const visibilityChanging = loader.classList.contains("hidden") !== !show;
    const shouldPreserve = Boolean(preserveScroll && visibilityChanging && box && isPaneVisible(pane) && !pane.stickToBottom);
    const position = shouldPreserve ? captureConversationPosition(pane, box) : null;
    if (loader.dataset) loader.dataset.loaderState = stateKey;
    loader.classList.toggle("hidden", !show);
    if (!show) {
      btn.disabled = false;
      btn.removeAttribute("aria-busy");
      btn.classList.remove("is-loading", "is-error");
      if (position) restoreConversationPosition(pane, box, position);
      return;
    }
    if (mode === "loading") {
      btn.disabled = true;
      btn.setAttribute("aria-busy", "true");
      btn.classList.add("is-loading");
      btn.classList.remove("is-error");
      btn.innerHTML = `${HISTORY_SPINNER_SVG}<span>${escHtml(tr("history.loadingEarlier"))}</span>`;
    } else if (mode === "error") {
      btn.disabled = false;
      btn.removeAttribute("aria-busy");
      btn.classList.remove("is-loading");
      btn.classList.add("is-error");
      btn.innerHTML = `${REOPEN_SVG}<span>${escHtml(tr("history.loadFailed"))}</span>`;
    } else {
      btn.disabled = false;
      btn.removeAttribute("aria-busy");
      btn.classList.remove("is-loading", "is-error");
      btn.innerHTML = `${HISTORY_UP_SVG}<span>${escHtml(tr("history.loadEarlier"))}</span>`;
    }
    if (position) restoreConversationPosition(pane, box, position);
  }

  function syncHistoryLoaderForThread(threadId, options = {}) {
    const pane = paneForThread(threadId);
    if (pane) syncHistoryLoader(pane, options);
  }

  function maybeAutoLoadOlderMessages(pane) {
    const threadId = pane?.activeThreadId;
    if (!threadId || !isPaneVisible(pane)) return false;
    if (pane.messageJumpTarget !== null || pane.pendingMessageSend) return false;
    if (hasActiveSearchEarlierContext(pane, threadId)) return false;
    if (!state.loadedThreads.has(threadId)) {
      if (pane.cachedMessages !== null) {
        pane.pendingOlderAutoLoad = true;
      }
      return false;
    }
    const history = state.historyByThread[threadId];
    if (!history || !history.hasMore || history.loading || history.error) return false;
    void loadOlderMessages(pane, { fromScroll: true });
    return true;
  }

  async function loadOlderMessages(pane, { fromScroll = false } = {}) {
    const threadId = pane?.activeThreadId;
    if (!threadId) return false;
    if (!state.loadedThreads.has(threadId)) {
      if (pane.cachedMessages !== null) {
        pane.pendingOlderAutoLoad = true;
      }
      return false;
    }
    if (hasActiveSearchEarlierContext(pane, threadId)) return false;
    const history = getThreadHistoryState(threadId);
    if (!history || !history.hasMore || history.loading) return false;
    if (fromScroll && history.error) return false;
    const currentMsgs = state.messagesByThread[threadId] || [];
    const oldestServerMsg = currentMsgs.find((m) => !m._optimistic && m.id);
    if (!oldestServerMsg) {
      history.hasMore = false;
      history.previousMessageId = "";
      syncHistoryLoaderForThread(threadId);
      return false;
    }
    const beforeId = oldestServerMsg.id;
    history.loading = true;
    history.error = false;
    const reqSeq = ++history.seq;
    if (!fromScroll) {
      pane.stickToBottom = false;
      pane.pendingMessageSend = null;
      clearMessageJump(pane);
    }
    syncHistoryLoaderForThread(threadId);
    try {
      const query = new URLSearchParams({
        before: beforeId,
        limit: String(OLDER_MESSAGES_PAGE_LIMIT),
      });
      const res = await apiJson(`/api/threads/${threadId}/messages?${query}`);
      if (state.historyByThread[threadId] !== history || history.seq !== reqSeq || !state.loadedThreads.has(threadId)) {
        return false;
      }
      const latestMsgs = state.messagesByThread[threadId] || [];
      const currentOldest = latestMsgs.find((m) => !m._optimistic && m.id);
      if (!currentOldest || currentOldest.id !== beforeId) {
        history.loading = false;
        syncHistoryLoaderForThread(threadId);
        return false;
      }
      const existingIds = new Set(latestMsgs.map((m) => m.id));
      const olderMsgs = (res.messages || [])
        .filter((m) => m?.id && !existingIds.has(m.id))
        .map((msg) => {
          if (msg.reply_to) return msg;
          const localReply = localReplyToByMsgId.get(msg.id);
          return localReply ? { ...msg, reply_to: localReply } : msg;
        });
      const nextHasMore = olderMsgs.length > 0
        ? (typeof res.has_more === "boolean" ? res.has_more : Boolean(res.previous_message_id))
        : false;
      const nextPrevId = nextHasMore && typeof res.previous_message_id === "string"
        ? res.previous_message_id
        : "";
      history.loading = false;
      history.error = false;
      history.hasMore = nextHasMore;
      history.previousMessageId = nextPrevId;
      if (olderMsgs.length) {
        state.messagesByThread[threadId] = [...olderMsgs, ...latestMsgs];
      }
      const activePane = paneForThread(threadId);
      if (activePane) {
        if (activePane.readVisit?.ready) {
          activePane.readVisit.previousMessageId = nextPrevId;
        }
        if (olderMsgs.length) {
          renderMessages(activePane, true, { preserveHeightDelta: true });
        } else {
          syncHistoryLoader(activePane);
        }
      }
      return true;
    } catch {
      if (state.historyByThread[threadId] === history && history.seq === reqSeq) {
        history.loading = false;
        history.error = true;
        syncHistoryLoaderForThread(threadId);
      }
      return false;
    }
  }

  function handleMessageScroll(pane, box, fromScrollEvent = false) {
    if (!isPaneVisible(pane)) return;
    const top = box.scrollTop;
    const previousTop = pane.lastMessageScrollTop;
    if (top === previousTop && pane.messageJumpTarget === null) return;
    const maxTop = maxMessageScrollTop(box);
    pane.lastMessageScrollTop = top;
    if (pane.messageJumpTarget !== null && top >= Math.min(previousTop, maxTop)) {
      // Smooth scrolling emits intermediate positions far from the bottom.
      if (top >= Math.min(pane.messageJumpTarget, maxTop) - 1) {
        finalizeMessageJump(pane, box);
      } else if (fromScrollEvent) {
        scheduleMessageJumpSettle(pane, box, 220);
      }
      return;
    }
    // Layout can move scrollTop without user input, including when the
    // scrollport briefly grows and then returns to its previous size.
    const recentInput = pane.messageScrollInputUntil && performance.now() < pane.messageScrollInputUntil;
    const upwardToTop = Boolean(
      fromScrollEvent &&
      top < Math.min(previousTop, maxTop) &&
      top <= OLDER_LOAD_THRESHOLD_PX &&
      messageBottomGap(box) > 32 &&
      !pane.pendingMessageSend
    );
    if (top !== Math.min(previousTop, maxTop) &&
        (recentInput || upwardToTop || (!pane.stickToBottom && !pane.pendingMessageSend))) {
      clearMessageJump(pane);
      pane.stickToBottom = isAtMessageBottom(messageBottomGap(box));
      if (!pane.stickToBottom) pane.pendingMessageSend = null;
      if (fromScrollEvent) {
        if (recentInput) pane.pendingPeerMedia = null;
        const divider = state.readDividerByThread[pane.activeThreadId];
        if (divider) divider.hold = false;
        markVisibleThreadRead(pane);
      }
    }
    updateScrollBottomButton(pane, box);
    if (fromScrollEvent && pane.activeThreadId) {
      const history = state.historyByThread[pane.activeThreadId];
      if (history?.error && top > OLDER_LOAD_THRESHOLD_PX * 2) {
        history.error = false;
        syncHistoryLoader(pane, { preserveScroll: false });
      }
      if (maxTop > 0 && top <= OLDER_LOAD_THRESHOLD_PX &&
          (top < previousTop || !pane.stickToBottom)) {
        maybeAutoLoadOlderMessages(pane);
      }
    }
  }

  function jumpToMessageBottom(pane, box, smooth = false) {
    pane.pendingPeerMedia = null;
    pane.stickToBottom = true;
    pane.messageScrollInputUntil = 0;
    clearMessageJump(pane);
    if (smooth && !prefersReducedMotion() && typeof box.scrollTo === "function") {
      const target = maxMessageScrollTop(box);
      if (target > box.scrollTop + 1) {
        pane.lastMessageScrollTop = box.scrollTop;
        pane.messageJumpTarget = target;
        pane.messageJumpKind = "bottom";
        box.scrollTo({ top: target, behavior: "smooth" });
        updateScrollBottomButton(pane, box, false);
        scheduleMessageJumpSettle(pane, box, 420);
        return;
      }
    }
    syncMessageBottom(pane, box, !smooth);
  }

  function captureConversationPosition(pane, box, { onlyPlan = false, preserveHeightDelta = false } = {}) {
    if (!isPaneVisible(pane)) return null;
    handleMessageScroll(pane, box);
    if (pane.stickToBottom) return null;
    const viewport = box.getBoundingClientRect();
    if (onlyPlan) {
      const plan = pane.el("worker-plan")?.getBoundingClientRect();
      if (!plan?.height || plan.top > viewport.top) return null;
    }
    const position = { top: box.scrollTop, scrollHeight: box.scrollHeight, preserveHeightDelta };
    const planItems = "#worker-plan-trigger, #worker-plan[open] [data-plan-step-id]";
    const findAnchor = (selectorList) => {
      for (const row of box.querySelectorAll(selectorList)) {
        const rect = row.getBoundingClientRect();
        if (!rect.height || rect.bottom <= viewport.top || rect.top >= viewport.bottom) continue;
        const { msgId, bgGroupIds, planStepId } = row.dataset;
        if (msgId) position.selector = `[data-msg-id="${CSS.escape(msgId)}"]`;
        else if (bgGroupIds) position.selector = `[data-bg-group-ids="${CSS.escape(bgGroupIds)}"]`;
        else if (planStepId) position.selector = `[data-plan-step-id="${CSS.escape(planStepId)}"]`;
        else position.selector = "#worker-plan-trigger";
        position.offset = rect.top - viewport.top;
        return true;
      }
      return false;
    };
    if (onlyPlan) {
      findAnchor(planItems);
    } else if (!findAnchor(`[data-msg-id], ${planItems}`)) {
      findAnchor(".bg-group-wrap[data-bg-group-ids]");
    }
    return position;
  }

  function restoreConversationPosition(pane, box, position) {
    if (!isPaneVisible(pane)) return;
    if (position) {
      const row = position.selector && box.querySelector(position.selector);
      let top;
      if (row?.getClientRects?.().length) {
        top = box.scrollTop + row.getBoundingClientRect().top - box.getBoundingClientRect().top - position.offset;
      } else if (position.preserveHeightDelta && Number.isFinite(position.scrollHeight)) {
        top = Math.max(0, position.top + (box.scrollHeight - position.scrollHeight));
      } else {
        top = position.top;
      }
      if (box.scrollTop !== top) box.scrollTop = top;
      pane.lastMessageScrollTop = box.scrollTop;
    }
    syncMessageBottom(pane, box);
  }

  function hashText(text) {
    let h = 2166136261;
    const s = String(text || "");
    for (let i = 0; i < s.length; i++) {
      h ^= s.charCodeAt(i);
      h = Math.imul(h, 16777619);
    }
    return h >>> 0;
  }

  function messagesRenderSignature(pane, threadId, msgs) {
    const t = state.threads.find((item) => item.id === threadId);
    const boundary = state.readDividerByThread[threadId];
    const search = pane.messageSearch?.threadId === threadId ? pane.messageSearch : null;
    const approvals = approvalsByThread.get(threadId);
    const approvalSig = approvals
      ? [...approvals.values()]
          .filter((a) => !isSilentPolicyApproval(a))
          .map((a) => `${a.id}:${a.decision || ""}:${a.decision_source || ""}:${a.updated_at || ""}`)
          .sort().join(",")
      : "";
    const msgSig = (msgs || []).map((m) => {
      const rt = m.reply_to || localReplyToByMsgId.get(m.id);
      return [
        m.id,
        m.role,
        m.status,
        m._optimistic ? 1 : 0,
        m.peer ? hashText(JSON.stringify(m.peer)) : 0,
        (m.content || "").length,
        hashText(m.content),
        toolCallsCount(m),
        m.tool_calls_omitted ? 1 : 0,
        Array.isArray(m.work_trace) ? m.work_trace.length : 0,
        Array.isArray(m.work_trace) && m.work_trace.length ? hashText(JSON.stringify(m.work_trace)) : 0,
        Number(m.worked_ms) || 0,
        Array.isArray(m.dispatched_threads)
          ? m.dispatched_threads.map((d) => d?.id || d?.thread_id || "").join(",")
          : "",
        Array.isArray(m.attachments) && m.attachments.length
          ? m.attachments.map((a) => `${a.id}:${a.filename || ""}:${a.size_bytes || 0}:${a.is_image ? 1 : 0}:${a.mime_type || ""}`).join(",")
          : "",
        (m.thinking || "").length,
        m.hidden_context || m.has_hidden_context ? 1 : 0,
        rt ? `${rt.message_id}:${rt.block_index ?? ""}:${hashText(rt.excerpt || "")}` : "",
        m.created_at || "",
        m.updated_at || "",
      ].join(":");
    }).join("|");
    return JSON.stringify([
      threadId || "",
      t?.role || "",
      t?.status || "",
      t?.last_read_message_id ?? null,
      t ? Boolean(t.read_watermark_set) : null,
      boundary ? `${boundary.messageId}:${boundary.manual ? 1 : 0}` : "",
      search ? `${search.id}:${search.highlight ? 1 : 0}:${search.earlier?.length || 0}` : "",
      i18n?.getLang() || "",
      localDateKey(Date.now()),
      state.approvalDecisions ? 1 : 0,
      approvalSig,
      msgSig,
    ]);
  }

  function dateDividerEntryKey(dateKey, iso) {
    return `date:${dateKey}:${formatDateDividerLabel(iso)}`;
  }

  function unreadDividerEntryKey(beforeMessageId) {
    return `unread:${beforeMessageId}`;
  }

  function messageEntryKey(pane, m, ctx, threadLookup) {
    const rt = normalizeReplyTo(m.reply_to || localReplyToByMsgId.get(m.id));
    const tcs = Array.isArray(m.tool_calls) && m.tool_calls.length
      ? hashText(JSON.stringify(m.tool_calls))
      : 0;
    const wt = Array.isArray(m.work_trace) && m.work_trace.length
      ? `${m.work_trace.length}:${hashText(JSON.stringify(m.work_trace))}`
      : "0";
    const isCoordAsst = ctx.threadRole === "coordinator" && m.role === "assistant";
    const dispatchedIds = isCoordAsst
      ? extractDispatchedThreads(m, threadLookup, pane.activeThreadId).map((d) => d.id).join(",")
      : "";
    const approvals = messageApprovals(m, pane.activeThreadId);
    const approvalKey = approvals.length
      ? `${state.approvalDecisions ? 1 : 0}:${approvals.map((a) => `${a.id}:${a.decision || ""}:${a.decision_source || ""}:${a.updated_at || ""}`).join(",")}`
      : "";
    const atts = Array.isArray(m.attachments) && m.attachments.length
      ? m.attachments.map((a) => `${a.id}:${a.filename || ""}:${a.size_bytes || 0}:${a.is_image ? 1 : 0}:${a.mime_type || ""}`).join(",")
      : "";
    const hiddenCtx = m.hidden_context
      ? `1:${hashText(m.hidden_context)}`
      : (m.has_hidden_context ? "1" : "0");
    return [
      m.id,
      m.role,
      m.status,
      m._optimistic ? 1 : 0,
      m.peer ? hashText(JSON.stringify(m.peer)) : 0,
      m.author_label || "",
      (m.content || "").length,
      hashText(m.content),
      toolCallsCount(m),
      m.tool_calls_omitted ? 1 : 0,
      tcs,
      wt,
      Number(m.worked_ms) || 0,
      dispatchedIds,
      atts,
      (m.thinking || "").length,
      m.thinking ? hashText(m.thinking) : 0,
      hiddenCtx,
      rt ? `${rt.message_id}:${rt.block_index ?? ""}:${rt.author_label || ""}:${hashText(rt.excerpt || "")}` : "",
      m.created_at || "",
      isIntermediateCheckin(m, ctx) ? 1 : 0,
      canMarkMessageUnread(pane, m) ? 1 : 0,
      approvalKey,
    ].join(":");
  }

  function bgGroupEntryKey(pane, items, threadLookup) {
    return `bg:${items.map(({ m, ctx }) => messageEntryKey(pane, m, ctx, threadLookup)).join(";")}`;
  }

  function messagesListScopeKey(pane, threadRole, t) {
    const search = pane.messageSearch?.threadId === pane.activeThreadId ? pane.messageSearch : null;
    return JSON.stringify([
      pane.activeThreadId || "",
      state.activeProjectId || "",
      threadRole || "",
      t?.status === "resolved" ? 1 : 0,
      i18n?.getLang() || "",
      localDateKey(Date.now()),
      search ? `${search.id}:${search.highlight ? 1 : 0}` : "",
    ]);
  }

  function sameTailEntryIdentity(oldEl, nextDesc) {
    if (!oldEl || !nextDesc) return false;
    if (oldEl.classList?.contains("unread-divider") || oldEl.classList?.contains("date-divider")) return false;
    if (nextDesc.kind === "unread_divider" || nextDesc.kind === "date_divider") return false;
    const oldMsgId = oldEl.dataset?.msgId || "";
    if (oldMsgId && nextDesc.msgId && oldMsgId === nextDesc.msgId) return true;
    if (oldEl.dataset?.optimistic === "1" && nextDesc.role === "user") return true;
    if (nextDesc.kind === "bg_group") {
      const oldBgIds = oldEl.dataset?.bgGroupIds || "";
      if (oldBgIds && nextDesc.bgGroupIds && nextDesc.bgGroupIds.startsWith(`${oldBgIds},`)) return true;
      if (oldMsgId && Array.isArray(nextDesc.msgIds) && nextDesc.msgIds[0] === oldMsgId) return true;
    }
    return false;
  }

  function markArrivalEnter(el) {
    if (!el?.classList) return;
    el.classList.add("msg-arrival-enter");
    let cleaned = false;
    const cleanup = () => {
      if (cleaned) return;
      cleaned = true;
      el.classList.remove("msg-arrival-enter");
    };
    el.addEventListener?.("animationend", cleanup, { once: true });
    setTimeout(cleanup, 340);
  }

  function renderMessages(pane, preserveActivity = true, { smoothArrival = false, deferDividerLanding = false, preserveHeightDelta = false } = {}) {
    const box = pane.el("messages-container");
    const list = pane.el("message-list");
    const openActivity = new Set();
    if (preserveActivity) {
      for (const fold of box.querySelectorAll(".activity-fold:not(.is-live)[open]")) {
        const msgId = fold.closest("[data-msg-id]")?.dataset.msgId;
        if (msgId) openActivity.add(msgId);
      }
    }
    const position = captureConversationPosition(pane, box, { preserveHeightDelta });
    const prevScrollTop = box.scrollTop;
    const wasAtBottom = pane.stickToBottom;
    const msgs = activeConversationMessages(pane);
    const t = getActiveThread(pane);
    const threadRole = t?.role || "worker";
    const threadLookup = getThreadLookup();
    const boundary = state.readDividerByThread[pane.activeThreadId];
    if (boundary) boundary.shown = shouldShowReadDivider(boundary, msgs, threadRole, threadLookup);
    const entries = groupTimelineItems(msgs, threadRole, boundary?.shown ? boundary.messageId : undefined, threadLookup);
    let renderedEarlier = [];
    if (pane.messageSearch?.threadId === pane.activeThreadId && pane.messageSearch.earlier.length) {
      const recentIDs = new Set(msgs.map((m) => m.id));
      renderedEarlier = pane.messageSearch.earlier.filter((m) => !recentIDs.has(m.id));
    }
    const earlierEntries = groupTimelineItems(renderedEarlier, threadRole, undefined, threadLookup);
    renderWorkerPlan(pane, t);
    syncHistoryLoader(pane, { preserveScroll: false });
    if (!entries.length && !earlierEntries.length) {
      if (dispatchPopoverState.anchor && pane.root.contains(dispatchPopoverState.anchor)) {
        hideDispatchPlanPopover();
      }
      if (blockMoreMenuState.open && blockMoreMenuState.trigger && pane.root.contains(blockMoreMenuState.trigger)) {
        closeBlockMoreMenu();
      }
      const hint =
        t && t.role === "coordinator"
          ? tr("thread.emptyCoordHint")
          : tr("thread.emptyWorkerHint");
      delete list.dataset.renderScope;
      list.innerHTML = `<div style="max-width:600px;margin:60px auto;text-align:center;color:var(--text-muted)">${escHtml(hint)}</div>`;
      pane.lastRenderedSignature = messagesRenderSignature(pane, pane.activeThreadId, msgs);
      restoreConversationPosition(pane, box, position);
      syncLiveWorkTimers();
      return { incremental: false, appendedCount: 0, prependedCount: 0, patchedTail: false };
    }
    const entryCreatedAt = (entry) => {
      if (!entry) return "";
      if (entry.kind === "bg_group") return entry.items?.[0]?.m?.created_at || "";
      if (entry.kind === "msg") return entry.item?.m?.created_at || "";
      return "";
    };
    const buildPlan = (timelineEntries) => {
      const plan = [];
      let lastDateKey = "";
      for (let i = 0; i < timelineEntries.length; i++) {
        const entry = timelineEntries[i];
        if (entry.kind === "unread_divider") {
          const nextIso = entryCreatedAt(timelineEntries[i + 1]);
          const nextKey = localDateKey(nextIso);
          if (lastDateKey && nextKey && nextKey !== lastDateKey) {
            const key = dateDividerEntryKey(nextKey, nextIso);
            plan.push({
              kind: "date_divider",
              key,
              build: () => {
                const el = buildDateDivider(nextIso, nextKey);
                el.dataset.entryKey = key;
                return el;
              },
            });
            lastDateKey = nextKey;
          }
          const key = unreadDividerEntryKey(entry.beforeMessageId);
          plan.push({
            kind: "unread_divider",
            key,
            beforeMessageId: entry.beforeMessageId,
            build: () => {
              const el = buildUnreadDivider(pane, entry.beforeMessageId);
              el.dataset.entryKey = key;
              return el;
            },
          });
        } else if (entry.kind === "bg_group") {
          const iso = entryCreatedAt(entry);
          const dateKey = localDateKey(iso);
          if (lastDateKey && dateKey && dateKey !== lastDateKey) {
            const key = dateDividerEntryKey(dateKey, iso);
            plan.push({
              kind: "date_divider",
              key,
              build: () => {
                const el = buildDateDivider(iso, dateKey);
                el.dataset.entryKey = key;
                return el;
              },
            });
          }
          if (dateKey) lastDateKey = dateKey;
          const key = bgGroupEntryKey(pane, entry.items, threadLookup);
          const msgIds = entry.items.map(({ m }) => m.id);
          plan.push({
            kind: "bg_group",
            key,
            msgIds,
            bgGroupIds: msgIds.join(","),
            build: () => {
              const el = buildBackgroundGroupElement(pane, entry.items, openActivity);
              el.dataset.entryKey = key;
              return el;
            },
          });
        } else {
          const { m, ctx } = entry.item;
          const dateKey = localDateKey(m.created_at);
          if (lastDateKey && dateKey && dateKey !== lastDateKey) {
            const key = dateDividerEntryKey(dateKey, m.created_at);
            plan.push({
              kind: "date_divider",
              key,
              build: () => {
                const el = buildDateDivider(m.created_at, dateKey);
                el.dataset.entryKey = key;
                return el;
              },
            });
          }
          if (dateKey) lastDateKey = dateKey;
          const key = `msg:${messageEntryKey(pane, m, ctx, threadLookup)}`;
          plan.push({
            kind: "msg",
            key,
            msgId: m.id,
            role: m.role,
            build: () => {
              const el = renderMessageElement(pane, m, { ...ctx, threadLookup, activityOpen: openActivity.has(m.id) });
              el.dataset.entryKey = key;
              return el;
            },
          });
        }
      }
      return plan;
    };

    const nextScope = messagesListScopeKey(pane, threadRole, t);
    const mainPlan = buildPlan(entries);
    const existingChildren = Array.from(list.children || []);
    let didIncremental = false;
    let didTailPatch = false;
    let prependedCount = 0;
    const appendedNodes = [];

    if (!earlierEntries.length && list.dataset.renderScope === nextScope && existingChildren.length > 0 &&
        mainPlan.length >= existingChildren.length) {
      let prefixLen = 0;
      while (prefixLen < existingChildren.length && prefixLen < mainPlan.length) {
        if (existingChildren[prefixLen].dataset?.entryKey !== mainPlan[prefixLen].key) break;
        prefixLen++;
      }
      const existingCount = existingChildren.length;
      const canPureAppend = prefixLen === existingCount;
      const canTailPatch = prefixLen === existingCount - 1 &&
        sameTailEntryIdentity(existingChildren[existingCount - 1], mainPlan[existingCount - 1]);
      const hasDividerMismatch = existingChildren.some(
        (child, idx) => idx >= prefixLen && child.classList?.contains("unread-divider")
      );
      if ((canPureAppend || canTailPatch) && !hasDividerMismatch) {
        didIncremental = true;
        if (canTailPatch) {
          didTailPatch = true;
          const patchedEl = mainPlan[existingCount - 1].build();
          replaceDomChild(list, existingChildren[existingCount - 1], patchedEl);
        }
        if (mainPlan.length > existingCount) {
          const appendFrag = document.createDocumentFragment();
          for (let i = existingCount; i < mainPlan.length; i++) {
            const node = mainPlan[i].build();
            appendedNodes.push(node);
            appendFrag.appendChild(node);
          }
          list.appendChild(appendFrag);
        }
        if (dispatchPopoverState.anchor && pane.root.contains(dispatchPopoverState.anchor) &&
            !list.contains(dispatchPopoverState.anchor)) {
          hideDispatchPlanPopover();
        }
        if (blockMoreMenuState.open && blockMoreMenuState.trigger && pane.root.contains(blockMoreMenuState.trigger) &&
            !list.contains(blockMoreMenuState.trigger)) {
          closeBlockMoreMenu();
        }
      } else if (mainPlan.length > existingCount) {
        // Incremental head-prepend for older history pages: keep matching trailing DOM nodes alive.
        let suffixLen = 0;
        while (
          suffixLen < existingCount &&
          suffixLen < mainPlan.length &&
          existingChildren[existingCount - 1 - suffixLen].dataset?.entryKey ===
            mainPlan[mainPlan.length - 1 - suffixLen].key
        ) {
          suffixLen++;
        }
        const replacedHeadCount = existingCount - suffixLen;
        const canHeadPrepend =
          suffixLen >= Math.max(1, existingCount - 1) &&
          !existingChildren.slice(0, replacedHeadCount).some((child) => child.classList?.contains("unread-divider"));
        if (canHeadPrepend) {
          didIncremental = true;
          const anchorChild = existingChildren[replacedHeadCount];
          for (let i = 0; i < replacedHeadCount; i++) {
            existingChildren[i].remove();
          }
          const prependEnd = mainPlan.length - suffixLen;
          const prependFrag = document.createDocumentFragment();
          for (let i = 0; i < prependEnd; i++) {
            prependFrag.appendChild(mainPlan[i].build());
          }
          prependedCount = prependEnd;
          list.insertBefore(prependFrag, anchorChild);
          if (dispatchPopoverState.anchor && pane.root.contains(dispatchPopoverState.anchor) &&
              !list.contains(dispatchPopoverState.anchor)) {
            hideDispatchPlanPopover();
          }
          if (blockMoreMenuState.open && blockMoreMenuState.trigger && pane.root.contains(blockMoreMenuState.trigger) &&
              !list.contains(blockMoreMenuState.trigger)) {
            closeBlockMoreMenu();
          }
        }
      }
    }

    if (!didIncremental) {
      if (dispatchPopoverState.anchor && pane.root.contains(dispatchPopoverState.anchor)) {
        hideDispatchPlanPopover();
      }
      if (blockMoreMenuState.open && blockMoreMenuState.trigger && pane.root.contains(blockMoreMenuState.trigger)) {
        closeBlockMoreMenu();
      }
      const fragment = document.createDocumentFragment();
      if (earlierEntries.length) {
        for (const desc of buildPlan(earlierEntries)) fragment.appendChild(desc.build());
        if (entries.length) {
          const separator = document.createElement("div");
          separator.className = "message-search-separator";
          separator.textContent = tr("quickjump.recentMessages");
          fragment.appendChild(separator);
        }
      }
      for (const desc of mainPlan) fragment.appendChild(desc.build());
      list.replaceChildren(fragment);
      if (earlierEntries.length) delete list.dataset.renderScope;
      else list.dataset.renderScope = nextScope;
    }

    if (pane.activeReplyFlash && pane.activeReplyFlash.expiresAt > Date.now()) {
      const { messageId, blockIndex, expiresAt } = pane.activeReplyFlash;
      const flashRow = list.querySelector(`[data-message-id="${CSS.escape(messageId)}"]`);
      const flashEl = flashRow && Number.isInteger(blockIndex)
        ? (flashRow.querySelector(`.md-block[data-block-idx="${blockIndex}"]`) || flashRow)
        : flashRow;
      if (flashEl && !flashEl.classList.contains("reply-jump-flash")) {
        flashEl.classList.add("reply-jump-flash");
        const remaining = Math.max(50, expiresAt - Date.now());
        const activeToken = pane.activeReplyFlash;
        flashEl._replyFlashTimer = setTimeout(() => {
          flashEl.classList.remove("reply-jump-flash");
          flashEl._replyFlashTimer = null;
          if (pane.activeReplyFlash === activeToken) pane.activeReplyFlash = null;
        }, remaining);
      }
    }
    pane.lastRenderedSignature = messagesRenderSignature(pane, pane.activeThreadId, msgs);

    const visibleNow = isPaneVisible(pane) && !document.hidden;
    const animateArrivals = Boolean(
      didIncremental &&
      appendedNodes.length > 0 &&
      smoothArrival &&
      wasAtBottom &&
      !pane.pendingMessageSend &&
      visibleNow &&
      !prefersReducedMotion()
    );
    if (animateArrivals) {
      for (const node of appendedNodes) markArrivalEnter(node);
    }

    if (!wasAtBottom) {
      restoreConversationPosition(pane, box, position);
    } else if (deferDividerLanding && boundary?.shown) {
      if (box.scrollTop !== prevScrollTop) box.scrollTop = prevScrollTop;
      pane.lastMessageScrollTop = box.scrollTop;
      updateScrollBottomButton(pane, box);
    } else if (didIncremental && appendedNodes.length > 0 && smoothArrival && !pane.pendingMessageSend && visibleNow) {
      if (box.scrollTop !== prevScrollTop) box.scrollTop = prevScrollTop;
      const targetTop = maxMessageScrollTop(box);
      if (targetTop > box.scrollTop + 1 && !prefersReducedMotion() && typeof box.scrollTo === "function") {
        smoothScrollToTarget(pane, box, targetTop, "bottom");
      } else {
        syncMessageBottom(pane, box);
      }
    } else {
      restoreConversationPosition(pane, box, position);
    }

    syncLiveWorkTimers();
    if (threadRole === "coordinator") {
      hydrateCoordinatorDispatchRows(pane, pane.activeThreadId, renderedEarlier.length ? [...renderedEarlier, ...msgs] : msgs, threadLookup);
    }
    return { incremental: didIncremental, appendedCount: appendedNodes.length, prependedCount, patchedTail: didTailPatch };
  }

  function updateStreamingMessageDom(threadId, messageId, mode = "full") {
    const textOnly = mode === true || mode === "text";
    const traceOrTools = mode === "tools" || mode === "trace";
    const pane = paneForThread(threadId);
    if (!pane) return;
    pane.lastRenderedSignature = "";
    const msgs = activeConversationMessages(pane);
    const idx = msgs.findIndex((x) => x.id === messageId);
    if (idx < 0) return;
    const m = msgs[idx];
    const t = getActiveThread(pane);
    const threadRole = t?.role || "worker";
    const box = pane.el("messages-container");
    const existing = box.querySelector(`[data-msg-id="${CSS.escape(messageId)}"]`);
    if (isHiddenTimelineMessage(m, threadRole)) {
      if (existing) renderMessages(pane);
      return;
    }
    if (!existing && m.status === "interrupted") {
      renderMessages(pane);
      return;
    }
    const divider = state.readDividerByThread[threadId];
    if (divider && shouldShowReadDivider(divider, msgs, threadRole) !== Boolean(divider.shown)) {
      renderMessages(pane);
      return;
    }
    const position = captureConversationPosition(pane, box, { onlyPlan: true });
    if (existing && textOnly && m.status !== "interrupted") {
      if (existing.dataset) delete existing.dataset.entryKey;
      const hasText = Boolean(String(m.content || "").trim());
      let bubble = existing.querySelector(":scope > .msg-bubble");
      const liveStatus = existing.querySelector(":scope > .work-live-status");
      if (liveStatus?._syncLiveStatus) liveStatus._syncLiveStatus(m);
      const existingFold = existing.querySelector(":scope > .activity-fold");
      if (existingFold?._syncSummary && m.status === "streaming") {
        existingFold._syncSummary(m);
      }
      if (!hasText) {
        if (bubble) bubble.remove();
        restoreConversationPosition(pane, box, position);
        syncLiveWorkTimers();
        return;
      }
      const threadLookup = getThreadLookup();
      const context = { projectId: state.activeProjectId, threadId };
      if (!bubble) {
        bubble = document.createElement("div");
        bubble.className = "msg-bubble md-body";
        const anchor =
          existing.querySelector(":scope > .msg-attachments") ||
          existing.querySelector(":scope > .msg-reply-quote") ||
          existing.querySelector(":scope > .dispatched-strip") ||
          existingFold ||
          liveStatus ||
          existing.querySelector(":scope > .msg-meta");
        if (anchor) anchor.after(bubble);
        else existing.appendChild(bubble);
      }
      bubble.innerHTML = renderMessageMarkdown(m.content || "", threadLookup, context, {
        cacheable: m.status !== "streaming",
        partitionBlocks: m.role === "assistant",
      });
      if (m.role === "assistant" && m.status !== "streaming") {
        decorateAssistantBlocks(pane, bubble, m);
      }
      bindMessageActions(bubble, context);
      if (t?.role === "coordinator" && m.role === "assistant") {
        syncMessageDispatchRows(existing, m, threadLookup, threadId);
      }
      restoreConversationPosition(pane, box, position);
      syncLiveWorkTimers();
      return;
    }
    if (existing && traceOrTools && m.status === "streaming" && !existing.querySelector(".event-fold")) {
      if (existing.dataset) delete existing.dataset.entryKey;
      const existingFold = existing.querySelector(":scope > .activity-fold");
      const threadLookup = getThreadLookup();
      if (existingFold?._syncActivity) {
        existingFold._syncActivity(m, threadLookup);
        if (t?.role === "coordinator" && m.role === "assistant") {
          syncMessageDispatchRows(existing, m, threadLookup, threadId);
        }
        restoreConversationPosition(pane, box, position);
        syncLiveWorkTimers();
        return;
      }
      const liveStatus = existing.querySelector(":scope > .work-live-status");
      const meta = existing.querySelector(":scope > .msg-meta");
      const act = buildActivityElement(pane, m, threadLookup, true, {
        hideDispatchStrip: t?.role === "coordinator" && m.role === "assistant",
      });
      if (act && (liveStatus || meta)) {
        bindMessageActions(act, { projectId: state.activeProjectId, threadId });
        if (liveStatus) liveStatus.replaceWith(act);
        else meta.after(act);
        if (t?.role === "coordinator" && m.role === "assistant") {
          syncMessageDispatchRows(existing, m, threadLookup, threadId);
        }
        restoreConversationPosition(pane, box, position);
        syncLiveWorkTimers();
        return;
      }
    }
    const threadLookup = getThreadLookup();
    const { visible: visibleMsgs } = visibleTimelineMessages(msgs, threadRole, undefined, threadLookup);
    const visibleIdx = visibleMsgs.findIndex((x) => x.id === messageId);
    const ctx = {
      ...timelineMessageContext(visibleMsgs, visibleIdx, threadRole),
      threadLookup,
      activityOpen: workTraceUserChoice.get(m.id) === "open",
    };
    const fresh = renderMessageElement(pane, m, ctx);
    if (fresh.dataset) {
      fresh.dataset.entryKey = `msg:${messageEntryKey(pane, m, ctx, threadLookup)}`;
    }
    if (existing) {
      replaceDomChild(pane.el("message-list"), existing, fresh);
    } else {
      const list = pane.el("message-list");
      const prevVisible = visibleIdx > 0 ? visibleMsgs[visibleIdx - 1] : null;
      const prevDay = localDateKey(prevVisible?.created_at);
      const currDay = localDateKey(m.created_at);
      if (prevDay && currDay && prevDay !== currDay) {
        const dividerEl = buildDateDivider(m.created_at, currDay);
        if (dividerEl.dataset) dividerEl.dataset.entryKey = dateDividerEntryKey(currDay, m.created_at);
        list.appendChild(dividerEl);
      }
      list.appendChild(fresh);
    }
    restoreConversationPosition(pane, box, position);
    syncLiveWorkTimers();
  }

  // -------------------------------------------------------------------------
  // Project Page & Standalone Diff Modal Renderers
  // -------------------------------------------------------------------------
  function isWorktreeSplit() {
    if (!hasSplitView()) return false;
    const coord = getActiveThread(conversationPanes.coordinator);
    const worker = getActiveThread(conversationPanes.worker);
    return Boolean(coord && worker && worker.workspace_mode === "worktree" && worker.branch_name);
  }

  function getDiffThread() {
    if (diffTargetThreadId) {
      const explicit = state.threads.find((t) => t.id === diffTargetThreadId);
      if (explicit) return explicit;
    }
    return getActiveThread() || coordinatorThread() || state.threads[0] || null;
  }

  function syncDiffScopeUI() {
    const switcher = $("diff-scope-switcher");
    if (!isWorktreeSplit()) {
      switcher.classList.add("hidden");
      return;
    }
    const coord = getActiveThread(conversationPanes.coordinator);
    const worker = getActiveThread(conversationPanes.worker);
    const current = getDiffThread();
    const wtBtn = $("btn-diff-scope-worktree");
    const wsBtn = $("btn-diff-scope-workspace");
    switcher.classList.remove("hidden");
    wtBtn.textContent = tr("changes.scopeWorktree", { branch: worker.branch_name });
    wtBtn.title = worker.branch_name;
    const isWt = current?.id === worker.id;
    wtBtn.classList.toggle("active", isWt);
    wtBtn.setAttribute("aria-pressed", String(isWt));
    const isWs = current?.id === coord.id;
    wsBtn.classList.toggle("active", isWs);
    wsBtn.setAttribute("aria-pressed", String(isWs));
  }

  function openDiffModal({ threadId = null, trigger = null, fromSplitHeader = false } = {}) {
    if (!state.activeProjectId) return;
    closeAllHeaderMenus();
    if (threadId) {
      diffTargetThreadId = threadId;
    } else if (isWorktreeSplit() && fromSplitHeader) {
      diffTargetThreadId = conversationPanes.worker.activeThreadId;
    } else {
      diffTargetThreadId = focusedPane()?.activeThreadId || coordinatorThread()?.id || null;
    }
    diffReturnFocus = trigger || document.activeElement;
    for (const pane of Object.values(conversationPanes)) {
      pane.el("btn-open-diff").classList.add("is-active");
    }
    openModal("modal-diff");
    syncDiffScopeUI();
    renderChangesBranchReview();
    void refreshDiff();
  }

  function renderProjectPageHeader(projectOverride = null) {
    const project = projectOverride || state.projects.find((item) => item.id === displayProjectId()) || state.activeProject;
    const name = project?.name || tr("project.noneYet");
    const workspace = project?.workspace_path || "";
    $("project-page-title").textContent = name;
    $("project-page-title").title = name;
    $("project-page-workspace").textContent = workspace;
    $("project-page-workspace").title = workspace;
    const pageDot = $("project-page-dot");
    if (pageDot) {
      pageDot.classList.toggle("hidden", !project);
      pageDot.dataset.projectColor = resolveDisplayProjectColor(project);
    }
    renderProjectTokenSummary();
  }

  function ensureProjectPageTabData(tab = state.projectPageTab) {
    if (!state.activeProjectId || !state.projectPageOpen) return;
    if (tab === "memory") {
      if (state.memoryProjectId !== state.activeProjectId) void refreshMemory();
      else renderMemory();
    } else if (tab === "library") {
      if (state.libraryProjectId !== state.activeProjectId) void refreshLibrary();
      else renderLibrary();
    } else if (tab === "channels") {
      void refreshProjectChannels();
    } else if (tab === "settings") {
      void loadProjectPageSettings();
    }
  }

  function setProjectPageTab(tab) {
    const tabs = [...document.querySelectorAll(".project-page-tab")];
    const selected = tabs.find((btn) => btn.dataset.ppTab === tab) || tabs[0];
    state.projectPageTab = selected.dataset.ppTab;
    tabs.forEach((btn) => {
      const active = btn === selected;
      btn.classList.toggle("active", active);
      btn.setAttribute("aria-selected", String(active));
      btn.tabIndex = active ? 0 : -1;
    });
    const panelId = selected.getAttribute("aria-controls");
    document.querySelectorAll(".project-page-panel").forEach((panel) => {
      panel.classList.toggle("active", panel.id === panelId);
    });
    if (state.projectPageOpen) ensureProjectPageTabData(state.projectPageTab);
    return selected;
  }

  function openProjectPage(tab, focusTarget = null, { returnFocus = null } = {}) {
    if (!state.activeProjectId) return;
    closeAllHeaderMenus();
    setProjectSwitcherOpen(false, false);
    setSidebarOpen(false);
    if (!state.projectPageOpen) {
      projectPageReturnFocus = returnFocus || document.activeElement;
    }
    state.projectPageOpen = true;
    renderProjectPageHeader();
    openModal("project-page");
    const selected = setProjectPageTab(tab);
    const nextFocus = focusTarget || selected;
    if (nextFocus?.checkVisibility?.()) nextFocus.focus({ preventScroll: true });
  }

  async function openProjectPageForProject(projectId, { tab, returnFocus = null } = {}) {
    if (!projectId) return;
    const openSeq = ++projectPageOpenSeq;
    setProjectSwitcherOpen(false, false);
    setSidebarOpen(false);
    if (projectId === state.activeProjectId && !state.projectTransition) {
      projectPageOpenPending = false;
      openProjectPage(tab, null, { returnFocus });
      return;
    }
    projectPageOpenPending = true;
    try {
      await loadProject(projectId, true, {
        pushHistory: true,
        restoreLast: "panes",
        retry: () => openProjectPageForProject(projectId, { tab, returnFocus }),
      });
    } catch (err) {
      toast(tr("error.failed", { msg: err.message }));
      return;
    } finally {
      if (openSeq === projectPageOpenSeq) projectPageOpenPending = false;
    }
    if (openSeq !== projectPageOpenSeq || state.projectTransition || state.activeProjectId !== projectId ||
        document.querySelector(".modal-backdrop:not(.hidden)")) return;
    openProjectPage(tab, null, { returnFocus });
  }

  function closeProjectPage({ restoreFocus = true } = {}) {
    if (!state.projectPageOpen && $("project-page").classList.contains("hidden")) return;
    closeModal("project-page", { restoreFocus });
  }

  function viewingChannels(projectId) {
    return state.activeProjectId === projectId && state.projectPageOpen && state.projectPageTab === "channels";
  }

  async function bindDiscoveredChat(projectId, chat, thread, button) {
    if (!thread || !viewingChannels(projectId)) return;
    const path = `/api/projects/${projectId}/channel-bindings`;
    const body = { adapter_id: chat.adapter_id, conversation_id: chat.id, conversation_kind: chat.kind, thread_id: thread.id };
    const post = (payload) => apiJson(path, { method: "POST", body: JSON.stringify(payload) });
    button.disabled = true;
    try {
      try {
        await post(body);
      } catch (err) {
        if (err.status !== 409 || !err.message.includes("reset_session")) throw err;
        if (!button.isConnected || !viewingChannels(projectId)) return;
        if (!confirm(tr("channels.reset", { thread: displayThreadTitle(thread), chat: chat.id }))) return;
        await post({ ...body, reset_session: true });
      }
      if (viewingChannels(projectId)) await refreshProjectChannels();
    } catch (err) {
      if (viewingChannels(projectId)) toast(err.status === 409 ? tr("channels.conflict") : tr("error.failed", { msg: err.message }));
    } finally {
      button.disabled = false;
    }
  }

  let channelListRequest = 0;
  async function refreshProjectChannels() {
    const projectId = state.activeProjectId;
    channelPlan.setProject(projectId);
    const request = ++channelListRequest;
    const list = $("pp-channel-discoveries");
    const select = $("pp-channel-coordinator");
    const previous = select.dataset.projectId === projectId ? select.value : "";
    const path = `/api/projects/${projectId}/channel-bindings?scope=all`;
    list.textContent = tr("channels.loading");
    $("pp-channel-target").classList.add("hidden");
    $("pp-channel-bound").classList.add("hidden");
    try {
      const inventory = await apiJson(path);
      const { discoveries = [], bindings } = inventory;
      if (request !== channelListRequest || !viewingChannels(projectId)) return;
      channelPlan.setInventory(inventory);
      const active = bindings.filter((b) => !b.disabled_at);
      const used = new Set(active.map((b) => b.thread_id));
      const targets = state.threads.filter((t) => t.project_id === projectId && t.role === "coordinator" &&
        !used.has(t.id) && !t.channel_running_mode && !t.is_running && !t.pending_request && !["resolved", "running"].includes(t.status));
      select.dataset.projectId = projectId;
      select.replaceChildren(...targets.map((t) => new Option(displayThreadTitle(t), t.id)));
      if (targets.some((t) => t.id === previous)) select.value = previous;
      $("pp-channel-target").classList.toggle("hidden", !discoveries.length || !targets.length);
      list.textContent = discoveries.length ? "" : tr("channels.empty");
      if (discoveries.length && !targets.length) list.textContent = tr("channels.unavailable");
      for (const chat of discoveries) {
        const row = document.createElement("div");
        row.className = "channel-row";
        const kind = tr(chat.kind === "group" ? "channels.group" : "channels.direct");
        row.innerHTML = `<div class="channel-details">
          ${chat.title ? `<strong>${escHtml(chat.title)}</strong>` : ""}
          <code>${escHtml(chat.id)}</code>
          <span>${escHtml(chat.adapter_id)} · ${escHtml(kind)}</span>
          <span>${escHtml(tr("channels.seen", { time: formatRelativeTime(chat.last_seen), count: chat.count }))}</span>
        </div><button type="button" class="btn btn-primary btn-sm">${escHtml(tr("channels.bind"))}</button>`;
        const button = row.querySelector("button");
        button.disabled = !targets.length;
        button.addEventListener("click", () => {
          const thread = targets.find((t) => t.id === select.value);
          void bindDiscoveredChat(projectId, chat, thread, button);
        });
        list.append(row);
      }
    } catch (err) {
      if (request === channelListRequest && viewingChannels(projectId)) list.textContent = tr("error.failed", { msg: err.message });
    }
  }

  function renderMemory() {
    const list = $("memory-list");
    list.innerHTML = "";
    if (!state.memory.length) {
      list.innerHTML = `<div style="font-size:12.5px;color:var(--text-faint);padding:8px 2px">${escHtml(tr("memory.empty"))}</div>`;
      return;
    }
    for (const m of state.memory) {
      const card = document.createElement("div");
      card.className = "info-card";
      const catKey = `memory.cat.${m.category}`;
      const catLabel = tr(catKey) === catKey ? m.category : tr(catKey);
      card.innerHTML = `
        <div class="info-card-head">
          <span class="cat-badge">${escHtml(catLabel)}</span>
          <button class="thread-del-btn" style="display:inline-block" title="${escHtml(tr("memory.deleteTitle"))}" aria-label="${escHtml(tr("memory.deleteTitle"))}">${CLOSE_SVG}</button>
        </div>
        <div class="info-card-title">${escHtml(m.key)}</div>
        <div class="info-card-body">${escHtml(m.snippet || m.content)}</div>
      `;
      card.querySelector(".thread-del-btn").addEventListener("click", async () => {
        await apiJson(`/api/projects/${state.activeProjectId}/memory/${m.id}`, { method: "DELETE" });
        await refreshMemory();
      });
      card.addEventListener("dblclick", () => {
        $("mem-category").value = m.category;
        $("mem-key").value = m.key;
        $("mem-content").value = m.content;
        $("memory-form").classList.remove("hidden");
      });
      list.appendChild(card);
    }
  }

  function readPendingLibraryUploads(projectId = state.activeProjectId) {
    return (projectId && state.pendingLibraryUploadsByProject[projectId]) || [];
  }

  function removePendingLibraryUpload(projectId, localId) {
    const list = state.pendingLibraryUploadsByProject[projectId];
    if (!list) return;
    const idx = list.findIndex((entry) => entry.localId === localId);
    if (idx < 0) return;
    const [removed] = list.splice(idx, 1);
    if (removed?.previewUrl) {
      revokeObjectUrlSafely(removed.previewUrl);
      removed.previewUrl = "";
    }
    if (!list.length) delete state.pendingLibraryUploadsByProject[projectId];
  }

  function renderLibrary() {
    const list = $("library-list");
    if (!list) return;
    list.innerHTML = "";
    const projectId = state.activeProjectId;
    const pendingUploads = readPendingLibraryUploads(projectId);
    if (!pendingUploads.length && !state.library.length) {
      list.innerHTML = `<div style="font-size:12.5px;color:var(--text-faint);padding:8px 2px">${escHtml(tr("library.empty"))}</div>`;
      return;
    }
    for (const entry of pendingUploads) {
      const card = document.createElement("div");
      const isErr = entry.status === "error";
      card.className = `info-card library-upload-card ${isErr ? "is-upload-error" : "is-uploading"}`;
      card.dataset.uploadLocalId = entry.localId;
      card.dataset.uploadStatus = entry.status;
      const size = fmtBytes(entry.sizeBytes);
      const statusLabel = isErr ? tr("library.uploadFailedShort") : tr("library.uploading");
      const cancelLabel = isErr
        ? tr("library.dismissFailedUpload", { name: entry.filename })
        : tr("library.cancelUpload", { name: entry.filename });
      const retryLabel = tr("library.retryUpload", { name: entry.filename });
      const thumb = entry.isImage && entry.previewUrl
        ? `<div class="library-card-thumb-wrap"><img class="library-card-thumb" src="${escHtml(entry.previewUrl)}" alt="${escHtml(entry.filename)}" /></div>`
        : "";
      card.innerHTML = `
        <div class="info-card-head">
          <span class="library-upload-status${isErr ? " is-error" : ""}">
            ${isErr ? "" : `<span class="att-upload-spinner att-upload-spinner-xs" aria-hidden="true"></span>`}
            <span>${escHtml(statusLabel)}</span>
          </span>
          <div class="library-card-actions">
            ${isErr ? `<button type="button" class="att-chip-retry" title="${escHtml(retryLabel)}" aria-label="${escHtml(retryLabel)}">${REOPEN_SVG}</button>` : ""}
            <button type="button" class="thread-del-btn" style="display:inline-block" title="${escHtml(cancelLabel)}" aria-label="${escHtml(cancelLabel)}">${CLOSE_SVG}</button>
          </div>
        </div>
        <div class="library-card-media-row">
          ${thumb}
          <div class="library-card-media-text">
            <div class="info-card-title">${escHtml(entry.filename)}</div>
            <div class="info-card-body">${escHtml(isErr && entry.errorMsg ? `${size} · ${entry.errorMsg}` : size)}</div>
          </div>
        </div>
      `;
      card.querySelector(".att-chip-retry")?.addEventListener("click", (e) => {
        e.stopPropagation();
        if (entry.status !== "error") return;
        entry.status = "uploading";
        entry.errorMsg = "";
        entry.cancelled = false;
        entry.controller = typeof AbortController === "function" ? new AbortController() : null;
        renderLibrary();
        void uploadSingleLibraryFile(entry);
      });
      card.querySelector(".thread-del-btn")?.addEventListener("click", (e) => {
        e.stopPropagation();
        entry.cancelled = true;
        try { entry.controller?.abort(); } catch {}
        removePendingLibraryUpload(projectId, entry.localId);
        renderLibrary();
      });
      list.appendChild(card);
    }
    for (const it of state.library) {
      const card = document.createElement("div");
      card.className = "info-card";
      card.style.cursor = "pointer";
      const tags = (it.tags || []).map((tg) => `#${tg}`).join(" ");
      const kindKey = `library.kind.${it.kind}`;
      const kindLabel = tr(kindKey) === kindKey ? it.kind : tr(kindKey);
      const downloadUrl = API(`/api/projects/${projectId}/library/${it.id}/download`);
      const hasFile = ["upload", "file", "artifact"].includes(it.kind);
      const isImg = isLibraryImageItem(it);
      const imgUrls = isImg ? libraryInlineImageUrls(projectId, it) : { primary: "", fallback: "" };
      const bodyText = isImg
        ? [it.filename, it.size_bytes ? fmtBytes(it.size_bytes) : ""].filter(Boolean).join(" · ")
        : (it.snippet || it.preview || "");
      const bodyMarkup = isImg && imgUrls.primary
        ? `<div class="library-card-media-row">
            <div class="library-card-thumb-wrap"><img class="library-card-thumb" src="${escHtml(imgUrls.primary)}" alt="${escHtml(it.filename || it.title)}" loading="lazy" /></div>
            <div class="library-card-media-text">
              <div class="info-card-title">${escHtml(it.title)}</div>
              <div class="info-card-body">${escHtml(bodyText)}</div>
            </div>
          </div>`
        : `<div class="info-card-title">${escHtml(it.title)}</div>
          <div class="info-card-body">${escHtml(bodyText)}</div>`;
      card.innerHTML = `
        <div class="info-card-head">
          <span class="cat-badge ${escHtml(it.kind)}">${escHtml(kindLabel)}</span>
          <div class="library-card-actions">
            ${hasFile ? downloadLink(downloadUrl, it.filename || `${it.title}.md`) : ""}
            <button class="thread-del-btn" style="display:inline-block" title="${escHtml(tr("library.deleteTitle"))}" aria-label="${escHtml(tr("library.deleteTitle"))}">${CLOSE_SVG}</button>
          </div>
        </div>
        ${bodyMarkup}
        ${tags ? `<div style="font-size:11px;color:var(--text-faint);margin-top:4px">${escHtml(tags)}</div>` : ""}
      `;
      if (isImg) {
        const thumbImg = card.querySelector(".library-card-thumb");
        bindLibraryImageFallback(thumbImg, imgUrls.fallback, () => {
          thumbImg?.closest(".library-card-thumb-wrap")?.remove();
        });
      }
      card.querySelector(".thread-del-btn")?.addEventListener("click", async (e) => {
        e.stopPropagation();
        await apiJson(`/api/projects/${projectId}/library/${it.id}`, { method: "DELETE" });
        await refreshLibrary();
      });
      card.querySelector(".download-btn")?.addEventListener("click", (e) => e.stopPropagation());
      card.addEventListener("click", async () => {
        const visit = state.projectVisit;
        const res = await apiJson(`/api/projects/${projectId}/library/${it.id}`);
        if (state.activeProjectId !== projectId || visit !== state.projectVisit) return;
        const itemKindKey = `library.kind.${res.item.kind}`;
        const itemKindLabel = tr(itemKindKey) === itemKindKey ? res.item.kind : tr(itemKindKey);
        $("lib-modal-title").textContent = res.item.title;
        $("lib-modal-meta").textContent = `${itemKindLabel} · ${res.item.filename} · ${fmtBytes(res.item.size_bytes)}`;
        const media = $("lib-modal-media");
        const contentEl = $("lib-modal-content");
        if (media && isLibraryImageItem(res.item)) {
          const previewUrls = libraryInlineImageUrls(projectId, res.item);
          media.replaceChildren();
          const img = document.createElement("img");
          img.className = "lib-modal-image";
          img.src = previewUrls.primary;
          img.alt = res.item.filename || res.item.title || "";
          bindLibraryImageFallback(img, previewUrls.fallback, () => {
            media.classList.add("hidden");
            media.replaceChildren();
            if (contentEl) {
              contentEl.textContent = res.item.content_text || tr("library.emptyContent");
              contentEl.classList.remove("hidden");
            }
          });
          media.appendChild(img);
          media.classList.remove("hidden");
          if (contentEl) {
            contentEl.textContent = "";
            contentEl.classList.add("hidden");
          }
        } else {
          if (media) {
            media.classList.add("hidden");
            media.replaceChildren();
          }
          if (contentEl) {
            contentEl.textContent = res.item.content_text || tr("library.emptyContent");
            contentEl.classList.remove("hidden");
          }
        }
        const dl = $("lib-modal-download");
        dl.href = downloadUrl;
        dl.download = res.item.filename || `${res.item.title}.md`;
        dl.classList.remove("hidden");
        openModal("modal-library");
      });
      list.appendChild(card);
    }
  }

  function diffHeaderPath(header, prefix) {
    let name = header.slice(4).split("\t")[0];
    if (name === "/dev/null") return "";
    if (name.startsWith('"') && name.endsWith('"')) {
      // Git quotes UTF-8 bytes as octal escapes in patch headers.
      const bytes = [];
      const encoder = new TextEncoder();
      const escaped = { a: 7, b: 8, t: 9, n: 10, v: 11, f: 12, r: 13, '"': 34, "\\": 92 };
      for (const part of name.slice(1, -1).match(/\\[0-7]{3}|\\.|[^\\]/gu) || []) {
        if (part.length === 4 && part[0] === "\\") bytes.push(parseInt(part.slice(1), 8));
        else if (part[0] === "\\") bytes.push(escaped[part[1]]);
        else bytes.push(...encoder.encode(part));
      }
      name = new TextDecoder().decode(Uint8Array.from(bytes));
    }
    return name.startsWith(prefix) ? name.slice(prefix.length) : name;
  }

  function parseReviewDiff(diff) {
    let oldPath = "", newPath = "", hunkHeader = "", section = "", revision = "";
    let oldLine = 0, newLine = 0;
    return diff.split("\n").map((lineText) => {
      if (lineText.startsWith("### ") || lineText.startsWith("diff --git ")) {
        if (lineText.startsWith("### ")) {
          section = lineText;
          revision = "";
        } else {
          revision = lineText;
        }
        oldPath = newPath = hunkHeader = "";
      }
      const hunk = lineText.match(/^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@/);
      if (hunk) {
        hunkHeader = lineText;
        oldLine = Number(hunk[1]);
        newLine = Number(hunk[2]);
      } else if (hunkHeader && /^[ +\-]/.test(lineText)) {
        const removed = lineText.startsWith("-");
        const number = removed ? oldLine : newLine;
        if (!lineText.startsWith("+")) oldLine++;
        if (!removed) newLine++;
        const path = removed ? oldPath || newPath : newPath || oldPath;
        if (path) {
          const key = JSON.stringify([section, revision, path, hunkHeader, number, lineText]);
          return { path, lineText, hunkHeader, number, key };
        }
      } else if (!hunkHeader && lineText.startsWith("--- ")) {
        oldPath = diffHeaderPath(lineText, "a/");
      } else if (!hunkHeader && lineText.startsWith("+++ ")) {
        newPath = diffHeaderPath(lineText, "b/");
      }
      return { lineText, heading: Boolean(hunk) || lineText.startsWith("### ") };
    });
  }

  function renderReviewDiff(diff, threadId) {
    const lang = i18n?.getLang();
    if (displayedDiff?.threadId === threadId && displayedDiff.diff === diff && displayedDiff.lang === lang) return;
    const rows = parseReviewDiff(diff);
    displayedDiff = { threadId, diff, rows, lang };
    $("diff-viewer").innerHTML = rows.map((row, index) => {
      const { path, lineText, heading } = row;
      const added = lineText.startsWith("+") && (path || !lineText.startsWith("+++"));
      const removed = lineText.startsWith("-") && (path || !lineText.startsWith("---"));
      const lineClass = heading ? " diff-line-hunk" : added ? " diff-line-add" : removed ? " diff-line-del" : "";
      if (!path) {
        return `<div class="diff-review-meta${lineClass}">${escHtml(lineText)}</div>`;
      }
      const label = tr("changes.reviewAdd", { path, line: row.number });
      return `<div class="diff-review-line" data-review-line="${index}">
        <button type="button" class="diff-review-add" aria-label="${escHtml(label)}" title="${escHtml(label)}">+</button>
        <code class="diff-review-code${lineClass}">${escHtml(lineText)}</code>
      </div>`;
    }).join("");
    renderDiffReview();
  }

  function renderDiffReview(focus = false) {
    const thread = getDiffThread();
    const threadId = thread?.id;
    const draft = diffReviewDrafts.get(threadId);
    const tray = $("diff-review-tray");
    const viewer = $("diff-viewer");
    const { notes = [], editor, sending } = draft || {};
    viewer.querySelector(".diff-review-editor")?.remove();
    const lineIndex = editor && displayedDiff?.threadId === threadId
      ? displayedDiff.rows.findIndex((row) => row.key === editor.anchor.key)
      : -1;
    const line = lineIndex >= 0 ? viewer.querySelector(`[data-review-line="${lineIndex}"]`) : null;
    tray.classList.toggle("hidden", !notes.length && (!editor || Boolean(line)));
    const sendLabel = tr(notes.length === 1 ? "changes.reviewSendOne" : "changes.reviewSend", { n: notes.length });
    tray.innerHTML = `
      <div class="diff-review-toolbar">
        <strong>${escHtml(tr("changes.reviewDraft"))}</strong>
        ${notes.length ? `<button type="button" id="diff-review-send" class="btn btn-primary btn-xs" ${sending || editor || isRuntimeSaving(threadId) ? "disabled" : ""}>${escHtml(sendLabel)}</button>` : ""}
      </div>
      ${notes.map(({ anchor, text }, index) => `
        <div class="diff-review-note" data-review-note="${index}">
          <code>${escHtml(`${anchor.path}:${anchor.number} · ${anchor.lineText}`)}</code>
          <p>${escHtml(text)}</p>
          <div class="diff-review-controls">
            <button type="button" class="btn btn-ghost btn-xs diff-review-edit" ${sending ? "disabled" : ""}>${escHtml(tr("preview.edit"))}</button>
            <button type="button" class="btn btn-ghost btn-xs diff-review-remove" ${sending || editor?.index === index ? "disabled" : ""}>${escHtml(tr("changes.reviewRemove"))}</button>
          </div>
        </div>`).join("")}`;
    if (!editor) return;
    const note = tray.querySelector(`[data-review-note="${editor.index}"]`);
    const form = applyNoAutofillAttrs(document.createElement("form"));
    form.className = "diff-review-editor";
    form.innerHTML = `
      ${!note && !line ? `<code>${escHtml(`${editor.anchor.path}:${editor.anchor.number} · ${editor.anchor.lineText}`)}</code>` : ""}
      <textarea name="diff-review-comment" class="diff-review-input" rows="2" autocomplete="off" data-1p-ignore data-lpignore="true" data-bwignore="true" data-protonpass-ignore="true" data-form-type="other" aria-label="${escHtml(tr("changes.reviewComment"))}" placeholder="${escHtml(tr("changes.reviewComment"))}"></textarea>
      <div class="diff-review-controls">
        <button type="button" class="btn btn-ghost btn-xs diff-review-cancel">${escHtml(tr("action.cancel"))}</button>
        <button type="submit" class="btn btn-primary btn-xs diff-review-save">${escHtml(tr(editor.index === undefined ? "changes.reviewAddDraft" : "changes.reviewSave"))}</button>
      </div>`;
    if (note) note.appendChild(form);
    else if (line) line.after(form);
    else tray.appendChild(form);
    const textarea = form.querySelector("textarea");
    const save = form.querySelector(".diff-review-save");
    textarea.value = editor.text;
    save.disabled = !editor.text.trim();
    const close = () => {
      draft.editor = null;
      renderDiffReview();
      if (note) tray.querySelector(`[data-review-note="${editor.index}"] .diff-review-edit`)?.focus();
      else line?.querySelector(".diff-review-add")?.focus({ preventScroll: true });
    };
    textarea.addEventListener("input", () => {
      editor.text = textarea.value;
      save.disabled = !editor.text.trim();
    });
    form.addEventListener("submit", (event) => {
      event.preventDefault();
      const text = textarea.value.trim();
      if (!text || threadId !== getDiffThread()?.id) return;
      const item = { anchor: editor.anchor, text };
      if (editor.index === undefined) draft.notes.push(item);
      else draft.notes[editor.index] = item;
      close();
    });
    form.querySelector(".diff-review-cancel").addEventListener("click", close);
    form.addEventListener("keydown", (event) => {
      if (event.key !== "Escape" || event.isComposing || event.keyCode === 229) return;
      event.preventDefault();
      event.stopPropagation();
      close();
    });
    if (focus) textarea.focus();
  }

  function editReviewNote(anchor, index) {
    if (!anchor) return;
    const threadId = getDiffThread()?.id;
    if (!threadId) return;
    const draft = diffReviewDrafts.get(threadId) || { notes: [] };
    if (draft.sending) return;
    if (draft.editor) {
      $("modal-diff").querySelector(".diff-review-input")?.focus();
      return;
    }
    draft.editor = { anchor, index, text: draft.notes[index]?.text || "" };
    diffReviewDrafts.set(threadId, draft);
    renderDiffReview(true);
  }

  function formatDiffReview(notes) {
    const code = (value, maxLength) => {
      const text = value.length > maxLength ? value.slice(0, maxLength) + "…" : value;
      const ticks = "`".repeat(1 + Math.max(0, ...(text.match(/`+/g) || []).map((run) => run.length)));
      const pad = /^[` ]|[` ]$/.test(text) ? " " : "";
      return `${ticks}${pad}${text}${pad}${ticks}`;
    };
    const comments = notes.map(({ anchor, text }, index) => {
      const { path, lineText, hunkHeader, number } = anchor;
      const file = /[\r\n]/.test(path) ? JSON.stringify(path) : path;
      return [
        `### ${index + 1}. ${code(`${file}:${number}`, Infinity)}`,
        `> ${code(hunkHeader, 180)}`,
        `> ${code(lineText, 220)}`,
        "",
        text,
      ].join("\n");
    });
    return [tr("changes.reviewFollowup"), ...comments].join("\n\n");
  }

  async function sendDiffReview() {
    const thread = getDiffThread();
    const threadId = thread?.id;
    const draft = diffReviewDrafts.get(threadId);
    if (!threadId || !draft?.notes.length || draft.editor || draft.sending || state.busyComposers.has(threadId) ||
        isRuntimeSaving(threadId)) return;
    const targetPane = paneForThread(threadId) || focusedPane();
    draft.sending = true;
    renderDiffReview();
    const sent = await sendCurrentMessage(targetPane, isThreadRunning(thread) ? composerRunningSendMode(thread) : "auto", formatDiffReview(draft.notes));
    draft.sending = false;
    if (sent) diffReviewDrafts.delete(threadId);
    if (getDiffThread()?.id === threadId) renderDiffReview();
  }

  async function refreshDiff() {
    const request = ++diffRequest;
    const t = getDiffThread();
    const sum = $("diff-summary");
    const viewer = $("diff-viewer");
    syncDiffScopeUI();
    if (!t) {
      displayedDiff = null;
      delete sum.dataset.threadId;
      sum.replaceChildren();
      viewer.textContent = tr("changes.selectThreadHint");
      renderDiffReview();
      return;
    }
    $("diff-branch-label").textContent = t.branch_name
      ? tr("changes.branchDiff", { branch: t.branch_name })
      : tr("changes.workspaceDiff");
    if (t.role === "worker" && t.branch_name && !t.worktree_cleaned) {
      $("diff-actions").classList.remove("hidden");
    } else {
      $("diff-actions").classList.add("hidden");
    }
    if (t.worktree_cleaned) {
      displayedDiff = null;
      delete sum.dataset.threadId;
      sum.replaceChildren();
      viewer.textContent = tr("land.cleaned");
      renderDiffReview();
      return;
    }
    if (sum.dataset.threadId !== t.id) {
      displayedDiff = null;
      delete sum.dataset.threadId;
      sum.replaceChildren();
      viewer.textContent = tr("changes.loading");
      renderDiffReview();
    }
    try {
      const d = await apiJson(`/api/threads/${t.id}/diff`);
      if (getDiffThread()?.id !== t.id || request !== diffRequest) return;
      sum.dataset.threadId = t.id;
      if (!d.is_git) {
        displayedDiff = null;
        sum.innerHTML = `<span>${escHtml(tr("changes.notGit"))}</span>`;
        viewer.textContent = tr("changes.noDiffAvailable");
        renderDiffReview();
        return;
      }
      sum.innerHTML =
        `<div><strong>${escHtml(d.branch)}</strong> · ${escHtml(tr("changes.aheadCommits", { n: d.ahead_commits }))} · <span class="diff-add">+${d.additions}</span> <span class="diff-del">-${d.deletions}</span></div>` +
        (d.files || [])
          .map(
            (f) =>
              `<button type="button" class="diff-file-row" data-file-path="${escPathAttribute(f.path)}"><span title="${escHtml(f.path)}">${escHtml(f.path)}</span><span>${
                f.untracked
                  ? escHtml(tr("changes.newFile"))
                  : `<span class="diff-add">+${f.additions}</span> <span class="diff-del">-${f.deletions}</span>`
              }</span></button>`
          )
          .join("");
      if (!d.diff) {
        displayedDiff = null;
        viewer.textContent = tr("changes.cleanTree");
        renderDiffReview();
      } else {
        renderReviewDiff(d.diff, t.id);
      }
    } catch (err) {
      if (getDiffThread()?.id !== t.id || request !== diffRequest) return;
      displayedDiff = null;
      viewer.textContent = tr("changes.loadFailed", { msg: err.message });
      renderDiffReview();
    }
  }

  // -------------------------------------------------------------------------
  // Data Loading
  // -------------------------------------------------------------------------
  async function refreshProjects({ deferSnapshotSave = false } = {}) {
    if (projectPicker.pending) {
      projectPicker.pending.refresh = true;
      return;
    }
    const revision = projectPicker.revision;
    const request = ++projectPicker.listRequest;
    const timestampsAtRequest = new Map(state.projects.map((project) => [project.id, project.updated_at]));
    const res = await apiJson("/api/projects");
    if (projectPicker.revision !== revision || request < projectPicker.appliedListRequest) return;
    projectPicker.appliedListRequest = request;
    state.projects = preserveNewerProjectPickerSettings(res.projects || [], timestampsAtRequest);
    if (!bootLoadInFlight && state.bootStatus === "error") {
      state.bootStatus = "ready";
      state.bootError = "";
      if (!state.activeProject) {
        renderChatHeader(conversationPanes.coordinator);
      }
    }
    syncProjectColorCache(state.projects);
    renderProjectPicker();
    if (!state.projects.length) {
      clearBootSnapshot();
    } else if (!deferSnapshotSave && !state.bootHydratedFromSnapshot) {
      scheduleBootSnapshotSave();
    }
  }

  let memoryRequest = 0;
  let libraryRequest = 0;

  async function refreshMemory() {
    const projectId = state.activeProjectId;
    if (!projectId) return;
    const req = ++memoryRequest;
    const q = $("memory-search").value.trim();
    const res = await apiJson(
      `/api/projects/${projectId}/memory${q ? `?q=${encodeURIComponent(q)}` : ""}`
    );
    if (req !== memoryRequest || projectId !== state.activeProjectId) return;
    state.memory = res.items || [];
    if (!q) state.memoryProjectId = projectId;
    renderMemory();
  }

  async function refreshLibrary() {
    const projectId = state.activeProjectId;
    if (!projectId) return;
    const req = ++libraryRequest;
    const q = $("library-search").value.trim();
    const res = await apiJson(
      `/api/projects/${projectId}/library${q ? `?q=${encodeURIComponent(q)}` : ""}`
    );
    if (req !== libraryRequest || projectId !== state.activeProjectId) return;
    state.library = res.items || [];
    if (!q) state.libraryProjectId = projectId;
    renderLibrary();
  }

  function lastProjectThread(id, restoreLast) {
    if (!id) return null;
    const thread = state.threads.find((t) => t.id === id && t.status !== "resolved");
    // A desktop project switch focuses the owner and restores its worker alongside it.
    if (thread && restoreLast === "panes" && desktopConversations?.matches) {
      return ownerCoordinator(thread, state.threads);
    }
    return thread;
  }

  function workerPreferenceKey(projectId, coordinator) {
    const key = `last_worker_tid_${projectId}`;
    // Keep the existing single-coordinator preference for the default.
    return coordinator && !coordinator.is_default ? `${key}:${coordinator.id}` : key;
  }

  function clearProjectWorkerPreference(projectId, expectedThreadId = null) {
    if (!projectId) return;
    const base = workerPreferenceKey(projectId);
    try {
      for (let i = localStorage.length - 1; i >= 0; i--) {
        const key = localStorage.key(i);
        const name = key?.replace(/^(?:terrace_|agy_projects_)/, "");
        if (name !== base && !name?.startsWith(base + ":")) continue;
        if (!expectedThreadId || readLocal(key) === expectedThreadId) writeLocal(key, null);
      }
    } catch {
      // Preferences are optional when browser storage is unavailable.
    }
  }

  function clearProjectThreadPreferences(projectId) {
    clearProjectWorkerPreference(projectId);
    writePreference(`last_tid_${projectId}`, null);
    writeLocal(`agy_projects_last_tid_${projectId}`, null);
  }

  function rememberWorker(projectId, worker) {
    const owner = ownerCoordinator(worker, state.threads);
    if (owner && worker?.role === "worker" && worker.status !== "resolved") {
      writePreference(workerPreferenceKey(projectId, owner), worker.id);
    }
  }

  function resolveDesktopWorkerId(projectId, { hashThread, refreshing, target, historyWorkerId }) {
    if (!desktopConversations?.matches || refreshing || target?.role !== "coordinator") return null;
    const ownedWorker = (id) => {
      const worker = state.threads.find((t) => t.id === id && t.role === "worker");
      return worker && ownerCoordinator(worker, state.threads)?.id === target.id ? worker : null;
    };
    if (historyWorkerId) return ownedWorker(historyWorkerId)?.id || null;
    if (hashThread) {
      return history.state?.terraceProjectId === projectId ? ownedWorker(history.state.terraceWorkerId)?.id : null;
    }
    const key = workerPreferenceKey(projectId, target);
    const savedId = readPreference(key);
    // An empty preference records an explicit close. A missing one uses the first-visit default.
    if (savedId === "") return null;
    if (savedId) {
      const saved = ownedWorker(savedId);
      if (saved && saved.status !== "resolved") return saved.id;
      writePreference(key, null);
    }
    const { active } = partitionWorkerThreads(state.threads, target);
    return (active.find(needsUserInput) || active[0])?.id || null;
  }

  function cloneProjectSnapshot(res) {
    if (!res?.project?.id) return null;
    return {
      project: { ...res.project },
      is_git: Boolean(res.is_git),
      threads: Array.isArray(res.threads) ? res.threads.map((t) => ({ ...t })) : [],
      memory_count: res.memory_count ?? (Array.isArray(res.memory) ? res.memory.length : 0),
      library_count: res.library_count ?? (Array.isArray(res.library) ? res.library.length : 0),
      project_total_tokens: res.project_total_tokens ?? 0,
      cachedAt: Date.now(),
    };
  }

  function cacheProjectSnapshot(projectId, res) {
    if (!projectId || !res?.project) return;
    const snap = cloneProjectSnapshot(res);
    if (snap) projectSnapshotCache.set(projectId, snap);
  }

  function syncActiveProjectSnapshot() {
    if (!state.activeProjectId || !state.activeProject) return;
    const existing = projectSnapshotCache.get(state.activeProjectId);
    let totalTok = 0;
    for (const thread of state.threads) {
      totalTok += (thread.total_input_tokens || 0) + (thread.total_output_tokens || 0);
    }
    projectSnapshotCache.set(state.activeProjectId, {
      project: { ...state.activeProject },
      is_git: Boolean(state.activeProjectIsGit),
      threads: state.threads.map((t) => ({ ...t })),
      memory_count: existing?.memory_count ?? state.memory.length,
      library_count: existing?.library_count ?? state.library.length,
      project_total_tokens: totalTok,
      cachedAt: Date.now(),
    });
    if (!state.bootHydratedFromSnapshot) scheduleBootSnapshotSave();
  }

  function applyWsEventToProjectSnapshot(projectId, type, data) {
    if (!projectId) return;
    if (state.pendingProjectId === projectId && state.projectTransition?.updates &&
        (type.startsWith("thread.") || type === "project.updated")) {
      state.projectTransition.updates.push([type, data]);
    }
    const snap = projectSnapshotCache.get(projectId);
    if (!snap) return;
    if (type === "project.updated" && data.project) {
      snap.project = { ...snap.project, ...data.project };
      snap.cachedAt = Date.now();
      return;
    }
    if (type === "thread.created" && data.thread) {
      if (!snap.threads.some((t) => t.id === data.thread.id)) {
        snap.threads.splice(1, 0, { ...data.thread });
        snap.cachedAt = Date.now();
      }
    } else if (type === "thread.updated" && data.thread) {
      const idx = snap.threads.findIndex((t) => t.id === data.thread.id);
      const previous = snap.threads[idx];
      const updated = { ...data.thread };
      if (previous && updated.updated_at < previous.updated_at) return;
      if (updated.role === "worker" && updated.status === "resolved") {
        clearProjectWorkerPreference(projectId, updated.id);
      }
      if (previous?.plan && (!updated.plan || previous.plan.updated_at > updated.plan.updated_at)) {
        updated.plan = previous.plan;
      }
      if (idx >= 0) snap.threads[idx] = updated;
      else snap.threads.push(updated);
      snap.cachedAt = Date.now();
    } else if (type === "thread.plan" && data.thread_id && data.plan) {
      const idx = snap.threads.findIndex((t) => t.id === data.thread_id);
      const thread = snap.threads[idx];
      if (!thread || thread.plan?.updated_at > data.plan.updated_at) return;
      snap.threads[idx] = { ...thread, plan: data.plan };
      snap.cachedAt = Date.now();
    } else if (type === "thread.read" && data.thread_id) {
      const idx = snap.threads.findIndex((t) => t.id === data.thread_id);
      if (idx < 0) return;
      snap.threads[idx] = {
        ...snap.threads[idx],
        last_read_message_id: data.last_read_message_id,
        unread_count: data.unread_count,
        read_watermark_set: true,
        read_watermark_manual: Boolean(data.read_watermark_manual),
      };
      snap.cachedAt = Date.now();
    } else if (type === "thread.deleted" && data.thread_id) {
      snap.threads = snap.threads.filter((t) => t.id !== data.thread_id);
      snap.cachedAt = Date.now();
    }
  }

  function schedulePinnedProjectPrefetch(delay = PINNED_PREFETCH_DELAY_MS) {
    if (pinnedPrefetchTimer) {
      clearTimeout(pinnedPrefetchTimer);
      pinnedPrefetchTimer = null;
    }
    if (pinnedPrefetchIdleId && typeof window.cancelIdleCallback === "function") {
      window.cancelIdleCallback(pinnedPrefetchIdleId);
      pinnedPrefetchIdleId = null;
    }
    const run = () => {
      pinnedPrefetchTimer = null;
      if (typeof window.requestIdleCallback === "function") {
        pinnedPrefetchIdleId = window.requestIdleCallback(() => {
          pinnedPrefetchIdleId = null;
          void prefetchPinnedProjects();
        }, { timeout: 2500 });
      } else {
        void prefetchPinnedProjects();
      }
    };
    pinnedPrefetchTimer = setTimeout(run, delay);
  }

  async function prefetchPinnedProjects() {
    if (document.hidden) return;
    const targets = state.projects
      .filter((p) => p?.pinned && p.id && p.id !== state.activeProjectId && !projectSnapshotCache.has(p.id) && !projectSnapshotInFlight.has(p.id))
      .slice(0, PINNED_PREFETCH_MAX);
    for (const project of targets) {
      if (document.hidden) break;
      const pid = project.id;
      if (pid === state.activeProjectId || projectSnapshotCache.has(pid) || projectSnapshotInFlight.has(pid)) continue;
      const promise = apiJson(`/api/projects/${pid}?summary=1`, { priority: "low" })
        .then((res) => {
          if (projectSnapshotInFlight.get(pid) === promise && state.projects.some((p) => p.id === pid) && !projectSnapshotCache.has(pid)) {
            cacheProjectSnapshot(pid, res);
          }
          return res;
        })
        .catch(() => null)
        .finally(() => {
          if (projectSnapshotInFlight.get(pid) === promise) projectSnapshotInFlight.delete(pid);
        });
      projectSnapshotInFlight.set(pid, promise);
      await promise;
    }
  }

  function reconcileThreadSnapshots(snapshots, threadsAtRequest, markSummary = false) {
    const current = new Map(state.threads.map((thread) => [thread.id, thread]));
    const seen = new Set();
    const merged = snapshots.map((snapshot) => {
      seen.add(snapshot.id);
      const live = current.get(snapshot.id);
      if (live && live !== threadsAtRequest.get(snapshot.id)) {
        if (live[BOOT_CACHED_THREAD]) {
          const mergedSnapshot = live.read_watermark_set
            ? {
                ...snapshot,
                last_read_message_id: live.last_read_message_id,
                unread_count: live.unread_count,
                read_watermark_set: true,
                read_watermark_manual: Boolean(live.read_watermark_manual),
              }
            : snapshot;
          if (markSummary) mergedSnapshot[SUMMARY_REVALIDATED] = true;
          return mergedSnapshot;
        }
        if (String(live.updated_at || "") >= String(snapshot.updated_at || "")) {
          return live;
        }
      }
      if (markSummary) snapshot[SUMMARY_REVALIDATED] = true;
      return snapshot;
    });
    for (const thread of state.threads) {
      if (!seen.has(thread.id) && !threadsAtRequest.has(thread.id)) {
        merged.splice(Math.min(1, merged.length), 0, thread);
      }
    }
    return merged;
  }

  function sidebarListSignature(threads) {
    return (threads || []).map(sidebarThreadKey).join("|");
  }

  function projectMetadataSignature(project, isGit) {
    if (!project) return "";
    return JSON.stringify([
      project.id, project.name, project.description, project.workspace_path,
      project.pinned, project.approval_mode, project.coordinator_running_mode, project.theme_color, project.worker_playbook,
      project.coordinator_driver, project.coordinator_model, project.coordinator_effort,
      project.worker_driver, project.worker_model, project.worker_effort,
      project.custom_instructions, project.check_cmd, project.updated_at,
      Boolean(isGit),
    ]);
  }

  function resetProjectSwitchUi() {
    state.projectVisit++;
    if (state.projectTransition) setProjectTransition(null);
    state.pendingProjectId = null;
    state.workerMaximized = false;
    setWorkerThreadsOpen(false);
    for (const pane of Object.values(conversationPanes)) resetConversation(pane);
    focusedPaneName = "coordinator";
    sidebarWorkerActivity.clear();
    $("memory-search").value = "";
    $("library-search").value = "";
    $("memory-form").classList.add("hidden");
    $("note-form").classList.add("hidden");
    if (isDiffModalOpen()) closeModal("modal-diff");
    if (resetModalState) closeModal("modal-reset-session");
  }

  function setProjectTransition(transition, phase = "") {
    if (transition !== state.projectTransition) {
      state.projectTransition?.finish();
      if (transition) transition.finished = new Promise(resolve => { transition.finish = resolve; });
    }
    state.projectTransition = transition;
    if (transition && phase !== "loading") delete transition.updates;
    if (phase === "error") {
      transition.failed = true;
      transition.finish();
    }
    const app = $("app");
    if (phase) app.dataset.projectLoad = phase;
    else delete app.dataset.projectLoad;
    app.toggleAttribute("data-project-placeholder", Boolean(transition && !state.activeProjectId));
    const status = $("project-load-status");
    const failed = phase === "error";
    status.setAttribute("role", failed ? "alert" : "status");
    const label = $("project-load-label");
    label.dataset.i18n = failed ? "project.switchFailed" : "project.switchLoading";
    label.textContent = tr(label.dataset.i18n);
    $("btn-project-retry").hidden = !failed;
    status.hidden = !transition;
  }

  function beginProjectTransition(projectId, retry) {
    // Detach both panes before painting the destination's identity. Until its
    // summary is installed, no thread or project-scoped action has an owner.
    const filePreview = $("modal-file-preview");
    if (!filePreview.classList.contains("hidden") && closeModal(filePreview.id) === false) {
      if (threadIdFromHash() !== state.activeThreadId && state.activeThreadId) {
        if (conversationHistoryKey && window.navigation?.entries().some(entry => entry.key === conversationHistoryKey)) {
          void window.navigation.traverseTo(conversationHistoryKey);
        } else {
          const position = history.state?.terracePosition;
          if (position === conversationHistoryPosition) writeThreadLocation(state.activeThreadId, false);
          else history.go(Number.isInteger(position) ? conversationHistoryPosition - position : -1);
        }
      }
      return null;
    }
    for (const modal of document.querySelectorAll(".modal-backdrop:not(.hidden)")) {
      closeModal(modal.id, { restoreFocus: false });
    }
    if (state.bootHydratedFromSnapshot && state.activeProjectId && !projectSnapshotCache.has(state.activeProjectId)) {
      syncActiveProjectSnapshot();
    }
    closeBlockMoreMenu();
    hideDispatchPlanPopover();
    resetProjectSwitchUi();
    state.activeProjectId = null;
    state.activeProject = null;
    state.activeProjectIsGit = false;
    state.threads = [];
    state.memory = [];
    state.memoryProjectId = null;
    state.library = [];
    state.libraryProjectId = null;
    $("memory-list").replaceChildren();
    $("library-list").replaceChildren();
    state.pendingProjectId = projectId;
    const transition = { retry, updates: [] };
    setProjectTransition(transition, "loading");
    layoutConversations();
    renderProjectPicker();
    renderSidebarThreads();
    renderChatHeader(conversationPanes.coordinator);
    return transition;
  }

  async function loadProject(projectId, resetActiveThread = true, options = {}) {
    if (!projectId) return;
    const retry = options.retry || (() => loadProject(projectId, false, options));
    let transition = null;
    const navigating = state.bootStatus === "ready" || state.activeProjectId || state.projectTransition || options.pushHistory || options.threadId;
    if (projectId !== state.activeProjectId && navigating) {
      transition = beginProjectTransition(projectId, retry);
      if (!transition) return;
      if (options.pushHistory) {
        // A pending project is already a destination for Back and reload.
        // Replace this entry with its selected thread when the summary arrives.
        const url = new URL(location.href);
        url.hash = options.threadId ? `thread/${options.threadId}` : "";
        if (history.state?.terraceProjectId !== projectId || location.hash !== url.hash) {
          const position = (history.state?.terracePosition ?? conversationHistoryPosition) + 1;
          history.pushState({ ...history.state, terraceProjectId: projectId, terraceWorkerId: null, terracePosition: position }, "", url);
        }
        options = { ...options, pushHistory: false };
      }
    } else if (state.projectTransition) {
      transition = { retry };
      setProjectTransition(transition, "refreshing");
    }
    try {
      await loadProjectData(projectId, resetActiveThread, options);
      if (transition && state.projectTransition === transition) setProjectTransition(null);
    } catch (err) {
      if (!transition) throw err;
      if (state.projectTransition === transition) setProjectTransition(transition, "error");
    }
  }

  async function loadProjectData(projectId, resetActiveThread = true, {
    question = false,
    restoreLast = null,
    pushHistory = false,
    threadId = "",
    messageId = "",
    prefetchedSummary = null,
    bootRevalidate = false,
    bootThreadsAtRequest = null,
    historyWorkerId = null,
    skipRecentRefresh = false,
    skipBootSnapshot = false,
  } = {}) {
    if (!projectId) return;
    const loadSeq = ++state.projectLoadSeq;
    const revalidateSeq = ++state.projectRevalidateSeq;
    const refreshing = state.activeProjectId === projectId;
    const cachedSnapshot = !refreshing ? projectSnapshotCache.get(projectId) : null;
    const lastThreadId = restoreLast && readPreference(`last_tid_${projectId}`);

    if (cachedSnapshot) {
      state.pendingProjectId = null;
      const cachedThreads = cachedSnapshot.threads.map((t) => ({ ...t }));
      const liveProjectMeta = state.projects.find((p) => p.id === projectId);
      const initialProject = liveProjectMeta && String(liveProjectMeta.updated_at || "") >= String(cachedSnapshot.project.updated_at || "")
        ? { ...cachedSnapshot.project, ...liveProjectMeta }
        : { ...cachedSnapshot.project };
      const cachedMetaSig = projectMetadataSignature(initialProject, cachedSnapshot.is_git);

      state.activeProjectId = projectId;
      state.activeProject = initialProject;
      state.activeProjectIsGit = Boolean(cachedSnapshot.is_git);
      state.threads = cachedThreads;
      if (state.projectTransition) setProjectTransition(state.projectTransition, "refreshing");
      if (state.memoryProjectId !== projectId) {
        state.memory = [];
        state.memoryProjectId = null;
      }
      if (state.libraryProjectId !== projectId) {
        state.library = [];
        state.libraryProjectId = null;
      }
      writePreference("last_pid", projectId);

      const threadsAtRequest = new Map(state.threads.map((thread) => [thread.id, thread]));
      const activityAtRequest = new Map(sidebarWorkerActivity);
      const summaryPromise = apiJson(`/api/projects/${projectId}?summary=1`);

      scheduleProjectReviews(projectId);
      cachedThreads.forEach(notifyPendingRequest);
      syncThreadRefLinks();
      renderProjectPicker();
      renderProjectTokenSummary();
      const keepProjectPage = state.projectPageOpen && !question && !threadId;
      if (keepProjectPage) {
        renderProjectPageHeader();
        ensureProjectPageTabData(state.projectPageTab);
      }

      const explicitThread = threadId && state.threads.find((thread) => thread.id === threadId);
      const hashThreadId = threadIdFromHash();
      const hashThread = state.threads.find((thread) => thread.id === hashThreadId);
      const stored = lastProjectThread(lastThreadId, restoreLast);
      // Links and saved selections can point to a thread newer than the cached summary.
      const lastThreadKnown = !lastThreadId || state.threads.some((thread) => thread.id === lastThreadId);
      const target = threadId ? explicitThread : hashThread ||
        (lastThreadKnown ? stored || coordinatorThread() || state.threads[0] : null);
      const cachedHadActiveWorker = partitionWorkerThreads(cachedThreads, ownerCoordinator(target, cachedThreads)).active.length > 0;
      const initialRestoredWorkerId = target
        ? resolveDesktopWorkerId(projectId, { hashThread: explicitThread || hashThread, refreshing: false, target, historyWorkerId })
        : null;
      const implicitWorkerId = !threadId && !hashThread
        ? (target?.role === "worker" ? target.id : initialRestoredWorkerId)
        : null;
      let selectPromise = Promise.resolve();
      if (target) {
        selectPromise = selectThread(target.id, {
          question: question || (Boolean(explicitThread) && !messageId && needsUserInput(explicitThread)),
          messageId: explicitThread ? messageId : "",
          pushHistory,
          refresh: false,
          keepWorker: false,
          keepProjectPage,
          restoreWorkerId: initialRestoredWorkerId,
          cancelPendingSwitch: false,
        });
      } else {
        layoutConversations();
        renderSidebarThreads();
        renderChatHeader(conversationPanes.coordinator);
      }
      if (!skipRecentRefresh) scheduleRecentThreadsRefresh();

      let res;
      try {
        res = await summaryPromise;
      } catch (err) {
        await selectPromise.catch(() => {});
        if (revalidateSeq === state.projectRevalidateSeq && state.activeProjectId === projectId) {
          throw err;
        }
        return;
      }
      if (revalidateSeq !== state.projectRevalidateSeq || state.activeProjectId !== projectId) {
        await selectPromise.catch(() => {});
        return;
      }

      cacheProjectSnapshot(projectId, res);
      for (const [id, activity] of activityAtRequest) {
        if (sidebarWorkerActivity.get(id) === activity) sidebarWorkerActivity.delete(id);
      }
      const prevSidebarSig = sidebarListSignature(state.threads);
      const prevCoord = getActiveThread(conversationPanes.coordinator);
      const prevWorker = getActiveThread(conversationPanes.worker);
      const snapshots = reconcileThreadSnapshots(res.threads || [], threadsAtRequest, true);
      const liveListProject = state.projects.find((item) => item.id === projectId);
      if (liveListProject) {
        if (String(liveListProject.updated_at || "") > String(res.project.updated_at || "")) {
          acceptProjectPickerSettings(res.project, liveListProject);
        } else {
          acceptProjectPickerSettings(liveListProject, res.project);
        }
      }
      syncProjectColorCacheEntry(res.project);
      const nextMetaSig = projectMetadataSignature(res.project, res.is_git);

      state.activeProject = res.project;
      state.activeProjectIsGit = Boolean(res.is_git);
      state.threads = snapshots;
      syncActiveProjectSnapshot();
      snapshots.forEach(notifyPendingRequest);
      syncThreadRefLinks();
      if (nextMetaSig !== cachedMetaSig) {
        renderProjectPicker();
      }
      renderProjectTokenSummary();
      if (state.projectPageOpen && keepProjectPage && nextMetaSig !== cachedMetaSig) {
        renderProjectPageHeader();
        if (state.projectPageTab === "settings") void loadProjectPageSettings();
      }

      const coordId = conversationPanes.coordinator.activeThreadId;
      const workerId = conversationPanes.worker.activeThreadId;
      const coordStillExists = !coordId || state.threads.some((t) => t.id === coordId);
      const openWorker = state.threads.find((t) => t.id === workerId);
      const workerStillExists = !workerId || (openWorker && ownerCoordinator(openWorker, state.threads)?.id === coordId);
      const nextSidebarSig = sidebarListSignature(state.threads);
      if (!coordStillExists || (!coordId && state.threads.length)) {
        const nextExplicit = threadId && state.threads.find((t) => t.id === threadId);
        const nextHash = state.threads.find((t) => t.id === threadIdFromHash());
        const nextStored = lastProjectThread(lastThreadId, restoreLast);
        if (threadId && !nextExplicit) toast(tr("thread.notFoundToast"));
        const nextTarget = nextExplicit || nextHash || nextStored || coordinatorThread() || state.threads[0];
        if (nextTarget) {
          await selectThread(nextTarget.id, {
            question: question || (Boolean(nextExplicit) && !messageId && needsUserInput(nextExplicit)),
            messageId: nextExplicit ? messageId : "",
            pushHistory: !target && pushHistory,
            refresh: false,
            keepWorker: false,
            keepProjectPage: state.projectPageOpen && keepProjectPage,
            restoreWorkerId: resolveDesktopWorkerId(projectId, { hashThread: nextExplicit || nextHash, refreshing: false, target: nextTarget, historyWorkerId }),
            cancelPendingSwitch: false,
          });
        }
      } else {
        const implicitWorkerResolved = openWorker?.status === "resolved" && workerId === implicitWorkerId &&
          (focusedPaneName === "coordinator" || (target?.role === "worker" && loadSeq === state.projectLoadSeq));
        if (!implicitWorkerResolved && openWorker && focusedPaneName === "worker" && ownerCoordinator(openWorker, state.threads)?.id !== coordId) {
          await selectThread(workerId);
        } else if (!workerStillExists || implicitWorkerResolved) {
          if (implicitWorkerResolved) clearProjectWorkerPreference(projectId, workerId);
          const fallbackWorkerId = resolveDesktopWorkerId(projectId, { hashThread: null, refreshing: false, target: coordinatorThread() });
          if (fallbackWorkerId) {
            rememberWorker(projectId, state.threads.find((t) => t.id === fallbackWorkerId));
            const workerLoad = hydratePane(conversationPanes.worker, fallbackWorkerId);
            if (state.activeThreadId) writeThreadLocation(state.activeThreadId, false);
            revealOpenSidebarThread(fallbackWorkerId);
            await workerLoad;
          } else {
            closeWorkerConversation();
            if (state.activeThreadId) writeThreadLocation(state.activeThreadId, false);
          }
        } else if (!workerId && desktopConversations?.matches && (
          (historyWorkerId && !initialRestoredWorkerId && coordId === hashThread?.id) ||
          (!cachedHadActiveWorker && !explicitThread && !hashThread)
        )) {
          const savedWorker = historyWorkerId && state.threads.find(t => t.id === historyWorkerId && t.role === "worker");
          const newWorkerId = historyWorkerId
            ? (savedWorker && ownerCoordinator(savedWorker, state.threads)?.id === coordId && savedWorker.id)
            : resolveDesktopWorkerId(projectId, { hashThread: null, refreshing: false, target: coordinatorThread() });
          if (newWorkerId) {
            rememberWorker(projectId, state.threads.find((t) => t.id === newWorkerId));
            const workerLoad = hydratePane(conversationPanes.worker, newWorkerId);
            if (state.activeThreadId) writeThreadLocation(state.activeThreadId, false);
            revealOpenSidebarThread(newWorkerId);
            await workerLoad;
          }
        }
        if (revalidateSeq !== state.projectRevalidateSeq || state.activeProjectId !== projectId) return;
        if (nextSidebarSig !== prevSidebarSig) renderSidebarThreads();
        if (getActiveThread(conversationPanes.coordinator) !== prevCoord || nextMetaSig !== cachedMetaSig) {
          renderChatHeader(conversationPanes.coordinator);
        }
        if (conversationPanes.worker.activeThreadId &&
            (getActiveThread(conversationPanes.worker) !== prevWorker || nextMetaSig !== cachedMetaSig)) {
          renderChatHeader(conversationPanes.worker);
        }
      }
      await selectPromise;
      if (revalidateSeq === state.projectRevalidateSeq && state.activeProjectId === projectId && !state.bootHydratedFromSnapshot) {
        persistBootSnapshot();
      }
      return;
    }

    const threadsAtRequest = (bootRevalidate && bootThreadsAtRequest)
      ? bootThreadsAtRequest
      : new Map(state.threads.map((thread) => [thread.id, thread]));
    const activityAtRequest = new Map(sidebarWorkerActivity);
    if (!refreshing) {
      state.pendingProjectId = projectId;
      renderProjectPicker();
    }
    let res;
    try {
      if (prefetchedSummary) {
        const prefetched = await prefetchedSummary;
        if (prefetched?.ok && prefetched.res) res = prefetched.res;
      }
      if (!res) res = await apiJson(`/api/projects/${projectId}?summary=1`);
    } catch (err) {
      if (loadSeq !== state.projectLoadSeq) return;
      if (!state.projectTransition) {
        state.pendingProjectId = null;
        renderProjectPicker();
      }
      throw err;
    }
    if (loadSeq !== state.projectLoadSeq) return;
    cacheProjectSnapshot(projectId, res);
    state.pendingProjectId = null;
    // The summary may already be in transit when a thread is created or
    // updated. Apply those events to the installed snapshot in arrival order.
    if (state.projectTransition?.updates?.length) {
      for (const [type, data] of state.projectTransition.updates) applyWsEventToProjectSnapshot(projectId, type, data);
      const snapshot = projectSnapshotCache.get(projectId);
      res = { ...res, project: snapshot.project, threads: snapshot.threads };
    }
    let snapshots = res.threads || [];
    if (threadId && !snapshots.some((thread) => thread.id === threadId)) {
      toast(tr("thread.notFoundToast"));
    }
    const deletedHydratedIds = [];
    if (refreshing && state.activeProjectId === projectId) {
      for (const [id, activity] of activityAtRequest) {
        if (sidebarWorkerActivity.get(id) === activity) sidebarWorkerActivity.delete(id);
      }
      if (bootRevalidate) {
        const incomingIds = new Set(snapshots.map((t) => t.id));
        for (const oldId of threadsAtRequest.keys()) {
          if (!incomingIds.has(oldId)) deletedHydratedIds.push(oldId);
        }
      }
      snapshots = reconcileThreadSnapshots(snapshots, threadsAtRequest, bootRevalidate);
    }
    for (const oldId of deletedHydratedIds) forgetThread(oldId);
    state.activeProjectId = projectId;
    if (state.projectTransition) setProjectTransition(state.projectTransition, "refreshing");
    const liveListProject = state.projects.find((item) => item.id === projectId);
    if (liveListProject) {
      if (String(liveListProject.updated_at || "") > String(res.project.updated_at || "")) {
        acceptProjectPickerSettings(res.project, liveListProject);
      } else {
        acceptProjectPickerSettings(liveListProject, res.project);
      }
    }
    syncProjectColorCacheEntry(res.project);
    state.activeProject = res.project;
    state.activeProjectIsGit = Boolean(res.is_git);
    state.threads = snapshots;
    syncActiveProjectSnapshot();
    scheduleProjectReviews(projectId);
    snapshots.forEach(notifyPendingRequest);
    syncThreadRefLinks();
    if (Array.isArray(res.memory)) {
      state.memory = res.memory;
      state.memoryProjectId = projectId;
    } else if (!refreshing || state.memoryProjectId !== projectId) {
      state.memory = [];
      state.memoryProjectId = null;
    }
    if (Array.isArray(res.library)) {
      state.library = res.library;
      state.libraryProjectId = projectId;
    } else if (!refreshing || state.libraryProjectId !== projectId) {
      state.library = [];
      state.libraryProjectId = null;
    }
    writePreference("last_pid", projectId);

    renderProjectPicker();
    renderProjectTokenSummary();
    const keepProjectPage = state.projectPageOpen && !question && !threadId;
    if (keepProjectPage) {
      renderProjectPageHeader();
      ensureProjectPageTabData(state.projectPageTab);
    }

    const explicitThread = threadId && state.threads.find((thread) => thread.id === threadId);
    const hashThreadId = threadIdFromHash();
    const hashThread = state.threads.find((thread) => thread.id === hashThreadId);
    let nextBootWorkerId = null;
    if (bootRevalidate) {
      const openWorkerId = conversationPanes.worker.activeThreadId;
      const openWorker = openWorkerId ? state.threads.find((t) => t.id === openWorkerId) : null;
      const implicitWorkerResolved = Boolean(
        state.bootHydratedImplicitWorkerId &&
        openWorkerId === state.bootHydratedImplicitWorkerId &&
        focusedPaneName === "coordinator" &&
        openWorker?.status === "resolved"
      );
      if (openWorkerId && (!openWorker || implicitWorkerResolved ||
          (focusedPaneName === "coordinator" && ownerCoordinator(openWorker, state.threads)?.id !== conversationPanes.coordinator.activeThreadId))) {
        if (implicitWorkerResolved) clearProjectWorkerPreference(projectId, openWorkerId);
        const fallbackWorkerId = resolveDesktopWorkerId(projectId, {
          hashThread: explicitThread || hashThread,
          refreshing: false,
          target: coordinatorThread(),
        });
        if (fallbackWorkerId) {
          rememberWorker(projectId, state.threads.find((t) => t.id === fallbackWorkerId));
          nextBootWorkerId = fallbackWorkerId;
        } else {
          closeWorkerConversation({ deferSidebar: true });
        }
      } else if (!openWorkerId && !state.bootHydratedHadActiveWorker && desktopConversations?.matches && !explicitThread && !hashThread) {
        const newWorkerId = resolveDesktopWorkerId(projectId, {
          hashThread: null,
          refreshing: false,
          target: coordinatorThread(),
        });
        if (newWorkerId) {
          rememberWorker(projectId, state.threads.find((t) => t.id === newWorkerId));
          nextBootWorkerId = newWorkerId;
        }
      }
    }
    const current = refreshing && state.threads.find((thread) => thread.id === state.activeThreadId);
    const stored = lastProjectThread(lastThreadId, restoreLast);
    const target = explicitThread || (!resetActiveThread && current) || hashThread || current || stored || coordinatorThread() || state.threads[0];
    if (target) {
      const selectPromise = selectThread(target.id, {
        question: question || (Boolean(explicitThread) && !messageId && needsUserInput(explicitThread)),
        messageId: explicitThread ? messageId : "",
        pushHistory,
        refresh: !resetActiveThread,
        keepWorker: refreshing && !nextBootWorkerId && !historyWorkerId,
        keepProjectPage,
        restoreWorkerId: nextBootWorkerId || historyWorkerId || resolveDesktopWorkerId(projectId, { hashThread: explicitThread || hashThread, refreshing, target }),
        cancelPendingSwitch: false,
      });
      const workerIdToRefresh = loadSeq === state.projectLoadSeq && refreshing && !resetActiveThread &&
        target.role === "coordinator" && !nextBootWorkerId && conversationPanes.worker.activeThreadId
        ? conversationPanes.worker.activeThreadId
        : null;
      const workerRefresh = workerIdToRefresh
        ? hydratePane(conversationPanes.worker, workerIdToRefresh, { deferSidebar: true })
        : Promise.resolve();
      await Promise.all([selectPromise, workerRefresh]);
      if (loadSeq === state.projectLoadSeq && bootRevalidate) {
        renderSidebarThreads();
      }
    } else {
      layoutConversations();
      renderSidebarThreads();
      renderChatHeader(conversationPanes.coordinator);
    }
    if (loadSeq === state.projectLoadSeq && !state.bootHydratedFromSnapshot && !skipBootSnapshot) {
      persistBootSnapshot();
    }
    if (!skipRecentRefresh) scheduleRecentThreadsRefresh();
  }

  function snapshotMessageState(messages) {
    return new Map((messages || []).map((m) => [m.id, {
      message: m,
      content: m.content,
      tools: m.tool_calls,
      workTrace: m.work_trace,
      replacement: m[LIVE_REPLACEMENT],
    }]));
  }

  function mergeLiveSuffix(snapshot, live) {
    const end = liveContentSizes.get(live);
    if (end === undefined) return snapshot;
    const encoder = new TextEncoder();
    const suffix = encoder.encode(live.content);
    const start = end - suffix.length;
    const overlap = encoder.encode(snapshot).length - start;
    if (overlap < 0 || overlap >= suffix.length) return snapshot;
    const decoder = new TextDecoder("utf-8", { ignoreBOM: true });
    if (!snapshot.endsWith(decoder.decode(suffix.subarray(0, overlap)))) return snapshot;
    return snapshot + decoder.decode(suffix.subarray(overlap));
  }

  function retainLoadedToolCalls(previous, incoming) {
    let next = incoming;
    if (previous?.work_trace?.length && !next.work_trace?.length) {
      next = { ...next, work_trace: previous.work_trace };
    }
    const tools = previous?.tool_calls;
    if (!tools?.length || previous.tool_calls_omitted || next.tool_calls?.length) return next;
    if (next.tool_calls_omitted && (next.tool_calls_count !== tools.length ||
        tools.some((tool) => tool.status === "running"))) {
      return next;
    }
    return { ...next, tool_calls: tools, tool_calls_count: tools.length, tool_calls_omitted: false };
  }

  function mergeThreadMessages(cached, incoming, messagesAtRequest = snapshotMessageState(cached), options = null) {
    const previousMessageId = options?.previousMessageId || "";
    const preserveOlderPrefix = Boolean(options?.preserveOlderPrefix);
    const cachedList = Array.isArray(cached) ? cached : [];
    const incomingList = Array.isArray(incoming) ? incoming : [];
    const cacheById = new Map(cachedList.map((m) => [m.id, m]));
    const merged = [];
    const seen = new Set();

    // Preserve already-loaded older history when incoming is a contiguous latest-page slice.
    if (preserveOlderPrefix && cachedList.length > 0 && incomingList.length > 0) {
      let olderPrefixCount = 0;
      const firstIncomingIdx = cachedList.findIndex((m) => m?.id === incomingList[0]?.id);
      if (firstIncomingIdx > 0) {
        olderPrefixCount = firstIncomingIdx;
      } else if (firstIncomingIdx < 0 && previousMessageId) {
        const prevIdx = cachedList.findIndex((m) => m?.id === previousMessageId);
        if (prevIdx >= 0) olderPrefixCount = prevIdx + 1;
      }
      for (let i = 0; i < olderPrefixCount; i++) {
        const older = cachedList[i];
        if (!older?.id || seen.has(older.id)) continue;
        seen.add(older.id);
        merged.push(older);
      }
    }

    for (const sm of incomingList) {
      if (!sm?.id || seen.has(sm.id)) continue;
      seen.add(sm.id);
      const cm = cacheById.get(sm.id);
      const prior = messagesAtRequest.get(sm.id);
      if (cm && prior?.message !== cm && cm.status !== "streaming") {
        merged.push(cm);
      } else if (cm && sm.status === "streaming") {
        const liveReplacement = cm[LIVE_REPLACEMENT] && cm[LIVE_REPLACEMENT] !== prior?.replacement;
        const liveContentGrowth = prior && cm.content !== prior.content &&
          (cm.content || "").length > (sm.content || "").length;
        const serverPromoted = !liveReplacement && !liveContentGrowth &&
          (sm.work_trace || []).length > (cm.work_trace || []).length &&
          !(sm.content || "").length;
        const richerText = !cm[LIVE_DELTA_ONLY] && !serverPromoted &&
          (cm.content || "").length > (sm.content || "").length;
        const liveTools = cm.tool_calls !== prior?.tools && (!cm[LIVE_DELTA_ONLY] || cm.tool_calls.length);
        const liveTrace = cm.work_trace !== prior?.workTrace && (!cm[LIVE_DELTA_ONLY] || (cm.work_trace || []).length);
        let content = sm.content;
        if (liveReplacement || richerText) content = cm.content;
        else if (cm[LIVE_DELTA_ONLY]) content = mergeLiveSuffix(sm.content || "", cm);
        const tool_calls = liveTools || (cm.tool_calls || []).length > (sm.tool_calls || []).length
          ? cm.tool_calls
          : sm.tool_calls;
        const serverHasLiveData = Boolean(sm.content) || Boolean((sm.tool_calls || []).length) || Boolean((sm.work_trace || []).length);
        const work_trace = liveTrace
          ? cm.work_trace
          : (serverHasLiveData ? (sm.work_trace || []) : ((cm.work_trace || []).length ? cm.work_trace : (sm.work_trace || [])));
        merged.push({ ...sm, content, tool_calls, tool_calls_count: tool_calls?.length ?? 0, work_trace });
      } else {
        merged.push(retainLoadedToolCalls(cm, sm));
      }
    }
    // Keep messages received over WebSocket while the fetch was in flight.
    for (const cm of cachedList) {
      if (!seen.has(cm.id) && (cm.status === "streaming" || messagesAtRequest.get(cm.id)?.message !== cm)) {
        merged.push(cm);
      }
    }
    return merged;
  }

  function ensureLiveMessage(threadId, messageId) {
    const arr = (state.messagesByThread[threadId] ||= []);
    let m = arr.find((x) => x.id === messageId);
    if (!m) {
      const t = state.threads.find((x) => x.id === threadId);
      m = {
        id: messageId,
        thread_id: threadId,
        role: "assistant",
        author_label: t ? `${t.driver}:${t.model}` : "assistant",
        content: "",
        tool_calls: [],
        work_trace: [],
        usage: {},
        status: "streaming",
        created_at: new Date().toISOString(),
        [LIVE_DELTA_ONLY]: true,
      };
      arr.push(m);
    }
    return m;
  }

  function threadIdFromHash() {
    const prefix = "#thread/";
    const hash = window.location.hash;
    const threadId = hash.startsWith(prefix) ? hash.slice(prefix.length) : "";
    return THREAD_ID.test(threadId) ? threadId : null;
  }

  function jumpToThread(threadId, { fromPreview = false, pushHistory = false } = {}) {
    if (fromPreview && !closeModal("modal-file-preview")) return false;
    if (!state.threads.some((thread) => thread.id === threadId)) {
      toast(tr("thread.notFoundToast"));
      return false;
    }
    setSidebarOpen(false);
    const question = needsUserInput(state.threads.find((thread) => thread.id === threadId));
    void selectThread(threadId, { question, pushHistory });
    return true;
  }

  function renderQuickJumpList(filter = "") {
    const box = $("quickjump-list");
    box.innerHTML = "";
    const q = filter.trim().toLowerCase();
    const matches = state.threads.filter((t) => {
      if (!q) return true;
      return (
        (t.title || "").toLowerCase().includes(q) ||
        displayThreadTitle(t).toLowerCase().includes(q) ||
        (t.driver || "").toLowerCase().includes(q) ||
        (t.model || "").toLowerCase().includes(q) ||
        (t.branch_name || "").toLowerCase().includes(q)
      );
    });
    if (!matches.length) {
      box.innerHTML = `<div style="padding:10px;font-size:12px;color:var(--text-faint)">${escHtml(tr("quickjump.noMatches"))}</div>`;
      return;
    }
    for (const t of matches) {
      const row = renderThreadItem(t);
      row.addEventListener("click", () => closeModal("modal-quickjump"));
      box.appendChild(row);
    }
  }

  let quickJumpSearchTimer;
  let quickJumpSearchRequest;

  function cancelQuickJumpSearch() {
    clearTimeout(quickJumpSearchTimer);
    quickJumpSearchRequest?.abort();
    quickJumpSearchRequest = null;
  }

  function renderQuickJumpSearch() {
    cancelQuickJumpSearch();
    const projectId = state.activeProjectId;
    const query = $("quickjump-input").value.trim();
    const section = $("quickjump-message-section");
    const list = $("quickjump-messages");
    const status = $("quickjump-search-status");
    const globalSection = $("quickjump-global-section");
    const globalList = $("quickjump-global-results");
    const globalStatus = $("quickjump-global-status");
    const hasQuery = [...query].length >= 2;
    const active = Boolean(projectId && hasQuery);
    const showGlobalInitially = Boolean(hasQuery && (state.projects.length > 1 || !projectId));
    list.replaceChildren();
    globalList.replaceChildren();
    section.classList.toggle("hidden", !active);
    globalSection.classList.toggle("hidden", !showGlobalInitially);
    globalStatus.textContent = showGlobalInitially ? tr("quickjump.searchingGlobal") : "";
    if (!hasQuery) return;

    const request = new AbortController();
    quickJumpSearchRequest = request;
    const includeResolved = $("quickjump-include-resolved").checked ? "1" : "0";
    const params = new URLSearchParams({
      q: query,
      include_resolved: includeResolved,
    });
    if (active) status.textContent = tr("quickjump.searching");
    const isCurrent = () => quickJumpSearchRequest === request && state.activeProjectId === projectId;
    quickJumpSearchTimer = setTimeout(async () => {
      const localPromise = active
        ? apiJson(`/api/projects/${projectId}/search?${params}`, { signal: request.signal })
            .then(({ results }) => {
              if (!isCurrent()) return;
              status.textContent = results.length ? "" : tr("quickjump.noMessages");
              for (const hit of results) {
                const button = document.createElement("button");
                button.type = "button";
                button.className = "thread-item quickjump-message";
                button.dataset.messageId = hit.message_id;
                const title = [hit.thread_title, hit.author_label, hit.thread_status === "resolved" && statusLabel(hit.thread_status)]
                  .filter(Boolean).join(" · ");
                button.innerHTML = `<span class="thread-name">${escHtml(title)}</span>
                  <span class="quickjump-snippet">${escHtml(hit.snippet)}</span>`;
                button.addEventListener("click", () => {
                  if (!isCurrent()) return;
                  closeModal("modal-quickjump");
                  setSidebarOpen(false);
                  void selectThread(hit.thread_id, { messageId: hit.message_id, pushHistory: true });
                });
                list.appendChild(button);
              }
            })
            .catch((err) => {
              if (isCurrent()) status.textContent = tr("quickjump.searchFailed", { msg: err.message });
            })
        : Promise.resolve();

      const globalParams = new URLSearchParams({ q: query, include_resolved: includeResolved, limit: "25" });
      if (projectId) globalParams.set("exclude_project_id", projectId);
      const globalPromise = apiJson(`/api/search?${globalParams}`, { signal: request.signal })
        .then(({ threads = [], messages = [] }) => {
          if (!isCurrent()) return;
          const matchedThreads = projectId ? threads.filter((t) => t.project_id !== projectId) : threads;
          const matchedMessages = projectId ? messages.filter((m) => m.project_id !== projectId) : messages;
          const total = matchedThreads.length + matchedMessages.length;
          const visible = showGlobalInitially || total > 0;
          globalSection.classList.toggle("hidden", !visible);
          if (!visible) return;
          globalStatus.textContent = total ? "" : tr("quickjump.noGlobalMatches");
          for (const t of matchedThreads) {
            const button = document.createElement("button");
            button.type = "button";
            button.className = "thread-item quickjump-message";
            button.dataset.globalThreadId = t.id;
            button.dataset.projectId = t.project_id;
            const title = [recentThreadTitle(t), t.status === "resolved" && statusLabel(t.status)].filter(Boolean).join(" · ");
            const summary = t.last_summary ? firstLinePreview(t.last_summary, 110) : (t.branch_name || "");
            button.innerHTML = `<span class="quickjump-row-head">
                ${threadStatusDot(threadIndicatorStatus(t), t.role)}
                <span class="thread-name">${escHtml(title)}</span>
                <span class="quickjump-project-pill" title="${escHtml(t.project_name)}">${escHtml(t.project_name)}</span>
              </span>${summary ? `<span class="quickjump-snippet">${escHtml(summary)}</span>` : ""}`;
            button.addEventListener("click", () => {
              if (!isCurrent()) return;
              closeModal("modal-quickjump");
              void openCrossProjectThread(t.project_id, t.id)
                .catch((err) => toast(tr("error.failed", { msg: err.message })));
            });
            globalList.appendChild(button);
          }
          for (const hit of matchedMessages) {
            const button = document.createElement("button");
            button.type = "button";
            button.className = "thread-item quickjump-message";
            button.dataset.globalMessageId = hit.message_id;
            button.dataset.threadId = hit.thread_id;
            button.dataset.projectId = hit.project_id;
            const title = [hit.thread_title, hit.author_label, hit.thread_status === "resolved" && statusLabel(hit.thread_status)]
              .filter(Boolean).join(" · ");
            button.innerHTML = `<span class="quickjump-row-head">
                <span class="thread-name">${escHtml(title)}</span>
                <span class="quickjump-project-pill" title="${escHtml(hit.project_name)}">${escHtml(hit.project_name)}</span>
              </span>
              <span class="quickjump-snippet">${escHtml(hit.snippet)}</span>`;
            button.addEventListener("click", () => {
              if (!isCurrent()) return;
              closeModal("modal-quickjump");
              void openCrossProjectThread(hit.project_id, hit.thread_id, { messageId: hit.message_id })
                .catch((err) => toast(tr("error.failed", { msg: err.message })));
            });
            globalList.appendChild(button);
          }
        })
        .catch((err) => {
          if (isCurrent() && showGlobalInitially) {
            globalStatus.textContent = tr("quickjump.globalSearchFailed", { msg: err.message });
          }
        });

      await Promise.allSettled([localPromise, globalPromise]);
    }, 180);
  }

  function openQuickJump(filter = "") {
    if ((!state.threads.length && !state.projects.length) || preview.isOpen) return;
    const input = $("quickjump-input");
    input.value = filter.slice(0, input.maxLength);
    $("quickjump-include-resolved").checked = false;
    renderQuickJumpList(input.value);
    renderQuickJumpSearch();
    openModal("modal-quickjump");
    input.focus();
  }

  function focusSearchMessage(pane, search) {
    const box = pane.el("messages-container");
    const row = box.querySelector(`[data-msg-id="${CSS.escape(search.id)}"]`);
    if (!row) {
      toast(tr("quickjump.messageUnavailable"));
      return;
    }
    row.tabIndex = -1;
    row.focus({ preventScroll: true });
    const viewport = box.getBoundingClientRect();
    const target = row.getBoundingClientRect();
    const padding = Math.max(12, (viewport.height - target.height) / 2);
    pane.pendingMessageSend = null;
    box.scrollTo({
      top: box.scrollTop + target.top - viewport.top - padding,
      behavior: window.matchMedia("(prefers-reduced-motion: reduce)").matches ? "instant" : "smooth",
    });
    setTimeout(() => {
      if (pane.messageSearch !== search) return;
      search.highlight = false;
      box.querySelector(".message-search-highlight")?.classList.remove("message-search-highlight");
    }, 2400);
  }

  let conversationHistoryKey;
  let conversationHistoryPosition = 0;
  function writeThreadLocation(threadId, pushHistory) {
    if (!THREAD_ID.test(threadId)) return;
    const hash = `#thread/${threadId}`;
    const workerId = conversationPanes.worker.activeThreadId;
    const same = location.hash === hash && history.state?.terraceProjectId === state.activeProjectId &&
      history.state?.terraceWorkerId === workerId;
    const push = pushHistory && !same;
    const position = (history.state?.terracePosition ?? conversationHistoryPosition) + (push ? 1 : 0);
    if (!same || history.state?.terracePosition !== position) {
      const entry = { ...history.state, terraceProjectId: state.activeProjectId, terraceWorkerId: workerId, terracePosition: position };
      if (push) history.pushState(entry, "", hash);
      else history.replaceState(entry, "", hash);
    }
    const entryKey = window.navigation?.currentEntry?.key;
    const traversed = entryKey && conversationHistoryKey
      ? entryKey !== conversationHistoryKey
      : position !== conversationHistoryPosition;
    conversationHistoryKey = entryKey;
    conversationHistoryPosition = position;
    if (same && !traversed) return;
    // Back/Forward already moved the URL. Persist the selection, including a closed split.
    if (same && !workerId) {
      const key = workerPreferenceKey(state.activeProjectId, getActiveThread(conversationPanes.coordinator));
      if (readPreference(key)) writePreference(key, "");
    }
    writePreference(`last_tid_${state.activeProjectId}`, threadId);
  }

  function resetConversation(pane) {
    if (!pane.activeThreadId) return;
    pane.scrollByThread.set(pane.activeThreadId, pane.hiddenScroll || capturePaneScroll(pane));
    leaveReadVisit(pane);
    closeRuntimePicker(pane);
    closeWorkerGitMenu(pane);
    pane.activeThreadId = null;
    pane.cachedMessages = null;
    pane.cachedHasMore = false;
    pane.pendingOlderAutoLoad = false;
    pane.lastRenderedSignature = "";
    pane.messageSearch = null;
    pane.hiddenScroll = null;
    pane.selectSeq++;
    clearMessageJump(pane);
    syncHistoryLoader(pane, { preserveScroll: false });
    const msgList = pane.el("message-list");
    if (msgList?.dataset) delete msgList.dataset.renderScope;
    msgList.replaceChildren();
    renderComposerReplyBar(pane);
    renderPendingAttachments(pane);
    renderWorkerPlan(pane, null);
    renderWorkerGitBar(pane);
  }

  function cancelPendingProjectSwitch() {
    state.projectLoadSeq++;
    if (state.projectTransition && state.activeProjectId) {
      const projectId = state.activeProjectId;
      state.projectTransition.retry = () => loadProject(projectId, false);
    }
    if (state.pendingProjectId) {
      state.pendingProjectId = null;
      renderProjectPicker();
    }
  }

  function closeWorkerConversation({ navigate = false, focus = false, rememberClosed = false, deferSidebar = false } = {}) {
    if (navigate) cancelPendingProjectSwitch();
    if (rememberClosed && state.activeProjectId) {
      writePreference(workerPreferenceKey(state.activeProjectId, getActiveThread(conversationPanes.coordinator)), "");
    }
    state.workerMaximized = false;
    setWorkerThreadsOpen(false);
    const { coordinator, worker } = conversationPanes;
    resetConversation(worker);
    focusedPaneName = "coordinator";
    if (!deferSidebar) {
      layoutConversations();
      renderSidebarThreads();
    }
    if (isDiffModalOpen()) {
      syncDiffScopeUI();
      renderChangesBranchReview();
      void refreshDiff();
    }
    if (navigate && coordinator.activeThreadId) writeThreadLocation(coordinator.activeThreadId, true);
    if (!deferSidebar && !state.bootHydratedFromSnapshot) scheduleBootSnapshotSave();
    if (focus) coordinator.el("composer-input").focus({ preventScroll: true });
  }

  async function selectThread(threadId, { question = false, messageId = "", pushHistory = false,
    keepWorker = true, keepProjectPage = false, restoreWorkerId = null, refresh = false,
    cancelPendingSwitch = pushHistory } = {}) {
    const thread = state.threads.find((item) => item.id === threadId);
    if (!thread) return;
    if (cancelPendingSwitch) cancelPendingProjectSwitch();
    if (!keepProjectPage && state.projectPageOpen) closeProjectPage({ restoreFocus: false });
    setWorkerThreadsOpen(false);
    if (thread.role === "coordinator" && state.workerMaximized) state.workerMaximized = false;
    const { coordinator, worker } = conversationPanes;
    const pane = thread.role === "worker" ? worker : coordinator;
    const sibling = ownerCoordinator(thread, state.threads);
    const loads = [];
    focusedPaneName = pane === worker ? "worker" : "coordinator";
    const openWorker = getActiveThread(worker);
    const otherOwner = openWorker && ownerCoordinator(openWorker, state.threads)?.id !== thread.id;
    const switchingCoordinator = coordinator.activeThreadId && coordinator.activeThreadId !== thread.id;
    if (pane === coordinator && (!desktopConversations?.matches || !keepWorker || otherOwner || switchingCoordinator)) {
      const id = restoreWorkerId || (keepWorker && switchingCoordinator &&
        resolveDesktopWorkerId(state.activeProjectId, { target: thread }));
      const candidate = desktopConversations?.matches && id && state.threads.find((t) => t.id === id && t.role === "worker");
      const restored = candidate && ownerCoordinator(candidate, state.threads)?.id === thread.id ? candidate : null;
      if (restored) {
        if (worker.activeThreadId !== restored.id) {
          loads.push(hydratePane(worker, restored.id, { deferSidebar: true }));
        }
      } else if (worker.activeThreadId) {
        closeWorkerConversation({ deferSidebar: true, rememberClosed: !otherOwner && cancelPendingSwitch });
      }
    }
    if (pane === worker && sibling && (coordinator.activeThreadId !== sibling.id || refresh)) {
      loads.push(hydratePane(coordinator, sibling.id, { deferSidebar: true }));
    }
    if (pane.activeThreadId !== threadId || messageId || refresh) {
      loads.push(hydratePane(pane, threadId, { question, messageId, deferSidebar: true }));
    } else if (question) {
      loads.push(jumpToQuestion(pane, threadId).catch((err) => toast(tr("error.failed", { msg: err.message }))));
    }
    if (worker.activeThreadId) rememberWorker(state.activeProjectId, getActiveThread(worker));
    layoutConversations();
    writeThreadLocation(threadId, pushHistory);
    renderSidebarThreads();
    revealOpenSidebarThread(isThreadVisibleInPane(worker.activeThreadId) ? worker.activeThreadId : threadId);
    if (!state.bootHydratedFromSnapshot) scheduleBootSnapshotSave();
    if (isDiffModalOpen()) {
      syncDiffScopeUI();
      renderChangesBranchReview();
      void refreshDiff();
    }
    await Promise.all(loads);
  }

  async function openThreadLocation(navigation, previous = null) {
    const id = threadIdFromHash();
    if (!id) return;
    const entry = history.state;
    const local = state.threads.some((thread) => thread.id === id);
    let projectId = local ? state.activeProjectId : entry?.terraceProjectId;
    if (!projectId) {
      projectId = state.recentThreads.find((thread) => thread.id === id)?.project_id;
    }
    if (!projectId) {
      for (const [pid, snapshot] of projectSnapshotCache) {
        if (snapshot.threads.some((thread) => thread.id === id)) {
          projectId = pid;
          break;
        }
      }
    }
    if (!projectId) {
      // A pasted hash has no project identity until its thread lookup resolves.
      previous ??= state.projectTransition?.previous || {
        projectId: displayProjectId() || state.projects[0]?.id,
        resume: !state.activeProjectId && state.pendingProjectId && state.projectTransition?.retry,
        threadId: state.activeThreadId,
        workerId: conversationPanes.worker.activeThreadId,
      };
      const pending = beginProjectTransition(null, () => openThreadLocation(++state.projectLoadSeq, previous));
      if (!pending) return;
      pending.previous = previous;
      pending.restore = () => {
        const url = new URL(location.href);
        url.hash = previous.threadId ? `thread/${previous.threadId}` : "";
        history.replaceState({ ...history.state, terraceProjectId: previous.projectId, terraceWorkerId: previous.workerId }, "", url);
        if (previous.resume) return previous.resume();
        if (previous.projectId) {
          return loadProject(previous.projectId, true, { threadId: previous.threadId, historyWorkerId: previous.workerId });
        }
        // A hash can be opened and cleared before boot has found any project.
        // Release its provisional view so the initial load can select a target.
        state.projectLoadSeq++;
        setProjectTransition(null);
        return runInitialBootLoad();
      };
      try {
        const { thread } = await apiJson(`/api/threads/${id}`);
        if (navigation !== state.projectLoadSeq || threadIdFromHash() !== id) return;
        projectId = thread.project_id;
      } catch (err) {
        if (navigation !== state.projectLoadSeq || state.projectTransition !== pending) return;
        if (err.status === 404) {
          toast(tr("thread.notFoundToast"));
          await pending.restore();
        } else {
          setProjectTransition(pending, "error");
        }
        return;
      }
    }
    if (projectId !== state.activeProjectId || !local) {
      await loadProject(projectId, true, {
        threadId: id, question: true,
        historyWorkerId: entry?.terraceProjectId === projectId ? entry.terraceWorkerId : null,
      });
      return;
    }
    setSidebarOpen(false);
    await selectThread(id, {
      cancelPendingSwitch: true,
      question: needsUserInput(state.threads.find((thread) => thread.id === id)),
      keepWorker: false,
      restoreWorkerId: entry?.terraceProjectId === projectId ? entry.terraceWorkerId : null,
    });
  }

  function sidebarThreadKey(t) {
    if (!t) return "";
    return JSON.stringify([
      t.id, t.title, t.status, threadIndicatorStatus(t), t.parent_thread_id, t.is_default, t.unread_count, t.branch_name, t.worktree_cleaned,
      t.pending_request?.id || "", t.pending_request?.status || "",
      t.plan?.updated_at || "", t.driver || "", t.model || "",
    ]);
  }

  async function hydratePane(pane, threadId, { question = false, messageId = "", deferSidebar = false } = {}) {
    const reqSeq = ++pane.selectSeq;
    const switched = pane.activeThreadId !== threadId;
    const previousScroll = pane.scrollByThread.get(threadId);
    pane.el("message-list").querySelector(".thread-load-error")?.remove();
    if (switched) {
      if (pane.activeThreadId) pane.scrollByThread.set(pane.activeThreadId, pane.hiddenScroll || capturePaneScroll(pane));
      leaveReadVisit(pane);
      pane.hiddenScroll = null;
      pane.pendingOlderAutoLoad = false;
      pane.lastRenderedSignature = "";
      pane.stickToBottom = true;
      clearMessageJump(pane);
      const box = pane.el("messages-container");
      box.scrollTop = 0;
      pane.lastMessageScrollTop = box.scrollTop;
    }
    const search = messageId ? { threadId, id: messageId, earlier: [], highlight: true } : null;
    pane.messageSearch = search;
    pane.activeThreadId = threadId;
    if (!deferSidebar) {
      layoutConversations();
      renderSidebarThreads();
    }
    void refreshSelectedReview(threadId).catch(() => {});
    if (pane === conversationPanes.worker) scheduleWorkerDiffStat(threadId, { delay: 0 });
    // Immediate optimistic render so switching threads feels instant
    const localIdx = state.threads.findIndex((t) => t.id === threadId);
    const cachedEntry = state.loadedThreads.has(threadId) ? null : readThreadCache(threadId);
    pane.cachedMessages = cachedEntry?.messages ?? null;
    pane.cachedHasMore = Boolean(cachedEntry?.hasMore);
    renderChatHeader(pane);
    if (switched) {
      pane.el("composer-input").value = readDraft(threadId);
      setComposerPreview(pane, false);
      renderPendingAttachments(pane);
      renderComposerReplyBar(pane);
      resizeComposerInput(pane);
      renderComposerSlashMenu(pane);
      syncComposerSendReady(pane);
    }
    if (search) pane.stickToBottom = false;
    if (pane.cachedMessages || state.messagesByThread[threadId]) {
      const preSig = messagesRenderSignature(pane, threadId, activeConversationMessages(pane));
      if (preSig !== pane.lastRenderedSignature) renderMessages(pane);
      else syncHistoryLoader(pane);
    } else {
      pane.lastRenderedSignature = "";
      syncHistoryLoader(pane, { preserveScroll: false });
      const msgList = pane.el("message-list");
      if (msgList?.dataset) delete msgList.dataset.renderScope;
      if (state.projectTransition) {
        msgList.replaceChildren(pane.root.querySelector(":scope > .project-transcript-placeholder").cloneNode(true));
      } else {
        msgList.innerHTML = `<div class="thread-loading" style="max-width:600px;margin:60px auto;text-align:center;color:var(--text-faint)">${escHtml(tr("thread.loadingConversation"))}</div>`;
      }
      refreshWorkerPlan(pane, getActiveThread(pane));
    }

    const threadAtRequest = state.threads[localIdx];
    const sidebarSnapBefore = sidebarThreadKey(threadAtRequest);
    const queueAtRequest = state.queueByThread[threadId];
    const messagesAtRequest = snapshotMessageState(state.messagesByThread[threadId]);
    try {
      const query = search ? `?message_id=${encodeURIComponent(search.id)}` : "";
      const res = await apiJson(`/api/threads/${threadId}${query}`);
      if (reqSeq !== pane.selectSeq || pane.activeThreadId !== threadId) return;

      const idx = state.threads.findIndex((t) => t.id === threadId);
      const existingThread = idx >= 0 ? state.threads[idx] : null;
      if (idx >= 0 && (existingThread === threadAtRequest || existingThread?.[BOOT_CACHED_THREAD] ||
          (existingThread?.[SUMMARY_REVALIDATED] && String(existingThread.updated_at || "") <= String(res.thread.updated_at || "")))) {
        const nextThread = res.thread;
        if (existingThread?.plan && (!nextThread.plan || existingThread.plan.updated_at > nextThread.plan.updated_at)) {
          nextThread.plan = existingThread.plan;
        }
        state.threads[idx] = nextThread;
        syncActiveProjectSnapshot();
      } else if (idx < 0 && res.thread.project_id === state.activeProjectId) {
        state.threads.push(res.thread);
        syncActiveProjectSnapshot();
      }
      if (state.queueByThread[threadId] === queueAtRequest) {
        const hydratedQueue = Array.isArray(res.queue)
          ? res.queue.map((item) => (!item.reply_to && localReplyToByQueueId.has(item.id)
            ? { ...item, reply_to: localReplyToByQueueId.get(item.id) }
            : item))
          : [];
        state.queueByThread[threadId] = hydratedQueue;
      }
      const existingBefore = state.messagesByThread[threadId] || [];
      const optimisticPending = existingBefore.filter((m) => m._optimistic);
      const matchedOptimisticIds = new Set();
      const claimedServerIds = new Set();
      const currentQueueIds = new Set((state.queueByThread[threadId] || []).map((item) => item.id));
      const incomingMsgs = (res.messages || []).map((msg) => {
        if (msg.reply_to) return msg;
        const localReply = localReplyToByMsgId.get(msg.id);
        return localReply ? { ...msg, reply_to: localReply } : msg;
      });
      // Match optimistic user sends ONLY against new server messages created after the send (newest first).
      for (const opt of optimisticPending) {
        if (opt._steerQueueId && currentQueueIds.has(opt._steerQueueId)) {
          matchedOptimisticIds.add(opt.id);
          continue;
        }
        for (let i = incomingMsgs.length - 1; i >= 0; i--) {
          const sm = incomingMsgs[i];
          if (!optimisticMatchesServerMessage(opt, sm)) continue;
          const coalesced = Boolean(opt._steered && String(opt.content || "").trim() !== String(sm.content || "").trim());
          if (!coalesced && claimedServerIds.has(sm.id)) continue;
          matchedOptimisticIds.add(opt.id);
          if (!coalesced) claimedServerIds.add(sm.id);
          if (opt.reply_to && !sm.reply_to) {
            localReplyToByMsgId.set(sm.id, opt.reply_to);
            incomingMsgs[i] = { ...sm, reply_to: opt.reply_to };
          }
          break;
        }
      }
      const nowMs = Date.now();
      const keepUnmatchedOptimistic = optimisticPending.filter(
        (opt) => !matchedOptimisticIds.has(opt.id) && (opt._inFlight || nowMs - (opt._sentAtMs || 0) < 30000)
      );
      const existingNonOptimistic = existingBefore.filter((m) => !m._optimistic);
      const hadLoadedHistory = state.loadedThreads.has(threadId);
      const prevOldestId = existingNonOptimistic[0]?.id || "";
      const serverPrevId = typeof res.previous_message_id === "string" ? res.previous_message_id : "";
      const serverHasMore = typeof res.has_more === "boolean" ? res.has_more : Boolean(serverPrevId);
      const mergedMsgs = mergeThreadMessages(
        existingNonOptimistic,
        incomingMsgs,
        messagesAtRequest,
        { previousMessageId: serverPrevId, preserveOlderPrefix: hadLoadedHistory }
      );
      for (const opt of keepUnmatchedOptimistic) {
        if (!mergedMsgs.some((m) => m.id === opt.id)) mergedMsgs.push(opt);
      }
      const oldestIncomingId = incomingMsgs[0]?.id || "";
      const oldestMergedServer = mergedMsgs.find((m) => !m._optimistic && m.id);
      const preservedOlder = Boolean(
        hadLoadedHistory &&
        oldestMergedServer &&
        oldestIncomingId &&
        oldestMergedServer.id !== oldestIncomingId
      );
      const history = getThreadHistoryState(threadId);
      if (!preservedOlder) {
        if (hadLoadedHistory && prevOldestId && oldestIncomingId && prevOldestId !== oldestIncomingId) {
          history.seq++;
          history.loading = false;
        }
        history.hasMore = serverHasMore;
        history.previousMessageId = serverPrevId;
        history.error = false;
      }
      state.messagesByThread[threadId] = mergedMsgs;
      for (const approval of res.approvals || []) rememberApproval(approval);
      if (res.thread.pending_request?.approval) rememberApproval(res.thread.pending_request.approval);
      state.loadedThreads.add(threadId);
      pane.cachedMessages = null;
      pane.cachedHasMore = false;
      if (search) search.earlier = res.earlier_messages || [];
      const opening = !pane.readVisit.ready;
      pane.readVisit.previousMessageId = history.previousMessageId;
      const thread = getActiveThread(pane);
      const messages = state.messagesByThread[threadId];
      const unread = firstUnreadMessage(thread, messages);
      advanceSuppressedReadDivider(thread, messages);
      const hidden = document.hidden || !isPaneVisible(pane);
      if (unread && (opening || hidden || !pane.stickToBottom)) {
        if (opening || !state.readDividerByThread[threadId]) {
          const manual = Boolean(thread.read_watermark_manual);
          state.readDividerByThread[threadId] = { messageId: unread.id, manual, hold: manual };
        }
        if (hidden) {
          pane.stickToBottom = false;
          pane.pendingMessageSend = null;
        }
      }
      pane.readVisit.ready = true;
      if (sidebarThreadKey(thread) !== sidebarSnapBefore) renderSidebarThreads();
      renderChatHeader(pane);
      const nextSig = messagesRenderSignature(pane, threadId, messages);
      const canLandAtDivider = previousScroll?.stick !== false && (switched || pane.stickToBottom);
      let renderOutcome = null;
      if (nextSig !== pane.lastRenderedSignature) {
        renderOutcome = renderMessages(pane, true, {
          smoothArrival: !switched,
          deferDividerLanding: opening && canLandAtDivider && Boolean(state.readDividerByThread[threadId]),
        });
      } else {
        syncHistoryLoader(pane);
        refreshWorkerPlan(pane, thread);
        if (thread?.role === "coordinator") {
          hydrateCoordinatorDispatchRows(pane, threadId, messages, getThreadLookup());
        }
      }
      if (search) {
        focusSearchMessage(pane, search);
      } else {
        const jumped = question && await jumpToQuestion(pane, threadId);
        if (reqSeq !== pane.selectSeq || pane.activeThreadId !== threadId) return;
        if (!jumped && opening && isPaneVisible(pane)) {
          const box = pane.el("messages-container");
          const smoothDivider = Boolean(!switched && renderOutcome?.incremental && renderOutcome.appendedCount > 0);
          const landed = canLandAtDivider && landAtReadDivider(pane, box, { smooth: smoothDivider });
          if (!landed && previousScroll && (!unread || state.readDividerByThread[threadId]?.shown)) {
            restorePaneScroll(pane, previousScroll);
          } else if (!landed && state.readDividerByThread[threadId]?.shown && pane.stickToBottom && pane.messageJumpTarget === null) {
            syncMessageBottom(pane, box);
          }
        }
        markVisibleThreadRead(pane);
        if (pane.pendingOlderAutoLoad) {
          pane.pendingOlderAutoLoad = false;
          const box = pane.el("messages-container");
          if (isPaneVisible(pane) && !pane.stickToBottom && box && box.scrollTop <= OLDER_LOAD_THRESHOLD_PX) {
            maybeAutoLoadOlderMessages(pane);
          }
        }
      }
      cacheThreadMessages(threadId, state.messagesByThread[threadId]);
      if (isDiffModalOpen() && threadId === getDiffThread()?.id) void refreshDiff();
    } catch (err) {
      if (reqSeq !== pane.selectSeq) return;
      const list = pane.el("message-list");
      list.querySelector(".project-transcript-placeholder, .thread-loading")?.remove();
      list.querySelector(".thread-load-error")?.remove();
      const error = document.createElement("div");
      error.className = "thread-load-error";
      error.setAttribute("role", "alert");
      error.textContent = tr("thread.loadFailedToast", { msg: err.message });
      const retry = document.createElement("button");
      retry.type = "button";
      retry.className = "btn btn-ghost btn-xs";
      retry.textContent = tr("boot.retry");
      retry.addEventListener("click", () => {
        error.remove();
        void hydratePane(pane, threadId, { question, messageId });
      });
      error.append(retry);
      list.append(error);
    }
  }

  function forgetThread(threadId, { keepSelection = false } = {}) {
    if (resetModalState?.threadId === threadId) closeModal("modal-reset-session");
    clearProjectWorkerPreference(state.activeProjectId, threadId);
    collapsedWorkerPlans.delete(threadId);
    branchReviews.delete(threadId);
    appliedReviews.delete(threadId);
    workerDiffStats.delete(threadId);
    clearTimeout(workerDiffStatTimers.get(threadId));
    workerDiffStatTimers.delete(threadId);
    workerDiffStatSeq.delete(threadId);
    dismissedGitBars.delete(threadId);
    state.effortPatches.delete(threadId);
    for (const pane of Object.values(conversationPanes)) {
      if (pane.activeThreadId === threadId) {
        resetConversation(pane);
        if (keepSelection) pane.activeThreadId = threadId;
      }
      pane.scrollByThread.delete(threadId);
    }
    sidebarWorkerActivity.delete(threadId);
    for (const id of approvalsByThread.get(threadId)?.keys() || []) approvalSelections.delete(id);
    approvalsByThread.delete(threadId);
    diffReviewDrafts.delete(threadId);
    toolCallsByThread.delete(threadId);
    for (const msg of state.messagesByThread[threadId] || []) {
      if (msg?.id) {
        workTraceUserChoice.delete(msg.id);
        openWorkToolGroups.delete(msg.id);
      }
    }
    state.dismissedSlashDrafts.delete(threadId);
    delete state.readDividerByThread[threadId];
    state.readRequests.delete(threadId);
    delete state.messagesByThread[threadId];
    delete state.historyByThread[threadId];
    delete state.queueByThread[threadId];
    state.submittedDrafts.delete(threadId);
    delete state.draftsByThread[threadId];
    delete state.replyTargets[threadId];
    recentDequeuedRepliesByThread.delete(threadId);
    clearPostSendSync(threadId);
    cleanupPendingUploadsForThread(threadId);
    delete state.attachmentsByThread[threadId];
    delete state.composerOptionsByThread[threadId];
    state.loadedThreads.delete(threadId);
    writeLocal(`terrace_draft_${threadId}`, null);
    writeLocal(`terrace_draft_attachments_${threadId}`, null);
    writeLocal(CACHE_PREFIX + threadId, null);
  }

  // -------------------------------------------------------------------------
  // WebSocket Real-Time Updates
  // -------------------------------------------------------------------------
  function pinUnreadArrival(threadId, message) {
    const pane = paneForThread(threadId);
    if (!pane || message.role === "user") return false;
    const thread = getActiveThread(pane);
    if (typeof thread?.last_read_message_id !== "string" || thread.status === "resolved" ||
        isHiddenTimelineMessage(message, thread.role)) return false;
    handleMessageScroll(pane, pane.el("messages-container"));
    const visible = isPaneVisible(pane) && !document.hidden;
    const pending = pane.pendingMessageSend;
    if (visible && pane.stickToBottom && !pending?.historyBeforeSend) return false;
    const messages = state.messagesByThread[threadId];
    const marker = messages.findIndex((row) => row.id === thread.last_read_message_id);
    if (messages.indexOf(message) <= marker) return false;
    if (visible && pending?.suppressUnread) {
      pending.deferredUnreadId ||= message.id;
      return false;
    }
    // Preserve unread arrivals when the conversation isn't being followed.
    pane.stickToBottom = false;
    clearMessageJump(pane);
    if (!visible) pane.pendingMessageSend = null;
    if (state.readDividerByThread[threadId]) return false;
    const divider = { messageId: message.id };
    state.readDividerByThread[threadId] = divider;
    if (visible && pending) pending.provisionalDivider = divider;
    return true;
  }

  async function refreshWsSnapshot() {
    const wasBootError = state.bootStatus === "error";
    const wasHydrated = state.bootHydratedFromSnapshot;
    const snapshotLoadSeqStart = state.projectLoadSeq;
    const cachedSnapshotUser = state.bootSnapshotUser || readBootSnapshot()?.user || "";
    const bootThreadsAtRequest = wasHydrated
      ? new Map(state.threads.map((thread) => [thread.id, thread]))
      : null;
    if (ppApprovalRuleSettingsOpen()) void refreshProjectPageApprovalRules();
    const metaPromise = !metaLoaded
      ? loadMeta({ showToast: false, suppressUserReset: true })
      : Promise.resolve({ ok: true, user: state.user });
    const projectsPromise = refreshProjects({ deferSnapshotSave: true });
    const [metaResult, projectsResult] = await Promise.allSettled([metaPromise, projectsPromise]);
    const metaOutcome = metaResult.status === "fulfilled" ? metaResult.value : { ok: false, user: "" };
    const userMismatched = Boolean(
      metaOutcome?.ok && hasBootUserMismatch(cachedSnapshotUser, metaOutcome.user)
    );
    if (userMismatched) {
      clearUserScopedCaches({ keepProjects: projectsResult.status === "fulfilled" });
    }
    if (projectsResult.status === "rejected") {
      throw projectsResult.reason;
    }
    for (const cachedPid of Array.from(projectSnapshotCache.keys())) {
      if (cachedPid !== state.activeProjectId) projectSnapshotCache.delete(cachedPid);
    }
    refreshRecentThreads().catch(() => {});
    if (!userMismatched && state.projectTransition) {
      // Finish the requested navigation before fetching the authoritative WS
      // snapshot. Reconnection must not take over the selected thread.
      while (state.projectTransition) {
        const transition = state.projectTransition;
        await transition.finished;
        if (transition === state.projectTransition && transition.failed) {
          if (state.activeProjectId) await transition.retry();
          return;
        }
      }
      return refreshWsSnapshot();
    }
    if (!userMismatched && state.projectLoadSeq !== snapshotLoadSeqStart) {
      state.bootHydratedFromSnapshot = false;
      state.bootNeedsResync = false;
      state.bootStatus = "ready";
      state.bootError = "";
      syncConnectionDot();
      persistBootSnapshot();
      return;
    }
    const activeId = state.activeProjectId;
    if (!userMismatched && activeId && state.projects.some((project) => project.id === activeId)) {
      for (const thread of state.threads) {
        const messages = state.messagesByThread[thread.id];
        if (messages) {
          state.messagesByThread[thread.id] = messages.filter((message) => message.status !== "streaming");
        }
      }
      await loadProject(activeId, false, {
        bootRevalidate: wasHydrated,
        bootThreadsAtRequest,
      });
      state.bootHydratedFromSnapshot = false;
      state.bootNeedsResync = false;
      state.bootStatus = "ready";
      state.bootError = "";
      syncConnectionDot();
      persistBootSnapshot();
      schedulePinnedProjectPrefetch();
      return;
    }
    if (activeId) {
      state.projectLoadSeq++;
      state.projectRevalidateSeq++;
      clearStaleHydratedProject(activeId);
      closeWorkerConversation();
    }
    if (state.projects.length) {
      await loadProject(state.projects[0].id);
      state.bootHydratedFromSnapshot = false;
      state.bootNeedsResync = false;
      state.bootStatus = "ready";
      state.bootError = "";
      syncConnectionDot();
      persistBootSnapshot();
      schedulePinnedProjectPrefetch();
    } else if (activeId || wasBootError || wasHydrated || userMismatched) {
      clearBootSnapshot();
      writePreference("last_pid", null);
      if (threadIdFromHash()) {
        history.replaceState(
          { ...history.state, terraceProjectId: null, terraceWorkerId: null },
          "",
          `${location.pathname}${location.search}`
        );
      }
      state.bootHydratedFromSnapshot = false;
      state.bootNeedsResync = false;
      state.bootStatus = "ready";
      state.bootError = "";
      syncConnectionDot();
      applyActiveProjectAccent(null);
      layoutConversations();
      renderProjectPicker();
      renderSidebarThreads();
      renderChatHeader(conversationPanes.coordinator);
      renderMemory();
      renderLibrary();
    }
  }

  function optimisticAttachmentKey(attachments) {
    if (!Array.isArray(attachments) || !attachments.length) return "";
    return attachments.map((a) => a?.id || a?.filename || "").filter(Boolean).sort().join(",");
  }

  function optimisticMatchesServerMessage(opt, sm, queueIds = null) {
    if (!opt?._optimistic || opt.role !== "user" || sm?.role !== "user") return false;
    if (opt._knownIds?.has(sm.id)) return false;
    if (opt._steerQueueId && Array.isArray(queueIds) && queueIds.includes(opt._steerQueueId)) {
      return true;
    }
    const optText = String(opt.content || "").trim();
    const smText = String(sm.content || "").trim();
    const optAttIds = Array.isArray(opt.attachments)
      ? opt.attachments.map((a) => a?.id || a?.filename || "").filter(Boolean)
      : [];
    const smAttIds = Array.isArray(sm.attachments)
      ? sm.attachments.map((a) => a?.id || a?.filename || "").filter(Boolean)
      : [];
    const smAttSet = new Set(smAttIds);
    const optAtts = optimisticAttachmentKey(opt.attachments);
    const smAtts = optimisticAttachmentKey(sm.attachments);
    if (optText || smText) {
      if (optText === smText) {
        if (!optAttIds.length && !smAttIds.length) return true;
        if (optAttIds.length && smAttIds.length) {
          return opt._steered ? optAttIds.every((id) => smAttSet.has(id)) : optAtts === smAtts;
        }
        return Boolean(opt._steered && !optAttIds.length);
      }
      // Coalesced consecutive steer messages join prompts with "\n\n" and merge attachments.
      if (opt._steered && optText && smText.split("\n\n").includes(optText)) {
        return !optAttIds.length || optAttIds.every((id) => smAttSet.has(id));
      }
      if (opt._steered && !optText && optAttIds.length && optAttIds.every((id) => smAttSet.has(id))) {
        return true;
      }
      return false;
    }
    if (optAtts && optAtts === smAtts) return true;
    return Boolean(opt._steered && optAttIds.length && optAttIds.every((id) => smAttSet.has(id)));
  }

  function createOptimisticUserMessage(threadId, {
    content = "",
    attachments = [],
    replyTo = null,
    steerQueueId = "",
    steered = false,
    inFlight = true,
  } = {}) {
    const arr = (state.messagesByThread[threadId] ||= []);
    const knownIds = new Set(arr.filter((m) => !m._optimistic && m.id).map((m) => m.id));
    const msg = {
      id: `optimistic_${++optimisticMsgSeq}`,
      thread_id: threadId,
      role: "user",
      author_label: state.user || tr("reply.you"),
      content,
      attachments: Array.isArray(attachments) ? attachments.slice() : [],
      reply_to: replyTo || null,
      status: "done",
      created_at: new Date().toISOString(),
      _optimistic: true,
      _inFlight: inFlight,
      _steered: steered,
      _steerQueueId: steerQueueId || "",
      _sentAtMs: Date.now(),
      _knownIds: knownIds,
    };
    arr.push(msg);
    return msg;
  }

  function excludePreviouslyQueuedEcho(threadId, message, queueIds) {
    if (!message?.id || !queueIds?.length) return;
    const sent = state.submittedDrafts.get(threadId);
    // Every contributing queue item predates this send, even if the text matches.
    if (sent && queueIds.every(id => sent.queueIds.has(id))) sent.knownMessageIds.add(message.id);
  }

  function reconcileServerMessage(threadId, incoming, {
    optimisticId = null,
    fallbackReply = null,
    queueIds = null,
    preserveExisting = false,
  } = {}) {
    if (!incoming?.id) return { inserted: false, message: incoming };
    excludePreviouslyQueuedEcho(threadId, incoming, queueIds);
    const arr = (state.messagesByThread[threadId] ||= []);
    let msg = incoming;
    const existingIdx = arr.findIndex((m) => m.id === msg.id);
    const matchingOptIndices = [];
    if (optimisticId) {
      const oi = arr.findIndex((m) => m.id === optimisticId);
      if (oi >= 0) matchingOptIndices.push(oi);
    }
    if (msg.role === "user") {
      for (let i = 0; i < arr.length; i++) {
        if (matchingOptIndices.includes(i)) continue;
        if (optimisticMatchesServerMessage(arr[i], msg, queueIds)) {
          matchingOptIndices.push(i);
          if (!Array.isArray(queueIds) || !queueIds.length) break;
        }
      }
    }
    matchingOptIndices.sort((a, b) => a - b);

    if (existingIdx >= 0) {
      let targetIdx = existingIdx;
      for (let k = matchingOptIndices.length - 1; k >= 0; k--) {
        const oi = matchingOptIndices[k];
        if (oi === targetIdx) continue;
        const optReply = arr[oi].reply_to;
        if (!fallbackReply && optReply) fallbackReply = optReply;
        arr.splice(oi, 1);
        if (oi < targetIdx) targetIdx--;
      }
      if (preserveExisting) {
        return { inserted: false, message: arr[targetIdx] };
      }
      const mergedReply = msg.reply_to || arr[targetIdx].reply_to || fallbackReply || localReplyToByMsgId.get(msg.id) || null;
      if (mergedReply && !msg.reply_to) {
        localReplyToByMsgId.set(msg.id, mergedReply);
        msg = { ...msg, reply_to: mergedReply };
      }
      arr[targetIdx] = msg;
      return { inserted: false, message: msg };
    }

    if (matchingOptIndices.length > 0) {
      const primaryIdx = matchingOptIndices[0];
      const optReply = arr[primaryIdx].reply_to;
      const mergedReply = msg.reply_to || optReply || fallbackReply || localReplyToByMsgId.get(msg.id) || null;
      if (mergedReply && !msg.reply_to) {
        localReplyToByMsgId.set(msg.id, mergedReply);
        msg = { ...msg, reply_to: mergedReply };
      }
      arr[primaryIdx] = msg;
      for (let k = matchingOptIndices.length - 1; k >= 1; k--) {
        arr.splice(matchingOptIndices[k], 1);
      }
      return { inserted: true, message: msg };
    }

    if (!msg.reply_to) {
      let resolvedReply = fallbackReply || localReplyToByMsgId.get(msg.id) || null;
      if (!resolvedReply && msg.role === "user") {
        const incomingText = String(msg.content || "").trim();
        const dequeued = recentDequeuedRepliesByThread.get(threadId);
        if (dequeued?.length) {
          const nowMs = Date.now();
          while (dequeued.length && nowMs - dequeued[0].ts > 15000) dequeued.shift();
          const dIdx = dequeued.findIndex((d) => d.content === incomingText);
          if (dIdx >= 0) {
            resolvedReply = dequeued.splice(dIdx, 1)[0].reply_to;
            localReplyToByMsgId.set(msg.id, resolvedReply);
          }
        }
      }
      if (resolvedReply) {
        localReplyToByMsgId.set(msg.id, resolvedReply);
        msg = { ...msg, reply_to: resolvedReply };
      }
    }
    arr.push(msg);
    return { inserted: true, message: msg };
  }

  function clearPostSendSync(threadId) {
    const timer = postSendSyncTimers.get(threadId);
    if (timer) {
      clearTimeout(timer);
      postSendSyncTimers.delete(threadId);
    }
  }

  function syncThreadIfActive(threadId) {
    const pane = paneForThread(threadId);
    if (!pane || pane.activeThreadId !== threadId) return;
    void hydratePane(pane, threadId);
  }

  function schedulePostSendSync(threadId, {
    action,
    wasLocallyRunning = false,
    hadStreamingMsg = false,
    hasPendingRequest = false,
    wsSeqBeforeSend = 0,
    wsEpochBeforeSend = "",
    wsLastMsgBeforeSend = 0,
  } = {}) {
    const stateContradicted =
      (action === "started" && (wasLocallyRunning || hadStreamingMsg)) ||
      ((action === "steered" || action === "queued") && !wasLocallyRunning && !hasPendingRequest);
    const wsHeardAfterSend = () =>
      state.wsLastMessageAt > wsLastMsgBeforeSend ||
      Boolean(state.lastWsEpoch && state.lastWsEpoch === wsEpochBeforeSend && state.lastWsSeq > wsSeqBeforeSend);

    clearPostSendSync(threadId);
    if (stateContradicted) {
      syncThreadIfActive(threadId);
      verifyWsLiveness({ resyncOnReconnect: true });
      return;
    }
    if (wsHeardAfterSend()) return;
    const syncDelay = wsTiming("postSendSyncMs", WS_DEFAULT_POST_SEND_SYNC_MS);
    const timer = setTimeout(() => {
      postSendSyncTimers.delete(threadId);
      if (wsHeardAfterSend()) return;
      verifyWsLiveness({ resyncOnReconnect: true });
      const msgs = state.messagesByThread[threadId] || [];
      const currentThread = state.threads.find((t) => t.id === threadId);
      const needsThreadRefresh =
        msgs.some((m) => m._optimistic) ||
        (action === "started" && !isThreadRunning(currentThread)) ||
        action === "steered";
      if (needsThreadRefresh) syncThreadIfActive(threadId);
    }, syncDelay);
    postSendSyncTimers.set(threadId, timer);
  }

  function clearWsPongTimer() {
    if (state.wsPongTimer) {
      clearTimeout(state.wsPongTimer);
      state.wsPongTimer = null;
    }
  }

  function clearWsTimers() {
    if (state.wsPingTimer) {
      clearInterval(state.wsPingTimer);
      state.wsPingTimer = null;
    }
    clearWsPongTimer();
    if (state.wsReconnectTimer) {
      clearTimeout(state.wsReconnectTimer);
      state.wsReconnectTimer = null;
    }
  }

  function scheduleWsReconnect(delayMs) {
    if (state.wsReconnectTimer) clearTimeout(state.wsReconnectTimer);
    state.wsReconnectTimer = setTimeout(() => {
      state.wsReconnectTimer = null;
      connectWs();
    }, delayMs);
  }

  function syncConnectionDot() {
    const dot = $("conn-dot");
    if (!dot) return;
    const wsOpen = state.ws?.readyState === WebSocket.OPEN;
    if (state.bootNeedsResync) {
      dot.className = "conn-dot err";
      if (dot.dataset) dot.dataset.stale = "true";
      const label = tr("boot.staleIndicator");
      dot.title = label;
      dot.setAttribute?.("aria-label", label);
      return;
    }
    if (dot.dataset) delete dot.dataset.stale;
    dot.title = tr("conn.status");
    dot.removeAttribute?.("aria-label");
    if (wsOpen) dot.className = "conn-dot ok";
    else if (state.wsEverOpened) dot.className = "conn-dot err";
    else dot.className = "conn-dot";
  }

  function forceReconnectWs({ resync = false, delayMs = 0 } = {}) {
    const prev = state.ws;
    state.ws = null;
    clearWsTimers();
    if (resync) state.wsNeedsSnapshot = true;
    const dot = $("conn-dot");
    if (dot) dot.className = "conn-dot err";
    if (prev) {
      try { prev.close(); } catch {}
    }
    state.wsRetryMs = wsTiming("retryBaseMs", WS_DEFAULT_RETRY_BASE_MS);
    if (delayMs > 0) scheduleWsReconnect(delayMs);
    else connectWs();
  }

  function sendWsPing(ws = state.ws) {
    if (!ws || state.ws !== ws || ws.readyState !== WebSocket.OPEN) return false;
    if (state.wsPongTimer) return true;
    try {
      ws.send("ping");
    } catch {
      forceReconnectWs({ resync: true });
      return false;
    }
    const timeoutMs = wsTiming("pongTimeoutMs", WS_DEFAULT_PONG_TIMEOUT_MS);
    state.wsPongTimer = setTimeout(() => {
      state.wsPongTimer = null;
      if (state.ws !== ws) return;
      forceReconnectWs({ resync: true });
    }, timeoutMs);
    return true;
  }

  function verifyWsLiveness({ resyncOnReconnect = true } = {}) {
    const ws = state.ws;
    if (!ws || ws.readyState === WebSocket.CLOSED || ws.readyState === WebSocket.CLOSING) {
      forceReconnectWs({ resync: resyncOnReconnect });
      return;
    }
    if (ws.readyState === WebSocket.OPEN) {
      sendWsPing(ws);
    }
  }

  function applyWsHello(data) {
    const previousEpoch = state.lastWsEpoch;
    const nextEpoch = typeof data?.epoch === "string" ? data.epoch : "";
    const latestSeq = Number.isSafeInteger(data?.latest_seq) ? data.latest_seq : 0;
    const replayed = Number.isSafeInteger(data?.replayed) && data.replayed > 0 ? data.replayed : 0;
    const epochChanged = Boolean(previousEpoch && nextEpoch && previousEpoch !== nextEpoch);
    const mustResync = Boolean(data?.resync_required || state.wsNeedsSnapshot || epochChanged);
    if (mustResync) {
      const needsSnapshot = Boolean(previousEpoch || state.wsNeedsSnapshot || (state.activeProjectId && !bootLoadInFlight));
      if (nextEpoch) state.lastWsEpoch = nextEpoch;
      state.lastWsSeq = latestSeq;
      return needsSnapshot;
    }
    if (nextEpoch) {
      const replayBase = Math.max(0, latestSeq - replayed);
      if (state.lastWsEpoch !== nextEpoch) {
        state.lastWsEpoch = nextEpoch;
        state.lastWsSeq = replayBase;
      } else if (!Number.isSafeInteger(state.lastWsSeq) || state.lastWsSeq > replayBase) {
        state.lastWsSeq = replayBase;
      }
    }
    return false;
  }

  function connectWs() {
    clearWsTimers();
    const prev = state.ws;
    if (prev && (prev.readyState === WebSocket.OPEN || prev.readyState === WebSocket.CONNECTING)) {
      state.ws = null;
      try { prev.close(); } catch {}
    }
    const proto = location.protocol === "https:" ? "wss://" : "ws://";
    const cursor = state.lastWsEpoch && !state.wsNeedsSnapshot
      ? "?" + new URLSearchParams({ epoch: state.lastWsEpoch, after_seq: String(state.lastWsSeq) })
      : "";
    const url = `${proto}${location.host}${API("/ws")}${cursor}`;
    const ws = new WebSocket(url);
    state.ws = ws;

    function resync() {
      state.wsNeedsSnapshot = true;
      refreshWsSnapshot().then(() => {
        if (state.ws === ws) state.wsNeedsSnapshot = false;
      }).catch(() => {
        if (state.ws === ws) ws.close();
      });
    }

    ws.onopen = () => {
      if (state.ws !== ws) return;
      state.wsEverOpened = true;
      state.wsLastMessageAt = Date.now();
      state.wsRetryMs = wsTiming("retryBaseMs", WS_DEFAULT_RETRY_BASE_MS);
      syncConnectionDot();
      if (state.wsPingTimer) clearInterval(state.wsPingTimer);
      state.wsPingTimer = setInterval(() => {
        sendWsPing(ws);
      }, wsTiming("pingIntervalMs", WS_DEFAULT_PING_INTERVAL_MS));
    };
    ws.onclose = () => {
      if (state.ws !== ws) return;
      clearWsTimers();
      syncConnectionDot();
      const retryDelay = state.wsRetryMs;
      state.wsRetryMs = Math.min(state.wsRetryMs * 1.6, wsTiming("retryMaxMs", WS_DEFAULT_RETRY_MAX_MS));
      scheduleWsReconnect(retryDelay);
    };
    ws.onerror = () => {
      if (state.ws !== ws) return;
      try { ws.close(); } catch {}
    };

    ws.onmessage = (ev) => {
      if (state.ws !== ws) return;
      state.wsLastMessageAt = Date.now();
      clearWsPongTimer();
      if (ev.data === "pong") return;
      let msg;
      try {
        msg = JSON.parse(ev.data);
      } catch {
        return;
      }
      const { type, data, epoch, seq } = msg;
      if (type === "pong" || type === "ws.pong") return;
      if (type === "ws.hello") {
        if (applyWsHello(data)) resync();
        return;
      }
      if (epoch === state.lastWsEpoch && Number.isSafeInteger(seq)) {
        if (seq <= state.lastWsSeq) return;
        const missedEvents = state.lastWsSeq > 0 && seq > state.lastWsSeq + 1;
        state.lastWsSeq = seq;
        if (missedEvents) resync();
      }
      if (!data) return;

      if (type === "projects.reordered") {
        if (Array.isArray(data.projects)) {
          projectPicker.revision++;
          state.projects = preserveNewerProjectPickerSettings(data.projects);
          syncProjectColorCache(state.projects);
          renderProjectPicker();
          if (!state.bootHydratedFromSnapshot) scheduleBootSnapshotSave();
        } else {
          refreshProjects().catch(() => {});
        }
        return;
      }
      if (type === "projects.updated") {
        if (Array.isArray(data.projects)) {
          applyBulkProjectsUpdate(data.projects);
        } else {
          refreshProjects().catch(() => {});
        }
        return;
      }
      if (type === "project.created" || type === "project.updated" || type === "project.deleted") {
        if (type === "project.created" && data.project) {
          syncProjectColorCacheEntry(data.project);
        }
        if (type === "project.updated" && data.project) {
          const project = state.projects.find((item) => item.id === data.project.id);
          const changed = acceptProjectPickerSettings(project, data.project);
          syncProjectColorCacheEntry(project || data.project);
          const pending = pendingProjectPins.get(data.project.id);
          if (pending && project?.pinned === pending.pinned) pending.optimistic = false;
          applyWsEventToProjectSnapshot(data.project.id, type, data);
          if (data.project.id === state.activeProjectId &&
              acceptProjectPickerSettings(state.activeProject, data.project)) {
            syncActiveProjectSnapshot();
            for (const pane of Object.values(conversationPanes)) renderChatHeader(pane);
            renderProjectPicker();
          } else if (changed) renderProjectPicker();
          if (data.project.pinned && data.project.id !== state.activeProjectId && !projectSnapshotCache.has(data.project.id)) {
            schedulePinnedProjectPrefetch(400);
          }
        }
        if (type === "project.deleted") {
          projectSnapshotCache.delete(data.project_id);
          clearProjectThreadPreferences(data.project_id);
          pendingProjectColors.delete(data.project_id);
          pendingProjectApprovalModes.delete(data.project_id);
          pendingProjectCoordModes.delete(data.project_id);
          writeStoredProjectColor(data.project_id, "");
          clearTimeout(reviewTimers.get(data.project_id));
          reviewTimers.delete(data.project_id);
          reviewRequests.delete(data.project_id);
          if (data.project_id === state.activeProjectId) {
            state.threads.forEach((thread) => forgetThread(thread.id));
            clearBootSnapshot();
          }
        } else if (type === "project.updated") {
          scheduleProjectReviews(data.project?.id);
        }
        refreshProjects().catch(() => {});
        scheduleRecentThreadsRefresh();
        return;
      }
      if (type === "thread.updated" || type === "thread.created" || type === "thread.deleted" || type === "thread.read") {
        if (type !== "thread.read") {
          refreshProjects().catch(() => {});
        }
        scheduleRecentThreadsRefresh();
      }
      if (type === "thread.updated") notifyPendingRequest(data.thread);
      if (type === "approval.rules.updated") {
        if (ppApprovalRuleSettingsOpen(data.project_id)) void refreshProjectPageApprovalRules();
      }
      if (data.project_id && data.project_id !== state.activeProjectId) {
        // The sender can leave this project before the POST response arrives.
        if (state.submittedDrafts.has(data.thread_id)) {
          if (type === "message.created") {
            excludePreviouslyQueuedEcho(data.thread_id, data.message, data.queue_ids);
            confirmComposerEcho(data.thread_id, [data.message], []);
          }
          if (type === "queue.updated") confirmComposerEcho(data.thread_id, [], data.queue || []);
        }
        applyWsEventToProjectSnapshot(data.project_id, type, data);
        return;
      }

      if (type === "thread.created") {
        if (!state.threads.some((t) => t.id === data.thread.id)) {
          state.threads.splice(1, 0, data.thread);
          syncActiveProjectSnapshot();
          syncThreadRefLinks();
          renderSidebarThreads();
          if (data.thread.role === "worker") toast(tr("thread.spawnedToast", { title: data.thread.title }));
        }
        scheduleProjectReviews(data.project_id);
      } else if (type === "thread.updated") {
        const idx = state.threads.findIndex((t) => t.id === data.thread.id);
        const previous = state.threads[idx];
        const updated = data.thread;
        if (!previous?.[BOOT_CACHED_THREAD] && updated.updated_at < previous?.updated_at) return;
        if (previous?.plan && (!updated.plan || previous.plan.updated_at > updated.plan.updated_at)) {
          updated.plan = previous.plan;
        }
        const wasResolved = previous?.status === "resolved";
        const wasRunning = isThreadRunning(previous);
        if (updated.role === "worker" && !isThreadRunning(updated)) {
          sidebarWorkerActivity.set(updated.id, {});
        }
        if (idx >= 0) state.threads[idx] = updated;
        else state.threads.push(updated);
        scheduleProjectReviews(data.project_id);
        if (state.activeProjectId && updated.role === "worker") {
          if (updated.status === "resolved") {
            clearProjectWorkerPreference(state.activeProjectId, updated.id);
          } else if (wasResolved && conversationPanes.worker?.activeThreadId === updated.id) {
            rememberWorker(state.activeProjectId, updated);
          }
        }
        syncActiveProjectSnapshot();
        syncThreadRefLinks();
        refreshDispatchPlanPopover(updated.id);
        renderSidebarThreads();
        const pane = paneForThread(updated.id);
        // An ownerless worker already reports to the default Coordinator. Its
        // first explicit assignment there should preserve the mounted transcript.
        if (pane === conversationPanes.worker &&
            ownerCoordinator(updated, state.threads)?.id !== conversationPanes.coordinator.activeThreadId) {
          const target = focusedPaneName === "worker" ? updated : getActiveThread(conversationPanes.coordinator);
          if (target) void selectThread(target.id);
        }
        if (pane) {
          renderChatHeader(pane);
          if (updated.status === "resolved") void refreshSelectedReview(updated.id).catch(() => {});
          if (wasResolved !== (updated.status === "resolved")) {
            if (updated.status === "resolved") delete state.readDividerByThread[updated.id];
            renderMessages(pane);
          } else if (updated.plan !== previous?.plan) {
            refreshWorkerPlan(pane, updated);
          }
          if (updated.role === "worker" && !isThreadRunning(updated) &&
              (wasRunning || updated.status === "done") && pane === conversationPanes.worker) {
            scheduleWorkerDiffStat(updated.id, { delay: 180, resetDismiss: true });
          }
          if (isDiffModalOpen() && updated.id === getDiffThread()?.id && !isThreadRunning(updated)) void refreshDiff();
        }
        renderProjectTokenSummary();
      } else if (type === "thread.plan") {
        const index = state.threads.findIndex((thread) => thread.id === data.thread_id);
        const thread = state.threads[index];
        if (!thread || !data.plan || thread.plan?.updated_at > data.plan.updated_at) return;
        const updated = { ...thread, plan: data.plan };
        state.threads[index] = updated;
        refreshDispatchPlanPopover(updated.id);
        syncActiveProjectSnapshot();
        renderSidebarThreads();
        const pane = paneForThread(updated.id);
        if (pane) refreshWorkerPlan(pane, updated);
      } else if (type === "thread.read") {
        applyThreadRead(data);
      } else if (type === "thread.deleted") {
        state.threads = state.threads.filter((t) => t.id !== data.thread_id);
        scheduleProjectReviews(data.project_id);
        hideDispatchPlanPopoverIf(data.thread_id);
        syncActiveProjectSnapshot();
        syncThreadRefLinks();
        const pane = paneForThread(data.thread_id);
        const closeSplit = pane === conversationPanes.worker && hasSplitView();
        forgetThread(data.thread_id, { keepSelection: Boolean(pane && !closeSplit) });
        if (closeSplit) closeWorkerConversation({ navigate: true });
        else if (pane === conversationPanes.coordinator) {
          const next = getActiveThread(conversationPanes.worker) || defaultCoordinator(state.threads);
          if (next) void selectThread(next.id);
        } else if (pane) renderChatHeader(pane);
        renderSidebarThreads();
      } else if (type === "approval.updated") {
        applyApprovalUpdate(data.approval);
      } else if (type === "queue.updated") {
        confirmComposerEcho(data.thread_id, [], data.queue || []);
        updateComposerQueue(data.thread_id, data.queue || []);
      } else if (type === "message.created") {
        const arr = (state.messagesByThread[data.thread_id] ||= []);
        const existingIdx = arr.findIndex((m) => m.id === data.message?.id);
        if (existingIdx >= 0 && data.message?.status === "streaming") return;
        const { message: incoming } = reconcileServerMessage(data.thread_id, data.message, {
          queueIds: data.queue_ids,
        });
        confirmComposerEcho(data.thread_id, [incoming], []);
        const pane = paneForThread(data.thread_id);
        if (pane) {
          if (existingIdx < 0) pinUnreadArrival(data.thread_id, incoming);
          renderMessages(pane, true, { smoothArrival: true });
          if (isUnreadMessage(incoming)) markVisibleThreadRead(pane);
        }
      } else if (type === "message.delta") {
        const m = ensureLiveMessage(data.thread_id, data.message_id);
        if (m.status !== "streaming") return;
        if (Number.isSafeInteger(data.content_bytes)) {
          // A thread fetched while disconnected can already include replayed text.
          const bytes = liveContentSizes.get(m) ?? new TextEncoder().encode(m.content || "").length;
          if (bytes >= data.content_bytes) return;
          liveContentSizes.set(m, data.content_bytes);
        }
        m.content = (m.content || "") + data.delta;
        scheduleWorkerPreview(data);
        updateStreamingMessageDom(data.thread_id, data.message_id, true);
      } else if (type === "message.replace") {
        const m = ensureLiveMessage(data.thread_id, data.message_id);
        if (m.status !== "streaming") return;
        m.content = data.content || "";
        liveContentSizes.delete(m);
        m[LIVE_REPLACEMENT] = Symbol();
        delete m[LIVE_DELTA_ONLY];
        scheduleWorkerPreview(data);
        updateStreamingMessageDom(data.thread_id, data.message_id, true);
      } else if (type === "message.trace") {
        const m = ensureLiveMessage(data.thread_id, data.message_id);
        if (m.status !== "streaming") return;
        m.work_trace = data.work_trace || [];
        scheduleWorkerPreview(data);
        updateStreamingMessageDom(data.thread_id, data.message_id, "trace");
      } else if (type === "message.tool") {
        const m = ensureLiveMessage(data.thread_id, data.message_id);
        if (m.status !== "streaming") return;
        m.tool_calls = data.tool_calls || [];
        m.tool_calls_count = m.tool_calls.length;
        m.tool_calls_omitted = false;
        if (Array.isArray(data.work_trace)) m.work_trace = data.work_trace;
        scheduleWorkerPreview(data);
        updateStreamingMessageDom(data.thread_id, data.message_id, "tools");
      } else if (type === "message.done" || type === "message.updated") {
        const arr = (state.messagesByThread[data.thread_id] ||= []);
        const idx = arr.findIndex((x) => x.id === data.message.id);
        const message = retainLoadedToolCalls(arr[idx], data.message);
        if (idx >= 0) arr[idx] = message;
        else arr.push(message);
        const pane = paneForThread(data.thread_id);
        if (pane) {
          const active = getActiveThread(pane);
          const settled = message.status !== "streaming";
          const pinned = settled && pinUnreadArrival(data.thread_id, message);
          if (pinned || state.readDividerByThread[data.thread_id] ||
              (settled && active?.role === "coordinator" && message.status !== "interrupted")) {
            renderMessages(pane, true, { smoothArrival: true });
          } else {
            updateStreamingMessageDom(data.thread_id, message.id, false);
          }
          if (settled) markVisibleThreadRead(pane);
        }
        if (state.loadedThreads.has(data.thread_id)) cacheThreadMessages(data.thread_id, arr);
      } else if (type === "memory.updated" || type === "memory.deleted") {
        if (state.projectPageOpen && state.projectPageTab === "memory") void refreshMemory();
        else state.memoryProjectId = null;
      } else if (type === "library.updated" || type === "library.deleted") {
        if (state.projectPageOpen && state.projectPageTab === "library") void refreshLibrary();
        else state.libraryProjectId = null;
      }
    };
  }

  // -------------------------------------------------------------------------
  // Modals & User Actions
  // -------------------------------------------------------------------------
  function openModal(id) {
    if (id !== "project-page" && projectPageOpenPending) {
      projectPageOpenSeq++;
      projectPageOpenPending = false;
    }
    $(id).classList.remove("hidden");
  }
  function closeModal(id, options = {}) {
    if (id === "modal-file-preview" && !preview.canDiscardFileDraft()) return false;
    $(id).classList.add("hidden");
    if (id === "project-page") {
      projectPageOpenSeq++;
      projectPageOpenPending = false;
      state.projectPageOpen = false;
      const returnFocus = projectPageReturnFocus;
      projectPageReturnFocus = null;
      if (options.restoreFocus !== false) {
        const resolved = typeof returnFocus === "function" ? returnFocus() : returnFocus;
        const fallback = $("btn-toggle-sidebar")?.checkVisibility?.()
          ? $("btn-toggle-sidebar")
          : $("btn-project-switcher");
        const target = resolved?.isConnected && resolved.checkVisibility?.() ? resolved : fallback;
        target?.focus({ preventScroll: true });
      }
    }
    if (id === "modal-quickjump") cancelQuickJumpSearch();
    if (id === "modal-project") {
      resetNewWorkspacePanel();
      projectModalColor = "";
    }
    if (id === "modal-usage") usage.close();
    if (id === "modal-image") preview.closeImage();
    if (id === "modal-library") {
      const media = $("lib-modal-media");
      if (media) {
        media.classList.add("hidden");
        media.replaceChildren();
      }
      $("lib-modal-content")?.classList.remove("hidden");
    }
    if (id === "modal-file-preview") preview.closeFile();
    if (id === "modal-open-file") preview.closePicker();
    if (id === "modal-diff") {
      diffTargetThreadId = null;
      for (const pane of Object.values(conversationPanes)) {
        pane.el("btn-open-diff").classList.remove("is-active");
      }
      if (diffReturnFocus?.checkVisibility?.()) diffReturnFocus.focus();
      diffReturnFocus = null;
    }
    if (id === "modal-reset-session") {
      const returnFocus = resetModalState?.returnFocus;
      resetModalState = null;
      $("reset-session-form").dataset.threadId = "";
      if (returnFocus?.checkVisibility?.()) returnFocus.focus();
    }
    return true;
  }

  let newWorkspaceRequest = null;

  function renderWorkspaceSuggestions() {
    const chips = $("workspace-suggestions");
    const suggestions = [
      ...state.recentWorkspaces,
      ...state.workspaceSuggestions.filter((w) => !state.recentWorkspaces.some((recent) => recent.path === w.path)),
    ];
    chips.innerHTML = "";
    for (const w of suggestions.slice(0, 12)) {
      const b = document.createElement("button");
      b.type = "button";
      b.className = "chip";
      b.textContent = w.name;
      b.title = w.path;
      b.addEventListener("click", () => {
        $("pf-workspace").value = w.path;
        if (!$("pf-name").value.trim()) $("pf-name").value = w.name;
      });
      chips.appendChild(b);
    }
  }

  async function refreshWorkspaceSuggestions() {
    try {
      const res = await apiJson("/api/fs/suggest");
      state.workspaceSuggestions = res.workspaces || [];
      state.workspaceRoot = res.default_root || "";
      $("nw-root").textContent = state.workspaceRoot;
      $("nw-root-hint").classList.toggle("hidden", !state.workspaceRoot);
      renderWorkspaceSuggestions();
    } catch (_) {}
  }

  function hasNoInstalledDrivers() {
    return state.catalog.drivers.length > 0 && state.catalog.drivers.every((driver) => driver.available === false);
  }

  function setWorkspaceCreationPending(pending) {
    $("btn-create-workspace").disabled = pending;
    const submitBtn = $("project-form").querySelector('button[type="submit"]');
    if (submitBtn) submitBtn.disabled = pending || hasNoInstalledDrivers();
  }

  function resetNewWorkspacePanel() {
    newWorkspaceRequest = null;
    $("new-workspace-panel").classList.add("hidden");
    $("btn-toggle-new-workspace").setAttribute("aria-expanded", "false");
    $("nw-path").value = "";
    $("nw-init-git").checked = true;
    setWorkspaceCreationPending(false);
  }

  function toggleNewWorkspacePanel() {
    if (!$("new-workspace-panel").classList.contains("hidden")) {
      resetNewWorkspacePanel();
      return;
    }
    const input = $("nw-path");
    if (!input.value) {
      input.value = $("pf-name").value.normalize("NFKC").toLowerCase()
        .replace(/[^\p{L}\p{N}]+/gu, "-").replace(/^-|-$/g, "");
    }
    $("new-workspace-panel").classList.remove("hidden");
    $("btn-toggle-new-workspace").setAttribute("aria-expanded", "true");
    input.focus();
    input.select();
  }

  async function createWorkspace() {
    if (newWorkspaceRequest) return;
    const input = $("nw-path");
    const path = input.value.trim();
    if (!path) {
      toast(tr("workspace.pathRequired"));
      input.focus();
      return;
    }

    const currentPath = $("pf-workspace").value;
    setWorkspaceCreationPending(true);
    const request = apiJson("/api/fs/workspaces", {
      method: "POST",
      body: JSON.stringify({ path, init_git: $("nw-init-git").checked }),
    });
    newWorkspaceRequest = request;
    try {
      const { workspace } = await request;
      if (newWorkspaceRequest !== request) return;
      state.recentWorkspaces = [
        workspace,
        ...state.recentWorkspaces.filter((w) => w.path !== workspace.path),
      ].slice(0, 12);
      renderWorkspaceSuggestions();
      void refreshWorkspaceSuggestions();

      if ($("pf-workspace").value === currentPath) {
        $("pf-workspace").value = workspace.path;
        if (!$("pf-name").value.trim()) $("pf-name").value = workspace.name;
      }
      const focusWasInPanel = $("new-workspace-panel").contains(document.activeElement);
      resetNewWorkspacePanel();
      if (focusWasInPanel) $("pf-workspace").focus();
      const key = workspace.created ? "workspace.createdToast" : "workspace.existingToast";
      toast(tr(key, { path: workspace.path }));
    } catch (err) {
      if (newWorkspaceRequest === request) toast(tr("error.generic", { msg: err.message }));
    } finally {
      if (newWorkspaceRequest === request) {
        newWorkspaceRequest = null;
        setWorkspaceCreationPending(false);
      }
    }
  }

  function availableRuntime(defaultDriver, defaultModel) {
    const installed = state.catalog.drivers.filter((driver) => driver.available !== false);
    if (installed.some((driver) => driver.id === defaultDriver)) return [defaultDriver, defaultModel];
    return [installed[0]?.id || "", ""];
  }

  function renderProjectRuntimeFields(editProject, prefix = "pf", formId = "project-form") {
    const d = state.catalog.defaults || {};
    const [cDrv, cMod] = editProject
      ? [editProject.coordinator_driver, editProject.coordinator_model]
      : availableRuntime(d.coordinator_driver, d.coordinator_model);
    const [wDrv, wMod] = editProject
      ? [editProject.worker_driver, editProject.worker_model]
      : availableRuntime(d.worker_driver, d.worker_model);
    const cMatched = cDrv ? findCatalogModel(cDrv, cMod) : null;
    const wMatched = wDrv ? findCatalogModel(wDrv, wMod) : null;
    const cEffort = cMatched && isGroupedEffortModel(cMatched.model)
      ? groupedVariantEffort(cMatched, editProject?.coordinator_effort)
      : (editProject?.coordinator_effort || "");
    const wEffort = wMatched && isGroupedEffortModel(wMatched.model)
      ? groupedVariantEffort(wMatched, editProject?.worker_effort)
      : (editProject?.worker_effort || "");

    populateDriverSelect($(`${prefix}-coord-driver`), cDrv);
    populateDriverSelect($(`${prefix}-worker-driver`), wDrv);
    if (cDrv) populateModelSelect($(`${prefix}-coord-model`), cDrv, cMod, { resolveVariant: true });
    else $(`${prefix}-coord-model`).replaceChildren();
    if (wDrv) populateModelSelect($(`${prefix}-worker-model`), wDrv, wMod, { resolveVariant: true });
    else $(`${prefix}-worker-model`).replaceChildren();
    populateEffortSelect($(`${prefix}-coord-effort`), cDrv, cEffort, $(`${prefix}-coord-model`).value, { disableWhenEmpty: true });
    populateEffortSelect($(`${prefix}-worker-effort`), wDrv, wEffort, $(`${prefix}-worker-model`).value, { disableWhenEmpty: true });

    const noDrivers = hasNoInstalledDrivers();
    const form = $(formId);
    form?.querySelector('[data-i18n="project.cliSetup"]')?.remove();
    if (noDrivers) {
      const notice = document.createElement("div");
      notice.className = "field workspace-root-hint";
      notice.dataset.i18n = "project.cliSetup";
      notice.setAttribute("role", "status");
      notice.textContent = tr("project.cliSetup");
      $(`${prefix}-coord-driver`).closest(".form-row-3, .form-row-2").before(notice);
    }
    const saveBtn = form?.querySelector('button[type="submit"]');
    if (saveBtn) {
      saveBtn.disabled = !editProject && noDrivers;
    }
  }

  function openProjectModal() {
    resetNewWorkspacePanel();
    renderWorkspaceSuggestions();
    if (!state.workspaceRoot) void refreshWorkspaceSuggestions();

    $("modal-project-title").textContent = tr("project.newTitle");
    projectModalColor = "";
    renderProjectColorPicker("pf", null);
    $("pf-pinned").checked = false;
    $("pf-name").value = "";
    $("pf-workspace").value = "";
    $("pf-desc").value = "";
    $("pf-instructions").value = "";
    const playbook = $("pf-worker-playbook");
    playbook.defaultValue = "";
    playbook.value = "";
    $("pf-playbook-section").open = false;
    $("btn-playbook-template").disabled = false;
    $("pf-worktree-setup").open = false;
    $("pf-worktree-copy-paths").value = "";
    $("pf-worktree-setup-cmd").value = "";
    const checkField = $("pf-check-cmd");
    checkField.defaultValue = "";
    checkField.value = "";

    renderProjectRuntimeFields(null);
    openModal("modal-project");
  }

  let ppApprovalSettingsRequest = 0;
  let ppSettingsIntent = 0;
  let ppSettingsProjectId = null;
  let ppRepoSaving = false;

  function ppApprovalRuleSettingsOpen(projectId = state.activeProjectId) {
    const details = $("pp-approvals");
    return Boolean(projectId && projectId === state.activeProjectId && state.projectPageOpen &&
      state.projectPageTab === "settings" && details && !details.classList.contains("hidden") && details.open);
  }

  async function refreshProjectPageApprovalRules() {
    if (!ppApprovalRuleSettingsOpen() || !state.approvalDecisions) return;
    const projectId = state.activeProjectId;
    const request = ++ppApprovalSettingsRequest;
    const list = $("pp-approval-rule-list");
    try {
      const data = await apiJson(`/api/projects/${projectId}/approval-rules`);
      if (request !== ppApprovalSettingsRequest || !ppApprovalRuleSettingsOpen(projectId)) return;
      renderProjectPageApprovalRules(projectId, data);
    } catch (err) {
      if (request === ppApprovalSettingsRequest && ppApprovalRuleSettingsOpen(projectId)) {
        list.textContent = tr("error.failed", { msg: err.message });
      }
    }
  }

  function renderProjectPageApprovalRules(projectId, data) {
    const list = $("pp-approval-rule-list");
    const rules = data.rules || [];
    const active = (rule) => !rule.revoked_at && (!rule.expires_at || new Date(rule.expires_at) > new Date());
    const ruleStatus = (rule) => {
      if (rule.revoked_at) return tr("approval.revoked");
      if (!active(rule)) return tr("approval.expired");
      if (rule.expires_at) return tr("approval.expiresAt", { date: approvalDate(rule.expires_at) });
      return tr("approval.noExpiry");
    };
    list.innerHTML = rules.map((rule) => `
      <div class="approval-rule">
        <div>
          <strong>${escHtml(tr(approvalCategoryLabels[rule.category] || rule.category))}</strong>
          <code dir="auto">${escHtml(rule.target_pattern)}</code>
          <span class="approval-note">${escHtml(tr(rule.match_mode === "glob" ? "approval.glob" : "approval.exact"))} · ${escHtml(tr(approvalRiskLabels[rule.max_risk]))} · ${escHtml(ruleStatus(rule))}</span>
        </div>
        ${rule.revoked_at ? "" : `<button class="btn btn-ghost btn-sm" type="button" data-revoke-rule="${escHtml(rule.id)}">${escHtml(tr("approval.revoke"))}</button>`}
      </div>`).join("");
    if (!rules.length) list.textContent = tr("approval.noRules");
    for (const button of list.querySelectorAll("[data-revoke-rule]")) {
      button.addEventListener("click", () => void changeProjectPageApprovalRule(projectId, button, "DELETE", button.dataset.revokeRule));
    }
  }

  async function changeProjectPageApprovalRule(projectId, button, method, ruleId = "", body) {
    button.disabled = true;
    try {
      const suffix = ruleId ? "/" + encodeURIComponent(ruleId) : "";
      await apiJson(`/api/projects/${projectId}/approval-rules${suffix}`, {
        method, ...(body ? { body: JSON.stringify(body) } : {}),
      });
      if (ppApprovalRuleSettingsOpen(projectId)) await refreshProjectPageApprovalRules();
    } catch (err) {
      toast(tr("error.failed", { msg: err.message }));
    } finally {
      button.disabled = false;
    }
  }

  function createProjectPageCustomApprovalRule(event) {
    const target = $("pp-approval-rule-target");
    const expiry = $("pp-approval-rule-expiry").value;
    if (!target.value.trim()) {
      toast(tr("approval.targetRequired"));
      target.focus();
      return;
    }
    if (expiry && !(new Date(expiry) > new Date())) {
      toast(tr("approval.futureExpiry"));
      return;
    }
    void changeProjectPageApprovalRule(state.activeProjectId, event.currentTarget, "POST", "", {
      category: $("pp-approval-rule-category").value, target_pattern: target.value.trim(),
      match_mode: $("pp-approval-rule-match").value, expires_at: expiry ? new Date(expiry).toISOString() : "",
    });
  }

  function setProjectPageRepoEditor(repo) {
    const editor = $("pp-repo-editor");
    editor.classList.toggle("hidden", repo === null);
    editor.dataset.repoId = repo?.id || "";
    editor.dataset.originalPath = repo?.path || "";
    $("pp-repo-name").value = repo?.name || "";
    $("pp-repo-path").value = repo?.path || "";
    if (repo !== null) $("pp-repo-name").focus();
  }

  function renderProjectPageRepositories(repos) {
    $("pp-repo-list").innerHTML = repos.map((repo) => {
      const id = escHtml(repo.id);
      return `<li class="project-repo-row">
        <div class="project-repo-info">
          <div class="project-repo-label">
            <strong>${escHtml(repo.name)}</strong>
            ${repo.is_git ? '<span class="meta-chip">Git</span>' : ""}
            ${repo.is_default ? `<span class="meta-chip">${escHtml(tr("repo.default"))}</span>` : ""}
          </div>
          <div class="project-repo-path">${escHtml(repo.path)}</div>
        </div>
        <div class="project-repo-actions">
          <button type="button" class="btn btn-ghost btn-xs" data-edit-repo="${id}">${escHtml(tr("repo.edit"))}</button>
          ${repo.is_default ? "" : `
            <button type="button" class="btn btn-ghost btn-xs" data-default-repo="${id}">${escHtml(tr("repo.makeDefault"))}</button>
            <button type="button" class="btn btn-ghost btn-xs" data-remove-repo="${id}">${escHtml(tr("repo.remove"))}</button>
          `}
        </div>
      </li>`;
    }).join("");
    for (const repo of repos) {
      const id = CSS.escape(repo.id);
      $("pp-repo-list").querySelector(`[data-edit-repo="${id}"]`).onclick = () => setProjectPageRepoEditor(repo);
      if (repo.is_default) continue;
      $("pp-repo-list").querySelector(`[data-default-repo="${id}"]`).onclick = () =>
        void changeProjectPageRepo(`/${repo.id}/default`, "POST");
      $("pp-repo-list").querySelector(`[data-remove-repo="${id}"]`).onclick = () => {
        if (confirm(tr("repo.removeConfirm", { name: repo.name }))) {
          void changeProjectPageRepo(`/${repo.id}`, "DELETE");
        }
      };
    }
  }

  async function changeProjectPageRepo(path, method, body) {
    if (ppRepoSaving) return;
    const projectId = state.activeProjectId;
    if (!projectId) return;
    ppRepoSaving = true;
    try {
      await apiJson(`/api/projects/${projectId}/repos${path}`, {
        method, body: body && JSON.stringify(body),
      });
      if (state.activeProjectId === projectId && state.projectPageOpen) {
        const { repos } = await apiJson(`/api/projects/${projectId}/repos`);
        if (state.activeProjectId === projectId && state.projectPageOpen) {
          setProjectPageRepoEditor(null);
          renderProjectPageRepositories(repos);
        }
      }
      if (state.activeProjectId === projectId) await loadProject(projectId, false);
    } catch (err) {
      toast(tr("error.generic", { msg: err.message }));
    } finally {
      ppRepoSaving = false;
    }
  }

  function syncProjectPageSettings(projectOverride = null) {
    const project = projectOverride || state.activeProject;
    if (!project) return;
    const projectId = project.id;
    const projectChanged = projectId !== ppSettingsProjectId;
    ppSettingsProjectId = projectId;
    const merged = state.projects.find((item) => item.id === projectId) || project;
    $("pp-name").value = merged.name ?? "";
    const description = $("pp-desc");
    description.value = project.description || "";
    description.defaultValue = description.value;
    $("pp-instructions").value = project.custom_instructions || "";
    const playbook = $("pp-worker-playbook");
    playbook.defaultValue = project.worker_playbook || "";
    playbook.value = playbook.defaultValue;
    $("btn-pp-playbook-template").disabled = Boolean(playbook.value.trim());
    renderProjectColorPicker("pp", merged);
    syncProjectPagePinSetting(merged, true);
    syncApprovalModeSetting(merged, true);
    syncCoordRunningModeSetting(merged, true);
    ppApprovalSettingsRequest++;
    if (projectChanged) {
      $("pp-worktree-setup").open = false;
      $("pp-approvals").open = false;
      $("pp-approval-rule-category").selectedIndex = 0;
      $("pp-approval-rule-match").selectedIndex = 0;
      $("pp-approval-rule-target").value = "";
      $("pp-approval-rule-expiry").value = "";
      $("pp-repo-list").replaceChildren();
    }
    $("pp-approval-rule-list").replaceChildren();
    $("pp-approval-rule-form").classList.toggle("hidden", !state.approvalDecisions);
    $("pp-approval-sso-note").classList.toggle("hidden", Boolean(state.approvalDecisions));
    if ($("pp-approvals").open) void refreshProjectPageApprovalRules();
    $("pp-worktree-copy-paths").value = (project.worktree_copy_paths || []).join("\n");
    $("pp-worktree-setup-cmd").value = project.worktree_setup_cmd || "";
    const checkField = $("pp-check-cmd");
    checkField.defaultValue = merged.check_cmd || "";
    checkField.value = checkField.defaultValue;
    renderProjectRuntimeFields(project, "pp", "pp-settings-form");
    setProjectPageRepoEditor(null);
  }

  async function loadProjectPageSettings() {
    const project = state.activeProject;
    if (!project) return;
    const intent = ++ppSettingsIntent;
    const projectId = project.id;
    syncProjectPageSettings(project);
    let repos = [];
    try {
      ({ repos } = await apiJson(`/api/projects/${projectId}/repos`));
    } catch (err) {
      toast(tr("error.generic", { msg: err.message }));
    }
    if (intent !== ppSettingsIntent || projectId !== state.activeProjectId) return;
    renderProjectPageRepositories(repos);
  }

  async function saveProjectPageSettings(e) {
    e.preventDefault();
    if (ppRepoSaving || !state.activeProjectId) return;
    const id = state.activeProjectId;
    const payload = {
      name: $("pp-name").value.trim(),
      custom_instructions: $("pp-instructions").value,
      worktree_copy_paths: $("pp-worktree-copy-paths").value.split(/\r?\n/).map((path) => path.trim()).filter(Boolean),
      worktree_setup_cmd: $("pp-worktree-setup-cmd").value,
    };
    const description = $("pp-desc");
    if (description.value !== description.defaultValue) payload.description = description.value.trim();
    const playbook = $("pp-worker-playbook");
    if (playbook.value !== playbook.defaultValue) payload.worker_playbook = playbook.value;
    const checkField = $("pp-check-cmd");
    if (checkField.value !== checkField.defaultValue) payload.check_cmd = checkField.value;
    if (ppPinEdited) payload.pinned = $("pp-pinned").checked;
    const modeSelect = $("pp-approval-mode");
    if (modeSelect.value !== modeSelect.dataset.savedMode) payload.approval_mode = modeSelect.value;
    const coordModeSelect = $("pp-coord-running-mode");
    if (coordModeSelect && !pendingProjectCoordModes.has(id) && coordModeSelect.value !== coordModeSelect.dataset.savedMode) {
      payload.coordinator_running_mode = coordModeSelect.value;
    }
    for (const [role, driverId, modelId, effortId] of [
      ["coordinator", "pp-coord-driver", "pp-coord-model", "pp-coord-effort"],
      ["worker", "pp-worker-driver", "pp-worker-model", "pp-worker-effort"],
    ]) {
      const select = $(driverId);
      if (select.value && !select.selectedOptions[0]?.disabled) {
        const resolved = resolveProjectRuntimeSelection(select, $(modelId), $(effortId));
        payload[`${role}_driver`] = resolved.driver;
        payload[`${role}_model`] = resolved.model;
        payload[`${role}_effort`] = resolved.effort;
      }
    }
    try {
      const { project } = await apiJson(`/api/projects/${id}`, {
        method: "PATCH",
        body: JSON.stringify(payload),
      });
      const listChanged = acceptProjectPickerSettings(state.projects.find((item) => item.id === id), project);
      const activeChanged = state.activeProject?.id === id && acceptProjectPickerSettings(state.activeProject, project);
      syncProjectColorCacheEntry(project);
      if (activeChanged) {
        syncActiveProjectSnapshot();
        for (const pane of Object.values(conversationPanes)) renderChatHeader(pane);
      }
      if (listChanged || activeChanged) {
        renderProjectPicker();
      }
      await refreshProjects();
      if (state.activeProjectId !== project.id) return;
      await loadProject(project.id, false);
      if (state.projectPageOpen && state.projectPageTab === "settings" && state.activeProject?.id === project.id) {
        syncProjectPageSettings(state.activeProject);
      }
      toast(tr("project.savedToast"));
    } catch (err) {
      toast(tr("error.generic", { msg: err.message }));
    }
  }

  async function deleteProjectById(id) {
    if (!id || !confirm(tr("project.deleteConfirm"))) return;
    const threadIds = state.threads.map((t) => t.id);
    await apiJson(`/api/projects/${id}`, { method: "DELETE" });
    clearProjectThreadPreferences(id);
    pendingProjectColors.delete(id);
    pendingProjectApprovalModes.delete(id);
    pendingProjectCoordModes.delete(id);
    writeStoredProjectColor(id, "");
    threadIds.forEach(forgetThread);
    if (state.activeProjectId !== id) return;
    state.threads = [];
    if (isDiffModalOpen()) closeModal("modal-diff");
    if (state.projectPageOpen) closeProjectPage({ restoreFocus: false });
    state.activeProjectId = null;
    state.activeProject = null;
    state.memory = [];
    state.library = [];
    state.memoryProjectId = null;
    state.libraryProjectId = null;
    ppSettingsProjectId = null;
    closeWorkerConversation();
    const visit = state.projectVisit;
    await refreshProjects();
    if (state.projectVisit !== visit || state.activeProjectId) return;
    refreshRecentThreads().catch(() => {});
    if (state.projects.length) {
      await loadProject(state.projects[0].id, true);
    } else {
      state.threads = [];
      clearBootSnapshot();
      writePreference("last_pid", null);
      layoutConversations();
      renderSidebarThreads();
      renderChatHeader(conversationPanes.coordinator);
      applyActiveProjectAccent(null);
    }
    toast(tr("project.deletedToast"));
  }

  async function openNewThreadModal(title = "") {
    if (!state.activeProject) return toast(tr("project.createFirstToast"));
    const projectId = state.activeProjectId;
    let repos = [];
    try {
      ({ repos } = await apiJson(`/api/projects/${projectId}/repos`));
    } catch (err) {
      return toast(tr("error.generic", { msg: err.message }));
    }
    if (state.activeProjectId !== projectId) return;
    $("thread-form").dataset.projectId = projectId;
    $("tf-title").value = title;
    $("tf-brief").value = "";
    const picker = $("tf-repo");
    picker.replaceChildren(...repos.map((repo) => {
      const label = repo.is_git ? `${repo.name} · Git` : repo.name;
      const option = new Option(label, repo.id, repo.is_default, repo.is_default);
      option.dataset.git = String(repo.is_git);
      return option;
    }));
    $("tf-repo-field").classList.toggle("hidden", repos.length < 2);
    updateThreadRepoMode();
    const [driver, model] = availableRuntime(state.activeProject.worker_driver, state.activeProject.worker_model);
    const matched = driver ? findCatalogModel(driver, model) : null;
    const savedWorkerEffort = driver === state.activeProject.worker_driver ? (state.activeProject.worker_effort || "") : "";
    const initialEffort = matched && isGroupedEffortModel(matched.model)
      ? groupedVariantEffort(matched, savedWorkerEffort)
      : savedWorkerEffort;
    populateDriverSelect($("tf-driver"), driver);
    if (driver) populateModelSelect($("tf-model"), driver, model, { resolveVariant: true });
    else $("tf-model").replaceChildren();
    populateEffortSelect($("tf-effort"), driver, initialEffort, $("tf-model").value);
    openModal("modal-thread");
  }

  function updateThreadRepoMode() {
    const repo = $("tf-repo").selectedOptions[0];
    const isGit = repo ? repo.dataset.git === "true" : state.activeProjectIsGit;
    const mode = $("tf-mode");
    mode.querySelector('[value="worktree"]').disabled = !isGit;
    mode.value = isGit ? "worktree" : "shared";
  }

  function openResolveModal(thread, cleanup = false) {
    $("resolve-form").dataset.threadId = thread.id;
    $("resolve-cleanup").checked = cleanup;
    openModal("modal-resolve");
    $("resolve-cleanup").focus();
  }

  let resetModalState = null;

  function renderResetSessionModal() {
    const thread = state.threads.find((item) => item.id === resetModalState?.threadId);
    const box = $("reset-session-thread");
    if (!thread) {
      box.replaceChildren();
      box.classList.add("hidden");
      return;
    }
    const isCoord = thread.role === "coordinator";
    const roleLabel = tr(isCoord ? "header.roleCoordinator" : "header.roleWorker");
    const title = displayThreadTitle(thread);
    const runtime = thread.driver && thread.model ? `${thread.driver}:${thread.model}` : (thread.driver || "");
    box.classList.remove("hidden");
    box.innerHTML = `<span class="role-badge${isCoord ? "" : " worker"}">${escHtml(roleLabel)}</span>
      <span class="reset-session-thread-title" title="${escHtml(title)}">${escHtml(title)}</span>
      ${runtime ? `<span class="meta-chip reset-session-thread-runtime" title="${escHtml(runtime)}">${escHtml(runtime)}</span>` : ""}`;
  }

  function openResetSessionModal(pane, { returnFocus = null } = {}) {
    const thread = getActiveThread(pane);
    if (!thread || thread.worktree_cleaned) return;
    closeAllHeaderMenus();
    resetModalState = { threadId: thread.id, returnFocus };
    $("reset-session-form").dataset.threadId = thread.id;
    $("btn-reset-session-confirm").disabled = false;
    renderResetSessionModal();
    openModal("modal-reset-session");
    $("btn-reset-session-cancel").focus();
  }

  function openThreadTitleForm(thread = null, editHandle = false) {
    if (!state.activeProjectId) return;
    closeAllHeaderMenus();
    const form = $("thread-title-form");
    form.dataset.projectId = state.activeProjectId;
    form.dataset.threadId = thread?.id || "";
    const heading = $("thread-title-heading");
    form.dataset.field = editHandle ? "handle" : "title";
    heading.dataset.i18n = editHandle ? "thread.editHandle" : thread ? "thread.renameTitle" : "thread.newCoordinator";
    heading.textContent = tr(heading.dataset.i18n);
    const submit = $("thread-title-submit");
    submit.dataset.i18n = editHandle ? "preview.save" : thread ? "thread.rename" : "thread.createBtn";
    submit.textContent = tr(submit.dataset.i18n);
    const input = $("thread-title-input");
    const label = $("thread-title-label");
    label.dataset.i18n = editHandle ? "thread.handleLabel" : "thread.titleLabel";
    label.textContent = tr(label.dataset.i18n);
    $("thread-handle-help").classList.toggle("hidden", !editHandle);
    if (editHandle) input.setAttribute("aria-describedby", "thread-handle-help");
    else input.removeAttribute("aria-describedby");
    input.autocapitalize = editHandle ? "none" : "sentences";
    input.value = (editHandle ? thread?.handle : thread?.title) || "";
    input.defaultValue = input.value;
    $("thread-charter-field").classList.toggle("hidden", !editHandle);
    const charter = $("thread-charter-input");
    charter.disabled = !editHandle;
    charter.value = editHandle ? (thread.charter || "") : "";
    charter.defaultValue = charter.value;
    charter.setCustomValidity("");
    openModal("modal-thread-title");
    input.focus();
    input.select();
  }

  async function submitThreadTitle(event) {
    event.preventDefault();
    const { projectId, threadId, field } = event.currentTarget.dataset;
    const input = $("thread-title-input");
    const value = input.value.trim();
    const submit = $("thread-title-submit");
    if (submit.disabled) return;
    if (!value) {
      input.value = "";
      input.reportValidity();
      return;
    }
    const changes = {};
    if (field !== "handle" || value !== input.defaultValue) changes[field] = value;
    if (field === "handle") {
      const charter = $("thread-charter-input");
      const text = charter.value.trim();
      if (Array.from(text).length > 200) {
        charter.setCustomValidity(tr("thread.charterTooLong"));
        charter.reportValidity();
        return;
      }
      if (text !== charter.defaultValue) changes.charter = text;
    }
    if (!Object.keys(changes).length) { closeModal("modal-thread-title"); return; }
    submit.disabled = true;
    try {
      const path = threadId ? `/api/threads/${threadId}` : `/api/projects/${projectId}/coordinators`;
      const { thread } = await apiJson(path, {
        method: threadId ? "PATCH" : "POST", body: JSON.stringify(changes),
      });
      closeModal("modal-thread-title");
      if (projectId !== state.activeProjectId) return;
      if (threadId) {
        const index = state.threads.findIndex(t => t.id === threadId);
        if (index >= 0 && state.threads[index].updated_at <= thread.updated_at) {
          state.threads[index] = thread;
          syncActiveProjectSnapshot();
          const pane = paneForThread(threadId);
          if (pane) renderChatHeader(pane);
        }
        toast(tr(field === "handle" ? "thread.handleSaved" : "thread.renamedToast"));
      } else {
        if (!state.threads.some((t) => t.id === thread.id)) state.threads.push(thread);
        setSidebarOpen(false);
        await selectThread(thread.id, { pushHistory: true });
      }
    } catch (err) {
      toast(tr("error.failed", { msg: err.message }));
    } finally {
      submit.disabled = false;
    }
  }

  async function resolveOrReopenThread(thread, cleanup) {
    const reopen = cleanup === undefined && thread.status === "resolved";
    if (!reopen && thread.workspace_mode === "worktree" && !thread.worktree_cleaned && cleanup === undefined) {
      openResolveModal(thread);
      return;
    }
    const opts = { method: "POST" };
    if (cleanup !== undefined) opts.body = JSON.stringify({ cleanup_worktree: cleanup });
    try {
      const { cleanup: outcome } = await apiJson(`/api/threads/${thread.id}/${reopen ? "reopen" : "resolve"}`, opts);
      if (cleanup !== undefined) closeModal("modal-resolve");
      if (outcome?.removed && !outcome.reason) {
        toast(tr("repo.cleaned", { title: thread.title }));
      } else if (outcome?.reason) {
        toast(tr("repo.retained", { title: thread.title, reason: outcome.reason }));
      } else {
        toast(tr(reopen ? "thread.reopenedToast" : "thread.resolvedToast", { title: thread.title }));
      }
    } catch (err) {
      toast(tr("error.failed", { msg: err.message }));
    }
  }

  function renderComposerQueue(pane) {
    const thread = getActiveThread(pane);
    const tray = pane.el("composer-queue");
    const knownQueue = state.queueByThread[thread?.id];
    const queue = knownQueue || [];
    const runtimeSaving = Boolean(state.runtimePatches?.has(thread?.id) || state.effortPatches?.has(thread?.id));
    const busy = state.busyComposers.has(thread?.id) || runtimeSaving;
    const uploading = Boolean(state.uploadsInFlight[thread?.id]);
    pane.el("btn-send").disabled = busy || uploading;
    pane.el("btn-steer").disabled = busy || uploading || !knownQueue;
    if (typeof syncComposerSendButtonMeta === "function") syncComposerSendButtonMeta(pane, thread, uploading);
    if (typeof syncComposerSendReady === "function") syncComposerSendReady(pane);
    const reviewSend = $("diff-review-tray")?.querySelector("#diff-review-send");
    if (reviewSend && pane === focusedPane()) {
      const draft = diffReviewDrafts.get(thread?.id);
      reviewSend.disabled = runtimeSaving || Boolean(draft?.sending || draft?.editor);
    }
    tray.classList.toggle("hidden", queue.length === 0);
    if (!queue.length) {
      if (tray.dataset) delete tray.dataset.queueKey;
      tray.replaceChildren();
      return;
    }

    const waitingUser = needsUserInput(thread);
    const steerBlocked = waitingUser || Boolean(thread?.pending_request);
    const isRunning = isThreadRunning(thread);
    const queueKey = JSON.stringify([
      thread?.id || "",
      (typeof i18n !== "undefined" ? i18n?.getLang() : "") || "",
      busy ? 1 : 0,
      isRunning ? 1 : 0,
      waitingUser ? 1 : 0,
      steerBlocked ? 1 : 0,
      queue.map((item) => [
        item.id,
        item.content,
        item.is_request_reply ? 1 : 0,
        item.attachments?.length || 0,
        item.reply_to?.message_id || "",
        item.reply_to?.excerpt || "",
      ]),
    ]);
    if (tray.dataset?.queueKey === queueKey) return;
    let restoreSelector = "";
    const activeEl = typeof document !== "undefined" ? document.activeElement : null;
    if (activeEl && typeof tray.contains === "function" && tray.contains(activeEl)) {
      if (activeEl.hasAttribute?.("data-queue-run-next")) restoreSelector = "[data-queue-run-next]";
      else if (activeEl.dataset?.queueSteer) restoreSelector = `[data-queue-steer="${CSS.escape(activeEl.dataset.queueSteer)}"]`;
      else if (activeEl.dataset?.queueEdit) restoreSelector = `[data-queue-edit="${CSS.escape(activeEl.dataset.queueEdit)}"]`;
      else if (activeEl.dataset?.queueDelete) restoreSelector = `[data-queue-delete="${CSS.escape(activeEl.dataset.queueDelete)}"]`;
    }
    if (tray.dataset) tray.dataset.queueKey = queueKey;

    const disabled = busy ? "disabled" : "";
    const runNext = !isRunning && !waitingUser && !thread?.pending_request ? `
      <button id="${pane.el("composer-queue").id === "composer-queue" ? "btn-queue-run-next" : "worker-btn-queue-run-next"}" data-queue-run-next type="button" class="queue-action queue-run-next" ${disabled}>
        ${escHtml(tr("queue.runNext"))}
      </button>` : "";
    const blockedHint = waitingUser ? `
      <span class="queue-blocked-hint" title="${escHtml(tr("queue.blockedByRequestTitle"))}">${escHtml(tr("queue.blockedByRequest"))}</span>` : "";
    tray.innerHTML = `
      <div class="queue-header">
        <span class="queue-label">${escHtml(tr("queue.count", { n: queue.length }))}</span>
        ${blockedHint || runNext}
      </div>
      ${queue.map((item) => {
        const n = item.attachments?.length || 0;
        const attachments = n ? tr(n === 1 ? "queue.attachmentsOne" : "queue.attachmentsMany", { n }) : "";
        const id = escHtml(item.id);
        const replyExcerpt = item.reply_to && typeof item.reply_to === "object"
          ? String(item.reply_to.excerpt || "").replace(/\s+/g, " ").trim()
          : "";
        const replyRow = item.reply_to?.message_id
          ? `<div class="queue-reply-hint" title="${escHtml(replyExcerpt || item.reply_to.message_id)}"><svg class="ico queue-reply-ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M9 14 4 9l5-5"/><path d="M20 20v-7a4 4 0 0 0-4-4H4"/></svg><span class="queue-reply-text" dir="auto">${escHtml(replyExcerpt || tr("reply.quotedAttachment"))}</span></div>`
          : "";
        return `
          <div class="queue-item" data-queue-item-id="${id}">
            <div class="queue-content">
              ${replyRow}
              <div class="queue-preview">${escHtml(item.content)}</div>
              ${attachments ? `<span class="queue-attachments">${escHtml(attachments)}</span>` : ""}
            </div>
            ${item.is_request_reply ? "" : `<div class="queue-actions">
              ${steerBlocked ? "" : `<button type="button" class="queue-action" data-queue-steer="${id}" title="${escHtml(tr("queue.steerTitle"))}" ${disabled}>${escHtml(tr("composer.steer"))}</button>`}
              ${item.channel_origin?.source ? "" : `<button type="button" class="queue-action" data-queue-edit="${id}" title="${escHtml(tr("queue.editTitle"))}" ${disabled}>${escHtml(tr("queue.edit"))}</button>`}
              <button type="button" class="queue-action" data-queue-delete="${id}" ${disabled}>${escHtml(tr("queue.remove"))} <span aria-hidden="true">×</span></button>
            </div>`}
          </div>`;
      }).join("")}`;
    if (restoreSelector) {
      tray.querySelector(restoreSelector)?.focus?.({ preventScroll: true });
    }
  }

  function updateComposerQueue(threadId, queue) {
    const pane = paneForThread(threadId);
    if (!Array.isArray(queue)) return;
    const prevQueue = state.queueByThread[threadId] || [];
    const nextIds = new Set(queue.map((item) => item.id));
    for (const prev of prevQueue) {
      if (nextIds.has(prev.id)) continue;
      const savedReply = prev.reply_to || localReplyToByQueueId.get(prev.id);
      localReplyToByQueueId.delete(prev.id);
      if (savedReply) {
        const bucket = recentDequeuedRepliesByThread.get(threadId) || [];
        bucket.push({ content: String(prev.content || "").trim(), reply_to: savedReply, ts: Date.now() });
        recentDequeuedRepliesByThread.set(threadId, bucket.slice(-8));
      }
    }
    state.queueByThread[threadId] = queue.map((item) =>
      !item.reply_to && localReplyToByQueueId.has(item.id)
        ? { ...item, reply_to: localReplyToByQueueId.get(item.id) }
        : item
    );
    const msgs = state.messagesByThread[threadId];
    if (msgs?.length && nextIds.size) {
      let removed = false;
      for (let i = msgs.length - 1; i >= 0; i--) {
        if (msgs[i]._optimistic && msgs[i]._steerQueueId && nextIds.has(msgs[i]._steerQueueId)) {
          msgs.splice(i, 1);
          removed = true;
        }
      }
      if (removed && pane) renderMessages(pane);
    }
    if (pane) renderComposerQueue(pane);
  }

  function applyQueueResponse(threadId, queue, queueAtRequest) {
    if (!Array.isArray(queue)) return;
    const current = state.queueByThread[threadId];
    updateComposerQueue(threadId, queue);
    if (current !== queueAtRequest && JSON.stringify(current) !== JSON.stringify(queue)) {
      // A WebSocket update and HTTP response can arrive out of order.
      refreshQueue(threadId);
    }
  }

  async function refreshQueue(threadId) {
    const queue = state.queueByThread[threadId];
    try {
      const res = await apiJson(`/api/threads/${threadId}`);
      if (state.queueByThread[threadId] === queue) updateComposerQueue(threadId, res.queue);
    } catch {}
  }

  function resizeComposerInput(pane, { viewportChanged = false } = {}) {
    const wrap = pane.el("composer-wrap");
    if (!isPaneVisible(pane) || wrap.classList.contains("hidden")) return;
    const box = pane.el("messages-container");
    const input = pane.el("composer-input");
    const settleBottomJump = Boolean(
      viewportChanged && pane.stickToBottom && pane.messageJumpTarget !== null && pane.messageJumpKind === "bottom"
    );
    if (settleBottomJump) {
      // A viewport/keyboard resize invalidates any in-flight smooth arrival target; snap to the new bottom.
      clearMessageJump(pane);
    }
    const finish = () => {
      syncMessageBottom(pane, box);
      if (settleBottomJump) markVisibleThreadRead(pane);
    };
    if (!viewportChanged) handleMessageScroll(pane, box);
    if (input.classList.contains("hidden")) {
      finish();
      return;
    }
    if (!input.value) {
      input.style.height = "";
      input.style.overflowY = "hidden";
      finish();
      return;
    }
    const cssMaxHeight = parseFloat(getComputedStyle(input).maxHeight);
    const maxHeight = Number.isFinite(cssMaxHeight) ? cssMaxHeight : 180;
    const inputTop = input.scrollTop;

    // Keep the transcript viewport steady while measuring the natural draft height.
    wrap.style.minHeight = `${wrap.offsetHeight}px`;
    input.style.height = "auto";
    input.style.height = `${Math.min(input.scrollHeight, maxHeight)}px`;
    wrap.style.minHeight = "";

    updateComposerInputOverflow(input);
    if (input.scrollTop < inputTop) input.scrollTop = inputTop;
    finish();
  }

  function updateComposerInputOverflow(input) {
    // The queue and attachments can shrink the draft below its own CSS cap.
    input.style.overflowY = input.scrollHeight > input.clientHeight + 1 ? "auto" : "hidden";
  }

  function wireConversationScroll(pane) {
    const box = pane.el("messages-container");
    const wrap = pane.el("composer-wrap");
    const input = pane.el("composer-input");
    box.addEventListener("scroll", () => handleMessageScroll(pane, box, true), { passive: true });
    pane.el("btn-load-earlier")?.addEventListener("click", () => {
      void loadOlderMessages(pane, { fromScroll: false });
    });
    box.addEventListener("scrollend", () => {
      if (pane.messageJumpTarget === null || !isPaneVisible(pane)) return;
      const recentInput = pane.messageScrollInputUntil && performance.now() < pane.messageScrollInputUntil;
      if (!recentInput) finalizeMessageJump(pane, box);
    }, { passive: true });
    box.addEventListener("load", () => {
      handleMessageScroll(pane, box);
      syncMessageBottom(pane, box);
    }, true);
    const interruptJump = ({ haltNative = false } = {}) => {
      if (pane.messageJumpTarget === null) return;
      clearMessageJump(pane);
      if (haltNative) box.scrollTop = box.scrollTop;
      syncMessageScrollState(pane, box);
    };
    const noteScrollInput = () => {
      // Native scrolling can start after the input event and finish in later frames.
      pane.messageScrollInputUntil = performance.now() + 500;
      interruptJump();
    };
    box.addEventListener("wheel", (event) => {
      if (event.deltaY) noteScrollInput();
    }, { passive: true });
    box.addEventListener("touchmove", noteScrollInput, { passive: true });
    box.addEventListener("pointerdown", (event) => {
      if (event.target === box && event.pointerType !== "touch") noteScrollInput();
      else interruptJump({ haltNative: true });
    });
    box.addEventListener("pointermove", (event) => {
      if (event.buttons && event.pointerType !== "touch") noteScrollInput();
    }, { passive: true });
    box.addEventListener("keydown", (event) => {
      if (["ArrowUp", "ArrowDown", "PageUp", "PageDown", "Home", "End", " "].includes(event.key) &&
          !event.target.closest("input, textarea, select, button, [contenteditable]")) noteScrollInput();
    });
    pane.el("btn-scroll-bottom").addEventListener("click", () => {
      const divider = state.readDividerByThread[pane.activeThreadId];
      if (divider) divider.hold = false;
      jumpToMessageBottom(pane, box, true);
      markVisibleThreadRead(pane);
    });
    document.addEventListener("visibilitychange", () => {
      if (!isPaneVisible(pane) || document.visibilityState !== "visible") return;
      resumeConfirmedMessageSend(pane);
      if (messageBottomGap(box) <= 1) pane.stickToBottom = true;
      markVisibleThreadRead(pane);
    });
    let wrapWidth = wrap.offsetWidth;
    const composerObserver = new ResizeObserver(() => {
      const width = wrap.offsetWidth;
      if (width !== wrapWidth) {
        wrapWidth = width;
        resizeComposerInput(pane, { viewportChanged: true });
      } else if (width) {
        updateComposerInputOverflow(input);
      }
      syncMessageBottom(pane, box);
      positionRuntimePicker(pane);
    });
    const transcriptObserver = new ResizeObserver(() => syncMessageBottom(pane, box));
    const start = () => {
      transcriptObserver.observe(pane.el("message-list"));
      composerObserver.observe(wrap);
      composerObserver.observe(input);
      composerObserver.observe(box);
    };
    window.addEventListener("pagehide", () => {
      markVisibleThreadRead(pane);
      composerObserver.disconnect();
      transcriptObserver.disconnect();
    });
    window.addEventListener("pageshow", start);
    start();
  }

  function wireConversationViewport() {
    window.addEventListener("beforeunload", (event) => {
      for (const pane of Object.values(conversationPanes)) markVisibleThreadRead(pane);
      if (preview.isFileDirty()) {
        event.preventDefault();
        event.returnValue = true;
      }
    });

    const viewport = window.visualViewport;
    const root = document.documentElement;
    const clearViewport = () => {
      root.style.removeProperty("--app-height");
      root.style.removeProperty("--app-top");
      root.removeAttribute("data-viewport-panned");
      root.removeAttribute("data-keyboard-open");
    };
    const viewportKey = () => (
      viewport
        ? `${window.innerWidth}x${window.innerHeight}:${Math.round(viewport.width)}x${Math.round(viewport.height)}@${Math.round(viewport.offsetTop)}:${viewport.scale}`
        : `${window.innerWidth}x${window.innerHeight}`
    );
    let lastViewportKey = "";
    const syncViewport = (fromFocus = false) => {
      const panned = Boolean(
        viewport?.scale === 1 && viewport.height > 0 && (window.scrollY !== 0 || window.scrollX !== 0)
      );
      if (viewport?.scale === 1 && viewport.height > 0) {
        if (panned) window.scrollTo(0, 0);
        const top = Math.max(0, Math.round(viewport.offsetTop));
        root.style.setProperty("--app-height", `${Math.round(viewport.height)}px`);
        root.style.setProperty("--app-top", `${top}px`);
        root.toggleAttribute("data-viewport-panned", top > 0);
        root.toggleAttribute("data-keyboard-open", window.innerHeight - viewport.height > 100);
      } else {
        clearViewport();
      }
      const nextKey = viewportKey();
      const viewportChanged = !fromFocus || panned || nextKey !== lastViewportKey;
      lastViewportKey = nextKey;
      // A viewport reflow can clamp scrollTop while the new layout is still settling.
      for (const pane of Object.values(conversationPanes)) {
        resizeComposerInput(pane, { viewportChanged });
        positionRuntimePicker(pane);
      }
    };
    const onViewportEvent = () => syncViewport(false);
    let focusFrame;
    let focusTimer;
    const syncAfterFocusChange = (event) => {
      if (!event.target.matches(".composer-input, .text-input, .textarea-input, .search-input")) return;
      cancelAnimationFrame(focusFrame);
      clearTimeout(focusTimer);
      focusFrame = requestAnimationFrame(() => syncViewport(true));
      // WebKit can settle the keyboard viewport after the focus event.
      focusTimer = setTimeout(() => syncViewport(true), 500);
    };
    const start = () => {
      viewport?.addEventListener("resize", onViewportEvent);
      viewport?.addEventListener("scroll", onViewportEvent, { passive: true });
      window.addEventListener("resize", onViewportEvent);
      window.addEventListener("scroll", onViewportEvent, { passive: true });
      document.addEventListener("focusin", syncAfterFocusChange);
      document.addEventListener("focusout", syncAfterFocusChange);
      syncViewport(false);
    };
    window.addEventListener("pagehide", () => {
      viewport?.removeEventListener("resize", onViewportEvent);
      viewport?.removeEventListener("scroll", onViewportEvent);
      window.removeEventListener("resize", onViewportEvent);
      window.removeEventListener("scroll", onViewportEvent);
      document.removeEventListener("focusin", syncAfterFocusChange);
      document.removeEventListener("focusout", syncAfterFocusChange);
      cancelAnimationFrame(focusFrame);
      clearTimeout(focusTimer);
      clearViewport();
    });
    window.addEventListener("pageshow", start);
    start();
  }

  function syncComposerSendReady(pane) {
    const send = pane?.el?.("btn-send");
    if (!send?.classList) return;
    const input = pane.el?.("composer-input");
    const hasText = Boolean(input && typeof input.value === "string" && input.value.trim());
    const hasAttachments = Boolean(pane.activeThreadId && readDraftAttachments(pane.activeThreadId).length);
    const uploading = Boolean(pane.activeThreadId && state.uploadsInFlight[pane.activeThreadId]);
    const hasDraft = hasText || hasAttachments || uploading;
    pane.el?.("composer-box")?.classList?.toggle("has-draft", hasDraft);
    send.classList.toggle("is-ready", !send.disabled && (hasText || hasAttachments));
  }

  function setComposerDraft(threadId, value, persist = true) {
    const pane = paneForThread(threadId);
    saveDraft(threadId, value, persist);
    if (pane) {
      pane.el("composer-input").value = value;
      renderComposerPreview(pane);
      resizeComposerInput(pane);
      renderComposerSlashMenu(pane);
      syncComposerSendReady(pane);
    }
  }

  function currentDraft(threadId) {
    const pane = paneForThread(threadId);
    return pane ? pane.el("composer-input").value : readDraft(threadId);
  }

  function recallQueuedItem(threadId, item) {
    const pane = paneForThread(threadId);
    const before = currentDraft(threadId);
    const wasDismissed = state.dismissedSlashDrafts.get(threadId) === before;
    const beforeAttachments = readDraftAttachments(threadId);
    const beforeRuntime = state.composerOptionsByThread[threadId];
    const beforeReplyTarget = state.replyTargets[threadId];
    const recalled = [before, item.content].filter(Boolean).join("\n\n");
    const attachments = new Map(beforeAttachments.map((a) => [a.id, a]));
    for (const att of item.attachments || []) attachments.set(att.id, att);
    if (parseSlashCommand(recalled)) state.dismissedSlashDrafts.set(threadId, recalled);
    setComposerDraft(threadId, recalled);
    saveDraftAttachments(threadId, Array.from(attachments.values()));
    if (!beforeReplyTarget && item.reply_to) {
      const normalized = normalizeReplyTo(item.reply_to);
      if (normalized) {
        state.replyTargets[threadId] = normalized;
        if (pane) renderComposerReplyBar(pane);
      }
    }
    if (!before && !beforeAttachments.length && (item.driver || item.effort_set)) {
      const current = getActiveThread(pane);
      const nextDriver = item.driver || current?.driver || "";
      const nextModel = item.driver ? item.model : (current?.model || "");
      state.composerOptionsByThread[threadId] = {
        driver: nextDriver,
        model: nextModel,
        effort: item.effort_set ? String(item.effort || "") : String(current?.effort || ""),
        effortSet: Boolean(item.effort_set),
      };
      renderChatHeader(pane);
    }
    setComposerPreview(pane, false);
    pane.el("composer-input").focus();

    return () => {
      if (currentDraft(threadId) !== recalled) return;
      if (wasDismissed) state.dismissedSlashDrafts.set(threadId, before);
      setComposerDraft(threadId, before);
      const newIds = new Set((item.attachments || []).map((a) => a.id));
      const restored = readDraftAttachments(threadId).filter((a) => !newIds.has(a.id));
      const merged = new Map([...beforeAttachments, ...restored].map((a) => [a.id, a]));
      saveDraftAttachments(threadId, Array.from(merged.values()));
      state.composerOptionsByThread[threadId] = beforeRuntime;
      if (beforeReplyTarget) state.replyTargets[threadId] = beforeReplyTarget;
      else delete state.replyTargets[threadId];
      const currentPane = paneForThread(threadId);
      if (currentPane) {
        renderComposerReplyBar(currentPane);
        renderChatHeader(currentPane);
      }
    };
  }

  function setComposerBusy(threadId, busy) {
    const pane = paneForThread(threadId);
    if (busy) state.busyComposers.add(threadId);
    else state.busyComposers.delete(threadId);
    if (pane) {
      renderComposerQueue(pane);
      renderAttention(pane, getActiveThread(pane));
    }
  }

  function composerReplacement(from, to, text, start = from + text.length, end = start) {
    return { from, to, text, start, end };
  }

  function composerSpanEdit(value, start, end, marker) {
    const left = start - marker.length;
    const right = end + marker.length;
    const selected = value.slice(start, end);
    if (left >= 0 && value.slice(left, start) === marker && value.slice(end, right) === marker) {
      const insideBold = marker === "*" && value[left - 1] === "*" && value[right] === "*" &&
        !(value[left - 2] === "*" && value[right + 1] === "*");
      if (!insideBold) return composerReplacement(left, right, selected, left, left + selected.length);
    }
    if (selected.length >= marker.length * 2 && selected.startsWith(marker) && selected.endsWith(marker) &&
        !(marker === "*" && selected.startsWith("**") && selected.endsWith("**") &&
          !(selected.startsWith("***") && selected.endsWith("***")))) {
      return composerReplacement(start, end, selected.slice(marker.length, -marker.length), start, end - marker.length * 2);
    }
    return composerReplacement(start, end, marker + selected + marker, start + marker.length, end + marker.length);
  }

  function insideComposerFence(text) {
    let fence = "";
    for (const [, marker, rest] of text.matchAll(/^[ \t]*(`{3,}|~{3,})([^\n]*)/gm)) {
      if (!fence) fence = marker;
      else if (marker[0] === fence[0] && marker.length >= fence.length && !rest.trim()) fence = "";
    }
    return Boolean(fence);
  }

  function rewriteComposerLines(lines, from, to, start, end, change) {
    const move = (position, offset, remove, length) =>
      position < offset ? position : Math.max(offset, position - remove) + length;
    let offset = from;
    const text = lines.map((line, index) => {
      const { at, remove, insert } = change(line, index);
      start = move(start, offset + at, remove, insert.length);
      end = move(end, offset + at, remove, insert.length);
      const result = line.slice(0, at) + insert + line.slice(at + remove);
      offset += result.length + 1;
      return result;
    }).join("\n");
    return composerReplacement(from, to, text, start, end);
  }

  function composerMarkdownEdit(value, start, end, action) {
    const span = { bold: "**", italic: "*", code: "`" }[action];
    if (span) return composerSpanEdit(value, start, end, span);

    const from = value.slice(0, start).lastIndexOf("\n") + 1;
    const lineEnd = value.indexOf("\n", start);
    const line = value.slice(from, lineEnd < 0 ? value.length : lineEnd);
    if (action === "enter" || action === "backspace") {
      const inFence = insideComposerFence(value.slice(0, start));
      if (inFence) return action === "enter" ? composerReplacement(start, end, "\n") : null;
      const item = parseMarkdownListLine(line);
      if (!item) return null;
      if (!item.content.trim() && start === end &&
          (action === "enter" || start === from + item.prefixLength)) {
        return composerReplacement(from, from + line.length, "");
      }
      if (action === "backspace") return null;
      if (start < from + item.prefixLength) return composerReplacement(start, end, "\n");
      const marker = item.kind === "number"
        ? (BigInt(item.marker.slice(0, -1)) + 1n).toString().padStart(item.marker.length - 1, "0") + "."
        : item.marker;
      const task = item.kind === "task" ? "[ ]" + item.taskSpacing : "";
      return composerReplacement(start, end, "\n" + item.indent + marker + item.spacing + task);
    }

    // A selection ending at the start of the next line does not include that line.
    const lastNewline = value.indexOf("\n", Math.max(start, end - 1));
    const to = lastNewline < 0 ? value.length : lastNewline;
    const lines = value.slice(from, to).split("\n");
    const items = lines.map(parseMarkdownListLine);
    if (action === "indent" || action === "outdent") {
      if (!items.some(Boolean) && !insideComposerFence(value.slice(0, from)) &&
          !lines.some((current) => /^[ \t]*(?:`{3,}|~{3,})/.test(current))) return null;
      return rewriteComposerLines(lines, from, to, start, end, (current) => ({
        at: 0,
        remove: action === "outdent" ? current.match(/^ {0,2}/)[0].length : 0,
        insert: action === "indent" ? "  " : "",
      }));
    }

    const removeList = items.every((item) => item?.kind === action);
    return rewriteComposerLines(lines, from, to, start, end, (current, index) => {
      const item = items[index];
      const at = item?.indent.length ?? current.match(/^[ \t]*/)[0].length;
      const remove = item ? item.prefixLength - at : 0;
      let insert = "";
      if (!removeList) {
        if (action === "number") insert = `${index + 1}. `;
        else if (action === "task") insert = item?.checked ? "- [x] " : "- [ ] ";
        else insert = "- ";
      }
      return { at, remove, insert };
    });
  }

  function composerKeyAction(e, isRunning, { value, selectionStart, selectionEnd }, defaultRunningMode = "queue") {
    if (e.isComposing || e.keyCode === 229 || e.altKey) return null;
    let action;
    if (e.ctrlKey || e.metaKey) {
      if (e.shiftKey) {
        if (e.code === "Digit8" || e.key === "8" || e.key === "*") action = "bullet";
        if (e.code === "Digit7" || e.key === "7" || e.key === "&") action = "number";
      } else {
        action = { b: "bold", i: "italic", e: "code" }[e.key.toLowerCase()];
      }
    } else if (e.key === "Enter") action = "enter";
    else if (e.key === "Backspace" && !e.shiftKey) action = "backspace";
    else if (e.key === "Tab") action = e.shiftKey ? "outdent" : "indent";
    const edit = action && composerMarkdownEdit(value, selectionStart, selectionEnd, action);
    return edit || composerShortcut(e, isRunning, defaultRunningMode);
  }

  function composerDraftChanged(pane) {
    saveDraft(pane.activeThreadId, pane.el("composer-input").value);
    renderComposerPreview(pane);
    resizeComposerInput(pane);
    renderComposerSlashMenu(pane);
    syncComposerSendReady(pane);
  }

  function applyComposerEdit(pane, input, edit) {
    const { from, to, text, start, end } = edit;
    const direction = input.selectionDirection;
    if (input.value.slice(from, to) !== text) {
      input.setSelectionRange(from, to);
      let inserted;
      try {
        inserted = document.execCommand?.("insertText", false, text);
      } catch {
        // Some browsers expose the command but disable it.
      }
      if (!inserted) input.setRangeText(text, from, to, "preserve");
    }
    input.setSelectionRange(start, end, direction);
    composerDraftChanged(pane);
  }

  function renderComposerPreview(pane) {
    const preview = pane.el("composer-preview");
    if (preview.classList.contains("hidden")) return;
    const draft = pane.el("composer-input").value;
    const context = { projectId: state.activeProjectId, threadId: pane.activeThreadId };
    preview.innerHTML = draft.trim()
      ? renderMarkdown(draft, getThreadLookup(), context)
      : `<p class="composer-preview-empty">${escHtml(tr("composer.mdEmpty"))}</p>`;
    bindMessageActions(preview, context);
  }

  function setComposerPreview(pane, active) {
    const preview = pane.el("composer-preview");
    if (active === !preview.classList.contains("hidden")) return;
    handleMessageScroll(pane, pane.el("messages-container"));
    const button = pane.el("btn-composer-preview");
    const labelKey = active ? "composer.mdEdit" : "composer.mdPreview";
    button.dataset.i18n = labelKey;
    button.textContent = tr(labelKey);
    button.classList.toggle("is-active", active);
    button.setAttribute("aria-pressed", String(active));
    preview.classList.toggle("hidden", !active);
    pane.el("composer-input").classList.toggle("hidden", active);
    if (active) {
      renderComposerPreview(pane);
      preview.scrollTop = 0;
    } else {
      preview.replaceChildren();
    }
    resizeComposerInput(pane);
    renderComposerSlashMenu(pane);
  }

  const slashCommands = [
    {
      group: "slash.thread",
      commands: [
        { name: "new", description: "slash.new", hint: "slash.titleArg", run: (title) => {
          openNewThreadModal(title);
          $("tf-title").focus();
        } },
        { name: "jump", description: "slash.jump", run: openQuickJump },
        { name: "search", description: "slash.search", hint: "slash.queryArg", run: openQuickJump },
        { name: "stop", description: "slash.stop", when: ({ thread }) => isThreadRunning(thread), run: (_, pane) => pane.el("btn-stop").click() },
        { name: "reset", description: "slash.reset", run: (_, pane) => openResetSessionModal(pane, { returnFocus: pane.el("composer-input") }) },
        { name: "resolve", description: "slash.resolve", when: ({ activeWorker, thread }) => activeWorker ||
          (thread.role === "coordinator" && thread.is_default === false && thread.status !== "resolved" && !thread.pending_request), run: (_, pane) => pane.el("btn-resolve-thread").click() },
        { name: "reopen", description: "slash.reopen", when: ({ thread }) => (thread.role === "worker" || thread.is_default === false) && thread.status === "resolved", run: (_, pane) => pane.el("btn-resolve-thread").click() },
        { name: "resolve-done", description: "slash.resolve-done", when: ({ hasDoneWorker }) => hasDoneWorker, run: () => $("btn-resolve-done").click() },
        { name: "export", description: "slash.export", run: (_, pane) => pane.el("btn-export-md").click() },
        { name: "read", description: "slash.read", run: (_, pane) => dismissReadDivider(pane) },
      ],
    },
    {
      group: "slash.projectGroup",
      commands: [
        { name: "project", description: "slash.project", run: () => {
          if ($("btn-toggle-sidebar").offsetWidth) setSidebarOpen(true);
          setProjectSwitcherOpen(true);
        } },
        { name: "settings", description: "slash.settings", run: (_, pane) => openProjectPage("settings", $("pp-name"), { returnFocus: pane.el("composer-input") }) },
        { name: "file", description: "slash.file", hint: "slash.pathArg", run: (path) => {
          if (path) void preview.openFile(path);
          else preview.openPicker();
        } },
        { name: "diff", description: "slash.diff", run: (_, pane) => openDiffModal({ threadId: pane.activeThreadId, trigger: pane.el("composer-input") }) },
        { name: "commit", description: "slash.commit", when: ({ canManageWorktree }) => canManageWorktree, run: () => $("btn-commit-wt").click() },
        { name: "merge", description: "slash.merge", when: ({ canManageWorktree }) => canManageWorktree, run: (_, pane) => openDiffModal({ threadId: pane.activeThreadId, trigger: pane.el("composer-input") }) },
      ],
    },
    {
      group: "slash.tools",
      commands: [
        { name: "memory", description: "slash.memory", run: (_, pane) => openProjectPage("memory", $("memory-search"), { returnFocus: pane.el("composer-input") }) },
        { name: "library", description: "slash.library", run: (_, pane) => openProjectPage("library", $("library-search"), { returnFocus: pane.el("composer-input") }) },
        { name: "model", description: "slash.model", hint: "slash.driverArg", run: (argument, pane) => switchSlashDriver(pane, argument) },
        { name: "usage", description: "slash.usage", run: (_, pane) => usage.open(pane.el("composer-input")) },
        { name: "theme", description: "slash.theme", hint: "slash.themeArg", run: (argument) => runSlashTheme(argument) },
        { name: "lang", description: "slash.lang", run: () => $("btn-lang").click() },
      ],
    },
  ].flatMap(({ group, commands }) => commands.map((command) => ({ ...command, group })));


  function parseSlashCommand(value) {
    if (/[\r\n\u2028\u2029]/.test(value)) return null;
    const match = /^\/([a-zA-Z0-9_-]*)(?:\s+(.*))?$/.exec(value);
    return match ? { token: match[1].toLowerCase(), argument: (match[2] || "").trim() } : null;
  }

  function filterSlashCommands(query, { thread, isGit, threads }) {
    if (!query || !thread || (!query.token && query.argument)) return [];
    const activeWorker = thread.role === "worker" && thread.status !== "resolved" && !thread.pending_request;
    const canManageWorktree = activeWorker && (thread.repo_id || isGit) && thread.workspace_mode === "worktree" && Boolean(thread.branch_name);
    const hasDoneWorker = threads.some(isResolvableDone);
    const matches = slashCommands.filter(({ name, hint, when }) =>
      name.startsWith(query.token) && (!query.argument || hint) &&
      (!when || when({ thread, activeWorker, canManageWorktree, hasDoneWorker }))
    );
    const exactCommand = slashCommands.find(({ name }) => name === query.token);
    return exactCommand && !matches.includes(exactCommand) ? [] : matches;
  }

  function selectSlashOption(pane, index, scroll = false) {
    const menu = pane.el("composer-slash-menu");
    menu.children[pane.slashIndex]?.setAttribute("aria-selected", "false");
    pane.slashIndex = index;
    const row = menu.children[pane.slashIndex];
    const input = pane.el("composer-input");
    if (row) {
      row.setAttribute("aria-selected", "true");
      input.setAttribute("aria-activedescendant", row.id);
      if (scroll) row.scrollIntoView({ block: "nearest", inline: "nearest" });
    } else {
      input.removeAttribute("aria-activedescendant");
    }
  }

  function renderComposerSlashMenu(pane, hide = false) {
    const input = pane.el("composer-input");
    const menu = pane.el("composer-slash-menu");
    const threadId = pane.activeThreadId;
    const visible = !hide && document.activeElement === input && state.activeProject &&
      !pane.el("composer-wrap").classList.contains("hidden") && !input.classList.contains("hidden") &&
      state.dismissedSlashDrafts.get(threadId) !== input.value;
    const query = visible ? parseSlashCommand(input.value) : null;
    const matches = filterSlashCommands(query, {
      thread: getActiveThread(pane), isGit: state.activeProjectIsGit, threads: state.threads,
    });
    const scope = matches.length ? `${threadId}/${query.token}` : "";
    const key = scope ? JSON.stringify([scope, i18n?.getLang(), matches.map(({ name }) => name)]) : "";
    if (matches.length) {
      closeRuntimePicker(pane);
      closeWorkerGitMenu(pane);
    }
    if (key === pane.slashMenuKey) return;
    const sameScope = scope === pane.slashMenuScope;
    const selected = sameScope ? pane.slashMatches[pane.slashIndex]?.name : null;
    pane.slashMenuKey = key;
    pane.slashMenuScope = scope;
    pane.slashMatches = matches;
    pane.slashIndex = 0;
    menu.classList.toggle("hidden", !matches.length);
    if (!matches.length) {
      menu.replaceChildren();
      input.removeAttribute("aria-activedescendant");
      return;
    }
    menu.innerHTML = matches.map(({ name, hint, description, group }) => `
      <div id="${menu.id === "composer-slash-menu" ? "slash-option" : "worker-slash-option"}-${name}" class="slash-menu-option" role="option" aria-selected="false" data-slash-command="${name}">
        <span class="slash-menu-token"><code>/${name}</code>${hint ? `<span>[${escHtml(tr(hint))}]</span>` : ""}</span>
        <span class="slash-menu-description">${escHtml(tr(description))}</span>
        <span class="slash-menu-group">${escHtml(tr(group))}</span>
      </div>`).join("");
    menu.scrollTop = 0;
    const index = sameScope ? matches.findIndex(({ name }) => name === selected) : 0;
    selectSlashOption(pane, index, index > 0);
  }

  function runSlashCommand(pane, command) {
    const query = parseSlashCommand(pane.el("composer-input").value);
    if (!query || !command) return;
    setComposerDraft(pane.activeThreadId, "");
    focusConversation(pane);
    command.run(query.argument, pane);
  }

  function handleSlashMenuKey(pane, e, input) {
    if (!pane.slashMatches.length || e.isComposing || e.keyCode === 229 || e.altKey) return false;
    if (e.key === "Escape") {
      state.dismissedSlashDrafts.set(pane.activeThreadId, input.value);
      renderComposerSlashMenu(pane);
    } else if (e.shiftKey) {
      return false;
    } else if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      if (e.ctrlKey || e.metaKey) return false;
      const size = pane.slashMatches.length;
      const index = e.key === "ArrowDown" ? (pane.slashIndex + 1) % size : (Math.max(0, pane.slashIndex) + size - 1) % size;
      selectSlashOption(pane, index, true);
    } else if (e.key === "Tab" && !e.ctrlKey && !e.metaKey && pane.slashIndex >= 0) {
      const command = pane.slashMatches[pane.slashIndex];
      const tokenEnd = parseSlashCommand(input.value).token.length + 1;
      const suffix = input.value.slice(tokenEnd) || (command.hint ? " " : "");
      const completed = `/${command.name}${suffix}`;
      if (completed === input.value) return false;
      applyComposerEdit(pane, input, composerReplacement(0, input.value.length, completed));
    } else if (e.key === "Enter" && !e.ctrlKey && !e.metaKey) {
      runSlashCommand(pane, pane.slashMatches[pane.slashIndex]);
    } else {
      return false;
    }
    e.preventDefault();
    return true;
  }

  function switchSlashDriver(pane, argument) {
    const thread = getActiveThread(pane);
    if (!thread) return;
    const driver = state.catalog.drivers.find((entry) => entry.id === argument.toLowerCase());
    if (!driver || driver.available === false || driver.id === composerRuntime(thread).driver) {
      openRuntimePicker(pane);
    } else {
      void commitComposerRuntime(pane, driver.id, driver.models?.[0]?.id ?? "");
    }
  }

  const runtimeNames = { agy: "Agy", codex: "Codex", claude: "Claude", pi: "Pi" };
  const runtimeName = (id) => runtimeNames[id] || id;

  function findCatalogDriver(driverId) {
    return (state.catalog?.drivers || []).find((d) => d.id === driverId) || null;
  }

  function isGroupedEffortModel(modelEntry) {
    return Boolean(modelEntry?.effort_models && Object.keys(modelEntry.effort_models).length > 0);
  }

  function findCatalogModel(driverId, modelId) {
    const driver = findCatalogDriver(driverId);
    const models = driver?.models || [];
    const target = String(modelId ?? "");
    for (const entry of models) {
      if (entry.id === target) {
        if (isGroupedEffortModel(entry)) {
          const match = Object.entries(entry.effort_models).find(([, variantId]) => variantId === target);
          return { model: entry, variantEffort: match ? match[0] : (entry.default_effort || "") };
        }
        return { model: entry, variantEffort: "" };
      }
    }
    if (!target) return null;
    for (const entry of models) {
      if (!isGroupedEffortModel(entry)) continue;
      const match = Object.entries(entry.effort_models).find(([, variantId]) => variantId === target);
      if (match) return { model: entry, variantEffort: match[0] };
    }
    return null;
  }

  function nearestEffort(effort, supported) {
    if (!effort || !Array.isArray(supported) || !supported.length) return "";
    if (supported.includes(effort)) return effort;
    const targetIdx = EFFORT_ORDER.indexOf(effort);
    if (targetIdx < 0) return "";
    let best = "";
    let bestDist = Infinity;
    let bestIdx = Infinity;
    for (const candidate of supported) {
      const idx = EFFORT_ORDER.indexOf(candidate);
      if (idx < 0) continue;
      const dist = Math.abs(idx - targetIdx);
      // Tie-break downward so clamping never unexpectedly escalates reasoning cost.
      if (dist < bestDist || (dist === bestDist && idx < bestIdx)) {
        best = candidate;
        bestDist = dist;
        bestIdx = idx;
      }
    }
    return best;
  }

  function supportedEffortsForModel(driverId, modelId) {
    const found = findCatalogModel(driverId, modelId ?? "");
    if (found?.model && Array.isArray(found.model.efforts)) return found.model.efforts;
    return supportedEffortsForDriver(driverId);
  }

  function resolveGroupedModelVariant(modelEntry, preferredEffort) {
    const efforts = Array.isArray(modelEntry?.efforts) ? modelEntry.efforts : [];
    const map = modelEntry?.effort_models || {};
    if (preferredEffort && map[preferredEffort]) {
      return { model: map[preferredEffort], effort: preferredEffort };
    }
    if (preferredEffort) {
      const clamped = nearestEffort(preferredEffort, efforts);
      if (clamped && map[clamped]) {
        return { model: map[clamped], effort: clamped };
      }
    }
    const fallbackEffort = modelEntry?.default_effort && map[modelEntry.default_effort]
      ? modelEntry.default_effort
      : (efforts.find((tier) => map[tier]) || "");
    return {
      model: (fallbackEffort && map[fallbackEffort]) || modelEntry?.id || "",
      effort: fallbackEffort,
    };
  }

  function resolveModelSelection(driverId, clickedModelId, prevRuntime) {
    const prevFound = prevRuntime ? findCatalogModel(prevRuntime.driver, prevRuntime.model ?? "") : null;
    const prevTier = prevFound && isGroupedEffortModel(prevFound.model)
      ? (prevFound.variantEffort || "")
      : String(prevRuntime?.effort || "");
    const targetFound = findCatalogModel(driverId, clickedModelId ?? "");
    if (targetFound && isGroupedEffortModel(targetFound.model)) {
      if (prevRuntime && prevRuntime.driver === driverId && prevFound?.model?.id === targetFound.model.id) {
        return { driver: driverId, model: prevRuntime.model, effort: "" };
      }
      const resolved = resolveGroupedModelVariant(targetFound.model, prevTier);
      return { driver: driverId, model: resolved.model, effort: "" };
    }
    const efforts = supportedEffortsForModel(driverId, clickedModelId ?? "");
    const rawPrevEffort = String(prevRuntime?.effort || "");
    const nextEffort = efforts.length && rawPrevEffort ? nearestEffort(rawPrevEffort, efforts) : "";
    return { driver: driverId, model: clickedModelId ?? "", effort: nextEffort };
  }

  function groupedVariantEffort(found, explicitEffort) {
    if (!found || !isGroupedEffortModel(found.model)) return "";
    const raw = String(explicitEffort || "");
    if (raw && found.model.effort_models?.[raw]) return raw;
    return found.variantEffort || found.model.default_effort || "";
  }

  function composerRuntime(thread) {
    const draft = state.composerOptionsByThread[thread.id];
    const driver = draft?.driver || thread.driver;
    const model = draft && draft.model !== undefined ? draft.model : thread.model;
    const found = findCatalogModel(driver, model ?? "");
    if (found && isGroupedEffortModel(found.model)) {
      const legacyEffort = draft?.effortSet ? String(draft.effort || "") : String(thread.effort || "");
      const effectiveEffort = legacyEffort && found.model.effort_models?.[legacyEffort] ? legacyEffort : "";
      return { driver, model, effort: effectiveEffort, effortSet: Boolean(draft?.effortSet) };
    }
    const efforts = supportedEffortsForModel(driver, model ?? "");
    let effort = draft?.effortSet ? String(draft.effort || "") : String(thread.effort || "");
    if (effort && !efforts.includes(effort)) effort = nearestEffort(effort, efforts);
    return { driver, model, effort, effortSet: Boolean(draft?.effortSet) };
  }

  function usesDraftRuntime(thread) {
    // A send or Run Next can start a turn before the running event reaches this tab.
    return isThreadRunning(thread) || state.busyComposers.has(thread.id) ||
      Boolean(state.composerOptionsByThread[thread.id]);
  }

  function isRuntimeSaving(threadId) {
    return Boolean(threadId && (state.runtimePatches?.has(threadId) || state.effortPatches?.has(threadId)));
  }

  function formatRuntimeModelName(driver, model, found) {
    if (!model) return tr("usage.defaultModel");
    const rawLabel = found?.model?.label ? String(found.model.label).trim() : "";
    if (!rawLabel) return model;
    const prefix = `${runtimeName(driver)} `;
    if (rawLabel.length > prefix.length && rawLabel.toLowerCase().startsWith(prefix.toLowerCase())) {
      const stripped = rawLabel.slice(prefix.length).trim();
      if (stripped) return stripped;
    }
    return rawLabel;
  }

  function formatRuntimeTriggerLabel(driver, model, effort) {
    const found = findCatalogModel(driver, model ?? "");
    const modelName = formatRuntimeModelName(driver, model ?? "", found);
    if (found && isGroupedEffortModel(found.model)) {
      const activeEffort = groupedVariantEffort(found, effort);
      const effortLabel = activeEffort ? effortDisplayLabel(activeEffort) : "";
      const label = effortLabel
        ? `${runtimeName(driver)} · ${modelName} · ${effortLabel}`
        : `${runtimeName(driver)} · ${modelName}`;
      return { modelName, activeEffort, effortLabel, label };
    }
    const efforts = supportedEffortsForModel(driver, model ?? "");
    const activeEffort = efforts.includes(String(effort || "")) ? String(effort || "") : "";
    const effortLabel = activeEffort ? effortDisplayLabel(activeEffort) : "";
    const label = effortLabel
      ? `${runtimeName(driver)} · ${modelName} · ${effortLabel}`
      : `${runtimeName(driver)} · ${modelName}`;
    return { modelName, activeEffort, effortLabel, label };
  }

  function renderRuntimePicker(pane, thread) {
    const trigger = pane.el("btn-runtime-picker");
    const { driver, model, effort } = composerRuntime(thread);
    const { modelName, activeEffort, effortLabel, label } = formatRuntimeTriggerLabel(driver, model, effort);
    const available = state.catalog.drivers.some((entry) => entry.available !== false);
    const draftOnly = isThreadRunning(thread) || Boolean(state.composerOptionsByThread[thread.id]);
    trigger.dataset.driver = driver;
    trigger.dataset.effort = activeEffort;
    trigger.querySelector(".runtime-picker-driver").textContent = `${runtimeName(driver)} · `;
    trigger.querySelector(".runtime-picker-model").textContent = modelName;
    const effortBadge = trigger.querySelector(".runtime-picker-effort-badge");
    if (effortBadge) {
      effortBadge.classList.toggle("hidden", !effortLabel);
      const effortValue = effortBadge.querySelector(".runtime-picker-effort-value");
      if (effortValue) effortValue.textContent = effortLabel;
    }
    trigger.disabled = !available;
    trigger.title = !available ? `${label}\n${tr("project.cliSetup")}`
      : draftOnly ? `${label}\n${tr("runtimePicker.nextMessage")}` : label;
    trigger.setAttribute("aria-label", label);
    if (pane.runtimePicker?.threadId !== thread.id || !available) closeRuntimePicker(pane);
    else renderRuntimeOptions(pane);
  }

  function positionRuntimePicker(pane) {
    if (!pane.runtimePicker) return;
    const anchor = pane.el("btn-runtime-picker").getBoundingClientRect();
    const footer = pane.el("composer-wrap").getBoundingClientRect();
    const menu = pane.el("runtime-picker-menu");
    const viewport = window.visualViewport;
    const top = viewport?.offsetTop || 0;
    const left = viewport?.offsetLeft || 0;
    const edge = 12;
    const gap = 6;
    const minLeft = Math.max(footer.left, left) + edge;
    const maxRight = Math.min(footer.right, left + (viewport?.width || window.innerWidth)) - edge;
    const width = Math.max(0, Math.min(352, maxRight - minLeft));
    const x = Math.min(Math.max(anchor.left, minLeft), maxRight - width);
    const bottom = Math.min(anchor.top, top + (viewport?.height || window.innerHeight)) - gap;
    menu.style.setProperty("--runtime-picker-width", `${width}px`);
    menu.style.setProperty("--runtime-picker-left", `${x - footer.left}px`);
    menu.style.setProperty("--runtime-picker-bottom", `${footer.bottom - bottom}px`);
    menu.style.setProperty("--runtime-picker-space", `${Math.max(0, bottom - top - 8)}px`);
  }

  function renderRuntimeEffort(pane, thread, runtime, driver) {
    const section = pane.el("runtime-picker-effort");
    const group = pane.el("runtime-picker-effort-group");
    if (!section || !group) return;
    const previewModel = runtime.driver === driver.id ? (runtime.model ?? "") : (driver.models?.[0]?.id ?? "");
    const found = findCatalogModel(driver.id, previewModel);
    const grouped = Boolean(found && isGroupedEffortModel(found.model));
    const efforts = supportedEffortsForModel(driver.id, previewModel);
    if (!efforts.length) {
      section.classList.add("hidden");
      if (pane.runtimePicker.effortKey !== "") {
        group.replaceChildren();
        pane.runtimePicker.effortKey = "";
      }
      return;
    }
    section.classList.remove("hidden");
    let activeEffort;
    if (grouped) {
      activeEffort = groupedVariantEffort(found, runtime.driver === driver.id ? runtime.effort : "") || efforts[0];
    } else {
      const rawEffort = runtime.driver === driver.id ? String(runtime.effort || "") : "";
      activeEffort = efforts.includes(rawEffort) ? rawEffort : "";
    }
    const effortKey = JSON.stringify([driver.id, previewModel, grouped, activeEffort, efforts, i18n?.getLang()]);
    if (effortKey === pane.runtimePicker.effortKey) return;
    pane.runtimePicker.effortKey = effortKey;

    const wasFocused = group.contains(document.activeElement);
    const focusedEffort = document.activeElement?.dataset?.effort;
    const saving = isRuntimeSaving(thread.id);
    const items = grouped ? efforts : ["", ...efforts];
    group.innerHTML = items.map((value) => {
      const selected = value === activeEffort;
      const label = effortDisplayLabel(value);
      return `<button type="button" class="runtime-picker-effort-btn" role="radio" data-effort="${escHtml(value)}"
        tabindex="${selected ? 0 : -1}" aria-checked="${selected}" title="${escHtml(tr("composer.effortLabel", { level: label }))}" ${saving ? "disabled" : ""}>${escHtml(label)}</button>`;
    }).join("");
    if (wasFocused) {
      const next = Array.from(group.children).find((entry) => entry.dataset.effort === focusedEffort)
        || group.querySelector('[aria-checked="true"]')
        || group.firstElementChild;
      next?.focus({ preventScroll: true });
    }
  }

  function renderRuntimeOptions(pane) {
    const thread = getActiveThread(pane);
    if (!thread || !pane.runtimePicker) return;
    const runtime = composerRuntime(thread);
    const driver = state.catalog.drivers.find((entry) => entry.id === pane.runtimePicker.driverId);
    if (!driver) return;
    const query = pane.el("runtime-picker-filter").value.trim().toLowerCase();
    const key = JSON.stringify([runtime.driver, runtime.model, driver.id, query, i18n?.getLang()]);
    if (key !== pane.runtimePicker.optionsKey) {
      pane.runtimePicker.optionsKey = key;

      const defaultModel = tr("usage.defaultModel");
      const defaultBadge = tr("runtimePicker.default");
      const models = (driver.models || []).slice();
      const rawCurrent = runtime.driver === driver.id ? (runtime.model ?? "") : null;
      const currentFound = rawCurrent !== null ? findCatalogModel(driver.id, rawCurrent) : null;
      const currentOptionId = currentFound ? currentFound.model.id : rawCurrent;
      if (rawCurrent && !currentFound) {
        models.push({ id: rawCurrent, label: rawCurrent });
      }
      const matches = models.filter(({ id, label, effort_models: effortModels }) => {
        const variantIds = effortModels ? Object.values(effortModels) : [];
        const searchable = id ? [id, label, ...variantIds] : [label, defaultModel, defaultBadge];
        return searchable.some((value) => value.toLowerCase().includes(query));
      });
      const highlighted = matches.find(({ id }) => id === currentOptionId) || matches[0];
      const list = pane.el("runtime-picker-models");
      const wasFocused = list.contains(document.activeElement);
      const focusedModel = document.activeElement?.dataset.model;
      list.innerHTML = matches.map(({ id, label }) => `
        <button type="button" class="runtime-picker-option" role="option" data-model="${escHtml(id)}"
          tabindex="${id === highlighted?.id ? 0 : -1}" aria-selected="${id === currentOptionId}" title="${escHtml(id || defaultModel)}">
          <span class="runtime-picker-option-label">${escHtml(id ? label : defaultModel)}</span>
          ${id === "" ? `<span class="runtime-picker-default">${escHtml(defaultBadge)}</span>` : ""}
          ${id === currentOptionId ? '<span class="runtime-picker-check" aria-hidden="true">✓</span>' : ""}
        </button>`).join("");
      pane.el("runtime-picker-empty").classList.toggle("hidden", matches.length > 0);
      list.classList.toggle("hidden", matches.length === 0);
      if (wasFocused) {
        const option = Array.from(list.children).find((entry) => entry.dataset.model === focusedModel);
        focusRuntimeOption(pane, option || list.querySelector('[tabindex="0"]'));
      }
    }
    renderRuntimeEffort(pane, thread, runtime, driver);
    if (isRuntimeSaving(thread.id)) setRuntimePickerSaving(pane, true);
  }

  function selectRuntimeDriver(pane, driver) {
    pane.runtimePicker.driverId = driver.id;
    const tabs = pane.el("runtime-picker-tabs");
    for (const tab of tabs.children) {
      const selected = tab.dataset.driver === driver.id;
      tab.setAttribute("aria-selected", String(selected));
      tab.tabIndex = selected ? 0 : -1;
    }
    pane.el("runtime-picker-panel").setAttribute("aria-labelledby", `${pane.el("runtime-picker-tabs").id}-${driver.id}`);
    const filter = pane.el("runtime-picker-filter");
    filter.value = "";
    filter.classList.toggle("hidden", (driver.models?.length || 0) <= 8);
    const runtime = composerRuntime(getActiveThread(pane));
    pane.el("runtime-picker-custom").classList.toggle("hidden", !driver.supports_custom_model && driver.id !== "pi");
    pane.el("runtime-picker-custom-model").value = runtime.driver === driver.id && runtime.model?.includes("/")
      ? runtime.model : "";
    renderRuntimeOptions(pane);
    positionRuntimePicker(pane);
    pane.el("runtime-picker-models").scrollTop = 0;
    tabs.querySelector(`[data-driver="${CSS.escape(driver.id)}"]`)?.focus({ preventScroll: true });
  }

  function openRuntimePicker(pane) {
    const thread = getActiveThread(pane);
    if (!thread || pane.el("btn-runtime-picker").disabled) return;
    const runtime = composerRuntime(thread);
    const drivers = state.catalog.drivers.filter(
      (driver) => driver.id !== "agy" || driver.available !== false || runtime.driver === "agy"
    );
    const installed = drivers.filter((driver) => driver.available !== false);
    const selected = installed.find((driver) => driver.id === runtime.driver) || installed[0];
    if (!selected) return;

    renderComposerSlashMenu(pane, true);
    for (const p of Object.values(conversationPanes)) {
      if (p !== pane) closeRuntimePicker(p);
    }
    closeWorkerGitMenu(pane);
    pane.runtimePicker = { threadId: thread.id, optionsKey: "", effortKey: "" };
    const menu = pane.el("runtime-picker-menu");
    const hint = pane.el("runtime-picker-hint");
    const unavailable = drivers.filter((driver) => driver.available === false && driver.id !== "agy");
    hint.classList.toggle("hidden", !unavailable.length);
    hint.textContent = unavailable.length
      ? tr("runtimePicker.installHint", { drivers: unavailable.map(({ id }) => runtimeName(id)).join(", ") })
      : "";
    pane.el("runtime-picker-tabs").innerHTML = drivers.map(({ id, available }) => `
      <button type="button" class="runtime-picker-tab" id="${pane.el("runtime-picker-tabs").id}-${escHtml(id)}" data-driver="${escHtml(id)}"
        role="tab" aria-controls="${pane.el("runtime-picker-panel").id}" aria-disabled="${available === false}"
        ${available === false && id !== "agy" ? `aria-describedby="${hint.id}"` : ""}>${escHtml(runtimeName(id))}</button>`).join("");
    positionRuntimePicker(pane);
    menu.classList.remove("hidden");
    pane.el("btn-runtime-picker").setAttribute("aria-expanded", "true");
    selectRuntimeDriver(pane, selected);
    setRuntimePickerSaving(pane, isRuntimeSaving(thread.id));
  }

  function closeRuntimePicker(pane, restoreFocus = false) {
    if (!pane.runtimePicker) return;
    pane.runtimePicker = null;
    const menu = pane.el("runtime-picker-menu");
    menu.classList.add("hidden");
    menu.setAttribute("aria-busy", "false");
    const trigger = pane.el("btn-runtime-picker");
    trigger.setAttribute("aria-expanded", "false");
    if (restoreFocus) trigger.focus({ preventScroll: true });
  }

  function setRuntimePickerSaving(pane, saving) {
    const menu = pane.el("runtime-picker-menu");
    menu.setAttribute("aria-busy", String(saving));
    for (const control of menu.querySelectorAll("button, input")) control.disabled = saving;
  }

  async function commitComposerRuntime(pane, driver, model) {
    const thread = getActiveThread(pane);
    if (!thread || isRuntimeSaving(thread.id)) return;
    const picker = pane.runtimePicker;
    const prev = composerRuntime(thread);
    const resolved = resolveModelSelection(driver, model, prev);
    if (usesDraftRuntime(thread)) {
      state.composerOptionsByThread[thread.id] = {
        driver: resolved.driver,
        model: resolved.model,
        effort: resolved.effort,
        effortSet: prev.effortSet || resolved.effort !== String(thread.effort || ""),
      };
      renderRuntimePicker(pane, thread);
      renderContextRing(pane, thread);
      return;
    }

    state.runtimePatches.add(thread.id);
    setRuntimePickerSaving(pane, true);
    renderComposerQueue(pane);
    try {
      const payload = { driver: resolved.driver, model: resolved.model };
      if (resolved.effort !== String(thread.effort || "")) {
        payload.effort = resolved.effort;
      }
      const { thread: saved } = await apiJson(`/api/threads/${thread.id}`, {
        method: "PATCH",
        body: JSON.stringify(payload),
      });
      const index = state.threads.findIndex((entry) => entry.id === thread.id);
      // An older GET or PATCH response must not replace a newer thread update.
      if (index >= 0 && saved.updated_at >= state.threads[index].updated_at) {
        const current = state.threads[index];
        state.threads[index] = {
          ...current,
          driver: saved.driver,
          model: saved.model,
          effort: saved.effort ?? current.effort ?? "",
          context_tokens: saved.context_tokens ?? current.context_tokens ?? 0,
          context_window: saved.context_window ?? current.context_window ?? 0,
          updated_at: saved.updated_at,
        };
        syncActiveProjectSnapshot();
      }
      renderSidebarThreads();
      if (index >= 0 && pane.activeThreadId === thread.id) {
        renderRuntimePicker(pane, state.threads[index]);
        renderContextRing(pane, state.threads[index]);
      }
    } catch (err) {
      toast(tr("error.failed", { msg: err.message }));
    } finally {
      state.runtimePatches.delete(thread.id);
      if (pane.activeThreadId === thread.id) {
        const wasSaving = pane.el("runtime-picker-menu").getAttribute("aria-busy") === "true";
        setRuntimePickerSaving(pane, false);
        const latest = getActiveThread(pane);
        if (latest && latest.id === thread.id) renderRuntimePicker(pane, latest);
        if (wasSaving && picker && pane.runtimePicker === picker && document.activeElement === document.body) {
          const selectedOpt = pane.el("runtime-picker-models").querySelector('[aria-selected="true"]');
          const activeTab = pane.el("runtime-picker-tabs").querySelector(`[data-driver="${CSS.escape(picker.driverId)}"]`);
          (selectedOpt || activeTab)?.focus({ preventScroll: true });
        }
        renderComposerQueue(pane);
      }
    }
  }

  function focusRuntimeOption(pane, option) {
    if (!option) return;
    const previous = pane.el("runtime-picker-models").querySelector('[tabindex="0"]');
    if (previous) previous.tabIndex = -1;
    option.tabIndex = 0;
    option.focus({ preventScroll: true });
    option.scrollIntoView({ block: "nearest" });
  }

  function wireRuntimePicker(pane) {
    const trigger = pane.el("btn-runtime-picker");
    const menu = pane.el("runtime-picker-menu");
    const tabs = pane.el("runtime-picker-tabs");
    const list = pane.el("runtime-picker-models");
    const filter = pane.el("runtime-picker-filter");
    const effortGroup = pane.el("runtime-picker-effort-group");

    trigger.addEventListener("click", () => {
      if (pane.runtimePicker) closeRuntimePicker(pane, true);
      else openRuntimePicker(pane);
    });
    document.addEventListener("click", (event) => {
      if (!pane.runtimePicker) return;
      const path = typeof event.composedPath === "function" ? event.composedPath() : [];
      const insideMenu = path.includes(menu) || menu.contains(event.target);
      const insideTrigger = path.includes(trigger) || trigger.contains(event.target);
      if (!insideMenu && !insideTrigger) closeRuntimePicker(pane);
    });
    tabs.addEventListener("click", (event) => {
      const tab = event.target.closest('[role="tab"][aria-disabled="false"]');
      if (!tab || !pane.runtimePicker || tab.dataset.driver === pane.runtimePicker.driverId) return;
      event.stopPropagation();
      selectRuntimeDriver(pane, state.catalog.drivers.find((driver) => driver.id === tab.dataset.driver));
    });
    filter.addEventListener("input", () => renderRuntimeOptions(pane));
    list.addEventListener("click", (event) => {
      const option = event.target.closest('[role="option"]');
      if (!option || option.disabled || !pane.runtimePicker) return;
      event.stopPropagation();
      void commitComposerRuntime(pane, pane.runtimePicker.driverId, option.dataset.model);
    });
    effortGroup?.addEventListener("click", (event) => {
      const option = event.target.closest('[role="radio"]');
      if (!option || option.disabled || !pane.runtimePicker) return;
      event.stopPropagation();
      void commitComposerEffort(pane, option.dataset.effort ?? "");
    });
    effortGroup?.addEventListener("focusout", (event) => {
      if (effortGroup.contains(event.relatedTarget)) return;
      const checked = effortGroup.querySelector('[aria-checked="true"]') || effortGroup.firstElementChild;
      for (const radio of effortGroup.querySelectorAll('[role="radio"]')) {
        radio.tabIndex = radio === checked ? 0 : -1;
      }
    });
    pane.el("runtime-picker-custom").addEventListener("submit", (event) => {
      event.preventDefault();
      if (!pane.runtimePicker) return;
      void commitComposerRuntime(pane, pane.runtimePicker.driverId, pane.el("runtime-picker-custom-model").value);
    });
    menu.addEventListener("keydown", (event) => {
      if (event.isComposing || event.keyCode === 229 || event.altKey || event.ctrlKey || event.metaKey) return;
      if (!pane.runtimePicker) return;
      const key = event.key;
      if (key === "Enter" && (list.contains(event.target) || event.target === pane.el("runtime-picker-custom-model"))) {
        event.preventDefault();
        if (list.contains(event.target)) event.target.click();
        else event.target.form.requestSubmit();
      } else if ((key === "Enter" || key === " ") && effortGroup?.contains(event.target)) {
        const radio = event.target.closest('[role="radio"]');
        if (radio && !radio.disabled) {
          event.preventDefault();
          radio.click();
        }
      } else if (tabs.contains(event.target) && (key === "ArrowRight" || key === "ArrowLeft")) {
        const choices = [...tabs.querySelectorAll('[aria-disabled="false"]')];
        const index = choices.findIndex((tab) => tab.dataset.driver === pane.runtimePicker.driverId);
        const step = key === "ArrowRight" ? 1 : -1;
        event.preventDefault();
        choices[(index + step + choices.length) % choices.length].click();
      } else if (effortGroup?.contains(event.target) &&
                 (key === "ArrowRight" || key === "ArrowLeft" || key === "ArrowDown" || key === "ArrowUp")) {
        const radios = [...effortGroup.querySelectorAll('[role="radio"]:not(:disabled)')];
        if (!radios.length) return;
        const index = radios.indexOf(event.target);
        const step = key === "ArrowRight" || key === "ArrowDown" ? 1 : -1;
        event.preventDefault();
        const next = radios[(index + step + radios.length) % radios.length];
        for (const radio of radios) radio.tabIndex = radio === next ? 0 : -1;
        next.focus({ preventScroll: true });
      } else if ((key === "ArrowDown" || key === "ArrowUp") &&
                 (list.contains(event.target) || tabs.contains(event.target) || event.target === filter)) {
        const options = Array.from(list.children);
        if (!options.length) return;
        const index = options.indexOf(event.target);
        const step = key === "ArrowDown" ? 1 : -1;
        event.preventDefault();
        focusRuntimeOption(pane, index < 0 ? list.querySelector('[tabindex="0"]')
          : options[(index + step + options.length) % options.length]);
      }
    });
  }

  function supportedEffortsForDriver(driverId) {
    const entry = (state.catalog?.drivers || []).find((d) => d.id === driverId);
    if (Array.isArray(entry?.efforts)) return entry.efforts;
    if (Array.isArray(state.efforts?.[driverId])) return state.efforts[driverId];
    return [];
  }

  function effortDisplayLabel(effort) {
    const key = EFFORT_LABEL_KEYS[effort || ""];
    return key ? tr(key) : effort;
  }

  async function commitComposerEffort(pane, effort) {
    const thread = getActiveThread(pane);
    if (!thread || isRuntimeSaving(thread.id)) return;
    const picker = pane.runtimePicker;
    const current = composerRuntime(thread);
    const selectedDriver = picker?.driverId || current.driver;
    const switchingDriver = selectedDriver !== current.driver;
    const driverEntry = (state.catalog?.drivers || []).find((entry) => entry.id === selectedDriver);
    const previewModel = switchingDriver ? (driverEntry?.models?.[0]?.id ?? "") : current.model;
    const found = findCatalogModel(selectedDriver, previewModel);
    const grouped = Boolean(found && isGroupedEffortModel(found.model));

    let targetModel = previewModel;
    let targetEffort = effort;
    if (grouped) {
      const variantId = found.model.effort_models[effort];
      if (!variantId) return;
      targetModel = variantId;
      targetEffort = "";
    }

    if (usesDraftRuntime(thread)) {
      state.composerOptionsByThread[thread.id] = {
        driver: selectedDriver,
        model: targetModel,
        effort: targetEffort,
        effortSet: true,
      };
      renderRuntimePicker(pane, thread);
      if (switchingDriver || grouped) renderContextRing(pane, thread);
      return;
    }

    state.effortPatches.add(thread.id);
    setRuntimePickerSaving(pane, true);
    renderComposerQueue(pane);
    try {
      const payload = grouped
        ? { driver: selectedDriver, model: targetModel, effort: "" }
        : (switchingDriver ? { driver: selectedDriver, model: targetModel, effort: targetEffort } : { effort: targetEffort });
      const { thread: saved } = await apiJson(`/api/threads/${thread.id}`, {
        method: "PATCH",
        body: JSON.stringify(payload),
      });
      const index = state.threads.findIndex((entry) => entry.id === thread.id);
      if (index >= 0 && saved.updated_at >= state.threads[index].updated_at) {
        const prev = state.threads[index];
        state.threads[index] = {
          ...prev,
          driver: saved.driver ?? prev.driver,
          model: saved.model ?? prev.model,
          effort: saved.effort ?? "",
          context_tokens: saved.context_tokens ?? prev.context_tokens ?? 0,
          context_window: saved.context_window ?? prev.context_window ?? 0,
          updated_at: saved.updated_at,
        };
        syncActiveProjectSnapshot();
      }
      if (switchingDriver || grouped) renderSidebarThreads();
      if (index >= 0 && pane.activeThreadId === thread.id) {
        renderRuntimePicker(pane, state.threads[index]);
        if (switchingDriver || grouped) renderContextRing(pane, state.threads[index]);
      }
    } catch (err) {
      toast(tr("error.failed", { msg: err.message }));
    } finally {
      state.effortPatches.delete(thread.id);
      if (pane.activeThreadId === thread.id) {
        const wasSaving = pane.el("runtime-picker-menu").getAttribute("aria-busy") === "true";
        setRuntimePickerSaving(pane, false);
        const latest = getActiveThread(pane);
        if (latest && latest.id === thread.id) renderRuntimePicker(pane, latest);
        if (wasSaving && picker && pane.runtimePicker === picker && document.activeElement === document.body) {
          const checked = pane.el("runtime-picker-effort-group")?.querySelector('[aria-checked="true"]');
          const activeTab = pane.el("runtime-picker-tabs").querySelector(`[data-driver="${CSS.escape(picker.driverId)}"]`);
          (checked || activeTab)?.focus({ preventScroll: true });
        }
        renderComposerQueue(pane);
      }
    }
  }

  function estimateContextWindow(driverId, modelName) {
    const m = String(modelName || "").toLowerCase().trim();
    if (m.includes("[1m]") || m.includes("gemini")) return 1000000;
    const gptMatch = m.match(/(?:^|[^a-z0-9])gpt-(\d+)(?:\.(\d+))?(?:$|[^0-9])/);
    if (gptMatch) {
      const major = Number(gptMatch[1]);
      const minor = Number(gptMatch[2] || 0);
      return major > 5 || (major === 5 && minor >= 4) ? 1000000 : 200000;
    }
    const claudeMatch = m.match(/(?:^|[./:])claude-(opus|sonnet|haiku)-([1-9]\d?)(?:[.-](\d{1,2}))?(?:$|[-@:\[/])/);
    if (claudeMatch) {
      const family = claudeMatch[1];
      const major = Number(claudeMatch[2]);
      const minor = Number(claudeMatch[3] || 0);
      if ((family === "opus" || family === "sonnet") && (major > 4 || (major === 4 && minor >= 6))) {
        return 1000000;
      }
      return 200000;
    }
    if (m.includes("claude") || m.includes("opus") || m.includes("sonnet") || m.includes("haiku")) return 200000;
    if (m.includes("o3") || m.includes("o4") || m.includes("gpt-oss")) return 200000;
    const d = String(driverId || "").toLowerCase().trim();
    return d === "agy" || d === "codex" ? 1000000 : 200000;
  }

  function fmtCompactTokens(n) {
    const num = Math.max(0, Number(n) || 0);
    if (num >= 1000000) {
      const m = num / 1000000;
      return `${Number.isInteger(m) ? m : m.toFixed(1).replace(/\.0$/, "")}M`;
    }
    if (num >= 1000) return `${Math.round(num / 1000)}k`;
    return String(Math.round(num));
  }

  function contextRingMetrics(thread) {
    const runtime = thread ? composerRuntime(thread) : { driver: "", model: "" };
    const used = Math.max(0, Number(thread?.context_tokens) || 0);
    const total = Math.max(1, Number(thread?.context_window) || estimateContextWindow(runtime?.driver, runtime?.model));
    const ratio = Math.min(1, used / total);
    const pct = Math.min(100, Math.round(ratio * 100));
    const tier = pct >= 90 ? "danger" : pct >= 70 ? "warn" : "normal";
    const visualRatio = used > 0 ? Math.max(ratio, 0.03) : 0;
    const offset = CONTEXT_RING_CIRCUMFERENCE * (1 - visualRatio);
    return { used, total, ratio, pct, tier, offset };
  }

  function renderContextRing(pane, thread) {
    const ring = pane.el("composer-context-ring");
    if (!ring) return;
    const { used, total, pct, tier, offset } = contextRingMetrics(thread);
    const tooltip = tr("composer.contextTooltip", {
      used: fmtCompactTokens(used),
      total: fmtCompactTokens(total),
      pct,
    });
    ring.dataset.tier = tier;
    ring.dataset.pct = String(pct);
    ring.dataset.used = String(used);
    ring.dataset.window = String(total);
    ring.title = tooltip;
    ring.setAttribute("aria-label", tooltip);
    const arc = ring.querySelector(".context-ring-arc");
    if (arc) {
      arc.setAttribute("stroke-dasharray", CONTEXT_RING_CIRCUMFERENCE.toFixed(3));
      arc.setAttribute("stroke-dashoffset", offset.toFixed(3));
    }
  }

  function gitBarSignature(stat, review = null) {
    if (!stat && !review) return "";
    return JSON.stringify([
      stat?.branch || review?.branch || "",
      stat?.additions || 0,
      stat?.deletions || 0,
      stat?.files_changed || 0,
      Boolean(stat?.dirty || review?.dirty),
      stat?.ahead_commits || 0,
      review?.ahead || 0,
      review?.behind || 0,
      review?.head_sha || "",
      review?.check_status || "",
      Boolean(review?.landed),
      Boolean(review?.cleanup),
    ]);
  }

  function closeWorkerGitMenu(pane, restoreFocus = false) {
    if (!pane?.workerGitMenuOpen) return;
    pane.workerGitMenuOpen = false;
    pane.el("worker-git-bar-menu")?.classList.add("hidden");
    const btn = pane.el("worker-git-bar-menu-btn");
    if (btn) {
      btn.setAttribute("aria-expanded", "false");
      if (restoreFocus) btn.focus({ preventScroll: true });
    }
  }

  async function refreshWorkerGitStatus(t) {
    if (!t || t.role !== "worker" || t.worktree_cleaned) return;
    scheduleWorkerDiffStat(t.id, { delay: 0, resetDismiss: true });
    if (isBranchWorker(t)) {
      try {
        await refreshSelectedReview(t.id, true);
        scheduleProjectReviews(t.project_id);
      } catch (err) {
        toast(reviewReason(err.data?.code));
      }
    }
  }

  function renderWorkerGitBar(pane) {
    const bar = pane?.el("worker-git-bar");
    if (!bar) return;
    const t = getActiveThread(pane);
    const stat = t ? workerDiffStats.get(t.id) : null;
    const review = (t && isBranchWorker(t)) ? branchReviews.get(t.id) : null;
    const isWorktree = Boolean(t && t.workspace_mode === "worktree" && t.branch_name);
    const hasGit = Boolean(
      t && t.role === "worker" && !t.worktree_cleaned &&
      ((stat && stat.is_git) || isWorktree)
    );
    const dismissedSig = t ? dismissedGitBars.get(t.id) : null;
    const currentSig = gitBarSignature(stat, review);
    if (dismissedSig && dismissedSig !== currentSig) {
      dismissedGitBars.delete(t.id);
    }
    const isDismissed = Boolean(t && dismissedGitBars.has(t.id));
    const show = hasGit && !isDismissed;
    pane.el("btn-worker-refresh-branch")?.classList.toggle("hidden", !hasGit);
    pane.el("btn-worker-show-git-bar")?.classList.toggle("hidden", !(hasGit && isDismissed));
    bar.classList.toggle("hidden", !show);
    if (!show) {
      closeWorkerGitMenu(pane);
      return;
    }

    const branchLabel = stat?.branch || review?.branch || t.branch_name || "HEAD";
    const action = branchActions.get(t.id);
    const busy = Boolean(action) || isThreadRunning(t);
    const landed = Boolean(review?.landed);
    bar.classList.toggle("is-worktree", isWorktree);
    bar.classList.toggle("is-landed", landed);
    bar.dataset.threadId = t.id;

    const branchRefs = review?.base && branchLabel ? `${review.base} ← ${branchLabel}` : (t.base_branch && isWorktree ? `${t.base_branch} ← ${branchLabel}` : branchLabel);
    const branchTitle = tr("gitBar.openDiffTitle", { branch: branchRefs });
    const branchBtn = pane.el("worker-git-bar-branch");
    branchBtn.title = branchTitle;
    branchBtn.setAttribute("aria-label", branchTitle);
    pane.el("worker-git-bar-branch-name").textContent = branchLabel;
    pane.el("worker-git-bar-dirty").classList.toggle("hidden", !(stat?.dirty || review?.dirty));

    const abEl = pane.el("worker-git-bar-ahead-behind");
    if (review && review.head_sha && !t.worktree_cleaned) {
      abEl.textContent = tr("land.commits", { ahead: review.ahead, behind: review.behind });
      abEl.title = branchRefs;
      abEl.classList.remove("hidden");
    } else if (isWorktree && stat && Number(stat.ahead_commits) > 0) {
      abEl.textContent = tr("land.commits", { ahead: Number(stat.ahead_commits), behind: 0 });
      abEl.title = branchRefs;
      abEl.classList.remove("hidden");
    } else {
      abEl.textContent = "";
      abEl.classList.add("hidden");
    }

    const statPill = pane.el("worker-git-bar-stat");
    if (stat && stat.is_git && !landed) {
      const add = Number(stat.additions) || 0;
      const del = Number(stat.deletions) || 0;
      const files = Number(stat.files_changed) || 0;
      const filesSummary = files > 0
        ? tr(files === 1 ? "gitBar.filesOne" : "gitBar.filesMany", { n: files })
        : (!stat.dirty && add === 0 && del === 0 ? tr("gitBar.clean") : "");
      statPill.title = filesSummary ? `${branchTitle} (${filesSummary})` : branchTitle;
      pane.el("worker-git-bar-add").textContent = `+${add}`;
      pane.el("worker-git-bar-del").textContent = `-${del}`;
      const filesEl = pane.el("worker-git-bar-files");
      if (filesSummary) {
        filesEl.textContent = filesSummary;
        filesEl.classList.remove("hidden");
      } else {
        filesEl.classList.add("hidden");
      }
      statPill.classList.remove("hidden");
    } else {
      statPill.classList.add("hidden");
    }

    const checkBtn = pane.el("worker-git-bar-check");
    const checkStatus = review ? (action === "check" ? "running" : (review.check_status || "off")) : "off";
    const showCheck = Boolean(review && !t.worktree_cleaned && checkStatus !== "off");
    checkBtn.classList.toggle("hidden", !showCheck);
    if (showCheck) {
      checkBtn.dataset.status = checkStatus;
      checkBtn.textContent = checkLabel(checkStatus);
      if (review.check_cmd && !landed && checkStatus !== "passed") {
        checkBtn.dataset.branchAction = "check";
        const canRun = !busy && Boolean(review.can_check);
        checkBtn.disabled = !canRun;
        checkBtn.title = canRun
          ? tr("land.runCheck")
          : reviewReason(review.dirty ? "worker_dirty" : (busy ? "thread_busy" : review.blocker || "check_required"));
      } else {
        delete checkBtn.dataset.branchAction;
        checkBtn.disabled = false;
        checkBtn.title = tr("land.checkOutput");
      }
    } else {
      delete checkBtn.dataset.branchAction;
      checkBtn.disabled = false;
    }

    const statusEl = pane.el("worker-git-bar-status");
    if (landed) {
      statusEl.textContent = tr("land.landed");
      statusEl.title = review.cleanup_blocker ? reviewReason(review.cleanup_blocker) : tr("land.landed");
      statusEl.classList.remove("hidden");
    } else {
      statusEl.textContent = "";
      statusEl.classList.add("hidden");
    }

    const refreshBtn = pane.el("worker-git-bar-refresh");
    refreshBtn.disabled = busy;

    const cleanupBtn = pane.el("worker-git-bar-cleanup");
    const showCleanup = Boolean(landed && review.cleanup && !t.worktree_cleaned);
    cleanupBtn.classList.toggle("hidden", !showCleanup);
    cleanupBtn.disabled = busy;

    const showMenu = isWorktree && !landed;
    pane.el("worker-git-bar-menu-wrap").classList.toggle("hidden", !showMenu);
    pane.el("worker-git-bar-diff").classList.toggle("hidden", isWorktree || landed);
    if (showMenu) {
      const runCheckItem = pane.el("worker-git-bar-run-check");
      const hasCheckCmd = Boolean(review?.check_cmd);
      runCheckItem.classList.toggle("hidden", !hasCheckCmd);
      if (hasCheckCmd) {
        const canRun = !busy && Boolean(review.can_check);
        runCheckItem.disabled = !canRun;
        runCheckItem.title = canRun
          ? ""
          : reviewReason(review.dirty ? "worker_dirty" : (busy ? "thread_busy" : review.blocker || "check_required"));
      }
      const landItem = pane.el("worker-git-bar-land-item");
      landItem.textContent = tr(review && !review.can_ff ? "land.rebaseLand" : "gitBar.land");
    } else {
      closeWorkerGitMenu(pane);
    }
  }

  function scheduleWorkerDiffStat(threadId, { delay = 150, resetDismiss = false } = {}) {
    if (!threadId) return;
    if (resetDismiss) dismissedGitBars.delete(threadId);
    clearTimeout(workerDiffStatTimers.get(threadId));
    const run = async () => {
      workerDiffStatTimers.delete(threadId);
      const t = state.threads.find((item) => item.id === threadId);
      if (!t || t.role !== "worker" || t.worktree_cleaned || conversationPanes.worker?.activeThreadId !== threadId) return;
      const seq = (workerDiffStatSeq.get(threadId) || 0) + 1;
      workerDiffStatSeq.set(threadId, seq);
      try {
        const stat = await apiJson(`/api/threads/${threadId}/diff-stat`);
        if (workerDiffStatSeq.get(threadId) !== seq) return;
        workerDiffStats.set(threadId, stat);
        if (conversationPanes.worker?.activeThreadId === threadId) {
          renderWorkerGitBar(conversationPanes.worker);
        }
      } catch {
        // Non-blocking background refresh.
      }
    };
    if (delay <= 0) {
      void run();
    } else {
      workerDiffStatTimers.set(threadId, setTimeout(() => void run(), delay));
    }
  }

  function wireWorkerGitBar(pane) {
    const bar = pane.el("worker-git-bar");
    if (!bar) return;
    const openForWorker = (trigger) => {
      const t = getActiveThread(pane);
      if (!t) return;
      closeWorkerGitMenu(pane);
      openDiffModal({ threadId: t.id, trigger });
    };
    pane.el("worker-git-bar-branch").addEventListener("click", (e) => openForWorker(e.currentTarget));
    pane.el("worker-git-bar-stat").addEventListener("click", (e) => openForWorker(e.currentTarget));
    pane.el("worker-git-bar-diff").addEventListener("click", (e) => openForWorker(e.currentTarget));
    pane.el("worker-git-bar-check").addEventListener("click", (e) => {
      const btn = e.currentTarget;
      const t = getActiveThread(pane);
      if (!t) return;
      if (btn.dataset.branchAction === "check") {
        void activateBranchAction("check", t).catch((err) => toast(reviewReason(err.data?.code)));
      } else {
        openForWorker(btn);
      }
    });
    pane.el("worker-git-bar-refresh").addEventListener("click", () => {
      const t = getActiveThread(pane);
      if (t) void refreshWorkerGitStatus(t);
    });
    pane.el("worker-git-bar-cleanup").addEventListener("click", () => {
      const t = getActiveThread(pane);
      if (t) void activateBranchAction("cleanup", t).catch((err) => toast(reviewReason(err.data?.code)));
    });
    pane.el("btn-worker-refresh-branch")?.addEventListener("click", () => {
      const t = getActiveThread(pane);
      if (t) void refreshWorkerGitStatus(t);
    });
    pane.el("btn-worker-show-git-bar")?.addEventListener("click", () => {
      const t = getActiveThread(pane);
      if (!t) return;
      dismissedGitBars.delete(t.id);
      renderWorkerGitBar(pane);
    });

    const menuBtn = pane.el("worker-git-bar-menu-btn");
    const menu = pane.el("worker-git-bar-menu");
    menuBtn.addEventListener("click", (e) => {
      e.stopPropagation();
      const open = !pane.workerGitMenuOpen;
      if (open) {
        closeRuntimePicker(pane);
        renderComposerSlashMenu(pane, true);
      }
      pane.workerGitMenuOpen = open;
      menu.classList.toggle("hidden", !open);
      menuBtn.setAttribute("aria-expanded", String(open));
    });
    document.addEventListener("click", (event) => {
      if (pane.workerGitMenuOpen && !menu.contains(event.target) && !menuBtn.contains(event.target)) {
        closeWorkerGitMenu(pane);
      }
    });
    menu.addEventListener("click", async (event) => {
      const item = event.target.closest("[data-git-bar-action]");
      if (!item || item.disabled) return;
      const t = getActiveThread(pane);
      closeWorkerGitMenu(pane);
      if (!t) return;
      const action = item.dataset.gitBarAction;
      if (action === "diff") {
        openDiffModal({ threadId: t.id, trigger: menuBtn });
      } else if (action === "check") {
        void activateBranchAction("check", t).catch((err) => toast(reviewReason(err.data?.code)));
      } else if (action === "commit") {
        const msg = prompt(tr("changes.commitPrompt"), tr("changes.commitDefault", { title: t.title }));
        if (msg === null) return;
        try {
          const res = await apiJson(`/api/threads/${t.id}/commit`, {
            method: "POST",
            body: JSON.stringify({ commit_message: msg }),
          });
          toast(res.ok ? res.message || tr("changes.committedToast") : tr("changes.commitFailedToast", { msg: res.error }));
          scheduleWorkerDiffStat(t.id, { delay: 60, resetDismiss: true });
          void activateBranchAction("refresh", t).catch(() => {});
          if (isDiffModalOpen() && getDiffThread()?.id === t.id) void refreshDiff();
        } catch (err) {
          toast(tr("changes.commitFailedToast", { msg: reviewReason(err.data?.code) }));
        }
      } else if (action === "land") {
        const review = branchReviews.get(t.id);
        if (review && review.ready && !review.landed && !(review.check_cmd && review.check_status !== "passed")) {
          void activateBranchAction("land", t).catch((err) => toast(reviewReason(err.data?.code)));
        } else {
          openDiffModal({ threadId: t.id, trigger: menuBtn });
        }
      }
    });
    pane.el("worker-git-bar-dismiss").addEventListener("click", () => {
      const t = getActiveThread(pane);
      if (!t) return;
      const review = isBranchWorker(t) ? branchReviews.get(t.id) : null;
      dismissedGitBars.set(t.id, gitBarSignature(workerDiffStats.get(t.id), review));
      renderWorkerGitBar(pane);
    });
  }

  function composerShortcut(e, isRunning, defaultRunningMode = "queue") {
    if (e.isComposing || e.keyCode === 229 || e.shiftKey || e.altKey) return null;
    const modified = e.metaKey || e.ctrlKey;
    if (e.key === "ArrowUp" && !modified) return "recall";
    if (e.key !== "Enter") return null;
    if (!isRunning) return "auto";
    return modified ? "steer" : (defaultRunningMode === "steer" ? "steer" : "queue");
  }

  async function actOnQueue(pane, action, queueId) {
    const threadId = pane.activeThreadId;
    if (!threadId || state.busyComposers.has(threadId) || isRuntimeSaving(threadId)) return;
    const thread = getActiveThread(pane);
    if (action === "steer" && (needsUserInput(thread) || thread?.pending_request)) return;
    const item = state.queueByThread[threadId]?.find((queued) => queued.id === queueId);
    if (action !== "run-next" && !item) return;
    const path = `/api/threads/${threadId}/queue`;
    const queueAtRequest = state.queueByThread[threadId];
    const wasLocallyRunning = isThreadRunning(thread);
    const hadStreamingMsg = (state.messagesByThread[threadId] || []).some((m) => m.status === "streaming");
    const wsSeqBeforeSend = state.lastWsSeq;
    const wsEpochBeforeSend = state.lastWsEpoch;
    const wsLastMsgBeforeSend = state.wsLastMessageAt;
    setComposerBusy(threadId, true);
    const rollback = action === "edit" ? recallQueuedItem(threadId, item) : null;
    try {
      const res = action === "run-next"
        ? await apiJson(`${path}/run-next`, { method: "POST" })
        : action === "steer"
          ? await apiJson(`${path}/${queueId}/steer`, { method: "POST" })
          : await apiJson(`${path}/${queueId}`, { method: "DELETE" });
      if (action === "steer" && (res.action === "started" || res.action === "steered")) {
        let mutated = false;
        const serverUserMsg = res.user_message || res.message;
        if (serverUserMsg?.id) {
          reconcileServerMessage(threadId, serverUserMsg, { fallbackReply: item?.reply_to || null });
          mutated = true;
        } else {
          const arr = state.messagesByThread[threadId] || [];
          const alreadyPresent = Boolean(res.user_message_id && arr.some((m) => m.id === res.user_message_id));
          if (!alreadyPresent && item) {
            createOptimisticUserMessage(threadId, {
              content: item.content || "",
              attachments: item.attachments || [],
              replyTo: res.steer_item?.reply_to || item.reply_to || null,
              steerQueueId: res.steer_item?.id || queueId,
              steered: res.action === "steered",
              inFlight: false,
            });
            mutated = true;
          }
        }
        if (res.assistant_message?.id) {
          const { inserted } = reconcileServerMessage(threadId, res.assistant_message, { preserveExisting: true });
          if (inserted) mutated = true;
        }
        if (mutated && pane.activeThreadId === threadId) renderMessages(pane);
        schedulePostSendSync(threadId, {
          action: res.action,
          wasLocallyRunning,
          hadStreamingMsg,
          hasPendingRequest: Boolean(thread?.pending_request),
          wsSeqBeforeSend,
          wsEpochBeforeSend,
          wsLastMsgBeforeSend,
        });
      }
      applyQueueResponse(threadId, res.queue, queueAtRequest);
      if (res.action === "steered") toast(tr("composer.steeringToast"));
    } catch (err) {
      // A network error can hide a successful DELETE. Keep the recalled draft in that case.
      if (err.status >= 400 && err.status < 500) rollback?.();
      const missingRoute = err.status === 404 && /^(Not Found|404\b)/i.test(err.message);
      if (err.status === 404 && !missingRoute) refreshQueue(threadId);
      toast(missingRoute
        ? tr("queue.restartToast")
        : tr("queue.actionFailedToast", { msg: err.message }));
    } finally {
      setComposerBusy(threadId, false);
    }
  }

  function cancelOrDismissPendingUpload(threadId, localId) {
    const list = state.pendingUploadsByThread[threadId];
    if (!list) return;
    const idx = list.findIndex((entry) => entry.localId === localId);
    if (idx < 0) return;
    const [removed] = list.splice(idx, 1);
    removed.cancelled = true;
    try { removed.controller?.abort(); } catch {}
    if (removed.previewUrl) {
      revokeObjectUrlSafely(removed.previewUrl);
      removed.previewUrl = "";
    }
    if (!list.length) delete state.pendingUploadsByThread[threadId];
    const order = state.composerSlotOrderByThread[threadId];
    if (order) {
      const nextOrder = order.filter((slot) => !(slot.kind === "pending" && slot.localId === localId));
      if (nextOrder.length) state.composerSlotOrderByThread[threadId] = nextOrder;
      else delete state.composerSlotOrderByThread[threadId];
    }
    syncUploadsInFlightCount(threadId);
    const pane = paneForThread(threadId);
    if (pane) {
      renderPendingAttachments(pane);
      renderComposerQueue(pane);
    }
  }

  function retryPendingUpload(threadId, localId) {
    const entry = readPendingUploads(threadId).find((item) => item.localId === localId);
    if (!entry || entry.status !== "error") return;
    entry.status = "uploading";
    entry.errorMsg = "";
    entry.cancelled = false;
    entry.controller = typeof AbortController === "function" ? new AbortController() : null;
    syncUploadsInFlightCount(threadId);
    const pane = paneForThread(threadId);
    if (pane) {
      renderPendingAttachments(pane);
      renderComposerQueue(pane);
    }
    void uploadSingleChatFile(entry);
  }

  function renderPendingAttachments(pane) {
    const bar = pane?.el?.("composer-attachments");
    if (!bar) return;
    const threadId = pane.activeThreadId;
    const projectId = state.activeProjectId;
    const attachments = readDraftAttachments(threadId);
    const pending = readPendingUploads(threadId);
    const slots = reconcileComposerSlotOrder(threadId, attachments, pending);
    const attById = new Map(attachments.map((att) => [att.id, att]));
    const pendingById = new Map(pending.map((entry) => [entry.localId, entry]));
    const scrollLeft = bar.dataset?.threadId === threadId ? bar.scrollLeft : 0;
    if (bar.dataset) bar.dataset.threadId = threadId || "";
    bar.classList.toggle("hidden", !slots.length);

    const row = document.createDocumentFragment();
    for (const [index, slot] of slots.entries()) {
      if (slot.kind === "att") {
        const att = attById.get(slot.id);
        if (!att) continue;
        const chip = document.createElement("div");
        const video = isVideoAttachment(att);
        chip.className = att.is_image
          ? "att-chip att-chip-image"
          : video ? "att-chip att-chip-file att-chip-video" : "att-chip att-chip-file";
        chip.setAttribute("role", "listitem");
        if (chip.dataset) chip.dataset.attachmentId = att.id;
        const size = fmtBytes(att.size_bytes);
        chip.title = `${att.filename} (${size})`;
        const path = `/api/projects/${projectId}/uploads/${att.id}`;
        const remove = escHtml(tr("composer.removeAttachment", { name: att.filename, size }));
        const preview = att.is_image
          ? `<img class="att-chip-thumb" src="${escHtml(API(path))}" alt="" />`
          : `${video ? VIDEO_SVG : FILE_SVG}<span class="att-chip-name">${escHtml(att.filename)}</span><span class="att-chip-size">${size}</span>`;
        chip.innerHTML = `${preview}
          <button type="button" class="att-chip-rm" title="${remove}" aria-label="${remove}">${CLOSE_SVG}</button>`;
        const button = chip.querySelector("button");
        button?.addEventListener("click", async (event) => {
          if (state.busyComposers.has(threadId)) return;
          const restoreFocus = event.detail === 0 && document.activeElement === button;
          saveDraftAttachments(threadId, readDraftAttachments(threadId).filter((x) => x.id !== att.id));
          if (restoreFocus) {
            const next = bar.children[Math.min(index, bar.childElementCount - 1)]?.querySelector("button");
            (next || pane.el("btn-attach"))?.focus();
          }
          try {
            await apiJson(path, { method: "DELETE" });
          } catch (_) {}
        });
        row.appendChild(chip);
      } else {
        const entry = pendingById.get(slot.localId);
        if (!entry) continue;
        const chip = document.createElement("div");
        const isErr = entry.status === "error";
        const size = fmtBytes(entry.sizeBytes);
        const statusText = isErr ? tr("composer.uploadFailedShort") : tr("composer.uploading");
        const removeLabel = isErr
          ? tr("composer.dismissFailedUpload", { name: entry.filename })
          : tr("composer.cancelUpload", { name: entry.filename });
        const retryLabel = tr("composer.retryUpload", { name: entry.filename });
        chip.setAttribute("role", "listitem");
        if (chip.dataset) {
          chip.dataset.uploadLocalId = entry.localId;
          chip.dataset.uploadStatus = entry.status;
        }
        chip.title = isErr
          ? `${entry.filename} (${size}) · ${entry.errorMsg || statusText}`
          : `${entry.filename} (${size}) · ${statusText}`;
        if (entry.isImage) {
          chip.className = `att-chip att-chip-image ${isErr ? "is-upload-error" : "is-uploading"}`;
          const thumbHtml = entry.previewUrl
            ? `<img class="att-chip-thumb" src="${escHtml(entry.previewUrl)}" alt="${escHtml(entry.filename)}" />`
            : "";
          const overlayHtml = isErr
            ? `<span class="att-chip-upload-overlay">
                <button type="button" class="att-chip-retry" title="${escHtml(retryLabel)}" aria-label="${escHtml(retryLabel)}">${REOPEN_SVG}</button>
              </span>`
            : `<span class="att-chip-upload-overlay" aria-hidden="true">
                <span class="att-chip-image-spinner"><span class="att-upload-spinner"></span></span>
                <span class="att-chip-upload-badge">${escHtml(statusText)}</span>
              </span>`;
          chip.innerHTML = `${thumbHtml}${overlayHtml}
            <button type="button" class="att-chip-rm" title="${escHtml(removeLabel)}" aria-label="${escHtml(removeLabel)}">${CLOSE_SVG}</button>`;
        } else {
          chip.className = `${entry.isVideo ? "att-chip att-chip-file att-chip-video" : "att-chip att-chip-file"} ${isErr ? "is-upload-error" : "is-uploading"}`;
          chip.innerHTML = `${entry.isVideo ? VIDEO_SVG : FILE_SVG}
            <span class="att-chip-meta">
              <span class="att-chip-name">${escHtml(entry.filename)}</span>
              <span class="att-chip-status${isErr ? " is-error" : ""}">
                ${isErr ? "" : `<span class="att-upload-spinner att-upload-spinner-xs" aria-hidden="true"></span>`}
                <span>${escHtml(statusText)}</span>
                ${entry.sizeBytes > 0 ? `<span class="att-chip-size">· ${escHtml(size)}</span>` : ""}
              </span>
            </span>
            ${isErr ? `<button type="button" class="att-chip-retry" title="${escHtml(retryLabel)}" aria-label="${escHtml(retryLabel)}">${REOPEN_SVG}</button>` : ""}
            <button type="button" class="att-chip-rm" title="${escHtml(removeLabel)}" aria-label="${escHtml(removeLabel)}">${CLOSE_SVG}</button>`;
        }
        const retryBtn = chip.querySelector(".att-chip-retry");
        retryBtn?.addEventListener("click", () => {
          retryPendingUpload(threadId, entry.localId);
        });
        const rmBtn = chip.querySelector(".att-chip-rm");
        rmBtn?.addEventListener("click", (event) => {
          const restoreFocus = event.detail === 0 && document.activeElement === rmBtn;
          cancelOrDismissPendingUpload(threadId, entry.localId);
          if (restoreFocus) {
            const next = bar.children[Math.min(index, bar.childElementCount - 1)]?.querySelector("button");
            (next || pane.el("btn-attach"))?.focus();
          }
        });
        row.appendChild(chip);
      }
    }
    bar.replaceChildren(row);
    bar.scrollLeft = scrollLeft;
    syncComposerSendReady(pane);
    const input = pane.el?.("composer-input");
    if (input && isPaneVisible(pane)) updateComposerInputOverflow(input);
  }

  async function uploadSingleChatFile(entry) {
    if (!entry || entry.cancelled) return;
    const { projectId, threadId, localId } = entry;
    try {
      const res = await fetch(API(`/api/projects/${projectId}/uploads`), {
        method: "POST",
        headers: {
          "Content-Type": entry.mimeType,
          "X-Filename": encodeURIComponent(entry.filename),
          "X-Thread-Id": threadId,
        },
        body: entry.file,
        signal: entry.controller?.signal,
      });
      if (!res.ok) throw new Error(await extractHttpErrorMessage(res));
      const data = await res.json();
      if (entry.cancelled) {
        if (data?.attachment?.id) {
          void apiJson(`/api/projects/${projectId}/uploads/${data.attachment.id}`, { method: "DELETE" }).catch(() => {});
        }
        return;
      }
      if (!data?.attachment) throw new Error("Invalid upload response");

      const pendingList = state.pendingUploadsByThread[threadId] || [];
      const pendingIdx = pendingList.findIndex((item) => item.localId === localId);
      if (pendingIdx >= 0) pendingList.splice(pendingIdx, 1);
      if (!pendingList.length) delete state.pendingUploadsByThread[threadId];

      const order = state.composerSlotOrderByThread[threadId];
      if (order) {
        const slotIdx = order.findIndex((slot) => slot.kind === "pending" && slot.localId === localId);
        if (slotIdx >= 0) order[slotIdx] = { kind: "att", id: data.attachment.id };
        else order.push({ kind: "att", id: data.attachment.id });
      }
      const existingById = new Map(readDraftAttachments(threadId).map((att) => [att.id, att]));
      existingById.set(data.attachment.id, data.attachment);
      const nextAttachments = [];
      const seen = new Set();
      for (const slot of state.composerSlotOrderByThread[threadId] || []) {
        if (slot.kind === "att" && existingById.has(slot.id) && !seen.has(slot.id)) {
          seen.add(slot.id);
          nextAttachments.push(existingById.get(slot.id));
        }
      }
      for (const att of existingById.values()) {
        if (!seen.has(att.id)) {
          seen.add(att.id);
          nextAttachments.push(att);
        }
      }
      syncUploadsInFlightCount(threadId);
      saveDraftAttachments(threadId, nextAttachments);
      if (entry.previewUrl) {
        revokeObjectUrlSafely(entry.previewUrl);
        entry.previewUrl = "";
      }
      const targetPane = paneForThread(threadId);
      if (targetPane) renderComposerQueue(targetPane);
    } catch (err) {
      if (entry.cancelled || err?.name === "AbortError") {
        cancelOrDismissPendingUpload(threadId, localId);
        return;
      }
      entry.status = "error";
      entry.errorMsg = err?.message || "Upload failed";
      entry.controller = null;
      syncUploadsInFlightCount(threadId);
      const targetPane = paneForThread(threadId);
      if (targetPane) {
        renderPendingAttachments(targetPane);
        renderComposerQueue(targetPane);
      }
      toast(tr("composer.attachFailedToast", { name: entry.filename || "file", msg: entry.errorMsg }));
    }
  }

  async function stageChatFiles(pane, files) {
    const projectId = state.activeProjectId;
    const threadId = pane?.activeThreadId;
    const fileList = Array.from(files || []).filter(Boolean);
    if (!projectId || !threadId || !fileList.length) return;
    releaseStoredDraft(threadId);
    const pendingList = (state.pendingUploadsByThread[threadId] ||= []);
    const order = reconcileComposerSlotOrder(threadId);
    const batch = [];
    for (const file of fileList) {
      const fname = file.name || `pasted-${Date.now()}.png`;
      const isImg = isPreviewableImageFile(file, fname);
      const entry = {
        localId: `upload_${++pendingUploadSeq}`,
        projectId,
        threadId,
        file,
        filename: fname,
        mimeType: file.type || "application/octet-stream",
        sizeBytes: Number(file.size) || 0,
        isImage: isImg,
        isVideo: !isImg && isVideoAttachment({ filename: fname, mime_type: file.type, is_image: false }),
        previewUrl: isImg ? createPreviewObjectUrl(file) : "",
        status: "uploading",
        errorMsg: "",
        controller: typeof AbortController === "function" ? new AbortController() : null,
        cancelled: false,
      };
      pendingList.push(entry);
      order.push({ kind: "pending", localId: entry.localId });
      batch.push(entry);
    }
    state.composerSlotOrderByThread[threadId] = order;
    syncUploadsInFlightCount(threadId);
    const targetPane = paneForThread(threadId) || pane;
    if (targetPane?.activeThreadId === threadId) {
      renderPendingAttachments(targetPane);
      renderComposerQueue(targetPane);
    }
    await Promise.all(batch.map((entry) => uploadSingleChatFile(entry)));
  }

  function composerMessageContent(draft) {
    const lines = draft.replace(/^(?:[ \t]*\n)*/, "").split("\n");
    const indent = parseMarkdownListLine(lines[0])?.indent;
    if (!indent) return draft.trim();
    // The API trims leading whitespace. Shift the opening list together so
    // its first item and its siblings still have the same indentation.
    for (let index = 0; index < lines.length; index++) {
      if (!lines[index].trim()) continue;
      if (!parseMarkdownListLine(lines[index])?.indent.startsWith(indent)) break;
      lines[index] = lines[index].slice(indent.length);
    }
    return lines.join("\n").trim();
  }

  function resumeConfirmedMessageSend(pane) {
    const pending = pane.pendingMessageSend;
    if (!pending?.confirmed || !isPaneVisible(pane) || document.hidden) return;
    const box = pane.el("messages-container");
    handleMessageScroll(pane, box);
    if (pane.pendingMessageSend !== pending) return;
    pane.pendingMessageSend = null;
    if (pending.provisionalDivider &&
        state.readDividerByThread[pane.activeThreadId] === pending.provisionalDivider) {
      delete state.readDividerByThread[pane.activeThreadId];
      renderMessages(pane);
    }
    jumpToMessageBottom(pane, box);
    markVisibleThreadRead(pane);
  }

  function restoreDeferredUnread(pane, pending) {
    if (pane.pendingMessageSend !== pending) return;
    pane.pendingMessageSend = null;
    if (pending.historyBeforeSend) {
      if (isPaneVisible(pane)) restorePaneScroll(pane, pending.historyBeforeSend);
      else pane.hiddenScroll = pending.historyBeforeSend;
    }
    const threadId = pane.activeThreadId;
    const message = state.messagesByThread[threadId]?.find((row) => row.id === pending.deferredUnreadId);
    if (message && pinUnreadArrival(threadId, message)) renderMessages(pane);
  }

  function confirmComposerEcho(threadId, messages, queue, fromSnapshot = false) {
    const sent = state.submittedDrafts.get(threadId);
    if (!sent || sent.echo) return;
    const matches = row => row.content === sent.content &&
      row.reply_to?.message_id === sent.replyTo?.message_id &&
      row.reply_to?.block_index === sent.replyTo?.block_index &&
      optimisticAttachmentKey(row.attachments) === optimisticAttachmentKey(sent.attachments);
    const recent = row => !row.created_at || Date.parse(row.created_at) >= sent.startedAt;
    const message = messages.find(row => row?.id && !row._optimistic && !row.channel_origin && row.role === "user" &&
      (!fromSnapshot || recent(row)) && !sent.knownMessageIds.has(row.id) && (matches(row) ||
        (sent.optimistic?._steered && optimisticMatchesServerMessage(sent.optimistic, row))));
    if (message) {
      sent.echo = { action: sent.optimistic?._steered ? "steered" : "started", user_message: message };
    } else if (queue.some(row => row?.id && !row.channel_origin && (!row.sender_role || row.sender_role === "user") &&
        !sent.queueIds.has(row.id) &&
        (sent.queueKnown || recent(row)) && matches(row))) {
      sent.echo = { action: "queued" };
    }
    if (sent.echo) clearSubmittedDraftStorage(threadId, sent);
  }

  async function sendCurrentMessage(pane, mode, reviewContent) {
    const thread = getActiveThread(pane);
    if (!thread) return false;
    const threadId = thread.id;
    const isReview = reviewContent !== undefined;
    if (state.busyComposers.has(threadId) || isRuntimeSaving(threadId) ||
        (!isReview && state.uploadsInFlight[threadId])) return false;
    const input = pane.el("composer-input");
    const draft = input.value;
    const content = isReview ? reviewContent : composerMessageContent(draft);
    const draftAttachments = isReview ? [] : readDraftAttachments(threadId);
    const attachmentIds = new Set(draftAttachments.map((a) => a.id));
    if (!content && !attachmentIds.size) return;
    if (mode === "steer" && !state.queueByThread[threadId] && !isCoordinatorSteerDefault(thread)) return;

    const { driver, model, effort, effortSet } = composerRuntime(thread);
    const runtime = state.composerOptionsByThread[threadId];
    const sentReplyTarget = isReview ? null : (state.replyTargets[threadId] || null);
    const replyPayload = buildReplyToPayload(sentReplyTarget);
    const queueAtRequest = state.queueByThread[threadId];
    const box = pane.el("messages-container");
    const visit = pane.readVisit;
    const request = pendingUserRequest(thread);
    const requestId = request?.approval ? "" : request?.id;
    const divider = state.readDividerByThread[threadId];
    if (divider) {
      delete state.readDividerByThread[threadId];
      renderMessages(pane);
    }
    handleMessageScroll(pane, box);
    pane.messageScrollInputUntil = 0;
    const wasLocallyRunning = isThreadRunning(thread);
    const hadStreamingMsg = (state.messagesByThread[threadId] || []).some((m) => m.status === "streaming");
    const wsSeqBeforeSend = state.lastWsSeq;
    const wsEpochBeforeSend = state.lastWsEpoch;
    const wsLastMsgBeforeSend = state.wsLastMessageAt;
    const hasPendingApproval = Boolean(request?.approval);
    const expectsImmediateDelivery = !hasPendingApproval && (
      mode === "steer" ||
      (mode !== "queue" && (!wasLocallyRunning || isCoordinatorSteerDefault(thread)))
    );
    const pending = {
      suppressUnread: expectsImmediateDelivery,
    };
    pane.pendingMessageSend = pending;
    if (pending.suppressUnread && isPaneVisible(pane) && !document.hidden && !pane.stickToBottom) {
      pending.historyBeforeSend = capturePaneScroll(pane);
      // Follow the local Send or Steer while the server confirms immediate delivery.
      jumpToMessageBottom(pane, box);
    }
    const sent = isReview ? null : {
      draft, content, attachments: draftAttachments, replyTo: sentReplyTarget,
      storedFiles: draftAttachments.length ? JSON.stringify(draftAttachments) : null,
      queueIds: new Set((queueAtRequest || []).map(item => item.id)),
      queueKnown: Array.isArray(queueAtRequest), startedAt: Date.now(), restorable: true,
    };
    if (sent) {
      state.submittedDrafts.set(threadId, sent);
      // Keep the reload copy until delivery is confirmed or a new draft takes its place.
      setComposerPreview(pane, false);
      setComposerDraft(threadId, "", false);
      if (draftAttachments.length) saveDraftAttachments(threadId, [], false);
      clearReplyTarget(threadId);
    }
    let optimisticId = null;
    if (expectsImmediateDelivery) {
      const optMsg = createOptimisticUserMessage(threadId, {
        content,
        attachments: draftAttachments,
        replyTo: sentReplyTarget,
        steered: mode === "steer" || (wasLocallyRunning && isCoordinatorSteerDefault(thread)),
        inFlight: true,
      });
      optimisticId = optMsg.id;
      if (sent) sent.optimistic = optMsg;
      if (pane.activeThreadId === threadId) renderMessages(pane);
    }
    if (sent) sent.knownMessageIds = sent.optimistic?._knownIds || new Set((state.messagesByThread[threadId] || []).map(m => m.id));
    setComposerBusy(threadId, true);
    try {
      const requestBody = {
        content,
        driver,
        model,
        attachment_ids: Array.from(attachmentIds),
        request_id: requestId || "",
        mode,
      };
      if (effortSet) requestBody.effort = effort;
      if (replyPayload) requestBody.reply_to = replyPayload;
      const res = await apiJson(`/api/threads/${threadId}/messages`, {
        method: "POST",
        body: JSON.stringify(requestBody),
      }).catch(err => {
        if (sent && (!err.status || err.status >= 500)) {
          confirmComposerEcho(threadId, state.messagesByThread[threadId] || [], state.queueByThread[threadId] || [], true);
          if (sent.echo) return sent.echo;
        }
        throw err;
      });
      if (sent) releaseStoredDraft(threadId);
      const arr = (state.messagesByThread[threadId] ||= []);
      const optIdx = optimisticId ? arr.findIndex((m) => m.id === optimisticId) : -1;
      if (optIdx >= 0) arr[optIdx]._inFlight = false;
      let transcriptMutated = false;
      if (res.action === "queued") {
        if (optIdx >= 0) {
          arr.splice(optIdx, 1);
          transcriptMutated = true;
        }
      } else {
        const serverMsg = res.user_message || res.message;
        if (serverMsg?.id) {
          reconcileServerMessage(threadId, serverMsg, {
            optimisticId,
            fallbackReply: sentReplyTarget,
          });
          transcriptMutated = true;
        } else if (res.action === "started" || res.action === "steered") {
          const steerQueueId = res.steer_item?.id || "";
          const steerReply = res.steer_item?.reply_to || sentReplyTarget;
          if (optIdx >= 0) {
            arr[optIdx]._steered = res.action === "steered";
            arr[optIdx]._sentAtMs = Date.now();
            if (steerQueueId) arr[optIdx]._steerQueueId = steerQueueId;
            if (steerReply && !arr[optIdx].reply_to) arr[optIdx].reply_to = steerReply;
            transcriptMutated = true;
          } else if (!optimisticId && !(res.user_message_id && arr.some((m) => m.id === res.user_message_id))) {
            createOptimisticUserMessage(threadId, {
              content,
              attachments: draftAttachments,
              replyTo: steerReply,
              steerQueueId,
              steered: res.action === "steered",
              inFlight: false,
            });
            transcriptMutated = true;
          }
        }
        if (res.assistant_message?.id) {
          const { inserted } = reconcileServerMessage(threadId, res.assistant_message, {
            preserveExisting: true,
          });
          if (inserted) transcriptMutated = true;
        }
      }
      if (transcriptMutated && pane.activeThreadId === threadId) renderMessages(pane);
      if (res.action === "queued" && sentReplyTarget && Array.isArray(res.queue)) {
        const queuedMatch = [...res.queue].reverse().find(
          (item) => !item.reply_to && String(item.content || "").trim() === content
        );
        if (queuedMatch?.id) localReplyToByQueueId.set(queuedMatch.id, sentReplyTarget);
      }
      applyQueueResponse(threadId, res.queue, queueAtRequest);
      if (res.action === "queued" || (!isPaneVisible(pane) || document.hidden) && pending.deferredUnreadId) {
        restoreDeferredUnread(pane, pending);
      } else if (pane.pendingMessageSend === pending) {
        pending.confirmed = true;
        resumeConfirmedMessageSend(pane);
      }
      if (res.action === "steered") toast(tr("composer.steeringToast"));
      schedulePostSendSync(threadId, {
        action: res.action,
        wasLocallyRunning,
        hadStreamingMsg,
        hasPendingRequest: Boolean(request),
        wsSeqBeforeSend,
        wsEpochBeforeSend,
        wsLastMsgBeforeSend,
      });
      if (isReview) return true;
      if (runtime && runtime === state.composerOptionsByThread[threadId]) {
        delete state.composerOptionsByThread[threadId];
        if (threadId === pane.activeThreadId) renderChatHeader(pane);
      }
      return true;
    } catch (err) {
      const arr = state.messagesByThread[threadId] || [];
      const optIdx = optimisticId ? arr.findIndex((m) => m.id === optimisticId) : -1;
      if (sent?.restorable && state.submittedDrafts.get(threadId) === sent && !currentDraft(threadId)) {
        if (sentReplyTarget) {
          state.replyTargets[threadId] = sentReplyTarget;
          renderComposerReplyBar(paneForThread(threadId));
        }
        // A definitive HTTP rejection can disprove an earlier payload-based echo match.
        const restoreStorage = sent.storageCleared && !readLocal(`terrace_draft_${threadId}`) &&
          !readLocal(`terrace_draft_attachments_${threadId}`);
        setComposerDraft(threadId, draft, Boolean(restoreStorage));
        if (draftAttachments.length) saveDraftAttachments(threadId, draftAttachments, Boolean(restoreStorage));
      }
      if (optIdx >= 0) {
        arr.splice(optIdx, 1);
        if (pane.activeThreadId === threadId) renderMessages(pane);
      }
      restoreDeferredUnread(pane, pending);
      if (divider && pane.readVisit === visit && !state.readDividerByThread[threadId]) {
        state.readDividerByThread[threadId] = divider;
        renderMessages(pane);
      }
      toast(tr("composer.sendFailedToast", { msg: err.message }));
      return false;
    } finally {
      if (sent) state.submittedDrafts.delete(threadId);
      setComposerBusy(threadId, false);
    }
  }

  async function uploadSingleLibraryFile(entry) {
    if (!entry || entry.cancelled) return;
    const { projectId, localId } = entry;
    try {
      const res = await fetch(API(`/api/projects/${projectId}/library/upload`), {
        method: "POST",
        headers: {
          "Content-Type": entry.mimeType,
          "X-Filename": encodeURIComponent(entry.filename),
          "X-Title": encodeURIComponent(entry.filename),
        },
        body: entry.file,
        signal: entry.controller?.signal,
      });
      if (!res.ok) throw new Error(await extractHttpErrorMessage(res));
      const data = await res.json().catch(() => null);
      if (entry.cancelled) {
        if (data?.item?.id) {
          void apiJson(`/api/projects/${projectId}/library/${data.item.id}`, { method: "DELETE" }).catch(() => {});
        }
        return;
      }
      removePendingLibraryUpload(projectId, localId);
      toast(tr("library.uploadedToast", { name: entry.filename }));
      if (state.activeProjectId === projectId) await refreshLibrary();
    } catch (err) {
      if (entry.cancelled || err?.name === "AbortError") {
        removePendingLibraryUpload(projectId, localId);
        if (state.activeProjectId === projectId) renderLibrary();
        return;
      }
      entry.status = "error";
      entry.errorMsg = err?.message || "Upload failed";
      entry.controller = null;
      if (state.activeProjectId === projectId) renderLibrary();
      toast(tr("library.uploadFailedToast", { name: entry.filename, msg: entry.errorMsg }));
    }
  }

  async function uploadFiles(files) {
    const projectId = state.activeProjectId;
    const fileList = Array.from(files || []).filter(Boolean);
    if (!projectId || !fileList.length) return;
    const pendingList = (state.pendingLibraryUploadsByProject[projectId] ||= []);
    const batch = [];
    for (const file of fileList) {
      const fname = file.name || `upload-${Date.now()}.bin`;
      const isImg = isPreviewableImageFile(file, fname);
      const entry = {
        localId: `lib_upload_${++pendingUploadSeq}`,
        projectId,
        file,
        filename: fname,
        mimeType: file.type || "application/octet-stream",
        sizeBytes: Number(file.size) || 0,
        isImage: isImg,
        previewUrl: isImg ? createPreviewObjectUrl(file) : "",
        status: "uploading",
        errorMsg: "",
        controller: typeof AbortController === "function" ? new AbortController() : null,
        cancelled: false,
      };
      pendingList.unshift(entry);
      batch.push(entry);
    }
    renderLibrary();
    await Promise.all(batch.map((entry) => uploadSingleLibraryFile(entry)));
  }

  function applyLanguage(lang) {
    if (i18n) i18n.setLang(lang);
    $("user-label").textContent = state.user || (state.wsEverOpened ? tr("conn.connected") : tr("conn.connecting"));
    renderThemePicker();
    renderProjectPicker();
    renderSidebarThreads();
    syncWorkerMaximizeButton();
    if (!$("modal-quickjump").classList.contains("hidden")) {
      renderQuickJumpList($("quickjump-input").value);
      renderQuickJumpSearch();
    }
    for (const pane of Object.values(conversationPanes)) {
      renderChatHeader(pane);
      if (pane.activeThreadId) renderMessages(pane);
      renderPendingAttachments(pane);
      renderComposerReplyBar(pane);
      renderComposerPreview(pane);
    }
    if (state.projectPageOpen) {
      renderProjectPageHeader();
      if (state.projectPageTab === "memory") renderMemory();
      else if (state.projectPageTab === "library") renderLibrary();
      else if (state.projectPageTab === "channels") void refreshProjectChannels();
      else if (state.projectPageTab === "settings") {
        renderApprovalModeHelp("pp-approval-mode", "pp-approval-mode-help");
        renderCoordRunningModeHelp();
        if (state.activeProject) renderProjectColorPicker("pp", state.projects.find((item) => item.id === state.activeProjectId) || state.activeProject);
        for (const role of ["coord", "worker"]) {
          const eff = $(`pp-${role}-effort`);
          populateEffortSelect(eff, $(`pp-${role}-driver`).value, eff.disabled ? "" : eff.value, $(`pp-${role}-model`).value, { disableWhenEmpty: true });
        }
        if (ppApprovalRuleSettingsOpen()) void refreshProjectPageApprovalRules();
      }
    }
    if (!$("modal-project").classList.contains("hidden")) {
      renderProjectColorPicker("pf", null);
      for (const role of ["coord", "worker"]) {
        const eff = $(`pf-${role}-effort`);
        populateEffortSelect(eff, $(`pf-${role}-driver`).value, eff.disabled ? "" : eff.value, $(`pf-${role}-model`).value, { disableWhenEmpty: true });
      }
    }
    if (!$("modal-thread").classList.contains("hidden")) {
      populateEffortSelect($("tf-effort"), $("tf-driver").value, $("tf-effort").value, $("tf-model").value);
    }
    usage.refreshLanguage();
    if (!$("modal-reset-session").classList.contains("hidden")) renderResetSessionModal();
    preview.syncImages();
    syncThreadRefLinks();
    if (isDiffModalOpen() && getDiffThread()) {
      syncDiffScopeUI();
      renderChangesBranchReview();
      void refreshDiff();
    }
  }

  // Match the slide-over breakpoint in styles.css.
  const sidebarOverlayMq = window.matchMedia?.("(max-width: 760px)");

  function setHeaderMenuOpen(pane, open) {
    if (open) {
      for (const other of Object.values(conversationPanes)) {
        if (other !== pane) setHeaderMenuOpen(other, false);
      }
    }
    pane.el("header-actions-menu").classList.toggle("open", open);
    pane.el("btn-header-more").setAttribute("aria-expanded", open ? "true" : "false");
  }

  function closeAllHeaderMenus() {
    for (const pane of Object.values(conversationPanes)) setHeaderMenuOpen(pane, false);
  }

  function setSidebarOpen(open) {
    if (!open) {
      setProjectSwitcherOpen(false);
      closeThemePicker(false);
    }
    $("sidebar").classList.toggle("open", open);
    $("sidebar-backdrop").classList.toggle("open", open);
    if (open) {
      closeAllHeaderMenus();
      closeBlockMoreMenu();
      clearActiveBlocks();
    }
  }

  function coordinatorThread() {
    return ownerCoordinator(getActiveThread(), state.threads);
  }

  function returnToCoordinator() {
    const coordinator = coordinatorThread();
    if (coordinator) jumpToThread(coordinator.id, { pushHistory: true });
  }

  const BLOCK_SWIPE_LOCK_DISTANCE = 10;
  const BLOCK_SWIPE_THRESHOLD = 48;
  const BLOCK_SWIPE_FLICK_MIN = 36;
  const BLOCK_SWIPE_FLICK_VELOCITY = 0.45;
  const BLOCK_SWIPE_RESISTANCE = 0.55;
  const BLOCK_SWIPE_MAX_OFFSET = 56;

  function swipeCanCommit(distance, elapsed, threshold) {
    return distance >= threshold || (distance >= 44 && elapsed > 0 && distance / elapsed >= 0.45);
  }

  function blockSwipeCanCommit(distance, elapsed, threshold = BLOCK_SWIPE_THRESHOLD) {
    return distance >= threshold ||
      (distance >= BLOCK_SWIPE_FLICK_MIN && elapsed > 0 && distance / elapsed >= BLOCK_SWIPE_FLICK_VELOCITY);
  }

  function blockSwipeOffset(absDx) {
    const clamped = Math.min(Math.max(0, absDx) * BLOCK_SWIPE_RESISTANCE, BLOCK_SWIPE_MAX_OFFSET);
    return clamped > 0 ? -clamped : 0;
  }

  function wireSwipeNavigation() {
    const app = $("app");
    const hint = $("swipe-hint");
    const label = $("swipe-hint-label");
    let blockIndicator = null;
    let gesture = null;
    let suppressBlockSwipeClick = null;

    function ensureBlockSwipeIndicator() {
      if (blockIndicator?.isConnected) return blockIndicator;
      const el = document.createElement("div");
      el.id = "block-swipe-indicator";
      el.className = "block-swipe-indicator hidden";
      el.setAttribute("aria-hidden", "true");
      el.innerHTML = REPLY_SVG;
      document.body.appendChild(el);
      blockIndicator = el;
      return el;
    }

    function hideBlockSwipeIndicator() {
      if (!blockIndicator) return;
      blockIndicator.classList.add("hidden");
      delete blockIndicator.dataset.ready;
      blockIndicator.style.removeProperty("--swipe-progress");
    }

    function clearBlockSwipeVisual(visualEl) {
      if (!visualEl) return;
      if (visualEl._swipeReturnCleanup) {
        const cleanup = visualEl._swipeReturnCleanup;
        visualEl._swipeReturnCleanup = null;
        cleanup();
        return;
      }
      visualEl.classList.remove("is-swipe-dragging", "is-swipe-returning");
      visualEl.style.removeProperty("transform");
    }

    function springBackBlockSwipeVisual(visualEl) {
      if (!visualEl) return;
      if (visualEl._swipeReturnCleanup) {
        const cleanup = visualEl._swipeReturnCleanup;
        visualEl._swipeReturnCleanup = null;
        cleanup();
      }
      const reduced = window.matchMedia?.("(prefers-reduced-motion: reduce)")?.matches;
      if (reduced || !visualEl.style.transform) {
        visualEl.classList.remove("is-swipe-dragging", "is-swipe-returning");
        visualEl.style.removeProperty("transform");
        return;
      }
      visualEl.classList.remove("is-swipe-dragging");
      visualEl.classList.add("is-swipe-returning");
      void visualEl.offsetWidth;
      visualEl.style.transform = "translateX(0px)";
      let done = false;
      const finish = () => {
        if (done) return;
        done = true;
        clearTimeout(timer);
        visualEl.removeEventListener("transitionend", onEnd);
        if (visualEl._swipeReturnCleanup === finish) visualEl._swipeReturnCleanup = null;
        visualEl.classList.remove("is-swipe-dragging", "is-swipe-returning");
        visualEl.style.removeProperty("transform");
      };
      const onEnd = (e) => {
        if (e.target === visualEl && e.propertyName === "transform") finish();
      };
      const timer = setTimeout(finish, 280);
      visualEl.addEventListener("transitionend", onEnd);
      visualEl._swipeReturnCleanup = finish;
    }

    function surface() {
      if (sidebarOverlayMq?.matches && $("sidebar").classList.contains("open")) return "sidebar";
      return "main";
    }

    function action(area, dx) {
      if (!dx) return;
      if (area === "sidebar") {
        if (dx < 0) return { edge: "left", label: tr("swipe.close"), run: () => setSidebarOpen(false) };
        return;
      }
      const thread = getActiveThread();
      if (dx > 0 && !state.projectPageOpen && thread?.role === "worker") {
        const owner = ownerCoordinator(thread, state.threads);
        if (owner) return { edge: "left", label: displayThreadTitle(owner), run: returnToCoordinator };
      }
      if (dx > 0 && sidebarOverlayMq?.matches) {
        return { edge: "left", label: tr("swipe.menu"), run: () => setSidebarOpen(true) };
      }
    }

    function blocked() {
      return Boolean(window.getSelection()?.toString() || document.querySelector(
        ".modal-backdrop:not(.hidden), #project-switcher-popover:not(.hidden), #theme-picker-menu:not(.hidden), #worker-threads-popover:not(.hidden), " +
        "#composer-slash-menu:not(.hidden), .runtime-picker-menu:not(.hidden), " +
        "#worker-git-bar-menu:not(.hidden), .block-more-menu:not(.hidden), " +
        ".header-actions-menu.open"
      ));
    }

    function scrollsHorizontally(target) {
      for (let el = target; el; el = el.parentElement) {
        if (el.scrollWidth > el.clientWidth + 2 && ["auto", "scroll"].includes(getComputedStyle(el).overflowX)) {
          return true;
        }
      }
      return false;
    }

    function findBlockSwipeTarget(target) {
      if (!target || state.projectPageOpen) return null;
      if (target.closest(".block-hover-bar, textarea, input, select, [contenteditable]")) return null;
      const block = target.closest(".msg-wrap.role-assistant .md-block");
      if (block) {
        const bar = block.querySelector(":scope > .block-hover-bar");
        if (bar?._triggerReply) {
          return { hostEl: block, visualEl: block, triggerReply: bar._triggerReply };
        }
        return null;
      }
      const userTarget = target.closest(".msg-wrap.role-user > .msg-bubble, .msg-wrap.role-user > .msg-attachments");
      if (userTarget) {
        const userWrap = userTarget.closest(".msg-wrap.role-user");
        const bar = userWrap?.querySelector(":scope > .msg-user-hover-bar");
        if (bar?._triggerReply) {
          return { hostEl: userWrap, visualEl: userTarget, triggerReply: bar._triggerReply };
        }
      }
      return null;
    }

    function reset({ animateBlock = false } = {}) {
      if (!gesture) return;
      const prev = gesture;
      gesture = null;
      hint.classList.add("hidden");
      delete hint.dataset.ready;
      hint.style.removeProperty("--swipe-progress");
      hideBlockSwipeIndicator();
      if (prev.mode === "block" && prev.blockTarget?.visualEl) {
        if (animateBlock) springBackBlockSwipeVisual(prev.blockTarget.visualEl);
        else clearBlockSwipeVisual(prev.blockTarget.visualEl);
      }
    }

    function stillEligible() {
      return !desktopConversations?.matches && gesture.area === surface() &&
        gesture.thread === state.activeThreadId && gesture.project === state.activeProjectId && !blocked() &&
        (!gesture.blockTarget || gesture.blockTarget.visualEl.isConnected);
    }

    // Suppress any synthetic trailing click generated after a horizontal block-swipe drag.
    document.addEventListener("click", (event) => {
      if (!suppressBlockSwipeClick) return;
      const pending = suppressBlockSwipeClick;
      if (Date.now() > pending.until) {
        suppressBlockSwipeClick = null;
        return;
      }
      const clickEl = event.target instanceof Element ? event.target : event.target?.parentElement;
      if (event.isTrusted && clickEl && pending.container?.contains(clickEl)) {
        suppressBlockSwipeClick = null;
        event.preventDefault();
        event.stopPropagation();
        event.stopImmediatePropagation();
      }
    }, { capture: true });

    // Capture a second finger even if it lands outside the app or on an overlay.
    document.addEventListener("touchstart", (event) => {
      suppressBlockSwipeClick = null;
      reset();
      if (event.touches.length !== 1 || desktopConversations?.matches || blocked()) return;
      const target = event.target instanceof Element ? event.target : event.target?.parentElement;
      if (!target) return;
      const area = surface();
      const selector = {
        sidebar: "#sidebar, #sidebar-backdrop",
        main: ".main-pane",
      }[area];
      if (!target.closest(selector) || target.closest("textarea, input, select, [contenteditable]") ||
          scrollsHorizontally(target)) return;
      const touch = event.touches[0];
      const blockTarget = area === "main" ? findBlockSwipeTarget(target) : null;
      gesture = {
        area, thread: state.activeThreadId, project: state.activeProjectId,
        id: touch.identifier, x: touch.clientX, y: touch.clientY, time: event.timeStamp,
        horizontal: false, mode: null, direction: 0, threshold: Math.min(84, window.innerWidth * 0.22),
        blockTarget, blockRect: null, containerRect: null,
      };
    }, { capture: true, passive: true });

    app.addEventListener("touchmove", (event) => {
      if (!gesture) return;
      const touch = event.touches[0];
      if (!event.cancelable || event.touches.length !== 1 || touch.identifier !== gesture.id || !stillEligible()) {
        reset();
        return;
      }
      const dx = touch.clientX - gesture.x;
      const x = Math.abs(dx);
      const y = Math.abs(touch.clientY - gesture.y);
      if (!gesture.horizontal) {
        if (dx < 0 && gesture.blockTarget) {
          if (Math.max(x, y) <= BLOCK_SWIPE_LOCK_DISTANCE) return;
          if (y >= x) {
            reset();
            return;
          }
          if (x <= y * 1.4) return;
          gesture.mode = "block";
        } else {
          if (Math.max(x, y) < 14) return;
          if (y >= x) {
            reset();
            return;
          }
          if (x <= y * 1.4) return;
          gesture.mode = "nav";
        }
      }

      if (gesture.mode === "block") {
        event.preventDefault();
        const { visualEl } = gesture.blockTarget;
        if (!gesture.horizontal) {
          gesture.horizontal = true;
          gesture.direction = -1;
          clearActiveBlocks();
          closeBlockMoreMenu();
          clearBlockSwipeVisual(visualEl);
          gesture.blockRect = visualEl.getBoundingClientRect();
          gesture.containerRect = visualEl.closest(".messages-container")?.getBoundingClientRect() || null;
          visualEl.classList.add("is-swipe-dragging");
          hint.classList.add("hidden");
        }
        const absDx = dx < 0 ? x : 0;
        const offset = blockSwipeOffset(absDx);
        const progress = Math.min(1, absDx / BLOCK_SWIPE_THRESHOLD);
        const ready = absDx > 0 && blockSwipeCanCommit(absDx, event.timeStamp - gesture.time, BLOCK_SWIPE_THRESHOLD);
        visualEl.style.transform = offset ? `translateX(${offset.toFixed(1)}px)` : "";
        if (absDx > 4 && gesture.blockRect) {
          const indicator = ensureBlockSwipeIndicator();
          const boxRect = gesture.containerRect;
          const visibleTop = boxRect ? Math.max(gesture.blockRect.top, boxRect.top + 18) : gesture.blockRect.top;
          const visibleBottom = boxRect ? Math.min(gesture.blockRect.bottom, boxRect.bottom - 18) : gesture.blockRect.bottom;
          const centerY = visibleBottom > visibleTop
            ? (visibleTop + visibleBottom) / 2
            : Math.max(24, Math.min(window.innerHeight - 24, gesture.y));
          const left = Math.round(Math.min(window.innerWidth - 40, Math.max(8, gesture.blockRect.right - 28)));
          indicator.style.left = `${left}px`;
          indicator.style.top = `${Math.round(centerY)}px`;
          indicator.style.setProperty("--swipe-progress", progress.toFixed(3));
          indicator.dataset.ready = String(ready);
          indicator.classList.remove("hidden");
        } else {
          hideBlockSwipeIndicator();
        }
        return;
      }

      const candidate = action(gesture.area, dx);
      if (!candidate) {
        gesture.direction = 0;
        hint.classList.add("hidden");
        return;
      }
      // Claim only an actionable horizontal drag. Native scrolling handles every other touch.
      event.preventDefault();
      gesture.horizontal = true;
      gesture.direction = Math.sign(dx);
      const progress = Math.min(1, x / gesture.threshold);
      hint.style.setProperty("--swipe-progress", progress);
      hint.dataset.edge = candidate.edge;
      hint.dataset.direction = dx > 0 ? "right" : "left";
      hint.dataset.ready = String(swipeCanCommit(x, event.timeStamp - gesture.time, gesture.threshold));
      if (label.textContent !== candidate.label) label.textContent = candidate.label;
      hint.classList.remove("hidden");
    }, { passive: false });

    document.addEventListener("touchend", (event) => {
      if (!gesture) return;
      const touch = Array.from(event.changedTouches || []).find((t) => t.identifier === gesture.id) ||
        event.changedTouches?.[0];
      if (gesture.mode === "block") {
        const finished = gesture;
        let shouldCommit = false;
        if (finished.horizontal && !event.touches.length && touch?.identifier === finished.id && stillEligible()) {
          const dx = touch.clientX - finished.x;
          if (dx < 0 && blockSwipeCanCommit(Math.abs(dx), event.timeStamp - finished.time, BLOCK_SWIPE_THRESHOLD)) {
            shouldCommit = true;
          }
        }
        if (finished.horizontal) {
          suppressBlockSwipeClick = {
            container: finished.blockTarget.hostEl.closest(".msg-wrap") || finished.blockTarget.hostEl,
            until: Date.now() + 400,
          };
          reset({ animateBlock: true });
        } else {
          reset();
        }
        if (shouldCommit) {
          try { navigator.vibrate?.(10); } catch {}
          finished.blockTarget.triggerReply();
        }
        return;
      }
      let candidate;
      if (gesture.horizontal && !event.touches.length && touch?.identifier === gesture.id && stillEligible()) {
        const dx = touch.clientX - gesture.x;
        if (Math.sign(dx) === gesture.direction &&
            swipeCanCommit(Math.abs(dx), event.timeStamp - gesture.time, gesture.threshold)) {
          candidate = action(gesture.area, dx);
        }
      }
      reset();
      candidate?.run();
    }, { passive: true });
    document.addEventListener("touchcancel", () => reset(), { passive: true });
    window.addEventListener("blur", () => reset());
  }

  // -------------------------------------------------------------------------
  // Event Wiring & Boot
  // -------------------------------------------------------------------------
  function wireComposer(pane) {
    // Composer
    wireConversationScroll(pane);
    const input = pane.el("composer-input");
    const composerBox = pane.el("composer-box");
    const slashMenu = pane.el("composer-slash-menu");
    let compositionEndedAt = -Infinity;
    input.addEventListener("compositionend", () => { compositionEndedAt = performance.now(); });
    input.addEventListener("compositionstart", () => { compositionEndedAt = -Infinity; });
    input.addEventListener("input", () => composerDraftChanged(pane));
    input.addEventListener("focus", () => renderComposerSlashMenu(pane));
    input.addEventListener("blur", () => renderComposerSlashMenu(pane, true));
    slashMenu.addEventListener("mousedown", (e) => e.preventDefault());
    slashMenu.addEventListener("click", (e) => {
      const row = e.target.closest("[data-slash-command]");
      if (!row) return;
      e.stopPropagation();
      runSlashCommand(pane, pane.slashMatches.find(({ name }) => name === row.dataset.slashCommand));
    });
    composerBox.addEventListener("keydown", (e) => {
      // Safari can dispatch the candidate-confirming Enter just after compositionend.
      if (e.target === input && e.key === "Enter" && !e.isComposing && e.keyCode !== 229 &&
          performance.now() - compositionEndedAt < 50) {
        e.preventDefault();
        return;
      }
      if (e.target === input && handleSlashMenuKey(pane, e, input)) return;
      if (e.key === "Escape" && !e.isComposing && e.target === input && pane.activeThreadId &&
          state.replyTargets[pane.activeThreadId] &&
          !document.querySelector(".modal-backdrop:not(.hidden)") &&
          !blockMoreMenuState.open &&
          !pane.runtimePicker &&
          !pane.workerGitMenuOpen &&
          $("btn-worker-threads")?.getAttribute("aria-expanded") !== "true" &&
          $("btn-project-switcher")?.getAttribute("aria-expanded") !== "true" &&
          !document.querySelector(".header-actions-menu.open")) {
        e.preventDefault();
        clearReplyTarget(pane.activeThreadId);
        return;
      }
      const activeThread = getActiveThread(pane);
      const running = isThreadRunning(activeThread);
      const runningMode = composerRunningSendMode(activeThread);
      const previewing = !pane.el("composer-preview").classList.contains("hidden");
      const shortcut = e.target === input ? composerKeyAction(e, running, input, runningMode)
        : previewing && e.key === "Enter" && (e.ctrlKey || e.metaKey) && composerShortcut(e, running, runningMode);
      if (!shortcut) return;
      if (typeof shortcut === "object") {
        e.preventDefault();
        applyComposerEdit(pane, input, shortcut);
      } else if (shortcut === "recall") {
        const last = state.queueByThread[pane.activeThreadId]?.at(-1);
        if (!last || input.value !== "") return;
        e.preventDefault();
        actOnQueue(pane, "edit", last.id);
      } else {
        e.preventDefault();
        sendCurrentMessage(pane, shortcut);
      }
    });
    const markdownToggle = pane.el("btn-composer-md");
    const markdownToolbar = pane.el("composer-md-toolbar");
    markdownToggle.addEventListener("click", (e) => {
      const open = markdownToolbar.classList.contains("hidden");
      if (!open) setComposerPreview(pane, false);
      markdownToolbar.classList.toggle("hidden", !open);
      markdownToggle.setAttribute("aria-expanded", String(open));
      if (open && e.detail === 0) markdownToolbar.querySelector("button").focus();
      resizeComposerInput(pane);
    });
    markdownToolbar.addEventListener("click", (e) => {
      const action = e.target.closest("button")?.dataset.markdownAction;
      if (!action) return;
      setComposerPreview(pane, false);
      input.focus();
      applyComposerEdit(pane, input, composerMarkdownEdit(input.value, input.selectionStart, input.selectionEnd, action));
    });
    pane.el("btn-composer-preview").addEventListener("click", () => {
      const active = pane.el("composer-preview").classList.contains("hidden");
      setComposerPreview(pane, active);
      if (!active) input.focus();
    });
    pane.el("composer-queue").addEventListener("click", (e) => {
      const button = e.target.closest("button");
      if (!button) return;
      if (button.hasAttribute("data-queue-run-next")) actOnQueue(pane, "run-next");
      else if (button.dataset.queueSteer) actOnQueue(pane, "steer", button.dataset.queueSteer);
      else if (button.dataset.queueEdit) actOnQueue(pane, "edit", button.dataset.queueEdit);
      else if (button.dataset.queueDelete) actOnQueue(pane, "delete", button.dataset.queueDelete);
    });
    input.addEventListener("paste", (e) => {
      const items = Array.from(e.clipboardData?.items || []);
      let files = items
        .filter((it) => it.kind === "file")
        .map((it) => it.getAsFile())
        .filter(Boolean);
      if (!files.length && e.clipboardData?.files?.length) {
        files = Array.from(e.clipboardData.files).filter(Boolean);
      }
      if (files.length) {
        e.preventDefault();
        stageChatFiles(pane, files);
      }
    });
    const composerFileInput = pane.el("composer-file-input");
    pane.el("btn-attach").addEventListener("click", () => composerFileInput.click());
    composerFileInput.addEventListener("change", () => {
      if (composerFileInput.files?.length) stageChatFiles(pane, Array.from(composerFileInput.files));
      composerFileInput.value = "";
    });
    composerBox.addEventListener("dragover", (e) => {
      e.preventDefault();
      composerBox.classList.add("dragover");
    });
    composerBox.addEventListener("dragleave", (e) => {
      if (!e.relatedTarget || !composerBox.contains(e.relatedTarget)) {
        composerBox.classList.remove("dragover");
      }
    });
    composerBox.addEventListener("drop", (e) => {
      e.preventDefault();
      composerBox.classList.remove("dragover");
      if (e.dataTransfer?.files?.length) stageChatFiles(pane, Array.from(e.dataTransfer.files));
    });
    pane.el("btn-send").addEventListener("click", () => {
      const activeThread = getActiveThread(pane);
      sendCurrentMessage(pane, isThreadRunning(activeThread) ? composerRunningSendMode(activeThread) : "auto");
    });
    pane.el("btn-steer").addEventListener("click", () => sendCurrentMessage(pane, "steer"));
    pane.el("btn-stop").addEventListener("click", async () => {
      if (!pane.activeThreadId) return;
      await apiJson(`/api/threads/${pane.activeThreadId}/cancel`, { method: "POST" });
      toast(tr("composer.stoppingToast"));
    });
    pane.el("btn-reset-session").addEventListener("click", () => {
      openResetSessionModal(pane, { returnFocus: pane.el("btn-header-more") });
    });

    wireRuntimePicker(pane);

    const msgList = pane.el("message-list");
    msgList?.addEventListener("click", (e) => {
      if (!window.matchMedia?.("(hover: none), (max-width: 768px)")?.matches) return;
      if (window.getSelection?.()?.toString().trim()) return;
      const target = e.target instanceof Element ? e.target : e.target?.parentElement;
      if (!target) return;
      if (target.closest("a, button, input, video, summary, .local-file-ref, .thread-ref-link, .block-hover-bar, .msg-reply-quote")) return;
      const boxRect = pane.el("messages-container")?.getBoundingClientRect();
      const applyTouchBarPlacement = (hostEl, isActive) => {
        hostEl.classList.remove("bar-below", "bar-inside");
        const bar = hostEl.querySelector(":scope > .block-hover-bar");
        if (bar) {
          bar.style.removeProperty("--bar-inside-top");
          bar.style.removeProperty("--bar-shift-x");
        }
        if (!isActive || !boxRect || !bar) return;
        const rect = hostEl.getBoundingClientRect();
        const barH = Math.max(bar.offsetHeight || 42, 36);
        const pad = 4;
        const initialBarRect = bar.getBoundingClientRect();
        const projectedTop = initialBarRect.top - 2;
        const projectedBottom = initialBarRect.bottom;
        if (projectedTop < boxRect.top + pad) {
          if (boxRect.bottom - rect.bottom >= barH + 8) {
            hostEl.classList.add("bar-below");
          } else {
            hostEl.classList.add("bar-inside");
            const minTop = boxRect.top - rect.top + 6;
            const maxTop = boxRect.bottom - rect.top - barH - 6;
            const insideTop = Math.round(Math.max(minTop, Math.min(maxTop, Math.max(6, minTop))));
            bar.style.setProperty("--bar-inside-top", `${insideTop}px`);
          }
        } else if (projectedBottom > boxRect.bottom - pad) {
          hostEl.classList.add("bar-inside");
          const minTop = boxRect.top - rect.top + 6;
          const maxTop = boxRect.bottom - rect.top - barH - 6;
          const insideTop = Math.round(Math.max(minTop, Math.min(maxTop, rect.height - barH - 6)));
          bar.style.setProperty("--bar-inside-top", `${insideTop}px`);
        }
        const finalBarRect = bar.getBoundingClientRect();
        let shiftX = 0;
        if (finalBarRect.right > boxRect.right - pad) {
          shiftX = Math.round(boxRect.right - pad - finalBarRect.right);
        } else if (finalBarRect.left < boxRect.left + pad) {
          shiftX = Math.round(boxRect.left + pad - finalBarRect.left);
        }
        if (shiftX !== 0) {
          bar.style.setProperty("--bar-shift-x", `${shiftX}px`);
        }
      };
      const block = target.closest(".msg-wrap.role-assistant .md-block");
      if (block && block.querySelector(":scope > .block-hover-bar")) {
        const next = !block.classList.contains("block-active");
        clearActiveBlocks(block);
        block.classList.toggle("block-active", next);
        applyTouchBarPlacement(block, next);
        return;
      }
      const userTarget = target.closest(".msg-wrap.role-user > .msg-bubble, .msg-wrap.role-user > .msg-attachments");
      if (userTarget) {
        const userWrap = userTarget.closest(".msg-wrap.role-user");
        if (userWrap && userWrap.querySelector(":scope > .block-hover-bar")) {
          const next = !userWrap.classList.contains("block-active");
          clearActiveBlocks(userWrap);
          userWrap.classList.toggle("block-active", next);
          applyTouchBarPlacement(userWrap, next);
          return;
        }
      }
      clearActiveBlocks();
    });
  }

  function wirePaneAttention(pane) {
    pane.el("btn-return-coordinator").addEventListener("click", returnToCoordinator);
    pane.el("attention-approve").addEventListener("click", () => {
      void sendLegacyRequestDecision(pane, "approved");
    });
    pane.el("attention-deny").addEventListener("click", () => {
      void sendLegacyRequestDecision(pane, "denied");
    });
    pane.el("attention-reply").addEventListener("click", () => {
      focusPaneComposer(pane);
    });
    pane.el("attention-jump").addEventListener("click", (event) => {
      event.preventDefault();
      void jumpToQuestion(pane, pane.activeThreadId, { interactive: true })
        .catch((err) => toast(tr("error.failed", { msg: err.message })));
    });
    pane.el("attention-dismiss").addEventListener("click", async () => {
      const thread = getActiveThread(pane);
      const request = pendingUserRequest(thread);
      if (!thread || !request) return;
      const threadId = thread.id;
      const requestId = request.id;
      if (pendingLegacyRequestActions.has(requestId)) return;
      pendingLegacyRequestActions.add(requestId);
      setLegacyAttentionBusy(pane, true);
      try {
        const res = await apiJson(
          `/api/threads/${threadId}/requests/${requestId}/dismiss`, { method: "POST" });
        const updated = res.thread;
        const index = state.threads.findIndex((item) => item.id === threadId);
        if (index >= 0 && updated) {
          state.threads[index] = updated;
          if (Array.isArray(res.queue)) updateComposerQueue(threadId, res.queue);
          renderSidebarThreads();
          renderChatHeader(pane);
          renderAttention(pane, updated);
        }
      } catch (err) {
        if (err.status === 409) void hydratePane(pane, threadId);
        toast(tr("error.failed", { msg: err.message }));
      } finally {
        pendingLegacyRequestActions.delete(requestId);
        renderAttention(pane, getActiveThread(pane));
      }
    });
  }

  function wirePaneActions(pane) {
    pane.el("btn-edit-handle").addEventListener("click", () => {
      const thread = getActiveThread(pane);
      if (thread?.role === "coordinator") openThreadTitleForm(thread, true);
    });
    pane.el("btn-rename-thread").addEventListener("click", () => {
      const thread = getActiveThread(pane);
      if (thread && !thread.is_default) openThreadTitleForm(thread);
    });
    pane.el("btn-resolve-thread").addEventListener("click", () => {
      const thread = getActiveThread(pane);
      if (thread && !thread.is_default) void resolveOrReopenThread(thread);
    });
    pane.el("btn-cleanup-worktree").addEventListener("click", () => {
      const thread = getActiveThread(pane);
      if (thread?.status === "resolved") openResolveModal(thread, true);
    });
  }

  function wirePaneNavigation(pane) {
    pane.el("btn-toggle-sidebar").addEventListener("click", () => {
      setSidebarOpen(!$("sidebar").classList.contains("open"));
    });
    pane.el("btn-header-more").addEventListener("click", (e) => {
      e.stopPropagation();
      setHeaderMenuOpen(pane, !pane.el("header-actions-menu").classList.contains("open"));
    });
    pane.el("header-actions-menu").addEventListener("click", () => setHeaderMenuOpen(pane, false));
    document.addEventListener("click", (e) => {
      const menu = pane.el("header-actions-menu");
      if (menu.classList.contains("open") && !menu.contains(e.target) && !pane.el("btn-header-more").contains(e.target)) {
        setHeaderMenuOpen(pane, false);
      }
    });
    pane.el("btn-open-file").addEventListener("click", () => {
      preview.openPicker({ returnFocus: pane.el("btn-open-file") });
    });
    pane.el("btn-menu-open-file").addEventListener("click", () => {
      preview.openPicker({ returnFocus: pane.el("btn-header-more") });
    });
    pane.el("btn-open-diff").addEventListener("click", () => {
      openDiffModal({
        trigger: pane.el("btn-header-more"),
        fromSplitHeader: hasSplitView() && pane === conversationPanes.worker,
      });
    });
  }

  function wirePanePlan(pane) {
    const workerPlan = pane.el("worker-plan");
    if (!workerPlan) return;
    pane.el("worker-plan-trigger").addEventListener("click", (event) => {
      event.preventDefault();
      const box = pane.el("messages-container");
      handleMessageScroll(pane, box);
      workerPlan.open = !workerPlan.open;
      const threadId = workerPlan.dataset.threadId;
      if (workerPlan.open) collapsedWorkerPlans.delete(threadId);
      else {
        collapsedWorkerPlans.add(threadId);
        if (messageBottomGap(box) <= 1) pane.stickToBottom = true;
      }
      syncMessageBottom(pane, box);
      markVisibleThreadRead(pane);
    });
  }

  const THEME_PREFS = ["system", "light", "dark"];
  const systemThemeMq = window.matchMedia?.("(prefers-color-scheme: dark)");

  function normalizeThemePref(value) {
    return THEME_PREFS.includes(value) ? value : "system";
  }

  function resolveEffectiveTheme(pref, prefersDark = Boolean(systemThemeMq?.matches)) {
    const normalized = normalizeThemePref(pref);
    return normalized === "system" ? (prefersDark ? "dark" : "light") : normalized;
  }

  function getThemePref() {
    return normalizeThemePref(document.documentElement?.dataset?.themePref || readPreference("theme"));
  }

  function themePrefLabel(pref) {
    const normalized = normalizeThemePref(pref);
    if (normalized === "light") return tr("theme.light");
    if (normalized === "dark") return tr("theme.dark");
    return tr("theme.system");
  }

  function parseThemeSlashArgument(argument) {
    const token = String(argument || "").trim().toLowerCase();
    if (!token) return null;
    if (token === "system" || token === "auto" || token === "default" || token === "跟随系统" || token === "系统") return "system";
    if (token === "light" || token === "浅色" || token === "亮色") return "light";
    if (token === "dark" || token === "深色" || token === "暗色") return "dark";
    return null;
  }

  function nextThemePrefForToggle(pref = getThemePref(), prefersDark = Boolean(systemThemeMq?.matches)) {
    const current = normalizeThemePref(pref);
    if (current === "system") return prefersDark ? "light" : "dark";
    if (current === "light") return prefersDark ? "dark" : "system";
    return prefersDark ? "system" : "light";
  }

  function syncThemeMetaColor(theme) {
    const meta = $("meta-theme-color");
    if (!meta) return;
    const computedBg = typeof getComputedStyle === "function"
      ? getComputedStyle(document.documentElement).getPropertyValue("--bg").trim()
      : "";
    meta.content = computedBg || (theme === "dark" ? "#191919" : "#ffffff");
  }

  function isThemePickerOpen() {
    const menu = $("theme-picker-menu");
    return Boolean(menu && !menu.classList.contains("hidden"));
  }

  function themePickerOptions() {
    const menu = $("theme-picker-menu");
    return menu ? Array.from(menu.querySelectorAll('[role="menuitemradio"]')) : [];
  }

  function focusThemePickerOption(option) {
    if (!option) return;
    for (const item of themePickerOptions()) {
      item.tabIndex = item === option ? 0 : -1;
    }
    option.focus({ preventScroll: true });
  }

  function positionThemePicker() {
    const menu = $("theme-picker-menu");
    const trigger = $("btn-theme");
    const sidebar = $("sidebar");
    if (!menu || !trigger || !sidebar || menu.classList.contains("hidden")) return;
    const sbRect = sidebar.getBoundingClientRect();
    const btnRect = trigger.getBoundingClientRect();
    const edge = 10;
    const maxWidth = Math.max(120, sbRect.width - edge * 2);
    const menuWidth = Math.min(menu.offsetWidth || 168, maxWidth);
    const preferredLeft = btnRect.right - menuWidth;
    const clampedLeft = Math.min(
      Math.max(preferredLeft, sbRect.left + edge),
      Math.max(sbRect.left + edge, sbRect.right - edge - menuWidth)
    );
    menu.style.setProperty("--theme-picker-left", `${Math.round(clampedLeft - btnRect.left)}px`);
  }

  function renderThemePicker() {
    const trigger = $("btn-theme");
    const menu = $("theme-picker-menu");
    if (!trigger || !menu) return;
    const pref = getThemePref();
    const label = tr("theme.label", { mode: themePrefLabel(pref) });
    trigger.title = label;
    trigger.setAttribute("aria-label", label);
    const open = isThemePickerOpen();
    for (const option of themePickerOptions()) {
      const checked = option.dataset.themePref === pref;
      option.setAttribute("aria-checked", String(checked));
      if (!open) option.tabIndex = checked ? 0 : -1;
    }
    if (open) positionThemePicker();
  }

  function applyThemePreference(rawPref, { persist = true } = {}) {
    const pref = normalizeThemePref(rawPref);
    const theme = resolveEffectiveTheme(pref);
    const root = document.documentElement;
    root.dataset.themePref = pref;
    root.dataset.theme = theme;
    syncThemeMetaColor(theme);
    if (persist) writePreference("theme", pref);
    renderThemePicker();
    return { pref, theme };
  }

  function openThemePicker({ focus = "checked" } = {}) {
    const trigger = $("btn-theme");
    const menu = $("theme-picker-menu");
    if (!trigger || !menu) return;
    setProjectSwitcherOpen(false);
    renderThemePicker();
    menu.classList.remove("hidden");
    trigger.setAttribute("aria-expanded", "true");
    positionThemePicker();
    const options = themePickerOptions();
    const target = focus === "first"
      ? options[0]
      : focus === "last"
        ? options[options.length - 1]
        : (options.find((item) => item.getAttribute("aria-checked") === "true") || options[0]);
    focusThemePickerOption(target);
  }

  function closeThemePicker(restoreFocus = false) {
    const trigger = $("btn-theme");
    const menu = $("theme-picker-menu");
    if (!trigger || !menu || menu.classList.contains("hidden")) return;
    menu.classList.add("hidden");
    trigger.setAttribute("aria-expanded", "false");
    renderThemePicker();
    if (restoreFocus) trigger.focus({ preventScroll: true });
  }

  function runSlashTheme(argument) {
    const trimmed = String(argument || "").trim();
    if (!trimmed) {
      const next = nextThemePrefForToggle();
      applyThemePreference(next, { persist: true });
      toast(tr("theme.label", { mode: themePrefLabel(next) }));
      return;
    }
    const parsed = parseThemeSlashArgument(trimmed);
    if (parsed) {
      applyThemePreference(parsed, { persist: true });
      toast(tr("theme.label", { mode: themePrefLabel(parsed) }));
      return;
    }
    if ($("btn-toggle-sidebar")?.offsetWidth) setSidebarOpen(true);
    openThemePicker();
  }

  function wireThemePicker() {
    const trigger = $("btn-theme");
    const menu = $("theme-picker-menu");
    if (!trigger || !menu) return;
    renderThemePicker();

    trigger.addEventListener("click", () => {
      if (isThemePickerOpen()) closeThemePicker(true);
      else openThemePicker();
    });
    trigger.addEventListener("keydown", (event) => {
      if (event.isComposing || event.keyCode === 229 || event.altKey || event.ctrlKey || event.metaKey) return;
      if (event.key === "ArrowDown") {
        event.preventDefault();
        openThemePicker({ focus: "checked" });
      } else if (event.key === "ArrowUp") {
        event.preventDefault();
        openThemePicker({ focus: "last" });
      }
    });

    menu.addEventListener("click", (event) => {
      const option = event.target.closest('[role="menuitemradio"][data-theme-pref]');
      if (!option) return;
      applyThemePreference(option.dataset.themePref, { persist: true });
      closeThemePicker(true);
    });
    menu.addEventListener("keydown", (event) => {
      if (event.isComposing || event.keyCode === 229 || event.altKey || event.ctrlKey || event.metaKey) return;
      const options = themePickerOptions();
      if (!options.length) return;
      const index = options.indexOf(document.activeElement);
      if (event.key === "ArrowDown" || event.key === "ArrowUp") {
        event.preventDefault();
        const step = event.key === "ArrowDown" ? 1 : -1;
        const base = index >= 0 ? index : 0;
        focusThemePickerOption(options[(base + step + options.length) % options.length]);
      } else if (event.key === "Home") {
        event.preventDefault();
        focusThemePickerOption(options[0]);
      } else if (event.key === "End") {
        event.preventDefault();
        focusThemePickerOption(options[options.length - 1]);
      } else if (event.key === "Enter" || event.key === " ") {
        const option = document.activeElement?.closest?.('[role="menuitemradio"][data-theme-pref]');
        if (option) {
          event.preventDefault();
          applyThemePreference(option.dataset.themePref, { persist: true });
          closeThemePicker(true);
        }
      } else if (event.key === "Escape") {
        event.preventDefault();
        closeThemePicker(true);
      } else if (event.key === "Tab") {
        closeThemePicker(false);
      }
    });

    document.addEventListener("click", (event) => {
      if (isThemePickerOpen() && !menu.contains(event.target) && !trigger.contains(event.target)) {
        closeThemePicker(false);
      }
    });

    const reposition = () => {
      if (isThemePickerOpen()) positionThemePicker();
    };
    window.addEventListener("resize", reposition);
    window.visualViewport?.addEventListener?.("resize", reposition);

    if (systemThemeMq) {
      const onSystemThemeChange = (event) => {
        if (getThemePref() !== "system") return;
        const theme = resolveEffectiveTheme("system", Boolean(event?.matches ?? systemThemeMq.matches));
        const root = document.documentElement;
        root.dataset.themePref = "system";
        root.dataset.theme = theme;
        syncThemeMetaColor(theme);
        renderThemePicker();
      };
      if (systemThemeMq.addEventListener) systemThemeMq.addEventListener("change", onSystemThemeChange);
      else if (systemThemeMq.addListener) systemThemeMq.addListener(onSystemThemeChange);
    }
  }

  function bindProjectRuntimeSelects(prefix) {
    for (const role of ["coord", "worker"]) {
      const drvEl = $(`${prefix}-${role}-driver`);
      const modEl = $(`${prefix}-${role}-model`);
      const effEl = $(`${prefix}-${role}-effort`);
      drvEl.addEventListener("change", (e) => {
        populateModelSelect(modEl, e.target.value, "", { resolveVariant: true });
        populateEffortSelect(effEl, e.target.value, effEl.disabled ? "" : effEl.value, modEl.value, { disableWhenEmpty: true });
      });
      modEl.addEventListener("change", () => {
        populateEffortSelect(effEl, drvEl.value, effEl.disabled ? "" : effEl.value, modEl.value, { disableWhenEmpty: true });
      });
    }
  }

  function wireLanguageEvents() {
    $("btn-lang").addEventListener("click", () => {
      const next = i18n && i18n.getLang() === "zh" ? "en" : "zh";
      applyLanguage(next);
    });
  }

  function wireSidebarEvents() {
    if (sidebarOverlayMq) {
      const onSidebarMq = (e) => {
        if (!e.matches) {
          setSidebarOpen(false);
          closeAllHeaderMenus();
        }
      };
      if (sidebarOverlayMq.addEventListener) sidebarOverlayMq.addEventListener("change", onSidebarMq);
      else if (sidebarOverlayMq.addListener) sidebarOverlayMq.addListener(onSidebarMq);
    }

    $("btn-close-sidebar").addEventListener("click", () => setSidebarOpen(false));
    $("sidebar-backdrop").addEventListener("click", () => setSidebarOpen(false));
    $("btn-sidebar-search").addEventListener("click", () => {
      setSidebarOpen(false);
      openQuickJump();
    });
    wireSwipeNavigation();
    const resolvedSection = $("resolved-section");
    resolvedSection.open = ["1", "true"].includes(readPreference("resolved_open"));
    resolvedSection.addEventListener("toggle", () => {
      writePreference("resolved_open", resolvedSection.open ? "1" : "0");
      if (resolvedSection.open && conversationPanes.worker?.activeThreadId) {
        revealOpenSidebarThread(conversationPanes.worker.activeThreadId);
      }
    });
    const recentsSection = $("recents-section");
    recentsSection.open = ["1", "true"].includes(readPreference("recents_open"));
    recentsSection.addEventListener("toggle", () => {
      writePreference("recents_open", recentsSection.open ? "1" : "0");
    });
    $("recents-list").addEventListener("click", (event) => {
      const item = event.target.closest(".recent-thread-item[data-project-id][data-thread-id]");
      if (!item) return;
      void openCrossProjectThread(item.dataset.projectId, item.dataset.threadId)
        .catch((err) => toast(tr("error.failed", { msg: err.message })));
    });
  }

  function wireThreadLifecycleEvents() {
    $("resolve-form").addEventListener("submit", async (event) => {
      event.preventDefault();
      const thread = state.threads.find((item) => item.id === event.currentTarget.dataset.threadId);
      const button = event.currentTarget.querySelector('[type="submit"]');
      if (!thread || button.disabled) return;
      button.disabled = true;
      try {
        await resolveOrReopenThread(thread, $("resolve-cleanup").checked);
      } finally {
        button.disabled = false;
      }
    });
    $("reset-session-form").addEventListener("submit", async (event) => {
      event.preventDefault();
      const threadId = resetModalState?.threadId || event.currentTarget.dataset.threadId;
      const button = $("btn-reset-session-confirm");
      if (!threadId || button.disabled) return;
      button.disabled = true;
      try {
        await apiJson(`/api/threads/${threadId}/reset`, { method: "POST" });
        closeModal("modal-reset-session");
        toast(tr("composer.resetToast"));
      } catch (err) {
        toast(tr("error.failed", { msg: err.message }));
      } finally {
        button.disabled = false;
      }
    });
    $("btn-resolve-done").addEventListener("click", async () => {
      const projectId = state.activeProjectId;
      if (!projectId || !state.threads.some(isResolvableDone)) return;
      try {
        const { threads } = await apiJson(`/api/projects/${projectId}/resolve-done`, { method: "POST" });
        if (threads.length) toast(tr("thread.resolvedManyToast", { n: threads.length }));
      } catch (err) {
        toast(tr("error.failed", { msg: err.message }));
      }
    });
  }

  function wireProjectPageNavigationEvents() {
    $("btn-attention-notifications").addEventListener("click", () => {
      void toggleAttentionNotifications().catch((err) => toast(tr("error.failed", { msg: err.message })));
    });
    const tabs = [...document.querySelectorAll(".project-page-tab")];
    tabs.forEach((btn, index) => {
      btn.addEventListener("click", () => {
        if (btn.dataset.ppTab !== state.projectPageTab) setProjectPageTab(btn.dataset.ppTab);
      });
      btn.addEventListener("keydown", (event) => {
        if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return;
        let next;
        switch (event.key) {
          case "ArrowLeft": next = tabs[(index + tabs.length - 1) % tabs.length]; break;
          case "ArrowRight": next = tabs[(index + 1) % tabs.length]; break;
          case "Home": next = tabs[0]; break;
          case "End": next = tabs[tabs.length - 1]; break;
          default: return;
        }
        event.preventDefault();
        next.click();
        next.focus();
      });
    });
  }

  function wireModalEvents() {
    document.querySelectorAll(".modal-close").forEach((b) => {
      b.addEventListener("click", () => closeModal(b.dataset.close));
    });
    document.querySelectorAll(".modal-backdrop").forEach((bg) => {
      bg.addEventListener("click", (e) => {
        if (e.target === bg) closeModal(bg.id);
      });
    });
  }

  function wireShortcutEvents() {
    $("quickjump-input").addEventListener("input", (e) => {
      renderQuickJumpList(e.target.value);
      renderQuickJumpSearch();
    });
    $("quickjump-include-resolved").addEventListener("change", renderQuickJumpSearch);
    $("quickjump-input").addEventListener("keydown", (e) => {
      if (e.key === "Enter" && !e.isComposing && e.keyCode !== 229) {
        const first = $("quickjump-messages").querySelector("button")
          || $("quickjump-list").querySelector(".thread-item")
          || $("quickjump-global-results").querySelector("button");
        if (first) {
          e.preventDefault();
          first.click();
        }
      }
    });

    document.addEventListener("keydown", (e) => {
      if (e.defaultPrevented || e.isComposing) return;
      if (!$("modal-usage").classList.contains("hidden") && e.key !== "Escape") return;
      const shortcut = e.metaKey || e.ctrlKey;
      const key = e.key.toLowerCase();
      if (e.key === "Escape") {
        const openModals = document.querySelectorAll(".modal-backdrop:not(.hidden)");
        if (openModals.length) {
          e.preventDefault();
          closeModal(openModals[openModals.length - 1].id);
        } else if (projectPageOpenPending) {
          e.preventDefault();
          projectPageOpenSeq++;
          projectPageOpenPending = false;
        } else if (blockMoreMenuState.open) {
          e.preventDefault();
          closeBlockMoreMenu({ restoreFocus: true });
        } else if (Object.values(conversationPanes).some((p) => p.runtimePicker)) {
          e.preventDefault();
          for (const p of Object.values(conversationPanes)) closeRuntimePicker(p, p === focusedPane());
        } else if (conversationPanes.worker?.workerGitMenuOpen) {
          e.preventDefault();
          closeWorkerGitMenu(conversationPanes.worker, true);
        } else if ($("btn-worker-threads")?.getAttribute("aria-expanded") === "true") {
          e.preventDefault();
          setWorkerThreadsOpen(false, true);
        } else if (isThemePickerOpen()) {
          e.preventDefault();
          closeThemePicker(true);
        } else if ($("btn-project-switcher").getAttribute("aria-expanded") === "true") {
          e.preventDefault();
          setProjectSwitcherOpen(false, true);
        } else if (document.querySelector(".header-actions-menu.open")) {
          closeAllHeaderMenus();
        } else if ($("sidebar").classList.contains("open")) {
          setSidebarOpen(false);
        } else if (state.workerMaximized && conversationPanes.worker.activeThreadId && desktopConversations?.matches) {
          e.preventDefault();
          setWorkerMaximized(false, { focus: true });
        } else if (hasSplitView() && focusedPaneName === "worker") {
          closeWorkerConversation({ navigate: true, focus: true, rememberClosed: true });
        }
      } else if (shortcut && key === "s" && preview.isEditing) {
        e.preventDefault();
        void preview.saveFile();
      } else if (shortcut && key === "p" && state.activeProjectId) {
        e.preventDefault();
        setProjectSwitcherOpen(false);
        preview.openPicker();
      } else if (shortcut && key === "k") {
        e.preventDefault();
        openQuickJump();
      } else if (!shortcut && !e.altKey && !e.target.closest("textarea, input, select, [contenteditable]")) {
        const imgCtrl = preview.getActiveImagePreviewController();
        if (imgCtrl) {
          if (e.key === "+" || e.key === "=") {
            e.preventDefault();
            imgCtrl.zoomIn();
            return;
          }
          if (e.key === "-" || e.key === "_") {
            e.preventDefault();
            imgCtrl.zoomOut();
            return;
          }
          if (e.key === "0") {
            e.preventDefault();
            imgCtrl.setFit();
            return;
          }
          if (e.key === "1") {
            e.preventDefault();
            imgCtrl.setActual();
            return;
          }
        }
        if (hasSplitView() && key === "/" && !e.target.closest("dialog, .modal-backdrop")) {
          const pane = focusedPane();
          if (pane.el("composer-input").value) return;
          e.preventDefault();
          pane.el("composer-input").focus();
          setComposerDraft(pane.activeThreadId, "/");
        }
      }
    });

    document.addEventListener("click", (e) => {
      const target = e.target instanceof Element ? e.target : e.target?.parentElement;
      if (target?.closest?.(".md-block.block-active, .msg-wrap.block-active, .block-more-menu")) return;
      clearActiveBlocks();
    });
  }

  function wireProjectFormEvents() {
    $("btn-new-project").addEventListener("click", () => openProjectModal());
    bindProjectSwitcher();

    bindProjectRuntimeSelects("pf");
    $("btn-toggle-new-workspace").addEventListener("click", toggleNewWorkspacePanel);
    $("btn-cancel-new-workspace").addEventListener("click", () => {
      resetNewWorkspacePanel();
      $("btn-toggle-new-workspace").focus();
    });
    $("btn-create-workspace").addEventListener("click", createWorkspace);
    $("nw-path").addEventListener("keydown", (e) => {
      if (e.key === "Enter" && !e.isComposing) {
        e.preventDefault();
        void createWorkspace();
      }
    });

    wireProjectColorPicker("pf");
    wireProjectColorPicker("pp");
    $("pf-worker-playbook").addEventListener("input", (event) => {
      $("btn-playbook-template").disabled = Boolean(event.target.value.trim());
    });
    $("btn-playbook-template").addEventListener("click", () => {
      const playbook = $("pf-worker-playbook");
      if (playbook.value.trim()) return;
      playbook.value = tr("project.workerPlaybookTemplate");
      $("btn-playbook-template").disabled = true;
      playbook.focus();
    });
    $("project-form").addEventListener("submit", async (e) => {
      e.preventDefault();
      if (newWorkspaceRequest || hasNoInstalledDrivers()) return;
      const payload = {
        name: $("pf-name").value.trim(),
        workspace_path: $("pf-workspace").value.trim(),
        description: $("pf-desc").value.trim(),
        custom_instructions: $("pf-instructions").value,
        worktree_copy_paths: $("pf-worktree-copy-paths").value.split(/\r?\n/).map((path) => path.trim()).filter(Boolean),
        worktree_setup_cmd: $("pf-worktree-setup-cmd").value,
        theme_color: projectModalColor,
      };
      const playbook = $("pf-worker-playbook");
      if (playbook.value !== playbook.defaultValue) payload.worker_playbook = playbook.value;
      const checkField = $("pf-check-cmd");
      if (checkField.value !== checkField.defaultValue) payload.check_cmd = checkField.value;
      if ($("pf-pinned").checked) payload.pinned = true;
      // Empty fields defer to server defaults. A saved disabled choice remains stored.
      for (const [role, driverId, modelId, effortId] of [
        ["coordinator", "pf-coord-driver", "pf-coord-model", "pf-coord-effort"],
        ["worker", "pf-worker-driver", "pf-worker-model", "pf-worker-effort"],
      ]) {
        const select = $(driverId);
        if (select.value && !select.selectedOptions[0]?.disabled) {
          const resolved = resolveProjectRuntimeSelection(select, $(modelId), $(effortId));
          payload[`${role}_driver`] = resolved.driver;
          payload[`${role}_model`] = resolved.model;
          payload[`${role}_effort`] = resolved.effort;
        }
      }
      try {
        const savedModalColor = projectModalColor;
        const { project } = await apiJson("/api/projects", {
          method: "POST",
          body: JSON.stringify(payload),
        });
        if (typeof project.theme_color === "string") {
          pendingProjectColors.delete(project.id);
          syncProjectColorCacheEntry(project);
        } else if (savedModalColor) {
          writeStoredProjectColor(project.id, savedModalColor);
        }
        closeModal("modal-project");
        await refreshProjects();
        await loadProject(project.id, true);
        toast(tr("project.createdToast", { name: project.name }));
      } catch (err) {
        toast(tr("error.generic", { msg: err.message }));
      }
    });
  }

  function wireProjectSettingsEvents() {
    channelPlan.wireEvents();
    $("pp-channels-refresh").addEventListener("click", () => void refreshProjectChannels());
    $("pp-settings-form").addEventListener("submit", saveProjectPageSettings);
    $("btn-pp-delete-project").addEventListener("click", () => void deleteProjectById(state.activeProjectId));
    $("pp-approvals").addEventListener("toggle", () => void refreshProjectPageApprovalRules());
    $("pp-approval-mode").addEventListener("change", handleProjectPageApprovalModeChange);
    $("pp-coord-running-mode").addEventListener("change", handleProjectPageCoordRunningModeChange);
    $("btn-pp-approval-apply-all").addEventListener("click", () => void applyApprovalModeToAllProjects());
    $("pp-approval-create-custom").addEventListener("click", createProjectPageCustomApprovalRule);
    for (const field of ["pp-approval-rule-target", "pp-approval-rule-expiry"]) {
      $(field).addEventListener("keydown", (event) => {
        if (event.key === "Enter" && !event.isComposing) {
          event.preventDefault();
          $("pp-approval-create-custom").click();
        }
      });
    }
    bindProjectRuntimeSelects("pp");
    $("btn-pp-add-repo").addEventListener("click", () => setProjectPageRepoEditor({}));
    $("btn-pp-cancel-repo").addEventListener("click", () => setProjectPageRepoEditor(null));
    $("btn-pp-save-repo").addEventListener("click", () => {
      const { repoId: id, originalPath } = $("pp-repo-editor").dataset;
      const name = $("pp-repo-name").value.trim();
      const path = $("pp-repo-path").value.trim();
      if (!name || !path) return $(name ? "pp-repo-path" : "pp-repo-name").focus();
      const body = id && path === originalPath ? { name } : { name, path };
      void changeProjectPageRepo(id ? `/${id}` : "", id ? "PATCH" : "POST", body);
    });
    $("pp-repo-editor").addEventListener("keydown", (event) => {
      if (event.key === "Enter" && !event.isComposing && event.target.tagName === "INPUT") {
        event.preventDefault();
        $("btn-pp-save-repo").click();
      }
    });
    $("pp-pinned").addEventListener("change", () => { ppPinEdited = true; });
    $("pp-worker-playbook").addEventListener("input", (event) => {
      $("btn-pp-playbook-template").disabled = Boolean(event.target.value.trim());
    });
    $("btn-pp-playbook-template").addEventListener("click", () => {
      const playbook = $("pp-worker-playbook");
      if (playbook.value.trim()) return;
      playbook.value = tr("project.workerPlaybookTemplate");
      $("btn-pp-playbook-template").disabled = true;
      playbook.focus();
    });
  }

  function wireThreadFormEvents() {
    $("btn-new-coordinator").addEventListener("click", () => openThreadTitleForm());
    $("thread-charter-input").addEventListener("input", e => e.target.setCustomValidity(""));
    $("thread-title-form").addEventListener("submit", submitThreadTitle);
    $("btn-new-thread").addEventListener("click", () => void openNewThreadModal());
    $("tf-driver").addEventListener("change", (e) => {
      populateModelSelect($("tf-model"), e.target.value, "", { resolveVariant: true });
      populateEffortSelect($("tf-effort"), e.target.value, $("tf-effort").value, $("tf-model").value);
    });
    $("tf-model").addEventListener("change", () => {
      populateEffortSelect($("tf-effort"), $("tf-driver").value, $("tf-effort").value, $("tf-model").value);
    });

    $("tf-repo").addEventListener("change", updateThreadRepoMode);
    $("thread-form").addEventListener("submit", async (e) => {
      e.preventDefault();
      const projectId = e.currentTarget.dataset.projectId;
      const visit = state.projectVisit;
      const brief = $("tf-brief").value.trim();
      const tfDriver = $("tf-driver").value;
      let tfModel = $("tf-model").value;
      let tfEffort = $("tf-effort-field").classList.contains("hidden") ? "" : $("tf-effort").value;
      const tfFound = findCatalogModel(tfDriver, tfModel);
      if (tfFound && isGroupedEffortModel(tfFound.model)) {
        tfModel = tfFound.model.effort_models[tfEffort] || tfModel;
        tfEffort = "";
      }
      const payload = {
        title: $("tf-title").value.trim(),
        brief,
        workspace_mode: $("tf-mode").value,
        driver: tfDriver,
        model: tfModel,
        effort: tfEffort,
        auto_start: Boolean(brief),
      };
      if ($("tf-repo").value) payload.repo = $("tf-repo").value;
      try {
        const res = await apiJson(`/api/projects/${projectId}/threads`, {
          method: "POST",
          body: JSON.stringify(payload),
        });
        if (state.activeProjectId !== projectId || visit !== state.projectVisit) return;
        closeModal("modal-thread");
        await loadProject(projectId, false);
        if (state.activeProjectId === projectId) await selectThread(res.thread.id, { pushHistory: true });
      } catch (err) {
        toast(tr("thread.createFailedToast", { msg: err.message }));
      }
    });
  }

  function wireMemoryEvents() {
    $("btn-add-memory").addEventListener("click", () => {
      $("mem-key").value = "";
      $("mem-content").value = "";
      $("memory-form").classList.toggle("hidden");
    });
    $("btn-cancel-memory").addEventListener("click", () => $("memory-form").classList.add("hidden"));
    $("memory-form").addEventListener("submit", async (e) => {
      e.preventDefault();
      if (!state.activeProjectId) return;
      await apiJson(`/api/projects/${state.activeProjectId}/memory`, {
        method: "POST",
        body: JSON.stringify({
          category: $("mem-category").value,
          key: $("mem-key").value.trim(),
          content: $("mem-content").value.trim(),
        }),
      });
      $("memory-form").classList.add("hidden");
      await refreshMemory();
      toast(tr("memory.savedToast"));
    });
    $("memory-search").addEventListener("input", () => refreshMemory());
  }

  function wireLibraryEvents() {
    $("btn-add-note").addEventListener("click", () => {
      $("note-title").value = "";
      $("note-tags").value = "";
      $("note-content").value = "";
      $("note-form").classList.toggle("hidden");
    });
    $("btn-cancel-note").addEventListener("click", () => $("note-form").classList.add("hidden"));
    $("note-form").addEventListener("submit", async (e) => {
      e.preventDefault();
      if (!state.activeProjectId) return;
      const tags = $("note-tags").value.split(",").map((s) => s.trim()).filter(Boolean);
      await apiJson(`/api/projects/${state.activeProjectId}/library/note`, {
        method: "POST",
        body: JSON.stringify({
          title: $("note-title").value.trim(),
          content: $("note-content").value,
          tags,
        }),
      });
      $("note-form").classList.add("hidden");
      await refreshLibrary();
      toast(tr("library.addedNoteToast"));
    });
    $("library-search").addEventListener("input", () => refreshLibrary());

    const dz = $("dropzone");
    const fi = $("file-input");
    $("btn-browse-files").addEventListener("click", () => fi.click());
    fi.addEventListener("change", () => {
      if (fi.files?.length) uploadFiles(Array.from(fi.files));
      fi.value = "";
    });
    dz.addEventListener("dragover", (e) => {
      e.preventDefault();
      dz.classList.add("dragover");
    });
    dz.addEventListener("dragleave", (e) => {
      if (!e.relatedTarget || !dz.contains(e.relatedTarget)) {
        dz.classList.remove("dragover");
      }
    });
    dz.addEventListener("drop", (e) => {
      e.preventDefault();
      dz.classList.remove("dragover");
      if (e.dataTransfer?.files?.length) uploadFiles(Array.from(e.dataTransfer.files));
    });
  }

  function wireChangesEvents() {
    wireBranchReview();
    $("diff-summary").addEventListener("click", (event) => {
      const row = event.target.closest(".diff-file-row");
      const thread = getDiffThread();
      if (row && thread && $("diff-summary").dataset.threadId === thread.id) {
        const root = thread?.checkout_path || (thread?.workspace_mode === "shared" && thread?.repo_path);
        const prefix = root ? root.replace(/\/$/, "") + "/" : "./";
        preview.openFile(prefix + row.dataset.filePath, "", { literal: true, threadId: thread.id });
      }
    });
    $("btn-diff-scope-worktree").addEventListener("click", () => {
      const worker = getActiveThread(conversationPanes.worker);
      if (!worker || diffTargetThreadId === worker.id) return;
      diffTargetThreadId = worker.id;
      syncDiffScopeUI();
      renderChangesBranchReview();
      void refreshDiff();
    });
    $("btn-diff-scope-workspace").addEventListener("click", () => {
      const coord = getActiveThread(conversationPanes.coordinator);
      if (!coord || diffTargetThreadId === coord.id) return;
      diffTargetThreadId = coord.id;
      syncDiffScopeUI();
      renderChangesBranchReview();
      void refreshDiff();
    });

    $("btn-refresh-diff").addEventListener("click", () => {
      const t = getDiffThread();
      void refreshDiff();
      if (t?.role === "worker") scheduleWorkerDiffStat(t.id, { delay: 60, resetDismiss: true });
      void activateBranchAction("refresh", t).catch(() => {});
    });
    $("diff-viewer").addEventListener("click", (event) => {
      const line = event.target.closest(".diff-review-add")?.closest("[data-review-line]");
      const threadId = getDiffThread()?.id;
      if (line && threadId && displayedDiff?.threadId === threadId) {
        editReviewNote(displayedDiff.rows[Number(line.dataset.reviewLine)]);
      }
    });
    $("diff-review-tray").addEventListener("click", (event) => {
      if (event.target.closest("#diff-review-send")) {
        sendDiffReview();
        return;
      }
      const row = event.target.closest("[data-review-note]");
      const draft = diffReviewDrafts.get(getDiffThread()?.id);
      if (!row || !draft || draft.sending) return;
      const index = Number(row.dataset.reviewNote);
      if (event.target.closest(".diff-review-edit")) {
        editReviewNote(draft.notes[index]?.anchor, index);
      } else if (event.target.closest(".diff-review-remove")) {
        draft.notes.splice(index, 1);
        if (draft.editor?.index > index) draft.editor.index--;
        renderDiffReview();
      }
    });
    $("btn-commit-wt").addEventListener("click", async () => {
      const t = getDiffThread();
      if (!t) return;
      const msg = prompt(tr("changes.commitPrompt"), tr("changes.commitDefault", { title: t.title }));
      if (msg === null) return;
      try {
        const res = await apiJson(`/api/threads/${t.id}/commit`, {
          method: "POST",
          body: JSON.stringify({ commit_message: msg }),
        });
        toast(res.ok ? res.message || tr("changes.committedToast") : tr("changes.commitFailedToast", { msg: res.error }));
        void refreshDiff();
        if (t.role === "worker") scheduleWorkerDiffStat(t.id, { delay: 60, resetDismiss: true });
        void activateBranchAction("refresh", t).catch(() => {});
      } catch (err) {
        toast(tr("changes.commitFailedToast", { msg: reviewReason(err.data?.code) }));
      }
    });
  }

  function wireWsRecoveryEvents() {
    document.addEventListener("visibilitychange", () => {
      if (document.visibilityState === "hidden") {
        state.wsLastHiddenAt = Date.now();
        flushBootSnapshotSave();
        return;
      }
      if (document.visibilityState !== "visible") return;
      const now = Date.now();
      const hiddenMs = state.wsLastHiddenAt ? now - state.wsLastHiddenAt : 0;
      state.wsLastHiddenAt = 0;
      verifyWsLiveness({ resyncOnReconnect: true });
      if (state.bootNeedsResync && !bootLoadInFlight) {
        void refreshWsSnapshot().then(() => { state.wsNeedsSnapshot = false; }).catch(() => {});
        return;
      }
      if (state.activeProjectId && !bootLoadInFlight) {
        const minInterval = wsTiming("visibilitySyncMinIntervalMs", 1000);
        const allowVisibleSync = hiddenMs >= 5000 || (now - (state.lastVisibilityHydrateAt || 0) >= minInterval);
        let hydratedAny = false;
        for (const pane of Object.values(conversationPanes)) {
          const tid = pane.activeThreadId;
          if (!tid) continue;
          const thread = state.threads.find((t) => t.id === tid);
          const msgs = state.messagesByThread[tid] || [];
          const hasLiveWork = isThreadRunning(thread) || msgs.some((m) => m.status === "streaming" || m._optimistic);
          if ((isPaneVisible(pane) && allowVisibleSync) || (hiddenMs >= 5000 && hasLiveWork)) {
            hydratedAny = true;
            void hydratePane(pane, tid);
          }
        }
        if (hydratedAny) state.lastVisibilityHydrateAt = now;
      }
    });
    window.addEventListener("online", () => {
      state.wsRetryMs = wsTiming("retryBaseMs", WS_DEFAULT_RETRY_BASE_MS);
      verifyWsLiveness({ resyncOnReconnect: true });
      if (state.bootNeedsResync && !bootLoadInFlight) {
        void refreshWsSnapshot().then(() => { state.wsNeedsSnapshot = false; }).catch(() => {});
      }
    });
    window.addEventListener("pageshow", (event) => {
      if (event.persisted) {
        forceReconnectWs({ resync: true });
        if (state.activeProjectId && !bootLoadInFlight) {
          for (const pane of Object.values(conversationPanes)) {
            if (pane.activeThreadId && isPaneVisible(pane)) void hydratePane(pane, pane.activeThreadId);
          }
        }
      }
    });
  }

  function wireEvents() {
    wireConversationPanes();
    wireWsRecoveryEvents();
    if (i18n) i18n.applyDomTranslations();
    wireLanguageEvents();
    usage.wireEvents();
    wireThemePicker();
    wireSidebarEvents();
    wireThreadLifecycleEvents();
    wireProjectPageNavigationEvents();
    wireModalEvents();
    wireStandalonePwaDownloads();
    preview.wireEvents();
    wireShortcutEvents();
    wireProjectFormEvents();
    wireProjectSettingsEvents();
    wireThreadFormEvents();
    wireMemoryEvents();
    wireLibraryEvents();
    wireChangesEvents();
  }

  async function loadMeta({ showToast = true, suppressUserReset = false } = {}) {
    try {
      const meta = await apiJson("/api/meta");
      const prevUser = state.user;
      const prevSnapshotUser = state.bootSnapshotUser || readBootSnapshot()?.user || "";
      state.user = meta.user;
      state.catalog = meta.catalog;
      state.efforts = meta.efforts || {};
      if (!branchReviewTimerStarted) {
        branchReviewTimerStarted = true;
        setInterval(() => {
          if (!document.hidden && hasActiveBranchWorker(state.activeProjectId)) {
            scheduleProjectReviews(state.activeProjectId);
          }
        }, 12000);
      }
      state.approvalDecisions = meta.approval_decisions === true;
      if (!$("modal-project").classList.contains("hidden")) {
        renderProjectRuntimeFields(null);
      }
      $("user-label").textContent = meta.user || tr("conn.connected");
      metaLoaded = true;
      if (!suppressUserReset && hasBootUserMismatch(prevSnapshotUser || prevUser, meta.user)) {
        clearUserScopedCaches({ keepProjects: false });
      } else {
        if (state.activeProjectId) {
          scheduleProjectReviews(state.activeProjectId);
        }
        for (const pane of Object.values(conversationPanes)) {
          if (pane.activeThreadId) renderChatHeader(pane);
        }
        if (state.activeProjectId) renderSidebarThreads();
        if (!state.bootHydratedFromSnapshot && state.projects.length) {
          scheduleBootSnapshotSave();
        }
      }
      return { ok: true, user: meta.user };
    } catch (err) {
      if (showToast) toast(tr("error.metaFailed", { msg: err.message }));
      return { ok: false, user: "", error: err };
    }
  }

  function hydrateBootSnapshot() {
    const snapshot = readBootSnapshot();
    const decision = resolveBootSnapshotHydration(snapshot, {
      attentionProject: initialAttentionProject,
      hashThreadId: threadIdFromHash(),
      historyProjectId: history.state?.terraceProjectId || null,
      historyWorkerId: history.state?.terraceWorkerId,
      lastPidPref: readPreference("last_pid"),
      isDesktop: Boolean(desktopConversations?.matches),
    });
    if (decision.mode !== "full") {
      state.bootHydratedFromSnapshot = false;
      state.bootSnapshotUser = snapshot?.user || "";
      state.bootSnapshotProjectId = null;
      state.bootHydratedHadActiveWorker = false;
      state.bootHydratedImplicitWorkerId = null;
      return null;
    }

    const activeProject = snapshot.projects.find((p) => p.id === decision.projectId);
    if (!activeProject) return null;

    state.bootHydratedFromSnapshot = true;
    state.bootSnapshotUser = snapshot.user || "";
    state.bootSnapshotProjectId = decision.projectId;
    state.projects = snapshot.projects.map((p) => ({ ...p }));
    if (snapshot.catalog && !metaLoaded) {
      state.catalog = snapshot.catalog;
    }
    if (snapshot.user && !metaLoaded) {
      state.user = snapshot.user;
      const userEl = $("user-label");
      if (userEl) userEl.textContent = snapshot.user;
    }
    state.activeProjectId = decision.projectId;
    state.activeProject = { ...activeProject };
    state.activeProjectIsGit = Boolean(snapshot.activeProjectIsGit);
    state.threads = snapshot.threads.map((t) => {
      const thread = { ...t };
      thread[BOOT_CACHED_THREAD] = true;
      return thread;
    });

    syncProjectColorCache(state.projects);
    renderProjectPicker();
    renderProjectTokenSummary();

    const targetThread = state.threads.find((t) => t.id === decision.threadId);
    const coordThread = ownerCoordinator(targetThread, state.threads);
    state.bootHydratedHadActiveWorker = partitionWorkerThreads(state.threads, coordThread).active.length > 0;
    const { coordinator, worker } = conversationPanes;

    const mountCachedPane = (pane, tid) => {
      pane.activeThreadId = tid;
      pane.readVisit = { ready: false };
      pane.hiddenScroll = null;
      pane.pendingOlderAutoLoad = false;
      pane.lastRenderedSignature = "";
      pane.stickToBottom = true;
      clearMessageJump(pane);
      pane.messageSearch = null;
      const cached = readThreadCache(tid);
      pane.cachedMessages = cached?.messages ?? null;
      pane.cachedHasMore = Boolean(cached?.hasMore);
      pane.el("composer-input").value = readDraft(tid);
      setComposerPreview(pane, false);
      renderPendingAttachments(pane);
      renderComposerReplyBar(pane);
      resizeComposerInput(pane);
      renderComposerSlashMenu(pane);
      syncComposerSendReady(pane);
    };

    state.bootHydratedImplicitWorkerId = null;
    if (targetThread?.role === "worker") {
      focusedPaneName = "worker";
      if (coordThread) mountCachedPane(coordinator, coordThread.id);
      mountCachedPane(worker, targetThread.id);
    } else if (targetThread) {
      focusedPaneName = "coordinator";
      mountCachedPane(coordinator, targetThread.id);
      if (decision.workerId && desktopConversations?.matches) {
        mountCachedPane(worker, decision.workerId);
        if (!threadIdFromHash()) state.bootHydratedImplicitWorkerId = decision.workerId;
      }
    }

    layoutConversations();
    renderSidebarThreads();
    if (coordinator.activeThreadId) {
      renderChatHeader(coordinator);
      if (coordinator.cachedMessages !== null) {
        renderMessages(coordinator);
      } else {
        syncHistoryLoader(coordinator, { preserveScroll: false });
        const list = coordinator.el("message-list");
        if (list?.dataset) delete list.dataset.renderScope;
        list.innerHTML = `<div style="max-width:600px;margin:60px auto;text-align:center;color:var(--text-faint)">${escHtml(tr("thread.loadingConversation"))}</div>`;
      }
    }
    if (worker.activeThreadId) {
      renderChatHeader(worker);
      if (worker.cachedMessages !== null) {
        renderMessages(worker);
      } else {
        syncHistoryLoader(worker, { preserveScroll: false });
        const list = worker.el("message-list");
        if (list?.dataset) delete list.dataset.renderScope;
        list.innerHTML = `<div style="max-width:600px;margin:60px auto;text-align:center;color:var(--text-faint)">${escHtml(tr("thread.loadingConversation"))}</div>`;
      }
    }
    revealOpenSidebarThread(isThreadVisibleInPane(worker.activeThreadId) ? worker.activeThreadId : decision.threadId);
    return decision;
  }

  async function runInitialBootLoad() {
    if (bootLoadInFlight) return;
    bootLoadInFlight = true;
    const hydratedFromCache = state.bootHydratedFromSnapshot;
    const cachedSnapshotUser = state.bootSnapshotUser || readBootSnapshot()?.user || "";
    const bootLoadSeqStart = state.projectLoadSeq;
    const bootThreadsAtRequest = hydratedFromCache
      ? new Map(state.threads.map((thread) => [thread.id, thread]))
      : null;

    state.bootStatus = "loading";
    state.bootError = "";
    if (!hydratedFromCache) {
      renderProjectPicker();
      renderChatHeader(conversationPanes.coordinator);
    }

    const attentionProject = initialAttentionProject;
    const hashThreadId = threadIdFromHash();
    const historyProjectId = history.state?.terraceProjectId || null;
    const needsThreadLookup = Boolean(
      hashThreadId && !attentionProject && !historyProjectId &&
      !(hydratedFromCache && state.threads.some((t) => t.id === hashThreadId))
    );
    const speculativeProjectId = !needsThreadLookup
      ? (attentionProject || historyProjectId || readPreference("last_pid") || state.bootSnapshotProjectId || null)
      : null;

    // Parallelize independent boot network requests (no sequential /api/meta -> /api/projects -> ?summary=1 waterfall).
    const metaPromise = !metaLoaded
      ? loadMeta({ showToast: true, suppressUserReset: true })
      : Promise.resolve({ ok: true, user: state.user });
    const projectsPromise = refreshProjects({ deferSnapshotSave: true });
    const linkedThreadPromise = needsThreadLookup
      ? apiJson(`/api/threads/${hashThreadId}`).catch(() => null)
      : Promise.resolve(null);
    const speculativeSummaryPromise = speculativeProjectId
      ? apiJson(`/api/projects/${speculativeProjectId}?summary=1`)
          .then((res) => ({ ok: true, res }))
          .catch((err) => ({ ok: false, err }))
      : null;
    const speculativeRecentsPromise = speculativeProjectId
      ? apiJson(`/api/threads/recent?limit=15&exclude_project_id=${encodeURIComponent(speculativeProjectId)}`)
          .then((res) => ({ ok: true, res }))
          .catch(() => ({ ok: false }))
      : null;

    try {
      const [metaResult, projectsResult, linkedResult] = await Promise.allSettled([
        metaPromise,
        projectsPromise,
        linkedThreadPromise,
      ]);

      const metaOutcome = metaResult.status === "fulfilled" ? metaResult.value : { ok: false, user: "" };
      const userMismatched = Boolean(
        metaOutcome?.ok && hasBootUserMismatch(cachedSnapshotUser, metaOutcome.user)
      );
      if (userMismatched) {
        clearUserScopedCaches({ keepProjects: projectsResult.status === "fulfilled" });
      }

      if (projectsResult.status === "rejected") {
        throw projectsResult.reason;
      }

      // Respect manual project switch if the user already navigated to another project while boot was in flight.
      const navProjectId = displayProjectId();
      if (!userMismatched && state.projectLoadSeq !== bootLoadSeqStart &&
          (state.projectTransition || (navProjectId && navProjectId !== state.bootSnapshotProjectId))) {
        refreshRecentThreads().catch(() => {});
        state.bootHydratedFromSnapshot = false;
        state.bootNeedsResync = false;
        state.bootStatus = "ready";
        state.bootError = "";
        syncConnectionDot();
        persistBootSnapshot();
        return;
      }

      const linked = linkedResult.status === "fulfilled" ? linkedResult.value : null;
      const preferred = userMismatched
        ? (attentionProject || linked?.thread?.project_id || null)
        : (attentionProject || linked?.thread?.project_id || historyProjectId || readPreference("last_pid"));
      const target = state.projects.find((p) => p.id === preferred) || state.projects[0];

      if (target) {
        const canReuseSpeculative = Boolean(
          !userMismatched &&
          speculativeSummaryPromise &&
          speculativeProjectId === target.id
        );
        const canReuseSpeculativeRecents = Boolean(
          !userMismatched &&
          speculativeRecentsPromise &&
          speculativeProjectId === target.id
        );
        const canRevalidateInPlace = Boolean(
          !userMismatched &&
          hydratedFromCache &&
          state.activeProjectId === target.id
        );

        if (hydratedFromCache && !userMismatched && state.activeProjectId && state.activeProjectId !== target.id) {
          clearStaleHydratedProject(state.activeProjectId);
        }

        const bootRecentsSeq = ++state.recentThreadsSeq;
        const bootRecentsPromise = canReuseSpeculativeRecents
          ? speculativeRecentsPromise
          : apiJson(`/api/threads/recent?limit=15&exclude_project_id=${encodeURIComponent(target.id)}`)
              .then((res) => ({ ok: true, res }))
              .catch(() => ({ ok: false }));

        const [, recentsOutcome] = await Promise.all([
          loadProject(target.id, !canRevalidateInPlace, {
            question: Boolean(attentionProject),
            restoreLast: "thread",
            prefetchedSummary: canReuseSpeculative ? speculativeSummaryPromise : null,
            bootRevalidate: canRevalidateInPlace,
            bootThreadsAtRequest: canRevalidateInPlace ? bootThreadsAtRequest : null,
            skipRecentRefresh: true,
            skipBootSnapshot: true,
          }),
          bootRecentsPromise,
        ]);
        if (recentsOutcome?.ok && bootRecentsSeq === state.recentThreadsSeq && state.activeProjectId === target.id) {
          state.recentThreads = Array.isArray(recentsOutcome.res?.threads) ? recentsOutcome.res.threads : [];
          state.recentThreadsProjectId = target.id;
          renderRecentThreads();
        }
        initialAttentionProject = null;
        state.bootHydratedFromSnapshot = false;
        state.bootNeedsResync = false;
        state.bootStatus = "ready";
        state.bootError = "";
        syncConnectionDot();
        persistBootSnapshot();
      } else {
        state.recentThreads = [];
        state.recentThreadsProjectId = null;
        if (hydratedFromCache && !userMismatched && state.activeProjectId) {
          clearStaleHydratedProject(state.activeProjectId);
        }
        clearBootSnapshot();
        writePreference("last_pid", null);
        if (threadIdFromHash()) {
          history.replaceState(
            { ...history.state, terraceProjectId: null, terraceWorkerId: null },
            "",
            `${location.pathname}${location.search}`
          );
        }
        initialAttentionProject = null;
        state.bootHydratedFromSnapshot = false;
        state.bootNeedsResync = false;
        state.bootStatus = "ready";
        state.bootError = "";
        syncConnectionDot();
        applyActiveProjectAccent(null);
        layoutConversations();
        renderProjectPicker();
        renderSidebarThreads();
        renderChatHeader(conversationPanes.coordinator);
      }
      schedulePinnedProjectPrefetch();
    } catch (err) {
      if (!state.activeProject) {
        state.bootHydratedFromSnapshot = false;
        state.bootStatus = "error";
        state.bootError = err?.message || "";
        renderProjectPicker();
        renderChatHeader(conversationPanes.coordinator);
      } else {
        state.bootNeedsResync = true;
        state.wsNeedsSnapshot = true;
        state.bootStatus = "ready";
        state.bootError = "";
        syncConnectionDot();
        toast(tr("boot.revalidateFailedToast", { msg: err?.message || tr("boot.loadFailedShort") }));
      }
    } finally {
      bootLoadInFlight = false;
      if (state.bootStatus === "error") {
        renderBootState(conversationPanes.coordinator, "error");
      }
    }
  }

  async function boot() {
    wireEvents();
    // A traversal with a different fragment fires popstate followed by
    // hashchange. Start synchronously on the first event and handle it once.
    let traversedURL;
    const syncThreadLocation = (event) => {
      if (event.type === "hashchange" && event.newURL === traversedURL) {
        traversedURL = null;
        return;
      }
      traversedURL = event.type === "popstate" ? location.href : null;
      if (!threadIdFromHash()) {
        const projectId = history.state?.terraceProjectId;
        if (projectId && projectId !== state.activeProjectId) {
          void loadProject(projectId, true, { restoreLast: "panes" }).catch(err => toast(tr("error.failed", { msg: err.message })));
        } else if (state.projectTransition?.restore) {
          void state.projectTransition.restore();
        } else if (!projectId && state.activeProjectId) {
          history.replaceState({ ...history.state, terraceProjectId: state.activeProjectId,
            terraceWorkerId: conversationPanes.worker.activeThreadId }, "", location.href);
        }
        return;
      }
      const navigation = ++state.projectLoadSeq;
      void openThreadLocation(navigation).catch((err) => toast(tr("error.failed", { msg: err.message })));
    };
    window.addEventListener("popstate", syncThreadLocation);
    window.addEventListener("hashchange", syncThreadLocation);
    window.addEventListener("pagehide", flushBootSnapshotSave);
    const url = new URL(window.location.href);
    initialAttentionProject = url.searchParams.get("project");
    if (initialAttentionProject) {
      url.searchParams.delete("project");
      history.replaceState(history.state, "", url);
    }
    hydrateBootSnapshot();
    connectWs();
    await runInitialBootLoad();
  }

  const channelPlan = window.createChannelPlan({
    tr, apiJson, escHtml, hashText, refreshProjectChannels, viewingChannels,
    threadName: (id) => {
      const thread = state.threads.find((item) => item.id === id);
      return thread ? displayThreadTitle(thread) : "";
    },
    projectName: (id) => state.projects.find((item) => item.id === id)?.name || id,
  });
  const usage = window.createTerraceUsage({ tr, i18n, apiJson, openModal });
  const preview = window.createTerracePreview({
    tr, apiJson, API, openModal, closeModal, closeAllHeaderMenus,
    getContext: () => ({
      projectId: state.activeProjectId,
      threadId: state.activeThreadId,
      pickerThreadId: state.projectPageOpen ? coordinatorThread()?.id || state.activeThreadId : state.activeThreadId,
      workspace: state.activeProject?.workspace_path,
    }),
    getFileTriggers: () => [...new Set([focusedPane(), conversationPanes.worker, conversationPanes.coordinator])]
      .filter(Boolean).map((pane) => pane.el("btn-open-file")).filter(Boolean),
    fmtBytes, workspaceBasename, renderMarkdown, getThreadLookup, bindMessageActions, downloadLink,
    invalidateDocPreviewCache, toast, escPathAttribute, CHEVRON_SVG, FILE_SVG,
  });

  boot();
})();
