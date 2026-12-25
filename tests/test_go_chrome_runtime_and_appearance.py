"""Runtime selection, usage, session settings, and appearance."""

from __future__ import annotations

import asyncio
import base64
import json
import os
import sqlite3
import time
from contextlib import closing
from datetime import datetime, timedelta, timezone
from pathlib import Path
from urllib.parse import urlsplit

from tests import go_chrome_harness
from tests.go_chrome_harness import solid_png


class GoChromeRuntimeAndAppearanceTest(go_chrome_harness.GoChromeTest):
    @go_chrome_harness.file_scope("host")
    async def test_project_capabilities(self):
        created = self.new_project("Atlas")
        workspace = Path(created["project"]["workspace_path"])
        home = Path(self.fixture_env["HOME"])

        def skill(root, source, name, description):
            folder = root / source / "skills" / name
            folder.mkdir(parents=True)
            (folder / "SKILL.md").write_text(
                f"---\nname: {name}\ndescription: '{description}'\n---\nPrivate instructions."
            )

        skill(workspace, ".agents", "release-notes", "Summarize changes since the last release and group them by audience.")
        skill(home, ".gemini", "review-docs", "Check examples and links before publishing documentation.")
        await self.open(thread=created["coordinator"]["id"])
        await self.open_project_page_popup(created["project"]["id"])
        await self.click("#pp-tab-btn-capabilities")
        await self.wait("q('.cap-pill')?.textContent === 'Redact' && q('.cap-roles') && q('.cap-drivers').children.length === 4")
        await self.wait("q('#pp-capabilities').textContent.includes('ask_user')")
        self.assertEqual(await self.cdp.eval_js(
            "Array.from(document.querySelectorAll('.cap-scope'), el => el.textContent)"
        ), ["Workspace", "User"])
        for theme in ("light", "dark"):
            await self.choose_theme(theme, via_js=True)
            await self.wait(f"document.documentElement.dataset.theme === '{theme}'")
            if capture := os.environ.get("TERRACE_CAPTURE_CAPABILITIES_DIR"):
                await self.cdp.eval_js("Promise.all(document.getAnimations().filter(a => a.effect.getTiming().iterations !== Infinity).map(a => a.finished.catch(() => {})))")
                path = Path(capture)
                path.mkdir(parents=True, exist_ok=True)
                shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
                (path / f"capabilities-{theme}.png").write_bytes(base64.b64decode(shot["data"]))

        await self.click(".cap-roles button:last-child")
        await self.wait("q('#pp-capabilities').textContent.includes('report_to_coordinator') && !q('#pp-capabilities').textContent.includes('ask_user')")
        skill(workspace, ".gemini", "markup", "<img src=x onerror=alert(1)>")
        await self.cdp.eval_js("document.getElementById('btn-lang').click()")
        await self.wait("q('.cap-pill')?.textContent === '脱敏' && q('#pp-capabilities').textContent.includes('<img')")
        await self.wait("!q('#pp-capabilities img') && !q('#pp-capabilities').textContent.includes('Private instructions')")
        await self.cdp.set_viewport(390, 844, mobile=True)
        await self.wait("q('#pp-capabilities').scrollWidth <= q('#pp-capabilities').clientWidth")

    async def test_quota_fallback(self):
        cli = self.root / "missing-claude"
        cli.write_text(r"""#!/usr/bin/env python3
import json, sys
from pathlib import Path

if "--input-format" not in sys.argv:
    raise SystemExit(0)
sys.stdin.readline()
with (Path(__file__).parent / "attempts").open("a") as out:
    out.write("primary\n")
print(json.dumps({"type": "rate_limit_event", "rate_limit_info": {"status": "rejected"}}))
print(json.dumps({"type": "result", "is_error": True, "result": "Request declined"}))
""")
        cli.chmod(0o700)
        self.api("/api/meta?refresh_models=1")
        created = self.new_project("Fallback")
        pid, tid = created["project"]["id"], created["coordinator"]["id"]
        self.api(f"/api/threads/{tid}", "PATCH", {"driver": "claude", "model": "sonnet"})
        await self.open(thread=tid)
        await self.open_project_page_popup(pid)
        await self.click("#pp-tab-btn-settings")
        await self.wait("q('#pp-coordinator-fallback-enabled')?.checked")
        await self.click("#pp-worker-fallback-enabled")
        await self.click("#pp-fallback [data-fallback-role=coordinator] > button")
        await self.wait("q('#pp-fallback .fallback-row select').value === 'agy'")
        await self.click("#btn-pp-save-project")
        await self.wait("q('#toast-container').textContent.includes('Project settings saved')")
        saved = self.api(f"/api/projects/{pid}")["project"]
        self.assertFalse(saved["worker_fallback"]["enabled"])
        self.assertEqual(saved["coordinator_fallback"]["runtimes"][0]["driver"], "agy")
        await self.close_project_page_popup()
        self.set_reply("Alternate runtime finished.")
        for prompt in ("First turn", "Next turn"):
            await self.fill("#composer-input", prompt)
            await self.click("#btn-send")
            await self.wait(f"q('#messages-container').textContent.includes('{prompt}') && "
                            "q('#messages-container').lastElementChild.textContent.includes('Alternate runtime finished.')")
            await self.wait("q('#runtime-notice')?.checkVisibility() && q('#runtime-notice').textContent.includes('Using agy')")
        self.assertEqual((self.root / "attempts").read_text().splitlines(), ["primary"])
        await self.open(390, 844, mobile=True, thread=tid)
        await self.cdp.eval_js("document.querySelector('#btn-lang').click()")
        await self.wait("q('#messages-container .runtime-notice')?.textContent.includes('本轮改用 agy')")
        await self.wait("q('#runtime-notice').checkVisibility() && document.body.scrollWidth <= innerWidth")
        self.assertEqual(self.api(f"/api/threads/{tid}")["thread"]["driver"], "claude")

    async def test_initial_load_uses_same_origin_without_font_requests(self):
        await self.open()
        await self.wait("""document.readyState === 'complete' && performance.getEntriesByType('resource')
            .some(entry => new URL(entry.name).pathname === '/api/projects')""")
        await self.cdp.eval_js("document.fonts.ready.then(() => true)")
        requests = self.cdp.network_requests
        origin = urlsplit(self.base)
        self.assertIn(("Document", self.base + "/"), requests)
        self.assertTrue(any(urlsplit(url).path == "/static/styles.css" for _, url in requests), requests)
        self.assertEqual([
            url for _, url in requests if urlsplit(url)[:2] != origin[:2]
        ], [])
        self.assertEqual([url for kind, url in requests if kind == "Font"], [])
        self.assertEqual(await self.cdp.eval_js("""Array.from(document.querySelectorAll(
            'link[rel=preconnect], link[rel=dns-prefetch], link[as=font]'
        )).filter(link => new URL(link.href).origin !== location.origin).map(link => link.href)"""), [])

    async def test_desktop_runtime_picker(self):
        await self.check_runtime_picker(1440, 900)

    async def test_ipad_runtime_picker(self):
        await self.check_runtime_picker(820, 1180, touch=True)

    async def test_mobile_runtime_picker(self):
        await self.check_runtime_picker(390, 844, touch=True)

    async def check_runtime_picker(self, width, height, *, touch=False):
        # Populate grouped + standalone agy models (>8 total so the filter input renders).
        (self.root / "agy-models.txt").write_text("\n".join([
            "gemini-2.5-pro-high            Gemini 2.5 Pro (High)",
            "gemini-2.5-pro-medium          Gemini 2.5 Pro (Medium)",
            "gemini-2.5-pro-low             Gemini 2.5 Pro (Low)",
            "gemini-2.5-flash-high          Gemini 2.5 Flash (High)",
            "gemini-2.5-flash-medium        Gemini 2.5 Flash (Medium)",
            "gemini-2.5-flash-low           Gemini 2.5 Flash (Low)",
            "demo-router-flash              Demo Router (Flash)",
            "demo-router-pro                Demo Router (Pro)",
            "demo-model-alpha               Demo Model Alpha",
            "demo-model-beta                Demo Model Beta",
            "demo-model-gamma               Demo Model Gamma",
            "demo-model-delta               Demo Model Delta",
            "demo-model-epsilon             Demo Model Epsilon",
        ]) + "\n")
        # Install only the fake Codex and Pi executables. Claude must remain
        # unavailable in the live server catalog, regardless of the host's CLIs.
        for cli in ("codex", "pi"):
            executable = self.root / f"missing-{cli}"
            executable.write_text("#!/bin/sh\nexit 0\n")
            executable.chmod(0o700)
        self.api("/api/meta?refresh_models=1")
        project = self.new_project("Runtime picker")
        tid = project["coordinator"]["id"]
        thread_path = f"/api/threads/{tid}"
        self.api(thread_path, "PATCH", {"driver": "codex", "model": "gpt-5.4"})
        worker = None
        if width == 390:
            worker = self.api(f"/api/projects/{project['project']['id']}/threads", "POST", {
                "title": "Runtime worker", "workspace_mode": "shared", "auto_start": False,
            })["thread"]["id"]
        await self.open(width, height, mobile=touch, thread=tid)
        await self.cdp.eval_js(f"""(() => {{
            const fetchNow = window.fetch;
            window.runtimePatches = [];
            window.fetch = (url, options) => {{
                if (url === {json.dumps(thread_path)} && options?.method === 'PATCH') {{
                    window.runtimePatches.push(JSON.parse(options.body));
                }}
                return fetchNow(url, options);
            }};
        }})()""")
        trigger = "#btn-runtime-picker"
        menu = "#runtime-picker-menu"
        tabs = "#runtime-picker-tabs"
        models = "#runtime-picker-models"
        options = f"{models} [role=option]"
        await self.visible(trigger)
        await self.wait(f"q('{trigger}').getAttribute('aria-label').includes('Codex · GPT-5.4')")
        self.assertEqual(await self.cdp.eval_js("document.querySelectorAll('.composer-bar select').length"), 0)
        await self.assert_swipe_layout(width, height)
        self.assertTrue(await self.cdp.eval_js("""(() => {
            const pill = document.querySelector('#btn-runtime-picker').getBoundingClientRect();
            const buttons = ['#btn-attach', '#btn-composer-md', '#btn-send'];
            return pill.height <= 36 && buttons.every(selector => {
                const rect = document.querySelector(selector).getBoundingClientRect();
                return rect.top < pill.bottom && rect.bottom > pill.top &&
                    (rect.right <= pill.left || rect.left >= pill.right);
            });
        })()"""))
        await self.wait(f"q('.runtime-picker-driver').checkVisibility() === {json.dumps(width >= 480)}")

        await self.fill("#composer-input", "/")
        await self.visible("#composer-slash-menu")
        await self.click(trigger, touch=touch)
        await self.visible(menu)
        await self.wait(f"q('{trigger}').getAttribute('aria-expanded') === 'true' && !q('#composer-slash-menu').checkVisibility()")
        await self.assert_runtime_picker_bounds()
        await self.wait(f"q('{options}[aria-selected=true]').dataset.model === 'gpt-5.4' && "
                        f"q('{options}[data-model=\"\"]').textContent.includes('Default')")
        await self.wait(f"q('{tabs} [data-driver=claude]').getAttribute('aria-disabled') === 'true' && "
                        "q('#runtime-picker-hint').textContent.includes('Install and sign in')")
        await self.click(f"{tabs} [data-driver=claude]", touch=touch)
        await self.wait(f"q('{tabs} [data-driver=codex]').getAttribute('aria-selected') === 'true'")
        if width == 390:
            # Use the picker's noninteractive hint so a fixed viewport point
            # cannot land outside the popup after the keyboard reflows it.
            swipe_x, swipe_y = await self.point_inside("#runtime-picker-hint")
            for direction in (1, -1):
                await self.swipe(
                    (swipe_x, swipe_y), (swipe_x + 58 * direction, swipe_y), (swipe_x + 128 * direction, swipe_y),
                )
                await self.wait(f"location.hash === '#thread/{tid}' && q('{menu}').checkVisibility() && "
                                "!q('#sidebar-backdrop').checkVisibility()")
            await self.cdp.set_viewport(width, 310, mobile=True)
            await self.assert_runtime_picker_bounds()
            await self.cdp.set_viewport(width, height, mobile=True)
            await self.cdp.send("Emulation.setPageScaleFactor", {"pageScaleFactor": 2})
            await self.cdp.wait_for("window.visualViewport.scale === 2")
            await self.assert_runtime_picker_bounds()
            await self.cdp.send("Emulation.setPageScaleFactor", {"pageScaleFactor": 1})
            await self.cdp.wait_for("window.visualViewport.scale === 1")

        await self.press("Escape", 27)
        await self.wait(f"!q('{menu}').checkVisibility() && document.activeElement === q('{trigger}')")
        await self.click(trigger, touch=touch)
        outside_heading = "#active-project-title" if width <= 760 else "#active-thread-title"
        await self.click(outside_heading, touch=touch)
        await self.wait(f"!q('{menu}').checkVisibility()")
        await self.click(trigger, touch=touch)
        await self.focus("#composer-input")
        await self.visible("#composer-slash-menu")
        await self.wait(f"!q('{menu}').checkVisibility()")
        await self.fill("#composer-input", "")

        await self.click(trigger, touch=touch)
        await self.click(f"{tabs} [data-driver=agy]", touch=touch)
        await self.wait(f"q('{menu}').checkVisibility() && q('{tabs} [data-driver=agy]').getAttribute('aria-selected') === 'true'")
        self.assertEqual(self.api(thread_path)["thread"]["driver"], "codex")
        self.assertEqual(await self.cdp.eval_js("window.runtimePatches"), [])
        if not touch:
            await self.press("ArrowRight", 39)
            await self.wait(f"q('{tabs} [data-driver=codex]').getAttribute('aria-selected') === 'true'")
            await self.press("ArrowLeft", 37)
            await self.wait(f"q('{tabs} [data-driver=agy]').getAttribute('aria-selected') === 'true'")
        model_query = "gemini-2.5-flash-high" if touch else "flash"
        await self.fill("#runtime-picker-filter", model_query)
        await self.wait(f"document.querySelectorAll('{options}').length === {1 if touch else 2}")
        await self.press("ArrowDown", 40)
        await self.wait("document.activeElement.dataset.model === 'gemini-2.5-flash-high'")
        if touch:
            await self.click(f"{options}[data-model='gemini-2.5-flash-high']", touch=True)
        else:
            await self.press("ArrowDown", 40)
            await self.wait("document.activeElement.dataset.model === 'demo-router-flash'")
            await self.press("ArrowUp", 38)
            await self.wait("document.activeElement.dataset.model === 'gemini-2.5-flash-high'")
            await self.press("Enter", 13)
        await self.wait(f"q('{menu}').checkVisibility() && q('{trigger}').title === 'Agy · Gemini 2.5 Flash · High' && "
                        f"q('{options}[aria-selected=true]').dataset.model === 'gemini-2.5-flash-high'")
        await self.press("Escape", 27)
        await self.wait(f"!q('{menu}').checkVisibility()")
        saved = self.api(thread_path)["thread"]
        self.assertEqual((saved["driver"], saved["model"]), ("agy", "gemini-2.5-flash-high"))
        self.assertEqual(await self.cdp.eval_js("window.runtimePatches"), [
            {"driver": "agy", "model": "gemini-2.5-flash-high"},
        ])
        await self.cdp.reload()
        await self.wait(f"q('{trigger}').title === 'Agy · Gemini 2.5 Flash · High'")

        await self.click(trigger, touch=touch)
        await self.click(f"{tabs} [data-driver=pi]", touch=touch)
        await self.visible("#runtime-picker-custom")
        await self.wait("!q('#runtime-picker-filter').checkVisibility()")
        custom_model = "ollama/model-with-a-name-long-enough-to-ellipsis-in-a-narrow-composer:tag"
        await self.fill("#runtime-picker-custom-model", custom_model)
        if touch:
            await self.click("#runtime-picker-apply", touch=True)
        else:
            await self.cdp.eval_js("""document.activeElement.dispatchEvent(new KeyboardEvent('keydown', {
                key: 'Enter', keyCode: 229, bubbles: true,
            }))""")
            self.assertTrue(await self.cdp.eval_js("document.querySelector('#runtime-picker-menu').checkVisibility()"))
            await self.press("Enter", 13)
        await self.wait(f"q('{menu}').checkVisibility() && q('{trigger}').title === 'Pi · {custom_model}'")
        await self.press("Escape", 27)
        await self.wait(f"!q('{menu}').checkVisibility()")
        saved = self.api(thread_path)["thread"]
        self.assertEqual((saved["driver"], saved["model"]), ("pi", custom_model))
        await self.cdp.reload()
        await self.wait(f"q('{trigger}').title === 'Pi · {custom_model}'")
        await self.assert_swipe_layout(width, height)
        if worker:
            await self.cdp.eval_js(f"location.hash = '#thread/{worker}'")
            await self.wait("q('#active-thread-title').textContent === 'Runtime worker'")
            await self.click(trigger, touch=True)
            swipe_x, swipe_y = await self.point_inside(menu)
            await self.swipe((swipe_x, swipe_y), (swipe_x + 65, swipe_y), (swipe_x + 134, swipe_y))
            await self.wait(f"location.hash === '#thread/{worker}' && q('{menu}').checkVisibility()")
            await self.press("Escape", 27)
            await self.wait(f"!q('{menu}').checkVisibility() && "
                            "q('#messages-container').contains(document.elementFromPoint(135, 220))")
            await self.swipe((135, 220), (200, 220), (269, 220))
            await self.wait(f"location.hash === '#thread/{tid}'")
            await self.cdp.eval_js(f"location.hash = '#thread/{worker}'")
            await self.wait("q('#active-thread-title').textContent === 'Runtime worker'")
            await self.click(trigger, touch=True)
            await self.visible(menu)
            self.api(f"/api/threads/{worker}", "DELETE")
            await self.wait(f"!q('{menu}').checkVisibility() && !q('{trigger}').checkVisibility()")
        if not touch:
            await self.fill("#composer-input", "/model codex")
            await self.press("Enter", 13)
            await self.wait(f"q('{trigger}').title === 'Codex · CLI default'")
            await self.fill("#composer-input", "/model")
            await self.press("Enter", 13)
            await self.visible(menu)
            await self.wait(f"!q('#composer-slash-menu').checkVisibility() && "
                            f"q('{options}[aria-selected=true]').dataset.model === ''")

    async def test_runtime_picker_keeps_running_turn_runtime_and_queues_draft_runtime(self):
        codex = self.root / "missing-codex"
        codex.write_text("#!/bin/sh\nexit 0\n")
        codex.chmod(0o700)
        workspace = self.scan / "running-runtime"
        workspace.mkdir()
        created = self.api("/api/projects", "POST", {
            "name": "Running runtime",
            "workspace_path": str(workspace),
            "coordinator_driver": "agy",
            "coordinator_model": "",
        })
        self.api(f"/api/projects/{created['project']['id']}", "PATCH", {"coordinator_running_mode": "queue"})
        tid = created["coordinator"]["id"]
        path = f"/api/threads/{tid}"
        await self.open(thread=tid)
        self.set_reply("Finished running.", hold=True)
        await self.cdp.eval_js(f"""(() => {{
            const fetchNow = window.fetch;
            const release = new Promise(resolve => {{ window.releaseFirstSend = resolve; }});
            window.fetch = async (url, options) => {{
                if (url === {json.dumps(path + "/messages")} && options?.method === 'POST' && !window.firstSendHeld) {{
                    window.firstSendHeld = true;
                    await release;
                }}
                return fetchNow(url, options);
            }};
        }})()""")
        await self.fill("#composer-input", "Keep the current runtime")
        await self.click("#btn-send")
        await self.cdp.wait_for("window.firstSendHeld")
        await self.click("#btn-runtime-picker")
        await self.click("#runtime-picker-tabs [data-driver=codex]")
        await self.click('#runtime-picker-models [data-model="gpt-5.4"]')
        await self.wait("q('#runtime-picker-menu').checkVisibility() && "
                        "q('#btn-runtime-picker').title.includes('Applies to the next message')")
        await self.click("#active-thread-title")
        await self.wait("!q('#runtime-picker-menu').checkVisibility()")
        self.assertEqual(self.api(path)["thread"]["driver"], "agy")
        await self.cdp.eval_js("window.releaseFirstSend()")
        await self.wait("q('#btn-stop').checkVisibility() && val('#composer-input') === ''")
        await self.fill("#composer-input", "Queue with the draft runtime")
        await self.click("#btn-send")
        await self.visible(".queue-item")
        queued = self.api(f"{path}/queue")["queue"][0]
        self.assertEqual((queued["driver"], queued["model"]), ("codex", "gpt-5.4"))
        self.assertEqual(self.api(path)["thread"]["driver"], "agy")

    async def test_runtime_picker_ignores_a_patch_response_older_than_the_live_thread(self):
        codex = self.root / "missing-codex"
        codex.write_text("#!/bin/sh\nexit 0\n")
        codex.chmod(0o700)
        workspace = self.scan / "runtime-ordering"
        workspace.mkdir()
        tid = self.api("/api/projects", "POST", {
            "name": "Runtime ordering",
            "workspace_path": str(workspace),
            "coordinator_driver": "agy",
            "coordinator_model": "",
        })["coordinator"]["id"]
        path = f"/api/threads/{tid}"
        await self.open(thread=tid)
        await self.cdp.eval_js(f"""(() => {{
            const fetchNow = window.fetch;
            const release = new Promise(resolve => {{ window.releaseRuntimeSave = resolve; }});
            window.fetch = async (url, options) => {{
                const result = await fetchNow(url, options);
                if (url === {json.dumps(path)} && options?.method === 'PATCH') {{
                    window.runtimeResponseHeld = true;
                    await release;
                }}
                return result;
            }};
        }})()""")
        initial = self.api(path)["thread"]
        await self.click("#btn-runtime-picker")
        await self.click("#runtime-picker-tabs [data-driver=codex]")
        await self.click('#runtime-picker-models [data-model="gpt-5.4"]')
        await self.wait("window.runtimeResponseHeld && q('#btn-runtime-picker').title === 'Codex · GPT-5.4'")
        await self.wait("""q('#runtime-picker-menu').getAttribute('aria-busy') === 'true' &&
            q('#btn-send').disabled && [...q('#runtime-picker-models').children].every(button => button.disabled)""")
        self.api(path, "PATCH", {"driver": initial["driver"], "model": initial["model"]})
        label = "Agy · " + (initial["model"] or "CLI default")
        await self.wait(f"q('#btn-runtime-picker').title === {json.dumps(label)}")
        await self.cdp.eval_js("window.releaseRuntimeSave()")
        await self.wait(f"q('#runtime-picker-menu').checkVisibility() && q('#runtime-picker-menu').getAttribute('aria-busy') === 'false' && "
                        f"!q('#btn-send').disabled && q('#btn-runtime-picker').title === {json.dumps(label)}")
        await self.press("Escape", 27)
        await self.wait("!q('#runtime-picker-menu').checkVisibility()")

    async def assert_runtime_picker_bounds(self):
        await self.cdp.wait_for("""(() => {
            const trigger = document.querySelector('#btn-runtime-picker').getBoundingClientRect();
            const menu = document.querySelector('#runtime-picker-menu').getBoundingClientRect();
            const viewport = window.visualViewport;
            return menu.width > 0 && menu.height > 0 && menu.bottom < trigger.top &&
                menu.top > viewport.offsetTop && menu.bottom < viewport.offsetTop + viewport.height &&
                menu.left > viewport.offsetLeft && menu.right < viewport.offsetLeft + viewport.width;
        })()""")

    async def test_bilingual_slash_palette_and_literal_drafts(self):
        project = self.new_project("Commands")
        tid = project["coordinator"]["id"]
        (self.scan / "commands" / "notes.txt").write_text("File from the slash command.")
        await self.open(thread=tid)
        menu = "#composer-slash-menu"
        composer = "#composer-input"
        await self.fill(composer, "/")
        await self.visible(menu)
        for name in ("new", "file", "theme"):
            self.assertTrue(await self.cdp.eval_js(f"!!document.querySelector('#slash-option-{name}')"))
        await self.wait("q('#slash-option-new .slash-menu-description')?.textContent === 'Open the new worker form'")
        await self.open_terrace_settings()
        await self.click("#btn-lang")
        # Refocus before the queued close event so a late focus reset cannot hide the menu.
        await self.cdp.eval_js("""new Promise(resolve => {
            const dialog = document.querySelector('#modal-terrace-settings');
            dialog.addEventListener('close', () => resolve(true), {once: true});
            document.querySelector('#settings-close').click();
            document.querySelector('#composer-input').focus();
        })""")
        self.assertTrue(await self.cdp.eval_js("document.activeElement === document.querySelector('#composer-input')"))
        await self.wait("q('#slash-option-new .slash-menu-description')?.textContent === '打开新建工作线程表单'")

        await self.fill(composer, "/new Draft worker")
        await self.press("Enter", 13)
        await self.visible("#modal-thread")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#tf-title').value"), "Draft worker")
        await self.click("#modal-thread .modal-close")

        await self.fill(composer, "/file notes.txt")
        await self.press("Enter", 13)
        await self.wait("q('#modal-file-preview').checkVisibility() && q('#fp-body').textContent.includes('File from the slash command.')")
        await self.click("#modal-file-preview .modal-close")

        theme = await self.cdp.eval_js("document.documentElement.dataset.theme")
        await self.fill(composer, "/theme")
        await self.press("Enter", 13)
        await self.wait(f"document.documentElement.dataset.theme !== {json.dumps(theme)}")

        await self.fill(composer, "/tmp/path")
        await self.wait(f"!q('{menu}').checkVisibility() && val('{composer}') === '/tmp/path'")
        await self.fill(composer, "/file preserve this")
        await self.visible(menu)
        await self.press("Escape", 27)
        await self.wait(f"!q('{menu}').checkVisibility() && val('{composer}') === '/file preserve this'")
        await self.focus("#btn-project-switcher")
        await self.focus(composer)
        self.assertFalse(await self.cdp.eval_js(f"document.querySelector('{menu}').checkVisibility()"))
        self.assertEqual(self.api(f"/api/threads/{tid}")["messages"], [])

    async def test_desktop_usage_settings_and_slash(self):
        await self.check_usage_panel(1440, 900, mobile=False)

    async def test_mobile_usage_settings_and_slash(self):
        await self.check_usage_panel(390, 844, mobile=True)

    async def test_usage_efficiency_themes_and_window(self):
        project = self.new_project("Orchard")
        pid = project["project"]["id"]
        at = (datetime.now(timezone.utc) - timedelta(days=2)).isoformat().replace("+00:00", "Z")
        workers = [
            ("Survey", "resolved", "codex:standard", [("interrupted", 800, 200), ("done", 7200, 800)]),
            ("Inventory", "done", "claude:compact", [("done", 5500, 500)]),
            ("Mapping", "error", "claude:compact", [("error", 900, 100)]),
            ("Summary", "done", "pi:local", [("done", 3000, 1000)]),
        ]
        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            for i, (name, state, label, turns) in enumerate(workers):
                tid = f"thr_sample_{i}"
                db.execute(
                    "INSERT INTO threads(id,project_id,role,title,status,workdir,created_at,updated_at) "
                    "VALUES(?,?,'worker',?,?,?,?,?)", (tid, pid, name, state, str(self.scan), at, at),
                )
                for j, (status, inputs, outputs) in enumerate(turns):
                    db.execute(
                        "INSERT INTO messages(id,thread_id,role,author_label,status,usage_json,created_at) "
                        "VALUES(?,?,'assistant',?,?,?,?)",
                        (f"msg_sample_{i}_{j}", tid, label, status,
                         json.dumps({"input_tokens": inputs, "output_tokens": outputs}), at),
                    )
        await self.open(1200, 1000, thread=project["coordinator"]["id"])
        for theme, language, heading in (("light", "en", "Efficiency & Outcomes"), ("dark", "zh", "效能与产出")):
            await self.choose_theme(theme)
            await self.cdp.eval_js(f"window.TerraceI18n.setLang('{language}')")
            await self.open_terrace_settings("usage")
            await self.wait(f"q('#usage-efficiency-title')?.textContent === {json.dumps(heading)} && "
                            f"document.documentElement.dataset.theme === '{theme}' && "
                            "getComputedStyle(q('#modal-terrace-settings')).opacity === '1' && "
                            "getComputedStyle(q('.usage-card')).opacity === '1' && "
                            "q('#usage-ledger').getAttribute('aria-busy') === 'false'")
            await self.cdp.eval_js("document.querySelector('#usage-efficiency').scrollIntoView({block:'nearest'})")
            # Legacy Codex counters are cumulative: 1,000 then 8,000 means 7,000 new tokens.
            # Waste is 2,000 / 19,000 and completed workers used 18,000 across three workers.
            self.assertEqual(await self.cdp.eval_js("""Array.from(document.querySelectorAll('#usage-efficiency dd'),
                n => n.firstChild.textContent.trim())"""), ["75%", "10.5%", "6,000"])
            self.assertEqual(await self.cdp.eval_js("""Array.from(document.querySelectorAll('#usage-efficiency tbody tr'),
                r => Array.from(r.cells, c => c.textContent))"""), [
                ["Codex · standard", "50%", "4,000", "1,000"],
                ["Claude · compact", "50%", "3,500", "1,000"],
                ["Pi · local", "100%", "4,000", "0"],
            ])
            if capture := os.environ.get("TERRACE_CAPTURE_USAGE_DIR"):
                path = Path(capture)
                path.mkdir(parents=True, exist_ok=True)
                await self.wait("!q('#usage-quotas').textContent.includes(window.TerraceI18n.t('usage.checkingQuota'))")
                await self.cdp.eval_js("document.fonts.ready.then(() => true)")
                shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
                (path / f"usage-roi-{theme}.png").write_bytes(base64.b64decode(shot["data"]))
            await self.click("#settings-close")
            await self.wait("!q('#modal-terrace-settings').open")
        await self.open_terrace_settings("usage")
        await self.click("[data-usage-window=today]")
        await self.wait("q('[data-usage-window=today]').getAttribute('aria-pressed') === 'true' && "
                        "!q('#usage-efficiency table') && q('#usage-efficiency dd')?.textContent === '—'")

    async def test_usage_refresh_recovers_from_failed_initial_load(self):
        await self.open()
        await self.cdp.eval_js("""(() => {
            const fetchReal = window.fetch;
            window.fetch = (url, options) => {
                if (!url.includes('/api/usage?')) return fetchReal(url, options);
                window.fetch = fetchReal;
                return new Promise(resolve => {
                    window.failUsageLoad = () => resolve(new Response('{}', {status: 503}));
                });
            };
        })()""")
        await self.open_terrace_settings("usage")
        await self.wait("q('#usage-status').textContent === 'Loading usage…' && window.failUsageLoad")
        await self.wait("document.activeElement === q('#settings-tab-usage')")
        await self.visible("section[aria-labelledby=usage-quota-title] header #btn-usage-refresh")
        await self.cdp.eval_js("window.failUsageLoad()")
        await self.wait("q('#usage-status').textContent === 'Could not load usage.'")
        await self.press("Tab", 9, modifiers=8)
        await self.wait("document.activeElement === q('#settings-close')")
        await self.press("Tab", 9, modifiers=8)
        await self.wait("document.activeElement === q('[data-usage-window=all]')")
        await self.press("Tab", 9)
        await self.wait("document.activeElement === q('#settings-close')")
        await self.press("Tab", 9)
        await self.wait("document.activeElement === q('#settings-tab-usage')")
        await self.press("Tab", 9)
        await self.wait("document.activeElement === q('#btn-usage-refresh')")
        await self.press("Enter", 13)
        await self.wait("q('#usage-totals dd')?.textContent === '0' && q('#usage-status').textContent === ''")
        await self.wait("document.activeElement === q('#btn-usage-refresh')")

    async def check_usage_panel(self, width, height, *, mobile):
        project = self.new_project("Usage fixtures")
        tid = project["coordinator"]["id"]
        now = datetime.now(timezone.utc)
        with closing(sqlite3.connect(self.data / "projects.db")) as database, database:
            for i, (days, label, usage) in enumerate((
                (0, "codex:fixture-model", {"input_tokens": 17, "output_tokens": 6}),
                (3, "claude:fixture-model", {"input_tokens": 11, "cache_creation_tokens": 3, "cost_usd": 0.25}),
                (15, "pi:provider/model", {}),
                (40, "agy:fixture-model", {"input_tokens": 1}),
            )):
                database.execute(
                    "INSERT INTO messages(id, thread_id, role, author_label, usage_json, created_at) "
                    "VALUES (?, ?, 'assistant', ?, ?, ?)",
                    (f"usage-fixture-{i}", tid, label, json.dumps(usage),
                     (now - timedelta(days=days, minutes=1)).isoformat().replace("+00:00", "Z")),
                )
        sessions = self.root / "home" / ".codex" / "sessions" / "2026" / "01" / "02"
        sessions.mkdir(parents=True)
        (sessions / "rollout-test.jsonl").write_text(json.dumps({
            "type": "event_msg", "timestamp": now.isoformat(),
            "payload": {"type": "token_count", "rate_limits": {
                "primary": {
                    "used_percent": 37.5, "window_minutes": 300, "resets_at": int(now.timestamp()) + 4530,
                },
                "secondary": {
                    "used_percent": 77.0, "window_minutes": 10080, "resets_at": int(now.timestamp()) + 86400,
                },
            }},
        }) + "\n")
        claude = self.root / "home" / ".claude" / "projects" / "fixture"
        claude.mkdir(parents=True)
        (claude / "session.jsonl").write_text(json.dumps({
            "timestamp": (now - timedelta(hours=8)).isoformat(),
            "rate_limits": {"five_hour": {"used_percentage": 42}},
        }) + "\n")
        (self.root / "agy-quota.json").write_text(json.dumps({
            "status": "SUCCESS",
            "command": {
                "name": "usage",
                "data": {
                    "groups": [
                        {
                            "name": "Gemini Models",
                            "buckets": [
                                {
                                    "id": "gemini-weekly",
                                    "window": "weekly",
                                    "remaining_fraction": 0.74,
                                    "reset_time": (now + timedelta(days=5, hours=8, minutes=30)).isoformat().replace("+00:00", "Z"),
                                },
                                {
                                    "id": "gemini-5h",
                                    "window": "5h",
                                    "remaining_fraction": 0.35,
                                    "reset_time": (now + timedelta(hours=3)).isoformat().replace("+00:00", "Z"),
                                },
                            ],
                        },
                        {
                            "name": "Claude and GPT models",
                            "buckets": [
                                {
                                    "id": "3p-weekly",
                                    "window": "weekly",
                                    "remaining_fraction": 0,
                                    "reset_time": (now + timedelta(hours=21)).isoformat().replace("+00:00", "Z"),
                                },
                                {
                                    "id": "3p-daily",
                                    "window": "daily",
                                    "remaining_fraction": 1,
                                },
                                {
                                    "id": "3p-5h",
                                    "window": "5h",
                                    "disabled": True,
                                    "remaining_fraction": 1,
                                },
                            ],
                        },
                    ],
                },
            },
        }))

        primary = next(q for q in self.api("/api/usage")["quotas"] if q["driver"] == "codex")["meters"][0]
        self.assertEqual(
            {key: primary[key] for key in ("used_percent", "remaining_percent", "window_minutes")},
            {"used_percent": 37.5, "remaining_percent": 62.5, "window_minutes": 300},
        )
        self.assertEqual(datetime.fromisoformat(primary["resets_at"].replace("Z", "+00:00")).timestamp(),
                         int(now.timestamp()) + 4530)

        async def assert_no_overflow():
            self.assertEqual(await self.cdp.eval_js("""(() => {
                const nodes = [document.documentElement, ...document.querySelectorAll(
                  '.sidebar-footer, .usage-card, .usage-body, .usage-section-header, .usage-windows, '
                  + '.usage-quota, .usage-meter, .usage-meter-track, .usage-card dl'
                )];
                const overflow = Math.max(...nodes.map(n => n.scrollWidth - n.clientWidth));
                return { width: innerWidth, height: innerHeight, overflow };
            })()"""), {"width": width, "height": height, "overflow": 0})

        async def capture_usage(language):
            capture_dir = os.environ.get("TERRACE_CAPTURE_USAGE_DIR")
            if capture_dir:
                path = Path(capture_dir)
                path.mkdir(parents=True, exist_ok=True)
                await self.cdp.eval_js("document.querySelector('.usage-body').scrollTop = 0")
                shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
                (path / f"usage-{width}-{language}.png").write_bytes(base64.b64decode(shot["data"]))

        await self.open(width, height, mobile=mobile, thread=tid)
        if mobile:
            await self.click("#btn-toggle-sidebar", touch=True)
            await self.wait("q('#sidebar.open')?.getBoundingClientRect().left === 0")
        await self.open_terrace_settings("usage", touch=mobile)
        await self.visible("#modal-terrace-settings")
        await self.wait("document.activeElement === q('#settings-tab-usage')")
        await self.wait("q('#usage-totals dd')?.textContent === '2'")
        await self.wait("q('.usage-quota[data-driver=codex] progress')?.value === 37.5")
        await self.wait("q('.usage-quota[data-driver=claude] .usage-chip')?.textContent === 'Stale'")
        self.assertTrue(await self.cdp.eval_js("""(() => {
            const claude = document.querySelector('.usage-quota[data-driver=claude]');
            const pi = document.querySelector('.usage-quota[data-driver=pi]');
            return claude.querySelector('.usage-chip').textContent === 'Stale'
                && pi.querySelector('.usage-chip').textContent === 'Per provider'
                && !!document.querySelector('.usage-quota[data-driver=codex] time')
                && [...document.querySelectorAll('#usage-totals dd')].map(n => n.textContent).join('|')
                    === '2|28|6|0|3|0|100%|$0.25';
        })()"""))
        await assert_no_overflow()

        # Hold the first range request to inspect both the pending and failed states.
        await self.cdp.eval_js("""(() => {
            const fetchReal = window.fetch;
            window.fetch = (url, options) => {
                if (!url.includes('/api/usage?window=today&refresh_quota=0')) return fetchReal(url, options);
                window.fetch = fetchReal;
                return new Promise(resolve => {
                    window.failUsageRange = () => resolve(new Response('{}', {status: 503}));
                });
            };
        })()""")
        today = "[data-usage-window='today']"
        await self.focus(today)
        await self.wait("""(() => {
            const m = new DOMMatrix(getComputedStyle(q('#modal-terrace-settings')).transform);
            return Math.abs(m.a - 1) < 1e-6 && Math.abs(m.d - 1) < 1e-6 && Math.abs(m.e) < 1e-6 && Math.abs(m.f) < 1e-6;
        })()""")
        position = await self.cdp.eval_js("document.querySelector('.usage-windows').getBoundingClientRect().toJSON()")
        await self.press("Enter", 13)
        await self.wait("window.failUsageRange")
        await self.wait("""document.activeElement === q('[data-usage-window=today]')
            && q('#usage-totals').checkVisibility() && q('#usage-totals dd')?.textContent === '2'
            && q('#usage-quotas').checkVisibility() && q('#usage-ledger').getAttribute('aria-busy') === 'true'""")
        self.assertEqual(
            await self.cdp.eval_js("document.querySelector('.usage-windows').getBoundingClientRect().toJSON()"), position,
        )
        await self.cdp.eval_js("window.failUsageRange()")
        await self.wait("""q('#usage-ledger-status').textContent === 'Could not load usage.'
            && !q('#usage-ledger-status').classList.contains('sr-only')
            && q('[data-usage-window][aria-pressed=true]').dataset.usageWindow === '7d'
            && document.activeElement === q('[data-usage-window=today]')""")

        for name, turns in (("today", "1"), ("7d", "2"), ("30d", "3"), ("all", "4")):
            selector = f"[data-usage-window='{name}']"
            await self.click(selector, touch=mobile)
            await self.wait(f"q('#usage-totals dd')?.textContent === '{turns}'")
            await self.wait(f"document.activeElement === q({json.dumps(selector)})")
            self.assertEqual(await self.cdp.eval_js(
                "document.querySelector('[data-usage-window][aria-pressed=true]').dataset.usageWindow"
            ), name)
        await self.click("#btn-usage-refresh", touch=mobile)
        await self.wait("q('#btn-usage-refresh')?.getAttribute('aria-disabled') === 'false'")
        await self.wait("document.querySelectorAll('.usage-quota[data-driver=agy] progress').length === 4")
        self.assertEqual(await self.cdp.eval_js("""(() => {
            const agy = document.querySelector('.usage-quota[data-driver=agy]');
            const codex = document.querySelector('.usage-quota[data-driver=codex]');
            return {
                agyLabels: [...agy.querySelectorAll('.usage-meter-label')].map(n => n.textContent),
                agyValues: [...agy.querySelectorAll('progress')].map(n => Math.round(n.value)),
                agyPaces: [...agy.querySelectorAll('.usage-meter-pace')].map(n => n.textContent),
                missingReset: !!agy.querySelector('.usage-meter:last-child time, .usage-meter:last-child .usage-cycle-tick'),
                warmCount: agy.querySelectorAll('.usage-meter-warm').length,
                dangerCount: agy.querySelectorAll('.usage-meter-danger').length,
                codexLabels: [...codex.querySelectorAll('.usage-meter-label')].map(n => n.textContent),
                hasRawMinutes: document.querySelector('#usage-quotas').innerText.includes('10,080'),
            };
        })()"""), {
            "agyLabels": ["Gemini · 7d window", "Gemini · 5h window", "Claude & GPT · 7d window", "Claude & GPT · 1d window"],
            "agyValues": [26, 65, 100, 0],
            "agyPaces": ["On pace", "Ahead of pace", "Ahead of pace"],
            "missingReset": False,
            "warmCount": 1,
            "dangerCount": 1,
            "codexLabels": ["5h window", "7d window"],
            "hasRawMinutes": False,
        })
        self.assertTrue(await self.cdp.eval_js("""(() => {
            const meter = document.querySelector('.usage-quota[data-driver=codex] .usage-meter');
            const bar = meter.querySelector('progress');
            const tick = meter.querySelector('.usage-cycle-tick');
            const time = meter.querySelector('time');
            const offset = (tick.getBoundingClientRect().left + tick.offsetWidth / 2 - bar.getBoundingClientRect().left)
                / bar.getBoundingClientRect().width;
            return offset > .74 && offset < .78 && tick.title.startsWith('Cycle elapsed ')
                && bar.getAttribute('aria-valuetext') === '37.5% used'
                && meter.querySelector('.usage-meter-remaining').textContent === '62.5% remaining'
                && meter.querySelector('.usage-meter-pace').textContent === 'Under pace'
                && meter.querySelector('.usage-meter-reset span').textContent.startsWith('Resets in 1h')
                && Number.isFinite(Date.parse(time.dateTime)) && time.title.length > time.textContent.length;
        })()"""))
        await capture_usage("en")
        await self.click("details:has(#usage-by-model) summary", touch=mobile)
        await self.click("details:has(#usage-by-project) summary", touch=mobile)
        self.assertIn("fixture-model", await self.cdp.eval_js("document.querySelector('#usage-by-model').innerText"))
        self.assertIn("Usage fixtures", await self.cdp.eval_js("document.querySelector('#usage-by-project').innerText"))
        await assert_no_overflow()

        # Verify both Light and Dark themes render Usage cleanly with zero overflow.
        light_bg = await self.cdp.eval_js("getComputedStyle(document.querySelector('.usage-quota')).backgroundColor")
        await self.cdp.eval_js("document.documentElement.dataset.theme = 'dark'")
        await self.wait("document.documentElement.dataset.theme === 'dark'")
        dark_bg = await self.cdp.eval_js("getComputedStyle(document.querySelector('.usage-quota')).backgroundColor")
        self.assertNotEqual(light_bg, dark_bg)
        await assert_no_overflow()
        await self.cdp.eval_js("document.documentElement.dataset.theme = 'light'")
        await self.wait("document.documentElement.dataset.theme === 'light'")

        await self.click("#settings-close", touch=mobile)
        focus = "#btn-toggle-sidebar" if mobile else "#btn-terrace-settings"
        await self.wait(f"document.activeElement === q('{focus}')")
        if mobile:
            await self.open_phone_sidebar()
        await self.toggle_language(touch=mobile)
        if mobile:
            await self.click("#btn-close-sidebar", touch=True)
        await self.fill("#composer-input", "/usage")
        await self.visible("#slash-option-usage")
        await self.press("Enter", 13)
        await self.visible("#modal-terrace-settings")
        await self.wait("document.activeElement === q('#settings-tab-usage')")
        await self.wait("q('#usage-title').textContent === '用量' && q('#usage-totals dd')?.textContent === '4'")
        await self.wait("q('.usage-quota[data-driver=pi] .usage-chip')?.textContent === '按服务商计费'")
        self.assertEqual(await self.cdp.eval_js("""(() => {
            const agy = document.querySelector('.usage-quota[data-driver=agy]');
            const codex = document.querySelector('.usage-quota[data-driver=codex]');
            return {
                agyLabels: [...agy.querySelectorAll('.usage-meter-label')].map(n => n.textContent),
                codexLabels: [...codex.querySelectorAll('.usage-meter-label')].map(n => n.textContent),
                hasRawMinutes: document.querySelector('#usage-quotas').innerText.includes('10,080'),
            };
        })()"""), {
            "agyLabels": ["Gemini · 7 天周期", "Gemini · 5 小时周期", "Claude & GPT · 7 天周期", "Claude & GPT · 1 天周期"],
            "codexLabels": ["5 小时周期", "7 天周期"],
            "hasRawMinutes": False,
        })
        self.assertTrue(await self.cdp.eval_js("""(() => {
            const meter = document.querySelector('.usage-quota[data-driver=codex] .usage-meter');
            return meter.querySelector('.usage-meter-remaining').textContent === '剩余 62.5%'
                && meter.querySelector('.usage-meter-pace').textContent === '时间靠前'
                && meter.querySelector('.usage-cycle-tick').title.startsWith('周期已过 ')
                && meter.querySelector('.usage-meter-reset span').textContent.endsWith('分后重置');
        })()"""))
        await capture_usage("zh")
        await self.press("k", 75, modifiers=2)
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#modal-quickjump').checkVisibility()"))
        await assert_no_overflow()
        await self.press("Escape", 27)
        await self.wait("!q('#modal-terrace-settings').checkVisibility() && document.activeElement === q('#composer-input')")
        self.assertEqual(len(self.api(f"/api/threads/{tid}")["messages"]), 4)

    async def test_desktop_theme_color_before_app_load(self):
        await self.check_theme_color_before_app_load(1440, 900)

    async def test_mobile_theme_color_before_app_load_and_dark_runtime_picker(self):
        await self.check_theme_color_before_app_load(390, 844, mobile=True)

    async def check_theme_color_before_app_load(self, width, height, *, mobile=False):
        tid = self.new_project("Theme colors")["coordinator"]["id"]
        await self.cdp.send("Emulation.setEmulatedMedia", {
            "features": [{"name": "prefers-color-scheme", "value": "light"}],
        })
        await self.cdp.send("Emulation.setSafeAreaInsetsOverride", {"insets": {"top": 47, "bottom": 34}})
        # Read the head at the stylesheet checkpoint, before the scripts at the end of body.
        await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": """(() => {
            const observer = new MutationObserver(() => {
                if (!document.head?.querySelector('link[rel=stylesheet]')) return;
                window.themeAtStylesheet = [document.documentElement.dataset.theme,
                    document.getElementById('meta-theme-color').content];
                observer.disconnect();
            });
            observer.observe(document, {childList: true, subtree: true});
        })()"""})
        await self.open(width, height, mobile=mobile, thread=tid)
        await self.assert_swipe_layout(width, height)

        async def assert_theme(theme, color):
            rgb = "rgb(" + ", ".join(str(int(color[i:i + 2], 16)) for i in (1, 3, 5)) + ")"
            self.assertEqual(await self.cdp.eval_js("""(() => {
                const root = document.documentElement;
                return [root.dataset.theme, document.getElementById('meta-theme-color').content,
                    ...[root, document.body, document.querySelector('.chat-header')]
                        .map(el => getComputedStyle(el).backgroundColor)];
            })()"""), [theme, color, rgb, rgb, rgb])
            if mobile:
                await self.assert_safe_area_control("#btn-toggle-sidebar")
                send_bottom = await self.cdp.eval_js("document.querySelector('#btn-send').getBoundingClientRect().bottom")
                self.assertLessEqual(send_bottom, height - 34)

        async def pick_theme(pref):
            if mobile:
                await self.open_phone_sidebar()
                await self.assert_safe_area_control("#btn-theme")
            await self.choose_theme(pref, touch=mobile)
            if mobile:
                await self.click("#btn-close-sidebar", touch=True)

        await assert_theme("light", "#ffffff")
        await pick_theme("dark")
        await assert_theme("dark", "#191919")
        await self.cdp.reload()
        await self.visible("#composer-wrap")
        self.assertEqual(await self.cdp.eval_js("window.themeAtStylesheet"), ["dark", "#191919"])
        await assert_theme("dark", "#191919")
        self.assertFalse(await self.cdp.eval_js("""!!document.querySelector(
            'meta[name=apple-mobile-web-app-status-bar-style]')"""))
        if mobile:
            await self.click("#btn-header-more", touch=True)
            await self.visible("#btn-open-diff")
            await self.click("#btn-open-diff", touch=True)
            await self.visible("#modal-diff")
            await self.assert_safe_area_control("#modal-diff .modal-close")
            await self.click("#modal-diff .modal-close", touch=True)
            await self.wait("!q('#modal-diff').checkVisibility()")
            await self.click("#btn-runtime-picker", touch=True)
            await self.assert_runtime_picker_bounds()
            overflow = await self.cdp.eval_js("""['#btn-runtime-picker', '#runtime-picker-menu'].map(s => {
                const el = document.querySelector(s);
                return el.scrollWidth - el.clientWidth;
            })""")
            self.assertEqual(overflow, [0, 0])
            await self.assert_swipe_layout(width, height)
            await self.press("Escape", 27)
        else:
            await self.open_project_page_popup()
            await self.assert_safe_area_control("#btn-close-project-page")
            await self.assert_safe_area_control(".project-page-tab.active")
            await self.close_project_page_popup()
        await pick_theme("light")
        await assert_theme("light", "#ffffff")
        await self.cdp.send("Emulation.setEmulatedMedia", {
            "features": [{"name": "prefers-color-scheme", "value": "dark"}],
        })
        await self.cdp.reload()
        self.assertEqual(await self.cdp.eval_js("window.themeAtStylesheet"), ["light", "#ffffff"])
        await self.cdp.eval_js("localStorage.removeItem('terrace_theme')")
        await self.cdp.reload()
        self.assertEqual(await self.cdp.eval_js("window.themeAtStylesheet"), ["dark", "#191919"])
        await assert_theme("dark", "#191919")

    async def assert_safe_area_control(self, selector):
        top = await self.cdp.eval_js(f"document.querySelector({json.dumps(selector)}).getBoundingClientRect().top")
        self.assertGreaterEqual(top, 47, selector)

    async def test_desktop_reset_session_confirmation(self):
        await self.verify_reset_session_confirmation(1440, 900)

    async def test_mobile_reset_session_confirmation(self):
        await self.verify_reset_session_confirmation(390, 844, mobile=True)

    async def verify_reset_session_confirmation(self, width, height, *, mobile=False):
        (self.root / "reply.md").write_text("Fixture reply recorded.")
        (self.root / "release").touch()
        project = self.new_project("Reset confirmation fixture")
        pid, cid = project["project"]["id"], project["coordinator"]["id"]
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Worker to reset", "workspace_mode": "shared", "auto_start": False,
        })["thread"]
        wid = worker["id"]

        # Run one real turn on Coordinator (with literal manual text "Approval approved.") and one on Worker
        # so both threads have an active remote_session_id AND we confirm hand-typed text stays visible.
        self.api(f"/api/threads/{cid}/messages", "POST", {"content": "Approval approved."})
        self.api(f"/api/threads/{wid}/messages", "POST", {"content": "Worker turn before reset"})
        await self.open(width, height, mobile=mobile, thread=cid)
        await self.wait("q('#messages-container').textContent.includes('Fixture reply recorded.')")
        self.assertTrue(await self.cdp.eval_js(
            "[...document.querySelectorAll('#messages-container .msg-wrap.role-user .msg-bubble')]"
            ".some(el => el.textContent.trim() === 'Approval approved.')"
        ), "Hand-typed user message 'Approval approved.' without hidden_context must stay visible")
        self.assertEqual(self.api(f"/api/threads/{cid}")["thread"]["remote_session_id"], "chrome-fixture")

        await self.cdp.eval_js("""(() => {
          const origFetch = window.fetch.bind(window);
          window.__resetCalls = [];
          window.fetch = async (url, opts) => {
            if (String(url).includes('/reset') && (opts?.method || 'GET').toUpperCase() === 'POST') {
              window.__resetCalls.push(String(url));
            }
            return origFetch(url, opts);
          };
        })()""")

        async def check_no_overflow():
            diffs = await self.cdp.eval_js("""[
              document.documentElement,
              document.querySelector('#modal-reset-session .modal-card'),
            ].map(el => el.scrollWidth - el.clientWidth)""")
            self.assertEqual(diffs, [0, 0], f"Horizontal overflow in reset modal: {diffs}")

        # 1. Trigger via ⋯ overflow menu -> menu closes, modal opens; Cancel sends 0 reset requests.
        await self.click("#btn-header-more", touch=mobile)
        await self.wait("q('#header-actions-menu.open')?.checkVisibility() && q('#btn-reset-session').checkVisibility()")
        await self.click("#btn-reset-session", touch=mobile)
        await self.wait(
            "q('#modal-reset-session').checkVisibility()"
            " && !q('#header-actions-menu').classList.contains('open')"
            " && q('#reset-session-title').textContent.trim() === 'Reset session?'"
            " && q('#reset-session-thread').textContent.includes('Coordinator')"
        )
        await check_no_overflow()
        await self.click("#btn-reset-session-cancel", touch=mobile)
        await self.wait("!q('#modal-reset-session').checkVisibility()")
        self.assertEqual(await self.cdp.eval_js("window.__resetCalls.length"), 0)

        # 2. Escape cancels with 0 reset requests.
        await self.click("#btn-header-more", touch=mobile)
        await self.wait("q('#btn-reset-session').checkVisibility()")
        await self.click("#btn-reset-session", touch=mobile)
        await self.visible("#modal-reset-session")
        await self.press("Escape", 27)
        await self.wait("!q('#modal-reset-session').checkVisibility()")
        self.assertEqual(await self.cdp.eval_js("window.__resetCalls.length"), 0)

        # 3. Backdrop click cancels with 0 reset requests.
        await self.click("#btn-header-more", touch=mobile)
        await self.wait("q('#btn-reset-session').checkVisibility()")
        await self.click("#btn-reset-session", touch=mobile)
        await self.visible("#modal-reset-session")
        await self.cdp.eval_js("document.querySelector('#modal-reset-session').dispatchEvent(new MouseEvent('click', {bubbles: true}))")
        await self.wait("!q('#modal-reset-session').checkVisibility()")
        self.assertEqual(await self.cdp.eval_js("window.__resetCalls.length"), 0)
        self.assertEqual(self.api(f"/api/threads/{cid}")["thread"]["remote_session_id"], "chrome-fixture")

        # 4. Trigger via /reset slash command -> opens confirmation modal, verify ZH localization, then confirm!
        await self.fill("#composer-input", "/reset")
        await self.visible("#slash-option-reset")
        await self.click("#slash-option-reset", touch=mobile)
        await self.visible("#modal-reset-session")
        await self.cdp.eval_js("window.TerraceI18n.setLang('zh')")
        await self.wait(
            "q('#reset-session-title').textContent.trim() === '重置会话上下文？'"
            " && q('#btn-reset-session-confirm').textContent.trim() === '重置会话'"
            " && q('#reset-session-desc').textContent.includes('保留')"
        )
        await check_no_overflow()
        await self.click("#btn-reset-session-confirm", touch=mobile)
        await self.wait(
            "!q('#modal-reset-session').checkVisibility()"
            " && q('#toast-container').textContent.includes('CLI 会话已重置')"
        )
        self.assertEqual(await self.cdp.eval_js("window.__resetCalls"), [f"/api/threads/{cid}/reset"])
        self.assertEqual(self.api(f"/api/threads/{cid}")["thread"]["remote_session_id"], "")
        self.assertTrue(await self.cdp.eval_js("document.querySelector('#messages-container').textContent.includes('Fixture reply recorded.')"))

        # 5. Desktop split view: Worker pane ⋯ menu -> Reset modal shows Worker title; confirm resets worker session.
        if width >= 1024:
            await self.cdp.eval_js("window.TerraceI18n.setLang('en')")
            await self.click(f'#worker-list [data-thread-id="{wid}"]')
            await self.wait("q('#worker-active-thread-title').textContent === 'Worker to reset'")
            await self.wait("q('#worker-messages-container').textContent.includes('Fixture reply recorded.')")
            self.assertEqual(self.api(f"/api/threads/{wid}")["thread"]["remote_session_id"], "chrome-fixture")
            await self.click("#worker-btn-header-more")
            await self.wait("q('#worker-header-actions-menu.open')?.checkVisibility() && q('#worker-btn-reset-session').checkVisibility()")
            await self.click("#worker-btn-reset-session")
            await self.wait(
                "q('#modal-reset-session').checkVisibility()"
                " && !q('#worker-header-actions-menu').classList.contains('open')"
                " && q('#reset-session-thread').textContent.includes('Worker to reset')"
            )
            await self.click("#modal-reset-session .modal-close")
            await self.wait("!q('#modal-reset-session').checkVisibility()")
            self.assertEqual(await self.cdp.eval_js("window.__resetCalls.length"), 1)
            await self.fill("#worker-composer-input", "/reset")
            await self.visible("#worker-slash-option-reset")
            await self.click("#worker-slash-option-reset")
            await self.visible("#modal-reset-session")
            await self.click("#btn-reset-session-confirm")
            await self.wait("!q('#modal-reset-session').checkVisibility()")
            self.assertEqual(await self.cdp.eval_js("window.__resetCalls"), [f"/api/threads/{cid}/reset", f"/api/threads/{wid}/reset"])
            self.assertEqual(self.api(f"/api/threads/{wid}")["thread"]["remote_session_id"], "")

    async def test_desktop_effort_context_ring_steer_and_worker_git_bar(self):
        await self.verify_effort_context_ring_steer_and_git_bar(1440, 900)

    async def test_mobile_effort_context_ring_steer_and_worker_git_bar(self):
        await self.verify_effort_context_ring_steer_and_git_bar(390, 844, mobile=True)

    async def verify_effort_context_ring_steer_and_git_bar(self, width, height, *, mobile=False):
        # Enable pi alongside agy so we can verify effort pill hides cleanly for unsupported drivers.
        fake_pi = self.root / "missing-pi"
        fake_pi.write_text("#!/bin/sh\nexit 0\n")
        fake_pi.chmod(0o700)

        cfg = self.api("/api/config")
        self.assertIn("high", cfg["efforts"]["agy"])
        self.assertIn("high", cfg["efforts"]["codex"])
        self.assertIn("max", cfg["efforts"]["codex"])
        self.assertIn("max", cfg["efforts"]["claude"])
        self.assertIn("high", cfg["efforts"]["pi"])

        self.api("/api/fs/workspaces", "POST", {"path": "effort-git-bar", "init_git": True})
        repo_ws = self.scan / "effort-git-bar"
        self.git(repo_ws, "config", "user.name", "Terrace Fixture")
        self.git(repo_ws, "config", "user.email", "fixture@example.invalid")
        (repo_ws / "base.txt").write_text("initial base\n")
        self.git(repo_ws, "add", "base.txt")
        self.git(repo_ws, "commit", "-qm", "Initial base commit")
        project = self.api("/api/projects", "POST", {
            "name": "Effort & Git Bar",
            "workspace_path": str(repo_ws),
            "coordinator_driver": "agy",
            "coordinator_model": "",
            "worker_driver": "agy",
            "worker_model": "",
        })
        pid, cid = project["project"]["id"], project["coordinator"]["id"]
        wt_worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Worktree Worker", "workspace_mode": "worktree", "auto_start": False,
        })["thread"]
        wid = wt_worker["id"]
        shared_worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Shared Worker", "workspace_mode": "shared", "auto_start": False,
        })["thread"]
        sid = shared_worker["id"]

        # Create real file changes in the isolated worktree and shared repo.
        wt_dir = Path(wt_worker["workdir"])
        (wt_dir / "base.txt").write_text("updated line one\nupdated line two\n")
        (wt_dir / "feature.txt").write_text("alpha\nbeta\ngamma\n")

        shared_dir = Path(project["project"]["workspace_path"])
        (shared_dir / "base.txt").write_text("shared line one\nshared line two\n")
        (shared_dir / "shared_change.txt").write_text("shared delta\n")

        await self.open(width, height, mobile=mobile, thread=cid)
        await self.assert_swipe_layout(width, height)

        # 1. Integrated Effort section inside Harness/Model picker: no standalone effort pill exists.
        self.assertFalse(await self.cdp.eval_js(
            "Boolean(document.querySelector('#btn-effort-picker, #effort-picker-menu, .effort-picker-trigger, .effort-picker-menu'))"
        ))
        # Default effort omits any redundant "Default" suffix on the runtime trigger pill.
        await self.wait("q('#btn-runtime-picker').dataset.effort === '' && !q('#btn-runtime-picker .runtime-picker-effort-badge').checkVisibility()")
        await self.click("#btn-runtime-picker", touch=mobile)
        await self.visible("#runtime-picker-menu")
        await self.visible("#runtime-picker-effort")
        await self.click('#runtime-picker-effort-group [data-effort="medium"]', touch=mobile)
        await self.wait("q('#runtime-picker-menu').checkVisibility() && "
                        "q('#runtime-picker-effort-group [data-effort=\"medium\"]').getAttribute('aria-checked') === 'true' && "
                        "q('#btn-runtime-picker').dataset.effort === 'medium'")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#btn-runtime-picker .runtime-picker-effort-value').textContent"), "Medium")
        self.assertEqual(self.api(f"/api/threads/{cid}")["thread"]["effort"], "medium")
        await self.press("Escape", 27)
        await self.wait("!q('#runtime-picker-menu').checkVisibility()")
        await self.cdp.reload()
        await self.wait("q('#conn-dot.ok') && q('#btn-runtime-picker').dataset.effort === 'medium'")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#btn-runtime-picker .runtime-picker-effort-value').textContent"), "Medium")

        # 2. Running Steer placeholder + real --effort forwarding + SVG Context Ring update.
        (self.root / "record-argv").touch()
        (self.root / "usage.json").write_text(json.dumps({
            "input_tokens": 40000, "cache_read_tokens": 2000, "output_tokens": 300,
            "context_tokens": 42000, "context_window": 200000,
        }))
        self.set_reply("Context ring verified.", hold=True)
        await self.fill("#composer-input", "Measure context")
        await self.click("#btn-send", touch=mobile)
        await self.wait("q('#composer-input').getAttribute('data-placeholder') === 'Steer this thread…' && q('#composer-input').getAttribute('aria-label') === 'Steer this thread…'")
        if mobile:
            await self.open_phone_sidebar()
        await self.toggle_language(touch=mobile)
        if mobile:
            await self.click("#btn-close-sidebar", touch=True)
        await self.wait("q('#composer-input').getAttribute('data-placeholder') === '引导当前线程…' && q('#composer-input').getAttribute('aria-label') === '引导当前线程…'")
        if mobile:
            await self.open_phone_sidebar()
        await self.toggle_language(touch=mobile)
        if mobile:
            await self.click("#btn-close-sidebar", touch=True)
        await self.wait("q('#composer-input').getAttribute('data-placeholder') === 'Steer this thread…' && q('#composer-input').getAttribute('aria-label') === 'Steer this thread…'")

        (self.root / "release").touch()
        await self.wait("q('#messages-container').textContent.includes('Context ring verified.')")
        await self.wait("q('#composer-context-ring').dataset.pct === '21'")
        argv = json.loads((self.root / "last-argv.json").read_text())
        self.assertIn("--effort", argv)
        self.assertEqual(argv[argv.index("--effort") + 1], "medium")

        ring_info = await self.cdp.eval_js("""(() => {
            const ring = document.querySelector('#composer-context-ring');
            const svg = ring.querySelector('svg');
            const arc = ring.querySelector('.context-ring-arc');
            return {
                width: Number(svg.getAttribute('width')),
                height: Number(svg.getAttribute('height')),
                tier: ring.dataset.tier,
                pct: ring.dataset.pct,
                title: ring.title,
                offset: parseFloat(arc.getAttribute('stroke-dashoffset')),
                dash: parseFloat(arc.getAttribute('stroke-dasharray')),
            };
        })()""")
        self.assertEqual((ring_info["width"], ring_info["height"]), (16, 16))
        self.assertEqual(ring_info["tier"], "normal")
        self.assertEqual(ring_info["title"], "Context: 42k / 200k (21%)")
        self.assertLess(ring_info["offset"], ring_info["dash"])

        # Recommend and critical share the danger tier but have distinct guidance.
        for tokens_used, want_pct, want_tier, level in [
            (120000, "60", "warn", "warn"),
            (150000, "75", "danger", "recommend"),
            (190000, "95", "danger", "critical"),
        ]:
            (self.root / "usage.json").write_text(json.dumps({
                "input_tokens": tokens_used, "output_tokens": 100,
                "context_tokens": tokens_used, "context_window": 200000,
            }))
            self.set_reply(f"Pressure {level} done.", hold=False)
            await self.fill("#composer-input", f"Check {level}")
            await self.click("#btn-send", touch=mobile)
            await self.wait(f"q('#composer-context-ring').dataset.tier === '{want_tier}' && "
                            f"q('#composer-context-ring').dataset.pct === '{want_pct}' && "
                            f"q('#composer-context-ring').title.endsWith(window.TerraceI18n.t('composer.pressure.{level}'))")

        # Switching to Pi keeps the Effort section available inside the runtime menu because Pi supports --thinking levels.
        self.api(f"/api/threads/{cid}", "PATCH", {"driver": "pi", "model": ""})
        await self.wait("q('#btn-runtime-picker').dataset.driver === 'pi'")
        await self.click("#btn-runtime-picker", touch=mobile)
        await self.visible("#runtime-picker-effort")
        await self.press("Escape", 27)
        await self.wait("!q('#runtime-picker-menu').checkVisibility()")
        self.api(f"/api/threads/{cid}", "PATCH", {"driver": "agy", "model": ""})
        await self.wait("q('#btn-runtime-picker').dataset.driver === 'agy'")

        # 3. Worker bottom-anchored Git branch & +N -M bar (worktree worker) opens #modal-diff cleanly.
        if mobile:
            await self.open_phone_sidebar()
        await self.click(f'#worker-list [data-thread-id="{wid}"]', touch=mobile)
        await self.visible("#worker-git-bar")
        await self.wait(f"q('#worker-git-bar-branch-name').textContent === {json.dumps(wt_worker['branch_name'])}")
        await self.wait("q('#worker-git-bar-add').textContent.startsWith('+') && q('#worker-git-bar-del').textContent.startsWith('-')")
        await self.visible("#worker-git-bar-menu-wrap")
        await self.assert_swipe_layout(width, height)

        # Clicking the +N -M pill opens #modal-diff directly to the worker branch.
        await self.click("#worker-git-bar-stat", touch=mobile)
        await self.wait(f"q('#modal-diff').checkVisibility() && q('#diff-branch-label').textContent.includes({json.dumps(wt_worker['branch_name'])})")
        await self.click("#modal-diff .modal-close", touch=mobile)
        await self.wait("!q('#modal-diff').checkVisibility()")

        # Dismiss button hides the bar for that thread until changes refresh after a turn.
        await self.click("#worker-git-bar-dismiss", touch=mobile)
        await self.wait("!q('#worker-git-bar').checkVisibility()")

        # Run a worker turn -> completion auto-refreshes diff-stat and brings back the bar.
        self.set_reply("Worker edited files.", hold=False)
        worker_input = "#composer-input" if mobile else "#worker-composer-input"
        worker_send = "#btn-send" if mobile else "#worker-btn-send"
        await self.fill(worker_input, "Update branch")
        await self.click(worker_send, touch=mobile)
        await self.visible("#worker-git-bar")

        # 4. Shared-workspace worker also shows Git bar with Diff button (and hides Commit & Land dropdown).
        if mobile:
            await self.open_phone_sidebar()
        await self.click(f'#worker-list [data-thread-id="{sid}"]', touch=mobile)
        await self.visible("#worker-git-bar")
        await self.wait("q('#worker-git-bar-branch-name').textContent.length > 0 && !q('#worker-git-bar-menu-wrap').checkVisibility()")
        await self.visible("#worker-git-bar-diff")
        await self.assert_swipe_layout(width, height)
        await self.click("#worker-git-bar-diff", touch=mobile)
        await self.wait("q('#modal-diff').checkVisibility() && q('#diff-viewer').textContent.includes('shared_change.txt')")
        await self.click("#modal-diff .modal-close", touch=mobile)
        await self.wait("!q('#modal-diff').checkVisibility()")
        await self.assert_swipe_layout(width, height)

    async def test_desktop_codex_and_claude_effort_picker(self):
        await self.verify_codex_and_claude_effort_picker(1440, 900)

    async def test_mobile_codex_and_claude_effort_picker(self):
        await self.verify_codex_and_claude_effort_picker(390, 844, mobile=True)

    def write_fake_codex_app_server(
        self,
        *,
        thread_id: str,
        turn_id: str,
        default_reply: str,
        input_tokens: int,
        output_tokens: int,
        support_hold: bool = False,
    ):
        fake_codex = self.root / "missing-codex"
        hold_block = (
            "        if (root / 'hold-codex').exists():\n"
            "            deadline = time.monotonic() + 20\n"
            "            while not (root / 'release-codex').exists():\n"
            "                if time.monotonic() > deadline:\n"
            "                    raise SystemExit('codex fixture timed out')\n"
            "                time.sleep(0.02)\n"
            if support_hold else ""
        )
        fake_codex.write_text(
            "#!/usr/bin/env python3\n"
            "import json, sys, time\n"
            "from pathlib import Path\n"
            "if sys.argv[1:] == ['--version']:\n"
            "    print('codex-cli 0.172.0')\n"
            "    raise SystemExit(0)\n"
            "root = Path(__file__).resolve().parent\n"
            "(root / 'last-codex-argv.json').write_text(json.dumps(sys.argv[1:]))\n"
            "if sys.argv[1:3] != ['app-server', '--stdio']:\n"
            "    raise SystemExit(f'unexpected codex argv: {sys.argv[1:]!r}')\n"
            "def send(obj):\n"
            "    print(json.dumps(obj), flush=True)\n"
            f"thread_id = {thread_id!r}\n"
            f"turn_id = {turn_id!r}\n"
            "recorded = {'argv': sys.argv[1:], 'thread': None, 'turn': None}\n"
            "for raw in sys.stdin:\n"
            "    line = raw.strip()\n"
            "    if not line:\n"
            "        continue\n"
            "    msg = json.loads(line)\n"
            "    method = msg.get('method', '')\n"
            "    req_id = msg.get('id')\n"
            "    params = msg.get('params') or {}\n"
            "    if method == 'initialize':\n"
            "        send({'id': req_id, 'result': {'userAgent': 'codex-e2e-fixture'}})\n"
            "    elif method == 'initialized':\n"
            "        continue\n"
            "    elif method in ('thread/start', 'thread/resume'):\n"
            "        if method == 'thread/resume' and params.get('threadId'):\n"
            "            thread_id = params['threadId']\n"
            "        recorded['thread'] = {'method': method, 'params': params}\n"
            "        (root / 'last-codex-rpc.json').write_text(json.dumps(recorded))\n"
            "        send({'id': req_id, 'result': {'thread': {'id': thread_id}}})\n"
            "    elif method == 'turn/start':\n"
            "        if params.get('threadId'):\n"
            "            thread_id = params['threadId']\n"
            "        recorded['turn'] = {'method': method, 'params': params}\n"
            "        (root / 'last-codex-rpc.json').write_text(json.dumps(recorded))\n"
            "        send({'id': req_id, 'result': {'turn': {'id': turn_id, 'status': 'inProgress', 'items': []}}})\n"
            "        send({'method': 'turn/started', 'params': {'threadId': thread_id, 'turn': {'id': turn_id, 'status': 'inProgress', 'items': []}}})\n"
            + hold_block +
            f"        reply = (root / 'codex-reply.txt').read_text() if (root / 'codex-reply.txt').exists() else {default_reply!r}\n"
            "        send({'method': 'item/started', 'params': {'threadId': thread_id, 'turnId': turn_id, 'item': {'id': 'msg-1', 'type': 'agentMessage', 'phase': 'final_answer', 'text': ''}}})\n"
            "        send({'method': 'item/agentMessage/delta', 'params': {'threadId': thread_id, 'turnId': turn_id, 'itemId': 'msg-1', 'delta': reply}})\n"
            "        send({'method': 'item/completed', 'params': {'threadId': thread_id, 'turnId': turn_id, 'item': {'id': 'msg-1', 'type': 'agentMessage', 'phase': 'final_answer', 'text': reply}}})\n"
            f"        usage = {{'inputTokens': {input_tokens}, 'outputTokens': {output_tokens}, 'totalTokens': {input_tokens + output_tokens}}}\n"
            "        send({'method': 'thread/tokenUsage/updated', 'params': {'threadId': thread_id, 'turnId': turn_id, 'tokenUsage': {'total': usage, 'last': usage}}})\n"
            "        send({'method': 'turn/completed', 'params': {'threadId': thread_id, 'turn': {'id': turn_id, 'status': 'completed', 'items': []}}})\n"
            "    elif method == 'turn/interrupt':\n"
            "        if req_id is not None:\n"
            "            send({'id': req_id, 'result': {}})\n"
            "        send({'method': 'turn/completed', 'params': {'threadId': thread_id, 'turn': {'id': turn_id, 'status': 'interrupted', 'items': []}}})\n"
            "    elif req_id is not None:\n"
            "        send({'id': req_id, 'result': {}})\n"
        )
        fake_codex.chmod(0o700)
        return fake_codex

    async def verify_codex_and_claude_effort_picker(self, width, height, *, mobile=False):
        self.write_fake_codex_app_server(
            thread_id="cdx-e2e-1",
            turn_id="turn-e2e-1",
            default_reply="Codex effort verified.",
            input_tokens=1200,
            output_tokens=40,
            support_hold=True,
        )

        fake_claude = self.root / "missing-claude"
        fake_claude.write_text(
            "#!/usr/bin/env python3\n"
            "import json, sys, time\n"
            "from pathlib import Path\n"
            "if sys.argv[1:] == ['--version']:\n"
            "    print('2.1.12 (Claude Code)')\n"
            "    raise SystemExit(0)\n"
            "root = Path(__file__).resolve().parent\n"
            "(root / 'last-claude-argv.json').write_text(json.dumps(sys.argv[1:]))\n"
            "if (root / 'hold-claude').exists():\n"
            "    deadline = time.monotonic() + 20\n"
            "    while not (root / 'release-claude').exists():\n"
            "        if time.monotonic() > deadline:\n"
            "            raise SystemExit('claude fixture timed out')\n"
            "        time.sleep(0.02)\n"
            "reply = (root / 'claude-reply.txt').read_text() if (root / 'claude-reply.txt').exists() else 'Claude effort verified.'\n"
            "print(json.dumps({'type': 'system', 'subtype': 'init', 'session_id': 'cld-e2e-1'}), flush=True)\n"
            "print(json.dumps({'type': 'assistant', 'session_id': 'cld-e2e-1', 'message': {'content': [{'type': 'text', 'text': reply}]}}), flush=True)\n"
            "print(json.dumps({'type': 'result', 'session_id': 'cld-e2e-1', 'is_error': False, 'result': reply, 'usage': {'input_tokens': 1100, 'output_tokens': 35}}), flush=True)\n"
        )
        fake_claude.chmod(0o700)

        meta = self.api("/api/meta")
        want_efforts = {
            "codex": ["low", "medium", "high", "xhigh", "max", "ultra"],
            "claude": ["low", "medium", "high", "xhigh", "max"],
        }
        for drv, expected in want_efforts.items():
            self.assertEqual(meta["efforts"][drv], expected)
            entry = next(d for d in meta["catalog"]["drivers"] if d["id"] == drv)
            self.assertTrue(entry["available"])
            self.assertEqual(entry["efforts"], expected)

        project = self.new_project("Codex Claude Effort")
        pid, cid = project["project"]["id"], project["coordinator"]["id"]
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Effort Worker", "workspace_mode": "shared",
            "driver": "codex", "model": "gpt-5.4", "effort": "high", "auto_start": False,
        })["thread"]
        wid = worker["id"]
        self.assertEqual(worker["driver"], "codex")
        self.assertEqual(worker["effort"], "high")

        await self.open(width, height, mobile=mobile, thread=cid)
        await self.assert_swipe_layout(width, height)

        async def assert_menu_in_viewport(menu_sel: str) -> None:
            rect = await self.cdp.eval_js(f"""(() => {{
                const el = document.querySelector({json.dumps(menu_sel)});
                const r = el.getBoundingClientRect();
                return {{ left: r.left, right: r.right, top: r.top, bottom: r.bottom, w: r.width, h: r.height, vw: window.innerWidth, vh: window.innerHeight }};
            }})()""")
            self.assertGreater(rect["w"], 80, rect)
            self.assertGreater(rect["h"], 80, rect)
            self.assertGreaterEqual(rect["left"], 0, rect)
            self.assertLessEqual(rect["right"], rect["vw"] + 1, rect)
            self.assertGreaterEqual(rect["top"], 0, rect)
            self.assertLessEqual(rect["bottom"], rect["vh"] + 1, rect)

        # 0. Verify no standalone effort pill exists and Default effort stays compact without clutter.
        self.assertFalse(await self.cdp.eval_js(
            "Boolean(document.querySelector('#btn-effort-picker, #effort-picker-menu, .effort-picker-trigger, .effort-picker-menu'))"
        ))
        await self.wait("q('#btn-runtime-picker').dataset.effort === '' && !q('#btn-runtime-picker .runtime-picker-effort-badge').checkVisibility()")

        async def assert_no_menu_overflow(menu_sel: str, effort_group_sel: str) -> None:
            overflow = await self.cdp.eval_js(f"""(() => {{
                const menu = document.querySelector({json.dumps(menu_sel)});
                const group = document.querySelector({json.dumps(effort_group_sel)});
                return {{
                    menuOverflow: menu.scrollWidth - menu.clientWidth,
                    groupOverflow: group ? (group.scrollWidth - group.clientWidth) : 0,
                }};
            }})()""")
            self.assertLessEqual(overflow["menuOverflow"], 1, overflow)
            self.assertLessEqual(overflow["groupOverflow"], 1, overflow)

        # 1. Switch Coordinator runtime to Codex + select XHigh in ONE popover visit -> persists across reload -> app-server receives model & effort="xhigh".
        await self.click("#btn-runtime-picker", touch=mobile)
        await self.visible("#runtime-picker-menu")
        await self.click('#runtime-picker-tabs [data-driver="codex"]', touch=mobile)
        await self.click('#runtime-picker-models [data-model="gpt-5.4"]', touch=mobile)
        await self.wait("q('#runtime-picker-menu').checkVisibility() && "
                        "q('#runtime-picker-menu').getAttribute('aria-busy') !== 'true' && "
                        "q('#btn-runtime-picker').dataset.driver === 'codex' && "
                        "q('#runtime-picker-models [data-model=\"gpt-5.4\"]').getAttribute('aria-selected') === 'true'")
        await self.visible("#runtime-picker-effort")
        await assert_menu_in_viewport("#runtime-picker-menu")
        await assert_no_menu_overflow("#runtime-picker-menu", "#runtime-picker-effort-group")
        codex_options = await self.cdp.eval_js(
            "Array.from(document.querySelectorAll('#runtime-picker-effort-group [role=\"radio\"]')).map(o => o.dataset.effort)"
        )
        self.assertEqual(codex_options, ["", "low", "medium", "high", "xhigh", "max"])
        await self.click('#runtime-picker-effort-group [data-effort="xhigh"]', touch=mobile)
        await self.wait("q('#runtime-picker-menu').checkVisibility() && "
                        "q('#runtime-picker-effort-group [data-effort=\"xhigh\"]').getAttribute('aria-checked') === 'true' && "
                        "q('#btn-runtime-picker').dataset.effort === 'xhigh'")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#btn-runtime-picker .runtime-picker-effort-value').textContent"), "XHigh")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#btn-runtime-picker').title"), "Codex · GPT-5.4 · XHigh")
        self.assertEqual(self.api(f"/api/threads/{cid}")["thread"]["effort"], "xhigh")
        await self.press("Escape", 27)
        await self.wait("!q('#runtime-picker-menu').checkVisibility()")

        await self.cdp.reload()
        await self.wait("q('#conn-dot.ok') && q('#btn-runtime-picker').dataset.driver === 'codex' && q('#btn-runtime-picker').dataset.effort === 'xhigh'")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#btn-runtime-picker .runtime-picker-effort-value').textContent"), "XHigh")
        await self.assert_swipe_layout(width, height)

        await self.fill("#composer-input", "Run codex xhigh")
        await self.click("#btn-send", touch=mobile)
        await self.wait("q('#messages-container').textContent.includes('Codex effort verified.') && !q('#btn-stop').checkVisibility()")
        codex_rpc = json.loads((self.root / "last-codex-rpc.json").read_text())
        self.assertEqual(codex_rpc["argv"][:2], ["app-server", "--stdio"])
        self.assertEqual(codex_rpc["thread"]["method"], "thread/start")
        self.assertEqual(codex_rpc["thread"]["params"]["model"], "gpt-5.4")
        self.assertEqual(codex_rpc["thread"]["params"]["config"]["model_reasoning_effort"], "xhigh")
        self.assertEqual(codex_rpc["turn"]["method"], "turn/start")
        self.assertEqual(codex_rpc["turn"]["params"]["model"], "gpt-5.4")
        self.assertEqual(codex_rpc["turn"]["params"]["effort"], "xhigh")

        # 2. Switch Coordinator runtime to Claude Code + select Max in ONE popover visit -> persists across reload -> CLI receives --effort max.
        await self.click("#btn-runtime-picker", touch=mobile)
        await self.visible("#runtime-picker-menu")
        await self.click('#runtime-picker-tabs [data-driver="claude"]', touch=mobile)
        await self.click('#runtime-picker-models [data-model="opus"]', touch=mobile)
        await self.wait("q('#runtime-picker-menu').checkVisibility() && "
                        "q('#runtime-picker-menu').getAttribute('aria-busy') !== 'true' && "
                        "q('#btn-runtime-picker').dataset.driver === 'claude' && "
                        "q('#runtime-picker-models [data-model=\"opus\"]').getAttribute('aria-selected') === 'true'")
        await self.visible("#runtime-picker-effort")
        await assert_menu_in_viewport("#runtime-picker-menu")
        await assert_no_menu_overflow("#runtime-picker-menu", "#runtime-picker-effort-group")
        claude_options = await self.cdp.eval_js(
            "Array.from(document.querySelectorAll('#runtime-picker-effort-group [role=\"radio\"]')).map(o => o.dataset.effort)"
        )
        self.assertEqual(claude_options, ["", "low", "medium", "high", "xhigh", "max"])
        await self.click('#runtime-picker-effort-group [data-effort="max"]', touch=mobile)
        await self.wait("q('#runtime-picker-menu').checkVisibility() && "
                        "q('#runtime-picker-effort-group [data-effort=\"max\"]').getAttribute('aria-checked') === 'true' && "
                        "q('#btn-runtime-picker').dataset.effort === 'max'")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#btn-runtime-picker .runtime-picker-effort-value').textContent"), "Max")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#btn-runtime-picker').title"), "Claude · Opus · Max")
        self.assertEqual(self.api(f"/api/threads/{cid}")["thread"]["effort"], "max")
        # Clicking outside closes the popover smoothly.
        outside_heading = "#active-project-title" if width <= 760 else "#active-thread-title"
        await self.click(outside_heading, touch=mobile)
        await self.wait("!q('#runtime-picker-menu').checkVisibility()")

        await self.cdp.reload()
        await self.wait("q('#conn-dot.ok') && q('#btn-runtime-picker').dataset.driver === 'claude' && q('#btn-runtime-picker').dataset.effort === 'max'")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#btn-runtime-picker .runtime-picker-effort-value').textContent"), "Max")

        await self.fill("#composer-input", "Run claude max")
        await self.click("#btn-send", touch=mobile)
        await self.wait("q('#messages-container').textContent.includes('Claude effort verified.') && !q('#btn-stop').checkVisibility()")
        claude_argv = json.loads((self.root / "last-claude-argv.json").read_text())
        self.assertIn("--effort", claude_argv)
        self.assertEqual(claude_argv[claude_argv.index("--effort") + 1], "max")

        # 2b. Verify switching to a harness with no supported efforts hides #runtime-picker-effort cleanly,
        # and switching back to a harness with efforts (Claude/Codex) restores it.
        strip_script = await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": """(() => {
            const origFetch = window.fetch;
            window.fetch = async (url, options) => {
                const res = await origFetch(url, options);
                if (typeof url === 'string' && (url.endsWith('/api/meta') || url.includes('/api/meta?'))) {
                    const data = await res.json();
                    if (data.efforts) data.efforts.agy = [];
                    for (const d of (data.catalog?.drivers || [])) {
                        if (d.id === 'agy') {
                            d.efforts = [];
                            for (const m of (d.models || [])) m.efforts = [];
                        }
                    }
                    return new Response(JSON.stringify(data), { status: 200, headers: { 'Content-Type': 'application/json' } });
                }
                return res;
            };
        })()"""})
        try:
            await self.cdp.reload()
            await self.wait("q('#conn-dot.ok') && q('#btn-runtime-picker').dataset.driver === 'claude'")
            await self.click("#btn-runtime-picker", touch=mobile)
            await self.visible("#runtime-picker-menu")
            await self.visible("#runtime-picker-effort")
            await self.click('#runtime-picker-tabs [data-driver="agy"]', touch=mobile)
            await self.wait("!q('#runtime-picker-effort').checkVisibility()")
            await self.click('#runtime-picker-tabs [data-driver="codex"]', touch=mobile)
            await self.visible("#runtime-picker-effort")
            await self.press("Escape", 27)
            await self.wait("!q('#runtime-picker-menu').checkVisibility()")
        finally:
            await self.cdp.send("Page.removeScriptToEvaluateOnNewDocument", {"identifier": strip_script["identifier"]})
        await self.cdp.reload()
        await self.wait("q('#conn-dot.ok') && q('#btn-runtime-picker').dataset.driver === 'claude' && q('#btn-runtime-picker').dataset.effort === 'max'")

        # 3. Draft-override effort selection while a thread is RUNNING:
        # Hold a running Claude turn, open ONE popover to switch draft runtime to Codex + select Medium,
        # send while running (which steers on Coordinator's default steer mode), and verify Codex app-server executes with model="gpt-5.3-codex" and effort="medium".
        (self.root / "hold-claude").touch()
        (self.root / "claude-reply.txt").write_text("Running claude turn finished.")
        (self.root / "codex-reply.txt").write_text("Steered codex medium finished.")
        await self.fill("#composer-input", "Hold running claude turn")
        await self.click("#btn-send", touch=mobile)
        await self.wait("q('#btn-stop').checkVisibility()")

        await self.click("#btn-runtime-picker", touch=mobile)
        await self.visible("#runtime-picker-menu")
        await self.click('#runtime-picker-tabs [data-driver="codex"]', touch=mobile)
        await self.click('#runtime-picker-models [data-model="gpt-5.3-codex"]', touch=mobile)
        await self.wait("q('#runtime-picker-menu').checkVisibility() && q('#btn-runtime-picker').dataset.driver === 'codex'")
        await self.click('#runtime-picker-effort-group [data-effort="medium"]', touch=mobile)
        await self.wait("q('#runtime-picker-menu').checkVisibility() && q('#btn-runtime-picker').dataset.effort === 'medium' && "
                        "q('#btn-runtime-picker').title.includes('Applies to the next message')")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#btn-runtime-picker .runtime-picker-effort-value').textContent"), "Medium")
        await self.click("#btn-runtime-picker", touch=mobile)
        await self.wait("!q('#runtime-picker-menu').checkVisibility()")
        # Active running thread on the server is still claude + max until the draft-override turn starts.
        server_running = self.api(f"/api/threads/{cid}")["thread"]
        self.assertEqual(server_running["driver"], "claude")
        self.assertEqual(server_running["effort"], "max")

        await self.fill("#composer-input", "Steered codex medium task")
        await self.click("#btn-send", touch=mobile)
        await self.wait("q('#messages-container').textContent.includes('Steered codex medium finished.')")
        await self.wait("!q('#btn-stop').checkVisibility() && q('#btn-runtime-picker').dataset.driver === 'codex' && q('#btn-runtime-picker').dataset.effort === 'medium'")
        (self.root / "hold-claude").unlink(missing_ok=True)
        codex_steered_rpc = json.loads((self.root / "last-codex-rpc.json").read_text())
        self.assertEqual(codex_steered_rpc["argv"][:2], ["app-server", "--stdio"])
        self.assertEqual(codex_steered_rpc["thread"]["method"], "thread/start")
        self.assertEqual(codex_steered_rpc["thread"]["params"]["model"], "gpt-5.3-codex")
        self.assertEqual(codex_steered_rpc["thread"]["params"]["config"]["model_reasoning_effort"], "medium")
        self.assertEqual(codex_steered_rpc["turn"]["method"], "turn/start")
        self.assertEqual(codex_steered_rpc["turn"]["params"]["model"], "gpt-5.3-codex")
        self.assertEqual(codex_steered_rpc["turn"]["params"]["effort"], "medium")

        # 4. Worker pane integrated effort picker for Codex and Claude (split pane on desktop, single pane on mobile).
        if mobile:
            await self.open_phone_sidebar()
        await self.click(f'#worker-list [data-thread-id="{wid}"]', touch=mobile)
        w_rt_btn = "#btn-runtime-picker" if mobile else "#worker-btn-runtime-picker"
        w_rt_menu = "#runtime-picker-menu" if mobile else "#worker-runtime-picker-menu"
        w_rt_tabs = "#runtime-picker-tabs" if mobile else "#worker-runtime-picker-tabs"
        w_rt_models = "#runtime-picker-models" if mobile else "#worker-runtime-picker-models"
        w_ef_group = "#runtime-picker-effort-group" if mobile else "#worker-runtime-picker-effort-group"

        await self.visible(w_rt_btn)
        await self.wait(f"q({json.dumps(w_rt_btn)}).dataset.effort === 'high'")
        await self.click(w_rt_btn, touch=mobile)
        await self.visible(w_rt_menu)
        await assert_menu_in_viewport(w_rt_menu)
        await assert_no_menu_overflow(w_rt_menu, w_ef_group)
        await self.click(f'{w_ef_group} [data-effort="low"]', touch=mobile)
        await self.wait(f"q({json.dumps(w_rt_menu)}).checkVisibility() && q({json.dumps(w_rt_btn)}).dataset.effort === 'low'")
        self.assertEqual(self.api(f"/api/threads/{wid}")["thread"]["effort"], "low")

        # Switch worker pane to Claude + sonnet + XHigh in ONE single popover visit.
        await self.click(f'{w_rt_tabs} [data-driver="claude"]', touch=mobile)
        await self.click(f'{w_rt_models} [data-model="sonnet"]', touch=mobile)
        await self.wait(f"q({json.dumps(w_rt_menu)}).checkVisibility() && "
                        f"q({json.dumps(w_rt_menu)}).getAttribute('aria-busy') !== 'true' && "
                        f"q({json.dumps(w_rt_btn)}).dataset.driver === 'claude'")
        await self.click(f'{w_ef_group} [data-effort="xhigh"]', touch=mobile)
        await self.wait(f"q({json.dumps(w_rt_menu)}).checkVisibility() && "
                        f"q({json.dumps(w_rt_menu)}).getAttribute('aria-busy') !== 'true' && "
                        f"q({json.dumps(w_rt_btn)}).dataset.effort === 'xhigh'")
        await self.press("Escape", 27)
        await self.wait(f"!q({json.dumps(w_rt_menu)}).checkVisibility()")
        worker_after = self.api(f"/api/threads/{wid}")["thread"]
        self.assertEqual((worker_after["driver"], worker_after["effort"]), ("claude", "xhigh"))

        # 5. New Thread modal (#modal-thread) exposes #tf-effort for Codex and Claude and submits selected effort.
        if mobile:
            await self.open_phone_sidebar()
        await self.click("#btn-new-thread", touch=mobile)
        await self.visible("#modal-thread")
        await self.cdp.eval_js("""(() => {
            const drv = document.getElementById('tf-driver');
            drv.value = 'codex';
            drv.dispatchEvent(new Event('change', { bubbles: true }));
        })()""")
        await self.visible("#tf-effort")
        modal_codex_efforts = await self.cdp.eval_js(
            "Array.from(document.querySelectorAll('#tf-effort option')).map(o => o.value)"
        )
        self.assertEqual(modal_codex_efforts, ["", "low", "medium", "high", "xhigh", "max", "ultra"])
        await self.cdp.eval_js("""(() => {
            const drv = document.getElementById('tf-driver');
            drv.value = 'claude';
            drv.dispatchEvent(new Event('change', { bubbles: true }));
            document.getElementById('tf-effort').value = 'max';
        })()""")
        await self.fill("#tf-title", "Modal Claude Max Worker")
        await self.click("#thread-form [type=submit]", touch=mobile)
        await self.wait("q('#modal-thread').classList.contains('hidden')")
        modal_workers = [
            t for t in self.api(f"/api/projects/{pid}")["threads"]
            if t["title"] == "Modal Claude Max Worker"
        ]
        self.assertEqual(len(modal_workers), 1, modal_workers)
        self.assertEqual((modal_workers[0]["driver"], modal_workers[0]["effort"]), ("claude", "max"))
        await self.wait(f"q({json.dumps(w_rt_btn)}).dataset.effort === 'max'")
        self.assertEqual(await self.cdp.eval_js(f"document.querySelector({json.dumps(w_rt_btn + ' .runtime-picker-effort-value')}).textContent"), "Max")
        await self.assert_swipe_layout(width, height)

    async def test_desktop_per_model_efforts_grouped_agy_and_media_overlay(self):
        await self.verify_per_model_efforts_grouped_agy_and_media_overlay(1440, 900)

    async def test_mobile_per_model_efforts_grouped_agy_and_media_overlay(self):
        await self.verify_per_model_efforts_grouped_agy_and_media_overlay(390, 844, mobile=True)

    async def verify_per_model_efforts_grouped_agy_and_media_overlay(self, width, height, *, mobile=False):
        # Populate grouped agy models output and Codex models_cache.json.
        (self.root / "agy-models.txt").write_text("\n".join([
            "gemini-2.5-pro-high            Gemini 2.5 Pro (High)",
            "gemini-2.5-pro-xhigh           Gemini 2.5 Pro (XHigh)",
            "gemini-2.5-pro-medium          Gemini 2.5 Pro (Medium)",
            "gemini-2.5-pro-low             Gemini 2.5 Pro (Low)",
            "gemini-2.5-flash-medium        Gemini 2.5 Flash (Medium)",
            "gemini-2.5-flash-high          Gemini 2.5 Flash (High)",
            "gemini-2.5-flash-low           Gemini 2.5 Flash (Low)",
            "demo-router-alpha              Demo Router (Alpha)",
            "demo-router-beta               Demo Router (Beta)",
            "claude-opus-4-6-low            Claude Opus 4.6 (Low)",
            "claude-opus-4-6-medium         Claude Opus 4.6 (Medium)",
            "claude-opus-4-6-high           Claude Opus 4.6 (High)",
            "gpt-oss-120b-medium            GPT-OSS 120B (Medium)",
        ]) + "\n")
        codex_dir = self.root / "home" / ".codex"
        codex_dir.mkdir(parents=True, exist_ok=True)
        (codex_dir / "models_cache.json").write_text(json.dumps({
            "models": [
                {
                    "slug": "gpt-5.4",
                    "display_name": "GPT-5.4",
                    "visibility": "list",
                    "default_reasoning_level": "low",
                    "supported_reasoning_levels": [
                        {"effort": "low"}, {"effort": "medium"}, {"effort": "high"},
                        {"effort": "xhigh"}, {"effort": "max"}, {"effort": "ultra"},
                    ],
                },
                {
                    "slug": "gpt-reserve",
                    "display_name": "GPT-Reserve",
                    "visibility": "hide",
                    "default_reasoning_level": "medium",
                    "supported_reasoning_levels": [{"effort": "medium"}],
                },
                {
                    "slug": "gpt-5.3-codex",
                    "display_name": "GPT-5.3 Codex",
                    "visibility": "list",
                    "default_reasoning_level": "medium",
                    "supported_reasoning_levels": [
                        {"effort": "low"}, {"effort": "medium"}, {"effort": "high"},
                        {"effort": "xhigh"}, {"effort": "max"},
                    ],
                },
            ],
        }))
        self.write_fake_codex_app_server(
            thread_id="cdx-pm-1",
            turn_id="turn-pm-1",
            default_reply="Codex per-model ok.",
            input_tokens=500,
            output_tokens=20,
        )
        fake_claude = self.root / "missing-claude"
        fake_claude.write_text(
            "#!/usr/bin/env python3\n"
            "import json, sys\n"
            "if sys.argv[1:] == ['--version']:\n"
            "    print('2.1.12 (Claude Code)')\n"
            "    raise SystemExit(0)\n"
            "print(json.dumps({'type': 'system', 'subtype': 'init', 'session_id': 'cld-pm-1'}), flush=True)\n"
            "print(json.dumps({'type': 'result', 'session_id': 'cld-pm-1', 'is_error': False, 'result': 'ok'}), flush=True)\n"
        )
        fake_claude.chmod(0o700)

        meta = self.api("/api/meta?refresh_models=1")
        agy_models = next(d for d in meta["catalog"]["drivers"] if d["id"] == "agy")["models"]
        agy_labels = [m["label"] for m in agy_models]
        self.assertIn("Gemini 2.5 Pro", agy_labels)
        self.assertIn("Gemini 2.5 Flash", agy_labels)
        self.assertIn("Demo Router (Alpha)", agy_labels)
        self.assertFalse(any("(High)" in lbl or "(XHigh)" in lbl or "(Low)" in lbl for lbl in agy_labels), agy_labels)
        codex_models = next(d for d in meta["catalog"]["drivers"] if d["id"] == "codex")["models"]
        self.assertNotIn("gpt-reserve", [m["id"] for m in codex_models])

        # Create project with an inline Markdown media figure right above the composer.
        ws = self.scan / "per-model-overlay"
        ws.mkdir()
        project = self.api("/api/projects", "POST", {
            "name": "Per-Model Overlay",
            "workspace_path": str(ws),
            "coordinator_driver": "agy",
            "coordinator_model": "",
        })
        pid, cid = project["project"]["id"], project["coordinator"]["id"]
        img_path = ws / "preview-card.png"
        img_path.write_bytes(solid_png(480, 320))
        (self.root / "record-argv").touch()
        self.set_reply(f"Here is the inline screenshot card:\n\n![Inline Preview Card](file://{img_path})", hold=False)
        self.api(f"/api/threads/{cid}/messages", "POST", {"content": "Show media card"})

        await self.open(width, height, mobile=mobile, thread=cid)
        await self.wait("q('.md-media-figure img') && q('.md-media-figure img').complete && q('.md-media-figure img').naturalWidth > 0")

        await self.click("#btn-runtime-picker", touch=mobile)
        await self.visible("#runtime-picker-menu")

        # Trigger the exact stacking trap AFTER opening the menu (because clicking the trigger clears
        # prior .block-active state): focus/activate the .md-block holding .md-media-figure so
        # .md-block holds z-index: 6 and .block-hover-bar holds z-index: 8 while the menu is open.
        await self.cdp.eval_js("""(() => {
            const btn = document.querySelector('.md-media-img-btn');
            const block = btn?.closest('.md-block');
            const wrap = btn?.closest('.msg-wrap');
            btn?.focus();
            block?.classList.add('block-active');
            wrap?.classList.add('block-active');
        })()""")

        # 1. Stacking regression check: elementFromPoint inside the EXACT overlap intersection
        # between #runtime-picker-menu and .md-media-figure (and across effort buttons) MUST hit
        # #runtime-picker-menu, NEVER .md-media-figure, .md-block, or .block-hover-bar.
        hit_report = await self.cdp.eval_js("""(() => {
            const menu = document.querySelector('#runtime-picker-menu');
            const media = document.querySelector('.md-media-figure');
            const r = menu.getBoundingClientRect();
            const mr = media.getBoundingClientRect();
            const ix1 = Math.max(r.left, mr.left);
            const iy1 = Math.max(r.top, mr.top);
            const ix2 = Math.min(r.right, mr.right);
            const iy2 = Math.min(r.bottom, mr.bottom);
            const overlapW = Math.max(0, ix2 - ix1);
            const overlapH = Math.max(0, iy2 - iy1);
            const pts = [
                ['overlap-tl', ix1 + 6, iy1 + 6],
                ['overlap-tr', ix2 - 6, iy1 + 6],
                ['overlap-center', (ix1 + ix2) / 2, (iy1 + iy2) / 2],
                ['overlap-bl', ix1 + 6, iy2 - 6],
                ['overlap-br', ix2 - 6, iy2 - 6],
                ['menu-tl', r.left + 12, r.top + 12],
                ['menu-center', r.left + r.width / 2, r.top + r.height / 2],
                ['menu-bl', r.left + 16, r.bottom - 14],
            ];
            for (const btn of menu.querySelectorAll('#runtime-picker-effort-group [role="radio"]')) {
                const br = btn.getBoundingClientRect();
                pts.push(['effort:' + btn.dataset.effort, br.left + br.width / 2, br.top + br.height / 2]);
            }
            const misses = [];
            for (const [name, x, y] of pts) {
                const hit = document.elementFromPoint(x, y);
                if (!hit || !menu.contains(hit)) {
                    misses.push({ name, x, y, hit: hit ? (hit.tagName + '.' + hit.className) : null });
                }
            }
            const blockActive = Boolean(media.closest('.md-block')?.classList.contains('block-active'));
            return { overlapW, overlapH, blockActive, checked: pts.length, misses };
        })()""")
        self.assertTrue(hit_report["blockActive"], f"Expected .md-block.block-active during check: {hit_report}")
        self.assertGreater(hit_report["overlapW"], 40, f"Expected real horizontal overlap with media card: {hit_report}")
        self.assertGreaterEqual(hit_report["overlapH"], 24, f"Expected real vertical overlap with media card: {hit_report}")
        self.assertEqual(hit_report["misses"], [], f"Menu obscured by media/message layer: {hit_report}")

        # 2. Grouped agy models + immediate dynamic effort updates.
        agy_dom_labels = await self.cdp.eval_js(
            "Array.from(document.querySelectorAll('#runtime-picker-models .runtime-picker-option-label')).map(el => el.textContent.trim())"
        )
        self.assertIn("Gemini 2.5 Pro", agy_dom_labels)
        self.assertIn("Gemini 2.5 Flash", agy_dom_labels)
        self.assertFalse(any("(XHigh)" in lbl or "(High)" in lbl for lbl in agy_dom_labels), agy_dom_labels)

        # Select Gemini 2.5 Pro -> shows Low|Medium|High|XHigh (no Default, no Max).
        await self.click('#runtime-picker-models [data-model="gemini-2.5-pro-high"]', touch=mobile)
        await self.wait("q('#runtime-picker-menu').getAttribute('aria-busy') !== 'true' && "
                        "q('#runtime-picker-models [data-model=\"gemini-2.5-pro-high\"]').getAttribute('aria-selected') === 'true'")
        pro_efforts = await self.cdp.eval_js(
            "Array.from(document.querySelectorAll('#runtime-picker-effort-group [role=\"radio\"]')).map(o => o.dataset.effort)"
        )
        self.assertEqual(pro_efforts, ["low", "medium", "high", "xhigh"])
        await self.click('#runtime-picker-effort-group [data-effort="xhigh"]', touch=mobile)
        await self.wait("q('#runtime-picker-menu').getAttribute('aria-busy') !== 'true' && "
                        "q('#runtime-picker-effort-group [data-effort=\"xhigh\"]').getAttribute('aria-checked') === 'true' && "
                        "q('#btn-runtime-picker').dataset.effort === 'xhigh'")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#btn-runtime-picker').title"), "Agy · Gemini 2.5 Pro · XHigh")
        pro_thread = self.api(f"/api/threads/{cid}")["thread"]
        self.assertEqual((pro_thread["model"], pro_thread["effort"]), ("gemini-2.5-pro-xhigh", ""))

        # Verify agy executes with --model gemini-2.5-pro-xhigh and NO contradictory --effort flag.
        await self.press("Escape", 27)
        await self.wait("!q('#runtime-picker-menu').checkVisibility()")
        self.set_reply("Agy grouped variant verified.", hold=False)
        await self.fill("#composer-input", "Run pro xhigh")
        await self.click("#btn-send", touch=mobile)
        await self.wait("q('#messages-container').textContent.includes('Agy grouped variant verified.') && !q('#btn-stop').checkVisibility()")
        agy_argv = json.loads((self.root / "last-argv.json").read_text())
        self.assertIn("--model", agy_argv)
        self.assertEqual(agy_argv[agy_argv.index("--model") + 1], "gemini-2.5-pro-xhigh")
        self.assertNotIn("--effort", agy_argv)

        # Re-open menu -> switch to Gemini 2.5 Flash -> effort drops XHigh and clamps to High (gemini-2.5-flash-high).
        await self.click("#btn-runtime-picker", touch=mobile)
        await self.visible("#runtime-picker-menu")
        await self.click('#runtime-picker-models [data-model="gemini-2.5-flash-high"]', touch=mobile)
        await self.wait("q('#runtime-picker-menu').getAttribute('aria-busy') !== 'true' && "
                        "q('#btn-runtime-picker').title === 'Agy · Gemini 2.5 Flash · High'")
        flash_efforts = await self.cdp.eval_js(
            "Array.from(document.querySelectorAll('#runtime-picker-effort-group [role=\"radio\"]')).map(o => o.dataset.effort)"
        )
        self.assertEqual(flash_efforts, ["low", "medium", "high"])
        self.assertEqual(self.api(f"/api/threads/{cid}")["thread"]["model"], "gemini-2.5-flash-high")

        # Click Demo Router (Alpha) -> Effort row hides immediately.
        await self.click('#runtime-picker-models [data-model="demo-router-alpha"]', touch=mobile)
        await self.wait("q('#runtime-picker-menu').getAttribute('aria-busy') !== 'true' && !q('#runtime-picker-effort').checkVisibility()")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#btn-runtime-picker').dataset.effort"), "")

        # 3. Codex per-model efforts: gpt-5.4 shows Ultra; switching to gpt-5.3-codex drops Ultra & clamps to Max.
        await self.click('#runtime-picker-tabs [data-driver="codex"]', touch=mobile)
        await self.click('#runtime-picker-models [data-model="gpt-5.4"]', touch=mobile)
        await self.wait("q('#runtime-picker-menu').getAttribute('aria-busy') !== 'true' && "
                        "q('#btn-runtime-picker').dataset.driver === 'codex'")
        gpt54_efforts = await self.cdp.eval_js(
            "Array.from(document.querySelectorAll('#runtime-picker-effort-group [role=\"radio\"]')).map(o => o.dataset.effort)"
        )
        self.assertEqual(gpt54_efforts, ["", "low", "medium", "high", "xhigh", "max", "ultra"])
        await self.click('#runtime-picker-effort-group [data-effort="ultra"]', touch=mobile)
        await self.wait("q('#runtime-picker-menu').getAttribute('aria-busy') !== 'true' && q('#btn-runtime-picker').dataset.effort === 'ultra'")
        self.assertEqual(self.api(f"/api/threads/{cid}")["thread"]["effort"], "ultra")

        # Click GPT-5.3 Codex -> immediately drops Ultra and clamps effort to Max.
        await self.click('#runtime-picker-models [data-model="gpt-5.3-codex"]', touch=mobile)
        await self.wait("q('#runtime-picker-menu').getAttribute('aria-busy') !== 'true' && "
                        "q('#btn-runtime-picker').dataset.effort === 'max'")
        codex53_efforts = await self.cdp.eval_js(
            "Array.from(document.querySelectorAll('#runtime-picker-effort-group [role=\"radio\"]')).map(o => o.dataset.effort)"
        )
        self.assertEqual(codex53_efforts, ["", "low", "medium", "high", "xhigh", "max"])
        self.assertEqual(self.api(f"/api/threads/{cid}")["thread"]["effort"], "max")
        await self.press("Escape", 27)
        await self.wait("!q('#runtime-picker-menu').checkVisibility()")

        # Execute a Codex turn with the clamped model/effort and verify app-server turn/start & thread/start payloads.
        await self.fill("#composer-input", "Run codex clamped max")
        await self.click("#btn-send", touch=mobile)
        await self.wait("q('#messages-container').textContent.includes('Codex per-model ok.') && !q('#btn-stop').checkVisibility()")
        codex_pm_rpc = json.loads((self.root / "last-codex-rpc.json").read_text())
        self.assertEqual(codex_pm_rpc["argv"][:2], ["app-server", "--stdio"])
        self.assertEqual(codex_pm_rpc["thread"]["method"], "thread/start")
        self.assertEqual(codex_pm_rpc["thread"]["params"]["model"], "gpt-5.3-codex")
        self.assertEqual(codex_pm_rpc["thread"]["params"]["config"]["model_reasoning_effort"], "max")
        self.assertEqual(codex_pm_rpc["turn"]["method"], "turn/start")
        self.assertEqual(codex_pm_rpc["turn"]["params"]["model"], "gpt-5.3-codex")
        self.assertEqual(codex_pm_rpc["turn"]["params"]["effort"], "max")

        # 4. #modal-thread dynamically updates #tf-effort when #tf-model changes and resolves agy variants on submit.
        if mobile:
            await self.open_phone_sidebar()
        await self.click("#btn-new-thread", touch=mobile)
        await self.visible("#modal-thread")
        await self.cdp.eval_js("""(() => {
            const drv = document.getElementById('tf-driver');
            drv.value = 'agy';
            drv.dispatchEvent(new Event('change', { bubbles: true }));
            const mod = document.getElementById('tf-model');
            mod.value = 'demo-router-alpha';
            mod.dispatchEvent(new Event('change', { bubbles: true }));
        })()""")
        await self.wait("q('#tf-effort-field').classList.contains('hidden')")
        await self.cdp.eval_js("""(() => {
            const mod = document.getElementById('tf-model');
            mod.value = 'gemini-2.5-pro-high';
            mod.dispatchEvent(new Event('change', { bubbles: true }));
        })()""")
        await self.visible("#tf-effort")
        tf_pro_efforts = await self.cdp.eval_js(
            "Array.from(document.querySelectorAll('#tf-effort option')).map(o => o.value)"
        )
        self.assertEqual(tf_pro_efforts, ["low", "medium", "high", "xhigh"])
        await self.cdp.eval_js("document.getElementById('tf-effort').value = 'xhigh'")
        await self.fill("#tf-title", "Grouped Agy Worker")
        await self.click("#thread-form [type=submit]", touch=mobile)
        await self.wait("q('#modal-thread').classList.contains('hidden')")
        created = [t for t in self.api(f"/api/projects/{pid}")["threads"] if t["title"] == "Grouped Agy Worker"]
        self.assertEqual(len(created), 1, created)
        self.assertEqual((created[0]["driver"], created[0]["model"], created[0]["effort"]), ("agy", "gemini-2.5-pro-xhigh", ""))
        await self.assert_swipe_layout(width, height)

    async def test_project_palette_and_hex_editor(self):
        project = self.new_project("Demo Orchard")
        await self.open(thread=project["coordinator"]["id"])
        await self.click("#btn-new-project")
        await self.visible("#pf-color-picker")
        expected = {
            "pine": "#2d6a47", "blue": "#2563eb", "indigo": "#4f46e5", "violet": "#7c3aed",
            "rose": "#c83254", "amber": "#b45309", "teal": "#0f766e", "stone": "#52525b",
            "crimson": "#e11d2c", "coral": "#fb673b", "gold": "#edb218", "cocoa": "#995f44",
            "lime": "#94c926", "mint": "#19c487", "sky": "#0baadc", "orchid": "#dc40cb",
        }

        def luminance(rgb):
            channels = [v / 255 for v in rgb]
            r, g, b = [x / 12.92 if x <= .04045 else ((x + .055) / 1.055) ** 2.4 for x in channels]
            return .2126 * r + .7152 * g + .0722 * b

        def contrast(a, b):
            x, y = sorted([luminance(a), luminance(b)])
            return (y + .05) / (x + .05)

        for theme in ("light", "dark"):
            await self.choose_theme(theme, via_js=True)
            self.assertEqual(await self.cdp.eval_js("document.getElementById('pf-color-hex').value"), "")
            await self.wait("q('#pf-color-auto').disabled && !q('#pf-color-picker [aria-checked=true]')")
            await self.wait("q('#pf-color-hex').placeholder && q('#pf-color-native.unassigned:enabled')")
            surface, palette = await self.cdp.eval_js("""(() => {
                const canvas = document.createElement("canvas").getContext("2d");
                function rgb(color) {
                    canvas.fillStyle = color;
                    canvas.fillRect(0, 0, 1, 1);
                    return [...canvas.getImageData(0, 0, 1, 1).data].slice(0, 3);
                }
                const picker = document.getElementById('pf-color-picker');
                const surface = getComputedStyle(picker.closest('.modal-card')).backgroundColor;
                const palette = [...picker.querySelectorAll('[data-color-swatch]')].map(btn => {
                    btn.click();
                    const style = getComputedStyle(btn);
                    return [btn.dataset.colorSwatch, document.getElementById('pf-color-hex').value,
                        document.getElementById('pf-color-native').value, rgb(style.backgroundColor),
                        rgb(getComputedStyle(btn.querySelector('svg')).stroke), rgb(style.borderColor)];
                });
                return [rgb(surface), palette];
            })()""")

            self.assertEqual([row[0] for row in palette], list(expected))
            for name, text, native, fill, check, border in palette:
                with self.subTest(theme=theme, preset=name):
                    self.assertEqual(text, expected[name].upper())
                    self.assertEqual(native, expected[name])
                    self.assertEqual(bytes(fill).hex(), expected[name][1:])
                    self.assertGreaterEqual(contrast(fill, check), 4.5)
                    self.assertGreaterEqual(contrast(surface, border), 3)
            await self.wait("getComputedStyle(q('#pf-color-picker [aria-checked=true] svg')).opacity === '1'")
            await self.fill("#pf-color-hex", "#123456")
            await self.press("Escape", 27)
            await self.wait("q('#pf-color-hex').value === '#DC40CB' && q('#pf-color-native').value === '#dc40cb'")
            await self.click("#pf-color-auto")

        await self.cdp.eval_js("""(() => {
            const picker = document.getElementById('pf-color-native');
            picker.value = '#ffaa33';
            picker.dispatchEvent(new Event('input', {bubbles: true}));
        })()""")
        await self.wait("q('#pf-color-hex').value === '#FFAA33' && !q('#pf-color-apply').disabled")
        await self.wait("!q('#pf-color-native.unassigned')")
        await self.click("#pf-color-cancel")
        await self.wait("q('#pf-color-hex').value === '' && q('#pf-color-auto').disabled")

    async def test_custom_project_accent(self):
        first = self.new_project("Demo Garden")
        second = self.new_project("Demo Atlas")
        pid, tid = first["project"]["id"], first["coordinator"]["id"]
        other = second["project"]["id"]
        self.api(f"/api/projects/{pid}", "PATCH", {"pinned": True})
        self.api(f"/api/projects/{other}", "PATCH", {"pinned": True, "theme_color": "blue"})
        self.seed_unread_transcript(tid, [
            ("msg_garden", "user", "Which plants are ready for the courtyard?", []),
            ("msg_plants", "assistant", "Lavender and rosemary are ready. The basil needs another week.", []),
        ])

        async def persisted(value):
            await self.cdp.wait_for(
                f"fetch('/api/projects/{pid}').then(r => r.json()).then(r => r.project.theme_color === {json.dumps(value)})"
            )

        async def capture_views(view):
            for width, height, device, lang in [(1440, 900, "desktop", "en"), (390, 844, "mobile", "zh")]:
                await self.cdp.set_viewport(width, height, mobile=device == "mobile")
                await self.wait(f"innerWidth === {width}")
                await self.cdp.eval_js(f"window.TerraceI18n.setLang('{lang}')")
                for theme in ("light", "dark"):
                    await self.choose_theme(theme, via_js=True)
                    if view == "picker":
                        await self.cdp.eval_js("document.querySelector('#pp-color-hex').scrollIntoView({block:'center'})")
                        await self.wait("q('#pp-color-picker').scrollWidth <= q('#pp-color-picker').clientWidth")
                        await self.wait("q('#pp-color-apply').checkVisibility() && !q('#pp-color-apply').disabled")
                    else:
                        await self.focus("#composer-input")
                        await self.wait("q('#btn-send.is-ready')")
                    await self.wait("document.documentElement.scrollWidth <= innerWidth")
                    if dest := os.environ.get("TERRACE_THEME_SHOTS_DIR"):
                        await self.cdp.eval_js("""(async () => {
                            await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
                            await Promise.all(document.getAnimations().filter(a => a.effect.getTiming().iterations !== Infinity)
                                .map(a => a.finished.catch(() => {})));
                        })()""")
                        shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
                        Path(dest).mkdir(parents=True, exist_ok=True)
                        Path(dest, f"custom-{device}-{theme}-{view}.png").write_bytes(base64.b64decode(shot["data"]))

        await self.open(thread=tid)
        await self.wait("q('[data-msg-id=msg_garden] .msg-bubble')")
        auto = await self.cdp.eval_js("document.documentElement.dataset.projectAccent")
        await self.open_project_page_popup()
        await self.focus('#pp-color-picker [data-color-swatch="teal"]')
        await self.press("ArrowDown", 40)
        await self.wait("document.activeElement.dataset.colorSwatch === 'sky'")
        await persisted("sky")
        await self.wait("q('#pp-color-hex').value === '#0BAADC' && q('#pp-color-native').value === '#0baadc'")
        await self.choose_theme("dark", via_js=True)
        await self.fill("#pp-color-hex", "#abc;display:none")
        await self.wait("q('#pp-color-apply').disabled && !q('#pp-color-error').hidden && !q('#pp-color-hex').validity.valid")
        await self.press("Enter", 13)
        await self.click("#pp-color-cancel")
        await self.wait("q('#pp-color-error').hidden && q('#pp-color-hex').validity.valid")
        await self.wait("q('#pp-color-hex').value === '#0BAADC' && q('#pp-color-native').value === '#0baadc'")
        self.assertEqual(self.api(f"/api/projects/{pid}")["project"]["theme_color"], "sky")
        await self.cdp.eval_js("""(() => {
            const input = document.getElementById('pp-color-native');
            input.value = '#cc4294';
            input.dispatchEvent(new Event('input', {bubbles: true}));
        })()""")
        await self.wait("q('#pp-color-hex').value === '#CC4294' && document.documentElement.dataset.projectAccent === 'sky'")
        await self.fill("#pp-color-hex", "#D83a84")
        await self.wait("q('#pp-color-native').value === '#d83a84'")
        await capture_views("picker")
        await self.wait("q('#pp-color-hex').value === '#D83a84' && q('#pp-color-native').value === '#d83a84'")
        await self.click("#pp-color-apply", touch=True)
        await persisted("#d83a84")
        await self.wait("q('#project-page-dot').dataset.projectColor === '#d83a84'")
        await self.close_project_page_popup(touch=True)
        await self.cdp.set_viewport(1440, 900, mobile=False)
        await self.cdp.eval_js("localStorage.clear()")
        await self.cdp.reload()
        await self.wait("q('[data-msg-id=msg_garden] .msg-bubble') && document.documentElement.dataset.projectAccent === '#d83a84'")
        await self.open_project_page_popup()
        await self.wait("q('#pp-color-hex').value === '#D83A84' && q('#pp-color-native').value === '#d83a84'")
        await self.close_project_page_popup()
        await self.fill("#composer-input", "Add lavender to the planting plan.")
        await capture_views("chat")
        await self.cdp.set_viewport(1440, 900, mobile=False)
        await self.cdp.eval_js("window.TerraceI18n.setLang('en')")
        await self.click(f'#pinned-projects-list [data-project-id="{other}"] .pinned-project-select')
        await self.wait("document.documentElement.dataset.projectAccent === 'blue' && !document.documentElement.hasAttribute('data-accent-pair')")
        await self.click(f'#pinned-projects-list [data-project-id="{pid}"] .pinned-project-select')
        await self.wait("document.documentElement.dataset.projectAccent === '#d83a84' && q('#btn-send.is-ready')")

        # A second client's PATCH changes the active theme and its indicators without reloading.
        for value in ("#ffffff", "#000000"):
            self.api(f"/api/projects/{pid}", "PATCH", {"theme_color": value})
            await self.wait(f"q('#project-switcher-dot').dataset.projectColor === '{value}'")
            for theme in ("light", "dark"):
                await self.choose_theme(theme, via_js=True)
                await self.cdp.wait_for("""(() => {
                    const style = id => getComputedStyle(document.getElementById(id));
                    const send = style('btn-send');
                    const canvas = document.createElement("canvas").getContext("2d");
                    function luminance(color) {
                        canvas.fillStyle = color;
                        canvas.fillRect(0, 0, 1, 1);
                        const [r, g, b] = Array.from(canvas.getImageData(0, 0, 1, 1).data, n => {
                            const c = n / 255;
                            return c <= .04045 ? c / 12.92 : ((c + .055) / 1.055) ** 2.4;
                        });
                        return .2126 * r + .7152 * g + .0722 * b;
                    }
                    function contrast(a, b) {
                        const x = luminance(a), y = luminance(b);
                        return (Math.max(x, y) + .05) / (Math.min(x, y) + .05);
                    }
                    const bubble = getComputedStyle(document.querySelector('[data-msg-id=msg_garden] .msg-bubble'));
                    return send.backgroundColor === style('project-switcher-dot').backgroundColor
                        && contrast(send.backgroundColor, send.color) >= 4.5
                        && contrast(send.backgroundColor, getComputedStyle(document.body).backgroundColor) >= 4.5
                        && contrast(bubble.color, bubble.backgroundColor) >= 4.5;
                })()""")
        await self.open_project_page_popup()
        await self.wait("q('#pp-color-hex').value === '#000000' && q('#pp-color-picker [tabindex]').tabIndex === 0")
        await self.click("#pp-color-auto")
        await persisted("")
        await self.wait(f"document.documentElement.dataset.projectAccent === '{auto}' && q('#pp-color-auto').disabled")
        await self.wait(f"q('#pp-color-picker [aria-checked=true]').dataset.colorSwatch === '{auto}'")
        await self.wait("q('#pp-color-hex').value.toLowerCase() === q('#pp-color-native').value")

        await self.close_project_page_popup()
        workspace = self.scan / "demo-studio"
        workspace.mkdir()
        await self.click("#btn-new-project")
        await self.fill("#pf-name", "Demo Studio")
        await self.fill("#pf-workspace", str(workspace))
        await self.fill("#pf-color-hex", "#0ABcDe")
        await self.press("Escape", 27)
        await self.wait("q('#pf-color-auto').disabled && !q('#pf-color-apply').checkVisibility()")
        await self.fill("#pf-color-hex", "#A751F0")
        await self.click('#project-form button[type="submit"]')
        await self.wait("document.documentElement.dataset.projectAccent === '#a751f0'")
        created = next(p for p in self.api("/api/projects")["projects"] if p["name"] == "Demo Studio")
        self.assertEqual(created["theme_color"], "#a751f0")

    async def test_theme_palette_and_per_project_accent(self):
        """Verify crisp neutral Light/Dark themes and dynamic per-project bubble + composer accent."""
        shot_dir_raw = os.environ.get("TERRACE_THEME_SHOTS_DIR", "").strip()
        shot_dir = Path(shot_dir_raw) if shot_dir_raw else None
        if shot_dir:
            shot_dir.mkdir(parents=True, exist_ok=True)

        async def save_shot(name: str):
            if not shot_dir:
                return
            await self.cdp.eval_js("new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)))")
            res = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
            (shot_dir / f"{name}.png").write_bytes(base64.b64decode(res["data"]))

        p1 = self.new_project("Demo Integrations")
        p2 = self.new_project("Demo Metrics")
        p3 = self.new_project("Demo Telemetry")
        pid1, coord1 = p1["project"]["id"], p1["coordinator"]["id"]
        pid2, coord2 = p2["project"]["id"], p2["coordinator"]["id"]
        pid3, coord3 = p3["project"]["id"], p3["coordinator"]["id"]

        for pid in (pid1, pid2, pid3):
            self.api(f"/api/projects/{pid}", "PATCH", {"pinned": True})

        worker1 = self.api(f"/api/projects/{pid1}/threads", "POST", {
            "title": "Verify webhook relay",
            "workspace_mode": "shared",
            "auto_start": False,
        })["thread"]["id"]
        self.seed_unread_transcript(worker1, [
            ("msg_w1_u1", "user", "Check read-only webhook relay endpoints and report status.", []),
            ("msg_w1_a1", "assistant", "All three endpoints passed with zero errors.", []),
        ])

        self.seed_unread_transcript(coord1, [
            ("msg_p1_a1", "assistant",
             "The webhook relay is online. Ready for read-only verification.\n\n"
             "> Tip: verify `RELAY_WEBHOOK_TOKEN` and review [release notes](https://example.com/notes).\n\n"
             "```bash\ncurl -s http://127.0.0.1:8765/health\n```", []),
            ("msg_p1_u1", "user",
             "Open another thread and check whether the catalog, ledger, and labels can move to the hosted environment.", []),
            ("msg_p1_a2", "assistant",
             "Inventory complete: `catalog` and `labels` run in the hosted environment. The ledger still uses a local service.", []),
            ("msg_p1_u2", "user", "Land the catalog and label changes once review passes.", []),
        ])
        self.seed_unread_transcript(coord2, [
            ("msg_p2_a1", "assistant",
             "Finished comparing response times for the `sample-a` and `sample-b` workloads.\n\n"
             "- The mean $\\mu = 1$ and standard deviation $\\sigma = 0.2$ match the sample report.\n"
             "- Review [sample results](https://example.com/metrics) before the second run.", []),
            ("msg_p2_u1", "user", "Looks good. Run the second sample with two workers.", []),
            ("msg_p2_a2", "assistant",
             "Queued the sample with `configs/sample-b.yaml` and `worker_count=2`.", []),
        ])
        self.seed_unread_transcript(coord3, [
            ("msg_p3_a1", "assistant", "Telemetry pipeline calibrated and `metrics.parquet` validated.", []),
            ("msg_p3_u1", "user", "Compare baseline latency against the v2 quantized build.", []),
        ])

        await self.cdp.send("Emulation.setEmulatedMedia", {
            "features": [{"name": "prefers-color-scheme", "value": "light"}],
        })
        await self.open(1440, 900, thread=coord1)
        await self.wait("q('[data-msg-id=msg_p1_u1] .msg-bubble')")

        async def set_theme(target: str):
            cur = await self.cdp.eval_js("document.documentElement.dataset.theme")
            if cur != target:
                await self.choose_theme(target, via_js=True)
                await self.wait(f"document.documentElement.dataset.theme === {json.dumps(target)}")

        async def pick_project_color_via_settings(color_id: str):
            await self.open_project_page_popup()
            await self.click("#pp-tab-btn-settings")
            await self.visible("#pp-color-picker")
            await self.click(f'#pp-color-picker [data-color-swatch="{color_id}"]')
            await self.wait(
                f"document.documentElement.dataset.projectAccent === {json.dumps(color_id)} && "
                f"q('#pp-color-picker [data-color-swatch=\"{color_id}\"]')?.getAttribute('aria-checked') === 'true'"
            )

        async def settle_theme_transitions():
            await self.cdp.eval_js("""(async () => {
                await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
                const anims = document.getAnimations().filter((a) => {
                    const t = a.effect?.getComputedTiming?.();
                    return t && Number.isFinite(t.iterations);
                });
                await Promise.all(anims.map((a) => a.finished.catch(() => {})));
                await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
            })()""")

        async def read_theme_and_accent_metrics(user_msg_id: str):
            await settle_theme_transitions()
            return await self.cdp.eval_js(f"""(() => {{
                const root = document.documentElement;
                const rootStyle = getComputedStyle(root);
                const bubble = document.querySelector('[data-msg-id={user_msg_id}] .msg-bubble');
                const composer = document.getElementById('composer-box');
                const sendBtn = document.getElementById('btn-send');
                const switcherDot = document.getElementById('project-switcher-dot');
                const pinnedDots = [...document.querySelectorAll('#pinned-projects-list [data-project-color-dot]')].map(d => d.dataset.projectColor);
                return {{
                    theme: root.dataset.theme,
                    accent: root.dataset.projectAccent,
                    bgVar: rootStyle.getPropertyValue('--bg').trim(),
                    bgComputed: getComputedStyle(document.body).backgroundColor,
                    metaThemeColor: document.getElementById('meta-theme-color').content,
                    bubbleBg: bubble ? getComputedStyle(bubble).backgroundColor : null,
                    bubbleBorder: bubble ? getComputedStyle(bubble).borderColor : null,
                    composerBorder: getComputedStyle(composer).borderColor,
                    composerShadow: getComputedStyle(composer).boxShadow,
                    sendReady: sendBtn.classList.contains('is-ready'),
                    sendBg: getComputedStyle(sendBtn).backgroundColor,
                    sendFg: getComputedStyle(sendBtn).color,
                    switcherDotColor: switcherDot?.dataset.projectColor || '',
                    pinnedDots,
                    docOverflow: root.scrollWidth - innerWidth,
                    appOverflow: document.getElementById('app').scrollWidth - innerWidth,
                }};
            }})()""")

        # 1. Assign Demo Integrations -> pine via Project Settings, verify SQLite persistence + cross-device reload!
        await set_theme("light")
        await pick_project_color_via_settings("pine")
        await self.wait("q('#pp-color-auto')?.disabled === false && q('#pp-color-auto')?.getAttribute('aria-pressed') === 'false'")
        await save_shot("theme-settings-picker-light")
        await self.close_project_page_popup()

        # Wait until PATCH /api/projects/{pid1} has committed pine in SQLite.
        deadline = time.monotonic() + 5.0
        while self.api(f"/api/projects/{pid1}")["project"]["theme_color"] != "pine":
            if time.monotonic() >= deadline:
                self.fail(f"Expected pine persisted in SQLite for {pid1}, got {self.api(f'/api/projects/{pid1}')['project']}")
            await asyncio.sleep(0.05)

        # Cross-device simulation: clear ALL localStorage and cold reload; server theme_color must restore pine!
        await self.cdp.eval_js("localStorage.clear()")
        await self.cdp.reload()
        await self.wait("q('[data-msg-id=msg_p1_u1] .msg-bubble') && document.documentElement.dataset.projectAccent === 'pine'")
        self.assertEqual(
            await self.cdp.eval_js(f"JSON.parse(localStorage.getItem('terrace_project_colors') || '{{}}')[{json.dumps(pid1)}]"),
            "pine",
        )

        # Live cross-tab/device WS sync: out-of-band PATCH updates active browser accent + prepaint cache immediately.
        self.api(f"/api/projects/{pid1}", "PATCH", {"theme_color": "teal"})
        await self.wait(
            "document.documentElement.dataset.projectAccent === 'teal' && "
            f"JSON.parse(localStorage.getItem('terrace_project_colors') || '{{}}')[{json.dumps(pid1)}] === 'teal'"
        )
        self.api(f"/api/projects/{pid1}", "PATCH", {"theme_color": "pine"})
        await self.wait(
            "document.documentElement.dataset.projectAccent === 'pine' && "
            f"JSON.parse(localStorage.getItem('terrace_project_colors') || '{{}}')[{json.dumps(pid1)}] === 'pine'"
        )

        # Verify empty composer send button stays calm neutral, then lights up with pine accent when typing.
        empty_light_pine = await read_theme_and_accent_metrics("msg_p1_u1")
        self.assertEqual(empty_light_pine["theme"], "light", empty_light_pine)
        self.assertEqual(empty_light_pine["bgVar"], "#ffffff", empty_light_pine)
        self.assertEqual(empty_light_pine["bgComputed"], "rgb(255, 255, 255)", empty_light_pine)
        self.assertEqual(empty_light_pine["metaThemeColor"], "#ffffff", empty_light_pine)
        self.assertEqual(empty_light_pine["accent"], "pine", empty_light_pine)
        self.assertEqual(empty_light_pine["bubbleBg"], "rgb(230, 241, 233)", empty_light_pine)
        self.assertFalse(empty_light_pine["sendReady"], empty_light_pine)
        self.assertEqual(empty_light_pine["switcherDotColor"], "pine", empty_light_pine)
        self.assertEqual(len(empty_light_pine["pinnedDots"]), 3, empty_light_pine)
        self.assertLessEqual(empty_light_pine["docOverflow"], 0, empty_light_pine)

        await self.fill("#composer-input", "Follow up on label service settings")
        await self.focus("#composer-input")
        await self.wait("q('#btn-send').classList.contains('is-ready')")
        light_pine = await read_theme_and_accent_metrics("msg_p1_u1")
        self.assertTrue(light_pine["sendReady"], light_pine)
        self.assertEqual(light_pine["sendBg"], "rgb(45, 106, 71)", light_pine)
        self.assertNotEqual(light_pine["sendBg"], empty_light_pine["sendBg"])
        self.assertNotEqual(light_pine["composerBorder"], empty_light_pine["composerBorder"])
        await self.assert_swipe_layout(1440, 900)
        await save_shot("theme-desktop-light-pine")

        # 2. Switch to Dark mode on Demo Integrations (pine): verify #191919 neutral dark & #213024 green bubble + accent.
        await set_theme("dark")
        await self.focus("#composer-input")
        dark_pine = await read_theme_and_accent_metrics("msg_p1_u1")
        self.assertEqual(dark_pine["theme"], "dark", dark_pine)
        self.assertEqual(dark_pine["bgVar"], "#191919", dark_pine)
        self.assertEqual(dark_pine["bgComputed"], "rgb(25, 25, 25)", dark_pine)
        self.assertEqual(dark_pine["metaThemeColor"], "#191919", dark_pine)
        self.assertEqual(dark_pine["accent"], "pine", dark_pine)
        self.assertEqual(dark_pine["bubbleBg"], "rgb(33, 48, 36)", dark_pine)
        self.assertEqual(dark_pine["sendBg"], "rgb(91, 176, 122)", dark_pine)
        self.assertLessEqual(dark_pine["docOverflow"], 0, dark_pine)
        await self.assert_swipe_layout(1440, 900)
        await save_shot("theme-desktop-dark-pine")

        # Verify split-view Worker pane ALSO inherits project bubble + composer send/preview accents.
        await self.click(f'#worker-list [data-thread-id="{worker1}"]')
        await self.wait("q('#worker-pane [data-msg-id=msg_w1_u1] .msg-bubble')")
        await self.fill("#worker-composer-input", "Run one more verification pass")
        await self.focus("#worker-composer-input")
        await self.click("#worker-btn-composer-md")
        await self.click("#worker-btn-composer-preview")
        await settle_theme_transitions()
        worker_metrics = await self.cdp.eval_js("""(() => {
            const bubble = document.querySelector('#worker-pane [data-msg-id=msg_w1_u1] .msg-bubble');
            const sendBtn = document.getElementById('worker-btn-send');
            const previewBtn = document.getElementById('worker-btn-composer-preview');
            return {
                bubbleBg: getComputedStyle(bubble).backgroundColor,
                sendReady: sendBtn.classList.contains('is-ready'),
                sendBg: getComputedStyle(sendBtn).backgroundColor,
                previewActive: previewBtn.classList.contains('is-active') && previewBtn.getAttribute('aria-pressed') === 'true',
                previewColor: getComputedStyle(previewBtn).color,
            };
        })()""")
        self.assertEqual(worker_metrics["bubbleBg"], "rgb(33, 48, 36)", worker_metrics)
        self.assertTrue(worker_metrics["sendReady"], worker_metrics)
        self.assertEqual(worker_metrics["sendBg"], "rgb(91, 176, 122)", worker_metrics)
        self.assertTrue(worker_metrics["previewActive"], worker_metrics)
        self.assertEqual(worker_metrics["previewColor"], "rgb(91, 176, 122)", worker_metrics)
        await self.click("#worker-btn-composer-preview")
        await self.click("#worker-btn-composer-md")
        await self.click("#btn-close-worker-pane")
        await self.wait("q('#worker-pane').hidden")

        # 3. Switch to Demo Metrics -> assign stone via Project Settings, verify neutral Light & Dark bubbles/accents.
        await self.click(f'#pinned-projects-list [data-project-id="{pid2}"] .pinned-project-select')
        await self.wait("q('[data-msg-id=msg_p2_u1] .msg-bubble')")
        await pick_project_color_via_settings("stone")
        await self.close_project_page_popup()
        await set_theme("light")
        await self.fill("#composer-input", "Confirm the second sample worker count")
        await self.focus("#composer-input")
        await self.wait("q('#btn-send').classList.contains('is-ready')")
        light_stone = await read_theme_and_accent_metrics("msg_p2_u1")
        self.assertEqual(light_stone["accent"], "stone", light_stone)
        self.assertEqual(light_stone["bubbleBg"], "rgb(239, 240, 242)", light_stone)
        self.assertEqual(light_stone["sendBg"], "rgb(63, 63, 70)", light_stone)
        self.assertNotEqual(light_stone["bubbleBg"], light_pine["bubbleBg"])
        self.assertNotEqual(light_stone["sendBg"], light_pine["sendBg"])
        await self.assert_swipe_layout(1440, 900)
        await save_shot("theme-desktop-light-stone")

        # 4. Switch to Demo Telemetry -> assign blue via Project Page popup -> Settings + rapid ArrowRight -> blue coalescing.
        await self.click(f'#pinned-projects-list [data-project-id="{pid3}"] .pinned-project-select')
        await self.wait("q('[data-msg-id=msg_p3_u1] .msg-bubble')")
        await self.open_project_page_popup(pid3, from_pinned=True)
        await self.click("#pp-tab-btn-settings")
        await self.visible("#pp-color-picker")
        await self.click('#pp-color-picker [data-color-swatch="blue"]')
        await self.wait("document.documentElement.dataset.projectAccent === 'blue'")
        await self.cdp.eval_js("""(() => {
            const btn = document.querySelector('#pp-color-picker [data-color-swatch="blue"]');
            btn.focus();
            btn.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true }));
        })()""")
        await self.wait("document.documentElement.dataset.projectAccent === 'indigo'")
        await self.click('#pp-color-picker [data-color-swatch="blue"]')
        await self.wait("document.documentElement.dataset.projectAccent === 'blue'")
        deadline = time.monotonic() + 5.0
        while self.api(f"/api/projects/{pid3}")["project"]["theme_color"] != "blue":
            if time.monotonic() >= deadline:
                self.fail(f"Expected blue persisted in SQLite for {pid3}, got {self.api(f'/api/projects/{pid3}')['project']}")
            await asyncio.sleep(0.05)
        await self.close_project_page_popup()

        await self.fill("#composer-input", "Run latency benchmark suite")
        await self.focus("#composer-input")
        await self.wait("q('#btn-send').classList.contains('is-ready')")
        light_blue = await read_theme_and_accent_metrics("msg_p3_u1")
        self.assertEqual(light_blue["accent"], "blue", light_blue)
        self.assertEqual(light_blue["bubbleBg"], "rgb(232, 240, 254)", light_blue)
        self.assertEqual(light_blue["sendBg"], "rgb(37, 99, 235)", light_blue)
        self.assertNotEqual(light_blue["bubbleBg"], light_pine["bubbleBg"])
        self.assertNotEqual(light_blue["sendBg"], light_pine["sendBg"])
        self.assertNotEqual(light_blue["composerBorder"], light_pine["composerBorder"])
        await save_shot("theme-desktop-light-blue")

        await set_theme("dark")
        await self.focus("#composer-input")
        dark_blue = await read_theme_and_accent_metrics("msg_p3_u1")
        self.assertEqual(dark_blue["accent"], "blue", dark_blue)
        self.assertEqual(dark_blue["bubbleBg"], "rgb(30, 42, 58)", dark_blue)
        self.assertEqual(dark_blue["sendBg"], "rgb(96, 165, 250)", dark_blue)
        self.assertNotEqual(dark_blue["bubbleBg"], dark_pine["bubbleBg"])
        self.assertNotEqual(dark_blue["sendBg"], dark_pine["sendBg"])
        await save_shot("theme-desktop-dark-blue")

        # Switch back to Demo Integrations (pine) and verify dynamic switch back + Mobile 390x844 zero overflow.
        await self.click(f'#pinned-projects-list [data-project-id="{pid1}"] .pinned-project-select')
        await self.wait("document.documentElement.dataset.projectAccent === 'pine' && q('[data-msg-id=msg_p1_u1] .msg-bubble')")
        await self.cdp.set_viewport(390, 844, mobile=True)
        await self.wait("innerWidth === 390")
        mobile_dark_pine = await read_theme_and_accent_metrics("msg_p1_u1")
        self.assertEqual(mobile_dark_pine["theme"], "dark", mobile_dark_pine)
        self.assertEqual(mobile_dark_pine["accent"], "pine", mobile_dark_pine)
        self.assertEqual(mobile_dark_pine["bubbleBg"], "rgb(33, 48, 36)", mobile_dark_pine)
        self.assertLessEqual(mobile_dark_pine["docOverflow"], 0, mobile_dark_pine)
        self.assertLessEqual(mobile_dark_pine["appOverflow"], 0, mobile_dark_pine)
        await self.assert_swipe_layout(390, 844)
        await save_shot("theme-mobile-dark-pine")

        # 5. Reset Demo Integrations back to Auto via Project Settings and verify persistence across localStorage.clear() + reload!
        await self.cdp.set_viewport(1440, 900, mobile=False)
        await self.wait("innerWidth === 1440")
        await self.open_project_page_popup(pid1, from_pinned=True)
        await self.click("#pp-tab-btn-settings")
        await self.visible("#pp-color-picker")
        await self.wait("q('#pp-color-auto')?.disabled === false")
        await self.click("#pp-color-auto")
        await self.wait("q('#pp-color-auto')?.disabled === true && q('#pp-color-auto')?.getAttribute('aria-pressed') === 'true'")
        expected_auto_accent = await self.cdp.eval_js("document.documentElement.dataset.projectAccent")
        deadline = time.monotonic() + 5.0
        while self.api(f"/api/projects/{pid1}")["project"]["theme_color"] != "":
            if time.monotonic() >= deadline:
                self.fail(f"Expected Auto ('') persisted in SQLite for {pid1}")
            await asyncio.sleep(0.05)
        await self.close_project_page_popup()
        # Even with stale localStorage or cleared localStorage, Auto ('') stays authoritative across reload.
        await self.cdp.eval_js("localStorage.clear()")
        await self.cdp.reload()
        await self.wait(
            f"q('[data-msg-id=msg_p1_u1] .msg-bubble') && "
            f"document.documentElement.dataset.projectAccent === {json.dumps(expected_auto_accent)}"
        )
        self.assertIsNone(
            await self.cdp.eval_js(f"JSON.parse(localStorage.getItem('terrace_project_colors') || '{{}}')[{json.dumps(pid1)}] ?? null")
        )

        # 6. Create a new project with a selected swatch (rose) in #modal-project (and verify Cancel resets draft color).
        new_repo = self.scan / "rose-project"
        new_repo.mkdir(parents=True, exist_ok=True)
        await self.click("#btn-new-project")
        await self.visible("#modal-project")
        await self.click('#pf-color-picker [data-color-swatch="amber"]')
        await self.wait("q('#pf-color-picker [data-color-swatch=\"amber\"]')?.getAttribute('aria-checked') === 'true'")
        await self.click('#modal-project .modal-close')
        await self.wait("q('#modal-project').classList.contains('hidden')")

        await self.click("#btn-new-project")
        await self.visible("#modal-project")
        await self.wait("q('#pf-color-auto')?.getAttribute('aria-pressed') === 'true' && q('#pf-color-auto')?.disabled === true")
        await self.fill("#pf-name", "Rose Studio")
        await self.fill("#pf-workspace", str(new_repo))
        await self.click('#pf-color-picker [data-color-swatch="rose"]')
        await self.wait("q('#pf-color-picker [data-color-swatch=\"rose\"]')?.getAttribute('aria-checked') === 'true'")
        await self.click('#project-form button[type="submit"]')
        await self.wait(
            "q('#modal-project').classList.contains('hidden') && "
            "q('#project-switcher-name')?.textContent === 'Rose Studio' && "
            "document.documentElement.dataset.projectAccent === 'rose'"
        )
        created_projects = [p for p in self.api("/api/projects")["projects"] if p["name"] == "Rose Studio"]
        self.assertEqual(len(created_projects), 1, created_projects)
        self.assertEqual(created_projects[0]["theme_color"], "rose", created_projects[0])
        rose_pid = created_projects[0]["id"]
        rose_coord = self.api(f"/api/projects/{rose_pid}")["threads"][0]["id"]
        await self.wait(f"location.hash === '#thread/{rose_coord}'")
        await self.cdp.eval_js("localStorage.clear()")
        await self.cdp.reload()
        await self.wait(
            "q('#conn-dot.ok') && "
            "q('#project-switcher-name')?.textContent === 'Rose Studio' && "
            "document.documentElement.dataset.projectAccent === 'rose'"
        )
        self.assertEqual(
            await self.cdp.eval_js(f"JSON.parse(localStorage.getItem('terrace_project_colors') || '{{}}')[{json.dumps(rose_pid)}]"),
            "rose",
        )

        # 7. Verify Project Settings swatch PATCH failure rolls back accent + picker + cache and shows toast.
        await self.open_project_page_popup(rose_pid)
        await self.click("#pp-tab-btn-settings")
        await self.visible("#pp-color-picker")
        await self.cdp.eval_js("""(() => {
            const origFetch = window.fetch;
            window.__restoreThemeFetch = () => { window.fetch = origFetch; };
            window.fetch = async (url, opts) => {
                if (opts?.method === 'PATCH' && String(url).startsWith('/api/projects/')) {
                    window.fetch = origFetch;
                    return new Response(JSON.stringify({ detail: 'Simulated save failure' }), {
                        status: 500,
                        headers: { 'Content-Type': 'application/json' },
                    });
                }
                return origFetch(url, opts);
            };
        })()""")
        await self.click('#pp-color-picker [data-color-swatch="amber"]')
        await self.wait(
            "document.documentElement.dataset.projectAccent === 'rose' && "
            "q('#pp-color-picker [data-color-swatch=\"rose\"]')?.getAttribute('aria-checked') === 'true' && "
            "q('#toast-container')?.textContent.includes('Simulated save failure')"
        )
        self.assertEqual(
            await self.cdp.eval_js(f"JSON.parse(localStorage.getItem('terrace_project_colors') || '{{}}')[{json.dumps(rose_pid)}]"),
            "rose",
        )

    async def test_theme_picker_follow_system_light_dark(self):
        project = self.new_project("Theme Picker Studio")
        coord = project["coordinator"]["id"]
        self.seed_unread_transcript(coord, [
            ("msg_tp_u1", "user", "Verify Follow system, Light, and Dark theme transitions.", []),
            ("msg_tp_a1", "assistant", "Theme picker supports live `prefers-color-scheme` sync and flash-free prepaint.", []),
        ])

        screenshot_dir = os.environ.get("TERRACE_THEME_SCREENSHOT_DIR")
        if screenshot_dir:
            Path(screenshot_dir).mkdir(parents=True, exist_ok=True)

        async def save_shot(name: str) -> None:
            if not screenshot_dir:
                return
            await asyncio.sleep(0.18)
            shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
            (Path(screenshot_dir) / f"{name}.png").write_bytes(base64.b64decode(shot["data"]))

        async def set_os_theme(scheme: str) -> None:
            await self.cdp.send("Emulation.setEmulatedMedia", {
                "features": [{"name": "prefers-color-scheme", "value": scheme}],
            })

        async def theme_state():
            return await self.cdp.eval_js("""(() => {
                const root = document.documentElement;
                const btn = document.getElementById('btn-theme');
                const visibleIcons = [...btn.querySelectorAll('.theme-icon')]
                    .filter(el => getComputedStyle(el).display !== 'none')
                    .map(el => [...el.classList].find(c => c.startsWith('theme-icon-')));
                return {
                    pref: root.dataset.themePref,
                    theme: root.dataset.theme,
                    meta: document.getElementById('meta-theme-color').content,
                    bg: getComputedStyle(document.body).backgroundColor,
                    stored: localStorage.getItem('terrace_theme'),
                    title: btn.title,
                    ariaLabel: btn.getAttribute('aria-label'),
                    expanded: btn.getAttribute('aria-expanded'),
                    visibleIcons,
                };
            })()""")

        async def assert_menu_bounds(width: int, height: int):
            metrics = await self.cdp.eval_js("""(() => {
                const menu = document.getElementById('theme-picker-menu');
                const sidebar = document.getElementById('sidebar');
                const mr = menu.getBoundingClientRect();
                const sr = sidebar.getBoundingClientRect();
                const opts = [...menu.querySelectorAll('[role="menuitemradio"]')];
                return {
                    open: !menu.classList.contains('hidden') && menu.checkVisibility(),
                    count: opts.length,
                    prefs: opts.map(o => o.dataset.themePref),
                    labels: opts.map(o => o.textContent.trim()),
                    checked: opts.filter(o => o.getAttribute('aria-checked') === 'true').map(o => o.dataset.themePref),
                    inSidebar: mr.left >= sr.left - 0.5 && mr.right <= sr.right + 0.5,
                    inViewport: mr.left >= 0 && mr.right <= innerWidth + 0.5 && mr.top >= 0 && mr.bottom <= innerHeight + 0.5,
                    menuOverflow: menu.scrollWidth - menu.clientWidth,
                    docOverflow: document.documentElement.scrollWidth - innerWidth,
                };
            })()""")
            self.assertTrue(metrics["open"], metrics)
            self.assertEqual(metrics["count"], 3, metrics)
            self.assertEqual(metrics["prefs"], ["system", "light", "dark"], metrics)
            self.assertTrue(metrics["inSidebar"], (width, height, metrics))
            self.assertTrue(metrics["inViewport"], (width, height, metrics))
            self.assertEqual(metrics["menuOverflow"], 0, metrics)
            self.assertEqual(metrics["docOverflow"], 0, metrics)
            return metrics

        # Record head prepaint state right when the stylesheet link enters <head>.
        await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": """(() => {
            const observer = new MutationObserver(() => {
                if (!document.head?.querySelector('link[rel=stylesheet]')) return;
                window.themeAtStylesheet = [
                    document.documentElement.dataset.themePref,
                    document.documentElement.dataset.theme,
                    document.getElementById('meta-theme-color').content,
                ];
                observer.disconnect();
            });
            observer.observe(document, {childList: true, subtree: true});
        })()"""})

        # 1. Cold startup with default "system" + OS Dark, then live OS flips (Dark -> Light -> Dark) without reload.
        await set_os_theme("dark")
        await self.open(1440, 900, mobile=False, thread=coord)
        self.assertEqual(await self.cdp.eval_js("window.themeAtStylesheet"), ["system", "dark", "#191919"])
        st = await theme_state()
        self.assertEqual((st["pref"], st["theme"], st["meta"], st["bg"], st["stored"]),
                         ("system", "dark", "#191919", "rgb(25, 25, 25)", None), st)
        self.assertEqual(st["visibleIcons"], ["theme-icon-system"], st)
        self.assertEqual(st["title"], "Theme: Follow system", st)
        self.assertEqual(st["ariaLabel"], "Theme: Follow system", st)

        await set_os_theme("light")
        await self.wait("document.documentElement.dataset.theme === 'light' && document.getElementById('meta-theme-color').content === '#ffffff'")
        st = await theme_state()
        self.assertEqual((st["pref"], st["theme"], st["meta"], st["bg"]),
                         ("system", "light", "#ffffff", "rgb(255, 255, 255)"), st)

        # Reload while OS is Light -> cold startup prepaint resolves system -> light.
        await self.cdp.reload()
        await self.visible("#composer-wrap")
        await self.cdp.eval_js("window.TerraceI18n.setLang('en')")
        self.assertEqual(await self.cdp.eval_js("window.themeAtStylesheet"), ["system", "light", "#ffffff"])

        await set_os_theme("dark")
        await self.wait("document.documentElement.dataset.theme === 'dark' && document.getElementById('meta-theme-color').content === '#191919'")

        # 2. Open 3-option picker on Desktop Dark, inspect layout, select explicit Light -> holds Light while OS is Dark & across reload.
        await self.click("#btn-theme")
        await self.visible("#theme-picker-menu")
        menu_info = await assert_menu_bounds(1440, 900)
        self.assertEqual(menu_info["labels"], ["Follow system", "Light", "Dark"], menu_info)
        self.assertEqual(menu_info["checked"], ["system"], menu_info)
        await save_shot("desktop-dark-theme-picker")

        await self.click('#theme-picker-menu [data-theme-pref="light"]')
        await self.wait("q('#theme-picker-menu').classList.contains('hidden') && document.documentElement.dataset.theme === 'light'")
        self.assertTrue(await self.cdp.eval_js("document.activeElement?.id === 'btn-theme'"))
        st = await theme_state()
        self.assertEqual((st["pref"], st["theme"], st["meta"], st["stored"], st["visibleIcons"], st["title"]),
                         ("light", "light", "#ffffff", "light", ["theme-icon-light"], "Theme: Light"), st)

        # Flip OS Light -> Dark while explicit Light is set: must stay Light!
        await set_os_theme("light")
        await set_os_theme("dark")
        await asyncio.sleep(0.1)
        self.assertEqual(await self.cdp.eval_js("document.documentElement.dataset.theme"), "light")
        await self.cdp.reload()
        await self.visible("#composer-wrap")
        await self.cdp.eval_js("window.TerraceI18n.setLang('en')")
        self.assertEqual(await self.cdp.eval_js("window.themeAtStylesheet"), ["light", "light", "#ffffff"])

        # Open popover on Desktop Light for visual verification, then click outside to dismiss.
        await self.click("#btn-theme")
        await self.visible("#theme-picker-menu")
        menu_info = await assert_menu_bounds(1440, 900)
        self.assertEqual(menu_info["checked"], ["light"], menu_info)
        await save_shot("desktop-light-theme-picker")
        await self.click(".brand-title")
        await self.wait("q('#theme-picker-menu').classList.contains('hidden') && q('#btn-theme').getAttribute('aria-expanded') === 'false'")
        self.assertEqual(await self.cdp.eval_js("document.documentElement.dataset.themePref"), "light")

        # 3. Full keyboard navigation (ArrowDown / ArrowUp / Home / End / Escape / Enter / Space).
        await self.focus("#btn-theme")
        await self.press("ArrowDown", 40)
        await self.wait("q('#theme-picker-menu:not(.hidden)') && document.activeElement?.dataset.themePref === 'light'")
        await self.press("ArrowDown", 40)
        await self.wait("document.activeElement?.dataset.themePref === 'dark'")
        await self.press("Home", 36)
        await self.wait("document.activeElement?.dataset.themePref === 'system'")
        await self.press("End", 35)
        await self.wait("document.activeElement?.dataset.themePref === 'dark'")
        await self.press("ArrowUp", 38)
        await self.wait("document.activeElement?.dataset.themePref === 'light'")
        await self.press("Escape", 27)
        await self.wait("q('#theme-picker-menu').classList.contains('hidden') && document.activeElement?.id === 'btn-theme'")

        # Open via ArrowUp (focuses last item: dark) and select with Enter.
        await self.press("ArrowUp", 38)
        await self.wait("q('#theme-picker-menu:not(.hidden)') && document.activeElement?.dataset.themePref === 'dark'")
        await self.press("Enter", 13)
        await self.wait("q('#theme-picker-menu').classList.contains('hidden') && document.documentElement.dataset.themePref === 'dark'")
        self.assertTrue(await self.cdp.eval_js("document.activeElement?.id === 'btn-theme'"))
        st = await theme_state()
        self.assertEqual((st["pref"], st["theme"], st["meta"], st["stored"], st["visibleIcons"], st["title"]),
                         ("dark", "dark", "#191919", "dark", ["theme-icon-dark"], "Theme: Dark"), st)

        # Flip OS to Light: explicit Dark holds Dark live AND across reload.
        await set_os_theme("light")
        await asyncio.sleep(0.1)
        self.assertEqual(await self.cdp.eval_js("document.documentElement.dataset.theme"), "dark")
        await self.cdp.reload()
        await self.visible("#composer-wrap")
        await self.cdp.eval_js("window.TerraceI18n.setLang('en')")
        self.assertEqual(await self.cdp.eval_js("window.themeAtStylesheet"), ["dark", "dark", "#191919"])

        # 4. Select "system" via Space key -> immediately re-syncs to live OS (Light) and persists "system" across reload.
        await self.focus("#btn-theme")
        await self.press("ArrowDown", 40)
        await self.wait("q('#theme-picker-menu:not(.hidden)')")
        await self.press("Home", 36)
        await self.wait("document.activeElement?.dataset.themePref === 'system'")
        for kind in ("rawKeyDown", "keyUp"):
            await self.cdp.send("Input.dispatchKeyEvent", {
                "type": kind, "key": " ", "code": "Space", "windowsVirtualKeyCode": 32,
            })
        await self.wait("q('#theme-picker-menu').classList.contains('hidden') && document.documentElement.dataset.themePref === 'system'")
        self.assertTrue(await self.cdp.eval_js("document.activeElement?.id === 'btn-theme'"))
        st = await theme_state()
        self.assertEqual((st["pref"], st["theme"], st["meta"], st["stored"]),
                         ("system", "light", "#ffffff", "system"), st)

        await set_os_theme("dark")
        await self.wait("document.documentElement.dataset.theme === 'dark'")
        await self.cdp.reload()
        await self.visible("#composer-wrap")
        await self.cdp.eval_js("window.TerraceI18n.setLang('en')")
        self.assertEqual(await self.cdp.eval_js("window.themeAtStylesheet"), ["system", "dark", "#191919"])
        self.assertEqual(await self.cdp.eval_js("localStorage.getItem('terrace_theme')"), "system")
        await set_os_theme("light")
        await self.wait("document.documentElement.dataset.theme === 'light'")

        # 5. Slash commands: /theme dark, /theme system, /theme light, and bare /theme with localized EN & ZH toasts.
        await self.fill("#composer-input", "/theme dark")
        await self.press("Enter", 13)
        await self.wait("document.documentElement.dataset.themePref === 'dark' && document.documentElement.dataset.theme === 'dark'")
        await self.wait("q('#toast-container')?.textContent.includes('Theme: Dark')")

        await self.fill("#composer-input", "/theme system")
        await self.press("Enter", 13)
        await self.wait("document.documentElement.dataset.themePref === 'system' && document.documentElement.dataset.theme === 'light'")
        await self.wait("q('#toast-container')?.textContent.includes('Theme: Follow system')")

        await self.fill("#composer-input", "/theme")
        await self.press("Enter", 13)
        await self.wait("document.documentElement.dataset.themePref === 'dark' && document.documentElement.dataset.theme === 'dark'")

        await self.fill("#composer-input", "/theme system")
        await self.press("Enter", 13)
        await self.wait("document.documentElement.dataset.themePref === 'system' && document.documentElement.dataset.theme === 'light'")

        # 6. ZH localization (including localized ZH slash toasts) & Mobile 390x844 sidebar drawer (Light ZH + Dark EN).
        await self.toggle_language()
        await self.wait("document.documentElement.lang === 'zh-CN' && q('#btn-theme').title === '主题：跟随系统'")
        await self.cdp.eval_js("document.getElementById('toast-container').replaceChildren()")
        await self.fill("#composer-input", "/theme dark")
        await self.press("Enter", 13)
        await self.wait("document.documentElement.dataset.themePref === 'dark' && q('#toast-container')?.textContent.includes('主题：深色')")
        await self.fill("#composer-input", "/theme 跟随系统")
        await self.press("Enter", 13)
        await self.wait("document.documentElement.dataset.themePref === 'system' && document.documentElement.dataset.theme === 'light' && q('#toast-container')?.textContent.includes('主题：跟随系统')")

        await self.cdp.set_viewport(390, 844, mobile=True)
        await self.open_phone_sidebar()
        await self.click("#btn-theme", touch=True)
        await self.visible("#theme-picker-menu")
        zh_menu = await assert_menu_bounds(390, 844)
        self.assertEqual(zh_menu["labels"], ["跟随系统", "浅色", "深色"], zh_menu)
        self.assertEqual(zh_menu["checked"], ["system"], zh_menu)
        await save_shot("mobile-light-zh-theme-picker")

        await self.click('#theme-picker-menu [data-theme-pref="dark"]', touch=True)
        await self.wait("q('#theme-picker-menu').classList.contains('hidden') && document.documentElement.dataset.theme === 'dark'")
        self.assertEqual(await self.cdp.eval_js("document.getElementById('btn-theme').title"), "主题：深色")

        await self.toggle_language(touch=True)
        await self.wait("document.documentElement.lang === 'en' && q('#btn-theme').title === 'Theme: Dark'")
        await self.click("#btn-theme", touch=True)
        await self.visible("#theme-picker-menu")
        en_mobile_menu = await assert_menu_bounds(390, 844)
        self.assertEqual(en_mobile_menu["checked"], ["dark"], en_mobile_menu)
        await save_shot("mobile-dark-en-theme-picker")

        await self.click('#theme-picker-menu [data-theme-pref="system"]', touch=True)
        await self.wait("q('#theme-picker-menu').classList.contains('hidden') && document.documentElement.dataset.theme === 'light'")
        self.assertEqual(await self.cdp.eval_js("document.getElementById('btn-theme').title"), "Theme: Follow system")

    async def test_project_running_badge_uses_per_project_accent(self):
        """Each project's .project-running-count pill must use its own accent color in Pinned Projects & Project Switcher."""
        shot_dir_raw = os.environ.get("TERRACE_RUNNING_BADGE_SHOT_DIR", "").strip()
        shot_dir = Path(shot_dir_raw) if shot_dir_raw else None
        if shot_dir:
            shot_dir.mkdir(parents=True, exist_ok=True)

        async def save_shot(name: str):
            if not shot_dir:
                return
            await self.cdp.eval_js("document.fonts.ready.then(() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r))))")
            await asyncio.sleep(0.18)
            res = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
            (shot_dir / f"{name}.png").write_bytes(base64.b64decode(res["data"]))

        expected_palette = {
            "light": {
                "pine": ("rgb(45, 106, 71)", "rgba(45, 106, 71, 0.1)"),
                "blue": ("rgb(37, 99, 235)", "rgba(37, 99, 235, 0.09)"),
                "indigo": ("rgb(79, 70, 229)", "rgba(79, 70, 229, 0.09)"),
                "violet": ("rgb(124, 58, 237)", "rgba(124, 58, 237, 0.09)"),
                "rose": ("rgb(200, 50, 84)", "rgba(200, 50, 84, 0.09)"),
                "amber": ("rgb(180, 83, 9)", "rgba(180, 83, 9, 0.1)"),
                "teal": ("rgb(15, 118, 110)", "rgba(15, 118, 110, 0.1)"),
                "stone": ("rgb(63, 63, 70)", "rgba(63, 63, 70, 0.08)"),
                "__attention__": ("rgb(180, 83, 9)", "rgba(180, 83, 9, 0.11)"),
            },
            "dark": {
                "pine": ("rgb(91, 176, 122)", "rgba(91, 176, 122, 0.15)"),
                "blue": ("rgb(96, 165, 250)", "rgba(96, 165, 250, 0.15)"),
                "indigo": ("rgb(129, 140, 248)", "rgba(129, 140, 248, 0.16)"),
                "violet": ("rgb(167, 139, 250)", "rgba(167, 139, 250, 0.16)"),
                "rose": ("rgb(240, 123, 151)", "rgba(240, 123, 151, 0.16)"),
                "amber": ("rgb(229, 163, 82)", "rgba(229, 163, 82, 0.16)"),
                "teal": ("rgb(62, 184, 173)", "rgba(62, 184, 173, 0.15)"),
                "stone": ("rgb(161, 161, 170)", "rgba(161, 161, 170, 0.15)"),
                "__attention__": ("rgb(229, 169, 60)", "rgba(229, 169, 60, 0.16)"),
            },
        }

        specs = [
            ("Rose Active", "rose", True, 1, 0),
            ("Pine Studio", "pine", True, 2, 1),
            ("Indigo Core", "indigo", True, 1, 0),
            ("Amber Forge", "amber", True, 3, 0),
            ("Stone Ops", "stone", True, 1, 0),
            ("Teal Relay", "teal", False, 1, 0),
        ]
        created = {}
        for name, color, pinned, running_n, waiting_n in specs:
            entry = self.new_project(name)
            pid = entry["project"]["id"]
            coord_id = entry["coordinator"]["id"]
            self.api(f"/api/projects/{pid}", "PATCH", {"pinned": pinned, "theme_color": color})
            if running_n >= 1:
                self.api(f"/api/threads/{coord_id}", "PATCH", {"status": "running"})
            for idx in range(running_n - 1):
                w = self.api(f"/api/projects/{pid}/threads", "POST", {
                    "title": f"{name} worker {idx + 1}", "workspace_mode": "shared", "auto_start": False,
                })["thread"]["id"]
                self.api(f"/api/threads/{w}", "PATCH", {"status": "running"})
            for idx in range(waiting_n):
                w = self.api(f"/api/projects/{pid}/threads", "POST", {
                    "title": f"{name} approval {idx + 1}", "workspace_mode": "shared", "auto_start": False,
                })["thread"]["id"]
                self.api(f"/api/threads/{w}", "PATCH", {"status": "waiting_user"})
            created[color] = {
                "id": pid, "coord": coord_id, "pinned": pinned,
                "running": str(running_n), "waiting": str(waiting_n) if waiting_n else "",
            }

        await self.cdp.send("Emulation.setEmulatedMedia", {
            "features": [{"name": "prefers-color-scheme", "value": "light"}],
        })
        await self.open(1440, 900, mobile=False, thread=created["rose"]["coord"])
        await self.wait(
            "document.documentElement.dataset.projectAccent === 'rose' && "
            "document.querySelectorAll('#pinned-projects-list .project-running-count').length === 5"
        )

        async def set_theme(target: str):
            cur = await self.cdp.eval_js("document.documentElement.dataset.theme")
            if cur != target:
                await self.choose_theme(target, via_js=True)
                await self.wait(f"document.documentElement.dataset.theme === {json.dumps(target)}")
            await asyncio.sleep(0.16)

        async def read_badge_styles(container: str, pid: str):
            return await self.cdp.eval_js(f"""(() => {{
                const row = document.querySelector({json.dumps(container)} + ' [data-project-id=' + {json.dumps(pid)} + ']');
                if (!row) return null;
                const run = row.querySelector('.project-running-count');
                const att = row.querySelector('.project-attention-count');
                const runCs = run ? getComputedStyle(run) : null;
                const attCs = att ? getComputedStyle(att) : null;
                return {{
                    runningText: run?.textContent?.trim() || '',
                    runningAttr: run?.dataset.projectColor || '',
                    runningColor: runCs?.color || '',
                    runningBg: runCs?.backgroundColor || '',
                    attentionText: att?.textContent?.trim() || '',
                    attentionAttr: att?.dataset.projectColor || '',
                    attentionColor: attCs?.color || '',
                    attentionBg: attCs?.backgroundColor || '',
                }};
            }})()""")

        for theme in ("light", "dark"):
            await set_theme(theme)
            pal = expected_palette[theme]
            active_fg, active_bg = pal["rose"]

            # 1. Verify Pinned Projects badges match each project's own accent and differ from active rose.
            for color in ("rose", "pine", "indigo", "amber", "stone"):
                info = created[color]
                st = await read_badge_styles("#pinned-projects-list", info["id"])
                self.assertEqual(st["runningText"], info["running"], (theme, color, st))
                self.assertEqual(st["runningAttr"], color, (theme, color, st))
                self.assertEqual((st["runningColor"], st["runningBg"]), pal[color], (theme, color, st))
                if color != "rose":
                    self.assertNotEqual(st["runningColor"], active_fg, (theme, color, st))
                    self.assertNotEqual(st["runningBg"], active_bg, (theme, color, st))
                if info["waiting"]:
                    self.assertEqual(st["attentionText"], info["waiting"], (theme, color, st))
                    self.assertEqual(st["attentionAttr"], "", (theme, color, st))
                    self.assertEqual((st["attentionColor"], st["attentionBg"]), pal["__attention__"], (theme, color, st))
            await save_shot(f"running-badges-pinned-{theme}")

            # 2. Open Project Switcher dropdown and verify all 6 projects (pinned + unpinned) match their own accent.
            await self.click("#btn-project-switcher")
            await self.wait("document.querySelectorAll('#project-switcher-list .project-running-count').length === 6")
            for color in ("rose", "pine", "indigo", "amber", "stone", "teal"):
                info = created[color]
                st = await read_badge_styles("#project-switcher-list", info["id"])
                self.assertEqual(st["runningText"], info["running"], (theme, "switcher", color, st))
                self.assertEqual(st["runningAttr"], color, (theme, "switcher", color, st))
                self.assertEqual((st["runningColor"], st["runningBg"]), pal[color], (theme, "switcher", color, st))
                if color != "rose":
                    self.assertNotEqual(st["runningColor"], active_fg, (theme, "switcher", color, st))
                    self.assertNotEqual(st["runningBg"], active_bg, (theme, "switcher", color, st))
                if info["waiting"]:
                    self.assertEqual(st["attentionText"], info["waiting"], (theme, "switcher", color, st))
                    self.assertEqual(st["attentionAttr"], "", (theme, "switcher", color, st))
                    self.assertEqual((st["attentionColor"], st["attentionBg"]), pal["__attention__"], (theme, "switcher", color, st))
            await save_shot(f"running-badges-switcher-{theme}")
            await self.click("#btn-project-switcher")
            await self.wait("q('#project-switcher-popover').classList.contains('hidden')")

        # 3. Verify live color switching via Project Page Settings & out-of-band WebSocket PATCH updates both lists.
        await set_theme("light")
        rose_id = created["rose"]["id"]
        pine_id = created["pine"]["id"]
        await self.open_project_page_popup(rose_id, from_pinned=True)
        await self.click("#pp-tab-btn-settings")
        await self.visible("#pp-color-picker")
        await self.click('#pp-color-picker [data-color-swatch="violet"]')
        await self.wait(
            "document.documentElement.dataset.projectAccent === 'violet' && "
            f"q('#pinned-projects-list [data-project-id=\"{rose_id}\"] .project-running-count')?.dataset.projectColor === 'violet'"
        )
        await self.close_project_page_popup()

        self.api(f"/api/projects/{pine_id}", "PATCH", {"theme_color": "blue"})
        await self.wait(
            f"q('#pinned-projects-list [data-project-id=\"{pine_id}\"] .project-running-count')?.dataset.projectColor === 'blue'"
        )
        rose_pinned = await read_badge_styles("#pinned-projects-list", rose_id)
        pine_pinned = await read_badge_styles("#pinned-projects-list", pine_id)
        self.assertEqual((rose_pinned["runningColor"], rose_pinned["runningBg"]), expected_palette["light"]["violet"])
        self.assertEqual((pine_pinned["runningColor"], pine_pinned["runningBg"]), expected_palette["light"]["blue"])
        self.assertEqual((pine_pinned["attentionColor"], pine_pinned["attentionBg"]), expected_palette["light"]["__attention__"])

        await self.click("#btn-project-switcher")
        await self.wait(
            f"q('#project-switcher-list [data-project-id=\"{rose_id}\"] .project-running-count')?.dataset.projectColor === 'violet' && "
            f"q('#project-switcher-list [data-project-id=\"{pine_id}\"] .project-running-count')?.dataset.projectColor === 'blue'"
        )
        rose_sw = await read_badge_styles("#project-switcher-list", rose_id)
        pine_sw = await read_badge_styles("#project-switcher-list", pine_id)
        self.assertEqual((rose_sw["runningColor"], rose_sw["runningBg"]), expected_palette["light"]["violet"])
        self.assertEqual((pine_sw["runningColor"], pine_sw["runningBg"]), expected_palette["light"]["blue"])

    async def test_mobile_and_desktop_runtime_picker_label_truncation(self):
        """Regression test for mobile/desktop composer runtime label sizing and truncation."""
        (self.root / "agy-models.txt").write_text("\n".join([
            "gemini-2.5-pro-xhigh           Gemini 2.5 Pro (XHigh)",
            "gemini-2.5-pro-high            Gemini 2.5 Pro (High)",
            "gemini-2.5-pro-medium          Gemini 2.5 Pro (Medium)",
        ]) + "\n")
        codex_dir = self.root / "home" / ".codex"
        codex_dir.mkdir(parents=True, exist_ok=True)
        (codex_dir / "models_cache.json").write_text(json.dumps({
            "models": [
                {
                    "slug": "gpt-5.4-pro",
                    "display_name": "GPT-5.4 Pro",
                    "visibility": "list",
                    "default_reasoning_level": "medium",
                    "supported_reasoning_levels": [
                        {"effort": "low"}, {"effort": "medium"}, {"effort": "high"}, {"effort": "ultra"},
                    ],
                },
                {
                    "slug": "o3",
                    "display_name": "o3",
                    "visibility": "list",
                    "default_reasoning_level": "medium",
                    "supported_reasoning_levels": [{"effort": "medium"}],
                },
            ],
        }))
        for cli, ver in (("codex", "codex-cli 0.172.0"), ("claude", "2.1.12 (Claude Code)"), ("pi", "pi 0.4.0")):
            exe = self.root / f"missing-{cli}"
            exe.write_text(
                "#!/usr/bin/env python3\n"
                "import sys\n"
                f"if sys.argv[1:] == ['--version']:\n    print({ver!r})\n    raise SystemExit(0)\n"
                "raise SystemExit(0)\n"
            )
            exe.chmod(0o700)
        self.api("/api/meta?refresh_models=1")

        project = self.new_project("Runtime Label Sizing")
        pid = project["project"]["id"]
        cid = project["coordinator"]["id"]
        worker_id = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Split Worker", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        self.api(f"/api/threads/{cid}", "PATCH", {"driver": "claude", "model": "opus", "effort": ""})
        self.api(f"/api/threads/{worker_id}", "PATCH", {"driver": "claude", "model": "opus", "effort": ""})

        shot_dir = Path(os.environ["TERRACE_RUNTIME_LABEL_SHOT_DIR"]) if os.environ.get("TERRACE_RUNTIME_LABEL_SHOT_DIR") else None
        if shot_dir:
            shot_dir.mkdir(parents=True, exist_ok=True)

        async def save_shot(name: str) -> None:
            if not shot_dir:
                return
            shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
            (shot_dir / f"{name}.png").write_bytes(base64.b64decode(shot["data"]))

        async def measure(pane_sel: str = "#coordinator-pane") -> dict:
            return await self.cdp.eval_js(f"""(() => {{
                const pane = document.querySelector({json.dumps(pane_sel)});
                const box = pane.querySelector('.composer-box');
                const bar = pane.querySelector('.composer-bar');
                const sel = pane.querySelector('.composer-selectors');
                const btns = pane.querySelector('.composer-buttons');
                const attach = pane.querySelector('.attach-btn');
                const md = pane.querySelector('.composer-md-toggle');
                const pill = pane.querySelector('.runtime-picker-trigger');
                const label = pill.querySelector('.runtime-picker-label');
                const drv = pill.querySelector('.runtime-picker-driver');
                const mdl = pill.querySelector('.runtime-picker-model');
                const effort = pill.querySelector('.runtime-picker-effort-badge');
                const chevron = pill.querySelector('.runtime-picker-chevron');
                const ring = pane.querySelector('.context-ring');
                const input = pane.querySelector('.composer-input');
                const stop = pane.querySelector('.btn-stop-circle');
                const send = pane.querySelector('.btn-send-circle');
                const rect = el => {{
                    const b = el.getBoundingClientRect();
                    return {{
                        left: +b.left.toFixed(2), right: +b.right.toFixed(2),
                        top: +b.top.toFixed(2), bottom: +b.bottom.toFixed(2),
                        width: +b.width.toFixed(2), height: +b.height.toFixed(2),
                    }};
                }};
                const drvVisible = getComputedStyle(drv).display !== 'none';
                const effortVisible = !effort.classList.contains('hidden') && getComputedStyle(effort).display !== 'none';
                const expectedTextWidth = (drvVisible ? drv.getBoundingClientRect().width : 0) + mdl.getBoundingClientRect().width;
                const boxR = rect(box);
                const inputR = rect(input);
                const pillR = rect(pill);
                const attachR = rect(attach);
                const mdR = rect(md);
                const ringR = rect(ring);
                const btnsR = rect(btns);
                const selR = rect(sel);
                const labelR = rect(label);
                const selGap = parseFloat(getComputedStyle(sel).columnGap || getComputedStyle(sel).gap || '0') || 0;
                const availablePillWidth = selR.width - attachR.width - mdR.width - ringR.width - selGap * 3;
                const horizontalOrderOk =
                    attachR.right <= mdR.left + 0.5 &&
                    mdR.right <= pillR.left + 0.5 &&
                    pillR.right <= ringR.left + 0.5 &&
                    ringR.right <= selR.right + 1;
                const sameRow = (a, b) => a.top < b.bottom && a.bottom > b.top;
                const barSingleRow = sameRow(selR, btnsR);
                const noOverlapWithButtons = barSingleRow && selR.right <= btnsR.left + 0.5;
                const pillAlignedWithIcons =
                    Math.abs((pillR.top + pillR.height / 2) - (mdR.top + mdR.height / 2)) <= 2 &&
                    Math.abs((pillR.top + pillR.height / 2) - (ringR.top + ringR.height / 2)) <= 2;
                const writingHeight = inputR.height + parseFloat(getComputedStyle(box).paddingTop || '0');
                return {{
                    docOverflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
                    boxOverflow: box.scrollWidth - box.clientWidth,
                    barOverflow: bar.scrollWidth - bar.clientWidth,
                    selOverflow: sel.scrollWidth - sel.clientWidth,
                    boxHeight: boxR.height,
                    inputHeight: inputR.height,
                    writingShare: +(writingHeight / boxR.height).toFixed(3),
                    barBorderTop: getComputedStyle(bar).borderTopWidth,
                    barSingleRow,
                    drvVisible,
                    effortVisible,
                    effortText: effort.textContent.trim(),
                    modelText: mdl.textContent.trim(),
                    labelScrollWidth: label.scrollWidth,
                    labelClientWidth: label.clientWidth,
                    labelWidth: labelR.width,
                    expectedTextWidth: +expectedTextWidth.toFixed(2),
                    pillRect: pillR,
                    attachWidth: attachR.width,
                    mdWidth: mdR.width,
                    ringWidth: ringR.width,
                    chevronWidth: rect(chevron).width,
                    availablePillWidth: +availablePillWidth.toFixed(2),
                    horizontalOrderOk,
                    noOverlapWithButtons,
                    pillAlignedWithIcons,
                    stopVisible: stop.checkVisibility(),
                    sendVisible: send.checkVisibility(),
                }};
            }})()""")

        def assert_layout_healthy(m: dict, *, expect_untruncated: bool, expect_ellipsized: bool = False, mobile: bool = True, ctx: str = "") -> None:
            self.assertEqual(m["docOverflow"], 0, f"{ctx}: doc overflow {m}")
            self.assertLessEqual(m["boxOverflow"], 1, f"{ctx}: box overflow {m}")
            self.assertLessEqual(m["barOverflow"], 1, f"{ctx}: bar overflow {m}")
            self.assertLessEqual(m["selOverflow"], 1, f"{ctx}: selectors overflow {m}")
            self.assertEqual(m["barBorderTop"], "0px", f"{ctx}: unexpected divider {m}")
            self.assertTrue(m["barSingleRow"], f"{ctx}: composer bar wrapped {m}")
            self.assertLessEqual(m["boxHeight"], 98, f"{ctx}: empty composer box too tall {m}")
            self.assertGreaterEqual(m["writingShare"], 0.47, f"{ctx}: writing area too cramped {m}")
            self.assertTrue(m["horizontalOrderOk"], f"{ctx}: bad horizontal order {m}")
            self.assertTrue(m["noOverlapWithButtons"], f"{ctx}: overlaps composer buttons {m}")
            self.assertTrue(m["pillAlignedWithIcons"], f"{ctx}: pill misaligned {m}")
            self.assertGreater(m["chevronWidth"], 0, f"{ctx}: chevron collapsed {m}")
            if mobile:
                self.assertGreaterEqual(m["attachWidth"], 33.5, f"{ctx}: attach icon squished {m}")
                self.assertGreaterEqual(m["mdWidth"], 33.5, f"{ctx}: Aa icon squished {m}")
                self.assertGreaterEqual(m["pillRect"]["height"], 32, f"{ctx}: mobile pill tap height too short {m}")
                self.assertLessEqual(m["pillRect"]["height"], 36, f"{ctx}: mobile pill too tall {m}")
            else:
                self.assertGreaterEqual(m["attachWidth"], 27.5, f"{ctx}: desktop attach icon squished {m}")
                self.assertGreaterEqual(m["mdWidth"], 27.5, f"{ctx}: desktop Aa icon squished {m}")
            self.assertGreaterEqual(m["ringWidth"], 23.5, f"{ctx}: context ring squished {m}")
            if expect_untruncated:
                self.assertLessEqual(m["labelScrollWidth"], m["labelClientWidth"] + 1, f"{ctx}: unexpectedly truncated {m}")
                self.assertGreaterEqual(m["labelWidth"], m["expectedTextWidth"] - 1.5, f"{ctx}: label narrower than text {m}")
            if expect_ellipsized:
                self.assertGreater(m["labelScrollWidth"], m["labelClientWidth"] + 2, f"{ctx}: expected ellipsis {m}")
                target_budget = min(360.0, m["availablePillWidth"])
                self.assertGreaterEqual(m["pillRect"]["width"], target_budget - 4.0, f"{ctx}: long label did not fill available space {m}")

        async def set_runtime(tid: str, driver: str, model: str, effort: str, expected_model_text: str, pane_sel: str = "#coordinator-pane") -> None:
            self.api(f"/api/threads/{tid}", "PATCH", {"driver": driver, "model": model, "effort": effort})
            await self.wait(
                f"document.querySelector({json.dumps(pane_sel + ' .runtime-picker-model')})?.textContent.trim() === {json.dumps(expected_model_text)}"
            )

        long_model = "ollama/model-with-a-name-long-enough-to-ellipsis-in-a-narrow-composer:tag"

        # 1. Mobile 390x844 (dark + light, idle + running)
        await self.open(390, 844, mobile=True, thread=cid)
        await self.choose_theme("dark", via_js=True)
        await self.wait("document.documentElement.dataset.theme === 'dark'")
        await self.wait("q('#btn-runtime-picker .runtime-picker-model')?.textContent.trim() === 'Opus'")

        m_opus = await measure()
        self.assertFalse(m_opus["drvVisible"])
        assert_layout_healthy(m_opus, expect_untruncated=True, mobile=True, ctx="390 dark idle claude:opus")
        await save_shot("01-mobile-390-dark-idle-claude-opus")

        await self.choose_theme("light", via_js=True)
        await self.wait("document.documentElement.dataset.theme === 'light'")
        assert_layout_healthy(await measure(), expect_untruncated=True, mobile=True, ctx="390 light idle claude:opus")
        await save_shot("02-mobile-390-light-idle-claude-opus")

        await set_runtime(cid, "codex", "o3", "", "o3")
        assert_layout_healthy(await measure(), expect_untruncated=True, mobile=True, ctx="390 idle codex:o3")

        await set_runtime(cid, "agy", "gemini-2.5-pro-xhigh", "", "Gemini 2.5 Pro")
        await self.wait("q('#btn-runtime-picker .runtime-picker-effort-value')?.textContent.trim() === 'XHigh'")
        m_agy = await measure()
        self.assertTrue(m_agy["effortVisible"])
        assert_layout_healthy(m_agy, expect_untruncated=True, mobile=True, ctx="390 light idle agy Gemini 2.5 Pro XHigh")
        await save_shot("03-mobile-390-light-idle-agy-pro-xhigh")
        await self.choose_theme("dark", via_js=True)
        await self.wait("document.documentElement.dataset.theme === 'dark'")
        await save_shot("04-mobile-390-dark-idle-agy-pro-xhigh")

        await set_runtime(cid, "codex", "gpt-5.4-pro", "ultra", "GPT-5.4 Pro")
        await self.wait("q('#btn-runtime-picker .runtime-picker-effort-value')?.textContent.trim() === 'Ultra'")
        m_codex_pro = await measure()
        self.assertTrue(m_codex_pro["effortVisible"])
        assert_layout_healthy(m_codex_pro, expect_untruncated=True, mobile=True, ctx="390 dark idle codex gpt-5.4-pro ultra")

        await set_runtime(cid, "pi", long_model, "", long_model)
        m_long = await measure()
        assert_layout_healthy(m_long, expect_untruncated=False, expect_ellipsized=True, mobile=True, ctx="390 dark idle long custom model")
        await save_shot("05-mobile-390-dark-idle-long-model")

        # 2. Running state on mobile 390x844 (empty shows circular Stop only; typing reveals Send on same row)
        await set_runtime(cid, "agy", "gemini-2.5-pro-xhigh", "", "Gemini 2.5 Pro")
        self.set_reply("Running turn finished.", hold=True)
        await self.fill("#composer-input", "Hold turn for running composer check")
        async with self.websocket() as ws:
            await self.click("#btn-send", touch=True)
            await self.wait("q('#composer-box.is-running') && q('#btn-stop').checkVisibility() && !q('#btn-send').checkVisibility()")
            m_run_dark = await measure()
            self.assertTrue(m_run_dark["stopVisible"] and not m_run_dark["sendVisible"], m_run_dark)
            assert_layout_healthy(m_run_dark, expect_untruncated=True, mobile=True, ctx="390 dark running empty agy Gemini 2.5 Pro")
            await save_shot("06-mobile-390-dark-running-agy-pro-xhigh")
            await self.choose_theme("light", via_js=True)
            await self.wait("document.documentElement.dataset.theme === 'light'")
            m_run_light = await measure()
            self.assertTrue(m_run_light["stopVisible"] and not m_run_light["sendVisible"], m_run_light)
            assert_layout_healthy(m_run_light, expect_untruncated=True, mobile=True, ctx="390 light running empty agy Gemini 2.5 Pro")
            await save_shot("07-mobile-390-light-running-agy-pro-xhigh")
            await self.fill("#composer-input", "Steer note")
            await self.wait("q('#btn-stop').checkVisibility() && q('#btn-send').checkVisibility()")
            m_run_typing = await measure()
            self.assertTrue(m_run_typing["stopVisible"] and m_run_typing["sendVisible"], m_run_typing)
            assert_layout_healthy(m_run_typing, expect_untruncated=False, mobile=True, ctx="390 light running typing agy Gemini 2.5 Pro")
            self.assertGreaterEqual(m_run_typing["labelWidth"], 80, f"390 light running typing label squished: {m_run_typing}")
            await self.fill("#composer-input", "")
            await self.wait("!q('#btn-send').checkVisibility()")
            (self.root / "release").touch()
            await self.event(ws, "message.done", lambda d: d["thread_id"] == cid)
        await self.wait("!q('#composer-box.is-running') && q('#btn-send').checkVisibility()")

        # 3. Mobile keyboard-open compact viewport (390x310) + narrower viewports (375x667 iPhone SE, 320x568)
        await self.cdp.set_viewport(390, 310, mobile=True)
        await set_runtime(cid, "claude", "opus", "", "Opus")
        assert_layout_healthy(await measure(), expect_untruncated=True, mobile=True, ctx="390x310 keyboard-open claude:opus")
        for vw, vh in ((375, 667), (320, 568)):
            await self.cdp.set_viewport(vw, vh, mobile=True)
            await set_runtime(cid, "claude", "opus", "", "Opus")
            assert_layout_healthy(await measure(), expect_untruncated=True, mobile=True, ctx=f"{vw}x{vh} claude:opus")
            await set_runtime(cid, "codex", "o3", "", "o3")
            assert_layout_healthy(await measure(), expect_untruncated=True, mobile=True, ctx=f"{vw}x{vh} codex:o3")
            await set_runtime(cid, "pi", long_model, "", long_model)
            assert_layout_healthy(await measure(), expect_untruncated=False, expect_ellipsized=True, mobile=True, ctx=f"{vw}x{vh} long model")

        # 4. Desktop 1440x900 single pane AND split pane (idle + running, including narrow <=410px pane)
        await self.cdp.set_viewport(1440, 900, mobile=False)
        await set_runtime(cid, "claude", "opus", "", "Opus")
        m_desk_opus = await measure()
        self.assertTrue(m_desk_opus["drvVisible"])
        assert_layout_healthy(m_desk_opus, expect_untruncated=True, mobile=False, ctx="1440 single claude:opus")
        await set_runtime(cid, "agy", "gemini-2.5-pro-xhigh", "", "Gemini 2.5 Pro")
        assert_layout_healthy(await measure(), expect_untruncated=True, mobile=False, ctx="1440 single agy Gemini 2.5 Pro XHigh")
        await set_runtime(cid, "pi", long_model, "", long_model)
        assert_layout_healthy(await measure(), expect_untruncated=False, expect_ellipsized=True, mobile=False, ctx="1440 single long model")

        # Open desktop split pane and check both coordinator and worker panes (idle + running).
        await set_runtime(cid, "claude", "opus", "", "Opus")
        await self.click(f'#worker-list [data-thread-id="{worker_id}"]')
        await self.wait("q('#worker-pane').checkVisibility() && q('#worker-btn-runtime-picker').checkVisibility()")
        assert_layout_healthy(await measure("#coordinator-pane"), expect_untruncated=True, mobile=False, ctx="1440 split coordinator claude:opus")
        assert_layout_healthy(await measure("#worker-pane"), expect_untruncated=True, mobile=False, ctx="1440 split worker claude:opus")
        await set_runtime(worker_id, "agy", "gemini-2.5-pro-xhigh", "", "Gemini 2.5 Pro", pane_sel="#worker-pane")
        assert_layout_healthy(await measure("#worker-pane"), expect_untruncated=True, mobile=False, ctx="1440 split worker agy Gemini 2.5 Pro XHigh")
        await set_runtime(worker_id, "pi", long_model, "", long_model, pane_sel="#worker-pane")
        assert_layout_healthy(await measure("#worker-pane"), expect_untruncated=False, expect_ellipsized=True, mobile=False, ctx="1440 split worker long model")

        # Desktop narrow split pane (<=410px) in running state: stays single-row without wrapping or crushing label.
        await set_runtime(worker_id, "agy", "gemini-2.5-pro-xhigh", "", "Gemini 2.5 Pro", pane_sel="#worker-pane")
        await self.cdp.set_viewport(1040, 900, mobile=False)
        await self.wait("q('#worker-pane').offsetWidth <= 410")
        (self.root / "release").unlink(missing_ok=True)
        self.set_reply("Split running finished.", hold=True)
        await self.fill("#worker-composer-input", "Hold split worker turn")
        async with self.websocket() as ws:
            await self.click("#worker-btn-send")
            await self.wait("q('#worker-composer-box.is-running') && q('#worker-btn-stop').checkVisibility() && !q('#worker-btn-send').checkVisibility()")
            m_split_run = await measure("#worker-pane")
            self.assertTrue(m_split_run["stopVisible"] and not m_split_run["sendVisible"], m_split_run)
            assert_layout_healthy(m_split_run, expect_untruncated=True, mobile=False, ctx="1040 narrow split running worker agy Gemini 2.5 Pro")
            (self.root / "release").touch()
            await self.event(ws, "message.done", lambda d: d["thread_id"] == worker_id)
        await self.wait("!q('#worker-composer-box.is-running') && q('#worker-btn-send').checkVisibility()")

    async def test_claude_runtime_pill_displays_formatted_catalog_label(self):
        # Embed a realistic Claude Code alias table in the fake binary so
        # internal/config/catalog.go resolves Opus/Sonnet 4.6 and Haiku 4.5.
        fake_claude = self.root / "missing-claude"
        fake_claude.write_text(
            "#!/bin/sh\n"
            "# aliases:{opus:{default:\"claude-opus-4-6\",per_provider:{}},"
            "sonnet:{default:\"claude-sonnet-4-6\",per_provider:{}},"
            "haiku:{default:\"claude-haiku-4-5\",per_provider:{}}}\n"
            "exit 0\n"
        )
        fake_claude.chmod(0o700)
        created = self.new_project("Claude pill label")
        cid = created["coordinator"]["id"]
        path = f"/api/threads/{cid}"
        self.api(path, "PATCH", {"driver": "claude", "model": "opus", "effort": ""})
        await self.open(1440, 900, mobile=False, thread=cid)
        await self.wait(
            "q('#btn-runtime-picker .runtime-picker-driver')?.textContent === 'Claude · ' && "
            "q('#btn-runtime-picker .runtime-picker-model')?.textContent.trim() === 'Opus 4.6' && "
            "q('#btn-runtime-picker').title === 'Claude · Opus 4.6'"
        )
        self.api(path, "PATCH", {"driver": "claude", "model": "sonnet", "effort": "high"})
        await self.wait(
            "q('#btn-runtime-picker .runtime-picker-model')?.textContent.trim() === 'Sonnet 4.6' && "
            "q('#btn-runtime-picker .runtime-picker-effort-value')?.textContent.trim() === 'High' && "
            "q('#btn-runtime-picker').title === 'Claude · Sonnet 4.6 · High'"
        )
        self.api(path, "PATCH", {"driver": "claude", "model": "haiku", "effort": ""})
        await self.wait(
            "q('#btn-runtime-picker .runtime-picker-model')?.textContent.trim() === 'Haiku 4.5' && "
            "q('#btn-runtime-picker').title === 'Claude · Haiku 4.5'"
        )
        self.api(path, "PATCH", {"driver": "claude", "model": "", "effort": ""})
        await self.wait(
            "q('#btn-runtime-picker .runtime-picker-model')?.textContent.trim() === 'CLI default' && "
            "q('#btn-runtime-picker').title === 'Claude · CLI default'"
        )
        # Switch back to Opus 4.6 and verify mobile 390x844 never shows raw lowercase 'opus'.
        self.api(path, "PATCH", {"driver": "claude", "model": "opus", "effort": ""})
        await self.cdp.set_viewport(390, 844, mobile=True)
        await self.wait(
            "q('#btn-runtime-picker .runtime-picker-model')?.textContent.trim() === 'Opus 4.6' && "
            "!q('#btn-runtime-picker .runtime-picker-driver').checkVisibility()"
        )
