import {
  state, tr, conversationPanes, isDiffModalOpen, workerDiffStats, workerDiffStatTimers, workerDiffStatSeq,
  dismissedGitBars,
} from "./state.js";
import { isThreadRunning } from "./thread-status.js";
import { toast } from "./markdown.js";
import { apiJson } from "./format.js";
import {
  branchReviews, branchActions, isBranchWorker, reviewReason, checkLabel, scheduleProjectReviews,
  refreshSelectedReview, activateBranchAction,
} from "./branch-review.js";
import { getActiveThread } from "./sidebar-threads.js";
import { getDiffThread, openDiffModal, refreshDiff } from "./project-page.js";
import { renderComposerSlashMenu } from "./composer.js";
import { closeRuntimePicker } from "./runtime-picker.js";


  function gitBarSignature(stat, review = null) {
    if (!stat && !review) return "";
    return JSON.stringify([
      stat?.branch || review?.branch || "",
      stat?.additions || 0,
      stat?.deletions || 0,
      stat?.files_changed || 0,
      Boolean(stat?.dirty || review?.dirty),
      stat?.ahead_commits || 0,
      review?.ahead || 0,
      review?.behind || 0,
      review?.head_sha || "",
      review?.check_status || "",
      Boolean(review?.landed),
      Boolean(review?.cleanup),
    ]);
  }

  function closeWorkerGitMenu(pane, restoreFocus = false) {
    if (!pane?.workerGitMenuOpen) return;
    pane.workerGitMenuOpen = false;
    pane.el("worker-git-bar-menu")?.classList.add("hidden");
    const btn = pane.el("worker-git-bar-menu-btn");
    if (btn) {
      btn.setAttribute("aria-expanded", "false");
      if (restoreFocus) btn.focus({ preventScroll: true });
    }
  }

  async function refreshWorkerGitStatus(t) {
    if (!t || t.role !== "worker" || t.worktree_cleaned) return;
    scheduleWorkerDiffStat(t.id, { delay: 0, resetDismiss: true });
    if (isBranchWorker(t)) {
      try {
        await refreshSelectedReview(t.id, true);
        scheduleProjectReviews(t.project_id);
      } catch (err) {
        toast(reviewReason(err.data?.code));
      }
    }
  }

  function renderWorkerGitBar(pane) {
    const bar = pane?.el("worker-git-bar");
    if (!bar) return;
    const t = getActiveThread(pane);
    const stat = t ? workerDiffStats.get(t.id) : null;
    const review = (t && isBranchWorker(t)) ? branchReviews.get(t.id) : null;
    const isWorktree = Boolean(t && t.workspace_mode === "worktree" && t.branch_name);
    const hasGit = Boolean(
      t && t.role === "worker" && !t.worktree_cleaned &&
      ((stat && stat.is_git) || isWorktree)
    );
    const dismissedSig = t ? dismissedGitBars.get(t.id) : null;
    const currentSig = gitBarSignature(stat, review);
    if (dismissedSig && dismissedSig !== currentSig) {
      dismissedGitBars.delete(t.id);
    }
    const isDismissed = Boolean(t && dismissedGitBars.has(t.id));
    const show = hasGit && !isDismissed;
    pane.el("btn-worker-refresh-branch")?.classList.toggle("hidden", !hasGit);
    pane.el("btn-worker-show-git-bar")?.classList.toggle("hidden", !(hasGit && isDismissed));
    bar.classList.toggle("hidden", !show);
    if (!show) {
      closeWorkerGitMenu(pane);
      return;
    }

    const branchLabel = stat?.branch || review?.branch || t.branch_name || "HEAD";
    const action = branchActions.get(t.id);
    const busy = Boolean(action) || isThreadRunning(t);
    const landed = Boolean(review?.landed);
    bar.classList.toggle("is-worktree", isWorktree);
    bar.classList.toggle("is-landed", landed);
    bar.dataset.threadId = t.id;

    const branchRefs = review?.base && branchLabel ? `${review.base} ← ${branchLabel}` : (t.base_branch && isWorktree ? `${t.base_branch} ← ${branchLabel}` : branchLabel);
    const branchTitle = tr("gitBar.openDiffTitle", { branch: branchRefs });
    const branchBtn = pane.el("worker-git-bar-branch");
    branchBtn.title = branchTitle;
    branchBtn.setAttribute("aria-label", branchTitle);
    pane.el("worker-git-bar-branch-name").textContent = branchLabel;
    pane.el("worker-git-bar-dirty").classList.toggle("hidden", !(stat?.dirty || review?.dirty));

    const abEl = pane.el("worker-git-bar-ahead-behind");
    if (review && review.head_sha && !t.worktree_cleaned) {
      abEl.textContent = tr("land.commits", { ahead: review.ahead, behind: review.behind });
      abEl.title = branchRefs;
      abEl.classList.remove("hidden");
    } else if (isWorktree && stat && Number(stat.ahead_commits) > 0) {
      abEl.textContent = tr("land.commits", { ahead: Number(stat.ahead_commits), behind: 0 });
      abEl.title = branchRefs;
      abEl.classList.remove("hidden");
    } else {
      abEl.textContent = "";
      abEl.classList.add("hidden");
    }

    const statPill = pane.el("worker-git-bar-stat");
    if (stat && stat.is_git && !landed) {
      const add = Number(stat.additions) || 0;
      const del = Number(stat.deletions) || 0;
      const files = Number(stat.files_changed) || 0;
      const filesSummary = files > 0
        ? tr(files === 1 ? "gitBar.filesOne" : "gitBar.filesMany", { n: files })
        : (!stat.dirty && add === 0 && del === 0 ? tr("gitBar.clean") : "");
      statPill.title = filesSummary ? `${branchTitle} (${filesSummary})` : branchTitle;
      pane.el("worker-git-bar-add").textContent = `+${add}`;
      pane.el("worker-git-bar-del").textContent = `-${del}`;
      const filesEl = pane.el("worker-git-bar-files");
      if (filesSummary) {
        filesEl.textContent = filesSummary;
        filesEl.classList.remove("hidden");
      } else {
        filesEl.classList.add("hidden");
      }
      statPill.classList.remove("hidden");
    } else {
      statPill.classList.add("hidden");
    }

    const checkBtn = pane.el("worker-git-bar-check");
    const checkStatus = review ? (action === "check" ? "running" : (review.check_status || "off")) : "off";
    const showCheck = Boolean(review && !t.worktree_cleaned && checkStatus !== "off");
    checkBtn.classList.toggle("hidden", !showCheck);
    if (showCheck) {
      checkBtn.dataset.status = checkStatus;
      checkBtn.textContent = checkLabel(checkStatus);
      if (review.check_cmd && !landed && checkStatus !== "passed") {
        checkBtn.dataset.branchAction = "check";
        const canRun = !busy && Boolean(review.can_check);
        checkBtn.disabled = !canRun;
        checkBtn.title = canRun
          ? tr("land.runCheck")
          : reviewReason(review.dirty ? "worker_dirty" : (busy ? "thread_busy" : review.blocker || "check_required"));
      } else {
        delete checkBtn.dataset.branchAction;
        checkBtn.disabled = false;
        checkBtn.title = tr("land.checkOutput");
      }
    } else {
      delete checkBtn.dataset.branchAction;
      checkBtn.disabled = false;
    }

    const statusEl = pane.el("worker-git-bar-status");
    if (landed) {
      statusEl.textContent = tr("land.landed");
      statusEl.title = review.cleanup_blocker ? reviewReason(review.cleanup_blocker) : tr("land.landed");
      statusEl.classList.remove("hidden");
    } else {
      statusEl.textContent = "";
      statusEl.classList.add("hidden");
    }

    const refreshBtn = pane.el("worker-git-bar-refresh");
    refreshBtn.disabled = busy;

    const cleanupBtn = pane.el("worker-git-bar-cleanup");
    const showCleanup = Boolean(landed && review.cleanup && !t.worktree_cleaned);
    cleanupBtn.classList.toggle("hidden", !showCleanup);
    cleanupBtn.disabled = busy;

    const showMenu = isWorktree && !landed;
    pane.el("worker-git-bar-menu-wrap").classList.toggle("hidden", !showMenu);
    pane.el("worker-git-bar-diff").classList.toggle("hidden", isWorktree || landed);
    if (showMenu) {
      const runCheckItem = pane.el("worker-git-bar-run-check");
      const hasCheckCmd = Boolean(review?.check_cmd);
      runCheckItem.classList.toggle("hidden", !hasCheckCmd);
      if (hasCheckCmd) {
        const canRun = !busy && Boolean(review.can_check);
        runCheckItem.disabled = !canRun;
        runCheckItem.title = canRun
          ? ""
          : reviewReason(review.dirty ? "worker_dirty" : (busy ? "thread_busy" : review.blocker || "check_required"));
      }
      const landItem = pane.el("worker-git-bar-land-item");
      landItem.textContent = tr(review && !review.can_ff ? "land.rebaseLand" : "gitBar.land");
    } else {
      closeWorkerGitMenu(pane);
    }
  }

  function scheduleWorkerDiffStat(threadId, { delay = 150, resetDismiss = false } = {}) {
    if (!threadId) return;
    if (resetDismiss) dismissedGitBars.delete(threadId);
    clearTimeout(workerDiffStatTimers.get(threadId));
    const run = async () => {
      workerDiffStatTimers.delete(threadId);
      const t = state.threads.find((item) => item.id === threadId);
      if (!t || t.role !== "worker" || t.worktree_cleaned || conversationPanes.worker?.activeThreadId !== threadId) return;
      const seq = (workerDiffStatSeq.get(threadId) || 0) + 1;
      workerDiffStatSeq.set(threadId, seq);
      try {
        const stat = await apiJson(`/api/threads/${threadId}/diff-stat`);
        if (workerDiffStatSeq.get(threadId) !== seq) return;
        workerDiffStats.set(threadId, stat);
        if (conversationPanes.worker?.activeThreadId === threadId) {
          renderWorkerGitBar(conversationPanes.worker);
        }
      } catch {
        // Non-blocking background refresh.
      }
    };
    if (delay <= 0) {
      void run();
    } else {
      workerDiffStatTimers.set(threadId, setTimeout(() => void run(), delay));
    }
  }

  function wireWorkerGitBar(pane) {
    const bar = pane.el("worker-git-bar");
    if (!bar) return;
    const openForWorker = (trigger) => {
      const t = getActiveThread(pane);
      if (!t) return;
      closeWorkerGitMenu(pane);
      openDiffModal({ threadId: t.id, trigger });
    };
    pane.el("worker-git-bar-branch").addEventListener("click", (e) => openForWorker(e.currentTarget));
    pane.el("worker-git-bar-stat").addEventListener("click", (e) => openForWorker(e.currentTarget));
    pane.el("worker-git-bar-diff").addEventListener("click", (e) => openForWorker(e.currentTarget));
    pane.el("worker-git-bar-check").addEventListener("click", (e) => {
      const btn = e.currentTarget;
      const t = getActiveThread(pane);
      if (!t) return;
      if (btn.dataset.branchAction === "check") {
        void activateBranchAction("check", t).catch((err) => toast(reviewReason(err.data?.code)));
      } else {
        openForWorker(btn);
      }
    });
    pane.el("worker-git-bar-refresh").addEventListener("click", () => {
      const t = getActiveThread(pane);
      if (t) void refreshWorkerGitStatus(t);
    });
    pane.el("worker-git-bar-cleanup").addEventListener("click", () => {
      const t = getActiveThread(pane);
      if (t) void activateBranchAction("cleanup", t).catch((err) => toast(reviewReason(err.data?.code)));
    });
    pane.el("btn-worker-refresh-branch")?.addEventListener("click", () => {
      const t = getActiveThread(pane);
      if (t) void refreshWorkerGitStatus(t);
    });
    pane.el("btn-worker-show-git-bar")?.addEventListener("click", () => {
      const t = getActiveThread(pane);
      if (!t) return;
      dismissedGitBars.delete(t.id);
      renderWorkerGitBar(pane);
    });

    const menuBtn = pane.el("worker-git-bar-menu-btn");
    const menu = pane.el("worker-git-bar-menu");
    menuBtn.addEventListener("click", (e) => {
      e.stopPropagation();
      const open = !pane.workerGitMenuOpen;
      if (open) {
        closeRuntimePicker(pane);
        renderComposerSlashMenu(pane, true);
      }
      pane.workerGitMenuOpen = open;
      menu.classList.toggle("hidden", !open);
      menuBtn.setAttribute("aria-expanded", String(open));
    });
    document.addEventListener("click", (event) => {
      if (pane.workerGitMenuOpen && !menu.contains(event.target) && !menuBtn.contains(event.target)) {
        closeWorkerGitMenu(pane);
      }
    });
    menu.addEventListener("click", async (event) => {
      const item = event.target.closest("[data-git-bar-action]");
      if (!item || item.disabled) return;
      const t = getActiveThread(pane);
      closeWorkerGitMenu(pane);
      if (!t) return;
      const action = item.dataset.gitBarAction;
      if (action === "diff") {
        openDiffModal({ threadId: t.id, trigger: menuBtn });
      } else if (action === "check") {
        void activateBranchAction("check", t).catch((err) => toast(reviewReason(err.data?.code)));
      } else if (action === "commit") {
        const msg = prompt(tr("changes.commitPrompt"), tr("changes.commitDefault", { title: t.title }));
        if (msg === null) return;
        try {
          const res = await apiJson(`/api/threads/${t.id}/commit`, {
            method: "POST",
            body: JSON.stringify({ commit_message: msg }),
          });
          toast(res.ok ? res.message || tr("changes.committedToast") : tr("changes.commitFailedToast", { msg: res.error }));
          scheduleWorkerDiffStat(t.id, { delay: 60, resetDismiss: true });
          void activateBranchAction("refresh", t).catch(() => {});
          if (isDiffModalOpen() && getDiffThread()?.id === t.id) void refreshDiff();
        } catch (err) {
          toast(tr("changes.commitFailedToast", { msg: reviewReason(err.data?.code) }));
        }
      } else if (action === "land") {
        const review = branchReviews.get(t.id);
        if (review && review.ready && !review.landed && !(review.check_cmd && review.check_status !== "passed")) {
          void activateBranchAction("land", t).catch((err) => toast(reviewReason(err.data?.code)));
        } else {
          openDiffModal({ threadId: t.id, trigger: menuBtn });
        }
      }
    });
    pane.el("worker-git-bar-dismiss").addEventListener("click", () => {
      const t = getActiveThread(pane);
      if (!t) return;
      const review = isBranchWorker(t) ? branchReviews.get(t.id) : null;
      dismissedGitBars.set(t.id, gitBarSignature(workerDiffStats.get(t.id), review));
      renderWorkerGitBar(pane);
    });
  }

export {
  closeWorkerGitMenu, renderWorkerGitBar, scheduleWorkerDiffStat, wireWorkerGitBar,
};
