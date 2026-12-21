"""Exercise Bridge onboarding against the private listener and a synthetic CLI."""

import base64
import json
import os
from pathlib import Path
import shlex
import subprocess

from tests import go_chrome_harness as harness


class GoChromeBridgeTest(harness.GoChromeTest):
    def configure_server_environment(self):
        self.fixture_env.update(CLAUDE_BIN="/dev/null", TERRACE_BRIDGE_LISTEN="127.0.0.1:0")

    async def select(self, selector, value):
        await self.cdp.eval_js(f"""(() => {{
          const select = document.querySelector({json.dumps(selector)});
          select.value = {json.dumps(value)};
          select.dispatchEvent(new Event("change", {{bubbles:true}}));
        }})()""")

    async def capture(self, theme):
        if directory := os.environ.get("TERRACE_BRIDGE_SCREENSHOTS"):
            await self.choose_theme(theme, via_js=True)
            await self.cdp.eval_js("document.fonts.ready.then(() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(() => r(true)))))")
            png = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
            path = Path(directory) / f"bridge-{theme}.png"
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(base64.b64decode(png["data"]))

    @harness.with_sso
    async def test_bridge_pair_default_and_remote_picker(self):
        repo = self.scan / "orchard"
        repo.mkdir()
        self.git(repo, "init", "-q", "-b", "main")
        self.git(repo, "-c", "user.name=Example", "-c", "user.email=test@example.test",
                 "commit", "--allow-empty", "-qm", "root")
        project = self.api("/api/projects", "POST", {"name": "Orchard", "workspace_path": str(repo)})
        await self.open(1280, 920, thread=project["coordinator"]["id"])
        await self.open_terrace_settings("bridges")
        await self.click("#bridge-pair")
        await self.click("#bridge-name")
        await self.type_text("Studio laptop")
        await self.click("#bridge-submit")
        await self.wait("q('#bridge-command').value.startsWith('terrace bridge pair --server ') && q('#bridge-expiry').textContent")
        command = shlex.split(await self.cdp.eval_js("document.getElementById('bridge-command').value"))
        self.assertTrue("--code" in command and "?" not in command[command.index("--server")+1])
        data = str(self.root / "bridge-client")
        pair = subprocess.run([self.binary, *command[1:], "--data-dir", data],
                              env=self.fixture_env, capture_output=True, timeout=15)
        self.assertEqual(pair.returncode, 0, pair.stderr.decode())
        await self.click("#bridge-done")
        fake = self.root / "claude"
        fake.write_text("""#!/usr/bin/env python3
import json, pathlib, sys
if '--version' in sys.argv:
    print('1.0.0')
elif 'auth' in sys.argv:
    print('{"loggedIn":true}')
elif '-p' in sys.argv:
    frame = json.loads(input())
    pathlib.Path('draft.txt').write_text('Uncommitted draft')
    print(json.dumps(dict(type='result', result='Draft ready', is_error=False, user_message_uuids=[frame['uuid']])))
""")
        fake.chmod(0o700)
        env = dict(self.fixture_env, CLAUDE_BIN=str(fake), AGY_BIN="/dev/null")
        runner = subprocess.Popen([self.binary, "bridge", "run", "--isolated-cli-home", "--data-dir", data],
                                  env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        self.addCleanup(runner.wait, 10)
        self.addCleanup(runner.terminate)
        await self.wait("q('#bridge-list .online') && q('#bridge-list').textContent.includes('claude')")
        bridge = self.api("/api/bridges")["bridges"][0]
        self.assertEqual(bridge["name"], "Studio laptop")
        await self.click("#settings-close")
        await self.open_project_page_popup()
        await self.click("#pp-tab-btn-settings")
        await self.visible("#pp-bridges")
        await self.click("#pp-bridges")
        await self.visible("#settings-bridges")
        await self.wait("q('#settings-tab-bridges').ariaSelected === 'true' && q('#bridge-list .online')")
        await self.press("Escape", 27)
        await self.wait("!q('#modal-terrace-settings').open && document.activeElement === q('#pp-bridges')")
        await self.wait("q('#pp-bridge').options.length === 2")
        await self.select("#pp-bridge", bridge["id"])
        await self.cdp.eval_js("document.querySelector('#pp-settings-form').requestSubmit()")
        await self.wait("q('#pp-bridge').dataset.savedValue === q('#pp-bridge').value && q('#pp-bridge').value")
        await self.close_project_page_popup()
        await self.click("#btn-new-thread")
        await self.wait("q('#tf-bridge').value && q('#tf-driver').value === 'claude'")
        await self.wait("q('#tf-model').options.length > 1 && q('#tf-effort').options.length > 1")
        await self.select("#tf-model", "opus")
        await self.select("#tf-effort", "high")
        await self.wait("q('#tf-model').value === 'opus' && q('#tf-effort').value === 'high'")
        await self.click("#tf-title")
        await self.type_text("Review the release notes")
        for theme in ("light", "dark"):
            await self.capture(theme)
        await self.cdp.eval_js("document.querySelector('#thread-form').requestSubmit()")
        await self.wait("q('#worker-pane .bridge-badge')?.textContent.includes('Studio laptop')")
        await self.click("#worker-pane .runtime-picker-trigger")
        await self.wait("q('#worker-pane [data-driver=claude][role=tab]')?.getAttribute('aria-disabled') === 'false'")

        # Leave an untracked file, then reconcile from a separate client.
        thread = await self.cdp.eval_js("location.hash.split('/')[1]")
        path = f"/api/threads/{thread}"
        self.api(path + "/messages", "POST", {"content": "Prepare an uncommitted draft."})
        await self.wait("q('#worker-pane .bridge-badge button')?.textContent === 'Reconcile'")
        await self.toggle_language()
        await self.wait("q('#worker-pane .bridge-badge')?.textContent.includes('未同步') && "
                        "q('#worker-pane .bridge-badge button')?.textContent === '核对同步'")
        self.request_url(self.base + path + "/bridge", "PATCH", {"reconcile": True},
                         headers={**self.sso_headers, "Origin": self.base, "Sec-Fetch-Site": "same-origin"})
        await self.wait("q('#worker-pane .bridge-badge')?.textContent === 'Studio laptop'")
