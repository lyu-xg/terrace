"""Chat mode through the embedded Go server and Chrome, using the fixture CLI."""

import base64
import json
import os
import struct
from pathlib import Path
from urllib.parse import urlsplit

from tests import go_chrome_harness


class GoChromeChatModeTest(go_chrome_harness.GoChromeTest):
    async def enter_chat(self):
        await self.click("#btn-mode-chat")
        await self.wait("location.hash.startsWith('#chat/chat_') && q('#composer-wrap').checkVisibility()")
        return await self.cdp.eval_js("location.hash.split('/')[1]")

    async def send(self, text):
        await self.fill("#composer-input", text)
        await self.wait("q('#btn-send').classList.contains('is-ready') && !q('#btn-send').disabled")
        await self.click("#btn-send")
        await self.wait("val('#composer-input') === ''")

    async def answer(self, question, response):
        self.set_reply(response, stream=True)
        await self.send(question)
        await self.wait(f"q('#message-list').innerText.includes({json.dumps(response.splitlines()[0])}) && "
                        "!q('#btn-stop').checkVisibility() && !q('#btn-compact-session').disabled")

    async def capture(self, name, width=1440, height=900):
        directory = os.getenv("TERRACE_CHAT_SCREENSHOTS")
        if not directory:
            return
        await self.cdp.eval_js("""(async () => {
            await document.fonts.ready;
            await Promise.all(document.getAnimations().filter(a => a.effect.getTiming().iterations === 1)
                .map(a => a.finished.catch(() => {})));
        })()""")
        shot = await self.cdp.send("Page.captureScreenshot", {"format": "png", "clip": {
            "x": 0, "y": 0, "width": width, "height": height,
            "scale": await self.cdp.eval_js("1 / devicePixelRatio"),
        }})
        data = base64.b64decode(shot["data"])
        self.assertEqual(struct.unpack(">II", data[16:24]), (width, height))
        root = Path(directory)
        root.mkdir(parents=True, exist_ok=True)
        (root / (name + ".png")).write_bytes(data)

    async def test_chat_search_wheel(self):
        for i in range(32):
            self.api("/api/chats", "POST", {"title": f"Atlas review {i}"})
        await self.open(1280, 720)
        await self.enter_chat()
        await self.press("k", 75, modifiers=2)
        await self.wheel_chat(240, "#chat-list")
        await self.wait("q('#chat-list').scrollTop > 0")
        await self.fill("#chat-search", "Atlas")
        await self.wait("q('#chat-list [data-group=results]') && q('#chat-list').scrollTop === 0 && "
                        "q('#chat-list').scrollHeight > q('#chat-list').clientHeight")
        await self.wheel_chat(240, "#chat-list")
        await self.wait("q('#chat-list').scrollTop > 0 && q('#chat-sidebar').scrollTop === 0")
        await self.wheel_chat(5000, "#chat-list")
        await self.wait("q('#chat-list .chat-item:last-child').getBoundingClientRect().bottom <= "
                        "q('#chat-list').getBoundingClientRect().bottom + 1")
        await self.fill("#chat-search", "Unmatched")
        await self.wait("q('#chat-list-empty').checkVisibility() && "
                        "q('#chat-list-empty').getBoundingClientRect().top < innerHeight / 2")

    async def test_chat_zero_projects_mobile(self):
        await self.open(390, 844, mobile=True)
        await self.open_phone_sidebar()
        chat = await self.enter_chat()
        await self.visible("#chat-welcome")
        self.assertFalse(await self.cdp.eval_js("!!document.querySelector('#btn-chat-websearch')"))
        self.assertTrue(self.api("/api/chats/" + chat)["thread"]["web_search"])
        await self.answer("What should I pack for a day hike?",
                          "Start with water, food and a layer for rain.\n\n"
                          "- Bring a map and save the route offline.\n- Pack sunscreen and a hat.\n"
                          "- Carry a headlamp and a small first-aid kit.")
        for theme in ("light", "dark"):
            if theme == "dark":
                await self.cdp.eval_js("localStorage.terrace_theme = 'dark'")
                await self.cdp.reload()
                await self.wait(f"location.hash === '#chat/{chat}' && q('#message-list').innerText.includes('headlamp')")
            await self.wait(f"document.documentElement.dataset.theme === '{theme}'")
            await self.wait("innerWidth === 390 && document.documentElement.scrollWidth === 390 && "
                            "q('#btn-send').getBoundingClientRect().right <= 390 && !q('#sidebar.open')")
            await self.capture("mobile-" + theme, 390, 844)
        await self.open_phone_sidebar()
        await self.visible(".chat-item.is-active")
        await self.click("#btn-mode-projects", touch=True)
        await self.wait("localStorage.terrace_mode === 'projects' && !location.hash")
        self.assertFalse(self.api("/api/projects")["projects"])

    async def test_chat_project_round_trip(self):
        project = self.new_project("Atlas")
        pid = project["project"]["id"]
        coord = project["coordinator"]["id"]
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Map routes", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        self.api(f"/api/projects/{pid}", "PATCH", {"theme_color": "rose"})
        await self.open(thread=worker)
        await self.visible("#worker-pane")
        await self.fill("#worker-composer-input", "worker draft")
        chat = await self.enter_chat()
        await self.wait("!q('#worker-pane').checkVisibility() && !document.documentElement.dataset.projectAccent")
        await self.wait("getComputedStyle(document.documentElement).getPropertyValue('--project-accent').trim() === '#27272a'")
        await self.click("#btn-mode-projects")
        await self.wait(f"location.hash === '#thread/{worker}' && q('#worker-pane').checkVisibility() && "
                        "val('#worker-composer-input') === 'worker draft' && document.documentElement.dataset.projectAccent === 'rose'")
        self.assertEqual(await self.enter_chat(), chat)
        await self.cdp.eval_js("localStorage.terrace_theme = 'dark'")
        self.cdp.network_requests.clear()
        await self.cdp.reload()
        await self.wait(f"location.hash === '#chat/{chat}' && localStorage.terrace_last_chat_id === '{chat}' && "
                        "q('#chat-welcome').checkVisibility() && q('#composer-wrap').checkVisibility()")
        await self.wait("getComputedStyle(document.documentElement).getPropertyValue('--project-accent').trim() === '#ececec'")
        self.assertFalse(any("/api/projects/" in url for _, url in self.cdp.network_requests))
        await self.cdp.eval_js(f"location.hash = '#thread/{coord}'")
        await self.wait("localStorage.terrace_mode === 'projects' && document.documentElement.dataset.projectAccent === 'rose' && "
                        "q('#active-project-title').innerText === 'Atlas'")

    async def test_chat_ipad_sidebar_swipe(self):
        await self.open(1180, 820, mobile=True)
        await self.enter_chat()
        await self.answer("Review the draft", "The draft is ready.")
        block = "#message-list .role-assistant .md-block"
        x, y = await self.point_inside(block)
        await self.swipe((x, y), (x - 50, y), (x - 110, y))
        await self.wait("document.documentElement.dataset.sidebarCollapsed === '1'")
        x, y = await self.point_inside(block)
        await self.swipe((x, y), (x + 50, y), (x + 110, y))
        await self.wait("!document.documentElement.dataset.sidebarCollapsed && !q('#composer-reply-bar').checkVisibility()")

    async def test_chat_markdown_and_copy_actions(self):
        pid = self.new_project("Atlas")["project"]["id"]
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Private route plan", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        await self.open(thread=worker)
        await self.visible("#worker-pane")
        await self.enter_chat()
        self.cdp.network_requests.clear()
        await self.answer("Show references", "References\n\n[readme](./README.md) ![chart](./chart.png) "
                          f"`{worker}` [task](thread://{worker})")
        await self.wait("q('#message-list .role-assistant .block-copy-btn') && "
                        "q('#message-list .role-user .block-copy-btn')")
        self.assertTrue(await self.cdp.eval_js("""(() => {
            const list = document.querySelector('#message-list');
            return list.innerText.includes('README.md') && !list.innerHTML.includes('Private route plan') &&
                !list.querySelector('.local-file-ref, .thread-ref-link, .block-reply-btn, .block-quick-reply-btn');
        })()"""))
        await self.cdp.eval_js("document.querySelector('#message-list .role-assistant .block-more-btn').click()")
        await self.visible(".block-more-menu .block-more-copy-full")
        await self.press("Escape", 27)
        await self.cdp.eval_js("""(() => {
            const node = document.querySelector('#message-list .role-assistant .md-block p').firstChild;
            getSelection().setBaseAndExtent(node, 0, node, node.length);
        })()""")
        await self.visible(".selection-toolbar .selection-copy")
        await self.wait("!q('.selection-reply, .selection-quick-reply')")
        self.assertFalse(any("/api/projects/" in url for _, url in self.cdp.network_requests))

    async def test_chat_rename_focus(self):
        await self.open()
        await self.enter_chat()
        for theme in ("light", "dark"):
            if theme == "dark":
                await self.cdp.eval_js("localStorage.terrace_theme = 'dark'")
                await self.cdp.reload()
            await self.wait(f"document.documentElement.dataset.theme === '{theme}' && q('.chat-item.is-active')")
            await self.click(".chat-item-more")
            await self.click("#chat-menu-rename")
            await self.click(".chat-item > .chat-item-rename")
            await self.wait("document.activeElement === q('.chat-item-rename') && !document.activeElement.closest('button') && "
                            "!q('.chat-item-main').checkVisibility() && !q('.chat-item-more').checkVisibility() && "
                            "q('.chat-item-rename').offsetWidth <= q('.chat-item').clientWidth")
            await self.press("Escape", 27)
            await self.wait("!q('.chat-item-rename') && q('.chat-item-main').checkVisibility() && q('.chat-item-more').checkVisibility()")

    async def test_chat_stream_lifecycle(self):
        await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": """
          window.chatEvents = [];
          window.WebSocket = class extends WebSocket {
            constructor(...args) {
              super(...args);
              if (new URL(this.url).pathname === '/ws/chat') {
                window.chatSocket = this;
                this.addEventListener('message', e => {
                  if (e.data.startsWith('{')) chatEvents.push(JSON.parse(e.data).type);
                });
              }
            }
          };
        """})
        await self.open()
        chat = await self.enter_chat()
        await self.click("#btn-chat-new")
        self.assertEqual(len(self.api("/api/chats")["threads"]), 1)
        self.set_reply("Evergreen forests", stream=True, hold=True)
        await self.send("Where do pines grow?")
        await self.wait("chatEvents.includes('message.delta') && q('#message-list').innerText.includes('Evergreen') && "
                        "q('#active-thread-title').innerText === 'Where do pines grow?' && q('#btn-chat-promote').disabled")
        await self.send("Which species?")
        await self.visible("[data-queue-delete]")
        await self.click("#btn-stop")
        await self.wait("!q('#btn-stop').checkVisibility()")
        await self.cdp.reload()
        await self.wait("q('[data-queue-delete]') && q('#btn-compact-session').disabled && !q('#btn-stop').checkVisibility()")
        await self.click("[data-queue-delete]")
        await self.wait("!q('[data-queue-delete]') && !q('#btn-compact-session').disabled")
        await self.answer("What about juniper?", "Juniper is another conifer.")
        await self.click(".chat-item-more")
        await self.click("#chat-menu-rename")
        await self.fill(".chat-item-rename", "Trees")
        await self.press("Enter", 13)
        await self.wait("q('#active-thread-title').innerText === 'Trees'")
        for pinned in ("true", "false"):
            await self.click(".chat-item-more")
            await self.click("#chat-menu-pin")
            await self.wait(f"q('.chat-item').classList.contains('is-pinned') === {pinned}")
        await self.fill("#chat-search", "juniper")
        await self.visible(".chat-item-snippet")
        await self.press("Escape", 27)
        await self.cdp.eval_js("window.oldSocket = chatSocket; chatSocket.close()")
        self.api("/api/chats/" + chat, "PATCH", {"title": "Conifers"})
        await self.wait("chatSocket !== oldSocket && chatSocket.readyState === 1 && q('#active-thread-title').innerText === 'Conifers'")
        await self.cdp.eval_js("document.querySelector('#chat-search').focus()")
        await self.press("N", 78, modifiers=1 | 8)
        self.assertTrue(await self.cdp.eval_js(
            f"location.hash === '#chat/{chat}' && document.activeElement.id === 'chat-search'"))
        await self.cdp.eval_js("document.activeElement.blur()")
        await self.press("N", 78, modifiers=1 | 8)
        await self.wait(f"location.hash !== '#chat/{chat}' && q('#chat-welcome').checkVisibility()")
        await self.click(f'[data-chat-id="{chat}"] .chat-item-more')
        await self.click("#chat-menu-delete")
        await self.click("#chat-delete-confirm")
        await self.wait(f"!q('[data-chat-id={chat}]')")
        self.assertEqual(len(self.api("/api/chats")["threads"]), 1)

    def configure_server_environment(self):
        if self._testMethodName == "test_chat_runtime_capabilities":
            self.fixture_env["PI_BIN"] = self.fixture_env["AGY_BIN"]

    async def test_chat_runtime_capabilities(self):
        # The dedicated capabilities request can finish before the slower model catalog.
        await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": """
          const realFetch = window.fetch;
          const metaGate = new Promise(resolve => window.releaseMeta = resolve);
          window.fetch = async (...args) => {
            const result = await realFetch(...args);
            if (String(args[0]).endsWith('/api/meta')) await metaGate;
            return result;
          };
        """})
        await self.open()
        chat = await self.enter_chat()
        await self.cdp.eval_js("releaseMeta()")
        await self.wait("!q('#btn-runtime-picker').disabled")
        await self.answer("One example?", "An example.")
        self.assertFalse(await self.cdp.eval_js("!!document.querySelector('#btn-chat-websearch')"))
        self.assertTrue(self.api("/api/chats/" + chat)["thread"]["web_search"])
        await self.click(".chat-runtime-caption")
        await self.click('#runtime-picker-tabs [data-driver="pi"]')
        await self.click("#runtime-picker-models .runtime-picker-option")
        await self.wait("q('.chat-runtime-caption').innerText.includes('Pi')")
        thread = self.api("/api/chats/" + chat)["thread"]
        self.assertEqual(thread["driver"], "pi")
        self.assertFalse(thread["web_search"])
        await self.press("Escape", 27)
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#chat-composer-notice').checkVisibility()"))

    async def test_chat_upload(self):
        coord = self.new_project("Upload")["coordinator"]["id"]
        await self.open(thread=coord)
        chat = await self.enter_chat()
        self.cdp.network_requests.clear()

        async def attach(name, data):
            path = self.root / name
            path.write_bytes(data)
            doc = await self.cdp.send("DOM.getDocument")
            node = await self.cdp.send("DOM.querySelector", {"nodeId": doc["root"]["nodeId"], "selector": "#composer-file-input"})
            await self.cdp.send("DOM.setFileInputFiles", {"nodeId": node["nodeId"], "files": [str(path)]})

        await attach("map.png", go_chrome_harness.solid_png(16, 16))
        await self.wait("q('#chat-composer-notice').innerText.includes('Agy')")
        await attach("guide.txt", b"Use the north trail.")
        await self.visible("#composer-attachments [data-attachment-id]")
        aid = await self.cdp.eval_js("document.querySelector('[data-attachment-id]').dataset.attachmentId")
        await self.click("#composer-attachments .att-chip-rm")
        await self.wait("!q('#composer-attachments [data-attachment-id]')")
        paths = [urlsplit(u).path for _, u in self.cdp.network_requests]
        base = f"/api/chats/{chat}/uploads"
        self.assertIn(base, paths)
        self.assertIn(base + "/" + aid, paths)
        self.assertFalse([path for path in paths if path.startswith("/api/projects/")])

    @go_chrome_harness.with_sso
    async def test_chat_sidebar_attention(self):
        (self.root / "approval-readability-mode").touch()
        project = self.new_project("Review")
        coord = project["coordinator"]["id"]
        self.api("/api/projects/" + project["project"]["id"], "PATCH", {"approval_mode": "standard"})
        await self.open(thread=coord)
        await self.enter_chat()
        await self.click("#btn-collapse-sidebar")
        await self.click("#btn-expand-sidebar")
        await self.press("\\", 220, modifiers=2)
        await self.visible("#btn-expand-sidebar")
        self.api(f"/api/threads/{coord}/messages", "POST", {"content": "Request verbose storefront update"})
        await self.visible("#btn-expand-sidebar.has-attention .sidebar-expand-dot")
        await self.press("\\", 220, modifiers=4)
        await self.visible("#mode-projects-attention")
        await self.click("#toast-container .toast-action-btn")
        await self.wait(f"location.hash === '#thread/{coord}' && localStorage.terrace_mode === 'projects'")
        await self.visible("#message-list .approval-card")

    async def test_chat_promote(self):
        await self.open()
        chat = await self.enter_chat()
        self.assertFalse(await self.cdp.eval_js("!!document.querySelector('#btn-chat-websearch')"))
        self.assertTrue(self.api("/api/chats/" + chat)["thread"]["web_search"])
        await self.answer("How should we structure a field guide?",
                          "Organize it around the questions a reader asks in the field.\n\n"
                          "### Start with identification\n\n"
                          "1. **Habitat** — Where did you find it?\n2. **Shape** — What stands out at a distance?\n"
                          "3. **Details** — Which small features confirm the species?\n\n"
                          "Give each entry a photo, a short description and a note about similar species.")
        await self.answer("What should go on the inside cover?",
                          "A quick visual index. Group the silhouettes by habitat and print a page number beside each one.")
        await self.capture("desktop-light")
        await self.cdp.eval_js("localStorage.terrace_theme = 'dark'")
        await self.cdp.reload()
        await self.wait("q('#message-list').innerText.includes('silhouettes')")
        await self.click("#btn-header-more")
        await self.click("#btn-chat-promote")
        await self.wait("q('#cp-name').value === 'How should we structure a field guide?' && q('#cp-create').checked && "
                        "q('#cp-git').checked && !q('#cp-delete').checked && q('#cp-driver').value === 'agy'")
        await self.fill("#cp-name", "Field guide")
        await self.fill("#cp-desc", "A pocket guide to local wildlife")
        await self.capture("desktop-dark")
        await self.click("#cp-submit")
        await self.wait("location.hash.startsWith('#thread/') && q('#active-project-title').innerText === 'Field guide'")
        [project] = self.api("/api/projects")["projects"]
        self.assertTrue((Path(project["workspace_path"]) / ".git").is_dir())
        [item] = self.api(f"/api/projects/{project['id']}/library")["items"]
        tid = await self.cdp.eval_js("location.hash.split('/')[1]")
        data = self.api("/api/threads/" + tid)
        self.assertEqual(data["thread"]["role"], "coordinator")
        handoff = next(m for m in data["messages"] if m["role"] == "handoff")
        self.assertIn(item["id"], handoff["content"])
        self.assertIn("silhouettes", handoff["content"])
        self.assertEqual(self.api("/api/chats/" + chat)["thread"]["id"], chat)

    async def test_chat_existing_workspace_and_remove_original(self):
        path = self.scan / "field-notes"
        path.mkdir()
        self.git(path, "init", "-q")
        await self.open()
        chat = await self.enter_chat()
        await self.answer("Which birds migrate?", "Barn swallows migrate.")
        await self.click("#btn-header-more")
        await self.click("#btn-rename-thread")
        await self.fill(".chat-title-input", "Swallows")
        await self.press("Enter", 13)
        await self.wait("q('#active-thread-title').innerText === 'Swallows'")
        await self.click(".chat-item-more")
        await self.click("#chat-menu-promote")
        await self.wait(f"q('#cp-path-options option')?.value === {json.dumps(str(path))}")
        await self.fill("#cp-path", str(path))
        await self.wait("!q('#cp-create').checked && q('#cp-path').required && q('#cp-git').disabled")
        await self.click("#cp-delete")
        await self.click("#cp-submit")
        await self.wait("location.hash.startsWith('#thread/') && q('#active-project-title').innerText === 'Swallows'")
        self.assertEqual(self.api("/api/projects")["projects"][0]["workspace_path"], str(path))
        self.assertFalse(self.api("/api/chats")["threads"])
        self.assertIsNone(await self.cdp.eval_js(f"localStorage.getItem('terrace_draft_{chat}')"))

    @go_chrome_harness.with_sso
    async def test_chat_export_compact_and_mobile_attention(self):
        project = self.new_project("Forest")
        coord = project["coordinator"]["id"]
        await self.open(thread=coord)
        chat = await self.enter_chat()
        await self.answer("Name a deciduous tree.", "The silver birch.")
        await self.click("#btn-header-more")
        url = await self.cdp.eval_js("document.querySelector('#btn-export-md').href")
        self.assertEqual(urlsplit(url).path, f"/api/chats/{chat}/export")
        self.assertIn("silver birch", await self.cdp.eval_js(f"fetch({json.dumps(url)}).then(r => r.text())"))
        self.set_reply("A tree example", hold=True)
        await self.click("#btn-compact-session")
        await self.visible("#btn-stop")
        await self.click(".chat-item-more")
        await self.wait("q('#chat-menu-promote').disabled && !!q('#chat-menu-promote').title")
        (self.root / "release").touch()
        await self.wait("!q('#btn-stop').checkVisibility() && !q('#chat-menu-promote').disabled")
        await self.press("Escape", 27)
        await self.cdp.set_viewport(390, 844, mobile=True)
        (self.root / "approval-readability-mode").touch()
        self.api(f"/api/threads/{coord}/messages", "POST", {"content": "Request verbose storefront update"})
        await self.visible('#btn-toggle-sidebar[data-attention="1"]')
        await self.open_phone_sidebar()
        await self.visible("#mode-projects-attention")
        self.assertEqual(await self.cdp.eval_js("document.documentElement.scrollWidth"), 390)
