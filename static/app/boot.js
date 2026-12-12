import {
  API, state, $, escHtml, i18n, tr, CHEVRON_SVG, FILE_SVG, BOOT_CACHED_THREAD, desktopConversations,
  conversationPanes, focusedPane, isThreadVisibleInPane, shared, displayProjectId,
} from "./state.js";
import { registerCallbacks } from "./callbacks.js";
import { fmtBytes, workspaceBasename, hashText } from "./format.js";
import { apiJson } from "./api.js";
import {
  ownerCoordinator, displayThreadTitle, partitionWorkerThreads, coordinatorThread,
} from "./thread-status.js";
import { downloadLink, escPathAttribute, getThreadLookup, renderMarkdown, toast } from "./markdown.js";
import {
  readPreference, writePreference, readDraft, readThreadCache, readBootSnapshot, hasBootUserMismatch,
  resolveBootSnapshotHydration, clearBootSnapshot, persistBootSnapshot, flushBootSnapshotSave,
} from "./storage.js";
import { syncConnectionDot, connectWs } from "./ws.js";
import { threadIdFromHash } from "./location.js";
import { clearMessageJump } from "./scroll.js";
import { openModal, closeModal } from "./modals.js";
import { invalidateDocPreviewCache } from "./doc-preview.js";
import { refreshDispatchPlanPopover, syncMessageDispatchRows } from "./dispatch.js";
import { renderComposerReplyBar } from "./message-blocks.js";
import { closeAllHeaderMenus, setSidebarOpen } from "./menus.js";
import { bindMessageActions } from "./message-element.js";
import {
  syncHistoryLoader, renderMessages, captureConversationPosition, jumpToMessageBottom,
  markUnreadFromMessage, restoreConversationPosition,
} from "./timeline.js";
import { sendWebPushPresence } from "./push.js";
import { closeThemePicker } from "./theme.js";
import {
  syncProjectColorCache, applyActiveProjectAccent, renderProjectPicker, openAttentionThread,
  setProjectSwitcherOpen,
} from "./projects.js";
import { closeWorkerGitMenu, renderWorkerGitBar, scheduleWorkerDiffStat } from "./git-bar.js";
import {
  resizeComposerInput, syncComposerSendReady, setComposerPreview, renderComposerSlashMenu,
  applyQueueResponse, renderComposerQueue, setComposerBusy,
} from "./composer.js";
import {
  renderProjectTokenSummary, renderBootState, renderChatHeader, renderCoordinatorProjectTitle,
} from "./chat-header.js";
import {
  viewingChannels, refreshProjectChannels, openDiffModal, openProjectPage, openProjectPageForProject,
  refreshDiff, renderProjectPageHeader,
} from "./project-page.js";
import { layoutConversations, focusConversation, refreshConversationSplit } from "./panes.js";
import {
  revealOpenSidebarThread, renderSidebarThreads, refreshRecentThreads, renderRecentThreads,
  openCrossProjectThread,
} from "./sidebar-threads.js";
import {
  loadProjectPageSettings, openProjectModal, resetNewWorkspacePanel,
} from "./project-settings.js";
import {
  openNewThreadModal, openResetSessionModal, openThreadTitleForm, resolveOrReopenThread,
} from "./thread-modals.js";
import {
  refreshProjects, schedulePinnedProjectPrefetch, loadProject, refreshLibrary, refreshMemory,
} from "./data.js";
import {
  openThreadLocation, cancelQuickJumpSearch, closeWorkerConversation, forgetThread, hydratePane,
  jumpToThread, openQuickJump, resetConversation, selectThread,
} from "./navigation.js";
import {
  renderPendingAttachments, resumeConfirmedMessageSend, sendCurrentMessage, uploadSingleLibraryFile,
} from "./send.js";
import {
  clearUserScopedCaches, clearStaleHydratedProject, loadMeta, refreshWsSnapshot,
} from "./session.js";
import { handleWsEvent } from "./ws-events.js";
import { wireEvents } from "./events.js";

  let initialAttentionProject = null;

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
    if (snapshot.catalog && !shared.metaLoaded) {
      state.catalog = snapshot.catalog;
    }
    if (snapshot.user && !shared.metaLoaded) {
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
    if (shared.bootLoadInFlight) return;
    shared.bootLoadInFlight = true;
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
    const metaPromise = !shared.metaLoaded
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
      shared.bootLoadInFlight = false;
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

  // Install upward calls synchronously, before app.js invokes boot().
  registerCallbacks({
    channelPlan, preview, usage, runInitialBootLoad,
    handleWsEvent, refreshWsSnapshot, sendWebPushPresence,
    refreshProjects, loadProject, refreshLibrary, refreshMemory,
    loadProjectPageSettings, openProjectPage, openProjectPageForProject, renderProjectPageHeader,
    openProjectModal, resetNewWorkspacePanel, setProjectSwitcherOpen, closeThemePicker,
    focusConversation, layoutConversations, refreshConversationSplit, setSidebarOpen,
    renderSidebarThreads, renderChatHeader, renderCoordinatorProjectTitle,
    closeWorkerConversation, forgetThread, hydratePane, resetConversation, selectThread,
    jumpToThread, openAttentionThread, openCrossProjectThread, openQuickJump, cancelQuickJumpSearch,
    openNewThreadModal, openResetSessionModal, openThreadTitleForm, resolveOrReopenThread,
    openDiffModal, refreshDiff, closeWorkerGitMenu, renderWorkerGitBar, scheduleWorkerDiffStat,
    refreshDispatchPlanPopover, syncMessageDispatchRows, bindMessageActions, renderMessages,
    captureConversationPosition, restoreConversationPosition, jumpToMessageBottom, markUnreadFromMessage,
    applyQueueResponse, renderComposerQueue, renderComposerSlashMenu, resizeComposerInput,
    setComposerBusy, setComposerPreview, renderPendingAttachments, resumeConfirmedMessageSend,
    sendCurrentMessage, uploadSingleLibraryFile,
  });

export { boot };
