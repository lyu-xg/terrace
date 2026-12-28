import { state, isChatThread, tr, conversationPanes, REPLY_SVG, CHECK_SVG, COPY_SVG } from "./state.js";
import { apiJson } from "./format.js";
import { toast } from "./markdown.js";
import { getActiveThread } from "./sidebar-threads.js";
import { isThreadRunning } from "./thread-status.js";
import { composerRunningSendMode } from "./projects.js";
import { sendCurrentMessage } from "./send.js";
import { selectThread } from "./navigation.js";
import { activeConversationMessages } from "./timeline.js";
import {
  clearActiveBlocks, closeBlockMoreMenu, copyPlainText, normalizeReplyTo, replyAuthorLabel, setReplyTarget,
} from "./message-blocks.js";

const EXPLAIN_SVG = '<svg class="ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M12 6c-3-2-6-2-10-1v14c4-1 7-1 10 1 3-2 6-2 10-1V5c-4-1-7-1-10 1Zm0 0v14"/></svg>';

function canQuickReply(thread, message) {
  return Boolean(thread && !isChatThread(thread) && thread.id === message.thread_id && thread.status !== "resolved" &&
    !thread.worktree_cleaned && message.role === "assistant" && !message._optimistic);
}

function sendQuickReply(pane, message, target) {
  const thread = getActiveThread(pane);
  if (!canQuickReply(thread, message)) return false;
  const mode = isThreadRunning(thread) ? composerRunningSendMode(thread) : "auto";
  clearActiveBlocks();
  return sendCurrentMessage(pane, mode, tr("block.quickReplyText"), normalizeReplyTo(target));
}

function canExplainMessage(pane, message) {
  const thread = getActiveThread(pane);
  return message.role === "assistant" && !message._optimistic && message.status !== "streaming" &&
    thread?.role === "coordinator" && thread.status !== "resolved";
}

const pendingExplanations = new Set();

async function explainInWorker(pane, message, excerpt) {
  if (!canExplainMessage(pane, message) || !excerpt.trim() || pendingExplanations.has(message.id)) return;
  const threadId = pane.activeThreadId;
  const visit = state.projectVisit;
  pendingExplanations.add(message.id);
  clearActiveBlocks();
  try {
    const { thread } = await apiJson(`/api/threads/${threadId}/explain-worker`, {
      method: "POST",
      body: JSON.stringify({ message_id: message.id, excerpt, question: tr("block.explainPrompt") }),
    });
    if (visit !== state.projectVisit || threadId !== pane.activeThreadId) return;
    // A live thread.created or thread.updated may have arrived before the HTTP response.
    if (!state.threads.some(t => t.id === thread.id)) state.threads.splice(1, 0, thread);
    await selectThread(thread.id, { pushHistory: true });
  } catch (err) {
    toast(tr("thread.createFailedToast", { msg: err.message }));
  } finally {
    pendingExplanations.delete(message.id);
  }
}

let selectionToolbar = null;
let selectionFrame = 0;

function closeSelectionToolbar() {
  if (selectionFrame) cancelAnimationFrame(selectionFrame);
  selectionFrame = 0;
  if (!selectionToolbar) return false;
  selectionToolbar.remove();
  selectionToolbar = null;
  return true;
}

function selectionPosition(rect, bounds, width, height) {
  const gap = 8;
  const above = rect.top - height - gap;
  const top = above >= bounds.top ? above : rect.bottom + gap;
  return {
    left: Math.max(bounds.left, Math.min((rect.left + rect.right - width) / 2, bounds.right - width)),
    top: Math.max(bounds.top, Math.min(top, bounds.bottom - height)),
  };
}

function selectionBubble(node) {
  const el = node.nodeType === Node.ELEMENT_NODE ? node : node.parentElement;
  if (!el || el.closest('button, input, textarea, select, [contenteditable], [role="menu"], .event-fold, .block-hover-bar')) return null;
  return el.closest(".msg-wrap > .msg-bubble.md-body");
}

function showSelectionToolbar() {
  closeSelectionToolbar();
  const selection = window.getSelection();
  if (!selection || selection.isCollapsed || selection.rangeCount !== 1) return;
  const range = selection.getRangeAt(0);
  const bubble = selectionBubble(range.startContainer);
  if (!bubble || bubble !== selectionBubble(range.endContainer)) return;
  const row = bubble.closest(".msg-wrap");
  const pane = Object.values(conversationPanes).find(p => p.el("message-list")?.contains(row));
  if (!pane || !pane.activeThreadId) return;
  const message = activeConversationMessages(pane).find(m => m.id === row.dataset.msgId);
  const text = selection.toString().trim();
  if (!message || message._optimistic || !text) return;

  const rect = range.getBoundingClientRect();
  const box = pane.el("messages-container").getBoundingClientRect();
  const bounds = {
    top: Math.max(0, box.top) + 6, bottom: Math.min(window.innerHeight, box.bottom) - 6,
    left: Math.max(0, box.left) + 6, right: Math.min(window.innerWidth, box.right) - 6,
  };
  if (!rect.height || rect.bottom < bounds.top || rect.top > bounds.bottom || bounds.right <= bounds.left) return;
  clearActiveBlocks();
  closeBlockMoreMenu();
  const bar = document.createElement("div");
  bar.className = "selection-toolbar";
  bar.setAttribute("role", "toolbar");
  bar.setAttribute("aria-label", tr("selection.actions"));
  // Keep the browser selection intact until the action runs, including native copy.
  bar.addEventListener("mousedown", e => e.preventDefault());
  const add = (name, label, icon, action) => {
    const button = document.createElement("button");
    button.type = "button";
    button.className = "selection-" + name;
    button.innerHTML = icon;
    button.append(document.createTextNode(tr(label)));
    button.addEventListener("click", () => {
      closeSelectionToolbar();
      if (name !== "copy") selection.removeAllRanges();
      action();
    });
    bar.appendChild(button);
    return button;
  };
  const target = {
    message_id: message.id, excerpt: text, author_label: replyAuthorLabel(pane, message),
  };
  const thread = getActiveThread(pane);
  if (!isChatThread(thread)) add("reply", "block.reply", REPLY_SVG, () => setReplyTarget(pane, target));
  if (canQuickReply(thread, message)) {
    const quick = add("quick-reply", "block.quickReplyText", CHECK_SVG, () => sendQuickReply(pane, message, target));
    quick.title = tr("block.quickReply");
    quick.setAttribute("aria-label", quick.title);
  }
  if (canExplainMessage(pane, message)) {
    add("explain", "block.explain", EXPLAIN_SVG, () => explainInWorker(pane, message, text));
  }
  add("copy", "action.copy", COPY_SVG, async () => {
    if (await copyPlainText(text)) toast(tr("action.copied"));
  });

  selectionToolbar = bar;
  bar.style.maxWidth = (bounds.right - bounds.left) + "px";
  document.body.appendChild(bar);
  const pos = selectionPosition(rect, bounds, bar.offsetWidth, bar.offsetHeight);
  bar.style.left = Math.round(pos.left) + "px";
  bar.style.top = Math.round(pos.top) + "px";
}

function wireMessageSelection() {
  const schedule = () => {
    if (!selectionFrame) selectionFrame = requestAnimationFrame(showSelectionToolbar);
  };
  document.addEventListener("selectionchange", schedule);
  document.addEventListener("pointerdown", e => {
    if (!selectionToolbar?.contains(e.target)) closeSelectionToolbar();
  }, true);
  document.addEventListener("scroll", closeSelectionToolbar, { capture: true, passive: true });
  window.addEventListener("resize", closeSelectionToolbar);
}

export {
  canQuickReply, sendQuickReply, canExplainMessage, explainInWorker, EXPLAIN_SVG,
  closeSelectionToolbar, wireMessageSelection,
};
