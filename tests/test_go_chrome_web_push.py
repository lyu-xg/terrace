"""Web Push notifications end to end, against a loopback fake push service."""

from __future__ import annotations

import asyncio
import base64
import json
import os
import sqlite3
import subprocess
from contextlib import closing
from pathlib import Path
from urllib.parse import urljoin, urlsplit

from tests import go_chrome_harness

GENERATE_KEYS = """(async () => {
  const pair = await crypto.subtle.generateKey({ name: "ECDH", namedCurve: "P-256" }, true, ["deriveBits"]);
  const raw = new Uint8Array(await crypto.subtle.exportKey("raw", pair.publicKey));
  const b64u = (u8) => btoa(String.fromCharCode(...u8)).replace(/\\+/g, "-").replace(/\\//g, "_").replace(/=+$/, "");
  return {
    jwk: await crypto.subtle.exportKey("jwk", pair.privateKey),
    keys: { p256dh: b64u(raw), auth: b64u(crypto.getRandomValues(new Uint8Array(16))) },
  };
})()"""

# Stands in for the browser's push service subscription, since real Chrome
# would register with FCM, which a sandboxed test cannot reach. It runs at
# document start on every page, and keeps "subscribed" in localStorage. The
# key pair is real, so the test decrypts what Terrace sends with WebCrypto,
# independently of the server's implementation.
FAKE_SUBSCRIPTION = """(() => {
  if (!window.PushManager) return;
  const endpoint = %s, keys = %s;
  const subscription = () => {
    const key = localStorage.getItem("fake_push_active");
    return key && {
      endpoint, options: { applicationServerKey: Uint8Array.from(atob(key), (c) => c.charCodeAt(0)).buffer },
      toJSON: () => ({ endpoint, expirationTime: null, keys }),
      unsubscribe: async () => { localStorage.removeItem("fake_push_active"); return true; },
    };
  };
  PushManager.prototype.subscribe = function (options) {
    const key = btoa(String.fromCharCode(...new Uint8Array(options.applicationServerKey)));
    const calls = JSON.parse(localStorage.getItem("fake_push_calls") || "[]");
    calls.push({ userVisibleOnly: options.userVisibleOnly, key });
    localStorage.setItem("fake_push_calls", JSON.stringify(calls));
    localStorage.setItem("fake_push_active", key);
    return Promise.resolve(subscription());
  };
  PushManager.prototype.getSubscription = () => {
    localStorage.setItem("fake_push_gets", String(Number(localStorage.getItem("fake_push_gets") || 0) + 1));
    return Promise.resolve(subscription() || null);
  };
})();"""

DECRYPT = """(async (jwk, keys, bodyB64) => {
  const b64 = (s) => Uint8Array.from(atob(s.replace(/-/g, "+").replace(/_/g, "/") + "===".slice((s.length + 3) % 4)), (c) => c.charCodeAt(0));
  const body = b64(bodyB64), auth = b64(keys.auth), uaPublic = b64(keys.p256dh);
  const salt = body.slice(0, 16), idlen = body[20], asPublic = body.slice(21, 21 + idlen), ciphertext = body.slice(21 + idlen);
  const priv = await crypto.subtle.importKey("jwk", jwk, { name: "ECDH", namedCurve: "P-256" }, false, ["deriveBits"]);
  const pub = await crypto.subtle.importKey("raw", asPublic, { name: "ECDH", namedCurve: "P-256" }, false, []);
  const secret = new Uint8Array(await crypto.subtle.deriveBits({ name: "ECDH", public: pub }, priv, 256));
  const hkdf = async (salt, ikm, info, length) => {
    const key = await crypto.subtle.importKey("raw", ikm, "HKDF", false, ["deriveBits"]);
    return new Uint8Array(await crypto.subtle.deriveBits({ name: "HKDF", hash: "SHA-256", salt, info }, key, length * 8));
  };
  const enc = new TextEncoder();
  const ikm = await hkdf(auth, secret, new Uint8Array([...enc.encode("WebPush: info\\0"), ...uaPublic, ...asPublic]), 32);
  const cek = await hkdf(salt, ikm, enc.encode("Content-Encoding: aes128gcm\\0"), 16);
  const nonce = await hkdf(salt, ikm, enc.encode("Content-Encoding: nonce\\0"), 12);
  const aes = await crypto.subtle.importKey("raw", cek, "AES-GCM", false, ["decrypt"]);
  const plain = new Uint8Array(await crypto.subtle.decrypt({ name: "AES-GCM", iv: nonce }, aes, ciphertext));
  let end = plain.length;
  while (end && plain[end - 1] === 0) end--;
  if (plain[end - 1] !== 2) throw new Error("missing the final-record delimiter");
  return JSON.parse(new TextDecoder().decode(plain.slice(0, end - 1)));
})"""


class GoChromeWebPushTest(go_chrome_harness.GoChromeTest):
    async def decrypt(self, message):
        body = base64.b64encode(message["body"]).decode()
        return await self.cdp.eval_js(
            f"({DECRYPT})({json.dumps(self.device['jwk'])}, {json.dumps(self.device['keys'])}, {json.dumps(body)})")

    async def wait_push(self, count):
        return (await asyncio.to_thread(self.push_service.wait, count))[count - 1]

    async def capture(self, name):
        if out := os.environ.get("TERRACE_CAPTURE_WEB_PUSH_DIR"):
            await asyncio.sleep(0.3)
            data = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
            Path(out, f"web-push-{name}.png").write_bytes(base64.b64decode(data["data"]))

    async def wait_devices(self, count, timeout=10):
        """Poll the server's device list; the page's requests finish after its local state changes."""
        deadline = asyncio.get_running_loop().time() + timeout
        while len(devices := self.api("/api/notify")["devices"]) != count:
            if asyncio.get_running_loop().time() > deadline:
                self.fail(f"devices = {devices}, want {count}")
            await asyncio.sleep(0.1)
        return devices

    async def install_fake_subscription(self, name):
        self.device = await self.cdp.eval_js(GENERATE_KEYS)
        source = FAKE_SUBSCRIPTION % (json.dumps(self.push_service.endpoint(name)), json.dumps(self.device["keys"]))
        await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": source})

    async def test_desktop_web_push(self):
        await self.verify_web_push(1440, 900)

    async def test_mobile_web_push(self):
        await self.verify_web_push(390, 844, mobile=True)

    async def test_choice_web_push_across_visible_panes(self):
        (self.root / "choice-mode").touch()
        project = self.new_project("Reports")
        pid, coord = project["project"]["id"], project["coordinator"]["id"]
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Check totals", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        other = self.new_project("Planning")
        other_pid = other["project"]["id"]
        await self.cdp.send("Emulation.setFocusEmulationEnabled", {"enabled": True})
        await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": """
            const send = WebSocket.prototype.send;
            WebSocket.prototype.send = function(data) {
                if (typeof data === "string" && data.startsWith("{")) {
                    const frame = JSON.parse(data);
                    if (frame.type === "presence") window.lastPresence = frame;
                }
                return send.call(this, data);
            };
        """})

        async def showing(*ids):
            # The ordinary wait expires well before the next 30 s heartbeat.
            expected = json.dumps(list(ids))
            await self.cdp.wait_for("window.lastPresence?.visible && window.lastPresence.focused && "
                                    f"JSON.stringify(window.lastPresence.thread_ids) === JSON.stringify({expected})")

        await self.open(thread=coord)
        await showing(coord)
        await self.click(f'#worker-list [data-thread-id="{worker}"]')
        await showing(coord, worker)
        await self.click("#worker-btn-header-more")
        await self.click("#btn-maximize-worker-pane")
        await showing(worker)
        await self.click("#btn-close-worker-pane")
        await showing(coord)
        await self.open_project_page_popup(pid)
        await showing()
        await self.close_project_page_popup()
        await showing(coord)
        await self.click("#btn-mode-chat")
        await showing()
        await self.click("#btn-mode-projects")
        await showing(coord)
        await self.click("#btn-project-switcher")
        await self.click(f'.project-switcher-row[data-project-id="{other_pid}"] .project-switcher-option')
        await showing(other["coordinator"]["id"])

        self.device = await self.cdp.eval_js(GENERATE_KEYS)
        self.api("/api/notify/subscriptions", "POST", {
            "endpoint": self.push_service.endpoint("choice"), "keys": self.device["keys"], "locale": "en",
        })
        self.api(f"/api/threads/{coord}/messages", "POST", {"content": "Plan the report"})
        ask = await self.decrypt(await self.wait_push(1))
        self.assertEqual((ask["type"], ask["thread_id"], ask["body"]), ("ask", coord, "How should I present the results?"))
        await self.click("#btn-project-switcher")
        await self.click(f'.project-switcher-row[data-project-id="{pid}"] .project-switcher-option')
        await showing(coord)
        await self.click('.choice-option[data-option-id="opt_2"]')
        resolved = await self.decrypt(await self.wait_push(2))
        self.assertEqual((resolved["type"], resolved["request_id"]), ("resolved", ask["request_id"]))

    async def test_push_controls_hidden_without_sso(self):
        """Without SSO there is no push: no notification tab, no per-project mute."""
        project = self.new_project("No push example")
        pid = project["project"]["id"]
        await self.open(390, 844, mobile=True, thread=project["coordinator"]["id"])
        await self.open_phone_sidebar()
        await self.open_terrace_settings(touch=True)
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#settings-tab-notifications').checkVisibility()"))
        await self.click("#settings-close", touch=True)
        await self.open_phone_sidebar()
        await self.click("#btn-project-switcher", touch=True)
        await self.click(f'#project-switcher-list [data-project-id="{pid}"] .project-page-trigger', touch=True)
        await self.wait("q('#project-page').checkVisibility() && q('#pp-pinned')?.checkVisibility()")
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#pp-push-field').checkVisibility()"))
        self.assertEqual(await self.cdp.eval_js("navigator.serviceWorker.getRegistrations().then((r) => r.length)"), 0)

    async def boot(self, url=None):
        """Load (or reload) the app and wait until it is ready. This test boots
        the app cold several times, which can take most of the harness's 10 s
        wait on a loaded host, so boots get 30 s; feature waits keep 10 s."""
        self.cdp._page_loaded.clear()
        if url:
            await self.cdp.send("Page.navigate", {"url": url})
        else:
            await self.cdp.send("Page.reload")
        await asyncio.wait_for(self.cdp._page_loaded.wait(), timeout=30)
        await self.cdp.wait_for("((q) => !!(q('#conn-dot.ok') && !q('#app').dataset.projectLoad))"
                                "(s => document.querySelector(s))", timeout=30)

    async def enable_here(self, mobile):
        # The button turns on once the service worker and server key are ready.
        await self.wait("!q('#btn-push-enable').disabled")
        await self.click("#btn-push-enable", touch=mobile)

    async def open_dialog(self, mobile):
        if mobile:
            await self.open_phone_sidebar()
        await self.capture(("mobile" if mobile else "desktop") + "-entry")
        await self.open_terrace_settings("notifications", touch=mobile)

    async def verify_web_push(self, width, height, *, mobile=False):
        (self.root / "publish-approval-mode").touch()
        project = self.new_project("Push example")
        pid, cid = project["project"]["id"], project["coordinator"]["id"]
        await self.cdp.send("ServiceWorker.enable")
        await self.cdp.send("Browser.grantPermissions", {"origin": self.browser_base, "permissions": ["notifications"]})
        await self.open(width, height, mobile=mobile, thread=cid)
        await self.install_fake_subscription("device-1")
        await self.boot()
        await self.cdp.eval_js("window.TerraceI18n.setLang('en')")
        scope = await self.cdp.eval_js("navigator.serviceWorker.ready.then((r) => r.scope)")
        self.assertEqual(scope, self.browser_base + "/")
        self.assertEqual(await self.cdp.eval_js("Notification.permission"), "granted")

        # Enable: the click subscribes, and the server stores the device.
        await self.open_dialog(mobile)
        await self.wait("q('#push-status').textContent === window.TerraceI18n.t('push.statusOffHere')")
        await self.enable_here(mobile)
        await self.wait("q('#push-status').textContent === window.TerraceI18n.t('push.statusOn')")
        await self.wait("q('#push-devices .push-device .meta-chip')?.textContent === window.TerraceI18n.t('push.thisDevice')")
        calls = json.loads(await self.cdp.eval_js("localStorage.getItem('fake_push_calls')"))
        state = self.api("/api/notify")
        self.assertEqual(len(calls), 1)
        self.assertTrue(calls[0]["userVisibleOnly"])
        self.assertEqual(base64.b64decode(calls[0]["key"]), base64.urlsafe_b64decode(state["public_key"] + "=="))
        self.assertEqual(len(state["devices"]), 1)
        self.assertNotIn("/push/device-1", json.dumps(state))
        await self.capture(("mobile" if mobile else "desktop") + "-dialog")
        if mobile:
            overflow = await self.cdp.eval_js("""(() => {
              const card = document.querySelector('#modal-terrace-settings');
              const r = card.getBoundingClientRect();
              return [document.documentElement.scrollWidth - innerWidth, card.scrollWidth - card.clientWidth, r.left >= 0 && r.right <= innerWidth];
            })()""")
            self.assertEqual(overflow, [0, 0, True])

        # A test notification: encrypted, with VAPID authentication.
        await self.click("#btn-push-test", touch=mobile)
        test = await self.wait_push(1)
        headers = {k.lower(): v for k, v in test["headers"].items()}
        self.assertEqual(test["path"], "/push/device-1")
        self.assertEqual(headers["content-encoding"], "aes128gcm")
        self.assertEqual(headers["urgency"], "high")
        self.assertTrue(headers["authorization"].startswith("vapid t="))
        self.assertTrue(headers["authorization"].endswith(", k=" + state["public_key"]))
        payload = await self.decrypt(test)
        self.assertEqual(payload["type"], "test")
        self.assertEqual(payload["body"], "Test notification. Notifications are on for this device.")

        # Away (no Terrace tab open), a new approval is pushed.
        await self.cdp.send("Page.navigate", {"url": "about:blank"})
        await asyncio.sleep(0.5)
        self.api(f"/api/threads/{cid}/messages", "POST", {"content": "Request a synthetic publish"})
        ask = await self.wait_push(2)
        headers = {k.lower(): v for k, v in ask["headers"].items()}
        self.assertEqual((headers["urgency"], headers["ttl"], len(headers["topic"])), ("high", "14400", 32))
        await self.boot(self.browser_base + "/")
        await self.cdp.eval_js("window.TerraceI18n.setLang('en')")
        payload = await self.decrypt(ask)
        request_id = self.api(f"/api/threads/{cid}")["thread"]["pending_request"]["id"]
        self.assertEqual(payload["type"], "ask")
        self.assertEqual(payload["body"], "May I publish the example release notes (one message)?")
        self.assertTrue(payload["title"].startswith("Push example · "), payload["title"])
        self.assertEqual((payload["request_id"], payload["tag"]), (request_id, f"terrace:{cid}"))
        self.assertEqual(payload["url"], f"./?project={pid}#thread/{cid}")

        # The service worker shows the push as a notification.
        registration = next(r for r in self.cdp.service_worker_registrations.values()
                            if r["scopeURL"] == self.browser_base + "/" and not r.get("isDeleted"))
        # DevTools push delivery has no acknowledgement and can be dropped
        # while the worker starts, so redeliver; one tag means no duplicates.
        shown = None
        for _ in range(6):
            await self.cdp.send("ServiceWorker.deliverPushMessage", {
                "origin": self.browser_base + "/", "registrationId": registration["registrationId"], "data": json.dumps(payload),
            })
            try:
                shown = await self.cdp.wait_for("""navigator.serviceWorker.ready
                  .then((r) => r.getNotifications())
                  .then((list) => list.length && list.map((n) => [n.title, n.body, n.tag, n.data.url]))""", timeout=5)
                break
            except AssertionError:
                continue
        if not shown:
            worker = await self.cdp.eval_js("navigator.serviceWorker.ready.then((r) => [r.active && r.active.state, Notification.permission])")
            self.fail(f"the service worker showed no notification: {worker} {self.cdp.service_worker_registrations}")
        target = urljoin(self.browser_base + "/", payload["url"])
        self.assertEqual(shown, [[payload["title"], payload["body"], payload["tag"], target]])

        # The tap's URL lands on the thread with its approval card.
        await self.boot(target)
        approval = "#attention-approval"  # a Coordinator ask shows in the main pane
        await self.wait(f"location.hash === '#thread/{cid}' && !location.search")
        await self.wait(f"q('{approval} .approval-card')?.checkVisibility() && "
                        f"q('{approval} .approval-card').textContent.includes('May I publish the example release notes')")
        await self.cdp.eval_js("window.TerraceI18n.setLang('en')")
        await self.capture(("mobile" if mobile else "desktop") + "-deep-link")
        self.assertEqual(await self.cdp.eval_js(
            "navigator.serviceWorker.ready.then((r) => r.getNotifications()).then((l) => l.length)"), 1,
            "an open request keeps its notification")

        # Deciding elsewhere replaces the notification with a quiet one, and
        # the open app closes the settled notification.
        self.api(f"/api/threads/{cid}/approvals/{request_id}/decision", "POST", {"decision": "approved"})
        resolved = await self.wait_push(3)
        payload = await self.decrypt(resolved)
        self.assertEqual((payload["type"], payload["tag"]), ("resolved", f"terrace:{cid}"))
        self.assertEqual({k.lower(): v for k, v in resolved["headers"].items()}["urgency"], "low")
        await self.cdp.eval_js("document.dispatchEvent(new Event('visibilitychange'))")
        await self.cdp.wait_for("navigator.serviceWorker.ready.then((r) => r.getNotifications()).then((l) => l.length === 0)")

        # Per-project mute, in the project's Settings tab.
        if mobile:
            await self.open_phone_sidebar()
        await self.click("#btn-project-switcher", touch=mobile)
        await self.click(f'#project-switcher-list [data-project-id="{pid}"] .project-page-trigger', touch=mobile)
        await self.wait("q('#project-page').checkVisibility() && q('#pp-push-field').checkVisibility() && !q('#pp-push-muted').checked")
        await self.click("#pp-push-muted", touch=mobile)
        await self.wait("q('#pp-push-muted').checked && !q('#pp-push-muted').disabled")
        self.assertEqual(self.api("/api/notify")["settings"]["projects"], {pid: {"muted": True}})
        await self.cdp.eval_js("document.querySelector('#pp-push-field').scrollIntoView({block: 'center'})")
        await self.capture(("mobile" if mobile else "desktop") + "-project-mute")
        await self.cdp.eval_js("document.querySelector('#project-page [data-close=\"project-page\"]')?.click()")
        await self.wait("!q('#project-page').checkVisibility()")

        # Turning it off unsubscribes this device and removes it.
        await self.open_dialog(mobile)
        await self.wait("q('#push-status').textContent === window.TerraceI18n.t('push.statusOn')")
        await self.click("#btn-push-disable", touch=mobile)
        await self.wait("q('#push-status').textContent === window.TerraceI18n.t('push.statusOffHere') && !q('#push-devices').children.length")
        self.assertEqual(self.api("/api/notify")["devices"], [])
        self.assertIsNone(await self.cdp.eval_js("localStorage.getItem('fake_push_active')"))

        # A subscription made under a replaced server key is dropped at boot,
        # so the device reads as off rather than silently failing.
        await self.enable_here(mobile)
        await self.wait("q('#push-status').textContent === window.TerraceI18n.t('push.statusOn')")
        await self.wait_devices(1)
        await self.cdp.eval_js("localStorage.setItem('fake_push_active', btoa(String.fromCharCode(4, ...new Array(64).fill(7))))")
        await self.boot()
        await self.cdp.wait_for("localStorage.getItem('fake_push_active') === null")
        await self.wait_devices(0)

        # A device removed from another device is not renewed when it next
        # opens; it stays off until turned on there again.
        await self.open_dialog(mobile)
        await self.enable_here(mobile)
        await self.wait("q('#push-status').textContent === window.TerraceI18n.t('push.statusOn')")
        [device] = await self.wait_devices(1)
        self.api(f"/api/notify/subscriptions/{device['id']}", "DELETE")
        gets = int(await self.cdp.eval_js("localStorage.getItem('fake_push_gets') || '0'"))
        await self.boot()
        # Boot has read the browser's subscription; a renewal would follow at once.
        await self.cdp.wait_for(f"Number(localStorage.getItem('fake_push_gets')) > {gets}")
        await asyncio.sleep(1.5)
        self.assertEqual(self.api("/api/notify")["devices"], [])
        await self.cdp.eval_js("window.TerraceI18n.setLang('en')")
        await self.open_dialog(mobile)
        await self.wait("q('#push-status').textContent === window.TerraceI18n.t('push.statusOffHere')")

    def configure_server_environment(self):
        if self._testMethodName == "test_heartbeat_web_push":
            self.fixture_env["TERRACE_OWNER_SUBJECT"] = self.sso_headers["X-SSO-Sub"]

    async def test_heartbeat_web_push(self):
        project = self.new_project("Heartbeat")
        pid, cid = project["project"]["id"], project["coordinator"]["id"]
        root = f"/api/projects/{pid}/schedules"
        await self.open(thread=cid)
        self.device = await self.cdp.eval_js(GENERATE_KEYS)
        self.api("/api/notify/subscriptions", "POST", {
            "endpoint": self.push_service.endpoint("heartbeat"),
            "keys": self.device["keys"], "label": "fixture", "locale": "en",
        })
        await self.open_project_page_popup(pid)
        await self.click("#heartbeat-panel summary")
        await self.click("#heartbeat-new")
        await self.cdp.eval_js("document.querySelector('#heartbeat-name').value = 'Monitor'")
        await self.click("#heartbeat-enabled")
        await self.click("#heartbeat-form [type=submit]")
        await self.visible("[data-heartbeat=run]")
        schedule = self.api(root)["schedules"][0]
        path = root + "/" + schedule["id"]

        def counters():
            with closing(sqlite3.connect(self.data / "projects.db")) as db:
                return db.execute("""
                    SELECT (SELECT count(*) FROM messages), (SELECT sum(unread_count) FROM threads),
                           (SELECT count(*) FROM channel_outbox), (SELECT count(*) FROM notifications)
                """).fetchone(), len(self.push_service.messages)

        before = counters()
        await self.click("[data-heartbeat=run]")
        await self.wait("q('#heartbeat-list').textContent.includes('No change')")
        await self.cdp.set_viewport(390, 844, mobile=True)
        await self.click("[data-heartbeat=run]", touch=True)
        await self.cdp.wait_for(f"fetch('{path}/runs').then(r=>r.json()).then(x=>x.runs.length===2)")
        self.assertEqual(counters(), before)
        self.assertTrue(await self.cdp.eval_js(
            "((p)=>p.scrollWidth<=p.clientWidth+1)(document.querySelector('#heartbeat-panel'))"))
        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            db.execute("""INSERT INTO project_tasks
                (id,project_id,title,brief,state,spec_json,cause_json,blocked_reason,created_at,updated_at)
                VALUES ('task_fixture',?,'Fixture','','blocked','{}','{}','missing_check','','')""", (pid,))
        await self.click("[data-heartbeat=run]", touch=True)
        payload = await self.decrypt(await self.wait_push(1))
        self.assertEqual(payload["type"], "heartbeat")
        self.assertIn("task_fixture", payload["body"])
        await self.wait("q('#heartbeat-list').textContent.includes('New evidence')")
        await self.click("#heartbeat-list summary", touch=True)
        await self.wait("q('#heartbeat-list li')?.textContent.includes('task_fixture')")

        # Only restart the disposable fixture. Keep the proxy and its browser origin.
        go_chrome_harness.stop_process(self.server)
        log = self.root / "heartbeat-restart.log"
        with log.open("w") as output:
            self.server = subprocess.Popen(
                [str(self.binary), "serve", "--port", str(urlsplit(self.base).port), "--data-dir", str(self.data)],
                cwd=self.root, env=self.fixture_env, stdout=output, stderr=subprocess.STDOUT)
        self.addCleanup(go_chrome_harness.stop_process, self.server)
        await self.wait_for_path(self.server, lambda: "Terrace listening" in log.read_text(), log)
        await self.boot()
        await self.cdp.eval_js(f"fetch('{path}/run',{{method:'POST',headers:{{'Content-Type':'application/json'}},body:'{{}}'}}).then(r=>r.json())")
        history = self.api(path + "/runs")["runs"]
        self.assertEqual([run["state"] for run in history], ["quiet", "delta", "quiet", "quiet"])
        self.assertEqual(counters(), ((*before[0][:3], before[0][3] + 1), 1))
