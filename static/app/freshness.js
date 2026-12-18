import { state, paneForThread, projectSnapshotCache, toolCallsByThread, PINNED_PREFETCH_MAX } from "./state.js";
import { isThreadRunning } from "./thread-status.js";
import { approvalsByThread, hasApprovalInput } from "./approvals.js";
import { forgetChoices, hasChoiceInput } from "./choices.js";

// This epoch describes continuous coverage by this socket, independently of
// the server replay cursor. An open socket can still be waiting for replay.
function connectedEpoch() {
  return state.wsSessionReady && state.ws?.readyState === WebSocket.OPEN ? state.wsSessionEpoch : null;
}

// Each read keeps the identity of its revision through installation (including
// time spent waiting for a parallel summary). Even a fully applied WS update
// invalidates an older in-flight response. No per-event payload is retained.
function beginCacheRead(id) {
  const read = { id, epoch: connectedEpoch(), session: state.wsSessionEpoch };
  state.cacheReads.set(id, read);
  return read;
}

function currentCacheRead(read) {
  return read && state.cacheReads.get(read.id) === read && read.session === state.wsSessionEpoch;
}

function finishCacheRead(read, entry = null) {
  if (entry) {
    entry.freshEpoch = currentCacheRead(read) && read.epoch === connectedEpoch() ? read.epoch : null;
    entry.dirty = entry.freshEpoch == null;
  }
  if (read && state.cacheReads.get(read.id) === read) state.cacheReads.delete(read.id);
}

function isFresh(entry) {
  return entry?.freshEpoch != null && !entry.dirty && entry.freshEpoch === connectedEpoch();
}

function freshThread(thread) {
  const id = thread?.id;
  return id && state.loadedThreads.has(id) && isFresh(state.historyByThread[id]) &&
    !isThreadRunning(thread) && state.messagesByThread[id]?.every(m => !m._optimistic && m.status !== "streaming");
}

function invalidateCacheRead(id) {
  state.cacheReads.delete(id);
  const entry = state.historyByThread[id] || projectSnapshotCache.get(id);
  if (entry) entry.dirty = true;
}

// Keep room for a split view per pinned project. Eviction drops only the
// server cache. Drafts, read markers and in-flight sends belong to the user.
const MAX_INACTIVE_THREADS = 2 * PINNED_PREFETCH_MAX;

function touchLoadedThread(id) {
  const loaded = state.loadedThreads;
  loaded.delete(id);
  loaded.add(id);
  if (loaded.size <= MAX_INACTIVE_THREADS) return;
  const inactive = [...loaded].filter(tid => !paneForThread(tid) && !state.submittedDrafts.has(tid) &&
    !state.messagesByThread[tid]?.some(m => m._optimistic) && !hasApprovalInput(tid) && !hasChoiceInput(tid));
  for (const tid of inactive.slice(0, Math.max(0, inactive.length - MAX_INACTIVE_THREADS))) {
    loaded.delete(tid);
    delete state.messagesByThread[tid];
    delete state.historyByThread[tid];
    delete state.queueByThread[tid];
    toolCallsByThread.delete(tid);
    approvalsByThread.delete(tid);
    forgetChoices(tid);
  }
}

export {
  beginCacheRead, currentCacheRead, finishCacheRead, invalidateCacheRead, isFresh, freshThread, touchLoadedThread,
};
