import { state, escHtml, i18n, tr, paneForThread, hasSplitView, isPaneVisible } from "./state.js";
import { focusConversation } from "./panes.js";
import { pendingUserRequest, needsUserInput, ownerCoordinator, displayThreadTitle } from "./thread-status.js";
import { toast } from "./markdown.js";
import { apiJson } from "./format.js";
import { renderSidebarThreads, getActiveThread } from "./sidebar-threads.js";
import { renderChatHeader } from "./chat-header.js";
import {
  clearMessageJump, updateScrollBottomButton, jumpToMessageBottom, renderMessages,
} from "./timeline.js";
import { hydratePane } from "./navigation.js";
import { applyQueueResponse, setComposerBusy, setComposerPreview } from "./composer.js";
import { composerRuntime, isRuntimeSaving } from "./runtime-picker.js";
import { markAsk, syncAskHighlight } from "./ask-highlight.js";


  const requestKindLabels = {
    clarification: "attention.question",
    authorization: "attention.approval",
    dependency: "attention.dependency",
    review: "attention.review",
  };

  const approvalsByThread = new Map();
  const approvalSelections = new Set();
  const pendingApprovalDecisions = new Set();
  const openApprovalDetails = new Set();
  const approvalRiskLabels = { low: "approval.low", medium: "approval.medium", high: "approval.high" };
  const approvalScopeLabels = {
    once: "approval.once", thread: "approval.thread", project_rule: "approval.projectRule",
    project_policy: "approval.projectPolicy",
  };
  const approvalSourceLabels = {
    project_policy: "approval.byPolicy",
    project_rule: "approval.byRule",
    thread: "approval.byThread",
  };
  const approvalCategoryLabels = {
    external_message: "approval.externalMessage",
  };
  const APPROVAL_CHECK_SVG = `<svg class="ico approval-status-icon" aria-hidden="true" viewBox="0 0 24 24"><path d="M20 6 9 17l-5-5"/></svg>`;
  const APPROVAL_DENY_SVG = `<svg class="ico approval-status-icon" aria-hidden="true" viewBox="0 0 24 24"><path d="m18 6-12 12M6 6l12 12"/></svg>`;
  const APPROVAL_CHEVRON_SVG = `<svg class="ico approval-fold-chevron" aria-hidden="true" viewBox="0 0 24 24"><path d="m9 18 6-6-6-6"/></svg>`;

  function rememberApproval(approval) {
    let items = approvalsByThread.get(approval.thread_id);
    if (!items) approvalsByThread.set(approval.thread_id, items = new Map());
    const current = items.get(approval.id);
    if (current?.decision && !approval.decision) return;
    if (current?.delivery_interrupted && !approval.delivery_interrupted) return;
    items.set(approval.id, approval);
  }

  function approvalDate(value) {
    return new Date(value).toLocaleString(i18n?.getLang() === "zh" ? "zh-CN" : "en", {
      dateStyle: "medium", timeStyle: "short",
    });
  }

  function buildApprovalCard(approval, inBanner = false) {
    const card = document.createElement("section");
    const decided = Boolean(approval.decision);
    card.className = decided ? "approval-card approval-card-decided" : "approval-card";
    card.dataset.approvalId = approval.id;
    card.dataset.state = approval.decision || "pending";
    card.dataset.cardRisk = approval.risk || "low";
    card.setAttribute("aria-label", tr("attention.approval"));
    const enabled = state.approvalDecisions && !pendingApprovalDecisions.has(approval.id);
    const riskLabel = tr(approvalRiskLabels[approval.risk] || "approval.low");
    const scopeLabel = tr(approvalScopeLabels[approval.decision_scope || approval.scope] || "approval.once");
    const targetBlock = `
      <div class="approval-section">
        <span class="approval-section-label">${escHtml(tr("approval.target"))}</span>
        <code class="approval-target-code" dir="auto">${escHtml(approval.target)}</code>
      </div>`;
    const alternativeBlock = approval.alternative ? `
      <div class="approval-section approval-alternative">
        <span class="approval-section-label">${escHtml(tr("approval.alternative"))}</span>
        <p class="approval-alternative-text" dir="auto">${escHtml(approval.alternative)}</p>
      </div>` : "";
    if (decided) {
      const approved = approval.decision === "approved";
      const sourceKey = approvalSourceLabels[approval.decision_source];
      const actor = approval.decided_by ? escHtml(approval.decided_by) : "";
      const timestamp = approval.decided_at
        ? `<time datetime="${escHtml(approval.decided_at)}">${escHtml(approvalDate(approval.decided_at))}</time>`
        : "";
      const decidedMeta = actor && timestamp ? `${actor} · ${timestamp}` : (actor || timestamp);
      card.innerHTML = `
        <header class="approval-card-header">
          <strong class="approval-card-action" dir="auto">${escHtml(approval.action)}</strong>
          <div class="approval-card-pills">
            <span class="approval-risk" data-risk="${escHtml(approval.risk)}">${escHtml(riskLabel)}</span>
          </div>
        </header>
        <div class="approval-result" data-decision="${escHtml(approval.decision)}" role="status">
          <span class="approval-status-badge" data-decision="${escHtml(approval.decision)}">
            ${approved ? APPROVAL_CHECK_SVG : APPROVAL_DENY_SVG}
            <strong>${escHtml(tr(approved ? "approval.approved" : "approval.denied"))}</strong>
          </span>
          ${decidedMeta ? `<span class="approval-decided-meta">${decidedMeta}</span>` : ""}
          ${sourceKey ? `<span class="approval-source-pill">${escHtml(tr(sourceKey))}</span>` : ""}
          ${approval.delivery_interrupted ? `<span class="approval-warn-pill">${escHtml(tr("approval.resumeInterrupted"))}</span>` : ""}
        </div>
        <details class="approval-card-fold"${openApprovalDetails.has(approval.id) ? " open" : ""}>
          <summary class="approval-card-fold-trigger">
            ${APPROVAL_CHEVRON_SVG}
            <span>${escHtml(tr("approval.details"))}</span>
          </summary>
          <div class="approval-card-fold-body">
            ${targetBlock}
            <div class="approval-meta-row">
              <span class="approval-section-label">${escHtml(tr("approval.scope"))}</span>
              <span class="approval-scope-pill">${escHtml(scopeLabel)}</span>
            </div>
            ${alternativeBlock}
          </div>
        </details>`;
      card.querySelector(".approval-card-fold")?.addEventListener("toggle", (event) => {
        if (event.target.open) openApprovalDetails.add(approval.id);
        else openApprovalDetails.delete(approval.id);
      });
      return card;
    }
    card.innerHTML = `
      <header class="approval-card-header">
        <strong class="approval-card-action" dir="auto">${escHtml(approval.action)}</strong>
        <div class="approval-card-pills">
          <span class="approval-risk" data-risk="${escHtml(approval.risk)}">${escHtml(riskLabel)}</span>
          <span class="approval-scope-pill" title="${escHtml(`${tr("approval.scope")}: ${scopeLabel}`)}">${escHtml(scopeLabel)}</span>
        </div>
      </header>
      <div class="approval-card-body">
        ${targetBlock}
        ${alternativeBlock}
      </div>
      <footer class="approval-card-footer">
        ${approval.can_save_rule && state.approvalDecisions ? `
          <label class="approval-always"><input type="checkbox" ${approvalSelections.has(approval.id) ? "checked" : ""} ${enabled ? "" : "disabled"}>
            <span>${escHtml(tr("approval.always"))}</span>
          </label>` : ""}
        <div class="approval-actions">
          <button type="button" class="btn btn-primary btn-sm" data-decision="approved" ${enabled ? "" : "disabled"}>${escHtml(tr("approval.approve"))}</button>
          <button type="button" class="btn btn-ghost btn-sm" data-decision="denied" ${enabled ? "" : "disabled"}>${escHtml(tr("approval.deny"))}</button>
          ${inBanner ? `<button type="button" class="btn btn-ghost btn-sm approval-jump">${escHtml(tr("approval.jump"))}</button>` : ""}
        </div>
        ${state.approvalDecisions ? "" : `<p class="approval-note">${escHtml(tr("approval.ssoRequired"))}</p>`}
      </footer>`;
    card.querySelector(".approval-jump")?.addEventListener("click", () => {
      void jumpToQuestion(paneForThread(approval.thread_id), approval.thread_id, { interactive: true })
        .catch((err) => toast(tr("error.failed", { msg: err.message })));
    });
    card.querySelector(".approval-always input")?.addEventListener("change", (event) => {
      if (event.target.checked) approvalSelections.add(approval.id);
      else approvalSelections.delete(approval.id);
      for (const checkbox of approvalCardControls(approval.id, "input")) checkbox.checked = event.target.checked;
    });
    for (const button of card.querySelectorAll("button[data-decision]")) {
      button.addEventListener("click", () => void sendApprovalDecision(approval, button.dataset.decision));
    }
    return card;
  }

  function approvalCardControls(id, selector = "button[data-decision], input") {
    return [...document.querySelectorAll(`.approval-card[data-approval-id="${CSS.escape(id)}"]`)]
      .flatMap((card) => [...card.querySelectorAll(selector)]);
  }

  function applyApprovalUpdate(approval) {
    rememberApproval(approval);
    if (approval.decision) approvalSelections.delete(approval.id);
    const pane = paneForThread(approval.thread_id);
    if (pane) {
      renderAttention(pane, getActiveThread(pane));
      renderMessages(pane);
    }
  }

  async function sendApprovalDecision(approval, decision) {
    if (pendingApprovalDecisions.has(approval.id) || !state.approvalDecisions) return;
    pendingApprovalDecisions.add(approval.id);
    for (const control of approvalCardControls(approval.id)) control.disabled = true;
    try {
      const data = await apiJson(`/api/threads/${approval.thread_id}/approvals/${approval.id}/decision`, {
        method: "POST",
        body: JSON.stringify({ decision, always_allow: decision === "approved" && approvalSelections.has(approval.id) }),
      });
      applyApprovalUpdate(data.approval);
    } catch (err) {
      const pane = paneForThread(approval.thread_id);
      if (err.status === 409 && pane) void hydratePane(pane, approval.thread_id);
      toast(tr("error.failed", { msg: err.message }));
    } finally {
      pendingApprovalDecisions.delete(approval.id);
      for (const control of approvalCardControls(approval.id)) control.disabled = false;
    }
  }

  function isSilentPolicyApproval(approval) {
    return Boolean(approval && approval.decision === "approved" && approval.decision_source === "project_policy");
  }

  function messageApprovals(message, threadId = message.thread_id) {
    return Array.from(approvalsByThread.get(threadId)?.values() || [])
      .filter((approval) => approval.source_message_id === message.id && !isSilentPolicyApproval(approval));
  }

  function appendMessageApprovals(wrap, message, threadId) {
    if (message.role !== "assistant") return;
    for (const approval of messageApprovals(message, threadId)) {
      wrap.appendChild(buildApprovalCard(approval));
    }
  }

  const pendingLegacyRequestActions = new Set();

  function focusPaneComposer(pane) {
    if (!pane || !isPaneVisible(pane)) return;
    focusConversation(pane);
    setComposerPreview(pane, false);
    const input = pane.el("composer-input");
    if (!input) return;
    pane.el("composer-wrap")?.scrollIntoView({ block: "nearest" });
    input.focus();
  }

  function setLegacyAttentionBusy(pane, busy) {
    for (const id of ["attention-approve", "attention-deny", "attention-dismiss"]) {
      const btn = pane.el(id);
      if (btn) btn.disabled = busy;
    }
  }

  // The same header rule as reportAsk in internal/orchestrator/reports.go,
  // which states a worker's open request as this decision when its turn ends.
  // Both run on internal/orchestrator/testdata/report_ask_cases.json.
  const REPORT_LABELS = [
    ["Outcome", "Commit", "Verification", "Risks", "Needs from user"],
    ["结果", "提交", "验证", "风险", "需用户决定"],
  ];
  const REPORT_FIELD_LIMIT = 160;
  const NO_REPORT_ASK = new Set(["", "none", "n/a", "无", "没有", "暂无", "-", "--", "—", "–"]);

  function reportFieldsValid(lines) {
    return REPORT_LABELS.some((labels) => labels.every((label, i) => {
      const line = lines[i].endsWith("\r") ? lines[i].slice(0, -1) : lines[i];
      if (!line.startsWith(`${label} | `)) return false;
      const value = line.slice(label.length + 3);
      let count = 0;
      for (const _ of value) if (++count > REPORT_FIELD_LIMIT) return false;
      return value.trim() !== "" && !/[\r\v\f\u0085\u2028\u2029]/.test(value);
    }));
  }

  function unwrapEmphasis(value) {
    const marker = value[0];
    if (marker !== "*" && marker !== "_") return value;
    let lead = 0;
    while (value[lead] === marker) lead++;
    let trail = 0;
    while (value[value.length - 1 - trail] === marker) trail++;
    if (lead !== trail || lead > 3 || value.length <= 2 * lead) return value;
    const inner = value.slice(lead, -lead);
    return inner.includes(marker) || inner.trim() !== inner ? value : inner;
  }

  // Whether a line stays in a plain paragraph in the transcript, so a header
  // after it is the reply's own. Stricter than the renderer, and the same as
  // plainReportLine in internal/orchestrator/reports.go.
  function plainReportLine(line) {
    if (line.includes("```") || line.includes("~~~")) return false;
    let start = 0;
    while (line[start] === " " || line[start] === "\t") start++;
    const text = line.slice(start, line.endsWith("\r") ? -1 : line.length);
    if (!text) return true;
    if (text[0] === ">" || text[0] === "#") return false;
    if (text.startsWith("$$") || text.startsWith("\\[")) return false;
    if (text.includes("|") && /^[ \t|:-]*$/.test(text)) return false;
    const marker = text[0];
    if (marker === "-" || marker === "*" || marker === "_") {
      let count = 0;
      let rule = true;
      for (const ch of text) {
        if (ch === marker) count++;
        else if (ch !== " " && ch !== "\t") {
          rule = false;
          break;
        }
      }
      if (rule && count >= 3) return false;
    }
    let digits = 0;
    while (text[digits] >= "0" && text[digits] <= "9") digits++;
    const rest = text.slice(digits);
    const spaced = (ch) => ch === " " || ch === "\t";
    if (!digits && (marker === "-" || marker === "*" || marker === "+") && spaced(text[1])) return false;
    if (digits && rest[0] === "." && spaced(rest[1])) return false;
    return true;
  }

  // The decision on the last of the five labelled lines that end the reply's
  // first paragraph, or "" when there is no such header or it asks nothing.
  function reportAsk(content) {
    const text = String(content || "").trim();
    const lines = [];
    for (let start = 0; start < text.length;) {
      const newline = text.indexOf("\n", start);
      const end = newline < 0 ? text.length : newline;
      const line = text.slice(start, end);
      if (!line.trim()) break;
      if (!plainReportLine(line)) return "";
      lines.push(line);
      start = end + 1;
    }
    if (lines.length < 5) return "";
    const header = lines.slice(-5);
    if (!reportFieldsValid(header)) return "";
    const last = header[4];
    const value = unwrapEmphasis(last.slice(last.indexOf(" | ") + 3).trim());
    let end = value.length;
    while (end && (value[end - 1] === "." || value[end - 1] === "。")) end--;
    return NO_REPORT_ASK.has(value.slice(0, end).toLowerCase()) ? "" : value;
  }

  // The rendered decision line: the last line of the message's first block,
  // when that block is a paragraph whose last five lines start with the
  // report labels. A first block of any other kind (table, code, quote, list,
  // heading, rule) means no line, never a later paragraph.
  function reportAskLine(row) {
    const block = row.querySelector(".msg-bubble")?.querySelector(":scope > .md-block, :scope > hr");
    const paragraph = block?.classList.contains("md-block") ? block.firstElementChild : null;
    if (paragraph?.tagName !== "P") return null;
    const nodes = [...paragraph.childNodes];
    const starts = [0];
    nodes.forEach((node, index) => {
      if (node.nodeName === "BR") starts.push(index + 1);
    });
    if (starts.length < 5) return null;
    const lines = starts.slice(-5).map((start, i, all) => {
      const range = document.createRange();
      range.setStart(paragraph, start);
      range.setEnd(paragraph, i < 4 ? all[i + 1] - 1 : nodes.length);
      return range;
    });
    const labelled = REPORT_LABELS.some((labels) => lines.every((range, i) => {
      const first = nodes[range.startOffset];
      if (first?.nodeType !== Node.TEXT_NODE) return false;
      const text = range.toString();
      if (!text.startsWith(labels[i])) return false;
      const rest = text.slice(labels[i].length).trimStart();
      return rest.startsWith("|") || rest.startsWith("｜");
    }));
    return labelled ? { range: lines[4], line: paragraph } : null;
  }

  function syncQuestionExpand(pane) {
    const question = pane.el("attention-question");
    const more = pane.el("attention-more");
    if (!question || !more) return;
    const expanded = question.classList.contains("expanded");
    const clamped = !expanded && question.scrollHeight > question.clientHeight + 1;
    more.classList.toggle("hidden", !expanded && !clamped);
    more.dataset.i18n = expanded ? "attention.showLess" : "attention.showMore";
    more.textContent = tr(more.dataset.i18n);
    more.setAttribute("aria-expanded", String(expanded));
  }

  function toggleQuestionExpand(pane) {
    pane.el("attention-question")?.classList.toggle("expanded");
    syncQuestionExpand(pane);
  }

  function flashJumpTarget(target) {
    clearTimeout(target._replyFlashTimer);
    target.classList.remove("reply-jump-flash");
    void target.offsetWidth;
    target.classList.add("reply-jump-flash");
    target._replyFlashTimer = setTimeout(() => {
      target.classList.remove("reply-jump-flash");
      target._replyFlashTimer = null;
    }, 1250);
  }

  function renderAttention(pane, thread) {
    const request = pendingUserRequest(thread);
    const approval = request?.approval && (approvalsByThread.get(thread.id)?.get(request.id) || request.approval);
    const show = needsUserInput(thread) && !approval?.decision;
    const approvalSlot = pane.el("attention-approval");
    const cardKey = show && approval ? JSON.stringify([approval.id, state.approvalDecisions, i18n?.getLang()]) : "";
    if (approvalSlot.dataset.cardKey !== cardKey) {
      approvalSlot.dataset.cardKey = cardKey;
      approvalSlot.replaceChildren(...(cardKey ? [buildApprovalCard(approval, true)] : []));
    }
    pane.el("attention-banner").classList.toggle("hidden", !show);
    pane.el("attention-banner").classList.toggle("has-approval", Boolean(cardKey));
    pane.el("attention-legacy").classList.toggle("hidden", Boolean(cardKey));
    const owner = thread?.role === "worker" && ownerCoordinator(thread, state.threads);
    const back = pane.el("btn-return-coordinator");
    back.classList.toggle("hidden", hasSplitView() || !owner);
    if (owner) {
      back.title = tr("attention.returnOwner", { title: displayThreadTitle(owner) });
      back.setAttribute("aria-label", back.title);
    }
    syncAskHighlight(pane, show ? request : null);
    if (!show || approval) return;
    const kind = pane.el("attention-kind");
    kind.dataset.i18n = requestKindLabels[request?.kind] || "attention.question";
    kind.textContent = tr(kind.dataset.i18n);
    const question = pane.el("attention-question");
    const ask = request?.question || thread.last_summary || tr("attention.needsInput");
    if (question.textContent !== ask) {
      question.textContent = ask;
      question.classList.remove("expanded");
    }
    syncQuestionExpand(pane);
    const isAuth = request?.kind === "authorization";
    const busy = Boolean(request?.id && pendingLegacyRequestActions.has(request.id)) ||
      state.busyComposers.has(thread.id) || isRuntimeSaving(thread.id);
    const approveBtn = pane.el("attention-approve");
    const denyBtn = pane.el("attention-deny");
    const replyBtn = pane.el("attention-reply");
    const jump = pane.el("attention-jump");
    const dismissBtn = pane.el("attention-dismiss");
    approveBtn.classList.toggle("hidden", !isAuth);
    denyBtn.classList.toggle("hidden", !isAuth);
    replyBtn.classList.toggle("hidden", false);
    jump.classList.toggle("hidden", !request?.source_message_id);
    jump.href = `#thread/${thread.id}`;
    dismissBtn.classList.toggle("hidden", !request);
    setLegacyAttentionBusy(pane, busy);
  }

  async function jumpToQuestion(pane, threadId, { interactive = false } = {}) {
    if (!pane || !isPaneVisible(pane)) return false;
    const request = pendingUserRequest(getActiveThread(pane));
    const source = request?.source_message_id;
    if (!source || pane.activeThreadId !== threadId) {
      if (interactive && pane.activeThreadId === threadId) {
        toast(tr("attention.questionUnavailable"));
        focusPaneComposer(pane);
      }
      return false;
    }
    const box = pane.el("messages-container");
    const selector = `[data-msg-id="${CSS.escape(source)}"]`;
    let row = box.querySelector(selector);
    if (!row) {
      let message = null;
      try {
        ({ message } = await apiJson(`/api/threads/${threadId}/messages/${encodeURIComponent(source)}`));
      } catch (err) {
        if (err.status === 404) {
          if (interactive && isPaneVisible(pane) && pane.activeThreadId === threadId) {
            toast(tr("attention.questionUnavailable"));
            focusPaneComposer(pane);
          }
          return false;
        }
        throw err;
      }
      if (!isPaneVisible(pane) || pane.activeThreadId !== threadId || pendingUserRequest(getActiveThread(pane))?.source_message_id !== source) return false;
      if (message) {
        const messages = (state.messagesByThread[threadId] ||= []);
        if (!messages.some((item) => item.id === source)) messages.unshift(message);
        renderMessages(pane);
        row = box.querySelector(selector);
      }
    }
    const message = (state.messagesByThread[threadId] || pane.cachedMessages || []).find((item) => item.id === source);
    if (row) {
      for (let parent = row.parentElement; parent && parent !== box; parent = parent.parentElement) {
        if (parent.tagName === "DETAILS" && !parent.open) parent.open = true;
      }
    }
    if (!row || row.getBoundingClientRect().height === 0) {
      if (interactive && isPaneVisible(pane) && pane.activeThreadId === threadId) {
        toast(tr("attention.questionUnavailable"));
        focusPaneComposer(pane);
      }
      return false;
    }
    // Mark the decision line only when it is the card's question. A message
    // still streaming may hold half a line and is about to be re-rendered.
    const current = pendingUserRequest(getActiveThread(pane));
    const settled = message?.role === "assistant" && message.status !== "streaming";
    const ask = settled && current?.question && reportAsk(message.content) === current.question ? reportAskLine(row) : null;
    const lineRect = ask?.range.getBoundingClientRect();
    const viewport = box.getBoundingClientRect();
    if (lineRect?.height) {
      // Center the line; when it is taller than the view, show its start.
      const offset = Math.max(24, (viewport.height - lineRect.height) / 2);
      box.scrollTop = Math.max(0, box.scrollTop + lineRect.top - viewport.top - offset);
      markAsk(pane, { ...ask, threadId, requestId: current.id, sourceMessageId: source });
      flashJumpTarget(ask.line.closest(".md-block") || row);
    } else {
      box.scrollTop += row.getBoundingClientRect().top - viewport.top - 12;
      markAsk(pane, null);
    }
    pane.stickToBottom = false;
    pane.pendingMessageSend = null;
    clearMessageJump(pane);
    pane.lastMessageScrollTop = box.scrollTop;
    updateScrollBottomButton(pane, box);
    return true;
  }

  async function sendLegacyRequestDecision(pane, decision) {
    const thread = getActiveThread(pane);
    const request = pendingUserRequest(thread);
    if (!thread || !request || request.approval) return;
    const threadId = thread.id;
    const requestId = request.id;
    if (pendingLegacyRequestActions.has(requestId) || state.busyComposers.has(threadId) || isRuntimeSaving(threadId)) return;
    const content = decision === "approved" ? "Approved." : "Denied.";
    const { driver, model, effort, effortSet } = composerRuntime(thread);
    const queueAtRequest = state.queueByThread[threadId];
    pendingLegacyRequestActions.add(requestId);
    setComposerBusy(threadId, true);
    setLegacyAttentionBusy(pane, true);
    try {
      const requestBody = {
        content,
        driver,
        model,
        attachment_ids: [],
        request_id: requestId,
        mode: "auto",
      };
      if (effortSet) requestBody.effort = effort;
      const res = await apiJson(`/api/threads/${threadId}/messages`, {
        method: "POST",
        body: JSON.stringify(requestBody),
      });
      applyQueueResponse(threadId, res.queue, queueAtRequest);
      const index = state.threads.findIndex((item) => item.id === threadId);
      if (index >= 0) {
        const current = state.threads[index];
        const nextRequest = current.pending_request?.id === requestId
          ? { ...current.pending_request, status: "answering" }
          : current.pending_request;
        state.threads[index] = {
          ...current,
          pending_request: nextRequest,
          status: res.action === "started" ? "running" : (current.status === "waiting_user" ? "idle" : current.status),
          is_running: res.action === "started" ? true : current.is_running,
        };
        renderSidebarThreads();
        renderChatHeader(pane);
        renderAttention(pane, state.threads[index]);
      }
      if (isPaneVisible(pane) && pane.activeThreadId === threadId) {
        jumpToMessageBottom(pane, pane.el("messages-container"));
      }
    } catch (err) {
      if (err.status === 409) void hydratePane(pane, threadId);
      toast(tr("error.failed", { msg: err.message }));
    } finally {
      pendingLegacyRequestActions.delete(requestId);
      setComposerBusy(threadId, false);
      renderAttention(pane, getActiveThread(pane));
    }
  }

export {
  approvalsByThread, approvalSelections, approvalRiskLabels, approvalCategoryLabels, rememberApproval,
  approvalDate, applyApprovalUpdate, isSilentPolicyApproval, messageApprovals, appendMessageApprovals,
  pendingLegacyRequestActions, focusPaneComposer, setLegacyAttentionBusy, renderAttention, jumpToQuestion,
  sendLegacyRequestDecision, syncQuestionExpand, toggleQuestionExpand,
};
