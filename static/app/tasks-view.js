import { renderModeAttention } from "./chat-mode.js";
import { state, $, escHtml, tr, WORK_ORB_SVG } from "./state.js";
import { apiJson, formatRelativeTime } from "./format.js";
import { toast } from "./markdown.js";
import { openModal, closeModal } from "./modals.js";
import {
  projectColorAttrs, projectColorDotHtml, resolveDisplayProjectColor, readStoredProjectColors,
  openAttentionThread, setProjectSwitcherOpen,
} from "./projects.js";
import { openCrossProjectThread } from "./sidebar-threads.js";
import { loadProject } from "./data.js";
import { setSidebarOpen } from "./shell.js";
import { renderSidebarExpandAttention } from "./sidebar-collapse.js";
import { buildApprovalCard } from "./approvals.js";


  const TASKS_KIND_KEYS = {
    guardrail: "guard.title",
    authorization: "tasks.kind.authorization",
    clarification: "tasks.kind.clarification",
    dependency: "tasks.kind.dependency",
    review: "tasks.kind.review",
  };
  const TASKS_RISK_KEYS = {
    low: "approval.low",
    medium: "approval.medium",
    high: "approval.high",
  };
  const TASKS_SCOPE_KEYS = {
    once: "approval.once",
    thread: "approval.thread",
    project_rule: "approval.projectRule",
    project_policy: "approval.projectPolicy",
  };
  const TASKS_STATUS_KEYS = {
    done: "tasks.status.done",
    error: "tasks.status.error",
    interrupted: "tasks.status.interrupted",
  };

  const TASKS_ARROW_SVG = `<svg class="ico tasks-open-ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M5 12h14m-6-6 6 6-6 6"/></svg>`;
  const TASKS_DONE_SVG = `<svg class="ico tasks-recent-ico is-done" viewBox="0 0 24 24" aria-hidden="true"><circle cx="12" cy="12" r="9"/><path d="m8.5 12.2 2.3 2.3 4.7-4.8"/></svg>`;
  const TASKS_ERROR_SVG = `<svg class="ico tasks-recent-ico is-error" viewBox="0 0 24 24" aria-hidden="true"><circle cx="12" cy="12" r="9"/><path d="M12 8v4.5M12 16h.01"/></svg>`;
  const TASKS_INTERRUPTED_SVG = `<svg class="ico tasks-recent-ico is-interrupted" viewBox="0 0 24 24" aria-hidden="true"><circle cx="12" cy="12" r="9"/><path d="M9.5 9.5v5M14.5 9.5v5"/></svg>`;

  const TASKS_REFRESH_DEBOUNCE_MS = 250;
  const TASKS_REFRESH_MAX_WAIT_MS = 1000;

  const tasksViewState = {
    data: null,
    loading: false,
    error: "",
    requestSeq: 0,
    abortController: null,
    refreshTimer: null,
    refreshMaxTimer: null,
    returnFocus: null,
    recentUserChoice: null,
  };

  function isTasksViewOpen() {
    const modal = $("modal-tasks");
    return Boolean(modal && !modal.classList.contains("hidden"));
  }

  function tasksProjectDisplayName(projectId, projectName) {
    if (state.svp?.project_id && projectId === state.svp.project_id) {
      return tr("sidebar.svp");
    }
    return projectName || "";
  }

  function tasksThreadDisplayTitle(item) {
    if (item.thread_is_default && item.thread_title === "Coordinator") {
      return tr("sidebar.coordinator");
    }
    return item.thread_title || tr("msg.workerFallbackTitle");
  }

  function tasksProjectColor(item, storedColors) {
    const project = state.projects.find((p) => p.id === item.project_id)
      || { id: item.project_id, theme_color: item.project_theme_color || "" };
    return resolveDisplayProjectColor(project, storedColors, "stone");
  }

  function tasksProjectBadgeHtml(item, color) {
    const label = tasksProjectDisplayName(item.project_id, item.project_name);
    return `<span class="tasks-project-badge">${projectColorDotHtml(color)}<span class="tasks-project-name" dir="auto">${escHtml(label)}</span></span>`;
  }

  function tasksTimeHtml(iso) {
    if (!iso) return "";
    const text = formatRelativeTime(iso);
    if (!text) return "";
    return `<time class="tasks-time msg-rel-time" datetime="${escHtml(iso)}" data-iso="${escHtml(iso)}">${escHtml(text)}</time>`;
  }

  function computeSidebarTasksCounts() {
    let needsYou = 0;
    let running = 0;
    for (const project of state.projects || []) {
      needsYou += Math.max(0, Number(project.needs_input_count) || 0);
      running += Math.max(0, Number(project.running_count) || 0);
    }
    return { needsYou, running };
  }

  function renderTasksSidebarBadges() {
    const btn = $("btn-sidebar-tasks");
    const badges = $("sidebar-tasks-badges");
    const kbd = $("sidebar-tasks-kbd");
    if (!btn || !badges) return;
    btn.disabled = !(state.projects && state.projects.length);
    const { needsYou, running } = computeSidebarTasksCounts();
    btn.classList.toggle("has-attention", needsYou > 0);
    renderSidebarExpandAttention(needsYou);
    if (state.appMode === "chat") renderModeAttention(needsYou);
    const parts = [];
    if (needsYou > 0) {
      const label = escHtml(tr("attention.count", { n: needsYou }));
      parts.push(`<span class="attention-pill sidebar-tasks-attention" aria-label="${label}" title="${label}">${needsYou}</span>`);
    }
    if (running > 0) {
      const label = escHtml(tr("tasks.runningBadge", { n: running }));
      parts.push(`<span class="sidebar-tasks-running" aria-label="${label}" title="${label}"><span class="sidebar-tasks-running-dot status-dot running" aria-hidden="true">${WORK_ORB_SVG}</span>${running}</span>`);
    }
    const html = parts.join("");
    if (badges.innerHTML !== html) badges.innerHTML = html;
    const hasCounts = parts.length > 0;
    badges.classList.toggle("hidden", !hasCounts);
    if (kbd) kbd.classList.toggle("hidden", hasCounts);
  }

  function renderNeedsYouCard(item, storedColors, insideApproval = false) {
    const color = tasksProjectColor(item, storedColors);
    const guardActions = item.kind === "guardrail" && state.approvalDecisions;
    const itemAttrs = `role="listitem" ${projectColorAttrs(color)}`;
    const approval = item.approval || null;
    const kindKey = TASKS_KIND_KEYS[item.kind] || "tasks.kind.clarification";
    const kindLabel = tr(kindKey);
    const threadTitle = tasksThreadDisplayTitle(item);
    const roleChip = item.thread_role === "coordinator" && !item.thread_is_default
      ? `<span class="tasks-role-pill is-coordinator">${escHtml(tr("tasks.roleCoordinator"))}</span>`
      : "";
    const riskPill = approval?.risk
      ? `<span class="approval-risk" data-risk="${escHtml(approval.risk)}">${escHtml(tr(TASKS_RISK_KEYS[approval.risk] || "approval.low"))}</span>`
      : "";
    const scopePill = approval?.scope
      ? `<span class="approval-scope-pill">${escHtml(tr(TASKS_SCOPE_KEYS[approval.scope] || "approval.once"))}</span>`
      : "";

    let detailHtml = "";
    if (item.kind === "guardrail") {
      detailHtml = `<p class="tasks-item-question">${escHtml(tr(`guard.trip.${item.action}`))}</p>`;
    } else if (approval) {
      const altHtml = approval.alternative
        ? `<p class="tasks-approval-alt" dir="auto">${escHtml(approval.alternative)}</p>`
        : "";
      detailHtml = `
        <div class="tasks-approval-summary">
          <span class="tasks-approval-action" dir="auto">${escHtml(approval.action || item.question)}</span>
          ${approval.target ? `<code class="tasks-target-code" dir="auto">${escHtml(approval.target)}</code>` : ""}
        </div>
        ${altHtml}`;
    } else {
      detailHtml = `<p class="tasks-item-question" dir="auto">${escHtml(item.question || "")}</p>`;
    }

    const riskAttr = approval?.risk ? ` data-risk="${escHtml(approval.risk)}"` : "";
    const card = `<button type="button" class="tasks-item tasks-item-attention" ${insideApproval || guardActions ? "" : itemAttrs}
      data-tasks-section="needs_you"
      data-project-id="${escHtml(item.project_id)}"
      data-thread-id="${escHtml(item.thread_id)}"
      data-request-id="${escHtml(item.request_id)}"
      data-kind="${escHtml(item.kind)}"${riskAttr}>
      <div class="tasks-item-main">
        <div class="tasks-item-meta">
          ${tasksProjectBadgeHtml(item, color)}
          <span class="tasks-kind-pill" data-kind="${escHtml(item.kind)}">${escHtml(kindLabel)}</span>
          ${riskPill}
          ${scopePill}
          ${tasksTimeHtml(item.created_at)}
        </div>
        <div class="tasks-item-title-row">
          <span class="tasks-thread-title" dir="auto">${escHtml(threadTitle)}</span>
          ${roleChip}
        </div>
        ${detailHtml}
      </div>
      <span class="tasks-open-cta"><span>${escHtml(tr("tasks.openAndReview"))}</span>${TASKS_ARROW_SVG}</span>
    </button>`;
    if (guardActions) {
      return `<div class="tasks-approval" ${itemAttrs}>${card}
        <button class="btn btn-sm" data-guard-resume="${escHtml(item.request_id)}"
          data-thread-id="${escHtml(item.thread_id)}">${escHtml(tr("guard.resume"))}</button></div>`;
    }
    // The full approval controls are siblings of the navigation button.
    return insideApproval ? `<div class="tasks-approval" ${itemAttrs}>${card}</div>` : card;
  }

  function renderRunningCard(item, storedColors) {
    const color = tasksProjectColor(item, storedColors);
    const threadTitle = tasksThreadDisplayTitle(item);
    const isCoord = item.thread_role === "coordinator";
    const roleLabel = tr(isCoord ? "tasks.roleCoordinator" : "tasks.roleWorker");
    const runtimeText = [item.driver, item.model].filter(Boolean).join(" · ");
    const progress = item.plan_progress && item.plan_progress.total > 0 ? item.plan_progress : null;
    let progressHtml = "";
    if (progress) {
      const pct = Math.max(0, Math.min(100, Math.round((progress.done / progress.total) * 100)));
      const label = progress.current_step
        ? tr("tasks.planProgressStep", { done: progress.done, total: progress.total, step: progress.current_step })
        : tr("tasks.planProgress", { done: progress.done, total: progress.total });
      progressHtml = `
        <div class="tasks-plan-row">
          <span class="tasks-plan-track" aria-hidden="true"><span style="width:${pct}%"></span></span>
          <span class="tasks-plan-label" dir="auto">${escHtml(label)}</span>
        </div>`;
    }
    const activityText = item.current_tool
      ? tr("sidebar.workerUsingTool", { name: item.current_tool })
      : (item.live_preview || "");
    const activityHtml = activityText
      ? `<p class="tasks-activity-line" dir="auto">${escHtml(activityText)}</p>`
      : "";

    return `<button type="button" class="tasks-item tasks-item-running" role="listitem" ${projectColorAttrs(color)}
      data-tasks-section="running"
      data-project-id="${escHtml(item.project_id)}"
      data-thread-id="${escHtml(item.thread_id)}">
      <div class="tasks-item-main">
        <div class="tasks-item-meta">
          ${tasksProjectBadgeHtml(item, color)}
          <span class="tasks-role-pill${isCoord ? " is-coordinator" : ""}">${escHtml(roleLabel)}</span>
          ${runtimeText ? `<span class="tasks-runtime-tag">${escHtml(runtimeText)}</span>` : ""}
          ${tasksTimeHtml(item.updated_at)}
        </div>
        <div class="tasks-item-title-row">
          <span class="tasks-running-dot status-dot running" aria-hidden="true">${WORK_ORB_SVG}</span>
          <span class="tasks-thread-title" dir="auto">${escHtml(threadTitle)}</span>
        </div>
        ${progressHtml}
        ${activityHtml}
      </div>
      <span class="tasks-open-cta is-subtle"><span>${escHtml(tr("tasks.openThread"))}</span>${TASKS_ARROW_SVG}</span>
    </button>`;
  }

  function renderRecentDoneCard(item, storedColors) {
    const color = tasksProjectColor(item, storedColors);
    const status = item.status || "done";
    const icon = status === "error"
      ? TASKS_ERROR_SVG
      : (status === "interrupted" ? TASKS_INTERRUPTED_SVG : TASKS_DONE_SVG);
    const statusLabelText = tr(TASKS_STATUS_KEYS[status] || "tasks.status.done");
    const summaryHtml = item.last_summary
      ? `<p class="tasks-recent-summary-text" dir="auto">${escHtml(item.last_summary)}</p>`
      : "";

    return `<button type="button" class="tasks-item tasks-item-recent" role="listitem" ${projectColorAttrs(color)}
      data-tasks-section="recent_done"
      data-project-id="${escHtml(item.project_id)}"
      data-thread-id="${escHtml(item.thread_id)}"
      data-status="${escHtml(status)}">
      <div class="tasks-item-main">
        <div class="tasks-item-meta">
          ${tasksProjectBadgeHtml(item, color)}
          <span class="tasks-status-pill" data-status="${escHtml(status)}">${escHtml(statusLabelText)}</span>
          ${tasksTimeHtml(item.updated_at)}
        </div>
        <div class="tasks-item-title-row">
          ${icon}
          <span class="tasks-thread-title" dir="auto">${escHtml(tasksThreadDisplayTitle(item))}</span>
        </div>
        ${summaryHtml}
      </div>
    </button>`;
  }

  function renderProjectTasks(tasks) {
    const section = $("project-tasks");
    const list = $("project-tasks-list");
    if (!list || !section) return;
    section.classList.toggle("hidden", !tasks.length);
    const expanded = new Set(Array.from(list.querySelectorAll("details[open]"), el => el.dataset.id));
    const names = new Map(tasks.map(t => [t.id, t.title]));
    const label = key => tr(`pipeline.${key}`);
    const text = (parent, tag, value) => {
      const el = document.createElement(tag);
      el.textContent = value;
      el.dir = "auto";
      parent.append(el);
      return el;
    };
    list.replaceChildren(...tasks.map(t => {
      const row = document.createElement("article");
      row.className = "pipeline-task";
      text(row, "strong", t.title);
      text(row, "span", [label(t.state), t.stage && t.stage !== t.state && label(t.stage)].filter(Boolean).join(" · "));
      if (t.requires?.length) text(row, "p", label("dependencies") + " · " + t.requires.map(id =>
        (t.pending?.includes(id) ? "○ " : "✓ ") + (names.get(id) || id)).join(", "));
      if (t.blocked_reason) text(row, "p", t.blocked_reason);
      if (t.attempts?.length) {
        const details = text(row, "details", "");
        details.dataset.id = t.id;
        details.open = expanded.has(t.id);
        text(details, "summary", label("history") + " (" + t.attempts.length + ")");
        for (const a of t.attempts) {
          text(details, "p", [label(a.stage), label(a.state), a.head_sha?.slice(0, 10)].filter(Boolean).join(" · "));
          const result = a.result || {};
          if (result.summary) text(details, "small", result.summary);
          if (result.findings?.length) text(details, "strong", label("findings"));
          for (const f of result.findings || []) text(details, "p", f.path + ":" + f.line + " · " + f.summary);
          if (result.status) text(details, "p", [label("radar"), label(result.status), ...(result.paths || []), ...(result.peers || [])].join(" · "));
        }
      }
      const actions = text(row, "div", "");
      if (t.worker_thread_id) {
        const open = text(actions, "button", label("open"));
        open.type = "button";
        open.onclick = () => openTasksOverviewItem({ project_id: t.project_id, thread_id: t.worker_thread_id }, "");
      }
      const choices = [];
      if (t.state === "draft") choices.push("start");
      const lastWrite = t.attempts?.findLast(a => a.generation === t.generation && a.stage === t.stage);
      const claimed = lastWrite && (lastWrite.thread_id || lastWrite.message_id || lastWrite.state === "running");
      const writeInterrupted = (t.stage === "implement" && (t.worker_thread_id || claimed)) ||
        (t.stage === "fix" && (claimed || lastWrite?.round <= t.fix_round || t.fix_round >= t.max_fix_rounds));
      if (t.state === "blocked" && !writeInterrupted && t.blocked_reason !== "fix round limit reached") choices.push("resume");
      if (!["cancelled", "done"].includes(t.state)) choices.push("cancel");
      for (const action of choices) {
        const button = text(actions, "button", label(action));
        button.type = "button";
        button.dataset.taskAction = action;
        button.setAttribute("aria-label", label(action) + " · " + t.title);
        button.onclick = async () => {
          button.disabled = true;
          try {
            await apiJson("/api/projects/" + encodeURIComponent(t.project_id) + "/tasks/" + encodeURIComponent(t.id) + "/" + action,
              { method: "POST", body: JSON.stringify({ expected_revision: t.revision }) });
          } catch (err) {
            toast(err.message);
          } finally {
            button.disabled = false;
            await refreshTasksOverview({ silent: true });
          }
        };
      }
      return row;
    }));
  }

  function renderTasksView() {
    const summaryEl = $("tasks-modal-summary");
    const statusEl = $("tasks-status");
    const errorEl = $("tasks-error");
    const errorTextEl = $("tasks-error-text");
    const clearBanner = $("tasks-clear-banner");
    const needsSection = $("tasks-section-needs-you");
    const needsList = $("tasks-needs-you-list");
    const needsCountEl = $("tasks-needs-you-count");
    const runningSection = $("tasks-section-running");
    const runningList = $("tasks-running-list");
    const runningCountEl = $("tasks-running-count");
    const recentSection = $("tasks-section-recent");
    const recentDetails = $("tasks-recent-details");
    const recentList = $("tasks-recent-list");
    const recentCountEl = $("tasks-recent-count");
    const emptyEl = $("tasks-empty");
    if (!summaryEl || !needsList || !runningList || !recentList) return;

    const data = tasksViewState.data;
    const showLoading = tasksViewState.loading && !data;
    statusEl.classList.toggle("hidden", !showLoading);
    statusEl.textContent = showLoading ? tr("tasks.loading") : "";

    const showError = Boolean(tasksViewState.error);
    errorEl.classList.toggle("hidden", !showError);
    errorTextEl.textContent = tasksViewState.error || "";

    const heartbeats = data?.heartbeats || [];
    $("tasks-heartbeats")?.classList.toggle("hidden", !heartbeats.length);
    if ($("tasks-heartbeat-list")) {
      $("tasks-heartbeat-list").innerHTML = heartbeats.map(item =>
        `<p><strong>${escHtml(item.project)} · ${escHtml(item.name)}</strong>
          <small>${escHtml(formatRelativeTime(item.at))}</small><br>${escHtml(item.summary)}</p>`
      ).join("");
    }
    if (!data) {
      summaryEl.replaceChildren();
      clearBanner.classList.add("hidden");
      needsSection.classList.add("hidden");
      runningSection.classList.add("hidden");
      recentSection.classList.add("hidden");
      emptyEl.classList.add("hidden");
      return;
    }

    const projectTasks = data.pipelineProject === state.activeProjectId ? data.pipelines || [] : [];
    renderProjectTasks(projectTasks);
    const needsYou = Array.isArray(data.needs_you) ? data.needs_you : [];
    const running = Array.isArray(data.running) ? data.running : [];
    const recentDone = Array.isArray(data.recent_done) ? data.recent_done : [];
    const counts = data.counts && typeof data.counts === "object" ? data.counts : null;
    const needsYouCount = Math.max(0, Number(counts?.needs_you ?? needsYou.length) || 0);
    const runningCount = Math.max(0, Number(counts?.running ?? running.length) || 0);
    const recentDoneCount = Math.max(0, Number(counts?.recent_done ?? recentDone.length) || 0);
    const storedColors = readStoredProjectColors();

    const summaryChips = [];
    if (needsYouCount > 0) {
      summaryChips.push(`<span class="attention-pill">${escHtml(tr("tasks.needsYouBadge", { n: needsYouCount }))}</span>`);
    }
    if (runningCount > 0) {
      summaryChips.push(`<span class="tasks-summary-running"><span class="sidebar-tasks-running-dot status-dot running" aria-hidden="true">${WORK_ORB_SVG}</span>${escHtml(tr("tasks.runningBadge", { n: runningCount }))}</span>`);
    }
    summaryEl.innerHTML = summaryChips.join("");

    needsSection.classList.toggle("hidden", needsYou.length === 0);
    needsCountEl.textContent = String(needsYouCount);
    needsList.innerHTML = needsYou.map((item) => {
      if (!item.approval?.id || !state.approvalDecisions) return renderNeedsYouCard(item, storedColors);
      // Keep navigation separate from the same full preview and decision
      // controls used in the thread. Never nest actions in a button.
      return renderNeedsYouCard({ ...item, approval: null, question: "" }, storedColors, true);
    }).join("");
    needsYou.forEach((item, index) => {
      if (item.approval?.id && state.approvalDecisions) {
        needsList.children[index].appendChild(buildApprovalCard(item.approval));
      }
    });

    runningSection.classList.toggle("hidden", running.length === 0);
    runningCountEl.textContent = String(runningCount);
    runningList.innerHTML = running.map((item) => renderRunningCard(item, storedColors)).join("");

    recentSection.classList.toggle("hidden", recentDone.length === 0);
    recentCountEl.textContent = String(recentDoneCount);
    recentList.innerHTML = recentDone.map((item) => renderRecentDoneCard(item, storedColors)).join("");
    if (recentDetails && tasksViewState.recentUserChoice === null) {
      recentDetails.open = true;
    }

    const hasActiveOrAttention = needsYou.length > 0 || running.length > 0 || heartbeats.length > 0;
    const isAllEmpty = !hasActiveOrAttention && recentDone.length === 0;
    clearBanner.classList.toggle("hidden", hasActiveOrAttention || isAllEmpty);
    emptyEl.classList.toggle("hidden", !isAllEmpty || projectTasks.length > 0);
  }

  function clearTasksOverviewRefreshTimers() {
    clearTimeout(tasksViewState.refreshTimer);
    tasksViewState.refreshTimer = null;
    clearTimeout(tasksViewState.refreshMaxTimer);
    tasksViewState.refreshMaxTimer = null;
  }

  async function refreshTasksOverview({ silent = false } = {}) {
    clearTasksOverviewRefreshTimers();
    tasksViewState.abortController?.abort();
    const controller = new AbortController();
    tasksViewState.abortController = controller;
    const seq = ++tasksViewState.requestSeq;

    if (!silent) {
      tasksViewState.loading = true;
      tasksViewState.error = "";
      if (isTasksViewOpen()) renderTasksView();
    }
    const refreshBtn = $("btn-tasks-refresh");
    if (refreshBtn) refreshBtn.disabled = true;

    try {
      const project = state.activeProjectId;
      const [data, result] = await Promise.all([
        apiJson("/api/overview/tasks", { signal: controller.signal }),
        project ? apiJson("/api/projects/" + encodeURIComponent(project) + "/tasks", { signal: controller.signal }).catch(() => null) : null,
      ]);
      data.pipelines = result?.tasks || [];
      data.pipelineProject = project;
      if (seq !== tasksViewState.requestSeq) return;
      tasksViewState.data = data;
      tasksViewState.loading = false;
      tasksViewState.error = "";
      if (isTasksViewOpen()) renderTasksView();
    } catch (err) {
      if (controller.signal.aborted || seq !== tasksViewState.requestSeq) return;
      tasksViewState.loading = false;
      tasksViewState.error = tr("tasks.loadFailed", { msg: err.message });
      if (isTasksViewOpen()) renderTasksView();
    } finally {
      if (tasksViewState.abortController === controller) {
        tasksViewState.abortController = null;
      }
      if (refreshBtn && seq === tasksViewState.requestSeq) refreshBtn.disabled = false;
    }
  }

  function scheduleTasksOverviewRefresh(delayMs = TASKS_REFRESH_DEBOUNCE_MS) {
    if (!isTasksViewOpen()) return;
    const flush = () => {
      clearTasksOverviewRefreshTimers();
      if (!isTasksViewOpen()) return;
      void refreshTasksOverview({ silent: Boolean(tasksViewState.data) });
    };
    clearTimeout(tasksViewState.refreshTimer);
    tasksViewState.refreshTimer = setTimeout(flush, delayMs);
    if (!tasksViewState.refreshMaxTimer) {
      tasksViewState.refreshMaxTimer = setTimeout(flush, TASKS_REFRESH_MAX_WAIT_MS);
    }
  }

  function openTasksView({ returnFocus = null } = {}) {
    if (!(state.projects && state.projects.length)) return;
    setProjectSwitcherOpen(false);
    tasksViewState.returnFocus = returnFocus || document.activeElement;
    openModal("modal-tasks");
    renderTasksView();
    void refreshTasksOverview({ silent: Boolean(tasksViewState.data) });
    const closeBtn = $("modal-tasks")?.querySelector(".modal-close");
    closeBtn?.focus({ preventScroll: true });
  }

  function toggleTasksView() {
    if (isTasksViewOpen()) {
      closeModal("modal-tasks");
      return;
    }
    openTasksView();
  }

  function onCloseTasksModal(options = {}) {
    clearTasksOverviewRefreshTimers();
    tasksViewState.abortController?.abort();
    tasksViewState.abortController = null;
    const returnFocus = tasksViewState.returnFocus;
    tasksViewState.returnFocus = null;
    if (options.restoreFocus !== false) {
      const target = returnFocus?.isConnected && returnFocus.checkVisibility?.()
        ? returnFocus
        : $("btn-sidebar-tasks");
      target?.focus({ preventScroll: true });
    }
  }

  async function openTasksOverviewItem(item, section) {
    if (!item?.project_id || !item?.thread_id) return;
    closeModal("modal-tasks", { restoreFocus: false });
    setSidebarOpen(false);
    try {
      if (section === "needs_you") {
        if (item.project_id === state.activeProjectId && !state.threads.some((t) => t.id === item.thread_id)) {
          await loadProject(item.project_id, true, { threadId: item.thread_id, question: true, pushHistory: true });
        } else {
          await openAttentionThread({ id: item.thread_id, project_id: item.project_id });
        }
        return;
      }
      await openCrossProjectThread(item.project_id, item.thread_id);
    } catch (err) {
      toast(tr("error.failed", { msg: err.message }));
    }
  }

  function renderTasksViewLanguage() {
    renderTasksSidebarBadges();
    if (isTasksViewOpen()) renderTasksView();
  }

  function wireTasksViewEvents() {
    $("btn-sidebar-tasks")?.addEventListener("click", (event) => {
      openTasksView({ returnFocus: event.currentTarget });
    });
    $("btn-tasks-refresh")?.addEventListener("click", () => {
      void refreshTasksOverview({ silent: false });
    });
    $("btn-tasks-retry")?.addEventListener("click", () => {
      void refreshTasksOverview({ silent: false });
    });
    $("tasks-recent-details")?.addEventListener("toggle", (event) => {
      tasksViewState.recentUserChoice = event.target.open;
    });
    $("tasks-modal-body")?.addEventListener("click", async (event) => {
      const resume = event.target.closest("[data-guard-resume]");
      if (resume) {
        resume.disabled = true;
        try {
          await apiJson("/api/threads/" + encodeURIComponent(resume.dataset.threadId) + "/guardrail/resume", {
            method: "POST", body: JSON.stringify({ incident: resume.dataset.guardResume }),
          });
          await refreshTasksOverview({ silent: false });
        } catch (err) {
          toast(tr(err.status === 403 ? "idleCompact.denied" : "guard.blocked"));
        } finally {
          resume.disabled = false;
        }
        return;
      }
      const card = event.target.closest(".tasks-item[data-project-id][data-thread-id]");
      if (!card) return;
      const section = card.dataset.kind === "guardrail" ? "guardrail" : card.dataset.tasksSection || "";
      const projectId = card.dataset.projectId;
      const threadId = card.dataset.threadId;
      void openTasksOverviewItem({ project_id: projectId, thread_id: threadId }, section);
    });
  }

export {
  isTasksViewOpen,
  computeSidebarTasksCounts,
  renderTasksSidebarBadges,
  renderTasksView,
  refreshTasksOverview,
  scheduleTasksOverviewRefresh,
  openTasksView,
  toggleTasksView,
  onCloseTasksModal,
  openTasksOverviewItem,
  renderTasksViewLanguage,
  wireTasksViewEvents,
};
