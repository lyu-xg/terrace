"""Exercise the shared board through the browser, WebSocket and real MCP bridge."""

import base64
import json
import os
from pathlib import Path

from tests.go_chrome_harness import GoChromeTest, solid_png


class GoChromeBoardTest(GoChromeTest):
    async def test_project_task_actions(self):
        project = self.new_project("Pipelines")
        pid = project["project"]["id"]
        path = f"/api/projects/{pid}/tasks"
        body = {"title": "<img src=x onerror=alert(1)>", "brief": "Draft",
                "writer": {"driver": "codex", "model": "gpt-5"},
                "reviewer": {"driver": "claude", "model": "claude-sonnet-4"}}
        headers = {**self.sso_headers, "Sec-Fetch-Site": "same-origin", "Origin": self.base}
        first = self.request_url(self.base + path, "POST", body, headers=headers)["task"]
        self.request_url(self.base + path, "POST", dict(body, title="Next", requires=[first["id"]]), headers=headers)
        for mobile, lang, label in [(False, "en", "Dependencies"), (True, "zh", "依赖任务")]:
            await self.open(390 if mobile else 1440, 844, mobile=mobile, thread=project["coordinator"]["id"])
            await self.cdp.eval_js(f"window.TerraceI18n.setLang('{lang}')")
            if mobile:
                await self.open_phone_sidebar()
            await self.click("#btn-sidebar-tasks", touch=mobile)
            await self.visible("#project-tasks-list .pipeline-task")
            await self.wait(f"q('#project-tasks-list').textContent.includes('{label}') && !q('#project-tasks-list img')")
            self.assertTrue(await self.cdp.eval_js("document.querySelector('#project-tasks-list').textContent.includes('<img')"))
            if not mobile:
                await self.click('[data-close="modal-tasks"]')
                await self.wait("q('#modal-tasks').classList.contains('hidden')")
            if mobile:
                await self.click('#project-tasks-list [data-task-action="start"]', touch=True)
                await self.wait("q('#project-tasks-list').textContent.includes('等待依赖')")
                await self.click('#project-tasks-list [data-task-action="cancel"]', touch=True)
                await self.wait("q('#project-tasks-list').textContent.includes('已取消')")
        self.assertEqual(self.api(f"/api/projects/{pid}/board")["board"]["version"], 0)

    async def test_light_board(self):
        await self.check_board("light")

    async def test_dark_board(self):
        await self.check_board("dark")

    async def open_board_from_header(self, *, touch=False):
        await self.click("#btn-toggle-notes", touch=touch)
        await self.visible("#notes-layout")
        await self.click("#dock-board", touch=touch)
        await self.visible("#board-dock .board-edit")
        await self.wait("q('#btn-toggle-notes').getAttribute('aria-pressed') === 'true' && "
                        "q('#dock-board').getAttribute('aria-pressed') === 'true' && q('#notes-layout').hidden")

    async def test_mobile_board(self):
        project = self.new_project("Mobile")
        path = "/api/projects/" + project["project"]["id"] + "/board"
        await self.open(390, 844, mobile=True, thread=project["coordinator"]["id"])
        await self.open_board_from_header(touch=True)
        await self.click("#board-dock .board-edit", touch=True)
        self.api(path, "PUT", {"content": "Ready", "expected_version": 0})
        await self.wait("q('#board-dock textarea').value === 'Ready'")
        await self.fill("#board-dock textarea", "Changes")
        self.api(path, "PUT", {"content": "Approved", "expected_version": 1})
        await self.visible("#board-dock .board-conflict")
        await self.click('#board-dock [data-board-action="reload"]', touch=True)
        await self.wait("q('#board-dock .board-preview').textContent.includes('Approved')")
        await self.click("#btn-notes-back", touch=True)
        await self.visible("#composer-input")
        await self.wait("document.activeElement === q('#btn-toggle-notes')")

    async def test_board_live_markdown_actions(self):
        project = self.new_project("Preview")
        pid = project["project"]["id"]
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Check files", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        workspace = self.scan / "preview"
        notes = workspace / "report.txt"
        notes.write_text("Report ready")
        (workspace / "chart.png").write_bytes(solid_png(48, 72))
        await self.open(thread=project["coordinator"]["id"])
        await self.open_board_from_header()
        await self.click("#btn-toggle-notes")
        await self.wait("q('#notes-pane').hidden && q('#btn-toggle-notes').getAttribute('aria-pressed') === 'false'")
        await self.open_board_from_header()
        # Replace the already mounted preview through WebSocket sync.
        self.api(f"/api/projects/{pid}/board", "PUT", {
            "expected_version": 0,
            "content": (f"[Checks](thread://{worker})\n\n[Report]({notes})\n\n"
                        "```sh\nmake check\n```\n\n![Chart](chart.png)"),
        })
        dot = "#board-dock .thread-ref-link .status-dot"
        await self.visible(dot)
        self.api(f"/api/threads/{worker}", "PATCH", {"status": "running"})
        await self.wait(f"q('{dot}.running')")
        self.api(f"/api/threads/{worker}", "PATCH", {"status": "done"})
        await self.wait(f"q('{dot}.done')")
        await self.cdp.eval_js("window.copies = []; navigator.clipboard.writeText = async text => window.copies.push(text)")
        await self.click("#board-dock .copy-code-btn")
        await self.wait("window.copies.length === 1 && window.copies[0].trim() === 'make check'")
        await self.focus("#board-dock .local-file-ref")
        await self.press("Enter", 13)
        await self.wait("q('#modal-file-preview').checkVisibility() && q('#fp-body').textContent.includes('Report ready')")
        await self.click("#modal-file-preview .modal-close")
        await self.wait("!q('#modal-file-preview').checkVisibility()")
        await self.open_project_page_popup(pid)
        await self.click("#pp-tab-btn-board")
        await self.visible("#board-page .md-media-img-btn img")
        await self.click("#board-page .md-media-img-btn img")
        await self.wait("q('#modal-file-preview').checkVisibility() && q('#fp-body .preview-img-wrap img')?.naturalWidth === 48")

    async def capture_board(self, theme):
        if folder := os.environ.get("TERRACE_CAPTURE_BOARD_DIR"):
            await self.cdp.eval_js("new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)))")
            png = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
            (Path(folder) / f"board-{theme}.png").write_bytes(base64.b64decode(png["data"]))

    async def check_board(self, theme):
        project = self.new_project("Atlas")
        thread = project["coordinator"]["id"]
        pid = project["project"]["id"]
        path = f"/api/projects/{pid}/board"
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Mobile QA", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        await self.open(1920, 1000, thread=worker)
        await self.cdp.eval_js(f"document.documentElement.dataset.theme = '{theme}'")
        await self.press("B", 66, modifiers=10)
        await self.visible("#board-dock .board-edit")
        await self.press("B", 66, modifiers=10)
        await self.wait("q('#notes-pane').hidden")
        await self.press("B", 66, modifiers=12)  # Meta+Shift+B
        await self.visible("#board-dock .board-edit")
        self.assertEqual(await self.cdp.eval_js(
            "[...document.querySelectorAll('#coordinator-pane .chat-header button')]"
            ".filter(b => b.checkVisibility()).map(b => b.id)"
        ), ["btn-toggle-notes", "btn-header-more"])
        await self.wait("q('#board-dock .board-version').textContent === 'v0'")
        await self.click("#board-dock .board-edit")
        await self.fill("#board-dock input", "Release checklist")
        editor = "#board-dock textarea"
        initial = "## Beta launch\n\n- Review the migration guide\n- Confirm the release window"
        await self.fill(editor, initial)
        await self.press("s", 83, modifiers=2)
        await self.wait("q('#board-dock .board-preview h2')?.textContent === 'Beta launch'")
        self.assertEqual(self.api(path)["board"]["updated_by_kind"], "user")

        async def agent(prompt, before, after, reply):
            (self.root / "board-mode").write_text(json.dumps(dict(before=before, after=after, reply=reply)))
            self.api(f"/api/threads/{thread}/messages", "POST", {"content": prompt})
            await self.wait(f"q('#messages-container').textContent.includes({json.dumps(reply)}) && !q('#btn-stop').checkVisibility()")

        latest = (f"## Beta launch\n\n**Friday · 14:00 UTC**  ·  [Coordinator](thread://{thread})\n\n"
                  "### Ready\n\n- Migration guide reviewed\n- Release window confirmed\n\n"
                  "### Final checks\n\n| Area | Owner | Status |\n| --- | --- | --- |\n"
                  "| Desktop | Design | Ready |\n| Mobile | QA | In review |\n| Docs | Support | Ready |\n\n"
                  "> Hold the rollout until the mobile check is complete.")
        await agent("Update the release checklist with the latest beta checks.", initial, latest,
                    "I updated the board. Mobile QA is the last open check for Friday.")
        await self.wait("q('#board-dock .board-version').textContent === 'v2' && "
                        "q('#board-dock .board-preview table') && q('#board-dock .thread-ref-link')")
        self.assertEqual(self.api(path)["board"]["updated_by_id"], thread)
        if theme == "light":
            await self.capture_board(theme)

        await self.click("#board-dock .board-edit")
        draft = latest + "\n\n### Follow-up\n\nSend the release notes after sign-off."
        await self.fill(editor, draft)
        approved = latest.replace("In review", "Ready").replace("Hold the rollout until the mobile check is complete.", "Mobile approved.")
        await agent("Mobile QA has signed off. Mark it ready.", latest, approved,
                    "Mobile QA is ready. I cleared the hold on the board.")
        await self.visible("#board-dock .board-conflict")
        await self.wait("q('#board-dock .board-conflict').textContent.includes('v3')")
        self.assertEqual(await self.composer_value(editor), draft)
        if theme == "dark":
            await self.capture_board(theme)

        await self.click("#dock-notes")
        await self.visible("#notes-list")
        await self.click("#dock-board")
        await self.visible("#board-dock .board-conflict")
        self.assertEqual(await self.composer_value(editor), draft)
        await self.click("#board-dock .board-overwrite")
        await self.wait("q('#board-dock .board-version').textContent === 'v4' && q('#board-dock .board-edit').checkVisibility()")
        self.assertEqual(self.api(path)["board"]["content"], draft)
        await self.open_project_page_popup(project["project"]["id"])
        await self.click("#pp-tab-btn-board")
        await self.visible("#board-page .board-preview")
        await self.click("#board-page .board-edit")
        await self.fill("#board-page textarea", "Keep this draft")
        self.api(path, "PUT", {"expected_version": 4, "content": '<img src=x onerror="alert(1)">\n\n**Latest**'})
        await self.visible("#board-page .board-conflict")
        await self.cdp.eval_js("navigator.clipboard.writeText = async text => { window.savedBoard = text; }")
        await self.click('#board-page [data-board-action="copy"]')
        await self.wait("window.savedBoard === 'Keep this draft' && q('#board-page .board-preview strong')?.textContent === 'Latest' "
                        "&& !q('#board-page .board-preview img') && q('#board-page .board-preview').checkVisibility()")
