import { state, $, escHtml, tr, conversationPanes, isDiffModalOpen, shared } from "./state.js";
import { layoutConversations } from "./panes.js";
import { toast } from "./markdown.js";
import { writePreference, clearBootSnapshot, scheduleBootSnapshotSave } from "./storage.js";
import { apiJson } from "./format.js";
import {
  populateDriverSelect, populateModelSelect, populateEffortSelect, resolveProjectRuntimeSelection,
} from "./runtime-select.js";
import {
  pendingProjectColors, writeStoredProjectColor, syncProjectColorCacheEntry, applyActiveProjectAccent,
  renderProjectColorPicker, acceptProjectPickerSettings, pendingProjectApprovalModes,
  syncApprovalModeSetting, pendingProjectCoordModes, syncCoordRunningModeSetting, syncProjectPagePinSetting,
  renderProjectPicker, applyBulkProjectsUpdate,
} from "./projects.js";
import { renderSidebarThreads, refreshRecentThreads } from "./sidebar-threads.js";
import { approvalRiskLabels, approvalCategoryLabels, approvalDate } from "./approvals.js";
import { renderChatHeader } from "./chat-header.js";
import { closeProjectPage } from "./project-page.js";
import {
  refreshProjects, clearProjectThreadPreferences, syncActiveProjectSnapshot, loadProject,
} from "./data.js";
import { closeWorkerConversation, forgetThread } from "./navigation.js";
import { openModal, closeModal } from "./modals.js";
import { isGroupedEffortModel, findCatalogModel, groupedVariantEffort, formatRuntimeTriggerLabel } from "./runtime-picker.js";


  let newWorkspaceRequest = null;
  // The project create in flight, and the key the open modal sends with a payload.
  let projectCreateRequest = null;
  let projectCreateAttempt = null;

  function renderWorkspaceSuggestions() {
    const chips = $("workspace-suggestions");
    const suggestions = [
      ...state.recentWorkspaces,
      ...state.workspaceSuggestions.filter((w) => !state.recentWorkspaces.some((recent) => recent.path === w.path)),
    ];
    chips.innerHTML = "";
    for (const w of suggestions.slice(0, 12)) {
      const b = document.createElement("button");
      b.type = "button";
      b.className = "chip";
      b.textContent = w.name;
      b.title = w.path;
      b.addEventListener("click", () => {
        $("pf-workspace").value = w.path;
        if (!$("pf-name").value.trim()) $("pf-name").value = w.name;
      });
      chips.appendChild(b);
    }
  }

  async function refreshWorkspaceSuggestions() {
    try {
      const res = await apiJson("/api/fs/suggest");
      state.workspaceSuggestions = res.workspaces || [];
      state.workspaceRoot = res.default_root || "";
      $("nw-root").textContent = state.workspaceRoot;
      $("nw-root-hint").classList.toggle("hidden", !state.workspaceRoot);
      renderWorkspaceSuggestions();
    } catch (_) {}
  }

  function hasNoInstalledDrivers() {
    return state.catalog.drivers.length > 0 && state.catalog.drivers.every((driver) => driver.available === false);
  }

  function setWorkspaceCreationPending(pending) {
    $("btn-create-workspace").disabled = pending;
    syncProjectSubmit(pending);
  }

  function syncProjectSubmit(workspacePending = Boolean(newWorkspaceRequest)) {
    const submitBtn = $("project-form").querySelector('button[type="submit"]');
    if (!submitBtn) return;
    submitBtn.disabled = workspacePending || Boolean(projectCreateRequest) || hasNoInstalledDrivers();
    if (projectCreateRequest) submitBtn.setAttribute("aria-busy", "true");
    else submitBtn.removeAttribute("aria-busy");
  }

  function resetNewWorkspacePanel() {
    newWorkspaceRequest = null;
    $("new-workspace-panel").classList.add("hidden");
    $("btn-toggle-new-workspace").setAttribute("aria-expanded", "false");
    $("nw-path").value = "";
    $("nw-init-git").checked = true;
    setWorkspaceCreationPending(false);
  }

  function toggleNewWorkspacePanel() {
    if (!$("new-workspace-panel").classList.contains("hidden")) {
      resetNewWorkspacePanel();
      return;
    }
    const input = $("nw-path");
    if (!input.value) {
      input.value = $("pf-name").value.normalize("NFKC").toLowerCase()
        .replace(/[^\p{L}\p{N}]+/gu, "-").replace(/^-|-$/g, "");
    }
    $("new-workspace-panel").classList.remove("hidden");
    $("btn-toggle-new-workspace").setAttribute("aria-expanded", "true");
    input.focus();
    input.select();
  }

  async function createWorkspace() {
    if (newWorkspaceRequest) return;
    const input = $("nw-path");
    const path = input.value.trim();
    if (!path) {
      toast(tr("workspace.pathRequired"));
      input.focus();
      return;
    }

    const currentPath = $("pf-workspace").value;
    setWorkspaceCreationPending(true);
    const request = apiJson("/api/fs/workspaces", {
      method: "POST",
      body: JSON.stringify({ path, init_git: $("nw-init-git").checked }),
    });
    newWorkspaceRequest = request;
    try {
      const { workspace } = await request;
      if (newWorkspaceRequest !== request) return;
      state.recentWorkspaces = [
        workspace,
        ...state.recentWorkspaces.filter((w) => w.path !== workspace.path),
      ].slice(0, 12);
      renderWorkspaceSuggestions();
      void refreshWorkspaceSuggestions();

      if ($("pf-workspace").value === currentPath) {
        $("pf-workspace").value = workspace.path;
        if (!$("pf-name").value.trim()) $("pf-name").value = workspace.name;
      }
      const focusWasInPanel = $("new-workspace-panel").contains(document.activeElement);
      resetNewWorkspacePanel();
      if (focusWasInPanel) $("pf-workspace").focus();
      const key = workspace.created ? "workspace.createdToast" : "workspace.existingToast";
      toast(tr(key, { path: workspace.path }));
    } catch (err) {
      if (newWorkspaceRequest === request) toast(tr("error.generic", { msg: err.message }));
    } finally {
      if (newWorkspaceRequest === request) {
        newWorkspaceRequest = null;
        setWorkspaceCreationPending(false);
      }
    }
  }

  function availableRuntime(defaultDriver, defaultModel) {
    const installed = state.catalog.drivers.filter((driver) => driver.available !== false);
    if (installed.some((driver) => driver.id === defaultDriver)) return [defaultDriver, defaultModel];
    return [installed[0]?.id || "", ""];
  }

  function renderFallbackSettings(prefix, project) {
    const container = $(prefix + "-fallback");
    if (!container) return;
    container.innerHTML = `<p class="workspace-root-hint" data-i18n="quota.help">${escHtml(tr("quota.help"))}</p>`;
    for (const role of ["coordinator", "worker"]) {
      const policy = project?.[role + "_fallback"];
      const section = document.createElement("div");
      section.dataset.fallbackRole = role;
      section.innerHTML = `
        <label class="project-pin-setting">
          <input type="checkbox" id="${prefix}-${role}-fallback-enabled">
          <span data-i18n="quota.${role}">${escHtml(tr(`quota.${role}`))}</span>
        </label>
        <div class="fallback-list"></div>
        <button type="button" class="btn btn-ghost btn-xs" data-i18n="quota.add">${escHtml(tr("quota.add"))}</button>`;
      container.append(section);
      const enabled = section.querySelector("input");
      const list = section.querySelector(".fallback-list");
      const add = section.querySelector("button");
      enabled.checked = policy?.enabled ?? !project;
      enabled.onchange = () => {
        list.hidden = add.hidden = !enabled.checked;
        section.dataset.changed = "1";
      };
      list.hidden = add.hidden = !enabled.checked;
      function addRow(saved) {
        const row = document.createElement("div");
        row.className = "fallback-row";
        row.innerHTML = `<div class="form-row-3">
          <select class="select-input" aria-label="${escHtml(tr("project.workerRuntime"))}"></select>
          <select class="select-input" aria-label="${escHtml(tr("project.workerModel"))}"></select>
          <select class="select-input" aria-label="${escHtml(tr("project.workerEffort"))}"></select>
        </div>
        <button type="button" class="btn btn-ghost btn-xs" data-i18n="quota.up">${escHtml(tr("quota.up"))}</button>
        <button type="button" class="btn btn-ghost btn-xs" data-i18n="quota.remove">${escHtml(tr("quota.remove"))}</button>`;
        list.append(row);
        const [driver, model, effort] = row.querySelectorAll("select");
        const [up, remove] = row.querySelectorAll("button");
        const primary = $(prefix + (role === "worker" ? "-worker-driver" : "-coord-driver")).value;
        const available = state.catalog.drivers.filter(d => d.available !== false);
        populateDriverSelect(driver, saved?.driver || available.find(d => d.id !== primary && d.id !== "pi")?.id || primary);
        function refreshEffort(value) {
          populateEffortSelect(effort, driver.value, value, model.value, { disableWhenEmpty: true });
        }
        function refreshModels(value = "") {
          populateModelSelect(model, driver.value, value, { resolveVariant: true });
          if (![...model.options].some(o => !o.value)) model.prepend(new Option(tr("quota.default"), ""));
          if (!value) model.value = "";
          const found = findCatalogModel(driver.value, value);
          refreshEffort(found && isGroupedEffortModel(found.model)
            ? groupedVariantEffort(found, saved?.effort) : (value ? saved?.effort : ""));
        }
        refreshModels(saved?.model);
        driver.onchange = () => refreshModels();
        model.onchange = () => refreshEffort("");
        row.onchange = () => { section.dataset.changed = "1"; };
        up.onclick = () => {
          if (row.previousElementSibling) list.insertBefore(row, row.previousElementSibling);
          section.dataset.changed = "1";
        };
        remove.onclick = () => { row.remove(); section.dataset.changed = "1"; };
      }
      for (const saved of policy?.runtimes || []) addRow(saved);
      add.onclick = () => { addRow(); section.dataset.changed = "1"; };
      add.disabled = hasNoInstalledDrivers();
    }
  }

  function includeFallbackSettings(payload, prefix) {
    for (const section of $(prefix + "-fallback")?.querySelectorAll("[data-fallback-role]") || []) {
      if (prefix === "pp" && !section.dataset.changed) continue;
      payload[section.dataset.fallbackRole + "_fallback"] = {
        enabled: section.querySelector("input").checked,
        runtimes: [...section.querySelectorAll(".fallback-row")].map(row =>
          resolveProjectRuntimeSelection(...row.querySelectorAll("select"))),
      };
    }
  }

  function renderNewProjectDefault(role) {
    const defaults = state.catalog.defaults || {};
    const driver = defaults[`${role}_driver`];
    const id = role === "coordinator" ? "pp-coord-default" : "pp-worker-default";
    $(`${id}-warning`)?.classList.toggle("hidden", !state.defaultUnavailable[role]);
    const node = $(id);
    if (node) node.textContent = driver
      ? formatRuntimeTriggerLabel(driver, defaults[`${role}_model`], defaults[`${role}_effort`]).label : "—";
  }

  function applyNewProjectDefault(role, runtime) {
    if (!runtime || !["coordinator", "worker"].includes(role)) return;
    state.defaultUnavailable[role] = false;
    const defaults = state.catalog.defaults ||= {};
    for (const key of ["driver", "model", "effort"]) defaults[`${role}_${key}`] = runtime[key];
    renderNewProjectDefault(role);
    if (!state.bootHydratedFromSnapshot) scheduleBootSnapshotSave();
  }

  function renderProjectRole(project, role, prefix = "pp") {
    const defaults = state.catalog.defaults || {};
    const [driver, model] = project
      ? [project[`${role}_driver`], project[`${role}_model`]]
      : availableRuntime(defaults[`${role}_driver`], defaults[`${role}_model`]);
    const match = driver && findCatalogModel(driver, model);
    const savedEffort = (project || defaults)[`${role}_effort`];
    const effort = match && isGroupedEffortModel(match.model)
      ? groupedVariantEffort(match, savedEffort) : (savedEffort || "");
    const id = `${prefix}-${role === "coordinator" ? "coord" : "worker"}`;
    const models = $(`${id}-model`);
    populateDriverSelect($(`${id}-driver`), driver);
    if (driver) populateModelSelect(models, driver, model, { resolveVariant: true });
    else models.replaceChildren();
    populateEffortSelect($(`${id}-effort`), driver, effort, models.value, { disableWhenEmpty: true });
    if (prefix === "pp") {
      $(`btn-${id}-apply-all`).disabled = !driver;
      renderNewProjectDefault(role);
    }
  }

  function renderProjectRuntimeFields(editProject, prefix = "pf", formId = "project-form") {
    renderProjectRole(editProject, "coordinator", prefix);
    renderProjectRole(editProject, "worker", prefix);

    renderFallbackSettings(prefix, editProject);
    const noDrivers = hasNoInstalledDrivers();
    const form = $(formId);
    form?.querySelector('[data-i18n="project.cliSetup"]')?.remove();
    if (noDrivers) {
      const notice = document.createElement("div");
      notice.className = "field workspace-root-hint";
      notice.dataset.i18n = "project.cliSetup";
      notice.setAttribute("role", "status");
      notice.textContent = tr("project.cliSetup");
      $(`${prefix}-coord-driver`).closest(".form-row-3, .form-row-2").before(notice);
    }
    const saveBtn = form?.querySelector('button[type="submit"]');
    if (saveBtn) {
      saveBtn.disabled = !editProject && (noDrivers || Boolean(projectCreateRequest || newWorkspaceRequest));
    }
  }

  function openProjectModal() {
    resetNewWorkspacePanel();
    renderWorkspaceSuggestions();
    if (!state.workspaceRoot) void refreshWorkspaceSuggestions();

    $("modal-project-title").textContent = tr("project.newTitle");
    shared.projectModalColor = "";
    renderProjectColorPicker("pf", null);
    $("pf-pinned").checked = false;
    $("pf-name").value = "";
    $("pf-workspace").value = "";
    $("pf-desc").value = "";
    $("pf-instructions").value = "";
    const playbook = $("pf-worker-playbook");
    playbook.defaultValue = "";
    playbook.value = "";
    $("pf-playbook-section").open = false;
    $("btn-playbook-template").disabled = false;
    $("pf-worktree-setup").open = false;
    $("pf-worktree-copy-paths").value = "";
    $("pf-worktree-setup-cmd").value = "";
    const checkField = $("pf-check-cmd");
    checkField.defaultValue = "";
    checkField.value = "";

    projectCreateAttempt = null;
    renderProjectRuntimeFields(null);
    openModal("modal-project");
  }

  function newIdempotencyKey() {
    const bytes = crypto.getRandomValues(new Uint8Array(16));
    return Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("");
  }

  // A second submit while the first create runs (double click, Enter) is
  // ignored. Resubmitting the same form after an error reuses its key, so the
  // server returns the project it may already have made.
  async function submitProjectForm(e) {
    e.preventDefault();
    if (projectCreateRequest || newWorkspaceRequest || hasNoInstalledDrivers()) return;
    const payload = {
      name: $("pf-name").value.trim(),
      workspace_path: $("pf-workspace").value.trim(),
      description: $("pf-desc").value.trim(),
      custom_instructions: $("pf-instructions").value,
      worktree_copy_paths: $("pf-worktree-copy-paths").value.split(/\r?\n/).map((path) => path.trim()).filter(Boolean),
      worktree_setup_cmd: $("pf-worktree-setup-cmd").value,
      theme_color: shared.projectModalColor,
    };
    const playbook = $("pf-worker-playbook");
    if (playbook.value !== playbook.defaultValue) payload.worker_playbook = playbook.value;
    const checkField = $("pf-check-cmd");
    if (checkField.value !== checkField.defaultValue) payload.check_cmd = checkField.value;
    if ($("pf-pinned").checked) payload.pinned = true;
    // Empty fields defer to server defaults. A saved disabled choice remains stored.
    for (const [role, driverId, modelId, effortId] of [
      ["coordinator", "pf-coord-driver", "pf-coord-model", "pf-coord-effort"],
      ["worker", "pf-worker-driver", "pf-worker-model", "pf-worker-effort"],
    ]) {
      const select = $(driverId);
      if (select.value && !select.selectedOptions[0]?.disabled) {
        const resolved = resolveProjectRuntimeSelection(select, $(modelId), $(effortId));
        payload[`${role}_driver`] = resolved.driver;
        payload[`${role}_model`] = resolved.model;
        payload[`${role}_effort`] = resolved.effort;
      }
    }
    includeFallbackSettings(payload, "pf");
    const body = JSON.stringify(payload);
    if (projectCreateAttempt?.body !== body) projectCreateAttempt = { body, key: newIdempotencyKey() };
    const savedModalColor = shared.projectModalColor;
    const request = apiJson("/api/projects", {
      method: "POST",
      headers: { "Idempotency-Key": projectCreateAttempt.key },
      body,
    });
    projectCreateRequest = request;
    syncProjectSubmit();
    try {
      const { project } = await request;
      if (typeof project.theme_color === "string") {
        pendingProjectColors.delete(project.id);
        syncProjectColorCacheEntry(project);
      } else if (savedModalColor) {
        writeStoredProjectColor(project.id, savedModalColor);
      }
      closeModal("modal-project");
      await refreshProjects();
      await loadProject(project.id, true);
      toast(tr("project.createdToast", { name: project.name }));
    } catch (err) {
      toast(tr("error.generic", { msg: err.message }));
    } finally {
      if (projectCreateRequest === request) {
        projectCreateRequest = null;
        syncProjectSubmit();
      }
    }
  }

  let ppApprovalSettingsRequest = 0;
  let ppSettingsIntent = 0;
  let ppSettingsProjectId = null;
  let ppRepoSaving = false;

  function ppApprovalRuleSettingsOpen(projectId = state.activeProjectId) {
    const details = $("pp-approvals");
    return Boolean(projectId && projectId === state.activeProjectId && state.projectPageOpen &&
      state.projectPageTab === "settings" && details && !details.classList.contains("hidden") && details.open);
  }

  async function refreshProjectPageApprovalRules() {
    if (!ppApprovalRuleSettingsOpen() || !state.approvalDecisions) return;
    const projectId = state.activeProjectId;
    const request = ++ppApprovalSettingsRequest;
    const list = $("pp-approval-rule-list");
    try {
      const data = await apiJson(`/api/projects/${projectId}/approval-rules`);
      if (request !== ppApprovalSettingsRequest || !ppApprovalRuleSettingsOpen(projectId)) return;
      renderProjectPageApprovalRules(projectId, data);
    } catch (err) {
      if (request === ppApprovalSettingsRequest && ppApprovalRuleSettingsOpen(projectId)) {
        list.textContent = tr("error.failed", { msg: err.message });
      }
    }
  }

  function renderProjectPageApprovalRules(projectId, data) {
    const list = $("pp-approval-rule-list");
    const rules = data.rules || [];
    const active = (rule) => !rule.revoked_at && (!rule.expires_at || new Date(rule.expires_at) > new Date());
    const ruleStatus = (rule) => {
      if (rule.revoked_at) return tr("approval.revoked");
      if (!active(rule)) return tr("approval.expired");
      if (rule.expires_at) return tr("approval.expiresAt", { date: approvalDate(rule.expires_at) });
      return tr("approval.noExpiry");
    };
    list.innerHTML = rules.map((rule) => `
      <div class="approval-rule">
        <div>
          <strong>${escHtml(tr(approvalCategoryLabels[rule.category] || rule.category))}</strong>
          <code dir="auto">${escHtml(rule.target_pattern)}</code>
          <span class="approval-note">${escHtml(tr(rule.match_mode === "glob" ? "approval.glob" : "approval.exact"))} · ${escHtml(tr(approvalRiskLabels[rule.max_risk]))} · ${escHtml(ruleStatus(rule))}</span>
        </div>
        ${rule.revoked_at ? "" : `<button class="btn btn-ghost btn-sm" type="button" data-revoke-rule="${escHtml(rule.id)}">${escHtml(tr("approval.revoke"))}</button>`}
      </div>`).join("");
    if (!rules.length) list.textContent = tr("approval.noRules");
    for (const button of list.querySelectorAll("[data-revoke-rule]")) {
      button.addEventListener("click", () => void changeProjectPageApprovalRule(projectId, button, "DELETE", button.dataset.revokeRule));
    }
  }

  async function changeProjectPageApprovalRule(projectId, button, method, ruleId = "", body) {
    button.disabled = true;
    try {
      const suffix = ruleId ? "/" + encodeURIComponent(ruleId) : "";
      await apiJson(`/api/projects/${projectId}/approval-rules${suffix}`, {
        method, ...(body ? { body: JSON.stringify(body) } : {}),
      });
      if (ppApprovalRuleSettingsOpen(projectId)) await refreshProjectPageApprovalRules();
    } catch (err) {
      toast(tr("error.failed", { msg: err.message }));
    } finally {
      button.disabled = false;
    }
  }

  function createProjectPageCustomApprovalRule(event) {
    const target = $("pp-approval-rule-target");
    const expiry = $("pp-approval-rule-expiry").value;
    if (!target.value.trim()) {
      toast(tr("approval.targetRequired"));
      target.focus();
      return;
    }
    if (expiry && !(new Date(expiry) > new Date())) {
      toast(tr("approval.futureExpiry"));
      return;
    }
    void changeProjectPageApprovalRule(state.activeProjectId, event.currentTarget, "POST", "", {
      category: $("pp-approval-rule-category").value, target_pattern: target.value.trim(),
      match_mode: $("pp-approval-rule-match").value, expires_at: expiry ? new Date(expiry).toISOString() : "",
    });
  }

  function setProjectPageRepoEditor(repo) {
    const editor = $("pp-repo-editor");
    editor.classList.toggle("hidden", repo === null);
    editor.dataset.repoId = repo?.id || "";
    editor.dataset.originalPath = repo?.path || "";
    $("pp-repo-name").value = repo?.name || "";
    $("pp-repo-path").value = repo?.path || "";
    if (repo !== null) $("pp-repo-name").focus();
  }

  function renderProjectPageRepositories(repos) {
    $("pp-repo-list").innerHTML = repos.map((repo) => {
      const id = escHtml(repo.id);
      return `<li class="project-repo-row">
        <div class="project-repo-info">
          <div class="project-repo-label">
            <strong>${escHtml(repo.name)}</strong>
            ${repo.is_git ? '<span class="meta-chip">Git</span>' : ""}
            ${repo.is_default ? `<span class="meta-chip">${escHtml(tr("repo.default"))}</span>` : ""}
          </div>
          <div class="project-repo-path">${escHtml(repo.path)}</div>
        </div>
        <div class="project-repo-actions">
          <button type="button" class="btn btn-ghost btn-xs" data-edit-repo="${id}">${escHtml(tr("repo.edit"))}</button>
          ${repo.is_default ? "" : `
            <button type="button" class="btn btn-ghost btn-xs" data-default-repo="${id}">${escHtml(tr("repo.makeDefault"))}</button>
            <button type="button" class="btn btn-ghost btn-xs" data-remove-repo="${id}">${escHtml(tr("repo.remove"))}</button>
          `}
        </div>
      </li>`;
    }).join("");
    for (const repo of repos) {
      const id = CSS.escape(repo.id);
      $("pp-repo-list").querySelector(`[data-edit-repo="${id}"]`).onclick = () => setProjectPageRepoEditor(repo);
      if (repo.is_default) continue;
      $("pp-repo-list").querySelector(`[data-default-repo="${id}"]`).onclick = () =>
        void changeProjectPageRepo(`/${repo.id}/default`, "POST");
      $("pp-repo-list").querySelector(`[data-remove-repo="${id}"]`).onclick = () => {
        if (confirm(tr("repo.removeConfirm", { name: repo.name }))) {
          void changeProjectPageRepo(`/${repo.id}`, "DELETE");
        }
      };
    }
  }

  async function changeProjectPageRepo(path, method, body) {
    if (ppRepoSaving) return;
    const projectId = state.activeProjectId;
    if (!projectId) return;
    ppRepoSaving = true;
    try {
      await apiJson(`/api/projects/${projectId}/repos${path}`, {
        method, body: body && JSON.stringify(body),
      });
      if (state.activeProjectId === projectId && state.projectPageOpen) {
        const { repos } = await apiJson(`/api/projects/${projectId}/repos`);
        if (state.activeProjectId === projectId && state.projectPageOpen) {
          setProjectPageRepoEditor(null);
          renderProjectPageRepositories(repos);
        }
      }
      if (state.activeProjectId === projectId) await loadProject(projectId, false);
    } catch (err) {
      toast(tr("error.generic", { msg: err.message }));
    } finally {
      ppRepoSaving = false;
    }
  }

  function syncProjectPageSettings(projectOverride = null) {
    const project = projectOverride || state.activeProject;
    if (!project) return;
    const projectId = project.id;
    const projectChanged = projectId !== ppSettingsProjectId;
    ppSettingsProjectId = projectId;
    const merged = state.projects.find((item) => item.id === projectId) || project;
    $("pp-name").value = merged.name ?? "";
    const description = $("pp-desc");
    description.value = project.description || "";
    description.defaultValue = description.value;
    $("pp-instructions").value = project.custom_instructions || "";
    const playbook = $("pp-worker-playbook");
    playbook.defaultValue = project.worker_playbook || "";
    playbook.value = playbook.defaultValue;
    $("btn-pp-playbook-template").disabled = Boolean(playbook.value.trim());
    renderProjectColorPicker("pp", merged);
    syncProjectPagePinSetting(merged, true);
    syncApprovalModeSetting(merged, true);
    syncCoordRunningModeSetting(merged, true);
    ppApprovalSettingsRequest++;
    if (projectChanged) {
      $("pp-worktree-setup").open = false;
      $("pp-approvals").open = false;
      $("pp-approval-rule-category").selectedIndex = 0;
      $("pp-approval-rule-match").selectedIndex = 0;
      $("pp-approval-rule-target").value = "";
      $("pp-approval-rule-expiry").value = "";
      $("pp-repo-list").replaceChildren();
    }
    $("pp-approval-rule-list").replaceChildren();
    $("pp-approval-rule-form").classList.toggle("hidden", !state.approvalDecisions);
    $("pp-approval-sso-note").classList.toggle("hidden", Boolean(state.approvalDecisions));
    if ($("pp-approvals").open) void refreshProjectPageApprovalRules();
    $("pp-worktree-copy-paths").value = (project.worktree_copy_paths || []).join("\n");
    $("pp-worktree-setup-cmd").value = project.worktree_setup_cmd || "";
    const checkField = $("pp-check-cmd");
    checkField.defaultValue = merged.check_cmd || "";
    checkField.value = checkField.defaultValue;
    renderProjectRuntimeFields(project, "pp", "pp-settings-form");
    setProjectPageRepoEditor(null);
  }

  async function loadProjectPageSettings() {
    const project = state.activeProject;
    if (!project) return;
    const intent = ++ppSettingsIntent;
    const projectId = project.id;
    syncProjectPageSettings(project);
    let repos = [];
    try {
      ({ repos } = await apiJson(`/api/projects/${projectId}/repos`));
    } catch (err) {
      toast(tr("error.generic", { msg: err.message }));
    }
    if (intent !== ppSettingsIntent || projectId !== state.activeProjectId) return;
    renderProjectPageRepositories(repos);
  }

  function runtimeSummary(result, preview = false) {
    return tr(preview ? "project.runtimePreview" : "project.runtimeResult", {
      changed: result.changed.length, unchanged: result.unchanged, skipped: result.skipped.length,
    });
  }

  function confirmRuntimeDefaults(role, choice, preview) {
    const dialog = $("runtime-dialog");
    const canApply = !preview.unavailable && !preview.skipped.length;
    const checkbox = $("runtime-set-default");
    const apply = $("runtime-apply");
    const canSetDefault = canApply && !preview.saved_only;
    $("runtime-default-option").classList.toggle("hidden", !canSetDefault);
    checkbox.disabled = !canSetDefault;
    checkbox.checked = false;
    checkbox.onchange = () => { apply.disabled = !preview.changed.length && !checkbox.checked; };
    checkbox.onchange();
    $("runtime-title").textContent = tr(role === "coordinator" ? "project.coordApplyAll" : "project.workerApplyAll");
    $("runtime-choice").textContent = choice;
    $("runtime-scope").textContent = canApply
      ? [tr("project.runtimeScope"), preview.saved_only && tr("project.savedModelOnly")].filter(Boolean).join(" ")
      : tr("project.runtimeSkipped");
    $("runtime-counts").textContent = runtimeSummary(preview, canApply);
    const targets = canApply ? preview.changed : preview.skipped;
    $("runtime-targets").replaceChildren(...targets.map(({ name }) => {
      const item = document.createElement("li");
      item.textContent = name;
      return item;
    }));
    $("runtime-cancel").textContent = tr(canApply ? "action.cancel" : "action.close");
    apply.classList.toggle("hidden", !canApply);
    dialog.returnValue = "";
    dialog.showModal();
    return new Promise(resolve => {
      dialog.addEventListener("close", () => {
        const confirmed = canApply && !apply.disabled && dialog.returnValue === "apply";
        resolve(confirmed && { confirmed: preview.changed, set_default: canSetDefault && checkbox.checked });
      }, { once: true });
    });
  }

  let runtimeApplyPending = false;
  async function applyRuntimeToAllProjects(role) {
    if (runtimeApplyPending) return;
    const projectId = state.activeProjectId;
    const prefix = role === "coordinator" ? "pp-coord" : "pp-worker";
    const fields = ["driver", "model", "effort"].map(field => $(`${prefix}-${field}`));
    const runtime = resolveProjectRuntimeSelection(...fields);
    if (!runtime.driver) return;
    const choice = fields.map(field => field.selectedOptions[0]?.textContent).filter(Boolean).join(" · ");
    const request = confirmation => apiJson("/api/projects/runtime", {
      method: "PUT", body: JSON.stringify({ role, ...runtime, ...confirmation }),
    });
    runtimeApplyPending = true;
    const button = $(`btn-${prefix}-apply-all`);
    button.disabled = true;
    try {
      const preview = await request();
      if (state.activeProjectId !== projectId || !state.projectPageOpen || state.projectPageTab !== "settings") return;
      const confirmation = await confirmRuntimeDefaults(role, choice, preview);
      if (!confirmation) return;
      const result = await request(confirmation);
      applyNewProjectDefault(role, result.default_runtime);
      applyBulkProjectsUpdate(result.projects, role);
      if (result.unavailable || result.skipped.length) await confirmRuntimeDefaults(role, choice, result);
      else toast([runtimeSummary(result), result.default_runtime && tr("project.defaultSaved")].filter(Boolean).join(" · "));
    } catch (err) {
      if (err.status === 409) toast(tr("project.runtimeStale"));
      else if (err.status === 400) toast(tr("project.runtimeInvalid"));
      else toast(tr("error.generic", { msg: err.message }));
    } finally {
      runtimeApplyPending = false;
      button.disabled = !fields[0].value;
    }
  }

  async function saveProjectPageSettings(e) {
    e.preventDefault();
    if (ppRepoSaving || !state.activeProjectId) return;
    const id = state.activeProjectId;
    const payload = {
      name: $("pp-name").value.trim(),
      custom_instructions: $("pp-instructions").value,
      worktree_copy_paths: $("pp-worktree-copy-paths").value.split(/\r?\n/).map((path) => path.trim()).filter(Boolean),
      worktree_setup_cmd: $("pp-worktree-setup-cmd").value,
    };
    const description = $("pp-desc");
    if (description.value !== description.defaultValue) payload.description = description.value.trim();
    const playbook = $("pp-worker-playbook");
    if (playbook.value !== playbook.defaultValue) payload.worker_playbook = playbook.value;
    const checkField = $("pp-check-cmd");
    if (checkField.value !== checkField.defaultValue) payload.check_cmd = checkField.value;
    if (shared.ppPinEdited) payload.pinned = $("pp-pinned").checked;
    const modeSelect = $("pp-approval-mode");
    if (modeSelect.value !== modeSelect.dataset.savedMode) payload.approval_mode = modeSelect.value;
    const coordModeSelect = $("pp-coord-running-mode");
    if (coordModeSelect && !pendingProjectCoordModes.has(id) && coordModeSelect.value !== coordModeSelect.dataset.savedMode) {
      payload.coordinator_running_mode = coordModeSelect.value;
    }
    for (const [role, driverId, modelId, effortId] of [
      ["coordinator", "pp-coord-driver", "pp-coord-model", "pp-coord-effort"],
      ["worker", "pp-worker-driver", "pp-worker-model", "pp-worker-effort"],
    ]) {
      const select = $(driverId);
      if (select.value && !select.selectedOptions[0]?.disabled) {
        const resolved = resolveProjectRuntimeSelection(select, $(modelId), $(effortId));
        // Re-sending unchanged defaults on an unrelated save would also
        // switch existing Coordinators that kept their pre-bulk runtime.
        if (["driver", "model", "effort"].every(key => resolved[key] === state.activeProject?.[`${role}_${key}`])) continue;
        payload[`${role}_driver`] = resolved.driver;
        payload[`${role}_model`] = resolved.model;
        payload[`${role}_effort`] = resolved.effort;
      }
    }
    includeFallbackSettings(payload, "pp");
    try {
      const { project } = await apiJson(`/api/projects/${id}`, {
        method: "PATCH",
        body: JSON.stringify(payload),
      });
      const listChanged = acceptProjectPickerSettings(state.projects.find((item) => item.id === id), project);
      const activeChanged = state.activeProject?.id === id && acceptProjectPickerSettings(state.activeProject, project);
      syncProjectColorCacheEntry(project);
      if (activeChanged) {
        syncActiveProjectSnapshot();
        for (const pane of Object.values(conversationPanes)) renderChatHeader(pane);
      }
      if (listChanged || activeChanged) {
        renderProjectPicker();
      }
      await refreshProjects();
      if (state.activeProjectId !== project.id) return;
      await loadProject(project.id, false);
      if (state.projectPageOpen && state.projectPageTab === "settings" && state.activeProject?.id === project.id) {
        syncProjectPageSettings(state.activeProject);
      }
      toast(tr("project.savedToast"));
    } catch (err) {
      toast(tr("error.generic", { msg: err.message }));
    }
  }

  async function deleteProjectById(id) {
    if (!id || !confirm(tr("project.deleteConfirm"))) return;
    const threadIds = state.threads.map((t) => t.id);
    await apiJson(`/api/projects/${id}`, { method: "DELETE" });
    clearProjectThreadPreferences(id);
    pendingProjectColors.delete(id);
    pendingProjectApprovalModes.delete(id);
    pendingProjectCoordModes.delete(id);
    writeStoredProjectColor(id, "");
    threadIds.forEach(forgetThread);
    if (state.activeProjectId !== id) return;
    state.threads = [];
    if (isDiffModalOpen()) closeModal("modal-diff");
    if (state.projectPageOpen) closeProjectPage({ restoreFocus: false });
    state.activeProjectId = null;
    state.activeProject = null;
    state.memory = [];
    state.library = [];
    state.memoryProjectId = null;
    state.libraryProjectId = null;
    ppSettingsProjectId = null;
    closeWorkerConversation();
    const visit = state.projectVisit;
    await refreshProjects();
    if (state.projectVisit !== visit || state.activeProjectId) return;
    refreshRecentThreads().catch(() => {});
    if (state.projects.length) {
      await loadProject(state.projects[0].id, true);
    } else {
      state.threads = [];
      clearBootSnapshot();
      writePreference("last_pid", null);
      layoutConversations();
      renderSidebarThreads();
      renderChatHeader(conversationPanes.coordinator);
      applyActiveProjectAccent(null);
    }
    toast(tr("project.deletedToast"));
  }

export {
  newWorkspaceRequest, hasNoInstalledDrivers, resetNewWorkspacePanel, toggleNewWorkspacePanel,
  createWorkspace, availableRuntime, renderProjectRuntimeFields, openProjectModal,
  ppApprovalRuleSettingsOpen, refreshProjectPageApprovalRules, createProjectPageCustomApprovalRule,
  setProjectPageRepoEditor, changeProjectPageRepo, loadProjectPageSettings, saveProjectPageSettings,
  deleteProjectById, submitProjectForm, applyRuntimeToAllProjects, renderProjectRole, applyNewProjectDefault, renderNewProjectDefault,
};

export function wireDiskPanel() {
  const panel = $("disk-panel");
  const form = $("disk-form");
  const fields = form.querySelector("fieldset");
  let timer;
  let sequence = 0;

  function size(bytes = 0) {
    const unit = Math.min(4, Math.floor(Math.log2(Math.max(bytes, 1)) / 10));
    return (bytes / 1024 ** unit).toFixed(unit ? 1 : 0) + " " + ["B", "KiB", "MiB", "GiB", "TiB"][unit];
  }

  let latest;
  function render({ snapshot, last, running, policy }, translateOnly = false) {
    form.classList.toggle("hidden", !state.approvalDecisions);
    $("disk-sso").hidden = state.approvalDecisions;
    fields.disabled = running;
    for (const [name, value] of Object.entries(translateOnly ? {} : policy)) {
      if (name === "enabled") form.elements[name].checked = value;
      else form.elements[name].value = value;
    }
    const summary = $("disk-summary");
    const rows = $("disk-rows");
    rows.replaceChildren();
    summary.dataset.lastMode = last?.mode || "";
    summary.textContent = tr("disk.loading");
    if (!snapshot) return;
    const { used, free, sizes } = snapshot;
    const list = snapshot.rows || [];
    const stats = { used, free, ...sizes };
    const keys = ["used", "free", "total", "worktrees", "archive", "backups", "uploads", "db"];
    const lastText = last ? tr("disk.last", {
      time: new Date(last.at).toLocaleString(), mode: tr(`disk.${last.mode}`),
      n: last.mode === "dry" ? last.eligible : last.removed, expired: last.expired,
    }) : tr("disk.never");
    summary.innerHTML = `<p>${tr("disk.root")} · ${new Date(snapshot.at).toLocaleString()}</p>
      <progress max="${used + free || 1}" value="${used}"></progress>
      <dl>${keys.map(k => `<dt>${tr(`disk.${k}`)}</dt><dd>${size(stats[k])}</dd>`).join("")}</dl>
      <p>${snapshot.partial ? tr("disk.partial") : ""} ${escHtml(lastText)} ${last?.failed ? tr("disk.failed") : ""}</p>
      <strong>${running ? tr("disk.loading") : tr("disk.next", { n: list.filter(row => row.reason === "eligible").length })}</strong>`;
    if (!list.length) rows.textContent = tr("disk.empty");
    for (const row of list) {
      const item = document.createElement("article");
      const reason = tr(`disk.${row.reason === "archive" ? "blocked" : row.reason}`);
      item.textContent = size(row.bytes) + " · " + row.title;
      const detail = document.createElement("small");
      detail.textContent = [row.project, row.thread, tr(`disk.${row.status}`), reason].join(" · ");
      item.append(detail);
      rows.append(item);
    }
  }

  async function refresh(action) {
    const token = ++sequence;
    clearTimeout(timer);
    fields.disabled = true;
    try {
      if (action) await apiJson("/api/disk", { method: "POST", body: JSON.stringify(action) });
      const data = await apiJson("/api/disk");
      if (token !== sequence || !panel.open) return;
      latest = data;
      render(data);
      if (data.running || !data.snapshot) timer = setTimeout(() => refresh(), 1000);
    } catch (err) {
      fields.disabled = false;
      $("disk-summary").textContent = err.message;
    }
  }
  new MutationObserver(() => {
    if (panel.open && latest) render(latest, true);
  }).observe(document.documentElement, { attributes: true, attributeFilter: ["lang"] });
  panel.addEventListener("toggle", () => {
    clearTimeout(timer);
    if (panel.open) void refresh();
  });
  form.addEventListener("submit", event => {
    event.preventDefault();
    const policy = { enabled: form.elements.enabled.checked };
    for (const name of ["idle_days", "retention_days", "warning_percent"]) policy[name] = form.elements[name].valueAsNumber;
    void refresh({ mode: "settings", policy });
  });
  $("disk-dry").onclick = () => refresh({ mode: "dry" });
  $("disk-real").onclick = () => {
    if (window.confirm(tr("disk.confirm"))) void refresh({ mode: "real" });
  };
}
