import { chatModeInitialRoute, parseModeHash, chatModeOpenFromLocation, chatModeLeave, ensureProjectsMode, chatModeBootEnter } from "./chat-mode.js";
import { setVoiceAvailable } from "./voice.js";
import { refreshBridges } from "./bridges.js";
import { configureFederation } from "./federation.js";
import {
  API, state, $, escHtml, i18n, tr, CHEVRON_SVG, FILE_SVG, WORK_ORB_SVG, BOOT_CACHED_THREAD, desktopConversations,
  conversationPanes, focusedPane, isChatMode, isThreadVisibleInPane, shared,
} from "./state.js";
import { layoutConversations } from "./panes.js";
import { ownerCoordinator, displayThreadTitle } from "./thread-status.js";
import { downloadLink, escPathAttribute, getThreadLookup, renderMarkdown, toast } from "./markdown.js";
import "./downloads.js";
import {
  readPreference, writePreference, readDraft, readThreadCache, readBootSnapshot, hasBootUserMismatch,
  resolveBootSnapshotHydration, clearBootSnapshot, persistBootSnapshot, scheduleBootSnapshotSave,
  flushBootSnapshotSave, clearUserScopedCaches, clearStaleHydratedProject,
} from "./storage.js";
import { apiJson, fmtBytes } from "./format.js";
import { beginCacheRead, finishCacheRead } from "./freshness.js";
import { beginSnapshotSync, startElapsedCue, showThreadSkeleton } from "./loading.js";
import "./runtime-select.js";
import {
  workspaceBasename, displayProjectId, syncProjectColorCache, applyActiveProjectAccent, renderProjectPicker,
} from "./projects.js";
import "./sidebar.js";
import { hasActiveBranchWorker, scheduleProjectReviews } from "./branch-review.js";
import {
  partitionWorkerThreads, revealOpenSidebarThread, renderSidebarThreads, refreshRecentThreads,
  renderRecentThreads, getActiveThread,
} from "./sidebar-threads.js";
import "./approvals.js";
import { renderProjectTokenSummary, renderBootState, renderChatHeader } from "./chat-header.js";
import "./work-trace.js";
import { renderComposerReplyBar } from "./message-blocks.js";
import "./dispatch.js";
import { invalidateDocPreviewCache } from "./doc-preview.js";
import { bindMessageActions } from "./message-element.js";
import { clearMessageJump, syncHistoryLoader, hashText, renderMessages } from "./timeline.js";
import { viewingChannels, refreshProjectChannels } from "./project-page.js";
import { refreshProjects, schedulePinnedProjectPrefetch, loadProject } from "./data.js";
import { threadIdFromHash, openThreadLocation } from "./navigation.js";
import { syncConnectionDot, connectWs } from "./ws.js";
import { openModal, closeModal } from "./modals.js";
import { renderProjectRuntimeFields, renderNewProjectDefault } from "./project-settings.js";
import "./thread-modals.js";
import { setComposerInputValue } from "./composer-input.js";
import {
  resizeComposerInput, syncComposerSendReady, setComposerPreview, renderComposerSlashMenu,
} from "./composer.js";
import "./runtime-picker.js";
import "./git-bar.js";
import { renderPendingAttachments } from "./send.js";
import { closeAllHeaderMenus, coordinatorThread } from "./shell.js";
import "./pane-wiring.js";
import "./theme.js";
import "./notes.js";
import { wireEvents } from "./events.js";
import { initWebPush } from "./push.js";
import "./tasks-view.js";

  let bootLoadInFlight = false;
  let initialAttentionProject = null;
  let metaLoaded = false;
  let branchReviewTimerStarted = false;
  let webPushStarted = false;

  async function loadMeta({ showToast = true, suppressUserReset = false } = {}) {
    try {
      const meta = await apiJson("/api/meta");
      const prevUser = state.user;
      const prevSnapshotUser = state.bootSnapshotUser || readBootSnapshot()?.user || "";
      state.user = meta.user;
      state.catalog = meta.catalog;
      state.chat.capabilities = meta.chat_capabilities || {};
      state.defaultUnavailable = meta.default_unavailable || {};
      if (state.projectPageOpen && state.projectPageTab === "settings") {
        renderNewProjectDefault("coordinator");
        renderNewProjectDefault("worker");
      }
      state.efforts = meta.efforts || {};
      if (!branchReviewTimerStarted) {
        branchReviewTimerStarted = true;
        setInterval(() => {
          if (!document.hidden && state.appMode !== "chat" && hasActiveBranchWorker(state.activeProjectId)) {
            scheduleProjectReviews(state.activeProjectId);
          }
        }, 12000);
      }
      state.approvalDecisions = meta.approval_decisions === true;
      setVoiceAvailable(meta.voice_input);
      $("housekeeping-panel")?.classList.toggle("hidden", meta.housekeeping !== true);
      configureFederation(meta);
      if (state.approvalDecisions) void refreshBridges().then(() => {
        for (const pane of Object.values(conversationPanes)) {
          if (getActiveThread(pane)?.bridge_id) renderChatHeader(pane);
        }
      });
      if (!webPushStarted) {
        webPushStarted = true;
        void initWebPush(meta).catch((err) => console.warn("Push notifications unavailable", err));
      }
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
      setComposerInputValue(pane.el("composer-input"), readDraft(tid));
      setComposerPreview(pane, false);
      renderPendingAttachments(pane);
      renderComposerReplyBar(pane);
      resizeComposerInput(pane);
      renderComposerSlashMenu(pane);
      syncComposerSendReady(pane);
    };

    state.bootHydratedImplicitWorkerId = null;
    if (targetThread?.role === "worker") {
      shared.focusedPaneName = "worker";
      if (coordThread) mountCachedPane(coordinator, coordThread.id);
      mountCachedPane(worker, targetThread.id);
    } else if (targetThread) {
      shared.focusedPaneName = "coordinator";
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
        showThreadSkeleton(coordinator);
      }
    }
    if (worker.activeThreadId) {
      renderChatHeader(worker);
      if (worker.cachedMessages !== null) {
        renderMessages(worker);
      } else {
        syncHistoryLoader(worker, { preserveScroll: false });
        showThreadSkeleton(worker);
      }
    }
    revealOpenSidebarThread(isThreadVisibleInPane(worker.activeThreadId) ? worker.activeThreadId : decision.threadId);
    return decision;
  }

  async function runInitialBootLoad() {
    if (bootLoadInFlight) return;
    bootLoadInFlight = true;
    const hydratedFromCache = state.bootHydratedFromSnapshot;
    const finishSync = hydratedFromCache ? beginSnapshotSync() : startElapsedCue($("boot-load-elapsed"));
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
    const summaryRead = speculativeProjectId && beginCacheRead(speculativeProjectId);
    const speculativeSummaryPromise = speculativeProjectId
      ? apiJson(`/api/projects/${speculativeProjectId}?summary=1`)
          .then((res) => ({ ok: true, res, read: summaryRead }))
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

      if (state.appMode === "chat") {
        state.chat.deferredBoot = !state.activeProjectId;
        state.bootStatus = "ready";
        return;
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
          }).then(() => finishSync()),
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
      finishCacheRead(summaryRead);
      bootLoadInFlight = false;
      finishSync(state.bootNeedsResync ? runInitialBootLoad : null);
      if (state.bootStatus === "error") {
        renderBootState(conversationPanes.coordinator, "error");
      }
    }
  }

  async function boot() {
    // The project switcher and Tasks heading are part of the static shell.
    for (const dot of document.querySelectorAll(".status-dot.running:empty")) dot.innerHTML = WORK_ORB_SVG;
    const initialChat = chatModeInitialRoute();
    if (initialChat) state.appMode = "chat";
    else if (location.hash.startsWith("#thread/") || new URL(location.href).searchParams.has("project")) writePreference("mode", "projects");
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
      const chatRoute = parseModeHash();
      if (chatRoute) {
        void chatModeOpenFromLocation(chatRoute);
        return;
      }
      if (state.appMode === "chat") {
        if (!threadIdFromHash()) {
          void chatModeLeave({ pushHistory: false });
          return;
        }
        ensureProjectsMode();
      }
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
    if (initialChat) {
      state.chat.deferredBoot = true;
      connectWs();
      await Promise.allSettled([loadMeta(), refreshProjects({ deferSnapshotSave: true })]);
      if (state.appMode === "chat") {
        state.bootStatus = "ready";
        await chatModeBootEnter(initialChat);
      }
      return;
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
  const usage = window.createTerraceUsage({ tr, i18n, apiJson });
  const preview = window.createTerracePreview({
    tr, apiJson, API, openModal, closeModal, closeAllHeaderMenus,
    getContext: () => isChatMode() ? { projectId: null, threadId: null } : ({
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

export {
  bootLoadInFlight, metaLoaded, loadMeta, runInitialBootLoad, boot, channelPlan, usage, preview,
};
