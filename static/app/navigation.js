import { cancelVoice } from "./voice.js";
import { clearComparison } from "./compare.js";
import { rememberChoice, forgetChoices, retainPendingAnchor } from "./choices.js";
import {
  state, $, escHtml, tr, OLDER_LOAD_THRESHOLD_PX, localReplyToByMsgId, localReplyToByQueueId,
  recentDequeuedRepliesByThread, workTraceUserChoice, openWorkToolGroups, CACHE_PREFIX, SUMMARY_REVALIDATED,
  BOOT_CACHED_THREAD, toolCallsByThread, desktopConversations, conversationPanes, paneForThread,
  isPaneVisible, THREAD_ID, projectSnapshotCache, diffReviewDrafts, isDiffModalOpen,
  workerDiffStats, workerDiffStatTimers, workerDiffStatSeq, dismissedGitBars, shared, isChatThreadId, findThread,
} from "./state.js";
import { ensureProjectsMode, chatModeReadThread, chatModeStoreThread } from "./chat-mode.js";
import { setWorkerThreadsOpen, layoutConversations, capturePaneScroll, restorePaneScroll } from "./panes.js";
import {
  statusLabel, threadIndicatorStatus, threadStatusDot, needsUserInput, defaultCoordinator, ownerCoordinator, displayThreadTitle,
} from "./thread-status.js";
import { getThreadLookup, toast } from "./markdown.js";
import {
  writeLocal, readPreference, writePreference, readDraft, cleanupPendingUploadsForThread, readThreadCache,
  cacheThreadMessages, scheduleBootSnapshotSave,
} from "./storage.js";
import { apiJson, displayAuthorLabel } from "./format.js";
import { renderLoadStatus, showThreadSkeleton } from "./loading.js";
import { displayProjectId, renderProjectPicker } from "./projects.js";
import {
  sidebarWorkerActivity, collapsedWorkerPlans, renderWorkerPlan, refreshWorkerPlan, renderThreadItem,
} from "./sidebar.js";
import {
  branchReviews, appliedReviews, refreshSelectedReview, renderChangesBranchReview,
} from "./branch-review.js";
import {
  revealOpenSidebarThread, renderSidebarThreads, recentThreadTitle, openCrossProjectThread, getActiveThread,
} from "./sidebar-threads.js";
import { approvalsByThread, approvalSelections, rememberApproval, jumpToQuestion } from "./approvals.js";
import { clearAskHighlight } from "./ask-highlight.js";
import { renderChatHeader, firstLinePreview } from "./chat-header.js";
import { renderComposerReplyBar } from "./message-blocks.js";
import { closeSelectionToolbar } from "./message-selection.js";
import { hydrateCoordinatorDispatchRows } from "./dispatch.js";
import {
  forgetChannelView, isHiddenTimelineMessage, activeConversationMessages, firstUnreadMessage, advanceSuppressedReadDivider,
  markVisibleThreadRead, prefersReducedMotion, clearMessageJump, scheduleMessageJumpSettle,
  searchMessageScrollTop, alignSearchMessage, leaveReadVisit, landAtReadDivider, messageBottomGap,
  updateScrollBottomButton, syncMessageBottom, getThreadHistoryState, syncHistoryLoader,
  maybeAutoLoadOlderMessages, oldestServerMessage, handleMessageScroll, messagesRenderSignature, renderMessages,
} from "./timeline.js";
import { getDiffThread, syncDiffScopeUI, closeProjectPage, refreshDiff } from "./project-page.js";
import {
  workerPreferenceKey, clearProjectWorkerPreference, rememberWorker, resolveDesktopWorkerId,
  syncActiveProjectSnapshot, setProjectTransition, beginProjectTransition, loadProject, snapshotMessageState,
  mergeThreadMessages, reconcileMessageOrder,
} from "./data.js";
import {
  beginCacheRead, currentCacheRead, finishCacheRead, freshThread, touchLoadedThread,
} from "./freshness.js";
import { optimisticMatchesServerMessage, clearPostSendSync } from "./ws.js";
import { openModal, closeModal } from "./modals.js";
import { setComposerInputValue, focusComposerInput } from "./composer-input.js";
import {
  resizeComposerInput, syncComposerSendReady, setComposerPreview, renderComposerSlashMenu,
} from "./composer.js";
import { closeRuntimePicker } from "./runtime-picker.js";
import { closeWorkerGitMenu, renderWorkerGitBar, scheduleWorkerDiffStat } from "./git-bar.js";
import { renderPendingAttachments } from "./send.js";
import { setSidebarOpen } from "./shell.js";
import { runInitialBootLoad, preview } from "./boot.js";
import { setNotesFront } from "./notes-pane.js";


  function threadIdFromHash() {
    const prefix = "#thread/";
    const hash = window.location.hash;
    const threadId = hash.startsWith(prefix) ? hash.slice(prefix.length) : "";
    return THREAD_ID.test(threadId) ? threadId : null;
  }

  function jumpToThread(threadId, { fromPreview = false, pushHistory = false } = {}) {
    if (fromPreview && !closeModal("modal-file-preview")) return false;
    ensureProjectsMode();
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
    $("quickjump-results").scrollTop = 0;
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
      row.id = `quickjump-thread-${t.id}`;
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
    $("quickjump-results").querySelector(".is-keyboard-active")?.classList.remove("is-keyboard-active");
    $("quickjump-input").removeAttribute("aria-activedescendant");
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
                button.id = `quickjump-message-${hit.message_id}`;
                button.dataset.messageId = hit.message_id;
                const title = [hit.thread_title, displayAuthorLabel(hit), hit.thread_status === "resolved" && statusLabel(hit.thread_status)]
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
            button.id = `quickjump-global-thread-${t.id}`;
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
            button.id = `quickjump-global-message-${hit.message_id}`;
            button.dataset.globalMessageId = hit.message_id;
            button.dataset.threadId = hit.thread_id;
            button.dataset.projectId = hit.project_id;
            const title = [hit.thread_title, displayAuthorLabel(hit), hit.thread_status === "resolved" && statusLabel(hit.thread_status)]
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
    openModal("modal-quickjump");
    renderQuickJumpList(input.value);
    renderQuickJumpSearch();
    input.focus();
  }

  function focusSearchMessage(pane, search, { instant = false } = {}) {
    search.pending = false;
    if (search.aborted) {
      search.pinToTarget = false;
      return;
    }
    const box = pane.el("messages-container");
    const row = box.querySelector(`[data-msg-id="${CSS.escape(search.id)}"]`);
    if (!row) {
      search.pinToTarget = false;
      toast(tr("quickjump.messageUnavailable"));
      return;
    }
    row.tabIndex = -1;
    row.focus({ preventScroll: true });
    pane.pendingMessageSend = null;
    pane.stickToBottom = false;
    pane.messageScrollInputUntil = 0;
    search.pinToTarget = true;
    const targetTop = searchMessageScrollTop(box, row);
    const useInstant = instant || prefersReducedMotion() || typeof box.scrollTo !== "function" ||
      Math.abs(targetTop - box.scrollTop) <= 1;
    clearMessageJump(pane);
    if (useInstant) {
      box.scrollTop = targetTop;
      pane.lastMessageScrollTop = box.scrollTop;
      pane.stickToBottom = messageBottomGap(box) <= 1;
      updateScrollBottomButton(pane, box, true);
      if (pane.stickToBottom) markVisibleThreadRead(pane);
    } else {
      pane.lastMessageScrollTop = box.scrollTop;
      pane.messageJumpTarget = targetTop;
      pane.messageJumpKind = "search";
      box.scrollTo({ top: targetTop, behavior: "smooth" });
      updateScrollBottomButton(pane, box);
      scheduleMessageJumpSettle(pane, box, 420);
    }
    setTimeout(() => {
      if (pane.messageSearch !== search) return;
      search.highlight = false;
      const wasPinned = Boolean(search.pinToTarget);
      search.pinToTarget = false;
      box.querySelector(".message-search-highlight")?.classList.remove("message-search-highlight");
      if (wasPinned && pane.activeThreadId === search.threadId && pane.messageJumpTarget === null && isPaneVisible(pane)) {
        pane.lastMessageScrollTop = box.scrollTop;
        pane.stickToBottom = messageBottomGap(box) <= 1;
        updateScrollBottomButton(pane, box);
        if (pane.stickToBottom) markVisibleThreadRead(pane);
      }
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
    cancelVoice(pane);
    if (pane.comparisonId) clearComparison();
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
    // The invalidated read's finally block no longer owns the indicator.
    const hadLoad = Boolean(pane.loadPhase);
    pane.loadPhase = "";
    if (hadLoad) renderLoadStatus();
    clearMessageJump(pane);
    clearAskHighlight(pane);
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
    closeSelectionToolbar();
    if (navigate) cancelPendingProjectSwitch();
    if (rememberClosed && state.activeProjectId) {
      writePreference(workerPreferenceKey(state.activeProjectId, getActiveThread(conversationPanes.coordinator)), "");
    }
    state.workerMaximized = false;
    setWorkerThreadsOpen(false);
    const { coordinator, worker } = conversationPanes;
    resetConversation(worker);
    shared.focusedPaneName = "coordinator";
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
    if (focus) focusComposerInput(coordinator.el("composer-input"), { preventScroll: true, restoreSelection: true });
  }

  // Only the initiating HTTP action owns navigation. A thread.updated event can
  // arrive on either side of the response, or come from another client entirely.
  async function dismissResolvedThread(thread, navigation) {
    if (navigation !== state.projectLoadSeq || state.activeProjectId !== thread.project_id ||
        state.projectPageOpen || thread.is_default) return;
    const pane = paneForThread(thread.id);
    if (!pane) return;
    if (pane === conversationPanes.worker && desktopConversations?.matches) {
      closeWorkerConversation({ navigate: true, focus: true, rememberClosed: true });
      return;
    }
    const target = pane === conversationPanes.worker
      ? ownerCoordinator(getActiveThread(pane), state.threads)
      : defaultCoordinator(state.threads);
    if (!target) return;
    setSidebarOpen(false);
    // Selecting the worker's owner also records an explicit close on mobile.
    await selectThread(target.id, { pushHistory: true, keepWorker: false });
  }

  async function selectThread(threadId, { question = false, messageId = "", pushHistory = false,
    keepWorker = true, keepProjectPage = false, restoreWorkerId = null, refresh = false,
    revealSidebar = true, cancelPendingSwitch = pushHistory, allowCached = false, speculativeThread = null } = {}) {
    ensureProjectsMode();
    const thread = state.threads.find((item) => item.id === threadId);
    if (!thread) return;
    closeSelectionToolbar();
    if (cancelPendingSwitch) cancelPendingProjectSwitch();
    if (!keepProjectPage && state.projectPageOpen) closeProjectPage({ restoreFocus: false });
    setWorkerThreadsOpen(false);
    if (thread.role === "coordinator" && state.workerMaximized) state.workerMaximized = false;
    const { coordinator, worker } = conversationPanes;
    const pane = thread.role === "worker" ? worker : coordinator;
    if (worker.comparisonId && (pane === worker || !refresh)) clearComparison();
    const sibling = ownerCoordinator(thread, state.threads);
    const loads = [];
    const hydration = { deferSidebar: true, refresh: refresh || !allowCached, speculativeThread };
    shared.focusedPaneName = pane === worker || worker.comparisonId ? "worker" : "coordinator";
    // Opening a thread, from any route (sidebar, link, history, another project), brings a
    // worker in front of notes that share its side; on a phone it shows the chat. A refresh
    // of the thread already on screen leaves the notes where they are.
    if (!refresh && (pane === worker || !desktopConversations?.matches)) setNotesFront(false);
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
          loads.push(hydratePane(worker, restored.id, hydration));
        }
      } else if (worker.activeThreadId) {
        closeWorkerConversation({ deferSidebar: true, rememberClosed: !otherOwner && cancelPendingSwitch });
      }
    }
    if (pane === worker && sibling && (coordinator.activeThreadId !== sibling.id || refresh)) {
      loads.push(hydratePane(coordinator, sibling.id, hydration));
    }
    if (pane.activeThreadId !== threadId || messageId || refresh) {
      loads.push(hydratePane(pane, threadId, { ...hydration, question, messageId }));
    } else if (question) {
      loads.push(jumpToQuestion(pane, threadId).catch((err) => toast(tr("error.failed", { msg: err.message }))));
    }
    if (worker.activeThreadId) rememberWorker(state.activeProjectId, getActiveThread(worker));
    layoutConversations();
    writeThreadLocation(threadId, pushHistory);
    renderSidebarThreads();
    if (revealSidebar) revealOpenSidebarThread(threadId);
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

  function rememberThreadRequests(res) {
    for (const choice of res.choices || []) rememberChoice(choice);
    rememberChoice(res.thread.pending_request);
    for (const approval of res.approvals || []) rememberApproval(approval);
    if (res.thread.pending_request?.approval) rememberApproval(res.thread.pending_request.approval);
  }

  // Populate an unopened transcript without entering a read visit. The summary
  // owns the read watermark, including any intervening thread.read event.
  function installPrefetchedThread(res, read) {
    const id = res.thread.id;
    state.messagesByThread[id] = reconcileMessageOrder(res.messages || [], res.thread);
    state.queueByThread[id] = res.queue || [];
    const history = getThreadHistoryState(id);
    history.previousMessageId = res.previous_message_id || "";
    history.hasMore = res.has_more ?? Boolean(history.previousMessageId);
    rememberThreadRequests(res);
    finishCacheRead(read, history);
    touchLoadedThread(id);
  }

  async function readPaneThread(pane, threadId, reqSeq, threadAtRequest, search, speculative) {
    const queueAtRequest = state.queueByThread[threadId];
    const messagesAtRequest = snapshotMessageState(state.messagesByThread[threadId]);
    if (state.historyByThread[threadId]) state.historyByThread[threadId].dirty = true;
    let read;
    try {
      let res;
      if (!search && speculative?.id === threadId && currentCacheRead(speculative.read)) {
        const candidate = await speculative.promise;
        if (reqSeq !== pane.selectSeq || pane.activeThreadId !== threadId) return;
        if (currentCacheRead(speculative.read) && candidate?.thread?.id === threadId &&
            candidate.thread.project_id === state.activeProjectId &&
            (!threadAtRequest?.updated_at || String(candidate.thread.updated_at || "") >= String(threadAtRequest.updated_at))) {
          read = speculative.read;
          res = candidate;
        }
      }
      if (!res) {
        read = beginCacheRead(threadId);
        const query = search ? `?message_id=${encodeURIComponent(search.id)}` : "";
        res = isChatThreadId(threadId) ? await chatModeReadThread(threadId) : await apiJson(`/api/threads/${threadId}${query}`);
      }
      if (reqSeq !== pane.selectSeq || pane.activeThreadId !== threadId) return;
      retainPendingAnchor(res.thread);
      const chatThread = isChatThreadId(threadId);
      const idx = chatThread ? -1 : state.threads.findIndex((t) => t.id === threadId);
      const existingThread = chatThread ? findThread(threadId) : (idx >= 0 ? state.threads[idx] : null);
      if (chatThread) {
        chatModeStoreThread(res.thread);
      } else if (idx >= 0 && (existingThread === threadAtRequest || existingThread?.[BOOT_CACHED_THREAD] ||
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
      const prevOldestId = oldestServerMessage(existingNonOptimistic)?.id || "";
      const serverPrevId = typeof res.previous_message_id === "string" ? res.previous_message_id : "";
      const serverHasMore = typeof res.has_more === "boolean" ? res.has_more : Boolean(serverPrevId);
      const currentThread = (chatThread ? existingThread : state.threads[idx]) || res.thread;
      const mergedMsgs = mergeThreadMessages(existingNonOptimistic, incomingMsgs, messagesAtRequest, {
        previousMessageId: serverPrevId,
        preserveOlderPrefix: hadLoadedHistory,
        // An intervening summary may have newer metadata but no activity flag.
        thread: res.thread.is_running ? res.thread : currentThread,
      });
      // Keep the newer metadata. Restore activity only if a settlement did
      // not already replace the stream while the request was in flight.
      if (idx >= 0 && res.thread.is_running && currentThread.status === "waiting_user" &&
          currentThread.is_running == null && mergedMsgs.some(m => m.status === "streaming")) {
        state.threads[idx] = { ...currentThread, is_running: true };
        syncActiveProjectSnapshot();
      }
      for (const opt of keepUnmatchedOptimistic) {
        if (!mergedMsgs.some((m) => m.id === opt.id)) mergedMsgs.push(opt);
      }
      // Reconciliation can discard a superseded stream at the page boundary.
      const incomingIds = new Set(incomingMsgs.map(m => m.id));
      const oldestIncomingId = mergedMsgs.find(m => incomingIds.has(m.id))?.id || "";
      const oldestMergedServer = oldestServerMessage(mergedMsgs);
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
      rememberThreadRequests(res);
      finishCacheRead(read, history);
      return res;
    } finally {
      finishCacheRead(read);
    }
  }

  async function hydratePane(pane, threadId, {
    question = false, messageId = "", deferSidebar = false, refresh = true, speculativeThread = null,
  } = {}) {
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
      clearAskHighlight(pane);
      const box = pane.el("messages-container");
      box.scrollTop = 0;
      pane.lastMessageScrollTop = box.scrollTop;
    }
    const search = messageId
      ? { threadId, id: messageId, earlier: [], highlight: true, pending: true, pinToTarget: false, aborted: false }
      : null;
    pane.messageSearch = search;
    if (pane.activeThreadId !== threadId) cancelVoice(pane);
    pane.activeThreadId = threadId;
    if (!deferSidebar) {
      layoutConversations();
      renderSidebarThreads();
    }
    // Immediate optimistic render so switching threads feels instant
    const localThread = findThread(threadId);
    const svp = state.svp?.thread_id === threadId && state.svp.project_id === state.activeProjectId
      ? state.svp : null;
    if (svp) delete svp.inFlight;
    const reuse = !refresh && !svp && !search && freshThread(localThread);
    // Worktree changes on disk are independent of transcript freshness.
    if (!isChatThreadId(threadId)) void refreshSelectedReview(threadId).catch(() => {});
    if (pane === conversationPanes.worker) scheduleWorkerDiffStat(threadId, { delay: 0 });
    const cachedEntry = state.loadedThreads.has(threadId) ? null : (!search && svp?.preview) || readThreadCache(threadId);
    pane.cachedMessages = cachedEntry?.messages ?? null;
    pane.cachedHasMore = Boolean(cachedEntry?.hasMore);
    renderChatHeader(pane);
    if (switched) {
      setComposerInputValue(pane.el("composer-input"), readDraft(threadId));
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
      if (search && switched) alignSearchMessage(pane, pane.el("messages-container"));
    } else {
      pane.lastRenderedSignature = "";
      syncHistoryLoader(pane, { preserveScroll: false });
      showThreadSkeleton(pane);
      refreshWorkerPlan(pane, getActiveThread(pane));
    }

    const threadAtRequest = localThread;
    const sidebarSnapBefore = sidebarThreadKey(threadAtRequest);
    try {
      if (reuse) {
        // Both panes are selected synchronously. Let layoutConversations set
        // mobile/split visibility before a visit can advance a read marker.
        await Promise.resolve();
        if (reqSeq !== pane.selectSeq || pane.activeThreadId !== threadId) return;
      } else {
        pane.loadPhase = pane.cachedMessages || state.messagesByThread[threadId] ? "refreshing" : "loading";
        renderLoadStatus();
        const res = await readPaneThread(pane, threadId, reqSeq, threadAtRequest, search, speculativeThread);
        if (!res || reqSeq !== pane.selectSeq || pane.activeThreadId !== threadId) return;
        if (svp) delete svp.preview;
        pane.cachedMessages = null;
        pane.cachedHasMore = false;
        if (search && !search.aborted) search.earlier = res.earlier_messages || [];
      }
      touchLoadedThread(threadId);
      const history = getThreadHistoryState(threadId);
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
      const canLandAtDivider = !search && previousScroll?.stick !== false && (switched || pane.stickToBottom);
      let renderOutcome = null;
      if (nextSig !== pane.lastRenderedSignature) {
        renderOutcome = renderMessages(pane, true, {
          smoothArrival: !switched,
          deferDividerLanding: opening && canLandAtDivider && Boolean(state.readDividerByThread[threadId]),
        });
      } else {
        syncHistoryLoader(pane);
        refreshWorkerPlan(pane, thread);
        if (!pane.externalView && thread?.role === "coordinator") {
          hydrateCoordinatorDispatchRows(pane, threadId, messages, getThreadLookup());
        }
      }
      if (search) {
        if (!search.aborted) {
          focusSearchMessage(pane, search, { instant: switched });
        } else {
          markVisibleThreadRead(pane);
          if (pane.pendingOlderAutoLoad) {
            pane.pendingOlderAutoLoad = false;
            const box = pane.el("messages-container");
            if (isPaneVisible(pane) && !pane.stickToBottom && box && box.scrollTop <= OLDER_LOAD_THRESHOLD_PX) {
              maybeAutoLoadOlderMessages(pane);
            }
          }
        }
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
      if (!reuse) cacheThreadMessages(threadId, state.messagesByThread[threadId]);
      if (isDiffModalOpen() && threadId === getDiffThread()?.id) void refreshDiff();
    } catch (err) {
      if (reqSeq !== pane.selectSeq) return;
      if (search && pane.messageSearch === search) {
        search.pending = false;
        search.pinToTarget = false;
      }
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
    } finally {
      if (reqSeq === pane.selectSeq) {
        pane.loadPhase = "";
        renderLoadStatus();
      }
    }
  }

  function forgetThread(threadId, { keepSelection = false } = {}) {
    if (shared.compactModalState?.threadId === threadId) closeModal("modal-compact-session");
    if (shared.resetModalState?.threadId === threadId) closeModal("modal-reset-session");
    clearProjectWorkerPreference(state.activeProjectId, threadId);
    forgetChannelView(threadId);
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
    forgetChoices(threadId);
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
    state.cacheReads.delete(threadId);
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

export {
  threadIdFromHash, jumpToThread, renderQuickJumpList, cancelQuickJumpSearch, renderQuickJumpSearch,
  openQuickJump, conversationHistoryKey, conversationHistoryPosition, writeThreadLocation, resetConversation,
  closeWorkerConversation, dismissResolvedThread, selectThread, openThreadLocation, sidebarThreadKey, hydratePane, installPrefetchedThread, forgetThread,
  pinUnreadArrival,
};
