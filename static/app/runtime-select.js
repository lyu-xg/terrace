import { state, tr, EFFORT_LABEL_KEYS } from "./state.js";
import {
  isGroupedEffortModel, findCatalogModel, nearestEffort, supportedEffortsForModel, effortDisplayLabel,
} from "./runtime-picker.js";


  // -------------------------------------------------------------------------
  // Driver / Model Selector Helpers
  // -------------------------------------------------------------------------
  function populateDriverSelect(selectEl, selectedDriver) {
    selectEl.innerHTML = "";
    for (const d of state.catalog.drivers || []) {
      if (d.id === "agy" && d.available === false && selectedDriver !== "agy") continue;
      const opt = document.createElement("option");
      opt.value = d.id;
      opt.disabled = d.available === false;
      opt.textContent = opt.disabled ? tr("project.driverUnavailable", { label: d.label }) : d.label;
      selectEl.appendChild(opt);
    }
    selectEl.value = state.catalog.drivers.some(d => d.id === selectedDriver) ? selectedDriver : "";
  }

  function populateModelSelect(selectEl, driverId, selectedModel, { resolveVariant = false } = {}) {
    const drv = (state.catalog.drivers || []).find((d) => d.id === driverId);
    const models = drv?.models || [];
    const matched = resolveVariant && selectedModel ? findCatalogModel(drv?.id || driverId, selectedModel) : null;
    const effectiveModel = matched ? matched.model.id : selectedModel;
    selectEl.innerHTML = "";
    let found = false;
    for (const m of models) {
      const opt = document.createElement("option");
      opt.value = m.id;
      opt.textContent = m.label;
      if (m.id === effectiveModel) {
        opt.selected = true;
        found = true;
      }
      selectEl.appendChild(opt);
    }
    if (drv && effectiveModel && !found) {
      const opt = document.createElement("option");
      opt.value = effectiveModel;
      opt.textContent = effectiveModel;
      opt.selected = true;
      selectEl.appendChild(opt);
    }
  }

  function populateEffortSelect(selectEl, driverId, selectedEffort = "", modelId = "", { disableWhenEmpty = false } = {}) {
    if (!selectEl) return;
    const field = selectEl.closest(".field");
    const efforts = driverId ? supportedEffortsForModel(driverId, modelId) : [];
    const found = driverId ? findCatalogModel(driverId, modelId ?? "") : null;
    const grouped = Boolean(found && isGroupedEffortModel(found.model));
    selectEl.innerHTML = "";
    if (!efforts.length) {
      if (disableWhenEmpty) {
        field?.classList.remove("hidden");
        const opt = document.createElement("option");
        opt.value = "";
        if (opt.dataset) opt.dataset.i18n = EFFORT_LABEL_KEYS[""];
        opt.textContent = effortDisplayLabel("");
        opt.selected = true;
        selectEl.appendChild(opt);
        selectEl.disabled = true;
      } else {
        selectEl.disabled = false;
        field?.classList.add("hidden");
      }
      return;
    }
    selectEl.disabled = false;
    field?.classList.remove("hidden");
    const items = grouped ? efforts : ["", ...efforts];
    let active;
    if (grouped) {
      active = efforts.includes(selectedEffort)
        ? selectedEffort
        : (nearestEffort(selectedEffort, efforts) || found.variantEffort || found.model.default_effort || efforts[0]);
    } else {
      active = efforts.includes(selectedEffort) ? selectedEffort : nearestEffort(selectedEffort, efforts);
    }
    for (const value of items) {
      const opt = document.createElement("option");
      opt.value = value;
      const labelKey = EFFORT_LABEL_KEYS[value || ""];
      if (labelKey && opt.dataset) opt.dataset.i18n = labelKey;
      opt.textContent = effortDisplayLabel(value);
      opt.selected = value === active;
      selectEl.appendChild(opt);
    }
  }

  function resolveProjectRuntimeSelection(driverEl, modelEl, effortEl) {
    const driver = driverEl?.value || "";
    let model = modelEl?.value || "";
    let effort = (!effortEl || effortEl.disabled || effortEl.closest?.(".field")?.classList.contains("hidden"))
      ? ""
      : (effortEl.value || "");
    const found = driver ? findCatalogModel(driver, model) : null;
    if (found && isGroupedEffortModel(found.model)) {
      model = found.model.effort_models[effort] || model;
      effort = "";
    } else if (effort) {
      const supported = supportedEffortsForModel(driver, model);
      if (!supported.includes(effort)) {
        effort = nearestEffort(effort, supported);
      }
    }
    return { driver, model, effort };
  }

export {
  populateDriverSelect, populateModelSelect, populateEffortSelect, resolveProjectRuntimeSelection,
};
