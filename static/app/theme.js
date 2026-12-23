import { $, tr } from "./state.js";
import { refreshMermaidTheme } from "./mermaid.js";
import { toast } from "./markdown.js";
import { readPreference, writePreference } from "./storage.js";
import { setProjectSwitcherOpen } from "./projects.js";
import { setSidebarOpen } from "./shell.js";


  const THEME_PREFS = ["system", "light", "dark"];
  const systemThemeMq = window.matchMedia?.("(prefers-color-scheme: dark)");

  function normalizeThemePref(value) {
    return THEME_PREFS.includes(value) ? value : "system";
  }

  function resolveEffectiveTheme(pref, prefersDark = Boolean(systemThemeMq?.matches)) {
    const normalized = normalizeThemePref(pref);
    return normalized === "system" ? (prefersDark ? "dark" : "light") : normalized;
  }

  function getThemePref() {
    return normalizeThemePref(document.documentElement?.dataset?.themePref || readPreference("theme"));
  }

  function themePrefLabel(pref) {
    const normalized = normalizeThemePref(pref);
    if (normalized === "light") return tr("theme.light");
    if (normalized === "dark") return tr("theme.dark");
    return tr("theme.system");
  }

  function parseThemeSlashArgument(argument) {
    const token = String(argument || "").trim().toLowerCase();
    if (!token) return null;
    if (token === "system" || token === "auto" || token === "default" || token === "跟随系统" || token === "系统") return "system";
    if (token === "light" || token === "浅色" || token === "亮色") return "light";
    if (token === "dark" || token === "深色" || token === "暗色") return "dark";
    return null;
  }

  function nextThemePrefForToggle(pref = getThemePref(), prefersDark = Boolean(systemThemeMq?.matches)) {
    const current = normalizeThemePref(pref);
    if (current === "system") return prefersDark ? "light" : "dark";
    if (current === "light") return prefersDark ? "dark" : "system";
    return prefersDark ? "system" : "light";
  }

  function setEffectiveTheme(pref, theme) {
    const root = document.documentElement;
    const changed = root.dataset.theme !== theme;
    root.dataset.themePref = pref;
    root.dataset.theme = theme;
    if (changed) refreshMermaidTheme();
    const meta = $("meta-theme-color");
    if (!meta) return;
    const computedBg = typeof getComputedStyle === "function"
      ? getComputedStyle(document.documentElement).getPropertyValue("--bg").trim()
      : "";
    meta.content = computedBg || (theme === "dark" ? "#191919" : "#ffffff");
  }

  function isThemePickerOpen() {
    const menu = $("theme-picker-menu");
    return Boolean(menu && !menu.classList.contains("hidden"));
  }

  function themePickerOptions() {
    const menu = $("theme-picker-menu");
    return menu ? Array.from(menu.querySelectorAll('[role="menuitemradio"]')) : [];
  }

  function focusThemePickerOption(option) {
    if (!option) return;
    for (const item of themePickerOptions()) {
      item.tabIndex = item === option ? 0 : -1;
    }
    option.focus({ preventScroll: true });
  }

  function positionThemePicker() {
    const menu = $("theme-picker-menu");
    const trigger = $("btn-theme");
    const sidebar = $("sidebar");
    if (!menu || !trigger || !sidebar || menu.classList.contains("hidden")) return;
    const sbRect = sidebar.getBoundingClientRect();
    const btnRect = trigger.getBoundingClientRect();
    const edge = 10;
    const maxWidth = Math.max(120, sbRect.width - edge * 2);
    const menuWidth = Math.min(menu.offsetWidth || 168, maxWidth);
    const preferredLeft = btnRect.right - menuWidth;
    const clampedLeft = Math.min(
      Math.max(preferredLeft, sbRect.left + edge),
      Math.max(sbRect.left + edge, sbRect.right - edge - menuWidth)
    );
    menu.style.setProperty("--theme-picker-left", `${Math.round(clampedLeft - btnRect.left)}px`);
  }

  function renderThemePicker() {
    const trigger = $("btn-theme");
    const menu = $("theme-picker-menu");
    if (!trigger || !menu) return;
    const pref = getThemePref();
    for (const button of document.querySelectorAll("[data-setting-theme]")) {
      button.setAttribute("aria-pressed", String(button.dataset.settingTheme === pref));
    }
    const label = tr("theme.label", { mode: themePrefLabel(pref) });
    trigger.title = label;
    trigger.setAttribute("aria-label", label);
    const open = isThemePickerOpen();
    for (const option of themePickerOptions()) {
      const checked = option.dataset.themePref === pref;
      option.setAttribute("aria-checked", String(checked));
      if (!open) option.tabIndex = checked ? 0 : -1;
    }
    if (open) positionThemePicker();
  }

  function applyThemePreference(rawPref, { persist = true } = {}) {
    const pref = normalizeThemePref(rawPref);
    const theme = resolveEffectiveTheme(pref);
    setEffectiveTheme(pref, theme);
    if (persist) writePreference("theme", pref);
    renderThemePicker();
    return { pref, theme };
  }

  function openThemePicker({ focus = "checked" } = {}) {
    const trigger = $("btn-theme");
    const menu = $("theme-picker-menu");
    if (!trigger || !menu) return;
    setProjectSwitcherOpen(false);
    renderThemePicker();
    menu.classList.remove("hidden");
    trigger.setAttribute("aria-expanded", "true");
    positionThemePicker();
    const options = themePickerOptions();
    const target = focus === "first"
      ? options[0]
      : focus === "last"
        ? options[options.length - 1]
        : (options.find((item) => item.getAttribute("aria-checked") === "true") || options[0]);
    focusThemePickerOption(target);
  }

  function closeThemePicker(restoreFocus = false) {
    const trigger = $("btn-theme");
    const menu = $("theme-picker-menu");
    if (!trigger || !menu || menu.classList.contains("hidden")) return;
    menu.classList.add("hidden");
    trigger.setAttribute("aria-expanded", "false");
    renderThemePicker();
    if (restoreFocus) trigger.focus({ preventScroll: true });
  }

  function runSlashTheme(argument) {
    const trimmed = String(argument || "").trim();
    if (!trimmed) {
      const next = nextThemePrefForToggle();
      applyThemePreference(next, { persist: true });
      toast(tr("theme.label", { mode: themePrefLabel(next) }));
      return;
    }
    const parsed = parseThemeSlashArgument(trimmed);
    if (parsed) {
      applyThemePreference(parsed, { persist: true });
      toast(tr("theme.label", { mode: themePrefLabel(parsed) }));
      return;
    }
    if ($("btn-toggle-sidebar")?.offsetWidth) setSidebarOpen(true);
    openThemePicker();
  }

  function wireThemePicker() {
    const trigger = $("btn-theme");
    const menu = $("theme-picker-menu");
    if (!trigger || !menu) return;
    renderThemePicker();

    trigger.addEventListener("click", () => {
      if (isThemePickerOpen()) closeThemePicker(true);
      else openThemePicker();
    });
    trigger.addEventListener("keydown", (event) => {
      if (event.isComposing || event.keyCode === 229 || event.altKey || event.ctrlKey || event.metaKey) return;
      if (event.key === "ArrowDown") {
        event.preventDefault();
        openThemePicker({ focus: "checked" });
      } else if (event.key === "ArrowUp") {
        event.preventDefault();
        openThemePicker({ focus: "last" });
      }
    });

    menu.addEventListener("click", (event) => {
      const option = event.target.closest('[role="menuitemradio"][data-theme-pref]');
      if (!option) return;
      applyThemePreference(option.dataset.themePref, { persist: true });
      closeThemePicker(true);
    });
    menu.addEventListener("keydown", (event) => {
      if (event.isComposing || event.keyCode === 229 || event.altKey || event.ctrlKey || event.metaKey) return;
      const options = themePickerOptions();
      if (!options.length) return;
      const index = options.indexOf(document.activeElement);
      if (event.key === "ArrowDown" || event.key === "ArrowUp") {
        event.preventDefault();
        const step = event.key === "ArrowDown" ? 1 : -1;
        const base = index >= 0 ? index : 0;
        focusThemePickerOption(options[(base + step + options.length) % options.length]);
      } else if (event.key === "Home") {
        event.preventDefault();
        focusThemePickerOption(options[0]);
      } else if (event.key === "End") {
        event.preventDefault();
        focusThemePickerOption(options[options.length - 1]);
      } else if (event.key === "Enter" || event.key === " ") {
        const option = document.activeElement?.closest?.('[role="menuitemradio"][data-theme-pref]');
        if (option) {
          event.preventDefault();
          applyThemePreference(option.dataset.themePref, { persist: true });
          closeThemePicker(true);
        }
      } else if (event.key === "Escape") {
        event.preventDefault();
        closeThemePicker(true);
      } else if (event.key === "Tab") {
        closeThemePicker(false);
      }
    });

    document.addEventListener("click", (event) => {
      if (isThemePickerOpen() && !menu.contains(event.target) && !trigger.contains(event.target)) {
        closeThemePicker(false);
      }
    });

    const reposition = () => {
      if (isThemePickerOpen()) positionThemePicker();
    };
    window.addEventListener("resize", reposition);
    window.visualViewport?.addEventListener?.("resize", reposition);

    if (systemThemeMq) {
      const onSystemThemeChange = (event) => {
        if (getThemePref() !== "system") return;
        const theme = resolveEffectiveTheme("system", Boolean(event?.matches ?? systemThemeMq.matches));
        setEffectiveTheme("system", theme);
        renderThemePicker();
      };
      if (systemThemeMq.addEventListener) systemThemeMq.addEventListener("change", onSystemThemeChange);
      else if (systemThemeMq.addListener) systemThemeMq.addListener(onSystemThemeChange);
    }
  }

export {
  applyThemePreference, isThemePickerOpen, renderThemePicker, closeThemePicker, runSlashTheme, wireThemePicker,
};
