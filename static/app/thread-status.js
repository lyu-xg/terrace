import { state, escHtml, tr, WORK_ORB_SVG } from "./state.js";
import { branchReviews, isBranchWorker } from "./branch-review.js";


  function statusLabel(status, role) {
    const key = status === "done" && role === "coordinator" ? "status.turnFinished" : `status.${status}`;
    const v = tr(key);
    return v === key ? status : v;
  }

  function isThreadRunning(thread) {
    return thread?.status === "running" || thread?.is_running === true;
  }

  function isThreadWaiting(thread) {
    return isThreadRunning(thread) && Boolean(state.messagesByThread?.[thread.id]
      ?.findLast(m => m.status === "streaming")?.wait_started_ms);
  }

  function pendingUserRequest(thread) {
    const request = thread?.pending_request;
    return request?.owner === "user" && request.status === "pending" ? request : null;
  }

  function threadIndicatorStatus(thread) {
    const routed = thread?.pending_request && thread.pending_request.owner !== "user";
    const status = routed && thread.status === "waiting_user" ? "idle" : thread?.status || "idle";
    if (status === "resolved") return status;
    if (pendingUserRequest(thread) || status === "waiting_user") return "waiting_user";
    if (isThreadWaiting(thread)) return "waiting";
    if (isThreadRunning(thread)) return "running";
    if (status === "idle") {
      if (thread?.last_turn_status === "interrupted") return "interrupted";
      if (thread?.role === "coordinator" && thread.last_turn_status === "done") return "done";
    }
    return status;
  }

  function threadStatusDot(status, role) {
    const label = escHtml(statusLabel(status, role));
    return `<span class="status-dot ${escHtml(status)}" role="img" aria-label="${label}" title="${label}">${status === "running" ? WORK_ORB_SVG : ""}</span>`;
  }

  function syncThreadStatusDot(dot, status, role) {
    const cls = `status-dot ${status}`;
    const label = statusLabel(status, role);
    if (dot.className !== cls) {
      dot.className = cls;
      dot.innerHTML = status === "running" ? WORK_ORB_SVG : "";
    }
    if (dot.title !== label) {
      dot.title = label;
      dot.setAttribute("aria-label", label);
    }
  }

  function needsUserInput(thread) {
    if (!thread || thread.status === "resolved" || (thread.pending_request && thread.pending_request.owner !== "user")) return false;
    const request = pendingUserRequest(thread);
    return Boolean(request?.choice || request?.approval || (thread.role === "worker" && (request || thread.status === "waiting_user")));
  }

  function hasBlockingApproval(thread) {
    const approval = thread?.pending_request?.approval;
    return Boolean(approval && !approval.decision);
  }

  function canResolveOrReopen(thread) {
    if (!thread || thread.is_default || (thread.worktree_cleaned && thread.status === "resolved")) return false;
    if (thread.role === "coordinator") return thread.is_default === false && !thread.pending_request;
    const request = thread.pending_request;
    if (!request) return true;
    // A recorded decision still belongs to its delivery turn.
    if (hasBlockingApproval(thread) || request.approval?.decision) return false;
    return thread.role === "worker" && !isThreadRunning(thread) &&
      ["pending", "answering"].includes(request.status) && ["idle", "done", "waiting_user", "error"].includes(thread.status);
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

  function syncWorkerBadges(anchor, t) {
    const readOnly = t.role === "worker" && t.access_mode === "read_only";
    const effort = t.role === "worker" && t.effort;
    let badges = anchor.nextElementSibling;
    if (!badges?.classList.contains("worker-badges")) badges = null;
    if (!readOnly && !effort) {
      badges?.remove();
      return;
    }
    if (!badges) {
      badges = document.createElement("span");
      badges.className = "worker-badges";
      anchor.after(badges);
    }
    const labels = [readOnly && tr("worker.readOnly"), effort];
    const effortTitle = effort && tr("composer.effortLabel", { level: effort });
    const key = JSON.stringify([labels, effortTitle]);
    if (badges.dataset.key === key) return;
    badges.dataset.key = key;
    badges.replaceChildren();
    labels.forEach((label, i) => {
      if (!label) return;
      const chip = document.createElement("span");
      chip.className = i ? "worker-effort" : "worker-read-only";
      chip.textContent = label;
      chip.title = i ? effortTitle : label;
      badges.appendChild(chip);
    });
  }

  function displayThreadTitle(t) {
    if (!t) return "";
    if (t.is_default && t.title === "Coordinator") {
      return tr("sidebar.coordinator");
    }
    return t.title;
  }

export {
  statusLabel, isThreadRunning, isThreadWaiting, pendingUserRequest, threadIndicatorStatus, threadStatusDot,
  syncThreadStatusDot, needsUserInput, canResolveOrReopen, isResolvableDone, defaultCoordinator, ownerCoordinator,
  displayThreadTitle, syncWorkerBadges,
};
