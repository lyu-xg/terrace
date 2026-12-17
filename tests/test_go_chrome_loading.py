"""Loading feedback while the actual boot, switch and socket reads are pending."""

import sqlite3
from contextlib import closing

from tests import go_chrome_harness


class GoChromeLoadingTest(go_chrome_harness.GoChromeTest):
    async def open_cached(self, mobile):
        created = self.new_project("Orchard")
        pid, tid = created["project"]["id"], created["coordinator"]["id"]
        self.api(f"/api/projects/{pid}", "PATCH", {"theme_color": "pine"})
        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            db.execute(
                "INSERT INTO messages (id,thread_id,role,author_label,content,tool_calls_json,usage_json,status,created_at)"
                " VALUES (?,?,'user','You',?,'[]','{}','done','2026-12-05T10:00:00Z')",
                (f"msg_{tid}", tid, "Review the orchard survey."),
            )
        width, height = (390, 844) if mobile else (1440, 900)
        await self.open(width, height, mobile=mobile, thread=tid)
        await self.wait(
            "localStorage.getItem('terrace_boot_snapshot_v1') && "
            f"localStorage.getItem('terrace_cache_{tid}') && !q('#app').dataset.projectLoad"
        )
        return tid

    async def check_status(self, phase, label, *, reduced=False):
        await self.wait(f"q('#app').dataset.projectLoad === '{phase}' && "
                        "q('.load-pill').checkVisibility() && getComputedStyle(q('.load-pill')).opacity === '1'")
        metrics = await self.cdp.eval_js("""(() => {
            const q = s => document.querySelector(s);
            const track = q('.load-track').getBoundingClientRect();
            const pill = q('.load-pill').getBoundingClientRect();
            const label = q('#project-load-label');
            return [
                q('#project-load-status').role, q('#project-load-status').ariaLive,
                label.innerText, getComputedStyle(label).clipPath, label.offsetWidth > 50,
                track.height, track.top === q('.main-pane:not([hidden]) .chat-header').getBoundingClientRect().bottom,
                pill.top >= track.bottom && pill.left >= track.left && pill.right <= track.right,
                getComputedStyle(q('.load-track'), '::before').animationName,
                getComputedStyle(q('.load-orb')).animationName,
                getComputedStyle(q('.load-pill')).pointerEvents,
                q('#message-list').ariaBusy,
            ];
        })()""")
        animations = ["none", "none"] if reduced else ["loadSweep", "loadOrbit"]
        self.assertEqual(metrics, ["status", "polite", label, "none", True, 3, True, True, *animations, "none", "true"])

    async def check_idle(self):
        await self.wait("!q('#app').dataset.projectLoad && q('#project-load-status').hidden && "
                        "!q('.message-list[aria-busy=true]') && !q('#load-elapsed').textContent && "
                        "getComputedStyle(q('#message-list')).opacity === '1'")

    async def verify_snapshot(self, mobile):
        tid = await self.open_cached(mobile)
        # Gate both stages independently. Drive only the elapsed cue's first
        # tick so neither browser scheduling nor a wall-clock sleep is needed.
        await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": """
            const realTimeout = window.setTimeout;
            window.setTimeout = (fn, ms, ...args) => {
                if (ms !== 3500) return realTimeout(fn, ms, ...args);
                window.advanceLoad = () => {
                    const now = Date.now;
                    Date.now = () => now() + 6000;
                    fn();
                    Date.now = now;
                };
                return -1;
            };
            const fetchNow = window.fetch;
            window.fetch = async (path, options) => {
                if (path === '/api/projects') await new Promise(resolve => window.releaseProjects = resolve);
                if (path === '/api/threads/%s') await new Promise(resolve => window.releaseThread = resolve);
                return fetchNow(path, options);
            };
        """ % tid})
        await self.cdp.reload()
        await self.wait("window.releaseProjects && q('#message-list').innerText.includes('orchard survey')")
        await self.check_status("refreshing", "Syncing latest messages…")
        await self.wait("getComputedStyle(q('#message-list')).opacity === '0.76'")
        await self.wait("q('.load-pill').getBoundingClientRect().bottom <= q('#message-list').getBoundingClientRect().top")
        position = "document.querySelector('#message-list').getBoundingClientRect().top"
        cached_top = await self.cdp.eval_js(position)
        await self.cdp.eval_js("window.advanceLoad(); window.releaseProjects()")
        await self.wait("window.releaseThread && q('#load-elapsed').textContent.endsWith('s')")
        await self.cdp.eval_js("window.TerraceI18n.setLang('zh')")
        await self.check_status("refreshing", "正在同步最新消息…")
        await self.cdp.eval_js("window.releaseThread()")
        await self.check_idle()
        self.assertEqual(await self.cdp.eval_js(position), cached_top)

    async def test_mobile_cached_boot(self):
        await self.verify_snapshot(True)

    async def test_desktop_cached_boot(self):
        await self.verify_snapshot(False)

    async def test_mobile_failed_boot_retry_and_socket_snapshot(self):
        await self.open_cached(True)
        await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": """
            const fetchNow = window.fetch;
            let fail = true;
            window.fetch = async (path, options) => {
                if (path === '/api/projects') {
                    if (fail) {
                        fail = false;
                        throw new Error('Offline');
                    }
                    await new Promise(resolve => window.releaseProjects = resolve);
                }
                return fetchNow(path, options);
            };
        """})
        await self.cdp.reload()
        await self.wait("q('#app').dataset.projectLoad === 'error' && q('#btn-project-retry').checkVisibility()")
        await self.wait("!q('.load-track').checkVisibility() && q('#project-load-status').role === 'alert'")
        await self.click("#btn-project-retry", touch=True)
        await self.wait("window.releaseProjects")
        await self.check_status("refreshing", "Syncing latest messages…")
        await self.cdp.eval_js("window.releaseProjects(); delete window.releaseProjects")
        await self.check_idle()
        await self.cdp.eval_js("window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true }))")
        await self.wait("window.releaseProjects && q('#conn-dot.ok')")
        await self.check_status("refreshing", "Syncing latest messages…")
        await self.cdp.eval_js("window.releaseProjects()")
        await self.check_idle()

    async def test_cold_switch_motion_and_retry(self):
        other = self.new_project("Harbor")
        pid = other["project"]["id"]
        await self.open_cached(False)
        await self.cdp.eval_js(f"""
            const fetchNow = window.fetch;
            window.fetch = async (url, options) => {{
                if (url === '/api/projects/{pid}?summary=1') {{
                    window.fetch = fetchNow;
                    await new Promise(resolve => window.releaseSummary = resolve);
                    throw new Error('Offline');
                }}
                return fetchNow(url, options);
            }};
        """)
        await self.click("#btn-project-switcher")
        await self.click(f'.project-switcher-row[data-project-id="{pid}"] .project-switcher-option')
        await self.wait("window.releaseSummary && q('#app[data-project-placeholder]')")
        for reduced in (False, True):
            if reduced:
                await self.cdp.send("Emulation.setEmulatedMedia", {"features": [
                    {"name": "prefers-reduced-motion", "value": "reduce"},
                ]})
            await self.check_status("loading", "Loading project…", reduced=reduced)
            motion = "none" if reduced else "loadShimmer"
            await self.wait(f"getComputedStyle(q('#worker-list'), '::before').animationName === '{motion}' && "
                            f"getComputedStyle(q('.project-message-skeleton')).animationName === '{motion}'")
        await self.cdp.eval_js("window.releaseSummary()")
        await self.visible("#btn-project-retry")
        await self.click("#btn-project-retry")
        await self.wait("q('#project-switcher-name').innerText === 'Harbor'")
        await self.check_idle()

    async def test_mobile_cold_thread_and_retry(self):
        project = self.new_project("Garden")
        pid = project["project"]["id"]
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Survey", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        await self.open(390, 844, mobile=True, thread=project["coordinator"]["id"])
        await self.cdp.eval_js(f"""
            const fetchNow = window.fetch;
            window.fetch = async (url, options) => {{
                if (url === '/api/threads/{worker}') {{
                    window.fetch = fetchNow;
                    await new Promise(resolve => window.releaseWorker = resolve);
                    throw new Error('Offline');
                }}
                return fetchNow(url, options);
            }};
        """)
        await self.open_phone_sidebar()
        await self.click(f'#worker-list [data-thread-id="{worker}"]', touch=True)
        await self.wait("window.releaseWorker && q('#message-list .thread-loading')?.checkVisibility()")
        await self.check_status("loading", "Loading conversation…")
        await self.cdp.eval_js("window.releaseWorker()")
        await self.visible(".thread-load-error button")
        await self.check_idle()
        await self.click(".thread-load-error button", touch=True)
        await self.wait("!q('.thread-load-error, .thread-loading')")
        await self.check_idle()
