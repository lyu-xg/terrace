import { state, $, escHtml, i18n, tr, conversationPanes, shared } from "./state.js";
import { isThreadWaiting, pendingUserRequest, needsUserInput, displayThreadTitle } from "./thread-status.js";
import { toast } from "./markdown.js";
import {
  readLocal, writeLocal, readPreference, writePreference, scheduleBootSnapshotSave,
} from "./storage.js";
import { apiJson } from "./format.js";
import { getActiveThread } from "./sidebar-threads.js";
import { renderCoordinatorProjectTitle, renderChatHeader } from "./chat-header.js";
import { renderProjectPageHeader, openProjectPageForProject } from "./project-page.js";
import {
  refreshProjects, syncActiveProjectSnapshot, applyWsEventToProjectSnapshot, loadProject,
} from "./data.js";
import { jumpToThread, conversationHistoryPosition } from "./navigation.js";
import { openProjectModal, renderProjectRole, renderFallbackSettings } from "./project-settings.js";
import { setSidebarOpen, sidebarOverlayMq } from "./shell.js";
import { isSidebarCollapsed, setSidebarCollapsed } from "./sidebar-collapse.js";
import { webPushActiveHere } from "./push.js";
import { renderTasksSidebarBadges } from "./tasks-view.js";


  // -------------------------------------------------------------------------
  // Rendering
  // -------------------------------------------------------------------------
  const projectPicker = {
    reordering: false, dragging: null, pending: null, revision: 0, listRequest: 0, appliedListRequest: 0,
  };
  const pendingProjectPins = new Map();
  const projectRowMarkup = new WeakMap();
  const PIN_SVG = `<svg class="ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M8 4h8l-1 7 3 3v2H6v-2l3-3-1-7Zm4 12v5"/></svg>`;
  const UNPIN_SVG = `<svg class="ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M9 4h7l-1 7 3 3v1M6 14v2h9m-3 0v5M4 4l16 16"/></svg>`;
  const PROJECT_PAGE_SVG = `<svg class="ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M3 6h5.75M13.25 6H21M3 12h10.75M18.25 12H21M3 18h3.75M11.25 18H21"/><circle cx="11" cy="6" r="2.25"/><circle cx="16" cy="12" r="2.25"/><circle cx="9" cy="18" r="2.25"/></svg>`;
  const workspaceBasename = (path = "") => path.replace(/\/+$/, "").split("/").pop() || path;

  function moveProject(projects, fromId, toId, after = false) {
    const from = projects.findIndex((project) => project.id === fromId);
    const to = projects.findIndex((project) => project.id === toId);
    if (from === -1 || to === -1 || from === to) return projects;
    const insertAt = to + Number(after) - Number(from < to);
    if (insertAt === from) return projects;
    const next = projects.slice();
    next.splice(insertAt, 0, next.splice(from, 1)[0]);
    return next;
  }

  function settleProjectOrder(current, pending, { projects, failed = false } = {}) {
    if (current !== pending.optimistic) return current;
    if (failed) return pending.previous;
    return Array.isArray(projects) ? projects : current;
  }

  function isProjectPinned(project) {
    const pending = pendingProjectPins.get(project.id);
    return pending?.optimistic ? pending.pinned : Boolean(project.pinned);
  }

  function projectPageButton(project, pinnedRow = false) {
    const title = escHtml(tr("projectPage.nav"));
    const label = escHtml(tr("projectPage.openNamed", { name: project.name }));
    return `<button type="button" class="icon-btn project-page-trigger${pinnedRow ? " pinned-project-page" : ""}"
      aria-haspopup="dialog" aria-controls="project-page"
      aria-label="${label}" title="${title}">${PROJECT_PAGE_SVG}</button>`;
  }

  function projectPinButton(project, quick = false) {
    const pinned = isProjectPinned(project);
    if (quick && !pinned) return "";
    const title = escHtml(pinned ? tr("project.unpin") : tr("project.pin"));
    const label = escHtml(tr(quick ? "project.unpinNamed" : "project.pinNamed", { name: project.name }));
    const pressed = quick ? "" : ` aria-pressed="${pinned}"`;
    return `<button type="button" class="icon-btn project-pin-toggle${quick ? " pinned-project-unpin" : ""}"
      ${pressed} aria-disabled="${pendingProjectPins.has(project.id)}"
      aria-label="${label}" title="${title}">${quick ? UNPIN_SVG : PIN_SVG}</button>`;
  }

  function projectStatusBadges(project, storedColors = null) {
    const { needs_input_count: attention, running_count: running, unread_count: unread } = project;
    const count = (n) => n > 99 ? "99+" : n;
    const unreadLabel = unread > 0 ? escHtml(tr("project.unreadCount", { n: unread })) : "";
    const attentionLabel = attention > 0 ? escHtml(tr("attention.count", { n: attention })) : "";
    const color = running > 0 ? resolveDisplayProjectColor(project, storedColors) : "";
    return `${attentionLabel ? `<span class="attention-pill project-attention-count" aria-label="${attentionLabel}" title="${attentionLabel}">${count(attention)}</span>` : ""}
      ${running > 0 ? `<span class="project-running-count" ${projectColorAttrs(color)} aria-label="${escHtml(tr("project.runningCount", { n: running }))}">${count(running)}</span>` : ""}
      ${unreadLabel ? `<span class="project-unread-count" aria-label="${unreadLabel}" title="${unreadLabel}">${count(unread)}</span>` : ""}`;
  }

  function renderProjectRows(list, projects, renderRow, storedColors = null) {
    const rows = new Map([...list.children].map((row) => [row.dataset.projectId, row]));
    const ids = new Set(projects.map((project) => project.id));
    const colorMap = storedColors || readStoredProjectColors();
    for (const [id, row] of rows) {
      if (!ids.has(id)) row.remove();
    }
    for (const [index, project] of projects.entries()) {
      let row = rows.get(project.id);
      const markup = renderRow(project);
      const badges = projectStatusBadges(project, colorMap);
      const previous = projectRowMarkup.get(row);
      // Count refreshes must keep the button under a pointer press attached.
      // Replace a row only when the controls or the project itself change.
      if (previous?.markup !== markup) {
        const template = document.createElement("template");
        template.innerHTML = markup;
        const next = template.content.firstElementChild;
        row?.replaceWith(next);
        row = next;
      }
      if (previous?.markup !== markup || previous.badges !== badges) {
        row.querySelector(".project-status-badges").innerHTML = badges;
        projectRowMarkup.set(row, { markup, badges });
      }
      const current = list.children[index] || null;
      if (row !== current) list.insertBefore(row, current);
    }
  }

  const displayProjectId = () => state.pendingProjectId || state.activeProjectId;

  // Swatches and editors use the base hex in either theme. The original presets
  // use their light dot as the base and keep their existing CSS accent tokens.
  const PROJECT_COLOR_PRESETS = [
    { id: "pine", labelKey: "project.color.pine", hex: "#2d6a47" },
    { id: "blue", labelKey: "project.color.blue", hex: "#2563eb" },
    { id: "indigo", labelKey: "project.color.indigo", hex: "#4f46e5" },
    { id: "violet", labelKey: "project.color.violet", hex: "#7c3aed" },
    { id: "rose", labelKey: "project.color.rose", hex: "#c83254" },
    { id: "amber", labelKey: "project.color.amber", hex: "#b45309" },
    { id: "teal", labelKey: "project.color.teal", hex: "#0f766e" },
    { id: "stone", labelKey: "project.color.stone", hex: "#52525b" },
    { id: "crimson", labelKey: "project.color.crimson", hex: "#e11d2c", accent: { light: "#c0001c", dark: "#ff8680" } },
    { id: "coral", labelKey: "project.color.coral", hex: "#fb673b", accent: { light: "#af3600", dark: "#ff935f" } },
    { id: "gold", labelKey: "project.color.gold", hex: "#edb218", accent: { light: "#805c00", dark: "#ffd340" } },
    { id: "cocoa", labelKey: "project.color.cocoa", hex: "#995f44", accent: { light: "#713b27", dark: "#d8a98d" } },
    { id: "lime", labelKey: "project.color.lime", hex: "#94c926", accent: { light: "#466d00", dark: "#a9dc39" } },
    { id: "mint", labelKey: "project.color.mint", hex: "#19c487", accent: { light: "#007550", dark: "#40e8a5" } },
    { id: "sky", labelKey: "project.color.sky", hex: "#0baadc", accent: { light: "#006498", dark: "#47cfff" } },
    { id: "orchid", labelKey: "project.color.orchid", hex: "#dc40cb", accent: { light: "#a31698", dark: "#f880ed" } },
  ];
  // Persisted Auto is an empty string. Keep its original hash buckets independent of picker order.
  const AUTO_PROJECT_COLORS = ["pine", "blue", "indigo", "violet", "rose", "amber", "teal", "stone"];
  const PROJECT_COLOR_IDS = new Set(PROJECT_COLOR_PRESETS.map((preset) => preset.id));
  const PROJECT_COLORS_STORAGE_KEY = "terrace_project_colors";
  const pendingProjectColors = new Map();

  function normalizeProjectColor(color) {
    if (typeof color !== "string") return "";
    const normalized = color.trim().toLowerCase();
    return (PROJECT_COLOR_IDS.has(normalized) || /^#[0-9a-f]{6}$/.test(normalized)) ? normalized : "";
  }

  function readStoredProjectColors() {
    const raw = readLocal(PROJECT_COLORS_STORAGE_KEY);
    if (!raw) return {};
    try {
      const parsed = JSON.parse(raw);
      if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return {};
      const out = {};
      for (const [projectId, value] of Object.entries(parsed)) {
        const valid = normalizeProjectColor(value);
        if (projectId && valid) out[projectId] = valid;
      }
      return out;
    } catch {
      return {};
    }
  }

  function writeStoredProjectColor(projectId, color) {
    if (!projectId) return {};
    const map = readStoredProjectColors();
    const valid = normalizeProjectColor(color);
    if (valid) map[projectId] = valid;
    else delete map[projectId];
    const keys = Object.keys(map);
    writeLocal(PROJECT_COLORS_STORAGE_KEY, keys.length ? JSON.stringify(map) : null);
    return map;
  }

  function syncStoredProjectColors(projects, pendingMap = null) {
    if (!Array.isArray(projects)) return readStoredProjectColors();
    const serverAuthoritative = projects.some((project) => project && typeof project.theme_color === "string");
    if (!serverAuthoritative) return readStoredProjectColors();
    const existing = readStoredProjectColors();
    const next = {};
    for (const project of projects) {
      if (!project?.id) continue;
      const pending = pendingMap?.get?.(project.id);
      if (pending) {
        const pendingColor = normalizeProjectColor(pending.color);
        if (pendingColor) next[project.id] = pendingColor;
        continue;
      }
      if (typeof project.theme_color === "string") {
        const valid = normalizeProjectColor(project.theme_color);
        if (valid) next[project.id] = valid;
      } else if (existing[project.id]) {
        next[project.id] = existing[project.id];
      }
    }
    const keys = Object.keys(next);
    const serialized = keys.length ? JSON.stringify(next) : null;
    if (readLocal(PROJECT_COLORS_STORAGE_KEY) !== serialized) {
      writeLocal(PROJECT_COLORS_STORAGE_KEY, serialized);
    }
    return next;
  }

  function hashProjectColor(seed) {
    const text = String(seed || "");
    let hash = 2166136261;
    for (let i = 0; i < text.length; i++) {
      hash ^= text.charCodeAt(i);
      hash = Math.imul(hash, 16777619);
    }
    return AUTO_PROJECT_COLORS[(hash >>> 0) % AUTO_PROJECT_COLORS.length];
  }

  function resolveProjectColor(project, storedMap = null, fallback = "") {
    if (!project) return "stone";
    let color = project.theme_color;
    if (typeof color !== "string") {
      const map = storedMap && typeof storedMap === "object" ? storedMap : readStoredProjectColors();
      color = map[project.id];
    }
    return normalizeProjectColor(color) || fallback || hashProjectColor(project.id || project.name || "");
  }

  function syncProjectColorCache(projects) {
    return syncStoredProjectColors(projects, pendingProjectColors);
  }

  function syncProjectColorCacheEntry(project) {
    if (!project?.id || typeof project.theme_color !== "string") return;
    if (pendingProjectColors.has(project.id)) return;
    writeStoredProjectColor(project.id, project.theme_color);
  }

  function getExplicitProjectColor(project, storedMap = null) {
    if (!project?.id) return "";
    const pending = pendingProjectColors.get(project.id);
    if (pending) return normalizeProjectColor(pending.color);
    if (typeof project.theme_color === "string") return normalizeProjectColor(project.theme_color);
    const map = storedMap && typeof storedMap === "object" ? storedMap : readStoredProjectColors();
    return normalizeProjectColor(map[project.id]);
  }

  function effectiveProjectForColor(project) {
    if (!project?.id) return project;
    const pending = pendingProjectColors.get(project.id);
    if (!pending) return project;
    return { ...project, theme_color: pending.color };
  }

  function resolveDisplayProjectColor(project, storedMap = null, fallback = "") {
    if (!project) return "stone";
    const target = effectiveProjectForColor(project);
    return normalizeProjectColor(resolveProjectColor(target, storedMap, fallback)) || "stone";
  }

  function projectColorRGB(hex) {
    return [1, 3, 5].map(i => parseInt(hex.slice(i, i + 2), 16));
  }

  function projectColorLuminance(channels) {
    const [r, g, b] = channels.map(n => {
      const x = n / 255;
      return x <= 0.04045 ? x / 12.92 : ((x + 0.055) / 1.055) ** 2.4;
    });
    return 0.2126 * r + 0.7152 * g + 0.0722 * b;
  }

  // Named accents are tuned individually. For arbitrary custom colors, adjust
  // only the displayed shade to leave contrast on tinted surfaces and badges.
  function projectAccentPair(color) {
    if (!/^#[0-9a-f]{6}$/.test(color)) {
      return PROJECT_COLOR_PRESETS.find(p => p.id === color)?.accent || null;
    }
    const rgb = projectColorRGB(color);
    function shade(dark) {
      function readable(channels) {
        const luminance = projectColorLuminance(channels);
        return dark ? luminance >= 0.4 : luminance <= 0.115;
      }
      if (readable(rgb)) return color;
      const mix = amount => rgb.map(n => Math.round(n + ((dark ? 255 : 0) - n) * amount / 256));
      let lo = 0, hi = 256;
      while (hi - lo > 1) {
        const mid = (lo + hi) >> 1;
        if (readable(mix(mid))) hi = mid;
        else lo = mid;
      }
      return "#" + mix(hi).map(n => n.toString(16).padStart(2, "0")).join("");
    }
    return { light: shade(false), dark: shade(true) };
  }

  function projectColorAttrs(color) {
    const safe = normalizeProjectColor(color) || "stone";
    const pair = projectAccentPair(safe);
    const style = pair ? ` data-accent-pair style="--accent-light:${pair.light};--accent-dark:${pair.dark}"` : "";
    return `data-project-color="${safe}"${style}`;
  }

  function setProjectColor(element, color) {
    const key = element === document.documentElement ? "projectAccent" : "projectColor";
    if (element.dataset[key] === color) return;
    element.dataset[key] = color;
    const pair = projectAccentPair(color);
    element.toggleAttribute("data-accent-pair", Boolean(pair));
    element.style.setProperty("--accent-light", pair?.light || "");
    element.style.setProperty("--accent-dark", pair?.dark || "");
  }

  function projectColorDotHtml(color) {
    return `<span class="project-color-dot" data-project-color-dot ${projectColorAttrs(color)} aria-hidden="true"></span>`;
  }

  function syncPeerCardColors() {
    if (typeof document.querySelectorAll !== "function") return;
    const cards = document.querySelectorAll(".msg-wrap.is-peer[data-peer-project-id]");
    if (!cards.length) return;
    const storedMap = readStoredProjectColors();
    const byId = new Map(state.projects.map((item) => [item.id, item]));
    for (const card of cards) {
      const pid = card.dataset.peerProjectId;
      if (!pid) continue;
      const counterpart = byId.get(pid);
      const nextColor = counterpart ? resolveDisplayProjectColor(counterpart, storedMap) : hashProjectColor(pid);
      setProjectColor(card, nextColor);
    }
  }

  function applyActiveProjectAccent(projectOverride = null) {
    const currentId = displayProjectId();
    const baseTarget = projectOverride || state.projects.find((item) => item.id === currentId) || state.activeProject;
    const color = resolveDisplayProjectColor(baseTarget);
    if (state.appMode === "chat") {
      const root = document.documentElement;
      delete root.dataset.projectAccent;
      root.removeAttribute("data-accent-pair");
      root.style.removeProperty("--accent-light");
      root.style.removeProperty("--accent-dark");
    } else setProjectColor(document.documentElement, color);
    const switcherDot = $("project-switcher-dot");
    if (switcherDot) {
      switcherDot.classList.toggle("hidden", !baseTarget);
      setProjectColor(switcherDot, color);
    }
    const pageDot = $("project-page-dot");
    if (pageDot) {
      pageDot.classList.toggle("hidden", !baseTarget);
      setProjectColor(pageDot, color);
    }
    syncPeerCardColors();
    return color;
  }

  function renderProjectColorPicker(prefix, project = null, resetDraft = false) {
    const group = $(`${prefix}-color-picker`);
    const autoBtn = $(`${prefix}-color-auto`);
    if (!group) return;
    const isNew = !project?.id;
    const storedMap = readStoredProjectColors();
    let customColor = "";
    let effectiveColor = "";
    if (isNew) {
      customColor = normalizeProjectColor(shared.projectModalColor);
      effectiveColor = customColor;
    } else {
      const live = effectiveProjectForColor(project);
      customColor = getExplicitProjectColor(live, storedMap);
      effectiveColor = resolveProjectColor(live, storedMap);
    }
    const activePreset = PROJECT_COLOR_PRESETS.find(p => p.id === effectiveColor);
    const focusableId = activePreset?.id || PROJECT_COLOR_PRESETS[0].id;
    const existingSwatches = group.querySelectorAll("[data-color-swatch]");
    if (existingSwatches.length === PROJECT_COLOR_PRESETS.length) {
      PROJECT_COLOR_PRESETS.forEach((preset, idx) => {
        const btn = existingSwatches[idx];
        const checked = preset === activePreset;
        const label = tr(preset.labelKey);
        btn.setAttribute("aria-checked", String(checked));
        btn.tabIndex = preset.id === focusableId ? 0 : -1;
        btn.setAttribute("aria-label", label);
        btn.title = label;
      });
    } else {
      group.innerHTML = PROJECT_COLOR_PRESETS.map((preset) => {
        const checked = preset === activePreset;
        const label = escHtml(tr(preset.labelKey));
        const tabIndex = preset.id === focusableId ? "0" : "-1";
        // Use the higher-contrast ink, independent of the surrounding theme.
        const ink = projectColorLuminance(projectColorRGB(preset.hex)) > 0.179 ? "#000" : "#fff";
        return `<button type="button" class="project-color-swatch" role="radio"
          aria-checked="${checked}" tabindex="${tabIndex}"
          data-color-swatch="${preset.id}" style="--swatch-color:${preset.hex};color:${ink}"
          aria-label="${label}" title="${label}">
          <svg class="ico swatch-check" viewBox="0 0 24 24" aria-hidden="true"><path d="M20 6 9 17l-5-5"/></svg>
        </button>`;
      }).join("");
    }
    if (autoBtn) {
      const isAuto = !customColor;
      autoBtn.setAttribute("aria-pressed", String(isAuto));
      autoBtn.disabled = isAuto;
    }
    const hex = $(`${prefix}-color-hex`);
    if (resetDraft || hex.dataset.projectId !== (project?.id || "") || !hex.dataset.editing) {
      hex.dataset.projectId = project?.id || "";
      delete hex.dataset.editing;
      const isCustom = customColor.startsWith("#");
      const value = isCustom ? customColor : activePreset?.hex || "";
      const native = $(`${prefix}-color-native`);
      // A new project has no Auto assignment yet. Color inputs require a valid seed.
      native.value = value || "#000000";
      native.classList.toggle("unassigned", !value);
      native.classList.toggle("selected", isCustom);
      hex.value = value.toUpperCase();
      hex.setCustomValidity("");
      hex.removeAttribute("aria-invalid");
      $(`${prefix}-color-error`).hidden = true;
      $(`${prefix}-color-apply`).parentElement.hidden = true;
    }
  }

  // A draft stays local until Apply, Enter or the enclosing form's Save.
  function projectColorDraft(prefix) {
    const hex = $(`${prefix}-color-hex`);
    if (!hex.dataset.editing) return undefined;
    const color = normalizeProjectColor(hex.value);
    return color.startsWith("#") ? color : undefined;
  }

  function wireCustomProjectColor(prefix) {
    const native = $(`${prefix}-color-native`);
    const hex = $(`${prefix}-color-hex`);
    const apply = $(`${prefix}-color-apply`);
    const cancel = $(`${prefix}-color-cancel`);
    const error = $(`${prefix}-color-error`);
    function preview() {
      hex.dataset.editing = "true";
      const color = projectColorDraft(prefix);
      apply.parentElement.hidden = false;
      apply.disabled = !color;
      error.hidden = Boolean(color);
      hex.setAttribute("aria-invalid", String(!color));
      hex.setCustomValidity(color ? "" : tr("project.color.error"));
      if (color) {
        native.classList.remove("unassigned");
        native.value = color;
        setProjectColor(apply, color);
      }
    }
    native.addEventListener("input", () => {
      hex.value = native.value.toUpperCase();
      preview();
    });
    hex.addEventListener("input", preview);
    apply.addEventListener("click", () => {
      const color = projectColorDraft(prefix);
      if (color) selectProjectColor(prefix, color);
      hex.focus();
    });
    cancel.addEventListener("click", () => {
      const project = state.projects.find(item => item.id === state.activeProjectId) || state.activeProject;
      renderProjectColorPicker(prefix, prefix === "pp" ? project : null, true);
      hex.focus();
    });
    hex.addEventListener("keydown", event => {
      if (event.isComposing || !hex.dataset.editing) return;
      if (event.key !== "Enter" && event.key !== "Escape") return;
      event.preventDefault();
      event.stopPropagation();
      if (event.key === "Escape") cancel.click();
      else apply.click();
    });
  }

  async function persistProjectThemeColor(projectId, color) {
    const normalized = normalizeProjectColor(color);
    const existing = pendingProjectColors.get(projectId);
    if (existing) {
      existing.color = normalized;
      existing.dirty = true;
      return;
    }
    const entry = {
      color: normalized,
      dirty: true,
      previousStored: readStoredProjectColors()[projectId] || "",
    };
    pendingProjectColors.set(projectId, entry);
    try {
      while (entry.dirty) {
        entry.dirty = false;
        const sentColor = entry.color;
        try {
          const { project: updated } = await apiJson(`/api/projects/${projectId}`, {
            method: "PATCH",
            body: JSON.stringify({ theme_color: sentColor }),
          });
          if (pendingProjectColors.get(projectId) !== entry) return;
          if (updated && typeof updated.theme_color === "string") {
            const listProject = state.projects.find((item) => item.id === projectId);
            acceptProjectPickerSettings(listProject, updated);
            if (state.activeProject?.id === projectId) {
              acceptProjectPickerSettings(state.activeProject, updated);
              syncActiveProjectSnapshot();
            } else {
              applyWsEventToProjectSnapshot(projectId, "project.updated", { project: updated });
            }
          } else {
            entry.previousStored = sentColor;
            writeStoredProjectColor(projectId, sentColor);
          }
        } catch (err) {
          if (pendingProjectColors.get(projectId) !== entry) return;
          if (entry.dirty) continue;
          pendingProjectColors.delete(projectId);
          const confirmed = state.projects.find((item) => item.id === projectId)
            || (state.activeProject?.id === projectId ? state.activeProject : null);
          if (confirmed && typeof confirmed.theme_color === "string") {
            writeStoredProjectColor(projectId, confirmed.theme_color);
          } else {
            writeStoredProjectColor(projectId, entry.previousStored);
          }
          applyActiveProjectAccent();
          renderProjectPicker();
          if (state.projectPageOpen && state.projectPageTab === "settings" && projectId === state.activeProjectId && confirmed) {
            renderProjectColorPicker("pp", confirmed);
          }
          toast(tr("project.themeColorFailed", { msg: err.message }));
          return;
        }
      }
    } finally {
      if (pendingProjectColors.get(projectId) === entry) {
        pendingProjectColors.delete(projectId);
      }
    }
    const confirmed = state.projects.find((item) => item.id === projectId)
      || (state.activeProject?.id === projectId ? state.activeProject : null);
    if (confirmed && typeof confirmed.theme_color === "string") {
      syncProjectColorCacheEntry(confirmed);
    }
    applyActiveProjectAccent();
    renderProjectPicker();
    if (state.projectPageOpen && state.projectPageTab === "settings" && projectId === state.activeProjectId && confirmed) {
      renderProjectColorPicker("pp", confirmed);
    }
  }

  function selectProjectColor(prefix, colorId, { focusSwatch = false } = {}) {
    const normalized = normalizeProjectColor(colorId);
    if (!normalized && colorId !== "") return;
    delete $(`${prefix}-color-hex`).dataset.editing;
    if (prefix === "pp") {
      if (!state.activeProjectId) return;
      const targetProject = state.projects.find((item) => item.id === state.activeProjectId) || state.activeProject;
      if (!targetProject) return;
      const currentExplicit = getExplicitProjectColor(targetProject);
      if (currentExplicit !== normalized) {
        const savePromise = persistProjectThemeColor(targetProject.id, normalized);
        writeStoredProjectColor(targetProject.id, normalized);
        applyActiveProjectAccent();
        renderProjectPicker();
        void savePromise;
      }
      renderProjectColorPicker("pp", targetProject);
    } else if (prefix === "pf") {
      shared.projectModalColor = normalized;
      renderProjectColorPicker("pf", null);
    }
    if (focusSwatch) {
      const group = $(`${prefix}-color-picker`);
      const targetBtn = group?.querySelector(`[data-color-swatch="${normalized}"]`)
        || group?.querySelector('[tabindex="0"]');
      targetBtn?.focus();
    }
  }

  function wireProjectColorPicker(prefix) {
    wireCustomProjectColor(prefix);
    const group = $(`${prefix}-color-picker`);
    const autoBtn = $(`${prefix}-color-auto`);
    if (group) {
      group.addEventListener("click", (event) => {
        const swatch = event.target.closest("[data-color-swatch]");
        if (!swatch) return;
        selectProjectColor(prefix, swatch.dataset.colorSwatch);
      });
      group.addEventListener("keydown", (event) => {
        const swatch = event.target.closest("[data-color-swatch]");
        if (!swatch) return;
        const swatches = [...group.querySelectorAll("[data-color-swatch]")];
        const idx = swatches.indexOf(swatch);
        if (idx === -1) return;
        let nextIdx = -1;
        if (event.key === "ArrowRight") nextIdx = (idx + 1) % swatches.length;
        else if (event.key === "ArrowLeft") nextIdx = (idx - 1 + swatches.length) % swatches.length;
        else if (event.key === "ArrowDown" || event.key === "ArrowUp") {
          const columns = swatches.findIndex(btn => btn.offsetTop !== swatches[0].offsetTop);
          const step = event.key === "ArrowDown" ? columns : -columns;
          nextIdx = (idx + step + swatches.length) % swatches.length;
        } else if (event.key === "Home") nextIdx = 0;
        else if (event.key === "End") nextIdx = swatches.length - 1;
        else return;
        event.preventDefault();
        selectProjectColor(prefix, swatches[nextIdx].dataset.colorSwatch, { focusSwatch: true });
      });
    }
    if (autoBtn) {
      autoBtn.addEventListener("click", () => selectProjectColor(prefix, ""));
    }
  }

  // Derive the rail without changing the saved pins or the switcher order.
  function pinnedProjects() {
    const svp = state.svp && state.projects.find(p => p.id === state.svp.project_id);
    const pins = state.projects.filter(p => p !== svp && isProjectPinned(p));
    return svp ? [svp, ...pins] : pins;
  }

  function switchPinnedProject(event, step) {
    const pins = pinnedProjects();
    if (!pins.length) return;
    event.preventDefault();
    const currentId = displayProjectId();
    const current = pins.findIndex(project => project.id === currentId);
    const start = current < 0 && step < 0 ? 0 : current;
    const target = pins[(start + step + pins.length) % pins.length];
    if (target.id === currentId) return;

    // Delegate to the same control as a pointer click, including the SVP thread.
    const list = $("pinned-projects-list");
    const selector = `[data-project-id="${CSS.escape(target.id)}"]`;
    list.querySelector(selector)?.querySelector(".pinned-project-select").click();
    // Navigation can replace the row when it updates aria-current.
    list.querySelector(selector)?.scrollIntoView({ block: "nearest" });
  }

  function renderPinnedProjects() {
    const list = $("pinned-projects-list");
    const focused = document.activeElement;
    const focusId = list.contains(focused) ? focused.closest("[data-project-id]")?.dataset.projectId : null;
    const projects = pinnedProjects();
    const currentId = displayProjectId();
    const storedColors = readStoredProjectColors();
    $("pinned-projects-section").hidden = !projects.length;
    renderProjectRows(list, projects, (project) => {
      const current = project.id === currentId ? ' aria-current="true"' : "";
      const svp = project.id === state.svp?.project_id;
      const name = escHtml(svp ? tr("sidebar.svp") : project.name);
      const color = resolveDisplayProjectColor(project, storedColors);
      const control = svp
        ? `a id="svp-link" href="?project=${encodeURIComponent(project.id)}#thread/${encodeURIComponent(state.svp.thread_id)}"`
        : 'button type="button"';
      return `<div class="pinned-project-row" data-project-id="${escHtml(project.id)}">
        <${control} class="pinned-project-select"${current} title="${name} · ${escHtml(project.workspace_path)}">
          ${projectColorDotHtml(color)}<span class="pinned-project-name"${svp ? ' data-i18n="sidebar.svp"' : ""}>${name}</span><span class="project-status-badges"></span>
        </${svp ? "a" : "button"}>
        ${projectPageButton(project, true)}${projectPinButton(project, true)}
      </div>`;
    }, storedColors);
    if (focusId) {
      const row = [...list.children].find((item) => item.dataset.projectId === focusId);
      const controlSelector = focused.matches(".project-pin-toggle")
        ? ".project-pin-toggle"
        : focused.matches(".project-page-trigger")
          ? ".project-page-trigger"
          : ".pinned-project-select";
      const control = row?.querySelector(controlSelector);
      (control || list.querySelector(".pinned-project-select") || $("btn-project-switcher")).focus({ preventScroll: true });
    }
  }

  function acceptProjectPickerSettings(project, updated) {
    if (!project || !updated || updated.updated_at < project.updated_at) return false;
    const projectRuntimeKeys = ["coordinator_driver", "coordinator_model", "coordinator_effort",
      "worker_driver", "worker_model", "worker_effort"];
    const policies = ["coordinator_fallback", "worker_fallback"];
    const name = typeof updated.name === "string" ? updated.name : project.name;
    const description = typeof updated.description === "string" ? updated.description : project.description;
    const pinned = typeof updated.pinned === "boolean" ? updated.pinned : project.pinned;
    const checkCmd = typeof updated.check_cmd === "string" ? updated.check_cmd : project.check_cmd;
    const approvalMode = updated.approval_mode ?? project.approval_mode;
    const hasCoordRunningMode = typeof updated.coordinator_running_mode === "string";
    const coordRunningMode = hasCoordRunningMode
      ? normalizeCoordRunningMode(updated.coordinator_running_mode)
      : project.coordinator_running_mode;
    const hasThemeColor = typeof updated.theme_color === "string";
    const themeColor = hasThemeColor ? normalizeProjectColor(updated.theme_color) : project.theme_color;
    if (project.name === name && project.description === description && project.pinned === pinned && project.check_cmd === checkCmd &&
        project.approval_mode === approvalMode &&
        project.coordinator_running_mode === coordRunningMode &&
        project.theme_color === themeColor &&
        policies.every(key => updated[key] === undefined || JSON.stringify(project[key]) === JSON.stringify(updated[key])) &&
        projectRuntimeKeys.every(key => updated[key] === undefined || project[key] === updated[key]) &&
        project.updated_at === updated.updated_at) return false;
    project.name = name;
    project.description = description;
    project.pinned = pinned;
    project.check_cmd = checkCmd;
    project.approval_mode = approvalMode;
    if (hasCoordRunningMode) project.coordinator_running_mode = coordRunningMode;
    if (hasThemeColor) project.theme_color = themeColor;
    for (const key of [...projectRuntimeKeys, ...policies]) {
      if (updated[key] !== undefined) project[key] = updated[key];
    }
    project.updated_at = updated.updated_at;
    return true;
  }

  function preserveNewerProjectPickerSettings(projects, timestampsAtRequest) {
    const current = new Map(state.projects.map((project) => [project.id, project]));
    for (const project of projects) {
      const previous = current.get(project.id);
      const updatedDuringRequest = !timestampsAtRequest || previous?.updated_at !== timestampsAtRequest.get(project.id);
      if (updatedDuringRequest && previous?.updated_at > project.updated_at) acceptProjectPickerSettings(project, previous);
    }
    return projects;
  }

  async function toggleProjectPin(id) {
    const project = state.projects.find((item) => item.id === id);
    if (!project || pendingProjectPins.has(id)) return;
    const pinned = !isProjectPinned(project);
    pendingProjectPins.set(id, { pinned, optimistic: true });
    renderProjectPicker();
    try {
      const { project: updated } = await apiJson(`/api/projects/${id}`, {
        method: "PATCH",
        body: JSON.stringify({ pinned }),
      });
      acceptProjectPickerSettings(state.projects.find((entry) => entry.id === id), updated);
    } catch (err) {
      toast(tr("project.pinFailed", { msg: err.message }));
    } finally {
      pendingProjectPins.delete(id);
      renderProjectPicker();
      refreshProjects().catch(() => {});
    }
  }

  const approvalModes = {
    standard: { label: "approval.modeStandard", help: "approval.modeStandardHelp", pill: "approval.modeStandardPill" },
    auto_local: { label: "approval.modeAutoLocal", help: "approval.modeAutoLocalHelp", pill: "approval.modeAutoLocalPill" },
    auto_all: { label: "approval.modeAutoAll", help: "approval.modeAutoAllHelp" },
  };
  const pendingProjectApprovalModes = new Map();
  let ppApprovalApplyAllSaving = false;

  function effectiveApprovalMode(project) {
    if (!project) return "";
    const pending = project.id && pendingProjectApprovalModes.get(project.id);
    return pending ? pending.mode : (project.approval_mode || "");
  }

  function syncProjectPageApprovalRulesVisibility(mode) {
    const details = $("pp-approvals");
    if (!details) return;
    const hide = mode === "auto_all";
    details.classList.toggle("hidden", hide);
    if (hide) details.open = false;
  }

  function renderApprovalModeHelp(selectId = "pp-approval-mode", helpId = "pp-approval-mode-help") {
    const { value } = $(selectId);
    $(helpId).textContent = tr(approvalModes[value]?.help || "approval.modeStandardHelp");
  }

  function syncApprovalModeSetting(project, reset = false) {
    const select = $("pp-approval-mode");
    const savedMode = project?.approval_mode ?? "standard";
    const pending = project?.id ? pendingProjectApprovalModes.get(project.id) : null;
    $("pp-approval-mode-field").classList.toggle("hidden", !project?.approval_mode);
    if (pending) {
      select.value = pending.mode;
    } else if (reset || select.value === select.dataset.savedMode) {
      select.value = savedMode;
    }
    select.dataset.savedMode = savedMode;
    renderApprovalModeHelp("pp-approval-mode", "pp-approval-mode-help");
    syncProjectPageApprovalRulesVisibility(select.value);
  }

  function applyBulkProjectsUpdate(updatedProjects, runtimeRole = null) {
    if (!Array.isArray(updatedProjects) || !updatedProjects.length) return;
    const byId = new Map(updatedProjects.map((item) => [item.id, item]));
    let listMatched = 0;
    for (const project of state.projects) {
      const updated = byId.get(project.id);
      if (!updated) continue;
      listMatched++;
      if (updated.updated_at < project.updated_at) continue;
      acceptProjectPickerSettings(project, updated);
      syncProjectColorCacheEntry(project);
      applyWsEventToProjectSnapshot(updated.id, "project.updated", { project: updated });
    }
    if (state.activeProjectId && byId.has(state.activeProjectId)) {
      const activeUpdated = byId.get(state.activeProjectId);
      if (state.activeProject && acceptProjectPickerSettings(state.activeProject, activeUpdated) &&
          runtimeRole && state.projectPageOpen && state.projectPageTab === "settings") {
        // Refresh only this role. Preserve other unsaved settings in the form.
        renderProjectRole(state.activeProject, runtimeRole);
      }
      syncActiveProjectSnapshot();
      for (const pane of Object.values(conversationPanes)) renderChatHeader(pane);
    }
    renderProjectPicker();
    if (!state.bootHydratedFromSnapshot) scheduleBootSnapshotSave();
    if (listMatched !== updatedProjects.length || (!runtimeRole && state.projects.length !== updatedProjects.length)) {
      refreshProjects().catch(() => {});
    }
  }

  async function persistProjectApprovalMode(projectId, mode) {
    if (!projectId || !approvalModes[mode]) return;
    const existing = pendingProjectApprovalModes.get(projectId);
    if (existing) {
      existing.mode = mode;
      existing.dirty = true;
      return;
    }
    const entry = { mode, dirty: true };
    pendingProjectApprovalModes.set(projectId, entry);
    try {
      while (entry.dirty) {
        entry.dirty = false;
        const sentMode = entry.mode;
        try {
          const { project: updated } = await apiJson(`/api/projects/${projectId}`, {
            method: "PATCH",
            body: JSON.stringify({ approval_mode: sentMode }),
          });
          if (pendingProjectApprovalModes.get(projectId) !== entry) return;
          if (updated && typeof updated.approval_mode === "string") {
            const listProject = state.projects.find((item) => item.id === projectId);
            acceptProjectPickerSettings(listProject, updated);
            if (state.activeProject?.id === projectId) {
              acceptProjectPickerSettings(state.activeProject, updated);
              syncActiveProjectSnapshot();
            } else {
              applyWsEventToProjectSnapshot(projectId, "project.updated", { project: updated });
            }
          }
        } catch (err) {
          if (pendingProjectApprovalModes.get(projectId) !== entry) return;
          if (entry.dirty) continue;
          pendingProjectApprovalModes.delete(projectId);
          const confirmed = state.projects.find((item) => item.id === projectId)
            || (state.activeProject?.id === projectId ? state.activeProject : null);
          renderProjectPicker();
          if (state.projectPageOpen && state.projectPageTab === "settings" && projectId === state.activeProjectId && confirmed) {
            syncApprovalModeSetting(confirmed, true);
          }
          toast(tr("approval.modeFailedToast", { msg: err.message }));
          return;
        }
      }
    } finally {
      if (pendingProjectApprovalModes.get(projectId) === entry) {
        pendingProjectApprovalModes.delete(projectId);
      }
    }
    const confirmed = state.projects.find((item) => item.id === projectId)
      || (state.activeProject?.id === projectId ? state.activeProject : null);
    renderProjectPicker();
    if (state.projectPageOpen && state.projectPageTab === "settings" && projectId === state.activeProjectId && confirmed) {
      syncApprovalModeSetting(confirmed, true);
    }
    const confirmedMode = confirmed?.approval_mode || entry.mode;
    toast(tr("approval.modeSavedToast", { mode: tr(approvalModes[confirmedMode]?.label || "approval.modeStandard") }));
  }

  function handleProjectPageApprovalModeChange() {
    const select = $("pp-approval-mode");
    const mode = select.value;
    renderApprovalModeHelp("pp-approval-mode", "pp-approval-mode-help");
    syncProjectPageApprovalRulesVisibility(mode);
    const projectId = state.activeProjectId;
    if (!projectId || !approvalModes[mode]) return;
    const targetProject = state.projects.find((item) => item.id === projectId) || state.activeProject;
    if (!targetProject || effectiveApprovalMode(targetProject) === mode) return;
    const savePromise = persistProjectApprovalMode(projectId, mode);
    renderProjectPicker();
    void savePromise;
  }

  async function applyApprovalModeToAllProjects() {
    if (ppApprovalApplyAllSaving) return;
    const select = $("pp-approval-mode");
    const button = $("btn-pp-approval-apply-all");
    const mode = select?.value;
    if (!mode || !approvalModes[mode]) return;
    ppApprovalApplyAllSaving = true;
    if (button) button.disabled = true;
    try {
      const data = await apiJson("/api/projects/approval-mode", {
        method: "PUT",
        body: JSON.stringify({ approval_mode: mode }),
      });
      const updatedProjects = Array.isArray(data?.projects) ? data.projects : [];
      const count = typeof data?.updated_count === "number" ? data.updated_count : updatedProjects.length;
      pendingProjectApprovalModes.clear();
      applyBulkProjectsUpdate(updatedProjects);
      if (state.projectPageOpen && state.projectPageTab === "settings" && state.activeProjectId) {
        const confirmed = state.projects.find((item) => item.id === state.activeProjectId) || state.activeProject;
        if (confirmed) syncApprovalModeSetting(confirmed, true);
      }
      const modeLabel = tr(approvalModes[mode]?.label || "approval.modeStandard");
      toast(tr("approval.applyAllToast", { mode: modeLabel, n: count }));
    } catch (err) {
      toast(tr("approval.applyAllFailedToast", { msg: err.message }));
    } finally {
      ppApprovalApplyAllSaving = false;
      if (button) button.disabled = false;
    }
  }

  const coordRunningModes = {
    steer: { label: "project.coordRunningModeSteer", help: "project.coordRunningModeSteerHelp" },
    queue: { label: "project.coordRunningModeQueue", help: "project.coordRunningModeQueueHelp" },
  };
  const pendingProjectCoordModes = new Map();

  function normalizeCoordRunningMode(mode) {
    return mode === "queue" ? "queue" : "steer";
  }

  function effectiveCoordRunningMode(project) {
    if (!project) return "steer";
    const pending = project.id && pendingProjectCoordModes.get(project.id);
    return normalizeCoordRunningMode(pending ? pending.mode : project.coordinator_running_mode);
  }

  function isCoordinatorSteerDefault(
    thread,
    project = (state.projects?.find((item) => item.id === state.activeProjectId) || state.activeProject)
  ) {
    // A reply to a sleeping turn must reach it now, even in queue mode.
    if (isThreadWaiting(thread)) return true;
    if (!thread || thread.role !== "coordinator") return false;
    if (thread.channel_running_mode) return thread.channel_running_mode === "steer";
    return effectiveCoordRunningMode(project) !== "queue";
  }

  function composerRunningSendMode(thread, project) {
    if (!thread || (thread.pending_request && !thread.pending_request.choice)) return "queue";
    if (thread.role === "worker") return "steer";
    const useSteer = project === undefined
      ? isCoordinatorSteerDefault(thread)
      : isCoordinatorSteerDefault(thread, project);
    return useSteer ? "steer" : "queue";
  }

  function renderCoordRunningModeHelp() {
    const select = $("pp-coord-running-mode");
    const help = $("pp-coord-running-mode-help");
    if (!select || !help) return;
    help.textContent = tr(coordRunningModes[select.value]?.help || "project.coordRunningModeSteerHelp");
  }

  function syncCoordRunningModeSetting(project, reset = false) {
    const select = $("pp-coord-running-mode");
    if (!select) return;
    const savedMode = normalizeCoordRunningMode(project?.coordinator_running_mode);
    const pending = project?.id ? pendingProjectCoordModes.get(project.id) : null;
    if (pending) {
      select.value = pending.mode;
    } else if (reset || select.value === select.dataset.savedMode) {
      select.value = savedMode;
    }
    select.dataset.savedMode = savedMode;
    renderCoordRunningModeHelp();
  }

  async function persistProjectCoordRunningMode(projectId, mode) {
    if (!projectId || !coordRunningModes[mode]) return;
    const existing = pendingProjectCoordModes.get(projectId);
    if (existing) {
      existing.mode = mode;
      existing.dirty = true;
      return;
    }
    const entry = { mode, dirty: true };
    pendingProjectCoordModes.set(projectId, entry);
    try {
      while (entry.dirty) {
        entry.dirty = false;
        const sentMode = entry.mode;
        try {
          const { project: updated } = await apiJson(`/api/projects/${projectId}`, {
            method: "PATCH",
            body: JSON.stringify({ coordinator_running_mode: sentMode }),
          });
          if (pendingProjectCoordModes.get(projectId) !== entry) return;
          if (updated && typeof updated.coordinator_running_mode === "string") {
            const listProject = state.projects.find((item) => item.id === projectId);
            acceptProjectPickerSettings(listProject, updated);
            if (state.activeProject?.id === projectId) {
              acceptProjectPickerSettings(state.activeProject, updated);
              syncActiveProjectSnapshot();
            } else {
              applyWsEventToProjectSnapshot(projectId, "project.updated", { project: updated });
            }
          }
        } catch (err) {
          if (pendingProjectCoordModes.get(projectId) !== entry) return;
          if (entry.dirty) continue;
          pendingProjectCoordModes.delete(projectId);
          const confirmed = state.projects.find((item) => item.id === projectId)
            || (state.activeProject?.id === projectId ? state.activeProject : null);
          if (projectId === state.activeProjectId) {
            for (const pane of Object.values(conversationPanes)) renderChatHeader(pane);
          }
          if (state.projectPageOpen && state.projectPageTab === "settings" && projectId === state.activeProjectId && confirmed) {
            syncCoordRunningModeSetting(confirmed, true);
          }
          toast(tr("project.coordRunningModeFailedToast", { msg: err.message }));
          return;
        }
      }
    } finally {
      if (pendingProjectCoordModes.get(projectId) === entry) {
        pendingProjectCoordModes.delete(projectId);
      }
    }
    const confirmed = state.projects.find((item) => item.id === projectId)
      || (state.activeProject?.id === projectId ? state.activeProject : null);
    if (projectId === state.activeProjectId) {
      for (const pane of Object.values(conversationPanes)) renderChatHeader(pane);
    }
    if (state.projectPageOpen && state.projectPageTab === "settings" && projectId === state.activeProjectId && confirmed) {
      syncCoordRunningModeSetting(confirmed, true);
    }
    const confirmedMode = normalizeCoordRunningMode(confirmed?.coordinator_running_mode || entry.mode);
    toast(tr("project.coordRunningModeSavedToast", {
      mode: tr(coordRunningModes[confirmedMode]?.label || "project.coordRunningModeSteer"),
    }));
  }

  function handleProjectPageCoordRunningModeChange() {
    const select = $("pp-coord-running-mode");
    const mode = select?.value;
    renderCoordRunningModeHelp();
    const projectId = state.activeProjectId;
    if (!projectId || !coordRunningModes[mode]) return;
    const targetProject = state.projects.find((item) => item.id === projectId) || state.activeProject;
    if (!targetProject || effectiveCoordRunningMode(targetProject) === mode) return;
    const savePromise = persistProjectCoordRunningMode(projectId, mode);
    for (const pane of Object.values(conversationPanes)) renderChatHeader(pane);
    void savePromise;
  }


  function syncProjectPagePinSetting(project, reset = false) {
    const pin = $("pp-pinned");
    if (reset) shared.ppPinEdited = false;
    if (!shared.ppPinEdited) pin.checked = Boolean(project && isProjectPinned(project));
    pin.disabled = Boolean(project && pendingProjectPins.has(project.id));
  }

  function resolveProjectSwitcherState(bootStatus, project) {
    if (project?.name) return { key: null, text: project.name };
    const key = bootStatus === "loading"
      ? "boot.loadingShort"
      : bootStatus === "error"
        ? "boot.loadFailedShort"
        : "project.noneYet";
    return { key, text: tr(key) };
  }

  function renderProjectPicker() {
    const currentId = displayProjectId();
    const active = state.projects.find((project) => project.id === currentId);
    const project = active || (state.projects.length ? state.activeProject : null);
    const workspace = project?.workspace_path || "";
    i18n?.setNeedsInputCount(state.projects.reduce((total, item) => total + (item.needs_input_count || 0), 0));
    const notifications = $("btn-attention-notifications");
    notifications.classList.toggle("hidden", !window.Notification);
    notifications.setAttribute("aria-pressed", String(attentionNotificationsEnabled()));
    const switcherName = $("project-switcher-name");
    const switcherState = resolveProjectSwitcherState(state.projectTransition ? "loading" : state.bootStatus, project);
    if (switcherState.key) switcherName.dataset.i18n = switcherState.key;
    else delete switcherName.dataset.i18n;
    switcherName.textContent = switcherState.text;
    applyActiveProjectAccent(project);
    const approvalPill = $("project-approval-mode-pill");
    const label = approvalModes[effectiveApprovalMode(project)]?.pill;
    approvalPill.classList.toggle("hidden", !label);
    approvalPill.textContent = label ? tr(label) : "";
    renderCoordinatorProjectTitle(conversationPanes.coordinator, getActiveThread(conversationPanes.coordinator));
    const running = project?.running_count || 0;
    $("project-switcher-status").classList.toggle("hidden", !running);
    $("btn-project-switcher").title = running ? tr("project.runningCount", { n: running }) : "";
    $("project-path-pill").textContent = workspace;
    $("project-path-pill").title = workspace;
    $("btn-sidebar-search").disabled = !state.projects.length;
    renderTasksSidebarBadges();
    for (const pane of Object.values(conversationPanes)) {
      pane.el("btn-open-file").disabled = !state.activeProjectId;
      pane.el("btn-menu-open-file").disabled = !state.activeProjectId;
      pane.el("btn-open-diff").disabled = !state.activeProjectId;
    }
    renderPinnedProjects();
    if (state.projectPageOpen && state.activeProjectId) {
      const liveProject = state.projects.find((item) => item.id === state.activeProjectId) || state.activeProject;
      renderProjectPageHeader(liveProject);
      if (state.projectPageTab === "settings" && liveProject) {
        syncProjectPagePinSetting(liveProject);
        syncApprovalModeSetting(liveProject, false);
        syncCoordRunningModeSetting(liveProject, false);
        renderProjectColorPicker("pp", liveProject);
        renderFallbackSettings("pp", liveProject, false);
      }
    }
    if ($("btn-project-switcher").getAttribute("aria-expanded") === "true") renderProjectSwitcherList();
  }

  function renderProjectSwitcherList() {
    const list = $("project-switcher-list");
    const search = $("project-switcher-search");
    const reorder = $("btn-project-reorder");
    const empty = $("project-switcher-empty");
    const focused = document.activeElement;
    const focusRow = list.contains(focused) ? focused.closest("[data-project-id]") : null;
    const pinFocused = focused?.matches(".project-pin-toggle");
    const pageFocused = focused?.matches(".project-page-trigger");
    const focusStep = focused?.dataset.step;
    const canFilter = state.projects.length >= 3;
    search.classList.toggle("hidden", !canFilter);
    reorder.classList.toggle("hidden", state.projects.length < 2);
    reorder.setAttribute("aria-pressed", String(projectPicker.reordering));
    const filter = canFilter ? search.value.trim().toLowerCase() : "";
    const projects = state.projects.filter((project) =>
      project.name.toLowerCase().includes(filter) || workspaceBasename(project.workspace_path).toLowerCase().includes(filter)
    );
    const touchOnly = window.matchMedia("(any-pointer: coarse)").matches
      && !window.matchMedia("(any-pointer: fine)").matches;
    const draggable = !filter && !touchOnly;
    const buttonDisabled = Boolean(projectPicker.pending || filter);
    const activeId = displayProjectId();
    const storedColors = readStoredProjectColors();
    renderProjectRows(list, projects, (project) => {
      const id = escHtml(project.id);
      const name = escHtml(project.name);
      const active = project.id === activeId;
      const color = resolveDisplayProjectColor(project, storedColors);
      const index = state.projects.indexOf(project);
      const handle = draggable && state.projects.length > 1
        ? `<span class="project-drag-handle" draggable="true" aria-hidden="true">⋮⋮</span>`
        : "";
      const buttons = projectPicker.reordering && state.projects.length > 1
        ? `<div class="project-reorder-actions">
            <button type="button" class="icon-btn" data-step="-1" aria-label="${escHtml(tr("project.moveUp", { name: project.name }))}" aria-disabled="${buttonDisabled || index === 0}">↑</button>
            <button type="button" class="icon-btn" data-step="1" aria-label="${escHtml(tr("project.moveDown", { name: project.name }))}" aria-disabled="${buttonDisabled || index === state.projects.length - 1}">↓</button>
          </div>`
        : "";
      const pageBtn = projectPicker.reordering ? "" : projectPageButton(project);
      return `<div class="project-switcher-row" role="listitem" data-project-id="${id}">${handle}
        <button type="button" class="project-switcher-option" aria-current="${active}">
          ${projectColorDotHtml(color)}
          <span class="project-switcher-labels">
            <span class="project-switcher-option-name">${name}</span>
            <span class="project-switcher-workspace">${escHtml(workspaceBasename(project.workspace_path))}</span>
          </span>
          <span class="project-status-badges"></span>
          <span class="project-switcher-check" aria-hidden="true">${active ? "✓" : ""}</span>
        </button>${pageBtn}${projectPinButton(project)}${buttons}</div>`;
    }, storedColors);
    empty.classList.toggle("hidden", projects.length > 0);
    empty.textContent = state.projects.length
      ? tr("project.noMatches")
      : state.bootStatus === "loading"
        ? tr("boot.loadingShort")
        : state.bootStatus === "error"
          ? tr("boot.loadFailedShort")
          : tr("project.noneYet");
    if (focusRow) {
      const row = [...list.children].find((item) => item.dataset.projectId === focusRow.dataset.projectId);
      const selector = focusStep
        ? `[data-step="${focusStep}"]`
        : pinFocused
          ? ".project-pin-toggle"
          : pageFocused
            ? ".project-page-trigger"
            : ".project-switcher-option";
      (row?.querySelector(selector) || list).focus({ preventScroll: true });
    }
  }

  function attentionNotificationsEnabled() {
    return window.Notification?.permission === "granted" && readPreference("attention_notifications") === "1";
  }

  async function toggleAttentionNotifications() {
    if (!window.Notification) return;
    if (attentionNotificationsEnabled()) {
      writePreference("attention_notifications", "0");
    } else {
      const permission = await window.Notification.requestPermission();
      if (permission === "granted") writePreference("attention_notifications", "1");
      else if (permission === "denied") toast(tr("attention.notificationsDenied"));
    }
    renderProjectPicker();
  }

  const attentionNotified = new Set();

  function notifyPendingRequest(thread) {
    const request = pendingUserRequest(thread);
    // A device with Web Push on gets the server's notification instead.
    if (webPushActiveHere()) return;
    if (!request || !needsUserInput(thread) || !attentionNotificationsEnabled() ||
        (!document.hidden && document.hasFocus())) return;
    const key = `${request.id}/${request.source_message_id || ""}`;
    const saved = (readPreference("attention_notified") || "").split(",");
    if (attentionNotified.has(key) || saved.includes(key)) return;
    let notification;
    try {
      notification = new window.Notification(tr("attention.needsInput"), {
        body: displayThreadTitle(thread),
        tag: `terrace-${key}`,
      });
    } catch {
      return;
    }
    attentionNotified.add(key);
    writePreference("attention_notified", [...saved.filter(Boolean), key].slice(-100).join(","));
    notification.onclick = () => {
      window.focus();
      notification.close();
      void openAttentionThread(thread).catch((err) => toast(tr("error.failed", { msg: err.message })));
    };
  }

  async function openAttentionThread(thread) {
    if (thread.project_id === state.activeProjectId) {
      jumpToThread(thread.id, { pushHistory: true });
      return;
    }
    const hash = `#thread/${thread.id}`;
    if (document.querySelector(".modal-backdrop:not(.hidden), #memory-form:not(.hidden)")) {
      // Keep any unfinished project-scoped form in its original tab.
      const url = new URL(window.location.href);
      url.searchParams.set("project", thread.project_id);
      url.hash = hash;
      window.open(url.href, "_blank", "noopener");
      return;
    }
    setSidebarOpen(false);
    const position = (history.state?.terracePosition ?? conversationHistoryPosition) + 1;
    history.pushState({ ...history.state, terraceProjectId: thread.project_id, terracePosition: position }, "", hash);
    await loadProject(thread.project_id, true, { threadId: thread.id, question: true });
  }

  function setProjectSwitcherOpen(open, restoreFocus = false) {
    const trigger = $("btn-project-switcher");
    if (trigger.getAttribute("aria-expanded") === String(open)) return;
    // The popover hangs off the sidebar: a folded desktop sidebar unfolds first so the search can take focus.
    // (The phone drawer is opened by the caller and never reads the folded state.)
    if (open && isSidebarCollapsed() && !sidebarOverlayMq?.matches) setSidebarCollapsed(false);
    trigger.setAttribute("aria-expanded", String(open));
    $("project-switcher-popover").classList.toggle("hidden", !open);
    if (open) {
      $("project-switcher-search").value = "";
      projectPicker.reordering = false;
      renderProjectSwitcherList();
      const search = $("project-switcher-search");
      (search.classList.contains("hidden") ? $("project-switcher-list") : search).focus();
    } else {
      projectPicker.dragging = null;
      if (restoreFocus) trigger.focus({ preventScroll: true });
    }
  }

  function chooseProject(id, threadId = "") {
    shared.projectPageOpenSeq++;
    shared.projectPageOpenPending = false;
    setProjectSwitcherOpen(false, true);
    setSidebarOpen(false);
    const toggle = $("btn-toggle-sidebar");
    if (toggle?.checkVisibility()) toggle.focus({ preventScroll: true });
    // Coalesce repeated clicks only until this visit ends or navigation moves on.
    const svp = threadId ? state.svp : null;
    if (svp?.openingSeq === state.projectLoadSeq) return;
    const selection = loadProject(id, true, { pushHistory: true, threadId, restoreLast: threadId ? null : "panes" });
    const seq = state.projectLoadSeq;
    if (svp) svp.openingSeq = seq;
    selection.catch((err) => toast(tr("error.failed", { msg: err.message }))).finally(() => {
      if (svp?.openingSeq === seq) delete svp.openingSeq;
    });
  }

  async function reorderProjects(next) {
    if (projectPicker.pending || next === state.projects) return;
    const pending = { previous: state.projects, optimistic: next, refresh: false };
    projectPicker.pending = pending;
    projectPicker.revision++;
    state.projects = next;
    renderProjectPicker();
    try {
      const result = await apiJson("/api/projects/reorder", {
        method: "PUT",
        body: JSON.stringify({ project_ids: next.map((project) => project.id) }),
      }, (body) => body.trim() ? JSON.parse(body) : null);
      const settled = settleProjectOrder(state.projects, pending, result || {});
      if (settled !== state.projects) state.projects = preserveNewerProjectPickerSettings(settled);
    } catch (err) {
      state.projects = settleProjectOrder(state.projects, pending, { failed: true });
      toast(tr("project.reorderFailed", { msg: err.message }));
    } finally {
      projectPicker.pending = null;
      renderProjectPicker();
      if (pending.refresh) refreshProjects().catch(() => {});
    }
  }

  function bindProjectSwitcher() {
    const trigger = $("btn-project-switcher");
    const popover = $("project-switcher-popover");
    const list = $("project-switcher-list");
    trigger.addEventListener("click", () => setProjectSwitcherOpen(trigger.getAttribute("aria-expanded") !== "true", true));
    trigger.addEventListener("keydown", (event) => {
      if (event.key !== "ArrowDown" && event.key !== "ArrowUp") return;
      event.preventDefault();
      setProjectSwitcherOpen(true);
      const options = list.querySelectorAll(".project-switcher-option");
      (event.key === "ArrowDown" ? options[0] : options[options.length - 1])?.focus();
    });
    document.addEventListener("click", (event) => {
      const path = event.composedPath();
      if (!path.includes(trigger) && !path.includes(popover)) setProjectSwitcherOpen(false);
    });
    $("project-switcher-search").addEventListener("input", renderProjectSwitcherList);
    $("btn-project-reorder").addEventListener("click", () => {
      projectPicker.reordering = !projectPicker.reordering;
      renderProjectSwitcherList();
    });
    $("btn-switcher-new-project").addEventListener("click", () => {
      setProjectSwitcherOpen(false, true);
      openProjectModal();
    });
    popover.addEventListener("keydown", (event) => {
      if (event.isComposing || event.target.closest("button:not(.project-switcher-option)")) return;
      const options = [...list.querySelectorAll(".project-switcher-option")];
      const index = options.indexOf(event.target);
      if (event.key === "ArrowDown" || event.key === "ArrowUp") {
        event.preventDefault();
        const next = event.key === "ArrowDown" ? index + 1 : index < 0 ? options.length - 1 : index - 1;
        options[Math.max(0, Math.min(options.length - 1, next))]?.focus();
      } else if (event.key === "Enter" && index === -1) {
        const option = options.find((item) => item.getAttribute("aria-current") === "true") || options[0];
        if (!option) return;
        event.preventDefault();
        chooseProject(option.parentElement.dataset.projectId);
      }
    });
    $("pinned-projects-list").addEventListener("keydown", (event) => {
      if (event.key !== " " || event.target.id !== "svp-link" || event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return;
      event.preventDefault();
      if (!event.repeat) event.target.click();
    });
    $("pinned-projects-list").addEventListener("click", (event) => {
      const row = event.target.closest("[data-project-id]");
      if (!row) return;
      if (event.target.closest(".project-page-trigger")) {
        event.stopPropagation();
        const pid = row.dataset.projectId;
        void openProjectPageForProject(pid, {
          returnFocus: () => $("pinned-projects-list").querySelector(`[data-project-id="${CSS.escape(pid)}"] .project-page-trigger`) || $("btn-project-switcher"),
        });
      } else if (event.target.closest(".project-pin-toggle")) {
        event.stopPropagation();
        void toggleProjectPin(row.dataset.projectId);
      } else if (event.target.closest("#svp-link")) {
        if (event.button || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.defaultPrevented) return;
        event.preventDefault();
        if (row.dataset.projectId === state.svp?.project_id) chooseProject(row.dataset.projectId, state.svp.thread_id);
      } else if (event.target.closest(".pinned-project-select")) {
        chooseProject(row.dataset.projectId);
      }
    });
    list.addEventListener("click", (event) => {
      const row = event.target.closest("[data-project-id]");
      if (!row) return;
      if (event.target.closest(".project-page-trigger")) {
        event.stopPropagation();
        void openProjectPageForProject(row.dataset.projectId, {
          returnFocus: () => $("btn-project-switcher"),
        });
        return;
      }
      if (event.target.closest(".project-pin-toggle")) {
        event.stopPropagation();
        void toggleProjectPin(row.dataset.projectId);
        return;
      }
      const step = event.target.closest("[data-step]");
      if (step?.getAttribute("aria-disabled") === "false") {
        const index = state.projects.findIndex((project) => project.id === row.dataset.projectId);
        const direction = Number(step.dataset.step);
        const target = state.projects[index + direction];
        if (target) reorderProjects(moveProject(state.projects, row.dataset.projectId, target.id, direction > 0));
      } else if (event.target.closest(".project-switcher-option")) {
        chooseProject(row.dataset.projectId);
      }
    });

    function clearDropTarget() {
      list.querySelector(".drop-before, .drop-after")?.classList.remove("drop-before", "drop-after");
    }
    list.addEventListener("dragstart", (event) => {
      const handle = event.target.closest(".project-drag-handle");
      if (!handle || projectPicker.pending) {
        event.preventDefault();
        return;
      }
      projectPicker.dragging = handle.parentElement.dataset.projectId;
      event.dataTransfer.effectAllowed = "move";
      event.dataTransfer.setData("text/plain", projectPicker.dragging);
    });
    list.addEventListener("dragover", (event) => {
      const row = event.target.closest("[data-project-id]");
      clearDropTarget();
      if (!row || !projectPicker.dragging || row.dataset.projectId === projectPicker.dragging) return;
      event.preventDefault();
      event.dataTransfer.dropEffect = "move";
      const rect = row.getBoundingClientRect();
      row.classList.add(event.clientY > rect.top + rect.height / 2 ? "drop-after" : "drop-before");
    });
    list.addEventListener("drop", (event) => {
      const row = event.target.closest("[data-project-id]");
      if (!row || !projectPicker.dragging) return;
      event.preventDefault();
      const rect = row.getBoundingClientRect();
      const next = moveProject(state.projects, projectPicker.dragging, row.dataset.projectId, event.clientY > rect.top + rect.height / 2);
      projectPicker.dragging = null;
      clearDropTarget();
      reorderProjects(next);
    });
    list.addEventListener("dragleave", (event) => {
      if (!list.contains(event.relatedTarget)) clearDropTarget();
    });
    list.addEventListener("dragend", () => {
      projectPicker.dragging = null;
      clearDropTarget();
    });
  }

export {
  PROJECT_COLOR_PRESETS, normalizeProjectColor,
  projectPicker, pinnedProjects, switchPinnedProject, pendingProjectPins, workspaceBasename, displayProjectId, PROJECT_COLORS_STORAGE_KEY,
  pendingProjectColors, readStoredProjectColors, writeStoredProjectColor, syncProjectColorCache, syncProjectColorCacheEntry,
  resolveDisplayProjectColor, hashProjectColor, projectColorAttrs, projectColorDotHtml, setProjectColor, applyActiveProjectAccent, renderProjectColorPicker, wireProjectColorPicker, projectColorDraft,
  acceptProjectPickerSettings, preserveNewerProjectPickerSettings, pendingProjectApprovalModes,
  renderApprovalModeHelp, syncApprovalModeSetting, applyBulkProjectsUpdate,
  handleProjectPageApprovalModeChange, applyApprovalModeToAllProjects, pendingProjectCoordModes,
  isCoordinatorSteerDefault, composerRunningSendMode, renderCoordRunningModeHelp,
  syncCoordRunningModeSetting, handleProjectPageCoordRunningModeChange, syncProjectPagePinSetting,
  renderProjectPicker, toggleAttentionNotifications, notifyPendingRequest, openAttentionThread, setProjectSwitcherOpen,
  bindProjectSwitcher,
};
