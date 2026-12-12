import {
  state, $, tr, conversationPanes, projectSnapshotCache, projectSnapshotInFlight, shared,
} from "./state.js";
import { apiJson } from "./api.js";
import { toast } from "./markdown.js";
import {
  clearProjectThreadPreferences, writePreference, readBootSnapshot, hasBootUserMismatch,
  clearBootSnapshot, persistBootSnapshot, scheduleBootSnapshotSave, clearAllThreadMessageCaches,
} from "./storage.js";
import { syncConnectionDot } from "./ws.js";
import { threadIdFromHash } from "./location.js";
import { initWebPush } from "./push.js";
import { writeStoredProjectColor, applyActiveProjectAccent, renderProjectPicker } from "./projects.js";
import { hasActiveBranchWorker, scheduleProjectReviews } from "./branch-review.js";
import { renderChatHeader } from "./chat-header.js";
import { renderMemory, renderLibrary } from "./project-page.js";
import { layoutConversations } from "./panes.js";
import { renderSidebarThreads, refreshRecentThreads } from "./sidebar-threads.js";
import {
  renderProjectRuntimeFields, ppApprovalRuleSettingsOpen, refreshProjectPageApprovalRules,
} from "./project-settings.js";
import {
  refreshProjects, schedulePinnedProjectPrefetch, resetProjectSwitchUi, loadProject,
} from "./data.js";
import { closeWorkerConversation, forgetThread } from "./navigation.js";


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

  let branchReviewTimerStarted = false;
  let webPushStarted = false;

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
      if (!webPushStarted) {
        webPushStarted = true;
        void initWebPush(meta).catch((err) => console.warn("Push notifications unavailable", err));
      }
      if (!$("modal-project").classList.contains("hidden")) {
        renderProjectRuntimeFields(null);
      }
      $("user-label").textContent = meta.user || tr("conn.connected");
      shared.metaLoaded = true;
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

  async function refreshWsSnapshot() {
    const wasBootError = state.bootStatus === "error";
    const wasHydrated = state.bootHydratedFromSnapshot;
    const snapshotLoadSeqStart = state.projectLoadSeq;
    const cachedSnapshotUser = state.bootSnapshotUser || readBootSnapshot()?.user || "";
    const bootThreadsAtRequest = wasHydrated
      ? new Map(state.threads.map((thread) => [thread.id, thread]))
      : null;
    if (ppApprovalRuleSettingsOpen()) void refreshProjectPageApprovalRules();
    const metaPromise = !shared.metaLoaded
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

export { clearUserScopedCaches, clearStaleHydratedProject, loadMeta, refreshWsSnapshot };
