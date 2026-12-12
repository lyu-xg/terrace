import {
  state, tr, LIVE_DELTA_ONLY, LIVE_REPLACEMENT, BOOT_CACHED_THREAD, liveContentSizes, conversationPanes,
  paneForThread, hasSplitView, projectSnapshotCache, isDiffModalOpen, shared,
} from "./state.js";
import {
  getDiffThread, getActiveThread, isThreadRunning, defaultCoordinator, ownerCoordinator,
} from "./thread-status.js";
import { toast } from "./markdown.js";
import {
  clearProjectWorkerPreference, clearProjectThreadPreferences, rememberWorker, cacheThreadMessages,
  clearBootSnapshot, scheduleBootSnapshotSave,
} from "./storage.js";
import { reconcileServerMessage, excludePreviouslyQueuedEcho } from "./ws.js";
import { syncActiveProjectSnapshot, applyWsEventToProjectSnapshot } from "./snapshots.js";
import { handleNotesEvent } from "./notes.js";
import { sidebarWorkerActivity, scheduleWorkerPreview, refreshWorkerPlan } from "./sidebar.js";
import { hideDispatchPlanPopoverIf, refreshDispatchPlanPopover } from "./dispatch.js";
import { applyApprovalUpdate } from "./approvals.js";
import { syncThreadRefLinks } from "./message-element.js";
import {
  isUnreadMessage, applyThreadRead, markVisibleThreadRead, renderMessages, updateStreamingMessageDom,
} from "./timeline.js";
import {
  projectPicker, pendingProjectPins, pendingProjectColors, writeStoredProjectColor,
  syncProjectColorCache, syncProjectColorCacheEntry, acceptProjectPickerSettings,
  preserveNewerProjectPickerSettings, pendingProjectApprovalModes, applyBulkProjectsUpdate,
  pendingProjectCoordModes, renderProjectPicker, notifyPendingRequest,
} from "./projects.js";
import {
  reviewTimers, reviewRequests, scheduleProjectReviews, refreshSelectedReview,
} from "./branch-review.js";
import { scheduleWorkerDiffStat } from "./git-bar.js";
import { updateComposerQueue } from "./composer.js";
import { renderProjectTokenSummary, renderChatHeader } from "./chat-header.js";
import { refreshDiff } from "./project-page.js";
import { renderSidebarThreads, scheduleRecentThreadsRefresh } from "./sidebar-threads.js";
import { ppApprovalRuleSettingsOpen, refreshProjectPageApprovalRules } from "./project-settings.js";
import {
  refreshProjects, refreshMemory, refreshLibrary, schedulePinnedProjectPrefetch, retainLoadedToolCalls,
  ensureLiveMessage,
} from "./data.js";
import { closeWorkerConversation, selectThread, forgetThread, pinUnreadArrival } from "./navigation.js";
import { confirmComposerEcho } from "./send.js";

  function handleWsEvent(type, data) {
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
        const target = shared.focusedPaneName === "worker" ? updated : getActiveThread(conversationPanes.coordinator);
        if (target) void selectThread(target.id, { revealSidebar: false });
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
        if (next) void selectThread(next.id, { revealSidebar: false });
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
    } else if (type === "message.split") {
      // A running turn accepted new input. Its finished output takes the live
      // row's place and the live row continues after the input.
      const live = data.message;
      if (!live?.id) return;
      const arr = (state.messagesByThread[data.thread_id] ||= []);
      const liveIdx = arr.findIndex((m) => m.id === live.id);
      // A refresh that already returned the split, or the settled turn, is newer.
      if ((liveIdx >= 0 && arr[liveIdx].status !== "streaming") ||
          (data.before?.id && arr.some((m) => m.id === data.before.id))) return;
      const before = data.before?.id ? data.before : null;
      if (liveIdx >= 0) {
        if (before) arr.splice(liveIdx, 1, before);
        else arr.splice(liveIdx, 1);
      } else if (before) {
        const inputIdx = arr.findIndex((m) => m.id === data.after_id);
        arr.splice(inputIdx >= 0 ? inputIdx : arr.length, 0, before);
      }
      const inputIdx = data.after_id ? arr.findIndex((m) => m.id === data.after_id) : -1;
      arr.splice(inputIdx >= 0 ? inputIdx + 1 : arr.length, 0, live);
      // An automatic divider at the moved row or the input now belongs above
      // the earlier output, which is just as unread.
      const divider = state.readDividerByThread[data.thread_id];
      if (before && divider && !divider.manual &&
          (divider.messageId === live.id || divider.messageId === data.after_id)) {
        state.readDividerByThread[data.thread_id] = { ...divider, messageId: before.id };
      }
      if (state.loadedThreads.has(data.thread_id)) cacheThreadMessages(data.thread_id, arr);
      const pane = paneForThread(data.thread_id);
      if (pane) renderMessages(pane, true);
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
    } else if (type === "notes.updated" || type === "notes.deleted") {
      handleNotesEvent(type, data);
    } else if (type === "library.updated" || type === "library.deleted") {
      if (state.projectPageOpen && state.projectPageTab === "library") void refreshLibrary();
      else state.libraryProjectId = null;
    }
  }

export { handleWsEvent };
