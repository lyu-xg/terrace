import { $ } from "./state.js";
import { setSidebarOpen, sidebarOverlayMq } from "./shell.js";
import { applyThemePreference } from "./theme.js";
import { usage } from "./boot.js";
import { openBridges, closeBridges } from "./bridges.js";
import { openWebPushSettings } from "./push.js";
import { openConnectedInstances } from "./federation.js";

let activeTab;
let returnFocus;

function visibleTabs() {
  return [...$("modal-terrace-settings").querySelectorAll('[role="tab"]:not(.hidden)')];
}

function leaveTab() {
  if (activeTab === "usage") usage.close();
  if (activeTab === "bridges") closeBridges();
  if (activeTab === "federation") $("settings-instances").replaceChildren();
  activeTab = null;
}

function openTerraceSettings(tab = "general", trigger = document.activeElement) {
  const dialog = $("modal-terrace-settings");
  const selected = visibleTabs().find(button => button.dataset.tab === tab) || $("settings-tab-general");
  tab = selected.dataset.tab;
  if (!dialog.open) {
    returnFocus = sidebarOverlayMq?.matches && $("sidebar").contains(trigger) ? $("btn-toggle-sidebar") : trigger;
    setSidebarOpen(false);
    leaveTab();
    dialog.showModal();
  }
  if (activeTab !== tab) {
    leaveTab();
    activeTab = tab;
    for (const button of dialog.querySelectorAll('[role="tab"]')) {
      const current = button === selected;
      button.setAttribute("aria-selected", String(current));
      button.tabIndex = current ? 0 : -1;
      const panel = $(button.getAttribute("aria-controls"));
      panel.classList.toggle("hidden", !current);
      if (current) panel.scrollTop = 0;
    }
    if (activeTab === "usage") usage.open();
    if (activeTab === "bridges") openBridges();
    if (activeTab === "notifications") openWebPushSettings();
    if (activeTab === "federation") openConnectedInstances();
  }
  selected.focus({ preventScroll: true });
  selected.scrollIntoView({ block: "nearest", inline: "nearest" });
  return dialog;
}

function wireTerraceSettings() {
  const dialog = $("modal-terrace-settings");
  const tabs = dialog.querySelector('[role="tablist"]');
  const mobile = window.matchMedia("(max-width: 639px)");
  const orient = () => tabs.setAttribute("aria-orientation", mobile.matches ? "horizontal" : "vertical");
  orient();
  mobile.addEventListener("change", orient);
  $("btn-terrace-settings").onclick = event => openTerraceSettings("general", event.currentTarget);
  $("pp-bridges").onclick = event => openTerraceSettings("bridges", event.currentTarget);
  $("settings-close").onclick = () => dialog.close();
  dialog.addEventListener("click", event => {
    if (event.target === dialog) dialog.close();
  });
  dialog.addEventListener("close", () => {
    if (dialog.open) return;
    leaveTab();
    returnFocus?.focus({ preventScroll: true });
    returnFocus = null;
  });
  $("settings-theme").onclick = event => {
    const option = event.target.closest("[data-setting-theme]");
    if (option) applyThemePreference(option.dataset.settingTheme);
  };
  tabs.onclick = event => {
    const button = event.target.closest('[role="tab"]');
    if (button) openTerraceSettings(button.dataset.tab);
  };
  tabs.onkeydown = event => {
    if (event.altKey || event.ctrlKey || event.metaKey) return;
    const buttons = visibleTabs();
    const index = buttons.indexOf(event.target);
    const last = buttons.length - 1;
    const next = {
      ArrowLeft: index ? index - 1 : last, ArrowUp: index ? index - 1 : last,
      ArrowRight: index === last ? 0 : index + 1, ArrowDown: index === last ? 0 : index + 1,
      Home: 0, End: last,
    }[event.key];
    if (index < 0 || next == null) return;
    event.preventDefault();
    openTerraceSettings(buttons[next].dataset.tab);
  };
  // Keep Tab inside the dialog even at the browser chrome boundary.
  dialog.addEventListener("keydown", event => {
    if (event.key !== "Tab") return;
    const controls = [...dialog.querySelectorAll("button, input, select, textarea, summary, a[href]")]
      .filter(el => el.tabIndex >= 0 && !el.disabled && el.checkVisibility() && !el.closest("[inert]"));
    if (document.activeElement === (event.shiftKey ? controls[0] : controls.at(-1))) {
      event.preventDefault();
      (event.shiftKey ? controls.at(-1) : controls[0]).focus();
    }
  });
}

export { openTerraceSettings, wireTerraceSettings };
