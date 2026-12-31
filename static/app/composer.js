import { openTerraceSettings } from "./terrace-settings.js";
import {
  state, $, escHtml, i18n, tr, localReplyToByQueueId, recentDequeuedRepliesByThread, conversationPanes,
  focusedPane, paneForThread, isPaneVisible, diffReviewDrafts, isChatMode, isChatThread, isChatThreadId,
  threadApiPath,
} from "./state.js";
import { chatModeNewChat } from "./chat-mode.js";
import { focusConversation } from "./panes.js";
import { isThreadRunning, needsUserInput, canResolveOrReopen, isResolvableDone } from "./thread-status.js";
import { getThreadLookup, parseMarkdownListLine, renderMarkdown } from "./markdown.js";
import { readDraft, saveDraft, readDraftAttachments, saveDraftAttachments } from "./storage.js";
import { apiJson } from "./format.js";
import { setProjectSwitcherOpen } from "./projects.js";
import { getActiveThread } from "./sidebar-threads.js";
import { renderAttention } from "./approvals.js";
import { completedChoiceAnswer } from "./choices.js";
import { renderChatHeader, syncComposerSendButtonMeta } from "./chat-header.js";
import { normalizeReplyTo, renderComposerReplyBar } from "./message-blocks.js";
import { bindMessageActions } from "./message-element.js";
import {
  markVisibleThreadRead, clearMessageJump, finalizeMessageJump, releaseSearchFocus, dismissReadDivider,
  maxMessageScrollTop, messageBottomGap, syncMessageScrollState, syncMessageBottom, loadOlderMessages,
  handleMessageScroll, jumpToMessageBottom, sampleReadingAnchor, reflowReadingWidth, renderMessages, activeConversationMessages, visibleChoiceSourceIds,
} from "./timeline.js";
import { openDiffModal, openProjectPage } from "./project-page.js";
import { openQuickJump } from "./navigation.js";
import { compactSession, openNewThreadModal, openResetSessionModal } from "./thread-modals.js";
import { switchSlashDriver, positionRuntimePicker, closeRuntimePicker } from "./runtime-picker.js";
import { closeWorkerGitMenu } from "./git-bar.js";
import { composerShortcut, resumeConfirmedMessageSend } from "./send.js";
import { setSidebarOpen } from "./shell.js";
import { runSlashTheme } from "./theme.js";
import { preview } from "./boot.js";
import { toggleNotesPane } from "./notes-pane.js";
import {
  getComposerInputValue, setComposerInputValue, getComposerSelection,
  replaceComposerTextRange, focusComposerInput,
} from "./composer-input.js";


  const dismissedPressure = new Set();

  function renderPressureBanner(pane, thread, blocked) {
    const banner = pane.el("context-pressure-banner");
    if (!banner) return;
    const pressure = thread?.context_pressure;
    if (thread?.context_tokens === 0) dismissedPressure.delete(thread.id);
    const visible = ["recommend", "critical"].includes(pressure?.level) &&
      thread.context_tokens > 0 && thread.status === "idle" && !isThreadRunning(thread) &&
      !thread.worktree_cleaned && !thread.bridge_id && !thread.pending_request &&
      !blocked && !dismissedPressure.has(thread.id);
    banner.classList.toggle("hidden", !visible);
    if (!visible) return;
    const message = pane.el("context-pressure-text");
    message.textContent = message.title = tr("composer.pressure.banner", { pct: Math.round(pressure.ratio * 100) });
    const button = pane.el("context-pressure-compact");
    button.onclick = async () => {
      if (button.disabled || getActiveThread(pane)?.id !== thread.id) return;
      button.disabled = true;
      try {
        await compactSession(getActiveThread(pane), "");
      } finally {
        button.disabled = false;
      }
    };
    pane.el("context-pressure-dismiss").onclick = () => {
      dismissedPressure.add(thread.id);
      banner.classList.add("hidden");
    };
  }

  function renderComposerQueue(pane) {
    const thread = getActiveThread(pane);
    const tray = pane.el("composer-queue");
    const knownQueue = thread?.id ? state.queueByThread[thread.id] : undefined;
    const queue = knownQueue || [];
    const runtimeSaving = Boolean(state.runtimePatches?.has(thread?.id) || state.effortPatches?.has(thread?.id));
    const busy = state.busyComposers.has(thread?.id) || runtimeSaving;
    const uploading = Boolean(state.uploadsInFlight[thread?.id]);
    pane.el("btn-send").disabled = busy || uploading;
    pane.el("btn-steer").disabled = busy || uploading || !knownQueue;
    if (typeof syncComposerSendButtonMeta === "function") syncComposerSendButtonMeta(pane, thread, uploading);
    if (typeof syncComposerSendReady === "function") syncComposerSendReady(pane);
    const reviewSend = $("diff-review-tray")?.querySelector("#diff-review-send");
    if (reviewSend && pane === focusedPane()) {
      const draft = diffReviewDrafts.get(thread?.id);
      reviewSend.disabled = runtimeSaving || Boolean(draft?.sending || draft?.editor);
    }
    renderPressureBanner(pane, thread, busy || queue.length > 0);
    tray.classList.toggle("hidden", queue.length === 0);
    if (!queue.length) {
      if (tray.dataset) delete tray.dataset.queueKey;
      tray.replaceChildren();
      return;
    }

    const waitingUser = needsUserInput(thread);
    const chat = isChatThread(thread);
    // A chat has no steer and its queue advances on its own.
    const steerBlocked = chat || (!thread?.pending_request?.choice && (waitingUser || Boolean(thread?.pending_request)));
    const isRunning = isThreadRunning(thread);
    let choiceSources;
    const previews = queue.map((item) => {
      const request = completedChoiceAnswer(thread?.id, item);
      if (!request) return item.content;
      choiceSources ??= visibleChoiceSourceIds(activeConversationMessages(pane), thread?.role);
      return choiceSources.has(request.source_message_id)
        ? tr("queue.choiceAnswer", { question: request.question })
        : item.content;
    });
    const isReply = item => item.is_request_reply || item.choice_request_id;
    const queueKey = JSON.stringify([
      thread?.id || "",
      (typeof i18n !== "undefined" ? i18n?.getLang() : "") || "",
      busy ? 1 : 0,
      isRunning ? 1 : 0,
      waitingUser ? 1 : 0,
      steerBlocked ? 1 : 0,
      queue.map((item, index) => [
        item.id,
        previews[index],
        isReply(item) ? 1 : 0,
        item.attachments?.length || 0,
        item.reply_to?.message_id || "",
        item.reply_to?.excerpt || "",
      ]),
    ]);
    if (tray.dataset?.queueKey === queueKey) return;
    let restoreSelector = "";
    const activeEl = typeof document !== "undefined" ? document.activeElement : null;
    if (activeEl && typeof tray.contains === "function" && tray.contains(activeEl)) {
      if (activeEl.hasAttribute?.("data-queue-run-next")) restoreSelector = "[data-queue-run-next]";
      else if (activeEl.dataset?.queueSteer) restoreSelector = `[data-queue-steer="${CSS.escape(activeEl.dataset.queueSteer)}"]`;
      else if (activeEl.dataset?.queueEdit) restoreSelector = `[data-queue-edit="${CSS.escape(activeEl.dataset.queueEdit)}"]`;
      else if (activeEl.dataset?.queueDelete) restoreSelector = `[data-queue-delete="${CSS.escape(activeEl.dataset.queueDelete)}"]`;
    }
    if (tray.dataset) tray.dataset.queueKey = queueKey;

    const disabled = busy ? "disabled" : "";
    const runNext = !chat && !isRunning && !waitingUser && !thread?.pending_request ? `
      <button id="${pane.el("composer-queue").id === "composer-queue" ? "btn-queue-run-next" : "worker-btn-queue-run-next"}" data-queue-run-next type="button" class="queue-action queue-run-next" ${disabled}>
        ${escHtml(tr("queue.runNext"))}
      </button>` : "";
    const blockedHint = waitingUser ? `
      <span class="queue-blocked-hint" title="${escHtml(tr("queue.blockedByRequestTitle"))}">${escHtml(tr("queue.blockedByRequest"))}</span>` : "";
    tray.innerHTML = `
      <div class="queue-header">
        <span class="queue-label">${escHtml(tr("queue.count", { n: queue.length }))}</span>
        ${blockedHint || runNext}
      </div>
      ${queue.map((item, index) => {
        const n = item.attachments?.length || 0;
        const attachments = n ? tr(n === 1 ? "queue.attachmentsOne" : "queue.attachmentsMany", { n }) : "";
        const id = escHtml(item.id);
        const replyExcerpt = item.reply_to && typeof item.reply_to === "object"
          ? String(item.reply_to.excerpt || "").replace(/\s+/g, " ").trim()
          : "";
        const replyRow = item.reply_to?.message_id
          ? `<div class="queue-reply-hint" title="${escHtml(replyExcerpt || item.reply_to.message_id)}"><svg class="ico queue-reply-ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M9 14 4 9l5-5"/><path d="M20 20v-7a4 4 0 0 0-4-4H4"/></svg><span class="queue-reply-text" dir="auto">${escHtml(replyExcerpt || tr("reply.quotedAttachment"))}</span></div>`
          : "";
        return `
          <div class="queue-item" data-queue-item-id="${id}">
            <div class="queue-content">
              ${replyRow}
              <div class="queue-preview">${escHtml(previews[index])}</div>
              ${attachments ? `<span class="queue-attachments">${escHtml(attachments)}</span>` : ""}
            </div>
            ${isReply(item) ? "" : `<div class="queue-actions">
              ${steerBlocked ? "" : `<button type="button" class="queue-action" data-queue-steer="${id}" title="${escHtml(tr("queue.steerTitle"))}" ${disabled}>${escHtml(tr("composer.steer"))}</button>`}
              ${item.channel_origin?.source ? "" : `<button type="button" class="queue-action" data-queue-edit="${id}" title="${escHtml(tr("queue.editTitle"))}" ${disabled}>${escHtml(tr("queue.edit"))}</button>`}
              <button type="button" class="queue-action" data-queue-delete="${id}" ${disabled}>${escHtml(tr("queue.remove"))} <span aria-hidden="true">×</span></button>
            </div>`}
          </div>`;
      }).join("")}`;
    if (restoreSelector) {
      tray.querySelector(restoreSelector)?.focus?.({ preventScroll: true });
    }
  }

  function updateComposerQueue(threadId, queue) {
    const pane = paneForThread(threadId);
    if (!Array.isArray(queue)) return;
    const prevQueue = state.queueByThread[threadId] || [];
    const nextIds = new Set(queue.map((item) => item.id));
    for (const prev of prevQueue) {
      if (nextIds.has(prev.id)) continue;
      const savedReply = prev.reply_to || localReplyToByQueueId.get(prev.id);
      localReplyToByQueueId.delete(prev.id);
      if (savedReply) {
        const bucket = recentDequeuedRepliesByThread.get(threadId) || [];
        bucket.push({ content: String(prev.content || "").trim(), reply_to: savedReply, ts: Date.now() });
        recentDequeuedRepliesByThread.set(threadId, bucket.slice(-8));
      }
    }
    state.queueByThread[threadId] = queue.map((item) =>
      !item.reply_to && localReplyToByQueueId.has(item.id)
        ? { ...item, reply_to: localReplyToByQueueId.get(item.id) }
        : item
    );
    const msgs = state.messagesByThread[threadId];
    if (msgs?.length && nextIds.size) {
      let removed = false;
      for (let i = msgs.length - 1; i >= 0; i--) {
        if (msgs[i]._optimistic && msgs[i]._steerQueueId && nextIds.has(msgs[i]._steerQueueId)) {
          msgs.splice(i, 1);
          removed = true;
        }
      }
      if (removed && pane) renderMessages(pane);
    }
    if (pane) renderComposerQueue(pane);
  }

  function applyQueueResponse(threadId, queue, queueAtRequest) {
    if (!Array.isArray(queue)) return;
    const current = state.queueByThread[threadId];
    updateComposerQueue(threadId, queue);
    if (!isChatThreadId(threadId) && current !== queueAtRequest && JSON.stringify(current) !== JSON.stringify(queue)) {
      // A WebSocket update and HTTP response can arrive out of order.
      refreshQueue(threadId);
    }
  }

  async function refreshQueue(threadId) {
    const queue = state.queueByThread[threadId];
    try {
      const res = await apiJson(threadApiPath(threadId));
      if (state.queueByThread[threadId] === queue) updateComposerQueue(threadId, res.queue);
    } catch {}
  }

  function resizeComposerInput(pane, { viewportChanged = false } = {}) {
    const wrap = pane.el("composer-wrap");
    if (!isPaneVisible(pane) || wrap.classList.contains("hidden")) return;
    const box = pane.el("messages-container");
    const input = pane.el("composer-input");
    const settleBottomJump = Boolean(
      viewportChanged && pane.stickToBottom && pane.messageJumpTarget !== null && pane.messageJumpKind === "bottom"
    );
    if (settleBottomJump) {
      // A viewport/keyboard resize invalidates any in-flight smooth arrival target; snap to the new bottom.
      clearMessageJump(pane);
    }
    const finish = () => {
      syncMessageBottom(pane, box);
      if (settleBottomJump) markVisibleThreadRead(pane);
    };
    if (!viewportChanged) handleMessageScroll(pane, box);
    if (input.classList.contains("hidden")) {
      finish();
      return;
    }
    if (!getComposerInputValue(input)) {
      input.style.height = "";
      input.style.overflowY = "hidden";
      finish();
      return;
    }
    const cssMaxHeight = parseFloat(getComputedStyle(input).maxHeight);
    const maxHeight = Number.isFinite(cssMaxHeight) ? cssMaxHeight : 180;
    const inputTop = input.scrollTop;

    // Keep the transcript viewport steady while measuring the natural draft height.
    wrap.style.minHeight = `${wrap.offsetHeight}px`;
    input.style.height = "auto";
    input.style.height = `${Math.min(input.scrollHeight, maxHeight)}px`;
    wrap.style.minHeight = "";

    updateComposerInputOverflow(input);
    if (input.scrollTop < inputTop) input.scrollTop = inputTop;
    finish();
  }

  function updateComposerInputOverflow(input) {
    // The queue and attachments can shrink the draft below its own CSS cap.
    input.style.overflowY = input.scrollHeight > input.clientHeight + 1 ? "auto" : "hidden";
  }

  function wireConversationScroll(pane) {
    const box = pane.el("messages-container");
    const wrap = pane.el("composer-wrap");
    const input = pane.el("composer-input");
    box.addEventListener("scroll", () => {
      handleMessageScroll(pane, box, true);
      sampleReadingAnchor(pane, box);
    }, { passive: true });
    pane.el("btn-load-earlier")?.addEventListener("click", () => {
      void loadOlderMessages(pane, { fromScroll: false });
    });
    box.addEventListener("scrollend", () => {
      if (pane.messageJumpTarget === null || !isPaneVisible(pane)) return;
      const recentInput = pane.messageScrollInputUntil && performance.now() < pane.messageScrollInputUntil;
      if (!recentInput) finalizeMessageJump(pane, box);
    }, { passive: true });
    box.addEventListener("load", () => {
      handleMessageScroll(pane, box);
      syncMessageBottom(pane, box);
    }, true);
    const interruptJump = ({ haltNative = false } = {}) => {
      if (pane.messageJumpTarget === null) return;
      const wasSearchJump = pane.messageJumpKind === "search";
      clearMessageJump(pane);
      if (wasSearchJump) releaseSearchFocus(pane, { abort: true });
      if (haltNative) box.scrollTop = box.scrollTop;
      syncMessageScrollState(pane, box);
    };
    const noteScrollInput = () => {
      // Native scrolling can start after the input event and finish in later frames.
      pane.messageScrollInputUntil = performance.now() + 500;
      if (!pane.messageSearch?.pending || maxMessageScrollTop(box) > 0) {
        releaseSearchFocus(pane, { abort: true });
      }
      interruptJump();
    };
    box.addEventListener("wheel", (event) => {
      if (event.deltaY) noteScrollInput();
    }, { passive: true });
    box.addEventListener("touchmove", noteScrollInput, { passive: true });
    box.addEventListener("pointerdown", (event) => {
      if (event.target === box && event.pointerType !== "touch") noteScrollInput();
      else interruptJump({ haltNative: true });
    });
    box.addEventListener("pointermove", (event) => {
      if (event.buttons && event.pointerType !== "touch") noteScrollInput();
    }, { passive: true });
    box.addEventListener("keydown", (event) => {
      if (["ArrowUp", "ArrowDown", "PageUp", "PageDown", "Home", "End", " "].includes(event.key) &&
          !event.target.closest("input, textarea, select, button, [contenteditable]")) noteScrollInput();
    });
    pane.el("btn-scroll-bottom").addEventListener("click", () => {
      const divider = state.readDividerByThread[pane.activeThreadId];
      if (divider) divider.hold = false;
      jumpToMessageBottom(pane, box, true);
      markVisibleThreadRead(pane);
    });
    document.addEventListener("visibilitychange", () => {
      if (!isPaneVisible(pane) || document.visibilityState !== "visible") return;
      resumeConfirmedMessageSend(pane);
      if (messageBottomGap(box) <= 1) pane.stickToBottom = true;
      markVisibleThreadRead(pane);
    });
    let wrapWidth = wrap.offsetWidth;
    const composerObserver = new ResizeObserver(() => {
      const width = wrap.offsetWidth;
      if (width !== wrapWidth) {
        wrapWidth = width;
        resizeComposerInput(pane, { viewportChanged: true });
      } else if (width) {
        updateComposerInputOverflow(input);
      }
      syncMessageBottom(pane, box);
      positionRuntimePicker(pane);
    });
    const transcriptObserver = new ResizeObserver(() => syncMessageBottom(pane, box));
    const widthObserver = new ResizeObserver(() => reflowReadingWidth(pane, box));
    const start = () => {
      transcriptObserver.observe(pane.el("message-list"));
      widthObserver.observe(box);
      composerObserver.observe(wrap);
      composerObserver.observe(input);
      composerObserver.observe(box);
    };
    window.addEventListener("pagehide", () => {
      markVisibleThreadRead(pane);
      composerObserver.disconnect();
      transcriptObserver.disconnect();
      widthObserver.disconnect();
    });
    window.addEventListener("pageshow", start);
    start();
  }

  function wireConversationViewport() {
    window.addEventListener("beforeunload", (event) => {
      for (const pane of Object.values(conversationPanes)) markVisibleThreadRead(pane);
      if (preview.isFileDirty()) {
        event.preventDefault();
        event.returnValue = true;
      }
    });

    const viewport = window.visualViewport;
    const root = document.documentElement;
    const clearViewport = () => {
      root.style.removeProperty("--app-height");
      root.style.removeProperty("--app-top");
      root.removeAttribute("data-viewport-panned");
      root.removeAttribute("data-keyboard-open");
    };
    const viewportKey = () => (
      viewport
        ? `${window.innerWidth}x${window.innerHeight}:${Math.round(viewport.width)}x${Math.round(viewport.height)}@${Math.round(viewport.offsetTop)}:${viewport.scale}`
        : `${window.innerWidth}x${window.innerHeight}`
    );
    let lastViewportKey = "";
    const syncViewport = (fromFocus = false) => {
      const panned = Boolean(
        viewport?.scale === 1 && viewport.height > 0 && (window.scrollY !== 0 || window.scrollX !== 0)
      );
      if (viewport?.scale === 1 && viewport.height > 0) {
        if (panned) window.scrollTo(0, 0);
        const top = Math.max(0, Math.round(viewport.offsetTop));
        root.style.setProperty("--app-height", `${Math.round(viewport.height)}px`);
        root.style.setProperty("--app-top", `${top}px`);
        root.toggleAttribute("data-viewport-panned", top > 0);
        root.toggleAttribute("data-keyboard-open", window.innerHeight - viewport.height > 100);
      } else {
        clearViewport();
      }
      const nextKey = viewportKey();
      const viewportChanged = !fromFocus || panned || nextKey !== lastViewportKey;
      lastViewportKey = nextKey;
      // A viewport reflow can clamp scrollTop while the new layout is still settling.
      for (const pane of Object.values(conversationPanes)) {
        resizeComposerInput(pane, { viewportChanged });
        positionRuntimePicker(pane);
      }
    };
    const onViewportEvent = () => syncViewport(false);
    let focusFrame;
    let focusTimer;
    const syncAfterFocusChange = (event) => {
      if (!event.target.matches(".composer-input, .text-input, .textarea-input, .search-input")) return;
      cancelAnimationFrame(focusFrame);
      clearTimeout(focusTimer);
      focusFrame = requestAnimationFrame(() => syncViewport(true));
      // WebKit can settle the keyboard viewport after the focus event.
      focusTimer = setTimeout(() => syncViewport(true), 500);
    };
    const start = () => {
      viewport?.addEventListener("resize", onViewportEvent);
      viewport?.addEventListener("scroll", onViewportEvent, { passive: true });
      window.addEventListener("resize", onViewportEvent);
      window.addEventListener("scroll", onViewportEvent, { passive: true });
      document.addEventListener("focusin", syncAfterFocusChange);
      document.addEventListener("focusout", syncAfterFocusChange);
      syncViewport(false);
    };
    window.addEventListener("pagehide", () => {
      viewport?.removeEventListener("resize", onViewportEvent);
      viewport?.removeEventListener("scroll", onViewportEvent);
      window.removeEventListener("resize", onViewportEvent);
      window.removeEventListener("scroll", onViewportEvent);
      document.removeEventListener("focusin", syncAfterFocusChange);
      document.removeEventListener("focusout", syncAfterFocusChange);
      cancelAnimationFrame(focusFrame);
      clearTimeout(focusTimer);
      clearViewport();
    });
    window.addEventListener("pageshow", start);
    start();
  }

  function syncComposerSendReady(pane) {
    const send = pane?.el?.("btn-send");
    if (!send?.classList) return;
    const input = pane.el?.("composer-input");
    const hasText = Boolean(input && getComposerInputValue(input).trim());
    const hasAttachments = Boolean(pane.activeThreadId && readDraftAttachments(pane.activeThreadId).length);
    const uploading = Boolean(pane.activeThreadId && state.uploadsInFlight[pane.activeThreadId]);
    const hasDraft = hasText || hasAttachments || uploading;
    pane.el?.("composer-box")?.classList?.toggle("has-draft", hasDraft);
    send.classList.toggle("is-ready", !send.disabled && (hasText || hasAttachments));
  }

  function setComposerDraft(threadId, value, persist = true) {
    const pane = paneForThread(threadId);
    saveDraft(threadId, value, persist);
    if (pane) {
      setComposerInputValue(pane.el("composer-input"), value);
      renderComposerPreview(pane);
      resizeComposerInput(pane);
      renderComposerSlashMenu(pane);
      syncComposerSendReady(pane);
    }
  }

  function currentDraft(threadId) {
    const pane = paneForThread(threadId);
    return pane ? getComposerInputValue(pane.el("composer-input")) : readDraft(threadId);
  }

  function recallQueuedItem(threadId, item) {
    const pane = paneForThread(threadId);
    const before = currentDraft(threadId);
    const wasDismissed = state.dismissedSlashDrafts.get(threadId) === before;
    const beforeAttachments = readDraftAttachments(threadId);
    const beforeRuntime = state.composerOptionsByThread[threadId];
    const beforeReplyTarget = state.replyTargets[threadId];
    const recalled = [before, item.content].filter(Boolean).join("\n\n");
    const attachments = new Map(beforeAttachments.map((a) => [a.id, a]));
    for (const att of item.attachments || []) attachments.set(att.id, att);
    if (parseSlashCommand(recalled)) state.dismissedSlashDrafts.set(threadId, recalled);
    setComposerDraft(threadId, recalled);
    saveDraftAttachments(threadId, Array.from(attachments.values()));
    if (!beforeReplyTarget && item.reply_to) {
      const normalized = normalizeReplyTo(item.reply_to);
      if (normalized) {
        state.replyTargets[threadId] = normalized;
        if (pane) renderComposerReplyBar(pane);
      }
    }
    if (!before && !beforeAttachments.length && (item.driver || item.effort_set)) {
      const current = getActiveThread(pane);
      const nextDriver = item.driver || current?.driver || "";
      const nextModel = item.driver ? item.model : (current?.model || "");
      state.composerOptionsByThread[threadId] = {
        driver: nextDriver,
        model: nextModel,
        effort: item.effort_set ? String(item.effort || "") : String(current?.effort || ""),
        effortSet: Boolean(item.effort_set),
      };
      renderChatHeader(pane);
    }
    setComposerPreview(pane, false);
    focusComposerInput(pane.el("composer-input"), { toEnd: true });

    return () => {
      if (currentDraft(threadId) !== recalled) return;
      if (wasDismissed) state.dismissedSlashDrafts.set(threadId, before);
      setComposerDraft(threadId, before);
      const newIds = new Set((item.attachments || []).map((a) => a.id));
      const restored = readDraftAttachments(threadId).filter((a) => !newIds.has(a.id));
      const merged = new Map([...beforeAttachments, ...restored].map((a) => [a.id, a]));
      saveDraftAttachments(threadId, Array.from(merged.values()));
      state.composerOptionsByThread[threadId] = beforeRuntime;
      if (beforeReplyTarget) state.replyTargets[threadId] = beforeReplyTarget;
      else delete state.replyTargets[threadId];
      const currentPane = paneForThread(threadId);
      if (currentPane) {
        renderComposerReplyBar(currentPane);
        renderChatHeader(currentPane);
      }
    };
  }

  function setComposerBusy(threadId, busy) {
    const pane = paneForThread(threadId);
    if (busy) state.busyComposers.add(threadId);
    else state.busyComposers.delete(threadId);
    if (pane) {
      renderComposerQueue(pane);
      renderAttention(pane, getActiveThread(pane));
    }
  }

  function composerReplacement(from, to, text, start = from + text.length, end = start) {
    return { from, to, text, start, end };
  }

  function composerSpanEdit(value, start, end, marker) {
    const left = start - marker.length;
    const right = end + marker.length;
    const selected = value.slice(start, end);
    if (left >= 0 && value.slice(left, start) === marker && value.slice(end, right) === marker) {
      const insideBold = marker === "*" && value[left - 1] === "*" && value[right] === "*" &&
        !(value[left - 2] === "*" && value[right + 1] === "*");
      if (!insideBold) return composerReplacement(left, right, selected, left, left + selected.length);
    }
    if (selected.length >= marker.length * 2 && selected.startsWith(marker) && selected.endsWith(marker) &&
        !(marker === "*" && selected.startsWith("**") && selected.endsWith("**") &&
          !(selected.startsWith("***") && selected.endsWith("***")))) {
      return composerReplacement(start, end, selected.slice(marker.length, -marker.length), start, end - marker.length * 2);
    }
    return composerReplacement(start, end, marker + selected + marker, start + marker.length, end + marker.length);
  }

  function insideComposerFence(text) {
    let fence = "";
    for (const [, marker, rest] of text.matchAll(/^[ \t]*(`{3,}|~{3,})([^\n]*)/gm)) {
      if (!fence) fence = marker;
      else if (marker[0] === fence[0] && marker.length >= fence.length && !rest.trim()) fence = "";
    }
    return Boolean(fence);
  }

  function rewriteComposerLines(lines, from, to, start, end, change) {
    const move = (position, offset, remove, length) =>
      position < offset ? position : Math.max(offset, position - remove) + length;
    let offset = from;
    const text = lines.map((line, index) => {
      const { at, remove, insert } = change(line, index);
      start = move(start, offset + at, remove, insert.length);
      end = move(end, offset + at, remove, insert.length);
      const result = line.slice(0, at) + insert + line.slice(at + remove);
      offset += result.length + 1;
      return result;
    }).join("\n");
    return composerReplacement(from, to, text, start, end);
  }

  function composerMarkdownEdit(value, start, end, action) {
    const span = { bold: "**", italic: "*", code: "`" }[action];
    if (span) return composerSpanEdit(value, start, end, span);

    const from = value.slice(0, start).lastIndexOf("\n") + 1;
    const lineEnd = value.indexOf("\n", start);
    const line = value.slice(from, lineEnd < 0 ? value.length : lineEnd);
    if (action === "enter" || action === "backspace") {
      const inFence = insideComposerFence(value.slice(0, start));
      if (inFence) return action === "enter" ? composerReplacement(start, end, "\n") : null;
      const item = parseMarkdownListLine(line);
      if (!item) return null;
      if (!item.content.trim() && start === end &&
          (action === "enter" || start === from + item.prefixLength)) {
        return composerReplacement(from, from + line.length, "");
      }
      if (action === "backspace") return null;
      if (start < from + item.prefixLength) return composerReplacement(start, end, "\n");
      const marker = item.kind === "number"
        ? (BigInt(item.marker.slice(0, -1)) + 1n).toString().padStart(item.marker.length - 1, "0") + "."
        : item.marker;
      const task = item.kind === "task" ? "[ ]" + item.taskSpacing : "";
      return composerReplacement(start, end, "\n" + item.indent + marker + item.spacing + task);
    }

    // A selection ending at the start of the next line does not include that line.
    const lastNewline = value.indexOf("\n", Math.max(start, end - 1));
    const to = lastNewline < 0 ? value.length : lastNewline;
    const lines = value.slice(from, to).split("\n");
    const items = lines.map(parseMarkdownListLine);
    if (action === "indent" || action === "outdent") {
      if (!items.some(Boolean) && !insideComposerFence(value.slice(0, from)) &&
          !lines.some((current) => /^[ \t]*(?:`{3,}|~{3,})/.test(current))) return null;
      return rewriteComposerLines(lines, from, to, start, end, (current) => ({
        at: 0,
        remove: action === "outdent" ? current.match(/^ {0,2}/)[0].length : 0,
        insert: action === "indent" ? "  " : "",
      }));
    }

    const removeList = items.every((item) => item?.kind === action);
    return rewriteComposerLines(lines, from, to, start, end, (current, index) => {
      const item = items[index];
      const at = item?.indent.length ?? current.match(/^[ \t]*/)[0].length;
      const remove = item ? item.prefixLength - at : 0;
      let insert = "";
      if (!removeList) {
        if (action === "number") insert = `${index + 1}. `;
        else if (action === "task") insert = item?.checked ? "- [x] " : "- [ ] ";
        else insert = "- ";
      }
      return { at, remove, insert };
    });
  }

  function composerKeyAction(e, isRunning, { value, selectionStart, selectionEnd }, defaultRunningMode = "queue") {
    if (e.isComposing || e.keyCode === 229 || e.altKey) return null;
    let action;
    if (e.ctrlKey || e.metaKey) {
      if (e.shiftKey) {
        if (e.code === "Digit8" || e.key === "8" || e.key === "*") action = "bullet";
        if (e.code === "Digit7" || e.key === "7" || e.key === "&") action = "number";
      } else {
        action = { b: "bold", i: "italic", e: "code" }[e.key.toLowerCase()];
      }
    } else if (e.key === "Enter") action = "enter";
    else if (e.key === "Backspace" && !e.shiftKey) action = "backspace";
    else if (e.key === "Tab") action = e.shiftKey ? "outdent" : "indent";
    const edit = action && composerMarkdownEdit(value, selectionStart, selectionEnd, action);
    return edit || composerShortcut(e, isRunning, defaultRunningMode);
  }

  function composerDraftChanged(pane) {
    saveDraft(pane.activeThreadId, getComposerInputValue(pane.el("composer-input")));
    renderComposerPreview(pane);
    resizeComposerInput(pane);
    renderComposerSlashMenu(pane);
    syncComposerSendReady(pane);
  }

  function applyComposerEdit(pane, input, edit) {
    if (!edit) return;
    const { from, to, text, start, end } = edit;
    const { direction } = getComposerSelection(input);
    replaceComposerTextRange(input, from, to, text, start, end, direction);
    composerDraftChanged(pane);
  }

  function renderComposerPreview(pane) {
    const preview = pane.el("composer-preview");
    if (preview.classList.contains("hidden")) return;
    const draft = getComposerInputValue(pane.el("composer-input"));
    const context = { projectId: isChatThreadId(pane.activeThreadId) ? null : state.activeProjectId, threadId: pane.activeThreadId };
    preview.innerHTML = draft.trim()
      ? renderMarkdown(draft, context.projectId === null ? new Map() : getThreadLookup(), context)
      : `<p class="composer-preview-empty">${escHtml(tr("composer.mdEmpty"))}</p>`;
    bindMessageActions(preview, context);
  }

  function setComposerPreview(pane, active) {
    const preview = pane.el("composer-preview");
    if (active === !preview.classList.contains("hidden")) return;
    handleMessageScroll(pane, pane.el("messages-container"));
    const button = pane.el("btn-composer-preview");
    const labelKey = active ? "composer.mdEdit" : "composer.mdPreview";
    button.dataset.i18n = labelKey;
    button.textContent = tr(labelKey);
    button.classList.toggle("is-active", active);
    button.setAttribute("aria-pressed", String(active));
    preview.classList.toggle("hidden", !active);
    pane.el("composer-input").classList.toggle("hidden", active);
    if (active) {
      renderComposerPreview(pane);
      preview.scrollTop = 0;
    } else {
      preview.replaceChildren();
    }
    resizeComposerInput(pane);
    renderComposerSlashMenu(pane);
  }

  const slashCommands = [
    {
      group: "slash.thread",
      commands: [
        { name: "new", description: "slash.new", chatDescription: "slash.newChat", chatHint: null, hint: "slash.titleArg", run: (title) => {
          openNewThreadModal(title);
          $("tf-title").focus();
        }, chatRun: () => void chatModeNewChat() },
        { name: "jump", description: "slash.jump", chat: false, run: openQuickJump },
        { name: "search", description: "slash.search", chat: false, hint: "slash.queryArg", run: openQuickJump },
        { name: "stop", description: "slash.stop", when: ({ thread }) => isThreadRunning(thread), run: (_, pane) => pane.el("btn-stop").click() },
        { name: "compact", description: "slash.compact", hint: "slash.focusArg", chatHint: null, when: ({ thread }) => !isThreadRunning(thread) && !thread.worktree_cleaned && !thread.bridge_id && (!isChatThread(thread) || thread.message_count > 0), run: (focus, pane) => compactSession(getActiveThread(pane), focus) },
        { name: "reset", description: "slash.reset", chat: false, run: (_, pane) => openResetSessionModal(pane, { returnFocus: pane.el("composer-input") }) },
        { name: "resolve", description: "slash.resolve", chat: false, when: ({ thread }) => thread.status !== "resolved" && canResolveOrReopen(thread), run: (_, pane) => pane.el("btn-resolve-thread").click() },
        { name: "reopen", description: "slash.reopen", chat: false, when: ({ thread }) => thread.status === "resolved" && canResolveOrReopen(thread), run: (_, pane) => pane.el("btn-resolve-thread").click() },
        { name: "resolve-done", description: "slash.resolve-done", chat: false, when: ({ hasDoneWorker }) => hasDoneWorker, run: () => $("btn-resolve-done").click() },
        { name: "export", description: "slash.export", run: (_, pane) => pane.el("btn-export-md").click() },
        { name: "read", description: "slash.read", chat: false, run: (_, pane) => dismissReadDivider(pane) },
      ],
    },
    {
      group: "slash.projectGroup",
      commands: [
        { name: "project", description: "slash.project", chat: false, run: () => {
          if ($("btn-toggle-sidebar").offsetWidth) setSidebarOpen(true);
          setProjectSwitcherOpen(true);
        } },
        { name: "settings", description: "slash.settings", chat: false, run: (_, pane) => openProjectPage("settings", $("pp-name"), { returnFocus: pane.el("composer-input") }) },
        { name: "file", description: "slash.file", chat: false, hint: "slash.pathArg", run: (path) => {
          if (path) void preview.openFile(path);
          else preview.openPicker();
        } },
        { name: "diff", description: "slash.diff", chat: false, run: (_, pane) => openDiffModal({ threadId: pane.activeThreadId, trigger: pane.el("composer-input") }) },
        { name: "commit", description: "slash.commit", chat: false, when: ({ canManageWorktree }) => canManageWorktree, run: () => $("btn-commit-wt").click() },
        { name: "merge", description: "slash.merge", chat: false, when: ({ canManageWorktree }) => canManageWorktree, run: (_, pane) => openDiffModal({ threadId: pane.activeThreadId, trigger: pane.el("composer-input") }) },
      ],
    },
    {
      group: "slash.tools",
      commands: [
        { name: "memory", description: "slash.memory", chat: false, run: (_, pane) => openProjectPage("memory", $("memory-search"), { returnFocus: pane.el("composer-input") }) },
        { name: "library", description: "slash.library", chat: false, run: (_, pane) => openProjectPage("library", $("library-search"), { returnFocus: pane.el("composer-input") }) },
        { name: "notes", description: "slash.notes", chat: false, run: () => toggleNotesPane() },
        { name: "model", description: "slash.model", hint: "slash.driverArg", run: (argument, pane) => switchSlashDriver(pane, argument) },
        { name: "usage", description: "slash.usage", run: (_, pane) => openTerraceSettings("usage", pane.el("composer-input")) },
        { name: "theme", description: "slash.theme", hint: "slash.themeArg", run: (argument) => runSlashTheme(argument) },
        { name: "lang", description: "slash.lang", run: () => $("btn-lang").click() },
      ],
    },
  ].flatMap(({ group, commands }) => commands.map((command) => ({ ...command, group })));


  function parseSlashCommand(value) {
    if (/[\r\n\u2028\u2029]/.test(value)) return null;
    const match = /^\/([a-zA-Z0-9_-]*)(?:\s+(.*))?$/.exec(value);
    return match ? { token: match[1].toLowerCase(), argument: (match[2] || "").trim() } : null;
  }

  function filterSlashCommands(query, { thread, isGit, threads }) {
    if (!query || !thread || (!query.token && query.argument)) return [];
    const activeWorker = thread.role === "worker" && thread.status !== "resolved" && !thread.pending_request;
    const canManageWorktree = activeWorker && (thread.repo_id || isGit) && thread.workspace_mode === "worktree" && Boolean(thread.branch_name);
    const hasDoneWorker = threads.some(isResolvableDone);
    const chat = isChatThread(thread);
    const matches = slashCommands.filter(({ name, hint, chatHint, chat: chatOk, when }) =>
      name.startsWith(query.token) && (!query.argument || (chat && chatHint !== undefined ? chatHint : hint)) &&
      (!chat || chatOk !== false) && (!when || when({ thread, canManageWorktree, hasDoneWorker }))
    ).map((command) => chat
      ? { ...command, description: command.chatDescription || command.description, hint: command.chatHint !== undefined ? command.chatHint : command.hint }
      : command);
    const exactCommand = slashCommands.find(({ name }) => name === query.token);
    return exactCommand && !matches.some(({ name }) => name === exactCommand.name) ? [] : matches;
  }

  function selectSlashOption(pane, index, scroll = false) {
    const menu = pane.el("composer-slash-menu");
    menu.children[pane.slashIndex]?.setAttribute("aria-selected", "false");
    pane.slashIndex = index;
    const row = menu.children[pane.slashIndex];
    const input = pane.el("composer-input");
    if (row) {
      row.setAttribute("aria-selected", "true");
      input.setAttribute("aria-activedescendant", row.id);
      if (scroll) row.scrollIntoView({ block: "nearest", inline: "nearest" });
    } else {
      input.removeAttribute("aria-activedescendant");
    }
  }

  function renderComposerSlashMenu(pane, hide = false) {
    const input = pane.el("composer-input");
    const menu = pane.el("composer-slash-menu");
    const threadId = pane.activeThreadId;
    const value = getComposerInputValue(input);
    const visible = !hide && document.activeElement === input && (state.activeProject || isChatMode()) &&
      !pane.el("composer-wrap").classList.contains("hidden") && !input.classList.contains("hidden") &&
      state.dismissedSlashDrafts.get(threadId) !== value;
    const query = visible ? parseSlashCommand(value) : null;
    const matches = filterSlashCommands(query, {
      thread: getActiveThread(pane), isGit: state.activeProjectIsGit, threads: state.threads,
    });
    const scope = matches.length ? `${threadId}/${query.token}` : "";
    const key = scope ? JSON.stringify([scope, i18n?.getLang(), matches.map(({ name }) => name)]) : "";
    if (matches.length) {
      closeRuntimePicker(pane);
      closeWorkerGitMenu(pane);
    }
    if (key === pane.slashMenuKey) return;
    const sameScope = scope === pane.slashMenuScope;
    const selected = sameScope ? pane.slashMatches[pane.slashIndex]?.name : null;
    pane.slashMenuKey = key;
    pane.slashMenuScope = scope;
    pane.slashMatches = matches;
    pane.slashIndex = 0;
    menu.classList.toggle("hidden", !matches.length);
    if (!matches.length) {
      menu.replaceChildren();
      input.removeAttribute("aria-activedescendant");
      return;
    }
    menu.innerHTML = matches.map(({ name, hint, description, group }) => `
      <div id="${menu.id === "composer-slash-menu" ? "slash-option" : "worker-slash-option"}-${name}" class="slash-menu-option" role="option" aria-selected="false" data-slash-command="${name}">
        <span class="slash-menu-token"><code>/${name}</code>${hint ? `<span>[${escHtml(tr(hint))}]</span>` : ""}</span>
        <span class="slash-menu-description">${escHtml(tr(description))}</span>
        <span class="slash-menu-group">${escHtml(tr(group))}</span>
      </div>`).join("");
    menu.scrollTop = 0;
    const index = sameScope ? matches.findIndex(({ name }) => name === selected) : 0;
    selectSlashOption(pane, index, index > 0);
  }

  function runSlashCommand(pane, command) {
    const query = parseSlashCommand(getComposerInputValue(pane.el("composer-input")));
    if (!query || !command) return;
    setComposerDraft(pane.activeThreadId, "");
    focusConversation(pane);
    const run = isChatThread(getActiveThread(pane)) && command.chatRun ? command.chatRun : command.run;
    run(query.argument, pane);
  }

  function handleSlashMenuKey(pane, e, input) {
    if (!pane.slashMatches.length || e.isComposing || e.keyCode === 229 || e.altKey) return false;
    const value = getComposerInputValue(input);
    if (e.key === "Escape") {
      state.dismissedSlashDrafts.set(pane.activeThreadId, value);
      renderComposerSlashMenu(pane);
    } else if (e.shiftKey) {
      return false;
    } else if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      if (e.ctrlKey || e.metaKey) return false;
      const size = pane.slashMatches.length;
      const index = e.key === "ArrowDown" ? (pane.slashIndex + 1) % size : (Math.max(0, pane.slashIndex) + size - 1) % size;
      selectSlashOption(pane, index, true);
    } else if (e.key === "Tab" && !e.ctrlKey && !e.metaKey && pane.slashIndex >= 0) {
      const command = pane.slashMatches[pane.slashIndex];
      const tokenEnd = parseSlashCommand(value).token.length + 1;
      const suffix = value.slice(tokenEnd) || (command.hint ? " " : "");
      const completed = `/${command.name}${suffix}`;
      if (completed === value) return false;
      applyComposerEdit(pane, input, composerReplacement(0, value.length, completed));
    } else if (e.key === "Enter" && !e.ctrlKey && !e.metaKey) {
      runSlashCommand(pane, pane.slashMatches[pane.slashIndex]);
    } else {
      return false;
    }
    e.preventDefault();
    return true;
  }

export {
  renderComposerQueue, updateComposerQueue, applyQueueResponse, refreshQueue, resizeComposerInput,
  updateComposerInputOverflow, wireConversationScroll, wireConversationViewport, syncComposerSendReady,
  setComposerDraft, currentDraft, recallQueuedItem, setComposerBusy, composerMarkdownEdit, composerKeyAction,
  composerDraftChanged, applyComposerEdit, renderComposerPreview, setComposerPreview,
  parseSlashCommand, renderComposerSlashMenu, runSlashCommand, handleSlashMenuKey,
};
