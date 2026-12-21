import {
  state, i18n, tr, CHECK_SVG, REOPEN_SVG, CLOSE_SVG, conversationPanes, paneForThread, hasSplitView,
  isPaneVisible,
} from "./state.js";
import {
  threadIndicatorStatus, syncThreadStatusDot, needsUserInput, displayThreadTitle, syncWorkerBadges,
} from "./thread-status.js";
import { toast } from "./markdown.js";
import { apiJson } from "./format.js";
import { refreshDispatchPlanPopover } from "./dispatch.js";
import { captureConversationPosition, restoreConversationPosition } from "./timeline.js";
import { loadProject } from "./data.js";
import { jumpToThread, closeWorkerConversation, forgetThread } from "./navigation.js";
import { openThreadTitleForm, resolveOrReopenThread } from "./thread-modals.js";
import { setSidebarOpen } from "./shell.js";
import { preview } from "./boot.js";


  const sidebarWorkerRows = new Map();
  const sidebarWorkerActivity = new Map();
  const pendingWorkerPreviews = new Set();
  const collapsedWorkerPlans = new Set();
  let workerPreviewTimer = null;

  function updateWorkerPreview(thread) {
    const row = sidebarWorkerRows.get(thread.id);
    if (!row) return;
    const activity = sidebarWorkerActivity.get(thread.id) || thread;
    const text = activity.current_tool
      ? tr("sidebar.workerUsingTool", { name: activity.current_tool })
      : activity.live_preview || "";
    const preview = row.querySelector(".thread-activity");
    preview.textContent = text;
    preview.title = text;
    preview.classList.toggle("hidden", !text);
    row.querySelector(".thread-details").classList.toggle("hidden", Boolean(text));
  }

  function scheduleWorkerPreview({ thread_id: threadId, worker_activity: activity }) {
    if (!activity) return;
    sidebarWorkerActivity.set(threadId, activity);
    pendingWorkerPreviews.add(threadId);
    if (workerPreviewTimer !== null) return;
    workerPreviewTimer = setTimeout(() => {
      workerPreviewTimer = null;
      for (const thread of state.threads) {
        if (pendingWorkerPreviews.has(thread.id)) {
          updateWorkerPreview(thread);
          refreshDispatchPlanPopover(thread.id);
        }
      }
      pendingWorkerPreviews.clear();
    }, 250);
  }

  function workerPlanProgress(thread) {
    const steps = thread?.role === "worker" ? thread.plan?.steps : null;
    if (!steps?.length) return null;
    const active = steps.findIndex((step) => step.status === "in_progress");
    const done = steps.filter((step) => step.status === "done").length;
    const total = steps.length;
    const label = active >= 0
      ? tr("workerPlan.current", { position: active + 1, total, title: steps[active].title })
      : tr("workerPlan.completed", { done, total });
    return { steps, active, done, total, label };
  }

  function workerPlanStepIcon(status) {
    if (status === "done") {
      return `<svg class="ico worker-plan-step-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M3.2 8.4 6.4 11.4 12.8 4.6"/></svg>`;
    }
    if (status === "in_progress") {
      return `<svg class="ico worker-plan-step-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="5.2"/><circle cx="8" cy="8" r="2" fill="currentColor" stroke="none"/></svg>`;
    }
    if (status === "blocked") {
      return `<svg class="ico worker-plan-step-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="5.5"/><path d="M8 5.3v3.1M8 10.7h.01"/></svg>`;
    }
    if (status === "skipped") {
      return `<svg class="ico worker-plan-step-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M4.5 8h7"/></svg>`;
    }
    return `<svg class="ico worker-plan-step-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="5"/></svg>`;
  }

  function buildWorkerPlanStepEl(step, isActive, statusLabelText) {
    const li = document.createElement("li");
    li.className = "worker-plan-step";
    li.dataset.planStepId = step.id;
    li.dataset.status = step.status;
    if (isActive) li.setAttribute("aria-current", "step");
    li.innerHTML = `${workerPlanStepIcon(step.status)}<div class="worker-plan-step-title" dir="auto"></div><span class="worker-plan-step-status"></span>`;
    const titleEl = li.querySelector(".worker-plan-step-title");
    if (titleEl) titleEl.textContent = step.title || "";
    const statusEl = li.querySelector(".worker-plan-step-status");
    if (statusEl) statusEl.textContent = statusLabelText;
    if (step.note) {
      const noteEl = document.createElement("div");
      noteEl.className = "worker-plan-note";
      noteEl.setAttribute("dir", "auto");
      noteEl.textContent = step.note;
      li.appendChild(noteEl);
    }
    return li;
  }

  function syncWorkerPlanStepEl(li, step, isActive, statusLabelText) {
    const prevStatus = li.dataset.status;
    if (prevStatus !== step.status) {
      li.dataset.status = step.status;
      const oldIcon = li.querySelector(".worker-plan-step-icon");
      if (oldIcon) {
        const tmp = document.createElement("span");
        tmp.innerHTML = workerPlanStepIcon(step.status);
        const nextIcon = tmp.firstElementChild;
        if (nextIcon) {
          if (typeof oldIcon.replaceWith === "function") oldIcon.replaceWith(nextIcon);
          else {
            li.insertBefore(nextIcon, oldIcon);
            oldIcon.remove?.();
          }
        }
      }
    }
    if (isActive) li.setAttribute("aria-current", "step");
    else li.removeAttribute("aria-current");
    const titleEl = li.querySelector(".worker-plan-step-title");
    const nextTitle = step.title || "";
    if (titleEl && titleEl.textContent !== nextTitle) titleEl.textContent = nextTitle;
    const statusEl = li.querySelector(".worker-plan-step-status");
    if (statusEl && statusEl.textContent !== statusLabelText) statusEl.textContent = statusLabelText;
    const existingNote = li.querySelector(".worker-plan-note");
    if (step.note) {
      if (existingNote) {
        if (existingNote.textContent !== step.note) existingNote.textContent = step.note;
      } else {
        const noteEl = document.createElement("div");
        noteEl.className = "worker-plan-note";
        noteEl.setAttribute("dir", "auto");
        noteEl.textContent = step.note;
        li.appendChild(noteEl);
      }
    } else if (existingNote) {
      existingNote.remove?.();
    }
    return li;
  }

  function renderWorkerPlan(pane, thread) {
    const disclosure = pane.el("worker-plan");
    if (!disclosure) return;
    const plan = workerPlanProgress(thread);
    const threadId = thread?.id || "";
    if (disclosure.dataset.threadId !== threadId) {
      disclosure.dataset.threadId = threadId;
      disclosure.open = !collapsedWorkerPlans.has(threadId);
      delete disclosure.dataset.planKey;
    }
    disclosure.classList.toggle("hidden", !plan);
    const stepsList = pane.el("worker-plan-steps");
    if (!plan) {
      delete disclosure.dataset.planKey;
      stepsList.replaceChildren();
      return;
    }
    const planKey = JSON.stringify([i18n?.getLang(), plan.active, plan.done, plan.total, plan.steps]);
    if (disclosure.dataset.planKey === planKey) return;
    disclosure.dataset.planKey = planKey;

    const count = pane.el("worker-plan-count");
    count.textContent = `${plan.done}/${plan.total}`;
    count.title = tr("workerPlan.completed", plan);
    pane.el("worker-plan-progress").style.width = `${plan.done / plan.total * 100}%`;
    const current = pane.el("worker-plan-current");
    current.textContent = plan.active >= 0 ? plan.label : "";
    current.title = current.textContent;
    const statuses = {
      done: tr("workerPlan.done"),
      in_progress: tr("workerPlan.inProgress"),
      pending: tr("workerPlan.pending"),
      skipped: tr("workerPlan.skipped"),
      blocked: tr("workerPlan.blocked"),
    };
    const existingById = new Map();
    for (const child of Array.from(stepsList.children || [])) {
      const sid = child.dataset?.planStepId;
      if (sid && !existingById.has(sid)) existingById.set(sid, child);
    }
    const desired = plan.steps.map((step, index) => {
      const isActive = index === plan.active;
      const statusText = statuses[step.status] || "";
      const reused = step.id ? existingById.get(step.id) : null;
      if (reused) {
        existingById.delete(step.id);
        return syncWorkerPlanStepEl(reused, step, isActive, statusText);
      }
      return buildWorkerPlanStepEl(step, isActive, statusText);
    });
    const desiredSet = new Set(desired);
    for (const child of Array.from(stepsList.children || [])) {
      if (!desiredSet.has(child)) child.remove?.();
    }
    for (let i = 0; i < desired.length; i++) {
      const node = desired[i];
      if (stepsList.children[i] !== node) stepsList.insertBefore(node, stepsList.children[i] || null);
    }
  }

  function refreshWorkerPlan(pane, thread) {
    const box = pane.el("messages-container");
    const position = captureConversationPosition(pane, box);
    renderWorkerPlan(pane, thread);
    restoreConversationPosition(pane, box, position);
  }

  const threadItemRefs = new WeakMap();

  function createThreadItem(t, showWorkerActivity = false, ownerTitle = "") {
    const el = document.createElement("div");
    el.dataset.threadId = t.id;

    const top = document.createElement("div");
    top.className = "thread-row-top";
    const dot = document.createElement("span");
    dot.setAttribute("role", "img");
    const titleEl = document.createElement(needsUserInput(t) ? "button" : "span");
    if (titleEl.tagName === "BUTTON") {
      titleEl.type = "button";
      titleEl.className = "thread-name attention-thread-link";
    } else {
      titleEl.className = "thread-name";
    }
    top.append(dot, titleEl);

    const meta = document.createElement("div");
    meta.className = "thread-row-meta";
    const details = document.createElement("span");
    details.className = "thread-details";
    const modelTag = document.createElement("span");
    modelTag.className = "thread-model-tag";
    details.appendChild(modelTag);
    meta.appendChild(details);

    el.append(top, meta);

    const refs = {
      thread: t,
      top,
      dot,
      titleEl,
      unreadBadge: null,
      planChip: null,
      resBtn: null,
      delBtn: null,
      meta,
      details,
      modelTag,
      branchTag: null,
      activityEl: null,
      planTrack: null,
      planFill: null,
    };
    threadItemRefs.set(el, refs);

    el.addEventListener("click", () => {
      const cur = threadItemRefs.get(el)?.thread;
      if (!cur) return;
      setSidebarOpen(false);
      jumpToThread(cur.id, { pushHistory: true });
    });
    if (!t.is_default) {
      el.addEventListener("dblclick", (event) => {
        event.stopPropagation();
        const thread = threadItemRefs.get(el)?.thread;
        if (thread) openThreadTitleForm(thread);
      });
    }
    syncThreadItem(el, t, showWorkerActivity, ownerTitle);
    return el;
  }

  function syncThreadItem(el, t, showWorkerActivity = false, ownerTitle = "") {
    const refs = threadItemRefs.get(el);
    if (!refs) return createThreadItem(t, showWorkerActivity, ownerTitle);
    refs.thread = t;

    const openPane = paneForThread(t.id);
    const isSplitOpen = Boolean(openPane && hasSplitView() && !state.workerMaximized && isPaneVisible(openPane));
    const itemCls = [
      "thread-item",
      t.role === "coordinator" ? "coordinator-item" : "",
      t.status === "resolved" ? "is-resolved" : "",
      t.id === state.activeThreadId ? "active" : "",
      isSplitOpen ? "is-open-thread" : "",
    ].filter(Boolean).join(" ");
    if (el.className !== itemCls) el.className = itemCls;
    if (el.dataset.threadId !== t.id) el.dataset.threadId = t.id;

    // Keep the running orb mounted across refreshes so its animation continues.
    syncThreadStatusDot(refs.dot, threadIndicatorStatus(t), t.role);

    const wantsButton = needsUserInput(t);
    const titleText = displayThreadTitle(t);
    if ((refs.titleEl.tagName === "BUTTON") !== wantsButton) {
      const nextTitle = document.createElement(wantsButton ? "button" : "span");
      if (wantsButton) {
        nextTitle.type = "button";
        nextTitle.className = "thread-name attention-thread-link";
      } else {
        nextTitle.className = "thread-name";
      }
      nextTitle.textContent = titleText;
      refs.titleEl.replaceWith(nextTitle);
      refs.titleEl = nextTitle;
    } else if (refs.titleEl.textContent !== titleText) {
      refs.titleEl.textContent = titleText;
    }

    const showUnread = t.unread_count > 0 && t.status !== "resolved";
    if (showUnread) {
      if (!refs.unreadBadge) {
        refs.unreadBadge = document.createElement("span");
        refs.unreadBadge.className = "unread-badge";
      }
      const unreadText = String(t.unread_count);
      if (refs.unreadBadge.textContent !== unreadText) refs.unreadBadge.textContent = unreadText;
    } else {
      refs.unreadBadge?.remove();
      refs.unreadBadge = null;
    }

    const plan = workerPlanProgress(t);
    if (plan) {
      if (!refs.planChip) {
        refs.planChip = document.createElement("span");
        refs.planChip.className = "worker-progress-chip";
      }
      const chipText = `${plan.active >= 0 ? plan.active + 1 : plan.done}/${plan.total}`;
      if (refs.planChip.textContent !== chipText) refs.planChip.textContent = chipText;
      if (refs.planChip.title !== plan.label) {
        refs.planChip.title = plan.label;
        refs.planChip.setAttribute("aria-label", plan.label);
      }
    } else {
      refs.planChip?.remove();
      refs.planChip = null;
    }

    const isRes = t.status === "resolved";
    const showResolve = !t.is_default && !t.pending_request && !(t.worktree_cleaned && isRes);
    if (showResolve) {
      if (!refs.resBtn) {
        const resBtn = document.createElement("button");
        resBtn.className = "thread-resolve-btn";
        resBtn.addEventListener("click", (e) => {
          const cur = threadItemRefs.get(el)?.thread;
          if (!cur) return;
          e.stopPropagation();
          void resolveOrReopenThread(cur);
        });
        refs.resBtn = resBtn;
      }
      const resMode = isRes ? "reopen" : "resolve";
      if (refs.resBtn.dataset.mode !== resMode) {
        refs.resBtn.dataset.mode = resMode;
        refs.resBtn.innerHTML = isRes ? REOPEN_SVG : CHECK_SVG;
      }
      const resTitle = isRes ? tr("thread.reopenTitle") : tr("thread.resolveTitle");
      if (refs.resBtn.title !== resTitle) refs.resBtn.title = resTitle;
    } else {
      refs.resBtn?.remove();
      refs.resBtn = null;
    }

    if (!t.is_default) {
      if (!refs.delBtn) {
        const del = document.createElement("button");
        del.className = "thread-del-btn";
        del.innerHTML = CLOSE_SVG;
        del.addEventListener("click", async (e) => {
          const cur = threadItemRefs.get(el)?.thread;
          if (!cur) return;
          e.stopPropagation();
          const confirmKey = cur.role === "coordinator" ? "thread.deleteCoordinatorConfirm" : "thread.deleteConfirm";
          if (!confirm(tr(confirmKey, { title: cur.title }))) return;
          try {
            await apiJson(`/api/threads/${cur.id}`, { method: "DELETE" });
            const pane = paneForThread(cur.id);
            forgetThread(cur.id);
            if (pane === conversationPanes.worker) closeWorkerConversation({ navigate: true });
            await loadProject(state.activeProjectId, false);
            toast(tr("thread.deletedToast", { title: cur.title }));
          } catch (err) {
            toast(tr("thread.deleteFailedToast", { msg: err.message }));
          }
        });
        refs.delBtn = del;
      }
      const delTitle = tr(t.role === "coordinator" ? "thread.deleteCoordinator" : "thread.deleteTitle");
      if (refs.delBtn.title !== delTitle) {
        refs.delBtn.title = delTitle;
        refs.delBtn.setAttribute("aria-label", delTitle);
      }
    } else {
      refs.delBtn?.remove();
      refs.delBtn = null;
    }

    const orderedTop = [refs.dot, refs.titleEl, refs.unreadBadge, refs.planChip, refs.resBtn, refs.delBtn].filter(Boolean);
    for (let i = 0; i < orderedTop.length; i++) {
      if (refs.top.children[i] !== orderedTop[i]) refs.top.insertBefore(orderedTop[i], refs.top.children[i] || null);
    }
    while (refs.top.children.length > orderedTop.length) refs.top.lastElementChild.remove();

    const modelText = [ownerTitle, t.driver, t.model].filter(Boolean).join(" · ");
    if (refs.modelTag.textContent !== modelText) refs.modelTag.textContent = modelText;
    syncWorkerBadges(refs.modelTag, t);
    if (t.branch_name) {
      if (!refs.branchTag) {
        refs.branchTag = document.createElement("span");
        refs.branchTag.className = "thread-branch-tag";
        refs.details.appendChild(refs.branchTag);
      }
      if (refs.branchTag.textContent !== t.branch_name) {
        refs.branchTag.textContent = t.branch_name;
        refs.branchTag.title = t.branch_name;
      }
    } else if (refs.branchTag) {
      refs.branchTag.remove();
      refs.branchTag = null;
    }

    if (showWorkerActivity) {
      if (!refs.activityEl) {
        refs.activityEl = document.createElement("span");
        refs.activityEl.className = "thread-activity hidden";
        refs.meta.appendChild(refs.activityEl);
      }
      sidebarWorkerRows.set(t.id, refs.meta);
      updateWorkerPreview(t);
    } else {
      if (refs.activityEl) {
        refs.activityEl.remove();
        refs.activityEl = null;
      }
      refs.details.classList.remove("hidden");
    }

    if (plan) {
      if (!refs.planTrack) {
        refs.planTrack = document.createElement("div");
        refs.planTrack.className = "worker-progress-track";
        refs.planTrack.setAttribute("aria-hidden", "true");
        refs.planFill = document.createElement("div");
        refs.planTrack.append(refs.planFill);
        el.append(refs.planTrack);
      }
      const nextWidth = `${plan.done / plan.total * 100}%`;
      if (refs.planFill.style.width !== nextWidth) refs.planFill.style.width = nextWidth;
    } else if (refs.planTrack) {
      refs.planTrack.remove();
      refs.planTrack = null;
      refs.planFill = null;
    }

    return el;
  }

  function renderThreadItem(t, showWorkerActivity = false) {
    return createThreadItem(t, showWorkerActivity);
  }

export {
  sidebarWorkerRows, sidebarWorkerActivity, collapsedWorkerPlans, scheduleWorkerPreview, workerPlanProgress,
  renderWorkerPlan, refreshWorkerPlan, createThreadItem, syncThreadItem, renderThreadItem,
};
