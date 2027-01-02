import {
  state, escHtml, tr, DISPATCH_BRANCH_SVG, DISPATCH_THREAD_SVG, toolCallsByThread, THREAD_ID_PATTERN,
  THREAD_ID, MARKDOWN_LABEL_CHAR,
} from "./state.js";
import { statusLabel, threadIndicatorStatus, threadStatusDot, displayThreadTitle } from "./thread-status.js";
import { getThreadLookup, threadRefInfo } from "./markdown.js";
import { sidebarWorkerActivity, workerPlanProgress } from "./sidebar.js";
import { summarizeToolCalls, toolCallsCount, fetchMessageToolCalls } from "./work-trace.js";
import { bindMessageActions } from "./message-element.js";
import {
  visibleTimelineMessages, timelineMessageContext, activeConversationMessages, captureConversationPosition,
  restoreConversationPosition, messagesRenderSignature, messageEntryKey,
} from "./timeline.js";
import { preview } from "./boot.js";


  function extractDispatchedThreads(message, threadLookup, currentThreadId = "") {
    const out = [];
    const seen = new Set();
    const add = (id, fallbackTitle) => {
      if (!id || !THREAD_ID.test(id) || id === currentThreadId || seen.has(id)) return;
      const live = threadLookup?.get(id);
      if (live?.role === "coordinator") return;
      seen.add(id);
      out.push({
        id,
        title: displayThreadTitle(live) || fallbackTitle || id,
      });
    };
    if (Array.isArray(message?.dispatched_threads)) {
      for (const item of message.dispatched_threads) {
        if (!item || typeof item !== "object") continue;
        add(item.id || item.thread_id, item.title);
      }
    }
    const info = summarizeToolCalls(message?.tool_calls);
    for (const item of info.dispatchedIds) {
      add(item.id, item.title);
    }
    return out;
  }

  function messageMentionsWorkerThread(message, threadLookup, currentThreadId = "") {
    const raw = String(message?.content || "");
    if (!raw || !raw.includes("thread")) return false;
    const stripped = raw
      .replace(/(^|\n)[ \t]*(`{3,}|~{3,})[^\n]*\n[\s\S]*?(?:\n[ \t]*\2[ \t]*(?=\n|$)|$)/g, "\n")
      .replace(/`[^`\r\n]+`/g, "");
    const linkRe = new RegExp(
      "\\[(" + MARKDOWN_LABEL_CHAR + "+)\\]\\((?:thread://|thread:|#thread/)(" + THREAD_ID_PATTERN + ")\\)",
      "g"
    );
    for (const match of stripped.matchAll(linkRe)) {
      const id = match[2];
      if (!id || id === currentThreadId) continue;
      const live = threadLookup?.get(id);
      if (live?.role === "coordinator") continue;
      if (!threadLookup?.size || live) return true;
    }
    return false;
  }

  const COORD_DISPATCH_HYDRATE_LIMIT = 8;

  function hydrateCoordinatorDispatchRows(pane, threadId, msgs, threadLookup) {
    if (!threadId || pane.activeThreadId !== threadId || !state.loadedThreads.has(threadId)) return;
    const candidates = [];
    let budget = COORD_DISPATCH_HYDRATE_LIMIT;
    for (let i = msgs.length - 1; i >= 0 && budget > 0; i--) {
      const m = msgs[i];
      if (!m || m.role !== "assistant" || !m.tool_calls_omitted || !toolCallsCount(m)) continue;
      if (Array.isArray(m.dispatched_threads)) continue;
      if (!messageMentionsWorkerThread(m, threadLookup, threadId)) continue;
      budget--;
      if (toolCallsByThread.get(threadId)?.has(m.id)) continue;
      candidates.push(m);
    }
    if (!candidates.length) return;
    for (const m of candidates) {
      fetchMessageToolCalls(threadId, m.id).then((loaded) => {
        Object.assign(m, loaded);
        if (pane.activeThreadId !== threadId) return;
        const box = pane.el("messages-container");
        const list = pane.el("message-list");
        const wrap = list?.querySelector(`[data-msg-id="${CSS.escape(m.id)}"]`);
        if (!wrap || pane.externalView) return;
        const peerBody = wrap.querySelector(":scope > .peer-fold > .peer-body");
        if (!peerBody && wrap.querySelector(":scope > .event-fold")) return;
        const content = peerBody || wrap;
        const nextLookup = getThreadLookup();
        const position = captureConversationPosition(pane, box);
        const fold = content.querySelector(":scope > .activity-fold");
        if (fold?._syncActivity) fold._syncActivity(m, nextLookup);
        syncMessageDispatchRows(content, m, nextLookup, threadId);
        const curMsgs = activeConversationMessages(pane);
        const { visible: visibleMsgs } = visibleTimelineMessages(curMsgs, "coordinator", undefined, nextLookup);
        const visibleIdx = visibleMsgs.findIndex((item) => item.id === m.id);
        if (visibleIdx >= 0 && wrap.dataset) {
          wrap.dataset.entryKey = `msg:${messageEntryKey(pane, m, timelineMessageContext(visibleMsgs, visibleIdx, "coordinator"), nextLookup)}`;
        }
        pane.lastRenderedSignature = messagesRenderSignature(pane, threadId, curMsgs);
        restoreConversationPosition(pane, box, position);
      }).catch(() => {});
    }
  }

  function dispatchPlanStepIcon(status) {
    if (status === "done") {
      return `<svg class="ico dispatch-step-ico is-done" viewBox="0 0 16 16" aria-hidden="true"><path d="M3.2 8.4 6.4 11.4 12.8 4.6"/></svg>`;
    }
    if (status === "in_progress") {
      return `<svg class="ico dispatch-step-ico is-spinning" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="5.1" stroke-dasharray="7 4.2" stroke-linecap="round"/></svg>`;
    }
    if (status === "blocked") {
      return `<svg class="ico dispatch-step-ico is-blocked" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="5.4"/><path d="M8 5.2v3.1M8 10.8h.01"/></svg>`;
    }
    if (status === "skipped") {
      return `<svg class="ico dispatch-step-ico is-skipped" viewBox="0 0 16 16" aria-hidden="true"><path d="M4.5 8h7"/></svg>`;
    }
    return `<svg class="ico dispatch-step-ico is-pending" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="5.1" stroke-dasharray="2.4 2.4"/></svg>`;
  }

  function coordDispatchStateIcon(status) {
    if (status === "done") {
      return `<svg class="ico coord-dispatch-state-svg is-done" viewBox="0 0 16 16" aria-hidden="true"><path d="M3.2 8.4 6.4 11.4 12.8 4.6"/></svg>`;
    }
    if (status === "resolved") {
      return `<svg class="ico coord-dispatch-state-svg is-resolved" viewBox="0 0 16 16" aria-hidden="true"><path d="M3.2 8.4 6.4 11.4 12.8 4.6"/></svg>`;
    }
    if (status === "waiting_user") {
      return `<svg class="ico coord-dispatch-state-svg is-waiting" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="5.4"/><path d="M8 5.2v3.1M8 10.8h.01"/></svg>`;
    }
    if (status === "error" || status === "interrupted") {
      return `<svg class="ico coord-dispatch-state-svg is-error" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="5.4"/><path d="m6 6 4 4M10 6l-4 4"/></svg>`;
    }
    return "";
  }

  function buildCoordDispatchRows(dispatched, threadLookup) {
    if (!dispatched.length) return null;
    const list = document.createElement("div");
    list.className = "coord-dispatch-rows";
    list.setAttribute("role", "list");
    list.dataset.dispatchIds = dispatched.map((item) => item.id).join(",");

    for (const item of dispatched) {
      const liveThread = threadLookup?.get(item.id);
      const ref = threadRefInfo(item.id, threadLookup);
      const running = ref.status === "running";
      const label = liveThread ? displayThreadTitle(liveThread) : item.title;

      const rowItem = document.createElement("div");
      rowItem.className = "coord-dispatch-item";
      rowItem.setAttribute("role", "listitem");

      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = `coord-dispatch-row dispatch-chip${running ? " is-running" : ""}${ref.missing ? " is-missing" : ""}`;
      btn.dataset.jumpThread = item.id;
      btn.dataset.threadStatus = ref.status;
      btn.title = ref.title;
      btn.innerHTML = `
        <span class="coord-dispatch-branch-wrap" aria-hidden="true">${DISPATCH_BRANCH_SVG}</span>
        <span class="coord-dispatch-icon-wrap" aria-hidden="true">${DISPATCH_THREAD_SVG}</span>
        <span class="coord-dispatch-title" dir="auto">${escHtml(label)}</span>
        <span class="coord-dispatch-state" role="img" aria-label="${escHtml(statusLabel(ref.status, ref.role))}">
          ${threadStatusDot(ref.status, ref.role)}
          <span class="coord-dispatch-working" aria-hidden="true"><span class="coord-dispatch-working-sep">·</span><span class="coord-dispatch-working-label">${escHtml(tr("work.statusWorking"))}</span></span>
          <span class="coord-dispatch-state-ico">${coordDispatchStateIcon(ref.status)}</span>
        </span>
      `;
      rowItem.appendChild(btn);
      list.appendChild(rowItem);
    }
    return list;
  }

  function syncMessageDispatchRows(wrap, message, threadLookup, currentThreadId) {
    if (!wrap || message?.role !== "assistant") return;
    const dispatched = extractDispatchedThreads(message, threadLookup, currentThreadId);
    const nextKey = dispatched.map((item) => item.id).join(",");
    const existing = wrap.querySelector(":scope > .coord-dispatch-rows");
    if ((existing?.dataset.dispatchIds || "") === nextKey) return;
    existing?.remove();
    if (!dispatched.length) return;
    const rows = buildCoordDispatchRows(dispatched, threadLookup);
    if (!rows) return;
    const anchor = wrap.querySelector(":scope > .coord-context-fold, :scope > .approval-card, :scope > .choice-card, :scope > .msg-hover-footer, :scope > .peer-body-footer");
    if (anchor) anchor.before(rows);
    else wrap.appendChild(rows);
    bindMessageActions(rows, { projectId: state.activeProjectId, threadId: currentThreadId });
  }

  const DISPATCH_POPOVER_OPEN_MS = 100;
  const DISPATCH_POPOVER_CLOSE_MS = 140;
  const dispatchPopoverState = {
    el: null,
    anchor: null,
    threadId: null,
    openTimer: null,
    closeTimer: null,
    wired: false,
  };

  function ensureDispatchPlanPopover() {
    if (dispatchPopoverState.el) return dispatchPopoverState.el;
    const pop = document.createElement("div");
    pop.className = "dispatch-plan-popover hidden";
    pop.setAttribute("role", "tooltip");
    pop.setAttribute("aria-hidden", "true");
    pop.addEventListener("pointerenter", () => {
      clearTimeout(dispatchPopoverState.closeTimer);
      dispatchPopoverState.closeTimer = null;
    });
    pop.addEventListener("pointerleave", (e) => {
      if (dispatchPopoverState.anchor?.contains(e.relatedTarget)) return;
      scheduleDispatchPopoverClose();
    });
    document.body.appendChild(pop);
    dispatchPopoverState.el = pop;
    if (!dispatchPopoverState.wired) {
      dispatchPopoverState.wired = true;
      document.addEventListener("scroll", (e) => {
        if (!dispatchPopoverState.threadId) return;
        if (dispatchPopoverState.el?.contains(e.target)) return;
        hideDispatchPlanPopover();
      }, { capture: true, passive: true });
      window.addEventListener("resize", () => hideDispatchPlanPopover());
      window.addEventListener("hashchange", () => hideDispatchPlanPopover());
      document.addEventListener("keydown", (e) => {
        if (e.key === "Escape" && dispatchPopoverState.threadId) hideDispatchPlanPopover();
      });
    }
    return pop;
  }

  function hideDispatchPlanPopover() {
    clearTimeout(dispatchPopoverState.openTimer);
    clearTimeout(dispatchPopoverState.closeTimer);
    dispatchPopoverState.openTimer = null;
    dispatchPopoverState.closeTimer = null;
    dispatchPopoverState.anchor = null;
    dispatchPopoverState.threadId = null;
    const pop = dispatchPopoverState.el;
    if (!pop) return;
    pop.classList.remove("is-open", "is-below");
    pop.classList.add("hidden");
    pop.setAttribute("aria-hidden", "true");
  }

  function hideDispatchPlanPopoverIf(threadId) {
    if (dispatchPopoverState.threadId === threadId) hideDispatchPlanPopover();
  }

  function scheduleDispatchPopoverClose() {
    clearTimeout(dispatchPopoverState.openTimer);
    dispatchPopoverState.openTimer = null;
    clearTimeout(dispatchPopoverState.closeTimer);
    dispatchPopoverState.closeTimer = setTimeout(() => {
      hideDispatchPlanPopover();
    }, DISPATCH_POPOVER_CLOSE_MS);
  }

  function renderDispatchPlanPopoverContent(threadId) {
    const pop = ensureDispatchPlanPopover();
    const thread = state.threads.find((t) => t.id === threadId);
    if (!thread) return false;
    const plan = workerPlanProgress(thread);
    const title = displayThreadTitle(thread) || threadId;
    const status = threadIndicatorStatus(thread);

    if (plan) {
      pop.innerHTML = `
        <div class="dispatch-popover-head">
          <span class="dispatch-popover-title" dir="auto">${escHtml(title)}</span>
          <span class="dispatch-popover-count">${plan.done}/${plan.total}</span>
        </div>
        <ul class="dispatch-popover-steps">
          ${plan.steps.map((step, index) => `
            <li class="dispatch-popover-step" data-status="${escHtml(step.status)}"${index === plan.active ? ' aria-current="step"' : ""}>
              ${dispatchPlanStepIcon(step.status)}
              <span class="dispatch-popover-step-title" dir="auto">${escHtml(step.title)}</span>
            </li>
          `).join("")}
        </ul>
      `;
      return true;
    }

    const activity = sidebarWorkerActivity.get(thread.id) || thread;
    const preview = activity.current_tool
      ? tr("sidebar.workerUsingTool", { name: activity.current_tool })
      : activity.live_preview || "";
    const fallback = preview || (status === "waiting"
      ? statusLabel(status, thread.role)
      : tr(status === "running" ? "dispatchPopover.workingFallback" : "dispatchPopover.emptyFallback"));
    pop.innerHTML = `
      <div class="dispatch-popover-head">
        <span class="dispatch-popover-title" dir="auto">${escHtml(title)}</span>
        <span class="dispatch-popover-status">${escHtml(statusLabel(status, thread.role))}</span>
      </div>
      <div class="dispatch-popover-fallback" dir="auto">${escHtml(fallback)}</div>
      <div class="dispatch-popover-hint">${escHtml(tr("dispatchPopover.openHint"))}</div>
    `;
    return true;
  }

  function positionDispatchPlanPopover(anchor) {
    const pop = dispatchPopoverState.el;
    if (!pop || !anchor?.isConnected) return;
    const rect = anchor.getBoundingClientRect();
    if (!rect.width && !rect.height) return;
    const margin = 12;
    const gap = 8;
    const popWidth = pop.offsetWidth;
    const popHeight = pop.offsetHeight;
    let left = rect.left;
    if (left + popWidth > window.innerWidth - margin) {
      left = Math.max(margin, window.innerWidth - popWidth - margin);
    }
    if (left < margin) left = margin;
    let top = rect.top - popHeight - gap;
    let below = false;
    if (top < margin) {
      top = Math.min(window.innerHeight - popHeight - margin, rect.bottom + gap);
      below = true;
    }
    pop.style.left = `${Math.round(left)}px`;
    pop.style.top = `${Math.round(Math.max(margin, top))}px`;
    pop.classList.toggle("is-below", below);
  }

  function showDispatchPlanPopover(anchor) {
    if (!anchor?.isConnected) return;
    const threadId = anchor.dataset.jumpThread;
    if (!threadId) return;
    if (!renderDispatchPlanPopoverContent(threadId)) {
      hideDispatchPlanPopover();
      return;
    }
    const pop = ensureDispatchPlanPopover();
    dispatchPopoverState.anchor = anchor;
    dispatchPopoverState.threadId = threadId;
    pop.classList.remove("hidden");
    pop.setAttribute("aria-hidden", "false");
    positionDispatchPlanPopover(anchor);
    pop.classList.add("is-open");
  }

  function requestOpenDispatchPopover(anchor, immediate = false) {
    const threadId = anchor?.dataset.jumpThread;
    if (!threadId || anchor.classList.contains("is-missing")) return;
    clearTimeout(dispatchPopoverState.closeTimer);
    dispatchPopoverState.closeTimer = null;
    if (dispatchPopoverState.threadId === threadId && dispatchPopoverState.anchor === anchor &&
        dispatchPopoverState.el && !dispatchPopoverState.el.classList.contains("hidden")) {
      return;
    }
    clearTimeout(dispatchPopoverState.openTimer);
    if (immediate || (dispatchPopoverState.threadId && dispatchPopoverState.el && !dispatchPopoverState.el.classList.contains("hidden"))) {
      dispatchPopoverState.openTimer = null;
      showDispatchPlanPopover(anchor);
      return;
    }
    dispatchPopoverState.openTimer = setTimeout(() => {
      dispatchPopoverState.openTimer = null;
      showDispatchPlanPopover(anchor);
    }, DISPATCH_POPOVER_OPEN_MS);
  }

  function refreshDispatchPlanPopover(threadId) {
    if (!dispatchPopoverState.threadId || dispatchPopoverState.threadId !== threadId) return;
    if (!dispatchPopoverState.anchor?.isConnected) {
      hideDispatchPlanPopover();
      return;
    }
    if (!renderDispatchPlanPopoverContent(threadId)) {
      hideDispatchPlanPopover();
      return;
    }
    positionDispatchPlanPopover(dispatchPopoverState.anchor);
  }

export {
  extractDispatchedThreads, hydrateCoordinatorDispatchRows, coordDispatchStateIcon, buildCoordDispatchRows,
  syncMessageDispatchRows, dispatchPopoverState, hideDispatchPlanPopover, hideDispatchPlanPopoverIf,
  scheduleDispatchPopoverClose, requestOpenDispatchPopover, refreshDispatchPlanPopover,
};
