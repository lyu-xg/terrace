import { chatModeNotifyAttention, chatModeVerifyLiveness } from "./chat-mode.js";
import { comparisonRows, refreshComparisons, updateComparison } from "./compare.js";
import { refreshBridges } from "./bridges.js";
import { applyChoiceUpdate, choicesByThread, splitAnchors, retainPendingAnchor } from "./choices.js";
import {
  API, state, $, tr, findThread, isChatThreadId, localReplyToByMsgId, recentDequeuedRepliesByThread, postSendSyncTimers,
  WS_DEFAULT_PING_INTERVAL_MS, WS_DEFAULT_PONG_TIMEOUT_MS, WS_DEFAULT_POST_SEND_SYNC_MS,
  WS_DEFAULT_RETRY_BASE_MS, WS_DEFAULT_RETRY_MAX_MS, wsTiming, LIVE_DELTA_ONLY, LIVE_REPLACEMENT,
  BOOT_CACHED_THREAD, liveContentSizes, conversationPanes, paneForThread, hasSplitView, projectSnapshotCache,
  isDiffModalOpen, shared,
} from "./state.js";
import { layoutConversations } from "./panes.js";
import { beginSnapshotSync, currentSnapshotSync } from "./loading.js";
import { isThreadRunning, defaultCoordinator, ownerCoordinator } from "./thread-status.js";
import { toast } from "./markdown.js";
import {
  writePreference, cacheThreadMessages, readBootSnapshot, hasBootUserMismatch, clearBootSnapshot,
  persistBootSnapshot, scheduleBootSnapshotSave, clearUserScopedCaches, clearStaleHydratedProject,
} from "./storage.js";
import {
  projectPicker, pendingProjectPins, pendingProjectColors, writeStoredProjectColor, syncProjectColorCache,
  syncProjectColorCacheEntry, applyActiveProjectAccent, acceptProjectPickerSettings,
  preserveNewerProjectPickerSettings, pendingProjectApprovalModes, applyBulkProjectsUpdate,
  pendingProjectCoordModes, renderProjectPicker, notifyPendingRequest,
} from "./projects.js";
import { sidebarWorkerActivity, scheduleWorkerPreview, refreshWorkerPlan } from "./sidebar.js";
import {
  reviewTimers, reviewRequests, scheduleProjectReviews, refreshSelectedReview,
} from "./branch-review.js";
import {
  renderSidebarThreads, scheduleRecentThreadsRefresh, refreshRecentThreads, getActiveThread,
} from "./sidebar-threads.js";
import { applyApprovalUpdate, approvalsByThread } from "./approvals.js";
import { renderProjectTokenSummary, renderChatHeader } from "./chat-header.js";
import { hideDispatchPlanPopoverIf, refreshDispatchPlanPopover } from "./dispatch.js";
import { syncThreadRefLinks } from "./message-element.js";
import {
  isUnreadMessage, applyThreadRead, markVisibleThreadRead, renderMessages, updateStreamingMessageDom,
  oldestServerMessage,
} from "./timeline.js";
import { getDiffThread, renderMemory, renderLibrary, refreshDiff } from "./project-page.js";
import { handleNotesEvent } from "./notes.js";
import { handleBoardEvent, refreshVisibleBoard } from "./board.js";
import {
  refreshProjects, scheduleProjectCountsRefresh, refreshMemory, refreshLibrary, clearProjectWorkerPreference,
  clearProjectThreadPreferences, rememberWorker, syncActiveProjectSnapshot, applyWsEventToProjectSnapshot,
  schedulePinnedProjectPrefetch, loadProject, retainLoadedToolCalls, reconcileMessageOrder, ensureLiveMessage,
} from "./data.js";
import {
  threadIdFromHash, closeWorkerConversation, selectThread, hydratePane, forgetThread, pinUnreadArrival,
} from "./navigation.js";
import { refreshHeartbeats, ppApprovalRuleSettingsOpen, refreshProjectPageApprovalRules, applyNewProjectDefault } from "./project-settings.js";
import { updateComposerQueue } from "./composer.js";
import { scheduleWorkerDiffStat } from "./git-bar.js";
import { confirmComposerEcho } from "./send.js";
import { bootLoadInFlight, metaLoaded, loadMeta } from "./boot.js";
import { sendWebPushPresence } from "./push.js";
import { scheduleTasksOverviewRefresh } from "./tasks-view.js";
import { invalidateCacheRead, isFresh } from "./freshness.js";

  let optimisticMsgSeq = 0;

  function invalidateThreadHistory(threadId) {
    // The missing settlement leaves a gap. Reopen from the server's latest
    // page and invalidate any older-page request using the previous cursor.
    state.loadedThreads.delete(threadId);
    delete state.historyByThread[threadId];
  }

  // The socket sequence guards against missing events. For inactive projects
  // accept only a settled extension (or settlement of the exact last row).
  // Never run pane, composer, notification or read-visit logic here.
  function appendInactiveMessage(thread, data) {
    const id = data.thread_id;
    const incoming = data.message;
    if (!thread || !state.loadedThreads.has(id) || !isFresh(state.historyByThread[id]) ||
        !incoming?.id || !incoming.created_at || !incoming.status || incoming.status === "streaming" ||
        (incoming.thread_id && incoming.thread_id !== id)) return false;
    const messages = state.messagesByThread[id];
    const tail = messages?.at(-1);
    if (!messages || (tail && !tail.created_at) || messages.some(m => m._optimistic ||
        (m !== tail && (m.id === incoming.id || m.status === "streaming")))) return false;
    if (tail?.id === incoming.id) {
      if (tail.created_at !== incoming.created_at) return false;
      messages[messages.length - 1] = retainLoadedToolCalls(tail, incoming);
    } else {
      if (tail?.status === "streaming" || (tail && incoming.created_at <= tail.created_at) ||
          (data.previous_message_id && data.previous_message_id !== tail?.id)) return false;
      messages.push(incoming);
    }
    reconcileMessageOrder(messages, thread);
    return true;
  }

  function trackCacheEvent(type, data) {
    if (type === "projects.updated") {
      for (const id of projectSnapshotCache.keys()) invalidateCacheRead(id);
      // Bulk runtime changes can also update idle coordinators without a
      // thread.updated event, including threads still awaiting a summary.
      state.cacheReads.clear();
      return;
    }
    const pid = data.project_id || data.project?.id || data.thread?.project_id;
    if (!pid) return;
    const tid = data.thread_id || data.thread?.id || data.approval?.thread_id || data.request?.thread_id;
    const inactive = pid !== state.activeProjectId;
    const snapshot = projectSnapshotCache.get(pid);
    // Read receipts are applied to both mounted and cached summaries. They
    // cannot change the transcript, but may supersede a pending summary.
    state.cacheReads.delete(pid);
    if (tid) state.cacheReads.delete(tid);
    if (type === "thread.read") {
      if (inactive && !snapshot?.threads.some(t => t.id === tid)) invalidateCacheRead(pid);
      return;
    }
    const threadEvent = type.startsWith("thread.");
    const settledEvent = type === "message.created" || type === "message.done";
    const previous = tid && (threadEvent || settledEvent) && snapshot?.threads.find(t => t.id === tid);
    if (inactive && settledEvent && appendInactiveMessage(previous, data)) return;
    if (type === "thread.updated" && previous && data.thread?.status && data.thread.updated_at) {
      const next = data.thread;
      if (!isThreadRunning(next) && !isThreadRunning(previous) &&
          Object.keys({...previous, ...next}).every(key =>
            previous[key] === next[key] || JSON.stringify(previous[key]) === JSON.stringify(next[key]))) return;
    }
    if (tid) {
      invalidateCacheRead(tid);
      // A stream left behind when navigating away cannot be reconstructed
      // from a suffix. Discard it once and recover the page on the next GET.
      if (inactive && state.messagesByThread[tid]?.some(m => m.status === "streaming")) {
        state.messagesByThread[tid] = state.messagesByThread[tid].filter(m => m.status !== "streaming");
        invalidateThreadHistory(tid);
      }
    }
    const applied = (type === "thread.created" && data.thread?.id) ||
      (type === "thread.deleted" && tid) ||
      (type === "thread.updated" && previous && data.thread?.status && data.thread.updated_at) ||
      (type === "thread.plan" && previous && data.plan);
    if (!applied && (inactive || type.startsWith("project.") || type.startsWith("approval.") ||
        type === "choice.updated" || type.startsWith("memory.") || type.startsWith("library.") || type.startsWith("board."))) {
      invalidateCacheRead(pid);
    }
  }

  async function refreshWsSnapshot() {
    state.wsSessionEpoch++;
    const finish = beginSnapshotSync();
    try {
      await loadWsSnapshot();
      refreshVisibleBoard();
      finish();
    } catch (err) {
      finish(retryWsSnapshot);
      throw err;
    }
  }

  async function loadWsSnapshot() {
    if (state.appMode === "chat") {
      state.chat.projectStale = true;
      await refreshProjects({ deferSnapshotSave: true });
      return;
    }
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
    // Navigation can finish during refreshProjects. Invalidate inactive caches
    // across projects before any early return, leaving mounted panes live.
    if (!userMismatched) {
      for (const [threadId, messages] of Object.entries(state.messagesByThread)) {
        if (!paneForThread(threadId) && messages?.some(m => m.status === "streaming")) {
          state.messagesByThread[threadId] = messages.filter(m => m.status !== "streaming");
          invalidateThreadHistory(threadId);
        }
      }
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
      return loadWsSnapshot();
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
    // A card submission cannot acknowledge a concurrent typed reply with the same text.
    if (opt.choice_request_id || sm.choice_request_id) return opt.choice_request_id === sm.choice_request_id;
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
    choiceRequestId = "",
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
    if (choiceRequestId) msg.choice_request_id = choiceRequestId;
    arr.push(msg);
    return msg;
  }

  function excludePreviouslyQueuedEcho(threadId, message, queueIds) {
    if (!message?.id || !queueIds?.length) return;
    const sent = state.submittedDrafts.get(threadId);
    // Every contributing queue item predates this send, even if the text matches.
    if (sent && queueIds.every(id => sent.queueIds.has(id))) sent.knownMessageIds.add(message.id);
  }

  // Leave older replays for pagination. A delta may already have created
  // a visible placeholder before we learned the message's server time.
  function skipOlderReplay(threadId, messages, index, message) {
    if (!state.historyByThread[threadId]?.hasMore || !message?.created_at) return false;
    const oldest = oldestServerMessage(messages);
    if (!oldest || message.created_at >= oldest.created_at) return false;
    const current = messages[index];
    if (current?.status === "streaming" && (!current.created_at || current.created_at <= message.created_at)) {
      messages.splice(index, 1);
      const pane = paneForThread(threadId);
      if (pane) renderMessages(pane, true);
    }
    return true;
  }

  function reconcileArrival(threadId, messages, incoming) {
    const count = messages.length;
    reconcileMessageOrder(messages, findThread(threadId));
    if (messages.length === count) return false;
    // If the new turn displaced a cached stream, recover its real final
    // content. An old replay discarded on arrival needs no extra request.
    if (messages.includes(incoming)) {
      invalidateThreadHistory(threadId);
      syncThreadIfActive(threadId);
    }
    return true;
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
      reconcileArrival(threadId, arr, msg);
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
      reconcileArrival(threadId, arr, msg);
      return { inserted: true, message: msg };
    }

    if (!msg.reply_to) {
      let resolvedReply = fallbackReply || localReplyToByMsgId.get(msg.id) || null;
      if (!resolvedReply && msg.role === "user" && !msg.choice_request_id) {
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
    reconcileArrival(threadId, arr, msg);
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

  function liveEventMessage(data) {
    const m = ensureLiveMessage(data.thread_id, data.message_id);
    if (!m && !paneForThread(data.thread_id)?.loadPhase) syncThreadIfActive(data.thread_id);
    return m;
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
    const chat = isChatThreadId(threadId);
    const verify = () => chat ? chatModeVerifyLiveness() : verifyWsLiveness({ resyncOnReconnect: true });
    const wsHeardAfterSend = () => chat ? state.chat.wsSeq > wsSeqBeforeSend :
      state.wsLastMessageAt > wsLastMsgBeforeSend ||
      Boolean(state.lastWsEpoch && state.lastWsEpoch === wsEpochBeforeSend && state.lastWsSeq > wsSeqBeforeSend);

    clearPostSendSync(threadId);
    if (stateContradicted) {
      syncThreadIfActive(threadId);
      verify();
      return;
    }
    if (wsHeardAfterSend()) return;
    const syncDelay = wsTiming("postSendSyncMs", WS_DEFAULT_POST_SEND_SYNC_MS);
    const timer = setTimeout(() => {
      postSendSyncTimers.delete(threadId);
      if (wsHeardAfterSend()) return;
      verify();
      const msgs = state.messagesByThread[threadId] || [];
      const currentThread = findThread(threadId);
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

  function retryWsSnapshot() {
    forceReconnectWs({ resync: true, manual: true });
  }

  function forceReconnectWs({ resync = false, delayMs = 0, manual = false } = {}) {
    const prev = state.ws;
    state.wsSessionReady = false;
    state.wsSessionEpoch++;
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
    else connectWs({ manual });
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

  function connectWs({ manual = false } = {}) {
    clearWsTimers();
    state.wsSessionReady = false;
    state.wsSessionEpoch++;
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
    // An open socket is not yet caught up. Wait for hello and its replay
    // boundary, or let the full snapshot take over the same indicator.
    const reconnecting = prev || state.wsEverOpened || state.wsNeedsSnapshot;
    // Keep Retry and its live region stable across failed background attempts.
    const deferProgress = !manual && currentSnapshotSync()?.retry;
    let finishReconnect = reconnecting && state.activeProjectId && !bootLoadInFlight && !deferProgress
      ? beginSnapshotSync() : null;
    let replayThrough = 0;

    function resync() {
      state.wsNeedsSnapshot = true;
      refreshWsSnapshot().then(() => {
        if (state.ws === ws) state.wsNeedsSnapshot = false;
        scheduleTasksOverviewRefresh(50);
      }).catch(() => {
        if (state.ws === ws) ws.close();
      });
    }

    ws.onopen = () => {
      if (state.ws !== ws) return;
      if (deferProgress && currentSnapshotSync()?.retry) finishReconnect = beginSnapshotSync();
      state.wsEverOpened = true;
      state.wsLastMessageAt = Date.now();
      state.wsRetryMs = wsTiming("retryBaseMs", WS_DEFAULT_RETRY_BASE_MS);
      syncConnectionDot();
      if (state.wsPingTimer) clearInterval(state.wsPingTimer);
      state.wsPingTimer = setInterval(() => {
        sendWsPing(ws);
      }, wsTiming("pingIntervalMs", WS_DEFAULT_PING_INTERVAL_MS));
      sendWebPushPresence(ws);
    };
    ws.onclose = () => {
      if (state.ws !== ws) return;
      state.wsSessionReady = false;
      state.wsSessionEpoch++;
      clearWsTimers();
      syncConnectionDot();
      if (state.activeProjectId && !bootLoadInFlight && !currentSnapshotSync()?.retry) {
        beginSnapshotSync(retryWsSnapshot);
      }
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
        if (state.lastWsEpoch && data?.epoch && state.lastWsEpoch !== data.epoch) {
          // A new server process can have a different driver policy.
          void loadMeta({ showToast: false });
        } else if (state.lastWsEpoch && state.approvalDecisions) void refreshBridges().then(() => {
          for (const pane of Object.values(conversationPanes)) {
            if (getActiveThread(pane)?.bridge_id) renderChatHeader(pane);
          }
        });
        const needsSnapshot = applyWsHello(data);
        state.wsSessionReady = needsSnapshot || !(data?.replayed > 0);
        if (needsSnapshot) resync();
        else if (data?.replayed > 0) replayThrough = data.latest_seq;
        else finishReconnect?.();
        return;
      }
      if (epoch === state.lastWsEpoch && Number.isSafeInteger(seq)) {
        if (replayThrough && seq >= replayThrough) {
          replayThrough = 0;
          state.wsSessionReady = true;
          finishReconnect?.();
        }
        if (seq <= state.lastWsSeq) return;
        const missedEvents = seq > state.lastWsSeq + 1;
        state.lastWsSeq = seq;
        if (missedEvents) resync();
      }
      if (!data) return;
      if (data.thread) retainPendingAnchor(data.thread);
      trackCacheEvent(type, data);
      scheduleProjectCountsRefresh(type);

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
        scheduleTasksOverviewRefresh();
        return;
      }
      if (type === "bridge.updated") {
        void refreshBridges().then(() => {
          for (const pane of Object.values(conversationPanes)) {
            if (getActiveThread(pane)?.bridge_id) renderChatHeader(pane);
          }
          if (!$("modal-thread").classList.contains("hidden") && $("tf-bridge").value === data.bridge_id)
            $("tf-bridge").dispatchEvent(new Event("change"));
        });
        return;
      }
      if (type === "projects.updated") {
        applyNewProjectDefault(data.runtime_role, data.default_runtime);
        if (Array.isArray(data.projects)) {
          applyBulkProjectsUpdate(data.projects, data.runtime_role);
        } else {
          refreshProjects().catch(() => {});
        }
        scheduleTasksOverviewRefresh();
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
        scheduleTasksOverviewRefresh();
        return;
      }
      if (type === "thread.updated" || type === "thread.created" || type === "thread.deleted" || type === "thread.read") {
        if (type !== "thread.read") scheduleTasksOverviewRefresh();
        scheduleRecentThreadsRefresh();
      }
      if (type === "schedule.delta" || type === "schedule.updated" || type === "schedule.settled") {
        scheduleTasksOverviewRefresh();
      }
      if (type === "turn.guardrail" || type === "thread.plan" || type === "message.done") {
        scheduleTasksOverviewRefresh();
      }
      if (type === "approval.updated" || type === "choice.updated") {
        refreshProjects().catch(() => {});
        scheduleTasksOverviewRefresh();
      }
      if (type === "thread.updated") {
        notifyPendingRequest(data.thread);
        if (state.appMode === "chat") chatModeNotifyAttention(data.thread);
      }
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

      if (type === "compact.failed") return toast(tr("compact.failed"));
      if (type === "comparison.updated") {
        updateComparison(data.comparison);
        if (data.comparison.revealed_at) {
          for (const c of data.comparison.candidates || []) {
            invalidateThreadHistory(c.thread_id);
            syncThreadIfActive(c.thread_id);
          }
        }
      } else if (type === "thread.created") {
        if (!state.threads.some((t) => t.id === data.thread.id)) {
          state.threads.splice(1, 0, data.thread);
          syncActiveProjectSnapshot();
          syncThreadRefLinks();
          renderSidebarThreads();
          if (data.thread.role === "worker" && !comparisonRows().some(g => g.candidates.some(c => c.thread_id === data.thread.id))) toast(tr("thread.spawnedToast", { title: data.thread.title }));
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
        // A summary can omit is_running while the driver streams a question.
        // Keep the mounted row and its history until the GET confirms a stop.
        if (!isThreadRunning(updated)) {
          const messages = state.messagesByThread[updated.id];
          const needsCheck = m => m.status === "streaming" &&
            (!updated.updated_at || !m.created_at || m.created_at <= updated.updated_at);
          if (messages?.some(needsCheck)) {
            if (pane) syncThreadIfActive(updated.id);
            else {
              state.messagesByThread[updated.id] = messages.filter(m => !needsCheck(m));
              invalidateThreadHistory(updated.id);
            }
          }
        }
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
        if (comparisonRows().some(g => g.candidates.some(c => c.thread_id === data.thread_id))) void refreshComparisons(data.project_id);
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
      } else if (type === "choice.updated") {
        applyChoiceUpdate(data.request);
      } else if (type === "approval.updated") {
        applyApprovalUpdate(data.approval);
      } else if (type === "queue.updated" || type.startsWith("message.")) {
        applyThreadScopedEvent(type, data);
      } else if (type === "memory.updated" || type === "memory.deleted") {
        if (state.projectPageOpen && state.projectPageTab === "memory") void refreshMemory();
        else state.memoryProjectId = null;
      } else if (type === "schedule.updated" || type === "schedule.settled" || type === "schedule.delta") {
        if (data.project_id && data.project_id === state.activeProjectId) refreshHeartbeats();
      } else if (type === "task.updated") {
        scheduleTasksOverviewRefresh();
      } else if (type === "board.updated") {
        handleBoardEvent(data);
      } else if (type === "notes.updated" || type === "notes.deleted") {
        handleNotesEvent(type, data);
      } else if (type === "library.updated" || type === "library.deleted") {
        if (state.projectPageOpen && state.projectPageTab === "library") void refreshLibrary();
        else state.libraryProjectId = null;
      }
    };
  }

  function moveSplitRequests(data) {
    if (!data.before?.id || !data.request_ids?.length) return false;
    // A refresh may already include cards issued after this split on
    // the same live ID. Only move the IDs committed by this transaction.
    const tid = data.thread_id;
    let anchors = splitAnchors.get(tid);
    if (!anchors) splitAnchors.set(tid, anchors = new Map());
    const pending = findThread(tid)?.pending_request;
    let changed = false;
    for (const id of data.request_ids) {
      anchors.set(id, { from: data.message.id, to: data.before.id });
      const request = pending?.id === id ? pending : null;
      for (const card of [choicesByThread.get(tid)?.get(id), approvalsByThread.get(tid)?.get(id),
          request, request?.approval]) {
        if (card?.source_message_id !== data.message.id) continue;
        card.source_message_id = data.before.id;
        changed = true;
      }
    }
    return changed;
  }

  function applyThreadScopedEvent(type, data) {
    if (data.thread_id) {
      if (type === "queue.updated") {
        confirmComposerEcho(data.thread_id, [], data.queue || []);
        updateComposerQueue(data.thread_id, data.queue || []);
      } else if (type === "message.created") {
        const arr = (state.messagesByThread[data.thread_id] ||= []);
        const existingIdx = arr.findIndex((m) => m.id === data.message?.id);
        if (skipOlderReplay(data.thread_id, arr, existingIdx, data.message)) return;
        if (existingIdx >= 0 && data.message?.status === "streaming") {
          const current = arr[existingIdx];
          if (current.created_at || current.status !== "streaming" || !data.message.created_at) return;
          // Keep the live object, including delta byte offsets and newer progress.
          current.created_at = data.message.created_at;
          reconcileArrival(data.thread_id, arr, current);
          const pane = paneForThread(data.thread_id);
          if (pane) renderMessages(pane, true);
          return;
        }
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
        const movedRequests = moveSplitRequests(data);
        const arr = (state.messagesByThread[data.thread_id] ||= []);
        const liveIdx = arr.findIndex((m) => m.id === live.id);
        // A refresh that already returned the split, or the settled turn, is newer.
        if ((liveIdx >= 0 && (arr[liveIdx].status !== "streaming" ||
              (live.created_at && arr[liveIdx].created_at >= live.created_at))) ||
            (data.before?.id && arr.some((m) => m.id === data.before.id))) {
          const pane = movedRequests && paneForThread(data.thread_id);
          if (pane) renderMessages(pane, true);
          return;
        }
        // A replay can follow a GET that has already paged past the input.
        // Otherwise its matching message.done would be skipped as too old.
        if (skipOlderReplay(data.thread_id, arr, liveIdx, live)) return;
        const before = data.before?.id && !skipOlderReplay(data.thread_id, arr, -1, data.before)
          ? data.before : null;
        if (liveIdx >= 0) {
          if (before) arr.splice(liveIdx, 1, before);
          else arr.splice(liveIdx, 1);
        } else if (before) {
          const inputIdx = arr.findIndex((m) => m.id === data.after_id);
          arr.splice(inputIdx >= 0 ? inputIdx : arr.length, 0, before);
        }
        const inputIdx = data.after_id ? arr.findIndex((m) => m.id === data.after_id) : -1;
        arr.splice(inputIdx >= 0 ? inputIdx + 1 : arr.length, 0, live);
        reconcileArrival(data.thread_id, arr, live);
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
      } else if (type === "message.wait") {
        const m = liveEventMessage(data);
        if (m?.status !== "streaming") return;
        m.wait_started_ms = data.wait_started_ms;
        m.waited_ms = data.waited_ms;
        const pane = paneForThread(data.thread_id);
        if (pane) {
          renderChatHeader(pane);
          renderMessages(pane, true);
        }
        renderSidebarThreads();
      } else if (type === "message.delta") {
        const m = liveEventMessage(data);
        if (m?.status !== "streaming") return;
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
        const m = liveEventMessage(data);
        if (m?.status !== "streaming") return;
        m.content = data.content || "";
        liveContentSizes.delete(m);
        m[LIVE_REPLACEMENT] = Symbol();
        delete m[LIVE_DELTA_ONLY];
        scheduleWorkerPreview(data);
        updateStreamingMessageDom(data.thread_id, data.message_id, true);
      } else if (type === "message.trace") {
        const m = liveEventMessage(data);
        if (m?.status !== "streaming") return;
        m.work_trace = data.work_trace || [];
        scheduleWorkerPreview(data);
        updateStreamingMessageDom(data.thread_id, data.message_id, "trace");
      } else if (type === "message.tool") {
        const m = liveEventMessage(data);
        if (m?.status !== "streaming") return;
        m.tool_calls = data.tool_calls || [];
        m.tool_calls_count = m.tool_calls.length;
        m.tool_calls_omitted = false;
        if (Array.isArray(data.work_trace)) m.work_trace = data.work_trace;
        scheduleWorkerPreview(data);
        updateStreamingMessageDom(data.thread_id, data.message_id, "tools");
      } else if (type === "message.done" || type === "message.updated") {
        const arr = (state.messagesByThread[data.thread_id] ||= []);
        const idx = arr.findIndex((x) => x.id === data.message.id);
        // A fallback notice replayed from before a split still has the live ID.
        if (idx >= 0 && data.message.status === "streaming" &&
            (arr[idx].status !== "streaming" ||
              (data.message.created_at && arr[idx].created_at > data.message.created_at))) return;
        if (skipOlderReplay(data.thread_id, arr, idx, data.message)) return;
        const message = retainLoadedToolCalls(arr[idx], data.message);
        const located = message.created_at && (idx < 0 || arr[idx].created_at !== message.created_at);
        if (idx >= 0) arr[idx] = message;
        else arr.push(message);
        const removed = reconcileArrival(data.thread_id, arr, message);
        const pane = paneForThread(data.thread_id);
        if (pane) {
          const active = getActiveThread(pane);
          const settled = message.status !== "streaming";
          const pinned = settled && pinUnreadArrival(data.thread_id, message);
          if (removed || located || message.runtime_notice || pinned || state.readDividerByThread[data.thread_id] ||
              (settled && (active?.role === "coordinator" || active?.kind === "chat") && message.status !== "interrupted")) {
            renderMessages(pane, true, { smoothArrival: true });
          } else {
            updateStreamingMessageDom(data.thread_id, message.id, false);
          }
          if (settled) markVisibleThreadRead(pane);
        }
        if (state.loadedThreads.has(data.thread_id)) cacheThreadMessages(data.thread_id, arr);
      }
    }
  }

export {
  applyThreadScopedEvent, refreshWsSnapshot, optimisticAttachmentKey, optimisticMatchesServerMessage, createOptimisticUserMessage,
  reconcileServerMessage, clearPostSendSync, schedulePostSendSync, syncConnectionDot, forceReconnectWs,
  verifyWsLiveness, connectWs,
};
