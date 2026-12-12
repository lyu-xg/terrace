"""Local synthetic projects, with the SVP assigned after creation."""

import re
import subprocess

from tests import go_chrome_harness


class GoChromeSVPTest(go_chrome_harness.GoChromeTest):
    async def test_svp_link(self):
        projects = []
        for name in ("Desk", "Sample"):
            workspace = self.scan / name
            workspace.mkdir()
            projects.append(self.api("/api/projects", "POST", {"name": name, "workspace_path": str(workspace)}))
        desk, sample = [p["coordinator"]["id"] for p in projects]
        self.assertNotIn("svp", self.api("/api/projects"))
        go_chrome_harness.stop_process(self.server)
        log = self.root / "svp.log"
        with log.open("w") as output:
            self.server = subprocess.Popen(
                [str(self.binary), "serve", "--port", "0", "--data-dir", str(self.data)],
                cwd=self.root, env=self.fixture_env | {"TERRACE_SVP_THREAD": desk},
                stdout=output, stderr=subprocess.STDOUT,
            )
        self.addCleanup(go_chrome_harness.stop_process, self.server)
        addr = await self.wait_for_path(
            self.server, lambda: re.search(r"address=(127\.0\.0\.1:\d+)", log.read_text()), log,
        )
        self.base = self.browser_base = "http://" + addr[1]
        await self.open(thread=sample)
        await self.wait("q('#svp-link').checkVisibility() && q('#svp-link').textContent.includes('All projects')")
        self.assertLessEqual(await self.cdp.eval_js("document.querySelector('#svp-link').offsetHeight"), 44)
        await self.cdp.eval_js("window.TerraceI18n.setLang('zh')")
        await self.wait("q('#svp-link').textContent.includes('全部项目')")
        await self.click("#svp-link")
        await self.wait(f"location.hash === '#thread/{desk}' && q('#composer-wrap')?.checkVisibility()")
        await self.cdp.set_viewport(390, 844, mobile=True)
        await self.open_phone_sidebar()
        self.assertLessEqual(await self.cdp.eval_js("document.querySelector('#svp-link').offsetHeight"), 44)
        await self.wait("q('#svp-link').checkVisibility() && q('#btn-project-switcher').checkVisibility()")
