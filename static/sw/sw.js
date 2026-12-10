// Terrace service worker: shows Web Push notifications and opens the thread a
// notification is about. It has no fetch handler and caches nothing, so the
// app loads exactly as it does without it.
"use strict";

const scope = () => self.registration.scope;

// Only same-scope URLs are opened; anything else falls back to the app root.
function targetURL(raw) {
  try {
    const url = new URL(raw || "./", scope());
    if (url.origin === self.location.origin && url.href.startsWith(scope())) return url.href;
  } catch {
    // Fall through to the app root.
  }
  return scope();
}

function readPayload(event) {
  try {
    const data = event.data?.json();
    if (data && typeof data === "object") return data;
  } catch {
    // A payload that is not JSON still shows a generic notification below.
  }
  return {};
}

const text = (value, limit) => (typeof value === "string" ? value.slice(0, limit) : "");

async function showPush(data) {
  const tag = text(data.tag, 120) || "terrace";
  if (data.type === "resolved") {
    // Replace the ask in place. iOS revokes subscriptions whose pushes show
    // nothing, so a retirement is itself a quiet notification.
    for (const old of await self.registration.getNotifications({ tag })) old.close();
  }
  const options = {
    body: text(data.body, 300),
    tag,
    icon: "static/icons/icon-192.png",
    badge: "static/icons/icon-192.png",
    data: {
      id: text(data.id, 80), type: text(data.type, 20), url: targetURL(data.url),
      project_id: text(data.project_id, 80), thread_id: text(data.thread_id, 80), request_id: text(data.request_id, 80),
    },
  };
  if (data.type === "resolved") options.silent = true;
  if (data.type === "ask") options.renotify = true;
  await self.registration.showNotification(text(data.title, 120) || "Terrace", options);
}

self.addEventListener("install", () => self.skipWaiting());
self.addEventListener("activate", (event) => event.waitUntil(self.clients.claim()));

self.addEventListener("push", (event) => {
  event.waitUntil(showPush(readPayload(event)));
});

async function openFromNotification(data) {
  const url = targetURL(data.url);
  // Report the tap so the server does not later replace this notification.
  const receipt = data.id && fetch(new URL(`api/notify/notifications/${encodeURIComponent(data.id)}/opened`, scope()), {
    method: "POST", credentials: "same-origin", headers: { "Content-Type": "application/json" }, body: "{}",
  }).catch(() => {});
  const app = new URL(scope()).pathname;
  const windows = await self.clients.matchAll({ type: "window", includeUncontrolled: true });
  // Reuse a window showing the app itself, not a file or page opened from it.
  const client = windows.find((item) => new URL(item.url).pathname === app);
  let shown = false;
  if (client) {
    try {
      await client.focus();
      // The page opens the thread itself, keeping its state and connection.
      client.postMessage({ type: "terrace.notification-open", url, project_id: data.project_id, thread_id: data.thread_id });
      shown = true;
    } catch {
      // focus() can be refused; open the thread in a new window instead.
    }
  }
  if (!shown) await self.clients.openWindow(url).catch(() => {});
  await receipt;
}

self.addEventListener("notificationclick", (event) => {
  event.notification.close();
  event.waitUntil(openFromNotification(event.notification.data || {}));
});

// Browsers that rotate a subscription announce it here. The server swaps the
// new endpoint into the device the old one belonged to, and only while that
// device is still on, so a device removed elsewhere stays off. Without the
// old endpoint there is nothing to match; the page renews on its next open.
async function rotateSubscription(event) {
  const old = event.oldSubscription;
  if (!old?.endpoint) return;
  const key = old.options?.applicationServerKey;
  const subscription = event.newSubscription ||
    (key && await self.registration.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: key }));
  if (!subscription) return;
  const response = await fetch(new URL("api/notify/subscriptions/rotate", scope()), {
    method: "POST", credentials: "same-origin", headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ old_endpoint: old.endpoint, ...subscription.toJSON() }),
  });
  // The device is no longer on: end the browser's side too.
  if (response.status === 404) await subscription.unsubscribe();
}

self.addEventListener("pushsubscriptionchange", (event) => {
  event.waitUntil(rotateSubscription(event).catch(() => {}));
});
