"""Chrome against two Terrace servers, with signed HTTPS delivery over loopback."""

from __future__ import annotations

import base64
import json
import os
import re
import socketserver
import ssl
import subprocess
import threading
from pathlib import Path
from urllib.parse import urlsplit

from tests import go_chrome_harness as harness


ADMIN = "/api/federation/admin/"
DRAFT = """Release brief for the documentation team

Thanks for confirming Friday at 10:00 UTC. We will publish both guides together. Please send corrections before Thursday at 16:00 UTC.

Publishing order

1. Update the quickstart and the migration guide.
2. Check both pages from a signed-out browser.
3. Share the announcement once the links are live.

If either guide needs another review, please hold the announcement and let us know which section is still open.

Editorial checklist
""" + "\n".join(
    f"\n{section}\n"
    "- Check all examples against the new release.\n"
    "- Confirm the links work without a session.\n"
    "- Verify the screenshots on desktop and mobile.\n"
    for section in (
        "Getting started", "Installation", "Workspace setup", "User roles", "Authentication", "Project settings",
        "Planning", "Search", "Project files", "Notifications", "Shared notes", "Version history", "Exports",
        "Imports", "Theme settings", "Navigation", "Accessibility", "Keyboard shortcuts", "Mobile layouts",
        "Troubleshooting", "Migration steps", "Upgrade checklist", "Release notes", "Reference", "Glossary",
    )
) + "\nEnd of draft. <img src=x onerror=alert(1)>"


class GoChromeFederationTest(harness.GoChromeTest):
    def configure_server_environment(self):
        # Only the temporary processes trust this CA and allow loopback federation.
        key, cert = self.root / "test.key", self.root / "test.pem"
        subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes",
                        "-days", "1", "-subj", "/CN=localhost", "-addext", "subjectAltName=IP:127.0.0.1",
                        "-keyout", str(key), "-out", str(cert)], check=True, capture_output=True)
        tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        tls.load_cert_chain(cert, key)
        self.ingresses = []
        for _ in range(2):
            proxy = socketserver.ThreadingTCPServer(("127.0.0.1", 0), harness.FixtureSSOHandler)
            proxy.daemon_threads = True
            proxy.socket = tls.wrap_socket(proxy.socket, server_side=True)
            proxy.identity = {}
            self.ingresses.append(proxy)
            self.addCleanup(proxy.server_close)
        self.fixture_env.update(
            SSL_CERT_FILE=str(cert), TERRACE_FEDERATION_ENABLED="1",
            TERRACE_FEDERATION_ALLOW_PRIVATE_ENDPOINTS="1", TERRACE_FEDERATION_DISPLAY_NAME="Studio",
            TERRACE_FEDERATION_PUBLIC_URL=f"https://127.0.0.1:{self.ingresses[0].server_address[1]}",
        )

    async def asyncSetUp(self):
        await super().asyncSetUp()
        other = self.root / "other"
        other.mkdir()
        (other / "home").mkdir()
        (other / "workspaces").mkdir()
        (other / "workspaces/docs").mkdir()
        agent = other / "fake-agy"
        agent.write_text(harness.AGENT)
        agent.chmod(0o700)
        env = dict(self.fixture_env, AGY_BIN=str(agent), HOME=str(other / "home"),
                   TERRACE_SCAN_ROOT=str(other / "workspaces"), TERRACE_FEDERATION_DISPLAY_NAME="Atlas",
                   TERRACE_FEDERATION_PUBLIC_URL=f"https://127.0.0.1:{self.ingresses[1].server_address[1]}")
        log = other / "server.log"
        with log.open("w") as output:
            server = subprocess.Popen([str(self.binary), "serve", "--port", "0", "--data-dir", str(other / "data")],
                                      cwd=other, env=env, stdout=output, stderr=subprocess.STDOUT)
        self.addCleanup(harness.stop_process, server)
        address = await self.wait_for_path(server, lambda: re.search(r"address=(127\.0\.0\.1:\d+)", log.read_text()), log)
        self.other = "http://" + address[1]
        for proxy, base in zip(self.ingresses, (self.base, self.other)):
            proxy.backend = ("127.0.0.1", urlsplit(base).port)
            threading.Thread(target=proxy.serve_forever, daemon=True).start()
            self.addCleanup(proxy.shutdown)
        (other / "federation-mode").write_text(json.dumps({
            "incoming": "I sent the schedule to Studio.",
            "answer": {"peer": "studio", "alias": "release",
                       "message": "**Friday at 10:00 UTC** works for us.\n\n"
                                  "- The migration guide is ready.\n- The quickstart has passed review."},
        }))
        (self.root / "federation-mode").write_text(json.dumps({
            "Check the publishing window with Atlas.": {
                "args": {"peer": "atlas", "alias": "docs", "message": "Can we publish the guide on Friday morning?",
                         "expect_reply": True},
                "reply": "I asked the documentation team to confirm the timing.",
            },
            "received": "Atlas confirmed **Friday at 10:00 UTC**. Both the migration guide and the quickstart are ready.",
            "Prepare the release brief.": {
                "args": {"peer": "atlas", "alias": "docs", "message": DRAFT, "expect_reply": False},
                "reply": "The brief is ready for your review.",
            },
        }))

    def remote(self, path, method="GET", data=None):
        return self.request_url(self.other + path, method, data, headers=self.sso_headers)

    async def fill(self, name, value, scope=""):
        selector = json.dumps(f'{scope} [name="{name}"]'.strip())
        await self.wait(f"q({selector}) && !q({selector}).closest('[inert]')")
        await self.cdp.eval_js(f"""(() => {{
            const input = document.querySelector({selector});
            input.value = {json.dumps(value)};
            input.dispatchEvent(new Event('input', {{bubbles:true}}));
            input.dispatchEvent(new Event('change', {{bubbles:true}}));
        }})()""")

    async def capture(self, name, selector=None):
        if directory := os.environ.get("TERRACE_FEDERATION_SCREENSHOTS"):
            await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": 1, "y": 1})
            await self.cdp.eval_js("document.fonts.ready.then(() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(() => r(true)))))")
            params = {"format": "png"}
            if selector:
                params["clip"] = await self.cdp.eval_js(f"""(() => {{
                    const card = document.querySelector({json.dumps(selector)});
                    card.scrollIntoView({{block: "center", behavior: "instant"}});
                    const {{x, y, width, height}} = card.getBoundingClientRect();
                    return {{x: x - 6, y: y - 6, width: width + 12, height: height + 12, scale: 1}};
                }})()""")
            png = await self.cdp.send("Page.captureScreenshot", params)
            path = Path(directory) / (name + ".png")
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(base64.b64decode(png["data"]))

    async def settings(self):
        await self.open_project_page_popup()
        await self.click("#pp-tab-btn-settings")
        await self.click("#pp-remote-peers > summary")
        await self.wait("q('#pp-federation .fed-group') || q('#pp-federation .fed-link')")

    async def revoke(self, scope):
        await self.click(scope + " .fed-actions .fed-danger")
        await self.click(".fed-confirm .btn-primary")
        await self.wait(f"q('{scope} [data-state=revoked]')")

    @harness.with_sso
    async def test_federation(self):
        local = self.new_project("Release planning")
        tid = local["coordinator"]["id"]
        other = self.remote("/api/projects", "POST", {
            "name": "Documentation", "workspace_path": str(self.root / "other/workspaces/docs"),
        })
        await self.open(1320, 940, thread=tid)
        await self.choose_theme("light")
        await self.open_terrace_settings("federation")
        status = self.api(ADMIN + "status")
        for field in ("instance_id", "public_url", "public_key_fingerprint"):
            await self.wait(f"q('.fed-instances')?.innerText.includes({json.dumps(status[field])})")
        await self.click(".fed-group:has([name=slug_hint]) > summary")
        await self.fill("slug_hint", "archive")
        await self.fill("ttl_minutes", "7")
        await self.click(".fed-form:has([name=slug_hint]) button[type=submit]")
        await self.wait("q('.fed-token code')?.textContent.startsWith('terrace-pair-v1:')")
        await self.click(".fed-token button")
        await self.wait("q('.fed-token button').textContent === 'Copied'")
        await self.click(".fed-invite .fed-danger")
        await self.wait("!q('.fed-token') && !q('.fed-invite') && q('.fed-group')")
        token = self.remote(ADMIN + "invites", "POST", {"slug_hint": "studio"})["invite"]
        await self.click(".fed-group:has([name=invite]) > summary")
        await self.fill("invite", token)
        await self.fill("slug", "atlas")
        await self.fill("display_name", "Atlas Docs")
        await self.click(".fed-form:has([name=invite]) button[type=submit]")
        await self.wait("q('.fed-peer [data-state=active]')")
        self.assertEqual(self.remote(ADMIN + "invites?include_redeemed=1")["invites"][0]["redeemed_by_instance_id"],
                         status["instance_id"])
        await self.click(".fed-peer .fed-group summary")
        await self.click('.fed-peer button[value="pine"]')
        await self.wait("q('.fed-peer button[value=pine]').ariaPressed === 'true'")
        await self.fill("accent_color", "#168476", ".fed-peer")
        await self.click(".fed-peer button[type=submit]")
        await self.wait("q('.fed-peer .fed-dot')?.dataset.projectColor === '#168476'")
        await self.click(".fed-peer .fed-actions button:first-child")
        await self.wait("q('.fed-content [role=status]')?.textContent.includes('Connected in')")
        await self.capture("01-light-connected-instances")
        await self.click(".fed-peer .fed-actions button:nth-child(2)")
        await self.wait("q('.fed-peer [data-state=paused]')")
        await self.click(".fed-peer .fed-actions button:first-child")
        await self.wait("q('.fed-peer [data-state=active]')")
        await self.click("#settings-close")

        await self.choose_theme("dark")
        await self.settings()
        form = "#pp-federation .fed-form"
        await self.wait("q('#pp-federation [name=inbound_mode]')?.value === 'read_only'")
        await self.wait("q('.fed-form [name=reply_policy]')?.value === 'require_approval'")
        await self.fill("local_alias", "release", form)
        await self.fill("remote_alias", "docs", form)
        await self.fill("inbound_mode", "standard", form)
        await self.fill("reply_policy", "auto_allow_replies", form)
        await self.click(form + " button[type=submit]")
        await self.wait("q('.fed-link [data-state=active]')")
        link = self.api(ADMIN + "links")["links"][0]
        self.assertFalse(link["allow_ordinary_text"])
        self.assertEqual(link["reply_policy"], "auto_allow_replies")
        help_text = "q('.fed-link .fed-policy .fed-note:last-child')?.textContent"
        await self.wait(f"/you initiate need approval.*sent automatically/.test({help_text})")
        await self.fill("inbound_mode", "trusted", ".fed-link")
        await self.wait("q('.fed-link [name=inbound_mode]')?.value === 'trusted' && q('.fed-link .fed-warning')?.textContent.includes('access the network')")
        await self.fill("reply_policy", "auto_allow_all", ".fed-link")
        await self.wait(f"q('.fed-link [name=reply_policy]')?.value === 'auto_allow_all' && /notifications and replies.*Mandatory approvals/.test({help_text})")
        saved = self.api(ADMIN + "links")["links"][0]
        self.assertEqual((saved["inbound_mode"], saved["reply_policy"]), ("trusted", "auto_allow_all"))
        self.assertFalse(saved["allow_ordinary_text"])
        await self.fill("inbound_mode", "standard", ".fed-link")
        await self.wait("q('.fed-link [name=inbound_mode]')?.value === 'standard'")
        await self.fill("reply_policy", "require_approval", ".fed-link")
        await self.wait(f"/you initiate need approval.*this link need approval/.test({help_text})")
        self.assertEqual(self.api(ADMIN + "links")["links"][0]["reply_policy"], "require_approval")
        await self.fill("direction", "outbound_only", ".fed-link")
        await self.wait("q('.fed-link [name=direction]')?.value === 'outbound_only'")
        await self.fill("direction", "bidirectional", ".fed-link")
        await self.wait("q('.fed-link [name=direction]')?.value === 'bidirectional'")
        await self.click(".fed-link .fed-toggle span")
        await self.wait("q('.fed-link [name=allow_ordinary_text]')?.checked")
        await self.wait(f"/sent directly.*this link need approval/.test({help_text})")
        self.assertTrue(self.api(ADMIN + "links")["links"][0]["allow_ordinary_text"])
        await self.fill("reply_policy", "auto_allow_replies", ".fed-link")
        await self.wait(f"/sent directly.*sent automatically/.test({help_text})")
        self.assertEqual(self.api(ADMIN + "links")["links"][0]["reply_policy"], "auto_allow_replies")
        await self.wait("""getComputedStyle(q('.fed-link .fed-policy')).gridTemplateColumns.split(' ').length === 3 &&
            [...q('.fed-link .fed-policy').querySelectorAll('.fed-note, .fed-toggle')].every(el =>
                el.offsetWidth === el.parentElement.clientWidth)""")
        await self.capture("02-dark-remote-peers")
        await self.capture("reply-policy-dark", ".fed-link")
        await self.cdp.set_viewport(390, 844, mobile=True)
        await self.wait("""getComputedStyle(q('.fed-link .fed-policy')).gridTemplateColumns.split(' ').length === 1 &&
            q('.fed-link').scrollWidth <= q('.fed-link').clientWidth""")
        await self.capture("reply-policy-mobile", ".fed-link")
        await self.cdp.set_viewport(1320, 940)
        await self.choose_theme("light", via_js=True)
        await self.capture("reply-policy-light", ".fed-link")
        await self.click(".fed-link .fed-actions button")
        await self.wait("q('.fed-link [data-state=paused]')")
        await self.click(".fed-link .fed-actions button")
        await self.wait("q('.fed-link [data-state=active]')")
        await self.close_project_page_popup()
        self.remote(ADMIN + "links", "POST", {
            "peer_id": self.remote(ADMIN + "peers")["peers"][0]["id"],
            "thread_id": other["coordinator"]["id"], "project_id": other["project"]["id"],
            "local_alias": "docs", "remote_alias": "release", "inbound_mode": "standard", "allow_ordinary_text": True,
            "reply_policy": "auto_allow_replies",
        })
        self.api(f"/api/threads/{tid}/messages", "POST", {"content": "Check the publishing window with Atlas."})
        await self.wait("q('.role-remote_peer_reply') && q('#message-list').innerText.includes('Atlas confirmed')")
        incoming = ".role-remote_peer_reply .remote-peer-fold"
        outgoing = ".role-remote_peer_sent .remote-peer-fold"
        for selector, direction in ((incoming, "From"), (outgoing, "To")):
            await self.wait(f"q('{selector}:not([open]) .remote-globe') && q('{selector} .remote-badge').innerText === 'External'")
            await self.wait(f"q('{selector} .remote-arrow') && q('{selector} .event-fold-label').innerText === '{direction} Atlas Docs/docs'")
        await self.click(incoming + " summary")
        await self.wait(f"q('{incoming}[open] strong')?.innerText.includes('Friday')")
        await self.capture("03-light-external-cards")
        await self.assert_fold_selection_is_quiet(incoming)
        await self.choose_theme("dark")
        await self.cdp.set_viewport(390, 844, mobile=True)
        await self.click(outgoing + " summary", touch=True)
        for selector in (incoming, outgoing):
            await self.wait(f"""q('{selector}[open]') && getComputedStyle(q('{selector}')).borderLeftStyle === 'dashed'
                && q('{selector}').getBoundingClientRect().right <= innerWidth
                && q('{selector} summary').scrollWidth <= q('{selector} summary').clientWidth + 1""")
        await self.click(outgoing + " summary", touch=True)
        await self.cdp.set_viewport(1320, 940)
        await self.settings()
        await self.click(".fed-link .fed-toggle span")
        await self.wait("q('.fed-link [name=allow_ordinary_text]')?.checked === false")
        await self.close_project_page_popup()
        self.api(f"/api/threads/{tid}/messages", "POST", {"content": "Prepare the release brief."})
        await self.cdp.set_viewport(1640, 1310)
        await self.click("#message-list .fed-view-draft")
        await self.wait("q('.fed-draft-text')")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('.fed-draft-text').textContent"), DRAFT)
        await self.wait("!q('.fed-draft-text img') && performance.getEntriesByType('resource').some(e => "
                        "e.name.includes('/api/federation/admin/exchanges/') && e.name.includes('?peer_id='))")
        await self.click(".fed-draft header button")
        await self.scroll_chat_to(0)
        await self.click("#attention-approval .fed-view-draft")
        await self.wait("q('.fed-draft-text')")
        await self.wait("q('.remote-badge').getBoundingClientRect().top > q('#attention-approval').getBoundingClientRect().bottom")
        await self.wait("q('.remote-peer-fold').getBoundingClientRect().right < q('.fed-draft').getBoundingClientRect().left")
        await self.capture("04-dark-external-cards-and-draft")
        await self.click(".fed-draft header button")
        await self.settings()
        await self.revoke(".fed-link")
        await self.wait("q('.fed-link [name=reply_policy]')?.disabled")
        await self.close_project_page_popup()
        await self.open_terrace_settings("federation")
        await self.revoke(".fed-peer")
        await self.click("#settings-close")
        await self.toggle_language()
        await self.wait("q('.remote-badge')?.textContent === '外部'")
        for selector, direction in ((incoming, "来自"), (outgoing, "发给")):
            await self.wait(f"q('{selector} .remote-arrow') && q('{selector} .event-fold-label').innerText === '{direction} Atlas Docs/docs'")
        await self.open_terrace_settings("federation")
        await self.wait("q('.fed-instances h2')?.textContent === '跨实例互联'")
