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
                        "q('#project-load-status .load-pill').checkVisibility() && "
                        "getComputedStyle(q('#project-load-status .load-pill')).opacity === '1'")
        metrics = await self.cdp.eval_js("""(() => {
            const q = s => document.querySelector(s);
            const track = q('.main-pane:not([hidden]) > .load-track').getBoundingClientRect();
            const pill = q('#project-load-status .load-pill').getBoundingClientRect();
            const footer = q('#composer-wrap');
            const bottom = (footer.checkVisibility() ? footer.getBoundingClientRect().top :
                q('.main-pane:not([hidden])').getBoundingClientRect().bottom);
            const label = q('#project-load-label');
            return [
                q('#project-load-status').role, q('#project-load-status').ariaLive,
                label.innerText, getComputedStyle(label).clipPath, label.offsetWidth > 50,
                track.height, track.top === q('.main-pane:not([hidden]) .chat-header').getBoundingClientRect().bottom,
                pill.top >= track.bottom && pill.left >= track.left && pill.right <= track.right && bottom - pill.bottom === 8,
                getComputedStyle(q('.main-pane:not([hidden]) > .load-track'), '::before').animationName,
                getComputedStyle(q('#project-load-status .load-orb')).animationName,
                getComputedStyle(q('#project-load-status .load-pill')).pointerEvents,
                q('#message-list').ariaBusy,
            ];
        })()""")
        animations = ["none", "none"] if reduced else ["loadSweep", "loadOrbit"]
        self.assertEqual(metrics, ["status", "polite", label, "none", True, 3, True, True, *animations, "none", "true"])

    async def check_idle(self):
        await self.wait("!q('#app').dataset.projectLoad && !q('.project-load-status:not([hidden])') && "
                        "!q('.message-list[aria-busy=true]') && !q('.project-load-status .load-elapsed:not(:empty)') && "
                        "getComputedStyle(q('#message-list')).opacity === '1'")

    async def verify_snapshot(self, mobile):
        tid = await self.open_cached(mobile)
        self.assertEqual(await self.cdp.eval_js(
            "getComputedStyle(document.querySelector('#messages-container')).paddingTop"
        ), "12px" if mobile else "16px")
        # A list can keep its own top while padding moves the actual tap target.
        position = """['#message-list', '#message-list > :first-child'].map(
            selector => document.querySelector(selector).getBoundingClientRect().top)"""
        idle_tops = await self.cdp.eval_js(position)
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
        self.assertEqual(await self.cdp.eval_js(position), idle_tops)
        await self.cdp.eval_js("window.advanceLoad(); window.releaseProjects()")
        await self.wait("window.releaseThread && q('#load-elapsed').textContent.endsWith('s')")
        await self.cdp.eval_js("window.TerraceI18n.setLang('zh')")
        await self.check_status("refreshing", "正在同步最新消息…")
        await self.cdp.eval_js("window.releaseThread()")
        await self.check_idle()
        self.assertEqual(await self.cdp.eval_js(position), idle_tops)

    async def test_mobile_cached_boot(self):
        await self.verify_snapshot(True)

    async def test_desktop_cached_boot(self):
        await self.verify_snapshot(False)

    async def test_mobile_failed_boot_retry_and_socket_snapshot(self):
        await self.open_cached(True)
        await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": """
            // Keep boot's ws.hello from starting a snapshot before the manual retry.
            const NativeWebSocket = window.WebSocket;
            window.WebSocket = new Proxy(NativeWebSocket, {
                construct: () => ({
                    readyState: NativeWebSocket.CONNECTING,
                    close() { this.readyState = NativeWebSocket.CLOSED; },
                }),
            });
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
        await self.cdp.eval_js("""
            window.WebSocket = NativeWebSocket;
            window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true }));
        """)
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
        self.assertEqual(await self.skeleton_offset("#coordinator-pane"), 64)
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

    async def skeleton_offset(self, pane):
        return await self.cdp.eval_js("""(() => {
            const pane = document.querySelector('%s');
            const block = [...pane.querySelectorAll('.project-message-skeleton')].find(s => s.checkVisibility());
            return block.getBoundingClientRect().top - pane.querySelector('.chat-header').getBoundingClientRect().bottom;
        })()""" % pane)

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
        self.assertEqual(await self.skeleton_offset("#worker-pane"), 64)
        await self.cdp.eval_js("window.releaseWorker()")
        await self.visible(".thread-load-error button")
        await self.check_idle()
        await self.click(".thread-load-error button", touch=True)
        await self.wait("!q('.thread-load-error, .thread-loading')")
        await self.check_idle()

    async def hold_refresh(self, pane="coordinator"):
        # Hold a completed GET so a subsequent deletion cannot turn it into a 404.
        await self.cdp.eval_js("""(async () => {
            const {conversationPanes} = await import('./static/app/state.js');
            const {hydratePane} = await import('./static/app/navigation.js');
            const pane = conversationPanes.%s;
            delete window.resumeRead;
            const fetchNow = window.fetch;
            window.fetch = async (url, opts) => {
                const response = await fetchNow(url, opts);
                if (url === '/api/threads/' + pane.activeThreadId) {
                    window.fetch = fetchNow;
                    await new Promise(resolve => window.resumeRead = resolve);
                }
                return response;
            };
            window.readDone = hydratePane(pane, pane.activeThreadId);
        })()""" % pane)
        await self.wait("window.resumeRead && q('#app').dataset.projectLoad === 'refreshing'")

    async def transcript_geometry(self):
        return await self.cdp.eval_js("""[...document.querySelectorAll('.main-pane:not([hidden])')].map(pane => {
            const box = pane.querySelector('.messages-container');
            const list = pane.querySelector('.message-list').getBoundingClientRect();
            return [box.scrollHeight, box.clientHeight, box.scrollTop, list.x, list.y, list.width, list.height];
        })""")

    async def check_overlays(self, *busy):
        await self.wait("""[...document.querySelectorAll('.project-load-status:not([hidden]) .load-pill')]
            .every(pill => getComputedStyle(pill).opacity === '1')""")
        metrics = await self.cdp.eval_js("""[...document.querySelectorAll('.main-pane:not([hidden])')].map(pane => {
            const rect = selector => pane.querySelector(selector).getBoundingClientRect();
            const bounds = pane.getBoundingClientRect();
            const pill = rect('.load-pill');
            const track = rect(':scope > .load-track');
            const jump = rect('.btn-scroll-bottom');
            const bottom = rect('.messages-container').bottom;
            return [
                pane.id, pane.querySelector('.message-list').ariaBusy,
                track.height, pill.height > 0, jump.height > 0,
                !pill.height || (
                    track.left === bounds.left && track.right === bounds.right &&
                    track.top === rect('.chat-header').bottom &&
                    Math.abs(pill.left + pill.right - bounds.left - bounds.right) < 1 &&
                    pill.left >= bounds.left && pill.right <= bounds.right &&
                    bottom === rect('.composer-wrap').top && bottom - pill.bottom <= 54 &&
                    pill.bottom < jump.top && pill.top >= rect('.messages-container').top
                ),
            ];
        })""")
        for pane, *values in metrics:
            active = pane in busy
            self.assertEqual(values, ["true" if active else None, 3 if active else 0, active, True, True], pane)
        self.assertEqual({row[0] for row in metrics if row[3]}, set(busy))

    async def test_split_pane_refresh_and_snapshot(self):
        project = self.new_project("Orchard")
        pid, coord = project["project"]["id"], project["coordinator"]["id"]
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Field survey", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        for tid, topic in [(coord, "Harvest schedule"), (worker, "Field notes")]:
            self.seed_unread_transcript(tid, [
                (f"msg_{tid}_{i}", "assistant", f"### {topic} · Row {i + 1}\n\nThe fruit is ready to sample.", [])
                for i in range(16)
            ])
        await self.open(thread=worker)
        await self.wait("q('#app.has-conversation-split')")
        for width in (1440, 1024):
            await self.cdp.set_viewport(width, 900)
            for name in ("coordinator", "worker"):
                await self.scroll_chat_to(180, f"#{name}-pane .messages-container")
                await self.visible(f"#{name}-pane .btn-scroll-bottom:not(.hidden)")
            idle = await self.transcript_geometry()
            for name in ("worker", "coordinator"):
                await self.hold_refresh(name)
                await self.check_overlays(f"{name}-pane")
                self.assertEqual(await self.transcript_geometry(), idle)
                await self.cdp.eval_js("window.resumeRead(); window.readDone")
                await self.check_idle()
                self.assertEqual(await self.transcript_geometry(), idle)
            await self.cdp.eval_js("""import('./static/app/loading.js').then(({beginSnapshotSync}) => {
                window.finishSync = beginSnapshotSync();
            })""")
            await self.check_overlays("coordinator-pane", "worker-pane")
            await self.wait("q('#project-load-status').ariaLive === 'polite' && "
                            "q('#worker-project-load-status').ariaLive === 'off'")
            self.assertEqual(await self.transcript_geometry(), idle)
            await self.cdp.eval_js("window.finishSync(() => window.finishSync())")
            await self.wait("document.querySelectorAll('.project-load-status[role=alert]').length === 1")
            await self.click("#worker-btn-project-retry")
            await self.check_idle()
            self.assertEqual(await self.transcript_geometry(), idle)

    async def test_worker_refresh_at_bottom_and_composer_menus(self):
        repo = self.scan / "orchard"
        repo.mkdir()
        self.git(repo, "init", "-q", "-b", "main")
        self.git(repo, "-c", "user.name=Terrace Fixture", "-c", "user.email=fixture@example.invalid",
                 "commit", "-qm", "Start survey", "--allow-empty")
        project = self.api("/api/projects", "POST", {"name": "Orchard", "workspace_path": str(repo)})
        pid = project["project"]["id"]
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Field survey", "workspace_mode": "worktree", "auto_start": False,
        })["thread"]["id"]
        self.seed_unread_transcript(worker, [
            (f"msg_{i}", "assistant", f"### Field notes · Row {i + 1}\n\nThe fruit is ready to sample.", [])
            for i in range(16)
        ])
        await self.open(thread=worker)
        await self.visible("#worker-git-bar-menu-btn")
        await self.scroll_chat_to(180, "#worker-messages-container")
        await self.visible("#worker-btn-scroll-bottom:not(.hidden)")
        await self.hold_refresh("worker")
        await self.wait("getComputedStyle(q('#worker-pane .load-pill')).bottom === '52px'")
        await self.click("#worker-btn-scroll-bottom")
        await self.wait("!q('#worker-btn-scroll-bottom').checkVisibility() && "
                        "getComputedStyle(q('#worker-pane .load-pill')).bottom === '8px'")
        layer = "getComputedStyle(q('#worker-project-load-status')).zIndex"
        await self.wait(f"{layer} === '21' && getComputedStyle(q('#worker-composer-wrap')).zIndex === '20'")
        await self.wait("['.header-actions-menu', '.worker-threads-popover', '.modal-backdrop'].every("
                        "s => Number(getComputedStyle(q(s)).zIndex) > 21)")
        await self.fill("#worker-composer-input", "/")
        await self.visible("#worker-composer-slash-menu")
        await self.wait(f"{layer} === '2'")
        await self.click("#worker-btn-runtime-picker")
        await self.visible("#worker-runtime-picker-menu")
        await self.wait(f"{layer} === '2' && !q('#worker-composer-slash-menu').checkVisibility()")
        await self.press("Escape", 27)
        await self.wait(f"{layer} === '21'")
        await self.click("#worker-git-bar-menu-btn")
        await self.visible("#worker-git-bar-menu")
        await self.wait(f"{layer} === '2'")
        await self.click("#worker-git-bar-menu-btn")
        await self.wait(f"{layer} === '21'")
        await self.cdp.eval_js("window.resumeRead(); window.readDone")
        await self.check_idle()

    async def test_mobile_worker_inherits_snapshot_retry(self):
        pid = self.new_project("Orchard")["project"]["id"]
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Field survey", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        await self.open(390, 844, mobile=True, thread=worker)
        await self.cdp.send("Emulation.setSafeAreaInsetsOverride", {"insets": {"bottom": 34}})
        await self.cdp.eval_js("""import('./static/app/loading.js').then(({beginSnapshotSync}) => {
            const finish = beginSnapshotSync(() => finish());
        })""")
        await self.wait("q('#coordinator-pane').hidden && q('#worker-pane #project-load-status')?.role === 'alert' && "
                        "q('#project-load-status').ariaLive === 'assertive' && "
                        "q('#worker-pane #btn-project-retry')?.checkVisibility()")
        await self.wait("Number(getComputedStyle(q('.sidebar')).zIndex) > 21 && "
                        "getComputedStyle(q('#project-load-status .load-pill')).bottom === '8px'")
        await self.cdp.eval_js("document.querySelector('#composer-wrap').classList.add('hidden')")
        await self.wait("getComputedStyle(q('#project-load-status .load-pill')).bottom === '42px'")
        await self.click("#btn-project-retry", touch=True)
        await self.check_idle()

    async def test_mobile_refresh_above_jump_button(self):
        await self.open_long_read_conversation(390, 844, mobile=True)
        await self.wheel_up_in_chat()
        await self.cdp.eval_js("document.documentElement.dataset.theme = 'dark'")
        idle = await self.transcript_geometry()
        await self.hold_refresh()
        await self.check_overlays("coordinator-pane")
        self.assertEqual(await self.transcript_geometry(), idle)
        await self.cdp.eval_js("window.resumeRead(); window.readDone")
        await self.check_idle()
        self.assertEqual(await self.transcript_geometry(), idle)

    async def check_deleted_during_refresh(self, *, project):
        created = self.new_project("Meadow")
        pid = created["project"]["id"]
        tid = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Survey", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        await self.open(390, 844, mobile=True, thread=tid)
        await self.check_idle()
        await self.cdp.eval_js("""(() => {
            const later = window.setTimeout, cancel = window.clearTimeout;
            window.setTimeout = (fn, delay, ...args) => {
                if (delay === 3500) {
                    window.tick = fn;
                    return -1;
                }
                const id = later(fn, delay, ...args);
                if (fn === window.tick) window.elapsedTimer = id;
                return id;
            };
            window.clearTimeout = id => {
                if (id && id === window.elapsedTimer) window.elapsedCancelled = true;
                cancel(id);
            };
        })()""")
        await self.hold_refresh("worker")
        await self.cdp.eval_js("window.tick()")
        await self.wait("window.elapsedTimer && q('#load-elapsed').textContent && "
                        "getComputedStyle(q('#message-list')).opacity === '0.76'")
        self.api(f"/api/projects/{pid}" if project else f"/api/threads/{tid}", "DELETE")
        await self.wait("window.elapsedCancelled")
        await self.check_idle()
        await self.cdp.eval_js("window.resumeRead(); window.readDone")
        await self.check_idle()

    async def test_mobile_delete_thread_during_refresh(self):
        await self.check_deleted_during_refresh(project=False)

    async def test_mobile_delete_project_during_refresh(self):
        await self.check_deleted_during_refresh(project=True)

    async def test_offline_retry_stays_visible_until_handshake(self):
        await self.open_cached(True)
        # Fail automatic connection attempts before open. Observe attribute
        # mutations as well as frames so even a brief Retry flicker is caught.
        await self.cdp.eval_js("""import('./static/app/state.js').then(({state}) => {
            window.attempts = [];
            window.WebSocket = class extends EventTarget {
                static CONNECTING = 0; static OPEN = 1; static CLOSED = 3;
                readyState = 0;
                constructor() { super(); attempts.push(this); }
                close() { this.readyState = 3; this.onclose(); }
                send() {}
            };
            state.wsRetryMs = 10;
            state.ws.close();
        })""")
        await self.wait("window.attempts.length === 1")
        await self.visible("#btn-project-retry")
        await self.cdp.eval_js("""(() => {
            window.changes = [];
            const status = document.querySelector('#project-load-status');
            const observer = new MutationObserver(records => changes.push(...records.map(r => r.attributeName)));
            observer.observe(status, {subtree: true, attributes: true, attributeFilter: ['hidden', 'role', 'aria-live']});
            observer.observe(document.querySelector('#message-list'), {attributes: true, attributeFilter: ['aria-busy']});
            attempts[0].close();
        })()""")
        await self.wait("attempts.length === 2")
        self.assertEqual(await self.cdp.eval_js("changes"), [])
        await self.wait("q('#app').dataset.projectLoad === 'error' && q('#btn-project-retry').checkVisibility()")
        await self.cdp.eval_js("attempts[1].readyState = 1; attempts[1].onopen()")
        await self.check_status("refreshing", "Syncing latest messages…")
        await self.cdp.eval_js("attempts[1].close()")
        await self.visible("#btn-project-retry")
        await self.click("#btn-project-retry", touch=True)
        await self.check_status("refreshing", "Syncing latest messages…")

    @go_chrome_harness.with_sso
    async def test_idle_insets_and_approval_banner(self):
        (self.root / "approval-readability-mode").touch()
        tid = self.new_project("Storefront")["coordinator"]["id"]
        await self.open(thread=tid)
        self.api(f"/api/threads/{tid}/messages", "POST", {"content": "Request verbose storefront update"})
        await self.visible("#attention-approval .approval-card")
        await self.check_idle()
        position = """['#attention-banner', '#messages-container'].map(
            selector => document.querySelector(selector).getBoundingClientRect().top)"""
        for width, height, mobile, inset in [(1440, 900, False, "16px"), (390, 844, True, "12px")]:
            await self.cdp.set_viewport(width, height, mobile=mobile)
            self.assertEqual(await self.cdp.eval_js("""[
                getComputedStyle(document.querySelector('#attention-banner')).marginTop,
                getComputedStyle(document.querySelector('#messages-container')).paddingTop
            ]"""), ["8px", inset])
            idle_tops = await self.cdp.eval_js(position)
            await self.hold_refresh()
            await self.wait("q('.load-pill').getBoundingClientRect().top >= q('#attention-banner').getBoundingClientRect().bottom")
            self.assertEqual(await self.cdp.eval_js(position), idle_tops)
            await self.cdp.eval_js("window.resumeRead(); window.readDone")
            await self.check_idle()
            self.assertEqual(await self.cdp.eval_js(position), idle_tops)

    async def test_load_status_stops_before_notes(self):
        created = self.new_project("Meadow")
        pid = created["project"]["id"]
        await self.open(2048, 1000, thread=created["coordinator"]["id"])
        await self.click("#btn-toggle-notes")
        await self.wait("q('#app.has-notes-pane') && !q('#app.has-conversation-split')")
        for right_pane in ("coordinator", "worker"):
            if right_pane == "worker":
                wid = self.api(f"/api/projects/{pid}/threads", "POST", {
                    "title": "Survey", "workspace_mode": "shared", "auto_start": False,
                })["thread"]["id"]
                row = f'#worker-list [data-thread-id="{wid}"]'
                await self.visible(row)
                await self.click(row)
                await self.wait("q('#app.has-conversation-split.has-notes-pane')")
                await self.check_idle()
            await self.hold_refresh(right_pane)
            await self.wait(f"q('#notes-pane').checkVisibility() && q('#{right_pane}-pane .load-pill').checkVisibility()")
            self.assertTrue(await self.cdp.eval_js("""(() => {
                const rect = s => document.querySelector(s).getBoundingClientRect();
                const pane = '#%s-pane';
                const track = rect(pane + ' > .load-track');
                const pill = rect(pane + ' .load-pill');
                return track.left === rect(pane).left && track.right === rect(pane).right &&
                    pill.left >= track.left && pill.right <= track.right && track.right < rect('#notes-pane').left;
            })()""" % right_pane))
            await self.cdp.eval_js("window.resumeRead(); window.readDone")
            await self.check_idle()
