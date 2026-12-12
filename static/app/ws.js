import {
  API, state, $, tr, localReplyToByMsgId, recentDequeuedRepliesByThread, postSendSyncTimers,
  WS_DEFAULT_PING_INTERVAL_MS, WS_DEFAULT_PONG_TIMEOUT_MS, WS_DEFAULT_POST_SEND_SYNC_MS,
  WS_DEFAULT_RETRY_BASE_MS, WS_DEFAULT_RETRY_MAX_MS, wsTiming, paneForThread, shared,
} from "./state.js";
import { isThreadRunning } from "./thread-status.js";
import { callbacks } from "./callbacks.js";

  let optimisticMsgSeq = 0;

  function optimisticAttachmentKey(attachments) {
    if (!Array.isArray(attachments) || !attachments.length) return "";
    return attachments.map((a) => a?.id || a?.filename || "").filter(Boolean).sort().join(",");
  }

  function optimisticMatchesServerMessage(opt, sm, queueIds = null) {
    if (!opt?._optimistic || opt.role !== "user" || sm?.role !== "user") return false;
    if (opt._knownIds?.has(sm.id)) return false;
    if (opt._steerQueueId && Array.isArray(queueIds) && queueIds.includes(opt._steerQueueId)) {
      return true;
    }
    const optText = String(opt.content || "").trim();
    const smText = String(sm.content || "").trim();
    const optAttIds = Array.isArray(opt.attachments)
      ? opt.attachments.map((a) => a?.id || a?.filename || "").filter(Boolean)
      : [];
    const smAttIds = Array.isArray(sm.attachments)
      ? sm.attachments.map((a) => a?.id || a?.filename || "").filter(Boolean)
      : [];
    const smAttSet = new Set(smAttIds);
    const optAtts = optimisticAttachmentKey(opt.attachments);
    const smAtts = optimisticAttachmentKey(sm.attachments);
    if (optText || smText) {
      if (optText === smText) {
        if (!optAttIds.length && !smAttIds.length) return true;
        if (optAttIds.length && smAttIds.length) {
          return opt._steered ? optAttIds.every((id) => smAttSet.has(id)) : optAtts === smAtts;
        }
        return Boolean(opt._steered && !optAttIds.length);
      }
      // Coalesced consecutive steer messages join prompts with "\n\n" and merge attachments.
      if (opt._steered && optText && smText.split("\n\n").includes(optText)) {
        return !optAttIds.length || optAttIds.every((id) => smAttSet.has(id));
      }
      if (opt._steered && !optText && optAttIds.length && optAttIds.every((id) => smAttSet.has(id))) {
        return true;
      }
      return false;
    }
    if (optAtts && optAtts === smAtts) return true;
    return Boolean(opt._steered && optAttIds.length && optAttIds.every((id) => smAttSet.has(id)));
  }

  function createOptimisticUserMessage(threadId, {
    content = "",
    attachments = [],
    replyTo = null,
    steerQueueId = "",
    steered = false,
    inFlight = true,
  } = {}) {
    const arr = (state.messagesByThread[threadId] ||= []);
    const knownIds = new Set(arr.filter((m) => !m._optimistic && m.id).map((m) => m.id));
    const msg = {
      id: `optimistic_${++optimisticMsgSeq}`,
      thread_id: threadId,
      role: "user",
      author_label: state.user || tr("reply.you"),
      content,
      attachments: Array.isArray(attachments) ? attachments.slice() : [],
      reply_to: replyTo || null,
      status: "done",
      created_at: new Date().toISOString(),
      _optimistic: true,
      _inFlight: inFlight,
      _steered: steered,
      _steerQueueId: steerQueueId || "",
      _sentAtMs: Date.now(),
      _knownIds: knownIds,
    };
    arr.push(msg);
    return msg;
  }

  function excludePreviouslyQueuedEcho(threadId, message, queueIds) {
    if (!message?.id || !queueIds?.length) return;
    const sent = state.submittedDrafts.get(threadId);
    // Every contributing queue item predates this send, even if the text matches.
    if (sent && queueIds.every(id => sent.queueIds.has(id))) sent.knownMessageIds.add(message.id);
  }

  function reconcileServerMessage(threadId, incoming, {
    optimisticId = null,
    fallbackReply = null,
    queueIds = null,
    preserveExisting = false,
  } = {}) {
    if (!incoming?.id) return { inserted: false, message: incoming };
    excludePreviouslyQueuedEcho(threadId, incoming, queueIds);
    const arr = (state.messagesByThread[threadId] ||= []);
    let msg = incoming;
    const existingIdx = arr.findIndex((m) => m.id === msg.id);
    const matchingOptIndices = [];
    if (optimisticId) {
      const oi = arr.findIndex((m) => m.id === optimisticId);
      if (oi >= 0) matchingOptIndices.push(oi);
    }
    if (msg.role === "user") {
      for (let i = 0; i < arr.length; i++) {
        if (matchingOptIndices.includes(i)) continue;
        if (optimisticMatchesServerMessage(arr[i], msg, queueIds)) {
          matchingOptIndices.push(i);
          if (!Array.isArray(queueIds) || !queueIds.length) break;
        }
      }
    }
    matchingOptIndices.sort((a, b) => a - b);

    if (existingIdx >= 0) {
      let targetIdx = existingIdx;
      for (let k = matchingOptIndices.length - 1; k >= 0; k--) {
        const oi = matchingOptIndices[k];
        if (oi === targetIdx) continue;
        const optReply = arr[oi].reply_to;
        if (!fallbackReply && optReply) fallbackReply = optReply;
        arr.splice(oi, 1);
        if (oi < targetIdx) targetIdx--;
      }
      if (preserveExisting) {
        return { inserted: false, message: arr[targetIdx] };
      }
      const mergedReply = msg.reply_to || arr[targetIdx].reply_to || fallbackReply || localReplyToByMsgId.get(msg.id) || null;
      if (mergedReply && !msg.reply_to) {
        localReplyToByMsgId.set(msg.id, mergedReply);
        msg = { ...msg, reply_to: mergedReply };
      }
      arr[targetIdx] = msg;
      return { inserted: false, message: msg };
    }

    if (matchingOptIndices.length > 0) {
      const primaryIdx = matchingOptIndices[0];
      const optReply = arr[primaryIdx].reply_to;
      const mergedReply = msg.reply_to || optReply || fallbackReply || localReplyToByMsgId.get(msg.id) || null;
      if (mergedReply && !msg.reply_to) {
        localReplyToByMsgId.set(msg.id, mergedReply);
        msg = { ...msg, reply_to: mergedReply };
      }
      arr[primaryIdx] = msg;
      for (let k = matchingOptIndices.length - 1; k >= 1; k--) {
        arr.splice(matchingOptIndices[k], 1);
      }
      return { inserted: true, message: msg };
    }

    if (!msg.reply_to) {
      let resolvedReply = fallbackReply || localReplyToByMsgId.get(msg.id) || null;
      if (!resolvedReply && msg.role === "user") {
        const incomingText = String(msg.content || "").trim();
        const dequeued = recentDequeuedRepliesByThread.get(threadId);
        if (dequeued?.length) {
          const nowMs = Date.now();
          while (dequeued.length && nowMs - dequeued[0].ts > 15000) dequeued.shift();
          const dIdx = dequeued.findIndex((d) => d.content === incomingText);
          if (dIdx >= 0) {
            resolvedReply = dequeued.splice(dIdx, 1)[0].reply_to;
            localReplyToByMsgId.set(msg.id, resolvedReply);
          }
        }
      }
      if (resolvedReply) {
        localReplyToByMsgId.set(msg.id, resolvedReply);
        msg = { ...msg, reply_to: resolvedReply };
      }
    }
    arr.push(msg);
    return { inserted: true, message: msg };
  }

  function clearPostSendSync(threadId) {
    const timer = postSendSyncTimers.get(threadId);
    if (timer) {
      clearTimeout(timer);
      postSendSyncTimers.delete(threadId);
    }
  }

  function syncThreadIfActive(threadId) {
    const pane = paneForThread(threadId);
    if (!pane || pane.activeThreadId !== threadId) return;
    void callbacks.hydratePane(pane, threadId);
  }

  function schedulePostSendSync(threadId, {
    action,
    wasLocallyRunning = false,
    hadStreamingMsg = false,
    hasPendingRequest = false,
    wsSeqBeforeSend = 0,
    wsEpochBeforeSend = "",
    wsLastMsgBeforeSend = 0,
  } = {}) {
    const stateContradicted =
      (action === "started" && (wasLocallyRunning || hadStreamingMsg)) ||
      ((action === "steered" || action === "queued") && !wasLocallyRunning && !hasPendingRequest);
    const wsHeardAfterSend = () =>
      state.wsLastMessageAt > wsLastMsgBeforeSend ||
      Boolean(state.lastWsEpoch && state.lastWsEpoch === wsEpochBeforeSend && state.lastWsSeq > wsSeqBeforeSend);

    clearPostSendSync(threadId);
    if (stateContradicted) {
      syncThreadIfActive(threadId);
      verifyWsLiveness({ resyncOnReconnect: true });
      return;
    }
    if (wsHeardAfterSend()) return;
    const syncDelay = wsTiming("postSendSyncMs", WS_DEFAULT_POST_SEND_SYNC_MS);
    const timer = setTimeout(() => {
      postSendSyncTimers.delete(threadId);
      if (wsHeardAfterSend()) return;
      verifyWsLiveness({ resyncOnReconnect: true });
      const msgs = state.messagesByThread[threadId] || [];
      const currentThread = state.threads.find((t) => t.id === threadId);
      const needsThreadRefresh =
        msgs.some((m) => m._optimistic) ||
        (action === "started" && !isThreadRunning(currentThread)) ||
        action === "steered";
      if (needsThreadRefresh) syncThreadIfActive(threadId);
    }, syncDelay);
    postSendSyncTimers.set(threadId, timer);
  }

  function clearWsPongTimer() {
    if (state.wsPongTimer) {
      clearTimeout(state.wsPongTimer);
      state.wsPongTimer = null;
    }
  }

  function clearWsTimers() {
    if (state.wsPingTimer) {
      clearInterval(state.wsPingTimer);
      state.wsPingTimer = null;
    }
    clearWsPongTimer();
    if (state.wsReconnectTimer) {
      clearTimeout(state.wsReconnectTimer);
      state.wsReconnectTimer = null;
    }
  }

  function scheduleWsReconnect(delayMs) {
    if (state.wsReconnectTimer) clearTimeout(state.wsReconnectTimer);
    state.wsReconnectTimer = setTimeout(() => {
      state.wsReconnectTimer = null;
      connectWs();
    }, delayMs);
  }

  function syncConnectionDot() {
    const dot = $("conn-dot");
    if (!dot) return;
    const wsOpen = state.ws?.readyState === WebSocket.OPEN;
    if (state.bootNeedsResync) {
      dot.className = "conn-dot err";
      if (dot.dataset) dot.dataset.stale = "true";
      const label = tr("boot.staleIndicator");
      dot.title = label;
      dot.setAttribute?.("aria-label", label);
      return;
    }
    if (dot.dataset) delete dot.dataset.stale;
    dot.title = tr("conn.status");
    dot.removeAttribute?.("aria-label");
    if (wsOpen) dot.className = "conn-dot ok";
    else if (state.wsEverOpened) dot.className = "conn-dot err";
    else dot.className = "conn-dot";
  }

  function forceReconnectWs({ resync = false, delayMs = 0 } = {}) {
    const prev = state.ws;
    state.ws = null;
    clearWsTimers();
    if (resync) state.wsNeedsSnapshot = true;
    const dot = $("conn-dot");
    if (dot) dot.className = "conn-dot err";
    if (prev) {
      try { prev.close(); } catch {}
    }
    state.wsRetryMs = wsTiming("retryBaseMs", WS_DEFAULT_RETRY_BASE_MS);
    if (delayMs > 0) scheduleWsReconnect(delayMs);
    else connectWs();
  }

  function sendWsPing(ws = state.ws) {
    if (!ws || state.ws !== ws || ws.readyState !== WebSocket.OPEN) return false;
    if (state.wsPongTimer) return true;
    try {
      ws.send("ping");
    } catch {
      forceReconnectWs({ resync: true });
      return false;
    }
    const timeoutMs = wsTiming("pongTimeoutMs", WS_DEFAULT_PONG_TIMEOUT_MS);
    state.wsPongTimer = setTimeout(() => {
      state.wsPongTimer = null;
      if (state.ws !== ws) return;
      forceReconnectWs({ resync: true });
    }, timeoutMs);
    return true;
  }

  function verifyWsLiveness({ resyncOnReconnect = true } = {}) {
    const ws = state.ws;
    if (!ws || ws.readyState === WebSocket.CLOSED || ws.readyState === WebSocket.CLOSING) {
      forceReconnectWs({ resync: resyncOnReconnect });
      return;
    }
    if (ws.readyState === WebSocket.OPEN) {
      sendWsPing(ws);
    }
  }

  function applyWsHello(data) {
    const previousEpoch = state.lastWsEpoch;
    const nextEpoch = typeof data?.epoch === "string" ? data.epoch : "";
    const latestSeq = Number.isSafeInteger(data?.latest_seq) ? data.latest_seq : 0;
    const replayed = Number.isSafeInteger(data?.replayed) && data.replayed > 0 ? data.replayed : 0;
    const epochChanged = Boolean(previousEpoch && nextEpoch && previousEpoch !== nextEpoch);
    const mustResync = Boolean(data?.resync_required || state.wsNeedsSnapshot || epochChanged);
    if (mustResync) {
      const needsSnapshot = Boolean(previousEpoch || state.wsNeedsSnapshot || (state.activeProjectId && !shared.bootLoadInFlight));
      if (nextEpoch) state.lastWsEpoch = nextEpoch;
      state.lastWsSeq = latestSeq;
      return needsSnapshot;
    }
    if (nextEpoch) {
      const replayBase = Math.max(0, latestSeq - replayed);
      if (state.lastWsEpoch !== nextEpoch) {
        state.lastWsEpoch = nextEpoch;
        state.lastWsSeq = replayBase;
      } else if (!Number.isSafeInteger(state.lastWsSeq) || state.lastWsSeq > replayBase) {
        state.lastWsSeq = replayBase;
      }
    }
    return false;
  }

  function connectWs() {
    clearWsTimers();
    const prev = state.ws;
    if (prev && (prev.readyState === WebSocket.OPEN || prev.readyState === WebSocket.CONNECTING)) {
      state.ws = null;
      try { prev.close(); } catch {}
    }
    const proto = location.protocol === "https:" ? "wss://" : "ws://";
    const cursor = state.lastWsEpoch && !state.wsNeedsSnapshot
      ? "?" + new URLSearchParams({ epoch: state.lastWsEpoch, after_seq: String(state.lastWsSeq) })
      : "";
    const url = `${proto}${location.host}${API("/ws")}${cursor}`;
    const ws = new WebSocket(url);
    state.ws = ws;

    function resync() {
      state.wsNeedsSnapshot = true;
      callbacks.refreshWsSnapshot().then(() => {
        if (state.ws === ws) state.wsNeedsSnapshot = false;
      }).catch(() => {
        if (state.ws === ws) ws.close();
      });
    }

    ws.onopen = () => {
      if (state.ws !== ws) return;
      state.wsEverOpened = true;
      state.wsLastMessageAt = Date.now();
      state.wsRetryMs = wsTiming("retryBaseMs", WS_DEFAULT_RETRY_BASE_MS);
      syncConnectionDot();
      if (state.wsPingTimer) clearInterval(state.wsPingTimer);
      state.wsPingTimer = setInterval(() => {
        sendWsPing(ws);
      }, wsTiming("pingIntervalMs", WS_DEFAULT_PING_INTERVAL_MS));
      callbacks.sendWebPushPresence(ws);
    };
    ws.onclose = () => {
      if (state.ws !== ws) return;
      clearWsTimers();
      syncConnectionDot();
      const retryDelay = state.wsRetryMs;
      state.wsRetryMs = Math.min(state.wsRetryMs * 1.6, wsTiming("retryMaxMs", WS_DEFAULT_RETRY_MAX_MS));
      scheduleWsReconnect(retryDelay);
    };
    ws.onerror = () => {
      if (state.ws !== ws) return;
      try { ws.close(); } catch {}
    };

    ws.onmessage = (ev) => {
      if (state.ws !== ws) return;
      state.wsLastMessageAt = Date.now();
      clearWsPongTimer();
      if (ev.data === "pong") return;
      let msg;
      try {
        msg = JSON.parse(ev.data);
      } catch {
        return;
      }
      const { type, data, epoch, seq } = msg;
      if (type === "pong" || type === "ws.pong") return;
      if (type === "ws.hello") {
        if (applyWsHello(data)) resync();
        return;
      }
      if (epoch === state.lastWsEpoch && Number.isSafeInteger(seq)) {
        if (seq <= state.lastWsSeq) return;
        const missedEvents = state.lastWsSeq > 0 && seq > state.lastWsSeq + 1;
        state.lastWsSeq = seq;
        if (missedEvents) resync();
      }
      if (!data) return;
      callbacks.handleWsEvent(type, data);
    };
  }

export {
  optimisticAttachmentKey, optimisticMatchesServerMessage, createOptimisticUserMessage,
  reconcileServerMessage, clearPostSendSync, schedulePostSendSync, syncConnectionDot, forceReconnectWs,
  verifyWsLiveness, connectWs, excludePreviouslyQueuedEcho,
};
