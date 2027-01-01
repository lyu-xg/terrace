import { retainPendingAnchor } from "./choices.js";
import { ensureProjectsMode } from "./chat-mode.js";
import { refreshComparisons } from "./compare.js";
import {
  state, $, tr, findThread, LIVE_DELTA_ONLY, LIVE_REPLACEMENT, SUMMARY_REVALIDATED, BOOT_CACHED_THREAD, liveContentSizes,
  desktopConversations, conversationPanes, paneForThread, projectSnapshotCache, projectSnapshotInFlight,
  PINNED_PREFETCH_MAX, PINNED_PREFETCH_DELAY_MS, THREAD_ID, isDiffModalOpen, shared,
} from "./state.js";
import { beginCacheRead, currentCacheRead, finishCacheRead, isFresh } from "./freshness.js";
import { setWorkerThreadsOpen, layoutConversations } from "./panes.js";
import { isThreadRunning, needsUserInput, ownerCoordinator, defaultCoordinator } from "./thread-status.js";
import { toast } from "./markdown.js";
import {
  readLocal, writeLocal, readPreference, writePreference, clearBootSnapshot, persistBootSnapshot,
  scheduleBootSnapshotSave, sanitizeCachedThreadMessages, clearStaleHydratedProject,
} from "./storage.js";
import { apiJson } from "./format.js";
import { renderLoadStatus } from "./loading.js";
import {
  projectPicker, pinnedProjects, syncProjectColorCache, syncProjectColorCacheEntry, acceptProjectPickerSettings,
  preserveNewerProjectPickerSettings, renderProjectPicker, notifyPendingRequest,
} from "./projects.js";
import { sidebarWorkerActivity } from "./sidebar.js";
import { scheduleProjectReviews } from "./branch-review.js";
import {
  partitionWorkerThreads, renderSidebarThreads, scheduleRecentThreadsRefresh,
  getActiveThread,
} from "./sidebar-threads.js";
import { renderProjectTokenSummary, renderChatHeader } from "./chat-header.js";
import { closeBlockMoreMenu } from "./message-blocks.js";
import { closeSelectionToolbar } from "./message-selection.js";
import { hideDispatchPlanPopover } from "./dispatch.js";
import { syncThreadRefLinks } from "./message-element.js";
import {
  ensureProjectPageTabData, renderMemory, renderLibrary,
} from "./project-page.js";
import {
  threadIdFromHash, conversationHistoryKey, conversationHistoryPosition, writeThreadLocation,
  resetConversation, closeWorkerConversation, selectThread, sidebarThreadKey, hydratePane, installPrefetchedThread, forgetThread,
} from "./navigation.js";
import { closeModal } from "./modals.js";
import { loadProjectPageSettings } from "./project-settings.js";
import { coordinatorThread } from "./shell.js";
import { bootLoadInFlight } from "./boot.js";

  let pinnedPrefetchTimer = null;
  let pinnedPrefetchIdleId = null;

  // -------------------------------------------------------------------------
  // Data Loading
  // -------------------------------------------------------------------------
  // A single turn can emit message, read and thread events together. Use the
  // server total even for projects whose threads have never been loaded.
  let projectCountsTimer = null;
  function scheduleProjectCountsRefresh(type) {
    if (!["thread.created", "thread.updated", "thread.deleted", "thread.read",
          "message.created", "message.done"].includes(type) || projectCountsTimer !== null) return;
    projectCountsTimer = setTimeout(() => {
      projectCountsTimer = null;
      refreshProjects().catch(() => {});
    }, 80);
  }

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
    updateSvp(res.svp);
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

  function updateSvp(target) {
    const previous = state.svp;
    const next = target?.thread_id && state.projects.some(p => p.id === target.project_id) ? target : null;
    if (previous?.thread_id === next?.thread_id && previous?.project_id === next?.project_id) return;
    state.svp = next;
    if (next && state.bootStatus === "ready") schedulePinnedProjectPrefetch();
    if (!previous) return;

    const pid = previous.project_id;
    projectSnapshotInFlight.delete(pid);
    projectSnapshotCache.delete(pid);
    if ((state.pendingProjectId || state.activeProjectId) !== pid || state.projects.some(p => p.id === pid)) return;

    // An access change may race both the summary and the open transcript.
    state.projectLoadSeq++;
    state.projectRevalidateSeq++;
    clearStaleHydratedProject(pid);
    clearBootSnapshot();
    if (state.projects.length) {
      void loadProject(state.projects[0].id, true, { restoreLast: "panes" });
    } else {
      layoutConversations();
      renderSidebarThreads();
      renderChatHeader(conversationPanes.coordinator);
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
    return (active.find(needsUserInput) || active.find(t => t.driver || !t.pin_runtime))?.id || null;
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

  function cacheProjectSnapshot(projectId, res, read) {
    if (!projectId || !res?.project) return;
    res.threads?.forEach(retainPendingAnchor);
    const snap = cloneProjectSnapshot(res);
    finishCacheRead(read, snap);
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
      freshEpoch: existing?.freshEpoch,
      dirty: existing?.dirty,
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

  function prefetchSvpConversation(svp) {
    // Scope the preview to this designation. A speculative GET must not start
    // a read visit, persist messages or touch the user's active panes.
    const request = apiJson(`/api/threads/${svp.thread_id}`, { priority: "low" })
      .then(res => {
        if (state.svp !== svp || svp.inFlight !== request ||
            res.thread?.id !== svp.thread_id || res.thread.project_id !== svp.project_id) return;
        svp.preview = { messages: sanitizeCachedThreadMessages(res.messages), hasMore: res.has_more };
      })
      .catch(() => null)
      .finally(() => {
        if (svp.inFlight === request) delete svp.inFlight;
      });
    svp.inFlight = request;
  }

  async function prefetchPinnedSummary(pid) {
    const read = beginCacheRead(pid);
    const promise = apiJson(`/api/projects/${pid}?summary=1`, { priority: "low" }).catch(() => null);
    projectSnapshotInFlight.set(pid, promise);
    try {
      const res = await promise;
      if (res?.project?.id === pid && currentCacheRead(read) && projectSnapshotInFlight.get(pid) === promise &&
          state.projects.some(p => p.id === pid) && !projectSnapshotCache.has(pid)) {
        cacheProjectSnapshot(pid, res, read);
      }
    } finally {
      finishCacheRead(read);
      if (projectSnapshotInFlight.get(pid) === promise) projectSnapshotInFlight.delete(pid);
    }
  }

  async function prefetchPinnedProjects() {
    if (state.appMode === "chat" || document.hidden) return;
    const svp = state.svp;
    if (svp && !svp.preview && !svp.inFlight && !state.loadedThreads.has(svp.thread_id) &&
        svp.project_id !== state.pendingProjectId && conversationPanes.coordinator.activeThreadId !== svp.thread_id) {
      prefetchSvpConversation(svp);
    }
    const targets = pinnedProjects()
      .filter(p => p.id !== state.activeProjectId && p.id !== state.pendingProjectId)
      .slice(0, PINNED_PREFETCH_MAX);
    for (const project of targets) {
      if (document.hidden || svp !== state.svp) break;
      const pid = project.id;
      if (pid === state.activeProjectId || pid === state.pendingProjectId || projectSnapshotInFlight.has(pid)) continue;
      if (!projectSnapshotCache.has(pid)) await prefetchPinnedSummary(pid);
      if (document.hidden || svp !== state.svp || pid === svp?.project_id ||
          pid === state.activeProjectId || pid === state.pendingProjectId) continue;
      const snapshot = projectSnapshotCache.get(pid);
      if (!isFresh(snapshot)) continue;
      const last = readPreference(`last_tid_${pid}`);
      const saved = snapshot.threads.find(t => t.id === last && t.status !== "resolved");
      const target = saved ? ownerCoordinator(saved, snapshot.threads) : defaultCoordinator(snapshot.threads);
      if (!target || isThreadRunning(target) || state.loadedThreads.has(target.id) ||
          state.messagesByThread[target.id] || state.cacheReads.has(target.id)) continue;
      const threadRead = beginCacheRead(target.id);
      try {
        const res = await apiJson(`/api/threads/${target.id}`, { priority: "low" });
        if (document.hidden || svp !== state.svp || pid === state.activeProjectId || pid === state.pendingProjectId ||
            projectSnapshotCache.get(pid) !== snapshot || !isFresh(snapshot) || !currentCacheRead(threadRead) ||
            state.loadedThreads.has(target.id) || state.messagesByThread[target.id] ||
            res.thread?.id !== target.id || res.thread.project_id !== pid || isThreadRunning(res.thread) ||
            res.messages?.some(m => m.status === "streaming")) continue;
        target.brief = res.thread.brief;
        installPrefetchedThread(res, threadRead);
      } catch {
        // The foreground read owns any visible error or retry.
      } finally {
        finishCacheRead(threadRead);
      }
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
      project.coordinator_fallback, project.worker_fallback,
      project.custom_instructions, project.check_cmd, project.updated_at,
      Boolean(isGit),
    ]);
  }

  function resetProjectSwitchUi() {
    state.projectVisit++;
    // A new visit also invalidates snapshot feedback outside a transition.
    setProjectTransition(null);
    state.pendingProjectId = null;
    state.workerMaximized = false;
    setWorkerThreadsOpen(false);
    for (const pane of Object.values(conversationPanes)) resetConversation(pane);
    shared.focusedPaneName = "coordinator";
    sidebarWorkerActivity.clear();
    $("memory-search").value = "";
    $("library-search").value = "";
    $("memory-form").classList.add("hidden");
    $("note-form").classList.add("hidden");
    if (isDiffModalOpen()) closeModal("modal-diff");
    if (shared.compactModalState) closeModal("modal-compact-session");
    if (shared.resetModalState) closeModal("modal-reset-session");
  }

  function setProjectTransition(transition, phase = "") {
    if (transition !== state.projectTransition) {
      state.projectTransition?.finish();
      if (transition) transition.finished = new Promise(resolve => { transition.finish = resolve; });
    }
    state.projectTransition = transition;
    if (transition && phase !== "loading") delete transition.updates;
    if (phase === "error") {
      $("worker-list").style.removeProperty("min-height");
      if (!state.activeProjectId && state.projectPageOpen) closeModal("project-page");
      transition.failed = true;
      transition.finish();
    }
    if (transition) transition.phase = phase;
    $("app").toggleAttribute("data-project-placeholder", Boolean(transition && !state.activeProjectId));
    renderLoadStatus();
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
    closeSelectionToolbar();
    hideDispatchPlanPopover();
    // Keep the scroll range while the outgoing rows are replaced by a short skeleton.
    const scroll = $("sidebar").querySelector(".sidebar-scroll");
    if (scroll.scrollTop > 0) {
      $("worker-list").style.minHeight = `${scroll.scrollTop + scroll.clientHeight}px`;
    }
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
    setProjectTransition(transition, isFresh(projectSnapshotCache.get(projectId)) ? "" : "loading");
    layoutConversations();
    renderProjectPicker();
    renderSidebarThreads();
    renderChatHeader(conversationPanes.coordinator);
    return transition;
  }

  async function loadProject(projectId, resetActiveThread = true, options = {}) {
    if (!projectId) return;
    if (resetActiveThread && state.appMode === "chat") ensureProjectsMode();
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
    } else if (state.projectTransition || options.pushHistory || options.threadId) {
      transition = { retry };
      setProjectTransition(transition, "refreshing");
    }
    try {
      await loadProjectData(projectId, resetActiveThread, options);
      if (state.activeProjectId === projectId) void refreshComparisons(projectId);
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
    deferCachedView = false,
    refresh = false,
  } = {}) {
    if (!projectId) return;
    const loadSeq = ++state.projectLoadSeq;
    const revalidateSeq = ++state.projectRevalidateSeq;
    const refreshing = state.activeProjectId === projectId;
    const selectingSvp = state.svp?.project_id === projectId && state.svp.thread_id === threadId;
    const revealThread = !selectingSvp;
    let cachedSnapshot = !refreshing ? projectSnapshotCache.get(projectId) : null;
    // The pinned SVP may have changed while its project was inactive. Use
    // completed reads for first paint only, even when switching within it.
    if (selectingSvp) {
      projectSnapshotInFlight.delete(projectId);
      if (refreshing && !bootRevalidate) {
        cachedSnapshot = { project: state.activeProject, threads: state.threads, is_git: state.activeProjectIsGit };
      }
    }
    const lastThreadId = restoreLast && readPreference(`last_tid_${projectId}`);
    const forceRead = refresh || !resetActiveThread || refreshing || bootRevalidate || selectingSvp;

    if (cachedSnapshot) {
      // Give the settings dialog a frame before rebuilding a cached conversation.
      if (deferCachedView && !document.hidden) {
        await new Promise(resolve => requestAnimationFrame(() => setTimeout(resolve, 0)));
        if (loadSeq !== state.projectLoadSeq) return;
      }
      state.pendingProjectId = null;
      const cachedThreads = cachedSnapshot.threads.map((t) => retainPendingAnchor({ ...t }));
      const liveProjectMeta = state.projects.find((p) => p.id === projectId);
      const initialProject = liveProjectMeta && String(liveProjectMeta.updated_at || "") >= String(cachedSnapshot.project.updated_at || "")
        ? { ...cachedSnapshot.project, ...liveProjectMeta }
        : { ...cachedSnapshot.project };
      const cachedMetaSig = projectMetadataSignature(initialProject, cachedSnapshot.is_git);

      state.activeProjectId = projectId;
      state.activeProject = initialProject;
      state.activeProjectIsGit = Boolean(cachedSnapshot.is_git);
      state.threads = cachedThreads;
      const reuseSummary = !forceRead && isFresh(cachedSnapshot) &&
        (!threadId || cachedThreads.some(t => t.id === threadId)) &&
        (!lastThreadId || cachedThreads.some(t => t.id === lastThreadId));
      if (state.projectTransition) setProjectTransition(state.projectTransition, reuseSummary ? "" : "refreshing");
      if (state.memoryProjectId !== projectId) {
        state.memory = [];
        state.memoryProjectId = null;
      }
      if (state.libraryProjectId !== projectId) {
        state.library = [];
        state.libraryProjectId = null;
      }
      writePreference("last_pid", projectId);

      const threadsAtRequest = reuseSummary ? null : new Map(state.threads.map((thread) => [thread.id, thread]));
      const activityAtRequest = reuseSummary ? null : new Map(sidebarWorkerActivity);
      const summaryRead = reuseSummary ? null : beginCacheRead(projectId);
      const summaryPromise = reuseSummary ? null : apiJson(`/api/projects/${projectId}?summary=1`);

      scheduleProjectReviews(projectId);
      cachedThreads.forEach(notifyPendingRequest);
      syncThreadRefLinks();
      renderProjectPicker();
      renderProjectTokenSummary();
      const keepProjectPage = state.projectPageOpen && !question && !threadId;
      if (keepProjectPage) ensureProjectPageTabData(state.projectPageTab);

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
        ? resolveDesktopWorkerId(projectId, { hashThread: explicitThread || hashThread, refreshing, target, historyWorkerId })
        : null;
      const implicitWorkerId = !threadId && !hashThread
        ? (target?.role === "worker" ? target.id : initialRestoredWorkerId)
        : null;
      let selectPromise = Promise.resolve();
      if (target) {
        selectPromise = selectThread(target.id, {
          question: question || (Boolean(explicitThread) && !messageId && needsUserInput(explicitThread)),
          revealSidebar: revealThread && Boolean(explicitThread),
          messageId: explicitThread ? messageId : "",
          pushHistory,
          refresh: forceRead,
          allowCached: reuseSummary,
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
      if (reuseSummary) return selectPromise;

      let res;
      try {
        res = await summaryPromise;
      } catch (err) {
        finishCacheRead(summaryRead);
        await selectPromise.catch(() => {});
        if (revalidateSeq === state.projectRevalidateSeq && state.activeProjectId === projectId) {
          throw err;
        }
        return;
      }
      if (revalidateSeq !== state.projectRevalidateSeq || state.activeProjectId !== projectId) {
        finishCacheRead(summaryRead);
        await selectPromise.catch(() => {});
        return;
      }

      cacheProjectSnapshot(projectId, res, summaryRead);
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
      if (state.projectPageOpen && state.projectPageTab === "settings" && nextMetaSig !== cachedMetaSig) {
        void loadProjectPageSettings();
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
            revealSidebar: revealThread && Boolean(nextExplicit),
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
          (shared.focusedPaneName === "coordinator" || (target?.role === "worker" && loadSeq === state.projectLoadSeq));
        if (!implicitWorkerResolved && openWorker && shared.focusedPaneName === "worker" && ownerCoordinator(openWorker, state.threads)?.id !== coordId) {
          await selectThread(workerId, { revealSidebar: false });
        } else if (!workerStillExists || implicitWorkerResolved) {
          if (implicitWorkerResolved) clearProjectWorkerPreference(projectId, workerId);
          const fallbackWorkerId = resolveDesktopWorkerId(projectId, { hashThread: null, refreshing: false, target: coordinatorThread() });
          if (fallbackWorkerId) {
            rememberWorker(projectId, state.threads.find((t) => t.id === fallbackWorkerId));
            const workerLoad = hydratePane(conversationPanes.worker, fallbackWorkerId);
            if (state.activeThreadId) writeThreadLocation(state.activeThreadId, false);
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
    if (!refreshing && state.pendingProjectId !== projectId) {
      state.pendingProjectId = projectId;
      renderProjectPicker();
    }
    // The picker clears the outgoing hash before reaching this point. Treat
    // a remembered ID only as a hint until the summary resolves the target.
    const candidate = threadId || threadIdFromHash() || lastThreadId;
    const speculative = !forceRead && !messageId && state.projectTransition && THREAD_ID.test(candidate)
      ? {
          id: candidate,
          read: beginCacheRead(candidate),
          promise: apiJson(`/api/threads/${candidate}`).catch(() => null),
        }
      : null;
    let res;
    let summaryRead;
    try {
      if (prefetchedSummary) {
        const prefetched = await prefetchedSummary;
        if (prefetched?.ok && prefetched.res) {
          res = prefetched.res;
          summaryRead = prefetched.read;
        }
      }
      if (!res) {
        summaryRead = beginCacheRead(projectId);
        res = await apiJson(`/api/projects/${projectId}?summary=1`);
      }
    } catch (err) {
      finishCacheRead(summaryRead);
      finishCacheRead(speculative?.read);
      if (loadSeq !== state.projectLoadSeq) return;
      if (!state.projectTransition) {
        state.pendingProjectId = null;
        renderProjectPicker();
      }
      throw err;
    }
    if (loadSeq !== state.projectLoadSeq) {
      finishCacheRead(summaryRead);
      finishCacheRead(speculative?.read);
      return;
    }
    cacheProjectSnapshot(projectId, res, summaryRead);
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
    if (keepProjectPage) ensureProjectPageTabData(state.projectPageTab);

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
        shared.focusedPaneName === "coordinator" &&
        openWorker?.status === "resolved"
      );
      if (openWorkerId && (!openWorker || implicitWorkerResolved ||
          (shared.focusedPaneName === "coordinator" && ownerCoordinator(openWorker, state.threads)?.id !== conversationPanes.coordinator.activeThreadId))) {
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
    const restoreWorkerId = nextBootWorkerId || historyWorkerId ||
      resolveDesktopWorkerId(projectId, { hashThread: explicitThread || hashThread, refreshing, target });
    const speculativeThread = target && (speculative?.id === target.id || speculative?.id === restoreWorkerId)
      ? speculative : null;
    if (!speculativeThread) finishCacheRead(speculative?.read);
    if (target) {
      const selectPromise = selectThread(target.id, {
        question: question || (Boolean(explicitThread) && !messageId && needsUserInput(explicitThread)),
        revealSidebar: revealThread && Boolean(explicitThread || (!refreshing && restoreLast === "thread" && hashThread)),
        messageId: explicitThread ? messageId : "",
        pushHistory,
        refresh: refresh || !resetActiveThread,
        speculativeThread,
        keepWorker: refreshing && !nextBootWorkerId && !historyWorkerId,
        keepProjectPage,
        restoreWorkerId,
        cancelPendingSwitch: false,
      });
      const workerIdToRefresh = loadSeq === state.projectLoadSeq && refreshing && !resetActiveThread &&
        target.role === "coordinator" && !nextBootWorkerId && conversationPanes.worker.activeThreadId
        ? conversationPanes.worker.activeThreadId
        : null;
      const workerRefresh = workerIdToRefresh
        ? hydratePane(conversationPanes.worker, workerIdToRefresh, { deferSidebar: true })
        : Promise.resolve();
      try {
        await Promise.all([selectPromise, workerRefresh]);
      } finally {
        finishCacheRead(speculativeThread?.read);
      }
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
      createdAt: m.created_at,
      content: m.content,
      tools: m.tool_calls,
      workTrace: m.work_trace,
      waitStarted: m.wait_started_ms,
      waited: m.waited_ms,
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
    // A split reuses the live ID but moves its start time. The old activity
    // belongs to the segment before the input, even if the new row is empty.
    if (previous?.status === "streaming" &&
        previous.created_at && incoming.created_at && previous.created_at !== incoming.created_at) return incoming;
    let next = incoming;
    if (previous?.work_trace?.length && !next.work_trace?.length) {
      next = { ...next, work_trace: previous.work_trace };
    }
    const tools = previous?.tool_calls;
    if (!tools?.length || previous.tool_calls_omitted || next.tool_calls?.length) return next;
    const count = tools.reduce((n, tc) => n + (tc.name === "_collapsed" ? tc.collapsed || 1 : 1), 0);
    if (next.tool_calls_omitted && (next.tool_calls_count !== count ||
        tools.some((tool) => tool.status === "running"))) {
      return next;
    }
    return { ...next, tool_calls: tools, tool_calls_count: count, tool_calls_omitted: false };
  }

  // Keep server order on ties and compare the full UTC stamps (a split can
  // move a row by 1 µs). A provisional row has no server time of its own.
  function reconcileMessageOrder(messages, thread) {
    let last = "";
    const unordered = messages.some(m => {
      if (m._optimistic || !m.created_at) return false;
      if (m.created_at < last) return true;
      last = m.created_at;
      return false;
    });
    if (unordered) {
      const keys = new Map();
      let anchor = "";
      for (const m of messages) {
        const stamp = m._optimistic ? "" : m.created_at;
        if (stamp > anchor) anchor = stamp;
        keys.set(m, stamp || anchor);
      }
      messages.sort((a, b) => keys.get(a) < keys.get(b) ? -1 : keys.get(a) > keys.get(b) ? 1 : 0);
    }
    // A mounted pane can receive progress while verifying a waiting_user
    // summary that omitted the activity flag. An inactive cache has no GET.
    const unknownActivity = thread?.status === "waiting_user" && thread.is_running == null &&
      paneForThread(thread.id)?.loadPhase;
    const stoppedAt = thread?.status && !unknownActivity && !isThreadRunning(thread) && thread.updated_at;
    // A native steer can add an input while the same turn is still running.
    // Only a subsequent assistant row proves that a settlement was missed.
    let seenAssistant = false;
    for (let i = messages.length - 1; i >= 0; i--) {
      const m = messages[i];
      if (m.role !== "assistant") continue;
      if (m.status === "streaming" && (seenAssistant || (stoppedAt && m.created_at && m.created_at <= stoppedAt))) {
        messages.splice(i, 1);
      }
      seenAssistant = true;
    }
    return messages;
  }

  function mergeThreadMessages(cached, incoming, messagesAtRequest = snapshotMessageState(cached), options = null) {
    const previousMessageId = options?.previousMessageId || "";
    const preserveOlderPrefix = Boolean(options?.preserveOlderPrefix);
    const cachedList = Array.isArray(cached) ? cached : [];
    const incomingList = Array.isArray(incoming) ? incoming : [];
    const cacheById = new Map(cachedList.map((m) => [m.id, m]));
    const merged = [];
    const seen = new Set();
    // A split reuses the live ID after the input. Its old position cannot
    // anchor an older page, even if the moved row has since settled.
    const moved = new Set();
    for (const sm of incomingList) {
      if (!sm?.created_at) continue;
      const cm = cacheById.get(sm.id);
      if (sm.status === "streaming" && cm?.created_at > sm.created_at) moved.add(sm.id);
    }

    // Preserve already-loaded older history when incoming is a contiguous latest-page slice.
    let olderPrefixCount = 0;
    if (preserveOlderPrefix && cachedList.length > 0 && incomingList.length > 0) {
      const anchorIndex = (id) => moved.has(id) ? -1 : cachedList.findIndex((m) => m?.id === id && m.created_at);
      const firstIncomingIdx = anchorIndex(incomingList[0]?.id);
      if (firstIncomingIdx > 0) {
        olderPrefixCount = firstIncomingIdx;
      } else if (firstIncomingIdx < 0 && previousMessageId && cacheById.get(previousMessageId)?.status !== "streaming") {
        const prevIdx = anchorIndex(previousMessageId);
        if (prevIdx >= 0) olderPrefixCount = prevIdx + 1;
      }
      // Skipping just the stream would leave a gap behind the history cursor.
      // Restart at the server page so scrolling back can recover its settlement.
      const streamIdx = cachedList.findIndex((m) => m.status === "streaming");
      if (streamIdx >= 0 && streamIdx < olderPrefixCount) olderPrefixCount = 0;
      for (let i = 0; i < olderPrefixCount; i++) {
        const older = cachedList[i];
        if (!older?.id || !older.created_at || seen.has(older.id)) continue;
        seen.add(older.id);
        merged.push(older);
      }
    }

    for (const sm of incomingList) {
      if (!sm?.id || seen.has(sm.id) || moved.has(sm.id)) continue;
      seen.add(sm.id);
      const cm = cacheById.get(sm.id);
      const prior = messagesAtRequest.get(sm.id);
      // A settled ID cannot start streaming again, even if it had already
      // settled when this request began.
      if (cm && cm.status !== "streaming" && (sm.status === "streaming" || prior?.message !== cm)) {
        merged.push(cm);
      } else if (cm && sm.status === "streaming" &&
          cm.created_at && sm.created_at && cm.created_at < sm.created_at) {
        // We missed the split. The earlier activity belongs to the closed segment.
        merged.push(sm);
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
        const clock = cm.wait_started_ms !== prior?.waitStarted || cm.waited_ms !== prior?.waited
          ? { wait_started_ms: cm.wait_started_ms, waited_ms: cm.waited_ms } : {};
        merged.push({ ...sm, ...clock, content, tool_calls, tool_calls_count: tool_calls?.length ?? 0, work_trace });
      } else {
        merged.push(retainLoadedToolCalls(cm, sm));
      }
    }
    // WebSocket creates and settlements replace objects. Deltas, progress
    // and a late create for a placeholder update the same object in place.
    // A replay during the first fetch must not advance the cursor past unseen history.
    const pageStart = previousMessageId && !olderPrefixCount && incomingList[0]?.created_at;
    for (const cm of cachedList) {
      if (seen.has(cm.id)) continue;
      if (pageStart && cm.created_at && cm.created_at < pageStart) continue;
      const prior = messagesAtRequest.get(cm.id);
      const changed = prior?.message !== cm || (cm.status === "streaming" && (
        cm.created_at !== prior.createdAt || cm.content !== prior.content ||
        cm.tool_calls !== prior.tools || cm.work_trace !== prior.workTrace ||
        cm.wait_started_ms !== prior.waitStarted || cm.waited_ms !== prior.waited ||
        cm[LIVE_REPLACEMENT] !== prior.replacement
      ));
      if (!moved.has(cm.id) && !changed) continue;
      merged.push(cm);
      seen.add(cm.id);
    }
    return reconcileMessageOrder(merged, options?.thread);
  }

  function ensureLiveMessage(threadId, messageId) {
    const arr = (state.messagesByThread[threadId] ||= []);
    let m = arr.find((x) => x.id === messageId);
    if (!m) {
      // Deltas carry no timestamp. Never replace a known turn with an
      // unlocated replay, or start a second timer while awaiting the GET.
      if (arr.some(x => x.role === "assistant" && x.status === "streaming")) return null;
      const t = findThread(threadId);
      m = {
        id: messageId,
        thread_id: threadId,
        role: "assistant",
        author_label: t ? (t.model?.trim() ? `${t.driver}:${t.model}` : t.driver) : "assistant",
        content: "",
        tool_calls: [],
        work_trace: [],
        usage: {},
        status: "streaming",
        // A replacement can complete the text before we learn the server time.
        created_at: "",
        [LIVE_DELTA_ONLY]: true,
      };
      arr.push(m);
    }
    return m;
  }

export {
  refreshProjects, scheduleProjectCountsRefresh, refreshMemory, refreshLibrary, workerPreferenceKey, clearProjectWorkerPreference,
  clearProjectThreadPreferences, rememberWorker, resolveDesktopWorkerId, syncActiveProjectSnapshot,
  applyWsEventToProjectSnapshot, schedulePinnedProjectPrefetch, resetProjectSwitchUi, setProjectTransition,
  beginProjectTransition, loadProject, snapshotMessageState, retainLoadedToolCalls, mergeThreadMessages,
  reconcileMessageOrder, ensureLiveMessage,
};
