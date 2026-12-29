import { runtimeDrivers } from "./bridges.js";
import {
  state, escHtml, i18n, tr, conversationPanes, CONTEXT_RING_CIRCUMFERENCE, EFFORT_ORDER, EFFORT_LABEL_KEYS,
  findThread, storeThread, threadApiPath, isChatThread,
} from "./state.js";
import { chatModeRenderCaption, chatModeNormalize } from "./chat-mode.js";
import { isThreadRunning } from "./thread-status.js";
import { toast } from "./markdown.js";
import { apiJson } from "./format.js";
import { renderSidebarThreads, getActiveThread } from "./sidebar-threads.js";
import { syncActiveProjectSnapshot } from "./data.js";
import { renderComposerQueue, renderComposerSlashMenu } from "./composer.js";
import { closeWorkerGitMenu } from "./git-bar.js";


  function switchSlashDriver(pane, argument) {
    const thread = getActiveThread(pane);
    if (!thread) return;
    const driver = runtimeDrivers(thread).find((entry) => entry.id === argument.toLowerCase());
    if (!driver || driver.available === false || driver.id === composerRuntime(thread).driver) {
      openRuntimePicker(pane);
    } else {
      void commitComposerRuntime(pane, driver.id, driver.models?.[0]?.id ?? "");
    }
  }

  const runtimeNames = { agy: "Agy", codex: "Codex", claude: "Claude", pi: "Pi" };
  const runtimeName = (id) => runtimeNames[id] || id;

  function findCatalogDriver(driverId, thread) {
    return runtimeDrivers(thread).find((d) => d.id === driverId) || null;
  }

  function isGroupedEffortModel(modelEntry) {
    return Boolean(modelEntry?.effort_models && Object.keys(modelEntry.effort_models).length > 0);
  }

  function findCatalogModel(driverId, modelId, thread) {
    const driver = findCatalogDriver(driverId, thread);
    const models = driver?.models || [];
    const target = String(modelId ?? "");
    for (const entry of models) {
      if (entry.id === target) {
        if (isGroupedEffortModel(entry)) {
          const match = Object.entries(entry.effort_models).find(([, variantId]) => variantId === target);
          return { model: entry, variantEffort: match ? match[0] : (entry.default_effort || "") };
        }
        return { model: entry, variantEffort: "" };
      }
    }
    if (!target) return null;
    for (const entry of models) {
      if (!isGroupedEffortModel(entry)) continue;
      const match = Object.entries(entry.effort_models).find(([, variantId]) => variantId === target);
      if (match) return { model: entry, variantEffort: match[0] };
    }
    return null;
  }

  function nearestEffort(effort, supported) {
    if (!effort || !Array.isArray(supported) || !supported.length) return "";
    if (supported.includes(effort)) return effort;
    const targetIdx = EFFORT_ORDER.indexOf(effort);
    if (targetIdx < 0) return "";
    let best = "";
    let bestDist = Infinity;
    let bestIdx = Infinity;
    for (const candidate of supported) {
      const idx = EFFORT_ORDER.indexOf(candidate);
      if (idx < 0) continue;
      const dist = Math.abs(idx - targetIdx);
      // Tie-break downward so clamping never unexpectedly escalates reasoning cost.
      if (dist < bestDist || (dist === bestDist && idx < bestIdx)) {
        best = candidate;
        bestDist = dist;
        bestIdx = idx;
      }
    }
    return best;
  }

  function supportedEffortsForModel(driverId, modelId, thread) {
    const found = findCatalogModel(driverId, modelId ?? "", thread);
    if (found?.model && Array.isArray(found.model.efforts)) return found.model.efforts;
    return supportedEffortsForDriver(driverId, thread);
  }

  function resolveGroupedModelVariant(modelEntry, preferredEffort) {
    const efforts = Array.isArray(modelEntry?.efforts) ? modelEntry.efforts : [];
    const map = modelEntry?.effort_models || {};
    if (preferredEffort && map[preferredEffort]) {
      return { model: map[preferredEffort], effort: preferredEffort };
    }
    if (preferredEffort) {
      const clamped = nearestEffort(preferredEffort, efforts);
      if (clamped && map[clamped]) {
        return { model: map[clamped], effort: clamped };
      }
    }
    const fallbackEffort = modelEntry?.default_effort && map[modelEntry.default_effort]
      ? modelEntry.default_effort
      : (efforts.find((tier) => map[tier]) || "");
    return {
      model: (fallbackEffort && map[fallbackEffort]) || modelEntry?.id || "",
      effort: fallbackEffort,
    };
  }

  function resolveModelSelection(driverId, clickedModelId, prevRuntime, thread) {
    const prevFound = prevRuntime ? findCatalogModel(prevRuntime.driver, prevRuntime.model ?? "", thread) : null;
    const prevTier = prevFound && isGroupedEffortModel(prevFound.model)
      ? (prevFound.variantEffort || "")
      : String(prevRuntime?.effort || "");
    const targetFound = findCatalogModel(driverId, clickedModelId ?? "", thread);
    if (targetFound && isGroupedEffortModel(targetFound.model)) {
      if (prevRuntime && prevRuntime.driver === driverId && prevFound?.model?.id === targetFound.model.id) {
        return { driver: driverId, model: prevRuntime.model, effort: "" };
      }
      const resolved = resolveGroupedModelVariant(targetFound.model, prevTier);
      return { driver: driverId, model: resolved.model, effort: "" };
    }
    const efforts = supportedEffortsForModel(driverId, clickedModelId ?? "", thread);
    const rawPrevEffort = String(prevRuntime?.effort || "");
    const nextEffort = efforts.length && rawPrevEffort ? nearestEffort(rawPrevEffort, efforts) : "";
    return { driver: driverId, model: clickedModelId ?? "", effort: nextEffort };
  }

  function groupedVariantEffort(found, explicitEffort) {
    if (!found || !isGroupedEffortModel(found.model)) return "";
    const raw = String(explicitEffort || "");
    if (raw && found.model.effort_models?.[raw]) return raw;
    return found.variantEffort || found.model.default_effort || "";
  }

  function composerRuntime(thread) {
    const draft = state.composerOptionsByThread[thread.id];
    const driver = draft?.driver || thread.driver;
    const model = draft && draft.model !== undefined ? draft.model : thread.model;
    const found = findCatalogModel(driver, model ?? "", thread);
    if (found && isGroupedEffortModel(found.model)) {
      const legacyEffort = draft?.effortSet ? String(draft.effort || "") : String(thread.effort || "");
      const effectiveEffort = legacyEffort && found.model.effort_models?.[legacyEffort] ? legacyEffort : "";
      return { driver, model, effort: effectiveEffort, effortSet: Boolean(draft?.effortSet) };
    }
    const efforts = supportedEffortsForModel(driver, model ?? "", thread);
    let effort = draft?.effortSet ? String(draft.effort || "") : String(thread.effort || "");
    if (effort && !efforts.includes(effort)) effort = nearestEffort(effort, efforts);
    return { driver, model, effort, effortSet: Boolean(draft?.effortSet) };
  }

  function usesDraftRuntime(thread) {
    // A send or Run Next can start a turn before the running event reaches this tab.
    return isThreadRunning(thread) || state.busyComposers.has(thread.id) ||
      Boolean(state.composerOptionsByThread[thread.id]);
  }

  function isRuntimeSaving(threadId) {
    return Boolean(threadId && (state.runtimePatches?.has(threadId) || state.effortPatches?.has(threadId)));
  }

  function formatRuntimeModelName(driver, model, found) {
    if (!model) return tr("usage.defaultModel");
    const rawLabel = found?.model?.label ? String(found.model.label).trim() : "";
    if (!rawLabel) return model;
    const prefix = `${runtimeName(driver)} `;
    if (rawLabel.length > prefix.length && rawLabel.toLowerCase().startsWith(prefix.toLowerCase())) {
      const stripped = rawLabel.slice(prefix.length).trim();
      if (stripped) return stripped;
    }
    return rawLabel;
  }

  function formatRuntimeTriggerLabel(driver, model, effort, thread) {
    if (thread && !findCatalogDriver(driver, thread)) {
      const label = tr("usage.unavailable");
      return { modelName: label, activeEffort: "", effortLabel: "", label, missing: true };
    }
    const found = findCatalogModel(driver, model ?? "", thread);
    const modelName = formatRuntimeModelName(driver, model ?? "", found);
    if (found && isGroupedEffortModel(found.model)) {
      const activeEffort = groupedVariantEffort(found, effort);
      const effortLabel = activeEffort ? effortDisplayLabel(activeEffort) : "";
      const label = effortLabel
        ? `${runtimeName(driver)} · ${modelName} · ${effortLabel}`
        : `${runtimeName(driver)} · ${modelName}`;
      return { modelName, activeEffort, effortLabel, label };
    }
    const efforts = supportedEffortsForModel(driver, model ?? "", thread);
    const activeEffort = efforts.includes(String(effort || "")) ? String(effort || "") : "";
    const effortLabel = activeEffort ? effortDisplayLabel(activeEffort) : "";
    const label = effortLabel
      ? `${runtimeName(driver)} · ${modelName} · ${effortLabel}`
      : `${runtimeName(driver)} · ${modelName}`;
    return { modelName, activeEffort, effortLabel, label };
  }

  function renderRuntimePicker(pane, thread) {
    const trigger = pane.el("btn-runtime-picker");
    if (isChatThread(thread)) chatModeRenderCaption(pane, thread);
    const blind = thread.pin_runtime && !thread.driver;
    trigger.classList.toggle("hidden", Boolean(blind));
    if (blind) {
      closeRuntimePicker(pane);
      return;
    }
    const { driver, model, effort } = composerRuntime(thread);
    const { modelName, activeEffort, effortLabel, label, missing } = formatRuntimeTriggerLabel(driver, model, effort, thread);
    const available = runtimeDrivers(thread).some((entry) => entry.available !== false);
    const draftOnly = isThreadRunning(thread) || Boolean(state.composerOptionsByThread[thread.id]);
    trigger.dataset.driver = missing ? "" : driver;
    trigger.dataset.effort = activeEffort;
    trigger.querySelector(".runtime-picker-driver").textContent = missing ? "" : `${runtimeName(driver)} · `;
    trigger.querySelector(".runtime-picker-model").textContent = modelName;
    const effortBadge = trigger.querySelector(".runtime-picker-effort-badge");
    if (effortBadge) {
      effortBadge.classList.toggle("hidden", !effortLabel);
      const effortValue = effortBadge.querySelector(".runtime-picker-effort-value");
      if (effortValue) effortValue.textContent = effortLabel;
    }
    trigger.disabled = !available;
    trigger.title = !available ? `${label}\n${tr("project.cliSetup")}`
      : draftOnly ? `${label}\n${tr("runtimePicker.nextMessage")}` : label;
    trigger.setAttribute("aria-label", label);
    if (pane.runtimePicker?.threadId !== thread.id || !available) closeRuntimePicker(pane);
    else renderRuntimeOptions(pane);
  }

  function positionRuntimePicker(pane) {
    if (!pane.runtimePicker) return;
    const anchor = pane.el("btn-runtime-picker").getBoundingClientRect();
    const footer = pane.el("composer-wrap").getBoundingClientRect();
    const menu = pane.el("runtime-picker-menu");
    const viewport = window.visualViewport;
    const top = viewport?.offsetTop || 0;
    const left = viewport?.offsetLeft || 0;
    const edge = 12;
    const gap = 6;
    const minLeft = Math.max(footer.left, left) + edge;
    const maxRight = Math.min(footer.right, left + (viewport?.width || window.innerWidth)) - edge;
    const width = Math.max(0, Math.min(352, maxRight - minLeft));
    const x = Math.min(Math.max(anchor.left, minLeft), maxRight - width);
    const bottom = Math.min(anchor.top, top + (viewport?.height || window.innerHeight)) - gap;
    menu.style.setProperty("--runtime-picker-width", `${width}px`);
    menu.style.setProperty("--runtime-picker-left", `${x - footer.left}px`);
    menu.style.setProperty("--runtime-picker-bottom", `${footer.bottom - bottom}px`);
    menu.style.setProperty("--runtime-picker-space", `${Math.max(0, bottom - top - 8)}px`);
  }

  function renderRuntimeEffort(pane, thread, runtime, driver) {
    const section = pane.el("runtime-picker-effort");
    const group = pane.el("runtime-picker-effort-group");
    if (!section || !group) return;
    const previewModel = runtime.driver === driver.id ? (runtime.model ?? "") : (driver.models?.[0]?.id ?? "");
    const found = findCatalogModel(driver.id, previewModel, thread);
    const grouped = Boolean(found && isGroupedEffortModel(found.model));
    const efforts = supportedEffortsForModel(driver.id, previewModel, thread);
    if (!efforts.length) {
      section.classList.add("hidden");
      if (pane.runtimePicker.effortKey !== "") {
        group.replaceChildren();
        pane.runtimePicker.effortKey = "";
      }
      return;
    }
    section.classList.remove("hidden");
    let activeEffort;
    if (grouped) {
      activeEffort = groupedVariantEffort(found, runtime.driver === driver.id ? runtime.effort : "") || efforts[0];
    } else {
      const rawEffort = runtime.driver === driver.id ? String(runtime.effort || "") : "";
      activeEffort = efforts.includes(rawEffort) ? rawEffort : "";
    }
    const effortKey = JSON.stringify([driver.id, previewModel, grouped, activeEffort, efforts, i18n?.getLang()]);
    if (effortKey === pane.runtimePicker.effortKey) return;
    pane.runtimePicker.effortKey = effortKey;

    const wasFocused = group.contains(document.activeElement);
    const focusedEffort = document.activeElement?.dataset?.effort;
    const saving = isRuntimeSaving(thread.id);
    const items = grouped ? efforts : ["", ...efforts];
    group.innerHTML = items.map((value) => {
      const selected = value === activeEffort;
      const label = effortDisplayLabel(value);
      return `<button type="button" class="runtime-picker-effort-btn" role="radio" data-effort="${escHtml(value)}"
        tabindex="${selected ? 0 : -1}" aria-checked="${selected}" title="${escHtml(tr("composer.effortLabel", { level: label }))}" ${saving ? "disabled" : ""}>${escHtml(label)}</button>`;
    }).join("");
    if (wasFocused) {
      const next = Array.from(group.children).find((entry) => entry.dataset.effort === focusedEffort)
        || group.querySelector('[aria-checked="true"]')
        || group.firstElementChild;
      next?.focus({ preventScroll: true });
    }
  }

  function renderRuntimeOptions(pane) {
    const thread = getActiveThread(pane);
    if (!thread || !pane.runtimePicker) return;
    const runtime = composerRuntime(thread);
    const driver = runtimeDrivers(thread).find((entry) => entry.id === pane.runtimePicker.driverId);
    if (!driver) return;
    const query = pane.el("runtime-picker-filter").value.trim().toLowerCase();
    const key = JSON.stringify([runtime.driver, runtime.model, driver.id, query, i18n?.getLang()]);
    if (key !== pane.runtimePicker.optionsKey) {
      pane.runtimePicker.optionsKey = key;

      const defaultModel = tr("usage.defaultModel");
      const defaultBadge = tr("runtimePicker.default");
      const models = (driver.models || []).slice();
      const rawCurrent = runtime.driver === driver.id ? (runtime.model ?? "") : null;
      const currentFound = rawCurrent !== null ? findCatalogModel(driver.id, rawCurrent, thread) : null;
      const currentOptionId = currentFound ? currentFound.model.id : rawCurrent;
      if (rawCurrent && !currentFound) {
        models.push({ id: rawCurrent, label: rawCurrent });
      }
      const matches = models.filter(({ id, label, effort_models: effortModels }) => {
        const variantIds = effortModels ? Object.values(effortModels) : [];
        const searchable = id ? [id, label, ...variantIds] : [label, defaultModel, defaultBadge];
        return searchable.some((value) => value.toLowerCase().includes(query));
      });
      const highlighted = matches.find(({ id }) => id === currentOptionId) || matches[0];
      const list = pane.el("runtime-picker-models");
      const wasFocused = list.contains(document.activeElement);
      const focusedModel = document.activeElement?.dataset.model;
      list.innerHTML = matches.map(({ id, label }) => `
        <button type="button" class="runtime-picker-option" role="option" data-model="${escHtml(id)}"
          tabindex="${id === highlighted?.id ? 0 : -1}" aria-selected="${id === currentOptionId}" title="${escHtml(id || defaultModel)}">
          <span class="runtime-picker-option-label">${escHtml(id ? label : defaultModel)}</span>
          ${id === "" ? `<span class="runtime-picker-default">${escHtml(defaultBadge)}</span>` : ""}
          ${id === currentOptionId ? '<span class="runtime-picker-check" aria-hidden="true">✓</span>' : ""}
        </button>`).join("");
      pane.el("runtime-picker-empty").classList.toggle("hidden", matches.length > 0);
      list.classList.toggle("hidden", matches.length === 0);
      if (wasFocused) {
        const option = Array.from(list.children).find((entry) => entry.dataset.model === focusedModel);
        focusRuntimeOption(pane, option || list.querySelector('[tabindex="0"]'));
      }
    }
    renderRuntimeEffort(pane, thread, runtime, driver);
    if (isRuntimeSaving(thread.id)) setRuntimePickerSaving(pane, true);
  }

  function selectRuntimeDriver(pane, driver) {
    pane.runtimePicker.driverId = driver.id;
    const tabs = pane.el("runtime-picker-tabs");
    for (const tab of tabs.children) {
      const selected = tab.dataset.driver === driver.id;
      tab.setAttribute("aria-selected", String(selected));
      tab.tabIndex = selected ? 0 : -1;
    }
    pane.el("runtime-picker-panel").setAttribute("aria-labelledby", `${pane.el("runtime-picker-tabs").id}-${driver.id}`);
    const filter = pane.el("runtime-picker-filter");
    filter.value = "";
    filter.classList.toggle("hidden", (driver.models?.length || 0) <= 8);
    const runtime = composerRuntime(getActiveThread(pane));
    pane.el("runtime-picker-custom").classList.toggle("hidden", !!getActiveThread(pane)?.bridge_id || (!driver.supports_custom_model && driver.id !== "pi"));
    pane.el("runtime-picker-custom-model").value = runtime.driver === driver.id && runtime.model?.includes("/")
      ? runtime.model : "";
    renderRuntimeOptions(pane);
    positionRuntimePicker(pane);
    pane.el("runtime-picker-models").scrollTop = 0;
    tabs.querySelector(`[data-driver="${CSS.escape(driver.id)}"]`)?.focus({ preventScroll: true });
  }

  function openRuntimePicker(pane) {
    const thread = getActiveThread(pane);
    if (!thread || pane.el("btn-runtime-picker").disabled) return;
    const runtime = composerRuntime(thread);
    const drivers = runtimeDrivers(thread).filter(
      (driver) => driver.id !== "agy" || driver.available !== false || runtime.driver === "agy"
    );
    const installed = drivers.filter((driver) => driver.available !== false);
    const selected = installed.find((driver) => driver.id === runtime.driver) || installed[0];
    if (!selected) return;

    renderComposerSlashMenu(pane, true);
    for (const p of Object.values(conversationPanes)) {
      if (p !== pane) closeRuntimePicker(p);
    }
    closeWorkerGitMenu(pane);
    pane.runtimePicker = { threadId: thread.id, optionsKey: "", effortKey: "" };
    const menu = pane.el("runtime-picker-menu");
    const hint = pane.el("runtime-picker-hint");
    const unavailable = drivers.filter((driver) => driver.available === false && driver.id !== "agy");
    hint.classList.toggle("hidden", !unavailable.length);
    hint.textContent = !unavailable.length ? ""
      : tr("runtimePicker.installHint", { drivers: unavailable.map(({ id }) => runtimeName(id)).join(", ") });
    pane.el("runtime-picker-tabs").innerHTML = drivers.map(({ id, available }) => `
      <button type="button" class="runtime-picker-tab" id="${pane.el("runtime-picker-tabs").id}-${escHtml(id)}" data-driver="${escHtml(id)}"
        role="tab" aria-controls="${pane.el("runtime-picker-panel").id}" aria-disabled="${available === false}"
        ${available === false && id !== "agy" ? `aria-describedby="${hint.id}"` : ""}>${escHtml(runtimeName(id))}</button>`).join("");
    positionRuntimePicker(pane);
    menu.classList.remove("hidden");
    pane.el("btn-runtime-picker").setAttribute("aria-expanded", "true");
    selectRuntimeDriver(pane, selected);
    setRuntimePickerSaving(pane, isRuntimeSaving(thread.id));
  }

  function closeRuntimePicker(pane, restoreFocus = false) {
    if (!pane.runtimePicker) return;
    pane.runtimePicker = null;
    const menu = pane.el("runtime-picker-menu");
    menu.classList.add("hidden");
    menu.setAttribute("aria-busy", "false");
    const trigger = pane.el("btn-runtime-picker");
    trigger.setAttribute("aria-expanded", "false");
    if (restoreFocus) trigger.focus({ preventScroll: true });
  }

  function setRuntimePickerSaving(pane, saving) {
    const menu = pane.el("runtime-picker-menu");
    menu.setAttribute("aria-busy", String(saving));
    for (const control of menu.querySelectorAll("button, input")) control.disabled = saving;
  }

  async function commitComposerRuntime(pane, driver, model) {
    const thread = getActiveThread(pane);
    if (!thread || isRuntimeSaving(thread.id)) return;
    const picker = pane.runtimePicker;
    const prev = composerRuntime(thread);
    const resolved = resolveModelSelection(driver, model, prev, thread);
    if (usesDraftRuntime(thread)) {
      state.composerOptionsByThread[thread.id] = {
        ...state.composerOptionsByThread[thread.id],
        driver: resolved.driver,
        model: resolved.model,
        effort: resolved.effort,
        effortSet: prev.effortSet || resolved.effort !== String(thread.effort || ""),
      };
      renderRuntimePicker(pane, thread);
      renderContextRing(pane, thread);
      return;
    }

    state.runtimePatches.add(thread.id);
    setRuntimePickerSaving(pane, true);
    renderComposerQueue(pane);
    try {
      const payload = { driver: resolved.driver, model: resolved.model };
      if (resolved.effort !== String(thread.effort || "")) {
        payload.effort = resolved.effort;
      }
      const { thread: saved } = await apiJson(threadApiPath(thread.id), {
        method: "PATCH",
        body: JSON.stringify(payload),
      });
      const current = findThread(thread.id);
      // An older GET or PATCH response must not replace a newer thread update.
      if (current && saved.updated_at >= current.updated_at) {
        storeThread(isChatThread(current) ? { ...current, ...chatModeNormalize(saved) } : {
          ...current,
          driver: saved.driver,
          model: saved.model,
          effort: saved.effort ?? current.effort ?? "",
          pressure: saved.pressure,
          context_pressure: saved.context_pressure,
          context_tokens: saved.context_tokens ?? current.context_tokens ?? 0,
          context_window: saved.context_window ?? current.context_window ?? 0,
          updated_at: saved.updated_at,
        });
        if (!isChatThread(current)) syncActiveProjectSnapshot();
      }
      renderSidebarThreads();
      if (current && pane.activeThreadId === thread.id) {
        renderRuntimePicker(pane, findThread(thread.id));
        renderContextRing(pane, findThread(thread.id));
      }
    } catch (err) {
      toast(tr("error.failed", { msg: err.message }));
    } finally {
      state.runtimePatches.delete(thread.id);
      if (pane.activeThreadId === thread.id) {
        const wasSaving = pane.el("runtime-picker-menu").getAttribute("aria-busy") === "true";
        setRuntimePickerSaving(pane, false);
        const latest = getActiveThread(pane);
        if (latest && latest.id === thread.id) renderRuntimePicker(pane, latest);
        if (wasSaving && picker && pane.runtimePicker === picker && document.activeElement === document.body) {
          const selectedOpt = pane.el("runtime-picker-models").querySelector('[aria-selected="true"]');
          const activeTab = pane.el("runtime-picker-tabs").querySelector(`[data-driver="${CSS.escape(picker.driverId)}"]`);
          (selectedOpt || activeTab)?.focus({ preventScroll: true });
        }
        renderComposerQueue(pane);
      }
    }
  }

  function focusRuntimeOption(pane, option) {
    if (!option) return;
    const previous = pane.el("runtime-picker-models").querySelector('[tabindex="0"]');
    if (previous) previous.tabIndex = -1;
    option.tabIndex = 0;
    option.focus({ preventScroll: true });
    option.scrollIntoView({ block: "nearest" });
  }

  function wireRuntimePicker(pane) {
    const trigger = pane.el("btn-runtime-picker");
    const menu = pane.el("runtime-picker-menu");
    const tabs = pane.el("runtime-picker-tabs");
    const list = pane.el("runtime-picker-models");
    const filter = pane.el("runtime-picker-filter");
    const effortGroup = pane.el("runtime-picker-effort-group");

    trigger.addEventListener("click", () => {
      if (pane.runtimePicker) closeRuntimePicker(pane, true);
      else openRuntimePicker(pane);
    });
    document.addEventListener("click", (event) => {
      if (!pane.runtimePicker) return;
      const path = typeof event.composedPath === "function" ? event.composedPath() : [];
      const insideMenu = path.includes(menu) || menu.contains(event.target);
      const insideTrigger = path.includes(trigger) || trigger.contains(event.target);
      if (!insideMenu && !insideTrigger) closeRuntimePicker(pane);
    });
    tabs.addEventListener("click", (event) => {
      const tab = event.target.closest('[role="tab"][aria-disabled="false"]');
      if (!tab || !pane.runtimePicker || tab.dataset.driver === pane.runtimePicker.driverId) return;
      event.stopPropagation();
      selectRuntimeDriver(pane, runtimeDrivers(getActiveThread(pane)).find((driver) => driver.id === tab.dataset.driver));
    });
    filter.addEventListener("input", () => renderRuntimeOptions(pane));
    list.addEventListener("click", (event) => {
      const option = event.target.closest('[role="option"]');
      if (!option || option.disabled || !pane.runtimePicker) return;
      event.stopPropagation();
      void commitComposerRuntime(pane, pane.runtimePicker.driverId, option.dataset.model);
    });
    effortGroup?.addEventListener("click", (event) => {
      const option = event.target.closest('[role="radio"]');
      if (!option || option.disabled || !pane.runtimePicker) return;
      event.stopPropagation();
      void commitComposerEffort(pane, option.dataset.effort ?? "");
    });
    effortGroup?.addEventListener("focusout", (event) => {
      if (effortGroup.contains(event.relatedTarget)) return;
      const checked = effortGroup.querySelector('[aria-checked="true"]') || effortGroup.firstElementChild;
      for (const radio of effortGroup.querySelectorAll('[role="radio"]')) {
        radio.tabIndex = radio === checked ? 0 : -1;
      }
    });
    pane.el("runtime-picker-custom").addEventListener("submit", (event) => {
      event.preventDefault();
      if (!pane.runtimePicker) return;
      void commitComposerRuntime(pane, pane.runtimePicker.driverId, pane.el("runtime-picker-custom-model").value);
    });
    menu.addEventListener("keydown", (event) => {
      if (event.isComposing || event.keyCode === 229 || event.altKey || event.ctrlKey || event.metaKey) return;
      if (!pane.runtimePicker) return;
      const key = event.key;
      if (key === "Enter" && (list.contains(event.target) || event.target === pane.el("runtime-picker-custom-model"))) {
        event.preventDefault();
        if (list.contains(event.target)) event.target.click();
        else event.target.form.requestSubmit();
      } else if ((key === "Enter" || key === " ") && effortGroup?.contains(event.target)) {
        const radio = event.target.closest('[role="radio"]');
        if (radio && !radio.disabled) {
          event.preventDefault();
          radio.click();
        }
      } else if (tabs.contains(event.target) && (key === "ArrowRight" || key === "ArrowLeft")) {
        const choices = [...tabs.querySelectorAll('[aria-disabled="false"]')];
        const index = choices.findIndex((tab) => tab.dataset.driver === pane.runtimePicker.driverId);
        const step = key === "ArrowRight" ? 1 : -1;
        event.preventDefault();
        choices[(index + step + choices.length) % choices.length].click();
      } else if (effortGroup?.contains(event.target) &&
                 (key === "ArrowRight" || key === "ArrowLeft" || key === "ArrowDown" || key === "ArrowUp")) {
        const radios = [...effortGroup.querySelectorAll('[role="radio"]:not(:disabled)')];
        if (!radios.length) return;
        const index = radios.indexOf(event.target);
        const step = key === "ArrowRight" || key === "ArrowDown" ? 1 : -1;
        event.preventDefault();
        const next = radios[(index + step + radios.length) % radios.length];
        for (const radio of radios) radio.tabIndex = radio === next ? 0 : -1;
        next.focus({ preventScroll: true });
      } else if ((key === "ArrowDown" || key === "ArrowUp") &&
                 (list.contains(event.target) || tabs.contains(event.target) || event.target === filter)) {
        const options = Array.from(list.children);
        if (!options.length) return;
        const index = options.indexOf(event.target);
        const step = key === "ArrowDown" ? 1 : -1;
        event.preventDefault();
        focusRuntimeOption(pane, index < 0 ? list.querySelector('[tabindex="0"]')
          : options[(index + step + options.length) % options.length]);
      }
    });
  }

  function supportedEffortsForDriver(driverId, thread) {
    const entry = runtimeDrivers(thread).find((d) => d.id === driverId);
    if (Array.isArray(entry?.efforts)) return entry.efforts;
    if (Array.isArray(state.efforts?.[driverId])) return state.efforts[driverId];
    return [];
  }

  function effortDisplayLabel(effort) {
    const key = EFFORT_LABEL_KEYS[effort || ""];
    return key ? tr(key) : effort;
  }

  async function commitComposerEffort(pane, effort) {
    const thread = getActiveThread(pane);
    if (!thread || isRuntimeSaving(thread.id)) return;
    const picker = pane.runtimePicker;
    const current = composerRuntime(thread);
    const selectedDriver = picker?.driverId || current.driver;
    const switchingDriver = selectedDriver !== current.driver;
    const driverEntry = runtimeDrivers(thread).find((entry) => entry.id === selectedDriver);
    const previewModel = switchingDriver ? (driverEntry?.models?.[0]?.id ?? "") : current.model;
    const found = findCatalogModel(selectedDriver, previewModel, thread);
    const grouped = Boolean(found && isGroupedEffortModel(found.model));

    let targetModel = previewModel;
    let targetEffort = effort;
    if (grouped) {
      const variantId = found.model.effort_models[effort];
      if (!variantId) return;
      targetModel = variantId;
      targetEffort = "";
    }

    if (usesDraftRuntime(thread)) {
      state.composerOptionsByThread[thread.id] = {
        ...state.composerOptionsByThread[thread.id],
        driver: selectedDriver,
        model: targetModel,
        effort: targetEffort,
        effortSet: true,
      };
      renderRuntimePicker(pane, thread);
      if (switchingDriver || grouped) renderContextRing(pane, thread);
      return;
    }

    state.effortPatches.add(thread.id);
    setRuntimePickerSaving(pane, true);
    renderComposerQueue(pane);
    try {
      const payload = grouped
        ? { driver: selectedDriver, model: targetModel, effort: "" }
        : (switchingDriver ? { driver: selectedDriver, model: targetModel, effort: targetEffort } : { effort: targetEffort });
      const { thread: saved } = await apiJson(threadApiPath(thread.id), {
        method: "PATCH",
        body: JSON.stringify(payload),
      });
      const prev = findThread(thread.id);
      if (prev && saved.updated_at >= prev.updated_at) {
        storeThread(isChatThread(prev) ? { ...prev, ...chatModeNormalize(saved) } : {
          ...prev,
          driver: saved.driver ?? prev.driver,
          model: saved.model ?? prev.model,
          effort: saved.effort ?? "",
          pressure: saved.pressure,
          context_pressure: saved.context_pressure,
          context_tokens: saved.context_tokens ?? prev.context_tokens ?? 0,
          context_window: saved.context_window ?? prev.context_window ?? 0,
          updated_at: saved.updated_at,
        });
        if (!isChatThread(prev)) syncActiveProjectSnapshot();
      }
      if (switchingDriver || grouped) renderSidebarThreads();
      if (prev && pane.activeThreadId === thread.id) {
        renderRuntimePicker(pane, findThread(thread.id));
        if (switchingDriver || grouped) renderContextRing(pane, findThread(thread.id));
      }
    } catch (err) {
      toast(tr("error.failed", { msg: err.message }));
    } finally {
      state.effortPatches.delete(thread.id);
      if (pane.activeThreadId === thread.id) {
        const wasSaving = pane.el("runtime-picker-menu").getAttribute("aria-busy") === "true";
        setRuntimePickerSaving(pane, false);
        const latest = getActiveThread(pane);
        if (latest && latest.id === thread.id) renderRuntimePicker(pane, latest);
        if (wasSaving && picker && pane.runtimePicker === picker && document.activeElement === document.body) {
          const checked = pane.el("runtime-picker-effort-group")?.querySelector('[aria-checked="true"]');
          const activeTab = pane.el("runtime-picker-tabs").querySelector(`[data-driver="${CSS.escape(picker.driverId)}"]`);
          (checked || activeTab)?.focus({ preventScroll: true });
        }
        renderComposerQueue(pane);
      }
    }
  }

  function estimateContextWindow(driverId, modelName) {
    const m = String(modelName || "").toLowerCase().trim();
    const d = String(driverId || "").toLowerCase().trim();
    if (d === "pi") {
      const listed = findCatalogModel(d, modelName)?.model.context_window;
      if (listed > 0) return listed;
      if (m.includes("[1m]")) return 1000000;
      const id = m.split("/").pop();
      const k3 = /^(?:kimi-)?k3(?:$|[.:-])/.test(id);
      if (id === "kimi-for-coding-highspeed" || id.startsWith("kimi-k2") || (k3 && id.includes("-256k"))) return 262144;
      if (id === "kimi-for-coding" || k3) return 1000000;
    }
    if (m.includes("[1m]") || m.includes("gemini")) return 1000000;
    const gptMatch = m.match(/(?:^|[^a-z0-9])gpt-(\d+)(?:\.(\d+))?(?:$|[^0-9])/);
    if (gptMatch) {
      const major = Number(gptMatch[1]);
      const minor = Number(gptMatch[2] || 0);
      return major > 5 || (major === 5 && minor >= 4) ? 1000000 : 200000;
    }
    const claudeMatch = m.match(/(?:^|[./:])claude-(opus|sonnet|haiku)-([1-9]\d?)(?:[.-](\d{1,2}))?(?:$|[-@:\[/])/);
    if (claudeMatch) {
      const family = claudeMatch[1];
      const major = Number(claudeMatch[2]);
      const minor = Number(claudeMatch[3] || 0);
      if ((family === "opus" || family === "sonnet") && (major > 4 || (major === 4 && minor >= 6))) {
        return 1000000;
      }
      return 200000;
    }
    if (m.includes("claude") || m.includes("opus") || m.includes("sonnet") || m.includes("haiku")) return 200000;
    if (m.includes("o3") || m.includes("o4") || m.includes("gpt-oss")) return 200000;
    return d === "agy" || d === "codex" ? 1000000 : 200000;
  }

  function fmtCompactTokens(n, { fractionalThousands = false } = {}) {
    const num = Math.max(0, Number(n) || 0);
    if (num >= 1000000) {
      const m = num / 1000000;
      return `${Number.isInteger(m) ? m : m.toFixed(1).replace(/\.0$/, "")}M`;
    }
    if (num >= 1000) return `${fractionalThousands ? Math.round(num / 100) / 10 : Math.round(num / 1000)}k`;
    return String(Math.round(num));
  }

  function contextRingMetrics(thread) {
    const runtime = thread ? composerRuntime(thread) : { driver: "", model: "" };
    const used = Math.max(0, Number(thread?.context_tokens) || 0);
    const total = Math.max(1, Number(thread?.context_window) || estimateContextWindow(runtime?.driver, runtime?.model));
    const ratio = Math.min(1, used / total);
    const pct = Math.min(100, Math.round(ratio * 100));
    const level = thread?.context_pressure?.level ??
      (ratio >= .90 ? "critical" : ratio >= .75 ? "recommend" : ratio >= .60 ? "warn" : "ok");
    const tier = level === "critical" || level === "recommend" ? "danger" : level === "warn" ? "warn" : "normal";
    const visualRatio = used > 0 ? Math.max(ratio, 0.03) : 0;
    const offset = CONTEXT_RING_CIRCUMFERENCE * (1 - visualRatio);
    return { used, total, ratio, pct, level, tier, offset };
  }

  function renderContextRing(pane, thread) {
    const ring = pane.el("composer-context-ring");
    if (!ring) return;
    const { used, total, pct, level, tier, offset } = contextRingMetrics(thread);
    let tooltip = tr("composer.contextTooltip", {
      used: fmtCompactTokens(used),
      total: fmtCompactTokens(total),
      pct,
    });
    if (tier !== "normal") tooltip += " · " + tr(`composer.pressure.${level}`);
    ring.dataset.tier = tier;
    ring.dataset.pct = String(pct);
    ring.dataset.used = String(used);
    ring.dataset.window = String(total);
    ring.title = tooltip;
    ring.setAttribute("aria-label", tooltip);
    const arc = ring.querySelector(".context-ring-arc");
    if (arc) {
      arc.setAttribute("stroke-dasharray", CONTEXT_RING_CIRCUMFERENCE.toFixed(3));
      arc.setAttribute("stroke-dashoffset", offset.toFixed(3));
    }
  }

export {
  switchSlashDriver, isGroupedEffortModel, findCatalogModel, nearestEffort, supportedEffortsForModel,
  groupedVariantEffort, formatRuntimeTriggerLabel, composerRuntime, isRuntimeSaving, renderRuntimePicker, positionRuntimePicker,
  closeRuntimePicker, openRuntimePicker, wireRuntimePicker, effortDisplayLabel, fmtCompactTokens, renderContextRing,
};
