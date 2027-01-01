import { wireVoice } from "./voice.js";
import { applyChoiceUpdate, choicesByThread, retainPendingAnchor } from "./choices.js";
import { state, $, tr, conversationPanes, hasSplitView, isChatThread, threadApiPath } from "./state.js";
import { chatModeRenameActive } from "./chat-mode.js";
import { isThreadRunning, canResolveOrReopen } from "./thread-status.js";
import { toast } from "./markdown.js";
import { apiJson } from "./format.js";
import { composerRunningSendMode } from "./projects.js";
import { collapsedWorkerPlans } from "./sidebar.js";
import { renderSidebarThreads, getActiveThread } from "./sidebar-threads.js";
import {
  pendingLegacyRequestActions, focusPaneComposer, setLegacyAttentionBusy, visibleRequest, renderAttention, jumpToQuestion,
  syncQuestionExpand, toggleQuestionExpand,
} from "./approvals.js";
import { renderChatHeader } from "./chat-header.js";
import {
  clearActiveBlocks, blockMoreMenuState, clearReplyTarget, placeBlockHoverBar, placeHoverBarInView,
  resetBlockHoverBarPlacement,
} from "./message-blocks.js";
import {
  markVisibleThreadRead, messageBottomGap, syncMessageBottom, handleMessageScroll,
} from "./timeline.js";
import { openDiffModal } from "./project-page.js";
import { hydratePane } from "./navigation.js";
import {
  openResolveModal, openCompactSessionModal, compactSession, openResetSessionModal, openThreadTitleForm, forkCoordinator, resolveOrReopenThread,
} from "./thread-modals.js";
import {
  initComposerInput, normalizeEmptyComposerInput, getComposerInputValue,
  syncComposerSelectionCache, noteComposerPointerFocus, clearComposerPointerFocus,
  consumeComposerPointerFocus, restoreComposerSelectionOnFocus, getComposerInputState,
  insertComposerPlainText, extractClipboardPlainText, focusComposerInput, isApplyingComposerInputEdit,
} from "./composer-input.js";
import {
  updateComposerQueue, resizeComposerInput, wireConversationScroll, composerMarkdownEdit, composerKeyAction,
  composerDraftChanged, applyComposerEdit, setComposerPreview, renderComposerSlashMenu, runSlashCommand,
  handleSlashMenuKey,
} from "./composer.js";
import { wireRuntimePicker } from "./runtime-picker.js";
import { composerShortcut, actOnQueue, stageChatFiles, sendCurrentMessage } from "./send.js";
import { setHeaderMenuOpen, setSidebarOpen, returnToCoordinator } from "./shell.js";
import { preview } from "./boot.js";


  // -------------------------------------------------------------------------
  // Event Wiring & Boot
  // -------------------------------------------------------------------------
  function wireComposer(pane) {
    // Composer
    wireConversationScroll(pane);
    const input = pane.el("composer-input");
    const composerBox = pane.el("composer-box");
    const slashMenu = pane.el("composer-slash-menu");
    initComposerInput(input);
    wireVoice(pane);
    let composing = false;
    let compositionEndedAt = -Infinity;
    let hasComposerFocus = false;
    const cacheSelection = () => syncComposerSelectionCache(input);
    input.addEventListener("compositionstart", () => {
      composing = true;
      compositionEndedAt = -Infinity;
    });
    input.addEventListener("compositionend", () => {
      composing = false;
      compositionEndedAt = performance.now();
      normalizeEmptyComposerInput(input);
      syncComposerSelectionCache(input);
      composerDraftChanged(pane);
    });
    input.addEventListener("beforeinput", (e) => {
      if (isApplyingComposerInputEdit(input)) return;
      const type = e.inputType || "";
      if (type.startsWith("format")) {
        e.preventDefault();
        return;
      }
      if (composing || e.isComposing) return;
      if (type === "insertLineBreak" || type === "insertParagraph") {
        e.preventDefault();
        insertComposerPlainText(input, "\n");
        composerDraftChanged(pane);
      }
    });
    input.addEventListener("input", (e) => {
      if (isApplyingComposerInputEdit(input)) return;
      if (!composing && !e?.isComposing) normalizeEmptyComposerInput(input);
      syncComposerSelectionCache(input);
      composerDraftChanged(pane);
    });
    input.addEventListener("pointerdown", () => noteComposerPointerFocus(input));
    input.addEventListener("mousedown", () => noteComposerPointerFocus(input, { immediate: true }));
    input.addEventListener("pointercancel", () => clearComposerPointerFocus(input));
    input.addEventListener("keyup", cacheSelection);
    input.addEventListener("mouseup", cacheSelection);
    input.addEventListener("select", cacheSelection);
    input.addEventListener("focus", () => {
      const alreadyFocused = hasComposerFocus;
      hasComposerFocus = true;
      if (!consumeComposerPointerFocus(input) && !alreadyFocused) {
        restoreComposerSelectionOnFocus(input);
      }
      renderComposerSlashMenu(pane);
    });
    input.addEventListener("blur", () => {
      const wasComposing = composing;
      hasComposerFocus = false;
      composing = false;
      compositionEndedAt = -Infinity;
      if (wasComposing) normalizeEmptyComposerInput(input);
      syncComposerSelectionCache(input);
      renderComposerSlashMenu(pane, true);
    });
    document.addEventListener("selectionchange", () => {
      if (document.activeElement !== input) {
        hasComposerFocus = false;
        return;
      }
      if (!hasComposerFocus) {
        // When programmatic .focus() runs while the window lacks OS focus, browsers can
        // update activeElement and collapse selection to offset 0 before dispatching focus.
        hasComposerFocus = true;
        if (!consumeComposerPointerFocus(input)) {
          restoreComposerSelectionOnFocus(input);
          return;
        }
      }
      syncComposerSelectionCache(input);
    });
    slashMenu.addEventListener("mousedown", (e) => e.preventDefault());
    slashMenu.addEventListener("click", (e) => {
      const row = e.target.closest("[data-slash-command]");
      if (!row) return;
      e.stopPropagation();
      runSlashCommand(pane, pane.slashMatches.find(({ name }) => name === row.dataset.slashCommand));
    });
    composerBox.addEventListener("keydown", (e) => {
      if (e.target === input && (composing || e.isComposing || e.keyCode === 229)) return;
      // Safari can dispatch the candidate-confirming Enter just after compositionend.
      if (e.target === input && e.key === "Enter" && performance.now() - compositionEndedAt < 50) {
        e.preventDefault();
        return;
      }
      if (e.target === input && handleSlashMenuKey(pane, e, input)) return;
      if (e.key === "Escape" && !e.isComposing && e.target === input && pane.activeThreadId &&
          state.replyTargets[pane.activeThreadId] &&
          !document.querySelector(".modal-backdrop:not(.hidden)") &&
          !blockMoreMenuState.open &&
          !pane.runtimePicker &&
          !pane.workerGitMenuOpen &&
          $("btn-worker-threads")?.getAttribute("aria-expanded") !== "true" &&
          $("btn-project-switcher")?.getAttribute("aria-expanded") !== "true" &&
          !document.querySelector(".header-actions-menu.open")) {
        e.preventDefault();
        clearReplyTarget(pane.activeThreadId);
        return;
      }
      const activeThread = getActiveThread(pane);
      const running = isThreadRunning(activeThread);
      const runningMode = composerRunningSendMode(activeThread);
      const previewing = !pane.el("composer-preview").classList.contains("hidden");
      const shortcut = e.target === input ? composerKeyAction(e, running, getComposerInputState(input), runningMode)
        : previewing && e.key === "Enter" && (e.ctrlKey || e.metaKey) && composerShortcut(e, running, runningMode);
      if (!shortcut) {
        if (e.target === input && e.key === "Enter" && e.shiftKey && !e.ctrlKey && !e.metaKey && !e.altKey) {
          e.preventDefault();
          insertComposerPlainText(input, "\n");
          composerDraftChanged(pane);
        }
        return;
      }
      if (typeof shortcut === "object") {
        e.preventDefault();
        applyComposerEdit(pane, input, shortcut);
      } else if (shortcut === "recall") {
        const last = state.queueByThread[pane.activeThreadId]?.at(-1);
        if (!last || getComposerInputValue(input) !== "") return;
        e.preventDefault();
        actOnQueue(pane, "edit", last.id);
      } else {
        e.preventDefault();
        sendCurrentMessage(pane, shortcut);
      }
    });
    const markdownToggle = pane.el("btn-composer-md");
    const markdownToolbar = pane.el("composer-md-toolbar");
    markdownToggle.addEventListener("click", (e) => {
      const open = markdownToolbar.classList.contains("hidden");
      if (!open) setComposerPreview(pane, false);
      markdownToolbar.classList.toggle("hidden", !open);
      markdownToggle.setAttribute("aria-expanded", String(open));
      if (open && e.detail === 0) markdownToolbar.querySelector("button").focus();
      resizeComposerInput(pane);
    });
    markdownToolbar.addEventListener("mousedown", (e) => {
      if (e.target.closest("button[data-markdown-action]")) e.preventDefault();
    });
    markdownToolbar.addEventListener("click", (e) => {
      const action = e.target.closest("button")?.dataset.markdownAction;
      if (!action) return;
      const { value, selectionStart, selectionEnd } = getComposerInputState(input);
      setComposerPreview(pane, false);
      focusComposerInput(input, { restoreSelection: true });
      applyComposerEdit(pane, input, composerMarkdownEdit(value, selectionStart, selectionEnd, action));
    });
    pane.el("btn-composer-preview").addEventListener("click", () => {
      const active = pane.el("composer-preview").classList.contains("hidden");
      setComposerPreview(pane, active);
      if (!active) focusComposerInput(input, { restoreSelection: true });
    });
    pane.el("composer-queue").addEventListener("click", (e) => {
      const button = e.target.closest("button");
      if (!button) return;
      if (button.hasAttribute("data-queue-run-next")) actOnQueue(pane, "run-next");
      else if (button.dataset.queueSteer) actOnQueue(pane, "steer", button.dataset.queueSteer);
      else if (button.dataset.queueEdit) actOnQueue(pane, "edit", button.dataset.queueEdit);
      else if (button.dataset.queueDelete) actOnQueue(pane, "delete", button.dataset.queueDelete);
    });
    input.addEventListener("paste", (e) => {
      const items = Array.from(e.clipboardData?.items || []);
      let files = items
        .filter((it) => it.kind === "file")
        .map((it) => it.getAsFile())
        .filter(Boolean);
      if (!files.length && e.clipboardData?.files?.length) {
        files = Array.from(e.clipboardData.files).filter(Boolean);
      }
      if (files.length) {
        e.preventDefault();
        stageChatFiles(pane, files);
        return;
      }
      if (composing) {
        e.preventDefault();
        return;
      }
      if (e.clipboardData) {
        const text = extractClipboardPlainText(e.clipboardData);
        e.preventDefault();
        if (text) {
          insertComposerPlainText(input, text);
          composerDraftChanged(pane);
        }
      }
    });
    const composerFileInput = pane.el("composer-file-input");
    pane.el("btn-attach").addEventListener("click", () => composerFileInput.click());
    composerFileInput.addEventListener("change", () => {
      if (composerFileInput.files?.length) stageChatFiles(pane, Array.from(composerFileInput.files));
      composerFileInput.value = "";
    });
    composerBox.addEventListener("dragover", (e) => {
      e.preventDefault();
      composerBox.classList.add("dragover");
    });
    composerBox.addEventListener("dragleave", (e) => {
      if (!e.relatedTarget || !composerBox.contains(e.relatedTarget)) {
        composerBox.classList.remove("dragover");
      }
    });
    composerBox.addEventListener("drop", (e) => {
      e.preventDefault();
      composerBox.classList.remove("dragover");
      if (e.dataTransfer?.files?.length) stageChatFiles(pane, Array.from(e.dataTransfer.files));
    });
    pane.el("btn-send").addEventListener("click", () => {
      const activeThread = getActiveThread(pane);
      sendCurrentMessage(pane, isThreadRunning(activeThread) ? composerRunningSendMode(activeThread) : "auto");
    });
    pane.el("btn-steer").addEventListener("click", () => sendCurrentMessage(pane, "steer"));
    pane.el("btn-stop").addEventListener("click", async () => {
      if (!pane.activeThreadId) return;
      const thread = getActiveThread(pane);
      const suffix = isChatThread(thread) && thread.updated_at ? "?observed_at=" + encodeURIComponent(thread.updated_at) : "";
      await apiJson(threadApiPath(pane.activeThreadId, "/cancel") + suffix, { method: "POST" });
      toast(tr("composer.stoppingToast"));
    });
    pane.el("btn-compact-session").addEventListener("click", () => {
      const thread = getActiveThread(pane);
      // A chat compacts at once; it has no focus prompt.
      if (isChatThread(thread)) void compactSession(thread, "");
      else openCompactSessionModal(pane);
    });
    pane.el("btn-reset-session").addEventListener("click", () => {
      openResetSessionModal(pane, { returnFocus: pane.el("btn-header-more") });
    });

    wireRuntimePicker(pane);

    const msgList = pane.el("message-list");
    msgList?.addEventListener("click", (e) => {
      if (!window.matchMedia?.("(hover: none), (max-width: 768px)")?.matches) return;
      if (window.getSelection?.()?.toString().trim()) return;
      const target = e.target instanceof Element ? e.target : e.target?.parentElement;
      if (!target) return;
      if (target.closest("a, button, input, video, summary, .local-file-ref, .thread-ref-link, .block-hover-bar, .msg-reply-quote")) return;
      const applyTouchBarPlacement = (hostEl, isActive) => {
        if (isActive) placeBlockHoverBar(hostEl, pane.el("messages-container"));
        else resetBlockHoverBarPlacement(hostEl);
      };
      const block = target.closest(".msg-wrap.role-assistant .md-block");
      if (block && block.querySelector(":scope > .block-hover-bar")) {
        const next = !block.classList.contains("block-active");
        clearActiveBlocks(block);
        block.classList.toggle("block-active", next);
        applyTouchBarPlacement(block, next);
        return;
      }
      const userTarget = target.closest(".msg-wrap.role-user > .msg-bubble, .msg-wrap.role-user > .msg-attachments");
      if (userTarget) {
        const userWrap = userTarget.closest(".msg-wrap.role-user");
        if (userWrap && userWrap.querySelector(":scope > .block-hover-bar")) {
          const next = !userWrap.classList.contains("block-active");
          clearActiveBlocks(userWrap);
          userWrap.classList.toggle("block-active", next);
          applyTouchBarPlacement(userWrap, next);
          return;
        }
      }
      clearActiveBlocks();
    });

    // Desktop hover and keyboard focus show the same floating bar. Track the
    // hovered and the focused host separately, place a bar when its host is
    // entered, and re-place both on scroll so neither sticks under the header.
    const scrollEl = pane.el("messages-container");
    const barHosts = { pointer: null, focus: null };
    const hoverBarHostFor = (target) => {
      const el = target instanceof Element ? target : target?.parentElement;
      const host = el?.closest(".msg-wrap.role-assistant .md-block, .msg-wrap.role-user");
      return host?.querySelector(":scope > .block-hover-bar") ? host : null;
    };
    const canHover = () => Boolean(window.matchMedia?.("(hover: hover)")?.matches);
    const placeHoverBar = (host) => {
      if (host?.isConnected && !host.classList.contains("block-active")) placeHoverBarInView(host, scrollEl);
    };
    msgList?.addEventListener("pointerover", (e) => {
      if (e.pointerType === "touch" || !canHover()) return;
      const host = hoverBarHostFor(e.target);
      if (host === barHosts.pointer) return;
      barHosts.pointer = host;
      placeHoverBar(host);
    });
    msgList?.addEventListener("pointerleave", () => { barHosts.pointer = null; });
    msgList?.addEventListener("focusin", (e) => {
      if (!canHover()) return;
      barHosts.focus = hoverBarHostFor(e.target);
      placeHoverBar(barHosts.focus);
    });
    msgList?.addEventListener("focusout", (e) => {
      if (!barHosts.focus?.contains(e.relatedTarget)) barHosts.focus = null;
    });
    scrollEl?.addEventListener("scroll", () => {
      for (const key of ["pointer", "focus"]) {
        if (barHosts[key] && !barHosts[key].isConnected) barHosts[key] = null;
      }
      placeHoverBar(barHosts.pointer);
      if (barHosts.focus !== barHosts.pointer) placeHoverBar(barHosts.focus);
    }, { passive: true });
  }

  function wirePaneAttention(pane) {
    pane.el("btn-return-coordinator").addEventListener("click", returnToCoordinator);
    pane.el("attention-reply").addEventListener("click", () => {
      focusPaneComposer(pane);
    });
    pane.el("attention-more").addEventListener("click", () => toggleQuestionExpand(pane));
    // The clamp depends on the banner width, so measure again when it changes.
    if (typeof ResizeObserver === "function") {
      new ResizeObserver(() => syncQuestionExpand(pane)).observe(pane.el("attention-question"));
    }
    pane.el("attention-jump").addEventListener("click", (event) => {
      event.preventDefault();
      void jumpToQuestion(pane, pane.activeThreadId, { interactive: true })
        .catch((err) => toast(tr("error.failed", { msg: err.message })));
    });
    pane.el("attention-dismiss").addEventListener("click", async () => {
      const thread = getActiveThread(pane);
      const request = visibleRequest(thread);
      if (!request || request.approval || (thread.role === "worker" && isThreadRunning(thread))) return;
      const threadId = thread.id;
      const requestId = request.id;
      if (pendingLegacyRequestActions.has(requestId)) return;
      pendingLegacyRequestActions.add(requestId);
      setLegacyAttentionBusy(pane, true);
      try {
        const res = await apiJson(
          `/api/threads/${threadId}/requests/${requestId}/dismiss`, { method: "POST" });
        if (request.choice && choicesByThread.has(threadId)) {
          applyChoiceUpdate({ ...request, status: "dismissed" });
        }
        const updated = res.thread;
        const index = state.threads.findIndex((item) => item.id === threadId);
        if (index >= 0 && updated) {
          state.threads[index] = retainPendingAnchor(updated);
          if (Array.isArray(res.queue)) updateComposerQueue(threadId, res.queue);
          renderSidebarThreads();
          renderChatHeader(pane);
          renderAttention(pane, updated);
        }
      } catch (err) {
        if (err.status === 409) void hydratePane(pane, threadId);
        toast(tr("error.failed", { msg: err.message }));
      } finally {
        pendingLegacyRequestActions.delete(requestId);
        renderAttention(pane, getActiveThread(pane));
      }
    });
  }

  function wirePaneActions(pane) {
    pane.el("btn-fork-coordinator").addEventListener("click", () => void forkCoordinator(pane));
    pane.el("btn-edit-handle").addEventListener("click", () => {
      const thread = getActiveThread(pane);
      if (thread?.role === "coordinator") openThreadTitleForm(thread, true);
    });
    pane.el("btn-rename-thread").addEventListener("click", () => {
      const thread = getActiveThread(pane);
      if (isChatThread(thread)) chatModeRenameActive(pane);
      else if (thread && !thread.is_default) openThreadTitleForm(thread);
    });
    pane.el("btn-resolve-thread").addEventListener("click", () => {
      const thread = getActiveThread(pane);
      if (canResolveOrReopen(thread)) void resolveOrReopenThread(thread);
    });
    pane.el("btn-cleanup-worktree").addEventListener("click", () => {
      const thread = getActiveThread(pane);
      if (thread?.status === "resolved") openResolveModal(thread, true);
    });
  }

  function wirePaneNavigation(pane) {
    pane.el("btn-toggle-sidebar").addEventListener("click", () => {
      setSidebarOpen(!$("sidebar").classList.contains("open"));
    });
    pane.el("btn-header-more").addEventListener("click", (e) => {
      e.stopPropagation();
      setHeaderMenuOpen(pane, !pane.el("header-actions-menu").classList.contains("open"));
    });
    pane.el("header-actions-menu").addEventListener("click", () => setHeaderMenuOpen(pane, false));
    document.addEventListener("click", (e) => {
      const menu = pane.el("header-actions-menu");
      if (menu.classList.contains("open") && !menu.contains(e.target) && !pane.el("btn-header-more").contains(e.target)) {
        setHeaderMenuOpen(pane, false);
      }
    });
    pane.el("btn-open-file").addEventListener("click", () => {
      preview.openPicker({ returnFocus: pane.el("btn-open-file") });
    });
    pane.el("btn-menu-open-file").addEventListener("click", () => {
      preview.openPicker({ returnFocus: pane.el("btn-header-more") });
    });
    pane.el("btn-open-diff").addEventListener("click", () => {
      openDiffModal({
        trigger: pane.el("btn-header-more"),
        fromSplitHeader: hasSplitView() && pane === conversationPanes.worker,
      });
    });
  }

  function wirePanePlan(pane) {
    const workerPlan = pane.el("worker-plan");
    if (!workerPlan) return;
    pane.el("worker-plan-trigger").addEventListener("click", (event) => {
      event.preventDefault();
      const box = pane.el("messages-container");
      handleMessageScroll(pane, box);
      workerPlan.open = !workerPlan.open;
      const threadId = workerPlan.dataset.threadId;
      if (workerPlan.open) collapsedWorkerPlans.delete(threadId);
      else {
        collapsedWorkerPlans.add(threadId);
        if (messageBottomGap(box) <= 1) pane.stickToBottom = true;
      }
      syncMessageBottom(pane, box);
      markVisibleThreadRead(pane);
    });
  }

export {
  wireComposer, wirePaneAttention, wirePaneActions, wirePaneNavigation, wirePanePlan,
};
