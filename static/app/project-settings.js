import { refreshBridges, populateBridges } from "./bridges.js";
import { bindRemotePeers } from "./federation.js";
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
  renderProjectColorPicker, projectColorDraft, acceptProjectPickerSettings, pendingProjectApprovalModes,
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
    return state.catalog.drivers.every((driver) => driver.available === false);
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

  function renderFallbackSettings(prefix, project, reset = true) {
    const container = $(prefix + "-fallback");
    if (!container) return;
    if (reset) container.innerHTML = `<p class="workspace-root-hint" data-i18n="quota.help">${escHtml(tr("quota.help"))}</p>`;
    for (const role of ["coordinator", "worker"]) {
      const policy = project?.[role + "_fallback"];
      const previous = container.querySelector(`[data-fallback-role="${role}"]`);
      const signature = JSON.stringify(policy);
      if (!reset && (!previous || !policy || previous.dataset.changed || previous.dataset.savedPolicy === signature)) continue;
      const section = previous || document.createElement("div");
      section.dataset.savedPolicy = signature;
      section.dataset.fallbackRole = role;
      if (!previous) section.innerHTML = `
        <label class="project-pin-setting">
          <input type="checkbox" id="${prefix}-${role}-fallback-enabled">
          <span data-i18n="quota.${role}">${escHtml(tr(`quota.${role}`))}</span>
        </label>
        <div class="fallback-list"></div>
        <button type="button" class="btn btn-ghost btn-xs" data-i18n="quota.add">${escHtml(tr("quota.add"))}</button>`;
      if (!previous) container.append(section);
      const enabled = section.querySelector("input");
      const list = section.querySelector(".fallback-list");
      const add = section.querySelector(":scope > button");
      enabled.checked = policy?.enabled ?? !project;
      enabled.onchange = () => {
        list.hidden = add.hidden = !enabled.checked;
        section.dataset.changed = "1";
      };
      list.hidden = add.hidden = !enabled.checked;
      function addRow(saved, index = list.children.length) {
        // Reuse controls so a live policy change leaves keyboard focus intact.
        const row = list.children[index] || document.createElement("div");
        row.className = "fallback-row";
        if (!row.parentNode) row.innerHTML = `<div class="form-row-3">
          <select class="select-input" aria-label="${escHtml(tr("project.workerRuntime"))}"></select>
          <select class="select-input" aria-label="${escHtml(tr("project.workerModel"))}"></select>
          <select class="select-input" aria-label="${escHtml(tr("project.workerEffort"))}"></select>
        </div>
        <button type="button" class="btn btn-ghost btn-xs" data-i18n="quota.up">${escHtml(tr("quota.up"))}</button>
        <button type="button" class="btn btn-ghost btn-xs" data-i18n="quota.remove">${escHtml(tr("quota.remove"))}</button>`;
        if (!row.parentNode) list.append(row);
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
      const runtimes = (policy?.runtimes || []).filter(r => state.catalog.drivers.some(d => d.id === r.driver));
      while (list.children.length > runtimes.length) list.lastElementChild.remove();
      runtimes.forEach(addRow);
      add.onclick = () => { addRow(); section.dataset.changed = "1"; };
      add.disabled = hasNoInstalledDrivers();
    }
  }

  function fallbackDraft(section) {
    return {
      enabled: section.querySelector("input").checked,
      runtimes: [...section.querySelectorAll(".fallback-row")].map(row =>
        resolveProjectRuntimeSelection(...row.querySelectorAll("select"))),
    };
  }

  function includeFallbackSettings(payload, prefix) {
    for (const section of $(prefix + "-fallback")?.querySelectorAll("[data-fallback-role]") || []) {
      if (prefix === "pp" && !section.dataset.changed) continue;
      payload[section.dataset.fallbackRole + "_fallback"] = fallbackDraft(section);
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
    const savedDriver = project?.[`${role}_driver`];
    const [driver, model] = !project
      ? availableRuntime(defaults[`${role}_driver`], defaults[`${role}_model`])
      : state.catalog.drivers.some(d => d.id === savedDriver)
        ? [savedDriver, project[`${role}_model`]]
        : ["", ""];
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
      for (const key of ["driver", "model", "effort"]) {
        const select = $(`${id}-${key}`);
        select.dataset.savedValue = select.value;
      }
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
    renderProjectColorPicker("pf", null, true);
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
      theme_color: projectColorDraft("pf") || shared.projectModalColor,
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
    const savedModalColor = payload.theme_color;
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
  let ppSettingsSession = null;
  let ppSettingsProjectId = null;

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
    const session = ppSettingsSession;
    if (session?.repoSaving || !session?.ready || !settingsSessionCurrent(session)) return;
    const projectId = session.id;
    const name = $("project-page-title").textContent;
    let saved = false;
    session.repoSaving = true;
    try {
      await apiJson(`/api/projects/${projectId}/repos${path}`, {
        method, body: body && JSON.stringify(body),
      });
      saved = true;
      if (!settingsSessionCurrent(session)) {
        settingsToast(tr("repo.savedNamedToast", { name }));
        return;
      }
      setProjectPageRepoEditor(null);
      const repoError = await loadSettingsRepositories(session);
      if (settingsSessionCurrent(session)) await loadProject(projectId, false);
      if (repoError) throw repoError;
    } catch (err) {
      if (!saved || settingsSessionCurrent(session)) {
        settingsToast(tr(saved ? "project.refreshFailed" : "repo.saveFailed", { name, msg: err.message }));
      }
    } finally {
      session.repoSaving = false;
    }
  }

  function syncProjectPageSettings(project) {
    const projectId = project.id;
    const projectChanged = projectId !== ppSettingsProjectId;
    ppSettingsProjectId = projectId;
    const merged = state.projects.find((item) => item.id === projectId) || project;
    renderProjectColorPicker("pp", merged, true);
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
    }
    $("pp-approval-rule-list").replaceChildren();
    $("pp-approval-rule-form").classList.toggle("hidden", !state.approvalDecisions);
    $("pp-approval-sso-note").classList.toggle("hidden", Boolean(state.approvalDecisions));
    if ($("pp-approvals").open) void refreshProjectPageApprovalRules();
    renderProjectRuntimeFields(merged, "pp", "pp-settings-form");
    setProjectPageRepoEditor(null);
  }

  // Settings feedback sits above the open form's actions so Save stays visible.
  function settingsToast(message) {
    const container = $("toast-container");
    const footer = $("pp-settings-form").querySelector(".project-settings-footer");
    if (state.projectPageOpen && footer?.getClientRects().length) {
      container.style.setProperty("--toast-anchor-top", `${Math.round(footer.getBoundingClientRect().top) - 8}px`);
      container.dataset.anchorTop = "";
    } else {
      container.style.removeProperty("--toast-anchor-top");
      delete container.dataset.anchorTop;
    }
    toast(message);
  }

  function settingsSessionCurrent(session) {
    return session === ppSettingsSession && session.seq === shared.projectPageOpenSeq &&
      state.projectPageOpen && state.activeProjectId === session.id;
  }

  const settingsTextFields = {
    "pp-name": "name",
    "pp-desc": "description",
    "pp-instructions": "custom_instructions",
    "pp-worker-playbook": "worker_playbook",
    "pp-worktree-copy-paths": "worktree_copy_paths",
    "pp-worktree-setup-cmd": "worktree_setup_cmd",
    "pp-check-cmd": "check_cmd",
  };

  async function loadProjectPageSettings() {
    const project = state.activeProject || state.projects.find(item => item.id === state.pendingProjectId);
    if (!project) return;
    const seq = shared.projectPageOpenSeq;
    const fresh = ppSettingsSession?.seq !== seq || ppSettingsSession.id !== project.id;
    if (fresh) ppSettingsSession = { seq, id: project.id, ready: false, repoRequest: 0 };
    const session = ppSettingsSession;
    bindRemotePeers(project.id, fresh);
    if (fresh) bindHeartbeats(session);
    for (const input of document.querySelectorAll("[data-pipeline-setting]")) {
      input.disabled = !state.approvalDecisions;
      const saved = Boolean(project[input.dataset.pipelineSetting]);
      if (fresh || input.checked === input.defaultChecked) input.checked = saved;
      input.defaultChecked = saved;
    }
    const bridge = $("pp-bridge");
    bridge.disabled = !state.approvalDecisions;
    if (fresh || bridge.value === bridge.dataset.savedValue) {
      populateBridges(bridge, project.default_bridge_id);
      bridge.dataset.savedValue = bridge.value;
    }
    if (fresh) void refreshBridges();

    // Summary revalidation may arrive after typing has started. Preserve the
    // live value and selection of edited fields while updating their baseline.
    for (const [id, key] of Object.entries(settingsTextFields)) {
      const value = key === "worktree_copy_paths" ? (project[key] || []).join("\n") : project[key];
      const input = $(id);
      if (fresh || input.value === input.defaultValue) input.value = value || "";
      input.defaultValue = value || "";
    }
    $("btn-pp-playbook-template").disabled = Boolean($("pp-worker-playbook").value.trim());
    if (session.ready) {
      // A cached runtime may be out of date. Reconcile each untouched role
      // so saving a different field cannot write an old runtime back.
      for (const role of ["coordinator", "worker"]) {
        const prefix = role === "coordinator" ? "pp-coord" : "pp-worker";
        const keys = ["driver", "model", "effort"];
        const selects = keys.map(key => $(`${prefix}-${key}`));
        const selected = resolveProjectRuntimeSelection(...selects);
        if (keys.every(key => selected[key] === project[`${role}_${key}`])) {
          for (const select of selects) select.dataset.savedValue = select.value;
        } else if (selects.every(select => select.value === select.dataset.savedValue)) {
          renderProjectRole(project, role);
        }
      }
      return;
    }
    const pending = !state.activeProjectId;
    $("pp-loading").hidden = !pending;
    $("pp-settings-form").setAttribute("aria-busy", String(pending));
    $("btn-pp-save-project").disabled = pending;
    if (pending) return;
    session.ready = true;
    syncProjectPageSettings(project);
    await loadSettingsRepositories(session);
  }

  function showRepositoryStatus(key) {
    $("pp-repo-status").hidden = !key;
    $("btn-pp-retry-repos").hidden = key !== "repo.failed";
    if (key) {
      const message = $("pp-repo-message");
      message.dataset.i18n = key;
      message.textContent = tr(key);
    }
  }

  async function loadSettingsRepositories(session) {
    if (!settingsSessionCurrent(session)) return;
    const request = ++session.repoRequest;
    const current = () => request === session.repoRequest && settingsSessionCurrent(session);
    $("pp-repo-list").replaceChildren();
    showRepositoryStatus("repo.loading");
    try {
      const { repos } = await apiJson(`/api/projects/${session.id}/repos`);
      if (!current()) return;
      renderProjectPageRepositories(repos);
      showRepositoryStatus(repos.length ? null : "repo.empty");
    } catch (err) {
      if (!current()) return;
      showRepositoryStatus("repo.failed");
      $("btn-pp-retry-repos").onclick = () => loadSettingsRepositories(session);
      return err;
    }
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
    const session = ppSettingsSession;
    if (session?.repoSaving || !session?.ready || !settingsSessionCurrent(session)) return;
    const id = session.id;
    const name = $("project-page-title").textContent;
    const payload = {};
    for (const [field, key] of Object.entries(settingsTextFields)) {
      const { value, defaultValue } = $(field);
      if (value === defaultValue) continue;
      if (key === "worktree_copy_paths") payload[key] = value.split(/\r?\n/).map(path => path.trim()).filter(Boolean);
      else payload[key] = key === "name" || key === "description" ? value.trim() : value;
    }
    const bridge = $("pp-bridge");
    if (bridge.value !== bridge.dataset.savedValue) payload.default_bridge_id = bridge.value;
    const color = projectColorDraft("pp");
    if (color) payload.theme_color = color;
    for (const input of document.querySelectorAll("[data-pipeline-setting]")) {
      if (!input.disabled && input.checked !== input.defaultChecked) payload[input.dataset.pipelineSetting] = input.checked;
    }
    if (shared.ppPinEdited && !$("pp-pinned").disabled) payload.pinned = $("pp-pinned").checked;
    const modeSelect = $("pp-approval-mode");
    if (!pendingProjectApprovalModes.has(id) && modeSelect.value !== modeSelect.dataset.savedMode) {
      payload.approval_mode = modeSelect.value;
    }
    const coordModeSelect = $("pp-coord-running-mode");
    if (coordModeSelect && !pendingProjectCoordModes.has(id) && coordModeSelect.value !== coordModeSelect.dataset.savedMode) {
      payload.coordinator_running_mode = coordModeSelect.value;
    }
    for (const [role, driverId, modelId, effortId] of [
      ["coordinator", "pp-coord-driver", "pp-coord-model", "pp-coord-effort"],
      ["worker", "pp-worker-driver", "pp-worker-model", "pp-worker-effort"],
    ]) {
      const select = $(driverId);
      if ([select, $(modelId), $(effortId)].every(input => input.value === input.dataset.savedValue)) continue;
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
    let saved = false;
    try {
      const { project } = await apiJson(`/api/projects/${id}`, {
        method: "PATCH",
        body: JSON.stringify(payload),
      });
      saved = true;
      if (settingsSessionCurrent(session)) {
        // Only acknowledge the submitted draft. The user may have kept editing.
        if ("default_bridge_id" in payload) bridge.dataset.savedValue = payload.default_bridge_id;
        if (payload.pinned === $("pp-pinned").checked) shared.ppPinEdited = false;
        if (color && color === projectColorDraft("pp")) delete $("pp-color-hex").dataset.editing;
        for (const [field, key] of Object.entries(settingsTextFields)) {
          if (!(key in payload)) continue;
          $(field).defaultValue = key === "worktree_copy_paths" ? payload[key].join("\n") : payload[key];
        }
        for (const section of $("pp-fallback").querySelectorAll("[data-fallback-role]")) {
          const key = section.dataset.fallbackRole + "_fallback";
          if (payload[key] && JSON.stringify(payload[key]) === JSON.stringify(fallbackDraft(section))) {
            delete section.dataset.changed;
          }
        }
      }
      const listChanged = acceptProjectPickerSettings(state.projects.find((item) => item.id === id), project);
      const activeChanged = state.activeProject?.id === id && acceptProjectPickerSettings(state.activeProject, project);
      if (listChanged || activeChanged) syncProjectColorCacheEntry(project);
      if (activeChanged) {
        syncActiveProjectSnapshot();
        for (const pane of Object.values(conversationPanes)) renderChatHeader(pane);
      }
      if (listChanged || activeChanged) {
        renderProjectPicker();
      }
      if (!settingsSessionCurrent(session)) {
        // The form now shows another project or a new draft; name the saved one.
        settingsToast(tr("project.savedNamedToast", { name: project.name || name }));
        await refreshProjects();
        return;
      }
      await refreshProjects();
      if (settingsSessionCurrent(session)) await loadProject(project.id, false);
      settingsToast(tr(settingsSessionCurrent(session) ? "project.savedToast" : "project.savedNamedToast",
        { name: project.name || name }));
    } catch (err) {
      if (!saved || settingsSessionCurrent(session)) {
        settingsToast(tr(saved ? "project.refreshFailed" : "project.saveFailed", { name, msg: err.message }));
      }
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

  function wireHousekeeping() {
    const panel = $("housekeeping-panel");
    const workers = wireResolution(panel, false);
    const topics = wireResolution(panel, true);
    // The two previews share the server's housekeeping lock.
    panel.addEventListener("toggle", async () => {
      if (!panel.open) return;
      await workers("load");
      if (panel.open) await topics("load");
    });
  }

  function wireResolution(panel, topics) {
    const prefix = topics ? "stale-topics" : "housekeeping";
    const list = topics ? "topics" : "workers";
    const section = topics ? "stale_topics" : "done_workers";
    const endpoint = topics ? "resolve-stale-topics" : "resolve-done";
    const form = $(prefix + "-form");
    const fields = form.querySelector("fieldset");
    const summary = $(prefix + "-summary");
    const rows = $(prefix + "-rows");
    const preview = $(prefix + "-preview");
    const apply = $(prefix + "-apply");
    let latest, dirty = false, busy = false;

    function render() {
      rows.replaceChildren();
      const n = latest?.dry_run ? latest.eligible : 0;
      apply.disabled = !n;
      apply.textContent = tr(topics ? "housekeeping.topicsApply" : "housekeeping.apply", { n });
      preview.disabled = dirty;
      if (!latest) {
        summary.textContent = dirty ? tr("housekeeping.unsaved") : "";
        return;
      }
      const counts = Object.entries(latest.skipped_by_reason).map(([key, count]) =>
        tr("housekeeping.reason", { label: tr(`housekeeping.${key}`), count }));
      const headline = latest.dry_run ? tr("housekeeping.ready", { n }) :
        tr(topics ? "housekeeping.topicsResult" : "housekeeping.result", { n: latest.resolved });
      summary.textContent = [headline, ...counts].join(" · ");
      for (const row of latest[list]) {
        const item = document.createElement("article");
        item.textContent = row.project_id + " / " + row.thread_id;
        const detail = document.createElement("small");
        const reason = row.decision === "resolved" ? "resolved" : row.reason;
        detail.textContent = [tr(`housekeeping.${reason}`), ...(topics ? [] : [tr(`housekeeping.${row.workspace}`)]),
          tr("housekeeping.age", { n: Math.floor(row.activity_age_days) })].join(" · ");
        item.append(detail);
        rows.append(item);
      }
    }

    async function run(action) {
      if (busy) return;
      busy = fields.disabled = true;
      const selected = latest?.[list].filter(row => row.decision === "eligible").map(row => row.thread_id);
      latest = null;
      render();
      summary.textContent = tr("disk.loading");
      try {
        if (action === "load" || action === "save") {
          const settings = { auto: form.elements.auto.checked, cooldown_days: form.elements.cooldown_days.valueAsNumber };
          const policy = await apiJson("/api/hygiene/policy", action === "save" ?
            { method: "PATCH", body: JSON.stringify({ [section]: settings }) } : {});
          form.elements.auto.checked = policy[section].auto;
          form.elements.cooldown_days.value = policy[section].cooldown_days;
          dirty = false;
        }
        const body = action === "apply" ? { apply: true, thread_ids: selected } : {};
        latest = await apiJson("/api/hygiene/" + endpoint, { method: "POST", body: JSON.stringify(body) });
        render();
      } catch (err) {
        summary.textContent = err.message;
      } finally {
        busy = fields.disabled = false;
      }
    }
    new MutationObserver(() => {
      if (panel.open && !busy && latest) render();
    }).observe(document.documentElement, { attributes: true, attributeFilter: ["lang"] });
    form.addEventListener("input", () => { dirty = true; latest = null; render(); });
    form.addEventListener("submit", event => { event.preventDefault(); void run("save"); });
    preview.onclick = () => run("preview");
    apply.onclick = () => {
      if (latest?.dry_run && latest.eligible && confirm(tr(topics ? "housekeeping.topicsConfirm" : "housekeeping.confirm", { n: latest.eligible }))) void run("apply");
    };
    return run;
  }

  function diskPolicyFromForm(form) {
    const policy = {};
    for (const input of form.querySelectorAll("input[name]")) {
      policy[input.name] = input.type === "checkbox" ? input.checked : input.valueAsNumber;
    }
    return policy;
  }

  function wireIdleCompact() {
    const panel = $("idle-compact-panel");
    const form = $("idle-compact-form");
    const fields = form.querySelector("fieldset");
    const status = $("idle-compact-status");
    const hint = $("idle-compact-window-hint");
    const { window_enabled: toggle, window_start: start, window_end: end } = form.elements;
    let latest, busy = false;

    function syncWindow() {
      for (const input of [start, end]) {
        input.disabled = !toggle.checked;
        input.required = toggle.checked;
      }
    }
    toggle.addEventListener("change", () => {
      if (toggle.checked) {
        start.value ||= "02:00";
        end.value ||= "06:00";
      }
      syncWindow();
      renderStatus();
    });

    function renderStatus() {
      if (!latest) return;
      const { policy, server_timezone: zone } = latest;
      hint.textContent = tr("idleCompact.windowHint", { zone });
      const time = value => value ? new Date(value).toLocaleString() : tr("idleCompact.never");
      const history = tr("idleCompact.status", { scan: time(latest.last_scan_at), compact: time(latest.last_compacted_at) });
      status.textContent = latest.active_compacts ? tr("idleCompact.running")
        : latest.last_error ? tr("idleCompact.failed")
        : !policy.enabled ? tr("idleCompact.off")
        : latest.outside_window ? tr("idleCompact.outside", {
            start: policy.window_start, end: policy.window_end, zone
          }) + " · " + history
        : history;
      if (!state.approvalDecisions) status.textContent += " · " + tr("idleCompact.sso");
    }

    async function refresh(policy) {
      if (busy) return;
      busy = fields.disabled = true;
      try {
        latest = await apiJson("/api/settings/idle-compact", policy && { method: "PUT", body: JSON.stringify(policy) });
        for (const [name, value] of Object.entries(latest.policy)) {
          if (name === "enabled") form.elements[name].checked = value;
          else form.elements[name].value = name === "min_ratio" ? Number((value * 100).toFixed(10)) : value;
        }
        start.value = latest.policy.window_start || "";
        end.value = latest.policy.window_end || "";
        toggle.checked = Boolean(start.value && end.value);
        syncWindow();
        renderStatus();
        if (policy) toast(tr("idleCompact.saved"));
      } catch (err) {
        status.textContent = tr(err.status === 403 ? "idleCompact.denied" : "idleCompact.unavailable");
      } finally {
        fields.disabled = !latest || !state.approvalDecisions;
        busy = false;
      }
    }
    new MutationObserver(renderStatus).observe(document.documentElement, { attributes: true, attributeFilter: ["lang"] });
    panel.addEventListener("toggle", () => { if (panel.open) void refresh(); });
    form.addEventListener("submit", event => {
      event.preventDefault();
      if (toggle.checked && start.value === end.value) {
        status.textContent = tr("idleCompact.equalTimes");
        return;
      }
      const inputs = form.elements;
      void refresh({
        enabled: inputs.enabled.checked,
        idle_minutes: inputs.idle_minutes.valueAsNumber,
        min_tokens: inputs.min_tokens.valueAsNumber,
        min_ratio: inputs.min_ratio.valueAsNumber / 100,
        cooldown_minutes: inputs.cooldown_minutes.valueAsNumber,
        window_start: toggle.checked ? start.value : "",
        window_end: toggle.checked ? end.value : "",
      });
    });
  }

  function wireGuardrails() {
    const panel = $("guard-panel");
    const form = $("guard-form");
    const fields = form.querySelector("fieldset");
    const status = $("guard-status");
    let latest, busy = false;
    function render() {
      if (!latest) return;
      const time = value => value && !value.startsWith("0001-") ? new Date(value).toLocaleString() : tr("idleCompact.never");
      status.textContent = [
        latest.last_error && tr("guard.problem"),
        !latest.policy.enabled && tr("idleCompact.off"),
        tr("guard.coverage", { active: latest.active, bridge: latest.server_only_bridge,
          scan: time(latest.last_scan), usage: time(latest.last_accounting),
          pct: Math.round(latest.telemetry_coverage * 100) }),
        !state.approvalDecisions && tr("idleCompact.sso"),
      ].filter(Boolean).join(" · ");
      $("guard-trips").replaceChildren(...(latest.recent_trips || []).slice(0, 5).map(item => {
        const row = document.createElement("li");
        row.textContent = [time(item.at), tr(`guard.trip.${item.kind}`),
          tr(item.acknowledged ? "guard.acknowledged" : "guard.paused")].join(" · ");
        return row;
      }));
    }
    async function refresh(policy) {
      if (busy) return;
      busy = fields.disabled = true;
      try {
        latest = await apiJson("/api/settings/guardrails", policy && { method: "PUT", body: JSON.stringify(policy) });
        for (const [key, value] of Object.entries(latest.policy)) {
          if (key === "enabled") form.elements[key].checked = value;
          else form.elements[key].value = value;
        }
        render();
        if (policy) toast(tr("guard.saved"));
      } catch (err) {
        status.textContent = tr(err.status === 403 ? "idleCompact.denied" : err.status === 400 ? "guard.invalid" : "idleCompact.unavailable");
      } finally {
        fields.disabled = !latest || !state.approvalDecisions;
        busy = false;
      }
    }
    new MutationObserver(render).observe(document.documentElement, { attributes: true, attributeFilter: ["lang"] });
    panel.addEventListener("toggle", () => { if (panel.open) void refresh(); });
    form.addEventListener("submit", event => { event.preventDefault(); void refresh(diskPolicyFromForm(form)); });
  }

  function wireDiskPanel() {
    wireIdleCompact();
    wireGuardrails();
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
    function render({ snapshot, last, running, policy, retention, retention_failed }, translateOnly = false) {
      form.classList.toggle("hidden", !state.approvalDecisions);
      $("disk-sso").hidden = state.approvalDecisions;
      fields.disabled = running;
      for (const [name, value] of Object.entries(translateOnly ? {} : policy)) {
        if (typeof value === "boolean") form.elements[name].checked = value;
        else form.elements[name].value = value;
      }
      const summary = $("disk-summary");
      const preview = $("retention-summary");
      preview.textContent = tr(retention_failed ? "disk.failed" : "disk.loading");
      if (retention) {
        const { compact, backups } = retention;
        const values = {
          dbBytes: retention.db_bytes, walBytes: retention.wal_bytes, freePages: retention.freelist_bytes,
          managed: backups.managed_bytes, unmanaged: backups.unmanaged_bytes,
        };
        const estimate = tr("disk.estimate", {
          n: compact.messages, size: size(compact.bytes),
          copies: backups.candidates, bytes: size(backups.reclaimable_bytes),
        });
        preview.innerHTML = `<dl>${Object.entries(values).map(([k, v]) =>
          `<dt>${tr(`disk.${k}`)}</dt><dd>${size(v)}</dd>`).join("")}</dl><p>${escHtml(estimate)}</p>`;
      }
      $("disk-compact").disabled = !retention?.compact.messages;
      $("disk-rotate-backups").disabled = !retention?.backups.candidates;
      const rows = $("disk-rows");
      rows.replaceChildren();
      summary.dataset.lastMode = last?.mode || "";
      summary.textContent = tr("disk.loading");
      if (!snapshot) return;
      const { used, free, sizes, tmp } = snapshot;
      const list = snapshot.rows || [];
      const stats = { used, free, ...sizes };
      const keys = ["used", "free", "total", "worktrees", "tmp", "archive", "backups", "uploads", "db"];
      const eligible = list.filter(row => row.reason === "eligible").length;
      const next = tr("disk.next", {
        n: eligible, skipped: list.length - eligible, orphans: list.filter(row => row.status === "orphan").length,
        tmp: tmp.eligible, size: size(tmp.bytes), held: tmp.skipped,
      });
      const lastText = last ? tr("disk.last", {
        time: new Date(last.at).toLocaleString(), mode: tr(`disk.${last.mode}`),
        n: last.mode === "dry" ? last.eligible : last.removed, expired: last.expired,
        tmp: (last.mode === "dry" ? last.tmp?.eligible : last.tmp?.removed) || 0, skipped: last.skipped || 0,
      }) : tr("disk.never");
      summary.innerHTML = `<p>${tr("disk.root")} · ${new Date(snapshot.at).toLocaleString()}</p>
        <progress max="${used + free || 1}" value="${used}"></progress>
        <dl>${keys.map(k => `<dt>${tr(`disk.${k}`)}</dt><dd>${size(stats[k])}</dd>`).join("")}</dl>
        <p>${snapshot.partial ? tr("disk.partial") : ""} ${escHtml(lastText)} ${last?.failed ? tr("disk.failed") : ""}</p>
        <strong>${running ? tr("disk.loading") : escHtml(next)}</strong>`;
      if (!list.length) rows.textContent = tr("disk.empty");
      for (const row of list) {
        const item = document.createElement("article");
        const reason = tr(`disk.${row.reason === "archive" ? "blocked" : row.reason}`);
        item.textContent = size(row.bytes) + " · " + (row.title || row.thread);
        const detail = document.createElement("small");
        detail.textContent = [row.project, row.title && row.thread, row.status && tr(`disk.${row.status}`), reason].filter(Boolean).join(" · ");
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
      void refresh({ mode: "settings", policy: diskPolicyFromForm(form) });
    });
    $("disk-dry").onclick = () => refresh({ mode: "dry" });
    $("disk-retention-preview").onclick = () => refresh({ mode: "retention" });
    $("disk-compact").onclick = () => {
      if (confirm(tr("disk.confirmCompact"))) void refresh({ mode: "compact" });
    };
    $("disk-rotate-backups").onclick = () => {
      if (confirm(tr("disk.confirmRotate"))) void refresh({ mode: "rotate-backups" });
    };
    $("disk-real").onclick = () => {
      if (confirm(tr("disk.confirm"))) void refresh({ mode: "real" });
    };
  }

export {
  refreshHeartbeats, wireHousekeeping, wireDiskPanel, newWorkspaceRequest, hasNoInstalledDrivers, resetNewWorkspacePanel, toggleNewWorkspacePanel,
  createWorkspace, refreshWorkspaceSuggestions, availableRuntime, renderProjectRuntimeFields, openProjectModal,
  ppApprovalRuleSettingsOpen, refreshProjectPageApprovalRules, createProjectPageCustomApprovalRule,
  setProjectPageRepoEditor, changeProjectPageRepo, loadProjectPageSettings, saveProjectPageSettings, renderFallbackSettings,
  deleteProjectById, submitProjectForm, applyRuntimeToAllProjects, renderProjectRole, applyNewProjectDefault, renderNewProjectDefault,
};

function refreshHeartbeats() {
  if ($("heartbeat-panel")?.open) ppSettingsSession?.refreshHeartbeats?.();
}

function bindHeartbeats(session) {
  const panel = $("heartbeat-panel");
  const list = $("heartbeat-list");
  const form = $("heartbeat-form");
  const fields = form.querySelector("fieldset");
  const create = $("heartbeat-new");
  const trigger = $("heartbeat-trigger");
  const seconds = $("heartbeat-seconds");
  const driver = $("heartbeat-driver");
  driver.replaceChildren(new Option(tr("heartbeat.go"), ""),
    ...state.catalog.drivers.filter(d => ["codex", "claude", "pi"].includes(d.id) && d.available !== false)
      .map(d => new Option(d.id, d.id)));
  const model = $("heartbeat-model");
  const root = `/api/projects/${encodeURIComponent(session.id)}/schedules`;
  let editing = null, seq = 0, busy = false;
  list.replaceChildren();
  create.disabled = fields.disabled = !state.approvalDecisions;
  form.hidden = true;
  create.hidden = false;

  function sync() {
    seconds.closest("label").hidden = seconds.disabled = trigger.value !== "interval";
    model.closest("label").hidden = model.disabled = !driver.value;
  }
  trigger.onchange = driver.onchange = sync;
  function edit(row) {
    if (!state.approvalDecisions || busy) return;
    editing = row;
    $("heartbeat-name").value = row?.name || "";
    $("heartbeat-enabled").checked = !!row?.enabled;
    trigger.value = row?.event_kind || "interval";
    seconds.value = row?.interval_seconds || 3600;
    driver.value = row?.driver || "";
    model.value = row?.model || "";
    form.hidden = false;
    create.hidden = true;
    sync();
    $("heartbeat-name").focus();
  }
  function close() {
    form.hidden = true;
    create.hidden = false;
    editing = null;
  }
  async function change(method, path, body) {
    if (busy || !state.approvalDecisions || !settingsSessionCurrent(session)) return;
    busy = fields.disabled = create.disabled = true;
    try {
      await apiJson(root + path, { method, body: JSON.stringify(body) });
      if (settingsSessionCurrent(session) && !path.endsWith("/run")) close();
    } catch (error) {
      if (settingsSessionCurrent(session)) settingsToast(error.message);
    } finally {
      if (settingsSessionCurrent(session)) {
        busy = false;
        fields.disabled = create.disabled = !state.approvalDecisions;
        void refresh();
      }
    }
  }
  create.onclick = () => edit(null);
  $("heartbeat-cancel").onclick = close;
  form.onsubmit = event => {
    event.preventDefault();
    const interval = trigger.value === "interval";
    void change(editing ? "PATCH" : "POST", editing ? "/" + editing.id : "", {
      expected_revision: editing?.revision, name: $("heartbeat-name").value.trim(),
      enabled: $("heartbeat-enabled").checked, trigger_kind: interval ? "interval" : "event",
      interval_seconds: interval ? Number(seconds.value) : null, event_kind: interval ? null : trigger.value,
      driver: driver.value, model: driver.value ? model.value.trim() : "",
    });
  };

  async function refresh() {
    if (!settingsSessionCurrent(session) || !panel.open) return;
    const request = ++seq;
    try {
      const { schedules } = await apiJson(root);
      if (request !== seq || !settingsSessionCurrent(session)) return;
      list.replaceChildren();
      for (const row of schedules) {
        const card = document.createElement("article");
        const enabled = tr(row.enabled ? "heartbeat.enabled" : "heartbeat.disabled");
        const when = row.event_kind ? tr(`heartbeat.${row.event_kind}`) :
          tr("heartbeat.every", { seconds: row.interval_seconds });
        const next = row.next_due_at ? new Date(row.next_due_at).toLocaleString() :
          tr(row.enabled ? "heartbeat.onChange" : "heartbeat.disabled");
        const last = row.last_status ? tr(`heartbeat.${row.last_status}`) : "—";
        card.innerHTML = `<strong>${escHtml(row.name)}</strong> · ${escHtml(enabled)}
          <p>${escHtml(when)} · ${tr("heartbeat.next")} ${escHtml(next)}</p>
          <p>${tr("heartbeat.last")} ${escHtml(last)} ${escHtml(row.last_error)}</p>
          <div class="disk-actions"></div>
          <details><summary>${tr("heartbeat.recent")}</summary><ol></ol></details>`;
        const path = "/" + row.id;
        const revision = { expected_revision: row.revision };
        for (const [key, action] of [
          ["run", () => change("POST", path + "/run", revision)],
          ["edit", () => edit(row)],
          ["delete", () => confirm(tr("heartbeat.confirm")) && change("DELETE", path, revision)],
        ]) {
          const button = document.createElement("button");
          button.type = "button";
          button.className = "btn btn-sm";
          button.dataset.heartbeat = key;
          button.disabled = !state.approvalDecisions || (key === "run" && !row.enabled);
          button.textContent = tr(`heartbeat.${key}`);
          button.onclick = action;
          card.querySelector(".disk-actions").append(button);
        }
        const history = card.querySelector("details");
        history.ontoggle = async () => {
          if (!history.open) return;
          const items = history.querySelector("ol");
          try {
            const { runs } = await apiJson(root + path + "/runs");
            items.replaceChildren();
            for (const run of runs.filter(item => item.summary).slice(0, 5)) {
              const li = document.createElement("li");
              li.textContent = new Date(run.started_at).toLocaleString() + " · " + run.summary;
              items.append(li);
            }
            if (!items.childElementCount) items.textContent = tr("heartbeat.none");
          } catch (error) { items.textContent = error.message; }
        };
        list.append(card);
      }
    } catch (error) {
      if (request === seq && settingsSessionCurrent(session)) list.textContent = error.message;
    }
  }
  panel.ontoggle = session.refreshHeartbeats = refresh;
  void refresh();
}
