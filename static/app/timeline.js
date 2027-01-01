import { messageChoices, choiceSignature, choiceAnswerFor } from "./choices.js";
import {
  state, $, escHtml, i18n, tr, CHEVRON_SVG, REOPEN_SVG, CLOSE_SVG, HISTORY_UP_SVG, HISTORY_SPINNER_SVG,
  OLDER_LOAD_THRESHOLD_PX, OLDER_MESSAGES_PAGE_LIMIT, localReplyToByMsgId,
  paneForThread, isChatMode, isPaneVisible, conversationPanes, findThread, threadApiPath, isChatThreadId,
} from "./state.js";
import { getThreadLookup, renderMessageMarkdown, toast } from "./markdown.js";
import { apiJson, shortTime, localDateKey, formatDateDividerLabel, buildDateDivider } from "./format.js";
import { renderWorkerPlan } from "./sidebar.js";
import { renderSidebarThreads, getActiveThread } from "./sidebar-threads.js";
import { approvalsByThread, isSilentPolicyApproval, messageApprovals } from "./approvals.js";
import { syncAskHighlight } from "./ask-highlight.js";
import { renderComposerQueue } from "./composer.js";
import {
  toolCallsCount, hasWorkTrace, captureLiveCapsuleSnapshot, animateLiveCapsuleHandoff,
  syncLiveWorkTimers, buildActivityElement,
} from "./work-trace.js";
import {
  parseWorkerReport, canMarkMessageUnread, normalizeReplyTo, blockMoreMenuState, closeBlockMoreMenu,
  decorateAssistantBlocks,
} from "./message-blocks.js";
import {
  extractDispatchedThreads, hydrateCoordinatorDispatchRows, syncMessageDispatchRows, dispatchPopoverState,
  hideDispatchPlanPopover,
} from "./dispatch.js";
import {
  hasPendingImages, renderMessageElement, bindMessageActions, isIntermediateCheckin,
} from "./message-element.js";
import { scheduleProjectCountsRefresh, syncActiveProjectSnapshot, snapshotMessageState, mergeThreadMessages, reconcileMessageOrder } from "./data.js";
import { preview } from "./boot.js";


  function isHiddenApprovalWakeupMsg(m) {
    if (!m || m.role !== "user" || m.choice_request_id || m.attachments?.length) return false;
    const text = String(m.content || "").trim();
    if (text !== "Approval approved." && text !== "Approval denied.") return false;
    if (typeof m.hidden_context === "string" && m.hidden_context) {
      return m.hidden_context.startsWith("Approval ") ||
        m.hidden_context.startsWith("The authenticated owner approved the federated draft.") ||
        m.hidden_context.startsWith("The authenticated owner denied the federated draft.");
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
    return m.role === "assistant" && m.status === "interrupted" && !m.channel_origin?.outbound &&
      !visibleMessageContent(m).trim() && !m.attachments?.length && !messageApprovals(m).length && !messageChoices(m).length &&
      (threadRole !== "coordinator" ||
        !extractDispatchedThreads(m, threadLookup || getThreadLookup(), m.thread_id).length);
  }

  function visibleChoiceSourceIds(messages, threadRole, threadLookup) {
    const assistants = new Set();
    for (const m of messages) {
      if (m.role === "assistant" && !m.remote_peer && !isHiddenTimelineMessage(m, threadRole, threadLookup)) {
        assistants.add(m.id);
      }
    }
    return assistants;
  }

  function visibleTimelineMessages(messages, threadRole, boundaryId, threadLookup = getThreadLookup(), answerIds) {
    const visible = [];
    // Older transcripts can still have the card after its answer.
    const assistants = visibleChoiceSourceIds(messages, threadRole, threadLookup);
    let start = -1;
    let seenBoundary = false;
    for (const [index, m] of messages.entries()) {
      if (m.id === boundaryId) seenBoundary = true;
      if (isHiddenTimelineMessage(m, threadRole, threadLookup)) continue;
      const answer = choiceAnswerFor(m, messages[index - 1]);
      if (answer && assistants.has(answer.source_message_id)) {
        answerIds?.set(answer.id, m.id);
        continue;
      }
      if (seenBoundary && start < 0) start = visible.length;
      visible.push(m);
    }
    return { visible, start };
  }

  function isBackgroundActivityMsg(m, ctx) {
    if (m.remote_peer || m.role?.startsWith("remote_peer_")) return false;
    return m.role === "worker_report" || isIntermediateCheckin(m, ctx);
  }

  function timelineMessageContext(messages, index, threadRole) {
    return {
      threadRole,
      prevRole: messages[index - 1]?.role,
      isLast: index === messages.length - 1,
    };
  }

  function groupTimelineItems(msgs, threadRole, dividerMessageId, threadLookup, answerIds) {
    const { visible, start } = visibleTimelineMessages(msgs, threadRole, dividerMessageId, threadLookup, answerIds);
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
        !pane.messageSearch.aborted &&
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
      // Previews only contain settled rows. Replayed progress for one of
      // their IDs cannot make it live again while the page is loading.
      if (m.status === "streaming" && display.has(m.id)) continue;
      display.set(m.id, m);
    }
    return reconcileMessageOrder(Array.from(display.values()), getActiveThread(pane));
  }

  const externalViewThreads = new Set();

  function forgetChannelView(threadId) {
    externalViewThreads.delete(threadId);
  }

  function isExternalMessage(m) {
    const { source, outbound } = m.channel_origin || {};
    return outbound?.mode !== "silent" && Boolean(source || m.role === "channel_outbound" ||
      (m.role === "assistant" && outbound));
  }

  function syncChannelView(pane, thread, messages = activeConversationMessages(pane)) {
    const group = pane.el("channel-view");
    if (!group) return false;
    const id = pane.activeThreadId;
    const search = pane.messageSearch?.threadId === id ? pane.messageSearch : null;
    const earlier = search?.earlier || [];
    const available = id && !isChatMode() && (thread?.channel_running_mode ||
      messages.some(isExternalMessage) || earlier.some(isExternalMessage));
    group.classList.toggle("hidden", !available);
    if (!available) return false;

    if (search?.pending && externalViewThreads.has(id)) {
      const target = messages.find(m => m.id === search.id) || earlier.find(m => m.id === search.id);
      if (target && !isExternalMessage(target)) externalViewThreads.delete(id);
    }
    const external = externalViewThreads.has(id);
    const [allButton, externalButton] = group.children;
    allButton.setAttribute("aria-pressed", String(!external));
    externalButton.setAttribute("aria-pressed", String(external));
    allButton.onclick ||= () => setChannelView(pane, false);
    externalButton.onclick ||= () => setChannelView(pane, true);
    return external;
  }

  function setChannelView(pane, external) {
    const id = pane.activeThreadId;
    if (externalViewThreads.has(id) === external) return;
    if (external) externalViewThreads.add(id);
    else externalViewThreads.delete(id);
    releaseSearchFocus(pane);
    if (pane.messageSearch) pane.messageSearch.highlight = false;
    clearMessageJump(pane);
    renderMessages(pane);
  }

  function isUnreadMessage(message) {
    return message.role !== "user" && message.role !== "peer_audit" && message.role !== "handoff" && message.status !== "streaming";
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
          !hasWorkTrace(message) && !messageApprovals(message).length && !messageChoices(message).length &&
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
      if (thread.role === "coordinator" && threadAtRequest?.unread_count !== thread.unread_count) scheduleProjectCountsRefresh("thread.read");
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

  function searchMessageScrollTop(box, row) {
    const viewport = box.getBoundingClientRect();
    const target = row.getBoundingClientRect();
    const padding = Math.max(12, (viewport.height - target.height) / 2);
    return Math.max(0, Math.min(maxMessageScrollTop(box), box.scrollTop + target.top - viewport.top - padding));
  }

  function releaseSearchFocus(pane, { abort = true } = {}) {
    const search = pane?.messageSearch;
    if (!search) return;
    if (abort && search.pending) {
      search.aborted = true;
      search.highlight = false;
      pane.el?.("messages-container")?.querySelector(".message-search-highlight")
        ?.classList.remove("message-search-highlight");
    }
    search.pending = false;
    search.pinToTarget = false;
  }

  function alignSearchMessage(pane, box) {
    const search = pane?.messageSearch;
    if (!search || search.threadId !== pane.activeThreadId || !isPaneVisible(pane)) return false;
    const row = box.querySelector(`[data-msg-id="${CSS.escape(search.id)}"]`);
    if (!row?.getClientRects?.().length) return false;
    const targetTop = searchMessageScrollTop(box, row);
    if (Math.abs(box.scrollTop - targetTop) > 1) {
      box.scrollTop = targetTop;
    }
    pane.lastMessageScrollTop = box.scrollTop;
    pane.stickToBottom = messageBottomGap(box) <= 1;
    updateScrollBottomButton(pane, box);
    return true;
  }

  function finalizeMessageJump(pane, box) {
    const kind = pane.messageJumpKind;
    clearMessageJump(pane);
    if (kind === "search") {
      alignSearchMessage(pane, box);
      if (pane.stickToBottom) markVisibleThreadRead(pane);
      return;
    }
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
      const stillMoving = Math.abs(box.scrollTop - pane.lastMessageScrollTop) > 1 && (
        pane.messageJumpKind === "search"
          ? Math.abs(box.scrollTop - target) > 1
          : box.scrollTop < target - 1
      );
      if (stillMoving) {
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
    const threadLookup = isChatThreadId(pane.activeThreadId) ? new Map() : getThreadLookup();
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
      const fold = body?.closest?.("details");
      if (body && !body.hidden && (!fold || fold.open)) {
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
    if (pane.messageJumpTarget === null && pane.messageSearch?.pinToTarget &&
        pane.messageSearch.threadId === pane.activeThreadId) {
      alignSearchMessage(pane, box);
      return;
    }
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
    if (pane.messageSearch?.threadId === threadId && (pane.messageSearch.pending || pane.messageSearch.pinToTarget)) {
      return false;
    }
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

  function oldestServerMessage(messages) {
    return messages.find((m) => !m._optimistic && m.id && m.created_at);
  }

  async function loadOlderMessages(pane, { fromScroll = false } = {}) {
    const threadId = pane?.activeThreadId;
    if (!threadId) return false;
    if (!fromScroll) {
      pane.stickToBottom = false;
      pane.pendingMessageSend = null;
      releaseSearchFocus(pane, { abort: true });
      clearMessageJump(pane);
    }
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
    const oldestServerMsg = oldestServerMessage(currentMsgs);
    if (!oldestServerMsg) {
      history.hasMore = false;
      history.previousMessageId = "";
      syncHistoryLoaderForThread(threadId);
      return false;
    }
    const beforeId = oldestServerMsg.id;
    const pending = snapshotMessageState(currentMsgs.filter((m) => !m.created_at));
    history.loading = true;
    history.error = false;
    const reqSeq = ++history.seq;
    syncHistoryLoaderForThread(threadId);
    try {
      const query = new URLSearchParams({
        before: beforeId,
        limit: String(OLDER_MESSAGES_PAGE_LIMIT),
      });
      if (isChatThreadId(threadId)) query.set("include_tool_calls", "1");
      const res = await apiJson(threadApiPath(threadId, `/messages?${query}`));
      if (state.historyByThread[threadId] !== history || history.seq !== reqSeq || !state.loadedThreads.has(threadId)) {
        return false;
      }
      const latestMsgs = state.messagesByThread[threadId] || [];
      const currentOldest = oldestServerMessage(latestMsgs);
      if (!currentOldest || currentOldest.id !== beforeId) {
        history.loading = false;
        syncHistoryLoaderForThread(threadId);
        return false;
      }
      const existingIds = new Set(latestMsgs.filter((m) => m.created_at).map((m) => m.id));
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
        // This page may be the first server record for a live placeholder.
        const pageIds = new Set(olderMsgs.map((m) => m.id));
        const overlap = latestMsgs.filter((m) => pageIds.has(m.id));
        const page = mergeThreadMessages(overlap, olderMsgs, pending);
        const combined = [...page, ...latestMsgs.filter((m) => !pageIds.has(m.id))];
        state.messagesByThread[threadId] = reconcileMessageOrder(combined, findThread(threadId));
      }
      const activePane = paneForThread(threadId);
      if (activePane) {
        if (activePane.readVisit?.ready) {
          activePane.readVisit.previousMessageId = nextPrevId;
        }
        if (olderMsgs.length) {
          renderMessages(activePane, true, { preserveHeightDelta: true });
          if (state.queueByThread[threadId]?.length) renderComposerQueue(activePane);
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
    if (pane.messageJumpTarget !== null) {
      const clampedTarget = Math.min(pane.messageJumpTarget, maxTop);
      const movingTowardTarget = pane.messageJumpKind === "search"
        ? Math.abs(clampedTarget - top) <= Math.abs(clampedTarget - Math.min(previousTop, maxTop)) + 1
        : top >= Math.min(previousTop, maxTop);
      if (movingTowardTarget) {
        // Smooth scrolling emits intermediate positions far from the target.
        const reached = pane.messageJumpKind === "search"
          ? Math.abs(top - clampedTarget) <= 1
          : top >= clampedTarget - 1;
        if (reached) {
          finalizeMessageJump(pane, box);
        } else if (fromScrollEvent) {
          scheduleMessageJumpSettle(pane, box, 220);
        }
        return;
      }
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
      if (fromScrollEvent && (recentInput || (upwardToTop && !pane.messageSearch?.pinToTarget))) {
        releaseSearchFocus(pane, { abort: true });
      }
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
    releaseSearchFocus(pane, { abort: true });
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

  // A width change rewraps the text above the viewport while scrollTop stays put (the transcript
  // sets overflow-anchor: none), pushing the line being read off screen. Remember that line, as a
  // block plus the fraction of it already scrolled past, and put it back after the reflow.
  function captureReadingAnchor(pane, box) {
    if (!isPaneVisible(pane) || !box.clientWidth) return null;
    const base = { scrollTop: box.scrollTop, width: box.clientWidth };
    if (pane.stickToBottom || isAtMessageBottom(messageBottomGap(box))) return { ...base, pinned: true };
    if (box.scrollTop <= 0) return null;
    const viewport = box.getBoundingClientRect();
    for (const row of box.querySelectorAll("[data-msg-id]")) {
      let rect = row.getBoundingClientRect();
      if (!rect.height || rect.bottom <= viewport.top) continue;
      if (rect.top >= viewport.bottom) break;
      let target = row;
      for (const block of row.querySelectorAll(".md-block")) {
        const blockRect = block.getBoundingClientRect();
        if (!blockRect.height || blockRect.bottom <= viewport.top) continue;
        target = block;
        rect = blockRect;
        break;
      }
      const offset = rect.top - viewport.top;
      return {
        ...base, pinned: false, el: target, msgId: row.dataset.msgId,
        blockIdx: target === row ? null : target.dataset.blockIdx,
        offset, fraction: offset < 0 ? Math.min(1, -offset / rect.height) : 0,
      };
    }
    return null;
  }

  function restoreReadingAnchor(pane, box, anchor) {
    if (!anchor || !isPaneVisible(pane) || !box.clientWidth) return;
    if (anchor.pinned) {
      pane.stickToBottom = true;
      syncMessageBottom(pane, box);
      return;
    }
    let el = anchor.el?.isConnected ? anchor.el : null;
    if (!el) {
      const row = box.querySelector(`[data-msg-id="${CSS.escape(anchor.msgId)}"]`);
      el = anchor.blockIdx === null ? row : row?.querySelector(`.md-block[data-block-idx="${CSS.escape(anchor.blockIdx)}"]`);
    }
    if (!el?.getClientRects().length) return;
    const rect = el.getBoundingClientRect();
    const offset = anchor.offset < 0 ? -anchor.fraction * rect.height : anchor.offset;
    box.scrollTop = Math.max(0, box.scrollTop + rect.top - box.getBoundingClientRect().top - offset);
    // Recording the new position keeps the scroll listener from reading this as the user leaving the bottom.
    pane.lastMessageScrollTop = box.scrollTop;
    syncMessageBottom(pane, box);
  }

  // Runs a layout change that may resize the visible conversations and keeps each one's reading
  // position (or its pin to the bottom) across it.
  let keepReadingDepth = 0;
  function keepReadingPosition(change, panes = Object.values(conversationPanes)) {
    // Nested layout changes (the sidebar fold re-lays out the split) ride on the outermost capture.
    if (keepReadingDepth > 0) return change();
    keepReadingDepth++;
    const held = [];
    try {
      for (const pane of panes) {
        const box = pane.el("messages-container");
        if (!box) continue;
        // A width change the browser made on its own (window resize) is settled before ours is added.
        reflowReadingWidth(pane, box);
        held.push({ pane, box, anchor: captureReadingAnchor(pane, box), width: box.clientWidth });
      }
      return change();
    } finally {
      keepReadingDepth--;
      for (const { pane, box, anchor, width } of held) {
        const now = box.clientWidth;
        if (anchor && now !== width) restoreReadingAnchor(pane, box, anchor);
        pane.readingWidth = now;
        sampleReadingAnchor(pane, box);
      }
    }
  }

  // Resizes that no code of ours drives (the browser window) reflow before any observer runs, so the
  // anchor is sampled once scrolling settles and used only while the scroll position is still its own.
  function sampleReadingAnchor(pane, box) {
    clearTimeout(pane.readingSampleTimer);
    pane.readingSampleTimer = setTimeout(() => { pane.readingSample = captureReadingAnchor(pane, box); }, 120);
  }

  // Widening a window can make the browser clamp scrollTop down to the new maximum before any
  // observer runs, so a position at that maximum still counts as the sampled one.
  function readingScrollIsOwn(sample, box) {
    if (sample.scrollTop === box.scrollTop) return true;
    const maxScroll = box.scrollHeight - box.clientHeight;
    return maxScroll < sample.scrollTop && Math.abs(box.scrollTop - maxScroll) <= 2;
  }

  function reflowReadingWidth(pane, box) {
    const width = box.clientWidth;
    const previous = pane.readingWidth;
    if (width === previous) return;
    pane.readingWidth = width;
    const sample = pane.readingSample;
    pane.readingSample = null;
    if (previous && sample?.width === previous && (sample.pinned ? pane.stickToBottom : readingScrollIsOwn(sample, box))) {
      restoreReadingAnchor(pane, box, sample);
    }
    pane.readingSample = captureReadingAnchor(pane, box);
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
    const t = findThread(threadId);
    const boundary = state.readDividerByThread[threadId];
    const search = pane.messageSearch?.threadId === threadId ? pane.messageSearch : null;
    const approvals = approvalsByThread.get(threadId);
    const approvalSig = approvals
      ? [...approvals.values()]
          .filter((a) => !isSilentPolicyApproval(a))
          .map((a) => `${a.id}:${a.source_message_id}:${a.decision || ""}:${a.decision_source || ""}:${a.updated_at || ""}`)
          .sort().join(",")
      : "";
    const msgSig = (msgs || []).map((m) => {
      const rt = m.reply_to || localReplyToByMsgId.get(m.id);
      return [
        m.id,
        m.role,
        m.choice_request_id || "",
        m.status,
        m._optimistic ? 1 : 0,
        m.peer ? hashText(JSON.stringify(m.peer)) : 0,
        m.remote_peer ? hashText(JSON.stringify(m.remote_peer)) : 0,
        m.channel_origin ? hashText(JSON.stringify(m.channel_origin)) : 0,
        (m.content || "").length,
        hashText(m.content),
        toolCallsCount(m),
        m.tool_calls_omitted ? 1 : 0,
        Array.isArray(m.work_trace) ? m.work_trace.length : 0,
        Array.isArray(m.work_trace) && m.work_trace.length ? hashText(JSON.stringify(m.work_trace)) : 0,
        Number(m.worked_ms) || 0, m.wait_started_ms || 0, m.waited_ms || 0,
        Array.isArray(m.dispatched_threads)
          ? m.dispatched_threads.map((d) => d?.id || d?.thread_id || "").join(",")
          : "",
        Array.isArray(m.attachments) && m.attachments.length
          ? m.attachments.map((a) => `${a.id}:${a.filename || ""}:${a.size_bytes || 0}:${a.is_image ? 1 : 0}:${a.mime_type || ""}`).join(",")
          : "",
        (m.thinking || "").length,
        m.hidden_context ? 2 : m.has_hidden_context ? 1 : 0,
        rt ? `${rt.message_id}:${rt.block_index ?? ""}:${hashText(rt.excerpt || "")}` : "",
        m.created_at || "",
        m.updated_at || "",
      ].join(":");
    }).join("|");
    return JSON.stringify([
      threadId || "",
      t?.role || "",
      t?.channel_running_mode || "",
      !isChatMode() && externalViewThreads.has(threadId),
      t?.status || "",
      t?.last_read_message_id ?? null,
      t ? Boolean(t.read_watermark_set) : null,
      boundary ? `${boundary.messageId}:${boundary.manual ? 1 : 0}` : "",
      search ? `${search.id}:${search.highlight ? 1 : 0}:${search.earlier?.length || 0}` : "",
      i18n?.getLang() || "",
      localDateKey(Date.now()),
      state.approvalDecisions ? 1 : 0,
      approvalSig, choiceSignature(threadId),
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
      m.remote_peer ? hashText(JSON.stringify(m.remote_peer)) : 0,
      m.author_label || "",
      m.channel_origin ? hashText(JSON.stringify(m.channel_origin)) : 0,
      JSON.stringify(m.runtime_notice),
      (m.content || "").length,
      hashText(m.content),
      toolCallsCount(m),
      m.tool_calls_omitted ? 1 : 0,
      tcs,
      wt,
      Number(m.worked_ms) || 0, m.wait_started_ms || 0, m.waited_ms || 0,
      dispatchedIds,
      atts,
      (m.thinking || "").length,
      m.thinking ? hashText(m.thinking) : 0,
      hiddenCtx,
      rt ? `${rt.message_id}:${rt.block_index ?? ""}:${rt.author_label || ""}:${hashText(rt.excerpt || "")}` : "",
      m.created_at || "",
      isIntermediateCheckin(m, ctx) ? 1 : 0,
      canMarkMessageUnread(pane, m) ? 1 : 0,
      approvalKey, choiceSignature(pane.activeThreadId, m, pane.choiceAnswerIds),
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
      pane.externalView,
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

  function findDirectChild(parent, className) {
    const kids = parent?.children;
    if (!kids) return null;
    for (let i = 0; i < kids.length; i++) {
      if (kids[i]?.classList?.contains(className)) return kids[i];
    }
    return null;
  }

  function findLiveCapsule(wrap) {
    if (!wrap) return null;
    const fold = findDirectChild(wrap, "activity-fold");
    if (fold?.classList?.contains("is-live")) {
      const summary = findDirectChild(fold, "work-trace-summary") || fold.querySelector?.("summary");
      if (summary && !summary.classList?.contains("is-waiting")) return summary;
    }
    const liveStatus = findDirectChild(wrap, "work-live-status");
    if (liveStatus && !liveStatus.classList?.contains("is-waiting")) return liveStatus;
    return null;
  }

  function isPaneMotionVisible(pane) {
    if (typeof document !== "undefined" && document.hidden) return false;
    return !pane || isPaneVisible(pane);
  }

  function markBubbleReveal(bubble, pane) {
    if (!bubble?.classList || !isPaneMotionVisible(pane) || prefersReducedMotion()) return;
    bubble.classList.add("msg-bubble-reveal");
    let cleaned = false;
    const cleanup = () => {
      if (cleaned) return;
      cleaned = true;
      bubble.classList.remove("msg-bubble-reveal");
    };
    bubble.addEventListener?.("animationend", cleanup, { once: true });
    setTimeout(cleanup, 360);
  }

  function markCapsuleEnter(capsule, pane) {
    if (!capsule?.classList || !isPaneMotionVisible(pane) || prefersReducedMotion()) return;
    capsule.classList.add("work-capsule-enter");
    let cleaned = false;
    const cleanup = () => {
      if (cleaned) return;
      cleaned = true;
      capsule.classList.remove("work-capsule-enter");
    };
    capsule.addEventListener?.("animationend", cleanup, { once: true });
    setTimeout(cleanup, 340);
  }

  function captureMessageMotionState(el) {
    if (!el || !el.classList?.contains("is-streaming")) return null;
    return {
      wasStreaming: true,
      hadBubble: Boolean(findDirectChild(el, "msg-bubble")),
      capsule: captureLiveCapsuleSnapshot(findLiveCapsule(el)),
    };
  }

  function applyMessageMotionHandoff(newEl, prev, pane) {
    if (!newEl || !prev || !isPaneMotionVisible(pane) || prefersReducedMotion()) return;
    if (prev.wasStreaming && !prev.hadBubble) {
      const bubble = findDirectChild(newEl, "msg-bubble");
      if (bubble) markBubbleReveal(bubble, pane);
    }
    if (prev.wasStreaming && newEl.classList?.contains("is-streaming") && prev.capsule) {
      const nextCapsule = findLiveCapsule(newEl);
      if (nextCapsule) animateLiveCapsuleHandoff(nextCapsule, prev.capsule);
    }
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

  function renderMessages(pane, ...options) {
    const result = renderTimeline(pane, ...options);
    // A re-render may replace the marked line's text; drop a mark it detached.
    syncAskHighlight(pane);
    return result;
  }

  function renderTimeline(pane, preserveActivity = true, { smoothArrival = false, deferDividerLanding = false, preserveHeightDelta = false } = {}) {
    const box = pane.el("messages-container");
    const list = pane.el("message-list");
    const openActivity = new Set();
    if (preserveActivity) {
      for (const fold of box.querySelectorAll(".activity-fold")) {
        if (!fold._captureOpen?.()) continue;
        const msgId = fold.closest("[data-msg-id]")?.dataset.msgId;
        if (msgId) openActivity.add(msgId);
      }
    }
    const position = captureConversationPosition(pane, box, { preserveHeightDelta });
    const prevScrollTop = box.scrollTop;
    const wasAtBottom = pane.stickToBottom;
    const loaded = activeConversationMessages(pane);
    const t = getActiveThread(pane);
    const external = syncChannelView(pane, t, loaded);
    pane.externalView = external;
    const msgs = external ? loaded.filter(isExternalMessage) : loaded;
    const threadRole = t?.role || "worker";
    const threadLookup = isChatThreadId(pane.activeThreadId) ? new Map() : getThreadLookup();
    const boundary = state.readDividerByThread[pane.activeThreadId];
    if (boundary) boundary.shown = !external && shouldShowReadDivider(boundary, msgs, threadRole, threadLookup);
    const answerIds = pane.choiceAnswerIds = new Map();
    // External rows stand alone, even when an internal choice or check-in would group them.
    const entriesFor = (rows, divider) => external
      ? rows.map(m => ({ kind: "msg", item: { m, ctx: { threadRole, external } } }))
      : groupTimelineItems(rows, threadRole, divider, threadLookup, answerIds);
    const entries = entriesFor(msgs, boundary?.shown ? boundary.messageId : undefined);
    let renderedEarlier = [];
    if (pane.messageSearch?.threadId === pane.activeThreadId && pane.messageSearch.earlier.length) {
      const recentIDs = new Set(loaded.map((m) => m.id));
      renderedEarlier = pane.messageSearch.earlier.filter((m) => !recentIDs.has(m.id));
    }
    if (external) renderedEarlier = renderedEarlier.filter(isExternalMessage);
    const earlierEntries = entriesFor(renderedEarlier);
    renderWorkerPlan(pane, t);
    syncHistoryLoader(pane, { preserveScroll: false });
    if (!entries.length && !earlierEntries.length) {
      if (dispatchPopoverState.anchor && pane.root.contains(dispatchPopoverState.anchor)) {
        hideDispatchPlanPopover();
      }
      if (blockMoreMenuState.open && blockMoreMenuState.trigger && pane.root.contains(blockMoreMenuState.trigger)) {
        closeBlockMoreMenu();
      }
      const hint = external
        ? tr("channelView.empty")
        : t?.role === "coordinator" ? tr("thread.emptyCoordHint") : tr("thread.emptyWorkerHint");
      delete list.dataset.renderScope;
      list.innerHTML = `<div style="max-width:600px;margin:60px auto;text-align:center;color:var(--text-muted)">${escHtml(hint)}</div>`;
      if (external) {
        const restore = document.createElement("button");
        restore.type = "button";
        restore.className = "btn btn-ghost channel-view-restore";
        restore.textContent = tr("channelView.restore");
        restore.onclick = () => setChannelView(pane, false);
        list.firstElementChild.append(document.createElement("br"), restore);
      }
      pane.lastRenderedSignature = messagesRenderSignature(pane, pane.activeThreadId, loaded);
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
          const prevMotion = captureMessageMotionState(existingChildren[existingCount - 1]);
          const patchedEl = mainPlan[existingCount - 1].build();
          replaceDomChild(list, existingChildren[existingCount - 1], patchedEl);
          applyMessageMotionHandoff(patchedEl, prevMotion, pane);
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
    pane.lastRenderedSignature = messagesRenderSignature(pane, pane.activeThreadId, loaded);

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
    } else if (didIncremental && appendedNodes.length > 0 && wasAtBottom && !pane.pendingMessageSend && visibleNow && !prefersReducedMotion()) {
      for (const node of appendedNodes) {
        if (node?.classList?.contains("is-streaming")) {
          markCapsuleEnter(findLiveCapsule(node), pane);
        }
      }
    }

    if (wasAtBottom && didIncremental && (appendedNodes.length > 0 || didTailPatch) && pane.messageSearch?.pinToTarget) {
      pane.messageSearch.pinToTarget = false;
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
    if (!external && threadRole === "coordinator") {
      hydrateCoordinatorDispatchRows(pane, pane.activeThreadId, renderedEarlier.length ? [...renderedEarlier, ...msgs] : msgs, threadLookup);
    }
    return { incremental: didIncremental, appendedCount: appendedNodes.length, prependedCount, patchedTail: didTailPatch };
  }

  function updateStreamingMessageDom(threadId, messageId, mode = "full") {
    patchMessageDom(threadId, messageId, mode);
    // A settled message's bubble or row may have been replaced.
    const pane = paneForThread(threadId);
    if (pane) syncAskHighlight(pane);
  }

  function patchMessageDom(threadId, messageId, mode) {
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
    if (pane.externalView) {
      if (existing || isExternalMessage(m)) renderMessages(pane);
      return;
    }
    if (isHiddenTimelineMessage(m, threadRole)) {
      if (existing) renderMessages(pane);
      return;
    }
    // A first patch can belong in the middle of the list. Let the same
    // timeline plan place its date and unread dividers as on a refresh.
    if (!existing || existing.classList.contains("choice-card")) {
      renderMessages(pane);
      return;
    }
    const divider = state.readDividerByThread[threadId];
    if (divider && shouldShowReadDivider(divider, msgs, threadRole) !== Boolean(divider.shown)) {
      renderMessages(pane);
      return;
    }
    const position = captureConversationPosition(pane, box, { onlyPlan: true });
    const finishPatch = () => {
      if (pane.stickToBottom && pane.messageSearch?.pinToTarget) {
        pane.messageSearch.pinToTarget = false;
      }
      restoreConversationPosition(pane, box, position);
      syncLiveWorkTimers();
    };
    if (textOnly && m.status !== "interrupted") {
      if (existing.dataset) delete existing.dataset.entryKey;
      const hasText = Boolean(String(m.content || "").trim());
      let bubble = existing.querySelector(":scope > .msg-bubble");
      const liveStatus = existing.querySelector(":scope > .work-live-status");
      if (liveStatus?._syncLiveStatus) liveStatus._syncLiveStatus(m);
      const existingFold = existing.querySelector(":scope > .activity-fold");
      if (existingFold?._syncSummary) {
        existingFold._syncSummary(m);
      }
      if (!hasText) {
        if (bubble) bubble.remove();
        finishPatch();
        return;
      }
      const threadLookup = isChatThreadId(pane.activeThreadId) ? new Map() : getThreadLookup();
      const context = { projectId: isChatThreadId(threadId) ? null : state.activeProjectId, threadId };
      const isNewBubble = !bubble;
      if (isNewBubble) {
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
      if (isNewBubble) markBubbleReveal(bubble, pane);
      if (m.role === "assistant" && m.status !== "streaming") {
        decorateAssistantBlocks(pane, bubble, m);
      }
      bindMessageActions(bubble, context);
      if (t?.role === "coordinator" && m.role === "assistant") {
        syncMessageDispatchRows(existing, m, threadLookup, threadId);
      }
      finishPatch();
      return;
    }
    if (traceOrTools && m.status === "streaming" && !existing.querySelector(".event-fold")) {
      if (existing.dataset) delete existing.dataset.entryKey;
      const existingFold = existing.querySelector(":scope > .activity-fold");
      const threadLookup = isChatThreadId(pane.activeThreadId) ? new Map() : getThreadLookup();
      if (existingFold?._syncActivity) {
        existingFold._syncActivity(m, threadLookup);
        if (t?.role === "coordinator" && m.role === "assistant") {
          syncMessageDispatchRows(existing, m, threadLookup, threadId);
        }
        finishPatch();
        return;
      }
      const liveStatus = existing.querySelector(":scope > .work-live-status");
      const meta = existing.querySelector(":scope > .msg-meta");
      const act = buildActivityElement(pane, m, threadLookup, false, {
        hideDispatchStrip: t?.role === "coordinator" && m.role === "assistant",
      });
      if (act && (liveStatus || meta)) {
        const prevCapsule = captureLiveCapsuleSnapshot(liveStatus);
        bindMessageActions(act, { projectId: isChatThreadId(threadId) ? null : state.activeProjectId, threadId });
        if (liveStatus) liveStatus.replaceWith(act);
        else meta.after(act);
        if (prevCapsule && isPaneMotionVisible(pane)) animateLiveCapsuleHandoff(findLiveCapsule(existing), prevCapsule);
        if (t?.role === "coordinator" && m.role === "assistant") {
          syncMessageDispatchRows(existing, m, threadLookup, threadId);
        }
        finishPatch();
        return;
      }
    }
    const threadLookup = isChatThreadId(pane.activeThreadId) ? new Map() : getThreadLookup();
    const { visible: visibleMsgs } = visibleTimelineMessages(msgs, threadRole, undefined, threadLookup);
    const visibleIdx = visibleMsgs.findIndex((x) => x.id === messageId);
    const ctx = {
      ...timelineMessageContext(visibleMsgs, visibleIdx, threadRole),
      threadLookup,
      activityOpen: existing.querySelector(".activity-fold")?._captureOpen?.(),
    };
    const fresh = renderMessageElement(pane, m, ctx);
    if (fresh.dataset) {
      fresh.dataset.entryKey = `msg:${messageEntryKey(pane, m, ctx, threadLookup)}`;
    }
    const prevMotion = captureMessageMotionState(existing);
    replaceDomChild(pane.el("message-list"), existing, fresh);
    applyMessageMotionHandoff(fresh, prevMotion, pane);
    finishPatch();
  }

export {
  visibleMessageContent, isHiddenTimelineMessage, visibleChoiceSourceIds, visibleTimelineMessages, timelineMessageContext,
  syncChannelView, setChannelView, forgetChannelView, activeConversationMessages, isUnreadMessage, firstUnreadMessage, applyThreadRead,
  advanceSuppressedReadDivider, markVisibleThreadRead, prefersReducedMotion, clearMessageJump,
  finalizeMessageJump, scheduleMessageJumpSettle, searchMessageScrollTop, releaseSearchFocus, alignSearchMessage,
  leaveReadVisit, markUnreadFromMessage, dismissReadDivider, landAtReadDivider, maxMessageScrollTop,
  messageBottomGap, updateScrollBottomButton, syncMessageScrollState, syncMessageBottom, getThreadHistoryState,
  syncHistoryLoader, maybeAutoLoadOlderMessages, oldestServerMessage, loadOlderMessages, handleMessageScroll,
  jumpToMessageBottom, captureConversationPosition, restoreConversationPosition, keepReadingPosition, sampleReadingAnchor,
  reflowReadingWidth, hashText,
  messagesRenderSignature, messageEntryKey, renderMessages, updateStreamingMessageDom,
};
