import { fedNode } from "./federation.js";
import { normalizeProjectColor, setProjectColor } from "./projects.js";
import {
  API, state, escHtml, tr, CHEVRON_SVG, FILE_SVG, VIDEO_SVG, localReplyToByMsgId, DOC_PREVIEW_MAX_CARDS,
  isVideoAttachment,
} from "./state.js";
import { statusLabel, syncThreadStatusDot } from "./thread-status.js";
import { downloadLink, getThreadLookup, threadRefInfo, renderMarkdown, renderMessageMarkdown, toast } from "./markdown.js";
import { fmtBytes, shortTime, runtimeNotice } from "./format.js";
import { openCrossProjectThread } from "./sidebar-threads.js";
import { messageApprovals, appendMessageApprovals } from "./approvals.js";
import { firstLinePreview } from "./chat-header.js";
import { toolCallsCount, isPublicCommentary, buildLiveStatusElement, buildActivityElement } from "./work-trace.js";
import {
  parseWorkerReport, renderWorkerReportMarkdown, appendMessageReadAction, buildReplyExcerpt,
  normalizeReplyTo, buildReplyQuoteHeader, buildBlockHoverBar, decorateAssistantBlocks,
  buildMessageHoverChrome,
} from "./message-blocks.js";
import {
  extractDispatchedThreads, coordDispatchStateIcon, buildCoordDispatchRows, dispatchPopoverState,
  hideDispatchPlanPopover, scheduleDispatchPopoverClose, requestOpenDispatchPopover,
} from "./dispatch.js";
import {
  collectMarkdownDocRefs, buildDocPreviewStrip, classifySystemAlert, buildSystemAlertCard,
} from "./doc-preview.js";
import {
  visibleMessageContent, clearMessageJump, messageBottomGap, syncMessageScrollState,
} from "./timeline.js";
import { jumpToThread } from "./navigation.js";
import { preview } from "./boot.js";


  function hasPendingImages(body) {
    return Array.from(body.querySelectorAll("img")).some(image => !image.complete);
  }

  function appendPeerDisclosure(pane, wrap, m, authorId) {
    const preview = document.createElement("div");
    preview.className = "peer-preview";
    preview.dir = "auto";
    preview.textContent = buildReplyExcerpt(m.content, 720);

    const body = document.createElement("div");
    body.id = `${pane.root.id}-peer-body-${m.id}`;
    const toggle = document.createElement("button");
    toggle.type = "button";
    toggle.className = "peer-toggle";
    toggle.setAttribute("aria-controls", body.id);
    toggle.setAttribute("aria-describedby", authorId);

    function show(expanded) {
      preview.hidden = expanded;
      body.hidden = !expanded;
      toggle.setAttribute("aria-expanded", String(expanded));
      toggle.textContent = tr(expanded ? "msg.collapsePeer" : "msg.expandPeer");
    }
    toggle.addEventListener("click", () => {
      const box = pane.el("messages-container");
      const rowTop = wrap.getBoundingClientRect().top;
      const expanded = body.hidden;
      if (expanded) state.openPeerMessages.add(m.id);
      else state.openPeerMessages.delete(m.id);
      show(expanded);
      // Keep the header in place if the browser anchors a later message while resizing.
      box.scrollTop += wrap.getBoundingClientRect().top - rowTop;
      clearMessageJump(pane);
      syncMessageScrollState(pane, box, messageBottomGap(box) <= 1);
      const sizes = pane.pendingPeerMedia?.sizes || new Map();
      if (expanded && pane.stickToBottom && hasPendingImages(body)) sizes.set(body.id, body.offsetHeight);
      else sizes.delete(body.id);
      pane.pendingPeerMedia = pane.stickToBottom && sizes.size ? { authorId, sizes } : null;
      if (pane.pendingPeerMedia) pane.pendingMessageSend = null;
    });
    show(state.openPeerMessages.has(m.id));
    wrap.append(preview, toggle, body);
    return body;
  }

  function remotePeerIcon(pathData, name) {
    const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
    svg.setAttribute("class", "ico " + name);
    svg.setAttribute("viewBox", "0 0 24 24");
    svg.setAttribute("aria-hidden", "true");
    const path = document.createElementNS(svg.namespaceURI, "path");
    path.setAttribute("d", pathData);
    svg.append(path);
    return svg;
  }

  function appendRemotePeerFold(wrap, m, searchTarget) {
    const peer = m.remote_peer || {};
    const outbound = m.role === "remote_peer_sent" || peer.direction === "outbound";
    const direction = tr(outbound ? "fed.outbound" : "fed.inbound");
    const instance = peer.display_name || peer.peer_slug || peer.instance_id || tr("fed.unknown");
    const alias = peer.remote_alias || tr("fed.unknown");
    const mode = ["read_only", "standard"].includes(peer.inbound_mode) ? tr(`fed.${peer.inbound_mode}`) : tr("fed.unknown");
    const fold = fedNode("details", "event-fold remote-peer-fold");
    const accent = normalizeProjectColor(peer.accent_color);
    if (accent) setProjectColor(fold, accent);
    fold.open = Boolean(searchTarget || state.openPeerMessages.has(m.id));
    fold.addEventListener("toggle", () => {
      if (fold.open) state.openPeerMessages.add(m.id);
      else state.openPeerMessages.delete(m.id);
    });
    const summary = fedNode("summary", "remote-peer-meta");
    const caret = fedNode("span", "fold-caret");
    caret.append(remotePeerIcon("m9 6 6 6-6 6", "remote-caret"));
    const globe = remotePeerIcon("M3 12a9 9 0 1 0 18 0 9 9 0 0 0-18 0m0 0h18M12 3q-8 9 0 18 8-9 0-18", "remote-globe");
    const arrow = fedNode("span", "remote-dir", outbound ? "→" : "←");
    arrow.title = direction;
    arrow.setAttribute("aria-label", direction);
    const label = fedNode("bdi", "event-fold-label", instance + "/" + alias);
    label.title = label.textContent;
    const preview = fedNode("span", "event-fold-preview remote-peer-preview", firstLinePreview(m.content || "", 160));
    preview.dir = "auto";
    summary.append(caret, fedNode("span", "remote-badge", tr("fed.external")), globe, label, arrow, preview);
    if (peer.state) {
      const known = ["inbound_queued", "sent_awaiting_reply", "completed"].includes(peer.state);
      summary.append(fedNode("span", "remote-state", known ? tr(`fed.${peer.state}`) : peer.state));
    }
    summary.append(fedNode("span", "event-fold-time", shortTime(m.created_at)));

    const body = fedNode("div", "event-fold-body remote-peer-body");
    const markdown = fedNode("div", "md-body");
    // Only the escaped Markdown renderer produces markup. Do not resolve references locally.
    const html = renderMarkdown(m.content, null, { external: true });
    markdown.append(document.createRange().createContextualFragment(html));
    const meta = fedNode("div", "remote-exchange");
    for (const [key, value] of [["fed.instance", peer.instance_id || instance], ["fed.alias", alias],
      ["fed.direction", direction], ["fed.mode", mode], ["fed.exchange", peer.exchange_id]]) {
      if (value) meta.append(fedNode("bdi", "", tr(key) + " · " + value));
    }
    body.append(markdown, meta);
    fold.append(summary, body);
    wrap.append(fold);
    bindMessageActions(body);
    return wrap;
  }

  function renderMessageElement(pane, m, ctx = {}) {
    if (m.role === "assistant" && m.status === "interrupted") {
      const content = visibleMessageContent(m);
      if (content !== m.content) m = { ...m, content };
    }
    const wrap = document.createElement("div");
    const threadLookup = ctx.threadLookup || getThreadLookup();
    const mediaContext = m.peer && m.role !== "peer_sent"
      ? { projectId: m.peer.project_id, threadId: m.peer.thread_id }
      : { projectId: state.activeProjectId, threadId: pane.activeThreadId };
    const cacheable = m.status !== "streaming";
    wrap.className = `msg-wrap role-${m.role}${m.status === "streaming" ? " is-streaming" : ""}`;
    wrap.dataset.msgId = m.id;
    wrap.dataset.messageId = m.id;
    if (m._optimistic) wrap.dataset.optimistic = "1";
    const searchTarget = pane.messageSearch?.id === m.id && pane.messageSearch?.threadId === pane.activeThreadId;
    if (searchTarget && pane.messageSearch.highlight) wrap.classList.add("message-search-highlight");

    if (m.remote_peer || m.role?.startsWith("remote_peer_")) return appendRemotePeerFold(wrap, m, searchTarget);

    // 1. Worker Dispatch brief (on worker threads) -> collapsed by default
    const forwarded = m.role === "coordinator" && Boolean(m.hidden_context || m.has_hidden_context);
    const coordinatorTitle = m.role === "coordinator" && (m.author_label && m.author_label !== "Coordinator"
      ? m.author_label : tr("sidebar.coordinator"));
    if (forwarded) wrap.classList.add("forwarded-message");
    if (m.role === "coordinator" && !forwarded) {
      const preview = firstLinePreview(m.content, 130);
      const fold = document.createElement("details");
      fold.className = "event-fold dispatch-fold";
      if (searchTarget) fold.open = true;
      fold.innerHTML = `
        <summary>
          <span class="fold-caret">${CHEVRON_SVG}</span>
          <span class="event-fold-label">${escHtml(tr("msg.dispatchedByCoord", { title: coordinatorTitle }))}</span>
          <span class="event-fold-preview">${escHtml(preview)}</span>
          <span class="event-fold-time">${shortTime(m.created_at)}</span>
        </summary>
        <div class="event-fold-body md-body">${renderMessageMarkdown(m.content, threadLookup, mediaContext, { cacheable })}</div>
      `;
      appendMessageReadAction(pane, fold.querySelector(".event-fold-body"), m);
      wrap.appendChild(fold);
      bindMessageActions(wrap, mediaContext);
      return wrap;
    }

    // 2. Worker Report (on Coordinator thread) -> compact 1-line collapsed row + Open button
    if (m.role === "worker_report") {
      const rep = parseWorkerReport(m.content);
      const dotCls = rep.status === "error" ? "error" : rep.status === "blocked" || rep.status === "needs_user" ? "waiting_user" : "done";
      const fold = document.createElement("details");
      fold.className = "event-fold report-fold";
      if (searchTarget) fold.open = true;
      fold.innerHTML = `
        <summary>
          <span class="fold-caret">${CHEVRON_SVG}</span>
          <span class="status-dot ${escHtml(dotCls)}"></span>
          <span class="event-fold-label">${escHtml(rep.workerTitle)}</span>
          <span class="event-fold-preview">${escHtml(rep.summary)}</span>
          ${rep.threadId ? `<button type="button" class="inline-open-btn" data-jump-thread="${escHtml(rep.threadId)}">${escHtml(tr("action.open"))}</button>` : ""}
          <span class="event-fold-time">${shortTime(m.created_at)}</span>
        </summary>
        <div class="event-fold-body md-body">${renderWorkerReportMarkdown(m.content, threadLookup, pane.activeThreadId, { cacheable })}</div>
      `;
      appendMessageReadAction(pane, fold.querySelector(".event-fold-body"), m);
      wrap.appendChild(fold);
      bindMessageActions(wrap, mediaContext);
      return wrap;
    }

    // 3. Tool-only Coordinator check-in after a worker report -> collapsed summary
    if (isIntermediateCheckin(m, ctx)) {
      const toolCount = toolCallsCount(m);
      const toolChip = tr(toolCount === 1 ? "msg.toolCountOne" : "msg.toolCountMany", { n: toolCount });
      const fold = document.createElement("details");
      fold.className = "event-fold checkin-fold";
      if (searchTarget) fold.open = true;
      fold.innerHTML = `
        <summary>
          <span class="fold-caret">${CHEVRON_SVG}</span>
          <span class="event-fold-label">${escHtml(tr("msg.coordUpdate"))}</span>
          <span class="event-fold-preview">${escHtml(tr("msg.reviewedWorkerUpdate"))}</span>
          <span class="meta-chip">${escHtml(toolChip)}</span>
          <span class="event-fold-time">${shortTime(m.created_at)}</span>
        </summary>
        <div class="event-fold-body"></div>
      `;
      const body = fold.querySelector(".event-fold-body");
      const act = buildActivityElement(pane, m, threadLookup, ctx.activityOpen);
      if (act) body.appendChild(act);
      appendMessageReadAction(pane, body, m);
      wrap.appendChild(fold);
      bindMessageActions(wrap, mediaContext);
      return wrap;
    }

    // 4. Standard User / Assistant / System messages (with tool calls neatly collapsed into 1 line)
    const source = m.channel_origin?.source;
    let channelMarker = "";
    if (source) {
      const roleKey = {
        owner: "msg.channelRole.owner",
        member: "msg.channelRole.member",
        external: "msg.channelRole.external",
      }[source.sender?.role];
      const label = [tr("msg.channelSource"), source.conversation?.title || source.conversation?.id,
        roleKey ? tr(roleKey) : ""].filter(Boolean).join(" · ");
      channelMarker = `<span class="msg-channel-source">${escHtml(label)}</span>`;
    }
    const showVisibleMeta = forwarded || Boolean(m.peer || source) || m.role === "system";
    if (showVisibleMeta) wrap.classList.add("has-visible-meta");
    const meta = document.createElement("div");
    meta.className = showVisibleMeta ? "msg-meta" : "msg-meta is-quiet";
    meta.innerHTML = `
      <span class="msg-author">${escHtml(forwarded ? tr("sidebar.coordinator") : m.author_label || m.role)}</span>
      ${channelMarker}
      ${forwarded ? `<span class="forwarded-label">${escHtml(tr("attention.forwarded", { title: coordinatorTitle }))}</span>` : ""}
      <span>${shortTime(m.created_at)}</span>
    `;
    wrap.appendChild(meta);
    if (m.runtime_notice) {
      const notice = document.createElement("div");
      notice.className = "runtime-notice";
      notice.textContent = runtimeNotice(m.runtime_notice);
      wrap.appendChild(notice);
    }
    let contentRoot = wrap;
    if (m.peer) {
      // Reveal a jump target before its first paint. Later renders honor the reader's toggle.
      if (searchTarget && !pane.messageSearch.peerRevealed) {
        state.openPeerMessages.add(m.id);
        pane.messageSearch.peerRevealed = true;
      }
      meta.classList.add("peer-meta");
      const author = meta.querySelector(".msg-author");
      author.id = `${pane.root.id}-peer-author-${m.id}`;
      const notify = m.peer.kind === "notify";
      const key = {
        peer_sent: notify ? "msg.peerNotifySent" : "msg.peerSent",
        peer_request: "msg.peerRequest", peer_reply: "msg.peerReply", peer_notify: "msg.peerNotify",
        peer_audit: notify ? "msg.peerAuditNotify" : "msg.peerAuditAsk",
      }[m.role];
      author.textContent = tr(key, { name: m.author_label, from: m.peer.from, to: m.peer.to });
      if (m.role === "peer_sent" && (notify || m.peer.state === "rejected")) {
        const stateKey = { queued: "msg.peerQueued", delivered: "msg.peerDelivered", failed: "msg.peerFailed", rejected: "msg.peerRejected" }[m.peer.state];
        if (stateKey) author.textContent += " · " + tr(stateKey);
        if (m.peer.reason) author.textContent += " (" + m.peer.reason + ")";
      }
      const hops = m.peer.hops || [];
      const lastHop = hops.at(-1);
      const forwardedHere = lastHop && m.peer.state === "forwarded" && m.role === "peer_request";
      if (forwardedHere) author.textContent = tr("msg.peerForwardedTo", { name: lastHop.to });
      else if (lastHop) author.textContent += " · " + tr("msg.peerForwardedBy", { name: lastHop.from });
      author.title = author.textContent;
      const link = document.createElement("button");
      link.type = "button";
      link.className = "inline-open-btn peer-exchange-link";
      link.textContent = tr("msg.openExchange");
      const project = forwardedHere ? lastHop.recipient_project_id : m.peer.project_id;
      const thread = forwardedHere ? lastHop.recipient_thread_id : m.peer.thread_id;
      const message = forwardedHere ? lastHop.recipient_message_id : m.peer.message_id;
      link.addEventListener("click", () => {
        void openCrossProjectThread(project, thread, { messageId: message })
          .catch(err => toast(tr("error.failed", { msg: err.message })));
      });
      if (message && state.projects.some(p => p.id === project)) meta.appendChild(link);
      if (m.role === "peer_audit") return wrap;
      contentRoot = appendPeerDisclosure(pane, wrap, m, author.id);
      for (const hop of hops) {
        if (!hop.note) continue;
        const note = document.createElement("p");
        note.className = "peer-forward-note";
        note.textContent = tr("msg.peerForwardNote", { name: hop.from, note: hop.note });
        contentRoot.appendChild(note);
      }
    }

    const isCoordAssistant = ctx.threadRole === "coordinator" && m.role === "assistant";
    const act = buildActivityElement(pane, m, threadLookup, ctx.activityOpen, {
      hideDispatchStrip: isCoordAssistant,
    });
    if (act) {
      wrap.appendChild(act);
    } else if (m.role === "assistant" && m.status === "streaming") {
      wrap.appendChild(buildLiveStatusElement(m));
    }

    const dispatchedThreads = isCoordAssistant ? extractDispatchedThreads(m, threadLookup, pane.activeThreadId) : [];

    const replyTo = normalizeReplyTo(m.reply_to || localReplyToByMsgId.get(m.id));
    if (replyTo) {
      const quoteEl = buildReplyQuoteHeader(pane, replyTo, m.role === "user");
      if (quoteEl) {
        wrap.classList.add("has-reply-quote");
        contentRoot.appendChild(quoteEl);
      }
    }

    const atts = m.attachments || [];
    if (atts.length && state.activeProjectId) {
      const attWrap = document.createElement("div");
      attWrap.className = "msg-attachments";
      attWrap.classList.toggle("msg-attachments-multiple-images", atts.filter((att) => att.is_image).length > 1);
      for (const att of atts) {
        const fileUrl = API(`/api/projects/${state.activeProjectId}/uploads/${att.id}`);
        const dlUrl = `${fileUrl}?download=1`;
        if (att.is_image) {
          const btn = document.createElement("button");
          btn.type = "button";
          btn.className = "msg-att-img-btn";
          btn.dataset.imgUrl = fileUrl;
          btn.dataset.imgDl = dlUrl;
          btn.dataset.imgTitle = att.filename;
          btn.innerHTML = `<img src="${escHtml(fileUrl)}" alt="${escHtml(att.filename)}" loading="lazy" /><span class="msg-att-img-caption">${escHtml(att.filename)}</span>`;
          const card = document.createElement("div");
          card.className = "msg-att-image";
          card.innerHTML = downloadLink(dlUrl, att.filename);
          card.prepend(btn);
          attWrap.appendChild(card);
        } else if (isVideoAttachment(att)) {
          const card = document.createElement("div");
          card.className = "msg-att-video";
          card.innerHTML = `<video class="msg-att-video-player" controls playsinline preload="metadata" controlslist="nodownload" src="${escHtml(fileUrl)}" aria-label="${escHtml(att.filename)}"></video><div class="msg-att-video-caption">${VIDEO_SVG}<span class="att-chip-name" title="${escHtml(att.filename)}">${escHtml(att.filename)}</span><span class="att-chip-size">${fmtBytes(att.size_bytes)}</span>${downloadLink(dlUrl, att.filename)}</div>`;
          attWrap.appendChild(card);
        } else {
          const card = document.createElement("div");
          card.className = "msg-att-file";
          if (preview.canPreviewAttachment(att)) {
            card.classList.add("is-previewable");
            card.innerHTML = `<button type="button" class="msg-att-open" aria-label="${escHtml(tr("attachment.previewAria", { name: att.filename }))}">${FILE_SVG}<span class="att-chip-name" title="${escHtml(att.filename)}">${escHtml(att.filename)}</span><span class="att-chip-size">${fmtBytes(att.size_bytes)}</span></button>${downloadLink(dlUrl, att.filename)}`;
            const open = card.querySelector(".msg-att-open");
            open.addEventListener("click", () => {
              void preview.openAttachment(att, { projectId: state.activeProjectId, threadId: m.thread_id, returnFocus: open });
            });
          } else {
            card.innerHTML = `${FILE_SVG}<span class="att-chip-name" title="${escHtml(att.filename)}">${escHtml(att.filename)}</span><span class="att-chip-size">${fmtBytes(att.size_bytes)}</span>${downloadLink(dlUrl, att.filename)}`;
          }
          attWrap.appendChild(card);
        }
      }
      contentRoot.appendChild(attWrap);
    }

    const hasContent = Boolean((m.content || "").trim());
    const systemAlert = hasContent ? classifySystemAlert(m) : null;
    const partitionAssistant = m.role === "assistant";
    let blockCount = 0;
    if (systemAlert) {
      if (systemAlert.leadMarkdown) {
        const bubble = document.createElement("div");
        bubble.className = "msg-bubble md-body";
        bubble.innerHTML = renderMessageMarkdown(systemAlert.leadMarkdown, threadLookup, mediaContext, {
          cacheable,
          partitionBlocks: partitionAssistant,
        });
        if (partitionAssistant && m.status !== "streaming") {
          blockCount += decorateAssistantBlocks(pane, bubble, m);
        }
        wrap.appendChild(bubble);
        if (m.role === "assistant" && mediaContext.projectId) {
          const docRefs = collectMarkdownDocRefs(bubble, DOC_PREVIEW_MAX_CARDS);
          if (docRefs.length) wrap.appendChild(buildDocPreviewStrip(docRefs, mediaContext));
        }
      }
      wrap.appendChild(buildSystemAlertCard(systemAlert));
    } else if (hasContent) {
      const bubble = document.createElement("div");
      bubble.className = "msg-bubble md-body";
      bubble.innerHTML = renderMessageMarkdown(m.content || "", threadLookup, mediaContext, {
        cacheable,
        partitionBlocks: partitionAssistant,
      });
      if (partitionAssistant && m.status !== "streaming") {
        blockCount += decorateAssistantBlocks(pane, bubble, m);
      }
      contentRoot.appendChild(bubble);
      if (m.role === "assistant" && m.status !== "streaming" && mediaContext.projectId) {
        const docRefs = collectMarkdownDocRefs(bubble, DOC_PREVIEW_MAX_CARDS);
        if (docRefs.length) {
          wrap.appendChild(buildDocPreviewStrip(docRefs, mediaContext));
        }
      }
    }

    if (dispatchedThreads.length) {
      const dispatchRows = buildCoordDispatchRows(dispatchedThreads, threadLookup);
      if (dispatchRows) wrap.appendChild(dispatchRows);
    }

    if (forwarded && m.hidden_context) {
      const context = document.createElement("details");
      context.className = "coord-context-fold";
      context.open = state.openCoordinatorContexts.has(m.id);
      context.innerHTML = `
        <summary>${escHtml(tr("attention.context"))}</summary>
        <div class="md-body">${renderMessageMarkdown(m.hidden_context, threadLookup, mediaContext, { cacheable })}</div>
      `;
      context.addEventListener("toggle", () => {
        if (context.open) state.openCoordinatorContexts.add(m.id);
        else state.openCoordinatorContexts.delete(m.id);
      });
      wrap.appendChild(context);
    }
    appendMessageApprovals(wrap, m, pane.activeThreadId);
    if (m.role === "user" && m.status !== "streaming" && !m._optimistic) {
      wrap.appendChild(buildBlockHoverBar(pane, m, { isUser: true }));
    }
    const hoverChrome = buildMessageHoverChrome(pane, m, {
      hasBlocks: blockCount > 0,
      isUser: m.role === "user",
    });
    if (m.peer) {
      const actions = hoverChrome?.querySelector(".msg-hover-actions");
      if (actions) meta.appendChild(actions);
    } else if (hoverChrome) {
      wrap.appendChild(hoverChrome);
    }
    bindMessageActions(wrap, mediaContext);
    return wrap;
  }

  function bindMessageActions(root, context = {
    projectId: state.activeProjectId,
    threadId: state.activeThreadId,
  }) {
    root.querySelectorAll(".copy-code-btn").forEach((btn) => {
      btn.addEventListener("click", () => {
        const code = btn.parentElement.querySelector("code")?.textContent || "";
        navigator.clipboard.writeText(code).then(() => {
          btn.textContent = tr("action.copied");
          setTimeout(() => (btn.textContent = tr("action.copy")), 1500);
        });
      });
    });
    root.querySelectorAll(".local-file-ref, .md-media-img-btn, .md-media-action[data-file-path]").forEach((btn) => {
      btn.addEventListener("click", () => {
        const { filePath, previewPath, copyPath } = btn.dataset;
        const path = filePath || previewPath || copyPath;
        if (!path) return;
        const reportThread = filePath && btn.closest("[data-media-thread-id]")?.dataset.mediaThreadId;
        preview.openFile(path, btn.getAttribute("aria-label") || btn.textContent || "", {
          projectId: context.projectId,
          threadId: reportThread || context.threadId,
          literal: Boolean(filePath),
        });
      });
      if (btn.tagName !== "BUTTON") {
        btn.addEventListener("keydown", (e) => {
          if (e.key !== "Enter" && e.key !== " ") return;
          if (e.altKey || e.ctrlKey || e.metaKey) return;
          e.preventDefault();
          if (e.repeat) return;
          btn.click();
        });
      }
    });
    root.querySelectorAll("[data-jump-thread]").forEach((link) => {
      link.addEventListener("click", (e) => {
        if (link.matches("a") && (e.ctrlKey || e.metaKey || e.shiftKey || e.altKey)) return;
        e.preventDefault();
        e.stopPropagation();
        hideDispatchPlanPopover();
        jumpToThread(link.dataset.jumpThread, {
          fromPreview: Boolean(link.closest("#modal-file-preview")),
          pushHistory: true,
        });
      });
    });
    root.querySelectorAll(".coord-dispatch-row[data-jump-thread]").forEach((row) => {
      row.addEventListener("pointerenter", (e) => {
        if (e.pointerType === "touch") return;
        requestOpenDispatchPopover(row);
      });
      row.addEventListener("pointerleave", (e) => {
        if (e.pointerType === "touch") return;
        if (dispatchPopoverState.el?.contains(e.relatedTarget)) return;
        scheduleDispatchPopoverClose();
      });
      row.addEventListener("focus", () => {
        requestOpenDispatchPopover(row, true);
      });
      row.addEventListener("blur", (e) => {
        if (dispatchPopoverState.el?.contains(e.relatedTarget)) return;
        hideDispatchPlanPopover();
      });
    });
    root.querySelectorAll(".msg-att-img-btn").forEach((btn) => {
      btn.addEventListener("click", () => {
        preview.openImage(btn.dataset);
      });
    });
  }

  function syncThreadRefLinks() {
    const links = document.querySelectorAll(
      ":is(.messages-container, #fp-body, .composer-preview) :is(.thread-ref-link, .dispatch-chip, .coord-dispatch-row)[data-jump-thread]"
    );
    if (!links.length) return;
    const threadLookup = getThreadLookup();
    for (const link of links) {
      const tid = link.dataset.jumpThread;
      const isDispatchRow = link.classList.contains("coord-dispatch-row");
      const ref = threadRefInfo(tid, threadLookup, isDispatchRow ? undefined : link.querySelector(".thread-ref-label")?.textContent);
      const dot = link.querySelector(".status-dot");
      if (dot) syncThreadStatusDot(dot, ref.status, ref.role);
      link.classList.toggle("is-missing", ref.missing);
      link.title = ref.title;
      if (isDispatchRow) {
        link.classList.toggle("is-running", ref.status === "running");
        link.querySelector(".coord-dispatch-state").setAttribute("aria-label", statusLabel(ref.status, ref.role));
        const prevStatus = link.dataset.threadStatus;
        link.dataset.threadStatus = ref.status;
        const titleEl = link.querySelector(".coord-dispatch-title");
        if (titleEl && !ref.missing && titleEl.textContent !== ref.label) {
          titleEl.textContent = ref.label;
        }
        const stateIco = link.querySelector(".coord-dispatch-state-ico");
        if (stateIco && prevStatus !== ref.status) {
          stateIco.innerHTML = coordDispatchStateIcon(ref.status);
        }
        const workingLabel = link.querySelector(".coord-dispatch-working-label");
        const nextWorkingText = tr("work.statusWorking");
        if (workingLabel && workingLabel.textContent !== nextWorkingText) {
          workingLabel.textContent = nextWorkingText;
        }
      }
    }
  }

  function isIntermediateCheckin(m, ctx) {
    return (
      m.role === "assistant" &&
      m.status !== "streaming" &&
      m.status !== "interrupted" &&
      ctx.threadRole === "coordinator" &&
      ctx.prevRole === "worker_report" &&
      !ctx.isLast &&
      !String(m.content || "").trim() &&
      !m.attachments?.length &&
      !m.work_trace?.some(isPublicCommentary) &&
      toolCallsCount(m) > 0 &&
      !messageApprovals(m).length
    );
  }

export {
  hasPendingImages, renderMessageElement, bindMessageActions, syncThreadRefLinks, isIntermediateCheckin,
};
