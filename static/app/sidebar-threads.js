import { comparisonRows, comparisonCard, comparisonTitle } from "./compare.js";
import {
  state, $, escHtml, i18n, tr, conversationPanes, WORKTREE_SVG, WORKSPACE_SVG, STATUS_RANK, focusedPane, isThreadVisibleInPane,
} from "./state.js";
import { setWorkerThreadsOpen, renderWorkerThreadsList } from "./panes.js";
import {
  threadIndicatorStatus, threadStatusDot, needsUserInput, isResolvableDone, displayThreadTitle,
} from "./thread-status.js";
import { apiJson } from "./format.js";
import { displayProjectId, setProjectSwitcherOpen } from "./projects.js";
import { sidebarWorkerRows, createThreadItem, syncThreadItem } from "./sidebar.js";
import { loadProject } from "./data.js";
import { selectThread } from "./navigation.js";
import { renderComposerSlashMenu } from "./composer.js";
import { setSidebarOpen } from "./shell.js";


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

  function reconcileThreadList(container, threads, showWorkerActivity, existingById, emptyMessage = null, ownerTitles = null) {
    if (!threads.length && emptyMessage !== null) {
      const existingEmpty = container.querySelector(":scope > .thread-list-empty");
      if (existingEmpty && container.children.length === 1) {
        if (existingEmpty.textContent !== emptyMessage) existingEmpty.textContent = emptyMessage;
        return;
      }
      const empty = existingEmpty || document.createElement("div");
      empty.className = "thread-list-empty";
      empty.style.cssText = "padding:10px 6px;font-size:12px;color:var(--text-faint)";
      empty.textContent = emptyMessage;
      container.replaceChildren(empty);
      return;
    }
    const desired = threads.map((thread) => {
      if (thread.comparison_id) return comparisonCard(thread, existingById.get(thread.comparison_id));
      const owner = thread.role === "worker" && ownerTitles &&
        (ownerTitles.get(thread.parent_thread_id) || ownerTitles.get(null));
      const reused = existingById.get(thread.id);
      if (reused) {
        existingById.delete(thread.id);
        return syncThreadItem(reused, thread, showWorkerActivity, owner);
      }
      return createThreadItem(thread, showWorkerActivity, owner);
    });
    const desiredSet = new Set(desired);
    for (const child of Array.from(container.children)) {
      if (!desiredSet.has(child)) child.remove();
    }
    for (let i = 0; i < desired.length; i++) {
      const node = desired[i];
      if (container.children[i] !== node) container.insertBefore(node, container.children[i] || null);
    }
  }

  function scrollRowIntoContainer(container, row) {
    if (!container || !row || container.clientHeight <= 0) return;
    const cRect = container.getBoundingClientRect();
    const rRect = row.getBoundingClientRect();
    if (rRect.height <= 0) return;
    if (rRect.top < cRect.top) {
      container.scrollTop -= (cRect.top - rRect.top) + 4;
    } else if (rRect.bottom > cRect.bottom) {
      container.scrollTop += (rRect.bottom - cRect.bottom) + 4;
    }
  }

  function revealOpenSidebarThread(threadId) {
    if (!threadId) return;
    const sidebar = $("sidebar");
    const scrollBox = sidebar?.querySelector(".sidebar-scroll");
    if (!sidebar || !scrollBox) return;
    const row = sidebar.querySelector(`.thread-item[data-thread-id="${CSS.escape(threadId)}"]`);
    if (!row) return;
    const resolvedSection = $("resolved-section");
    const resolvedList = $("resolved-list");
    if (resolvedSection?.contains(row)) {
      if (!resolvedSection.open) {
        scrollRowIntoContainer(scrollBox, resolvedSection.querySelector(":scope > summary"));
        return;
      }
      scrollRowIntoContainer(resolvedList, row);
      scrollRowIntoContainer(scrollBox, resolvedSection);
      return;
    }
    scrollRowIntoContainer(scrollBox, row);
  }

  function renderSidebarThreads() {
    const coordSlot = $("coordinator-slot");
    const attentionWorkers = $("attention-workers");
    const workerList = $("worker-list");
    const resolvedSection = $("resolved-section");
    const resolvedSummary = resolvedSection.querySelector(":scope > summary");
    const resolvedList = $("resolved-list");
    const resolvedLabel = $("resolved-label");
    const resolvedOpenIndicator = $("resolved-open-indicator");
    const resolvedOpenTitle = $("resolved-open-title");
    const resolveDoneBtn = $("btn-resolve-done");

    const existingById = new Map();
    for (const box of [coordSlot, attentionWorkers, workerList, resolvedList]) {
      for (const row of box.querySelectorAll(":scope > .compare-card")) existingById.set(row.dataset.comparisonId, row);
      for (const row of box.querySelectorAll(":scope > .thread-item[data-thread-id]")) {
        existingById.set(row.dataset.threadId, row);
      }
    }
    sidebarWorkerRows.clear();

    const coordinators = state.threads.filter((t) => t.role === "coordinator");
    const ownerTitles = new Map();
    if (coordinators.length > 1) {
      for (const thread of coordinators) {
        const title = displayThreadTitle(thread);
        ownerTitles.set(thread.id, title);
        if (thread.is_default) ownerTitles.set(null, title);
      }
    }
    reconcileThreadList(coordSlot, coordinators.filter((t) => t.status !== "resolved"), false, existingById);
    $("btn-new-coordinator").disabled = !state.activeProjectId;

    const groups = comparisonRows();
    const candidates = new Set(groups.flatMap(g => g.candidates.map(c => c.thread_id)));
    const archived = g => g.status === "resolved" || g.status === "cancelled";
    const { active, resolved: resolvedWorkers } = partitionWorkerThreads(state.threads.filter(t => !candidates.has(t.id)));
    const comparisons = groups.filter(g => !archived(g));
    resolvedWorkers.unshift(...groups.filter(archived));
    const resolved = [...coordinators.filter((t) => t.status === "resolved"), ...resolvedWorkers];
    const attention = active.filter(needsUserInput);
    $("attention-group").classList.toggle("hidden", !attention.length);
    reconcileThreadList(attentionWorkers, attention, true, existingById, null, ownerTitles);
    const hasDone = active.some(isResolvableDone);
    resolveDoneBtn.classList.toggle("hidden", !hasDone);
    renderComposerSlashMenu(focusedPane());

    const regularActive = [...comparisons, ...active.filter((thread) => !needsUserInput(thread))];
    if (!active.length && !comparisons.length) {
      const msg = !state.activeProject && state.bootStatus !== "ready"
        ? null
        : (resolvedWorkers.length ? tr("sidebar.allResolved") : tr("sidebar.noActiveThreads"));
      reconcileThreadList(workerList, [], true, existingById, msg);
    } else {
      reconcileThreadList(workerList, regularActive, true, existingById, null, ownerTitles);
    }

    const openResolved = resolved.find(t => t.comparison_id
      ? t.comparison_id === conversationPanes.worker?.comparisonId
      : isThreadVisibleInPane(t.id)) || null;
    if (resolved.length) {
      resolvedSection.classList.remove("hidden");
      const nextLabel = tr("sidebar.resolvedCount", { n: resolved.length });
      if (resolvedLabel.textContent !== nextLabel) resolvedLabel.textContent = nextLabel;
      reconcileThreadList(resolvedList, resolved, false, existingById, null, ownerTitles);
      const hasOpenResolved = Boolean(openResolved);
      const openResolvedActive = Boolean(openResolved && (openResolved.comparison_id || openResolved.id === state.activeThreadId));
      resolvedSection.classList.toggle("has-open-thread", hasOpenResolved);
      resolvedSummary?.classList.toggle("has-open-thread", hasOpenResolved);
      resolvedSummary?.classList.toggle("is-active-open", openResolvedActive);
      if (openResolved) {
        const openTitle = openResolved.comparison_id ? comparisonTitle(openResolved) : displayThreadTitle(openResolved);
        if (resolvedOpenTitle && resolvedOpenTitle.textContent !== openTitle) resolvedOpenTitle.textContent = openTitle;
        resolvedOpenIndicator?.classList.remove("hidden");
        if (resolvedSummary) resolvedSummary.title = openTitle;
      } else {
        resolvedOpenIndicator?.classList.add("hidden");
        if (resolvedOpenTitle && resolvedOpenTitle.textContent) resolvedOpenTitle.textContent = "";
        resolvedSummary?.removeAttribute("title");
      }
    } else {
      resolvedSection.classList.add("hidden");
      resolvedSection.classList.remove("has-open-thread");
      resolvedSummary?.classList.remove("has-open-thread", "is-active-open");
      resolvedSummary?.removeAttribute("title");
      resolvedOpenIndicator?.classList.add("hidden");
      if (resolvedOpenTitle && resolvedOpenTitle.textContent) resolvedOpenTitle.textContent = "";
      reconcileThreadList(resolvedList, [], false, existingById);
    }
    if ($("btn-worker-threads")?.getAttribute("aria-expanded") === "true") {
      renderWorkerThreadsList();
    }
    renderRecentThreads();
    if (state.activeProjectId) workerList.style.removeProperty("min-height");
  }

  let recentThreadsTimer = null;

  function scheduleRecentThreadsRefresh() {
    clearTimeout(recentThreadsTimer);
    recentThreadsTimer = setTimeout(() => {
      recentThreadsTimer = null;
      refreshRecentThreads().catch(() => {});
    }, 200);
  }

  async function refreshRecentThreads() {
    const seq = ++state.recentThreadsSeq;
    const excludedProjectId = displayProjectId() || "";
    const params = new URLSearchParams({ limit: "15" });
    if (excludedProjectId) params.set("exclude_project_id", excludedProjectId);
    const res = await apiJson(`/api/threads/recent?${params}`);
    if (seq !== state.recentThreadsSeq || excludedProjectId !== (displayProjectId() || "")) return;
    state.recentThreads = Array.isArray(res.threads) ? res.threads : [];
    state.recentThreadsProjectId = excludedProjectId || null;
    renderRecentThreads();
  }

  function recentThreadTitle(t) {
    if (t.is_default && t.title === "Coordinator") {
      return tr("sidebar.coordinator");
    }
    return t.title || tr("msg.workerFallbackTitle");
  }

  function renderRecentThreads() {
    const section = $("recents-section");
    const list = $("recents-list");
    if (!section || !list) return;
    const projectId = displayProjectId();
    const items = (state.recentThreads || [])
      .filter((t) => t.project_id !== projectId)
      .slice(0, 10);
    if (!items.length) {
      const pendingSwitchRefresh = Boolean(
        state.projects.length > 1 &&
        projectId &&
        state.recentThreadsProjectId &&
        state.recentThreadsProjectId !== projectId &&
        !section.open &&
        !section.classList.contains("hidden")
      );
      if (!pendingSwitchRefresh) section.classList.add("hidden");
      if (list.dataset.recentsKey !== "") {
        list.dataset.recentsKey = "";
        list.replaceChildren();
      }
      return;
    }
    section.classList.remove("hidden");
    const recentsKey = JSON.stringify([
      i18n?.getLang() || "",
      projectId || "",
      items.map((t) => [t.id, t.project_id, t.project_name, t.role, t.is_default, t.title, threadIndicatorStatus(t), t.unread_count, t.workspace_mode, t.branch_name]),
    ]);
    if (list.dataset.recentsKey === recentsKey) return;
    list.dataset.recentsKey = recentsKey;
    list.innerHTML = items.map((t) => {
      const title = recentThreadTitle(t);
      const isWorktree = t.workspace_mode === "worktree";
      const modeTitle = tr(isWorktree ? "sidebar.modeWorktree" : "sidebar.modeShared");
      const modeIcon = isWorktree ? WORKTREE_SVG : WORKSPACE_SVG;
      const showUnread = t.unread_count > 0 && t.status !== "resolved";
      const fullTooltip = [t.project_name, title, t.branch_name || modeTitle].filter(Boolean).join(" · ");
      return `<button type="button" class="thread-item recent-thread-item" data-project-id="${escHtml(t.project_id)}" data-thread-id="${escHtml(t.id)}" title="${escHtml(fullTooltip)}">
        <span class="thread-row-top">
          ${threadStatusDot(threadIndicatorStatus(t), t.role)}
          <span class="thread-name">${escHtml(title)}</span>
          ${showUnread ? `<span class="unread-badge">${t.unread_count}</span>` : ""}
        </span>
        <span class="thread-row-meta recent-thread-meta">
          <span title="${escHtml(modeTitle)}">${modeIcon}</span>
          <span class="recent-project-tag">${escHtml(t.project_name)}</span>
        </span>
      </button>`;
    }).join("");
  }

  async function openCrossProjectThread(projectId, threadId, { messageId = "" } = {}) {
    if (!projectId || !threadId) return;
    setSidebarOpen(false);
    setProjectSwitcherOpen(false);
    setWorkerThreadsOpen(false);
    if (projectId === state.activeProjectId && state.threads.some((t) => t.id === threadId)) {
      const target = state.threads.find((t) => t.id === threadId);
      await selectThread(threadId, {
        question: !messageId && needsUserInput(target),
        messageId,
        pushHistory: true,
      });
      return;
    }
    await loadProject(projectId, true, { threadId, messageId, pushHistory: true });
  }

  function getActiveThread(pane = focusedPane()) {
    return state.threads.find((t) => t.id === pane.activeThreadId) || null;
  }

export {
  partitionWorkerThreads, revealOpenSidebarThread, renderSidebarThreads, scheduleRecentThreadsRefresh,
  refreshRecentThreads, recentThreadTitle, renderRecentThreads, openCrossProjectThread, getActiveThread,
};
