import { inFlightChoices, retainSplitAnchor } from "./choices.js";
import { fedAdmin, fedButton, fedDialog, fedError, fedNode } from "./federation.js";
import { state, escHtml, i18n, tr, paneForThread, hasSplitView, isPaneVisible } from "./state.js";
import { focusConversation } from "./panes.js";
import { isThreadRunning, pendingUserRequest, needsUserInput, ownerCoordinator, displayThreadTitle } from "./thread-status.js";
import { toast } from "./markdown.js";
import { apiJson } from "./format.js";
import { getActiveThread } from "./sidebar-threads.js";
import {
  clearMessageJump, messageBottomGap, syncMessageScrollState, updateScrollBottomButton, jumpToMessageBottom,
  renderMessages, setChannelView,
} from "./timeline.js";
import { hydratePane } from "./navigation.js";
import { focusComposerInput } from "./composer-input.js";
import { setComposerPreview } from "./composer.js";
import { isRuntimeSaving } from "./runtime-picker.js";
import { markAsk, syncAskHighlight } from "./ask-highlight.js";


  const requestKindLabels = {
    clarification: "attention.question",
    authorization: "attention.authorizationBlocker",
    dependency: "attention.dependency",
    review: "attention.review",
  };

  const approvalsByThread = new Map();
  const approvalSelections = new Set();
  const pendingApprovalDecisions = new Set();
  const staleApprovals = new Map();
  const openApprovalDetails = new Set();
  const expandedApprovalPreviews = new Set();
  const openBannerApprovalPreviews = new Set();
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
    if (approval.decision) staleApprovals.delete(approval.id);
    items.set(approval.id, retainSplitAnchor(approval));
  }

  function hasApprovalInput(threadId) {
    for (const id of approvalsByThread.get(threadId)?.keys() || []) {
      if (pendingApprovalDecisions.has(id) || approvalSelections.has(id)) return true;
    }
    return false;
  }

  function approvalDate(value) {
    return new Date(value).toLocaleString(i18n?.getLang() === "zh" ? "zh-CN" : "en", {
      dateStyle: "medium", timeStyle: "short",
    });
  }

  function hasApprovalPreview(preview) {
    if (!preview || typeof preview !== "object") return false;
    return Boolean(
      preview.title ||
      (Array.isArray(preview.fields) && preview.fields.length > 0) ||
      preview.body ||
      preview.diff
    );
  }

  function isLongPreviewText(text, maxLines, maxChars) {
    if (!text) return false;
    if (text.length > maxChars) return true;
    let lines = 1;
    for (let i = 0; i < text.length; i++) {
      if (text.charCodeAt(i) === 10 && ++lines > maxLines) return true;
    }
    return false;
  }

  function classifyApprovalDiffLine(line) {
    if (line.startsWith("@@")) return "approval-diff-hunk";
    if (
      line.startsWith("diff --git ") ||
      line.startsWith("index ") ||
      line.startsWith("--- ") ||
      line.startsWith("+++ ") ||
      line.startsWith("\\ No newline")
    ) {
      return "approval-diff-meta";
    }
    if (line.startsWith("+")) return "approval-diff-add";
    if (line.startsWith("-")) return "approval-diff-del";
    return "approval-diff-ctx";
  }

  function federationDraftButton(approval) {
    if (approval.category !== "external_message") return null;
    const fields = approval.preview?.fields;
    const id = Array.isArray(fields) && fields.find(f => f?.label === "Exchange ID")?.value;
    const peer = /^federation:(peer_[a-z0-9]+)\/[a-z0-9][a-z0-9-]{0,62}$/.exec(approval.target)?.[1];
    if (!id && !peer) return null;
    const button = fedButton("fed.draft", () => {
      const body = fedDialog("fed.full", "fed-draft");
      const status = fedNode("p", "fed-note", tr("fed.loading"));
      status.setAttribute("role", "status");
      body.append(status);
      async function load() {
        body.replaceChildren(status);
        status.textContent = tr("fed.loading");
        try {
          let exchangeId = id;
          if (!exchangeId && approval.id) {
            const filter = new URLSearchParams({ peer_id: peer, approval_request_id: approval.id });
            const { exchanges } = await fedAdmin("exchanges?" + filter);
            exchangeId = exchanges?.find(e => e.approval_request_id === approval.id)?.id;
          }
          if (!exchangeId || !/^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$/.test(exchangeId)) {
            status.textContent = tr("fed.draftMissing");
            return;
          }
          const query = peer ? "?peer_id=" + encodeURIComponent(peer) : "";
          const { exchange } = await fedAdmin("exchanges/" + encodeURIComponent(exchangeId) + query);
          if (!exchange || exchange.id !== exchangeId || (peer && exchange.peer_id !== peer) ||
              !approval.id || exchange.approval_request_id !== approval.id ||
              (approval.thread_id && exchange.local_thread_id !== approval.thread_id) ||
              typeof exchange.payload_body !== "string") {
            status.textContent = tr("fed.mismatch");
            return;
          }
          status.textContent = approval.target + " · " + tr("fed.exchange") + " · " + exchangeId;
          body.append(fedNode("pre", "fed-draft-text", exchange.payload_body));
        } catch (error) {
          status.textContent = fedError(error, true);
          body.append(fedButton("boot.retry", load));
        }
      }
      void load();
    });
    button.classList.add("fed-view-draft");
    return button;
  }

  // Strictly builds structured preview DOM via createElement + textContent (zero innerHTML).
  function buildApprovalPreview(approval, inBanner = false) {
    const preview = approval.preview;
    const draft = inBanner ? null : federationDraftButton(approval);
    if (!hasApprovalPreview(preview)) return draft;
    const fields = Array.isArray(preview.fields)
      ? preview.fields.filter((f) => f && typeof f === "object" && (f.label || f.value))
      : [];
    const body = typeof preview.body === "string" ? preview.body : "";
    const diff = typeof preview.diff === "string" ? preview.diff : "";
    const title = typeof preview.title === "string" ? preview.title : "";
    const expandable = isLongPreviewText(body, 6, 360) || isLongPreviewText(diff, 8, 420);
    const previewKey = `${inBanner ? "banner" : "card"}:${approval.id}`;
    let expanded = expandable && expandedApprovalPreviews.has(previewKey);

    const box = document.createElement("div");
    box.className = "approval-preview";
    if (expandable) box.dataset.expanded = expanded ? "true" : "false";

    const header = document.createElement("div");
    header.className = "approval-preview-header";
    const heading = document.createElement("span");
    heading.className = title ? "approval-preview-title" : "approval-section-label";
    heading.dir = "auto";
    heading.textContent = title || tr("approval.preview");
    header.appendChild(heading);

    if (expandable) {
      const toggle = document.createElement("button");
      toggle.type = "button";
      toggle.className = "approval-preview-toggle";
      const syncToggle = () => {
        box.dataset.expanded = expanded ? "true" : "false";
        toggle.setAttribute("aria-expanded", String(expanded));
        toggle.textContent = tr(expanded ? "approval.previewCollapse" : "approval.previewExpand");
      };
      syncToggle();
      toggle.addEventListener("click", () => {
        const pane = !inBanner ? paneForThread(approval.thread_id) : null;
        const scroller = pane?.el("messages-container");
        const preserveScroll = Boolean(scroller && scroller.contains(box));
        const anchorTop = preserveScroll ? box.getBoundingClientRect().top : 0;
        expanded = !expanded;
        if (expanded) expandedApprovalPreviews.add(previewKey);
        else expandedApprovalPreviews.delete(previewKey);
        syncToggle();
        if (preserveScroll) {
          scroller.scrollTop += box.getBoundingClientRect().top - anchorTop;
          clearMessageJump(pane);
          syncMessageScrollState(pane, scroller, messageBottomGap(scroller) <= 1);
        }
      });
      header.appendChild(toggle);
    }
    box.appendChild(header);

    const partCount = (fields.length ? 1 : 0) + (body ? 1 : 0) + (diff ? 1 : 0);

    if (fields.length > 0) {
      const dl = document.createElement("dl");
      dl.className = "approval-preview-fields";
      for (const field of fields) {
        const dt = document.createElement("dt");
        dt.className = "approval-preview-label";
        dt.dir = "auto";
        dt.textContent = String(field.label || "");
        const dd = document.createElement("dd");
        dd.className = "approval-preview-value";
        dd.dir = "auto";
        dd.textContent = String(field.value || "");
        dl.appendChild(dt);
        dl.appendChild(dd);
      }
      box.appendChild(dl);
    }

    if (body) {
      const section = document.createElement("div");
      section.className = "approval-preview-part";
      section.dataset.previewPart = "body";
      if (partCount > 1) {
        const partLabel = document.createElement("span");
        partLabel.className = "approval-preview-part-label";
        partLabel.textContent = tr("approval.previewBody");
        section.appendChild(partLabel);
      }
      const bodyEl = document.createElement("div");
      bodyEl.className = "approval-preview-body";
      bodyEl.dir = "auto";
      bodyEl.textContent = body;
      section.appendChild(bodyEl);
      box.appendChild(section);
    }

    if (diff) {
      const section = document.createElement("div");
      section.className = "approval-preview-part";
      section.dataset.previewPart = "diff";
      if (partCount > 1) {
        const partLabel = document.createElement("span");
        partLabel.className = "approval-preview-part-label";
        partLabel.textContent = tr("approval.previewDiff");
        section.appendChild(partLabel);
      }
      const diffEl = document.createElement("pre");
      diffEl.className = "approval-preview-diff";
      const codeEl = document.createElement("code");
      codeEl.className = "approval-preview-diff-code";
      for (const line of diff.split("\n")) {
        const lineEl = document.createElement("span");
        lineEl.className = `approval-diff-line ${classifyApprovalDiffLine(line)}`;
        lineEl.textContent = line;
        codeEl.appendChild(lineEl);
      }
      diffEl.appendChild(codeEl);
      section.appendChild(diffEl);
      box.appendChild(section);
    }

    if (draft) box.appendChild(draft);
    return box;
  }

  function createChevronSvg() {
    const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
    svg.setAttribute("class", "ico approval-fold-chevron");
    svg.setAttribute("aria-hidden", "true");
    svg.setAttribute("viewBox", "0 0 24 24");
    const path = document.createElementNS("http://www.w3.org/2000/svg", "path");
    path.setAttribute("d", "m9 18 6-6-6-6");
    svg.appendChild(path);
    return svg;
  }

  function wrapBannerApprovalPreview(approval, previewEl) {
    const details = document.createElement("details");
    details.className = "approval-preview-banner-fold";
    if (openBannerApprovalPreviews.has(approval.id)) details.open = true;

    const summary = document.createElement("summary");
    summary.className = "approval-preview-banner-trigger";
    summary.appendChild(createChevronSvg());

    const badge = document.createElement("span");
    badge.className = "approval-fold-preview-pill";
    badge.textContent = tr("approval.preview");
    summary.appendChild(badge);

    if (approval.preview?.title) {
      const title = document.createElement("span");
      title.className = "approval-preview-banner-title";
      title.dir = "auto";
      title.textContent = approval.preview.title;
      summary.appendChild(title);
    }

    details.appendChild(summary);
    const body = document.createElement("div");
    body.className = "approval-preview-banner-body";
    body.appendChild(previewEl);
    details.appendChild(body);
    details.addEventListener("toggle", () => {
      if (details.open) openBannerApprovalPreviews.add(approval.id);
      else openBannerApprovalPreviews.delete(approval.id);
    });
    return details;
  }

  function buildApprovalCard(approval, inBanner = false) {
    const card = document.createElement("section");
    const decided = Boolean(approval.decision);
    card.className = decided ? "approval-card approval-card-decided" : "approval-card";
    card.dataset.approvalId = approval.id;
    card.dataset.state = approval.decision || "pending";
    card.dataset.cardRisk = approval.risk || "low";
    card.setAttribute("aria-label", tr("attention.approval"));
    const enabled = !approvalDecisionBusy(approval);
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
        if (!inBanner) {
          const pane = paneForThread(approval.thread_id);
          const scroller = pane?.el("messages-container");
          if (scroller && scroller.contains(card)) {
            clearMessageJump(pane);
            syncMessageScrollState(pane, scroller, messageBottomGap(scroller) <= 1);
          }
        }
      });
      const previewEl = buildApprovalPreview(approval, inBanner);
      if (previewEl) {
        const trigger = card.querySelector(".approval-card-fold-trigger");
        if (trigger) {
          const pill = document.createElement("span");
          pill.className = "approval-fold-preview-pill";
          pill.textContent = tr("approval.preview");
          trigger.appendChild(pill);
        }
        const foldBody = card.querySelector(".approval-card-fold-body");
        if (foldBody) {
          const alt = foldBody.querySelector(".approval-alternative");
          foldBody.insertBefore(previewEl, alt || null);
        }
      }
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
        <p class="approval-stale hidden" role="alert"></p>
        ${approval.can_save_rule && state.approvalDecisions ? `
          <label class="approval-always"><input type="checkbox" ${approvalSelections.has(approval.id) ? "checked" : ""} ${enabled ? "" : "disabled"}>
            <span>${escHtml(tr(approval.target?.startsWith("federation:") ? "fed.ordinary" : "approval.always"))}</span>
          </label>` : ""}
        <div class="approval-actions">
          <button type="button" class="btn btn-primary btn-sm" data-decision="approved" ${enabled ? "" : "disabled"}>${escHtml(tr("approval.approve"))}</button>
          <button type="button" class="btn btn-ghost btn-sm" data-decision="denied" ${enabled ? "" : "disabled"}>${escHtml(tr("approval.deny"))}</button>
          <button type="button" class="btn btn-primary btn-sm hidden" data-decision="approved" data-acknowledge-stale>${escHtml(tr("approval.confirmStale"))}</button>
          ${inBanner ? `<button type="button" class="btn btn-ghost btn-sm approval-jump">${escHtml(tr("approval.jump"))}</button>` : ""}
        </div>
        ${state.approvalDecisions ? "" : `<p class="approval-note">${escHtml(tr("approval.ssoRequired"))}</p>`}
      </footer>`;
    const previewEl = buildApprovalPreview(approval, inBanner);
    if (previewEl) {
      const body = card.querySelector(".approval-card-body");
      if (body) {
        const alt = body.querySelector(".approval-alternative");
        const node = inBanner ? wrapBannerApprovalPreview(approval, previewEl) : previewEl;
        body.insertBefore(node, alt || null);
      }
    }
    if (inBanner) {
      const draft = federationDraftButton(approval);
      if (draft) card.querySelector(".approval-actions").prepend(draft);
    }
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
      button.addEventListener("click", () => void sendApprovalDecision(approval, button.dataset.decision, button.hasAttribute("data-acknowledge-stale")));
    }
    syncApprovalControls(card, approval);
    return card;
  }

  function approvalDecisionBusy(approval) {
    return !state.approvalDecisions || pendingApprovalDecisions.has(approval.id) ||
      Boolean(approvalsByThread.get(approval.thread_id)?.get(approval.id)?.decision);
  }

  function syncApprovalControls(card, approval) {
    const warning = card.querySelector(".approval-stale");
    if (!warning) return;
    const reason = staleApprovals.get(approval.id);
    const changed = reason === "branch_head_changed";
    const confirm = reason === "newer_user_message";
    warning.classList.toggle("hidden", !reason);
    warning.textContent = reason ? tr(changed ? "approval.headChanged" : "approval.newerMessage") : "";
    const busy = approvalDecisionBusy(approval);
    for (const control of card.querySelectorAll("button[data-decision], input")) {
      if (control.dataset.decision === "approved") {
        const hidden = changed || control.hasAttribute("data-acknowledge-stale") !== confirm;
        control.classList.toggle("hidden", hidden);
        control.disabled = hidden || busy;
      } else {
        control.disabled = busy || (changed && control.matches("input"));
      }
    }
  }

  function approvalCardControls(id, selector = "button[data-decision], input") {
    return [...document.querySelectorAll(`.approval-card[data-approval-id="${CSS.escape(id)}"]`)]
      .flatMap((card) => [...card.querySelectorAll(selector)]);
  }

  function applyApprovalUpdate(approval) {
    rememberApproval(approval);
    if (approval.decision) {
      approvalSelections.delete(approval.id);
      expandedApprovalPreviews.delete(`card:${approval.id}`);
      expandedApprovalPreviews.delete(`banner:${approval.id}`);
      openBannerApprovalPreviews.delete(approval.id);
    }
    const pane = paneForThread(approval.thread_id);
    if (pane) {
      renderAttention(pane, getActiveThread(pane));
      renderMessages(pane);
    }
  }

  async function sendApprovalDecision(approval, decision, acknowledge = false) {
    if (approvalDecisionBusy(approval)) return;
    const reason = staleApprovals.get(approval.id);
    if (decision === "approved" && (reason === "branch_head_changed" || acknowledge !== (reason === "newer_user_message"))) return;
    pendingApprovalDecisions.add(approval.id);
    for (const control of approvalCardControls(approval.id)) control.disabled = true;
    try {
      const data = await apiJson(`/api/threads/${approval.thread_id}/approvals/${approval.id}/decision`, {
        method: "POST",
        body: JSON.stringify({
          decision, always_allow: decision === "approved" && approvalSelections.has(approval.id),
          acknowledge_stale: decision === "approved" && acknowledge || undefined,
        }),
      });
      applyApprovalUpdate(data.approval);
    } catch (err) {
      if (err.status === 409 && err.data?.code === "approval_stale" &&
          ["branch_head_changed", "newer_user_message"].includes(err.data.reason)) {
        staleApprovals.set(approval.id, err.data.reason);
        return;
      }
      const pane = paneForThread(approval.thread_id);
      if (err.status === 409 && pane) void hydratePane(pane, approval.thread_id);
      toast(tr("error.failed", { msg: err.message }));
    } finally {
      pendingApprovalDecisions.delete(approval.id);
      for (const card of document.querySelectorAll(`.approval-card[data-approval-id="${CSS.escape(approval.id)}"]`)) {
        syncApprovalControls(card, approval);
      }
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
    focusComposerInput(input, { restoreSelection: true });
  }

  function setLegacyAttentionBusy(pane, busy) {
    pane.el("attention-dismiss").disabled = busy;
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

  // Parent-owned blockers are informational in the worker pane. They
  // never contribute to the user's inbox or enable decision controls.
  function visibleRequest(thread) {
    const request = thread?.pending_request;
    if (thread?.role === "worker" && request) {
      if (request.status === "pending") return request;
      if (request.status === "answering" && !request.approval && !isThreadRunning(thread) &&
          !state.queueByThread[thread.id]?.some(item => item.is_request_reply)) return request;
    }
    return pendingUserRequest(thread);
  }

  function renderAttention(pane, thread) {
    const request = visibleRequest(thread);
    const routed = request && request.owner !== "user";
    const infoKey = request?.status === "answering" ? "attention.unfinished"
      : routed ? (request.owner === "sibling" ? "attention.sibling" : "attention.routed") : "";
    const approval = request?.approval && (approvalsByThread.get(thread.id)?.get(request.id) || request.approval);
    const show = (infoKey || needsUserInput(thread)) && !approval?.decision;
    const approvalSlot = pane.el("attention-approval");
    const cardKey = show && approval ? JSON.stringify([approval.id, state.approvalDecisions, i18n?.getLang()]) : "";
    if (approvalSlot.dataset.cardKey !== cardKey) {
      approvalSlot.dataset.cardKey = cardKey;
      approvalSlot.replaceChildren(...(cardKey ? [buildApprovalCard(approval, true)] : []));
    }
    const banner = pane.el("attention-banner");
    banner.classList.toggle("hidden", !show);
    banner.classList.toggle("is-routed", Boolean(infoKey));
    banner.dataset.i18nAria = infoKey || "attention.needsInput";
    banner.setAttribute("aria-label", tr(banner.dataset.i18nAria));
    pane.el("attention-banner").classList.toggle("has-approval", Boolean(cardKey));
    pane.el("attention-banner").classList.toggle("has-choice", Boolean(show && request?.choice));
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
    kind.dataset.i18n = infoKey || requestKindLabels[request?.kind] || "attention.question";
    kind.textContent = tr(kind.dataset.i18n);
    const question = pane.el("attention-question");
    const ask = request?.question || thread.last_summary || tr(banner.dataset.i18nAria);
    if (question.textContent !== ask) {
      question.textContent = ask;
      question.classList.remove("expanded");
    }
    syncQuestionExpand(pane);
    const busy = Boolean(request?.id && pendingLegacyRequestActions.has(request.id)) ||
      state.busyComposers.has(thread.id) || isRuntimeSaving(thread.id);
    const replyBtn = pane.el("attention-reply");
    const jump = pane.el("attention-jump");
    const dismissBtn = pane.el("attention-dismiss");
    replyBtn.classList.toggle("hidden", Boolean(infoKey || request?.choice));
    jump.classList.toggle("hidden", !request?.source_message_id);
    jump.dataset.i18n = infoKey ? "attention.source" : "attention.jump";
    jump.textContent = tr(jump.dataset.i18n);
    jump.href = `#thread/${thread.id}`;
    dismissBtn.classList.toggle("hidden", !request || (thread.role === "worker" && isThreadRunning(thread)));
    setLegacyAttentionBusy(pane, busy || inFlightChoices.has(request?.id));
  }

  async function jumpToQuestion(pane, threadId, { interactive = false } = {}) {
    if (!pane || !isPaneVisible(pane)) return false;
    const request = visibleRequest(getActiveThread(pane));
    const source = request?.source_message_id;
    if (!source || pane.activeThreadId !== threadId) {
      if (interactive && pane.activeThreadId === threadId) {
        toast(tr("attention.questionUnavailable"));
        focusPaneComposer(pane);
      }
      return false;
    }
    if (pane.externalView) setChannelView(pane, false);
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
      if (!isPaneVisible(pane) || pane.activeThreadId !== threadId || visibleRequest(getActiveThread(pane))?.source_message_id !== source) return false;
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
    const current = visibleRequest(getActiveThread(pane));
    const settled = message?.role === "assistant" && message.status !== "streaming";
    const ask = settled && current?.question && reportAsk(message.content) === current.question ? reportAskLine(row) : null;
    const lineRect = ask?.range.getBoundingClientRect();
    const viewport = box.getBoundingClientRect();
    const choice = current?.choice && row.querySelector(`[data-choice-id="${CSS.escape(current.id)}"]`);
    if (choice) {
      box.scrollTop += choice.getBoundingClientRect().top - viewport.top - 12;
      if (interactive) choice.querySelector("button")?.focus({ preventScroll: true });
      markAsk(pane, null);
    } else if (lineRect?.height) {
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

export {
  buildApprovalCard,
  approvalsByThread, approvalSelections, approvalRiskLabels, approvalCategoryLabels, rememberApproval, hasApprovalInput,
  approvalDate, applyApprovalUpdate, isSilentPolicyApproval, messageApprovals, appendMessageApprovals,
  pendingLegacyRequestActions, focusPaneComposer, setLegacyAttentionBusy, visibleRequest, renderAttention, jumpToQuestion,
  syncQuestionExpand, toggleQuestionExpand,
};
