import { state, conversationPanes, THREAD_ID } from "./state.js";
import { getActiveThread } from "./thread-status.js";
import { workerPreferenceKey, readPreference, writePreference } from "./storage.js";


  function threadIdFromHash() {
    const prefix = "#thread/";
    const hash = window.location.hash;
    const threadId = hash.startsWith(prefix) ? hash.slice(prefix.length) : "";
    return THREAD_ID.test(threadId) ? threadId : null;
  }

  let conversationHistoryKey;
  let conversationHistoryPosition = 0;
  function writeThreadLocation(threadId, pushHistory) {
    if (!THREAD_ID.test(threadId)) return;
    const hash = `#thread/${threadId}`;
    const workerId = conversationPanes.worker.activeThreadId;
    const same = location.hash === hash && history.state?.terraceProjectId === state.activeProjectId &&
      history.state?.terraceWorkerId === workerId;
    const push = pushHistory && !same;
    const position = (history.state?.terracePosition ?? conversationHistoryPosition) + (push ? 1 : 0);
    if (!same || history.state?.terracePosition !== position) {
      const entry = { ...history.state, terraceProjectId: state.activeProjectId, terraceWorkerId: workerId, terracePosition: position };
      if (push) history.pushState(entry, "", hash);
      else history.replaceState(entry, "", hash);
    }
    const entryKey = window.navigation?.currentEntry?.key;
    const traversed = entryKey && conversationHistoryKey
      ? entryKey !== conversationHistoryKey
      : position !== conversationHistoryPosition;
    conversationHistoryKey = entryKey;
    conversationHistoryPosition = position;
    if (same && !traversed) return;
    // Back/Forward already moved the URL. Persist the selection, including a closed split.
    if (same && !workerId) {
      const key = workerPreferenceKey(state.activeProjectId, getActiveThread(conversationPanes.coordinator));
      if (readPreference(key)) writePreference(key, "");
    }
    writePreference(`last_tid_${state.activeProjectId}`, threadId);
  }

export {
  threadIdFromHash, conversationHistoryKey, conversationHistoryPosition, writeThreadLocation,
};
