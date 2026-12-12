import { state, isPaneVisible } from "./state.js";


  function clearMessageJump(pane) {
    if (pane.messageJumpTimer) {
      clearTimeout(pane.messageJumpTimer);
      pane.messageJumpTimer = null;
    }
    pane.messageJumpTarget = null;
    pane.messageJumpKind = "bottom";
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

export {
  clearMessageJump, isAtMessageBottom, maxMessageScrollTop, messageBottomGap, updateScrollBottomButton,
  syncMessageScrollState,
};
