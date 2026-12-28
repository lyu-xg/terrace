import { renderBridgeBadge } from "./bridges.js";
import { API, state, $, tr, conversationPanes, isDiffModalOpen, isChatMode } from "./state.js";
import { chatModeRenderHeader } from "./chat-mode.js";
import { isThreadWaiting, isThreadRunning, canResolveOrReopen, pendingUserRequest, displayThreadTitle, syncWorkerBadges } from "./thread-status.js";
import { fmtTokens, runtimeNotice } from "./format.js";
import { displayProjectId, isCoordinatorSteerDefault } from "./projects.js";
import { isBranchWorker, renderChangesBranchReview } from "./branch-review.js";
import { getActiveThread } from "./sidebar-threads.js";
import { renderAttention } from "./approvals.js";
import { getDiffThread } from "./project-page.js";
import { getComposerInputValue, setComposerInputPlaceholder } from "./composer-input.js";
import { renderComposerQueue, resizeComposerInput, renderComposerSlashMenu } from "./composer.js";
import { renderRuntimePicker, closeRuntimePicker, renderContextRing } from "./runtime-picker.js";
import { closeWorkerGitMenu, renderWorkerGitBar } from "./git-bar.js";
import { bootLoadInFlight } from "./boot.js";


  function renderCoordinatorProjectTitle(pane, thread) {
    const pendingId = !thread && state.projectTransition ? displayProjectId() : null;
    const projectId = thread?.is_default ? thread.project_id : pendingId;
    const project = projectId && (state.projects.find((item) => item.id === projectId) || state.activeProject);
    const name = project?.name || "";
    const title = pane.el("active-project-title");
    title.textContent = name;
    title.title = name;
    title.hidden = !name;
  }

  function renderProjectTokenSummary() {
    const pill = $("project-token-pill");
    if (!state.activeProjectId || !state.threads.length) {
      pill.classList.add("hidden");
      pill.textContent = "";
      return;
    }
    let totalTok = 0;
    for (const thread of state.threads) {
      totalTok += (thread.total_input_tokens || 0) + (thread.total_output_tokens || 0);
    }
    if (totalTok > 0) {
      pill.textContent = tr("header.tokens", { n: fmtTokens(totalTok) });
      pill.classList.remove("hidden");
    } else {
      pill.classList.add("hidden");
      pill.textContent = "";
    }
  }

  function resolveEmptyPaneView(bootStatus, projectsLength, hasActiveProject, hasActiveThread) {
    if (hasActiveProject && hasActiveThread) return "chat";
    if (bootStatus === "loading") return "loading";
    if (bootStatus === "error") return "error";
    if (!hasActiveProject && projectsLength > 0) return "loading";
    return "empty";
  }

  function renderBootState(pane, view) {
    const bootEl = pane.el("boot-loading-state");
    if (!bootEl) return;
    const active = view === "loading" || view === "error";
    bootEl.classList.toggle("hidden", !active);
    if (!active) return;
    const isError = view === "error";
    bootEl.dataset.bootState = isError ? "error" : "loading";
    bootEl.setAttribute("role", isError ? "alert" : "status");
    bootEl.setAttribute("aria-live", isError ? "assertive" : "polite");
    const titleEl = pane.el("boot-loading-title");
    if (titleEl) {
      const key = isError ? "boot.loadFailed" : "boot.loading";
      titleEl.dataset.i18n = key;
      titleEl.textContent = tr(key);
    }
    const detailEl = pane.el("boot-loading-detail");
    if (detailEl) {
      const detail = isError ? (state.bootError || tr("boot.loadFailedDetail")) : "";
      detailEl.textContent = detail;
      detailEl.classList.toggle("hidden", !detail);
    }
    const retryBtn = pane.el("btn-boot-retry");
    if (retryBtn) {
      retryBtn.classList.toggle("hidden", !isError);
      retryBtn.disabled = !isError || bootLoadInFlight;
    }
  }

  function renderChatHeader(pane) {
    const t = getActiveThread(pane);
    if (isChatMode()) {
      chatModeRenderHeader(pane, t);
      return;
    }
    renderCoordinatorProjectTitle(pane, t);
    const notice = pane.el("runtime-notice");
    renderBridgeBadge(notice, t);
    notice.textContent = notice.title = runtimeNotice(t?.runtime_notice);
    notice.classList.toggle("hidden", !notice.textContent);
    renderAttention(pane, t);
    renderProjectTokenSummary();
    if (isDiffModalOpen() && t?.id === getDiffThread()?.id) renderChangesBranchReview();
    const isCoordinatorPane = pane === conversationPanes.coordinator;
    const view = resolveEmptyPaneView(
      state.bootStatus,
      state.projects.length,
      Boolean(state.activeProject),
      Boolean(t)
    );
    if (view !== "chat") {
      renderBootState(pane, isCoordinatorPane ? view : "chat");
      pane.el("empty-state").classList.toggle("hidden", !isCoordinatorPane || view !== "empty");
      pane.el("messages-container").classList.add("hidden");
      pane.el("composer-wrap").classList.add("hidden");
      closeRuntimePicker(pane);
      closeWorkerGitMenu(pane);
      renderWorkerGitBar(pane);
      pane.el("btn-scroll-bottom").classList.add("hidden", "instant-hide");
      pane.el("btn-compact-session").classList.add("hidden");
      pane.el("btn-reset-session").classList.add("hidden");
      pane.el("btn-rename-thread").classList.add("hidden");
      pane.el("btn-fork-coordinator").classList.add("hidden");
      pane.el("btn-edit-handle").classList.add("hidden");
      pane.el("btn-resolve-thread").classList.add("hidden");
      pane.el("btn-menu-open-file").classList.add("hidden");
      pane.el("btn-open-diff").classList.add("hidden");
      pane.el("btn-browse-worktree").classList.add("hidden");
      pane.el("btn-cleanup-worktree").classList.add("hidden");
      pane.el("btn-worker-refresh-branch")?.classList.add("hidden");
      pane.el("btn-worker-show-git-bar")?.classList.add("hidden");
      pane.el("btn-export-md").classList.add("hidden");
      pane.el("btn-header-more").classList.add("hidden");
      pane.el("header-actions-menu").classList.remove("open");
      pane.el("btn-header-more").setAttribute("aria-expanded", "false");
      pane.el("composer-box").classList.remove("is-running", "has-draft");
      pane.el("active-role-badge").textContent = tr("header.roleCoordinatorCompact");
      pane.el("active-role-badge").className = "role-badge";
      const titleKey = view === "loading"
        ? "boot.loadingShort"
        : view === "error"
          ? "boot.loadFailedShort"
          : "header.selectOrCreate";
      const titleEl = pane.el("active-thread-title");
      titleEl.dataset.i18n = titleKey;
      titleEl.textContent = tr(titleKey);
      titleEl.title = "";
      const emptyMeta = pane.el("active-thread-meta");
      delete emptyMeta.dataset.metaKey;
      emptyMeta.textContent = "";
      renderComposerQueue(pane);
      renderComposerSlashMenu(pane);
      return;
    }
    renderBootState(pane, "chat");
    pane.el("empty-state").classList.add("hidden");
    pane.el("messages-container").classList.remove("hidden");
    pane.el("composer-wrap").classList.toggle("hidden", Boolean(t.worktree_cleaned));
    pane.el("btn-compact-session").classList.toggle("hidden", Boolean(t.worktree_cleaned || t.bridge_id));
    pane.el("btn-compact-session").disabled = isThreadRunning(t);
    pane.el("btn-reset-session").classList.toggle("hidden", Boolean(t.worktree_cleaned));
    pane.el("btn-rename-thread").classList.toggle("hidden", Boolean(t.is_default));
    pane.el("btn-fork-coordinator").classList.toggle("hidden", t.role !== "coordinator" || t.status === "resolved");
    pane.el("btn-edit-handle").classList.toggle("hidden", t.role !== "coordinator");
    pane.el("btn-menu-open-file").classList.toggle("hidden", !state.activeProjectId);
    pane.el("btn-open-diff").classList.toggle("hidden", !state.activeProjectId);
    pane.el("btn-header-more").classList.remove("hidden");
    const resBtn = pane.el("btn-resolve-thread");
    if (canResolveOrReopen(t)) {
      resBtn.classList.remove("hidden");
      resBtn.textContent = t.status === "resolved" ? tr("header.reopen") : tr("header.resolve");
    } else {
      resBtn.classList.add("hidden");
    }
    pane.el("btn-browse-worktree").classList.toggle("hidden", !(
      t.role === "worker" && t.workspace_mode === "worktree" && !t.worktree_cleaned
    ));
    pane.el("btn-cleanup-worktree").classList.toggle("hidden", !(
      t.status === "resolved" && t.branch_name && t.workspace_mode === "worktree" &&
      !t.worktree_cleaned && !t.pending_request
    ));
    const expBtn = pane.el("btn-export-md");
    expBtn.href = API(`/api/threads/${t.id}/export`);
    expBtn.classList.remove("hidden");

    const badge = pane.el("active-role-badge");
    badge.textContent =
      t.role === "coordinator" ? tr("header.roleCoordinatorCompact") : tr("header.roleWorker");
    badge.className = `role-badge ${t.role === "worker" ? "worker" : ""}`;

    const activeTitleEl = pane.el("active-thread-title");
    delete activeTitleEl.dataset.i18n;
    if (!isCoordinatorPane) syncWorkerBadges(activeTitleEl, t);
    const threadTitle = displayThreadTitle(t);
    activeTitleEl.textContent = t.channel_dead_items
      ? threadTitle + " · " + tr("msg.channelDead", { n: t.channel_dead_items })
      : threadTitle;
    activeTitleEl.title = t.role === "coordinator"
      ? [threadTitle, t.workdir].filter(Boolean).join(" · ")
      : [threadTitle, t.repo, t.branch_name, t.workdir].filter(Boolean).join(" · ");
    const meta = pane.el("active-thread-meta");
    const details = [
      [t.repo, "worker-repo-name"],
      [t.branch_name && !isBranchWorker(t) && tr("header.branchPrefix", { branch: t.branch_name }), "worker-repo-branch"],
      [t.workdir, "thread-workdir"],
    ];
    const metaKey = JSON.stringify([Boolean(t.repo), details]);
    if (meta.dataset.metaKey !== metaKey) {
      meta.dataset.metaKey = metaKey;
      meta.replaceChildren();
      meta.classList.toggle("worker-repo-meta", Boolean(t.repo));
      for (const [value, className] of details) {
        if (!value) continue;
        const part = document.createElement("span");
        part.className = className;
        part.textContent = value;
        part.title = value;
        meta.appendChild(part);
      }
    }

    const isRunning = isThreadRunning(t);
    const composerInput = pane.el("composer-input");
    const waiting = isThreadWaiting(t);
    const placeholderKey = pendingUserRequest(t) ? "attention.reply"
      : waiting
        ? "composer.placeholderWaiting"
        : isRunning
          ? "composer.placeholderRunning"
          : t.role === "coordinator"
            ? "composer.placeholderCoord"
            : "composer.placeholderWorker";
    setComposerInputPlaceholder(composerInput, tr(placeholderKey), placeholderKey);
    if (!getComposerInputValue(composerInput)) resizeComposerInput(pane);

    renderRuntimePicker(pane, t);
    renderContextRing(pane, t);
    renderWorkerGitBar(pane);

    const hasPendingRequest = Boolean(t.pending_request && !t.pending_request.choice);
    const steerPrimary = isRunning && isCoordinatorSteerDefault(t) && !hasPendingRequest;
    pane.el("composer-box").classList.toggle("is-running", isRunning && !waiting);
    pane.el("btn-stop").classList.toggle("is-waiting", waiting);
    pane.el("btn-stop").classList.toggle("hidden", !isRunning);
    pane.el("btn-steer").classList.toggle("hidden", !isRunning || hasPendingRequest || steerPrimary);
    syncComposerSendButtonMeta(pane, t);
    renderComposerQueue(pane);
    renderComposerSlashMenu(pane);
  }

  function syncComposerSendButtonMeta(pane, thread = getActiveThread(pane), uploading = Boolean(state.uploadsInFlight[thread?.id])) {
    const send = pane?.el?.("btn-send");
    if (!send) return;
    const isRunning = Boolean(thread && isThreadRunning(thread));
    const hasPendingRequest = Boolean(thread?.pending_request && !thread.pending_request.choice);
    const active = isRunning && !isThreadWaiting(thread);
    const steerPrimary = active && isCoordinatorSteerDefault(thread) && !hasPendingRequest;
    const queuePrimary = active && !steerPrimary;
    if (uploading) {
      const waitLabel = tr("composer.waitUploads");
      send.title = waitLabel;
      send.setAttribute?.("aria-label", waitLabel);
      if (send.dataset) send.dataset.uploading = "1";
    } else {
      send.title = steerPrimary
        ? tr("composer.steerSendTitle")
        : queuePrimary
          ? tr("composer.queueTitle")
          : tr("composer.sendTitle");
      send.setAttribute?.("aria-label", steerPrimary
        ? tr("composer.steerSendTitle")
        : queuePrimary
          ? tr("composer.queueTitle")
          : tr("composer.sendAria"));
      if (send.dataset) delete send.dataset.uploading;
    }
    send.classList?.toggle("is-queue-mode", queuePrimary);
    send.classList?.toggle("is-steer-mode", steerPrimary);
  }

  function firstLinePreview(text, maxLen = 130) {
    const lines = String(text || "")
      .replace(/\r\n/g, "\n")
      .split("\n")
      .map((l) => l.replace(/^[#>*\-\s`]+/, "").replace(/\*\*/g, "").trim())
      .filter((l) => l && !l.startsWith("[Worker Update") && !l.startsWith("Branch:") && !l.startsWith("Status:"));
    const pick = lines[0] || "";
    return pick.length > maxLen ? pick.slice(0, maxLen - 1) + "…" : pick;
  }

export {
  renderCoordinatorProjectTitle, renderProjectTokenSummary, renderBootState, renderChatHeader,
  syncComposerSendButtonMeta, firstLinePreview,
};
