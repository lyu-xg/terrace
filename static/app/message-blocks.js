import {
  state, isChatThread, escHtml, tr, CHECK_SVG, CLOSE_SVG, COPY_SVG, REPLY_SVG, MORE_SVG, QUOTE_ARC_RIGHT_SVG,
  QUOTE_ARC_LEFT_SVG, MARK_UNREAD_SVG, BOOT_CACHED_THREAD, paneForThread, THREAD_ID_PATTERN,
  MARKDOWN_LABEL_CHAR,
} from "./state.js";
import { applyNoAutofillAttrs, focusConversation } from "./panes.js";
import { unescapeLinkLabel, renderMarkdown, renderMessageMarkdown, toast } from "./markdown.js";
import { releaseStoredDraft } from "./storage.js";
import { displayAuthorLabel, shortTime, fullTime, formatRelativeTime } from "./format.js";
import { getActiveThread } from "./sidebar-threads.js";
import { canForkCoordinator, forkCoordinator } from "./thread-modals.js";
import { firstLinePreview } from "./chat-header.js";
import { activeConversationMessages, setChannelView, clearMessageJump, markUnreadFromMessage, updateScrollBottomButton } from "./timeline.js";
import { focusComposerInput } from "./composer-input.js";
import { resizeComposerInput, setComposerPreview } from "./composer.js";
import { canQuickReply, sendQuickReply, canExplainMessage, explainInWorker, EXPLAIN_SVG } from "./message-selection.js";


  const handoffReportHeader = /^\[Handoff req_[a-z0-9]+\]\n/;

  function parseWorkerReport(content) {
    const raw = String(content || "").replace(/\r\n/g, "\n").replace(handoffReportHeader, "");
    const linked = raw.match(new RegExp(`^\\[Worker Update\\] \\[(${MARKDOWN_LABEL_CHAR}+)\\]\\(thread://(${THREAD_ID_PATTERN})\\)`));
    const legacy = raw.match(new RegExp(`^\\[Worker Update\\s*[—-]\\s*([\\s\\S]+?) \\(\\x60(${THREAD_ID_PATTERN})\\x60\\)\\]`));
    const title = linked ? unescapeLinkLabel(linked[1]) : legacy?.[1];
    const header = linked || legacy;
    const body = header ? raw.slice(header[0].length) : raw;
    const meta = body.match(/^\s*- Status:\s*\*\*([\w-]+)\*\*[^\n]*\n?(?:- Branch:[^\n]*\n)?/);
    const report = body.slice(meta?.[0].length || 0).match(/^\s*- (Report|Summary):[^\S\n]*\n([\s\S]*)/);
    const summary = report?.[1] === "Summary" ? report[2].split("\n\nDetails:")[0] : report?.[2];
    const summaryText = firstLinePreview(summary ?? body, 130);
    return {
      threadId: header?.[2] || null,
      status: meta?.[1] === "completed" ? "done" : meta?.[1].toLowerCase() || "done",
      workerTitle: title?.trim() || tr("msg.workerFallbackTitle"),
      summary: summaryText,
    };
  }

  function renderWorkerReportMarkdown(content, threadLookup, fallbackThreadId = state.activeThreadId, { cacheable = false } = {}) {
    // Each block in a batched update can come from a different worktree.
    return (content || "").split(/\n\n---\n\n(?=\[Worker Update\] \[|\[Handoff req_)/).map((report) => {
      const { threadId } = parseWorkerReport(report);
      const body = report.replace(handoffReportHeader, "");
      const mediaContext = { threadId: threadId || fallbackThreadId };
      const rendered = cacheable
        ? renderMessageMarkdown(body, threadLookup, mediaContext, { cacheable: true })
        : renderMarkdown(body, threadLookup, mediaContext);
      return `<div data-media-thread-id="${escHtml(threadId || "")}">${rendered}</div>`;
    }).join("<hr />");
  }

  function canMarkMessageUnread(pane, message) {
    const thread = getActiveThread(pane);
    return Boolean(
      message &&
      !message._optimistic &&
      message.status !== "streaming" &&
      (typeof thread?.last_read_message_id === "string" || Boolean(thread?.[BOOT_CACHED_THREAD])) &&
      thread.status !== "resolved"
    );
  }

  async function copyPlainText(text) {
    const value = String(text ?? "");
    try {
      if (navigator.clipboard?.writeText) {
        await navigator.clipboard.writeText(value);
        return true;
      }
    } catch {
      // Fallback below for non-HTTPS contexts or restricted clipboard permissions.
    }
    try {
      const ta = applyNoAutofillAttrs(document.createElement("textarea"));
      ta.value = value;
      ta.setAttribute("readonly", "");
      ta.style.cssText = "position:fixed;top:-9999px;left:-9999px;opacity:0;";
      document.body.appendChild(ta);
      ta.select();
      const ok = document.execCommand("copy");
      ta.remove();
      return Boolean(ok);
    } catch {
      return false;
    }
  }

  function buildReplyExcerpt(text, maxLen = 240) {
    const collapsed = String(text ?? "").replace(/\s+/g, " ").trim();
    if (!collapsed) return "";
    if (collapsed.length <= maxLen) return collapsed;
    return `${collapsed.slice(0, Math.max(1, maxLen - 1)).trimEnd()}…`;
  }

  function normalizeReplyTo(raw) {
    if (!raw || typeof raw !== "object") return null;
    const messageId = typeof raw.message_id === "string" ? raw.message_id.trim() : "";
    if (!messageId) return null;
    const rawIdx = raw.block_index;
    const blockIndex = typeof rawIdx === "number" && Number.isInteger(rawIdx) && rawIdx >= 0 ? rawIdx : null;
    const excerpt = buildReplyExcerpt(raw.excerpt ?? "");
    const authorLabel = typeof raw.author_label === "string" ? raw.author_label.trim() : "";
    const out = { message_id: messageId, excerpt };
    if (blockIndex !== null) out.block_index = blockIndex;
    if (authorLabel) out.author_label = authorLabel;
    return out;
  }

  function buildReplyToPayload(target) {
    const norm = normalizeReplyTo(target);
    if (!norm) return null;
    const payload = {
      message_id: norm.message_id,
      excerpt: norm.excerpt,
    };
    if (Number.isInteger(norm.block_index) && norm.block_index >= 0) {
      payload.block_index = norm.block_index;
    }
    return payload;
  }

  function mathElementTex(el) {
    if (!el) return "";
    const fromAttr = typeof el.getAttribute === "function" ? el.getAttribute("data-tex") : el.dataset?.tex;
    if (fromAttr && String(fromAttr).trim()) return String(fromAttr).trim();
    const ann = el.querySelector?.('annotation[encoding="application/x-tex"]');
    if (ann?.textContent && String(ann.textContent).trim()) return String(ann.textContent).trim();
    return "";
  }

  function mathElementFallbackText(el) {
    const html = el?.querySelector?.(".katex-html");
    if (html) return String(html.textContent || "").trim();
    return String(el?.textContent || "").trim();
  }

  function replaceMathNodesWithTex(root) {
    if (!root?.querySelectorAll) return;
    // 1. Display math blocks first so nested .katex-display / .katex are not double-processed.
    root.querySelectorAll(".md-math-block").forEach((el) => {
      if (!el.parentNode) return;
      const tex = mathElementTex(el);
      const isInlineDisplay = el.classList?.contains("md-math-block-inline");
      const text = tex ? `$$${tex}$$` : mathElementFallbackText(el);
      el.replaceWith(isInlineDisplay ? text : `\n${text}\n`);
    });
    // 2. Inline math spans.
    root.querySelectorAll(".md-math-inline").forEach((el) => {
      if (!el.parentNode) return;
      const tex = mathElementTex(el);
      const text = tex ? `$${tex}$` : mathElementFallbackText(el);
      el.replaceWith(text);
    });
    // 3. Any standalone KaTeX nodes outside .md-math-* wrappers.
    root.querySelectorAll(".katex-display").forEach((el) => {
      if (!el.parentNode) return;
      const tex = mathElementTex(el);
      const text = tex ? `$$${tex}$$` : mathElementFallbackText(el);
      el.replaceWith(`\n${text}\n`);
    });
    root.querySelectorAll(".katex").forEach((el) => {
      if (!el.parentNode) return;
      const tex = mathElementTex(el);
      const text = tex ? `$${tex}$` : mathElementFallbackText(el);
      el.replaceWith(text);
    });
  }

  function extractBlockCopyText(blockEl) {
    if (!blockEl) return "";
    const clone = blockEl.cloneNode(true);
    clone.querySelectorAll(".block-hover-bar, .copy-code-btn, .md-media-action").forEach((el) => el.remove());
    replaceMathNodesWithTex(clone);
    const code = clone.querySelector(":scope > pre > code, :scope > .md-mermaid > pre > code");
    if (code) return String(code.textContent || "").replace(/\n$/, "");
    const listItems = clone.querySelectorAll("li");
    if (listItems.length) {
      return Array.from(listItems, (li) => String(li.textContent || "").replace(/\s+/g, " ").trim())
        .filter(Boolean)
        .join("\n");
    }
    const tableRows = clone.querySelectorAll("tr");
    if (tableRows.length) {
      return Array.from(tableRows, (trEl) =>
        Array.from(trEl.querySelectorAll("th, td"), (cell) => String(cell.textContent || "").replace(/\s+/g, " ").trim()).join("\t")
      ).filter(Boolean).join("\n");
    }
    clone.querySelectorAll("br").forEach((br) => br.replaceWith("\n"));
    return String(clone.textContent || "")
      .replace(/[ \t]+\n/g, "\n")
      .replace(/\n{3,}/g, "\n\n")
      .trim();
  }

  function extractBlockExcerpt(blockEl) {
    return buildReplyExcerpt(extractBlockCopyText(blockEl));
  }

  function replyAuthorLabel(pane, message) {
    if (!message) return "";
    if (message.role === "user") return message.author_label || state.user || tr("reply.you");
    if (message.author_label) return displayAuthorLabel(message);
    if (message.role === "assistant") {
      const thread = getActiveThread(pane);
      return thread?.role === "coordinator" ? tr("sidebar.coordinator") : tr("msg.workerFallbackTitle");
    }
    return message.role || "";
  }

  function resetBlockHoverBarPlacement(hostEl) {
    hostEl.classList.remove("bar-below", "bar-inside", "bar-offscreen");
    const bar = hostEl.querySelector(":scope > .block-hover-bar");
    if (bar) {
      bar.style.removeProperty("--bar-inside-top");
      bar.style.removeProperty("--bar-shift-x");
    }
  }

  function shiftBarIntoView(bar, boxRect, pad) {
    const barRect = bar.getBoundingClientRect();
    let shiftX = 0;
    if (barRect.right > boxRect.right - pad) {
      shiftX = Math.round(boxRect.right - pad - barRect.right);
    } else if (barRect.left < boxRect.left + pad) {
      shiftX = Math.round(boxRect.left + pad - barRect.left);
    }
    if (shiftX !== 0) bar.style.setProperty("--bar-shift-x", `${shiftX}px`);
  }

  // Tapped Markdown blocks use the same clearances as hovered ones.
  function placeBlockHoverBar(hostEl, scrollEl) {
    if (hostEl.matches(".md-block")) return placeHoverBarInView(hostEl, scrollEl);
    resetBlockHoverBarPlacement(hostEl);
    const bar = hostEl.querySelector(":scope > .block-hover-bar");
    const boxRect = scrollEl?.getBoundingClientRect();
    if (!bar || !boxRect) return;
    const rect = hostEl.getBoundingClientRect();
    const barH = Math.max(bar.offsetHeight || 42, 36);
    const pad = 4;
    const initialBarRect = bar.getBoundingClientRect();
    const minTop = boxRect.top - rect.top + 6;
    const maxTop = boxRect.bottom - rect.top - barH - 6;
    if (initialBarRect.top - 2 < boxRect.top + pad) {
      if (boxRect.bottom - rect.bottom >= barH + 8) {
        hostEl.classList.add("bar-below");
      } else {
        hostEl.classList.add("bar-inside");
        const insideTop = Math.round(Math.max(minTop, Math.min(maxTop, Math.max(6, minTop))));
        bar.style.setProperty("--bar-inside-top", `${insideTop}px`);
      }
    } else if (initialBarRect.bottom > boxRect.bottom - pad) {
      hostEl.classList.add("bar-inside");
      const insideTop = Math.round(Math.max(minTop, Math.min(maxTop, rect.height - barH - 6)));
      bar.style.setProperty("--bar-inside-top", `${insideTop}px`);
    }
    shiftBarIntoView(bar, boxRect, pad);
  }

  const BAR_AVOID_SELECTOR = "a[href], button, summary, input, select, textarea, video, [role='button'], [tabindex]:not([tabindex='-1'])";

  // Clickable controls the bar must not cover: those in the host's message and
  // its neighbours, minus the (hidden) action bars themselves.
  function barAvoidRects(hostEl) {
    const wrap = hostEl.closest(".msg-wrap") || hostEl;
    const rects = [];
    for (const scope of [wrap.previousElementSibling, wrap, wrap.nextElementSibling]) {
      if (!scope) continue;
      for (const el of scope.querySelectorAll(BAR_AVOID_SELECTOR)) {
        if (el.closest(".block-hover-bar, .msg-hover-actions")) continue;
        const r = el.getBoundingClientRect();
        if (r.width > 0 && r.height > 0) rects.push(r);
      }
    }
    return rects;
  }

  // Prefer the upper edge. At the scroll boundary, flip below Markdown
  // blocks or search from the visible bottom of a viewport-filling block.
  function placeHoverBarInView(hostEl, scrollEl) {
    resetBlockHoverBarPlacement(hostEl);
    const bar = hostEl.querySelector(":scope > .block-hover-bar");
    const boxRect = scrollEl?.getBoundingClientRect();
    if (!bar || !boxRect || !hostEl.isConnected) return;
    const rect = hostEl.getBoundingClientRect();
    const barRect = bar.getBoundingClientRect();
    const barH = bar.offsetHeight || barRect.height;
    const pad = 4;
    const viewTop = boxRect.top + pad;
    const viewBottom = boxRect.bottom - pad;
    if (rect.bottom <= boxRect.top || rect.top >= boxRect.bottom) {
      hostEl.classList.add("bar-offscreen");
      return;
    }
    // The hidden bar sits 2px low (translateY) until it fades in.
    const naturalTop = barRect.top - 2;
    if (naturalTop >= viewTop && naturalTop + barH <= viewBottom) {
      shiftBarIntoView(bar, boxRect, pad);
      return;
    }
    const markdown = hostEl.matches(".md-block");
    if (markdown && rect.bottom + 4 + barH <= viewBottom) {
      hostEl.classList.add("bar-below");
      shiftBarIntoView(bar, boxRect, pad);
      return;
    }
    // Never search back up into the first line of a tall Markdown block.
    const first = markdown && getComputedStyle(hostEl.firstElementChild);
    const start = first
      ? parseFloat(first.paddingTop) + (parseFloat(first.lineHeight) || 1.5 * parseFloat(first.fontSize))
      : Math.min(0, rect.height - barH);
    const lo = Math.max(start, viewTop - rect.top);
    const hi = Math.min(Math.max(0, rect.height - barH), viewBottom - barH - rect.top);
    if (lo > hi) {
      hostEl.classList.add("bar-offscreen");
      return;
    }
    const avoid = barAvoidRects(hostEl);
    const overlap = (t) => {
      const top = rect.top + t - 2;
      const bottom = rect.top + t + barH + 2;
      let area = 0;
      for (const r of avoid) {
        const w = Math.min(r.right, barRect.right + 2) - Math.max(r.left, barRect.left - 2);
        const h = Math.min(r.bottom, bottom) - Math.max(r.top, top);
        if (w > 0 && h > 0) area += w * h;
      }
      return area;
    };
    const step = 4;
    let best = hi;
    let bestArea = Infinity;
    for (let i = 0; ; i++) {
      const t = Math.max(lo, hi - i * step);
      const area = overlap(t);
      if (area < bestArea) {
        best = t;
        bestArea = area;
      }
      if (area === 0 || t === lo) break;
    }
    hostEl.classList.add("bar-inside");
    bar.style.setProperty("--bar-inside-top", `${Math.round(best)}px`);
    shiftBarIntoView(bar, boxRect, pad);
  }

  function clearActiveBlocks(exceptEl = null) {
    if (typeof document === "undefined") return;
    document.querySelectorAll(".md-block.block-active, .msg-wrap.block-active").forEach((el) => {
      if (el !== exceptEl) {
        el.classList.remove("block-active");
        resetBlockHoverBarPlacement(el);
      }
    });
  }

  const blockMoreMenuState = {
    el: null,
    trigger: null,
    anchorHost: null,
    open: false,
    wired: false,
  };

  function closeBlockMoreMenu({ restoreFocus = false } = {}) {
    if (!blockMoreMenuState.open) return;
    const prevTrigger = blockMoreMenuState.trigger;
    blockMoreMenuState.open = false;
    blockMoreMenuState.trigger = null;
    if (blockMoreMenuState.anchorHost) {
      blockMoreMenuState.anchorHost.classList.remove("has-menu-open");
      blockMoreMenuState.anchorHost = null;
    }
    if (prevTrigger) prevTrigger.setAttribute("aria-expanded", "false");
    if (blockMoreMenuState.el) {
      blockMoreMenuState.el.classList.add("hidden");
      blockMoreMenuState.el.replaceChildren();
    }
    if (restoreFocus && prevTrigger?.isConnected) {
      prevTrigger.focus({ preventScroll: true });
    }
  }

  function ensureBlockMoreMenu() {
    if (blockMoreMenuState.el) return blockMoreMenuState.el;
    const menu = document.createElement("div");
    menu.className = "block-more-menu hidden";
    menu.setAttribute("role", "menu");
    menu.addEventListener("keydown", (e) => {
      if (e.key === "Escape") {
        e.preventDefault();
        e.stopPropagation();
        closeBlockMoreMenu({ restoreFocus: true });
        return;
      }
      if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return;
      const items = Array.from(menu.querySelectorAll('[role="menuitem"]'));
      if (!items.length) return;
      e.preventDefault();
      const idx = items.indexOf(document.activeElement);
      const step = e.key === "ArrowDown" ? 1 : -1;
      items[(idx + step + items.length) % items.length].focus();
    });
    document.body.appendChild(menu);
    blockMoreMenuState.el = menu;
    if (!blockMoreMenuState.wired) {
      blockMoreMenuState.wired = true;
      document.addEventListener("click", (e) => {
        if (!blockMoreMenuState.open) return;
        if (blockMoreMenuState.el?.contains(e.target) || blockMoreMenuState.trigger?.contains(e.target)) return;
        closeBlockMoreMenu();
      });
      document.addEventListener("scroll", (e) => {
        if (!blockMoreMenuState.open) return;
        const target = e.target;
        const trigger = blockMoreMenuState.trigger;
        if (target === document || target === document.documentElement ||
            (target instanceof Node && trigger && target.contains(trigger))) {
          closeBlockMoreMenu();
        }
      }, { capture: true, passive: true });
      window.addEventListener("resize", () => {
        if (blockMoreMenuState.open) closeBlockMoreMenu();
      });
    }
    return menu;
  }

  function openBlockMoreMenu(triggerBtn, pane, message, { showCopyFull = true, keyboard = false } = {}) {
    if (blockMoreMenuState.open && blockMoreMenuState.trigger === triggerBtn) {
      closeBlockMoreMenu({ restoreFocus: keyboard });
      return;
    }
    closeBlockMoreMenu();
    const items = [];
    const hasContent = Boolean(String(message.content || "").trim());
    const block = triggerBtn.closest(".md-block");
    if (block && canExplainMessage(pane, message) && extractBlockCopyText(block)) {
      items.push({
        icon: EXPLAIN_SVG,
        label: tr("block.explain"),
        className: "block-more-item block-more-explain",
        onSelect: () => {
          closeBlockMoreMenu();
          void explainInWorker(pane, message, extractBlockCopyText(block));
        },
      });
    }
    if (showCopyFull && hasContent) {
      items.push({
        icon: COPY_SVG,
        label: tr("msg.copyFullMessage"),
        className: "block-more-item block-more-copy-full",
        onSelect: async () => {
          closeBlockMoreMenu();
          const ok = await copyPlainText(message.content || "");
          if (ok) toast(tr("action.copied"));
        },
      });
    }
    if (canForkCoordinator(getActiveThread(pane), message)) {
      items.push({
        icon: `<svg class="ico" viewBox="0 0 24 24" aria-hidden="true"><circle cx="6" cy="5" r="2.5"/><circle cx="18" cy="5" r="2.5"/><circle cx="6" cy="19" r="2.5"/><path d="M6 7.5v9M18 7.5c0 7-12 2-12 9"/></svg>`,
        label: tr("thread.forkHere"),
        className: "block-more-item block-more-fork",
        onSelect: () => {
          closeBlockMoreMenu();
          void forkCoordinator(pane, message);
        },
      });
    }
    if (canMarkMessageUnread(pane, message)) {
      items.push({
        icon: MARK_UNREAD_SVG,
        label: tr("read.markUnread"),
        className: "block-more-item mark-unread-btn msg-read-action",
        onSelect: () => {
          closeBlockMoreMenu();
          void markUnreadFromMessage(pane, message.id);
        },
      });
    }
    if (!items.length) return;

    const menu = ensureBlockMoreMenu();
    menu.replaceChildren();
    for (const item of items) {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = item.className;
      btn.setAttribute("role", "menuitem");
      btn.innerHTML = `${item.icon}<span>${escHtml(item.label)}</span>`;
      btn.addEventListener("click", (e) => {
        e.stopPropagation();
        void item.onSelect();
      });
      menu.appendChild(btn);
    }

    const anchorHost = triggerBtn.closest(".md-block") || triggerBtn.closest(".msg-wrap");
    blockMoreMenuState.open = true;
    blockMoreMenuState.trigger = triggerBtn;
    blockMoreMenuState.anchorHost = anchorHost;
    anchorHost?.classList.add("has-menu-open");
    triggerBtn.setAttribute("aria-expanded", "true");
    menu.classList.remove("hidden");

    const rect = triggerBtn.getBoundingClientRect();
    const mw = menu.offsetWidth || 184;
    const mh = menu.offsetHeight || 76;
    const pad = 8;
    let left = rect.right - mw;
    left = Math.max(pad, Math.min(left, window.innerWidth - mw - pad));
    let top = rect.bottom + 4;
    if (top + mh > window.innerHeight - pad && rect.top - mh - 4 >= pad) {
      top = rect.top - mh - 4;
    }
    menu.style.left = `${Math.round(left)}px`;
    menu.style.top = `${Math.round(top)}px`;
    if (keyboard) menu.querySelector('[role="menuitem"]')?.focus();
  }

  function renderComposerReplyBar(pane) {
    const bar = pane?.el("composer-reply-bar");
    if (!bar) return;
    const threadId = pane.activeThreadId;
    const target = threadId ? state.replyTargets[threadId] : null;
    bar.classList.toggle("hidden", !target);
    if (!target) {
      bar.replaceChildren();
      return;
    }
    const author = target.author_label || tr("msg.workerFallbackTitle");
    const excerpt = target.excerpt || "";
    const cancelLabel = tr("reply.cancel");
    bar.innerHTML = `
      <span class="composer-reply-icon" aria-hidden="true">${REPLY_SVG}</span>
      <button type="button" class="composer-reply-main" title="${escHtml(tr("reply.jumpTitle"))}">
        <span class="composer-reply-label">${escHtml(tr("reply.replyingTo", { author }))}</span>
        ${excerpt ? `<span class="composer-reply-excerpt" dir="auto">${escHtml(excerpt)}</span>` : ""}
      </button>
      <button type="button" class="composer-reply-cancel" title="${escHtml(cancelLabel)}" aria-label="${escHtml(cancelLabel)}">${CLOSE_SVG}</button>
    `;
    bar.querySelector(".composer-reply-main")?.addEventListener("click", () => {
      jumpToReplyTarget(pane, target);
    });
    bar.querySelector(".composer-reply-cancel")?.addEventListener("click", () => {
      clearReplyTarget(threadId, { focusInput: true });
    });
  }

  function setReplyTarget(pane, target) {
    if (!pane?.activeThreadId) return;
    const normalized = normalizeReplyTo(target);
    if (!normalized) return;
    releaseStoredDraft(pane.activeThreadId);
    state.replyTargets[pane.activeThreadId] = normalized;
    closeBlockMoreMenu();
    clearActiveBlocks();
    focusConversation(pane);
    renderComposerReplyBar(pane);
    resizeComposerInput(pane);
    setComposerPreview(pane, false);
    focusComposerInput(pane.el("composer-input"), { restoreSelection: true });
  }

  function clearReplyTarget(threadId, { focusInput = false } = {}) {
    if (!threadId || !state.replyTargets[threadId]) return;
    delete state.replyTargets[threadId];
    const pane = paneForThread(threadId);
    if (pane) {
      renderComposerReplyBar(pane);
      resizeComposerInput(pane);
      if (focusInput) focusComposerInput(pane.el("composer-input"), { restoreSelection: true });
    }
  }

  function jumpToReplyTarget(pane, replyTo) {
    const norm = normalizeReplyTo(replyTo);
    if (!pane || !norm) return;
    const box = pane.el("messages-container");
    if (!box) return;
    const id = CSS.escape(norm.message_id);
    const findRow = () => box.querySelector(`[data-message-id="${id}"]`) ||
      box.querySelector(`[data-msg-id="${id}"]`);
    let row = findRow();
    if (!row && pane.externalView) {
      const matches = m => m.id === norm.message_id;
      const search = pane.messageSearch;
      if (activeConversationMessages(pane).some(matches) ||
          (search?.threadId === pane.activeThreadId && search.earlier?.some(matches))) {
        setChannelView(pane, false);
        row = findRow();
      }
    }
    if (!row) {
      toast(tr("reply.targetUnavailable"));
      return;
    }
    let targetEl = row;
    if (Number.isInteger(norm.block_index) && norm.block_index >= 0) {
      const block = row.querySelector(`.md-block[data-block-idx="${norm.block_index}"]`);
      if (block) targetEl = block;
    }
    pane.stickToBottom = false;
    pane.pendingMessageSend = null;
    clearMessageJump(pane);
    const viewport = box.getBoundingClientRect();
    const rect = targetEl.getBoundingClientRect();
    const offset = Math.max(24, (viewport.height - rect.height) / 2);
    const nextTop = Math.max(0, box.scrollTop + rect.top - viewport.top - offset);
    box.scrollTo({
      top: nextTop,
      behavior: window.matchMedia?.("(prefers-reduced-motion: reduce)")?.matches ? "instant" : "smooth",
    });
    pane.lastMessageScrollTop = box.scrollTop;
    updateScrollBottomButton(pane, box);

    clearTimeout(targetEl._replyFlashTimer);
    targetEl.classList.remove("reply-jump-flash");
    void targetEl.offsetWidth;
    targetEl.classList.add("reply-jump-flash");
    const flashToken = {
      messageId: norm.message_id,
      blockIndex: Number.isInteger(norm.block_index) && norm.block_index >= 0 ? norm.block_index : null,
      expiresAt: Date.now() + 1250,
    };
    pane.activeReplyFlash = flashToken;
    targetEl._replyFlashTimer = setTimeout(() => {
      targetEl.classList.remove("reply-jump-flash");
      targetEl._replyFlashTimer = null;
      if (pane.activeReplyFlash === flashToken) pane.activeReplyFlash = null;
    }, 1250);
  }

  function buildReplyQuoteHeader(pane, replyTo, isUser) {
    const norm = normalizeReplyTo(replyTo);
    if (!norm) return null;
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = `msg-reply-quote${isUser ? " is-right" : " is-left"}`;
    btn.dataset.replyMessageId = norm.message_id;
    if (Number.isInteger(norm.block_index)) btn.dataset.replyBlockIdx = String(norm.block_index);
    const excerpt = norm.excerpt || tr("reply.quotedAttachment");
    btn.title = `${tr("reply.jumpTitle")}: ${excerpt}`;
    btn.setAttribute("aria-label", `${tr("reply.jumpTitle")}: ${excerpt}`);
    const quoteText = `<span class="msg-reply-quote-text"><span class="msg-reply-quote-open" aria-hidden="true">&ldquo;</span><span class="msg-reply-quote-body" dir="auto">${escHtml(excerpt)}</span><span class="msg-reply-quote-close" aria-hidden="true">&rdquo;</span></span>`;
    btn.innerHTML = isUser ? `${quoteText}${QUOTE_ARC_RIGHT_SVG}` : `${QUOTE_ARC_LEFT_SVG}${quoteText}`;
    btn.addEventListener("click", (e) => {
      e.stopPropagation();
      if (e.detail > 0) btn.blur();
      jumpToReplyTarget(pane, norm);
    });
    return btn;
  }

  function buildBlockHoverBar(pane, message, { blockEl = null, blockIndex = null, isUser = false } = {}) {
    const bar = document.createElement("div");
    bar.className = isUser ? "block-hover-bar msg-user-hover-bar" : "block-hover-bar";
    bar.setAttribute("role", "toolbar");
    const chat = isChatThread(getActiveThread(pane));
    bar.setAttribute("aria-label", tr(chat ? "action.copy" : "block.reply"));

    const replyTarget = () => {
      const excerpt = blockEl
        ? (extractBlockExcerpt(blockEl) || buildReplyExcerpt(message.content || ""))
        : (buildReplyExcerpt(message.content || "") || (message.attachments?.[0]?.filename || tr("reply.quotedAttachment")));
      return {
        message_id: message.id,
        block_index: Number.isInteger(blockIndex) ? blockIndex : null,
        excerpt,
        author_label: replyAuthorLabel(pane, message),
      };
    };
    if (!chat) {
      const triggerReply = () => setReplyTarget(pane, replyTarget());
      bar._triggerReply = triggerReply;

      const replyBtn = document.createElement("button");
      replyBtn.type = "button";
      replyBtn.className = "block-hover-btn block-reply-btn";
      const replyLabel = tr("block.reply");
      replyBtn.title = replyLabel;
      replyBtn.setAttribute("aria-label", replyLabel);
      replyBtn.innerHTML = REPLY_SVG;
      replyBtn.addEventListener("click", (e) => {
        e.stopPropagation();
        if (e.detail > 0) replyBtn.blur();
        triggerReply();
      });
      bar.appendChild(replyBtn);
    }

    if (blockEl && canQuickReply(getActiveThread(pane), message)) {
      const quick = document.createElement("button");
      quick.type = "button";
      quick.className = "block-hover-btn block-quick-reply-btn";
      quick.title = tr("block.quickReply");
      quick.setAttribute("aria-label", quick.title);
      quick.innerHTML = CHECK_SVG;
      quick.addEventListener("click", async (e) => {
        e.stopPropagation();
        if (e.detail > 1) return;
        quick.disabled = true;
        try {
          await sendQuickReply(pane, message, replyTarget());
        } finally {
          quick.disabled = false;
        }
      });
      bar.appendChild(quick);
    }

    const hasCopyText = blockEl ? Boolean(extractBlockCopyText(blockEl)) : Boolean(String(message.content || "").trim());
    if (blockEl && hasCopyText && canExplainMessage(pane, message)) {
      const explain = document.createElement("button");
      explain.type = "button";
      explain.className = "block-hover-btn block-explain-btn";
      explain.title = tr("block.explain");
      explain.setAttribute("aria-label", explain.title);
      explain.innerHTML = EXPLAIN_SVG;
      explain.addEventListener("click", (e) => {
        e.stopPropagation();
        explain.blur();
        void explainInWorker(pane, message, extractBlockCopyText(blockEl));
      });
      bar.appendChild(explain);
    }
    if (hasCopyText) {
      const copyBtn = document.createElement("button");
      copyBtn.type = "button";
      copyBtn.className = "block-hover-btn block-copy-btn msg-copy-btn";
      const copyLabel = isUser ? tr("msg.copyMessage") : tr("block.copy");
      copyBtn.title = copyLabel;
      copyBtn.setAttribute("aria-label", copyLabel);
      copyBtn.innerHTML = COPY_SVG;
      let resetTimer = null;
      copyBtn.addEventListener("click", async (e) => {
        e.stopPropagation();
        if (e.detail > 0) copyBtn.blur();
        const textToCopy = blockEl ? extractBlockCopyText(blockEl) : (message.content || "");
        const ok = await copyPlainText(textToCopy);
        if (!ok) return;
        clearTimeout(resetTimer);
        copyBtn.classList.add("is-copied");
        copyBtn.innerHTML = CHECK_SVG;
        const copiedLabel = tr("action.copied");
        copyBtn.title = copiedLabel;
        copyBtn.setAttribute("aria-label", copiedLabel);
        resetTimer = setTimeout(() => {
          copyBtn.classList.remove("is-copied");
          copyBtn.innerHTML = COPY_SVG;
          const nextLabel = isUser ? tr("msg.copyMessage") : tr("block.copy");
          copyBtn.title = nextLabel;
          copyBtn.setAttribute("aria-label", nextLabel);
        }, 1500);
      });
      bar.appendChild(copyBtn);
    }

    const showCopyFullInMenu = !isUser && Boolean(String(message.content || "").trim());
    const showUnreadInMenu = canMarkMessageUnread(pane, message);
    if (showCopyFullInMenu || showUnreadInMenu || canForkCoordinator(getActiveThread(pane), message)) {
      const moreBtn = document.createElement("button");
      moreBtn.type = "button";
      moreBtn.className = "block-hover-btn block-more-btn";
      const moreLabel = tr("block.more");
      moreBtn.title = moreLabel;
      moreBtn.setAttribute("aria-label", moreLabel);
      moreBtn.setAttribute("aria-haspopup", "menu");
      moreBtn.setAttribute("aria-expanded", "false");
      moreBtn.innerHTML = MORE_SVG;
      moreBtn.addEventListener("click", (e) => {
        e.stopPropagation();
        openBlockMoreMenu(moreBtn, pane, message, {
          showCopyFull: showCopyFullInMenu,
          keyboard: e.detail === 0,
        });
      });
      bar.appendChild(moreBtn);
    }

    return bar;
  }

  function decorateAssistantBlocks(pane, bubble, message) {
    if (!bubble || !message || message.status === "streaming" || message._optimistic) return 0;
    const blocks = bubble.querySelectorAll(":scope > .md-block");
    for (const block of blocks) {
      const idx = Number.parseInt(block.dataset.blockIdx || "", 10);
      if (!Number.isInteger(idx) || idx < 0) continue;
      block.appendChild(buildBlockHoverBar(pane, message, { blockEl: block, blockIndex: idx, isUser: false }));
    }
    return blocks.length;
  }

  function buildMessageHoverChrome(pane, message, { hasBlocks = false, isUser = false } = {}) {
    const hasTime = Boolean(message.created_at);
    const showFallbackActions = !hasBlocks && !isUser && !message._optimistic && message.status !== "streaming";
    const hasContent = Boolean(String(message.content || "").trim());
    const hasUnread = canMarkMessageUnread(pane, message);
    if (!hasTime && !showFallbackActions) return null;

    const footer = document.createElement("div");
    footer.className = "msg-hover-footer";

    const metaInfo = document.createElement("div");
    metaInfo.className = "msg-hover-meta";
    if (hasTime) {
      const timeEl = document.createElement("time");
      timeEl.className = "msg-rel-time";
      timeEl.dateTime = message.created_at;
      timeEl.dataset.iso = message.created_at;
      timeEl.title = fullTime(message.created_at) || shortTime(message.created_at);
      timeEl.textContent = formatRelativeTime(message.created_at);
      metaInfo.appendChild(timeEl);
    }
    if (message.role === "assistant" && message.author_label) {
      const authorEl = document.createElement("span");
      authorEl.className = "msg-hover-author";
      authorEl.textContent = displayAuthorLabel(message);
      metaInfo.appendChild(authorEl);
    }
    footer.appendChild(metaInfo);

    if (showFallbackActions) {
      const actions = document.createElement("div");
      actions.className = "msg-hover-actions";

      if (!isChatThread(getActiveThread(pane))) {
        const replyBtn = document.createElement("button");
        replyBtn.type = "button";
        replyBtn.className = "msg-hover-btn block-reply-btn";
        const replyLabel = tr("block.reply");
        replyBtn.title = replyLabel;
        replyBtn.setAttribute("aria-label", replyLabel);
        replyBtn.innerHTML = REPLY_SVG;
        replyBtn.addEventListener("click", (e) => {
          if (e.detail > 0) replyBtn.blur();
          const fallbackExcerpt = buildReplyExcerpt(message.content || "") ||
            (message.attachments?.[0]?.filename || tr("reply.quotedAttachment"));
          setReplyTarget(pane, {
            message_id: message.id,
            block_index: null,
            excerpt: fallbackExcerpt,
            author_label: replyAuthorLabel(pane, message),
          });
        });
        actions.appendChild(replyBtn);
      }

      if (hasContent || hasUnread || canForkCoordinator(getActiveThread(pane), message)) {
        const moreBtn = document.createElement("button");
        moreBtn.type = "button";
        moreBtn.className = "msg-hover-btn block-more-btn";
        const moreLabel = tr("block.more");
        moreBtn.title = moreLabel;
        moreBtn.setAttribute("aria-label", moreLabel);
        moreBtn.setAttribute("aria-haspopup", "menu");
        moreBtn.setAttribute("aria-expanded", "false");
        moreBtn.innerHTML = MORE_SVG;
        moreBtn.addEventListener("click", (e) => {
          e.stopPropagation();
          openBlockMoreMenu(moreBtn, pane, message, {
            showCopyFull: hasContent,
            keyboard: e.detail === 0,
          });
        });
        actions.appendChild(moreBtn);
      }

      footer.appendChild(actions);
    }

    return footer;
  }

export {
  setReplyTarget, replyAuthorLabel, copyPlainText,
  parseWorkerReport, renderWorkerReportMarkdown, canMarkMessageUnread,
  buildReplyExcerpt, normalizeReplyTo, buildReplyToPayload, clearActiveBlocks, blockMoreMenuState,
  closeBlockMoreMenu, renderComposerReplyBar, clearReplyTarget, buildReplyQuoteHeader, buildBlockHoverBar,
  decorateAssistantBlocks, buildMessageHoverChrome, placeBlockHoverBar, placeHoverBarInView,
  resetBlockHoverBarPlacement,
};
