"""Local synthetic projects, with the SVP assigned after creation."""

import json
import re
import subprocess

from tests import go_chrome_harness


class GoChromeSVPTest(go_chrome_harness.GoChromeTest):
    async def enable_svp(self, desk):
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

    async def test_svp_link(self):
        desk = self.new_project("Desk")["coordinator"]["id"]
        sample = self.new_project("Sample")["coordinator"]["id"]
        await self.enable_svp(desk)
        await self.open(thread=sample)
        await self.wait("q('#svp-link').checkVisibility() && q('#svp-link').textContent.includes('All projects')")
        self.assertLessEqual(await self.cdp.eval_js("document.querySelector('#svp-link').offsetHeight"), 44)
        await self.cdp.eval_js("window.TerraceI18n.setLang('zh')")
        await self.wait("q('#svp-link').textContent.includes('全部项目')")
        await self.wait("q('#pinned-projects-list > :only-child #svp-link')")
        # Observe the delegated handler without actually creating a second tab.
        self.assertTrue(await self.cdp.eval_js("""(() => {
            let native;
            document.addEventListener('click', event => {
                native = !event.defaultPrevented;
                event.preventDefault();
            }, {once: true});
            document.querySelector('#svp-link').dispatchEvent(new MouseEvent('click', {
                bubbles: true, cancelable: true, ctrlKey: true,
            }));
            return native;
        })()"""))
        await self.cdp.eval_js("window.sameDocument = true")
        await self.click("#svp-link")
        await self.wait(f"location.hash === '#thread/{desk}' && q('#composer-wrap')?.checkVisibility()")
        self.assertTrue(await self.cdp.eval_js("window.sameDocument === true"))
        await self.cdp.set_viewport(390, 844, mobile=True)
        await self.open_phone_sidebar()
        self.assertLessEqual(await self.cdp.eval_js("document.querySelector('#svp-link').offsetHeight"), 44)
        await self.wait("q('#svp-link').checkVisibility() && q('#btn-project-switcher').checkVisibility()")

    async def test_pinned_project_shortcuts(self):
        desk = self.new_project("Overview")["project"]["id"]
        overview = self.api(f"/api/projects/{desk}/coordinators", "POST", {"title": "Briefings"})["thread"]["id"]
        other = self.new_project("Notebook")["coordinator"]["id"]
        threads = {}
        for name in ("Orchard", "Meadow"):
            project = self.new_project(name)
            pid = project["project"]["id"]
            threads[pid] = project["coordinator"]["id"]
            self.api(f"/api/projects/{pid}", "PATCH", {"pinned": True})
        await self.enable_svp(overview)
        await self.open(thread=other)
        await self.wait("q('#svp-link') && document.querySelectorAll('.pinned-project-row').length === 3")
        ids = await self.cdp.eval_js("[...document.querySelectorAll('.pinned-project-row')].map(r => r.dataset.projectId)")
        self.assertEqual(ids[0], desk)
        middle, last = (threads[pid] for pid in ids[1:])
        await self.cdp.eval_js("""window.insertions = [];
            document.addEventListener('input', e => {
                if (e.target.id === 'composer-input') insertions.push(e.target.value);
            });""")

        async def bracket(side, expected, *, mac=True, composer=True):
            if composer:
                await self.cdp.eval_js("document.querySelector('#composer-input').focus()")
                self.assertTrue(await self.cdp.eval_js("document.activeElement.id === 'composer-input'"))
            key = ("“" if mac else "[") if side == "Left" else ("‘" if mac else "]")
            event = {"code": "Bracket" + side, "key": key, "modifiers": 1 | (4 if mac else 2)}
            await self.cdp.eval_js("""document.addEventListener('keydown', e => {
                window.cancelled = e.defaultPrevented;
            }, {once: true})""")
            await self.cdp.send("Input.dispatchKeyEvent", dict(event, type="keyDown", text=key))
            await self.cdp.send("Input.dispatchKeyEvent", dict(event, type="keyUp"))
            self.assertEqual(await self.cdp.eval_js("window.cancelled"), expected is not None)
            if expected:
                await self.wait(f"location.hash === '#thread/{expected}' && !q('#app[data-project-load]')"
                                " && q('#composer-wrap').checkVisibility()")

        await self.click("#btn-new-project")
        await self.visible("#modal-project")
        await bracket("Right", None, composer=False)
        await self.click("#modal-project .modal-close")
        self.assertEqual(await self.cdp.eval_js("location.hash"), f"#thread/{other}")
        await bracket("Right", overview)
        await bracket("Left", last)
        await bracket("Right", overview)
        await bracket("Right", middle)
        await bracket("Left", overview)
        await self.click("#btn-project-switcher")
        await bracket("Left", last, mac=False, composer=False)
        await self.wait("q('#project-switcher-popover').classList.contains('hidden')")
        await bracket("Right", overview, mac=False)
        self.assertEqual(await self.cdp.eval_js("window.insertions"), [])
        await self.open(thread=other)
        await bracket("Left", last)

    async def test_svp_priority_and_warm_navigation(self):
        desk = self.new_project("Overview")
        pid = desk["project"]["id"]
        tid = self.api(f"/api/projects/{pid}/coordinators", "POST", {"title": "Briefings"})["thread"]["id"]
        self.seed_unread_transcript(tid, [("brief", "assistant", "The orchard survey is ready.", [])])
        pins = [self.new_project(f"Garden {i:02d}") for i in range(18)]
        for pin in pins:
            self.api(f"/api/projects/{pin['project']['id']}", "PATCH", {"pinned": True})
        source = pins[0]
        original = source["coordinator"]["id"]
        self.seed_unread_transcript(original, [("start", "assistant", "Seed inventory", [])])
        await self.enable_svp(tid)
        saved = [p["id"] for p in self.api("/api/projects")["projects"] if p["pinned"]]
        await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": """
            const request = window.fetch.bind(window);
            window.calls = [];
            window.holds = [];
            window.fetch = async (url, opts) => {
                calls.push([url, opts?.method || 'GET', opts?.priority]);
                const response = await request(url, opts);
                if (window.block?.includes(url)) await new Promise(resolve => holds.push(resolve));
                return response;
            };
        """})
        await self.open(thread=original)
        await self.wait("q('#pinned-projects-list > :first-child #svp-link')?.checkVisibility()")
        rows = "[...document.querySelectorAll('.pinned-project-row')].map(row => row.dataset.projectId)"
        self.assertEqual(await self.cdp.eval_js(rows), [pid] + saved)
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#svp-link').href"),
                         f"{self.base}/?project={pid}#thread/{tid}")
        await self.fill("#composer-input", "Check the seed trays")
        summary = f"/api/projects/{pid}?summary=1"
        thread = f"/api/threads/{tid}"
        await self.wait("calls.filter(([url,,p]) => p === 'low' && url.endsWith('?summary=1')).length >= 6")
        await self.cdp.eval_js("import('./static/app/state.js').then(m => { window.svpState = m.state })")
        await self.wait("svpState.svp.preview?.messages.length")
        calls = await self.cdp.eval_js("calls")
        summaries = [url for url, _, priority in calls if priority == "low" and url.endswith("?summary=1")]
        self.assertEqual((summaries[0], len(summaries)), (summary, 6))
        self.assertEqual([(url, method) for url, method, _ in calls if url.startswith(thread)], [(thread, "GET")])
        await self.cdp.eval_js(f"window.block = {json.dumps([summary, thread])}")
        await self.cdp.eval_js("document.querySelector('.sidebar-scroll').scrollTop = 30")
        await self.click("#svp-link")
        await self.wait("window.holds?.length === 2 && q('#svp-link[aria-current=true]')")
        await self.wait(f"location.hash === '#thread/{tid}' && q('#message-list').innerText.includes('orchard survey')")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('.sidebar-scroll').scrollTop"), 30)
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#composer-input').value"), "")
        await self.fill("#composer-input", "Review the survey")
        await self.cdp.eval_js("history.back()")
        await self.wait(f"location.hash === '#thread/{original}' && q('#message-list').innerText.includes('Seed inventory')"
                        " && q('#composer-input').value === 'Check the seed trays'")
        await self.cdp.eval_js("window.block = []; holds.forEach(release => release())")
        await self.wait("!q('#app[data-project-load]') && !q('#message-list').innerText.includes('orchard survey')")
        await self.cdp.eval_js("history.forward()")
        await self.wait(f"location.hash === '#thread/{tid}' && !q('#app[data-project-load]')"
                        " && q('#message-list').innerText.includes('orchard survey')"
                        " && q('#composer-input').value === 'Review the survey'")
        self.assertEqual(saved, [p["id"] for p in self.api("/api/projects")["projects"] if p["pinned"]])
        self.api(f"/api/projects/{pid}", "PATCH", {"pinned": True})
        await self.wait("q('#pinned-projects-list > :first-child .pinned-project-unpin')")
        self.assertEqual(await self.cdp.eval_js(rows), [pid] + saved)
        await self.cdp.set_viewport(390, 844, mobile=True)
        await self.cdp.eval_js("window.TerraceI18n.setLang('zh')")
        await self.open_phone_sidebar()
        await self.wait("q('#svp-link').innerText.includes('全部项目') && q('#sidebar').scrollWidth <= q('#sidebar').clientWidth")
        await self.click("#svp-link", touch=True)
        await self.wait("!q('#sidebar.open') && q('#message-list').innerText.includes('orchard survey')")

    async def hold_svp_responses(self, pid, tid, *, same_project=False):
        # Hold completed reads, so no later write can appear in the response.
        await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": f"""
            const request = window.fetch.bind(window);
            window.calls = [];
            window.gates = {{}};
            window.fetch = async (url, opts) => {{
                const kind = url === '/api/projects/{pid}?summary=1' ? 'Summary'
                    : url === '/api/threads/{tid}' ? 'Thread' : '';
                if (kind === 'Summary' && {json.dumps(same_project)} && !window.ready) return request(url, opts);
                if (!kind || (opts?.method || 'GET') !== 'GET') return request(url, opts);
                const key = (opts?.priority === 'low' ? 'old' : 'fresh') + kind;
                calls.push(key);
                const response = await request(url, opts);
                if (!gates[key]) await new Promise(resolve => gates[key] = resolve);
                return response;
            }};
        """})

    async def test_svp_inflight_and_same_project(self):
        desk = self.new_project("Overview")
        pid, tid = desk["project"]["id"], desk["coordinator"]["id"]
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Field notes", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        other = self.new_project("Garden")["coordinator"]["id"]
        self.seed_unread_transcript(tid, [("note", "assistant", "Spring planting schedule", [])])
        await self.enable_svp(tid)
        await self.hold_svp_responses(pid, tid)
        await self.open(thread=other)
        await self.wait("gates.oldThread && gates.oldSummary")
        await self.cdp.eval_js(f"""import('./static/app/state.js').then(m => {{
            window.desk = m.state.svp;
            window.oldReads = Promise.all([desk.inFlight, m.projectSnapshotInFlight.get('{pid}')]);
        }})""")
        self.set_reply("Fresh orchard survey")
        async with self.websocket() as ws:
            self.api(f"/api/threads/{tid}/messages", "POST", {"content": "Check the orchard"})
            await self.event(ws, "message.done", lambda d: d["thread_id"] == tid)
            await self.event(ws, "thread.updated", lambda d: (
                d["thread"]["id"] == tid and d["thread"]["status"] != "running"
            ))
        await self.focus("#svp-link")
        await self.press("Enter", 13)
        await self.wait("gates.freshSummary && q('#app[data-project-placeholder]') && q('#svp-link[aria-current=true]')")
        await self.click("#svp-link")
        await self.cdp.eval_js("gates.freshSummary()")
        await self.wait("gates.freshThread && !q('#app[data-project-placeholder]') && q('#app[data-project-load]')")
        # Check the summary before the foreground thread response can repair it.
        status = f"#coordinator-slot [data-thread-id='{tid}'] .status-dot.done"
        await self.visible(status)
        await self.cdp.eval_js("gates.freshThread()")
        await self.wait("!q('#app[data-project-load]') && q('#message-list').innerText.includes('Fresh orchard survey')")
        await self.cdp.eval_js("gates.oldSummary(); gates.oldThread(); oldReads.then(() => true)")
        self.assertFalse(await self.cdp.eval_js("Boolean(desk.preview)"))
        await self.visible(status)
        self.assertIn("Fresh orchard survey", await self.cdp.eval_js("document.querySelector('#message-list').innerText"))
        self.assertCountEqual(await self.cdp.eval_js("calls"), ["oldSummary", "oldThread", "freshSummary", "freshThread"])

        await self.click(f"#worker-list [data-thread-id='{worker}']")
        await self.wait(f"location.hash === '#thread/{worker}'")
        await self.focus("#svp-link")
        await self.press(" ", 32)
        await self.wait(f"location.hash === '#thread/{tid}' && !q('#worker-pane').checkVisibility()"
                        " && q('#message-list').innerText.includes('Spring planting')")

    async def test_svp_same_project_prefetch_before_foreground_response(self):
        desk = self.new_project("Overview")
        pid, tid = desk["project"]["id"], desk["coordinator"]["id"]
        other = self.api(f"/api/projects/{pid}/coordinators", "POST", {"title": "Garden"})["thread"]["id"]
        self.seed_unread_transcript(tid, [("note", "assistant", "Old survey", [])])
        await self.enable_svp(tid)
        await self.hold_svp_responses(pid, tid, same_project=True)
        await self.open(thread=other)
        await self.wait("gates.oldThread")
        await self.cdp.eval_js("window.ready = true")
        self.seed_unread_transcript(tid, [("update", "assistant", "New survey", [])])
        await self.click("#svp-link")
        await self.wait(f"location.hash === '#thread/{tid}' && gates.freshThread && gates.freshSummary")
        await self.cdp.eval_js("gates.oldThread()")
        self.set_reply("Later orchard reply")
        self.api(f"/api/threads/{tid}/messages", "POST", {"content": "Check the orchard"})
        await self.wait("q('#message-list').innerText.includes('Later orchard reply')")
        await self.cdp.eval_js("gates.freshThread(); gates.freshSummary()")
        await self.wait("q('#message-list').innerText.includes('New survey')")
        shown = await self.cdp.eval_js("document.querySelector('#message-list').innerText")
        for text in ("Old survey", "New survey", "Later orchard reply"):
            self.assertEqual(shown.count(text), 1, shown)
        self.assertCountEqual(await self.cdp.eval_js("calls"), ["oldThread", "freshSummary", "freshThread"])

    async def test_svp_removed_while_refreshing(self):
        desk = self.new_project("Overview")
        pid, tid = desk["project"]["id"], desk["coordinator"]["id"]
        other = self.new_project("Garden")["coordinator"]["id"]
        self.seed_unread_transcript(tid, [("plan", "assistant", "Old survey", [])])
        self.seed_unread_transcript(other, [("seeds", "assistant", "Seed inventory", [])])
        await self.enable_svp(tid)
        await self.open(thread=other)
        await self.cdp.eval_js(f"""(async () => {{
            const request = window.fetch.bind(window);
            const data = await import('./static/app/data.js');
            window.refreshList = data.refreshProjects;
            window.fetch = async (url, opts) => {{
                const response = await request(url, opts);
                if (url === '/api/threads/{tid}' && opts?.priority !== 'low')
                    await new Promise(resolve => window.resume = resolve);
                if (url === '/api/projects' && window.revoked) {{
                    const list = await response.json();
                    delete list.svp;
                    list.projects = list.projects.filter(p => p.id !== '{pid}');
                    return Response.json(list);
                }}
                return response;
            }};
        }})()""")
        await self.click("#svp-link")
        await self.wait("window.resume && q('#svp-link[aria-current=true]')")
        await self.cdp.eval_js("window.revoked = true; refreshList()")
        await self.wait("!q('#svp-link') && q('#pinned-projects-section').hidden")
        await self.cdp.eval_js("resume()")
        await self.wait(f"location.hash === '#thread/{other}' && !q('#app[data-project-load]')"
                        " && q('#message-list').innerText.includes('Seed inventory')")
        self.assertFalse(await self.cdp.eval_js("document.body.innerText.includes('Old survey')"))
