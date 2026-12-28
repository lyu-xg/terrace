import {
  state, CACHE_PREFIX, CACHE_MAX_THREADS, CACHE_MAX_MESSAGES, CACHE_MAX_BYTES, CACHE_TOOL_MAX_BYTES,
  BOOT_SNAPSHOT_KEY, BOOT_SNAPSHOT_VERSION, BOOT_SNAPSHOT_MAX_BYTES, BOOT_SNAPSHOT_MAX_AGE_MS,
  BOOT_SNAPSHOT_WRITE_DEBOUNCE_MS, BOOT_SNAPSHOT_SAFE_STATUSES, conversationPanes, paneForThread,
  hasSplitView, projectSnapshotCache, projectSnapshotInFlight, revokeObjectUrlSafely,
} from "./state.js";
import { layoutConversations } from "./panes.js";
import { defaultCoordinator, ownerCoordinator } from "./thread-status.js";
import {
  PROJECT_COLORS_STORAGE_KEY, writeStoredProjectColor, applyActiveProjectAccent, renderProjectPicker,
} from "./projects.js";
import { renderSidebarThreads } from "./sidebar-threads.js";
import { renderChatHeader } from "./chat-header.js";
import { clearProjectThreadPreferences, resetProjectSwitchUi } from "./data.js";
import { forgetThread } from "./navigation.js";
import { renderPendingAttachments } from "./send.js";
import { metaLoaded } from "./boot.js";

  let bootSnapshotSaveTimer = null;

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
    if (state.appMode === "chat" || state.bootHydratedFromSnapshot) return false;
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
    if (state.appMode === "chat" || state.bootHydratedFromSnapshot) return;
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
    writeLocal("terrace_last_chat_id", null);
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
    state.svp = keepProjects && state.svp
      ? { project_id: state.svp.project_id, thread_id: state.svp.thread_id } : null;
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
    state.cacheReads.clear();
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

export {
  readLocal, writeLocal, readPreference, writePreference, readDraft, clearSubmittedDraftStorage,
  releaseStoredDraft, saveDraft, readDraftAttachments, readPendingUploads, syncUploadsInFlightCount,
  reconcileComposerSlotOrder, cleanupPendingUploadsForThread, saveDraftAttachments, readThreadCache,
  sanitizeCachedThreadMessages, cacheThreadMessages, readBootSnapshot, hasBootUserMismatch, resolveBootSnapshotHydration,
  clearBootSnapshot, persistBootSnapshot, scheduleBootSnapshotSave, flushBootSnapshotSave,
  clearUserScopedCaches, clearStaleHydratedProject,
};
