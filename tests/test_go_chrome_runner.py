"""Pair and manage a loopback runner through the synthetic SSO proxy."""

import subprocess

from tests import go_chrome_harness


class GoChromeRunnerTest(go_chrome_harness.GoChromeTest):
    async def test_remote_runner(self):
        self.api("/api/fs/workspaces", "POST", {"path": "sample", "init_git": True})
        project = self.api("/api/projects", "POST", {
            "name": "Sample", "workspace_path": str(self.scan / "sample"),
        })["project"]
        worker = self.api(f"/api/projects/{project['id']}/threads", "POST", {
            "title": "Review changes", "workspace_mode": "worktree", "driver": "codex", "auto_start": False,
        })["thread"]
        await self.open(thread=worker["id"])
        await self.click("#worker-btn-header-more")
        await self.click("#worker-btn-open-diff")
        manage = "#changes-branch-review [data-branch-action=runner]"
        select = "#runner-dialog select"
        await self.click(manage)
        await self.wait("q('#runner-dialog select')?.value === ''")
        await self.cdp.eval_js("window.prompt = () => 'Sample laptop'; window.confirm = () => true")
        await self.click("#runner-dialog button:first-child")
        await self.wait("q('#runner-dialog textarea')?.value.length > 0")
        code = await self.cdp.eval_js("document.querySelector('#runner-dialog textarea').value")
        subprocess.run([str(self.binary), "runner", "--pair"], input=code, text=True,
                       cwd=self.root, env=self.fixture_env, timeout=10, check=True)
        await self.click("#runner-dialog button:last-child")
        await self.click(manage)
        await self.wait("q('#runner-dialog select')?.options[1]?.text.includes('Sample laptop')")
        await self.cdp.eval_js("document.querySelector('#runner-dialog select').selectedIndex = 1")
        await self.click("#runner-dialog .btn-primary")
        await self.wait("!q('#runner-dialog')")
        await self.click(manage)
        await self.wait("q('#runner-dialog select')?.selectedIndex === 1")
        await self.wait("q('#runner-dialog').scrollWidth <= q('#runner-dialog').clientWidth")
        await self.click("#runner-dialog button:nth-child(2)")
        await self.wait("!q('#runner-dialog')")
        await self.click(manage)
        await self.wait("q('#runner-dialog select')?.selectedOptions[0].text === 'Revoked'")
        await self.cdp.eval_js("document.querySelector('#runner-dialog select').selectedIndex = 0")
        await self.click("#runner-dialog .btn-primary")
        await self.wait("!q('#runner-dialog')")
        await self.click(manage)
        await self.visible(select)
        await self.wait("q('#runner-dialog select').value === ''")
