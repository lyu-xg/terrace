
  const BASE = window.location.pathname.replace(/\/[^/]*$/, "");
  const API = (path) => `${BASE}${path}`;

  const state = {
    user: "",
    catalog: { drivers: [], defaults: {} },
    defaultUnavailable: {},
    efforts: {},
    projects: [],
    svp: null,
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
    notesPaneOpen: false,
    recentThreads: [],
    recentThreadsProjectId: null,
    recentThreadsSeq: 0,
    ws: null,
    wsSessionEpoch: 0,
    wsSessionReady: false,
    cacheReads: new Map(),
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
    // Chat mode: a parallel top-level mode with its own thread list. Chat threads never enter state.threads.
    appMode: "projects",
    chat: {
      threads: [],
      loaded: false,
      loadError: false,
      activeId: "",
      query: "",
      results: null,
      capabilities: {},
      deferredBoot: false,
      projectStale: false,
      deleteId: "",
      promoteId: "",
      memo: null,
      ws: null,
      wsEpoch: "",
      wsSeq: 0,
      wsRetryMs: 1000,
      wsTimer: null,
      wsPingTimer: null,
      wsPongTimer: null,
      wsEverOpened: false,
    },
  };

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
  const WORK_ORB_SVG = `<svg class="work-orb-svg" viewBox="0 0 24 24" aria-hidden="true"><g class="work-orb-goo"><circle class="work-orb-dot work-orb-dot-a" cx="12" cy="12" r="4.3"></circle><circle class="work-orb-dot work-orb-dot-b" cx="12" cy="12" r="3.4"></circle></g></svg>`;
  const workTraceUserChoice = new Map();
  const openWorkToolGroups = new Map();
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
  const focusedPane = () => conversationPanes[shared.focusedPaneName];
  const paneForThread = (id) => id && Object.values(conversationPanes).find((pane) => pane.activeThreadId === id);
  const hasSplitView = () => state.appMode !== "chat" && Boolean((conversationPanes.worker?.activeThreadId || conversationPanes.worker?.comparisonId) && desktopConversations?.matches);
  const isChatMode = () => state.appMode === "chat";
  const isChatThread = (thread) => thread?.kind === "chat";
  const isChatThreadId = (id) => typeof id === "string" && id.startsWith("chat_");
  // A thread lives in exactly one list: the open project's, or the chat list. Chat threads never enter state.threads.
  const findThread = (id) => state.threads.find((t) => t.id === id) || state.chat.threads.find((t) => t.id === id) || null;
  function storeThread(next) {
    for (const list of [state.threads, state.chat.threads]) {
      const index = list.findIndex((t) => t.id === next?.id);
      if (index >= 0) {
        list[index] = next;
        return true;
      }
    }
    return false;
  }
  // Chat threads use /api/chats; /api/threads and /api/projects refuse chat ids.
  const threadApiPath = (id, suffix = "") => `${isChatThreadId(id) ? "/api/chats/" : "/api/threads/"}${id}${suffix}`;
  const uploadScope = (threadId, projectId = state.activeProjectId) =>
    isChatThreadId(threadId) ? `/api/chats/${threadId}/uploads` : `/api/projects/${projectId}/uploads`;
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
  const DOC_PREVIEW_LINE_ANCHOR = /#L?[0-9]+(?:-L?[0-9]+)?$/i;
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
  const VIDEO_MIME = new Set(["video/mp4", "video/quicktime", "video/webm", "video/ogg"]);
  const SAFE_IMAGE_MIME = new Set(["image/png", "image/jpeg", "image/webp", "image/gif", "image/avif"]);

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

  function hasLibraryFile(item) {
    return ["upload", "file", "artifact", "evidence"].includes(item?.kind);
  }

  function isLibraryImageItem(item) {
    if (!hasLibraryFile(item)) return false;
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

  // Written from more than one module. ES module imports are read-only, so these
  // former top-level lets live on one object.
  const shared = {
    focusedPaneName: "coordinator",
    projectPageOpenSeq: 0,
    projectPageOpenPending: false,
    projectPageReturnFocus: null,
    diffTargetThreadId: null,
    diffReturnFocus: null,
    projectModalColor: "",
    compactModalState: null,
    resetModalState: null,
    ppPinEdited: false,
    // Below the three-pane width, notes and the worker share the right side; this says which one came forward last.
    notesFront: true,
    notesFrontProject: null,
  };

export {
  isChatMode, isChatThread, isChatThreadId, findThread, storeThread, threadApiPath, uploadScope,
  API, state, $, escHtml, i18n, tr, CHEVRON_SVG, FILE_SVG, VIDEO_SVG, CHECK_SVG, REOPEN_SVG, CLOSE_SVG,
  DOWNLOAD_SVG, WORKTREE_SVG, WORKSPACE_SVG, ALERT_TRIANGLE_SVG, COPY_SVG, REPLY_SVG, MORE_SVG,
  QUOTE_ARC_RIGHT_SVG, QUOTE_ARC_LEFT_SVG, MARK_UNREAD_SVG, HISTORY_UP_SVG, HISTORY_SPINNER_SVG,
  OLDER_LOAD_THRESHOLD_PX, OLDER_MESSAGES_PAGE_LIMIT, localReplyToByMsgId, localReplyToByQueueId,
  recentDequeuedRepliesByThread, postSendSyncTimers, WS_DEFAULT_PING_INTERVAL_MS, WS_DEFAULT_PONG_TIMEOUT_MS,
  WS_DEFAULT_POST_SEND_SYNC_MS, WS_DEFAULT_RETRY_BASE_MS, WS_DEFAULT_RETRY_MAX_MS, wsTiming,
  DISPATCH_BRANCH_SVG, DISPATCH_THREAD_SVG, TOOL_TERMINAL_SVG, TOOL_WEB_SVG, TOOL_FILE_SVG, TOOL_EDIT_SVG,
  TOOL_SEARCH_SVG, TOOL_WORKER_SVG, TOOL_GENERIC_SVG, WORK_ORB_SVG, workTraceUserChoice, openWorkToolGroups, STATUS_RANK,
  CACHE_PREFIX, CACHE_MAX_THREADS, CACHE_MAX_MESSAGES, CACHE_MAX_BYTES, CACHE_TOOL_MAX_BYTES,
  BOOT_SNAPSHOT_KEY, BOOT_SNAPSHOT_VERSION, BOOT_SNAPSHOT_MAX_BYTES, BOOT_SNAPSHOT_MAX_AGE_MS,
  BOOT_SNAPSHOT_WRITE_DEBOUNCE_MS, BOOT_SNAPSHOT_SAFE_STATUSES, LIVE_DELTA_ONLY, LIVE_REPLACEMENT,
  SUMMARY_REVALIDATED, BOOT_CACHED_THREAD, liveContentSizes, toolCallsByThread, desktopConversations,
  conversationPanes, focusedPane, paneForThread, hasSplitView, isPaneVisible, isThreadVisibleInPane,
  THREAD_ID_PATTERN, THREAD_ID, THREAD_LINK_TARGET, MARKDOWN_LABEL_CHAR, MARKDOWN_IMAGE_TARGET, IMAGE_EXT,
  VIDEO_EXT, DOC_PREVIEW_EXT, DOC_PREVIEW_LINE_ANCHOR, DOC_PREVIEW_MAX_CARDS, DOC_PREVIEW_CACHE_MAX,
  DOC_PREVIEW_FALLBACK_TTL_MS, docPreviewCache, MARKDOWN_CACHE_MAX, MARKDOWN_CACHE_MAX_CHARS,
  markdownHtmlCache, threadLookupSigCache, projectSnapshotCache, projectSnapshotInFlight,
  PINNED_PREFETCH_MAX, PINNED_PREFETCH_DELAY_MS, isVideoAttachment, isPreviewableImageFile,
  hasLibraryFile, isLibraryImageItem, createPreviewObjectUrl, revokeObjectUrlSafely, extractHttpErrorMessage,
  libraryInlineImageUrls, bindLibraryImageFallback, diffReviewDrafts, isDiffModalOpen,
  CONTEXT_RING_CIRCUMFERENCE, EFFORT_ORDER, EFFORT_LABEL_KEYS, workerDiffStats, workerDiffStatTimers,
  workerDiffStatSeq, dismissedGitBars, shared,
};
