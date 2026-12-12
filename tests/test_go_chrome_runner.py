"""Guide an operator through pairing, assigning and revoking a loopback runner.

The browser goes through the synthetic SSO proxy. The runner is the real
`terrace runner` binary with an isolated HOME and a fake agent CLI.
Set TERRACE_CAPTURE_RUNNER_DIR to save screenshots of each state.
"""

import base64
import json
import os
import subprocess
from pathlib import Path

from tests import go_chrome_harness

DIALOG = ".runner-dialog[open]"
MANAGE = "#changes-branch-review [data-branch-action=runner]"


class GoChromeRunnerTest(go_chrome_harness.GoChromeTest):
    async def capture(self, name):
        if capture_dir := os.environ.get("TERRACE_CAPTURE_RUNNER_DIR"):
            Path(capture_dir).mkdir(parents=True, exist_ok=True)
            await self.cdp.eval_js("new Promise(r => setTimeout(() => requestAnimationFrame(() => requestAnimationFrame(r)), 250))")
            shot = await self.cdp.send("Page.captureScreenshot", {"format": "png", "captureBeyondViewport": False})
            (Path(capture_dir) / f"{name}.png").write_bytes(base64.b64decode(shot["data"]))

    async def open_runner_dialog(self, width, height, mobile):
        self.api("/api/fs/workspaces", "POST", {"path": "sample", "init_git": True})
        project = self.api("/api/projects", "POST", {
            "name": "Sample", "workspace_path": str(self.scan / "sample"),
        })["project"]
        worker = self.api(f"/api/projects/{project['id']}/threads", "POST", {
            "title": "Review changes", "workspace_mode": "worktree", "driver": "codex", "auto_start": False,
        })["thread"]
        await self.open(width, height, mobile=mobile, thread=worker["id"])
        await self.click("#btn-header-more" if mobile else "#worker-btn-header-more", touch=mobile)
        await self.click("#btn-open-diff" if mobile else "#worker-btn-open-diff", touch=mobile)
        await self.click(MANAGE, touch=mobile)
        await self.visible(DIALOG)
        return worker

    async def assert_fits(self):
        await self.wait(f"q('{DIALOG}').scrollWidth <= q('{DIALOG}').clientWidth"
                        f" && q('{DIALOG}').getBoundingClientRect().right <= innerWidth"
                        f" && q('{DIALOG}').getBoundingClientRect().left >= 0")

    def runner(self, *args, **kwargs):
        return subprocess.run([str(self.binary), "runner", *args], cwd=self.root, env=self.fixture_env,
                              capture_output=True, text=True, timeout=20, **kwargs)

    async def test_remote_runner_desktop(self):
        await self.check_remote_runner(1440, 900, mobile=False)

    async def test_remote_runner_mobile(self):
        await self.check_remote_runner(390, 844, mobile=True)

    async def check_remote_runner(self, width, height, *, mobile):
        tag = "mobile" if mobile else "desktop"
        await self.open_runner_dialog(width, height, mobile)
        # No machines yet: the guide is open and the worker runs here.
        await self.wait(f"q('{DIALOG} .runner-add')?.open && q('{DIALOG} input[type=radio][value=\"\"]')?.checked"
                        f" && !q('{DIALOG} .runner-row-actions')")
        guide = await self.cdp.eval_js(f"document.querySelector('{DIALOG}').textContent")
        for text in ("Your existing account.", "Optional: a separate standard user.", "This worker uses Codex",
                     '"$HOME/.local/bin/terrace" runner --check', "runner login codex", "runner status codex", "does not sign in to a model provider"):
            self.assertIn(text, guide)
        self.assertNotIn("TERRACE_RUNNER_LISTEN", guide)
        self.assertNotIn("null", guide)
        self.assertNotIn("sign-ins you already have", guide)
        await self.assert_fits()
        await self.capture(f"{tag}-1-guide")

        # Keyboard path: type a name and submit with Enter.
        await self.fill(f"{DIALOG} .runner-name-form input", "Sample laptop")
        await self.press("Enter", 13)
        await self.wait(f"q('{DIALOG} .runner-code-field')?.value.length > 100")
        self.assertEqual(await self.cdp.eval_js(f"document.querySelector('{DIALOG} .runner-code-field').type"), "password")
        await self.wait(f"/Expires in \\d+:\\d\\d/.test(q('{DIALOG} .runner-countdown').textContent)")
        await self.wait(f"q('{DIALOG} .runner-waiting')?.textContent.includes('Sample laptop')")
        await self.assert_fits()
        await self.capture(f"{tag}-2-code")
        code = await self.cdp.eval_js(f"document.querySelector('{DIALOG} .runner-code-field').value")
        stored = await self.cdp.eval_js("JSON.stringify([location.href, {...localStorage}, {...sessionStorage}])")
        self.assertNotIn(code, stored)

        paired = self.runner("--pair", input=code)
        self.assertEqual(paired.returncode, 0, paired.stderr)
        self.assertIn('as "Sample laptop"', paired.stderr)
        self.assertNotIn(code, paired.stdout + paired.stderr)
        replay = self.runner("--pair", "--data-dir", str(self.root / "other-runner"), input=code)
        self.assertNotEqual(replay.returncode, 0)
        self.assertIn("single-use", replay.stderr)

        # Paired is not online: the code is gone and the machine waits to connect.
        await self.wait(f"q('{DIALOG} .runner-ok')?.textContent.includes('Sample laptop is paired')")
        await self.wait(f"!q('{DIALOG} .runner-code-field')")
        await self.wait(f"q('{DIALOG} .runner-choice[data-state=new]')?.textContent.includes('Paired, not connected yet')")

        daemon = subprocess.Popen([str(self.binary), "runner"], cwd=self.root, env=self.fixture_env,
                                  stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        self.addCleanup(go_chrome_harness.stop_process, daemon)
        await self.wait(f"q('{DIALOG} .runner-choice[data-state=online]')?.textContent.includes('Codex')")
        runner_id = await self.cdp.eval_js(f"document.querySelector('{DIALOG} .runner-choice[data-state=online] input').value")
        await self.click(f"{DIALOG} input[value={json.dumps(runner_id)}]", touch=mobile)
        await self.click(f"{DIALOG} .runner-row-actions .btn-primary", touch=mobile)
        await self.wait(f"q('{DIALOG} .runner-current strong')?.textContent === 'Sample laptop'")
        await self.wait(f"q('{DIALOG} .runner-message')?.textContent.includes('now runs on Sample laptop')"
                        f" && !q('{DIALOG} .runner-row-actions')"
                        f" && document.activeElement === q('{DIALOG} input[value={json.dumps(runner_id)}]')")
        await self.cdp.eval_js(f"document.querySelector('{DIALOG}').scrollTop = 0")
        await self.assert_fits()
        await self.capture(f"{tag}-3-assigned")

        # Revoke from the dialog: the daemon stops with a remedy and the worker stays blocked.
        await self.click(f"{DIALOG} .runner-choice[data-state=online] button", touch=mobile)
        await self.wait(f"q('{DIALOG} .runner-confirm')?.textContent.includes('Workers assigned to it (1)')")
        await self.wait(f"document.activeElement === q('{DIALOG} .runner-confirm .btn-danger')")
        await self.capture(f"{tag}-4-revoke")
        await self.click(f"{DIALOG} .runner-confirm .btn-danger", touch=mobile)
        await self.wait(f"q('{DIALOG} .runner-current strong')?.textContent === 'a revoked machine'")
        await self.wait(f"q('{DIALOG}').textContent.includes('was revoked. Choose this server')")
        output, _ = daemon.communicate(timeout=20)
        self.assertNotEqual(daemon.returncode, 0)
        self.assertIn("revoked", output)
        self.assertNotIn(code, output)

        await self.click(f"{DIALOG} input[type=radio][value=\"\"]", touch=mobile)
        await self.click(f"{DIALOG} .runner-row-actions .btn-primary", touch=mobile)
        await self.wait(f"q('{DIALOG} .runner-current strong')?.textContent === 'This server'")

        # Chinese strings fit the same layout.
        await self.cdp.eval_js("window.TerraceI18n.setLang('zh')")
        await self.press("Escape", 27)
        await self.wait("!q('.runner-dialog')")
        # Escape closed only the runner dialog; the diff view stays open.
        await self.visible("#modal-diff")
        await self.click(MANAGE, touch=mobile)
        await self.wait(f"q('{DIALOG} h2')?.textContent === '在另一台机器上运行'")
        await self.assert_fits()
        await self.capture(f"{tag}-5-zh")

        # A published release installs with the release installer, without Go.
        await self.press("Escape", 27)
        await self.wait("!q('.runner-dialog')")
        await self.cdp.eval_js("""(() => {
            const original = window.fetch;
            window.fetch = async (...args) => {
                const response = await original(...args);
                if (!String(args[0]).includes('/api/runners/status')) return response;
                const body = await response.json();
                return new Response(JSON.stringify({...body, version: 'v9.9.9', release: true}),
                                    {status: response.status, headers: response.headers});
            };
        })()""")
        await self.click(MANAGE, touch=mobile)
        await self.visible(DIALOG)
        install = await self.cdp.eval_js(f"document.querySelectorAll('{DIALOG} .runner-step')[2].textContent")
        self.assertIn('install.sh | TERRACE_VERSION=v9.9.9 TERRACE_INSTALL_DIR="$HOME/.local/bin" sh', install)
        self.assertNotIn("go build", install)
        await self.capture(f"{tag}-6-release-zh")

    async def test_runner_listener_off(self):
        await self.open_runner_dialog(390, 844, True)
        await self.wait(f"q('{DIALOG}').textContent.includes('Remote runners are off on this server')")
        text = await self.cdp.eval_js(f"document.querySelector('{DIALOG}').textContent")
        self.assertIn("TERRACE_RUNNER_LISTEN=100.100.100.10:9443", text)
        self.assertIn("no SSH access", text)
        self.assertFalse(await self.cdp.eval_js(f"Boolean(document.querySelector('{DIALOG} .runner-add, {DIALOG} .runner-name-form'))"))
        await self.assert_fits()
        await self.capture("mobile-0-listener-off")
        await self.cdp.set_viewport(1440, 900)
        await self.capture("desktop-0-listener-off")
