import { state, $, escHtml, tr, conversationPanes, paneForThread, isDiffModalOpen } from "./state.js";
import { isThreadRunning } from "./thread-status.js";
import { toast } from "./markdown.js";
import { apiJson } from "./format.js";
import { renderSidebarThreads, getActiveThread } from "./sidebar-threads.js";
import { renderChatHeader } from "./chat-header.js";
import { getDiffThread, refreshDiff } from "./project-page.js";
import { syncActiveProjectSnapshot } from "./data.js";
import { renderWorkerGitBar, scheduleWorkerDiffStat } from "./git-bar.js";


  const branchReviews = new Map();
  const reviewTimers = new Map();
  const reviewRequests = new Map();
  const appliedReviews = new Map();
  let reviewSequence = 0;
  const branchActions = new Map();
  let landConfirmation = null;

  function isBranchWorker(t) {
    return t?.role === "worker" && t.workspace_mode === "worktree" && Boolean(t.branch_name && t.base_branch);
  }

  function reviewReason(reason) {
    const key = `land.reason.${reason || "git_state"}`;
    const value = tr(key);
    return value === key ? tr("land.reason.git_state") : value;
  }

  function checkLabel(status) {
    const key = `land.check.${status}`;
    const value = tr(key);
    return value === key ? tr("land.check.unknown") : value;
  }

  function applyBranchReview(review, sequence) {
    const { thread_id: id } = review;
    if (!state.threads.some((t) => t.id === id) || sequence < (appliedReviews.get(id) || 0)) return false;
    appliedReviews.set(id, sequence);
    if (JSON.stringify(branchReviews.get(id)) === JSON.stringify(review)) return false;
    branchReviews.set(id, review);
    return true;
  }

  function renderReviewChanges() {
    renderWorkerGitBar(conversationPanes.worker);
    renderChangesBranchReview();
    renderSidebarThreads();
  }

  function hasActiveBranchWorker(projectId = state.activeProjectId) {
    return Boolean(
      projectId &&
      projectId === state.activeProjectId &&
      state.threads.some((t) => t.status !== "resolved" && isBranchWorker(t))
    );
  }

  async function refreshProjectReviews(projectId) {
    if (!hasActiveBranchWorker(projectId)) return;
    const pending = reviewRequests.get(projectId);
    if (pending) {
      pending.again = true;
      return;
    }
    const request = { sequence: ++reviewSequence, again: false };
    reviewRequests.set(projectId, request);
    try {
      const { reviews } = await apiJson(`/api/projects/${projectId}/reviews`);
      if (reviewRequests.get(projectId) !== request || projectId !== state.activeProjectId) return;
      let changed = false;
      for (const review of reviews) changed = applyBranchReview(review, request.sequence) || changed;
      if (changed) renderReviewChanges();
    } finally {
      if (reviewRequests.get(projectId) === request) {
        reviewRequests.delete(projectId);
        if (request.again) scheduleProjectReviews(projectId);
      }
    }
  }

  function scheduleProjectReviews(projectId) {
    if (!hasActiveBranchWorker(projectId)) {
      clearTimeout(reviewTimers.get(projectId));
      reviewTimers.delete(projectId);
      return;
    }
    clearTimeout(reviewTimers.get(projectId));
    reviewTimers.set(projectId, setTimeout(() => {
      reviewTimers.delete(projectId);
      refreshProjectReviews(projectId).catch(() => {});
    }, 100));
  }

  async function refreshSelectedReview(threadId, force = false) {
    const t = state.threads.find((thread) => thread.id === threadId);
    if (!isBranchWorker(t)) return;
    const sequence = ++reviewSequence;
    const { review } = await apiJson(`/api/threads/${threadId}/review${force ? "?refresh=1" : ""}`);
    if (review && applyBranchReview(review, sequence)) renderReviewChanges();
  }

  function branchButton(action, label, options = {}) {
    const { disabled, reason, primary } = options;
    return `<button type="button" class="btn btn-xs ${primary ? "btn-primary" : "btn-ghost"}" data-branch-action="${action}"
      ${disabled ? `disabled title="${escHtml(reason || reviewReason("thread_busy"))}"` : ""}>${escHtml(label)}</button>`;
  }

  function branchReviewContent(t) {
    const show = isBranchWorker(t);
    const review = show && branchReviews.get(t.id);
    const action = show && branchActions.get(t.id);
    let html = "", controls = "";
    if (show) {
      const refs = `${t.base_branch} ← ${t.branch_name}`;
      html = `<span class="branch-ref" title="${escHtml(refs)}">${escHtml(refs)}</span>`;
      if (state.remoteRunners && !t.worktree_cleaned) {
        html += branchButton("runner", tr("runner.manage"), { disabled: Boolean(action) });
      }
      if (review) {
        const status = action === "check" ? "running" : review.check_status;
        const busy = Boolean(action) || isThreadRunning(t);
        const needsCheck = review.check_cmd && status !== "passed";
        const reason = busy ? "thread_busy" : review.blocker || (needsCheck ? "check_required" : "");
        if (!t.worktree_cleaned && review.head_sha) {
          html += `<span>${escHtml(tr("land.commits", { ahead: review.ahead, behind: review.behind }))}</span>`;
        }
        if (status !== "off" && !t.worktree_cleaned) {
          html += `<span class="branch-check" data-status="${escHtml(status)}">${escHtml(checkLabel(status))}</span>`;
        }
        if (review.landed || t.worktree_cleaned) {
          html += `<span>${escHtml(tr(t.worktree_cleaned ? "land.cleaned" : "land.landed"))}</span>`;
          if (t.status !== "resolved") html += branchButton("resolve", tr("header.resolve"), { disabled: busy });
          if (review.cleanup && !t.worktree_cleaned) html += branchButton("cleanup", tr("land.cleanup"), { disabled: busy });
          if (review.cleanup_blocker) html += `<span class="branch-review-reason">${escHtml(reviewReason(review.cleanup_blocker))}</span>`;
        } else {
          if (review.check_cmd) {
            html += branchButton("check", tr("land.runCheck"), {
              disabled: busy || !review.can_check, reason: reviewReason(review.dirty ? "worker_dirty" : reason),
            });
          }
          controls += branchButton("land", tr(review.can_ff ? "land.land" : "land.rebaseLand"), {
            primary: true, disabled: busy || !review.ready || needsCheck, reason: reviewReason(reason),
          });
          if (!busy && review.ready && needsCheck) controls += branchButton("override", tr("land.override"));
          if (reason) controls += `<span class="branch-review-reason">${escHtml(reviewReason(reason))}</span>`;
          else if (review.rebase === "unknown") controls += `<span class="branch-review-reason">${escHtml(tr("land.rebaseUnknown"))}</span>`;
        }
        html += branchButton("refresh", tr("action.refresh"), { disabled: busy });
      } else {
        html += `<span>${escHtml(tr("land.loading"))}</span>`;
      }
    }
    return { show, html, controls, review };
  }

  function renderChangesBranchReview() {
    const { show, html, controls, review } = branchReviewContent(getDiffThread());
    const changes = $("changes-branch-review");
    changes.classList.toggle("hidden", !show);
    const check = review?.check;
    const log = check ? [check.head_sha.slice(0, 12), check.summary, check.log_tail].filter(Boolean).join("\n") : "";
    const nextHtml = html + controls + (log ? `<details class="branch-check-details">
      <summary>${escHtml(tr("land.checkOutput"))}</summary><pre>${escHtml(log)}</pre>
    </details>` : "");
    if (changes.dataset.markup === nextHtml) return;
    const wasCheckOpen = Boolean(changes.querySelector(".branch-check-details")?.open);
    changes.dataset.markup = nextHtml;
    changes.innerHTML = nextHtml;
    if (wasCheckOpen) {
      const details = changes.querySelector(".branch-check-details");
      if (details) details.open = true;
    }
  }

  function confirmLand(t, review, force) {
    const mode = review.can_ff ? "ff" : "rebase";
    landConfirmation = {
      id: t.id,
      body: { mode, expected_head: review.head_sha, expected_base: review.base_sha, force, expected_check: review.check_cmd },
    };
    $("land-dialog-branch").textContent = `${review.base} ← ${review.branch}`;
    $("land-dialog-sha").textContent = review.head_sha;
    $("land-dialog-diffstat").textContent = review.diffstat || tr("land.noDiffstat");
    $("land-dialog-check").textContent = checkLabel(review.check_status);
    $("land-dialog-command").textContent = review.check_cmd;
    $("land-dialog-mode").textContent = tr(mode === "ff" ? "land.ffConfirm" :
      force ? "land.rebaseForceConfirm" : "land.rebaseConfirm");
    $("land-dialog-force").textContent = force ? tr("land.forceConfirm") : "";
    $("land-dialog-log").classList.toggle("hidden", !review.check?.log_tail);
    $("land-dialog-log").open = false;
    $("land-dialog-tail").textContent = review.check?.log_tail || "";
    $("land-dialog-error").textContent = "";
    $("land-dialog-submit").textContent = tr(force ? "land.forceLand" : "land.land");
    $("land-dialog-submit").disabled = false;
    $("land-dialog").showModal();
    $("land-dialog-cancel").focus();
  }

  async function branchMutation(t, action, suffix, payload, success) {
    branchActions.set(t.id, action);
    renderReviewChanges();
    try {
      const result = await apiJson(`/api/threads/${t.id}/${suffix}`, {
        method: "POST", body: JSON.stringify(payload),
      });
      if (result.thread) {
        const index = state.threads.findIndex((thread) => thread.id === t.id);
        if (index >= 0 && state.threads[index].updated_at <= result.thread.updated_at) {
          state.threads[index] = result.thread;
          syncActiveProjectSnapshot();
        }
        const pane = paneForThread(t.id);
        if (pane) renderChatHeader(pane);
      }
      if (success) toast(tr(success));
      return result;
    } finally {
      branchActions.delete(t.id);
      scheduleProjectReviews(t.project_id);
      renderReviewChanges();
      if (paneForThread(t.id)) {
        await refreshSelectedReview(t.id, true).catch(() => {});
        if (t.role === "worker") scheduleWorkerDiffStat(t.id, { delay: 80, resetDismiss: true });
        if (isDiffModalOpen()) void refreshDiff();
      }
    }
  }

  async function manageRunner(t) {
    const send = (action, body = {}) => apiJson(`/api/runners/${action}`, {
      method: "POST", body: JSON.stringify({ thread: t.id, ...body }),
    });
    const status = await send("status");
    const dialog = document.createElement("dialog");
    dialog.id = "runner-dialog";
    dialog.setAttribute("aria-labelledby", "runner-title");
    const title = document.createElement("h2");
    title.id = "runner-title";
    title.textContent = tr("runner.manage") + " · " + t.title;
    const selection = document.createElement("select");
    selection.setAttribute("aria-label", tr("runner.manage"));
    selection.append(new Option(tr("runner.local"), ""));
    for (const [id, name] of Object.entries(status.names)) {
      selection.append(new Option(name + " · " + tr(status.online[id] ? "runner.online" : "runner.offline"), id));
    }
    if (status.runner && !status.names[status.runner]) selection.append(new Option(tr("runner.revoked"), status.runner));
    selection.value = status.runner;
    const note = document.createElement("p");
    note.textContent = tr(status.unsynced ? "runner.unsynced" : "runner.note");
    const actions = document.createElement("div");
    actions.className = "runner-actions";
    dialog.append(title, selection, note, actions);
    function button(label, action, style = "btn-ghost") {
      const btn = document.createElement("button");
      btn.className = "btn " + style;
      btn.textContent = label;
      btn.onclick = async () => {
        btn.disabled = true;
        try { await action(); } catch (err) { note.textContent = err.message; }
        finally { btn.disabled = false; }
      };
      actions.append(btn);
    }
    button(tr("runner.pair"), async () => {
      const name = prompt(tr("runner.name"))?.trim();
      if (!name) return;
      const { code } = await send("pair", { name });
      const input = document.createElement("textarea");
      input.readOnly = true;
      input.setAttribute("aria-label", tr("runner.copy"));
      input.value = code;
      note.textContent = tr("runner.copy");
      note.append(document.createElement("br"), input);
      input.select();
    });
    button(tr("runner.revoke"), async () => {
      if (selection.value && confirm(tr("runner.confirm"))) {
        await send("revoke", { runner: selection.value });
        dialog.close();
      }
    });
    button(tr("runner.apply"), async () => {
      if (status.unsynced && selection.value !== status.runner && !confirm(tr("runner.unsynced"))) return;
      await send("place", { runner: selection.value });
      dialog.close();
      await refreshSelectedReview(t.id, true);
    }, "btn-primary");
    button(tr("runner.close"), () => dialog.close());
    dialog.onclose = () => dialog.remove();
    document.body.append(dialog);
    dialog.showModal();
  }

  async function activateBranchAction(action, t = getActiveThread()) {
    const review = t && branchReviews.get(t.id);
    if (action === "runner" && t && state.remoteRunners) return manageRunner(t);
    if (!review || branchActions.has(t.id)) return;
    switch (action) {
      case "land":
      case "override":
        confirmLand(t, review, action === "override");
        break;
      case "refresh":
        await refreshSelectedReview(t.id, true);
        scheduleProjectReviews(t.project_id);
        break;
      case "check":
        await branchMutation(t, action, "checks/run", { expected_head: review.head_sha });
        break;
      case "cleanup":
        if (confirm(tr("land.cleanupConfirm"))) await branchMutation(t, action, "land/cleanup", {}, "land.cleaned");
        break;
      case "resolve":
        await branchMutation(t, action, "resolve", {});
        break;
    }
  }

  function wireBranchReview() {
    $("changes-branch-review").addEventListener("click", (event) => {
      const action = event.target.closest("[data-branch-action]")?.dataset.branchAction;
      if (action) void activateBranchAction(action, getDiffThread()).catch((err) => toast(reviewReason(err.data?.code)));
    });
    const dialog = $("land-dialog");
    const cancel = $("land-dialog-cancel");
    const submit = $("land-dialog-submit");
    cancel.addEventListener("click", () => dialog.close());
    dialog.addEventListener("cancel", (event) => {
      if (cancel.disabled) event.preventDefault();
    });
    $("land-form").addEventListener("submit", async (event) => {
      event.preventDefault();
      const request = landConfirmation;
      const t = request && state.threads.find((thread) => thread.id === request.id);
      if (!t || submit.disabled) return;
      submit.disabled = cancel.disabled = true;
      submit.textContent = tr("land.working");
      try {
        await branchMutation(t, "land", "land", request.body, "land.landed");
        dialog.close();
      } catch (err) {
        $("land-dialog-error").textContent = reviewReason(err.data?.code);
      } finally {
        cancel.disabled = false;
        submit.textContent = tr(request.body.force ? "land.forceLand" : "land.land");
      }
    });
  }

export {
  branchReviews, reviewTimers, reviewRequests, appliedReviews, branchActions, isBranchWorker, reviewReason,
  checkLabel, hasActiveBranchWorker, scheduleProjectReviews, refreshSelectedReview,
  renderChangesBranchReview, activateBranchAction, wireBranchReview,
};
