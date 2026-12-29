import { API, state, $, escHtml, i18n, tr, THREAD_ID, conversationPanes, isChatMode, isPaneVisible } from "./state.js";
import { apiJson, formatRelativeTime } from "./format.js";
import { toast } from "./markdown.js";
import { readPreference, writePreference } from "./storage.js";
import { openAttentionThread } from "./projects.js";

// Web Push: this device's subscription, the device list, per-project mute,
// presence reports for the server, and routing a notification tap to its
// thread. The server sends pushes only to direct SSO users (meta.web_push).

const webPush = {
  enabled: false,      // the server offers push to this user
  registration: null,  // ServiceWorkerRegistration, once ready
  publicKey: "",
  devices: [],
  muted: {},
  deviceId: "",
  busy: false,
  lastInputAt: Date.now(),
  lastPresenceIdleMs: 0,
  lastPresenceThreads: null,
  presenceTimer: null,
};

const PROJECT_ID = /^proj_[a-zA-Z0-9_-]{4,48}$/;

function webPushSupported() {
  return Boolean(window.isSecureContext && navigator.serviceWorker && window.PushManager && window.Notification);
}

// iPadOS reports itself as a Mac with touch.
function webPushAppleMobile() {
  return /iPhone|iPad|iPod/.test(navigator.userAgent) ||
    (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1);
}

function webPushStandalone() {
  return window.matchMedia?.("(display-mode: standalone)").matches || navigator.standalone === true;
}

// "ready" | "home-screen" (iOS outside a Home Screen app) | "unsupported" | "off"
function webPushContext() {
  if (!webPush.enabled) return "off";
  if (webPushAppleMobile() && !webPushStandalone()) return "home-screen";
  return webPushSupported() ? "ready" : "unsupported";
}

function webPushDeviceLabel() {
  const ua = navigator.userAgent;
  const device = /iPhone/.test(ua) ? "iPhone" : /iPad/.test(ua) || webPushAppleMobile() ? "iPad"
    : /Android/.test(ua) ? "Android" : /Mac OS X/.test(ua) ? "Mac" : /Windows/.test(ua) ? "Windows"
      : /Linux/.test(ua) ? "Linux" : tr("push.deviceUnknown");
  const browser = /Edg\//.test(ua) ? "Edge" : /Firefox\//.test(ua) ? "Firefox"
    : /Chrome\//.test(ua) ? "Chrome" : /Safari\//.test(ua) ? "Safari" : "";
  const app = webPushStandalone() ? tr("push.homeScreenApp") : browser;
  return app ? `${device} · ${app}` : device;
}

function webPushKey(base64) {
  const padded = (base64 + "=".repeat((4 - (base64.length % 4)) % 4)).replace(/-/g, "+").replace(/_/g, "/");
  return Uint8Array.from(atob(padded), (c) => c.charCodeAt(0));
}

// A subscription made under another server key (its key file was replaced)
// would have every push refused. Unknown keys count as current.
function webPushSameKey(subscription, publicKey) {
  const key = subscription?.options?.applicationServerKey;
  if (!key || !publicKey) return true;
  const have = new Uint8Array(key), want = webPushKey(publicKey);
  return have.length === want.length && have.every((byte, i) => byte === want[i]);
}

async function webPushCurrentSubscription() {
  try {
    return await webPush.registration?.pushManager.getSubscription() || null;
  } catch {
    return null;
  }
}

async function saveWebPushSubscription(subscription) {
  const { device } = await apiJson("/api/notify/subscriptions", {
    method: "POST",
    body: JSON.stringify({
      ...subscription.toJSON(), label: webPushDeviceLabel(), locale: i18n?.getLang?.() || "en",
    }),
  });
  webPush.deviceId = device.id;
  writePreference("push_device", device.id);
  return device;
}

async function refreshWebPushState() {
  if (!webPush.enabled) return;
  const data = await apiJson("/api/notify");
  webPush.publicKey = data.public_key || "";
  webPush.devices = data.devices || [];
  webPush.muted = Object.fromEntries(Object.entries(data.settings?.projects || {}).map(([id, value]) => [id, Boolean(value?.muted)]));
  renderWebPush();
  renderProjectPushSetting();
}

// Called after /api/meta. Registers the worker, re-sends this device's
// subscription (which keeps it from expiring) and wires presence.
async function initWebPush(meta) {
  webPush.enabled = meta?.web_push === true;
  $("settings-tab-notifications")?.classList.toggle("hidden", webPushContext() === "off" || webPushContext() === "unsupported");
  if (webPushContext() === "off") return;
  startWebPushPresence();
  if (!webPushSupported()) return;
  navigator.serviceWorker.addEventListener("message", onWebPushMessage);
  try {
    await navigator.serviceWorker.register(API("/sw.js"), { scope: API("/") });
    webPush.registration = await navigator.serviceWorker.ready;
  } catch (err) {
    console.warn("Service worker registration failed", err);
    return;
  }
  try {
    await refreshWebPushState();
    let subscription = await webPushCurrentSubscription();
    if (subscription && !webPushSameKey(subscription, webPush.publicKey)) {
      // Drop it so the dialog shows this device as off; turning it on again
      // subscribes under the current key.
      await subscription.unsubscribe().catch(() => {});
      const stale = readPreference("push_device");
      if (stale) await removeWebPushDevice(stale, { quiet: true }).catch(() => {});
      writePreference("push_device", "");
      subscription = null;
    }
    // Renew only a device this user still has on. One removed from another
    // device, or turned on by another account in this browser, stays off
    // until it is turned on here again.
    const known = readPreference("push_device");
    if (subscription && Notification.permission === "granted" && webPush.devices.some((device) => device.id === known)) {
      await saveWebPushSubscription(subscription);
      await refreshWebPushState();
    } else {
      webPush.deviceId = "";
    }
  } catch (err) {
    if (err.status !== 403) toast(tr("error.failed", { msg: err.message }));
  }
  void closeSettledWebPushNotifications();
}

function onWebPushMessage(event) {
  const data = event.data;
  if (data?.type !== "terrace.notification-open") return;
  if (!PROJECT_ID.test(data.project_id || "") || !THREAD_ID.test(data.thread_id || "")) return;
  void openAttentionThread({ id: data.thread_id, project_id: data.project_id })
    .catch((err) => toast(tr("error.failed", { msg: err.message })));
}

function webPushOnHere() {
  return Boolean(webPush.deviceId && webPush.devices.some((device) => device.id === webPush.deviceId));
}

// The click must reach pushManager.subscribe without an await in between:
// Safari, and iOS Home Screen apps in particular, ask for permission only
// from a user gesture.
function enableWebPush() {
  if (webPush.busy) return;
  const registration = webPush.registration;
  if (!registration || !webPush.publicKey) {
    toast(tr("push.notReady"));
    return;
  }
  // An async function runs synchronously up to its first await, so
  // subscribe() is still called inside the click.
  void (async () => {
    try {
      webPush.busy = true;
      renderWebPush();
      const subscription = await registration.pushManager.subscribe({
        userVisibleOnly: true, applicationServerKey: webPushKey(webPush.publicKey),
      });
      await saveWebPushSubscription(subscription);
      await refreshWebPushState();
      toast(tr("push.enabledToast"));
    } catch (err) {
      const denied = err?.name === "NotAllowedError" || window.Notification?.permission === "denied";
      toast(denied ? tr("push.denied") : tr("error.failed", { msg: err.message }));
    } finally {
      webPush.busy = false;
      renderWebPush();
    }
  })();
}

async function disableWebPush() {
  if (webPush.busy) return;
  try {
    webPush.busy = true;
    renderWebPush();
    const subscription = await webPushCurrentSubscription();
    await subscription?.unsubscribe();
    if (webPush.deviceId) await removeWebPushDevice(webPush.deviceId, { quiet: true });
    webPush.deviceId = "";
    writePreference("push_device", "");
    await refreshWebPushState();
  } catch (err) {
    toast(tr("error.failed", { msg: err.message }));
  } finally {
    webPush.busy = false;
    renderWebPush();
  }
}

async function removeWebPushDevice(id, { quiet = false } = {}) {
  try {
    await apiJson(`/api/notify/subscriptions/${encodeURIComponent(id)}`, { method: "DELETE" });
  } catch (err) {
    if (err.status !== 404) throw err;
  }
  if (id === webPush.deviceId && !quiet) {
    // Removing this device from the list also ends its browser subscription.
    await (await webPushCurrentSubscription())?.unsubscribe();
    webPush.deviceId = "";
    writePreference("push_device", "");
  }
  if (!quiet) await refreshWebPushState();
}

async function sendWebPushTest(delaySeconds = 0) {
  if (webPush.busy || !webPush.deviceId) return;
  try {
    webPush.busy = true;
    renderWebPush();
    const data = await apiJson("/api/notify/test", {
      method: "POST", body: JSON.stringify({ subscription_id: webPush.deviceId, delay_seconds: delaySeconds }),
    });
    const failed = (data.results || []).find((result) => !result.ok);
    if (failed) toast(tr("push.testFailed", { msg: failed.error || "" }));
    else toast(delaySeconds ? tr("push.testScheduled", { seconds: delaySeconds }) : tr("push.testSent"));
  } catch (err) {
    toast(tr("error.failed", { msg: err.message }));
  } finally {
    webPush.busy = false;
    renderWebPush();
    void refreshWebPushState().catch(() => {});
  }
}

function webPushStatusKey() {
  switch (webPushContext()) {
    case "home-screen": return "push.statusHomeScreen";
    case "unsupported": return "push.statusUnsupported";
    case "off": return "push.statusOff";
  }
  if (window.Notification?.permission === "denied") return "push.statusDenied";
  return webPushOnHere() ? "push.statusOn" : "push.statusOffHere";
}

function renderWebPush() {
  const panel = $("settings-notifications");
  if (!panel) return;
  const context = webPushContext();
  const on = webPushOnHere();
  $("push-status").textContent = tr(webPushStatusKey());
  $("push-status").dataset.state = on ? "on" : context === "ready" ? "off" : context;
  const ready = context === "ready" && window.Notification?.permission !== "denied";
  $("btn-push-enable").classList.toggle("hidden", !ready || on);
  $("btn-push-disable").classList.toggle("hidden", !on);
  $("push-test-row").classList.toggle("hidden", !on);
  for (const id of ["btn-push-enable", "btn-push-disable", "btn-push-test", "btn-push-test-later"]) {
    $(id).disabled = webPush.busy;
  }
  // Enabling needs the service worker and the server key; until then a tap
  // could only say "still loading".
  if (!webPush.registration || !webPush.publicKey) $("btn-push-enable").disabled = true;
  const list = $("push-devices");
  list.innerHTML = webPush.devices.map((device) => {
    const here = device.id === webPush.deviceId;
    const seen = device.last_success_at
      ? tr("push.deviceLastPush", { when: formatRelativeTime(device.last_success_at) })
      : tr("push.deviceNoPushYet");
    const failing = device.failures > 0 ? ` · ${escHtml(tr("push.deviceFailures", { n: device.failures }))}` : "";
    return `<li class="push-device" data-device-id="${escHtml(device.id)}">
      <span class="push-device-name">${escHtml(device.label || tr("push.deviceUnknown"))}${here ? ` <span class="meta-chip">${escHtml(tr("push.thisDevice"))}</span>` : ""}</span>
      <span class="push-device-meta">${escHtml(seen)}${failing}</span>
      <button type="button" class="btn btn-ghost btn-xs push-device-remove" data-device-id="${escHtml(device.id)}">${escHtml(tr("push.remove"))}</button>
    </li>`;
  }).join("");
  $("push-devices-section").classList.toggle("hidden", !webPush.devices.length);
}

function openWebPushSettings() {
  renderWebPush();
  void refreshWebPushState().catch((err) => toast(tr("error.failed", { msg: err.message })));
}

function renderProjectPushSetting() {
  const field = $("pp-push-field");
  if (!field) return;
  const projectId = state.activeProjectId;
  field.classList.toggle("hidden", !webPush.enabled || !projectId);
  $("pp-push-muted").checked = Boolean(projectId && webPush.muted[projectId]);
}

async function setProjectPushMuted(muted) {
  const projectId = state.activeProjectId;
  if (!projectId) return;
  const box = $("pp-push-muted");
  box.disabled = true;
  try {
    const { settings } = await apiJson(`/api/notify/projects/${encodeURIComponent(projectId)}`, {
      method: "PUT", body: JSON.stringify({ muted }),
    });
    webPush.muted = Object.fromEntries(Object.entries(settings?.projects || {}).map(([id, value]) => [id, Boolean(value?.muted)]));
  } catch (err) {
    toast(tr("error.failed", { msg: err.message }));
  } finally {
    box.disabled = false;
    renderProjectPushSetting();
  }
}

// Both sides of a split count, even when only one composer has focus.
function visiblePresenceThreadIds() {
  if (isChatMode() || !state.activeProjectId || state.projectPageOpen) return [];
  return Object.values(conversationPanes)
    .filter(pane => isPaneVisible(pane) && THREAD_ID.test(pane.activeThreadId))
    .map(pane => pane.activeThreadId);
}

function webPushPresenceFrame(threadIds = visiblePresenceThreadIds()) {
  return JSON.stringify({
    type: "presence", visible: document.visibilityState === "visible", focused: document.hasFocus(),
    idle_ms: Math.max(0, Date.now() - webPush.lastInputAt), thread_ids: threadIds,
  });
}

function sendWebPushPresence(ws = state.ws, threadIds = visiblePresenceThreadIds()) {
  if (!webPush.enabled || !ws || ws.readyState !== WebSocket.OPEN) return;
  try {
    ws.send(webPushPresenceFrame(threadIds));
    webPush.lastPresenceThreads = threadIds.join(",");
    webPush.lastPresenceIdleMs = Date.now() - webPush.lastInputAt;
  } catch {
    // The socket's own error handling reconnects.
  }
}

// Navigation can hide and restore panes in a single task. Report the final
// layout once, without deduplicating focus, heartbeat or reconnect reports.
function syncWebPushPresence() {
  if (!webPush.enabled) return;
  queueMicrotask(() => {
    if (document.visibilityState !== "visible") return;
    const ids = visiblePresenceThreadIds();
    if (ids.join(",") !== webPush.lastPresenceThreads) sendWebPushPresence(state.ws, ids);
  });
}

function startWebPushPresence() {
  if (webPush.presenceTimer) return;
  const onInput = () => {
    const wasIdle = webPush.lastPresenceIdleMs >= 20000;
    webPush.lastInputAt = Date.now();
    if (wasIdle) sendWebPushPresence();
  };
  for (const type of ["pointerdown", "keydown", "touchstart", "wheel"]) {
    document.addEventListener(type, onInput, { capture: true, passive: true });
  }
  const onChange = () => {
    sendWebPushPresence();
    if (document.visibilityState === "visible") void closeSettledWebPushNotifications();
  };
  document.addEventListener("visibilitychange", onChange);
  window.addEventListener("focus", onChange);
  window.addEventListener("blur", onChange);
  webPush.presenceTimer = setInterval(() => {
    if (document.visibilityState === "visible") sendWebPushPresence();
  }, 30000);
  sendWebPushPresence();
}

// Close shown notifications whose request is no longer open, for example
// after deciding on another device, and "handled" ones, which have nothing
// left to say once the app is in view.
let webPushClosing = null;
function closeSettledWebPushNotifications() {
  if (!webPush.registration?.getNotifications) return Promise.resolve();
  webPushClosing ||= (async () => {
    try {
      const shown = await webPush.registration.getNotifications();
      for (const notification of shown) {
        const { type, thread_id: threadId, request_id: requestId } = notification.data || {};
        if (type === "resolved") {
          notification.close();
          continue;
        }
        if (!requestId || !THREAD_ID.test(threadId || "")) continue;
        let open = state.threads.find((thread) => thread.id === threadId)?.pending_request;
        if (open?.id !== requestId || open?.status !== "pending") {
          // This tab's copy can be stale after a suspend; ask before closing.
          try {
            open = (await apiJson(`/api/threads/${threadId}`)).thread?.pending_request;
          } catch (err) {
            if (err.status !== 404) continue;
            open = null;
          }
        }
        if (open?.id !== requestId || open?.status !== "pending") notification.close();
      }
    } catch {
      // Best effort; the server also replaces settled notifications.
    } finally {
      webPushClosing = null;
    }
  })();
  return webPushClosing;
}

function wireWebPush() {
  $("btn-push-enable")?.addEventListener("click", enableWebPush);
  $("btn-push-disable")?.addEventListener("click", () => void disableWebPush());
  $("btn-push-test")?.addEventListener("click", () => void sendWebPushTest(0));
  $("btn-push-test-later")?.addEventListener("click", () => void sendWebPushTest(10));
  $("push-devices")?.addEventListener("click", (event) => {
    const button = event.target.closest(".push-device-remove");
    if (!button) return;
    button.disabled = true;
    void removeWebPushDevice(button.dataset.deviceId).catch((err) => {
      button.disabled = false;
      toast(tr("error.failed", { msg: err.message }));
    });
  });
  $("pp-push-muted")?.addEventListener("change", (event) => void setProjectPushMuted(event.target.checked));
}

function webPushActiveHere() {
  return webPushOnHere() && window.Notification?.permission === "granted";
}

export {
  webPush, initWebPush, wireWebPush, openWebPushSettings, renderWebPush, renderProjectPushSetting, sendWebPushPresence, syncWebPushPresence,
  closeSettledWebPushNotifications, webPushActiveHere, webPushContext, webPushKey, webPushSameKey, webPushDeviceLabel,
};
