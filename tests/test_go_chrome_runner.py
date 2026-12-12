"""Guide an operator through pairing, assigning and revoking a loopback runner.

The browser goes through the synthetic SSO proxy. The runner is the real
`terrace runner` binary with an isolated HOME and a fake agent CLI.
Set TERRACE_CAPTURE_RUNNER_DIR to save screenshots of each state.
"""

import base64
import json
import os
import pty
import select
import sqlite3
import subprocess
import sys
from contextlib import closing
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

    async def open_runner_dialog(self, width, height, mobile, driver="codex"):
        self.api("/api/fs/workspaces", "POST", {"path": "sample", "init_git": True})
        project = self.api("/api/projects", "POST", {
            "name": "Sample", "workspace_path": str(self.scan / "sample"),
        })["project"]
        worker = self.api(f"/api/projects/{project['id']}/threads", "POST", {
            "title": "Review changes", "workspace_mode": "worktree", "driver": driver, "auto_start": False,
        })["thread"]
        await self.open(width, height, mobile=mobile, thread=worker["id"])
        await self.click("#btn-header-more" if mobile else "#worker-btn-header-more", touch=mobile)
        await self.click("#btn-open-diff" if mobile else "#worker-btn-open-diff", touch=mobile)
        await self.click(MANAGE, touch=mobile)
        await self.visible(DIALOG)
        await self.wait(f"q('{DIALOG}').getAnimations().length === 0")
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

    async def test_remote_runner_claude_switch(self):
        await self.open_runner_dialog(1440, 900, False, driver="claude")
        prepare = f"{DIALOG} .runner-prepare"
        await self.wait(f"q('{prepare} > .runner-command code')?.textContent === 'claude'")
        guide = await self.cdp.eval_js(f"document.querySelector('{prepare}').innerText")
        self.assertIn("sign in, then quit", guide)
        self.assertNotIn("runner login codex", guide)
        await self.capture("desktop-claude-guide")

        # Pair two independent daemons through the same signed-in browser.
        for name in ("Studio", "Travel"):
            code = await self.cdp.eval_js(f"""fetch('/api/runners/pair', {{
                method: 'POST', headers: {{'Content-Type': 'application/json'}},
                body: JSON.stringify({{name: '{name}'}})
            }}).then(r => r.json()).then(body => body.code)""")
            self.assertTrue(code)
            args = ["--data-dir", str(self.root / name)]
            paired = self.runner("--pair", *args, input=code)
            self.assertEqual(paired.returncode, 0)
            self.assertFalse(code in paired.stdout + paired.stderr)
            daemon = subprocess.Popen([str(self.binary), "runner", *args], cwd=self.root, env=self.fixture_env,
                                      stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            self.addCleanup(go_chrome_harness.stop_process, daemon)

        online = f"{DIALOG} .runner-choice[data-state=online]"
        await self.wait(f"document.querySelectorAll('{online}').length === 2")
        choices = await self.cdp.eval_js(f"""Object.fromEntries(Array.from(document.querySelectorAll('{online}'),
            row => [row.querySelector('.runner-name').textContent, row.querySelector('input').value]))""")
        for name in ("Studio", "Travel", "This server"):
            target = choices.get(name, "")
            await self.click(f'{DIALOG} input[type=radio][value="{target}"]')
            await self.click(f"{DIALOG} .runner-row-actions .btn-primary")
            await self.wait(f"q('{DIALOG} .runner-current strong')?.textContent === '{name}'"
                            f" && !q('{DIALOG} .runner-row-actions')")
            if name == "Travel":
                await self.capture("desktop-switched")

    async def check_remote_runner(self, width, height, *, mobile):
        tag = "mobile" if mobile else "desktop"
        await self.open_runner_dialog(width, height, mobile)
        await self.wait(f"q('{DIALOG} .runner-add')?.open && !q('{DIALOG} .runner-row-actions')")
        guide = await self.cdp.eval_js(f"document.querySelector('{DIALOG}').innerText")
        for text in ("existing account", "trusted server", "Local test only", "Sign in separately",
                     "runner login codex", "runner status codex", "runner --pair", self.fixture_env["TERRACE_RUNNER_LISTEN"]):
            self.assertIn(text, guide)
        for text in ("go build", "separate standard user", "Create code", "runner --check", "null"):
            self.assertNotIn(text, guide)
        await self.assert_fits()
        await self.capture(f"{tag}-1-guide")

        # Use an in-memory clipboard, never the host clipboard. Run the copied
        # command in a real terminal before opening the code form.
        await self.cdp.eval_js("""Object.defineProperty(navigator, 'clipboard', {
            value: {writeText: async value => { window.fixtureClipboard = value; }}
        })""")
        await self.click(f"{DIALOG} .runner-pair .runner-copy", touch=mobile)
        command = await self.cdp.eval_js("window.fixtureClipboard")
        self.assertEqual(command, '"$HOME/.local/bin/terrace" runner --pair')
        exe = Path(self.fixture_env["HOME"]) / ".local/bin/terrace"
        exe.parent.mkdir(parents=True)
        exe.symlink_to(self.binary)
        if not mobile:
            # Exercise the exact login/status chain in a controlling terminal.
            login = await self.cdp.eval_js(f"document.querySelector('{DIALOG} .runner-prepare > .runner-command code').textContent")
            self.assertEqual(login, '"$HOME/.local/bin/terrace" runner login codex && "$HOME/.local/bin/terrace" runner status codex')
            fake = self.root / "fixture-codex"
            fake.write_text("""#!/bin/sh
set -eu
test "$HOME" = "$CODEX_HOME"
test "$PWD" = "$CODEX_HOME"
case "$*" in
    'login status')
        echo private-marker >&2
        test -f ready && exit 0
        echo 'Not logged in' >&2
        exit 1 ;;
    login) test -t 0 && test -t 1 && test -t 2 || exit 1; touch ready ;;
    *) exit 1 ;;
esac
""")
            fake.chmod(0o700)
            self.fixture_env["CODEX_BIN"] = str(fake)
            self.fixture_env["CODEX_HOME"] = str(self.root / "personal")
            self.assertEqual(self.runner("status", "codex").returncode, 1)
            script = (["script", "-q", "/dev/null", "/bin/sh", "-c", login] if sys.platform == "darwin"
                      else ["script", "-qc", login, "/dev/null"])
            result = subprocess.run(script, cwd=self.root, env=self.fixture_env, input="", capture_output=True,
                                    text=True, timeout=20)
            self.assertEqual(result.stdout.count("Runner Codex is ready."), 2)
            self.assertNotIn("private-marker", result.stdout + result.stderr)
            self.assertTrue((Path(self.fixture_env["HOME"]) / ".terrace-runner/codex/ready").is_file())
            self.assertFalse((self.root / "personal").exists())
        master, terminal = pty.openpty()
        self.addCleanup(os.close, master)
        self.addCleanup(os.close, terminal)
        process = subprocess.Popen(["sh", "-c", "exec " + command], stdin=terminal, stdout=terminal, stderr=terminal,
                                   cwd=self.root, env=self.fixture_env)
        self.addCleanup(go_chrome_harness.stop_process, process)
        self.assertTrue(select.select([master], [], [], 10)[0])
        self.assertIn(b"input is hidden", os.read(master, 4096))
        await self.click(f"{DIALOG} .runner-pair summary", touch=mobile)
        await self.wait(f"document.activeElement === q('{DIALOG} .runner-name-form input')")
        if not mobile:
            # Shorten the first countdown without waiting for server expiry.
            await self.cdp.eval_js("""(() => {
                const original = window.fetch;
                window.fetch = async (...args) => {
                    const response = await original(...args);
                    if (!String(args[0]).includes('/api/runners/pair')) return response;
                    window.fetch = original;
                    const body = await response.json();
                    return new Response(JSON.stringify({...body, expires: body.now + 1}));
                };
            })()""")
        await self.fill(f"{DIALOG} .runner-name-form input", "Sample laptop")
        await self.press("Enter", 13)
        if not mobile:
            await self.wait(f"q('{DIALOG} .runner-pair .land-error')?.textContent.includes('expired')"
                            f" && !q('{DIALOG} .runner-code-field')"
                            f" && q('{DIALOG} .runner-name-form input').value === 'Sample laptop'"
                            f" && document.activeElement === q('{DIALOG} .runner-name-form button')")
            await self.capture("desktop-expired")
            await self.press("Enter", 13)
        await self.wait(f"q('{DIALOG} .runner-code-field')?.value.length > 100")
        await self.wait(f"document.activeElement === q('{DIALOG} .runner-code-copy')")
        await self.wait(f"q('{DIALOG} .runner-code-field').type === 'password'")
        await self.wait(f"/Expires in \\d+:\\d\\d/.test(q('{DIALOG} .runner-countdown').textContent)")
        await self.wait(f"q('{DIALOG} .runner-waiting')?.textContent.includes('Sample laptop')")
        await self.wait(f"!q('{DIALOG} .runner-copy:enabled') && !q('{DIALOG} .runner-pair .runner-command')")
        await self.assert_fits()
        await self.capture(f"{tag}-2-code")
        await self.press("Enter", 13)
        await self.wait(f"window.fixtureClipboard === q('{DIALOG} .runner-code-field').value")
        code = await self.cdp.eval_js("window.fixtureClipboard")
        self.assertFalse(await self.cdp.eval_js("""JSON.stringify([location.href, {...localStorage},
            {...sessionStorage}]).includes(window.fixtureClipboard)"""))
        os.write(master, code.encode() + b"\n")
        self.assertEqual(process.wait(timeout=20), 0)
        output = os.read(master, 8192)
        self.assertFalse(code.encode() in output)
        self.assertTrue(b'as "Sample laptop"' in output)
        self.assertFalse(any(code in url for _, url in self.cdp.network_requests))
        self.assertFalse(any(code in error for error in self.cdp.console_errors))
        self.assertFalse(code in (Path(self.fixture_env["HOME"]) / ".terrace-runner/master.json").read_text())
        replay = self.runner("--pair", "--data-dir", str(self.root / "other-runner"), input=code)
        self.assertNotEqual(replay.returncode, 0)
        self.assertIn("single-use", replay.stderr)

        # Paired is not online: the code is gone and the machine waits to connect.
        await self.wait(f"q('{DIALOG} .runner-ok')?.textContent.includes('Sample laptop is paired')")
        await self.wait(f"!q('{DIALOG} .runner-code-field')")
        await self.wait(f"q('{DIALOG} .runner-choice[data-state=new]')?.textContent.includes('Paired, not connected yet')")

        await self.wait(f"document.activeElement === q('{DIALOG} .runner-pair .runner-copy')")
        await self.press("Enter", 13)
        await self.wait("""window.fixtureClipboard.endsWith('terrace" runner')""")
        start = await self.cdp.eval_js("window.fixtureClipboard")
        self.assertEqual(start, '"$HOME/.local/bin/terrace" runner')
        probe = self.runner("--check")
        self.assertEqual(probe.returncode, 0, probe.stderr)
        self.assertIn("Connected to", probe.stdout)
        self.assertNotIn("private-marker", probe.stdout + probe.stderr)
        if mobile:
            await self.click(f"{DIALOG} .runner-choice[data-state=new] input", touch=True)
            await self.wait(f"q('{DIALOG} .runner-section').innerText.includes('not online yet')")
        await self.capture(f"{tag}-paired")
        daemon = subprocess.Popen(["sh", "-c", "exec " + start], cwd=self.root, env=self.fixture_env,
                                  stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        self.addCleanup(go_chrome_harness.stop_process, daemon)
        await self.wait(f"q('{DIALOG} .runner-choice[data-state=online]')?.textContent.includes('Codex')")
        runner_id = await self.cdp.eval_js(f"document.querySelector('{DIALOG} .runner-choice[data-state=online] input').value")
        await self.wait(f"!q('{DIALOG} .runner-add').open && q('{DIALOG} .runner-current strong').textContent === 'This server'")
        expected = runner_id if mobile else ""
        await self.wait(f"q('{DIALOG} input:checked')?.value === {json.dumps(expected)}"
                        f" && document.activeElement === q('{DIALOG} input:checked')")
        if not mobile:
            await self.click(f"{DIALOG} input[value={json.dumps(runner_id)}]")
        await self.capture(f"{tag}-ready")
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
        self.assertEqual(daemon.returncode, 1)
        self.assertIn("revoked", output)
        self.assertFalse(code in output)
        rejected = self.runner("--check")
        self.assertEqual(rejected.returncode, 1)
        self.assertIn("revoked", rejected.stderr)
        self.assertIn("new --data-dir", rejected.stderr)

        await self.click(f"{DIALOG} input[type=radio][value=\"\"]", touch=mobile)
        await self.click(f"{DIALOG} .runner-row-actions .btn-primary", touch=mobile)
        await self.wait(f"q('{DIALOG} .runner-current strong')?.textContent === 'This server'")
        await self.capture(f"{tag}-returned")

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
                return new Response(JSON.stringify({...body, version: 'v9.9.9', release: true,
                    status: {...body.status, address: '100.100.100.10:9443'}}),
                                    {status: response.status, headers: response.headers});
            };
        })()""")
        await self.click(MANAGE, touch=mobile)
        await self.visible(DIALOG)
        await self.wait(f"q('{DIALOG} .runner-master')?.textContent.includes('100.100.100.10:9443')")
        install = await self.cdp.eval_js(f"document.querySelector('{DIALOG} .runner-prepare').innerText")
        for text in ("现有系统账号", "单独授权", "runner login codex", "runner status codex"):
            self.assertIn(text, install)
        await self.wait(f"q('{DIALOG} .runner-prepare .runner-copy').getBoundingClientRect().bottom < innerHeight")
        await self.wait(f"q('{DIALOG} .runner-pair summary').innerText.includes('输入提示')")
        await self.assert_fits()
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
        await self.click(f"{DIALOG} .runner-section summary", touch=True)
        await self.visible(f"{DIALOG} .runner-list")
        await self.assert_fits()
        await self.click(f"{DIALOG} .runner-section summary", touch=True)
        await self.cdp.set_viewport(1440, 900)
        await self.capture("desktop-0-listener-off")

    async def test_remote_runner_unsynced(self):
        await self.check_unsynced(listener=True)

    async def test_runner_listener_off_unsynced(self):
        await self.check_unsynced(listener=False)

    async def check_unsynced(self, *, listener):
        mobile = not listener
        worker = await self.open_runner_dialog(390 if mobile else 1440, 844 if mobile else 900, mobile)
        await self.press("Escape", 27)
        await self.wait("!q('.runner-dialog')")
        if mobile:
            await self.cdp.eval_js("window.TerraceI18n.setLang('zh')")
        with closing(sqlite3.connect(self.data / "projects.db")) as db:
            with db:
                db.execute("INSERT INTO runners VALUES ('sample','Sample laptop','sample-key',?)", (int(mobile),))
                db.execute("INSERT INTO runners VALUES ('other','Other laptop','other-key',0)")
                db.execute("INSERT INTO runner_workers VALUES (?, 'sample', 0)", (worker["id"],))
            await self.click(MANAGE, touch=mobile)
            await self.visible(DIALOG)
            local = f'{DIALOG} input[type=radio][value=""]'
            apply = f"{DIALOG} .runner-row-actions button"
            ack = f"{DIALOG} input[type=checkbox]"
            if listener:
                await self.click(local)
            await self.visible(apply)
            self.assertFalse(await self.cdp.eval_js(f"!!document.querySelector('{ack}')"))

            # Hold the real place request until the displayed clean state is stale.
            await self.cdp.eval_js("""(() => {
                const send = window.fetch;
                window.fetch = async (...args) => {
                    if (String(args[0]).endsWith('/api/runners/place')) {
                        window.fetch = send;
                        await new Promise(resolve => { window.releasePlace = resolve; });
                    }
                    return send(...args);
                };
            })()""")
            await self.click(apply, touch=mobile)
            await self.wait("window.releasePlace")
            with db:
                db.execute("UPDATE runner_workers SET unsynced=1 WHERE thread_id=?", (worker["id"],))
            self.expected_errors[409, "/api/runners/place"] += 1
            await self.cdp.eval_js("window.releasePlace()")
            stale = "机器或同步状态已变化" if mobile else "machine or sync status changed"
            await self.wait(f"q('{DIALOG} .runner-message')?.textContent.includes('{stale}')"
                            f" && q('{DIALOG} .runner-message').getBoundingClientRect().bottom <= innerHeight")
            if listener:
                await self.wait(f"q('{DIALOG} input[value=sample]')?.checked")
                await self.click(local)
            await self.wait(f"q('{apply}')?.disabled && q('{ack}')?.checked === false")
            warning = await self.cdp.eval_js(f"document.querySelector('{DIALOG} .runner-confirm').textContent")
            for part in ("Sample laptop", "不会复制" if mobile else "without copying", "git status", "git log",
                         f"~/.terrace-runner/worktrees/{worker['id']}"):
                self.assertIn(part, warning)
            await self.assert_fits()
            await self.capture("mobile-unsynced-zh" if mobile else "desktop-unsynced-en")
            await self.click(ack, touch=mobile)
            if listener:
                await self.click(f"{DIALOG} input[value=other]")
                await self.wait(f"q('{apply}').disabled && !q('{ack}').checked")
                await self.click(local)
                await self.click(ack)
            self.assertEqual(db.execute("SELECT runner_id, unsynced FROM runner_workers").fetchall(), [("sample", 1)])
            await self.click(apply, touch=mobile)
            success = "现在在此服务器上运行" if mobile else "now runs on this server"
            await self.wait(f"q('{DIALOG} .runner-message')?.textContent.includes('{success}') && !q('{ack}')")
            self.assertEqual(db.execute("SELECT runner_id FROM runner_workers").fetchall(), [])

            if not listener:
                # A new, clean assignment appears while the listener stays off.
                with db:
                    db.execute("INSERT INTO runner_workers VALUES (?, 'other', 0)", (worker["id"],))
                await self.wait(f"q('{DIALOG} .runner-confirm')?.textContent.includes('Other laptop')"
                                f" && !q('{ack}') && q('{apply}')?.disabled === false")
                await self.click(apply, touch=True)
                await self.wait(f"!q('{DIALOG} .runner-confirm')")
                self.assertEqual(db.execute("SELECT runner_id FROM runner_workers").fetchall(), [])
