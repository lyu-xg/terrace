import { chatListCloseMenu } from "./chat-sidebar.js";
import { chatModeApplyLanguage } from "./chat-mode.js";
import { renderComparison } from "./compare.js";
import { renderBoard } from "./board.js";
import {
  state, $, i18n, tr, REPLY_SVG, desktopConversations, conversationPanes, isDiffModalOpen,
} from "./state.js";
import { syncWorkerMaximizeButton } from "./panes.js";
import { ownerCoordinator, displayThreadTitle } from "./thread-status.js";
import { populateEffortSelect } from "./runtime-select.js";
import {
  renderProjectColorPicker, renderApprovalModeHelp, renderCoordRunningModeHelp, renderProjectPicker,
  setProjectSwitcherOpen,
} from "./projects.js";
import { renderChangesBranchReview } from "./branch-review.js";
import { renderSidebarThreads, getActiveThread } from "./sidebar-threads.js";
import { renderChatHeader } from "./chat-header.js";
import { clearActiveBlocks, closeBlockMoreMenu, renderComposerReplyBar } from "./message-blocks.js";
import { syncThreadRefLinks } from "./message-element.js";
import { renderMessages } from "./timeline.js";
import {
  getDiffThread, syncDiffScopeUI, renderProjectPageHeader, refreshProjectChannels, renderMemory,
  renderLibrary, refreshDiff,
} from "./project-page.js";
import { jumpToThread, renderQuickJumpList, renderQuickJumpSearch } from "./navigation.js";
import { ppApprovalRuleSettingsOpen, refreshProjectPageApprovalRules } from "./project-settings.js";
import { renderResetSessionModal } from "./thread-modals.js";
import { renderComposerPreview } from "./composer.js";
import { renderPendingAttachments } from "./send.js";
import { renderThemeSettings } from "./theme.js";
import { isSidebarCollapsed, setSidebarCollapsed, syncSidebarCollapseUi } from "./sidebar-collapse.js";
import { usage, preview } from "./boot.js";
import { renderNotes } from "./notes.js";
import { closeNotesPane } from "./notes-pane.js";
import { clearAskHighlight } from "./ask-highlight.js";
import { renderWebPush } from "./push.js";
import { renderTasksViewLanguage } from "./tasks-view.js";
import { refreshCapabilities } from "./capabilities.js";


  function applyLanguage(lang) {
    if (i18n) i18n.setLang(lang);
    $("user-label").textContent = state.user || (state.wsEverOpened ? tr("conn.connected") : tr("conn.connecting"));
    renderThemeSettings();
    syncSidebarCollapseUi();
    if (state.appMode === "chat") chatModeApplyLanguage();
    renderProjectPicker();
    renderSidebarThreads();
    renderComparison();
    syncWorkerMaximizeButton();
    if (!$("modal-quickjump").classList.contains("hidden")) {
      renderQuickJumpList($("quickjump-input").value);
      renderQuickJumpSearch();
    }
    for (const pane of Object.values(conversationPanes)) {
      clearAskHighlight(pane);
      renderChatHeader(pane);
      if (pane.activeThreadId) renderMessages(pane);
      renderPendingAttachments(pane);
      renderComposerReplyBar(pane);
      renderComposerPreview(pane);
    }
    if (!$("notes-pane").hidden) renderNotes();
    renderBoard();
    renderWebPush();
    renderTasksViewLanguage();
    if (state.projectPageOpen) {
      renderProjectPageHeader();
      if (state.projectPageTab === "memory") renderMemory();
      else if (state.projectPageTab === "library") renderLibrary();
      else if (state.projectPageTab === "channels") void refreshProjectChannels();
      else if (state.projectPageTab === "capabilities") void refreshCapabilities();
      else if (state.projectPageTab === "settings") {
        renderApprovalModeHelp("pp-approval-mode", "pp-approval-mode-help");
        renderCoordRunningModeHelp();
        if (state.activeProject) renderProjectColorPicker("pp", state.projects.find((item) => item.id === state.activeProjectId) || state.activeProject);
        for (const role of ["coord", "worker"]) {
          const eff = $(`pp-${role}-effort`);
          populateEffortSelect(eff, $(`pp-${role}-driver`).value, eff.disabled ? "" : eff.value, $(`pp-${role}-model`).value, { disableWhenEmpty: true });
        }
        if (ppApprovalRuleSettingsOpen()) void refreshProjectPageApprovalRules();
      }
    }
    if (!$("modal-project").classList.contains("hidden")) {
      renderProjectColorPicker("pf", null);
      for (const role of ["coord", "worker"]) {
        const eff = $(`pf-${role}-effort`);
        populateEffortSelect(eff, $(`pf-${role}-driver`).value, eff.disabled ? "" : eff.value, $(`pf-${role}-model`).value, { disableWhenEmpty: true });
      }
    }
    if (!$("tf-bridge").value && !$("modal-thread").classList.contains("hidden")) {
      populateEffortSelect($("tf-effort"), $("tf-driver").value, $("tf-effort").value, $("tf-model").value);
    }
    usage.refreshLanguage();
    if (!$("modal-reset-session").classList.contains("hidden")) renderResetSessionModal();
    preview.syncImages();
    syncThreadRefLinks();
    if (isDiffModalOpen() && getDiffThread()) {
      syncDiffScopeUI();
      renderChangesBranchReview();
      void refreshDiff();
    }
  }

  // Match the slide-over breakpoint in styles.css.
  const sidebarOverlayMq = window.matchMedia?.("(max-width: 760px)");

  function setHeaderMenuOpen(pane, open) {
    if (open) {
      for (const other of Object.values(conversationPanes)) {
        if (other !== pane) setHeaderMenuOpen(other, false);
      }
    }
    pane.el("header-actions-menu").classList.toggle("open", open);
    pane.el("btn-header-more").setAttribute("aria-expanded", open ? "true" : "false");
  }

  function closeAllHeaderMenus() {
    for (const pane of Object.values(conversationPanes)) setHeaderMenuOpen(pane, false);
  }

  function setSidebarOpen(open) {
    if (!open) {
      chatListCloseMenu();
      setProjectSwitcherOpen(false);
    }
    $("sidebar").classList.toggle("open", open);
    $("sidebar-backdrop").classList.toggle("open", open);
    if (open) {
      closeAllHeaderMenus();
      closeBlockMoreMenu();
      clearActiveBlocks();
    }
  }

  function coordinatorThread() {
    return ownerCoordinator(getActiveThread(), state.threads);
  }

  function returnToCoordinator() {
    const coordinator = coordinatorThread();
    if (coordinator) jumpToThread(coordinator.id, { pushHistory: true });
  }

  const BLOCK_SWIPE_LOCK_DISTANCE = 10;
  const BLOCK_SWIPE_THRESHOLD = 48;
  const BLOCK_SWIPE_FLICK_MIN = 36;
  const BLOCK_SWIPE_FLICK_VELOCITY = 0.45;
  const BLOCK_SWIPE_RESISTANCE = 0.55;
  const BLOCK_SWIPE_MAX_OFFSET = 56;

  function swipeCanCommit(distance, elapsed, threshold) {
    return distance >= threshold || (distance >= 44 && elapsed > 0 && distance / elapsed >= 0.45);
  }

  function blockSwipeCanCommit(distance, elapsed, threshold = BLOCK_SWIPE_THRESHOLD) {
    return distance >= threshold ||
      (distance >= BLOCK_SWIPE_FLICK_MIN && elapsed > 0 && distance / elapsed >= BLOCK_SWIPE_FLICK_VELOCITY);
  }

  function blockSwipeOffset(absDx) {
    const clamped = Math.min(Math.max(0, absDx) * BLOCK_SWIPE_RESISTANCE, BLOCK_SWIPE_MAX_OFFSET);
    return clamped > 0 ? -clamped : 0;
  }

  // Keep split-pane swipes local. A worker can quote its own messages but never move the sidebar.
  function desktopSwipeSurface(target, split, collapsed) {
    if (target.closest("#sidebar")) return collapsed ? null : "sidebar";
    if (target.closest("#notes-pane")) return split ? null : "notes";
    if (split && target.closest("#worker-pane")) return collapsed ? "worker" : null;
    if (target.closest(".main-pane")) return collapsed ? "collapsed" : "expanded";
    return null;
  }

  function wireSwipeNavigation() {
    const app = $("app");
    const hint = $("swipe-hint");
    const label = $("swipe-hint-label");
    let blockIndicator = null;
    let gesture = null;
    let suppressBlockSwipeClick = null;

    function ensureBlockSwipeIndicator() {
      if (blockIndicator?.isConnected) return blockIndicator;
      const el = document.createElement("div");
      el.id = "block-swipe-indicator";
      el.className = "block-swipe-indicator hidden";
      el.setAttribute("aria-hidden", "true");
      el.innerHTML = REPLY_SVG;
      document.body.appendChild(el);
      blockIndicator = el;
      return el;
    }

    function hideBlockSwipeIndicator() {
      if (!blockIndicator) return;
      blockIndicator.classList.add("hidden");
      delete blockIndicator.dataset.ready;
      blockIndicator.style.removeProperty("--swipe-progress");
    }

    function clearBlockSwipeVisual(visualEl) {
      if (!visualEl) return;
      if (visualEl._swipeReturnCleanup) {
        const cleanup = visualEl._swipeReturnCleanup;
        visualEl._swipeReturnCleanup = null;
        cleanup();
        return;
      }
      visualEl.classList.remove("is-swipe-dragging", "is-swipe-returning");
      visualEl.style.removeProperty("transform");
    }

    function springBackBlockSwipeVisual(visualEl) {
      if (!visualEl) return;
      if (visualEl._swipeReturnCleanup) {
        const cleanup = visualEl._swipeReturnCleanup;
        visualEl._swipeReturnCleanup = null;
        cleanup();
      }
      const reduced = window.matchMedia?.("(prefers-reduced-motion: reduce)")?.matches;
      if (reduced || !visualEl.style.transform) {
        visualEl.classList.remove("is-swipe-dragging", "is-swipe-returning");
        visualEl.style.removeProperty("transform");
        return;
      }
      visualEl.classList.remove("is-swipe-dragging");
      visualEl.classList.add("is-swipe-returning");
      void visualEl.offsetWidth;
      visualEl.style.transform = "translateX(0px)";
      let done = false;
      const finish = () => {
        if (done) return;
        done = true;
        clearTimeout(timer);
        visualEl.removeEventListener("transitionend", onEnd);
        if (visualEl._swipeReturnCleanup === finish) visualEl._swipeReturnCleanup = null;
        visualEl.classList.remove("is-swipe-dragging", "is-swipe-returning");
        visualEl.style.removeProperty("transform");
      };
      const onEnd = (e) => {
        if (e.target === visualEl && e.propertyName === "transform") finish();
      };
      const timer = setTimeout(finish, 280);
      visualEl.addEventListener("transitionend", onEnd);
      visualEl._swipeReturnCleanup = finish;
    }

    function surface(target) {
      if (!sidebarOverlayMq?.matches) {
        return desktopSwipeSurface(target, desktopConversations?.matches, isSidebarCollapsed());
      }
      if ($("sidebar").classList.contains("open")) {
        return target.closest("#sidebar, #sidebar-backdrop") ? "drawer" : null;
      }
      return target.closest(".main-pane, .notes-pane") ? "phone" : null;
    }

    function action(area, dx) {
      if (!dx || area === "worker") return;
      if (area === "drawer") {
        if (dx < 0) return { edge: "left", label: tr("swipe.close"), run: () => setSidebarOpen(false) };
        return;
      }
      if (dx < 0 && (area === "sidebar" || area === "expanded")) {
        return { edge: "left", label: tr("swipe.close"), run: () => setSidebarCollapsed(true) };
      }
      if (dx < 0 || area === "sidebar") return;
      const canGoBack = !desktopConversations?.matches && !state.projectPageOpen;
      if (canGoBack && $("app").classList.contains("is-notes-single")) {
        return { edge: "left", label: tr("notes.backToChat"), run: () => closeNotesPane() };
      }
      const thread = getActiveThread();
      if (canGoBack && thread?.role === "worker") {
        const owner = ownerCoordinator(thread, state.threads);
        if (owner) return { edge: "left", label: displayThreadTitle(owner), run: returnToCoordinator };
      }
      if (area === "collapsed") {
        return { edge: "left", label: tr("swipe.menu"), run: () => setSidebarCollapsed(false) };
      }
      if (area === "phone") {
        return { edge: "left", label: tr("swipe.menu"), run: () => setSidebarOpen(true) };
      }
    }

    function blocked() {
      return Boolean(window.getSelection()?.toString() || document.querySelector(
        "#modal-terrace-settings[open], .modal-backdrop:not(.hidden), #project-switcher-popover:not(.hidden), #worker-threads-popover:not(.hidden), " +
        "#composer-slash-menu:not(.hidden), .runtime-picker-menu:not(.hidden), " +
        "#worker-git-bar-menu:not(.hidden), .block-more-menu:not(.hidden), " +
        ".header-actions-menu.open"
      ));
    }

    function scrollsHorizontally(target) {
      for (let el = target; el; el = el.parentElement) {
        if (el.scrollWidth > el.clientWidth + 2 && ["auto", "scroll"].includes(getComputedStyle(el).overflowX)) {
          return true;
        }
      }
      return false;
    }

    function findBlockSwipeTarget(target) {
      if (!target || state.projectPageOpen) return null;
      if (target.closest(".block-hover-bar, textarea, input, select, [contenteditable]")) return null;
      const block = target.closest(".msg-wrap.role-assistant .md-block");
      if (block) {
        const bar = block.querySelector(":scope > .block-hover-bar");
        if (bar?._triggerReply) {
          return { hostEl: block, visualEl: block, triggerReply: bar._triggerReply };
        }
        return null;
      }
      const userTarget = target.closest(".msg-wrap.role-user > .msg-bubble, .msg-wrap.role-user > .msg-attachments");
      if (userTarget) {
        const userWrap = userTarget.closest(".msg-wrap.role-user");
        const bar = userWrap?.querySelector(":scope > .msg-user-hover-bar");
        if (bar?._triggerReply) {
          return { hostEl: userWrap, visualEl: userTarget, triggerReply: bar._triggerReply };
        }
      }
      return null;
    }

    function reset({ animateBlock = false } = {}) {
      if (!gesture) return;
      const prev = gesture;
      gesture = null;
      hint.classList.add("hidden");
      delete hint.dataset.ready;
      hint.style.removeProperty("--swipe-progress");
      hideBlockSwipeIndicator();
      if (prev.mode === "block" && prev.blockTarget?.visualEl) {
        if (animateBlock) springBackBlockSwipeVisual(prev.blockTarget.visualEl);
        else clearBlockSwipeVisual(prev.blockTarget.visualEl);
      }
    }

    function stillEligible() {
      return gesture.split === desktopConversations?.matches && gesture.area === surface(gesture.target) &&
        gesture.thread === state.activeThreadId && gesture.project === state.activeProjectId && !blocked() &&
        (!gesture.blockTarget || gesture.blockTarget.visualEl.isConnected);
    }

    // Suppress any synthetic trailing click generated after a horizontal block-swipe drag.
    document.addEventListener("click", (event) => {
      if (!suppressBlockSwipeClick) return;
      const pending = suppressBlockSwipeClick;
      if (Date.now() > pending.until) {
        suppressBlockSwipeClick = null;
        return;
      }
      const clickEl = event.target instanceof Element ? event.target : event.target?.parentElement;
      if (event.isTrusted && clickEl && pending.container?.contains(clickEl)) {
        suppressBlockSwipeClick = null;
        event.preventDefault();
        event.stopPropagation();
        event.stopImmediatePropagation();
      }
    }, { capture: true });

    // Capture a second finger even if it lands outside the app or on an overlay.
    document.addEventListener("touchstart", (event) => {
      suppressBlockSwipeClick = null;
      reset();
      if (event.touches.length !== 1 || blocked()) return;
      const target = event.target instanceof Element ? event.target : event.target?.parentElement;
      if (!target) return;
      const area = surface(target);
      if (!area || target.closest(".pane-splitter, .conversation-splitter, .compare-columns, textarea, input, select, [contenteditable]") ||
          scrollsHorizontally(target)) return;
      const touch = event.touches[0];
      // Decide before direction lock so an expanded sidebar always wins over block reply.
      const canReply = area === "phone" || area === "collapsed" || area === "worker";
      const blockTarget = canReply ? findBlockSwipeTarget(target) : null;
      gesture = {
        area, target, split: desktopConversations?.matches, thread: state.activeThreadId, project: state.activeProjectId,
        id: touch.identifier, x: touch.clientX, y: touch.clientY, time: event.timeStamp,
        horizontal: false, mode: null, direction: 0, threshold: Math.min(84, window.innerWidth * 0.22),
        blockTarget, blockRect: null, containerRect: null,
      };
    }, { capture: true, passive: true });

    app.addEventListener("touchmove", (event) => {
      if (!gesture) return;
      const touch = event.touches[0];
      if (!event.cancelable || event.touches.length !== 1 || touch.identifier !== gesture.id || !stillEligible()) {
        reset();
        return;
      }
      const dx = touch.clientX - gesture.x;
      const x = Math.abs(dx);
      const y = Math.abs(touch.clientY - gesture.y);
      if (!gesture.horizontal) {
        if (dx < 0 && gesture.blockTarget) {
          if (Math.max(x, y) <= BLOCK_SWIPE_LOCK_DISTANCE) return;
          if (y >= x) {
            reset();
            return;
          }
          if (x <= y * 1.4) return;
          gesture.mode = "block";
        } else {
          if (Math.max(x, y) < 14) return;
          if (y >= x) {
            reset();
            return;
          }
          if (x <= y * 1.4) return;
          gesture.mode = "nav";
        }
      }

      if (gesture.mode === "block") {
        event.preventDefault();
        const { visualEl } = gesture.blockTarget;
        if (!gesture.horizontal) {
          gesture.horizontal = true;
          gesture.direction = -1;
          clearActiveBlocks();
          closeBlockMoreMenu();
          clearBlockSwipeVisual(visualEl);
          gesture.blockRect = visualEl.getBoundingClientRect();
          gesture.containerRect = visualEl.closest(".messages-container")?.getBoundingClientRect() || null;
          visualEl.classList.add("is-swipe-dragging");
          hint.classList.add("hidden");
        }
        const absDx = dx < 0 ? x : 0;
        const offset = blockSwipeOffset(absDx);
        const progress = Math.min(1, absDx / BLOCK_SWIPE_THRESHOLD);
        const ready = absDx > 0 && blockSwipeCanCommit(absDx, event.timeStamp - gesture.time, BLOCK_SWIPE_THRESHOLD);
        visualEl.style.transform = offset ? `translateX(${offset.toFixed(1)}px)` : "";
        if (absDx > 4 && gesture.blockRect) {
          const indicator = ensureBlockSwipeIndicator();
          const boxRect = gesture.containerRect;
          const visibleTop = boxRect ? Math.max(gesture.blockRect.top, boxRect.top + 18) : gesture.blockRect.top;
          const visibleBottom = boxRect ? Math.min(gesture.blockRect.bottom, boxRect.bottom - 18) : gesture.blockRect.bottom;
          const centerY = visibleBottom > visibleTop
            ? (visibleTop + visibleBottom) / 2
            : Math.max(24, Math.min(window.innerHeight - 24, gesture.y));
          const left = Math.round(Math.min(window.innerWidth - 40, Math.max(8, gesture.blockRect.right - 28)));
          indicator.style.left = `${left}px`;
          indicator.style.top = `${Math.round(centerY)}px`;
          indicator.style.setProperty("--swipe-progress", progress.toFixed(3));
          indicator.dataset.ready = String(ready);
          indicator.classList.remove("hidden");
        } else {
          hideBlockSwipeIndicator();
        }
        return;
      }

      const candidate = action(gesture.area, dx);
      if (!candidate) {
        gesture.direction = 0;
        hint.classList.add("hidden");
        return;
      }
      // Claim only an actionable horizontal drag. Native scrolling handles every other touch.
      event.preventDefault();
      gesture.horizontal = true;
      gesture.direction = Math.sign(dx);
      const progress = Math.min(1, x / gesture.threshold);
      hint.style.setProperty("--swipe-progress", progress);
      hint.dataset.edge = candidate.edge;
      hint.dataset.direction = dx > 0 ? "right" : "left";
      hint.dataset.ready = String(swipeCanCommit(x, event.timeStamp - gesture.time, gesture.threshold));
      if (label.textContent !== candidate.label) label.textContent = candidate.label;
      hint.classList.remove("hidden");
    }, { passive: false });

    document.addEventListener("touchend", (event) => {
      if (!gesture) return;
      const touch = Array.from(event.changedTouches || []).find((t) => t.identifier === gesture.id) ||
        event.changedTouches?.[0];
      if (gesture.mode === "block") {
        const finished = gesture;
        let shouldCommit = false;
        if (finished.horizontal && !event.touches.length && touch?.identifier === finished.id && stillEligible()) {
          const dx = touch.clientX - finished.x;
          if (dx < 0 && blockSwipeCanCommit(Math.abs(dx), event.timeStamp - finished.time, BLOCK_SWIPE_THRESHOLD)) {
            shouldCommit = true;
          }
        }
        if (finished.horizontal) {
          suppressBlockSwipeClick = {
            container: finished.blockTarget.hostEl.closest(".msg-wrap") || finished.blockTarget.hostEl,
            until: Date.now() + 400,
          };
          reset({ animateBlock: true });
        } else {
          reset();
        }
        if (shouldCommit) {
          try { navigator.vibrate?.(10); } catch {}
          finished.blockTarget.triggerReply();
        }
        return;
      }
      let candidate;
      if (gesture.horizontal && !event.touches.length && touch?.identifier === gesture.id && stillEligible()) {
        const dx = touch.clientX - gesture.x;
        if (Math.sign(dx) === gesture.direction &&
            swipeCanCommit(Math.abs(dx), event.timeStamp - gesture.time, gesture.threshold)) {
          candidate = action(gesture.area, dx);
        }
      }
      reset();
      candidate?.run();
    }, { passive: true });
    document.addEventListener("touchcancel", () => reset(), { passive: true });
    window.addEventListener("blur", () => reset());
  }

export {
  applyLanguage, sidebarOverlayMq, setHeaderMenuOpen, closeAllHeaderMenus, setSidebarOpen, coordinatorThread,
  returnToCoordinator, wireSwipeNavigation,
};
