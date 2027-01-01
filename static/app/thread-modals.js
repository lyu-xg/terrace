import { retainPendingAnchor } from "./choices.js";
import { resetCompareForm } from "./compare.js";
import { populateBridges, refreshBridges, runtimeDrivers, bridgeById } from "./bridges.js";
import { state, $, escHtml, tr, paneForThread, shared, isChatThread } from "./state.js";
import { displayThreadTitle, isThreadRunning } from "./thread-status.js";
import { toast } from "./markdown.js";
import { apiJson } from "./format.js";
import { populateDriverSelect, populateModelSelect, populateEffortSelect } from "./runtime-select.js";
import { getActiveThread } from "./sidebar-threads.js";
import { renderChatHeader } from "./chat-header.js";
import { syncActiveProjectSnapshot } from "./data.js";
import { dismissResolvedThread, selectThread } from "./navigation.js";
import { openModal, closeModal } from "./modals.js";
import { availableRuntime } from "./project-settings.js";
import { isGroupedEffortModel, findCatalogModel, groupedVariantEffort } from "./runtime-picker.js";
import { closeAllHeaderMenus, setSidebarOpen } from "./shell.js";


  async function openNewThreadModal(title = "") {
    if (!state.activeProject) return toast(tr("project.createFirstToast"));
    const projectId = state.activeProjectId;
    let repos = [];
    try {
      const [data] = await Promise.all([apiJson(`/api/projects/${projectId}/repos`), refreshBridges()]);
      repos = data.repos;
    } catch (err) {
      return toast(tr("error.generic", { msg: err.message }));
    }
    if (state.activeProjectId !== projectId) return;
    $("thread-form").dataset.projectId = projectId;
    $("tf-title").value = title;
    $("tf-brief").value = "";
    const picker = $("tf-repo");
    picker.replaceChildren(...repos.map((repo) => {
      const label = repo.is_git ? `${repo.name} · Git` : repo.name;
      const option = new Option(label, repo.id, repo.is_default, repo.is_default);
      option.dataset.git = String(repo.is_git);
      return option;
    }));
    $("tf-repo-field").classList.toggle("hidden", repos.length < 2);
    populateBridges($("tf-bridge"), state.activeProject.default_bridge_id);
    updateThreadRuntime();
    resetCompareForm();
    openModal("modal-thread");
  }

  function updateThreadRuntime() {
    updateThreadRepoMode();
    const id = $("tf-bridge").value;
    $("tf-driver").required = Boolean(id);
    if (id) {
      const drivers = runtimeDrivers({bridge_id: id}).filter(d => d.available);
      const select = $("tf-driver");
      const selected = drivers.find(d => d.id === state.activeProject.worker_driver) || drivers[0];
      select.replaceChildren(...drivers.map(d => new Option(d.label, d.id)));
      if (!selected) select.add(new Option(tr("bridge.noDrivers"), ""));
      select.value = selected?.id || "";
      updateRemoteModels(state.activeProject.worker_model, state.activeProject.worker_effort);
      return;
    }
    const [driver, model] = availableRuntime(state.activeProject.worker_driver, state.activeProject.worker_model);
    const matched = driver ? findCatalogModel(driver, model) : null;
    const savedWorkerEffort = driver === state.activeProject.worker_driver ? (state.activeProject.worker_effort || "") : "";
    const initialEffort = matched && isGroupedEffortModel(matched.model)
      ? groupedVariantEffort(matched, savedWorkerEffort)
      : savedWorkerEffort;
    populateDriverSelect($("tf-driver"), driver);
    if (driver) populateModelSelect($("tf-model"), driver, model, { resolveVariant: true });
    else $("tf-model").replaceChildren();
    populateEffortSelect($("tf-effort"), driver, initialEffort, $("tf-model").value);
  }

  function updateRemoteModels(model, effort) {
    const driver = runtimeDrivers({bridge_id: $("tf-bridge").value}).find(d => d.id === $("tf-driver").value);
    const models = driver?.models || [];
    const efforts = driver?.efforts || [];
    $("tf-model").replaceChildren(...models.map(m => new Option(m.label, m.id)));
    if (models.some(m => m.id === model)) $("tf-model").value = model;
    $("tf-effort-field").classList.toggle("hidden", !efforts.length);
    $("tf-effort").replaceChildren(new Option(tr("runtimePicker.default"), ""),
      ...efforts.map(e => new Option(e, e)));
    if (efforts.includes(effort)) $("tf-effort").value = effort;
  }

  function updateThreadRepoMode() {
    const repo = $("tf-repo").selectedOptions[0];
    const isGit = repo ? repo.dataset.git === "true" : state.activeProjectIsGit;
    const mode = $("tf-mode");
    const bridge = bridgeById($("tf-bridge").value);
    const runner = bridge?.mode === "runner";
    const canShare = !runner || bridge.capabilities?.supports_local_workspace;
    const canCheckout = isGit && !runner;
    const shared = mode.querySelector('[value="shared"]');
    shared.dataset.i18n = runner ? "bridge.workspace" : "thread.modeShared";
    shared.textContent = tr(shared.dataset.i18n);
    shared.disabled = !canShare;
    mode.querySelector('[value="worktree"]').disabled = !canCheckout;
    mode.setCustomValidity(canShare ? "" : tr("bridge.workspaceUnsupported"));
    mode.value = canCheckout ? "worktree" : "shared";
  }

  function openResolveModal(thread, cleanup = false) {
    $("resolve-form").dataset.threadId = thread.id;
    $("resolve-cleanup").checked = cleanup;
    openModal("modal-resolve");
    $("resolve-cleanup").focus();
  }


  function renderResetSessionModal() {
    const thread = state.threads.find((item) => item.id === shared.resetModalState?.threadId);
    const box = $("reset-session-thread");
    if (!thread) {
      box.replaceChildren();
      box.classList.add("hidden");
      return;
    }
    const isCoord = thread.role === "coordinator";
    const roleLabel = tr(isCoord ? "header.roleCoordinator" : "header.roleWorker");
    const title = displayThreadTitle(thread);
    const runtime = thread.driver && thread.model ? `${thread.driver}:${thread.model}` : (thread.driver || "");
    box.classList.remove("hidden");
    box.innerHTML = `<span class="role-badge${isCoord ? "" : " worker"}">${escHtml(roleLabel)}</span>
      <span class="reset-session-thread-title" title="${escHtml(title)}">${escHtml(title)}</span>
      ${runtime ? `<span class="meta-chip reset-session-thread-runtime" title="${escHtml(runtime)}">${escHtml(runtime)}</span>` : ""}`;
  }

  function openResetSessionModal(pane, { returnFocus = null } = {}) {
    const thread = getActiveThread(pane);
    if (!thread || thread.worktree_cleaned) return;
    closeAllHeaderMenus();
    shared.resetModalState = { threadId: thread.id, returnFocus };
    $("reset-session-form").dataset.threadId = thread.id;
    $("btn-reset-session-confirm").disabled = false;
    renderResetSessionModal();
    openModal("modal-reset-session");
    $("btn-reset-session-cancel").focus();
  }

  function openThreadTitleForm(thread = null, editHandle = false) {
    if (!state.activeProjectId) return;
    closeAllHeaderMenus();
    const form = $("thread-title-form");
    form.dataset.projectId = state.activeProjectId;
    form.dataset.threadId = thread?.id || "";
    const heading = $("thread-title-heading");
    form.dataset.field = editHandle ? "handle" : "title";
    heading.dataset.i18n = editHandle ? "thread.editHandle" : thread ? "thread.renameTitle" : "thread.newCoordinator";
    heading.textContent = tr(heading.dataset.i18n);
    const submit = $("thread-title-submit");
    submit.dataset.i18n = editHandle ? "preview.save" : thread ? "thread.rename" : "thread.createBtn";
    submit.textContent = tr(submit.dataset.i18n);
    const input = $("thread-title-input");
    const label = $("thread-title-label");
    label.dataset.i18n = editHandle ? "thread.handleLabel" : "thread.titleLabel";
    label.textContent = tr(label.dataset.i18n);
    $("thread-handle-help").classList.toggle("hidden", !editHandle);
    if (editHandle) input.setAttribute("aria-describedby", "thread-handle-help");
    else input.removeAttribute("aria-describedby");
    input.autocapitalize = editHandle ? "none" : "sentences";
    input.value = (editHandle ? thread?.handle : thread?.title) || "";
    input.defaultValue = input.value;
    $("thread-charter-field").classList.toggle("hidden", !editHandle);
    const charter = $("thread-charter-input");
    charter.disabled = !editHandle;
    charter.value = editHandle ? (thread.charter || "") : "";
    charter.defaultValue = charter.value;
    charter.setCustomValidity("");
    openModal("modal-thread-title");
    input.focus();
    input.select();
  }

  async function submitThreadTitle(event) {
    event.preventDefault();
    const { projectId, threadId, field } = event.currentTarget.dataset;
    const input = $("thread-title-input");
    const value = input.value.trim();
    const submit = $("thread-title-submit");
    if (submit.disabled) return;
    if (!value) {
      input.value = "";
      input.reportValidity();
      return;
    }
    const changes = {};
    if (field !== "handle" || value !== input.defaultValue) changes[field] = value;
    if (field === "handle") {
      const charter = $("thread-charter-input");
      const text = charter.value.trim();
      if (Array.from(text).length > 200) {
        charter.setCustomValidity(tr("thread.charterTooLong"));
        charter.reportValidity();
        return;
      }
      if (text !== charter.defaultValue) changes.charter = text;
    }
    if (!Object.keys(changes).length) { closeModal("modal-thread-title"); return; }
    submit.disabled = true;
    try {
      const path = threadId ? `/api/threads/${threadId}` : `/api/projects/${projectId}/coordinators`;
      const { thread } = await apiJson(path, {
        method: threadId ? "PATCH" : "POST", body: JSON.stringify(changes),
      });
      closeModal("modal-thread-title");
      if (projectId !== state.activeProjectId) return;
      if (threadId) {
        const index = state.threads.findIndex(t => t.id === threadId);
        if (index >= 0 && state.threads[index].updated_at <= thread.updated_at) {
          state.threads[index] = retainPendingAnchor(thread);
          syncActiveProjectSnapshot();
          const pane = paneForThread(threadId);
          if (pane) renderChatHeader(pane);
        }
        toast(tr(field === "handle" ? "thread.handleSaved" : "thread.renamedToast"));
      } else {
        if (!state.threads.some((t) => t.id === thread.id)) state.threads.push(thread);
        setSidebarOpen(false);
        await selectThread(thread.id, { pushHistory: true });
      }
    } catch (err) {
      toast(tr("error.failed", { msg: err.message }));
    } finally {
      submit.disabled = false;
    }
  }

  const pendingForks = new Set();

  function canForkCoordinator(thread, message = null) {
    return Boolean(thread?.role === "coordinator" && thread.status !== "resolved" &&
      (!message || (message.id && message.thread_id === thread.id &&
        message.status !== "streaming" && !message._optimistic)));
  }

  async function forkCoordinator(pane, message = null) {
    const source = getActiveThread(pane);
    if (!canForkCoordinator(source, message) || pendingForks.has(source.id)) return;
    pendingForks.add(source.id);
    try {
      const { thread, copied_messages: count } = await apiJson(`/api/threads/${source.id}/fork`, {
        method: "POST", body: JSON.stringify(message ? { up_to_message_id: message.id } : {}),
      });
      if (thread.project_id !== state.activeProjectId) return;
      if (!state.threads.some(t => t.id === thread.id)) state.threads.push(thread);
      syncActiveProjectSnapshot();
      if (pane.activeThreadId === source.id) {
        setSidebarOpen(false);
        await selectThread(thread.id, { pushHistory: true, keepWorker: false });
      }
      toast(tr("thread.forked", { count }));
    } catch (err) {
      toast(tr("error.failed", { msg: err.message }));
    } finally {
      pendingForks.delete(source.id);
    }
  }

  async function resolveOrReopenThread(thread, cleanup) {
    const reopen = cleanup === undefined && thread.status === "resolved";
    if (!reopen && thread.workspace_mode === "worktree" && !thread.worktree_cleaned && cleanup === undefined) {
      openResolveModal(thread);
      return;
    }
    const opts = { method: "POST" };
    if (cleanup !== undefined) opts.body = JSON.stringify({ cleanup_worktree: cleanup });
    const navigation = state.projectLoadSeq;
    try {
      const { cleanup: outcome } = await apiJson(`/api/threads/${thread.id}/${reopen ? "reopen" : "resolve"}`, opts);
      if (cleanup !== undefined) closeModal("modal-resolve");
      if (outcome?.removed && !outcome.reason) {
        toast(tr("repo.cleaned", { title: thread.title }));
      } else if (outcome?.reason) {
        toast(tr("repo.retained", { title: thread.title, reason: outcome.reason }));
      } else {
        toast(tr(reopen ? "thread.reopenedToast" : "thread.resolvedToast", { title: thread.title }));
      }
      // A cleanup retry on an already resolved thread follows the same rule.
      if (!reopen && !(cleanup && outcome?.reason)) await dismissResolvedThread(thread, navigation);
    } catch (err) {
      toast(tr("error.failed", { msg: err.message }));
    }
  }

export {
  openNewThreadModal, updateThreadRepoMode, updateThreadRuntime, updateRemoteModels, openResolveModal, renderResetSessionModal, openResetSessionModal, openCompactSessionModal, compactSession,
  openThreadTitleForm, submitThreadTitle, canForkCoordinator, forkCoordinator, resolveOrReopenThread,
};

  function openCompactSessionModal(pane) {
    const thread = getActiveThread(pane);
    if (!thread || thread.worktree_cleaned || thread.bridge_id || isThreadRunning(thread)) return toast(tr("compact.unavailable"));
    closeAllHeaderMenus();
    shared.compactModalState = { threadId: thread.id, returnFocus: pane.el("btn-header-more") };
    $("compact-session-thread").textContent = displayThreadTitle(thread);
    $("compact-focus").value = "";
    openModal("modal-compact-session");
    $("compact-focus").focus();
  }

  async function compactSession(thread, focus) {
    if (!thread || thread.worktree_cleaned || thread.bridge_id || isThreadRunning(thread)) {
      toast(tr("compact.unavailable"));
      return false;
    }
    focus = focus.trim();
    if (isChatThread(thread)) {
      try {
        await apiJson(`/api/chats/${thread.id}/compact`, { method: "POST" });
        toast(tr("compact.started"));
        return true;
      } catch (err) {
        toast(tr("error.failed", { msg: err.message }));
        return false;
      }
    }
    if (Array.from(focus).length > 500) {
      toast(tr("compact.long"));
      return false;
    }
    try {
      await apiJson(`/api/threads/${thread.id}/compact`, { method: "POST", body: JSON.stringify({ focus }) });
      toast(tr("compact.started"));
      return true;
    } catch (err) {
      toast(tr("error.failed", { msg: err.message }));
      return false;
    }
  }
