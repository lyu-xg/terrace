import { $, tr, conversationPanes } from "./state.js";
import { resizeComposerInput } from "./composer.js";
import { readLocal, writeLocal } from "./storage.js";
import { apiJson } from "./format.js";
import { setVoiceAvailable } from "./voice.js";
import { setSidebarOpen, sidebarOverlayMq } from "./shell.js";
import { applyThemePreference } from "./theme.js";
import { usage } from "./boot.js";
import { openBridges, closeBridges } from "./bridges.js";
import { openWebPushSettings } from "./push.js";
import { openConnectedInstances } from "./federation.js";

let activeTab;
let returnFocus;
let focusBeforeOpen;

function visibleTabs() {
  return [...$("modal-terrace-settings").querySelectorAll('[role="tab"]:not(.hidden)')];
}

function leaveTab() {
  if (activeTab === "general") {
    $("global-instructions-panel").open = false;
    $("voice-settings").open = false;
    $("stt-key").value = "";
  }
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
    focusBeforeOpen = document.activeElement;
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

function label(id, key) {
  const el = $(id);
  if (key) el.dataset.i18n = key;
  else delete el.dataset.i18n;
  el.textContent = key ? tr(key) : "";
}

function wireGlobalInstructions() {
  const panel = $("global-instructions-panel");
  const form = $("global-instructions-form");
  const fields = form.querySelector("fieldset");
  const text = $("global-instructions-text");
  const status = key => label("global-instructions-status", key);
  const path = "/api/settings/global-instructions";
  let loadSeq = 0;
  let saving = false;
  async function load() {
    const seq = ++loadSeq;
    fields.disabled = true;
    text.value = "";
    status(panel.open ? "globalInstructions.loading" : "");
    if (!panel.open || saving) return;
    try {
      const data = await apiJson(path);
      if (!panel.open || seq !== loadSeq) return;
      text.value = data.instructions;
      fields.disabled = false;
      status("");
    } catch (err) {
      if (!panel.open || seq !== loadSeq) return;
      status(err?.status === 403 ? "globalInstructions.restricted" : "globalInstructions.loadError");
    }
  }
  panel.ontoggle = load;
  text.oninput = () => status("");
  form.onsubmit = async event => {
    event.preventDefault();
    if (!panel.open || fields.disabled) return;
    const seq = loadSeq;
    let locked = false;
    saving = fields.disabled = true;
    status("globalInstructions.saving");
    try {
      const data = await apiJson(path, { method: "PUT", body: JSON.stringify({ instructions: text.value }) });
      if (!panel.open || seq !== loadSeq) return;
      text.value = data.instructions;
      status("globalInstructions.saved");
    } catch (err) {
      if (!panel.open || seq !== loadSeq) return;
      locked = err?.status === 403;
      status(locked ? "globalInstructions.restricted" : "globalInstructions.saveError");
    } finally {
      saving = false;
      // Clear a closed panel or reload one reopened while the PUT was pending.
      if (!panel.open || seq !== loadSeq) await load();
      else fields.disabled = locked;
    }
  };
}

function wireVoiceSettings() {
  const panel = $("voice-settings");
  const fields = $("stt-fields");
  const password = $("stt-key");
  const clear = $("stt-clear");
  const names = ["base_url", "model", "language", "prompt", "api_key_env"];
  let clearing = false;
  let savedKey = false;
  let saving = false;
  let loadSeq = 0;
  function show(config) {
    $("stt-enabled").checked = config.enabled;
    for (const name of names) $("stt-" + name).value = config[name];
    password.value = "";
    clearing = false;
    savedKey = config.api_key_source === "saved";
    clear.disabled = !savedKey;
    label("stt-key-source", savedKey ? "voice.savedKey" : config.api_key_configured ? "voice.envKey" : "voice.noKey");
    fields.disabled = false;
  }
  panel.ontoggle = async () => {
    const seq = ++loadSeq;
    password.value = "";
    if (!panel.open || saving) return;
    fields.disabled = true;
    label("stt-status", "voice.loading");
    try {
      const config = await apiJson("/api/settings/stt");
      if (!panel.open || seq !== loadSeq) return;
      show(config);
      label("stt-status", "");
    } catch (err) {
      if (!panel.open || seq !== loadSeq) return;
      label("stt-status", err.status === 403 ? "voice.restricted" : "voice.loadError");
    }
  };
  clear.onclick = () => {
    password.value = "";
    clearing = true;
    clear.disabled = true;
    label("stt-key-source", "voice.clearing");
  };
  password.oninput = () => {
    if (clearing && password.value.trim()) {
      clearing = false;
      clear.disabled = !savedKey;
      label("stt-key-source", "voice.savedKey");
    }
  };
  $("stt-form").onsubmit = async event => {
    event.preventDefault();
    if (fields.disabled) return;
    const data = { enabled: $("stt-enabled").checked, clear_api_key: clearing };
    for (const name of names) data[name] = $("stt-" + name).value.trim();
    if (password.value.trim()) data.api_key = password.value.trim();
    saving = fields.disabled = true;
    label("stt-status", "voice.saving");
    try {
      const config = await apiJson("/api/settings/stt", { method: "PUT", body: JSON.stringify(data) });
      show(config);
      setVoiceAvailable(config.available);
      label("stt-status", "voice.saved");
    } catch (err) {
      label("stt-status", err.status === 403 ? "voice.restricted" : "voice.saveError");
    } finally {
      saving = fields.disabled = false;
    }
  };
}

function wireReadingSetting(id, key, attribute, choices) {
  const select = $(id);
  const root = document.documentElement;

  function apply(value) {
    const next = choices.includes(value) ? value : "standard";
    select.value = next;
    if (root.dataset[attribute] === next) return;
    root.dataset[attribute] = next;
    // A draft may wrap differently even though the viewport hasn't changed.
    for (const pane of Object.values(conversationPanes)) {
      resizeComposerInput(pane, { viewportChanged: true });
    }
  }

  apply(readLocal(key));
  select.onchange = () => {
    apply(select.value);
    writeLocal(key, select.value);
  };
  window.addEventListener("storage", event => {
    if (event.key !== key && event.key !== null) return;
    if (event.storageArea && event.storageArea !== localStorage) return;
    apply(event.newValue);
  });
}

function wireTerraceSettings() {
  wireGlobalInstructions();
  wireVoiceSettings();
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
    // Native focus restoration precedes the queued close event. Respect any newer focus.
    const active = document.activeElement;
    if (active === focusBeforeOpen || active === document.body || dialog.contains(active)) {
      returnFocus?.focus({ preventScroll: true });
    }
    focusBeforeOpen = null;
    returnFocus = null;
  });
  wireReadingSetting("settings-font-size", "terrace_font_size", "fontSize", ["compact", "large"]);
  wireReadingSetting("settings-content-width", "terrace_content_width", "contentWidth", ["wide", "full"]);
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
