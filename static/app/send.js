import { compactSession } from "./thread-modals.js";
import {
  API, state, escHtml, tr, FILE_SVG, VIDEO_SVG, REOPEN_SVG, CLOSE_SVG, localReplyToByQueueId, paneForThread,
  isPaneVisible, isVideoAttachment, isPreviewableImageFile, createPreviewObjectUrl, revokeObjectUrlSafely,
  extractHttpErrorMessage, isChatThread, isChatThreadId, threadApiPath, uploadScope,
} from "./state.js";
import { chatModeImagesAllowed, chatModeStoreThread, chatModeRequestPatch, chatModeClientMsgId } from "./chat-mode.js";
import { capturePaneScroll, restorePaneScroll } from "./panes.js";
import { isThreadRunning, isThreadWaiting, pendingUserRequest, needsUserInput } from "./thread-status.js";
import { parseMarkdownListLine, toast } from "./markdown.js";
import {
  readLocal, clearSubmittedDraftStorage, releaseStoredDraft, readDraftAttachments, readPendingUploads,
  syncUploadsInFlightCount, reconcileComposerSlotOrder, saveDraftAttachments,
} from "./storage.js";
import { apiJson, fmtBytes } from "./format.js";
import { composerRunningSendMode } from "./projects.js";
import { getActiveThread } from "./sidebar-threads.js";
import { renderChatHeader } from "./chat-header.js";
import { buildReplyToPayload, renderComposerReplyBar, clearReplyTarget } from "./message-blocks.js";
import {
  markVisibleThreadRead, releaseSearchFocus, handleMessageScroll, jumpToMessageBottom, renderMessages,
} from "./timeline.js";
import { removePendingLibraryUpload, renderLibrary } from "./project-page.js";
import { refreshLibrary } from "./data.js";
import { pinUnreadArrival } from "./navigation.js";
import {
  optimisticAttachmentKey, optimisticMatchesServerMessage, createOptimisticUserMessage,
  reconcileServerMessage, schedulePostSendSync,
} from "./ws.js";
import { getComposerInputValue } from "./composer-input.js";
import {
  renderComposerQueue, applyQueueResponse, updateComposerQueue, refreshQueue, updateComposerInputOverflow, syncComposerSendReady,
  parseSlashCommand, setComposerDraft, currentDraft, recallQueuedItem, setComposerBusy, setComposerPreview,
} from "./composer.js";
import { composerRuntime, isRuntimeSaving } from "./runtime-picker.js";
import { preview } from "./boot.js";

  let pendingUploadSeq = 0;

  function composerShortcut(e, isRunning, defaultRunningMode = "queue") {
    if (e.isComposing || e.keyCode === 229 || e.shiftKey || e.altKey) return null;
    const modified = e.metaKey || e.ctrlKey;
    if (e.key === "ArrowUp" && !modified) return "recall";
    if (e.key !== "Enter") return null;
    if (!isRunning) return "auto";
    return modified ? "steer" : (defaultRunningMode === "steer" ? "steer" : "queue");
  }

  async function actOnQueue(pane, action, queueId) {
    const threadId = pane.activeThreadId;
    if (!threadId || state.busyComposers.has(threadId) || isRuntimeSaving(threadId)) return;
    const thread = getActiveThread(pane);
    if (action === "steer" && !thread?.pending_request?.choice && (needsUserInput(thread) || thread?.pending_request)) return;
    const item = state.queueByThread[threadId]?.find((queued) => queued.id === queueId);
    if (action !== "run-next" && !item) return;
    const path = `${threadApiPath(threadId)}/queue`;
    const queueAtRequest = state.queueByThread[threadId];
    const wasLocallyRunning = isThreadRunning(thread);
    const hadStreamingMsg = (state.messagesByThread[threadId] || []).some((m) => m.status === "streaming");
    const wsSeqBeforeSend = isChatThreadId(threadId) ? state.chat.wsSeq : state.lastWsSeq;
    const wsEpochBeforeSend = state.lastWsEpoch;
    const wsLastMsgBeforeSend = state.wsLastMessageAt;
    setComposerBusy(threadId, true);
    const rollback = action === "edit" ? recallQueuedItem(threadId, item) : null;
    try {
      const res = action === "run-next"
        ? await apiJson(`${path}/run-next`, { method: "POST" })
        : action === "steer"
          ? await apiJson(`${path}/${queueId}/steer`, { method: "POST" })
          : await apiJson(`${path}/${queueId}`, { method: "DELETE" });
      if (action === "steer" && (res.action === "started" || res.action === "steered")) {
        let mutated = false;
        const serverUserMsg = res.user_message || res.message;
        if (serverUserMsg?.id) {
          reconcileServerMessage(threadId, serverUserMsg, { fallbackReply: item?.reply_to || null });
          mutated = true;
        } else {
          const arr = state.messagesByThread[threadId] || [];
          const alreadyPresent = Boolean(res.user_message_id && arr.some((m) => m.id === res.user_message_id));
          if (!alreadyPresent && item) {
            createOptimisticUserMessage(threadId, {
              content: item.content || "",
              choiceRequestId: item.choice_request_id,
              attachments: item.attachments || [],
              replyTo: res.steer_item?.reply_to || item.reply_to || null,
              steerQueueId: res.steer_item?.id || queueId,
              steered: res.action === "steered",
              inFlight: false,
            });
            mutated = true;
          }
        }
        if (res.assistant_message?.id) {
          const { inserted } = reconcileServerMessage(threadId, res.assistant_message, { preserveExisting: true });
          if (inserted) mutated = true;
        }
        if (mutated && pane.activeThreadId === threadId) renderMessages(pane);
        schedulePostSendSync(threadId, {
          action: res.action,
          wasLocallyRunning,
          hadStreamingMsg,
          hasPendingRequest: Boolean(thread?.pending_request && !thread.pending_request.choice),
          wsSeqBeforeSend,
          wsEpochBeforeSend,
          wsLastMsgBeforeSend,
        });
      }
      applyQueueResponse(threadId, res.queue, queueAtRequest);
      if (res.action === "steered") toast(tr("composer.steeringToast"));
    } catch (err) {
      // A network error can hide a successful DELETE. Keep the recalled draft in that case.
      if (err.status >= 400 && err.status < 500) rollback?.();
      if (err.status === 404 && isChatThreadId(threadId) && (action === "delete" || action === "edit")) {
        updateComposerQueue(threadId, (state.queueByThread[threadId] || []).filter(item => item.id !== queueId));
        return;
      }
      const missingRoute = err.status === 404 && /^(Not Found|404\b)/i.test(err.message);
      if (err.status === 404 && !missingRoute) refreshQueue(threadId);
      toast(missingRoute
        ? tr("queue.restartToast")
        : tr("queue.actionFailedToast", { msg: err.message }));
    } finally {
      setComposerBusy(threadId, false);
    }
  }

  function cancelOrDismissPendingUpload(threadId, localId) {
    const list = state.pendingUploadsByThread[threadId];
    if (!list) return;
    const idx = list.findIndex((entry) => entry.localId === localId);
    if (idx < 0) return;
    const [removed] = list.splice(idx, 1);
    removed.cancelled = true;
    try { removed.controller?.abort(); } catch {}
    if (removed.previewUrl) {
      revokeObjectUrlSafely(removed.previewUrl);
      removed.previewUrl = "";
    }
    if (!list.length) delete state.pendingUploadsByThread[threadId];
    const order = state.composerSlotOrderByThread[threadId];
    if (order) {
      const nextOrder = order.filter((slot) => !(slot.kind === "pending" && slot.localId === localId));
      if (nextOrder.length) state.composerSlotOrderByThread[threadId] = nextOrder;
      else delete state.composerSlotOrderByThread[threadId];
    }
    syncUploadsInFlightCount(threadId);
    const pane = paneForThread(threadId);
    if (pane) {
      renderPendingAttachments(pane);
      renderComposerQueue(pane);
    }
  }

  function retryPendingUpload(threadId, localId) {
    const entry = readPendingUploads(threadId).find((item) => item.localId === localId);
    if (!entry || entry.status !== "error") return;
    entry.status = "uploading";
    entry.errorMsg = "";
    entry.cancelled = false;
    entry.controller = typeof AbortController === "function" ? new AbortController() : null;
    syncUploadsInFlightCount(threadId);
    const pane = paneForThread(threadId);
    if (pane) {
      renderPendingAttachments(pane);
      renderComposerQueue(pane);
    }
    void uploadSingleChatFile(entry);
  }

  function renderPendingAttachments(pane) {
    const bar = pane?.el?.("composer-attachments");
    if (!bar) return;
    const threadId = pane.activeThreadId;
    const attachments = readDraftAttachments(threadId);
    const pending = readPendingUploads(threadId);
    const slots = reconcileComposerSlotOrder(threadId, attachments, pending);
    const attById = new Map(attachments.map((att) => [att.id, att]));
    const pendingById = new Map(pending.map((entry) => [entry.localId, entry]));
    const scrollLeft = bar.dataset?.threadId === threadId ? bar.scrollLeft : 0;
    if (bar.dataset) bar.dataset.threadId = threadId || "";
    bar.classList.toggle("hidden", !slots.length);

    const row = document.createDocumentFragment();
    for (const [index, slot] of slots.entries()) {
      if (slot.kind === "att") {
        const att = attById.get(slot.id);
        if (!att) continue;
        const chip = document.createElement("div");
        const video = isVideoAttachment(att);
        chip.className = att.is_image
          ? "att-chip att-chip-image"
          : video ? "att-chip att-chip-file att-chip-video" : "att-chip att-chip-file";
        chip.setAttribute("role", "listitem");
        if (chip.dataset) chip.dataset.attachmentId = att.id;
        const size = fmtBytes(att.size_bytes);
        chip.title = `${att.filename} (${size})`;
        const path = `${uploadScope(threadId)}/${att.id}`;
        const remove = escHtml(tr("composer.removeAttachment", { name: att.filename, size }));
        const preview = att.is_image
          ? `<img class="att-chip-thumb" src="${escHtml(API(path))}" alt="" />`
          : `${video ? VIDEO_SVG : FILE_SVG}<span class="att-chip-name">${escHtml(att.filename)}</span><span class="att-chip-size">${size}</span>`;
        chip.innerHTML = `${preview}
          <button type="button" class="att-chip-rm" title="${remove}" aria-label="${remove}">${CLOSE_SVG}</button>`;
        const button = chip.querySelector("button");
        button?.addEventListener("click", async (event) => {
          if (state.busyComposers.has(threadId)) return;
          const restoreFocus = event.detail === 0 && document.activeElement === button;
          saveDraftAttachments(threadId, readDraftAttachments(threadId).filter((x) => x.id !== att.id));
          if (restoreFocus) {
            const next = bar.children[Math.min(index, bar.childElementCount - 1)]?.querySelector("button");
            (next || pane.el("btn-attach"))?.focus();
          }
          try {
            await apiJson(path, { method: "DELETE" });
          } catch (_) {}
        });
        row.appendChild(chip);
      } else {
        const entry = pendingById.get(slot.localId);
        if (!entry) continue;
        const chip = document.createElement("div");
        const isErr = entry.status === "error";
        const size = fmtBytes(entry.sizeBytes);
        const statusText = isErr ? tr("composer.uploadFailedShort") : tr("composer.uploading");
        const removeLabel = isErr
          ? tr("composer.dismissFailedUpload", { name: entry.filename })
          : tr("composer.cancelUpload", { name: entry.filename });
        const retryLabel = tr("composer.retryUpload", { name: entry.filename });
        chip.setAttribute("role", "listitem");
        if (chip.dataset) {
          chip.dataset.uploadLocalId = entry.localId;
          chip.dataset.uploadStatus = entry.status;
        }
        chip.title = isErr
          ? `${entry.filename} (${size}) · ${entry.errorMsg || statusText}`
          : `${entry.filename} (${size}) · ${statusText}`;
        if (entry.isImage) {
          chip.className = `att-chip att-chip-image ${isErr ? "is-upload-error" : "is-uploading"}`;
          const thumbHtml = entry.previewUrl
            ? `<img class="att-chip-thumb" src="${escHtml(entry.previewUrl)}" alt="${escHtml(entry.filename)}" />`
            : "";
          const overlayHtml = isErr
            ? `<span class="att-chip-upload-overlay">
                <button type="button" class="att-chip-retry" title="${escHtml(retryLabel)}" aria-label="${escHtml(retryLabel)}">${REOPEN_SVG}</button>
              </span>`
            : `<span class="att-chip-upload-overlay" aria-hidden="true">
                <span class="att-chip-image-spinner"><span class="att-upload-spinner"></span></span>
                <span class="att-chip-upload-badge">${escHtml(statusText)}</span>
              </span>`;
          chip.innerHTML = `${thumbHtml}${overlayHtml}
            <button type="button" class="att-chip-rm" title="${escHtml(removeLabel)}" aria-label="${escHtml(removeLabel)}">${CLOSE_SVG}</button>`;
        } else {
          chip.className = `${entry.isVideo ? "att-chip att-chip-file att-chip-video" : "att-chip att-chip-file"} ${isErr ? "is-upload-error" : "is-uploading"}`;
          chip.innerHTML = `${entry.isVideo ? VIDEO_SVG : FILE_SVG}
            <span class="att-chip-meta">
              <span class="att-chip-name">${escHtml(entry.filename)}</span>
              <span class="att-chip-status${isErr ? " is-error" : ""}">
                ${isErr ? "" : `<span class="att-upload-spinner att-upload-spinner-xs" aria-hidden="true"></span>`}
                <span>${escHtml(statusText)}</span>
                ${entry.sizeBytes > 0 ? `<span class="att-chip-size">· ${escHtml(size)}</span>` : ""}
              </span>
            </span>
            ${isErr ? `<button type="button" class="att-chip-retry" title="${escHtml(retryLabel)}" aria-label="${escHtml(retryLabel)}">${REOPEN_SVG}</button>` : ""}
            <button type="button" class="att-chip-rm" title="${escHtml(removeLabel)}" aria-label="${escHtml(removeLabel)}">${CLOSE_SVG}</button>`;
        }
        const retryBtn = chip.querySelector(".att-chip-retry");
        retryBtn?.addEventListener("click", () => {
          retryPendingUpload(threadId, entry.localId);
        });
        const rmBtn = chip.querySelector(".att-chip-rm");
        rmBtn?.addEventListener("click", (event) => {
          const restoreFocus = event.detail === 0 && document.activeElement === rmBtn;
          cancelOrDismissPendingUpload(threadId, entry.localId);
          if (restoreFocus) {
            const next = bar.children[Math.min(index, bar.childElementCount - 1)]?.querySelector("button");
            (next || pane.el("btn-attach"))?.focus();
          }
        });
        row.appendChild(chip);
      }
    }
    bar.replaceChildren(row);
    bar.scrollLeft = scrollLeft;
    syncComposerSendReady(pane);
    const input = pane.el?.("composer-input");
    if (input && isPaneVisible(pane)) updateComposerInputOverflow(input);
  }

  async function uploadSingleChatFile(entry) {
    if (!entry || entry.cancelled) return;
    const { projectId, threadId, localId } = entry;
    try {
      const res = await fetch(API(uploadScope(threadId, projectId)), {
        method: "POST",
        headers: {
          "Content-Type": entry.mimeType,
          "X-Filename": encodeURIComponent(entry.filename),
          "X-Thread-Id": threadId,
        },
        body: entry.file,
        signal: entry.controller?.signal,
      });
      if (!res.ok) throw new Error(await extractHttpErrorMessage(res));
      const data = await res.json();
      if (entry.cancelled) {
        if (data?.attachment?.id) {
          void apiJson(`${uploadScope(threadId, projectId)}/${data.attachment.id}`, { method: "DELETE" }).catch(() => {});
        }
        return;
      }
      if (!data?.attachment) throw new Error("Invalid upload response");

      const pendingList = state.pendingUploadsByThread[threadId] || [];
      const pendingIdx = pendingList.findIndex((item) => item.localId === localId);
      if (pendingIdx >= 0) pendingList.splice(pendingIdx, 1);
      if (!pendingList.length) delete state.pendingUploadsByThread[threadId];

      const order = state.composerSlotOrderByThread[threadId];
      if (order) {
        const slotIdx = order.findIndex((slot) => slot.kind === "pending" && slot.localId === localId);
        if (slotIdx >= 0) order[slotIdx] = { kind: "att", id: data.attachment.id };
        else order.push({ kind: "att", id: data.attachment.id });
      }
      const existingById = new Map(readDraftAttachments(threadId).map((att) => [att.id, att]));
      existingById.set(data.attachment.id, data.attachment);
      const nextAttachments = [];
      const seen = new Set();
      for (const slot of state.composerSlotOrderByThread[threadId] || []) {
        if (slot.kind === "att" && existingById.has(slot.id) && !seen.has(slot.id)) {
          seen.add(slot.id);
          nextAttachments.push(existingById.get(slot.id));
        }
      }
      for (const att of existingById.values()) {
        if (!seen.has(att.id)) {
          seen.add(att.id);
          nextAttachments.push(att);
        }
      }
      syncUploadsInFlightCount(threadId);
      saveDraftAttachments(threadId, nextAttachments);
      if (entry.previewUrl) {
        revokeObjectUrlSafely(entry.previewUrl);
        entry.previewUrl = "";
      }
      const targetPane = paneForThread(threadId);
      if (targetPane) renderComposerQueue(targetPane);
    } catch (err) {
      if (entry.cancelled || err?.name === "AbortError") {
        cancelOrDismissPendingUpload(threadId, localId);
        return;
      }
      entry.status = "error";
      entry.errorMsg = err?.message || "Upload failed";
      entry.controller = null;
      syncUploadsInFlightCount(threadId);
      const targetPane = paneForThread(threadId);
      if (targetPane) {
        renderPendingAttachments(targetPane);
        renderComposerQueue(targetPane);
      }
      toast(tr("composer.attachFailedToast", { name: entry.filename || "file", msg: entry.errorMsg }));
    }
  }

  async function stageChatFiles(pane, files) {
    const projectId = state.activeProjectId;
    const threadId = pane?.activeThreadId;
    const fileList = Array.from(files || []).filter(Boolean);
    if ((!projectId && !isChatThreadId(threadId)) || !threadId || !fileList.length) return;
    if (isChatThreadId(threadId) && !chatModeImagesAllowed(pane, fileList)) return;
    releaseStoredDraft(threadId);
    const pendingList = (state.pendingUploadsByThread[threadId] ||= []);
    const order = reconcileComposerSlotOrder(threadId);
    const batch = [];
    for (const file of fileList) {
      const fname = file.name || `pasted-${Date.now()}.png`;
      const isImg = isPreviewableImageFile(file, fname);
      const entry = {
        localId: `upload_${++pendingUploadSeq}`,
        projectId,
        threadId,
        file,
        filename: fname,
        mimeType: file.type || "application/octet-stream",
        sizeBytes: Number(file.size) || 0,
        isImage: isImg,
        isVideo: !isImg && isVideoAttachment({ filename: fname, mime_type: file.type, is_image: false }),
        previewUrl: isImg ? createPreviewObjectUrl(file) : "",
        status: "uploading",
        errorMsg: "",
        controller: typeof AbortController === "function" ? new AbortController() : null,
        cancelled: false,
      };
      pendingList.push(entry);
      order.push({ kind: "pending", localId: entry.localId });
      batch.push(entry);
    }
    state.composerSlotOrderByThread[threadId] = order;
    syncUploadsInFlightCount(threadId);
    const targetPane = paneForThread(threadId) || pane;
    if (targetPane?.activeThreadId === threadId) {
      renderPendingAttachments(targetPane);
      renderComposerQueue(targetPane);
    }
    await Promise.all(batch.map((entry) => uploadSingleChatFile(entry)));
  }

  function composerMessageContent(draft) {
    const lines = draft.replace(/^(?:[ \t]*\n)*/, "").split("\n");
    const indent = parseMarkdownListLine(lines[0])?.indent;
    if (!indent) return draft.trim();
    // The API trims leading whitespace. Shift the opening list together so
    // its first item and its siblings still have the same indentation.
    for (let index = 0; index < lines.length; index++) {
      if (!lines[index].trim()) continue;
      if (!parseMarkdownListLine(lines[index])?.indent.startsWith(indent)) break;
      lines[index] = lines[index].slice(indent.length);
    }
    return lines.join("\n").trim();
  }

  function resumeConfirmedMessageSend(pane) {
    const pending = pane.pendingMessageSend;
    if (!pending?.confirmed || !isPaneVisible(pane) || document.hidden) return;
    const box = pane.el("messages-container");
    handleMessageScroll(pane, box);
    if (pane.pendingMessageSend !== pending) return;
    pane.pendingMessageSend = null;
    if (pending.provisionalDivider &&
        state.readDividerByThread[pane.activeThreadId] === pending.provisionalDivider) {
      delete state.readDividerByThread[pane.activeThreadId];
      renderMessages(pane);
    }
    jumpToMessageBottom(pane, box);
    markVisibleThreadRead(pane);
  }

  function restoreDeferredUnread(pane, pending) {
    if (pane.pendingMessageSend !== pending) return;
    pane.pendingMessageSend = null;
    if (pending.historyBeforeSend) {
      if (isPaneVisible(pane)) restorePaneScroll(pane, pending.historyBeforeSend);
      else pane.hiddenScroll = pending.historyBeforeSend;
    }
    const threadId = pane.activeThreadId;
    const message = state.messagesByThread[threadId]?.find((row) => row.id === pending.deferredUnreadId);
    if (message && pinUnreadArrival(threadId, message)) renderMessages(pane);
  }

  function confirmComposerEcho(threadId, messages, queue, fromSnapshot = false) {
    const sent = state.submittedDrafts.get(threadId);
    if (!sent || sent.echo) return;
    const matches = row => !row.choice_request_id && row.content === sent.content &&
      row.reply_to?.message_id === sent.replyTo?.message_id &&
      row.reply_to?.block_index === sent.replyTo?.block_index &&
      optimisticAttachmentKey(row.attachments) === optimisticAttachmentKey(sent.attachments);
    const recent = row => !row.created_at || Date.parse(row.created_at) >= sent.startedAt;
    const message = messages.find(row => row?.id && !row._optimistic && !row.channel_origin && row.role === "user" &&
      (!fromSnapshot || recent(row)) && !sent.knownMessageIds.has(row.id) && (matches(row) ||
        (sent.optimistic?._steered && optimisticMatchesServerMessage(sent.optimistic, row))));
    if (message) {
      sent.echo = { action: sent.optimistic?._steered ? "steered" : "started", user_message: message };
    } else if (queue.some(row => row?.id && !row.channel_origin && (!row.sender_role || row.sender_role === "user") &&
        !sent.queueIds.has(row.id) &&
        (sent.queueKnown || recent(row)) && matches(row))) {
      sent.echo = { action: "queued" };
    }
    if (sent.echo) clearSubmittedDraftStorage(threadId, sent);
  }

  // Review notes and quick replies supply their own content and leave the composer draft intact.
  async function sendCurrentMessage(pane, mode, directContent, directReplyTo = null) {
    const thread = getActiveThread(pane);
    if (!thread) return false;
    const threadId = thread.id;
    const chat = isChatThread(thread);
    // A chat has no steer: a running chat queues, an idle one starts.
    if (chat) mode = isThreadRunning(thread) ? "queue" : "auto";
    const isDirect = directContent !== undefined;
    if (state.busyComposers.has(threadId) || isRuntimeSaving(threadId) ||
        (!isDirect && state.uploadsInFlight[threadId])) return false;
    const draft = isDirect ? "" : getComposerInputValue(pane.el("composer-input"));
    const command = parseSlashCommand(draft);
    if (command?.token === "compact") {
      const ok = await compactSession(thread, command.argument);
      if (ok && pane.activeThreadId === threadId && getComposerInputValue(pane.el("composer-input")) === draft) setComposerDraft(threadId, "");
      return ok;
    }
    const content = isDirect ? directContent : composerMessageContent(draft);
    const draftAttachments = isDirect ? [] : readDraftAttachments(threadId);
    const attachmentIds = new Set(draftAttachments.map((a) => a.id));
    if (!content && !attachmentIds.size) return;
    const steerDefault = composerRunningSendMode(thread) === "steer";
    if (mode === "steer" && !state.queueByThread[threadId] && !steerDefault) return;

    const { driver, model, effort, effortSet } = composerRuntime(thread);
    const runtime = state.composerOptionsByThread[threadId];
    const sentReplyTarget = isDirect ? directReplyTo : (state.replyTargets[threadId] || null);
    const replyPayload = buildReplyToPayload(sentReplyTarget);
    const queueAtRequest = state.queueByThread[threadId];
    const box = pane.el("messages-container");
    const visit = pane.readVisit;
    const handoff = thread?.pending_request;
    const request = thread?.role === "worker" && handoff?.owner === "coordinator" && handoff.status === "pending"
      ? handoff : pendingUserRequest(thread);
    const requestId = request?.approval || request?.choice ? "" : request?.id;
    const divider = state.readDividerByThread[threadId];
    if (divider) {
      delete state.readDividerByThread[threadId];
      renderMessages(pane);
    }
    handleMessageScroll(pane, box);
    pane.messageScrollInputUntil = 0;
    const wasLocallyRunning = isThreadRunning(thread);
    const wasWaiting = isThreadWaiting(thread);
    const hadStreamingMsg = (state.messagesByThread[threadId] || []).some((m) => m.status === "streaming");
    const wsSeqBeforeSend = isChatThreadId(threadId) ? state.chat.wsSeq : state.lastWsSeq;
    const wsEpochBeforeSend = state.lastWsEpoch;
    const wsLastMsgBeforeSend = state.wsLastMessageAt;
    const hasPendingApproval = Boolean(request?.approval);
    const expectsImmediateDelivery = !hasPendingApproval && (
      mode === "steer" ||
      (mode !== "queue" && (!wasLocallyRunning || steerDefault))
    );
    const pending = {
      suppressUnread: expectsImmediateDelivery,
    };
    pane.pendingMessageSend = pending;
    if (pending.suppressUnread && isPaneVisible(pane) && !document.hidden) {
      if (!pane.stickToBottom) {
        pending.historyBeforeSend = capturePaneScroll(pane);
        // Follow the local Send or Steer while the server confirms immediate delivery.
        jumpToMessageBottom(pane, box);
      } else {
        releaseSearchFocus(pane, { abort: true });
      }
    }
    const sent = isDirect ? null : {
      draft, content, attachments: draftAttachments, replyTo: sentReplyTarget,
      storedFiles: draftAttachments.length ? JSON.stringify(draftAttachments) : null,
      queueIds: new Set((queueAtRequest || []).map(item => item.id)),
      queueKnown: Array.isArray(queueAtRequest), startedAt: Date.now(), restorable: true,
    };
    if (sent) {
      state.submittedDrafts.set(threadId, sent);
      // Keep the reload copy until delivery is confirmed or a new draft takes its place.
      setComposerPreview(pane, false);
      setComposerDraft(threadId, "", false);
      if (draftAttachments.length) saveDraftAttachments(threadId, [], false);
      clearReplyTarget(threadId);
    }
    let optimisticId = null;
    if (expectsImmediateDelivery) {
      const optMsg = createOptimisticUserMessage(threadId, {
        content,
        attachments: draftAttachments,
        replyTo: sentReplyTarget,
        steered: mode === "steer" || (wasLocallyRunning && steerDefault),
        inFlight: true,
      });
      optimisticId = optMsg.id;
      if (sent) sent.optimistic = optMsg;
      if (pane.activeThreadId === threadId) renderMessages(pane);
    }
    if (sent) sent.knownMessageIds = sent.optimistic?._knownIds || new Set((state.messagesByThread[threadId] || []).map(m => m.id));
    setComposerBusy(threadId, true);
    try {
      const requestBody = chat
        ? { content, attachment_ids: Array.from(attachmentIds), client_msg_id: chatModeClientMsgId(), ...chatModeRequestPatch(thread, { driver, model, effort, effortSet }) }
        : {
          content,
          driver,
          model,
          attachment_ids: Array.from(attachmentIds),
          ...(request?.choice ? {} : { request_id: requestId || "" }),
          mode,
        };
      if (!chat && effortSet) requestBody.effort = effort;
      if (!chat && replyPayload) requestBody.reply_to = replyPayload;
      const res = await apiJson(threadApiPath(threadId, "/messages"), {
        method: "POST",
        body: JSON.stringify(requestBody),
      }).catch(err => {
        if (sent && (!err.status || err.status >= 500)) {
          confirmComposerEcho(threadId, state.messagesByThread[threadId] || [], state.queueByThread[threadId] || [], true);
          if (sent.echo) return sent.echo;
        }
        throw err;
      });
      if (chat && res.thread) chatModeStoreThread(res.thread);
      if (sent) releaseStoredDraft(threadId);
      const arr = (state.messagesByThread[threadId] ||= []);
      const optIdx = optimisticId ? arr.findIndex((m) => m.id === optimisticId) : -1;
      if (optIdx >= 0) arr[optIdx]._inFlight = false;
      let transcriptMutated = false;
      if (res.action === "queued") {
        if (optIdx >= 0) {
          arr.splice(optIdx, 1);
          transcriptMutated = true;
        }
      } else {
        const serverMsg = res.user_message || res.message;
        if (serverMsg?.id) {
          reconcileServerMessage(threadId, serverMsg, {
            optimisticId,
            fallbackReply: sentReplyTarget,
          });
          transcriptMutated = true;
        } else if (res.action === "started" || res.action === "steered") {
          const steerQueueId = res.steer_item?.id || "";
          const steerReply = res.steer_item?.reply_to || sentReplyTarget;
          if (optIdx >= 0) {
            arr[optIdx]._steered = res.action === "steered";
            arr[optIdx]._sentAtMs = Date.now();
            if (steerQueueId) arr[optIdx]._steerQueueId = steerQueueId;
            if (steerReply && !arr[optIdx].reply_to) arr[optIdx].reply_to = steerReply;
            transcriptMutated = true;
          } else if (!optimisticId && !(res.user_message_id && arr.some((m) => m.id === res.user_message_id))) {
            createOptimisticUserMessage(threadId, {
              content,
              attachments: draftAttachments,
              replyTo: steerReply,
              steerQueueId,
              steered: res.action === "steered",
              inFlight: false,
            });
            transcriptMutated = true;
          }
        }
        if (res.assistant_message?.id) {
          const { inserted } = reconcileServerMessage(threadId, res.assistant_message, {
            preserveExisting: true,
          });
          if (inserted) transcriptMutated = true;
        }
      }
      if (transcriptMutated && pane.activeThreadId === threadId) renderMessages(pane);
      if (res.action === "queued" && sentReplyTarget && Array.isArray(res.queue)) {
        const queuedMatch = [...res.queue].reverse().find(
          (item) => !item.choice_request_id && !item.reply_to && String(item.content || "").trim() === content
        );
        if (queuedMatch?.id) localReplyToByQueueId.set(queuedMatch.id, sentReplyTarget);
      }
      applyQueueResponse(threadId, res.queue, queueAtRequest);
      if (res.action === "queued" || (!isPaneVisible(pane) || document.hidden) && pending.deferredUnreadId) {
        restoreDeferredUnread(pane, pending);
      } else if (pane.pendingMessageSend === pending) {
        pending.confirmed = true;
        resumeConfirmedMessageSend(pane);
      }
      if (res.action === "steered" && !wasWaiting) toast(tr("composer.steeringToast"));
      schedulePostSendSync(threadId, {
        action: res.action,
        wasLocallyRunning,
        hadStreamingMsg,
        hasPendingRequest: Boolean(request && !request.choice),
        wsSeqBeforeSend,
        wsEpochBeforeSend,
        wsLastMsgBeforeSend,
      });
      if (isDirect) return true;
      if (runtime && runtime === state.composerOptionsByThread[threadId] && !(chat && (wasLocallyRunning || res.action === "queued"))) {
        delete state.composerOptionsByThread[threadId];
        if (threadId === pane.activeThreadId) renderChatHeader(pane);
      }
      return true;
    } catch (err) {
      const arr = state.messagesByThread[threadId] || [];
      const optIdx = optimisticId ? arr.findIndex((m) => m.id === optimisticId) : -1;
      if (sent?.restorable && state.submittedDrafts.get(threadId) === sent && !currentDraft(threadId)) {
        if (sentReplyTarget) {
          state.replyTargets[threadId] = sentReplyTarget;
          renderComposerReplyBar(paneForThread(threadId));
        }
        // A definitive HTTP rejection can disprove an earlier payload-based echo match.
        const restoreStorage = sent.storageCleared && !readLocal(`terrace_draft_${threadId}`) &&
          !readLocal(`terrace_draft_attachments_${threadId}`);
        setComposerDraft(threadId, draft, Boolean(restoreStorage));
        if (draftAttachments.length) saveDraftAttachments(threadId, draftAttachments, Boolean(restoreStorage));
      }
      if (optIdx >= 0) {
        arr.splice(optIdx, 1);
        if (pane.activeThreadId === threadId) renderMessages(pane);
      }
      restoreDeferredUnread(pane, pending);
      if (divider && pane.readVisit === visit && !state.readDividerByThread[threadId]) {
        state.readDividerByThread[threadId] = divider;
        renderMessages(pane);
      }
      toast(tr("composer.sendFailedToast", { msg: err.message }));
      return false;
    } finally {
      if (sent) state.submittedDrafts.delete(threadId);
      setComposerBusy(threadId, false);
    }
  }

  async function uploadSingleLibraryFile(entry) {
    if (!entry || entry.cancelled) return;
    const { projectId, localId } = entry;
    try {
      const res = await fetch(API(`/api/projects/${projectId}/library/upload`), {
        method: "POST",
        headers: {
          "Content-Type": entry.mimeType,
          "X-Filename": encodeURIComponent(entry.filename),
          "X-Title": encodeURIComponent(entry.filename),
        },
        body: entry.file,
        signal: entry.controller?.signal,
      });
      if (!res.ok) throw new Error(await extractHttpErrorMessage(res));
      const data = await res.json().catch(() => null);
      if (entry.cancelled) {
        if (data?.item?.id) {
          void apiJson(`/api/projects/${projectId}/library/${data.item.id}`, { method: "DELETE" }).catch(() => {});
        }
        return;
      }
      removePendingLibraryUpload(projectId, localId);
      toast(tr("library.uploadedToast", { name: entry.filename }));
      if (state.activeProjectId === projectId) await refreshLibrary();
    } catch (err) {
      if (entry.cancelled || err?.name === "AbortError") {
        removePendingLibraryUpload(projectId, localId);
        if (state.activeProjectId === projectId) renderLibrary();
        return;
      }
      entry.status = "error";
      entry.errorMsg = err?.message || "Upload failed";
      entry.controller = null;
      if (state.activeProjectId === projectId) renderLibrary();
      toast(tr("library.uploadFailedToast", { name: entry.filename, msg: entry.errorMsg }));
    }
  }

  async function uploadFiles(files) {
    const projectId = state.activeProjectId;
    const fileList = Array.from(files || []).filter(Boolean);
    if (!projectId || !fileList.length) return;
    const pendingList = (state.pendingLibraryUploadsByProject[projectId] ||= []);
    const batch = [];
    for (const file of fileList) {
      const fname = file.name || `upload-${Date.now()}.bin`;
      const isImg = isPreviewableImageFile(file, fname);
      const entry = {
        localId: `lib_upload_${++pendingUploadSeq}`,
        projectId,
        file,
        filename: fname,
        mimeType: file.type || "application/octet-stream",
        sizeBytes: Number(file.size) || 0,
        isImage: isImg,
        previewUrl: isImg ? createPreviewObjectUrl(file) : "",
        status: "uploading",
        errorMsg: "",
        controller: typeof AbortController === "function" ? new AbortController() : null,
        cancelled: false,
      };
      pendingList.unshift(entry);
      batch.push(entry);
    }
    renderLibrary();
    await Promise.all(batch.map((entry) => uploadSingleLibraryFile(entry)));
  }

export {
  composerShortcut, actOnQueue, renderPendingAttachments, stageChatFiles, resumeConfirmedMessageSend,
  confirmComposerEcho, sendCurrentMessage, uploadSingleLibraryFile, uploadFiles,
};
