"""Project settings, worktrees, and branch review."""

from __future__ import annotations

import asyncio
import base64
import hashlib
import json
import os
import sqlite3
from contextlib import closing
from datetime import datetime, timedelta, timezone
from pathlib import Path
from urllib.error import HTTPError
from urllib.parse import urlencode, urlsplit

from tests import go_chrome_harness


class GoChromeProjectsAndWorktreesTest(go_chrome_harness.GoChromeTest):
    def configure_server_environment(self):
        if self._testMethodName == "test_housekeeping_panel":
            self.fixture_env["TERRACE_OWNER_SUBJECT"] = self.sso_headers["X-SSO-Sub"]

    @go_chrome_harness.with_sso
    async def test_housekeeping_panel(self):
        created = self.new_project("Grove")
        project = created["project"]["id"]
        topic = self.api(f"/api/projects/{project}/coordinators", "POST", {"title": "Topic"})["thread"]["id"]
        with closing(sqlite3.connect(self.data / "projects.db")) as db:
            old = (datetime.now(timezone.utc) - timedelta(days=14)).isoformat()
            with db:
                db.execute("INSERT INTO channel_bindings(id,project_id,adapter_id,conversation_id,conversation_kind,"
                           "thread_id,topic_mode,created_at,updated_at) VALUES('binding',?,'mock','room','group',?,"
                           "'per_topic',?,?)", (project, created["coordinator"]["id"], old, old))
                db.execute("INSERT INTO channel_keys VALUES('binding','root','root',?,?)", (topic, old))
                db.execute("INSERT INTO messages(id,thread_id,role,created_at) VALUES('previous',?,'assistant',?)",
                           (topic, old))
            for days in (9, 1):
                worker = self.api(f"/api/projects/{project}/threads", "POST", {
                    "title": f"Sample {days}", "workspace_mode": "shared", "auto_start": False,
                })["thread"]
                old = (datetime.now(timezone.utc) - timedelta(days=days)).isoformat()
                with db:
                    db.execute("UPDATE threads SET status='done' WHERE id=?", (worker["id"],))
                    db.execute("INSERT INTO messages(id,thread_id,role,created_at) VALUES(?,?,'assistant',?)",
                               (f"m-{days}", worker["id"], old))
        await self.open(thread=created["coordinator"]["id"])
        await self.open_project_page_popup(project)
        await self.click("#pp-tab-btn-settings")
        await self.click("#housekeeping-panel summary")
        await self.wait("q('#housekeeping-apply').textContent === 'Resolve 1 eligible' && "
                        "q('#housekeeping-summary').textContent.includes('Cooling down (1)')")
        await self.wait("q('#stale-topics-summary').textContent.includes('1 eligible')")
        await self.fill("#stale-topics-form input[name=cooldown_days]", "12")
        await self.click("#stale-topics-form button[type=submit]")
        await self.wait("!q('#stale-topics-preview').matches(':disabled')")
        self.assertEqual(self.api("/api/hygiene/policy")["stale_topics"]["cooldown_days"], 12)
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#housekeeping-form input').checked"))
        await self.cdp.eval_js("window.TerraceI18n.setLang('zh')")
        await self.wait("q('#housekeeping-summary').textContent.includes('冷却期内（1）')")
        await self.cdp.set_viewport(390, 844, mobile=True)
        await self.wait("q('#housekeeping-panel').clientWidth > 0 && "
                        "q('#housekeeping-panel').scrollWidth <= q('#housekeeping-panel').clientWidth + 1")
        await self.cdp.set_viewport(1440, 900)
        await self.click("#housekeeping-form input[name=auto]")
        await self.fill("#housekeeping-form input[name=cooldown_days]", "8")
        await self.wait("q('#housekeeping-apply').disabled")
        await self.click("#housekeeping-form button[type=submit]")
        await self.wait("q('#housekeeping-apply').textContent === '归档符合条件的 1 个 Worker' && "
                        "!q('#housekeeping-apply').matches(':disabled')")
        policy = self.api("/api/hygiene/policy")["done_workers"]
        self.assertEqual((policy["auto"], policy["cooldown_days"]), (True, 8))
        await self.cdp.eval_js("window.confirm = () => true")
        await self.click("#stale-topics-apply")
        await self.wait("q('#stale-topics-summary').textContent.includes('已归档 1 个话题')")
        await self.click("#housekeeping-apply")
        await self.wait("q('#housekeeping-summary').textContent.includes('已归档 1 个 Worker')")
        await self.cdp.eval_js("window.TerraceI18n.setLang('en')")
        await self.click("#housekeeping-preview")
        await self.wait("q('#housekeeping-summary').textContent.includes('0 eligible') && "
                        "q('#housekeeping-apply').disabled")

    async def test_settings_delayed_success_after_reopen(self):
        created = self.new_project("Fern")
        pid = created["project"]["id"]
        await self.open(thread=created["coordinator"]["id"])
        await self.open_project_page_popup(pid)
        await self.cdp.eval_js(f"""(() => {{
            const original = window.fetch;
            window.fetch = async (url, opts) => {{
                if (url === '/api/projects/{pid}' && opts?.method === 'PATCH') {{
                    await new Promise(resolve => window.finishSave = resolve);
                    const response = await original(url, opts);
                    window.saved = true;
                    return response;
                }}
                const response = await original(url, opts);
                if (url === '/api/projects' && window.saved) window.refreshed = true;
                return response;
            }};
        }})()""")
        await self.fill("#pp-name", "Fern studio")
        await self.click("#btn-pp-save-project")
        await self.wait("window.finishSave")
        await self.close_project_page_popup()
        await self.open_project_page_popup(pid)
        await self.fill("#pp-name", "Unsent draft")
        await self.cdp.eval_js("finishSave()")
        await self.wait("window.refreshed && q('#project-page-title').textContent === 'Fern studio'")
        await self.wait("document.activeElement === q('#pp-name') && q('#pp-name').value === 'Unsent draft'")
        # The reopened draft was not saved, so the success names the saved project instead.
        await self.wait("q('#toast-container').textContent.includes('Saved settings for \"Fern studio\"')")
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#toast-container').textContent.includes('Project settings saved')"))

    async def test_settings_delayed_write_errors(self):
        first, second = [self.new_project(name) for name in ("Orchard", "Meadow")]
        a, b = (p["project"]["id"] for p in (first, second))
        await self.open(thread=first["coordinator"]["id"])
        await self.open_project_page_popup(a)
        await self.cdp.eval_js(f"""(() => {{
            const original = window.fetch;
            window.fetch = async (url, opts) => {{
                if (url === '/api/projects/{a}' && opts?.method === 'PATCH' ||
                    url === '/api/projects/{b}/repos' && opts?.method === 'POST') {{
                    await new Promise(resolve => window.rejectWrite = resolve);
                    delete window.rejectWrite;
                    throw new Error('Fixture offline');
                }}
                return original(url, opts);
            }};
        }})()""")
        await self.fill("#pp-name", "Unconfirmed rename")
        await self.click("#btn-pp-save-project")
        await self.wait("window.rejectWrite")
        await self.close_project_page_popup()
        await self.open_project_page_popup(b)
        await self.wait("!q('#app').dataset.projectLoad && q('#pp-repo-list').children.length")
        await self.fill("#pp-name", "New draft")
        await self.cdp.eval_js("rejectWrite()")
        await self.wait("!window.rejectWrite")
        with self.subTest("project after switch"):
            self.assertIn("Orchard", await self.cdp.eval_js("document.querySelector('#toast-container').textContent"))
            await self.wait("q('.toast').textContent.includes('Fixture offline') && document.activeElement === q('#pp-name')")
        self.assertEqual(await self.cdp.eval_js("document.activeElement.value"), "New draft")
        self.assertEqual(await self.cdp.eval_js("location.hash"), f"#thread/{second['coordinator']['id']}")

        await self.click("#btn-pp-add-repo")
        await self.fill("#pp-repo-name", "Tools")
        await self.fill("#pp-repo-path", "/example/tools")
        await self.click("#btn-pp-save-repo")
        await self.wait("window.rejectWrite")
        await self.close_project_page_popup()
        await self.cdp.eval_js("TerraceI18n.setLang('zh'); rejectWrite()")
        await self.wait("q('#toast-container').textContent.includes('Meadow') && q('#toast-container').textContent.includes('仓库')")
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#project-page').checkVisibility()"))

    async def test_settings_saved_refresh_failure(self):
        created = self.new_project("Garden")
        pid = created["project"]["id"]
        await self.open(thread=created["coordinator"]["id"])
        await self.open_project_page_popup(pid)
        await self.fill("#pp-desc", "Local edit")
        await self.cdp.eval_js(f"""(() => {{
            const original = window.fetch;
            window.fetch = async (url, opts) => {{
                if (url === '/api/projects/{pid}' && opts?.method === 'PATCH') {{
                    const response = await original(url, opts);
                    window.sentSettings = JSON.parse(opts.body);
                    return response;
                }}
                if (url === '/api/projects' && window.sentSettings) throw new Error('Refresh offline');
                return original(url, opts);
            }};
        }})()""")
        await self.click("#btn-pp-save-project")
        await self.wait("q('.toast')?.textContent.includes('Refresh offline')")
        message = await self.cdp.eval_js("document.querySelector('.toast').textContent")
        with self.subTest("refresh feedback"):
            self.assertIn("Garden", message)
            self.assertIn("saved", message)
        self.assertEqual(self.api(f"/api/projects/{pid}")["project"]["description"], "Local edit")
        self.assertEqual(await self.cdp.eval_js("sentSettings"), {"description": "Local edit"})

    async def test_settings_notification_keeps_actions_visible(self):
        created = self.new_project("Thicket")
        pid = created["project"]["id"]
        clearance = """(() => {
            const q = selector => document.querySelector(selector);
            const toast = q('.toast').getBoundingClientRect();
            const footer = q('#pp-settings-form .project-settings-footer').getBoundingClientRect();
            const save = q('#btn-pp-save-project').getBoundingClientRect();
            const hit = document.elementFromPoint(save.left + save.width / 2, save.top + save.height / 2);
            return {gap: footer.top - toast.bottom, hit: hit === q('#btn-pp-save-project')};
        })()"""
        for mobile in (False, True):
            with self.subTest(mobile=mobile):
                await self.open(*((390, 844) if mobile else (1152, 780)), mobile=mobile, thread=created["coordinator"]["id"])
                if mobile:
                    await self.click("#btn-toggle-sidebar", touch=True)
                await self.open_project_page_popup(pid, touch=mobile)
                await self.fill("#pp-desc", "Notes for the next release")
                await self.cdp.eval_js("""(() => {
                    const original = window.fetch;
                    window.fetch = async (url, opts) => {
                        if (opts?.method === 'PATCH') throw new Error('Connection lost');
                        return original(url, opts);
                    };
                })()""")
                await self.click("#btn-pp-save-project", touch=mobile)
                await self.wait("q('.toast')?.textContent.includes('Thicket') && +getComputedStyle(q('.toast')).opacity > .98")
                result = await self.cdp.eval_js(clearance)
                self.assertGreaterEqual(result["gap"], 0)
                self.assertTrue(result["hit"])
                await self.click("#btn-pp-save-project", touch=mobile)
                await self.wait("document.querySelectorAll('.toast').length >= 2")
                await self.close_project_page_popup(touch=mobile)
                # Outside Settings the shared notifications return to their usual inset.
                inset = await self.cdp.eval_js(
                    "innerHeight - document.querySelector('#toast-container').getBoundingClientRect().bottom")
                self.assertLess(inset, 90 if mobile else 30)
                await self.cdp.eval_js("document.querySelectorAll('.toast').forEach(node => node.remove())")

    async def test_settings_live_updates_preserve_drafts(self):
        created = self.new_project("Grove")
        pid = created["project"]["id"]
        await self.open(thread=created["coordinator"]["id"])
        await self.open_project_page_popup(pid)
        await self.click("#pp-fallback [data-fallback-role=worker] > button")
        await self.fill("#pp-desc", "Work in progress")
        self.api(f"/api/projects/{pid}", "PATCH", {
            "theme_color": "#123abc", "pinned": True, "approval_mode": "auto_local",
            "coordinator_running_mode": "queue", "name": "Green grove", "worker_model": "peer-model",
            "worker_fallback": {"enabled": False}, "coordinator_fallback": {"enabled": False},
        })
        await self.wait("q('#project-page-title').textContent === 'Green grove'")
        await self.wait("q('#pp-pinned').checked && q('#pp-color-hex').value === '#123ABC' && "
                        "q('#pp-approval-mode').value === 'auto_local' && q('#pp-coord-running-mode').value === 'queue'")
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#pp-coordinator-fallback-enabled').checked"))
        await self.wait("q('#pp-worker-fallback-enabled').checked && q('[data-fallback-role=worker] .fallback-row') && "
                        "document.activeElement === q('#pp-desc') && q('#pp-desc').value === 'Work in progress'")
        await self.click("#pp-pinned")
        await self.fill("#pp-color-hex", "#AABBCC")
        await self.cdp.eval_js(f"""(() => {{
            const original = window.fetch;
            window.fetch = async (url, opts) => {{
                if (url === '/api/projects/{pid}' && opts?.method === 'PATCH') {{
                    const body = JSON.parse(opts.body);
                    if (body.description) window.sentSettings = body;
                    else await new Promise(resolve => window.releaseMode = resolve);
                }}
                return original(url, opts);
            }};
            const select = document.querySelector('#pp-approval-mode');
            select.value = 'standard';
            select.dispatchEvent(new Event('change'));
        }})()""")
        await self.wait("window.releaseMode")
        await self.focus("#pp-color-hex")
        self.api(f"/api/projects/{pid}", "PATCH", {
            "theme_color": "#224466", "approval_mode": "auto_all", "coordinator_running_mode": "steer",
            "coordinator_fallback": {"enabled": True, "runtimes": [{"driver": "agy"}]},
        })
        await self.wait("q('#pp-coord-running-mode').value === 'steer' && q('#pp-coordinator-fallback-enabled').checked "
                        "&& q('[data-fallback-role=coordinator] .fallback-row')")
        await self.wait("!q('#pp-pinned').checked && q('#pp-approval-mode').value === 'standard' && "
                        "document.activeElement === q('#pp-color-hex') && q('#pp-color-hex').value === '#AABBCC'")
        await self.click("#btn-pp-save-project")
        await self.wait("window.sentSettings")
        self.assertEqual(set(await self.cdp.eval_js("sentSettings")),
                         {"description", "worker_fallback", "theme_color", "pinned"})
        await self.cdp.eval_js("releaseMode()")
        await self.wait("q('#toast-container').textContent.includes('Project settings saved')")
        saved = self.api(f"/api/projects/{pid}")["project"]
        self.assertEqual(saved["name"], "Green grove")
        self.assertEqual(saved["worker_model"], "peer-model")
        self.assertEqual(saved["coordinator_fallback"]["runtimes"][0]["driver"], "agy")

    async def test_settings_first_frame_desktop(self):
        await self.check_settings_first_frame(1440, 900, touch=False)

    async def test_settings_first_frame_tablet(self):
        await self.check_settings_first_frame(820, 1180, touch=True)

    async def check_settings_first_frame(self, width, height, *, touch):
        projects = [self.new_project(f"Studio {i:02d}") for i in range(18)]
        for i, item in enumerate(projects):
            self.api(f"/api/projects/{item['project']['id']}", "PATCH", {
                "pinned": True, "description": f"Workspace {i:02d}",
            })
        # Keep both rows away from the first few prefetched pins.
        current, target = projects[7], projects[9]
        a, b = (p["project"]["id"] for p in (current, target))
        tid = target["coordinator"]["id"]
        for p in (current, target):
            self.seed_unread_transcript(p["coordinator"]["id"], [
                (f"line-{p['project']['id']}-{i}", "assistant", f"History {i} " * 30, []) for i in range(600)
            ])
        await self.open(width, height, mobile=touch, thread=current["coordinator"]["id"])
        await self.fill("#composer-input", "Local draft")
        await self.cdp.eval_js(f"""(() => {{
            const original = window.fetch;
            window.gates = {{}};
            window.requests = [];
            const hold = path => new Promise(resolve => gates[path] = resolve);
            window.fetch = async (url, opts) => {{
                const path = String(url);
                requests.push(path);
                if (path.endsWith('/{a}?summary=1')) {{
                    const data = await (await original(url, opts)).json();
                    await hold(path);
                    data.project.worker_model = 'updated-model';
                    data.project.coordinator_fallback = {{enabled: false}};
                    data.project.pinned = false;
                    data.project.theme_color = '#128abc';
                    data.project.approval_mode = 'auto_local';
                    data.project.coordinator_running_mode = 'queue';
                    data.project.description = 'New description';
                    return Response.json(data);
                }}
                if (path.endsWith('/repos') || path.endsWith('/{b}?summary=1') ||
                    path.includes('/threads/{tid}') && !opts?.method) await hold(path);
                return original(url, opts);
            }};
            document.addEventListener('click', event => {{
                if (!event.target.closest('.project-page-trigger')) return;
                requestAnimationFrame(() => {{
                    const name = document.querySelector('#pp-name');
                    window.firstFrame = name.checkVisibility({{opacityProperty: true}}) && [
                        document.querySelector('#project-page-title').textContent, name.value,
                        document.querySelector('#pp-desc').value,
                    ];
                }});
            }}, true);
        }})()""")

        async def open_pin(pid, number):
            await self.cdp.eval_js("delete window.firstFrame")
            await self.open_project_page_popup(pid, from_pinned=True, touch=touch)
            await self.wait("'firstFrame' in window")
            self.assertEqual(await self.cdp.eval_js("firstFrame"), [f"Studio {number}"] * 2 + [f"Workspace {number}"])

        await open_pin(a, "07")
        await self.close_project_page_popup(touch=touch)
        await self.wait("val('#composer-input') === 'Local draft'")
        await open_pin(b, "09")
        await self.wait(f"gates['/api/projects/{b}?summary=1']")
        self.assertTrue(await self.cdp.eval_js("document.querySelector('#btn-pp-save-project').disabled"))
        await self.press("Escape", 27)
        await self.wait("!q('#project-page').checkVisibility()")
        await open_pin(b, "09")
        self.assertEqual(await self.cdp.eval_js(f"requests.filter(p => p.endsWith('/{b}?summary=1')).length"), 1)
        await self.fill("#pp-name", "Studio draft")
        await self.cdp.eval_js(f"gates['/api/projects/{b}?summary=1']()")
        await self.wait(f"Object.keys(gates).some(path => path.includes('/threads/{tid}'))")
        await self.wait("q('#pp-name').value === 'Studio draft' && !q('#btn-pp-save-project').disabled")
        await self.wait("document.activeElement === q('#pp-name')")
        await self.cdp.eval_js(f"gates['/api/projects/{a}/repos']()")
        await self.wait("q('#pp-repo-status').checkVisibility() && !q('#pp-repo-list').children.length")
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#btn-pp-retry-repos').checkVisibility()"))
        await self.cdp.eval_js(f"gates['/api/projects/{b}/repos']()")
        await self.wait("q('#pp-repo-list').innerText.includes('studio 09') && !q('#pp-repo-status').checkVisibility()")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#app').dataset.projectLoad"), "refreshing")
        await self.click("#btn-pp-save-project", touch=touch)
        await self.wait("q('#project-page-title').textContent === 'Studio draft'")
        self.assertEqual(self.api(f"/api/projects/{b}")["project"]["name"], "Studio draft")
        self.assertEqual(self.api(f"/api/projects/{a}")["project"]["name"], "Studio 07")
        self.assertFalse(await self.cdp.eval_js("requests.some(p => /\\/(memory|library)(\\?|$)/.test(p))"))
        await self.close_project_page_popup(touch=touch)
        await open_pin(a, "07")
        await self.wait("val('#composer-input') === 'Local draft'")
        await self.wait(f"requests.filter(p => p.endsWith('/{a}/repos')).length === 2")
        await self.wait(f"gates['/api/projects/{a}?summary=1']")
        await self.fill("#pp-instructions", "Keep this edit")
        await self.cdp.eval_js("Object.values(gates).forEach(release => release())")
        await self.wait("!q('#app').dataset.projectLoad && q('#pp-repo-list').innerText.includes('studio 07')")
        await self.wait("q('#pp-desc').value === 'New description' && q('#pp-worker-model').value === 'updated-model'")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#pp-instructions').value"), "Keep this edit")
        await self.wait("!q('#pp-pinned').checked && q('#pp-color-hex').value === '#128ABC' && "
                        "q('#pp-approval-mode').value === 'auto_local' && q('#pp-coord-running-mode').value === 'queue'")
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#pp-coordinator-fallback-enabled').checked"))
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#pp-name').value"), "Studio 07")

    async def test_settings_superseded_load_and_repository_retry(self):
        first, slow, last = [self.new_project(name) for name in ("First", "Slow", "Last")]
        a, b, c = (item["project"]["id"] for item in (first, slow, last))
        await self.open(thread=first["coordinator"]["id"])
        await self.cdp.eval_js(f"""(() => {{
            const original = window.fetch;
            let reads = 0;
            window.fetch = async (url, options) => {{
                if (url === '/api/projects/{b}?summary=1') {{
                    const response = await original(url, options);
                    await new Promise(resolve => window.releaseSlow = resolve);
                    return response;
                }}
                if (url === '/api/projects/{c}' && options?.method === 'PATCH') {{
                    const response = await original(url, options);
                    await new Promise(resolve => window.releaseSave = resolve);
                    window.saveReleased = true;
                    return response;
                }}
                if (url === '/api/projects' && window.saveReleased) {{
                    const data = await (await original(url, options)).json();
                    window.listRefreshed = true;
                    return Response.json(data);
                }}
                if (url === '/api/projects/{c}/repos') {{
                    if (++reads === 1) {{
                        const data = await (await original(url, options)).json();
                        data.repos[0].name = 'Stale repository';
                        await new Promise(resolve => window.releaseOldRepos = resolve);
                        return Response.json(data);
                    }}
                    if (reads === 2) throw new Error('fixture disconnected');
                }}
                return original(url, options);
            }};
        }})()""")
        await self.open_project_page_popup(b)
        await self.wait("window.releaseSlow && q('#pp-loading').checkVisibility()")
        await self.close_project_page_popup()
        await self.open_project_page_popup(c)
        await self.wait("window.releaseOldRepos && !q('#app').dataset.projectLoad")
        await self.close_project_page_popup()
        await self.open_project_page_popup(c)
        await self.fill("#pp-desc", "Still editing")
        await self.visible("#btn-pp-retry-repos")
        await self.click("#btn-pp-retry-repos")
        await self.wait("q('#pp-repo-list').innerText.includes('last')")
        await self.cdp.eval_js("releaseSlow(); releaseOldRepos()")
        await self.cdp.eval_js("new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)))")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#pp-name').value"), "Last")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#pp-desc').value"), "Still editing")
        self.assertNotIn("Stale repository", await self.cdp.eval_js("document.querySelector('#pp-repo-list').innerText"))
        await self.click("#btn-pp-save-project")
        await self.wait("window.releaseSave")
        await self.close_project_page_popup()
        await self.open_project_page_popup(a)
        await self.wait("!q('#app').dataset.projectLoad && q('#pp-repo-list').innerText.includes('first')")
        await self.fill("#pp-name", "Another draft")
        await self.cdp.eval_js("releaseSave()")
        await self.wait("window.listRefreshed")
        await self.cdp.eval_js("new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)))")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#pp-name').value"), "Another draft")
        self.assertEqual(await self.cdp.eval_js("location.hash"), f"#thread/{first['coordinator']['id']}")
        self.assertEqual(self.api(f"/api/projects/{c}")["project"]["description"], "Still editing")
        for pid in (a, b):
            self.assertFalse(self.api(f"/api/projects/{pid}")["project"].get("description"))

    async def test_settings_cached_summary_retry(self):
        first, second = [self.new_project(name) for name in ("First", "Second")]
        pid = first["project"]["id"]
        await self.open(thread=first["coordinator"]["id"])
        await self.switch_project(second["project"]["id"])
        await self.wait(f"location.hash === '#thread/{second['coordinator']['id']}' && !q('#app').dataset.projectLoad")
        await self.cdp.eval_js(f"""(() => {{
            const original = window.fetch;
            window.reads = 0;
            window.fetch = async (url, options) => {{
                if (url === '/api/projects/{pid}?summary=1' && ++reads === 1)
                    throw new Error('fixture disconnected');
                return original(url, options);
            }};
        }})()""")
        await self.open_project_page_popup(pid)
        await self.wait("q('#app').dataset.projectLoad === 'error' && q('#pp-name').value === 'First'")
        await self.close_project_page_popup()
        await self.click("#btn-project-retry")
        await self.wait("reads === 2 && !q('#app').dataset.projectLoad")
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#project-page').checkVisibility()"))

    @go_chrome_harness.with_sso
    async def test_disk_panel(self):
        self.api("/api/fs/workspaces", "POST", {"path": "disk", "init_git": True})
        workspace = self.scan / "disk"
        created = self.api("/api/projects", "POST", {"name": "Disk", "workspace_path": str(workspace)})
        project = created["project"]["id"]

        def worker(title):
            return self.api(f"/api/projects/{project}/threads", "POST", {
                "title": title, "workspace_mode": "worktree", "auto_start": False,
            })["thread"]

        resolved = worker("Resolved")
        idle = worker("Idle")
        old = datetime.now(timezone.utc) - timedelta(days=8)
        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            db.execute("UPDATE threads SET status='resolved', updated_at=? WHERE id=?",
                       (old.isoformat(), resolved["id"]))
        orphan = self.data / "worktrees" / project / "thr_sample"
        self.git(workspace, "worktree", "add", "-q", "-b", "terrace/disk-sample", str(orphan))
        tmp = self.data / "tmp"
        fresh, stale = tmp / "new", tmp / "old"
        fresh.write_bytes(b"new")
        stale.write_bytes(b"stale")
        for path in [stale, orphan, *orphan.rglob("*")]:
            os.utime(path, (old.timestamp(), old.timestamp()))

        await self.open(thread=created["coordinator"]["id"])
        await self.open_project_page_popup(project)
        await self.click("#pp-tab-btn-settings")
        await self.click("#disk-panel summary")
        await self.wait("q('#disk-summary progress') && !q('#disk-dry').matches(':disabled')")
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#disk-form input').checked"))
        await self.wait("q('#retention-summary').textContent.includes('Managed backups') && "
                        "q('#disk-retention strong').textContent === 'Retention'")
        await self.click("#disk-retention-preview")
        await self.wait("!q('#disk-retention-preview').matches(':disabled')")
        policy = self.api("/api/disk")["policy"]
        self.assertEqual((policy["compact_enabled"], policy["backup_rotate_enabled"],
                          policy["compact_after_days"]), (False, False, 7))
        await self.click("#disk-dry")
        await self.wait("q('#disk-summary').textContent.includes('Last run') && !q('#disk-dry').matches(':disabled')")
        await self.wait("q('#disk-summary').textContent.includes('Managed temporary files') && "
                        "q('#disk-rows').textContent.includes('Orphaned worktree')")
        preview = self.api("/api/disk")
        self.assertEqual(preview["snapshot"]["sizes"]["tmp"], 8)
        self.assertEqual(preview["last"]["tmp"]["eligible"], 1)
        self.assertEqual(preview["last"]["eligible"], 2)
        self.assertEqual(preview["last"]["skipped_reasons"], {"busy": 1})
        self.assertTrue(orphan.exists() and stale.exists())
        await self.cdp.eval_js("window.TerraceI18n.setLang('zh')")
        await self.wait("q('#disk-real').textContent === '立即清理' && q('#disk-summary').textContent.includes('托管临时文件')")
        await self.wait("q('#retention-summary').textContent.includes('未托管文件') && "
                        "q('#disk-retention strong').textContent === '数据留存'")
        await self.fill("#disk-form input[name=compact_after_days]", "9")
        await self.fill("#disk-form input[name=backup_keep_weekly]", "2")
        await self.click("#disk-form input[name=compact_enabled]")
        await self.click("#disk-form input[name=backup_rotate_enabled]")
        await self.fill("#disk-form input[name=idle_days]", "7")
        await self.fill("#disk-form input[name=resolved_idle_hours]", "48")
        await self.fill("#disk-form input[name=tmp_hours]", "36")
        await self.click("#disk-form input[name=enabled]")
        await self.click("#disk-form input[name=tmp_enabled]")
        await self.click("#disk-form button[type=submit]")
        await self.wait("!q('#disk-real').matches(':disabled') && q('#disk-summary').textContent.includes('0 项临时文件可清理')")
        saved = self.api("/api/disk")["policy"]
        self.assertEqual((saved["enabled"], saved["tmp_enabled"], saved["system_tmp"]), (True, False, False))
        self.assertEqual((saved["idle_days"], saved["tmp_hours"], saved["resolved_idle_hours"]), (7, 36, 48))
        self.assertEqual((saved["compact_enabled"], saved["compact_after_days"],
                          saved["backup_rotate_enabled"], saved["backup_keep_weekly"]), (True, 9, True, 2))
        self.assertEqual(json.loads((self.data / "janitor.json").read_text()), saved)
        await self.click("#disk-form input[name=tmp_enabled]")
        await self.click("#disk-form button[type=submit]")
        await self.wait("!q('#disk-real').matches(':disabled') && q('#disk-summary').textContent.includes('1 项临时文件可清理')")
        await self.cdp.eval_js("window.confirm = () => true")
        await self.click("#disk-real")
        await self.wait("q('#disk-summary').dataset.lastMode === 'real' && !q('#disk-real').matches(':disabled')")
        result = self.api("/api/disk")
        self.assertFalse(result["last"]["failed"])
        self.assertEqual(result["last"]["removed"], 2)
        self.assertEqual(result["last"]["tmp"]["removed"], 1)
        self.assertEqual(result["snapshot"]["sizes"]["tmp"], 3)
        self.assertFalse(orphan.exists())
        self.assertFalse(Path(resolved["workdir"]).exists())
        self.assertTrue(Path(idle["workdir"]).exists())
        self.assertFalse(stale.exists())
        self.assertEqual(fresh.read_bytes(), b"new")

    async def test_worker_playbook_settings_template_and_persistence(self):
        workspace = self.scan / "playbook"
        workspace.mkdir()
        created = self.api("/api/projects", "POST", {"name": "Playbook", "workspace_path": str(workspace)})
        project_id = created["project"]["id"]
        self.assertEqual(created["project"]["worker_playbook"], "")
        await self.open(thread=created["coordinator"]["id"])
        await self.open_project_page_popup(project_id)
        await self.click("#pp-tab-btn-settings")
        await self.wait("q('#pp-worker-playbook').checkVisibility() && q('#pp-worker-playbook').value === ''")
        await self.cdp.eval_js("window.TerraceI18n.setLang('zh')")
        await self.wait("q('#btn-pp-playbook-template').textContent === '插入建议模板'")
        await self.click("#btn-pp-playbook-template")
        await self.wait("q('#pp-worker-playbook').value.includes('工具链') && q('#btn-pp-playbook-template').disabled")
        await self.fill("#pp-worker-playbook", "Verify with the fixture gate.")
        await self.click("#btn-pp-save-project")
        await self.wait("q('#toast-container').textContent.includes('项目设置已保存')")
        self.assertEqual(self.api(f"/api/projects/{project_id}")["project"]["worker_playbook"],
                         "Verify with the fixture gate.")

        await self.close_project_page_popup()
        await self.open_project_page_popup(project_id)
        await self.wait("q('#pp-worker-playbook').checkVisibility() && q('#pp-worker-playbook').value === 'Verify with the fixture gate.'")
        await self.fill("#pp-worker-playbook", "")
        await self.cdp.eval_js("window.TerraceI18n.setLang('en')")
        await self.click("#btn-pp-playbook-template")
        await self.wait("q('#pp-worker-playbook').value.includes('Workspace and toolchain')")
        self.assertEqual(self.api(f"/api/projects/{project_id}")["project"]["worker_playbook"],
                         "Verify with the fixture gate.")

    async def test_desktop_boot_project_switcher_and_persisted_order(self):
        self.assertIn(b'id="btn-project-switcher"', self.api("/", raw=True))
        self.assertIn(b'projects.reordered', self.api("/static/app/ws.js", raw=True))
        meta = self.api("/api/meta")
        self.assertEqual(meta["file_scope"], "workspace")
        self.assertEqual([driver["id"] for driver in meta["catalog"]["drivers"]], ["claude", "codex", "pi", "agy"])
        drivers = {driver["id"]: driver["available"] for driver in meta["catalog"]["drivers"]}
        self.assertIs(drivers["pi"], False)
        self.assertEqual(self.server.args[0], str(self.binary))
        projects = [self.new_project(name) for name in ("Alpine", "Birch", "Cedar")]
        a, b, c = [entry["project"]["id"] for entry in projects]
        await self.open(thread=projects[0]["coordinator"]["id"])
        await self.click("#btn-project-switcher")
        await self.visible("#project-switcher-popover")
        self.assertEqual(await self.switcher_order(), [a, b, c])
        await self.fill("#project-switcher-search", "birch")
        self.assertEqual(await self.switcher_order(), [b])
        await self.click(".project-switcher-option")
        await self.wait("q('#project-switcher-name').textContent === 'Birch'")
        await self.click("#btn-project-switcher")
        await self.click("#btn-project-reorder")

        async with self.websocket() as ws:
            for step, expected in [(-1, [b, a, c]), (1, [a, b, c])]:
                await self.click(
                    f".project-switcher-row[data-project-id='{b}'] [data-step='{step}'][aria-disabled='false']"
                )
                event = await self.event(ws, "projects.reordered")
                self.assertEqual(event["project_ids"], expected)
                self.assertEqual([p["id"] for p in event["projects"]], expected)
                self.assertEqual(await self.switcher_order(), expected)

            await self.visible(".project-switcher-row:first-child [data-step='1'][aria-disabled='false']")
            await self.cdp.eval_js("""(() => {
                const rows = document.querySelectorAll('.project-switcher-row');
                const handle = rows[0].querySelector('[draggable="true"]');
                const target = rows[2];
                const dataTransfer = new DataTransfer();
                handle.dispatchEvent(new DragEvent('dragstart', {bubbles: true, dataTransfer}));
                const point = {bubbles: true, cancelable: true, dataTransfer,
                    clientY: target.getBoundingClientRect().bottom - 2};
                target.dispatchEvent(new DragEvent('dragover', point));
                if (!target.classList.contains('drop-after')) throw new Error("Missing drag indicator");
                target.dispatchEvent(new DragEvent('drop', point));
            })()""")
            self.assertEqual((await self.event(ws, "projects.reordered"))["project_ids"], [b, c, a])

            # An independent HTTP client changes order while the switcher is open.
            expected = [c, a, b]
            response = self.api("/api/projects/reorder", "PUT", {"project_ids": expected})
            self.assertEqual([p["id"] for p in response["projects"]], expected)
            self.assertEqual((await self.event(ws, "projects.reordered"))["project_ids"], expected)
            await self.wait(f"q('.project-switcher-row').dataset.projectId === {json.dumps(c)}")
            self.assertEqual(await self.switcher_order(), expected)

        await self.cdp.reload()
        await self.wait("q('#conn-dot.ok') && q('#project-switcher-name').textContent === 'Birch'")
        await self.click("#btn-project-switcher")
        self.assertEqual(await self.switcher_order(), expected)
        with closing(sqlite3.connect((self.data / "projects.db").as_uri() + "?mode=ro", uri=True)) as db:
            # The private chat container has no place in the workspace switcher.
            order = db.execute(
                "SELECT id, sort_order FROM projects WHERE kind='workspace' ORDER BY sort_order"
            ).fetchall()
        self.assertEqual([pid for pid, _ in order], expected)
        self.assertEqual(len({position for _, position in order}), 3)

    async def test_mobile_workspace_creation_and_git_worktree(self):
        await self.open(390, 844, mobile=True)
        await self.click("#btn-toggle-sidebar")
        await self.wait("q('#sidebar.open')?.getBoundingClientRect().left === 0")
        await self.click("#btn-new-project")
        await self.fill("#pf-name", "My New App!")
        await self.click("#btn-toggle-new-workspace")
        await self.wait(f"q('#nw-root').textContent === {json.dumps(str(self.scan))}")
        await self.wait("q('#nw-path').value === 'my-new-app' && q('#nw-init-git').checked")
        await self.click("#btn-create-workspace")
        workspace = self.scan / "my-new-app"
        await self.wait(f"q('#pf-workspace').value === {json.dumps(str(workspace))}")
        # A double click and an Enter while the create runs send one request.
        guard = await self.cdp.eval_js("""(() => {
            const form = document.querySelector('#project-form');
            const button = form.querySelector('[type=submit]');
            const label = button.textContent;
            button.click();
            const busy = [button.disabled, button.getAttribute('aria-busy')];
            button.click();
            form.requestSubmit();
            return [label, ...busy];
        })()""")
        self.assertEqual(guard, ["Create Project", True, "true"])
        await self.wait("q('#project-switcher-name').textContent === 'My New App!' && q('#coordinator-slot .active')")
        await self.click("#btn-new-thread")
        await self.fill("#tf-title", "First worker")
        await self.wait("q('#tf-mode').value === 'worktree' && q('#tf-title').value === 'First worker'")
        await self.click("#thread-form [type=submit]", touch=True)
        await self.wait("q('#active-thread-title').textContent === 'First worker'")

        project, = self.api("/api/projects")["projects"]
        worker, = [t for t in self.api(f"/api/projects/{project['id']}")["threads"] if t["role"] == "worker"]
        worktree = Path(worker["workdir"])
        self.assertEqual(worker["workspace_mode"], "worktree")
        self.assertTrue(worktree.is_relative_to(self.data / "worktrees"))
        self.assertTrue((workspace / ".git").is_dir())
        self.assertTrue((worktree / ".git").is_file())
        for path in (workspace, worktree):
            subject = self.git(path, "log", "-1", "--format=%s")
            self.assertEqual(subject.strip(), "Initial commit")

    async def test_desktop_multi_repository_worktree(self):
        await self.check_multi_repository_worktree(1440, 900)

    async def test_mobile_multi_repository_worktree(self):
        await self.check_multi_repository_worktree(390, 844, mobile=True)

    async def check_multi_repository_worktree(self, width, height, *, mobile=False):
        title = "#worker-active-thread-title" if width >= 1024 else "#active-thread-title"
        meta = "#worker-active-thread-meta" if width >= 1024 else "#active-thread-meta"
        resolve = "#worker-btn-resolve-thread" if width >= 1024 else "#btn-resolve-thread"
        project = self.new_project("Multi-repo test")
        pid = project["project"]["id"]
        second = self.scan / "second-repo"
        second.mkdir()
        self.git(second, "init", "-q", "-b", "main")
        (second / "only-in-second.txt").write_text("second repo")
        self.git(second, "add", "only-in-second.txt")
        self.git(second, "-c", "user.name=Terrace", "-c", "user.email=test@example.com",
                 "commit", "-qm", "Second repository")
        await self.open(width, height, mobile=mobile, thread=project["coordinator"]["id"])
        if mobile:
            await self.click("#btn-toggle-sidebar")
            await self.wait("q('#sidebar.open')?.getBoundingClientRect().left === 0")
        await self.click("#btn-new-thread")
        await self.visible("#modal-thread")
        await self.wait("!q('#tf-repo-field').checkVisibility() && q('#tf-mode').value === 'shared'")
        await self.click('#modal-thread button[data-close="modal-thread"]')

        await self.open_project_page_popup(pid, touch=mobile)
        await self.click("#pp-tab-btn-settings", touch=mobile)
        await self.visible("#pp-repositories")
        await self.wait("q('#pp-repo-list').children.length === 1")
        await self.click("#btn-pp-add-repo", touch=mobile)
        await self.fill("#pp-repo-name", "Second codebase")
        await self.fill("#pp-repo-path", str(second))
        await self.click("#btn-pp-save-repo", touch=mobile)
        await self.wait("q('#pp-repo-editor.hidden') && q('#pp-repo-list').children.length === 2")
        await self.wait("q('#pp-repo-list').lastElementChild.querySelector('.meta-chip').textContent === 'Git'")
        await self.wait("q('#pp-settings-form').scrollWidth <= q('#pp-settings-form').clientWidth")
        await self.close_project_page_popup(touch=mobile)
        if mobile:
            await self.click("#btn-toggle-sidebar", touch=True)
            await self.wait("q('#sidebar.open')?.getBoundingClientRect().left === 0")

        await self.click("#btn-new-thread")
        await self.visible("#tf-repo")
        repo, = [r for r in self.api(f"/api/projects/{pid}/repos")["repos"] if not r["is_default"]]
        await self.cdp.eval_js(f"""(() => {{
            const select = document.querySelector('#tf-repo');
            select.value = {json.dumps(repo["id"])};
            select.dispatchEvent(new Event('change', {{bubbles: true}}));
        }})()""")
        await self.wait("q('#tf-mode').value === 'worktree'")
        await self.fill("#tf-title", "Edit second codebase")
        await self.wait("q('#tf-title').value === 'Edit second codebase' && q('#thread-form').checkValidity()")
        await self.click("#thread-form [type=submit]", touch=mobile)
        await self.cdp.wait_for(
            f"document.querySelector('{title}').textContent === 'Edit second codebase'",
            timeout=30,
        )
        if width >= 1024:
            await self.visible(meta)
            await self.wait(f"q('{meta} .worker-repo-name').textContent === 'Second codebase'")
        else:
            await self.wait(f"q('{meta} .worker-repo-name')?.textContent === 'Second codebase' && q('{title}').title.includes('Second codebase')")
        worker, = [t for t in self.api(f"/api/projects/{pid}")["threads"] if t["role"] == "worker"]
        self.assertEqual(worker["repo_id"], repo["id"])
        self.assertEqual(worker["base_branch"], "main")
        self.assertRegex(worker["branch_name"], r"^terrace/edit-second-codebase-[a-z0-9]{6}$")
        self.assertEqual(self.git(second, "branch", "--format=%(refname:short)", "--list", worker["branch_name"]).strip(), worker["branch_name"])
        self.assertEqual((Path(worker["workdir"]) / "only-in-second.txt").read_text(), "second repo")
        await self.wait("q('#worker-git-bar:not(.hidden) #worker-git-bar-branch-name')?.textContent === " +
                        json.dumps(worker["branch_name"]) +
                        " && !q('.main-pane .branch-review')")
        if mobile and await self.cdp.eval_js("Boolean(document.querySelector('#sidebar.open'))"):
            await self.click("#btn-close-sidebar", touch=True)
            await self.wait("!q('#sidebar.open')")
        await self.wait("document.documentElement.scrollWidth === innerWidth && q('#app').scrollWidth <= innerWidth")

        await self.click(resolve, touch=mobile)
        await self.visible("#resolve-cleanup")
        await self.click("#resolve-cleanup", touch=mobile)
        await self.click("#resolve-form [type=submit]", touch=mobile)
        await self.cdp.wait_for(
            "document.querySelector('#modal-resolve.hidden') && document.body.textContent.includes('removed its worktree')",
            timeout=30,
        )
        self.assertFalse(Path(worker["workdir"]).exists())
        await self.wait(f"location.hash === '#thread/{project['coordinator']['id']}' && "
                        "!q('#worker-pane').checkVisibility() && history.state.terraceWorkerId === null")
        if not mobile:
            self.assertTrue(await self.cdp.eval_js("document.activeElement === document.querySelector('#composer-input')"))

    async def test_worktree_resolve_without_cleanup_and_retained_cleanup_retry(self):
        self.api("/api/fs/workspaces", "POST", {"path": "drafts", "init_git": True})
        project = self.api("/api/projects", "POST", {"name": "Drafts", "workspace_path": str(self.scan / "drafts")})
        pid, coord = project["project"]["id"], project["coordinator"]["id"]
        keep, dirty = [self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": title, "workspace_mode": "worktree", "auto_start": False,
        })["thread"] for title in ("Keep checkout", "Pending edits")]
        draft = Path(dirty["workdir"]) / "draft.txt"
        draft.write_text("Uncommitted edit")
        closed = (f"location.hash === '#thread/{coord}' && !q('#worker-pane').checkVisibility() && "
                  "history.state.terraceWorkerId === null && document.activeElement === q('#composer-input')")
        await self.open(thread=keep["id"])
        await self.click("#worker-btn-resolve-thread")
        await self.wait("q('#resolve-cleanup').checkVisibility() && !q('#resolve-cleanup').checked")
        await self.click("#resolve-form [type=submit]")
        await self.wait(closed)
        self.assertTrue(Path(keep["workdir"]).is_dir())

        await self.click(f'#worker-list [data-thread-id="{dirty["id"]}"]')
        await self.wait("q('#worker-active-thread-title').textContent === 'Pending edits'")
        await self.click("#worker-btn-resolve-thread")
        await self.click("#resolve-cleanup")
        await self.click("#resolve-form [type=submit]")
        await self.wait("q('#modal-resolve.hidden') && q('#toast-container').textContent.includes('uncommitted changes')")
        await self.wait(f"location.hash === '#thread/{dirty['id']}' && q('#worker-pane').checkVisibility() && "
                        "q('#worker-btn-resolve-thread').textContent === 'Reopen'")
        self.assertEqual(draft.read_text(), "Uncommitted edit")

        # Once the edits are safe outside the checkout, retry from the resolved thread's menu.
        draft.rename(self.root / "saved.txt")
        await self.click("#worker-btn-header-more")
        await self.click("#worker-btn-cleanup-worktree")
        await self.wait("q('#resolve-cleanup').checked")
        await self.click("#resolve-form [type=submit]")
        await self.wait(closed)
        self.assertFalse(Path(dirty["workdir"]).exists())

    async def test_code_preview_lines_and_markdown_copy(self):
        async def check_copy(expected, target):
            inner_text, selected, full = await self.cdp.eval_js("""(() => {
                const viewer = document.querySelector('.code-viewer');
                const rows = viewer.querySelectorAll('.is-target');
                const range = document.createRange();
                range.setStart(rows[0], 0);
                range.setEnd(rows[rows.length - 1], rows[rows.length - 1].childNodes.length);
                const selection = window.getSelection();
                selection.removeAllRanges();
                selection.addRange(range);
                const selected = selection.toString();
                range.selectNodeContents(viewer.querySelector('code'));
                const full = selection.toString();
                selection.removeAllRanges();
                return [viewer.innerText, selected, full];
            })()""")
            self.assertEqual(inner_text, expected)
            self.assertEqual(selected, target)
            self.assertEqual(full, expected)

        project = self.new_project("Source")
        workspace = Path(project["project"]["workspace_path"])
        lines = [f"score = {i}" for i in range(1, 161)]
        lines[115:118] = ['"""start', "", 'end"""']
        lines[-1] = "#" * 300
        source = "\r\n".join(lines)
        (workspace / "scores.py").write_bytes(source.encode())
        snippet = 'print("<score>")\n'
        markdown = "```py\n" + snippet + "```"
        (workspace / "notes.md").write_text(markdown)
        large_lines = ["return 1"] * 7200
        large_lines[254:258] = ["# before", "", "", "# after"]
        huge = "\n".join(large_lines) + "\n"
        (workspace / "large.py").write_text(huge)
        await self.open(thread=project["coordinator"]["id"])
        await self.fill("#composer-input", "[Scores](./scores.py#L116-L128) [Notes](./notes.md#L2) "
                        "[Large](./large.py#l6802-l6800)")
        await self.click("#btn-composer-md")
        await self.click("#btn-composer-preview")
        await self.cdp.eval_js("navigator.clipboard.writeText = async text => { window.copied = text; }")
        await self.click('#composer-preview .local-file-ref[data-preview-path*="scores.py"]')
        await self.wait("q('.code-viewer')?.scrollTop > 0 && q('.is-target .hljs-string')")
        self.assertTrue(await self.cdp.eval_js("""(() => {
            const v = document.querySelector('.code-viewer');
            const targets = [...v.querySelectorAll('.is-target')];
            const first = targets[0].getBoundingClientRect().top - v.getBoundingClientRect().top;
            return targets.length === 13 && targets.every((el, i) => +el.dataset.line === 116 + i)
                && first > 0 && first < v.clientHeight / 2 && v.scrollWidth > v.clientWidth;
        })()"""))
        await check_copy("\n".join(lines), "\n".join(lines[115:128]))
        await self.click("#fp-copy-text")
        self.assertEqual(await self.cdp.eval_js("window.copied"), source)
        await self.click("#modal-file-preview .modal-close")
        await self.click('#composer-preview .local-file-ref[data-preview-path*="notes.md"]')
        await self.wait("q('#fp-body .hljs-string')")
        await self.click("#fp-body .copy-code-btn")
        self.assertEqual(await self.cdp.eval_js("window.copied"), snippet)
        await self.click("#fp-toggle-md")
        await self.wait("q('.code-viewer .is-target')?.dataset.line === '2'")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('.code-viewer').textContent"), markdown)
        await self.click("#modal-file-preview .modal-close")
        await self.click('#composer-preview .local-file-ref[data-preview-path*="large.py"]')
        await self.wait("q('.code-viewer')?.scrollTop > 0 && !q('.code-viewer .hljs-keyword')")
        await check_copy(huge, "\n".join(large_lines[6799:6802]))

    async def test_code_preview_and_editor_line_anchors(self):
        project = self.new_project("Anchors")
        lines = [f"score = {i}" for i in range(1, 151)]
        (Path(project["project"]["workspace_path"]) / "scores.py").write_bytes("\r\n".join(lines).encode())
        cases = [("L116-128", 116, 128), ("116", 116, 116), ("116-128", 116, 128),
                 ("L5-L2", 2, 5), ("l149-999", 149, 150), ("L0", 1, 1)]
        await self.open(thread=project["coordinator"]["id"])
        await self.fill("#composer-input", " ".join(f"[{a}](./scores.py#{a})" for a, _, _ in cases))
        await self.click("#btn-composer-md")
        await self.click("#btn-composer-preview")
        for anchor, first, last in cases:
            with self.subTest(anchor=anchor):
                await self.click(f'#composer-preview .local-file-ref[data-preview-path$="#{anchor}"]')
                await self.wait("q('.code-viewer .is-target')")
                actual = await self.cdp.eval_js(
                    "[...document.querySelectorAll('.code-viewer .is-target')].map(row => +row.dataset.line)")
                self.assertEqual(actual, list(range(first, last + 1)))
                await self.click("#fp-edit-btn")
                await self.wait("q('#fp-editor')")
                selected = await self.cdp.eval_js("""(() => {
                    const editor = document.querySelector('#fp-editor');
                    return editor.value.slice(editor.selectionStart, editor.selectionEnd);
                })()""")
                self.assertEqual(selected, "\n".join(lines[first - 1:last]))
                await self.click("#modal-file-preview .modal-close")
                await self.wait("q('#modal-file-preview.hidden')")

    @go_chrome_harness.file_scope("host")
    async def test_desktop_host_editor_conflicts_literal_paths_and_changes(self):
        workspace = self.scan / "editor"
        # The fixture root contains the private data directory and cannot be listed.
        outside = self.root / "files" / "outside"
        nested = outside / "nested"
        nested.mkdir(parents=True)
        draft = outside / "notes#1.md"
        lines = "\n".join(f"Line {number}" for number in range(1, 25))
        draft.write_text(lines)
        version = 1_760_000_000_000_000_013
        os.utime(draft, ns=(version, version))
        percent = outside / "report%20v1.txt"
        percent.write_text("literal percent")
        plain = outside / "plain.md"
        plain.write_text(lines)

        self.api("/api/fs/workspaces", "POST", {"path": "editor", "init_git": True})
        change = workspace / "change.txt"
        change.write_text("first")
        self.git(workspace, "add", "change.txt")
        self.git(workspace, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "-qm", "Add change")
        project = self.api("/api/projects", "POST", {"name": "Editor", "workspace_path": str(workspace)})
        base = f"/api/projects/{project['project']['id']}/files"
        tid = project["coordinator"]["id"]
        await self.open(thread=tid)
        await self.press("p", 80, modifiers=2)
        await self.visible("#modal-open-file")
        await self.fill("#open-file-input", f"{nested}/")
        await self.wait(f"q('#open-file-dir').title === {json.dumps(str(nested))}")
        await self.click(f".open-file-entry[data-directory={json.dumps(str(outside))}]")
        await self.click(f".open-file-entry[data-file={json.dumps(str(draft))}]")
        await self.visible("#fp-outside")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#fp-outside').textContent.trim()"), "Outside workspace")
        await self.click("#fp-edit-btn")

        def file_info(path):
            return self.api(base + "/info?" + urlencode({"path": str(path), "thread_id": tid}))

        listing = self.api(base + "/list?" + urlencode({"dir": str(outside), "thread_id": tid}))
        self.assertEqual(listing["parent"], str(outside.parent))
        self.assertEqual(
            {e["name"]: (e["path"], e["size_bytes"], e["is_dir"]) for e in listing["entries"]}[draft.name],
            (str(draft), len(lines), False),
        )
        self.assertEqual(file_info(draft)["mtime_ns"], version)
        self.assertEqual(file_info(draft)["sha256"], hashlib.sha256(lines.encode()).hexdigest())
        self.assertEqual(self.api(file_info(draft)["raw_url"], raw=True), lines.encode())

        with draft.open() as previous:
            await self.fill("#fp-editor", "First save")
            await self.press("s", 83, modifiers=2)
            await self.wait("!q('#fp-dirty').checkVisibility()")
            self.assertEqual(previous.read(), lines)
            self.assertNotEqual(os.fstat(previous.fileno()).st_ino, draft.stat().st_ino)
        self.assertEqual(draft.read_text(), "First save")

        saved_version = draft.stat().st_mtime_ns
        draft.write_text("External!!")  # Same byte length. Keep mtime to exercise the hash guard alone.
        os.utime(draft, ns=(saved_version, saved_version))
        await self.fill("#fp-editor", "Stale draft")
        self.expected_errors[409, base + "/content"] += 1
        await self.press("s", 83, modifiers=2)
        await self.visible("#fp-conflict-banner")
        self.assertEqual(draft.read_text(), "External!!")
        await self.click("#fp-reload-btn")
        await self.wait("q('#fp-editor').value === 'External!!' && !q('#fp-conflict-banner').checkVisibility()")

        draft.write_text("Another external change")
        await self.fill("#fp-editor", "Overwrite from Chrome")
        self.expected_errors[409, base + "/content"] += 1
        await self.press("s", 83, modifiers=2)
        await self.visible("#fp-conflict-banner")
        await self.click("#fp-overwrite-btn")
        await self.wait("!q('#fp-dirty').checkVisibility() && !q('#fp-conflict-banner').checkVisibility()")
        self.assertEqual(draft.read_text(), "Overwrite from Chrome")
        await self.click("#modal-file-preview .modal-close")

        pct_info = file_info(percent)
        self.assertEqual(self.api(pct_info["raw_url"], raw=True), b"literal percent")
        self.api(base + "/content", "PUT", {
            "path": str(percent), "content": "quoted exact version",
            "expected_mtime_ns": str(pct_info["mtime_ns"]), "expected_sha256": pct_info["sha256"],
        })
        self.assertEqual(percent.read_text(), "quoted exact version")

        await self.fill("#composer-input", f"[Read these lines]({plain}#L10-L20)")
        await self.click("#btn-composer-md")
        await self.click("#btn-composer-preview")
        await self.click("#composer-preview .local-file-ref")
        await self.click("#fp-edit-btn")
        await self.wait("q('#fp-meta-text').textContent.endsWith('#L10-L20')")
        selected = await self.cdp.eval_js("""(() => {
            const editor = document.querySelector('#fp-editor');
            return editor.value.slice(editor.selectionStart, editor.selectionEnd);
        })()""")
        self.assertEqual(selected, "\n".join(lines.splitlines()[9:20]))
        await self.click("#modal-file-preview .modal-close")

        create = outside / "plan#1%20draft.md"
        await self.press("p", 80, modifiers=2)
        await self.fill("#open-file-input", str(create))
        await self.wait(f"q('#open-file-dir').title === {json.dumps(str(outside))}")
        self.expected_errors[404, base + "/info"] += 1
        await self.click("#btn-open-file-create")
        await self.visible("#fp-outside")
        await self.fill("#fp-editor", "# A new literal file")
        await self.press("s", 83, modifiers=2)
        await self.wait("!q('#fp-dirty').checkVisibility()")
        self.assertEqual(create.read_text(), "# A new literal file")
        await self.click("#modal-file-preview .modal-close")
        await self.press("p", 80, modifiers=2)
        await self.fill("#open-file-input", str(create))
        await self.click(f".open-file-entry[data-file={json.dumps(str(create))}]")
        await self.wait("q('#fp-body h1')?.textContent === 'A new literal file'")
        info = file_info(create)
        self.assertEqual(info["line_anchor"], "")
        self.assertEqual(self.api(info["raw_url"], raw=True), b"# A new literal file")
        await self.click("#modal-file-preview .modal-close")

        collision = outside / "plain.md#L10"
        await self.press("p", 80, modifiers=2)
        await self.fill("#open-file-input", str(collision))
        await self.wait(f"q('#open-file-dir').title === {json.dumps(str(outside))} && !q('#btn-open-file-create').disabled")
        self.expected_errors[404, base + "/info"] += 1
        await self.click("#btn-open-file-create")
        await self.fill("#fp-editor", "Literal anchor suffix")
        await self.press("s", 83, modifiers=2)
        await self.wait("!q('#fp-dirty').checkVisibility()")
        await self.click("#modal-file-preview .modal-close")
        self.assertEqual(collision.read_text(), "Literal anchor suffix")
        literal_info = file_info(collision.as_uri())
        self.assertEqual(literal_info["line_anchor"], "")
        self.assertEqual(self.api(literal_info["raw_url"], raw=True), b"Literal anchor suffix")
        collision.unlink()
        with self.assertRaises(HTTPError) as missing:
            self.api(literal_info["raw_url"], raw=True)
        self.assertEqual(missing.exception.code, 404)
        missing.exception.close()

        change.write_text("Working tree edit")
        await self.click("#btn-header-more")
        await self.visible("#btn-open-diff")
        await self.click("#btn-open-diff")
        await self.visible("#modal-diff")
        # Wait for the requested diff to replace the rows before clicking one.
        await self.wait("q('#diff-viewer').textContent.includes('Working tree edit')")
        await self.click(".diff-file-row[data-file-path='change.txt']")
        await self.wait("q('#modal-file-preview').checkVisibility() && q('#fp-body pre')?.textContent === 'Working tree edit'")
        await self.click("#modal-file-preview .modal-close")

        change.write_text("first")
        (workspace / "~").mkdir()
        renamed = "~/改动#1%20.txt"
        self.git(workspace, "mv", "change.txt", renamed)
        untracked = "~/untracked #2.txt"
        (workspace / untracked).write_text("Untracked content")
        (workspace / "odd\rname.txt").write_text("Carriage return")
        (workspace / "odd\nname.txt").write_text("Line feed")
        await self.click("#btn-refresh-diff")
        for path, content in ((renamed, "first"), (untracked, "Untracked content")):
            await self.click(f".diff-file-row[data-file-path={json.dumps(path, ensure_ascii=False)}]")
            await self.wait(f"q('#fp-body pre')?.textContent === {json.dumps(content)}")
            await self.click("#modal-file-preview .modal-close")
        await self.cdp.eval_js("""[...document.querySelectorAll('.diff-file-row')]
            .find(row => row.dataset.filePath === 'odd\\rname.txt').click()""")
        await self.wait("q('#fp-body pre')?.textContent === 'Carriage return'")

    @go_chrome_harness.with_sso
    async def test_desktop_branch_review_and_landing(self):
        await self.check_branch_review_and_landing(1440, 900, mobile=False)

    @go_chrome_harness.with_sso
    async def test_mobile_branch_review_and_landing(self):
        await self.check_branch_review_and_landing(390, 844, mobile=True)

    async def check_branch_review_and_landing(self, width, height, *, mobile):
        self.api("/api/fs/workspaces", "POST", {"path": "landing", "init_git": True})
        workspace = self.scan / "landing"
        self.git(workspace, "config", "user.name", "Terrace Fixture")
        self.git(workspace, "config", "user.email", "fixture@example.invalid")
        original = self.git(workspace, "rev-parse", "main").strip()
        created = self.api("/api/projects", "POST", {
            "name": "Landing", "workspace_path": str(workspace), "check_cmd": "test -f review.txt && echo passed",
        })
        project = created["project"]
        worker = self.api(f"/api/projects/{project['id']}/threads", "POST", {
            "title": "Ready worker with committed changes",
            "workspace_mode": "worktree", "auto_start": False,
        })["thread"]
        checkout = Path(worker["workdir"])
        (checkout / "review.txt").write_text("Reviewed result\n")
        self.git(checkout, "add", "review.txt")
        self.git(checkout, "commit", "-qm", "Add reviewed result")
        head = self.git(checkout, "rev-parse", "HEAD").strip()
        thread_path = f"/api/threads/{worker['id']}"

        async with self.websocket() as observer:
            self.api(thread_path + "/messages", "POST", {"content": "Report the committed branch"})
            await self.event(observer, "message.done", lambda data: data["thread_id"] == worker["id"])

            # A separate review goes to the Coordinator, who asks the user about publishing.
            coord = created["coordinator"]["id"]
            (self.root / "publish-approval-mode").touch()
            self.api(f"/api/threads/{coord}/messages", "POST", {"content": "Prepare release notes"})
            event = await self.event(observer, "thread.updated", lambda data:
                                     (data["thread"].get("pending_request") or {}).get("kind") == "review")
            handoff = event["thread"]
            self.assertEqual(handoff["pending_request"]["owner"], "coordinator")
            self.assertNotEqual(handoff["status"], "waiting_user")
            event = await self.event(observer, "thread.updated", lambda data:
                                     data["thread"]["id"] == coord and data["thread"]["status"] == "waiting_user")
            self.assertEqual(event["thread"]["pending_request"]["owner"], "user")
            self.assertTrue(event["thread"]["pending_request"]["approval"])

        await self.open(width, height, mobile=mobile)
        if mobile:
            await self.click("#btn-toggle-sidebar", touch=True)
        self.assertFalse(await self.cdp.eval_js("Boolean(document.querySelector('#land-queue'))"))
        active_row = f"#worker-list [data-thread-id='{worker['id']}']"
        await self.visible(active_row)
        await self.visible(f"{active_row} .thread-branch-tag")
        await self.visible(f"{active_row} .status-dot.done")
        await self.visible(f"#worker-list [data-thread-id='{handoff['id']}']")
        await self.visible(f"#coordinator-slot [data-thread-id='{coord}'] .status-dot.waiting_user")
        await self.wait("!q('#attention-group').checkVisibility()")
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#btn-resolve-done').checkVisibility()"))
        await self.click("#btn-project-switcher", touch=mobile)
        await self.wait("q('#project-switcher-list .project-attention-count')?.textContent === '1'")
        self.assertFalse(await self.cdp.eval_js("Boolean(document.querySelector('.project-land-count'))"))
        await self.click("#btn-project-switcher", touch=mobile)
        await self.click(active_row, touch=mobile)
        git_bar = "#worker-git-bar"
        more_btn = "#worker-btn-header-more" if width >= 1024 else "#btn-header-more"
        diff_toggle = "#worker-btn-open-diff" if width >= 1024 else "#btn-open-diff"
        resolve_btn = "#worker-btn-resolve-thread" if width >= 1024 else "#btn-resolve-thread"
        self.assertFalse(await self.cdp.eval_js("Boolean(document.querySelector('#header-branch-review, #worker-branch-review'))"))
        await self.visible(git_bar)
        await self.wait(f"q('{git_bar} .branch-check')?.dataset.status === 'unknown'")
        await self.wait(f"q('{git_bar}')?.textContent.includes('↑1 ↓0')")
        self.assertEqual(self.git(workspace, "rev-parse", "main").strip(), original)
        check_button = f"{git_bar} #worker-git-bar-check[data-branch-action='check']"
        land_button = "#changes-branch-review [data-branch-action='land']"
        await self.click(check_button, touch=mobile)
        await self.wait(f"q('{git_bar} .branch-check')?.dataset.status === 'passed'")

        await self.click(more_btn, touch=mobile)
        await self.visible(diff_toggle)
        await self.click(diff_toggle, touch=mobile)
        await self.visible("#modal-diff")
        await self.visible("#changes-branch-review .branch-check[data-status='passed']")
        await self.assert_branch_layout_fits("#changes-branch-review")
        await self.assert_branch_layout_fits(git_bar)
        await self.click(land_button, touch=mobile)
        await self.visible("#land-dialog[open]")
        await self.wait("q('#land-dialog-diffstat').textContent.includes('1 file changed') && q('#land-dialog-check').textContent === 'Check passed'")
        await self.assert_branch_layout_fits("#land-dialog")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#land-dialog-sha').textContent"), head)
        await self.click("#land-dialog-submit", touch=mobile)
        await self.wait(f"!q('#land-dialog').open && q('{git_bar} [data-branch-action=cleanup]')?.checkVisibility()")
        self.assertEqual(self.git(workspace, "rev-parse", "main").strip(), head)
        self.assertEqual((workspace / "review.txt").read_text(), "Reviewed result\n")
        await self.click("#modal-diff .modal-close", touch=mobile)
        await self.wait("!q('#modal-diff').checkVisibility()")
        await self.visible(resolve_btn)

        # The confirmation is the sole destructive action in this disposable repo.
        await self.cdp.eval_js("window.confirm = () => true")
        await self.click(f"{git_bar} [data-branch-action='cleanup']", touch=mobile)
        await self.wait(f"!q('{git_bar}').checkVisibility()")
        self.assertFalse(checkout.exists())
        self.assertEqual(self.git(workspace, "branch", "--list", worker["branch_name"]), "")
        await self.wait(f"q('{resolve_btn}')?.checkVisibility() && q('{resolve_btn}').disabled === false")
        await self.click(resolve_btn, touch=mobile)
        await self.wait(f"location.hash === '#thread/{coord}' && !q('#worker-pane').checkVisibility()")
        self.assertEqual(self.api(thread_path)["thread"]["status"], "resolved")
        await self.assert_swipe_layout(width, height)

    async def assert_branch_layout_fits(self, selector):
        sizes = await self.cdp.eval_js(f"""(() => {{
            const node = document.querySelector({json.dumps(selector)});
            return {{ local: node.scrollWidth - node.clientWidth,
                      page: document.documentElement.scrollWidth - innerWidth }};
        }})()""")
        self.assertLessEqual(sizes["local"], 0, selector)
        self.assertLessEqual(sizes["page"], 0, selector)

    async def test_desktop_replay_search_and_batched_diff_review(self):
        await self.check_replay_search_and_diff_review(1440, 900, mobile=False)

    async def test_mobile_replay_search_and_batched_diff_review(self):
        await self.check_replay_search_and_diff_review(390, 844, mobile=True)

    async def check_replay_search_and_diff_review(self, width, height, *, mobile):
        self.api("/api/fs/workspaces", "POST", {"path": "review", "init_git": True})
        workspace = self.scan / "review"
        file = workspace / "review.txt"
        file.write_text("Original first line\nOriginal second line\n")
        self.git(workspace, "add", file.name)
        self.git(workspace, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "-qm", "Add review fixture")
        file.write_text("Revised first line\n" + "Revised second line " + "x" * 180 + "\n")
        project = self.api("/api/projects", "POST", {"name": "Review", "workspace_path": str(workspace)})
        project_path = f"/api/projects/{project['project']['id']}"
        coordinator_path = f"/api/threads/{project['coordinator']['id']}"
        worker = self.api(project_path + "/threads", "POST", {
            "title": "Review worker", "workspace_mode": "shared", "auto_start": False,
        })["thread"]
        worker_path = f"/api/threads/{worker['id']}"
        async with self.websocket() as observer:
            self.set_reply("A quartzmarker appears in a different thread.")
            self.api(worker_path + "/messages", "POST", {"content": "Prepare the searchable transcript"})
            hit = await self.event(observer, "message.done", lambda d: d["thread_id"] == worker["id"])
            self.set_reply("Later transcript entry.")
            self.api(worker_path + "/messages", "POST", {"content": "Later content.\n\n" * 35})
            await self.event(observer, "message.done", lambda d: d["thread_id"] == worker["id"])

            await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": """
                const record = window.replayFixture = { sockets: [], frames: [], reconnect: null };
                const OpenSocket = window.WebSocket;
                const schedule = window.setTimeout.bind(window);
                window.WebSocket = class extends OpenSocket {
                  constructor(url) {
                    const target = new URL(url);
                    if (record.expiredEpoch) target.searchParams.set('epoch', 'expired-fixture-epoch');
                    super(target);
                    record.sockets.push(this);
                    this.addEventListener('message', event => {
                      record.frames.push(JSON.parse(event.data));
                    });
                  }
                };
                window.setTimeout = (handler, delay, ...args) => {
                  if (record.pause && (handler?.name === 'connectWs' || String(handler).includes('connectWs'))) {
                    record.reconnect = () => handler(...args);
                    return 0;
                  }
                  return schedule(handler, delay, ...args);
                };
            """})
            await self.open(width, height, mobile=mobile, thread=project["coordinator"]["id"])
            await self.wait("replayFixture.frames.some(frame => frame.type === 'ws.hello')")
            self.set_reply("The stream crossed the disconnect. 測試", hold=True, stream=True)
            before = len(self.cdp.network_requests)
            await self.cdp.eval_js("replayFixture.pause = true; replayFixture.sockets[0].close()")
            await self.wait("replayFixture.reconnect && q('#conn-dot.err')")
            self.api(coordinator_path + "/messages", "POST", {"content": "Run while Chrome is disconnected"})
            delta = await self.event(observer, "message.delta", lambda d: d["thread_id"] == project["coordinator"]["id"])
            await self.cdp.eval_js("replayFixture.pause = false; replayFixture.reconnect()")
            live_selector = f'[data-msg-id="{delta["message_id"]}"]'
            await self.wait(f"q({json.dumps(live_selector)})?.textContent.includes({json.dumps(delta['delta'])})")
            hello = await self.cdp.eval_js("replayFixture.frames.filter(f => f.type === 'ws.hello').at(-1).data")
            self.assertFalse(hello["resync_required"])
            self.assertGreater(hello["replayed"], 0)
            self.assertIn("after_seq=", await self.cdp.eval_js("replayFixture.sockets.at(-1).url"))
            self.assertFalse(any(
                urlsplit(url).path in {project_path, coordinator_path}
                for _, url in self.cdp.network_requests[before:]
            ))
            await self.cdp.eval_js("""
                const frame = structuredClone(replayFixture.frames.find(event => event.type === 'message.delta'));
                delete frame.data.content_bytes;
                replayFixture.sockets.at(-1).dispatchEvent(new MessageEvent('message', {data: JSON.stringify(frame)}));
            """)
            self.assertEqual(
                (await self.cdp.eval_js(f"document.querySelector({json.dumps(live_selector)}).textContent")).count(delta["delta"]),
                1,
            )
            (self.root / "release").touch()
            await self.event(observer, "message.done", lambda d: d["thread_id"] == project["coordinator"]["id"])

            if not mobile:
                await self.cdp.eval_js("""
                    replayFixture.reconnect = null;
                    replayFixture.pause = true;
                    replayFixture.expiredEpoch = true;
                    replayFixture.sockets.at(-1).close();
                """)
                await self.wait("replayFixture.reconnect && q('#conn-dot.err')")
                before = len(self.cdp.network_requests)
                self.set_reply("Snapshot recovered the missed reply.")
                self.api(coordinator_path + "/messages", "POST", {"content": "Run beyond the replay window"})
                recovered = await self.event(observer, "message.done", lambda d: d["thread_id"] == project["coordinator"]["id"])
                await self.cdp.eval_js("replayFixture.pause = false; replayFixture.reconnect()")
                recovered_selector = f'[data-msg-id="{recovered["message"]["id"]}"]'
                await self.wait(f"q({json.dumps(recovered_selector)})?.textContent.includes('Snapshot recovered the missed reply.')")
                self.assertTrue(await self.cdp.eval_js(
                    "replayFixture.frames.filter(f => f.type === 'ws.hello').at(-1).data.resync_required"
                ))
                self.assertTrue(any(urlsplit(url).path == project_path for _, url in self.cdp.network_requests[before:]))

            if mobile:
                await self.fill("#composer-input", "/search quartzmarker")
                await self.press("Enter", 13)
            else:
                await self.press("k", 75, modifiers=2)
                await self.fill("#quickjump-input", "quartzmarker")
            messages = "#worker-messages-container" if width >= 1024 else "#messages-container"
            hit_id = hit["message"]["id"]
            await self.click(f'#quickjump-messages [data-message-id="{hit_id}"]', touch=mobile)
            await self.wait(f"location.hash === '#thread/{worker['id']}' && "
                            f"q('[data-msg-id=\"{hit_id}\"].message-search-highlight')")
            await self.wait(f"""(() => {{
                const hit = q('[data-msg-id="{hit_id}"]').getBoundingClientRect();
                const messages = q('{messages}').getBoundingClientRect();
                return hit.top < messages.bottom && hit.bottom > messages.top;
            }})()""")

            more_btn = "#worker-btn-header-more" if width >= 1024 else "#btn-header-more"
            diff_toggle = "#worker-btn-open-diff" if width >= 1024 else "#btn-open-diff"
            await self.click(more_btn, touch=mobile)
            await self.visible(diff_toggle)
            await self.click(diff_toggle, touch=mobile)
            await self.visible("#modal-diff")
            await self.visible(".diff-review-line:has(.diff-line-add) .diff-review-add")
            added_lines = await self.cdp.eval_js("""[...document.querySelectorAll(
                '.diff-review-line:has(.diff-line-add)'
            )].map(line => line.dataset.reviewLine)""")
            comment_texts = ["Keep the first line concise.", "Please add a test for the second line."]
            self.assertEqual(len(added_lines), len(comment_texts))
            for row, comment in zip(added_lines, comment_texts):
                await self.click(f'[data-review-line="{row}"] .diff-review-add', touch=mobile)
                await self.fill(".diff-review-input", comment)
                await self.click(".diff-review-save", touch=mobile)
            self.assertEqual(await self.cdp.eval_js("document.querySelectorAll('.diff-review-note').length"), 2)
            self.assertEqual(await self.cdp.eval_js("""[
                document.documentElement,
                document.querySelector('#modal-diff .modal-diff-card'),
                document.querySelector('#diff-viewer'),
            ].map(element => element.scrollWidth - element.clientWidth)"""), [0, 0, 0])
            await self.click("#diff-review-send", touch=mobile)
            await self.event(observer, "message.done", lambda d: d["thread_id"] == worker["id"])
            await self.wait("!q('.diff-review-note')")
            user_messages = [m["content"] for m in self.api(worker_path)["messages"] if m["role"] == "user"]
            self.assertEqual(len(user_messages), 3)
            for part in [file.name, "@@", "Revised first line", "Revised second line", *comment_texts]:
                self.assertIn(part, user_messages[-1])

    async def test_pinned_projects_desktop(self):
        await self.check_pinned_projects(1440, 900, mobile=False)

    async def test_pinned_projects_tablet(self):
        await self.check_pinned_projects(820, 1180, mobile=True)

    async def test_pinned_projects_mobile(self):
        await self.check_pinned_projects(390, 844, mobile=True)

    async def check_pinned_projects(self, width, height, *, mobile):
        first = self.new_project(("Alpine " + "Long trail name " * 6).rstrip())
        second = self.new_project("Birch")
        a, b = (entry["project"]["id"] for entry in (first, second))
        names = {entry["project"]["id"]: entry["project"]["name"] for entry in (first, second)}
        worker = self.api(f"/api/projects/{b}/threads", "POST", {
            "title": "Waiting for input", "workspace_mode": "shared",
        })["thread"]
        self.api(f"/api/threads/{worker['id']}", "PATCH", {"status": "waiting_user"})

        await self.open(width, height, mobile=mobile, thread=first["coordinator"]["id"])
        section = "#pinned-projects-section"

        def pin_button(pid, pressed):
            return f"#project-switcher-list [data-project-id='{pid}'] button[aria-pressed='{pressed}']"

        def row(pid):
            return f"{section} [data-project-id='{pid}']"

        async def open_sidebar():
            if width <= 760 and await self.cdp.eval_js("!document.querySelector('#sidebar').classList.contains('open')"):
                await self.open_phone_sidebar()

        async def assert_order(*ids):
            await self.wait(f"""JSON.stringify([...document.querySelectorAll('{section} [data-project-id]')]
                .map(item => item.dataset.projectId)) === JSON.stringify({json.dumps(ids)})""")

        async def assert_no_overflow():
            self.assertEqual(await self.cdp.eval_js("""(() => {
                const nodes = [document.documentElement, ...document.querySelectorAll(
                    '#sidebar, #pinned-projects-list, #project-switcher-popover, #project-switcher-list'
                )];
                return [innerWidth, innerHeight, Math.max(...nodes.map(n => n.scrollWidth - n.clientWidth))];
            })()"""), [width, height, 0])

        await open_sidebar()
        await self.wait(f"q('{section}[hidden]') && !q('{section}').checkVisibility()")
        # Exercise the live count refresh while the projects are visible in the browser.
        self.api(f"/api/threads/{first['coordinator']['id']}", "PATCH", {"status": "running"})
        await self.click("#btn-project-switcher", touch=mobile)
        await self.visible("#project-switcher-popover")
        await self.wait("q('.project-switcher-row .project-running-count')?.textContent === '1'")
        async with self.websocket() as ws:
            for pid in (b, a):
                button = pin_button(pid, "false")
                await self.visible(button + "[aria-disabled='false']")
                self.assertEqual(await self.cdp.eval_js(
                    f"document.querySelector({json.dumps(button)}).getAttribute('aria-label')"
                ), f"Pin {names[pid]} to sidebar")
                await self.click(button, touch=mobile)
                updated = await self.event(ws, "project.updated", lambda d: d["project"]["id"] == pid)
                self.assertIs(updated["project"]["pinned"], True)
                await self.visible(pin_button(pid, "true") + "[aria-disabled='false']")
        await assert_order(a, b)
        await self.wait(f"""q({json.dumps(row(a) + ' [aria-current=true] .project-running-count')})?.textContent === '1'
            && q({json.dumps(row(b) + ' .project-attention-count')})?.textContent === '1'""")
        await assert_no_overflow()

        prev_boot_saved = await self.cdp.eval_js(
            "JSON.parse(localStorage.getItem('terrace_boot_snapshot_v1') || 'null')?.savedAt || 0"
        )
        await self.cdp.reload()
        await self.wait(
            "q('#conn-dot.ok') && !q('#conn-dot[data-stale=true]') && "
            "q('#project-switcher-name').textContent.startsWith('Alpine') && "
            f"(JSON.parse(localStorage.getItem('terrace_boot_snapshot_v1') || 'null')?.savedAt || 0) > {prev_boot_saved}"
        )
        await open_sidebar()
        await assert_order(a, b)
        self.assertEqual(self.api("/api/projects")["projects"][0]["pinned"], True)
        await self.visible(row(b) + " .pinned-project-select")
        await self.click(row(b) + " .pinned-project-select", touch=mobile)
        await self.wait(f"q('#project-switcher-name').textContent === 'Birch' && location.hash === '#thread/{second['coordinator']['id']}'")
        if width == 390:
            await self.wait("document.activeElement === q('#btn-toggle-sidebar') && !q('#sidebar.open')")
        await open_sidebar()
        await self.wait(f"q({json.dumps(row(b) + ' [aria-current=true]')})")
        if mobile:
            await self.wait(f"!q({json.dumps(row(b) + ' .project-pin-toggle')}).checkVisibility()")

        # This API write stands in for a second tab and causes a live WebSocket update.
        await self.click("#btn-project-switcher", touch=mobile)
        await self.visible("#project-switcher-popover")
        self.api(f"/api/projects/{a}", "PATCH", {"pinned": False})
        await assert_order(b)
        await self.visible(pin_button(a, "false"))
        await self.visible(pin_button(b, "true") + "[aria-disabled='false']")
        async with self.websocket() as ws:
            await self.click(pin_button(b, "true"), touch=mobile)
            updated = await self.event(ws, "project.updated", lambda d: d["project"]["id"] == b)
            self.assertIs(updated["project"]["pinned"], False)
        self.assertIs(self.api(f"/api/projects/{b}")["project"]["pinned"], False)
        await self.wait(f"q('{section}[hidden]') && !q('{section}').checkVisibility()")
        await self.visible(pin_button(b, "false") + "[aria-disabled='false']")
        await assert_no_overflow()

    async def test_pin_click_does_not_wait_for_idle_summary(self):
        await self.check_pin_summary_race(prefetch_first=False)

    async def test_pin_click_refreshes_even_if_idle_summary_returns_first(self):
        await self.check_pin_summary_race(prefetch_first=True)

    async def check_pin_summary_race(self, *, prefetch_first):
        garden = self.new_project("Garden")["coordinator"]["id"]
        pid = self.new_project("Orchard")["project"]["id"]
        self.api(f"/api/projects/{pid}", "PATCH", {"pinned": True})
        await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": f"""
            const request = window.fetch.bind(window);
            window.gates = {{}};
            window.fetch = async (url, opts) => {{
                const response = await request(url, opts);
                if (url === '/api/projects/{pid}?summary=1') {{
                    const key = opts?.priority === 'low' ? 'idle' : 'fresh';
                    await new Promise(resolve => gates[key] = resolve);
                }}
                return response;
            }};
        """})
        await self.open(thread=garden)
        await self.wait("gates.idle")
        # Deliver the creation event before navigation, so transition replay cannot mask a stale read.
        await self.cdp.eval_js(f"""import('./static/app/state.js').then(m => {{
            window.idleRead = m.projectSnapshotInFlight.get('{pid}');
            m.state.ws.addEventListener('message', event => {{
                if (event.data === 'pong') return;
                const msg = JSON.parse(event.data);
                if (msg.type === 'thread.created') window.created = msg.data.thread.id;
            }});
        }})""")
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Pruning notes", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        await self.wait(f"window.created === '{worker}'")
        await self.click(f'#pinned-projects-list [data-project-id="{pid}"] .pinned-project-select')
        await self.wait("gates.fresh")
        if prefetch_first:
            await self.cdp.eval_js("gates.idle(); idleRead")
        await self.cdp.eval_js("gates.fresh()")
        row = f'#worker-list [data-thread-id="{worker}"]'
        await self.visible(row)
        if not prefetch_first:
            await self.cdp.eval_js("gates.idle(); idleRead")
        await self.visible(row)
        self.assertTrue(await self.cdp.eval_js(f"""import('./static/app/state.js').then(m =>
            [m.state, m.projectSnapshotCache.get('{pid}')].every(s => s.threads.some(t => t.id === '{worker}')))"""))

    async def test_pin_click_survives_live_count_refresh_and_reload(self):
        project = self.new_project("Alpine")
        other = self.new_project("Birch")
        pid = other["project"]["id"]
        coordinator = project["coordinator"]["id"]
        await self.open(thread=coordinator)
        await self.click("#btn-project-switcher")
        row = f"#project-switcher-list [data-project-id='{pid}']"
        button = row + " .project-pin-toggle"
        await self.visible(button)
        point = await self.cdp.eval_js(f"""(() => {{
            window.pressedPin = document.querySelector({json.dumps(button)});
            const rect = window.pressedPin.getBoundingClientRect();
            return {{ x: rect.x + rect.width / 2, y: rect.y + rect.height / 2 }};
        }})()""")
        async with self.websocket() as ws:
            await self.cdp.send("Input.dispatchMouseEvent", {
                "type": "mousePressed", "button": "left", "clickCount": 1, **point,
            })
            self.api(f"/api/threads/{other['coordinator']['id']}", "PATCH", {"status": "running"})
            await self.wait(f"q({json.dumps(row + ' .project-running-count')})?.textContent === '1'")
            self.assertTrue(await self.cdp.eval_js("window.pressedPin.isConnected"),
                            "live refresh canceled the pending pin click")
            await self.cdp.send("Input.dispatchMouseEvent", {
                "type": "mouseReleased", "button": "left", "clickCount": 1, **point,
            })
            update = await self.event(ws, "project.updated", lambda data: data["project"]["id"] == pid)
            self.assertTrue(update["project"]["pinned"])

        await self.cdp.reload()
        await self.visible(f"#pinned-projects-list [data-project-id='{pid}'] .pinned-project-select")
        self.assertTrue(self.api(f"/api/projects/{pid}")["project"]["pinned"])

    async def test_pin_settings_quick_unpin_and_rollback(self):
        project = self.new_project("Settings and rollback")
        pid = project["project"]["id"]
        await self.open(thread=project["coordinator"]["id"])
        await self.open_project_page_popup(pid)
        await self.click("#pp-tab-btn-settings")
        await self.wait("q('#pp-pinned').checkVisibility() && !q('#pp-pinned').checked")
        await self.click("#pp-pinned")
        self.api(f"/api/projects/{pid}", "PATCH", {"pinned": True})
        await self.visible(".pinned-project-select[aria-current=true]")
        await self.click("#pp-pinned")
        await self.click("#btn-pp-save-project")
        await self.wait("q('#pinned-projects-section[hidden]')")
        self.assertIs(self.api(f"/api/projects/{pid}")["project"]["pinned"], False)

        await self.wait("!q('#pp-pinned').checked")
        await self.click("#pp-pinned")
        await self.click("#btn-pp-save-project")
        await self.wait("q('.pinned-project-select[aria-current=true]')")
        await self.close_project_page_popup()
        await self.wait("!q('#project-page').checkVisibility() && q('#coordinator-pane').checkVisibility()")

        quick = ".pinned-project-unpin"
        await self.wait(f"getComputedStyle(q('{quick}')).opacity === '0'")
        await self.cdp.eval_js("""
          const realFetch = window.fetch;
          window.fetch = (path, options) => options?.method === 'PATCH'
            ? new Promise((resolve, reject) => { window.rejectPin = () => reject(new Error('Offline')); })
            : realFetch(path, options);
        """)
        await self.focus(".pinned-project-select")
        await self.press("Tab", 9)
        await self.wait("document.activeElement === q('.pinned-project-page:focus-visible') && getComputedStyle(q('.pinned-project-page')).opacity === '1'")
        await self.press("Tab", 9)
        await self.wait(f"document.activeElement === q('{quick}:focus-visible') && getComputedStyle(q('{quick}')).opacity === '1'")
        enter = {"key": "Enter", "code": "Enter", "windowsVirtualKeyCode": 13}
        await self.cdp.send("Input.dispatchKeyEvent", {"type": "keyDown", "text": "\r", **enter})
        await self.cdp.send("Input.dispatchKeyEvent", {"type": "keyUp", **enter})
        await self.wait("window.rejectPin && q('#pinned-projects-section[hidden]')")
        self.assertIs(self.api(f"/api/projects/{pid}")["project"]["pinned"], True)
        await self.cdp.eval_js("window.fetch = realFetch; window.rejectPin()")
        await self.visible(".pinned-project-select[aria-current=true]")
        await self.wait("q('#toast-container')?.textContent.includes('Could not save project pin')")

        point = await self.cdp.eval_js("""(() => {
            const { x, y, width, height } = document.querySelector('.pinned-project-row').getBoundingClientRect();
            return { x: x + width / 2, y: y + height / 2 };
        })()""")
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", **point})
        await self.wait(f"getComputedStyle(q('{quick}')).opacity === '1'")
        async with self.websocket() as ws:
            await self.click(quick)
            updated = await self.event(ws, "project.updated")
            self.assertIs(updated["project"]["pinned"], False)
        await self.wait("q('#pinned-projects-section[hidden]') && q('#coordinator-slot .active')")
        self.assertIs(self.api(f"/api/projects/{pid}")["project"]["pinned"], False)

    async def test_later_project_unpin_wins_over_delayed_pin_response(self):
        project = self.new_project("Concurrent updates")
        pid = project["project"]["id"]
        await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": """
          window.WebSocket = class extends WebSocket {
            constructor(...args) {
              super(...args);
              this.addEventListener('message', ({data}) => {
                const message = JSON.parse(data);
                if (message.type === 'project.updated') window.lastProjectUpdate = message.data.project;
              });
            }
          };
        """})
        await self.open(thread=project["coordinator"]["id"])
        await self.cdp.eval_js("""
          const originalFetch = window.fetch;
          window.fetch = (path, options) => {
            if (options?.method === 'PATCH') {
              return originalFetch(path, options).then(response => new Promise(resolve => {
                window.releasePin = () => resolve(response);
              }));
            }
            if (path === '/api/projects') return new Promise(() => {});
            return originalFetch(path, options);
          };
        """)
        await self.click("#btn-project-switcher")
        await self.click("#project-switcher-list .project-pin-toggle")
        await self.wait("window.releasePin && window.lastProjectUpdate?.pinned === true")
        await self.visible(".pinned-project-select")
        await self.open_project_page_popup(pid)
        await self.click("#pp-tab-btn-settings")
        await self.wait("q('#pp-pinned').checkVisibility() && q('#pp-pinned').checked && q('#pp-pinned').disabled")

        self.api(f"/api/projects/{pid}", "PATCH", {"pinned": False})
        await self.wait("window.lastProjectUpdate?.pinned === false && q('#pinned-projects-section[hidden]')"
                        " && !q('#pp-pinned').checked && q('#pp-pinned').disabled")
        await self.cdp.eval_js("window.releasePin()")
        await self.wait("q('#pinned-projects-section[hidden]') && !q('#pp-pinned').checked && !q('#pp-pinned').disabled")

    async def test_project_switch_sidebar_scroll_desktop(self):
        await self.check_project_switch_sidebar_scroll(1440, 900, mobile=False)

    async def test_project_switch_sidebar_scroll_mobile(self):
        await self.check_project_switch_sidebar_scroll(390, 844, mobile=True)

    async def check_project_switch_sidebar_scroll(self, width, height, *, mobile):
        projects = [self.new_project(f"Garden {i:02d}") for i in range(16)]
        for entry in projects:
            self.api(f"/api/projects/{entry['project']['id']}", "PATCH", {"pinned": True})
        first, second = projects[5:7]
        for entry in (first, second):
            pid = entry["project"]["id"]
            for i in range(18):
                worker = self.api(f"/api/projects/{pid}/threads", "POST", {
                    "title": f"Survey {i}", "workspace_mode": "shared", "auto_start": False,
                })["thread"]
                if i == 0:
                    entry["oldest"] = worker["id"]

        await self.open(width, height, mobile=mobile, thread=first["oldest"])
        if mobile:
            await self.open_phone_sidebar()
        await self.wait("document.querySelectorAll('.pinned-project-row').length === 16"
                        " && document.querySelectorAll('#worker-list .thread-item').length === 18")
        # A deep offset would be clamped while the loading placeholder replaces the rows.
        scroll = "document.querySelector('.sidebar-scroll')"
        before = await self.cdp.eval_js(f"{scroll}.scrollTop = 650")
        self.assertEqual(await self.cdp.eval_js(f"{scroll}.scrollTop"), before)
        await self.click("#btn-project-switcher", touch=mobile)
        await self.click(f"#project-switcher-list [data-project-id='{second['project']['id']}'] .project-switcher-option",
                         touch=mobile)
        await self.wait(f"location.hash === '#thread/{second['coordinator']['id']}' && !q('#app[data-project-load]')")
        self.assertEqual(await self.cdp.eval_js(f"{scroll}.scrollTop"), before)
        if mobile:
            await self.open_phone_sidebar()

        # Returning via a visible pin restores the saved worker far below the fold.
        pin = f".pinned-project-row[data-project-id='{first['project']['id']}'] .pinned-project-select"
        await self.cdp.eval_js(f"{scroll}.scrollTop = 100")
        await self.click(pin, touch=mobile)
        row = f"#worker-list [data-thread-id='{first['oldest']}']" + (".active" if mobile else ".is-open-thread")
        await self.wait(f"q({json.dumps(row)}) && !q('#app[data-project-load]')")
        if mobile:
            # A narrow worker can expose the sidebar through its header menu.
            self.assertTrue(await self.cdp.eval_js("""(() => {
                const toggle = document.querySelector('#btn-toggle-sidebar');
                const trigger = toggle.checkVisibility() ? toggle : document.querySelector('#btn-header-more');
                return trigger.checkVisibility() && document.activeElement === trigger;
            })()"""))
            await self.open_phone_sidebar()
        else:
            self.assertTrue(await self.cdp.eval_js(
                f"document.activeElement === document.querySelector({json.dumps(pin)})"
            ))
        self.assertEqual(await self.cdp.eval_js(f"{scroll}.scrollTop"), 100)
        self.assertTrue(await self.cdp.eval_js(
            f"document.querySelector({json.dumps(row)}).getBoundingClientRect().top > {scroll}.getBoundingClientRect().bottom"
        ))

    async def test_pinned_projects_unbounded_height_desktop(self):
        await self.check_pinned_projects_unbounded_height(1440, 900, mobile=False)

    async def test_pinned_projects_unbounded_height_mobile(self):
        await self.check_pinned_projects_unbounded_height(390, 844, mobile=True)

    async def check_pinned_projects_unbounded_height(self, width, height, *, mobile):
        projects = [
            self.new_project(
                f"Pinned {i:02d}" + (" Long trail name for horizontal overflow check" if i == 1 else "")
            )
            for i in range(1, 13)
        ]
        for entry in projects:
            self.api(f"/api/projects/{entry['project']['id']}", "PATCH", {"pinned": True})
        first = projects[0]
        pid = first["project"]["id"]
        for i in range(1, 5):
            self.api(f"/api/projects/{pid}/threads", "POST", {
                "title": f"Active worker {i} below twelve pins", "workspace_mode": "shared",
            })
        resolved_worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Resolved worker below twelve pins", "workspace_mode": "shared",
        })["thread"]
        self.api(f"/api/threads/{resolved_worker['id']}", "PATCH", {"status": "done"})
        self.api(f"/api/threads/{resolved_worker['id']}/resolve", "POST")

        await self.open(width, height, mobile=mobile, thread=first["coordinator"]["id"])

        async def open_sidebar():
            if width <= 760 and await self.cdp.eval_js("!document.querySelector('#sidebar').classList.contains('open')"):
                await self.open_phone_sidebar()

        await open_sidebar()
        resolved_row = f"#resolved-list [data-thread-id='{resolved_worker['id']}']"
        await self.wait(
            "document.querySelectorAll('#pinned-projects-list .pinned-project-row').length === 12"
            " && document.querySelectorAll('#worker-list .thread-item').length === 4"
            " && q('#resolved-section:not(.hidden)')"
        )
        last_worker_id = await self.cdp.eval_js(
            "document.querySelector('#worker-list .thread-item:last-child').dataset.threadId"
        )
        active_row = f"#worker-list [data-thread-id='{last_worker_id}']"

        metrics = await self.cdp.eval_js(f"""(() => {{
            const sidebar = document.querySelector('#sidebar');
            const scroll = document.querySelector('.sidebar-scroll');
            const pinned = document.querySelector('#pinned-projects-list');
            const top = document.querySelector('.sidebar-top');
            const picker = document.querySelector('.project-picker-wrap');
            const footer = document.querySelector('.sidebar-footer');
            const worker = document.querySelector({json.dumps(active_row)});
            const style = getComputedStyle(pinned);
            const overflowNodes = [document.documentElement, ...document.querySelectorAll(
                '#sidebar, .sidebar-scroll, #pinned-projects-list, #worker-list, #resolved-section'
            )];
            return {{
                viewport: [innerWidth, innerHeight],
                maxHeight: style.maxHeight,
                overflowY: style.overflowY,
                pinnedCount: pinned.querySelectorAll('.pinned-project-row').length,
                pinnedHeight: pinned.getBoundingClientRect().height,
                pinnedClip: pinned.scrollHeight - pinned.clientHeight,
                sidebarScrollable: scroll.scrollHeight > scroll.clientHeight,
                workerBelowFold: worker.getBoundingClientRect().bottom > scroll.getBoundingClientRect().bottom,
                workerHeight: worker.getBoundingClientRect().height,
                topRectTop: top.getBoundingClientRect().top,
                pickerRectTop: picker.getBoundingClientRect().top,
                footerBottomGap: Math.abs(footer.getBoundingClientRect().bottom - sidebar.getBoundingClientRect().bottom),
                maxOverflow: Math.max(...overflowNodes.map(n => n.scrollWidth - n.clientWidth)),
            }};
        }})()""")
        self.assertEqual(metrics["viewport"], [width, height], metrics)
        self.assertEqual(metrics["maxHeight"], "none", metrics)
        self.assertEqual(metrics["overflowY"], "visible", metrics)
        self.assertEqual(metrics["pinnedCount"], 12, metrics)
        self.assertGreater(metrics["pinnedHeight"], 300, metrics)
        self.assertEqual(metrics["pinnedClip"], 0, metrics)
        self.assertTrue(metrics["sidebarScrollable"], metrics)
        self.assertTrue(metrics["workerBelowFold"], metrics)
        self.assertGreater(metrics["workerHeight"], 20, metrics)
        self.assertLessEqual(metrics["footerBottomGap"], 1.5, metrics)
        self.assertEqual(metrics["maxOverflow"], 0, metrics)

        # Scroll sidebar down to reach Resolved and Active Threads without moving fixed chrome.
        await self.click("#resolved-section > summary", touch=mobile)
        await self.wait(f"q('#resolved-section[open]') && q({json.dumps(resolved_row)})?.checkVisibility()")
        scrolled = await self.cdp.eval_js(f"""(() => {{
            const scroll = document.querySelector('.sidebar-scroll');
            const worker = document.querySelector({json.dumps(active_row)});
            const top = document.querySelector('.sidebar-top');
            const picker = document.querySelector('.project-picker-wrap');
            const footer = document.querySelector('.sidebar-footer');
            const sidebar = document.querySelector('#sidebar');
            worker.scrollIntoView({{ block: 'center', inline: 'nearest' }});
            const scrollRect = scroll.getBoundingClientRect();
            const workerRect = worker.getBoundingClientRect();
            return {{
                scrollTop: scroll.scrollTop,
                workerInView: workerRect.top >= scrollRect.top - 1 && workerRect.bottom <= scrollRect.bottom + 1,
                topRectTop: top.getBoundingClientRect().top,
                pickerRectTop: picker.getBoundingClientRect().top,
                footerBottomGap: Math.abs(footer.getBoundingClientRect().bottom - sidebar.getBoundingClientRect().bottom),
            }};
        }})()""")
        self.assertGreater(scrolled["scrollTop"], 0, scrolled)
        self.assertTrue(scrolled["workerInView"], scrolled)
        self.assertAlmostEqual(scrolled["topRectTop"], metrics["topRectTop"], delta=1.5)
        self.assertAlmostEqual(scrolled["pickerRectTop"], metrics["pickerRectTop"], delta=1.5)
        self.assertLessEqual(scrolled["footerBottomGap"], 1.5, scrolled)

        await self.click(active_row, touch=mobile)
        await self.wait(f"location.hash === '#thread/{last_worker_id}'")

        # Project switcher popover stays positioned above the scrollable sidebar body with zero overflow.
        await open_sidebar()
        await self.click("#btn-project-switcher", touch=mobile)
        await self.visible("#project-switcher-popover")
        popover = await self.cdp.eval_js("""(() => {
            const pop = document.querySelector('#project-switcher-popover');
            const rect = pop.getBoundingClientRect();
            const hit = document.elementFromPoint(rect.x + rect.width / 2, rect.y + Math.min(24, rect.height / 2));
            const overflowNodes = [document.documentElement, ...document.querySelectorAll(
                '#sidebar, .sidebar-scroll, #pinned-projects-list, #project-switcher-popover, #project-switcher-list'
            )];
            return {
                aboveScroll: Boolean(hit && pop.contains(hit)),
                maxOverflow: Math.max(...overflowNodes.map(n => n.scrollWidth - n.clientWidth)),
            };
        })()""")
        self.assertTrue(popover["aboveScroll"], popover)
        self.assertEqual(popover["maxOverflow"], 0, popover)

    async def test_desktop_project_page_diff_modal_and_minimal_headers(self):
        self.api("/api/fs/workspaces", "POST", {"path": "alpha-repo", "init_git": True})
        alpha_ws = self.scan / "alpha-repo"
        self.git(alpha_ws, "config", "user.name", "Terrace Fixture")
        self.git(alpha_ws, "config", "user.email", "fixture@example.invalid")
        (alpha_ws / "base.txt").write_text("initial base\n")
        self.git(alpha_ws, "add", "base.txt")
        self.git(alpha_ws, "commit", "-qm", "Initial base commit")

        alpha = self.api("/api/projects", "POST", {"name": "Alpha", "workspace_path": str(alpha_ws)})
        alpha_pid, alpha_coord = alpha["project"]["id"], alpha["coordinator"]["id"]
        beta = self.new_project("Beta")
        beta_pid = beta["project"]["id"]

        self.api(f"/api/projects/{alpha_pid}/memory", "POST", {
            "category": "decisions", "key": "Alpha decision", "content": "Alpha shared fact",
        })
        self.api(f"/api/projects/{alpha_pid}/library/note", "POST", {
            "title": "Alpha spec", "content": "Alpha reference content", "tags": ["arch"],
        })
        self.api(f"/api/projects/{beta_pid}/memory", "POST", {
            "category": "notes", "key": "Beta note", "content": "Beta shared fact",
        })
        self.api(f"/api/projects/{beta_pid}/library/note", "POST", {
            "title": "Beta guide", "content": "Beta reference content", "tags": ["ops"],
        })

        shared_worker = self.api(f"/api/projects/{alpha_pid}/threads", "POST", {
            "title": "Shared worker", "workspace_mode": "shared", "auto_start": False,
        })["thread"]
        wt_worker = self.api(f"/api/projects/{alpha_pid}/threads", "POST", {
            "title": "Worktree worker", "workspace_mode": "worktree", "auto_start": False,
        })["thread"]
        (alpha_ws / "base.txt").write_text("main workspace edit\n")
        wt_dir = Path(wt_worker["workdir"])
        (wt_dir / "wt.txt").write_text("isolated worktree change\n")
        self.git(wt_dir, "add", "wt.txt")
        self.git(wt_dir, "commit", "-qm", "Add isolated worktree file")

        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            db.execute("UPDATE threads SET total_input_tokens = 10000, total_output_tokens = 5000 WHERE id = ?", (alpha_coord,))

        await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {
            "source": "localStorage.setItem('terrace_project_page_tab', 'library')",
        })
        await self.open(1440, 900, thread=alpha_coord)
        await self.visible("#coordinator-pane")

        # 1. Drawer, Expand all, and per-chat token pill are gone; Open file icon sits beside Diff in chat header, NOT in Project Page.
        initial_state = await self.cdp.eval_js("""({
            drawer: Boolean(document.querySelector('#drawer')),
            drawerBackdrop: Boolean(document.querySelector('#drawer-backdrop')),
            expandBtn: Boolean(document.querySelector('#btn-toggle-expand')),
            chatTokenPill: Boolean(document.querySelector('#token-pill')),
            memoryChildren: document.querySelector('#memory-list').childElementCount,
            libraryChildren: document.querySelector('#library-list').childElementCount,
            openFileInChat: Boolean(document.querySelector('#coordinator-pane .chat-header-tools #btn-open-file')),
            openFileInProjectPage: Boolean(document.querySelector('#project-page #btn-open-file')),
            diffInHeaderMenu: Boolean(document.querySelector('#header-actions-menu #btn-open-diff')),
            openFileTitle: document.querySelector('#btn-open-file')?.title,
            openFileAria: document.querySelector('#btn-open-file')?.getAttribute('aria-label'),
            openFileSvg: Boolean(document.querySelector('#btn-open-file svg')),
            diffBtnTitle: document.querySelector('#btn-open-diff').title,
            coordHeaderH: Math.round(document.querySelector('#coordinator-pane .chat-header').getBoundingClientRect().height),
        })""")
        self.assertEqual(initial_state, {
            "drawer": False, "drawerBackdrop": False, "expandBtn": False, "chatTokenPill": False,
            "memoryChildren": 0, "libraryChildren": 0,
            "openFileInChat": True, "openFileInProjectPage": False, "diffInHeaderMenu": True,
            "openFileTitle": "Open file (Ctrl/⌘P)", "openFileAria": "Open file (Ctrl/⌘P)", "openFileSvg": True,
            "diffBtnTitle": "Workspace Diff", "coordHeaderH": 44,
        })
        capture_dir = os.environ.get("TERRACE_CAPTURE_PROJECT_ENTRY_DIR")
        async def snap_entry(name: str):
            if not capture_dir:
                return
            out = Path(capture_dir)
            out.mkdir(parents=True, exist_ok=True)
            await self.cdp.eval_js("""(async () => {
                await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
                const anims = document.getAnimations().filter((a) => {
                    const t = a.effect?.getComputedTiming?.();
                    return t && Number.isFinite(t.iterations);
                });
                await Promise.all(anims.map((a) => a.finished.catch(() => {})));
                await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
            })()""")
            data = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
            (out / f"{name}.png").write_bytes(base64.b64decode(data["data"]))

        if capture_dir:
            await self.cdp.eval_js("document.documentElement.dataset.theme = 'light'")
            await snap_entry("desktop-single-header-light")
            await self.cdp.eval_js("document.documentElement.dataset.theme = 'dark'")
            await snap_entry("desktop-single-header-dark")
            await self.cdp.eval_js("document.documentElement.dataset.theme = 'light'")

        # Single-pane Coordinator header: 1-click Open file button opens #modal-open-file and restores focus on Escape.
        await self.click("#btn-open-file")
        await self.wait("q('#modal-open-file').checkVisibility() && q('#btn-open-file').classList.contains('is-active')")
        await self.press("Escape", 27)
        await self.wait("!q('#modal-open-file').checkVisibility() && !q('#btn-open-file').classList.contains('is-active') && document.activeElement === q('#btn-open-file')")

        # 2. Desktop split view with SHARED worker: Option A flush 44px minimal headers (Coord: ⋯; Worker: <, Resolve, ⋯, ×).
        await self.click(f'#worker-list [data-thread-id="{shared_worker["id"]}"]')
        await self.visible("#worker-pane")
        split_headers = await self.cdp.eval_js("""({
            coordHeaderH: Math.round(document.querySelector('#coordinator-pane .chat-header').getBoundingClientRect().height),
            workerHeaderH: Math.round(document.querySelector('#worker-pane .chat-header').getBoundingClientRect().height),
            coordOpenFile: document.querySelector('#btn-open-file').checkVisibility(),
            workerOpenFile: document.querySelector('#worker-btn-open-file').checkVisibility(),
            coordDiffVisibleClosed: document.querySelector('#btn-open-diff').checkVisibility(),
            workerDiffVisibleClosed: document.querySelector('#worker-btn-open-diff').checkVisibility(),
            coordMore: document.querySelector('#btn-header-more').checkVisibility(),
            workerMore: document.querySelector('#worker-btn-header-more').checkVisibility(),
            workerSwitcher: document.querySelector('#btn-worker-threads').checkVisibility(),
            workerResolve: document.querySelector('#worker-btn-resolve-thread').checkVisibility(),
            workerClose: document.querySelector('#btn-close-worker-pane').checkVisibility(),
            coordMenuOpen: document.querySelector('#header-actions-menu').classList.contains('open'),
            workerMenuOpen: document.querySelector('#worker-header-actions-menu').classList.contains('open'),
            uniqueIds: new Set([...document.querySelectorAll('[id]')].map(n => n.id)).size === document.querySelectorAll('[id]').length,
        })""")
        self.assertEqual(split_headers, {
            "coordHeaderH": 44, "workerHeaderH": 44,
            "coordOpenFile": False, "workerOpenFile": False,
            "coordDiffVisibleClosed": False, "workerDiffVisibleClosed": False,
            "coordMore": True, "workerMore": True,
            "workerSwitcher": True, "workerResolve": True, "workerClose": True,
            "coordMenuOpen": False, "workerMenuOpen": False, "uniqueIds": True,
        })
        await self.assert_swipe_layout(1440, 900)

        # Split-pane Worker ⋯ menu: Open file opens #modal-open-file and restores focus to #worker-btn-header-more on Escape.
        await self.click("#worker-btn-header-more")
        await self.wait("q('#worker-header-actions-menu.open')?.checkVisibility() && q('#worker-btn-menu-open-file').checkVisibility() && q('#worker-btn-open-diff').checkVisibility()")
        await self.click("#worker-btn-menu-open-file")
        await self.wait("q('#modal-open-file').checkVisibility()")
        await self.press("Escape", 27)
        await self.wait("!q('#modal-open-file').checkVisibility() && document.activeElement === q('#worker-btn-header-more')")

        # Maximized Worker header keeps 44px height, exposes Open file & Diff inside ⋯, and restores cleanly.
        await self.click("#worker-btn-header-more")
        await self.visible("#btn-maximize-worker-pane")
        await self.click("#btn-maximize-worker-pane")
        await self.wait("q('#app').classList.contains('is-worker-maximized') && Math.round(q('#worker-pane .chat-header').getBoundingClientRect().height) === 44")
        await self.click("#worker-btn-header-more")
        await self.wait("q('#worker-btn-menu-open-file').checkVisibility() && q('#worker-btn-open-diff').checkVisibility()")
        await self.click("#worker-btn-menu-open-file")
        await self.visible("#modal-open-file")
        await self.press("Escape", 27)
        await self.wait("!q('#modal-open-file').checkVisibility() && document.activeElement === q('#worker-btn-header-more')")
        await self.click("#worker-btn-header-more")
        await self.visible("#btn-maximize-worker-pane")
        await self.click("#btn-maximize-worker-pane")
        await self.wait("!q('#app').classList.contains('is-worker-maximized') && q('#coordinator-pane').checkVisibility()")

        # Desktop ⋯ overflow menu opens Open file, Diff, Export & Reset cleanly and closes on Escape.
        await self.click("#btn-header-more")
        await self.wait("q('#header-actions-menu.open')?.checkVisibility() && q('#btn-menu-open-file').checkVisibility() && q('#btn-open-diff').checkVisibility() && q('#btn-export-md').checkVisibility() && q('#btn-reset-session').checkVisibility()")
        await self.press("Escape", 27)
        await self.wait("!q('#header-actions-menu').classList.contains('open')")

        # Shared worker Diff modal hides scope switcher (single clear Workspace Diff) and closes on Escape & backdrop.
        await self.click("#worker-btn-header-more")
        await self.visible("#worker-btn-open-diff")
        await self.click("#worker-btn-open-diff")
        await self.wait("q('#modal-diff').checkVisibility() && q('#diff-viewer').textContent.includes('main workspace edit')")
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#diff-scope-switcher').checkVisibility()"))
        modal_width = await self.cdp.eval_js("document.querySelector('#modal-diff .modal-diff-card').getBoundingClientRect().width")
        self.assertGreaterEqual(modal_width, 900)
        await self.press("Escape", 27)
        await self.wait("!q('#modal-diff').checkVisibility()")
        await self.click("#worker-btn-header-more")
        await self.visible("#worker-btn-open-diff")
        await self.click("#worker-btn-open-diff")
        await self.visible("#modal-diff")
        await self.cdp.eval_js("document.querySelector('#modal-diff').dispatchEvent(new MouseEvent('click', {bubbles: true}))")
        await self.wait("!q('#modal-diff').checkVisibility()")

        # 3. Isolated WORKTREE worker in split view: ⋯ menu has Browse worktree files & Workspace Diff, Diff modal defaults to worktree & shows scope switcher!
        await self.click(f'#worker-list [data-thread-id="{wt_worker["id"]}"]')
        await self.wait("q('#worker-active-thread-title').textContent === 'Worktree worker'")
        await self.click("#worker-btn-header-more")
        await self.visible("#worker-btn-browse-worktree")
        await self.visible("#worker-btn-open-diff")
        await self.click("#worker-btn-open-diff")
        await self.wait("q('#modal-diff').checkVisibility() && q('#diff-viewer').textContent.includes('isolated worktree change')")
        await self.visible("#diff-scope-switcher")
        self.assertTrue(await self.cdp.eval_js("document.querySelector('#btn-diff-scope-worktree').getAttribute('aria-pressed') === 'true'"))
        await self.click("#btn-diff-scope-workspace")
        await self.wait("q('#btn-diff-scope-workspace').getAttribute('aria-pressed') === 'true' && q('#diff-viewer').textContent.includes('main workspace edit')")
        await self.click("#btn-diff-scope-worktree")
        await self.wait("q('#btn-diff-scope-worktree').getAttribute('aria-pressed') === 'true' && q('#diff-viewer').textContent.includes('isolated worktree change')")
        await self.click("#modal-diff .modal-close")
        await self.wait("!q('#modal-diff').checkVisibility()")

        # 4. Project Page popup modal & entry buttons right beside Pin toggles (Pinned list + Switcher dropdown)!
        self.api(f"/api/projects/{alpha_pid}", "PATCH", {"pinned": True})
        self.api(f"/api/projects/{beta_pid}", "PATCH", {"pinned": True})
        await self.wait(
            f"q('#pinned-projects-list [data-project-id=\"{alpha_pid}\"]') && "
            f"q('#pinned-projects-list [data-project-id=\"{beta_pid}\"]')"
        )
        await self.click("#btn-project-switcher")
        await self.visible("#project-switcher-popover")

        entry_check = await self.cdp.eval_js(f"""(() => {{
            const triggerRow = document.querySelector('.project-trigger-row');
            const switcher = document.querySelector('#btn-project-switcher');
            const pinnedAlpha = document.querySelector('#pinned-projects-list [data-project-id="{alpha_pid}"]');
            const pinnedBtn = pinnedAlpha?.querySelector('.project-page-trigger');
            const pinnedPin = pinnedAlpha?.querySelector('.project-pin-toggle');
            const swAlpha = document.querySelector('#project-switcher-list [data-project-id="{alpha_pid}"]');
            const swBtn = swAlpha?.querySelector('.project-page-trigger');
            const swPin = swAlpha?.querySelector('.project-pin-toggle');
            return {{
                hasEditBtn: Boolean(document.querySelector('#btn-edit-project')),
                hasMidNav: Boolean(document.querySelector('.project-nav-section')),
                hasStandaloneBtn: Boolean(document.querySelector('#btn-project-page')),
                triggerRowButtonCount: triggerRow?.querySelectorAll('button').length,
                switcherFullWidth: Math.abs(switcher.getBoundingClientRect().width - triggerRow.getBoundingClientRect().width) <= 1,
                pinnedAdjacentToPin: pinnedBtn?.nextElementSibling === pinnedPin,
                pinnedActiveVisible: pinnedBtn ? getComputedStyle(pinnedBtn).opacity !== '0' && pinnedBtn.checkVisibility() : false,
                pinnedTitle: pinnedBtn?.title,
                pinnedAria: pinnedBtn?.getAttribute('aria-label'),
                switcherAdjacentToPin: swBtn?.nextElementSibling === swPin,
                switcherVisible: Boolean(swBtn?.checkVisibility()),
                switcherTitle: swBtn?.title,
                switcherAria: swBtn?.getAttribute('aria-label'),
            }};
        }})()""")
        self.assertEqual(entry_check, {
            "hasEditBtn": False,
            "hasMidNav": False,
            "hasStandaloneBtn": False,
            "triggerRowButtonCount": 1,
            "switcherFullWidth": True,
            "pinnedAdjacentToPin": True,
            "pinnedActiveVisible": True,
            "pinnedTitle": "Project & settings",
            "pinnedAria": "Open Project & settings for Alpha",
            "switcherAdjacentToPin": True,
            "switcherVisible": True,
            "switcherTitle": "Project & settings",
            "switcherAria": "Open Project & settings for Alpha",
        })

        if capture_dir:
            await self.cdp.eval_js("document.documentElement.dataset.theme = 'light'")
            await snap_entry("desktop-sidebar-switcher-light")
            await self.press("Escape", 27)
            await self.wait("!q('#project-switcher-popover').checkVisibility()")
            await snap_entry("desktop-split-header-light")
            await self.cdp.eval_js("document.documentElement.dataset.theme = 'dark'")
            await snap_entry("desktop-split-header-dark")
            await self.cdp.eval_js("document.documentElement.dataset.theme = 'light'")
            beta_pin_pt = await self.cdp.eval_js(f"""(() => {{
                const r = document.querySelector('#pinned-projects-list [data-project-id="{beta_pid}"]').getBoundingClientRect();
                return {{ x: r.x + r.width / 2, y: r.y + r.height / 2 }};
            }})()""")
            await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", **beta_pin_pt})
            await self.wait(f"getComputedStyle(q('#pinned-projects-list [data-project-id=\"{beta_pid}\"] .pinned-project-unpin')).opacity === '1'")
            await snap_entry("desktop-sidebar-pinned-light")
            await self.click("#btn-project-switcher")
            await self.visible("#project-switcher-popover")

        # Open Project Page popup from Switcher dropdown; chat panes remain intact & visible behind dimmed backdrop!
        await self.click(f'#project-switcher-list [data-project-id="{alpha_pid}"] .project-page-trigger')
        await self.wait(
            "q('#project-page').checkVisibility() && "
            "!q('#project-switcher-popover').checkVisibility() && "
            "!q('#coordinator-pane').hidden && q('#coordinator-pane').checkVisibility() && "
            "!q('#worker-pane').hidden && q('#worker-pane').checkVisibility()"
        )
        dialog_meta = await self.cdp.eval_js("""(() => {
            const backdrop = document.querySelector('#project-page');
            const dialog = backdrop.querySelector('.project-page-card');
            const rect = dialog.getBoundingClientRect();
            return {
                isBackdrop: backdrop.classList.contains('modal-backdrop'),
                role: dialog.getAttribute('role'),
                ariaModal: dialog.getAttribute('aria-modal'),
                ariaLabelledBy: dialog.getAttribute('aria-labelledby'),
                hasCloseBtn: Boolean(dialog.querySelector('#btn-close-project-page')),
                hasOpenFileBtn: Boolean(dialog.querySelector('#btn-open-file')),
                headerRightBtnCount: dialog.querySelectorAll('.project-page-header-right button').length,
                hasBackBtn: Boolean(document.querySelector('#btn-project-page-back')),
                hasPpSidebarToggle: Boolean(document.querySelector('#btn-pp-toggle-sidebar')),
                widthOk: rect.width >= 760 && rect.width <= 940,
                heightOk: rect.height >= 500 && rect.height <= 800,
                centered: Math.abs((rect.left + rect.right) / 2 - innerWidth / 2) <= 2,
                tokenPill: document.querySelector('#project-token-pill').textContent,
            };
        })()""")
        self.assertEqual(dialog_meta, {
            "isBackdrop": True,
            "role": "dialog",
            "ariaModal": "true",
            "ariaLabelledBy": "project-page-title",
            "hasCloseBtn": True,
            "hasOpenFileBtn": False,
            "headerRightBtnCount": 1,
            "hasBackBtn": False,
            "hasPpSidebarToggle": False,
            "widthOk": True,
            "heightOk": True,
            "centered": True,
            "tokenPill": "15.0k tok",
        })
        await self.visible("#tab-project-settings")
        self.assertEqual(await self.cdp.eval_js(
            "[...document.querySelectorAll('.project-page-tabs [role=tab]')].map(tab => tab.textContent)"
        ), ["Settings", "Board", "Memory", "Library", "Channels", "Capabilities"])
        self.assertEqual(await self.cdp.eval_js("document.activeElement.id"), "pp-tab-btn-settings")
        await self.wait("q('#pp-repo-list').textContent.includes('alpha-repo')")
        await snap_entry("desktop-project-settings-default")
        await self.press("Tab", 9)
        await self.wait("q('#tab-project-settings').contains(document.activeElement)")
        await self.press("Tab", 9, modifiers=8)
        self.assertEqual(await self.cdp.eval_js("document.activeElement.id"), "pp-tab-btn-settings")
        await self.fill("#pp-name", "Unsaved edit")
        await self.click("#pp-tab-btn-settings")
        await self.press("Home", 36)
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#pp-name').value"), "Unsaved edit")
        for key, code, tab in [
            ("ArrowLeft", 37, "capabilities"), ("ArrowRight", 39, "settings"),
            ("End", 35, "capabilities"), ("Home", 36, "settings"),
            ("ArrowRight", 39, "board"), ("ArrowRight", 39, "memory"), ("ArrowRight", 39, "library"),
            ("ArrowRight", 39, "channels"),
        ]:
            await self.press(key, code)
            selected = await self.cdp.eval_js("""(() => {
                const button = document.querySelector('.project-page-tabs [aria-selected=true]');
                return [button.dataset.ppTab, button === document.activeElement, button.tabIndex,
                    document.getElementById(button.getAttribute('aria-controls')).checkVisibility()];
            })()""")
            self.assertEqual(selected, [tab, True, 0, True], key)
        await self.assert_swipe_layout(1440, 900)

        # Ctrl/⌘P while Project Page popup is open stacks #modal-open-file ABOVE #project-page;
        # first Esc closes ONLY #modal-open-file, second Esc closes #project-page!
        await self.press("p", 80, modifiers=2)
        await self.visible("#modal-open-file")
        stacking_ok = await self.cdp.eval_js("""(() => {
            const pp = document.querySelector('#project-page');
            const of = document.querySelector('#modal-open-file');
            const rect = of.querySelector('.modal-card').getBoundingClientRect();
            const topEl = document.elementFromPoint(rect.left + rect.width / 2, rect.top + rect.height / 2);
            return Boolean(pp.checkVisibility() && of.checkVisibility() && of.contains(topEl));
        })()""")
        self.assertTrue(stacking_ok, "#modal-open-file must paint above #project-page popup")
        await self.press("Escape", 27)
        await self.wait("!q('#modal-open-file').checkVisibility() && q('#project-page').checkVisibility()")
        await self.press("Escape", 27)
        await self.wait("!q('#project-page').checkVisibility() && q('#coordinator-pane').checkVisibility() && q('#worker-pane').checkVisibility()")

        # Re-open from Pinned Projects list entry button, then close via dimmed backdrop click!
        await self.open_project_page_popup(alpha_pid, from_pinned=True)
        await self.cdp.eval_js("document.querySelector('#project-page').dispatchEvent(new MouseEvent('click', {bubbles: true}))")
        await self.wait("!q('#project-page').checkVisibility() && q('#coordinator-pane').checkVisibility() && q('#worker-pane').checkVisibility()")

        # Re-open from Pinned Projects list and test Memory, Library, and Settings tabs inside the popup!
        await self.open_project_page_popup(alpha_pid, from_pinned=True)

        # Add & search Memory on Project Page popup.
        await self.visible("#tab-project-settings")
        await self.click("#pp-tab-btn-memory")
        await self.wait("q('#memory-list').textContent.includes('Alpha decision')")
        await self.click("#btn-add-memory")
        await self.fill("#mem-key", "Release window")
        await self.fill("#mem-content", "Deploy every Tuesday")
        await self.click("#memory-form [type=submit]")
        await self.wait("q('#memory-list').textContent.includes('Release window')")
        await self.fill("#memory-search", "Tuesday")
        await self.wait("q('#memory-list').textContent.includes('Release window') && !q('#memory-list').textContent.includes('Alpha decision')")
        await self.fill("#memory-search", "")
        await self.wait("q('#memory-list').textContent.includes('Alpha decision')")

        # Library tab: view existing + add Note + verify #modal-library stacks above #project-page!
        await self.click("#pp-tab-btn-library")
        await self.wait("q('#library-list').textContent.includes('Alpha spec')")
        await self.click("#btn-add-note")
        await self.fill("#note-title", "Runbook")
        await self.fill("#note-content", "Step 1: verify")
        await self.click("#note-form [type=submit]")
        await self.wait("q('#library-list').textContent.includes('Runbook')")
        await self.click("#library-list .info-card-title")
        await self.visible("#modal-library")
        await self.press("Escape", 27)
        await self.wait("!q('#modal-library').checkVisibility() && q('#project-page').checkVisibility()")

        # Settings tab: edit name, approval mode, and playbook via PATCH /api/projects/:id.
        await self.click("#pp-tab-btn-settings")
        await self.wait("q('#pp-name').checkVisibility() && q('#pp-name').value === 'Alpha'")
        await self.fill("#pp-name", "Alpha Prime")
        await self.cdp.eval_js("""(() => {
            const s = document.querySelector('#pp-approval-mode');
            s.value = 'auto_local';
            s.dispatchEvent(new Event('change', {bubbles: true}));
        })()""")
        await self.fill("#pp-worker-playbook", "Run targeted checks first.")
        await self.click("#btn-pp-save-project")
        await self.wait("q('#project-page-title').textContent === 'Alpha Prime' && q('#project-approval-mode-pill').textContent === 'Auto-local'")
        saved_alpha = self.api(f"/api/projects/{alpha_pid}")["project"]
        self.assertEqual(saved_alpha["name"], "Alpha Prime")
        self.assertEqual(saved_alpha["approval_mode"], "auto_local")
        self.assertEqual(saved_alpha["worker_playbook"], "Run targeted checks first.")

        if capture_dir:
            await self.cdp.eval_js("""(() => {
                const wrap = document.querySelector('#tab-project-settings .project-page-settings-wrap');
                if (wrap) wrap.scrollTop = 0;
                const tc = document.getElementById('toast-container');
                if (tc) tc.replaceChildren();
                document.documentElement.dataset.theme = 'light';
            })()""")
            await snap_entry("desktop-project-page-popup-light")
            await self.cdp.eval_js("document.documentElement.dataset.theme = 'dark'")
            await snap_entry("desktop-project-page-popup-dark")
            await self.cdp.eval_js("document.documentElement.dataset.theme = 'light'")

        # Close popup via × close button!
        await self.close_project_page_popup()
        await self.wait("!q('#project-page').checkVisibility() && q('#coordinator-pane').checkVisibility() && q('#worker-pane').checkVisibility()")

        # Clicking .project-page-trigger on a NON-active project (Beta) switches to Beta & opens its popup with lazy ?summary=1 fetch!
        await self.cdp.eval_js("""(() => {
            const origFetch = window.fetch.bind(window);
            window.__lazyFetches = [];
            window.fetch = async (url, opts) => {
                window.__lazyFetches.push(String(url));
                const res = await origFetch(url, opts);
                if (String(url).includes('?summary=1')) {
                    const data = await res.clone().json();
                    delete data.memory;
                    delete data.library;
                    return new Response(JSON.stringify(data), {
                        status: res.status, headers: {'Content-Type': 'application/json'},
                    });
                }
                return res;
            };
        })()""")
        await self.open_project_page_popup(beta_pid, from_pinned=True)
        await self.wait(
            "q('#project-page').checkVisibility() && "
            "q('#project-page-title').textContent === 'Beta' && "
            "q('#pp-name').value === 'Beta' && "
            "q('#project-switcher-name').textContent === 'Beta'"
        )
        # A cached project can paint the dialog one frame before revalidation starts.
        await self.wait(f"window.__lazyFetches.some(u => u.includes('/api/projects/{beta_pid}?summary=1'))")
        # Neither /memory nor /library fetched while viewing Settings tab!
        fetches_on_settings = await self.cdp.eval_js("window.__lazyFetches.slice()")
        self.assertFalse(any(f"/api/projects/{beta_pid}/memory" in u for u in fetches_on_settings), fetches_on_settings)
        self.assertFalse(any(f"/api/projects/{beta_pid}/library" in u for u in fetches_on_settings), fetches_on_settings)
        # Opening Memory tab lazy-fetches Beta memory; switching back & forth does not re-fetch!
        await self.click("#pp-tab-btn-memory")
        await self.wait("q('#memory-list').textContent.includes('Beta note')")
        mem_count_1 = await self.cdp.eval_js(f"window.__lazyFetches.filter(u => u.includes('/api/projects/{beta_pid}/memory')).length")
        self.assertEqual(mem_count_1, 1)
        await self.click("#pp-tab-btn-library")
        await self.wait("q('#library-list').textContent.includes('Beta guide')")
        await self.click("#pp-tab-btn-memory")
        await self.wait("q('#memory-list').textContent.includes('Beta note')")
        mem_count_2 = await self.cdp.eval_js(f"window.__lazyFetches.filter(u => u.includes('/api/projects/{beta_pid}/memory')).length")
        self.assertEqual(mem_count_2, 1)
        await self.close_project_page_popup()

        # Clicking .project-page-trigger on non-active Alpha Prime from Switcher dropdown switches back & opens popup!
        await self.open_project_page_popup(alpha_pid, from_pinned=False)
        await self.wait("q('#project-page-title').textContent === 'Alpha Prime' && q('#project-switcher-name').textContent === 'Alpha Prime'")
        await self.close_project_page_popup()
        await self.wait("!q('#project-page').checkVisibility() && q('#coordinator-pane').checkVisibility() && q('#worker-pane').checkVisibility()")
        await self.press("p", 80, modifiers=2)
        await self.visible("#modal-open-file")
        await self.press("Escape", 27)
        await self.wait("!q('#modal-open-file').checkVisibility()")

        # Verify slash commands /settings, /memory, and /library open the Project Page popup directly to the matching tab.
        for cmd, tab_btn, panel_sel in (
            ("/settings", "#pp-tab-btn-settings", "#tab-project-settings.active"),
            ("/memory", "#pp-tab-btn-memory", "#tab-memory.active"),
            ("/library", "#pp-tab-btn-library", "#tab-library.active"),
        ):
            await self.fill("#composer-input", cmd)
            await self.visible("#composer-slash-menu")
            await self.press("Enter", 13)
            await self.wait(
                f"q('#project-page').checkVisibility() && q('{tab_btn}').classList.contains('active') "
                f"&& q('{panel_sel}').checkVisibility() && q('#coordinator-pane').checkVisibility()"
            )
            await self.press("Escape", 27)
            await self.wait("!q('#project-page').checkVisibility() && q('#coordinator-pane').checkVisibility()")

        # Deleting a project from inside the Project Page popup closes the popup cleanly.
        gamma = self.new_project("Gamma Disposable")
        gamma_pid = gamma["project"]["id"]
        await self.click("#btn-project-switcher")
        await self.visible(f'#project-switcher-list [data-project-id="{gamma_pid}"] .project-page-trigger')
        await self.open_project_page_popup(gamma_pid, from_pinned=False)
        await self.wait("q('#project-page-title').textContent === 'Gamma Disposable' && q('#btn-pp-delete-project').checkVisibility()")
        await self.cdp.eval_js("window.confirm = () => true")
        await self.click("#btn-pp-delete-project")
        await self.wait("!q('#project-page').checkVisibility() && q('#coordinator-pane').checkVisibility()")
        remaining_ids = [p["id"] for p in self.api("/api/projects")["projects"]]
        self.assertNotIn(gamma_pid, remaining_ids)

        await self.assert_swipe_layout(1440, 900)

    async def test_mobile_project_page_diff_modal_and_minimal_headers(self):
        self.api("/api/fs/workspaces", "POST", {"path": "mobile-pp", "init_git": True})
        ws = self.scan / "mobile-pp"
        self.git(ws, "config", "user.name", "Terrace Fixture")
        self.git(ws, "config", "user.email", "fixture@example.invalid")
        (ws / "readme.txt").write_text("hello\n")
        self.git(ws, "add", "readme.txt")
        self.git(ws, "commit", "-qm", "Init mobile fixture")
        (ws / "readme.txt").write_text("hello mobile diff\n")

        created = self.api("/api/projects", "POST", {"name": "Mobile Hub", "workspace_path": str(ws)})
        pid, cid = created["project"]["id"], created["coordinator"]["id"]
        self.api(f"/api/projects/{pid}/memory", "POST", {
            "category": "notes", "key": "Mobile memo", "content": "Stored for phone test",
        })
        await self.open(390, 844, mobile=True, thread=cid)
        await self.visible("#btn-open-file")
        await self.visible("#btn-header-more")
        self.assertEqual(await self.cdp.eval_js("""({
            drawer: Boolean(document.querySelector('#drawer')),
            expand: Boolean(document.querySelector('#btn-toggle-expand')),
            tokenPill: Boolean(document.querySelector('#token-pill')),
            openFileInChat: Boolean(document.querySelector('#coordinator-pane .chat-header-tools #btn-open-file')),
            openFileInProjectPage: Boolean(document.querySelector('#project-page #btn-open-file')),
            diffInHeaderMenu: Boolean(document.querySelector('#header-actions-menu #btn-open-diff')),
            openFileVisible: document.querySelector('#btn-open-file').checkVisibility(),
            openFileTitle: document.querySelector('#btn-open-file').title,
            diffVisibleClosed: document.querySelector('#btn-open-diff').checkVisibility(),
            moreVisible: document.querySelector('#btn-header-more').checkVisibility(),
            headerH: Math.round(document.querySelector('#coordinator-pane .chat-header').getBoundingClientRect().height),
        })"""), {
            "drawer": False, "expand": False, "tokenPill": False,
            "openFileInChat": True, "openFileInProjectPage": False, "diffInHeaderMenu": True,
            "openFileVisible": True, "openFileTitle": "Open file (Ctrl/⌘P)",
            "diffVisibleClosed": False, "moreVisible": True, "headerH": 46,
        })
        await self.assert_swipe_layout(390, 844)
        capture_dir = os.environ.get("TERRACE_CAPTURE_PROJECT_ENTRY_DIR")
        async def snap_mobile(name: str):
            if not capture_dir:
                return
            out = Path(capture_dir)
            out.mkdir(parents=True, exist_ok=True)
            await self.cdp.eval_js("""(async () => {
                await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
                const anims = document.getAnimations().filter((a) => {
                    const t = a.effect?.getComputedTiming?.();
                    return t && Number.isFinite(t.iterations);
                });
                await Promise.all(anims.map((a) => a.finished.catch(() => {})));
                await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
            })()""")
            data = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
            (out / f"{name}.png").write_bytes(base64.b64decode(data["data"]))

        if capture_dir:
            await self.cdp.eval_js("document.documentElement.dataset.theme = 'light'")
            await snap_mobile("mobile-chat-header-light")
            await self.cdp.eval_js("document.documentElement.dataset.theme = 'dark'")
            await snap_mobile("mobile-chat-header-dark")
            await self.cdp.eval_js("document.documentElement.dataset.theme = 'light'")

        # 1-tap Open file icon in mobile chat header opens #modal-open-file directly with zero overflow.
        await self.click("#btn-open-file", touch=True)
        await self.wait("q('#modal-open-file').checkVisibility() && q('#btn-open-file').classList.contains('is-active')")
        await self.assert_swipe_layout(390, 844)
        await self.click("#modal-open-file .modal-close", touch=True)
        await self.wait("!q('#modal-open-file').checkVisibility() && !q('#btn-open-file').classList.contains('is-active')")
        await self.assert_swipe_layout(390, 844)

        # Open mobile sidebar -> verify full-width switcher & touch-visible .project-page-trigger in Pinned + Switcher!
        self.api(f"/api/projects/{pid}", "PATCH", {"pinned": True})
        await self.open_phone_sidebar()
        await self.visible(f'#pinned-projects-list [data-project-id="{pid}"] .project-page-trigger')
        await self.click("#btn-project-switcher", touch=True)
        await self.visible("#project-switcher-popover")
        mobile_entry = await self.cdp.eval_js(f"""(() => {{
            const triggerRow = document.querySelector('.project-trigger-row');
            const switcher = document.querySelector('#btn-project-switcher');
            const pinnedBtn = document.querySelector('#pinned-projects-list [data-project-id="{pid}"] .project-page-trigger');
            const swBtn = document.querySelector('#project-switcher-list [data-project-id="{pid}"] .project-page-trigger');
            const swPin = document.querySelector('#project-switcher-list [data-project-id="{pid}"] .project-pin-toggle');
            const pRect = pinnedBtn.getBoundingClientRect();
            const sRect = swBtn.getBoundingClientRect();
            return {{
                hasEditBtn: Boolean(document.querySelector('#btn-edit-project')),
                hasMidNav: Boolean(document.querySelector('.project-nav-section')),
                hasStandaloneBtn: Boolean(document.querySelector('#btn-project-page')),
                switcherFullWidth: Math.abs(switcher.getBoundingClientRect().width - triggerRow.getBoundingClientRect().width) <= 1,
                pinnedVisibleWithoutHover: pinnedBtn.checkVisibility() && getComputedStyle(pinnedBtn).opacity !== '0',
                pinnedTouchTarget: pRect.width >= 32 && pRect.height >= 32,
                switcherAdjacentToPin: swBtn.nextElementSibling === swPin,
                switcherTouchTarget: sRect.width >= 34 && sRect.height >= 34,
            }};
        }})()""")
        self.assertEqual(mobile_entry, {
            "hasEditBtn": False,
            "hasMidNav": False,
            "hasStandaloneBtn": False,
            "switcherFullWidth": True,
            "pinnedVisibleWithoutHover": True,
            "pinnedTouchTarget": True,
            "switcherAdjacentToPin": True,
            "switcherTouchTarget": True,
        })
        if capture_dir:
            await self.cdp.eval_js("document.documentElement.dataset.theme = 'dark'")
            await snap_mobile("mobile-sidebar-dark")
            await self.click("#btn-project-switcher", touch=True)
            await self.wait("!q('#project-switcher-popover').checkVisibility()")
            await snap_mobile("mobile-sidebar-pinned-dark")
            await self.click("#btn-project-switcher", touch=True)
            await self.visible("#project-switcher-popover")
            await self.cdp.eval_js("document.documentElement.dataset.theme = 'light'")

        await self.click(f'#project-switcher-list [data-project-id="{pid}"] .project-page-trigger', touch=True)
        await self.wait("q('#project-page').checkVisibility() && !q('#sidebar.open') && !q('#coordinator-pane').hidden && q('#coordinator-pane').checkVisibility()")
        await self.visible("#tab-project-settings")
        await self.click("#pp-tab-btn-memory", touch=True)
        await self.wait("q('#memory-list').textContent.includes('Mobile memo')")
        self.assertEqual(await self.cdp.eval_js("""({
            hasOpenFile: Boolean(document.querySelector('#project-page #btn-open-file')),
            headerRightBtnCount: document.querySelectorAll('#project-page .project-page-header-right button').length,
            hasCloseBtn: Boolean(document.querySelector('#project-page .project-page-header-right #btn-close-project-page')),
        })"""), {"hasOpenFile": False, "headerRightBtnCount": 1, "hasCloseBtn": True})
        await self.assert_swipe_layout(390, 844)

        await self.click("#pp-tab-btn-settings", touch=True)
        await self.wait("q('#pp-name').checkVisibility() && q('#pp-name').value === 'Mobile Hub'")
        await self.fill("#pp-name", "Mobile Studio")
        await self.click("#btn-pp-save-project", touch=True)
        await self.wait("q('#project-page-title').textContent === 'Mobile Studio'")
        await self.assert_swipe_layout(390, 844)
        if capture_dir:
            await self.cdp.eval_js("""(() => {
                const wrap = document.querySelector('#tab-project-settings .project-page-settings-wrap');
                if (wrap) wrap.scrollTop = 0;
                const tc = document.getElementById('toast-container');
                if (tc) tc.replaceChildren();
                document.documentElement.dataset.theme = 'dark';
            })()""")
            await snap_mobile("mobile-project-page-popup-dark")
            await self.cdp.eval_js("document.documentElement.dataset.theme = 'light'")

        # Close popup via × button, switch language to ZH, verify localized labels & reopen from pinned row!
        await self.close_project_page_popup(touch=True)
        await self.wait("!q('#project-page').checkVisibility() && q('#coordinator-pane').checkVisibility()")
        await self.open_phone_sidebar()
        await self.toggle_language(touch=True)
        await self.wait(
            f"q('#pinned-projects-list [data-project-id=\"{pid}\"] .project-page-trigger').title === '项目主页与设置' && "
            f"q('#pinned-projects-list [data-project-id=\"{pid}\"] .project-page-trigger').getAttribute('aria-label') === '打开「Mobile Studio」的项目主页与设置' && "
            "q('#project-switcher-name').textContent === 'Mobile Studio'"
        )
        await self.open_project_page_popup(pid, from_pinned=True, touch=True)
        await self.wait("q('#btn-close-project-page').getAttribute('aria-label') === '关闭项目主页与设置'")
        await self.visible("#tab-project-settings")
        self.assertEqual(await self.cdp.eval_js(
            "[...document.querySelectorAll('.project-page-tabs [role=tab]')].map(tab => tab.textContent)"
        ), ["设置", "看板", "记忆", "资料库", "聊天通道", "能力总览"])
        await self.wait("q('#pp-repo-list').textContent.includes('mobile-pp')")
        await snap_mobile("mobile-project-settings-default-zh")
        await self.close_project_page_popup(touch=True)
        await self.wait("!q('#project-page').checkVisibility() && !q('#sidebar.open') && q('#coordinator-pane').checkVisibility()")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#btn-open-file').title"), "打开文件 (Ctrl/⌘P)")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#btn-open-file').getAttribute('aria-label')"), "打开文件 (Ctrl/⌘P)")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#btn-open-diff').title"), "查看代码变更")

        # Mobile worker view (narrowWorker): Option A single-row 46px header (<, Title, Resolve, ⋯); Open file & Diff inside ⋯.
        mobile_worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Mobile worker", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        await self.open_phone_sidebar()
        await self.click(f'#worker-list [data-thread-id="{mobile_worker}"]', touch=True)
        await self.wait(f"location.hash === '#thread/{mobile_worker}' && !q('#sidebar.open') && q('#btn-return-coordinator').checkVisibility()")
        self.assertEqual(await self.cdp.eval_js("""({
            headerH: Math.round(document.querySelector('#worker-pane .chat-header').getBoundingClientRect().height),
            returnVisible: document.querySelector('#btn-return-coordinator').checkVisibility(),
            resolveVisible: document.querySelector('#btn-resolve-thread').checkVisibility(),
            moreVisible: document.querySelector('#btn-header-more').checkVisibility(),
            topToolsHidden: !document.querySelector('#worker-pane .chat-header-tools').checkVisibility(),
        })"""), {"headerH": 46, "returnVisible": True, "resolveVisible": True, "moreVisible": True, "topToolsHidden": True})
        await self.assert_swipe_layout(390, 844)
        await self.click("#btn-header-more", touch=True)
        await self.wait("q('#header-actions-menu.open')?.checkVisibility() && q('#btn-menu-open-file').checkVisibility() && q('#btn-open-diff').checkVisibility()")
        await self.click("#btn-menu-open-file", touch=True)
        await self.visible("#modal-open-file")
        await self.click("#modal-open-file .modal-close", touch=True)
        await self.wait("!q('#modal-open-file').checkVisibility()")
        await self.click("#btn-return-coordinator", touch=True)
        await self.wait(f"location.hash === '#thread/{cid}' && q('#coordinator-pane').checkVisibility()")

        # Open mobile Diff modal cleanly from ⋯ with zero horizontal overflow.
        await self.click("#btn-header-more", touch=True)
        await self.visible("#btn-open-diff")
        await self.click("#btn-open-diff", touch=True)
        await self.wait("q('#modal-diff').checkVisibility() && q('#diff-viewer').textContent.includes('hello mobile diff')")
        await self.assert_swipe_layout(390, 844)
        await self.click("#modal-diff .modal-close", touch=True)
        await self.wait("!q('#modal-diff').checkVisibility()")
        await self.assert_swipe_layout(390, 844)

    async def switch_project(self, project_id, *, sample=False, hold_summary=False):
        await self.click("#btn-project-switcher")
        target = f'.project-switcher-row[data-project-id="{project_id}"] .project-switcher-option'
        if sample:
            await self.cdp.eval_js(f"""
                document.querySelector({json.dumps(target)}).addEventListener('click', () => {{
                    const frames = window.switchFrames = [];
                    let release;
                    if ({json.dumps(hold_summary)}) {{
                        const sampled = new Promise(resolve => release = resolve);
                        const fetchNow = window.fetch;
                        window.fetch = async (url, options) => {{
                            if (url !== '/api/projects/{project_id}?summary=1') return fetchNow(url, options);
                            window.fetch = fetchNow;
                            const response = await fetchNow(url, options);
                            await sampled;
                            return response;
                        }};
                    }}
                    function sample() {{
                        const visible = selector => [...document.querySelectorAll(selector)]
                            .filter(el => el.checkVisibility());
                        const pane = document.querySelector('#coordinator-pane');
                        const content = pane.querySelector('.messages-container');
                        const surface = content.checkVisibility() ? content : pane.querySelector('.project-transcript-placeholder');
                        frames.push({{
                            contentTop: surface.getBoundingClientRect().top,
                            indicators: visible('.project-load-status').length,
                            panes: visible('.main-pane').length,
                            project: document.querySelector('#project-switcher-name').innerText,
                            accent: document.documentElement.dataset.projectAccent,
                            text: visible('.main-pane, #worker-list, #coordinator-slot').map(el => el.innerText).join(' '),
                            drafts: visible('.composer-input').map(el => el.textContent),
                            skeleton: visible('#coordinator-pane > .project-transcript-placeholder').length > 0,
                            sidebarSkeleton: getComputedStyle(document.querySelector('#worker-list'), '::before').content !== 'none',
                            status: document.querySelector('#app').dataset.projectLoad || '',
                        }});
                        if (frames.length === 2) release?.();
                        if (frames === window.switchFrames) requestAnimationFrame(sample);
                    }}
                    requestAnimationFrame(sample);
                }}, {{ once: true, capture: true }});
            """)
        await self.click(target)

    async def test_throttled_project_switch_frames_and_cold_skeleton(self):
        garden = self.new_project("Garden")
        harbor = self.new_project("Harbor")
        for project, color, worker, message in [
            (garden, "pine", "Greenhouse survey", "Inspect the greenhouse roof."),
            (harbor, "blue", "Harbor inspection", "Check the harbor lights."),
        ]:
            pid, coord = project["project"]["id"], project["coordinator"]["id"]
            self.api(f"/api/projects/{pid}", "PATCH", {"theme_color": color})
            self.api(f"/api/projects/{pid}/threads", "POST", {
                "title": worker, "workspace_mode": "shared", "auto_start": False,
            })
            with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
                db.execute(
                    "INSERT INTO messages (id,thread_id,role,author_label,content,tool_calls_json,usage_json,status,created_at)"
                    " VALUES (?,?,'user','You',?,'[]','{}','done','2026-12-05T10:00:00Z')",
                    (f"msg_{coord}", coord, message),
                )
        await self.open(thread=garden["coordinator"]["id"])
        await self.wait("q('#message-list').innerText.includes('greenhouse roof')")
        await self.fill("#composer-input", "Garden draft")
        content_top = await self.cdp.eval_js("document.querySelector('#messages-container').getBoundingClientRect().top")
        await self.cdp.send("Network.emulateNetworkConditions", {
            "offline": False, "latency": 450, "downloadThroughput": 150000, "uploadThroughput": 75000,
        })
        await self.switch_project(harbor["project"]["id"], sample=True, hold_summary=True)
        await self.wait("window.switchFrames?.at(-1)?.text.includes('harbor lights') && !q('#app').dataset.projectLoad")
        frames = await self.cdp.eval_js("window.switchFrames.splice(0)")
        self.assertTrue(frames[0]["skeleton"] and frames[0]["sidebarSkeleton"], frames[0])
        self.assertEqual(frames[0]["status"], "loading")
        self.assertGreater(len(frames), 1)
        for frame in frames:
            self.assertEqual((frame["project"], frame["accent"]), ("Harbor", "blue"))
            self.assertNotIn("Greenhouse survey", frame["text"])
            self.assertNotIn("greenhouse roof", frame["text"])
            self.assertNotIn("Garden draft", frame["drafts"])

        # Exercise the revalidation layout even if the initial summary was fresh.
        await self.dirty_summary(garden["project"]["id"])
        await self.switch_project(garden["project"]["id"], sample=True, hold_summary=True)
        await self.wait("window.switchFrames?.at(-1)?.project === 'Garden' && window.switchFrames.at(-1).status === ''")
        warm = await self.cdp.eval_js("window.switchFrames.splice(0)")
        self.assertEqual(warm[0]["status"], "refreshing")
        for frame in warm:
            self.assertEqual((frame["project"], frame["accent"]), ("Garden", "pine"))
            self.assertFalse(frame["skeleton"])
            self.assertIn("greenhouse roof", frame["text"])
            self.assertIn("Garden draft", frame["drafts"])
            self.assertNotIn("harbor lights", frame["text"])
            self.assertNotIn("Harbor inspection", frame["text"])
        geometry = {(f["status"], f["contentTop"]) for f in frames + warm}
        self.assertEqual(geometry, {("loading", content_top), ("refreshing", content_top), ("", content_top)})
        for frame in frames + warm:
            self.assertEqual(frame["indicators"], frame["panes"] if frame["status"] else 0)
        await self.cdp.eval_js("window.switchFrames = null")

    async def test_rapid_project_switch_and_failed_switch_retry(self):
        first, slow, last = [self.new_project(name) for name in ("First", "Slow", "Last")]
        slow_id, last_id = slow["project"]["id"], last["project"]["id"]
        self.api(f"/api/projects/{slow_id}/threads", "POST", {
            "title": "Slow worker", "workspace_mode": "shared", "auto_start": False,
        })
        await self.open(thread=first["coordinator"]["id"])
        await self.cdp.eval_js(f"""(() => {{
            const fetchNow = window.fetch;
            window.fetch = async (url, options) => {{
                if (url === '/api/projects/{slow_id}?summary=1' && !window.slowReleased) {{
                    const response = await fetchNow(url, options);
                    const data = await response.json();
                    return {{ ok: true, json: async () => {{
                        await new Promise(resolve => window.releaseSlow = resolve);
                        window.slowReleased = true;
                        return data;
                    }} }};
                }}
                if (url === '/api/projects/{last_id}?summary=1' && !window.didFail) {{
                    window.didFail = true;
                    throw new Error('fixture disconnected');
                }}
                return fetchNow(url, options);
            }};
        }})()""")
        await self.switch_project(slow_id)
        await self.wait("window.releaseSlow && q('#app').dataset.projectLoad === 'loading'")
        await self.cdp.eval_js("document.querySelector('#worker-list').style.minHeight = '1200px'")
        await self.switch_project(last_id, sample=True)
        await self.visible("#btn-project-retry")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#worker-list').style.minHeight"), "")
        await self.wait("window.switchFrames?.at(-1)?.status === 'error'")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#project-load-status').getAttribute('role')"), "alert")
        self.assertEqual(await self.cdp.eval_js("document.querySelectorAll('.project-load-status:not([hidden])').length"), 1)
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#project-switcher-name').innerText"), "Last")
        await self.click("#btn-project-retry")
        await self.wait(f"location.hash === '#thread/{last['coordinator']['id']}' && !q('#app').dataset.projectLoad")
        await self.cdp.eval_js("window.releaseSlow()")
        await self.wait("window.slowReleased && window.switchFrames?.at(-1)?.status === ''")
        await self.cdp.eval_js("new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)))")
        self.assertEqual(await self.cdp.eval_js("location.hash"), f"#thread/{last['coordinator']['id']}")
        frames = await self.cdp.eval_js("window.switchFrames.splice(0)")
        self.assertTrue(frames)
        for frame in frames:
            self.assertEqual(frame["project"], "Last")
            self.assertNotIn("Slow worker", frame["text"])
        await self.cdp.eval_js("window.switchFrames = null")

    async def test_history_while_cold_project_is_loading(self):
        first, second = self.new_project("First"), self.new_project("Second")
        first_thread, second_thread = first["coordinator"]["id"], second["coordinator"]["id"]
        second_id = second["project"]["id"]
        await self.open(thread=first_thread)
        await self.cdp.eval_js(f"""(() => {{
            const fetchNow = window.fetch;
            window.pendingSummaries = [];
            window.fetch = async (url, options) => {{
                const response = await fetchNow(url, options);
                if (url === '/api/projects/{second_id}?summary=1') {{
                    await new Promise(resolve => window.pendingSummaries.push(resolve));
                }}
                return response;
            }};
        }})()""")
        await self.switch_project(second_id)
        await self.wait(f"window.pendingSummaries.length === 1 && history.state.terraceProjectId === '{second_id}'")
        await self.cdp.eval_js("history.back()")
        await self.wait(f"location.hash === '#thread/{first_thread}' && q('#project-switcher-name').innerText === 'First'")
        await self.cdp.eval_js("history.forward()")
        await self.wait("window.pendingSummaries.length === 2 && q('#app').dataset.projectLoad === 'loading'")
        await self.cdp.eval_js("window.pendingSummaries.forEach(release => release())")
        await self.wait(f"location.hash === '#thread/{second_thread}' && !q('#app').dataset.projectLoad")

    async def test_unknown_hash_failure_and_project_library_ownership(self):
        first, second = [self.new_project(name) for name in ("First", "Second")]
        first_id, second_id = first["project"]["id"], second["project"]["id"]
        tid = first["coordinator"]["id"]
        for pid, title in [(first_id, "First project note"), (second_id, "Second project note")]:
            self.api(f"/api/projects/{pid}/library/note", "POST", {"title": title, "content": title})
        await self.open(thread=tid)
        await self.open_project_page_popup(first_id)
        await self.click("#pp-tab-btn-library")
        await self.wait("q('#library-list').innerText.includes('First project note')")
        await self.close_project_page_popup()
        await self.cdp.eval_js(f"""(() => {{
            const fetchNow = window.fetch;
            window.fetch = async (url, options) => {{
                if (url === '/api/threads/thr_unknown') {{
                    await new Promise(resolve => window.releaseLookup = resolve);
                    return new Response('{{}}', {{ status: 404 }});
                }}
                if (url === '/api/projects/{second_id}/library') {{
                    await new Promise(resolve => window.releaseLibrary = resolve);
                }}
                return fetchNow(url, options);
            }};
            location.hash = 'thread/thr_unknown';
        }})()""")
        await self.wait("window.releaseLookup && q('#app').hasAttribute('data-project-placeholder')")
        await self.cdp.eval_js("window.releaseLookup()")
        await self.wait(f"location.hash === '#thread/{tid}' && !q('#app').dataset.projectLoad")
        await self.open_project_page_popup(second_id)
        await self.visible("#tab-project-settings")
        await self.click("#pp-tab-btn-library")
        await self.wait("window.releaseLibrary && q('#tab-library').checkVisibility()")
        self.assertNotIn("First project note", await self.cdp.eval_js("document.querySelector('#library-list').innerText"))
        await self.cdp.eval_js("window.releaseLibrary()")
        await self.wait("q('#library-list').innerText.includes('Second project note')")

    async def test_parallel_cold_switch_and_stale_preference(self):
        first, second, third, fourth, fifth = [
            self.new_project(name) for name in ("Garden", "Harbor", "Shop", "Studio", "Orchard")
        ]
        self.expected_errors[404, "/api/threads/thr_deleted"] += 1
        await self.open(thread=first["coordinator"]["id"])
        await self.cdp.eval_js("""(() => {
            const request = window.fetch;
            window.calls = [];
            window.fetch = async (url, options) => {
                calls.push(url);
                if (url.endsWith('?summary=1')) await new Promise(resolve => window.release = resolve);
                if (url === window.denied) {
                    delete window.denied;
                    return new Response('{}', {status: 403});
                }
                return request(url, options);
            };
        })()""")
        for project, candidate in [(second, second["coordinator"]["id"]), (third, "thr_deleted"),
                                   (fourth, first["coordinator"]["id"]), (fifth, fifth["coordinator"]["id"])]:
            pid, tid = project["project"]["id"], project["coordinator"]["id"]
            if project is fifth:
                await self.cdp.eval_js(f"window.denied = '/api/threads/{tid}'")
            await self.cdp.eval_js(f"""
                localStorage.setItem('terrace_last_tid_{pid}', '{candidate}');
                calls.length = 0;
                delete window.release;
            """)
            await self.switch_project(pid)
            await self.wait(f"window.release && calls.includes('/api/threads/{candidate}')")
            self.assertIn(f"/api/projects/{pid}?summary=1", await self.cdp.eval_js("calls"))
            await self.cdp.eval_js("window.release()")
            await self.wait(f"location.hash === '#thread/{tid}' && !q('#app').dataset.projectLoad")
            self.assertEqual(await self.cdp.eval_js(f"calls.filter(url => url === '/api/threads/{tid}').length"),
                             2 if project is fifth else 1)
            self.assertFalse(await self.cdp.eval_js(
                "!!document.querySelector('.thread-load-error, #toast-container > *, [data-project-load=error]')"))

    async def test_explicit_deleted_thread_on_cold_switch_reports_missing_target(self):
        source, target = self.new_project("Garden"), self.new_project("Harbor")
        pid, tid = target["project"]["id"], target["coordinator"]["id"]
        self.expected_errors[404, "/api/threads/thr_deleted"] += 1
        await self.open(thread=source["coordinator"]["id"])
        # Unlike a stale last_tid, a link represents an explicit destination.
        await self.cdp.eval_js(f"""import('./static/app/sidebar-threads.js').then(m =>
            m.openCrossProjectThread('{pid}', 'thr_deleted'))""")
        self.assertEqual(await self.cdp.eval_js("location.hash"), f"#thread/{tid}")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#toast-container').textContent"),
                         "Thread not found in this project")
        self.assertFalse(await self.cdp.eval_js("!!document.querySelector('.thread-load-error')"))

    async def test_cold_switch_reuses_restored_worker_request(self):
        source, target = self.new_project("Garden"), self.new_project("Harbor")
        pid, coord = target["project"]["id"], target["coordinator"]["id"]
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Map survey", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        self.seed_unread_transcript(worker, [("msg_map", "assistant", "Map ready.", [])])
        await self.open(thread=source["coordinator"]["id"])
        await self.cdp.eval_js(f"""(() => {{
            localStorage.setItem('terrace_last_tid_{pid}', '{worker}');
            localStorage.setItem('terrace_last_worker_tid_{pid}', '{worker}');
            const request = window.fetch;
            window.workerReads = 0;
            window.fetch = async (url, opts) => {{
                if (url === '/api/threads/{worker}') workerReads++;
                if (url === '/api/projects/{pid}?summary=1')
                    await new Promise(resolve => window.releaseSummary = resolve);
                return request(url, opts);
            }};
        }})()""")
        await self.switch_project(pid)
        await self.wait("window.releaseSummary && workerReads === 1")
        await self.cdp.eval_js("releaseSummary()")
        await self.wait(f"location.hash === '#thread/{coord}' && !q('#app').dataset.projectLoad && "
                        "q('#worker-pane').checkVisibility() && q('#worker-pane .message-list').innerText.includes('Map ready.')")
        self.assertEqual(await self.cdp.eval_js("workerReads"), 1)

    async def test_warm_switch_refreshes_worktree_review_and_diff(self):
        source = self.new_project("Garden")
        self.api("/api/fs/workspaces", "POST", {"path": "harbor", "init_git": True})
        target = self.api("/api/projects", "POST", {"name": "Harbor", "workspace_path": str(self.scan / "harbor")})
        pid, coord = target["project"]["id"], target["coordinator"]["id"]
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Survey", "workspace_mode": "worktree", "auto_start": False,
        })["thread"]
        wid = worker["id"]
        await self.open(thread=source["coordinator"]["id"])
        await self.cdp.eval_js(f"""(async () => {{
            const {{workerDiffStats, state}} = await import('./static/app/state.js');
            const {{branchReviews, reviewRequests}} = await import('./static/app/branch-review.js');
            window.reviewDirty = () => branchReviews.get('{wid}')?.dirty;
            window.diffDirty = () => workerDiffStats.get('{wid}')?.dirty;
            window.settled = () => !state.projectTransition && !reviewRequests.has('{pid}');
            const request = window.fetch;
            window.calls = [];
            window.fetch = (url, opts) => {{ calls.push(url); return request(url, opts); }};
        }})()""")
        await self.switch_project(pid)
        await self.wait(f"calls.includes('/api/projects/{pid}/reviews') && settled() && "
                        "reviewDirty() === false && diffDirty() === false")
        await self.switch_project(source["project"]["id"])
        await self.wait(f"location.hash === '#thread/{source['coordinator']['id']}' && settled()")
        # Changes on disk do not emit a thread or project WS event.
        (Path(worker["workdir"]) / "survey.txt").write_text("New findings\n")
        # Update the server's independent Git review cache from a second client.
        # The browser still has the clean review from the first visit.
        self.assertTrue(self.api(f"/api/threads/{wid}/review?refresh=1")["review"]["dirty"])
        await self.cdp.eval_js("calls.length = 0")
        await self.switch_project(pid)
        await self.wait(f"location.hash === '#thread/{coord}' && settled() && reviewDirty() && diffDirty() && "
                        f"q('#worker-git-bar-dirty').checkVisibility() && calls.includes('/api/projects/{pid}/reviews')")
        calls = await self.cdp.eval_js("calls")
        self.assertIn(f"/api/threads/{wid}/review", calls)
        self.assertIn(f"/api/threads/{wid}/diff-stat", calls)
        self.assertNotIn(f"/api/projects/{pid}?summary=1", calls)
        self.assertNotIn(f"/api/threads/{coord}", calls)
        self.assertNotIn(f"/api/threads/{wid}", calls)

    async def test_rapid_switch_discards_late_speculative_thread(self):
        await self.check_rapid_switch_speculation(reject=False)

    async def test_rapid_switch_ignores_rejected_speculation_before_summary(self):
        await self.check_rapid_switch_speculation(reject=True)

    async def check_rapid_switch_speculation(self, *, reject):
        source, slow, last = [self.new_project(name) for name in ("Garden", "Harbor", "Studio")]
        pid, tid = slow["project"]["id"], slow["coordinator"]["id"]
        final_pid, final_tid = last["project"]["id"], last["coordinator"]["id"]
        self.seed_unread_transcript(tid, [("msg_late", "assistant", "Harbor report", [])])
        self.seed_unread_transcript(final_tid, [("msg_final", "assistant", "Studio report", [])])
        await self.open(thread=source["coordinator"]["id"])
        await self.cdp.eval_js(f"""(async () => {{
            const {{state}} = await import('./static/app/state.js');
            window.switchState = state;
            localStorage.setItem('terrace_last_tid_{pid}', '{tid}');
            window.rejections = [];
            window.addEventListener('unhandledrejection', e => rejections.push(String(e.reason)));
            const request = window.fetch;
            window.fetch = async (url, opts) => {{
                const response = await request(url, opts);
                if ({json.dumps(reject)} && url === '/api/projects/{pid}?summary=1')
                    await new Promise(resolve => window.releaseSummary = resolve);
                if (url === '/api/threads/{tid}') {{
                    await new Promise(resolve => window.releaseThread = resolve);
                    if ({json.dumps(reject)}) throw new Error('Late read failed');
                }}
                return response;
            }};
        }})()""")
        await self.switch_project(pid)
        if reject:
            await self.wait(f"window.releaseThread && window.releaseSummary && switchState.pendingProjectId === '{pid}'")
        else:
            await self.wait(f"window.releaseThread && switchState.activeProjectId === '{pid}' && "
                            "switchState.projectTransition")
        await self.switch_project(final_pid)
        await self.wait(f"location.hash === '#thread/{final_tid}' && !switchState.projectTransition && "
                        "q('#message-list').innerText.includes('Studio report')")
        if reject:
            # Let B's summary lose the navigation race before its unused GET rejects.
            await self.cdp.eval_js("releaseSummary()")
            await self.wait(f"!switchState.cacheReads.has('{tid}')")
        await self.cdp.eval_js("releaseThread()")
        await self.wait(f"!switchState.cacheReads.has('{tid}')")
        await self.cdp.eval_js("new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)))")
        self.assertEqual(await self.cdp.eval_js(f"""[
            switchState.activeProjectId, location.hash, switchState.threads.map(t => t.id),
            switchState.loadedThreads.has('{tid}'), Boolean(switchState.messagesByThread['{tid}']),
            document.querySelector('#message-list').innerText.includes('Harbor report'),
            Boolean(document.querySelector('.thread-load-error, #toast-container > *, [data-project-load]')),
            rejections
        ]"""), [final_pid, f"#thread/{final_tid}", [final_tid], False, False, False, False, []])

    async def test_pinned_prefetch_settled_tail_dirty_events_and_reconnect(self):
        source, target = self.new_project("Garden"), self.new_project("Harbor")
        pid, tid = target["project"]["id"], target["coordinator"]["id"]
        self.api(f"/api/projects/{pid}", "PATCH", {"pinned": True})
        self.seed_unread_transcript(tid, [("msg_chart", "assistant", "Review the chart.", [])])
        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            db.execute("UPDATE threads SET read_watermark_set=1, unread_count=1 WHERE id=?", (tid,))
        await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": """
            const request = window.fetch;
            window.calls = [];
            window.fetch = (url, options) => {
                calls.push([url, options?.priority, options?.method || "GET"]);
                return request(url, options);
            };
        """})
        await self.open(thread=source["coordinator"]["id"])
        await self.cdp.eval_js(f"""(async () => {{
            const {{state, projectSnapshotCache}} = await import('./static/app/state.js');
            window.switchState = state;
            window.cached = () => projectSnapshotCache.get('{pid}').threads.find(t => t.id === '{tid}');
            window.emit = (type, extra = {{}}) => state.ws.onmessage({{data: JSON.stringify({{
                type, data: {{project_id: '{pid}', thread_id: '{tid}', ...extra}}
            }})}});
        }})()""")
        await self.wait(f"switchState.loadedThreads.has('{tid}')")
        self.assertIn([f"/api/threads/{tid}", "low", "GET"], await self.cdp.eval_js("calls"))
        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            db.execute("INSERT INTO messages(id, thread_id, role, content, status, created_at) "
                       "VALUES ('msg_tide', ?, 'assistant', 'Check tide times.', 'done', '2099-01-02T00:00:00Z')", (tid,))
        await self.cdp.eval_js(f"""emit('message.done', {{message: {{
            id: 'msg_tide', thread_id: '{tid}', role: 'assistant', content: 'Check tide times.',
            status: 'done', created_at: '2099-01-02T00:00:00Z'
        }}}})""")
        self.assertEqual(await self.cdp.eval_js(f"""[
            cached().unread_count, switchState.messagesByThread['{tid}'].length,
            Boolean(switchState.readDividerByThread['{tid}']),
            calls.some(([url]) => url === '/api/threads/{tid}/read'),
            location.hash, document.querySelector('#message-list').innerText.includes('tide times')
        ]"""), [1, 2, False, False, f"#thread/{source['coordinator']['id']}", False])
        self.assertEqual(self.api(f"/api/threads/{tid}")["thread"]["unread_count"], 1)
        await self.cdp.eval_js("calls.length = 0")
        await self.switch_project(pid)
        await self.wait("q('#message-list').innerText.includes('Check tide times.') && "
                        "q('#message-list').innerText.includes('Review the chart.') && !switchState.projectTransition")
        self.assertFalse(await self.cdp.eval_js(f"""calls.some(([url]) =>
            url === '/api/projects/{pid}?summary=1' || url === '/api/threads/{tid}')"""))

        for event in ("approval.updated", "choice.updated", "message.split", "thread.updated", "reconnect"):
            await self.switch_project(source["project"]["id"])
            await self.wait("!switchState.projectTransition")
            if event == "reconnect":
                await self.cdp.eval_js("window.epoch = switchState.wsSessionEpoch; switchState.ws.close()")
                await self.wait("switchState.wsSessionEpoch > epoch && switchState.wsSessionReady && "
                                "q('#conn-dot.ok') && !q('#app').dataset.projectLoad")
            elif event == "thread.updated":
                await self.cdp.eval_js("emit('thread.updated', {thread: {...cached(), is_running: true}})")
            else:
                await self.cdp.eval_js(f"emit('{event}')")
            await self.cdp.eval_js("calls.length = 0")
            await self.switch_project(pid)
            await self.wait(f"location.hash === '#thread/{tid}' && !switchState.projectTransition")
            urls = await self.cdp.eval_js("calls.map(([url]) => url)")
            self.assertEqual(urls.count(f"/api/threads/{tid}"), 1, (event, urls))
            if event != "thread.updated":
                self.assertEqual(urls.count(f"/api/projects/{pid}?summary=1"), 1, (event, urls))
            error = await self.cdp.eval_js("document.querySelector('.thread-load-error')?.textContent")
            self.assertIsNone(error, (event, urls, error))

    async def test_desktop_instant_cached_project_switch(self):
        alpha = self.new_project("Alpha Instant")
        beta = self.new_project("Beta Instant")
        pid_a, coord_a = alpha["project"]["id"], alpha["coordinator"]["id"]
        pid_b, coord_b = beta["project"]["id"], beta["coordinator"]["id"]

        self.api(f"/api/projects/{pid_a}", "PATCH", {"pinned": True})
        self.api(f"/api/projects/{pid_b}", "PATCH", {"pinned": True})

        worker_a = self.api(f"/api/projects/{pid_a}/threads", "POST", {
            "title": "Alpha Worker 1",
            "brief": "ALPHA_BRIEF_" + ("x" * 2000),
            "workspace_mode": "shared",
            "auto_start": False,
        })["thread"]["id"]
        worker_b = self.api(f"/api/projects/{pid_b}/threads", "POST", {
            "title": "Beta Worker 1",
            "brief": "BETA_BRIEF_" + ("y" * 2000),
            "workspace_mode": "shared",
            "auto_start": False,
        })["thread"]["id"]

        # Add resolved workers with large briefs/summaries to exercise slim ?summary=1.
        for pid, prefix in ((pid_a, "Alpha"), (pid_b, "Beta")):
            for idx in range(4):
                wid = self.api(f"/api/projects/{pid}/threads", "POST", {
                    "title": f"{prefix} Resolved {idx}",
                    "brief": f"{prefix}_RES_BRIEF_" + ("z" * 2000),
                    "workspace_mode": "shared",
                    "auto_start": False,
                })["thread"]["id"]
                self.api(f"/api/threads/{wid}/resolve", "POST")

        # Seed 45 settled messages into each coordinator & active worker (default page size is 40).
        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            for tid, label, ref_tid in (
                (coord_a, "Alpha coord", worker_a),
                (worker_a, "Alpha worker", coord_a),
                (coord_b, "Beta coord", worker_b),
                (worker_b, "Beta worker", coord_b),
            ):
                last_mid = ""
                for i in range(45):
                    mid = f"msg_{tid}_{i:02d}"
                    last_mid = mid
                    role = "user" if i % 2 == 0 else "assistant"
                    author = "You" if role == "user" else "agy:mock"
                    body = f"**{label} msg {i}** referencing [Thread](thread://{ref_tid})\n\n```js\nconst n = {i};\n```"
                    ts = f"2026-11-24T10:00:{i:02d}.000000+00:00"
                    db.execute(
                        "INSERT INTO messages (id, thread_id, role, author_label, content, tool_calls_json, usage_json, status, created_at) "
                        "VALUES (?, ?, ?, ?, ?, '[]', '{}', 'done', ?)",
                        (mid, tid, role, author, body, ts),
                    )
                db.execute(
                    "UPDATE threads SET unread_count = 0, read_watermark_set = 1, last_read_message_id = ? WHERE id = ?",
                    (last_mid, tid),
                )

        # Open Alpha with split view and immediately spy on background idle prefetch for pinned Beta.
        await self.open(1440, 900, mobile=False, thread=worker_a)
        await self.cdp.eval_js("""(() => {
            const origFetch = window.fetch.bind(window);
            window.__origFetch = origFetch;
            window.__prefetchUrls = [];
            window.fetch = async (url, opts) => {
                const s = String(url);
                window.__prefetchUrls.push({ url: s, priority: opts?.priority || '' });
                return origFetch(url, opts);
            };
        })()""")
        await self.wait(
            "q('#coordinator-pane').checkVisibility() && q('#worker-pane').checkVisibility() && "
            "q('#coordinator-pane .message-list').querySelectorAll('.msg-wrap').length === 40 && "
            "q('#worker-pane .message-list').querySelectorAll('.msg-wrap').length === 40 && "
            "q('#coordinator-pane .message-list').textContent.includes('Alpha coord msg 44')"
        )

        # Wait for quiet idle prefetch of pinned Beta (?summary=1) to populate projectSnapshotCache.
        await self.wait(
            f"window.__prefetchUrls.some(e => e.url.includes('/api/projects/{pid_b}?summary=1'))"
        )
        await self.cdp.eval_js("import('./static/app/state.js').then(m => { window.switchState = m.state })")
        await self.wait(f"switchState.loadedThreads.has('{coord_b}')")
        self.assertTrue(await self.cdp.eval_js(
            f"__prefetchUrls.some(e => e.url === '/api/threads/{coord_b}' && e.priority === 'low')"))

        # The first visit needs just the worker. The summary and coordinator
        # are ready, even though this project has never been mounted.
        await self.cdp.eval_js(f"""(() => {{
            const origFetch = window.__origFetch;
            window.__gated = [];
            window.__releaseGated = () => {{
                const list = window.__gated.splice(0);
                list.forEach(item => item.release());
                return list.length;
            }};
            window.fetch = (url, opts) => {{
                const s = String(url);
                if (s.includes('/api/projects/{pid_b}?summary=1') || s === '/api/threads/{coord_b}') {{
                    return new Promise((resolve, reject) => {{
                        window.__gated.push({{
                            url: s,
                            release: () => origFetch(url, opts).then(resolve, reject),
                        }});
                    }});
                }}
                return origFetch(url, opts);
            }};
        }})()""")
        await self.click(f'#pinned-projects-list [data-project-id="{pid_b}"] .pinned-project-select')
        await self.wait(
            "!q('#app').dataset.projectLoad && q('#project-switcher-name').textContent === 'Beta Instant' && "
            "q('#worker-pane').checkVisibility() && q('#worker-active-thread-title').textContent === 'Beta Worker 1' && "
            "q('#coordinator-pane .message-list').textContent.includes('Beta coord msg 44') && "
            "q('#worker-pane .message-list').textContent.includes('Beta worker msg 44')"
        )
        self.assertEqual(await self.cdp.eval_js("window.__releaseGated()"), 0)
        await self.cdp.eval_js("window.fetch = window.__origFetch")

        # Switch back to Alpha so both projects have warm snapshots + warm 40-message caches + memoized Markdown.
        await self.click(f'#pinned-projects-list [data-project-id="{pid_a}"] .pinned-project-select')
        await self.wait(
            "q('#project-switcher-name').textContent === 'Alpha Instant' && "
            "q('#worker-pane').checkVisibility() && q('#worker-active-thread-title').textContent === 'Alpha Worker 1' && "
            "q('#coordinator-pane .message-list').textContent.includes('Alpha coord msg 44') && "
            "q('#worker-pane .message-list').textContent.includes('Alpha worker msg 44')"
        )
        await self.wait("!q('#app').dataset.projectLoad")

        # Capture even transient load markers between animation frames.
        await self.cdp.eval_js(f"""(() => {{
            window.reads = [];
            window.phases = [];
            window.observeLoads = new MutationObserver(records => phases.push(...records.map(r => r.oldValue)));
            observeLoads.observe(document.querySelector('#app'), {{
                attributes: true, attributeOldValue: true, attributeFilter: ['data-project-load'],
            }});
            window.fetch = (url, opts) => {{
                if (['/api/projects/{pid_b}', '/api/threads/{coord_b}', '/api/threads/{worker_b}']
                    .includes(String(url).split('?')[0])) reads.push(url);
                return window.__origFetch(url, opts);
            }};
        }})()""")
        await self.click(f'#pinned-projects-list [data-project-id="{pid_b}"] .pinned-project-select')
        await self.wait("!q('#app').dataset.projectLoad && !switchState.projectTransition && "
                        "q('#message-list').innerText.includes('Beta coord msg 44') && "
                        "q('#worker-pane .message-list').innerText.includes('Beta worker msg 44')")
        self.assertEqual(await self.cdp.eval_js("[reads, phases]"), [[], []])
        await self.cdp.eval_js("observeLoads.disconnect(); window.fetch = window.__origFetch")
        await self.switch_project(pid_a)
        await self.wait(f"switchState.activeProjectId === '{pid_a}' && !switchState.projectTransition")
        await self.dirty_summary(pid_b)

        # Now gate ALL 3 network requests for Beta (?summary=1, coord_b, worker_b) to verify:
        # 1) 0ms instant paint with zero stale Alpha flash while all 3 requests are still pending,
        # 2) parallel launch of summary + coordinator + worker fetches,
        # 3) ZERO redundant 2nd renderMessages DOM rebuild after all 3 responses resolve!
        await self.cdp.eval_js(f"""(() => {{
            const origFetch = window.__origFetch;
            window.__switchPending = [];
            window.__switchSettled = 0;
            window.__releaseSwitch = () => {{
                const list = window.__switchPending.splice(0);
                list.forEach(item => item.release());
                return list.length;
            }};
            window.fetch = (url, opts) => {{
                const s = String(url);
                if (s.endsWith('/api/projects/{pid_b}?summary=1') ||
                    s.endsWith('/api/threads/{coord_b}') ||
                    s.endsWith('/api/threads/{worker_b}')) {{
                    return new Promise((resolve, reject) => {{
                        window.__switchPending.push({{
                            url: s,
                            release: () => origFetch(url, opts).then(res => {{
                                window.__switchSettled++;
                                resolve(res);
                            }}, reject),
                        }});
                    }});
                }}
                return origFetch(url, opts);
            }};
        }})()""")

        await self.click(f'#pinned-projects-list [data-project-id="{pid_b}"] .pinned-project-select')
        await self.wait("window.__switchPending.length === 3")

        # Inspect DOM while ALL 3 fetches are still blocked!
        instant = await self.cdp.eval_js("""(() => {
            const coordList = document.querySelector('#coordinator-pane .message-list');
            const workerList = document.querySelector('#worker-pane .message-list');
            const coordMsgs = coordList.querySelectorAll('.msg-wrap');
            const workerMsgs = workerList.querySelectorAll('.msg-wrap');
            window.__coordLastNode = coordMsgs[coordMsgs.length - 1];
            window.__workerLastNode = workerMsgs[workerMsgs.length - 1];
            window.__rebuilds = { coord: 0, worker: 0 };
            window.__coordObs = new MutationObserver((records) => {
                if (records.some(r => r.addedNodes.length || r.removedNodes.length)) window.__rebuilds.coord++;
            });
            window.__workerObs = new MutationObserver((records) => {
                if (records.some(r => r.addedNodes.length || r.removedNodes.length)) window.__rebuilds.worker++;
            });
            window.__coordObs.observe(coordList, { childList: true });
            window.__workerObs.observe(workerList, { childList: true });
            return {
                projectName: document.querySelector('#project-switcher-name').textContent,
                workerTitle: document.querySelector('#worker-active-thread-title').textContent,
                coordVisible: document.querySelector('#coordinator-pane').checkVisibility(),
                workerVisible: document.querySelector('#worker-pane').checkVisibility(),
                coordCount: coordMsgs.length,
                workerCount: workerMsgs.length,
                coordText: coordMsgs[coordMsgs.length - 1]?.textContent || '',
                workerText: workerMsgs[workerMsgs.length - 1]?.textContent || '',
                staleAlpha: (coordList.textContent + workerList.textContent).includes('Alpha'),
                pendingUrls: window.__switchPending.map(p => p.url),
            };
        })()""")
        self.assertEqual(instant["projectName"], "Beta Instant", instant)
        self.assertEqual(instant["workerTitle"], "Beta Worker 1", instant)
        self.assertTrue(instant["coordVisible"] and instant["workerVisible"], instant)
        self.assertEqual(instant["coordCount"], 40, instant)
        self.assertEqual(instant["workerCount"], 40, instant)
        self.assertIn("Beta coord msg 44", instant["coordText"])
        self.assertIn("Beta worker msg 44", instant["workerText"])
        self.assertFalse(instant["staleAlpha"], instant)
        self.assertTrue(any(f"/api/projects/{pid_b}?summary=1" in u for u in instant["pendingUrls"]), instant)
        self.assertTrue(any(f"/api/threads/{coord_b}" in u for u in instant["pendingUrls"]), instant)
        self.assertTrue(any(f"/api/threads/{worker_b}" in u for u in instant["pendingUrls"]), instant)

        # Release all 3 background fetches and confirm ZERO redundant DOM rebuilds!
        await self.cdp.eval_js("window.__releaseSwitch()")
        await self.wait("window.__switchSettled === 3")
        await asyncio.sleep(0.15)
        after = await self.cdp.eval_js("""(() => {
            window.__coordObs.disconnect();
            window.__workerObs.disconnect();
            window.fetch = window.__origFetch;
            return {
                coordSameNode: Boolean(window.__coordLastNode?.isConnected),
                workerSameNode: Boolean(window.__workerLastNode?.isConnected),
                rebuilds: window.__rebuilds,
                coordVisible: document.querySelector('#coordinator-pane').checkVisibility(),
                workerVisible: document.querySelector('#worker-pane').checkVisibility(),
            };
        })()""")
        self.assertTrue(after["coordSameNode"], after)
        self.assertTrue(after["workerSameNode"], after)
        self.assertEqual(after["rebuilds"], {"coord": 0, "worker": 0}, after)
        self.assertTrue(after["coordVisible"] and after["workerVisible"], after)
        await self.assert_swipe_layout(1440, 900)

    async def test_project_runtime_apply_all(self):
        (self.root / "agy-models.txt").write_text(
            "quartz-sample-low    Quartz Sample (Low)\n"
            "quartz-sample-high   Quartz Sample (High)\n"
        )
        self.api("/api/meta?refresh_models=1")
        projects = []
        for name in ("Paper Garden", "Coral Clock", "Pebble Park"):
            workspace = self.scan / name
            workspace.mkdir()
            selected = "quartz-sample-low" if name == "Pebble Park" else ""
            projects.append(self.api("/api/projects", "POST", {
                "name": name, "workspace_path": str(workspace),
                "coordinator_model": selected, "worker_model": selected,
            }))
        first, second, _ = projects
        pid = first["project"]["id"]
        for lang, role, mobile in (("en", "coord", False), ("zh", "worker", True)):
            width, height = (390, 844) if mobile else (1280, 820)
            await self.open(width, height, mobile=mobile, thread=first["coordinator"]["id"])
            await self.cdp.eval_js(f"window.TerraceI18n.setLang('{lang}')")
            if mobile:
                await self.open_phone_sidebar()
            await self.open_project_page_popup(pid, touch=mobile)
            await self.visible("#tab-project-settings")
            button = f"#btn-pp-{role}-apply-all"
            label = "应用到所有项目" if lang == "zh" else "Apply to all projects"
            await self.wait(f"q('{button}').textContent === '{label}'")
            await self.cdp.eval_js(f"""(() => {{
                const model = document.querySelector('#pp-{role}-model');
                model.value = 'quartz-sample-high';
                model.dispatchEvent(new Event('change', {{bubbles: true}}));
                document.querySelector('#pp-{role}-effort').value = 'low';
                document.querySelector('#pp-desc').value = 'Unsaved sample';
            }})()""")
            await self.click(button, touch=mobile)
            await self.visible("#runtime-dialog")
            names = await self.cdp.eval_js("Array.from(document.querySelectorAll('#runtime-targets li'), el => el.textContent)")
            self.assertCountEqual(names, ["Paper Garden", "Coral Clock"])
            await self.wait("q('#runtime-counts').textContent.includes('2') && q('#runtime-counts').textContent.includes('1')")
            scope = "已有线程" if lang == "zh" else "Existing threads"
            await self.wait(f"q('#runtime-scope').textContent.includes('{scope}')")
            await self.wait("q('#runtime-dialog').scrollWidth <= q('#runtime-dialog').clientWidth + 1")
            option = "同时设为新项目的默认值" if mobile else "Also make this the default for new projects"
            await self.wait(f"q('#runtime-default-option').textContent.includes('{option}') && !q('#runtime-set-default').checked")
            await self.click("#runtime-set-default", touch=mobile)
            await self.wait("q('#runtime-set-default').checked")
            if capture := os.environ.get("TERRACE_CAPTURE_PROJECT_ENTRY_DIR"):
                await self.cdp.eval_js("document.fonts.ready.then(() => true)")
                clip = await self.cdp.eval_js("""(() => {
                    const {x, y, width, height} = document.querySelector('#runtime-dialog').getBoundingClientRect();
                    return {x: x - 12, y: y - 12, width: width + 24, height: height + 24, scale: 1};
                })()""")
                shot = await self.cdp.send("Page.captureScreenshot", {"format": "png", "clip": clip})
                (Path(capture) / f"runtime-{lang}.png").write_bytes(base64.b64decode(shot["data"]))
            key = "worker_model" if role == "worker" else "coordinator_model"
            self.assertEqual(self.api("/api/projects/" + second["project"]["id"])["project"][key], "")
            await self.click("#runtime-apply", touch=mobile)
            result = "已更改 2" if lang == "zh" else "Changed 2"
            await self.wait(f"q('#toast-container').textContent.includes('{result}')")
            await self.wait(f"q('#pp-{role}-default').textContent.includes('Quartz Sample') && q('#pp-{role}-default').textContent.includes('Low')")
            await self.wait("q('#pp-desc').value === 'Unsaved sample'")
            for project in self.api("/api/projects")["projects"]:
                self.assertEqual(project[key], "quartz-sample-low")
            if role == "coord":
                await self.click("#btn-pp-save-project")
                await self.wait("q('#toast-container').textContent.includes('Project settings saved')")
                detail = self.api("/api/projects/" + pid)
                self.assertEqual(detail["project"]["description"], "Unsaved sample")
                self.assertEqual(detail["threads"][0]["model"], "")
            await self.close_project_page_popup(touch=mobile)
            if mobile and not await self.cdp.eval_js("document.querySelector('#sidebar').classList.contains('open')"):
                await self.open_phone_sidebar()
            await self.open_project_page_popup(second["project"]["id"], touch=mobile)
            await self.wait(f"q('#pp-{role}-model').value === 'quartz-sample-high' && q('#pp-{role}-effort').value === 'low'")
            await self.close_project_page_popup(touch=mobile)

        # Both grouped variants must survive a page reload and come back as editable defaults.
        await self.open(1280, 820, thread=first["coordinator"]["id"])
        await self.cdp.reload()
        await self.wait("q('#conn-dot.ok') && q('#btn-new-project') && !q('#app').dataset.projectLoad")
        await self.click("#btn-new-project")
        await self.visible("#modal-project")
        for role in ("coord", "worker"):
            await self.wait(f"q('#pf-{role}-model').value === 'quartz-sample-high' && q('#pf-{role}-effort').value === 'low'")
        workspace = self.scan / "Sand Dial"
        workspace.mkdir()
        await self.fill("#pf-name", "Sand Dial")
        await self.fill("#pf-workspace", str(workspace))
        await self.click("#project-form button[type=submit]")
        await self.wait("!q('#modal-project').checkVisibility()")
        new_project = next(p for p in self.api("/api/projects")["projects"] if p["name"] == "Sand Dial")
        self.assertEqual(new_project["coordinator_model"], "quartz-sample-low")
        self.assertEqual(new_project["worker_model"], "quartz-sample-low")

        # The catalog no longer lists either saved default.
        (self.root / "agy-models.txt").write_text("mist-sample  Mist Sample\n")
        self.api("/api/meta?refresh_models=1")
        await self.cdp.reload()
        await self.wait("q('#conn-dot.ok') && !q('#app').dataset.projectLoad")
        await self.open_project_page_popup(new_project["id"])
        for lang, text in (("en", "The saved default is no longer available; using the catalog default instead"),
                           ("zh", "保存的默认值已不可用，当前使用目录默认值")):
            await self.cdp.eval_js(f"window.TerraceI18n.setLang('{lang}')")
            for role in ("coord", "worker"):
                await self.wait(f"q('#pp-{role}-default-warning').checkVisibility() && q('#pp-{role}-default-warning').textContent === '{text}'")

    async def test_desktop_project_settings_and_create_modal_effort(self):
        await self.verify_project_settings_and_create_modal_effort(1440, 900)

    async def test_mobile_project_settings_and_create_modal_effort(self):
        await self.verify_project_settings_and_create_modal_effort(390, 844, mobile=True)

    async def verify_project_settings_and_create_modal_effort(self, width, height, *, mobile=False):
        # Populate agy grouped models + Codex models_cache.json (including gpt-5.4) + fake codex & claude CLIs.
        (self.root / "agy-models.txt").write_text("\n".join([
            "gemini-2.5-pro-high            Gemini 2.5 Pro (High)",
            "gemini-2.5-pro-xhigh           Gemini 2.5 Pro (XHigh)",
            "gemini-2.5-pro-medium          Gemini 2.5 Pro (Medium)",
            "gemini-2.5-pro-low             Gemini 2.5 Pro (Low)",
            "gemini-2.5-flash-medium        Gemini 2.5 Flash (Medium)",
            "gemini-2.5-flash-high          Gemini 2.5 Flash (High)",
            "gemini-2.5-flash-low           Gemini 2.5 Flash (Low)",
            "demo-router-alpha              Demo Router (Alpha)",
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
        fake_codex = self.root / "missing-codex"
        fake_codex.write_text("#!/bin/sh\nexit 0\n")
        fake_codex.chmod(0o700)
        fake_claude = self.root / "missing-claude"
        fake_claude.write_text("#!/bin/sh\nexit 0\n")
        fake_claude.chmod(0o700)

        meta = self.api("/api/meta?refresh_models=1")
        self.assertEqual(meta["catalog"]["defaults"], {
            "coordinator_driver": "claude",
            "coordinator_model": "",
            "worker_driver": "codex",
            "worker_model": "gpt-5.4",
        })

        # Create an initial project to enter the workspace shell, then test Create Project modal prefill & submission.
        seed_ws = self.scan / "effort-seed"
        seed_ws.mkdir()
        seed = self.api("/api/projects", "POST", {"name": "Effort Seed", "workspace_path": str(seed_ws)})
        self.assertEqual(seed["project"]["coordinator_driver"], "claude")
        self.assertEqual(seed["project"]["coordinator_model"], "")
        self.assertEqual(seed["project"]["worker_driver"], "codex")
        self.assertEqual(seed["project"]["worker_model"], "gpt-5.4")

        new_ws = self.scan / "effort-created"
        new_ws.mkdir()

        await self.open(width, height, mobile=mobile, thread=seed["coordinator"]["id"])
        await self.cdp.eval_js("window.TerraceI18n.setLang('en')")

        # 1. Open New Project modal and verify global defaults (claude CLI default + codex gpt-5.4 Default).
        if mobile:
            await self.open_phone_sidebar()
        await self.click("#btn-new-project", touch=mobile)
        await self.visible("#modal-project")
        await self.wait(
            "q('#pf-coord-driver').value === 'claude' && "
            "q('#pf-coord-model').value === '' && "
            "q('#pf-coord-effort').value === '' && "
            "!q('#pf-coord-effort').disabled && "
            "q('#pf-worker-driver').value === 'codex' && "
            "q('#pf-worker-model').value === 'gpt-5.4' && "
            "q('#pf-worker-effort').value === '' && "
            "!q('#pf-worker-effort').disabled"
        )
        pf_overflow = await self.cdp.eval_js("""(() => {
            const body = document.querySelector('#modal-project .modal-body');
            return body ? body.scrollWidth - body.clientWidth : 999;
        })()""")
        self.assertLessEqual(pf_overflow, 1, f"#modal-project horizontal overflow: {pf_overflow}px")

        # Switching Coordinator to agy + Demo Router (Alpha) (efforts: []) disables #pf-coord-effort cleanly.
        await self.cdp.eval_js("""(() => {
            const drv = document.getElementById('pf-coord-driver');
            drv.value = 'agy';
            drv.dispatchEvent(new Event('change', { bubbles: true }));
            const mod = document.getElementById('pf-coord-model');
            mod.value = 'demo-router-alpha';
            mod.dispatchEvent(new Event('change', { bubbles: true }));
        })()""")
        await self.wait("q('#pf-coord-effort').disabled && q('#pf-coord-effort').value === ''")

        # Switch Coordinator to codex + gpt-5.4 + xhigh and Worker to codex + gpt-5.4 + ultra, then create!
        await self.cdp.eval_js("""(() => {
            const cDrv = document.getElementById('pf-coord-driver');
            cDrv.value = 'codex';
            cDrv.dispatchEvent(new Event('change', { bubbles: true }));
            const cMod = document.getElementById('pf-coord-model');
            cMod.value = 'gpt-5.4';
            cMod.dispatchEvent(new Event('change', { bubbles: true }));
            document.getElementById('pf-coord-effort').value = 'xhigh';
            document.getElementById('pf-worker-effort').value = 'ultra';
        })()""")
        await self.fill("#pf-name", "Effort Created Project")
        await self.fill("#pf-workspace", str(new_ws))
        await self.click("#project-form [type=submit]", touch=mobile)
        await self.wait("q('#modal-project').classList.contains('hidden')")
        await self.wait("document.querySelector('#btn-runtime-picker')?.dataset.effort === 'xhigh'")

        projects = self.api("/api/projects")["projects"]
        created_proj = next(p for p in projects if p["name"] == "Effort Created Project")
        pid = created_proj["id"]
        self.assertEqual((created_proj["coordinator_driver"], created_proj["coordinator_model"], created_proj["coordinator_effort"]),
                         ("codex", "gpt-5.4", "xhigh"))
        self.assertEqual((created_proj["worker_driver"], created_proj["worker_model"], created_proj["worker_effort"]),
                         ("codex", "gpt-5.4", "ultra"))

        # Verify newly spawned worker via API inherits worker_effort = "ultra".
        api_worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "API Inherited Effort", "workspace_mode": "shared", "auto_start": False,
        })["thread"]
        self.assertEqual((api_worker["driver"], api_worker["model"], api_worker["effort"]),
                         ("codex", "gpt-5.4", "ultra"))

        # Verify New Worker Thread modal pre-populates #tf-effort from project.worker_effort ("ultra").
        if mobile and not await self.cdp.eval_js("document.querySelector('#sidebar').classList.contains('open')"):
            await self.open_phone_sidebar()
        await self.click("#btn-new-thread", touch=mobile)
        await self.visible("#modal-thread")
        await self.wait("q('#tf-driver').value === 'codex' && q('#tf-model').value === 'gpt-5.4' && q('#tf-effort').value === 'ultra'")
        await self.click("#modal-thread .modal-close", touch=mobile)
        await self.wait("q('#modal-thread').classList.contains('hidden')")

        # 2. Open Project Settings (#tab-project-settings) and verify persisted effort controls + dynamic updates.
        if mobile and not await self.cdp.eval_js("document.querySelector('#sidebar').classList.contains('open')"):
            await self.open_phone_sidebar()
        await self.open_project_page_popup(pid, touch=mobile)
        await self.click("#pp-tab-btn-settings", touch=mobile)
        await self.visible("#pp-coord-effort")
        await self.wait(
            "q('#pp-coord-driver').value === 'codex' && "
            "q('#pp-coord-model').value === 'gpt-5.4' && "
            "q('#pp-coord-effort').value === 'xhigh' && "
            "q('#pp-worker-driver').value === 'codex' && "
            "q('#pp-worker-model').value === 'gpt-5.4' && "
            "q('#pp-worker-effort').value === 'ultra'"
        )
        pp_overflow = await self.cdp.eval_js("""(() => {
            const wrap = document.querySelector('#tab-project-settings .project-page-settings-wrap');
            return wrap ? wrap.scrollWidth - wrap.clientWidth : 999;
        })()""")
        self.assertLessEqual(pp_overflow, 1, f"#tab-project-settings horizontal overflow: {pp_overflow}px")

        # Switch Worker model from gpt-5.4 (ultra) -> gpt-5.3-codex (low..max): #pp-worker-effort clamps ultra -> max!
        await self.cdp.eval_js("""(() => {
            const wMod = document.getElementById('pp-worker-model');
            wMod.value = 'gpt-5.3-codex';
            wMod.dispatchEvent(new Event('change', { bubbles: true }));
        })()""")
        await self.wait("q('#pp-worker-effort').value === 'max'")
        codex_clamped_opts = await self.cdp.eval_js(
            "Array.from(document.querySelectorAll('#pp-worker-effort option')).map(o => o.value)"
        )
        self.assertEqual(codex_clamped_opts, ["", "low", "medium", "high", "xhigh", "max"])

        # Switch Coordinator to agy + Gemini 2.5 Pro + XHigh and check ZH i18n labels live.
        await self.cdp.eval_js("""(() => {
            const cDrv = document.getElementById('pp-coord-driver');
            cDrv.value = 'agy';
            cDrv.dispatchEvent(new Event('change', { bubbles: true }));
            const cMod = document.getElementById('pp-coord-model');
            cMod.value = 'gemini-2.5-pro-high';
            cMod.dispatchEvent(new Event('change', { bubbles: true }));
            document.getElementById('pp-coord-effort').value = 'xhigh';
        })()""")
        await self.wait("q('#pp-coord-effort').value === 'xhigh'")
        await self.cdp.eval_js("window.TerraceI18n.setLang('zh')")
        await self.wait(
            "q('#pp-coord-effort-field span').textContent === '协调者 Effort' && "
            "q('#pp-worker-effort-field span').textContent === '默认工作线程 Effort' && "
            "q('#pp-coord-effort').selectedOptions[0].textContent === 'XHigh' && "
            "q('#pp-worker-effort').selectedOptions[0].textContent === 'Max' && "
            "Array.from(document.querySelectorAll('#pp-worker-effort option')).map(o => o.textContent).join(',') === 'Default,Low,Medium,High,XHigh,Max'"
        )
        await self.cdp.eval_js("window.TerraceI18n.setLang('en')")
        await self.wait("q('#pp-coord-effort-field span').textContent === 'Coordinator Effort'")

        # Save Project Settings and verify backend persistence + Coordinator composer runtime update.
        await self.click("#btn-pp-save-project", touch=mobile)
        await self.wait("q('#toast-container').textContent.includes('Project settings saved')")
        detail = self.api(f"/api/projects/{pid}")
        saved_proj = detail["project"]
        saved_coord = next(t for t in detail["threads"] if t["role"] == "coordinator")
        self.assertEqual((saved_proj["coordinator_driver"], saved_proj["coordinator_model"], saved_proj["coordinator_effort"]),
                         ("agy", "gemini-2.5-pro-xhigh", ""))
        self.assertEqual((saved_proj["worker_driver"], saved_proj["worker_model"], saved_proj["worker_effort"]),
                         ("codex", "gpt-5.3-codex", "max"))
        self.assertEqual((saved_coord["driver"], saved_coord["model"], saved_coord["effort"]),
                         ("agy", "gemini-2.5-pro-xhigh", ""))

        # Reload page completely and verify Project Settings reloads agy Gemini 2.5 Pro + XHigh & codex gpt-5.3-codex + Max!
        await self.open(width, height, mobile=mobile, thread=saved_coord["id"])
        await self.wait(
            "q('#btn-runtime-picker').dataset.driver === 'agy' && "
            "q('#btn-runtime-picker').dataset.effort === 'xhigh'"
        )
        if mobile and not await self.cdp.eval_js("document.querySelector('#sidebar').classList.contains('open')"):
            await self.open_phone_sidebar()
        await self.open_project_page_popup(pid, touch=mobile)
        await self.click("#pp-tab-btn-settings", touch=mobile)
        await self.wait(
            "q('#pp-coord-driver').value === 'agy' && "
            "q('#pp-coord-model').value === 'gemini-2.5-pro-high' && "
            "q('#pp-coord-effort').value === 'xhigh' && "
            "q('#pp-worker-driver').value === 'codex' && "
            "q('#pp-worker-model').value === 'gpt-5.3-codex' && "
            "q('#pp-worker-effort').value === 'max'"
        )
        await self.close_project_page_popup(touch=mobile)
        await self.assert_swipe_layout(width, height)

    async def test_desktop_boot_loading_empty_and_retry(self):
        await self.verify_boot_loading_empty_and_retry(1440, 900)

    async def test_mobile_boot_loading_empty_and_retry(self):
        await self.verify_boot_loading_empty_and_retry(390, 844, mobile=True)

    async def verify_boot_loading_empty_and_retry(self, width, height, *, mobile=False):
        capture_dir = os.environ.get("TERRACE_CAPTURE_BOOT_LOADING_DIR", "")
        out = Path(capture_dir) if capture_dir else None
        if out:
            out.mkdir(parents=True, exist_ok=True)
        prefix = "mobile" if mobile else "desktop"

        async def snap(name: str):
            if not out:
                return
            await self.cdp.eval_js("new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)))")
            data = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
            (out / f"{prefix}-{name}.png").write_bytes(base64.b64decode(data["data"]))

        async def install_boot_probe(mode: str, *, gate_summary: bool = False) -> str:
            source = f"""(() => {{
                window.__bootMode = {json.dumps(mode)};
                window.__gateSummary = {json.dumps(gate_summary)};
                window.__emptyStateEverVisible = false;
                window.__pendingProjects = [];
                window.__pendingSummary = [];
                window.__releaseProjects = () => {{
                    const list = window.__pendingProjects.splice(0);
                    list.forEach((fn) => fn());
                    return list.length;
                }};
                window.__releaseSummary = () => {{
                    const list = window.__pendingSummary.splice(0);
                    list.forEach((fn) => fn());
                    return list.length;
                }};
                const checkEmpty = () => {{
                    const el = document.querySelector('#empty-state');
                    if (el && !el.classList.contains('hidden')) {{
                        window.__emptyStateEverVisible = true;
                    }}
                }};
                const obs = new MutationObserver(checkEmpty);
                const startObs = () => {{
                    checkEmpty();
                    if (document.documentElement) {{
                        obs.observe(document.documentElement, {{ subtree: true, childList: true, attributes: true, attributeFilter: ['class', 'hidden', 'style'] }});
                    }}
                }};
                startObs();
                document.addEventListener('DOMContentLoaded', checkEmpty, {{ once: true }});
                const origFetch = window.fetch.bind(window);
                window.__origFetch = origFetch;
                window.fetch = (input, init) => {{
                    const url = typeof input === 'string' ? input : (input && input.url) || '';
                    const parsed = new URL(url, location.origin);
                    if (parsed.pathname === '/api/projects' && (!init || !init.method || init.method === 'GET')) {{
                        if (window.__bootMode === 'delay') {{
                            return new Promise((resolve, reject) => {{
                                window.__pendingProjects.push(() => origFetch(input, init).then(resolve, reject));
                            }});
                        }}
                        if (window.__bootMode === 'error503') {{
                            return Promise.resolve(new Response(
                                JSON.stringify({{ detail: 'Service temporarily unavailable' }}),
                                {{ status: 503, statusText: 'Service Unavailable', headers: {{ 'Content-Type': 'application/json' }} }}
                            ));
                        }}
                    }}
                    if (window.__gateSummary && /^\\/api\\/projects\\/[^/]+$/.test(parsed.pathname) && parsed.searchParams.get('summary') === '1') {{
                        return new Promise((resolve, reject) => {{
                            window.__pendingSummary.push(() => origFetch(input, init).then(resolve, reject));
                        }});
                    }}
                    return origFetch(input, init);
                }};
            }})();"""
            res = await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": source})
            return res["identifier"]

        async def cold_navigate(mode: str, *, gate_summary: bool = False) -> str:
            await self.cdp.send("Page.navigate", {"url": "about:blank"})
            await self.wait("location.href === 'about:blank'")
            script_id = await install_boot_probe(mode, gate_summary=gate_summary)
            await self.cdp.send("Page.navigate", {"url": self.browser_base + "/"})
            return script_id

        await self.cdp.set_viewport(width, height, mobile=mobile)

        # 1. Fresh empty instance: hold /api/projects, verify loading state, then release -> welcome greeting appears.
        script_id = await cold_navigate("delay")
        try:
            await self.wait(
                "window.__pendingProjects?.length === 1 && "
                "q('#boot-loading-state')?.checkVisibility() && "
                "q('#boot-loading-state')?.dataset.bootState === 'loading' && "
                "!q('#empty-state')?.checkVisibility() && "
                "q('#empty-state')?.classList.contains('hidden')"
            )
            loading_empty_check = await self.cdp.eval_js("""(() => ({
                emptyEverVisible: window.__emptyStateEverVisible,
                title: document.querySelector('#boot-loading-title')?.textContent,
                switcher: document.querySelector('#project-switcher-name')?.textContent,
                headerTitle: document.querySelector('#active-thread-title')?.textContent,
                spinnerVisible: Boolean(document.querySelector('#boot-loading-state .boot-loading-spinner')?.checkVisibility()),
                errorIcoVisible: Boolean(document.querySelector('#boot-loading-state .boot-loading-error-ico')?.checkVisibility()),
                retryHidden: document.querySelector('#btn-boot-retry')?.classList.contains('hidden'),
                workerBootCount: document.querySelectorAll('#worker-pane [id*="boot-loading"]').length,
            }))()""")
            self.assertEqual(loading_empty_check, {
                "emptyEverVisible": False,
                "title": "Loading workspace…",
                "switcher": "Loading…",
                "headerTitle": "Loading…",
                "spinnerVisible": True,
                "errorIcoVisible": False,
                "retryHidden": True,
                "workerBootCount": 0,
            })
            await self.cdp.eval_js("window.__releaseProjects()")
            await self.wait(
                "!q('#boot-loading-state')?.checkVisibility() && "
                "q('#empty-state')?.checkVisibility() && "
                "q('#project-switcher-name')?.textContent === 'No projects yet' && "
                "q('#active-thread-title')?.textContent === 'Select or create a project'"
            )
            await self.assert_swipe_layout(width, height)
        finally:
            await self.cdp.send("Page.removeScriptToEvaluateOnNewDocument", {"identifier": script_id})

        # 2. Existing project cold reload (empty localStorage): hold /api/projects AND ?summary=1.
        # Assert #empty-state NEVER becomes visible and loading transitions straight into the project.
        created = self.new_project("Boot Ready")
        pid = created["project"]["id"]
        cid = created["coordinator"]["id"]
        self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Boot worker", "workspace_mode": "shared", "auto_start": False,
        })
        await self.cdp.eval_js("localStorage.clear()")
        script_id = await cold_navigate("delay", gate_summary=True)
        try:
            await self.wait(
                "window.__pendingProjects?.length === 1 && "
                "q('#boot-loading-state')?.checkVisibility() && "
                "q('#boot-loading-state')?.dataset.bootState === 'loading' && "
                "!q('#empty-state')?.checkVisibility()"
            )
            await self.assert_swipe_layout(width, height)
            await snap("loading")

            # Release /api/projects while /api/projects/:id?summary=1 is still pending:
            # #boot-loading-state must STAY visible and #empty-state must STAY hidden!
            await self.cdp.eval_js("window.__releaseProjects()")
            await self.wait(
                "window.__pendingSummary?.length === 1 && "
                "q('#boot-loading-state')?.checkVisibility() && "
                "!q('#empty-state')?.checkVisibility() && "
                "window.__emptyStateEverVisible === false"
            )
            await self.cdp.eval_js("window.__releaseSummary()")
            await self.wait(
                f"!q('#boot-loading-state')?.checkVisibility() && "
                f"!q('#empty-state')?.checkVisibility() && "
                f"q('#composer-wrap')?.checkVisibility() && "
                f"q('#project-switcher-name')?.textContent === 'Boot Ready' && "
                f"location.hash === '#thread/{cid}'"
            )
            after_cold = await self.cdp.eval_js("""(() => ({
                emptyEverVisible: window.__emptyStateEverVisible,
                bootCount: document.querySelectorAll('[id*="boot-loading-state"]').length,
                workerBootCount: document.querySelectorAll('#worker-pane [id*="boot-loading"]').length,
                workerEmptyVisible: Boolean(document.querySelector('#worker-pane #worker-empty-state, #worker-pane #empty-state')?.checkVisibility()),
                workerVisible: Boolean(document.querySelector('#worker-pane')?.checkVisibility()),
            }))()""")
            self.assertFalse(after_cold["emptyEverVisible"], after_cold)
            self.assertEqual(after_cold["bootCount"], 1, after_cold)
            self.assertEqual(after_cold["workerBootCount"], 0, after_cold)
            self.assertFalse(after_cold["workerEmptyVisible"], after_cold)
            if not mobile:
                self.assertTrue(after_cold["workerVisible"], after_cold)
            await self.assert_swipe_layout(width, height)
        finally:
            await self.cdp.send("Page.removeScriptToEvaluateOnNewDocument", {"identifier": script_id})

        # 3. Failed initial load (503) with empty localStorage -> error + Retry button, NEVER #empty-state.
        await self.cdp.eval_js("localStorage.clear()")
        script_id = await cold_navigate("error503")
        try:
            await self.wait(
                "q('#boot-loading-state')?.checkVisibility() && "
                "q('#boot-loading-state')?.dataset.bootState === 'error' && "
                "q('#btn-boot-retry')?.checkVisibility() && "
                "!q('#btn-boot-retry').disabled && "
                "!q('#empty-state')?.checkVisibility()"
            )
            error_state = await self.cdp.eval_js("""(() => ({
                emptyEverVisible: window.__emptyStateEverVisible,
                title: document.querySelector('#boot-loading-title')?.textContent,
                detail: document.querySelector('#boot-loading-detail')?.textContent,
                retryText: document.querySelector('#btn-boot-retry')?.textContent,
                spinnerVisible: Boolean(document.querySelector('#boot-loading-state .boot-loading-spinner')?.checkVisibility()),
                errorIcoVisible: Boolean(document.querySelector('#boot-loading-state .boot-loading-error-ico')?.checkVisibility()),
                switcher: document.querySelector('#project-switcher-name')?.textContent,
                headerTitle: document.querySelector('#active-thread-title')?.textContent,
            }))()""")
            self.assertEqual(error_state, {
                "emptyEverVisible": False,
                "title": "Could not load workspace",
                "detail": "Service temporarily unavailable",
                "retryText": "Retry",
                "spinnerVisible": False,
                "errorIcoVisible": True,
                "switcher": "Failed to load",
                "headerTitle": "Failed to load",
            })
            await self.assert_swipe_layout(width, height)
            await snap("error")

            # Verify ZH translation updates error state live without revealing #empty-state.
            await self.cdp.eval_js("window.TerraceI18n.setLang('zh')")
            await self.wait(
                "q('#boot-loading-title')?.textContent === '无法加载工作区' && "
                "q('#btn-boot-retry')?.textContent === '重试' && "
                "q('#project-switcher-name')?.textContent === '加载失败' && "
                "!q('#empty-state')?.checkVisibility()"
            )
            await self.cdp.eval_js("window.TerraceI18n.setLang('en')")
            await self.wait("q('#boot-loading-title')?.textContent === 'Could not load workspace'")

            # Restore 200 and click Retry -> loads project cleanly without ever showing #empty-state.
            await self.cdp.eval_js("window.__bootMode = 'ok'")
            await self.click("#btn-boot-retry", touch=mobile)
            await self.wait(
                "!q('#boot-loading-state')?.checkVisibility() && "
                "!q('#empty-state')?.checkVisibility() && "
                "q('#composer-wrap')?.checkVisibility() && "
                "q('#project-switcher-name')?.textContent === 'Boot Ready'"
            )
            self.assertFalse(await self.cdp.eval_js("window.__emptyStateEverVisible"))
            await self.assert_swipe_layout(width, height)
        finally:
            await self.cdp.send("Page.removeScriptToEvaluateOnNewDocument", {"identifier": script_id})

        # 4. Deleting the last remaining project cleanly shows #empty-state (and keeps #boot-loading-state hidden).
        if mobile and not await self.cdp.eval_js("document.querySelector('#sidebar').classList.contains('open')"):
            await self.open_phone_sidebar()
        await self.open_project_page_popup(pid, touch=mobile)
        await self.click("#pp-tab-btn-settings", touch=mobile)
        await self.visible("#btn-pp-delete-project")
        await self.cdp.eval_js("window.confirm = () => true")
        await self.click("#btn-pp-delete-project", touch=mobile)
        await self.wait(
            "!q('#boot-loading-state')?.checkVisibility() && "
            "q('#empty-state')?.checkVisibility() && "
            "q('#project-switcher-name')?.textContent === 'No projects yet' && "
            "q('#active-thread-title')?.textContent === 'Select or create a project'"
        )
        await self.assert_swipe_layout(width, height)

    async def test_desktop_swr_boot_cache_and_multidevice_convergence(self):
        await self.verify_swr_boot_cache_and_multidevice_convergence(1440, 900)

    async def test_mobile_swr_boot_cache_and_multidevice_convergence(self):
        await self.verify_swr_boot_cache_and_multidevice_convergence(390, 844, mobile=True)

    async def verify_swr_boot_cache_and_multidevice_convergence(self, width, height, *, mobile=False):
        async def install_swr_probe(
            *,
            delay_meta: bool = True,
            delay_projects: bool = True,
            projects_error_503: bool = False,
            poison_js: str = "",
        ) -> str:
            source = f"""(() => {{
                {poison_js}
                window.__bootLoadingEverVisible = false;
                window.__emptyStateEverVisible = false;
                window.__pendingMeta = [];
                window.__pendingProjects = [];
                window.__bootFetchLog = [];
                window.__projectsError503 = {json.dumps(projects_error_503)};
                window.__releaseMeta = () => {{
                    const list = window.__pendingMeta.splice(0);
                    list.forEach((fn) => fn());
                    return list.length;
                }};
                window.__releaseProjects = () => {{
                    const list = window.__pendingProjects.splice(0);
                    list.forEach((fn) => fn());
                    return list.length;
                }};
                const checkStates = () => {{
                    const bootEl = document.querySelector('#boot-loading-state');
                    if (bootEl && !bootEl.classList.contains('hidden')) {{
                        window.__bootLoadingEverVisible = true;
                    }}
                    const emptyEl = document.querySelector('#empty-state');
                    if (emptyEl && !emptyEl.classList.contains('hidden')) {{
                        window.__emptyStateEverVisible = true;
                    }}
                }};
                const obs = new MutationObserver(checkStates);
                if (document.documentElement) {{
                    obs.observe(document.documentElement, {{ subtree: true, childList: true, attributes: true, attributeFilter: ['class', 'hidden', 'style'] }});
                }}
                document.addEventListener('DOMContentLoaded', checkStates, {{ once: true }});
                const origFetch = window.fetch.bind(window);
                window.fetch = (input, init) => {{
                    const url = typeof input === 'string' ? input : (input && input.url) || '';
                    const parsed = new URL(url, location.origin);
                    const method = (init && init.method) || 'GET';
                    if (method === 'GET') {{
                        window.__bootFetchLog.push(parsed.pathname + parsed.search);
                    }}
                    if ({json.dumps(delay_meta)} && parsed.pathname === '/api/meta' && method === 'GET') {{
                        return new Promise((resolve, reject) => {{
                            window.__pendingMeta.push(() => origFetch(input, init).then(resolve, reject));
                        }});
                    }}
                    if (window.__projectsError503 && parsed.pathname === '/api/projects' && method === 'GET') {{
                        return Promise.resolve(new Response(
                            JSON.stringify({{ detail: 'Upstream 503 during revalidation' }}),
                            {{ status: 503, statusText: 'Service Unavailable', headers: {{ 'Content-Type': 'application/json' }} }}
                        ));
                    }}
                    if ({json.dumps(delay_projects)} && parsed.pathname === '/api/projects' && method === 'GET') {{
                        return new Promise((resolve, reject) => {{
                            window.__pendingProjects.push(() => origFetch(input, init).then(resolve, reject));
                        }});
                    }}
                    return origFetch(input, init);
                }};
            }})();"""
            res = await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": source})
            return res["identifier"]

        # Create two projects + a worker + initial transcript on Project A.
        proj_a = self.new_project("SWR Alpha")
        pid_a = proj_a["project"]["id"]
        cid_a = proj_a["coordinator"]["id"]
        wid_a = self.api(f"/api/projects/{pid_a}/threads", "POST", {
            "title": "Cache worker",
            "workspace_mode": "shared",
            "auto_start": False,
        })["thread"]["id"]
        proj_b = self.new_project("SWR Survivor")
        pid_b = proj_b["project"]["id"]
        cid_b = proj_b["coordinator"]["id"]

        async with self.websocket() as observer:
            self.set_reply("Initial reply on device 1")
            self.api(f"/api/threads/{cid_a}/messages", "POST", {"content": "Initial message on device 1"})
            await self.event(observer, "message.done", lambda data: data["thread_id"] == cid_a)

        # Open Device 1 and wait for warm snapshot + thread message cache to persist.
        await self.open(width, height, mobile=mobile, thread=cid_a)
        await self.wait(
            "q('#coordinator-pane #message-list')?.textContent.includes('Initial reply on device 1') && "
            "Boolean(localStorage.getItem('terrace_boot_snapshot_v1')) && "
            f"Boolean(localStorage.getItem('terrace_cache_{cid_a}'))"
        )
        saved_snap = await self.cdp.eval_js("JSON.parse(localStorage.getItem('terrace_boot_snapshot_v1'))")
        self.assertEqual(saved_snap["version"], 1)
        self.assertEqual(saved_snap["activeProjectId"], pid_a)
        self.assertEqual(saved_snap["activeThreadId"], cid_a)
        for thread in saved_snap["threads"]:
            self.assertNotIn("is_running", thread)
            self.assertNotIn("pending_request", thread)
            self.assertNotIn("queue", thread)

        # 1. Instant warm refresh while BOTH /api/meta AND /api/projects are delayed.
        # Assert instant cached paint, parallel summary fetch, and composer draft/focus survival.
        script_id = await install_swr_probe(delay_meta=True, delay_projects=True)
        try:
            await self.cdp.send("Page.navigate", {"url": "about:blank"})
            await self.wait("location.href === 'about:blank'")
            await self.cdp.send("Page.navigate", {"url": f"{self.browser_base}/#thread/{cid_a}"})
            await self.wait(
                "window.__pendingMeta?.length === 1 && "
                "window.__pendingProjects?.length === 1 && "
                "q('#project-switcher-name')?.textContent === 'SWR Alpha' && "
                "q('#coordinator-pane #message-list')?.textContent.includes('Initial reply on device 1')"
            )
            warm_check = await self.cdp.eval_js(f"""(() => ({{
                bootHidden: document.querySelector('#boot-loading-state')?.classList.contains('hidden'),
                emptyHidden: document.querySelector('#empty-state')?.classList.contains('hidden'),
                emptyEverVisible: window.__emptyStateEverVisible,
                sidebarHasWorker: document.querySelector('#worker-list')?.textContent.includes('Cache worker'),
                parallelSummaryFired: window.__bootFetchLog.includes('/api/projects/{pid_a}?summary=1'),
                parallelMetaFired: window.__bootFetchLog.includes('/api/meta'),
                parallelProjectsFired: window.__bootFetchLog.includes('/api/projects'),
            }}))()""")
            self.assertEqual(warm_check, {
                "bootHidden": True,
                "emptyHidden": True,
                "emptyEverVisible": False,
                "sidebarHasWorker": True,
                "parallelSummaryFired": True,
                "parallelMetaFired": True,
                "parallelProjectsFired": True,
            })

            # Start typing in the composer BEFORE background revalidation completes;
            # revalidation must preserve both draft text and active focus.
            await self.fill("#coordinator-pane #composer-input", "Draft while revalidating")
            await self.cdp.eval_js("window.__releaseMeta(); window.__releaseProjects();")
            await self.wait("q('#conn-dot.ok')")
            # Give revalidation microtasks/fetch a beat to finish applying live thread data.
            await self.wait(
                "val('#coordinator-pane #composer-input') === 'Draft while revalidating' && "
                "document.activeElement === document.querySelector('#coordinator-pane #composer-input')"
            )
            await self.assert_swipe_layout(width, height)
            # Clear the draft before next scenario.
            await self.fill("#coordinator-pane #composer-input", "")
        finally:
            await self.cdp.send("Page.removeScriptToEvaluateOnNewDocument", {"identifier": script_id})

        # 1b. URL deep-link precedence (?project=B while snapshot holds A):
        # MUST NOT flash cached Project A; shows #boot-loading-state and fetches ?summary=1 for B in parallel.
        script_id = await install_swr_probe(delay_meta=True, delay_projects=True)
        try:
            await self.cdp.send("Page.navigate", {"url": "about:blank"})
            await self.wait("location.href === 'about:blank'")
            await self.cdp.send("Page.navigate", {"url": f"{self.browser_base}/?project={pid_b}"})
            await self.wait(
                "window.__pendingMeta?.length === 1 && "
                "window.__pendingProjects?.length === 1 && "
                "q('#boot-loading-state')?.checkVisibility() && "
                "!q('#empty-state')?.checkVisibility()"
            )
            deeplink_check = await self.cdp.eval_js(f"""(() => ({{
                switcher: document.querySelector('#project-switcher-name')?.textContent,
                msgText: document.querySelector('#coordinator-pane #message-list')?.textContent || '',
                parallelTargetSummary: window.__bootFetchLog.includes('/api/projects/{pid_b}?summary=1'),
                didNotFetchStaleSummary: !window.__bootFetchLog.includes('/api/projects/{pid_a}?summary=1'),
            }}))()""")
            self.assertEqual(deeplink_check["switcher"], "Loading…", deeplink_check)
            self.assertNotIn("Initial reply on device 1", deeplink_check["msgText"], deeplink_check)
            self.assertTrue(deeplink_check["parallelTargetSummary"], deeplink_check)
            self.assertTrue(deeplink_check["didNotFetchStaleSummary"], deeplink_check)
            await self.cdp.eval_js("window.__releaseMeta(); window.__releaseProjects();")
            await self.wait(
                f"q('#project-switcher-name')?.textContent === 'SWR Survivor' && "
                f"location.hash === '#thread/{cid_b}'"
            )
        finally:
            await self.cdp.send("Page.removeScriptToEvaluateOnNewDocument", {"identifier": script_id})

        # Return Device 1 cleanly to Project A so localStorage snapshot points to A again.
        await self.open(width, height, mobile=mobile, thread=cid_a)
        await self.wait(
            f"q('#project-switcher-name')?.textContent === 'SWR Alpha' && "
            f"JSON.parse(localStorage.getItem('terrace_boot_snapshot_v1') || '{{}}').activeProjectId === {json.dumps(pid_a)}"
        )

        # 1c. Revalidation failure (503) while hydrated from warm cache surfaces toast + stale conn-dot,
        # then auto-resyncs cleanly when connectivity recovers ('online' event).
        script_id = await install_swr_probe(delay_meta=False, delay_projects=False, projects_error_503=True)
        try:
            await self.cdp.send("Page.navigate", {"url": "about:blank"})
            await self.wait("location.href === 'about:blank'")
            await self.cdp.send("Page.navigate", {"url": f"{self.browser_base}/#thread/{cid_a}"})
            await self.wait(
                "q('#project-switcher-name')?.textContent === 'SWR Alpha' && "
                "q('#conn-dot.err[data-stale=\"true\"]') && "
                "q('#toast-container')?.textContent.includes('Upstream 503 during revalidation')"
            )
            await self.cdp.eval_js("window.__projectsError503 = false; window.dispatchEvent(new Event('online'));")
            await self.wait("q('#conn-dot.ok') && !q('#conn-dot')?.dataset.stale")
        finally:
            await self.cdp.send("Page.removeScriptToEvaluateOnNewDocument", {"identifier": script_id})

        # 2. Multi-device convergence with stale poisoned snapshot + streaming message:
        # Take Device 1 offline (about:blank), mutate server from Device 2 (new reply + resolve worker),
        # inject stale is_running:true / pending_request / status:"streaming" into localStorage, and reload.
        await self.cdp.send("Page.navigate", {"url": "about:blank"})
        await self.wait("location.href === 'about:blank'")

        async with self.websocket() as observer:
            self.set_reply("Fresh reply from device 2")
            self.api(f"/api/threads/{cid_a}/messages", "POST", {"content": "Follow-up from device 2"})
            await self.event(observer, "message.done", lambda data: data["thread_id"] == cid_a)
        self.api(f"/api/threads/{wid_a}", "PATCH", {"status": "resolved"})

        poison_js = f"""
            try {{
                const rawSnap = JSON.parse(localStorage.getItem('terrace_boot_snapshot_v1') || 'null');
                if (rawSnap && Array.isArray(rawSnap.threads)) {{
                    rawSnap.projects = (rawSnap.projects || []).map((p) => ({{ ...p, running_count: 2, needs_input_count: 1 }}));
                    rawSnap.threads = rawSnap.threads.map((t) => ({{
                        ...t,
                        status: t.role === 'worker' ? 'waiting_user' : 'running',
                        is_running: true,
                        pending_request: {{
                            id: 'req_stale_3h',
                            owner: 'user',
                            status: 'pending',
                            kind: 'authorization',
                            question: 'Stale 3h old approval?',
                        }},
                    }}));
                    localStorage.setItem('terrace_boot_snapshot_v1', JSON.stringify(rawSnap));
                }}
                const rawCache = JSON.parse(localStorage.getItem('terrace_cache_{cid_a}') || 'null');
                if (rawCache && Array.isArray(rawCache.messages)) {{
                    rawCache.messages.push({{
                        id: 'msg_stale_stream',
                        role: 'assistant',
                        content: 'Stale half-streamed output',
                        status: 'streaming',
                        created_at: '2026-11-29T01:00:00Z',
                    }});
                    localStorage.setItem('terrace_cache_{cid_a}', JSON.stringify(rawCache));
                }}
            }} catch {{}}
        """
        script_id = await install_swr_probe(delay_meta=True, delay_projects=True, poison_js=poison_js)
        try:
            await self.cdp.send("Page.navigate", {"url": f"{self.browser_base}/#thread/{cid_a}"})
            await self.wait(
                "window.__pendingMeta?.length === 1 && "
                "window.__pendingProjects?.length === 1 && "
                "q('#coordinator-pane #message-list')?.textContent.includes('Initial reply on device 1')"
            )
            stale_guard = await self.cdp.eval_js("""(() => ({
                bootHidden: document.querySelector('#boot-loading-state')?.classList.contains('hidden'),
                emptyHidden: document.querySelector('#empty-state')?.classList.contains('hidden'),
                composerRunning: document.querySelector('#coordinator-pane #composer-box')?.classList.contains('is-running'),
                stopHidden: document.querySelector('#coordinator-pane #btn-stop')?.classList.contains('hidden'),
                streamingCount: document.querySelectorAll('.msg-wrap.is-streaming, .activity-fold.is-live').length,
                hasStaleStreamText: document.body.textContent.includes('Stale half-streamed output'),
                attentionHidden: document.querySelector('#coordinator-pane #attention-banner')?.classList.contains('hidden'),
                hasStaleApprovalText: document.body.textContent.includes('Stale 3h old approval?'),
                attentionGroupHidden: document.querySelector('#attention-group')?.classList.contains('hidden'),
                switcherRunningHidden: document.querySelector('#project-switcher-status')?.classList.contains('hidden'),
            }))()""")
            self.assertEqual(stale_guard, {
                "bootHidden": True,
                "emptyHidden": True,
                "composerRunning": False,
                "stopHidden": True,
                "streamingCount": 0,
                "hasStaleStreamText": False,
                "attentionHidden": True,
                "hasStaleApprovalText": False,
                "attentionGroupHidden": True,
                "switcherRunningHidden": True,
            })

            # Release revalidation -> new assistant reply from device 2 + resolved worker converge cleanly.
            await self.cdp.eval_js("window.__releaseMeta(); window.__releaseProjects();")
            await self.wait(
                "q('#coordinator-pane #message-list')?.textContent.includes('Fresh reply from device 2') && "
                "q('#resolved-list')?.textContent.includes('Cache worker') && "
                "!q('#worker-list')?.textContent.includes('Cache worker')"
            )
            await self.assert_swipe_layout(width, height)
        finally:
            await self.cdp.send("Page.removeScriptToEvaluateOnNewDocument", {"identifier": script_id})

        # 3. Multi-device convergence when cached project was DELETED on another device:
        # First switch cleanly to surviving project B, then when B is also deleted converge to #empty-state.
        await self.cdp.send("Page.navigate", {"url": "about:blank"})
        await self.wait("location.href === 'about:blank'")
        self.api(f"/api/projects/{pid_a}", "DELETE")
        self.expected_errors[(404, f"/api/projects/{pid_a}")] += 1

        script_id = await install_swr_probe(delay_meta=True, delay_projects=True)
        try:
            await self.cdp.send("Page.navigate", {"url": self.browser_base + "/"})
            await self.wait(
                "window.__pendingMeta?.length === 1 && "
                "window.__pendingProjects?.length === 1 && "
                "q('#project-switcher-name')?.textContent === 'SWR Alpha'"
            )
            await self.cdp.eval_js("window.__releaseMeta(); window.__releaseProjects();")
            await self.wait(
                f"q('#project-switcher-name')?.textContent === 'SWR Survivor' && "
                f"location.hash === '#thread/{cid_b}' && "
                f"!q('#boot-loading-state')?.checkVisibility() && "
                f"!q('#empty-state')?.checkVisibility() && "
                f"JSON.parse(localStorage.getItem('terrace_boot_snapshot_v1') || '{{}}').activeProjectId === {json.dumps(pid_b)}"
            )
            # Keep this document alive until its speculative summary has completed.
            await self.wait(f"performance.getEntriesByName(location.origin + '/api/projects/{pid_a}?summary=1').length")
            await self.assert_swipe_layout(width, height)
        finally:
            await self.cdp.send("Page.removeScriptToEvaluateOnNewDocument", {"identifier": script_id})

        # Delete the last surviving project B on another device -> reload converges cleanly to #empty-state.
        await self.cdp.send("Page.navigate", {"url": "about:blank"})
        await self.wait("location.href === 'about:blank'")
        self.api(f"/api/projects/{pid_b}", "DELETE")
        self.expected_errors[(404, f"/api/projects/{pid_b}")] += 1

        script_id = await install_swr_probe(delay_meta=False, delay_projects=False)
        try:
            await self.cdp.send("Page.navigate", {"url": self.browser_base + "/"})
            await self.wait(
                "!q('#boot-loading-state')?.checkVisibility() && "
                "q('#empty-state')?.checkVisibility() && "
                "q('#project-switcher-name')?.textContent === 'No projects yet' && "
                "localStorage.getItem('terrace_boot_snapshot_v1') === null"
            )
            # Keep this document alive until its speculative summary has completed.
            await self.wait(f"performance.getEntriesByName(location.origin + '/api/projects/{pid_b}?summary=1').length")
            await self.assert_swipe_layout(width, height)
        finally:
            await self.cdp.send("Page.removeScriptToEvaluateOnNewDocument", {"identifier": script_id})

        # 4. Cold boot (empty localStorage) parallelizes /api/meta + /api/projects while showing #boot-loading-state.
        await self.cdp.eval_js("localStorage.clear()")
        script_id = await install_swr_probe(delay_meta=True, delay_projects=True)
        try:
            await self.cdp.send("Page.navigate", {"url": "about:blank"})
            await self.wait("location.href === 'about:blank'")
            await self.cdp.send("Page.navigate", {"url": self.browser_base + "/"})
            await self.wait(
                "window.__pendingMeta?.length === 1 && "
                "window.__pendingProjects?.length === 1 && "
                "q('#boot-loading-state')?.checkVisibility() && "
                "!q('#empty-state')?.checkVisibility() && "
                "window.__emptyStateEverVisible === false"
            )
            await self.cdp.eval_js("window.__releaseMeta(); window.__releaseProjects();")
            await self.wait(
                "!q('#boot-loading-state')?.checkVisibility() && "
                "q('#empty-state')?.checkVisibility()"
            )
        finally:
            await self.cdp.send("Page.removeScriptToEvaluateOnNewDocument", {"identifier": script_id})

    async def test_desktop_swr_incremental_append_and_smooth_scroll(self):
        await self.verify_swr_incremental_append_and_smooth_scroll(1440, 900)

    async def test_mobile_swr_incremental_append_and_smooth_scroll(self):
        await self.verify_swr_incremental_append_and_smooth_scroll(390, 844, mobile=True)

    async def verify_swr_incremental_append_and_smooth_scroll(self, width, height, *, mobile=False):
        async def install_swr_gate() -> str:
            source = """(() => {
                window.__pendingMeta = [];
                window.__pendingProjects = [];
                window.__releaseAll = () => {
                    for (const fn of window.__pendingMeta.splice(0)) fn();
                    for (const fn of window.__pendingProjects.splice(0)) fn();
                };
                const origFetch = window.fetch.bind(window);
                window.fetch = (input, init) => {
                    const url = typeof input === 'string' ? input : (input && input.url) || '';
                    const parsed = new URL(url, location.origin);
                    const method = (init && init.method) || 'GET';
                    if (parsed.pathname === '/api/meta' && method === 'GET') {
                        return new Promise((resolve, reject) => {
                            window.__pendingMeta.push(() => origFetch(input, init).then(resolve, reject));
                        });
                    }
                    if (parsed.pathname === '/api/projects' && method === 'GET') {
                        return new Promise((resolve, reject) => {
                            window.__pendingProjects.push(() => origFetch(input, init).then(resolve, reject));
                        });
                    }
                    return origFetch(input, init);
                };
            })();"""
            res = await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": source})
            return res["identifier"]

        proj = self.new_project("SWR Smooth Append")
        cid = proj["coordinator"]["id"]
        base_time = datetime.now(timezone.utc) - timedelta(minutes=5)
        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            db.executemany(
                "INSERT INTO messages(id, thread_id, role, content, status, created_at) VALUES (?, ?, ?, ?, 'done', ?)",
                [
                    ("msg_swr_1", cid, "user", "\n\n".join(f"Cached history prompt {i}." for i in range(14)),
                     (base_time + timedelta(seconds=1)).isoformat().replace("+00:00", "Z")),
                    ("msg_swr_2", cid, "assistant", "\n\n".join(f"Cached history reply {i}." for i in range(14)),
                     (base_time + timedelta(seconds=2)).isoformat().replace("+00:00", "Z")),
                ],
            )
        self.api(f"/api/threads/{cid}/read", "POST", {"message_id": "msg_swr_2"})

        # Warm the boot snapshot + thread cache and confirm we start at the bottom.
        await self.open(width, height, mobile=mobile, thread=cid)
        await self.wait(
            "q('[data-msg-id=msg_swr_2]') && "
            "Boolean(localStorage.getItem('terrace_boot_snapshot_v1')) && "
            f"Boolean(localStorage.getItem('terrace_cache_{cid}')) && "
            "q('#messages-container').scrollHeight - q('#messages-container').clientHeight - q('#messages-container').scrollTop <= 1"
        )

        # 1. SWR revalidation with 2 new trailing messages (< 3 unread -> smooth scroll to bottom, zero DOM wipe).
        await self.cdp.send("Page.navigate", {"url": "about:blank"})
        await self.wait("location.href === 'about:blank'")
        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            db.executemany(
                "INSERT INTO messages(id, thread_id, role, content, status, created_at) VALUES (?, ?, ?, ?, 'done', ?)",
                [
                    ("msg_swr_3", cid, "user", "\n\n".join(f"SWR arrival user {i}." for i in range(12)),
                     (base_time + timedelta(seconds=10)).isoformat().replace("+00:00", "Z")),
                    ("msg_swr_4", cid, "assistant", "\n\n".join(f"SWR arrival reply {i}." for i in range(12)),
                     (base_time + timedelta(seconds=11)).isoformat().replace("+00:00", "Z")),
                ],
            )

        script_id = await install_swr_gate()
        try:
            await self.cdp.send("Page.navigate", {"url": f"{self.browser_base}/#thread/{cid}"})
            await self.wait(
                "window.__pendingMeta?.length === 1 && window.__pendingProjects?.length === 1 && "
                "q('[data-msg-id=msg_swr_1]') && q('[data-msg-id=msg_swr_2]')"
            )
            await self.cdp.eval_js("""(() => {
                const box = document.querySelector('#messages-container');
                const btn = document.querySelector('#btn-scroll-bottom');
                for (const row of document.querySelectorAll('#coordinator-pane #message-list > .msg-wrap')) {
                    row.__persistedNode = true;
                }
                window.__smoothScrollCalls = [];
                window.__jumpBtnFlashed = false;
                const origScrollTo = box.scrollTo.bind(box);
                box.scrollTo = (...args) => {
                    window.__smoothScrollCalls.push(args[0]);
                    return origScrollTo(...args);
                };
                window.__jumpObserver = new MutationObserver(() => {
                    if (!btn.classList.contains('hidden')) window.__jumpBtnFlashed = true;
                });
                window.__jumpObserver.observe(btn, { attributes: true, attributeFilter: ['class'] });
            })()""")

            await self.cdp.eval_js("window.__releaseAll()")
            await self.wait(
                "q('#conn-dot.ok') && q('[data-msg-id=msg_swr_3]') && q('[data-msg-id=msg_swr_4]') && "
                "q('#messages-container').scrollHeight - q('#messages-container').clientHeight - q('#messages-container').scrollTop <= 1"
            )
            swr_bottom = await self.cdp.eval_js("""(() => {
                window.__jumpObserver?.disconnect();
                const box = document.querySelector('#messages-container');
                return {
                    m1Persisted: document.querySelector('[data-msg-id=msg_swr_1]')?.__persistedNode === true,
                    m2Persisted: document.querySelector('[data-msg-id=msg_swr_2]')?.__persistedNode === true,
                    smoothUsed: window.__smoothScrollCalls.some((c) => c && c.behavior === 'smooth'),
                    jumpBtnFlashed: window.__jumpBtnFlashed,
                    dividerShown: Boolean(document.querySelector('.unread-divider')),
                    gap: box.scrollHeight - box.clientHeight - box.scrollTop,
                };
            })()""")
            self.assertEqual(swr_bottom["m1Persisted"], True, swr_bottom)
            self.assertEqual(swr_bottom["m2Persisted"], True, swr_bottom)
            self.assertEqual(swr_bottom["smoothUsed"], True, swr_bottom)
            self.assertEqual(swr_bottom["jumpBtnFlashed"], False, swr_bottom)
            self.assertEqual(swr_bottom["dividerShown"], False, swr_bottom)
            self.assertLessEqual(swr_bottom["gap"], 1, swr_bottom)

            # Wait for updated thread cache + read watermark to settle at msg_swr_4.
            await self.wait(f"JSON.parse(localStorage.getItem('terrace_cache_{cid}') || '{{}}').messages?.some((m) => m.id === 'msg_swr_4')")
            self.api(f"/api/threads/{cid}/read", "POST", {"message_id": "msg_swr_4"})

            # 2. SWR revalidation with 4 unread trailing messages (>= 3 visible -> unread divider appended
            #    cleanly below preserved nodes, smooth scroll lands at unread divider!).
            await self.cdp.send("Page.navigate", {"url": "about:blank"})
            await self.wait("location.href === 'about:blank'")
            with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
                db.executemany(
                    "INSERT INTO messages(id, thread_id, role, content, status, created_at) VALUES (?, ?, 'assistant', ?, 'done', ?)",
                    [
                        (f"msg_swr_unread_{k}", cid, "\n\n".join(f"Unread batch {k} paragraph {p}." for p in range(12)),
                         (base_time + timedelta(seconds=20 + k)).isoformat().replace("+00:00", "Z"))
                        for k in range(1, 5)
                    ],
                )

            await self.cdp.send("Page.navigate", {"url": f"{self.browser_base}/#thread/{cid}"})
            await self.wait(
                "window.__pendingMeta?.length === 1 && window.__pendingProjects?.length === 1 && "
                "q('[data-msg-id=msg_swr_4]')"
            )
            await self.cdp.eval_js("""(() => {
                const box = document.querySelector('#messages-container');
                for (const row of document.querySelectorAll('#coordinator-pane #message-list > .msg-wrap')) {
                    row.__persistedNode = true;
                }
                window.__smoothScrollCalls = [];
                const origScrollTo = box.scrollTo.bind(box);
                box.scrollTo = (...args) => {
                    window.__smoothScrollCalls.push(args[0]);
                    return origScrollTo(...args);
                };
            })()""")

            await self.cdp.eval_js("window.__releaseAll()")
            await self.wait(
                "q('#conn-dot.ok') && q('.unread-divider')?.dataset.beforeMessage === 'msg_swr_unread_1' && "
                "q('[data-msg-id=msg_swr_unread_4]') && "
                "Math.abs(q('.unread-divider').getBoundingClientRect().top - q('#messages-container').getBoundingClientRect().top - 24) <= 3"
            )
            swr_divider = await self.cdp.eval_js("""(() => ({
                allFourCachedPersisted: ['msg_swr_1', 'msg_swr_2', 'msg_swr_3', 'msg_swr_4'].every(
                    (id) => document.querySelector(`[data-msg-id="${id}"]`)?.__persistedNode === true
                ),
                smoothUsed: window.__smoothScrollCalls.some((c) => c && c.behavior === 'smooth'),
                dividerBefore: document.querySelector('.unread-divider')?.dataset.beforeMessage,
                jumpBtnVisible: document.querySelector('#btn-scroll-bottom').checkVisibility(),
            }))()""")
            self.assertEqual(swr_divider, {
                "allFourCachedPersisted": True,
                "smoothUsed": True,
                "dividerBefore": "msg_swr_unread_1",
                "jumpBtnVisible": True,
            })
            await self.assert_swipe_layout(width, height)
        finally:
            await self.cdp.send("Page.removeScriptToEvaluateOnNewDocument", {"identifier": script_id})

    async def notes_capture(self, name):
        capture_dir = os.environ.get("TERRACE_CAPTURE_NOTES_DIR")
        if not capture_dir:
            return
        out = Path(capture_dir)
        out.mkdir(parents=True, exist_ok=True)
        await self.cdp.eval_js("new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)))")
        data = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
        (out / f"{name}.png").write_bytes(base64.b64decode(data["data"]))

    async def test_project_notes_side_by_side_autosave_conflict_and_delete(self):
        created = self.new_project("Notebook")
        project_id = created["project"]["id"]
        notes_api = f"/api/projects/{project_id}/notes"

        async def eventually(check, message):
            for _ in range(100):
                if result := await asyncio.to_thread(check):
                    return result
                await asyncio.sleep(0.1)
            self.fail(message)

        def col(slug, inner=""):
            return f'.note-col[data-note-slug="{slug}"] {inner}'.strip()

        def server_content(slug):
            return self.api(f"{notes_api}/{slug}")["note"]["content"]

        await self.open(2560, 1440, thread=created["coordinator"]["id"])
        await self.click("#btn-toggle-notes")
        await self.visible("#notes-pane #notes-list")
        await self.wait("q('#notes-list').textContent.includes('No notes yet') && document.activeElement === q('#notes-new')")
        self.assertEqual(await self.cdp.eval_js(
            "document.querySelector('#btn-toggle-notes').getAttribute('aria-pressed')"), "true")

        # Create two notes. The placeholder heading is selected, so typing replaces it.
        await self.click("#notes-new")
        await self.wait(f"document.activeElement === q('{col('untitled', '.cm-content')}')")
        await self.type_text("Alpha plan")
        await self.cdp.eval_js(f"document.querySelector('{col('untitled', '.note-live')}').noteLive.select(1e9)")
        await self.type_text("Inline $x^2$ math.\n\n```go\nfmt.Println(1)\n```\n")
        self.assertEqual(await self.cdp.eval_js(f"document.querySelector('{col('untitled')}').dataset.saveState"), "dirty")
        await self.wait(f"q('{col('untitled')}').dataset.saveState === 'saved'")
        await eventually(lambda: server_content("untitled").startswith("# Alpha plan\n"), "first note was not autosaved")
        await self.wait(f"q('{col('untitled', '.note-col-title')}').textContent === 'Alpha plan'")

        # With a note open the list hides to a rail by default; the rail still creates notes.
        await self.wait("q('#notes-layout').classList.contains('is-list-collapsed') && !q('#notes-list').checkVisibility()")
        await self.click("#notes-rail-new")
        await self.wait(f"document.activeElement === q('{col('untitled-2', '.cm-content')}')")
        await self.type_text("Beta log")
        await self.wait(f"q('{col('untitled-2')}').dataset.saveState === 'saved'")
        await eventually(lambda: server_content("untitled-2").startswith("# Beta log"), "second note was not autosaved")

        layout = await self.cdp.eval_js("""(() => {
            const cols = [...document.querySelectorAll('#notes-columns .note-col')].map(el => el.getBoundingClientRect());
            return { n: cols.length, sameRow: Math.abs(cols[0].top - cols[1].top) < 1,
                     sideBySide: cols[1].left >= cols[0].right, minWidth: Math.min(...cols.map(r => r.width)) };
        })()""")
        self.assertEqual({k: layout[k] for k in ("n", "sameRow", "sideBySide")}, {"n": 2, "sameRow": True, "sideBySide": True})
        self.assertGreaterEqual(layout["minWidth"], 280)
        await self.wait("[...q('#notes-list').querySelectorAll('.note-list-title')].map(n => n.textContent).join('|') === 'Beta log|Alpha plan'")

        # Away from the caret the live editor renders headings, KaTeX math and code blocks in place.
        await self.cdp.eval_js("document.activeElement.blur()")
        await self.wait(f"q('{col('untitled', '.cm-md-h1')}')?.textContent === 'Alpha plan' && "
                        f"q('{col('untitled', '.cm-md-math-inline .katex')}') && q('{col('untitled', '.cm-md-codeblock')}')")

        # Drag the divider to widen the first column.
        point = await self.cdp.eval_js("""(() => {
            const r = document.querySelector('#notes-columns .note-resizer:not(.is-offscreen)').getBoundingClientRect();
            return { x: r.left + r.width / 2, y: r.top + r.height / 2 };
        })()""")
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mousePressed", "button": "left", "clickCount": 1, **point})
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "button": "left", "x": point["x"] + 120, "y": point["y"]})
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseReleased", "button": "left", "clickCount": 1, "x": point["x"] + 120, "y": point["y"]})
        weights = await self.cdp.eval_js(
            "[...document.querySelectorAll('#notes-columns .note-col')].map(el => Number(el.style.flexGrow))")
        self.assertGreater(weights[0], weights[1])

        # A third note written elsewhere opens from the list beside the other two.
        self.api(notes_api, "POST", {"slug": "reading-list", "content": "# 阅读清单\n\n- Titans\n- Gated DeltaNet\n"})
        await self.click("#notes-list-expand")
        await self.click('#notes-list [data-note-slug="reading-list"]')
        await self.wait(f"q('{col('reading-list', '.note-live')}')?.noteLive.getText().includes('Gated DeltaNet') && "
                        "document.querySelectorAll('#notes-columns .note-col').length === 3")
        await self.wait(f"q('{col('reading-list', '.cm-md-bullet')}')")
        three = await self.cdp.eval_js("""[...document.querySelectorAll('#notes-columns .note-col')].map(el => {
            const r = el.getBoundingClientRect(); return [Math.round(r.top), Math.round(r.width)]; })""")
        self.assertEqual(len({top for top, _ in three}), 1)
        self.assertTrue(all(width >= 280 for _, width in three), three)
        await self.click(col("reading-list", ".note-close-btn"))
        await self.wait(f"!q('{col('reading-list')}') && document.querySelectorAll('#notes-columns .note-col').length === 2")
        await self.click('#notes-list [data-note-slug="reading-list"]')
        await self.wait(f"q('{col('reading-list', '.cm-content')}')")

        # Reload: the pane, content, open columns, modes and widths come back.
        await self.cdp.reload()
        await self.wait("q('#conn-dot.ok') && !q('#app').dataset.projectLoad")
        await self.wait(f"q('#notes-pane').checkVisibility() && q('{col('untitled', '.cm-md-h1')}')?.textContent.includes('Alpha plan') && "
                        f"q('{col('untitled-2', '.note-live')}')?.noteLive.getText().startsWith('# Beta log')")
        restored = await self.cdp.eval_js(
            "[...document.querySelectorAll('#notes-columns .note-col')].map(el => [el.dataset.noteSlug, Number(el.style.flexGrow)])")
        self.assertEqual([slug for slug, _ in restored], ["untitled", "untitled-2", "reading-list"])
        self.assertAlmostEqual(restored[0][1], weights[0], places=2)

        # Another writer changes the note while this tab has unsaved edits: the autosave gets a 409.
        self.expected_errors[(409, f"{notes_api}/untitled-2")] += 2
        editor = col("untitled-2", ".cm-content")
        live = col("untitled-2", ".note-live")
        # The autosave is held until the other write lands, so the order never depends on timing.
        version = self.api(f"{notes_api}/untitled-2")["note"]["version"]
        await self.hold_note_saves("untitled-2")
        await self.focus(editor)
        await self.cdp.eval_js(f"document.querySelector('{live}').noteLive.select(1e9)")
        await self.type_text("\nlocal draft")
        await self.wait("window.__heldSaves.length === 1")
        self.api(f"{notes_api}/untitled-2", "PUT", {"content": "# Beta log\nexternal edit\n", "version": version})
        await self.release_note_saves()
        await self.wait(f"q('{col('untitled-2')}').dataset.saveState === 'conflict' && "
                        f"!q('{col('untitled-2', '.note-conflict')}').classList.contains('hidden')")
        self.assertIn("changed elsewhere", await self.cdp.eval_js(f"document.querySelector('{col('untitled-2', '.note-conflict')}').textContent"))
        await self.click(col("untitled-2", ".note-reload-btn"))
        await self.wait(f"q('{live}').noteLive.getText() === '# Beta log\\nexternal edit\\n' && q('{col('untitled-2')}').dataset.saveState === 'saved'")

        # A second conflict, resolved by overwriting.
        await self.focus(editor)
        await self.cdp.eval_js(f"document.querySelector('{live}').noteLive.select(1e9)")
        version = self.api(f"{notes_api}/untitled-2")["note"]["version"]
        await self.hold_note_saves("untitled-2")
        await self.type_text("mine wins\n")
        await self.wait("window.__heldSaves.length === 1")
        self.api(f"{notes_api}/untitled-2", "PUT", {"content": "# Beta log\ntheirs\n", "version": version})
        await self.release_note_saves()
        await self.wait(f"q('{col('untitled-2')}').dataset.saveState === 'conflict'")
        await self.click(col("untitled-2", ".note-overwrite-btn"))
        await self.wait(f"q('{col('untitled-2')}').dataset.saveState === 'saved'")
        self.assertEqual(server_content("untitled-2"), "# Beta log\nexternal edit\nmine wins\n")

        # A narrower pane shows one column with chips for the others.
        await self.cdp.set_viewport(1440, 900)
        await self.wait("q('#notes-switcher-tabs').checkVisibility() && !q('#notes-show-list').checkVisibility() && "
                        "[...document.querySelectorAll('#notes-columns .note-col')].filter(el => el.checkVisibility()).length === 1")
        await self.click('#notes-switcher-tabs [data-note-slug="untitled"]')
        await self.wait(f"q('{col('untitled')}').checkVisibility() && !q('{col('untitled-2')}').checkVisibility()")

        # Mobile: the notes replace the chat, one note at a time with an "All notes" list.
        await self.cdp.set_viewport(390, 844, mobile=True)
        await self.wait("q('#notes-pane').checkVisibility() && !q('#coordinator-pane').checkVisibility() && "
                        "q('#notes-switcher-tabs').checkVisibility() && "
                        "[...document.querySelectorAll('#notes-columns .note-col')].filter(el => el.checkVisibility()).length === 1")
        await self.click('#notes-switcher-tabs [data-note-slug="untitled-2"]', touch=True)
        await self.wait(f"q('{col('untitled-2')}').checkVisibility() && !q('{col('untitled')}').checkVisibility()")
        await self.click("#notes-show-list", touch=True)
        await self.wait("q('#notes-list').checkVisibility() && !q('#notes-columns').checkVisibility()")
        await self.click('#notes-list [data-note-slug="untitled"]', touch=True)
        await self.wait(f"q('{col('untitled')}').checkVisibility() && !q('#notes-list').checkVisibility()")
        await self.cdp.set_viewport(2560, 1440)
        await self.wait("[...document.querySelectorAll('#notes-columns .note-col')].filter(el => el.checkVisibility()).length === 3")

        # Renaming changes the file name and keeps the column open.
        await self.click(col("reading-list", ".note-rename-btn"))
        await self.wait(f"document.activeElement === q('{col('reading-list', '.note-rename-input')}')")
        await self.cdp.eval_js("document.activeElement.select()")
        await self.type_text("papers")
        await self.press("Enter", 13)
        await self.wait(f"q('{col('papers', '.note-col-title')}')?.checkVisibility() && !q('{col('reading-list')}')")
        self.assertTrue((self.data / "notes" / project_id / "papers.md").exists())
        self.assertFalse((self.data / "notes" / project_id / "reading-list.md").exists())

        # Delete closes the column and removes the file.
        await self.cdp.eval_js("window.confirm = () => true")
        await self.wait(f"q('{col('untitled', '.note-delete-btn')}')?.checkVisibility()")
        await self.click(col("untitled", ".note-delete-btn"))
        await self.wait(f"!q('{col('untitled')}') && !q('#notes-list [data-note-slug=\"untitled\"]')")
        self.assertEqual(sorted(n["slug"] for n in self.api(notes_api)["notes"]), ["papers", "untitled-2"])
        self.assertFalse((self.data / "notes" / project_id / "untitled.md").exists())
        self.assertTrue((self.data / "notes" / project_id / "untitled-2.md").exists())
        self.assertFalse(any(self.scan.joinpath("notebook").glob("*.md")))

    async def test_notes_list_collapses_to_a_rail_with_a_quick_switcher(self):
        created = self.new_project("Rail desk")
        pid, coord = created["project"]["id"], created["coordinator"]["id"]
        notes_api = f"/api/projects/{pid}/notes"
        for slug, body in [("plan", "# Plan\n\nship the rail\n"), ("log", "# Log\n\nday one\n"),
                           ("reading-list", "# 阅读清单\n\n- Titans\n")]:
            self.api(notes_api, "POST", {"slug": slug, "content": body})
        layout_key = f"terrace_notes_layout_{pid}"
        plan = '.note-col[data-note-slug="plan"] .cm-content'
        collapsed = ("q('#notes-layout').classList.contains('is-list-collapsed') && q('#notes-rail').checkVisibility() && "
                     "!q('#notes-list').checkVisibility() && !q('#notes-search').checkVisibility()")
        expanded = ("!q('#notes-layout').classList.contains('is-list-collapsed') && !q('#notes-rail').checkVisibility() && "
                    "q('#notes-list').checkVisibility()")

        def width(selector):
            return self.cdp.eval_js(f"Math.round(document.querySelector({json.dumps(selector)}).getBoundingClientRect().width)")

        async def stored():
            return json.loads(await self.cdp.eval_js(f"localStorage.getItem({json.dumps(layout_key)}) || 'null'"))

        async def last_key():
            return await self.cdp.eval_js("window.__keys.at(-1)")

        await self.open(2560, 1440, thread=coord)
        await self.click("#btn-toggle-notes")
        # No note open: the list shows in full.
        await self.wait(f"{expanded} && q('#notes-list [data-note-slug=\"plan\"]')")
        list_width, main_wide = await width("#notes-sidebar"), await width(".notes-main")
        self.assertEqual(list_width, 220)
        await self.notes_capture("notes-list-expanded-2560")

        # Opening a note hides the list to a slim rail, and the note columns take the width.
        await self.click('#notes-list [data-note-slug="plan"]')
        await self.wait(f"{collapsed} && document.activeElement === q('{plan}')")
        rail = await width("#notes-sidebar")
        self.assertTrue(36 <= rail <= 44, rail)
        self.assertEqual(await width(".notes-main"), main_wide + list_width - rail)
        self.assertNotIn("listCollapsed", await stored())
        self.assertEqual(await self.cdp.eval_js(
            "[...document.querySelector('#notes-rail').querySelectorAll('button')].map(b => b.id).join()"),
            "notes-list-expand,notes-rail-new,notes-rail-search")
        await self.notes_capture("notes-list-collapsed-2560")

        # The rail's search opens a quick switcher with type-ahead over titles.
        await self.click("#notes-rail-search")
        await self.wait("q('#notes-quick').checkVisibility() && document.activeElement === q('#notes-quick-input') && "
                        "q('#notes-quick-list').querySelectorAll('[role=option]').length === 3")
        await self.type_text("lo")
        await self.wait("[...q('#notes-quick-list').querySelectorAll('[role=option]')].map(o => o.dataset.noteSlug).join() === 'log' && "
                        "q('#notes-quick-opt-0').getAttribute('aria-selected') === 'true'")
        await self.notes_capture("notes-quick-switcher-2560")
        await self.press("Enter", 13)
        await self.wait("!q('#notes-quick').checkVisibility() && "
                        "document.activeElement === q('.note-col[data-note-slug=\"log\"] .cm-content')")
        # A Chinese title matches too, and a click opens it; Escape closes without opening anything.
        await self.click("#notes-rail-search")
        await self.wait("document.activeElement === q('#notes-quick-input')")
        await self.type_text("阅读")
        await self.wait("q('#notes-quick-list [data-note-slug=\"reading-list\"]')?.checkVisibility() && "
                        "q('#notes-quick-list').querySelectorAll('[role=option]').length === 1")
        await self.click('#notes-quick-list [data-note-slug="reading-list"]')
        await self.wait("!q('#notes-quick').checkVisibility() && q('.note-col[data-note-slug=\"reading-list\"] .cm-content')")
        await self.click("#notes-rail-search")
        await self.wait("document.activeElement === q('#notes-quick-input')")
        await self.press("ArrowDown", 40)
        await self.wait("q('#notes-quick-opt-1').getAttribute('aria-selected') === 'true'")
        await self.press("Escape", 27)
        await self.wait("!q('#notes-quick').checkVisibility() && document.activeElement === q('#notes-rail-search')")
        self.assertEqual(await self.cdp.eval_js("document.querySelectorAll('#notes-columns .note-col').length"), 3)

        # Ctrl/⌘\ toggles the list from inside a note and the caret stays put; Shift and Alt variants do not.
        await self.focus(plan)
        await self.cdp.eval_js("window.__keys = []; window.addEventListener('keydown', e => "
                               "window.__keys.push([e.key, e.ctrlKey, e.shiftKey, e.altKey, e.defaultPrevented]))")
        for modifiers in (10, 3):
            await self.press("\\", 220, modifiers)
            self.assertFalse((await last_key())[4], modifiers)
        self.assertTrue(await self.cdp.eval_js("document.querySelector('#notes-layout').classList.contains('is-list-collapsed')"))
        await self.press("\\", 220, 2)
        self.assertTrue((await last_key())[4])
        await self.wait(f"{expanded} && document.activeElement === q('{plan}')")
        self.assertIs((await stored())["listCollapsed"], False)

        # The explicit choice is kept per project across a reload, even with notes open.
        await self.cdp.reload()
        await self.wait("q('#conn-dot.ok') && !q('#app').dataset.projectLoad")
        await self.wait(f"q('#notes-pane').checkVisibility() && q('{plan}') && {expanded}")
        await self.click("#notes-list-collapse")
        await self.wait(f"{collapsed} && document.activeElement === q('#notes-list-expand')")
        self.assertIs((await stored())["listCollapsed"], True)
        await self.cdp.reload()
        await self.wait("q('#conn-dot.ok') && !q('#app').dataset.projectLoad")
        await self.wait(f"q('#notes-pane').checkVisibility() && q('{plan}') && {collapsed}")
        # Another project still follows the default.
        other = self.new_project("Open desk")
        self.api(f"/api/projects/{other['project']['id']}/notes", "POST", {"slug": "todo", "content": "# Todo\n"})
        await self.cdp.eval_js(f"location.hash = '#thread/{other['coordinator']['id']}'")
        await self.wait("!q('#btn-toggle-notes').disabled && q('#notes-pane').hidden")
        await self.click("#btn-toggle-notes")
        await self.wait(f"q('#notes-list [data-note-slug=\"todo\"]')?.checkVisibility() && {expanded}")
        await self.cdp.eval_js(f"location.hash = '#thread/{coord}'")
        await self.wait(f"q('{plan}')?.checkVisibility() && {collapsed}")

        # 1440 px: the narrower pane keeps the rail, and Ctrl/⌘\ brings the list back.
        await self.cdp.set_viewport(1440, 900)
        await self.wait(f"{collapsed} && !q('#notes-layout').classList.contains('is-compact')")
        await self.notes_capture("notes-list-collapsed-1440")
        await self.focus(plan)
        await self.press("\\", 220, 2)
        await self.wait(expanded)
        await self.notes_capture("notes-list-expanded-1440")

        # A phone switches between the list and one note, so there is no rail to show.
        await self.cdp.set_viewport(390, 844, mobile=True)
        await self.wait("q('#notes-layout').classList.contains('is-compact') && !q('#notes-rail').checkVisibility()")

    def live_note(self, slug):
        """JS expression for the live editor handle of an open note column."""
        return f"document.querySelector('.note-col[data-note-slug=\"{slug}\"] .note-live')?.noteLive"

    async def note_text(self, slug):
        return await self.cdp.eval_js(f"{self.live_note(slug)}.getText()")

    async def hold_note_saves(self, slug):
        """Holds this tab's save requests for one note until release_note_saves()."""
        await self.cdp.eval_js(f"""(() => {{
            window.__realFetch ??= window.fetch;
            window.__heldSaves = [];
            window.fetch = (url, opts) => opts?.method === 'PUT' && String(url).includes('/notes/{slug}')
                ? new Promise((resolve, reject) => window.__heldSaves.push(() => window.__realFetch(url, opts).then(resolve, reject)))
                : window.__realFetch(url, opts);
        }})()""")

    async def release_note_saves(self):
        await self.cdp.eval_js("window.fetch = window.__realFetch; window.__heldSaves.splice(0).forEach(send => send())")

    async def test_notes_live_editor_keeps_crlf_line_breaks(self):
        created = self.new_project("CRLF desk")
        pid, coord = created["project"]["id"], created["coordinator"]["id"]
        notes_api = f"/api/projects/{pid}/notes"
        crlf = lambda text: text.replace("\n", "\r\n")
        start = crlf("# Windows\n\n- one\n- two\n\nEnd\n")
        self.api(notes_api, "POST", {"slug": "win", "content": start})
        col = '.note-col[data-note-slug="win"]'
        live = self.live_note("win")
        source = f"{col} textarea.note-editor"

        def note():
            return self.api(f"{notes_api}/win")["note"]

        async def saved(expected, message):
            await self.wait(f"q('{col}').dataset.saveState === 'saved'")
            for _ in range(100):
                if note()["content"] == expected:
                    break
                await asyncio.sleep(0.1)
            content = note()["content"]
            self.assertEqual(content, expected, message)
            self.assertNotIn("\n", content.replace("\r\n", ""), f"{message}: a bare LF")

        await self.open(2560, 1440, thread=coord)
        await self.click("#btn-toggle-notes")
        await self.click('#notes-list [data-note-slug="win"]')
        await self.wait(f"document.activeElement === q('{col} .cm-content')")
        # The editor works on "\n" lines; opening changes nothing on disk.
        self.assertEqual(await self.note_text("win"), start.replace("\r\n", "\n"))
        version = note()["version"]

        # An external CRLF edit reloads into the editor as separate lines.
        reloaded = start + crlf("Added elsewhere\n")
        self.api(f"{notes_api}/win", "PUT", {"content": reloaded, "version": version})
        await self.wait(f"{live}.getText() === {json.dumps(reloaded.replace(chr(13), ''))} && q('{col}').dataset.saveState === 'saved'")
        self.assertEqual(await self.cdp.eval_js(f"{live}.view.state.doc.lines"), 8)

        # Enter on an empty item ends the list; the slash menu inserts code and a table.
        await self.cdp.eval_js(f"{live}.select({live}.getText().indexOf('- two') + 5)")
        await self.press("Enter", 13)
        await self.press("Enter", 13)
        await self.type_text("after list")
        await self.cdp.eval_js(f"{live}.select(1e9)")
        await self.type_text("/")
        await self.type_text("code")
        await self.wait(f"q('{col} .cm-md-slash')?.checkVisibility()")
        await self.press("Enter", 13)
        await self.type_text("x = 1")
        await self.cdp.eval_js(f"{live}.select(1e9)")
        await self.press("Enter", 13)
        await self.type_text("/")
        await self.type_text("table")
        await self.wait(f"q('{col} .cm-md-slash')?.checkVisibility()")
        await self.press("Enter", 13)
        await self.type_text("A")
        edited = crlf("# Windows\n\n- one\n- two\n\nafter list\n\nEnd\nAdded elsewhere\n```\nx = 1\n```\n"
                      "| A |  |\n| --- | --- |\n|  |  |")
        self.assertEqual(await self.note_text("win"), edited.replace("\r\n", "\n"))
        await saved(edited, "list exit and slash inserts")

        # A conflict on a CRLF note, resolved with Reload.
        self.expected_errors[(409, f"{notes_api}/win")] += 1
        version = note()["version"]
        await self.hold_note_saves("win")
        await self.type_text(" mine")
        await self.wait("window.__heldSaves.length === 1")
        theirs = crlf("# Windows\n\nTheirs\nsecond line\n")
        self.api(f"{notes_api}/win", "PUT", {"content": theirs, "version": version})
        await self.release_note_saves()
        await self.wait(f"q('{col}').dataset.saveState === 'conflict'")
        await self.click(f"{col} .note-reload-btn")
        await self.wait(f"{live}.getText() === {json.dumps(theirs.replace(chr(13), ''))} && q('{col}').dataset.saveState === 'saved'")
        await self.focus(f"{col} .cm-content")
        await self.cdp.eval_js(f"{live}.select(1e9)")
        await self.type_text("Z")
        await saved(theirs + "Z", "an edit after Reload")

        # Source shows "\n" lines with the caret at the same offset, keeps CRLF on save,
        # and a re-render leaves its value and caret alone.
        caret = len("# Windows\n\nTheirs")
        await self.cdp.eval_js(f"{live}.select({caret})")
        await self.click(f"{col} .note-source-btn")
        await self.wait(f"document.activeElement === q('{source}')")
        self.assertEqual(await self.cdp.eval_js(f"document.querySelector('{source}').value"),
                         (theirs + "Z").replace("\r\n", "\n"))
        self.assertEqual(await self.cdp.eval_js(f"document.querySelector('{source}').selectionStart"), caret)
        await self.type_text("!")
        await self.cdp.eval_js(f"document.querySelector('{source}').setSelectionRange(1e6, 1e6)")
        await self.type_text("\nfrom source")
        expected = crlf("# Windows\n\nTheirs!\nsecond line\nZ\nfrom source")
        await saved(expected, "typing in Source")
        await self.press("\\", 220, 2)
        await self.wait("!q('#notes-layout').classList.contains('is-list-collapsed')")
        self.assertEqual(await self.cdp.eval_js(
            f"(() => {{ const t = document.querySelector('{source}'); return [t.value, t.selectionStart, document.activeElement === t]; }})()"),
            [expected.replace("\r\n", "\n"), len(expected.replace("\r\n", "\n")), True])
        # Back to live with the caret at the same "\n" offset.
        await self.click(f"{col} .note-source-btn")
        await self.wait(f"q('{col} .note-col-body').dataset.mode === 'live'")
        self.assertEqual(await self.cdp.eval_js(f"{live}.getSelection().head"), len(expected.replace("\r\n", "\n")))
        self.assertEqual(note()["content"], expected)

    async def test_notes_live_typography_and_list_editing(self):
        created = self.new_project("Typography")
        pid, coord = created["project"]["id"], created["coordinator"]["id"]
        long = "Wrap 中英文混排 for a narrow preview. " * 7
        note = ("# Review\n\nLatency `289 ms`\n## Checks\n\n"
                f"- Root\n  - {long}\n    continued\n    - Deep\n"
                f"9. First\n10. {long}\n- [ ] {long}\n\n- Parent\n- Child")
        self.api(f"/api/projects/{pid}/notes", "POST", {"slug": "review", "content": note})
        await self.open(1920, 1230, thread=coord)
        await self.click("#btn-toggle-notes")
        await self.click('#notes-list [data-note-slug="review"]')
        await self.wait("q('.note-live .cm-md-task')")
        live = self.live_note("review")
        await self.cdp.eval_js(f"{live}.select(1e9)")
        await self.wait("q('.cm-md-h1 + .cm-md-blank')")
        self.assertFalse(await self.cdp.eval_js("document.querySelector('.note-live .cm-content').spellcheck"))
        metrics = await self.cdp.eval_js("""(() => {
          const el = document.querySelector('.note-live .cm-content');
          const style = sel => getComputedStyle(el.querySelector(sel));
          const lines = [...el.querySelectorAll('.cm-md-list-item, .cm-md-list-continuation')];
          return {
            heading: [style('.cm-md-h1').paddingTop, style('.cm-md-h2').paddingTop, style('.cm-md-h2').paddingBottom],
            dots: [...el.querySelectorAll('.cm-md-bullet')].slice(0, 3).map(dot => {
              const circle = getComputedStyle(dot, '::before');
              return [dot.textContent, dot.getAttribute('aria-hidden'), circle.borderRadius, circle.borderStyle];
            }),
            starts: lines.map(line => {
              const range = document.createRange();
              range.selectNodeContents(line.lastChild);
              return Array.from(range.getClientRects(), r => r.left - line.getBoundingClientRect().left);
            })
          };
        })()""")
        self.assertEqual(metrics["heading"], ["2px", "22px", "5px"])
        self.assertEqual(metrics["dots"], [["", "true", "50%", border] for border in ("none", "solid", "none")])
        starts = metrics["starts"]
        self.assertEqual([round(row[0]) for row in starts[:4]], [22, 46, 46, 70])
        self.assertAlmostEqual(starts[4][0], starts[5][0], delta=0.5)
        for row in (starts[1], starts[5], starts[6]):
            self.assertGreater(len(row), 1)
            for x in row[1:]:
                self.assertAlmostEqual(x, row[0], delta=0.5)

        for theme in ("light", "dark"):
            await self.cdp.eval_js(f"document.documentElement.dataset.theme = '{theme}'")
            self.assertTrue(await self.cdp.eval_js("""(() => {
              const pill = getComputedStyle(document.querySelector('.note-live .cm-md-code'));
              const card = getComputedStyle(document.querySelector('.note-col'));
              return pill.backgroundColor !== card.backgroundColor && pill.backgroundColor !== 'rgba(0, 0, 0, 0)'
                && pill.borderTopWidth === '1px' && pill.borderRadius === '5px';
            })()"""))

        # The first character is already outside the editable prefix.
        body = note.index("Wrap")
        point = await self.cdp.eval_js(f"{live}.view.coordsAtPos({body + 2})")
        for kind in ("mousePressed", "mouseReleased"):
            await self.cdp.send("Input.dispatchMouseEvent", {
                "type": kind, "button": "left", "clickCount": 1,
                "x": point["left"] + 0.2, "y": (point["top"] + point["bottom"]) / 2,
            })
        await self.wait(f"{live}.getSelection().head === {body + 2}")
        await self.cdp.eval_js(f"{live}.select({body})")
        self.assertAlmostEqual(await self.cdp.eval_js(f"{live}.view.coordsAtPos({body + 2}).left"), point["left"], delta=0.5)
        await self.press("ArrowLeft", 37)
        await self.wait("q('.cm-md-list-item + .cm-line').textContent.startsWith('  - Wrap')")
        await self.press("ArrowRight", 39)
        await self.wait(f"{live}.getSelection().head === {body} && q('.cm-md-bullet.is-hollow')")
        await self.click(".cm-md-task")
        self.assertEqual(await self.note_text("review"), note.replace("[ ]", "[x]"))
        await self.click(".cm-md-task")
        await self.click(".note-source-btn")
        await self.wait("q('textarea.note-editor') && !q('textarea.note-editor').spellcheck")
        self.assertEqual(await self.note_text_source("textarea.note-editor"), note)
        await self.click(".note-source-btn")
        await self.wait(f"{live}?.hasFocus()")
        await self.cdp.eval_js(f"{live}.select(1e9)")
        await self.press("Tab", 9)
        self.assertEqual(await self.note_text("review"), note.replace("- Child", "  - Child"))
        await self.press("Tab", 9, 8)
        self.assertEqual(await self.note_text("review"), note)
        await self.press("Enter", 13)
        self.assertEqual(await self.note_text("review"), note + "\n- ")
        await self.press("Enter", 13)
        self.assertEqual(await self.note_text("review"), note + "\n\n")
        await self.click(".cm-md-h1 + .cm-md-blank")
        await self.wait(f"{live}.getSelection().head === {note.index(chr(10)) + 1}")
        await self.type_text("Overview")
        self.assertEqual(await self.note_text("review"), note.replace("# Review\n", "# Review\nOverview") + "\n\n")
        # deleteMarkupBackward replaces a non-initial marker with its indent.
        await self.cdp.eval_js(f"{live}.select(1e9)")
        await self.type_text("- Parent\n- ")
        await self.press("Backspace", 8)
        self.assertTrue((await self.note_text("review")).endswith("- Parent\n  "))

    async def test_notes_live_editor_shortcuts_rendering_and_source_toggle(self):
        created = self.new_project("Live desk")
        pid, coord = created["project"]["id"], created["coordinator"]["id"]
        notes_api = f"/api/projects/{pid}/notes"
        self.api(notes_api, "POST", {"slug": "draft", "content": "# Draft\n\n"})
        live = self.live_note("draft")
        col = '.note-col[data-note-slug="draft"]'
        content = f"{col} .cm-content"

        def server_content():
            return self.api(f"{notes_api}/draft")["note"]["content"]

        async def eventually(check, message):
            for _ in range(100):
                if result := await asyncio.to_thread(check):
                    return result
                await asyncio.sleep(0.1)
            self.fail(message)

        await self.open(2560, 1440, thread=coord)
        # The editor bundle loads only when the notes first show.
        self.assertFalse(any("codemirror" in url for _, url in self.cdp.network_requests))
        await self.click("#btn-toggle-notes")
        await self.click('#notes-list [data-note-slug="draft"]')
        await self.wait(f"document.activeElement === q('{content}') && q('{col} .note-col-body').dataset.mode === 'live'")
        self.assertTrue(any("/static/vendor/codemirror/codemirror.min.js" in url for _, url in self.cdp.network_requests))
        self.assertFalse(await self.cdp.eval_js(f"Boolean(document.querySelector('{col} textarea'))"))
        await self.cdp.eval_js(f"{live}.select(1e9)")

        # Markdown shortcuts as you type: lists continue on Enter, "[] " makes a task,
        # an empty item ends the list, and Ctrl/⌘B wraps the selection.
        await self.type_text("Plan the week")
        await self.press("Enter", 13)
        await self.type_text("- ")
        await self.type_text("first")
        await self.press("Enter", 13)
        await self.type_text("second")
        await self.press("Enter", 13)
        await self.press("Enter", 13)
        await self.type_text("[] ")
        await self.type_text("buy milk")
        await self.press("Enter", 13)
        await self.type_text("call home")
        await self.press("Enter", 13)
        await self.press("Enter", 13)
        await self.type_text("Ship it")
        await self.cdp.eval_js(f"{live}.select({live}.getText().length - 2, {live}.getText().length)")
        await self.press("b", 66, 2)
        await self.press("End", 35)
        await self.type_text(" with $E=mc^2$, a [site](https://example.com) and a [trap](javascript:alert(1)).")
        await self.press("Enter", 13)
        # The slash menu inserts blocks; typing filters it.
        await self.type_text("/")
        await self.wait(f"q('{col} .cm-md-slash')?.checkVisibility() && q('{col} .cm-md-slash').querySelectorAll('[role=option]').length > 5")
        await self.type_text("tab")
        await self.wait(f"[...q('{col} .cm-md-slash').querySelectorAll('[role=option]')].map(o => o.textContent).join() === 'Table|'")
        await self.press("Enter", 13)
        await self.wait(f"!q('{col} .cm-md-slash').checkVisibility()")
        await self.type_text("Name")
        expected = ("# Draft\n\nPlan the week\n- first\n- second\n\n- [ ] buy milk\n- [ ] call home\n\n"
                    "Ship **it** with $E=mc^2$, a [site](https://example.com) and a [trap](javascript:alert(1)).\n"
                    "| Name |  |\n| --- | --- |\n|  |  |")
        self.assertEqual(await self.note_text("draft"), expected)
        await self.wait(f"q('{col}').dataset.saveState === 'saved'")
        await eventually(lambda: server_content() == expected, "the live edits were not autosaved verbatim")

        # Away from the caret everything renders in place; markup is hidden, not removed.
        await self.cdp.eval_js("document.activeElement.blur()")
        await self.wait(f"q('{col} .cm-md-h1')?.textContent === 'Draft' && "
                        f"document.querySelectorAll('{col} .cm-md-bullet').length === 2 && "
                        f"document.querySelectorAll('{col} .cm-md-task').length === 2 && "
                        f"q('{col} .cm-md-strong')?.textContent === 'it' && "
                        f"q('{col} .cm-md-math-inline .katex') && q('{col} .cm-md-table table th')?.textContent === 'Name'")
        self.assertEqual(await self.cdp.eval_js(
            f"[...document.querySelectorAll('{col} .cm-md-link')].map(a => [a.textContent, a.dataset.href || null])"),
            [["site", "https://example.com"], ["trap", None]])
        self.assertEqual(await self.cdp.eval_js(
            f"document.querySelector('{col} .cm-content').textContent.includes('**')"), False)
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": 700, "y": 700})
        await self.notes_capture("notes-live-2560-light")
        await self.cdp.eval_js("document.documentElement.dataset.theme = 'dark'")
        await self.notes_capture("notes-live-2560-dark")
        await self.cdp.eval_js("document.documentElement.dataset.theme = 'light'")

        # A task box toggles the Markdown and autosaves.
        await self.click(f"{col} .cm-md-task")
        await self.wait(f"{live}.getText().includes('- [x] buy milk') && q('{col}').dataset.saveState === 'saved'")
        await eventually(lambda: "- [x] buy milk\n" in server_content(), "the toggled task was not saved")

        # The caret on a line shows its raw Markdown.
        await self.focus(content)
        offset = expected.index("Ship")
        await self.cdp.eval_js(f"{live}.select({offset + 6})")
        await self.wait(f"[...document.querySelectorAll('{col} .cm-line')].some(l => l.textContent.startsWith('Ship **it**'))")
        await self.notes_capture("notes-live-2560-editing")

        # Source shows the same text with the caret at the same offset; edits there come back.
        await self.click(f"{col} .note-source-btn")
        source = f"{col} textarea.note-editor"
        await self.wait(f"document.activeElement === q('{source}') && q('{col} .note-source-btn').getAttribute('aria-pressed') === 'true'")
        text = await self.note_text_source(source)
        self.assertEqual(text, expected.replace("- [ ] buy milk", "- [x] buy milk"))
        self.assertEqual(await self.cdp.eval_js(f"document.querySelector('{source}').selectionStart"), offset + 6)
        await self.cdp.eval_js(f"document.querySelector('{source}').setSelectionRange(1e6, 1e6)")
        await self.type_text("\n\nFrom source ~~old~~")
        await self.click(f"{col} .note-source-btn")
        await self.wait(f"q('{col} .note-col-body').dataset.mode === 'live' && document.activeElement === q('{content}')")
        self.assertEqual(await self.note_text("draft"), text + "\n\nFrom source ~~old~~")
        self.assertEqual(await self.cdp.eval_js(f"{live}.getSelection().head"), len(text) + len("\n\nFrom source ~~old~~"))
        await self.wait(f"q('{col}').dataset.saveState === 'saved'")
        await eventually(lambda: server_content() == text + "\n\nFrom source ~~old~~", "the source edit was not saved")
        # The mode is remembered per column across a reload.
        await self.click(f"{col} .note-source-btn")
        await self.wait(f"q('{source}')")
        await self.cdp.reload()
        await self.wait("q('#conn-dot.ok') && !q('#app').dataset.projectLoad")
        await self.wait(f"q('{source}')?.value === {json.dumps(text + chr(10) * 2 + 'From source ~~old~~')}")
        await self.click(f"{col} .note-source-btn")
        await self.wait(f"q('{col} .note-col-body').dataset.mode === 'live'")

        # Mobile: one note at a time, still live.
        await self.cdp.set_viewport(390, 844, mobile=True)
        await self.wait(f"q('{col} .cm-content')?.checkVisibility()")
        await self.cdp.eval_js("document.activeElement?.blur()")
        await self.wait(f"q('{col} .cm-md-table table')")
        await self.notes_capture("notes-live-mobile-light")
        await self.cdp.eval_js("document.documentElement.dataset.theme = 'dark'")
        await self.notes_capture("notes-live-mobile-dark")
        await self.cdp.eval_js("document.documentElement.dataset.theme = 'light'")

    async def note_text_source(self, selector):
        return await self.cdp.eval_js(f"document.querySelector({json.dumps(selector)}).value")

    async def test_notes_live_editor_chinese_ime_fidelity_and_sanitizing(self):
        created = self.new_project("IME desk")
        pid, coord = created["project"]["id"], created["coordinator"]["id"]
        notes_api = f"/api/projects/{pid}/notes"
        corpus_dir = Path(__file__).parent / "fixtures" / "notes_corpus"
        corpus = {path.stem: path.read_text(encoding="utf-8") for path in sorted(corpus_dir.glob("*.md"))}
        repo = Path(__file__).resolve().parents[1]
        corpus["readme"] = (repo / "README.md").read_text(encoding="utf-8")
        corpus["changelog"] = (repo / "CHANGELOG.md").read_text(encoding="utf-8")
        # Built here, not read from a file, so no checkout setting can change its line breaks.
        corpus["crlf"] = "# Windows note\r\n\r\n- one\r\n- two\r\n\r\nEnd\r\n"
        self.assertGreaterEqual(len(corpus), 21)
        for slug, body in corpus.items():
            self.api(notes_api, "POST", {"slug": slug, "content": body})
        await self.open(2560, 1440, thread=coord)
        await self.click("#btn-toggle-notes")
        await self.wait("q('#notes-list [data-note-slug=\"plan\"]')")

        # Fidelity: opening, revealing every line and editing at the end leave the rest
        # of the Markdown byte for byte as it was.
        for slug, body in corpus.items():
            if slug == "security":
                continue
            col = f'.note-col[data-note-slug="{slug}"]'
            live = self.live_note(slug)
            version = self.api(f"{notes_api}/{slug}")["note"]["version"]
            await self.click(f'#notes-list [data-note-slug="{slug}"]')
            shown = body.replace("\r\n", "\n").replace("\r", "\n")
            await self.wait(f"q('{col} .cm-content') && {live}.getText() === {json.dumps(shown)}")
            await self.cdp.eval_js(f"""(() => {{ const h = {live}; const lines = h.getText().split('\\n'); let pos = 0;
                for (const line of lines) {{ h.select(pos + Math.floor(line.length / 2)); pos += line.length + 1; }} }})()""")
            self.assertEqual(await self.note_text(slug), shown, slug)
            self.assertEqual(self.api(f"{notes_api}/{slug}")["note"]["version"], version, f"{slug} was rewritten on open")
            await self.focus(f"{col} .cm-content")
            await self.cdp.eval_js(f"{live}.select(1e9)")
            await self.type_text(" ok")
            await self.wait(f"q('{col}').dataset.saveState === 'saved' && {live}.getText().endsWith(' ok')")
            for _ in range(100):
                if self.api(f"{notes_api}/{slug}")["note"]["content"] == body + " ok":
                    break
                await asyncio.sleep(0.1)
            self.assertEqual(self.api(f"{notes_api}/{slug}")["note"]["content"], body + " ok", slug)
            await self.click(f"{col} .note-close-btn")
            await self.wait(f"!q('{col}')")

        # Shortcuts read the syntax, not the line: Enter after "2024." ending a paragraph, or on
        # "+" in a diff block, is a plain line break, and "[] " in code stays as typed.
        guards = "Founded in\n2024.\n\n```diff\n+\n```\n"
        self.api(notes_api, "POST", {"slug": "guards", "content": guards})
        await self.wait("q('#notes-list [data-note-slug=\"guards\"]')")
        await self.click('#notes-list [data-note-slug="guards"]')
        col = '.note-col[data-note-slug="guards"]'
        live = self.live_note("guards")
        await self.wait(f"document.activeElement === q('{col} .cm-content')")
        await self.cdp.eval_js(f"{live}.select({guards.index('2024.') + 5})")
        await self.press("Enter", 13)
        await self.cdp.eval_js(f"{live}.select({live}.getText().indexOf('+') + 1)")
        await self.press("Enter", 13)
        await self.type_text("[] ")
        self.assertEqual(await self.note_text("guards"), "Founded in\n2024.\n\n\n```diff\n+\n[] \n```\n")
        await self.wait(f"q('{col}').dataset.saveState === 'saved'")
        await self.click(f"{col} .note-close-btn")
        await self.wait(f"!q('{col}')")

        # Chinese IME: a composition commits once, with no pinyin left behind.
        await self.click('#notes-list [data-note-slug="short"]')
        col = '.note-col[data-note-slug="short"]'
        live = self.live_note("short")
        await self.wait(f"document.activeElement === q('{col} .cm-content')")
        await self.cdp.eval_js(f"{live}.select(2, 10)")
        for partial in ("z", "zh", "zhong", "zhongwen"):
            await self.cdp.send("Input.imeSetComposition", {"text": partial, "selectionStart": len(partial), "selectionEnd": len(partial)})
        await self.cdp.send("Input.imeSetComposition", {"text": "中文", "selectionStart": 2, "selectionEnd": 2})
        await self.cdp.send("Input.insertText", {"text": "中文"})
        await self.wait(f"{live}.getText().startsWith('# 中文\\n') && q('{col} .note-col-title').textContent === '中文'")
        await self.press("End", 35)
        await self.press("Enter", 13)
        await self.press("Enter", 13)
        await self.type_text("- ")
        for partial in ("bi", "biji"):
            await self.cdp.send("Input.imeSetComposition", {"text": partial, "selectionStart": len(partial), "selectionEnd": len(partial)})
        await self.cdp.send("Input.insertText", {"text": "笔记"})
        await self.press("Enter", 13)
        await self.cdp.send("Input.imeSetComposition", {"text": "ce", "selectionStart": 2, "selectionEnd": 2})
        await self.cdp.send("Input.insertText", {"text": "测试"})
        text = await self.note_text("short")
        self.assertTrue(text.startswith("# 中文\n\n- 笔记\n- 测试"), text)
        self.assertNotRegex(text, "zh|bi|ce")
        self.assertFalse(await self.cdp.eval_js(f"q('{col} .cm-md-slash')?.checkVisibility() ?? false".replace("q(", "document.querySelector(")))
        await self.wait(f"q('{col}').dataset.saveState === 'saved'")
        for _ in range(100):
            if self.api(f"{notes_api}/short")["note"]["content"] == text:
                break
            await asyncio.sleep(0.1)
        self.assertEqual(self.api(f"{notes_api}/short")["note"]["content"], text)
        # The slash menu waits for a composition to commit, then filters by the Chinese keyword.
        await self.cdp.eval_js(f"{live}.select(1e9)")
        await self.press("Enter", 13)
        await self.press("Enter", 13)
        await self.type_text("/")
        await self.wait(f"q('{col} .cm-md-slash')?.checkVisibility()")
        for partial in ("b", "biao", "biao g", "biao ge"):
            await self.cdp.send("Input.imeSetComposition", {"text": partial, "selectionStart": len(partial), "selectionEnd": len(partial)})
            self.assertTrue(await self.cdp.eval_js(f"document.querySelector('{col} .cm-md-slash').checkVisibility()"), partial)
        await self.cdp.send("Input.insertText", {"text": "表格"})
        await self.wait(f"[...q('{col} .cm-md-slash').querySelectorAll('[role=option]')].map(o => o.textContent).join() === 'Table|'")
        await self.press("Enter", 13)
        await self.wait(f"{live}.getText().includes('\\n| ') && !{live}.getText().includes('/表格')")
        await self.wait(f"q('{col}').dataset.saveState === 'saved'")
        await self.click(f"{col} .note-close-btn")
        await self.wait(f"!q('{col}')")

        # Nothing in a note runs: scripts, handlers and javascript: URLs stay inert text, and
        # no image in it loads from anywhere but the note itself.
        requests_before = len(self.cdp.network_requests)
        await self.click('#notes-list [data-note-slug="security"]')
        col = '.note-col[data-note-slug="security"]'
        await self.wait(f"q('{col} .cm-content')")
        await self.cdp.eval_js("document.activeElement.blur()")
        await self.wait(f"q('{col} .cm-md-table table') && q('{col} .cm-md-math-inline .katex')")
        for link in await self.cdp.eval_js(f"[...document.querySelectorAll('{col} .cm-md-link, {col} a')].map(a => a.dataset.href || a.getAttribute('href') || '')"):
            self.assertNotRegex(link.lower(), r"^\s*(javascript|data):", link)
        await asyncio.sleep(0.5)
        fetched = [url for _, url in self.cdp.network_requests[requests_before:]]
        self.assertFalse([url for url in fetched if "tracker.invalid" in url or "lan.png" in url or url.startswith("data:image/svg")], fetched)
        self.assertEqual(await self.cdp.eval_js(f"[...document.querySelectorAll('{col} img:not(.cm-widgetBuffer)')].map(img => img.src.slice(0, 15))"),
                         ["data:image/png;"])
        self.assertEqual(await self.cdp.eval_js(
            f"[...document.querySelectorAll('{col} .cm-md-image-src.cm-md-link')].map(a => a.dataset.href)"),
            ["https://tracker.invalid/pixel.gif", "http://127.0.0.1:9/lan.png"])
        # A press then a click opens a link; only http(s), mailto and # links ever reach window.open.
        await self.cdp.eval_js("window.__opened = []; window.open = (url) => { window.__opened.push(url); return null; }")
        links = await self.cdp.eval_js(f"[...document.querySelectorAll('{col} .cm-md-link')].length")
        for i in range(links):
            await self.cdp.eval_js(f"""(() => {{ const a = document.querySelectorAll('{col} .cm-md-link')[{i}];
                for (const type of ['mousedown', 'mouseup', 'click']) a.dispatchEvent(new MouseEvent(type, {{bubbles: true, button: 0}})); }})()""")
        await asyncio.sleep(0.5)
        for url in await self.cdp.eval_js("window.__opened"):
            self.assertRegex(url, r"^(https?://|mailto:|#)", url)
        self.assertEqual(await self.cdp.eval_js(
            f"[window.__notePwned ?? null, document.querySelectorAll('{col} script, {col} iframe, {col} [onerror], {col} img[src=\"x\"]').length]"),
            [None, 0])
        self.assertEqual(await self.note_text("security"), corpus["security"])

    async def test_notes_pane_beside_chat_on_a_wide_screen(self):
        created = self.new_project("Wide desk")
        pid, coord = created["project"]["id"], created["coordinator"]["id"]
        notes_api = f"/api/projects/{pid}/notes"
        for slug, body in [("plan", "# Plan\n\n- ship the pane\n"), ("log", "# Log\n\nday one\n"),
                           ("ideas", "# Ideas\n\n$e^{i\\pi}+1=0$\n")]:
            self.api(notes_api, "POST", {"slug": slug, "content": body})
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Draft the changelog", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        other = self.new_project("Other desk")
        editor = '.note-col[data-note-slug="plan"] .cm-content'
        live = '.note-col[data-note-slug="plan"] .note-live'

        def rect(selector):
            return f"(() => {{ const r = document.querySelector({json.dumps(selector)}).getBoundingClientRect(); return [Math.round(r.left), Math.round(r.right), Math.round(r.top)]; }})()"

        await self.open(2560, 1440, thread=coord)
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#notes-pane').hidden"), True)

        # Ctrl/⌘J from the composer opens the notes and leaves the caret in the composer.
        await self.focus("#composer-input")
        await self.type_text("draft")
        await self.press("j", 74, modifiers=2)
        await self.wait("q('#notes-pane').checkVisibility() && q('#btn-toggle-notes').getAttribute('aria-pressed') === 'true'")
        self.assertEqual(await self.cdp.eval_js("document.activeElement.id"), "composer-input")
        await self.fill("#composer-input", "")
        await self.wait("q('#notes-list [data-note-slug=\"plan\"]')")
        for slug in ("plan", "log", "ideas"):
            if slug == "log":
                await self.click("#notes-list-expand")
            await self.click(f'#notes-list [data-note-slug="{slug}"]')
            await self.wait(f"q('.note-col[data-note-slug=\"{slug}\"] .cm-content')")

        # Sidebar | chat | notes, with three note columns side by side.
        sidebar, chat, notes = [await self.cdp.eval_js(rect(s)) for s in ("#sidebar", "#coordinator-pane", "#notes-pane")]
        self.assertLessEqual(sidebar[1], chat[0])
        self.assertLess(chat[1], notes[0])
        self.assertEqual(notes[1], 2560)
        self.assertEqual(len({sidebar[2], chat[2], notes[2]}), 1)
        cols = await self.cdp.eval_js("""[...document.querySelectorAll('#notes-columns .note-col')]
            .filter(el => el.checkVisibility()).map(el => { const r = el.getBoundingClientRect(); return [r.left, r.right, r.width]; })""")
        self.assertEqual(len(cols), 3)
        self.assertTrue(all(a[1] <= b[0] for a, b in zip(cols, cols[1:])), cols)
        self.assertTrue(all(c[2] >= 280 for c in cols), cols)

        # Typing in a note keeps its focus while a chat reply arrives.
        self.set_reply("The Go fixture finished.", hold=True)
        await self.fill("#composer-input", "Summarise the plan")
        await self.press("Enter", 13)
        await self.wait("q('#messages-container').textContent.includes('Summarise the plan')")
        await self.focus(editor)
        await self.cdp.eval_js(f"document.querySelector('{live}').noteLive.select(1e9)")
        await self.type_text("- typed while the agent works\n")
        (self.root / "release").touch()
        await self.wait("q('#messages-container').textContent.includes('The Go fixture finished.')")
        await self.type_text("- still here\n")
        self.assertEqual(await self.cdp.eval_js(f"document.activeElement === document.querySelector('{editor}')"), True)
        self.assertTrue((await self.cdp.eval_js(f"document.querySelector('{live}').noteLive.getText()")).endswith(
            "- typed while the agent works\n- still here\n"))

        # App shortcuts do not fire from a note: Ctrl/⌘K, Ctrl/⌘P, "/" and Escape stay in the note.
        # (Ctrl/⌘J is the notes toggle itself; test_notes_pane_navigation_focus_and_persistence covers it.)
        for key, code, modifiers in [("k", 75, 2), ("p", 80, 2), ("/", 191, 0), ("Escape", 27, 0)]:
            await self.press(key, code, modifiers)
        self.assertEqual(await self.cdp.eval_js(
            "[document.querySelectorAll('.modal-backdrop:not(.hidden)').length, document.querySelector('#notes-pane').hidden, "
            "document.activeElement.classList.contains('cm-content')]"), [0, False, True])

        # The composer keeps its caret while a note autosaves in the background.
        await self.type_text("- autosaves after I leave\n")
        await self.focus("#composer-input")
        await self.type_text("Second message")
        await self.wait("q('.note-col[data-note-slug=\"plan\"]').dataset.saveState === 'saved'")
        self.assertEqual(await self.cdp.eval_js("[document.activeElement.id, document.activeElement.textContent]"),
                         ["composer-input", "Second message"])
        self.assertTrue(self.api(f"{notes_api}/plan")["note"]["content"].endswith("- autosaves after I leave\n"))
        self.set_reply("Second reply.")
        await self.press("Enter", 13)
        await self.wait("q('#messages-container').textContent.includes('Second reply.')")

        # Drag the notes divider 300 px to the left; the notes widen and the chat narrows.
        before = await self.cdp.eval_js(rect("#notes-pane"))
        point = await self.cdp.eval_js("""(() => { const r = document.querySelector('#notes-splitter').getBoundingClientRect();
            return { x: r.left + r.width / 2, y: r.top + 300 }; })()""")
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mousePressed", "button": "left", "clickCount": 1, **point})
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "button": "left", "x": point["x"] - 300, "y": point["y"]})
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseReleased", "button": "left", "clickCount": 1, "x": point["x"] - 300, "y": point["y"]})
        after = await self.cdp.eval_js(rect("#notes-pane"))
        self.assertAlmostEqual(after[0], before[0] - 300, delta=2)
        widened = after[1] - after[0]
        await self.wait("q('.note-col[data-note-slug=\"ideas\"] .cm-md-math-inline .katex')")
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": 700, "y": 700})
        await self.notes_capture("notes-pane-2560-light")
        await self.cdp.eval_js("document.documentElement.dataset.theme = 'dark'")
        await self.notes_capture("notes-pane-2560-dark")
        await self.cdp.eval_js("document.documentElement.dataset.theme = 'light'")

        # Open the worker: sidebar | chat | worker | notes, and both dividers drag.
        await self.click(f'#sidebar [data-thread-id="{worker}"]')
        await self.wait("q('#worker-pane').checkVisibility() && q('#notes-pane').checkVisibility()")
        chat, work, notes = [await self.cdp.eval_js(rect(s)) for s in ("#coordinator-pane", "#worker-pane", "#notes-pane")]
        self.assertLess(chat[1], work[0])
        self.assertLess(work[1], notes[0])
        self.assertAlmostEqual(notes[1] - notes[0], widened, delta=2)
        point = await self.cdp.eval_js("""(() => { const r = document.querySelector('#conversation-splitter').getBoundingClientRect();
            return { x: r.left + r.width / 2, y: r.top + 300 }; })()""")
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mousePressed", "button": "left", "clickCount": 1, **point})
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "button": "left", "x": point["x"] - 60, "y": point["y"]})
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseReleased", "button": "left", "clickCount": 1, "x": point["x"] - 60, "y": point["y"]})
        chat_split = await self.cdp.eval_js(rect("#coordinator-pane"))
        self.assertAlmostEqual(chat_split[1], chat[1] - 60, delta=3)
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": 700, "y": 700})
        await self.notes_capture("notes-pane-2560-worker-light")

        # Reload: the notes, both widths and the open notes come back.
        await self.cdp.reload()
        await self.wait("q('#conn-dot.ok') && !q('#app').dataset.projectLoad")
        await self.wait("q('#worker-pane').checkVisibility() && q('#notes-pane').checkVisibility() && "
                        "q('.note-col[data-note-slug=\"ideas\"] .cm-md-math-inline .katex')")
        chat_after, notes_after = [await self.cdp.eval_js(rect(s)) for s in ("#coordinator-pane", "#notes-pane")]
        self.assertAlmostEqual(notes_after[1] - notes_after[0], widened, delta=2)
        self.assertAlmostEqual(chat_after[1], chat_split[1], delta=3)
        self.assertEqual(await self.cdp.eval_js(
            "[...document.querySelectorAll('#notes-columns .note-col')].map(el => el.dataset.noteSlug)"), ["plan", "log", "ideas"])

        # Widths and the open state are per project: another project starts closed.
        await self.cdp.eval_js(f"location.hash = '#thread/{other['coordinator']['id']}'")
        await self.wait("q('#project-switcher-name').textContent === 'Other desk' && q('#notes-pane').hidden && "
                        "q('#btn-toggle-notes').getAttribute('aria-pressed') === 'false'")
        await self.cdp.eval_js(f"location.hash = '#thread/{coord}'")
        await self.wait("q('#project-switcher-name').textContent === 'Wide desk' && q('#notes-pane').checkVisibility()")

        # Below the three-pane width the notes and the worker share the right side.
        await self.cdp.set_viewport(1440, 900)
        await self.wait("q('#worker-pane').checkVisibility() !== q('#notes-pane').checkVisibility()")
        if await self.cdp.eval_js("document.querySelector('#worker-pane').checkVisibility()"):
            await self.click("#btn-toggle-notes")
        await self.wait("q('#notes-pane').checkVisibility() && !q('#worker-pane').checkVisibility() && q('#coordinator-pane').checkVisibility()")
        chat, notes = [await self.cdp.eval_js(rect(s)) for s in ("#coordinator-pane", "#notes-pane")]
        self.assertLess(chat[1], notes[0])
        self.assertGreaterEqual(chat[1] - chat[0], 340)
        await self.notes_capture("notes-pane-1440")
        await self.click(f'#sidebar [data-thread-id="{worker}"]')
        await self.wait("q('#worker-pane').checkVisibility() && !q('#notes-pane').checkVisibility() && "
                        "q('#btn-toggle-notes').getAttribute('aria-pressed') === 'false'")
        await self.click("#btn-toggle-notes")
        await self.wait("q('#notes-pane').checkVisibility() && !q('#worker-pane').checkVisibility()")

        # The slash palette toggles the notes too.
        await self.focus("#composer-input")
        await self.type_text("/notes")
        await self.wait("q('#composer-slash-menu')?.checkVisibility()")
        await self.press("Enter", 13)
        await self.wait("q('#notes-pane').hidden")
        await self.wait("val('#composer-input') === ''")

        # Mobile: the notes replace the chat and swipe back to it.
        await self.cdp.set_viewport(390, 844, mobile=True)
        await self.wait("q('#btn-toggle-notes').checkVisibility()")
        await self.click("#btn-toggle-notes", touch=True)
        await self.wait("q('#notes-pane').checkVisibility() && !q('#coordinator-pane').checkVisibility() && "
                        "document.activeElement === q('#btn-notes-back')")
        await self.wait("[...document.querySelectorAll('#notes-columns .note-col')].filter(el => el.checkVisibility()).length === 1 && "
                        "!q('#notes-list').checkVisibility() && q('#notes-switcher-tabs').checkVisibility()")
        await self.notes_capture("notes-pane-mobile")
        await self.swipe((120, 22), (170, 22), (250, 22), (330, 22))
        await self.wait("q('#notes-pane').hidden && q('#coordinator-pane').checkVisibility()")
        await self.click("#btn-toggle-notes", touch=True)
        await self.wait("q('#notes-pane').checkVisibility()")
        await self.click("#btn-notes-back", touch=True)
        await self.wait("q('#notes-pane').hidden && q('#coordinator-pane').checkVisibility()")

    async def test_notes_pane_navigation_focus_and_persistence(self):
        plain = self.new_project("Plain desk")
        created = self.new_project("Notes desk")
        pid, coord = created["project"]["id"], created["coordinator"]["id"]
        self.api(f"/api/projects/{pid}/notes", "POST", {"slug": "plan", "content": "# Plan\n\nship it\n"})
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Draft release", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        editor = '.note-col[data-note-slug="plan"] .cm-content'
        layout_key = f"terrace_pane_layout_{pid}"

        def width(selector):
            return self.cdp.eval_js(f"Math.round(document.querySelector({json.dumps(selector)}).getBoundingClientRect().width)")

        async def stored():
            return json.loads(await self.cdp.eval_js(f"localStorage.getItem({json.dumps(layout_key)}) || 'null'"))

        async def last_key():
            return await self.cdp.eval_js("window.__keys.at(-1)")

        await self.open(1440, 900, thread=coord)
        await self.click(f'#sidebar [data-thread-id="{worker}"]')
        await self.wait("q('#worker-pane').checkVisibility()")
        await self.click("#btn-toggle-notes")
        await self.wait("q('#notes-pane').checkVisibility() && !q('#worker-pane').checkVisibility()")
        await self.click('#notes-list [data-note-slug="plan"]')
        await self.wait(f"document.activeElement === q('{editor}')")
        await self.cdp.eval_js("window.__keys = []; window.addEventListener('keydown', e => "
                               "window.__keys.push([e.key, e.ctrlKey, e.shiftKey, e.altKey, e.defaultPrevented]))")

        # Blocker 3: Shift and Alt variants belong to the browser, even inside a note.
        for key, code, modifiers in [("j", 74, 10), ("k", 75, 10), ("p", 80, 10), ("j", 74, 3)]:
            await self.press(key, code, modifiers)
            self.assertFalse((await last_key())[4], (key, modifiers))
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#notes-pane').checkVisibility()"), True)
        await self.press("k", 75, 2)
        self.assertTrue((await last_key())[4])
        self.assertEqual(await self.cdp.eval_js("document.querySelectorAll('.modal-backdrop:not(.hidden)').length"), 0)
        # Plain Ctrl/⌘J toggles the notes from inside a note; the caret goes back to the chat.
        await self.press("j", 74, 2)
        self.assertTrue((await last_key())[4])
        await self.wait("q('#notes-pane').hidden && q('#worker-pane').checkVisibility() && document.activeElement === q('#composer-input')")
        await self.press("j", 74, 2)
        await self.wait("q('#notes-pane').checkVisibility() && document.activeElement === q('#composer-input')")
        # With a dialog open Ctrl/⌘J still never reaches the browser, and changes nothing.
        await self.press("k", 75, 2)
        await self.visible("#modal-quickjump")
        await self.press("j", 74, 2)
        self.assertTrue((await last_key())[4])
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#notes-pane').checkVisibility()"), True)
        await self.press("Escape", 27)
        await self.wait("!q('#modal-quickjump').checkVisibility()")

        # Blocker 2: "/" in the notes stays in the notes while they cover the worker (a split behind them).
        await self.focus('.note-col[data-note-slug="plan"] .note-col-title')
        await self.press("/", 191)
        self.assertEqual(await self.cdp.eval_js(
            "[document.activeElement.classList.contains('note-col-title'), document.querySelector('#composer-input').textContent]"),
            [True, ""])

        # Blocker 1: a link to the worker from another project brings the worker in front of saved notes.
        await self.cdp.eval_js(f"location.hash = '#thread/{plain['coordinator']['id']}'")
        await self.wait("q('#project-switcher-name').textContent === 'Plain desk'")
        await self.cdp.eval_js(f"location.hash = '#thread/{worker}'")
        await self.wait("q('#project-switcher-name').textContent === 'Notes desk' && q('#worker-pane').checkVisibility() && "
                        "q('#notes-pane').hidden && q('#btn-toggle-notes').getAttribute('aria-pressed') === 'false'")
        # Within the project, history navigation does the same.
        await self.click("#btn-toggle-notes")
        await self.wait("q('#notes-pane').checkVisibility() && !q('#worker-pane').checkVisibility()")
        await self.cdp.eval_js(f"location.hash = '#thread/{coord}'")
        await self.wait(f"location.hash === '#thread/{coord}' && q('#notes-pane').checkVisibility()")
        await self.cdp.eval_js(f"location.hash = '#thread/{worker}'")
        await self.wait("q('#worker-pane').checkVisibility() && q('#notes-pane').hidden")

        # Blocker 4: a divider pushed past its limit is stored at the limit; a click stores nothing.
        split_before = await width("#coordinator-pane")
        point = await self.cdp.eval_js("""(() => { const r = document.querySelector('#conversation-splitter').getBoundingClientRect();
            return { x: r.left + r.width / 2, y: r.top + 300 }; })()""")
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mousePressed", "button": "left", "clickCount": 1, **point})
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "button": "left", "x": 5, "y": point["y"]})
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseReleased", "button": "left", "clickCount": 1, "x": 5, "y": point["y"]})
        chat_min = await width("#coordinator-pane")
        self.assertLess(chat_min, split_before)
        self.assertEqual(chat_min, 340)
        ratio = (await stored())["chatRatio"]
        self.assertTrue(0 < ratio < 1, ratio)
        point = await self.cdp.eval_js("""(() => { const r = document.querySelector('#conversation-splitter').getBoundingClientRect();
            return { x: r.left + r.width / 2, y: r.top + 300 }; })()""")
        before_click = await stored()
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mousePressed", "button": "left", "clickCount": 1, **point})
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseReleased", "button": "left", "clickCount": 1, **point})
        self.assertEqual(await stored(), before_click)
        await self.cdp.reload()
        await self.wait("q('#conn-dot.ok') && !q('#app').dataset.projectLoad")
        await self.wait("q('#worker-pane').checkVisibility() && q('#conversation-splitter').checkVisibility()")
        self.assertEqual(await width("#coordinator-pane"), 340)

        await self.click("#btn-toggle-notes")
        await self.wait("q('#notes-pane').checkVisibility()")
        await self.focus("#notes-splitter")
        for _ in range(30):
            await self.press("ArrowRight", 39)
        self.assertEqual(await width("#notes-pane"), 320)
        self.assertEqual((await stored())["notesWidth"], 320)
        point = await self.cdp.eval_js("""(() => { const r = document.querySelector('#notes-splitter').getBoundingClientRect();
            return { x: r.left + r.width / 2, y: r.top + 300 }; })()""")
        before_click = await stored()
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mousePressed", "button": "left", "clickCount": 1, **point})
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseReleased", "button": "left", "clickCount": 1, **point})
        self.assertEqual(await stored(), before_click)
        await self.cdp.eval_js(f"location.hash = '#thread/{coord}'")
        await self.wait(f"location.hash === '#thread/{coord}'")
        await self.cdp.reload()
        await self.wait("q('#conn-dot.ok') && !q('#app').dataset.projectLoad")
        await self.wait("q('#notes-pane').checkVisibility()")
        self.assertEqual(await width("#notes-pane"), 320)

        # Blockers 1 and 5 on a phone: saved notes never cover the chat on arrival, and
        # leaving the notes never focuses a text field (which would raise the keyboard).
        await self.cdp.set_viewport(390, 844, mobile=True)
        await self.cdp.reload()
        await self.wait("q('#conn-dot.ok') && !q('#app').dataset.projectLoad")
        await self.wait("q('#coordinator-pane').checkVisibility() && q('#notes-pane').hidden")
        not_typing = "!['TEXTAREA', 'INPUT'].includes(document.activeElement.tagName)"
        await self.click("#btn-toggle-notes", touch=True)
        await self.wait("q('#notes-pane').checkVisibility() && document.activeElement === q('#btn-notes-back')")
        await self.click("#btn-notes-back", touch=True)
        await self.wait(f"q('#notes-pane').hidden && q('#coordinator-pane').checkVisibility() && {not_typing}")
        await self.click("#btn-toggle-notes", touch=True)
        await self.wait("q('#notes-pane').checkVisibility()")
        await self.swipe((120, 22), (170, 22), (250, 22), (330, 22))
        await self.wait(f"q('#notes-pane').hidden && q('#coordinator-pane').checkVisibility() && {not_typing}")
        # Opening a thread on a phone shows its chat, even with the notes open.
        await self.click("#btn-toggle-notes", touch=True)
        await self.wait("q('#notes-pane').checkVisibility()")
        await self.cdp.eval_js(f"location.hash = '#thread/{worker}'")
        await self.wait("q('#worker-pane').checkVisibility() && q('#notes-pane').hidden")
        # The chat's caret survives opening the notes from the composer only while it stays on screen;
        # on a phone the notes take the screen, so focus lands on their back button.
        await self.focus("#composer-input")
        await self.press("j", 74, 2)
        await self.wait("q('#notes-pane').checkVisibility() && document.activeElement === q('#btn-notes-back')")
