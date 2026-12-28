import { $, tr } from "./state.js";
import { refreshMermaidTheme } from "./mermaid.js";
import { toast } from "./markdown.js";
import { readPreference, writePreference } from "./storage.js";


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

  // Settings → General is the only place that shows the preference; keep its pressed state current.
  function renderThemeSettings() {
    const pref = getThemePref();
    for (const button of document.querySelectorAll("[data-setting-theme]")) {
      button.setAttribute("aria-pressed", String(button.dataset.settingTheme === pref));
    }
  }

  function applyThemePreference(rawPref, { persist = true } = {}) {
    const pref = normalizeThemePref(rawPref);
    const theme = resolveEffectiveTheme(pref);
    setEffectiveTheme(pref, theme);
    if (persist) writePreference("theme", pref);
    renderThemeSettings();
    return { pref, theme };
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
    toast(tr("theme.unknown"));
  }

  function wireThemeSystemListener() {
    renderThemeSettings();
    if (!systemThemeMq) return;
    const onSystemThemeChange = (event) => {
      if (getThemePref() !== "system") return;
      const theme = resolveEffectiveTheme("system", Boolean(event?.matches ?? systemThemeMq.matches));
      setEffectiveTheme("system", theme);
      renderThemeSettings();
    };
    if (systemThemeMq.addEventListener) systemThemeMq.addEventListener("change", onSystemThemeChange);
    else if (systemThemeMq.addListener) systemThemeMq.addListener(onSystemThemeChange);
  }

export {
  applyThemePreference, renderThemeSettings, runSlashTheme, wireThemeSystemListener,
};
