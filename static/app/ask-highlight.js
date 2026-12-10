// Jump to question marks the decision line of the request's source message.
// A pane holds one mark, tied to the thread, request and message it was made
// for, and drops it as soon as any of them changes or its text leaves the DOM.
const ASK_HIGHLIGHT = "terrace-ask";

function clearAskHighlight(pane) {
  const mark = pane?.askMark;
  if (!mark) return;
  pane.askMark = null;
  const highlight = globalThis.CSS?.highlights?.get(ASK_HIGHLIGHT);
  if (!highlight) return;
  highlight.delete(mark.range);
  if (!highlight.size) CSS.highlights.delete(ASK_HIGHLIGHT);
}

// mark: { range, line, threadId, requestId, sourceMessageId }
function markAsk(pane, mark) {
  clearAskHighlight(pane);
  if (!mark?.range || typeof Highlight !== "function" || !globalThis.CSS?.highlights) return;
  const highlight = CSS.highlights.get(ASK_HIGHLIGHT) || new Highlight();
  highlight.add(mark.range);
  CSS.highlights.set(ASK_HIGHLIGHT, highlight);
  pane.askMark = mark;
}

// Pass the open request (or null) to also check that the mark still belongs to it.
function syncAskHighlight(pane, request) {
  const mark = pane?.askMark;
  if (!mark) return;
  const stale = !mark.line.isConnected || mark.range.collapsed || pane.activeThreadId !== mark.threadId ||
    (request !== undefined && (request?.id !== mark.requestId || request?.source_message_id !== mark.sourceMessageId));
  if (stale) clearAskHighlight(pane);
}

export { clearAskHighlight, markAsk, syncAskHighlight };
