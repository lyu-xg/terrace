import { escHtml, tr, branchReviews, state, STATUS_RANK, focusedPane, shared } from "./state.js";


  function statusLabel(status, role) {
    const key = status === "done" && role === "coordinator" ? "status.turnFinished" : `status.${status}`;
    const v = tr(key);
    return v === key ? status : v;
  }

  function isThreadRunning(thread) {
    return thread?.status === "running" || thread?.is_running === true;
  }

  function pendingUserRequest(thread) {
    const request = thread?.pending_request;
    return request?.owner === "user" && request.status === "pending" ? request : null;
  }

  function threadIndicatorStatus(thread) {
    const status = thread?.status || "idle";
    if (status === "resolved") return status;
    if (pendingUserRequest(thread) || status === "waiting_user") return "waiting_user";
    if (isThreadRunning(thread)) return "running";
    if (status === "idle") {
      if (thread?.last_turn_status === "interrupted") return "interrupted";
      if (thread?.role === "coordinator" && thread.last_turn_status === "done") return "done";
    }
    return status;
  }

  function threadStatusDot(status, role) {
    const label = escHtml(statusLabel(status, role));
    return `<span class="status-dot ${escHtml(status)}" role="img" aria-label="${label}" title="${label}"></span>`;
  }

  function syncThreadStatusDot(dot, status, role) {
    const cls = `status-dot ${status}`;
    const label = statusLabel(status, role);
    if (dot.className !== cls) dot.className = cls;
    if (dot.title !== label) {
      dot.title = label;
      dot.setAttribute("aria-label", label);
    }
  }

  function needsUserInput(thread) {
    if (!thread || thread.status === "resolved") return false;
    const request = pendingUserRequest(thread);
    return Boolean(request?.approval || (thread.role === "worker" && (request || thread.status === "waiting_user")));
  }

  function isResolvableDone(thread) {
    if (isBranchWorker(thread) && !thread.worktree_cleaned) {
      const review = branchReviews.get(thread.id);
      if (!review?.head_sha || review.ahead > 0) return false;
    }
    return thread.role === "worker" && thread.status === "done" &&
      !thread.pending_request && !isThreadRunning(thread);
  }

  function defaultCoordinator(threads) {
    return threads.find((t) => t.role === "coordinator" && t.is_default) || null;
  }

  function ownerCoordinator(thread, threads) {
    if (thread?.role === "coordinator") return thread;
    if (thread?.parent_thread_id) {
      const owner = threads.find((t) => t.role === "coordinator" && t.id === thread.parent_thread_id);
      if (owner) return owner;
    }
    return defaultCoordinator(threads);
  }

  function displayThreadTitle(t) {
    if (!t) return "";
    if (t.is_default && t.title === "Coordinator") {
      return tr("sidebar.coordinator");
    }
    return t.title;
  }

  function getDiffThread() {
    if (shared.diffTargetThreadId) {
      const explicit = state.threads.find((t) => t.id === shared.diffTargetThreadId);
      if (explicit) return explicit;
    }
    return getActiveThread() || coordinatorThread() || state.threads[0] || null;
  }

  function isBranchWorker(t) {
    return t?.role === "worker" && t.workspace_mode === "worktree" && Boolean(t.branch_name && t.base_branch);
  }

  function partitionWorkerThreads(threads, coordinator = null) {
    const coordinatorIds = coordinator?.is_default ? new Set(threads.filter((t) => t.role === "coordinator").map((t) => t.id)) : null;
    const workers = (threads || []).filter((t) => t.role === "worker" &&
      (!coordinator || t.parent_thread_id === coordinator.id || (coordinatorIds && !coordinatorIds.has(t.parent_thread_id))));
    const active = workers
      .filter((t) => t.status !== "resolved")
      .sort((a, b) => {
        const ra = STATUS_RANK[a.status] ?? 4;
        const rb = STATUS_RANK[b.status] ?? 4;
        if (ra !== rb) return ra - rb;
        return String(b.updated_at || "").localeCompare(String(a.updated_at || ""));
      });
    const resolved = workers
      .filter((t) => t.status === "resolved")
      .sort((a, b) => String(b.updated_at || "").localeCompare(String(a.updated_at || "")));
    return { active, resolved };
  }

  function getActiveThread(pane = focusedPane()) {
    return state.threads.find((t) => t.id === pane.activeThreadId) || null;
  }

  function coordinatorThread() {
    return ownerCoordinator(getActiveThread(), state.threads);
  }

  function sidebarThreadKey(t) {
    if (!t) return "";
    return JSON.stringify([
      t.id, t.title, t.status, threadIndicatorStatus(t), t.parent_thread_id, t.is_default, t.unread_count, t.branch_name, t.worktree_cleaned,
      t.pending_request?.id || "", t.pending_request?.status || "",
      t.plan?.updated_at || "", t.driver || "", t.model || "",
    ]);
  }

export {
  statusLabel, isThreadRunning, pendingUserRequest, threadIndicatorStatus, threadStatusDot,
  syncThreadStatusDot, needsUserInput, isResolvableDone, defaultCoordinator, ownerCoordinator,
  displayThreadTitle, getDiffThread, isBranchWorker, partitionWorkerThreads, getActiveThread,
  coordinatorThread, sidebarThreadKey,
};
