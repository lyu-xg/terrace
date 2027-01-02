import { fmtCompactTokens } from "./runtime-picker.js";
import { appendMessageChoices, messageChoices } from "./choices.js";
import { fedNode } from "./federation.js";
import {
  API, state, escHtml, tr, CHEVRON_SVG, FILE_SVG, VIDEO_SVG, localReplyToByMsgId, DOC_PREVIEW_MAX_CARDS,
  isVideoAttachment, isChatThreadId, uploadScope,
} from "./state.js";
import { statusLabel, syncThreadStatusDot } from "./thread-status.js";
import { downloadLink, getThreadLookup, threadRefInfo, renderMarkdown, renderMessageMarkdown, toast } from "./markdown.js";
import { displayAuthorLabel, fmtBytes, shortTime, runtimeNotice } from "./format.js";
import { openCrossProjectThread } from "./sidebar-threads.js";
import { resolveDisplayProjectColor, hashProjectColor, normalizeProjectColor, setProjectColor } from "./projects.js";
import { messageApprovals, appendMessageApprovals } from "./approvals.js";
import { firstLinePreview } from "./chat-header.js";
import { toolCallsCount, isPublicCommentary, buildLiveStatusElement, buildActivityElement } from "./work-trace.js";
import {
  copyPlainText, parseWorkerReport, renderWorkerReportMarkdown, buildReplyExcerpt,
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
  visibleMessageContent, clearMessageJump, releaseSearchFocus, messageBottomGap, syncMessageScrollState,
} from "./timeline.js";
import { jumpToThread } from "./navigation.js";
import { preview } from "./boot.js";


  const PEER_OUTBOUND_SVG = `<svg class="ico peer-dir-ico" viewBox="0 0 16 16" aria-hidden="true"><path d="M4.5 11.5 11.5 4.5M6 4.5h5.5V10"/></svg>`;
  const PEER_INBOUND_SVG = `<svg class="ico peer-dir-ico" viewBox="0 0 16 16" aria-hidden="true"><path d="M11.5 4.5 4.5 11.5M10 11.5H4.5V6"/></svg>`;
  const PEER_FORWARD_SVG = `<svg class="ico peer-dir-ico" viewBox="0 0 16 16" aria-hidden="true"><path d="M3.5 8h9M9 4.5 12.5 8 9 11.5"/></svg>`;
  const PEER_JUMP_SVG = `<svg class="ico peer-jump-ico" viewBox="0 0 16 16" aria-hidden="true"><path d="M9.5 3.5h3v3M7 9l5.5-5.5M12 9v3a1.5 1.5 0 0 1-1.5 1.5h-6A1.5 1.5 0 0 1 3 12V6a1.5 1.5 0 0 1 1.5-1.5h3"/></svg>`;

  function peerCounterpartProjectId(m) {
    const peer = m?.peer;
    if (!peer) return "";
    const hops = peer.hops || [];
    const lastHop = hops.at(-1);
    const forwardedHere = Boolean(lastHop && peer.state === "forwarded" && m.role === "peer_request");
    return String(forwardedHere ? (lastHop.recipient_project_id || peer.project_id || "") : (peer.project_id || "")).trim();
  }

  function peerColorSeed(m) {
    const peer = m?.peer;
    if (!peer) return String(m?.author_label || "").trim();
    const projectId = peerCounterpartProjectId(m);
    return String(projectId || peer.from || peer.to || m.author_label || "").trim();
  }

  function resolvePeerProjectColor(m, projects = state.projects, storedColors = null) {
    const projectId = peerCounterpartProjectId(m);
    const counterpart = projectId && Array.isArray(projects)
      ? projects.find((item) => item?.id === projectId)
      : null;
    if (counterpart) return resolveDisplayProjectColor(counterpart, storedColors);
    const seed = peerColorSeed(m);
    return seed ? hashProjectColor(seed) : "stone";
  }

  function peerDirectionSvg(role, forwardedHere = false) {
    if (role === "peer_sent" || role === "assistant") return PEER_OUTBOUND_SVG;
    if (role === "peer_audit" || forwardedHere) return PEER_FORWARD_SVG;
    return PEER_INBOUND_SVG;
  }

  function hasPendingImages(body) {
    return Array.from(body.querySelectorAll("img")).some(image => !image.complete);
  }

  function buildPeerAttachments(m) {
    const atts = m.attachments || [];
    if (!atts.length || !state.activeProjectId) return null;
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
    return attWrap;
  }

  function renderPeerMessage(pane, wrap, m, ctx, { threadLookup, mediaContext, cacheable, searchTarget }) {
    if (searchTarget && !pane.messageSearch.aborted && !pane.messageSearch.peerRevealed) {
      state.openPeerMessages.add(m.id);
      pane.messageSearch.peerRevealed = true;
    }
    wrap.classList.add("is-peer");
    const answer = m.role === "assistant";
    if (answer || m.role === "peer_sent") wrap.classList.add("is-peer-outbound");
    else if (m.role === "peer_audit") wrap.classList.add("is-peer-audit");
    else wrap.classList.add("is-peer-inbound");
    const counterpartId = peerCounterpartProjectId(m);
    if (counterpartId) wrap.dataset.peerProjectId = counterpartId;
    setProjectColor(wrap, resolvePeerProjectColor(m));

    const notify = m.peer.kind === "notify";
    const key = {
      assistant: "msg.peerReplied",
      peer_sent: notify ? "msg.peerNotifySent" : "msg.peerSent",
      peer_request: "msg.peerRequest", peer_reply: "msg.peerReply", peer_notify: "msg.peerNotify",
      peer_audit: notify ? "msg.peerAuditNotify" : "msg.peerAuditAsk",
    }[m.role];
    const name = answer ? m.peer.to || m.author_label : m.author_label;
    let authorText = tr(key, { name, from: m.peer.from, to: m.peer.to });
    if (answer || (m.role === "peer_sent" && (notify || m.peer.state === "rejected"))) {
      const stateKey = { queued: "msg.peerQueued", delivered: "msg.peerDelivered", failed: "msg.peerFailed", rejected: "msg.peerRejected" }[m.peer.state];
      if (stateKey) authorText += " · " + tr(stateKey);
      if (m.peer.reason) authorText += " (" + m.peer.reason + ")";
    }
    const hops = m.peer.hops || [];
    const lastHop = hops.at(-1);
    const forwardedHere = Boolean(lastHop && m.peer.state === "forwarded" && m.role === "peer_request");
    if (forwardedHere) authorText = tr("msg.peerForwardedTo", { name: lastHop.to });
    else if (lastHop) authorText += " · " + tr("msg.peerForwardedBy", { name: lastHop.from });

    const dot = document.createElement("span");
    dot.className = "peer-project-dot";
    dot.setAttribute("aria-hidden", "true");
    const dirIcon = document.createElement("span");
    dirIcon.className = "peer-dir-icon";
    dirIcon.setAttribute("aria-hidden", "true");
    dirIcon.innerHTML = peerDirectionSvg(m.role, forwardedHere);

    const author = document.createElement("span");
    author.className = "event-fold-label msg-author";
    author.id = `${pane.root.id}-peer-author-${m.id}`;
    author.textContent = authorText;
    author.title = authorText;

    const project = forwardedHere ? lastHop.recipient_project_id : m.peer.project_id;
    const thread = forwardedHere ? lastHop.recipient_thread_id : m.peer.thread_id;
    const message = forwardedHere ? lastHop.recipient_message_id : m.peer.message_id;
    let jumpLink = null;
    if (message && state.projects.some(p => p.id === project)) {
      jumpLink = document.createElement("button");
      jumpLink.type = "button";
      jumpLink.className = "peer-exchange-link";
      const openLabel = tr("msg.openExchange");
      jumpLink.title = openLabel;
      jumpLink.setAttribute("aria-label", openLabel);
      jumpLink.innerHTML = PEER_JUMP_SVG;
      jumpLink.addEventListener("click", (e) => {
        e.preventDefault();
        e.stopPropagation();
        void openCrossProjectThread(project, thread, { messageId: message })
          .catch(err => toast(tr("error.failed", { msg: err.message })));
      });
    }

    const time = document.createElement("span");
    time.className = "event-fold-time";
    time.textContent = shortTime(m.created_at);

    if (m.role === "peer_audit") {
      const bar = document.createElement("div");
      bar.className = "peer-audit-bar peer-meta";
      const spacer = document.createElement("span");
      spacer.className = "peer-audit-spacer";
      spacer.setAttribute("aria-hidden", "true");
      bar.append(dot, dirIcon, author, spacer);
      if (jumpLink) bar.appendChild(jumpLink);
      bar.appendChild(time);
      wrap.appendChild(bar);
      return wrap;
    }

    const fold = document.createElement("details");
    fold.className = "event-fold peer-fold";
    const initialOpen = state.openPeerMessages.has(m.id);
    fold.open = initialOpen;
    wrap.classList.toggle("is-peer-expanded", initialOpen);

    const summary = document.createElement("summary");
    summary.className = "peer-meta";
    const caret = document.createElement("span");
    caret.className = "fold-caret";
    caret.setAttribute("aria-hidden", "true");
    caret.innerHTML = CHEVRON_SVG;

    const previewEl = document.createElement("span");
    previewEl.className = "event-fold-preview peer-preview";
    previewEl.dir = "auto";
    previewEl.textContent = firstLinePreview(m.content || "", 160);

    summary.append(caret, dot, dirIcon, author, previewEl);
    if (jumpLink) summary.appendChild(jumpLink);
    summary.appendChild(time);

    const body = document.createElement("div");
    body.className = "event-fold-body peer-body";
    body.id = `${pane.root.id}-peer-body-${m.id}`;

    if (m.runtime_notice) {
      const notice = document.createElement("div");
      notice.className = "runtime-notice";
      notice.textContent = runtimeNotice(m.runtime_notice);
      body.appendChild(notice);
    }

    const coordinator = answer && ctx.threadRole === "coordinator";
    if (answer) {
      const activity = buildActivityElement(pane, m, threadLookup, ctx.activityOpen, { hideDispatchStrip: coordinator });
      if (activity) body.appendChild(activity);
    }

    for (const hop of hops) {
      if (!hop.note) continue;
      const note = document.createElement("p");
      note.className = "peer-forward-note";
      note.textContent = tr("msg.peerForwardNote", { name: hop.from, note: hop.note });
      body.appendChild(note);
    }

    const replyTo = normalizeReplyTo(m.reply_to || localReplyToByMsgId.get(m.id));
    if (replyTo) {
      const quoteEl = buildReplyQuoteHeader(pane, replyTo, false);
      if (quoteEl) {
        wrap.classList.add("has-reply-quote");
        body.appendChild(quoteEl);
      }
    }

    const attWrap = buildPeerAttachments(m);
    if (attWrap) body.appendChild(attWrap);

    if (String(m.content || "").trim()) {
      const bubble = document.createElement("div");
      bubble.className = "msg-bubble md-body";
      bubble.innerHTML = renderMessageMarkdown(m.content || "", threadLookup, mediaContext, {
        cacheable,
        partitionBlocks: false,
      });
      body.appendChild(bubble);
    }

    if (coordinator) {
      const threads = extractDispatchedThreads(m, threadLookup, pane.activeThreadId);
      if (threads.length) {
        const rows = buildCoordDispatchRows(threads, threadLookup);
        if (rows) body.appendChild(rows);
      }
    }

    const hoverChrome = buildMessageHoverChrome(pane, m, { hasBlocks: false, isUser: false });
    const actions = hoverChrome?.querySelector(".msg-hover-actions");
    if (actions) {
      const footer = document.createElement("div");
      footer.className = "peer-body-footer";
      footer.appendChild(actions);
      body.appendChild(footer);
    }

    summary.addEventListener("click", (e) => {
      if (e.target.closest("button, a")) return;
      e.preventDefault();
      const box = pane.el("messages-container");
      const rowTop = wrap.getBoundingClientRect().top;
      const expanded = !fold.open;
      fold.open = expanded;
      wrap.classList.toggle("is-peer-expanded", expanded);
      if (expanded) state.openPeerMessages.add(m.id);
      else state.openPeerMessages.delete(m.id);
      // Keep the summary bar in place if the browser anchors a later message while resizing.
      box.scrollTop += wrap.getBoundingClientRect().top - rowTop;
      releaseSearchFocus(pane, { abort: true });
      clearMessageJump(pane);
      syncMessageScrollState(pane, box, messageBottomGap(box) <= 1);
      const sizes = pane.pendingPeerMedia?.sizes || new Map();
      if (expanded && pane.stickToBottom && hasPendingImages(body)) sizes.set(body.id, body.offsetHeight);
      else sizes.delete(body.id);
      pane.pendingPeerMedia = pane.stickToBottom && sizes.size ? { authorId: author.id, sizes } : null;
      if (pane.pendingPeerMedia) pane.pendingMessageSend = null;
    });

    fold.addEventListener("toggle", () => {
      wrap.classList.toggle("is-peer-expanded", fold.open);
      if (fold.open) state.openPeerMessages.add(m.id);
      else state.openPeerMessages.delete(m.id);
    });

    fold.append(summary, body);
    wrap.appendChild(fold);
    appendMessageApprovals(wrap, m, pane.activeThreadId);
    appendMessageChoices(wrap, m, pane);
    bindMessageActions(wrap, mediaContext);
    return wrap;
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
    const outbound = m.role === "remote_peer_sent";
    const direction = tr(outbound ? "fed.outbound" : "fed.inbound");
    const instance = peer.display_name || peer.peer_slug || peer.instance_id || tr("fed.unknown");
    const alias = peer.remote_alias || tr("fed.unknown");
    const mode = ["read_only", "standard", "trusted"].includes(peer.inbound_mode) ? tr(`fed.${peer.inbound_mode}`) : tr("fed.unknown");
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
    const arrow = fedNode("span", "remote-dir");
    arrow.append(remotePeerIcon(outbound ? "M4 12h16m-7-7 7 7-7 7" : "M20 12H4m7-7-7 7 7 7", "remote-arrow"));
    arrow.title = direction;
    arrow.setAttribute("aria-label", direction);
    const label = fedNode("bdi", "event-fold-label", tr(outbound ? "fed.to" : "fed.from") + " " + instance + "/" + alias);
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

  function channelBadges(outbound) {
    if (!outbound) return "";
    const status = outbound.mode === "silent" ? "suppressed" : outbound.delivery_status;
    const key = {
      suppressed: "msg.channelSilent",
      pending: "msg.channelPending",
      sent: "msg.channelSent",
      dead: "msg.channelFailed",
      recorded: "msg.channelRecorded",
    }[status];
    if (!key) return "";
    const kind = {
      markdown: "msg.kindMarkdown",
      card: "msg.kindCard",
      image: "msg.kindImage",
      file: "msg.kindFile",
      mixed: "msg.kindMixed",
    }[outbound.content_kind];
    const pill = kind ? `<span class="msg-channel-kind">${escHtml(tr(kind))}</span>` : "";
    return `<span class="msg-channel-delivery" data-status="${escHtml(status)}">${escHtml(tr(key))}</span>${pill}`;
  }

  const wideCharacter = /[\p{Script=Han}\p{Script=Hiragana}\p{Script=Katakana}\p{Script=Hangul}\u3000-\u303f\uff01-\uff60\p{Extended_Pictographic}]/u;

  function handoffTitle(m) {
    const title = tr(m.usage?.trigger === "auto_idle" ? "compact.autoIdle" : "compact.done");
    const used = fmtCompactTokens(m.usage?.context_tokens_before);
    // Estimate one token per four Latin characters or per wide character, counting code points.
    let quarters = 0;
    for (const char of (m.content || "").trim()) {
      quarters += wideCharacter.test(char) ? 4 : 1;
    }
    if (!quarters) return used === "0" ? title : title + " · " + tr("compact.before", { used });
    const summary = fmtCompactTokens(Math.ceil(quarters / 4), { fractionalThousands: true });
    const key = used === "0" ? "compact.summary" : "compact.beforeSummary";
    return title + " · " + tr(key, { used, summary });
  }

  function renderMessageElement(pane, m, ctx = {}) {
    if (m.role === "assistant" && m.status === "interrupted") {
      const content = visibleMessageContent(m);
      if (content !== m.content) m = { ...m, content };
    }
    const wrap = document.createElement("div");
    const chat = isChatThreadId(pane.activeThreadId);
    const threadLookup = chat ? new Map() : ctx.threadLookup || getThreadLookup();
    const mediaContext = !chat && m.peer && m.role !== "peer_sent" && m.role !== "assistant"
      ? { projectId: m.peer.project_id, threadId: m.peer.thread_id }
      : { projectId: chat ? null : state.activeProjectId, threadId: pane.activeThreadId };
    const cacheable = m.status !== "streaming";
    wrap.className = `msg-wrap role-${m.role}${m.status === "streaming" ? " is-streaming" : ""}`;
    wrap.dataset.msgId = m.id;
    wrap.dataset.messageId = m.id;
    if (m._optimistic) wrap.dataset.optimistic = "1";
    const searchTarget = pane.messageSearch?.id === m.id && pane.messageSearch?.threadId === pane.activeThreadId;
    if (searchTarget && pane.messageSearch.highlight) wrap.classList.add("message-search-highlight");

    if (m.role === "handoff") {
      const fold = document.createElement("details");
      fold.className = "event-fold handoff-fold";
      fold.open = Boolean(searchTarget && !pane.messageSearch.aborted);
      fold.innerHTML = `<summary>
        <span class="fold-caret">${CHEVRON_SVG}</span>
        <span>${escHtml(handoffTitle(m))}</span>
        <span class="event-fold-time">${shortTime(m.created_at)}</span>
      </summary>
      <div class="event-fold-body md-body">${renderMessageMarkdown(m.content, threadLookup, mediaContext, { cacheable })}</div>`;
      wrap.appendChild(fold);
      bindMessageActions(wrap, mediaContext);
      return wrap;
    }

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
      if (searchTarget && !pane.messageSearch.aborted) fold.open = true;
      fold.innerHTML = `
        <summary>
          <span class="fold-caret">${CHEVRON_SVG}</span>
          <span class="event-fold-label">${escHtml(tr("msg.dispatchedByCoord", { title: coordinatorTitle }))}</span>
          <span class="event-fold-preview">${escHtml(preview)}</span>
          <span class="event-fold-time">${shortTime(m.created_at)}</span>
        </summary>
        <div class="event-fold-body md-body">${renderMessageMarkdown(m.content, threadLookup, mediaContext, { cacheable })}</div>
      `;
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
      if (searchTarget && !pane.messageSearch.aborted) fold.open = true;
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
      if (searchTarget && !pane.messageSearch.aborted) fold.open = true;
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
      wrap.appendChild(fold);
      bindMessageActions(wrap, mediaContext);
      return wrap;
    }

    // 4. Cross-project peer exchanges -> compact .event-fold.peer-fold (or 1-line .peer-audit-bar)
    if (m.peer && (m.role !== "assistant" || (m.peer.kind === "reply" && m.status !== "streaming"))) {
      return renderPeerMessage(pane, wrap, m, ctx, { threadLookup, mediaContext, cacheable, searchTarget });
    }

    // 5. Standard User / Assistant / System messages (with tool calls neatly collapsed into 1 line)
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
    const isOutbound = m.role === "channel_outbound";
    const outbound = isOutbound || m.role === "assistant" ? m.channel_origin?.outbound : null;
    if (outbound?.mode === "silent") wrap.classList.add("is-channel-silent");
    const author = displayAuthorLabel(m);
    const showVisibleMeta = forwarded || Boolean(source || outbound) || isOutbound || m.role === "system";
    if (showVisibleMeta) wrap.classList.add("has-visible-meta");
    const meta = document.createElement("div");
    meta.className = showVisibleMeta ? "msg-meta" : "msg-meta is-quiet";
    meta.innerHTML = `
      <span class="msg-author">${escHtml(forwarded ? tr("sidebar.coordinator") : author || m.role)}</span>
      ${channelMarker}${channelBadges(outbound)}
      ${forwarded ? `<span class="forwarded-label">${escHtml(tr("attention.forwarded", { title: coordinatorTitle }))}</span>` : ""}
      <span class="msg-time">${shortTime(outbound?.sent_at || m.created_at)}</span>
    `;
    wrap.appendChild(meta);
    if (!ctx.external && m.runtime_notice) {
      const notice = document.createElement("div");
      notice.className = "runtime-notice";
      notice.textContent = runtimeNotice(m.runtime_notice);
      wrap.appendChild(notice);
    }
    const contentRoot = wrap;

    const isCoordAssistant = !ctx.external && ctx.threadRole === "coordinator" && m.role === "assistant";
    const act = !ctx.external && buildActivityElement(pane, m, threadLookup, ctx.activityOpen, {
      hideDispatchStrip: isCoordAssistant,
    });
    if (act) {
      wrap.appendChild(act);
    } else if (!ctx.external && m.role === "assistant" && m.status === "streaming") {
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
    if (atts.length && (state.activeProjectId || isChatThreadId(m.thread_id))) {
      const attWrap = document.createElement("div");
      attWrap.className = "msg-attachments";
      attWrap.classList.toggle("msg-attachments-multiple-images", atts.filter((att) => att.is_image).length > 1);
      for (const att of atts) {
        const fileUrl = API(`${uploadScope(m.thread_id)}/${att.id}`);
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
          if (!isChatThreadId(m.thread_id) && preview.canPreviewAttachment(att)) {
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
    if (!ctx.external) {
      appendMessageApprovals(wrap, m, pane.activeThreadId);
      appendMessageChoices(wrap, m, pane);
    }
    if (m.role === "user" && m.status !== "streaming" && !m._optimistic) {
      wrap.appendChild(buildBlockHoverBar(pane, m, { isUser: true }));
    }
    const hoverChrome = buildMessageHoverChrome(pane, m, {
      hasBlocks: blockCount > 0,
      isUser: m.role === "user",
    });
    if (hoverChrome) {
      wrap.appendChild(hoverChrome);
    }
    bindMessageActions(wrap, mediaContext);
    return wrap;
  }

  const MARKDOWN_ACTIONS = ".copy-code-btn, .local-file-ref, .md-media-img-btn, .md-media-action[data-file-path]";

  const IMAGE_SCOPE = ".messages-container, .compare-column, [data-media-thread-id]";

  function openMessageImage(btn) {
    const scope = btn.closest(IMAGE_SCOPE);
    const buttons = scope ? [...scope.querySelectorAll("button[data-img-url]")]
      .filter(trigger => trigger.closest(IMAGE_SCOPE) === scope && !trigger.disabled) : [btn];
    const items = buttons.map(trigger => ({
      title: trigger.dataset.imgTitle, url: trigger.dataset.imgUrl, dl: trigger.dataset.imgDl, trigger,
    }));
    preview.openImage({ items, index: buttons.indexOf(btn) });
  }

  async function handleMarkdownAction(event, context) {
    const btn = event.target.closest(MARKDOWN_ACTIONS);
    if (!btn) return;
    if (event.type === "keydown") {
      if (btn.tagName === "BUTTON" || (event.key !== "Enter" && event.key !== " ")) return;
      if (event.altKey || event.ctrlKey || event.metaKey) return;
      event.preventDefault();
      if (!event.repeat) btn.click();
      return;
    }
    if (btn.matches(".copy-code-btn")) {
      const code = btn.parentElement.querySelector("code")?.textContent || "";
      if (await copyPlainText(code)) {
        btn.textContent = tr("action.copied");
        setTimeout(() => (btn.textContent = tr("action.copy")), 1500);
      }
      return;
    }
    if (btn.dataset.imgUrl && btn.closest(IMAGE_SCOPE)) return openMessageImage(btn);
    const { filePath, previewPath, copyPath } = btn.dataset;
    const path = filePath || previewPath || copyPath;
    if (!path || context.projectId === null || isChatThreadId(context.threadId)) return;
    const reportThread = filePath && btn.closest("[data-media-thread-id]")?.dataset.mediaThreadId;
    preview.openFile(path, btn.getAttribute("aria-label") || btn.textContent || "", {
      projectId: context.projectId,
      threadId: reportThread || context.threadId,
      literal: Boolean(filePath),
    });
  }

  function bindMessageActions(root, context = {
    projectId: state.activeProjectId,
    threadId: state.activeThreadId,
  }) {
    const onAction = (event) => handleMarkdownAction(event, context);
    root.querySelectorAll(MARKDOWN_ACTIONS).forEach((btn) => {
      btn.addEventListener("click", onAction);
      if (btn.tagName !== "BUTTON") btn.addEventListener("keydown", onAction);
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
        openMessageImage(btn);
      });
    });
  }

  function syncThreadRefLinks() {
    const links = document.querySelectorAll(
      ":is(.messages-container, #fp-body, .composer-preview, .board-preview) :is(.thread-ref-link, .dispatch-chip, .coord-dispatch-row)[data-jump-thread]"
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
      !m.channel_origin?.outbound &&
      m.status !== "streaming" &&
      m.status !== "interrupted" &&
      ctx.threadRole === "coordinator" &&
      ctx.prevRole === "worker_report" &&
      !ctx.isLast &&
      !String(m.content || "").trim() &&
      !m.attachments?.length &&
      !m.work_trace?.some(isPublicCommentary) &&
      toolCallsCount(m) > 0 &&
      !messageApprovals(m).length && !messageChoices(m).length
    );
  }

export {
  peerCounterpartProjectId, peerColorSeed, resolvePeerProjectColor, peerDirectionSvg,
  hasPendingImages, renderMessageElement, bindMessageActions, handleMarkdownAction, syncThreadRefLinks, isIntermediateCheckin,
};
